package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/slok/kubewebhook/v2/pkg/log"
	kwhmodel "github.com/slok/kubewebhook/v2/pkg/model"
	kwhvalidating "github.com/slok/kubewebhook/v2/pkg/webhook/validating"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"kcl-lang.io/kcl-go/pkg/kcl"
	krmkcldevv1alpha1 "kcl-lang.io/kcl-operator/api/kclrun/v1alpha1"
	kpmclient "kcl-lang.io/kpm/pkg/client"
	"kcl-lang.io/krm-kcl/pkg/source"
)

//+kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=validatingwebhookconfigurations,verbs=get;list;watch;create;update;patch;delete

// ValidationHandler type-checks a KCLRun when that resource is admitted.
//
// Inline KCL in spec.source is compiled and rejected when it does not
// type-check. An oci:// source is pulled and compiled before the object is
// stored, so a missing package is rejected at admission rather than on a
// later mutation. Runtime checks such as assert still run when the program
// mutates a resource.
//
// Local paths, Git, and HTTP sources are not fetched here. The mutation
// path already reads those, and this webhook is only asked to pull OCI.
type ValidationHandler struct {
	Logger log.Logger

	// checkInline type-checks inline KCL. Nil uses the KCL compiler.
	checkInline func(code string) error
	// checkOCI pulls an OCI package and type-checks it. Nil uses kpm.
	checkOCI func(ref string) error
}

// Validate implements the validating admission webhook for KCLRun.
func (h *ValidationHandler) Validate(ctx context.Context, r *kwhmodel.AdmissionReview, obj metav1.Object) (*kwhvalidating.ValidatorResult, error) {
	// Deleting a KCLRun should not depend on the program still compiling.
	if r != nil && r.Operation == kwhmodel.OperationDelete {
		return &kwhvalidating.ValidatorResult{Valid: true}, nil
	}

	run, err := kclRunFromAdmission(r, obj)
	if err != nil {
		return &kwhvalidating.ValidatorResult{Valid: false, Message: err.Error()}, nil
	}
	if err := h.checkSource(r, run.Spec.Source); err != nil {
		h.logger().Errorf("KCLRun %s/%s rejected: %v", run.Namespace, run.Name, err)
		return &kwhvalidating.ValidatorResult{Valid: false, Message: err.Error()}, nil
	}
	h.logger().Infof("KCLRun %s/%s source accepted", run.Namespace, run.Name)
	return &kwhvalidating.ValidatorResult{Valid: true}, nil
}

func (h *ValidationHandler) logger() log.Logger {
	if h == nil || h.Logger == nil {
		return log.Noop
	}
	return h.Logger
}

func (h *ValidationHandler) checkSource(r *kwhmodel.AdmissionReview, src string) error {
	src = strings.TrimSpace(src)
	if src == "" {
		return fmt.Errorf("spec.source must not be empty")
	}
	switch {
	case source.IsOCI(src):
		// Pulling a package contacts a registry. Dry-run must not do that, so an
		// OCI source is accepted without a pull. Inline code is still
		// type-checked on dry-run.
		if r != nil && r.DryRun {
			return nil
		}
		check := h.checkOCI
		if check == nil {
			check = pullAndCheckOCI
		}
		return check(src)
	case source.IsLocal(src) || source.IsRemoteUrl(src) || source.IsGit(src) || source.IsVCSDomain(src):
		return nil
	default:
		check := h.checkInline
		if check == nil {
			check = checkInlineKCL
		}
		return check(src)
	}
}

// checkInlineKCL type-checks an inline KCL program without executing it.
// Compile-only reports syntax and type errors and does not run assert.
func checkInlineKCL(code string) error {
	opt := kcl.NewOption()
	opt.CompileOnly = true
	_, err := kcl.RunWithOpts(*opt.Merge(
		kcl.WithKFilenames("prog.k"),
		kcl.WithCode(code),
	))
	if err != nil {
		return fmt.Errorf("KCL source is invalid: %s", strings.TrimSpace(err.Error()))
	}
	return nil
}

// pullAndCheckOCI downloads an oci:// package and type-checks it with the
// same kpm client the mutation path uses to run that source. The download
// happens while the KCLRun is being admitted, so a missing package or a
// program that does not compile is rejected before the object is stored.
func pullAndCheckOCI(ref string) (err error) {
	cli, err := kpmclient.NewKpmClient()
	if err != nil {
		return fmt.Errorf("pull OCI source %s: %w", ref, err)
	}
	cli.SetLogWriter(io.Discard)
	if err = cli.AcquirePackageCacheLock(); err != nil {
		return fmt.Errorf("pull OCI source %s: %w", ref, err)
	}
	defer func() {
		if releaseErr := cli.ReleasePackageCacheLock(); releaseErr != nil && err == nil {
			err = fmt.Errorf("pull OCI source %s: %w", ref, releaseErr)
		}
	}()
	if _, err = cli.Run(
		kpmclient.WithRunSourceUrl(ociSourceForKPM(ref)),
		kpmclient.WithCompileOnly(true),
	); err != nil {
		return fmt.Errorf("OCI source %s: %s", ref, strings.TrimSpace(err.Error()))
	}
	return nil
}

// ociSourceForKPM returns the reference kpm downloads.
//
// krm-kcl accepts a tag as the last ":tag" segment of the repository path
// (oci://ghcr.io/kcl-lang/helloworld:0.1.0). kpm reads the tag only from a
// "?tag=" query and would otherwise treat the colon as part of the name.
// Query forms, including "?digest=", are already understood by kpm and are
// passed through.
func ociSourceForKPM(src string) string {
	src = strings.TrimSpace(src)
	if strings.Contains(src, "?") {
		return src
	}
	ref, tag := source.ParseOCIReference(source.TrimOCIPrefix(src))
	if tag == "" {
		return ref
	}
	u, err := url.Parse(ref)
	if err != nil {
		return src
	}
	q := u.Query()
	q.Set("tag", tag)
	u.RawQuery = q.Encode()
	return u.String()
}

// kclRunFromAdmission returns the KCLRun under admission.
//
// kubewebhook's decoder uses an empty scheme for a static object type, and
// KCLRun is not registered there. The handler decodes the admission JSON
// itself. Tests may pass the typed object directly.
func kclRunFromAdmission(r *kwhmodel.AdmissionReview, obj metav1.Object) (*krmkcldevv1alpha1.KCLRun, error) {
	if run, ok := obj.(*krmkcldevv1alpha1.KCLRun); ok && run != nil {
		return run, nil
	}
	if r == nil {
		return nil, fmt.Errorf("object is not a KCLRun")
	}
	raw := bytes.TrimSpace(r.NewObjectRaw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("object is not a KCLRun")
	}
	run := &krmkcldevv1alpha1.KCLRun{}
	if err := json.Unmarshal(raw, run); err != nil {
		return nil, fmt.Errorf("decode KCLRun: %w", err)
	}
	if run.Kind != "" && run.Kind != "KCLRun" {
		return nil, fmt.Errorf("object is not a KCLRun")
	}
	return run, nil
}
