# KCL Operator

[![Go Report Card](https://goreportcard.com/badge/kcl-lang.io/kcl-operator)](https://goreportcard.com/report/kcl-lang.io/kcl-operator)
[![GoDoc](https://godoc.org/kcl-lang.io/kcl-operator?status.svg)](https://godoc.org/kcl-lang.io/kcl-operator)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](https://kcl-lang.io/kcl-operator/blob/main/LICENSE)

KCL Operator provides cluster integration, allowing you to use Access Webhook to generate, mutate, or validate resources based on KCL configuration when apply resources to the cluster. Webhook will capture creation, application, and editing operations, and execute [KCLRun](https://github.com/kcl-lang/krm-kcl) on the configuration associated with each operation, and the KCL programming language can be used to

+ Add labels or annotations based on a condition.
+ Inject a sidecar container in all KRM resources that contain a `PodTemplate`.
+ Validate all KRM resources using KCL schema.
+ Use an abstract model to generate KRM resources.

## Architecture

![architecture](./images/arch.png)

## Developing

+ Install Go 1.23+
+ Install Kubectl and Kustomize
+ Install [Operator SDK](https://sdk.operatorframework.io/)
+ Prepare a Kubernetes Cluster e.g., K3d

Run `make help` to get the help.

## Quick Start

1. Deploy the KCL Operator.

```shell
make deploy
```

Use the following command to watch and wait for the pod status is `Running`.

```shell
kubectl get po
```

2. Deploy the KCL source

```shell
kubectl apply -f- << EOF
apiVersion: krm.kcl.dev/v1alpha1
kind: KCLRun
metadata:
  name: set-annotation
spec:
  params:
    annotations:
      managed-by: kcl-operator
  source: oci://ghcr.io/kcl-lang/set-annotation
EOF
```

3. Validate the mutation result by creating a nginx Pod YAML.

```shell
kubectl apply -f- << EOF
apiVersion: v1
kind: Pod
metadata:
  name: nginx
  annotations:
    app: nginx
spec:
  containers:
  - name: nginx
    image: nginx:1.14.2
    ports:
    - containerPort: 80
EOF
kubectl get po nginx -o yaml | grep kcl-operator
```

The output is

```shell
    managed-by: kcl-operator
```

We can find the annotation `managed-by=kcl-operator` is added on the pod.

## Validating a KCLRun

Creating or updating a `KCLRun` sends that object to a validating admission webhook.

+ Inline KCL in `spec.source` is type-checked. A program that does not compile is rejected. Runtime checks such as `assert` still run later, when the program mutates a resource.
+ An `oci://` source is pulled and type-checked before the `KCLRun` is stored. A missing package or a program that does not compile is rejected.
+ Local paths, Git, and HTTP sources are not fetched by this webhook.

`kubectl apply --dry-run=server` type-checks inline code and does not pull OCI packages.

## Guides for Developing KCL

Here's what you can do in the KCL script:

+ Read resources from `option("resource_list")`. The `option("resource_list")` complies with the [KRM Functions Specification](https://github.com/kubernetes-sigs/kustomize/blob/master/cmd/config/docs/api-conventions/functions-spec.md#krm-functions-specification). You can read the input resources from `option("items")` and the `params` from `option("params")`.
+ Return an error using `assert {condition}, {error_message}`.
+ Log variable values using the function `print(variable)` and it will be output to the stdout of the pod.
+ Read the PATH variables. e.g. `option("PATH")`.
+ Read the environment variables. e.g. `option("env")`.

### Admission `object` and `oldObject`

`option("items")` is the resource the webhook mutates. On CREATE and UPDATE that is the admission `object`.

On UPDATE the API server also sends `oldObject`. The webhook copies both onto the KCLRun document that is fed to KCL, under `spec.admission`. The KCLRun stored in the cluster is unchanged, and `option("items")` is still only the resource to mutate.

+ `option("resource_list").functionConfig.spec.admission.object` — admission `object`
+ `option("resource_list").functionConfig.spec.admission.oldObject` — admission `oldObject`

With more than one `KCLRun` in the namespace, each program sees the same original pair. `option("items")` is the output of the previous program.

The API server sends `oldObject` for webhooks registered on `UPDATE`. The sample mutating webhook configuration registers `CREATE` only; add `UPDATE` to the webhook rules to receive `oldObject`.

```kcl
item = option("items")[0]
old = option("resource_list").functionConfig.spec.admission.oldObject
items = [item | {
    metadata.annotations: {"previous-image" = old.spec.containers[0].image}
}]
```

### Expect Output

A KRM YAML list means that each document must have an `apiVersion`, `kind` through the `items` field or a single YAML output.

+ Using the `items` field

```yaml
apiVersion: krm.kcl.dev/v1alpha1
kind: KCLRun
metadata:
  name: basic
spec:
  source: |
    items = [{
        apiVersion: "v1"
        kind: "Foo"
        metadata.name = "foo"
    }, {
        apiVersion: "v1"
        kind: "Bar"
        metadata.name = "bar"
    }]
```

+ Single YAML output

```yaml
apiVersion: krm.kcl.dev/v1alpha1
kind: KCLRun
metadata:
  name: basic
spec:
  source: |
    {
        apiVersion: "v1"
        kind: "Foo"
        metadata.name = "foo"
    }
```

## Library

You can directly use [KCL standard libraries](https://kcl-lang.io/docs/reference/model/overview) such as `regex.match`, `math.log`.

## Tutorial

See [here](https://kcl-lang.io/docs/reference/lang/tour) to study more features of KCL.

## Examples

See [here](https://github.com/kcl-lang/krm-kcl/tree/main/examples) for more examples.
