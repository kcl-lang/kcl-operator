package handler

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/slok/kubewebhook/v2/pkg/log"
	kwhmodel "github.com/slok/kubewebhook/v2/pkg/model"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	krmkcldevv1alpha1 "kcl-lang.io/kcl-operator/api/kclrun/v1alpha1"
)

func TestValidationHandlerInlineKCL(t *testing.T) {
	h := &ValidationHandler{Logger: log.Noop}
	tests := []struct {
		name    string
		source  string
		valid   bool
		message string
	}{
		{
			name: "mutation script",
			source: `
items = [item | {
    metadata.annotations: {"managed-by" = "kcl-operator"}
} for item in option("items")]
`,
			valid: true,
		},
		{
			name:   "runtime assert is not executed",
			source: "assert False, \"boom\"\n",
			valid:  true,
		},
		{
			name:    "type error",
			source:  `x = 1 + "a"`,
			valid:   false,
			message: "TypeError",
		},
		{
			name:    "undefined name",
			source:  "this is not kcl",
			valid:   false,
			message: "not defined",
		},
		{
			name:    "empty source",
			source:  "   \n",
			valid:   false,
			message: "spec.source must not be empty",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := h.Validate(context.Background(), &kwhmodel.AdmissionReview{
				Operation: kwhmodel.OperationCreate,
			}, kclRun("checked", test.source))
			if err != nil {
				t.Fatal(err)
			}
			if result.Valid != test.valid {
				t.Fatalf("valid=%v message=%s", result.Valid, result.Message)
			}
			if test.message != "" && !strings.Contains(result.Message, test.message) {
				t.Fatalf("message %q does not contain %q", result.Message, test.message)
			}
		})
	}
}

func TestValidationHandlerSourceKinds(t *testing.T) {
	var ociRef string
	ociCalled := false
	inlineCalled := false
	h := &ValidationHandler{
		Logger: log.Noop,
		checkInline: func(code string) error {
			inlineCalled = true
			return nil
		},
		checkOCI: func(ref string) error {
			ociCalled = true
			ociRef = ref
			return nil
		},
	}

	t.Run("oci is pulled and checked", func(t *testing.T) {
		result, err := h.Validate(context.Background(), &kwhmodel.AdmissionReview{
			Operation: kwhmodel.OperationUpdate,
		}, kclRun("from-oci", "  oci://ghcr.io/kcl-lang/set-annotation \n"))
		if err != nil {
			t.Fatal(err)
		}
		if !result.Valid {
			t.Fatal(result.Message)
		}
		if !ociCalled || ociRef != "oci://ghcr.io/kcl-lang/set-annotation" {
			t.Fatalf("oci check ref %q called %v", ociRef, ociCalled)
		}
		if inlineCalled {
			t.Fatal("inline checker ran for an OCI source")
		}
	})

	t.Run("oci pull failure rejects the KCLRun", func(t *testing.T) {
		h := &ValidationHandler{
			Logger: log.Noop,
			checkOCI: func(ref string) error {
				return errString("OCI source " + ref + ": manifest unknown")
			},
		}
		result, err := h.Validate(context.Background(), &kwhmodel.AdmissionReview{
			Operation: kwhmodel.OperationCreate,
		}, kclRun("missing", "oci://ghcr.io/kcl-lang/missing"))
		if err != nil {
			t.Fatal(err)
		}
		if result.Valid || !strings.Contains(result.Message, "manifest unknown") {
			t.Fatalf("result %+v", result)
		}
	})

	t.Run("dry-run does not pull OCI", func(t *testing.T) {
		h := &ValidationHandler{
			Logger: log.Noop,
			checkOCI: func(ref string) error {
				t.Fatal("dry-run pulled " + ref)
				return nil
			},
		}
		result, err := h.Validate(context.Background(), &kwhmodel.AdmissionReview{
			Operation: kwhmodel.OperationCreate,
			DryRun:    true,
		}, kclRun("from-oci", "oci://ghcr.io/kcl-lang/set-annotation"))
		if err != nil {
			t.Fatal(err)
		}
		if !result.Valid {
			t.Fatal(result.Message)
		}
	})

	for _, source := range []string{
		"./examples/abstraction/web-service/main.k",
		"git::https://github.com/kcl-lang/kcl.git",
		"https://example.com/prog.k",
		"github.com/kcl-lang/kcl",
	} {
		t.Run(source, func(t *testing.T) {
			ociCalled = false
			inlineCalled = false
			result, err := h.Validate(context.Background(), &kwhmodel.AdmissionReview{
				Operation: kwhmodel.OperationCreate,
			}, kclRun("other", source))
			if err != nil {
				t.Fatal(err)
			}
			if !result.Valid {
				t.Fatal(result.Message)
			}
			if ociCalled || inlineCalled {
				t.Fatalf("source %s was checked (oci %v inline %v)", source, ociCalled, inlineCalled)
			}
		})
	}
}

func TestValidationHandlerDeleteAndDecode(t *testing.T) {
	h := &ValidationHandler{
		Logger: log.Noop,
		checkInline: func(code string) error {
			t.Fatal("delete compiled the source")
			return nil
		},
	}
	result, err := h.Validate(context.Background(), &kwhmodel.AdmissionReview{
		Operation: kwhmodel.OperationDelete,
	}, kclRun("old", "this is not kcl"))
	if err != nil {
		t.Fatal(err)
	}
	if !result.Valid {
		t.Fatal(result.Message)
	}

	withParams := kclRun("set-annotation", "a = 1\n")
	withParams.Spec.Params = runtime.RawExtension{Raw: []byte(`{"annotations":{"managed-by":"kcl-operator"}}`)}
	raw, err := json.Marshal(withParams)
	if err != nil {
		t.Fatal(err)
	}
	result, err = (&ValidationHandler{Logger: log.Noop}).Validate(context.Background(), &kwhmodel.AdmissionReview{
		Operation:    kwhmodel.OperationCreate,
		NewObjectRaw: raw,
	}, &unstructured.Unstructured{})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Valid {
		t.Fatal(result.Message)
	}

	result, err = h.Validate(context.Background(), &kwhmodel.AdmissionReview{
		Operation:    kwhmodel.OperationCreate,
		NewObjectRaw: []byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"nginx"}}`),
	}, &unstructured.Unstructured{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Valid || !strings.Contains(result.Message, "not a KCLRun") {
		t.Fatalf("result %+v", result)
	}
}

func TestOCISourceForKPM(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{
			in:   "oci://ghcr.io/kcl-lang/set-annotation",
			want: "oci://ghcr.io/kcl-lang/set-annotation",
		},
		{
			in:   "oci://ghcr.io/kcl-lang/helloworld:0.1.0",
			want: "oci://ghcr.io/kcl-lang/helloworld?tag=0.1.0",
		},
		{
			in:   "oci://127.0.0.1:7900/myapp:0.1.0",
			want: "oci://127.0.0.1:7900/myapp?tag=0.1.0",
		},
		{
			in:   "oci://ghcr.io/kcl-lang/helloworld?tag=0.1.0",
			want: "oci://ghcr.io/kcl-lang/helloworld?tag=0.1.0",
		},
		{
			in:   "oci://ghcr.io/kcl-lang/helloworld?digest=sha256:abc",
			want: "oci://ghcr.io/kcl-lang/helloworld?digest=sha256:abc",
		},
	}
	for _, test := range tests {
		if got := ociSourceForKPM(test.in); got != test.want {
			t.Errorf("%s: got %s", test.in, got)
		}
	}
}

func kclRun(name, source string) *krmkcldevv1alpha1.KCLRun {
	return &krmkcldevv1alpha1.KCLRun{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "krm.kcl.dev/v1alpha1",
			Kind:       "KCLRun",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "default",
		},
		Spec: krmkcldevv1alpha1.KCLRunSpec{Source: source},
	}
}

type errString string

func (e errString) Error() string { return string(e) }
