/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package runtimecluster

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// KroVersion is the kro release this operator installs on a RuntimeCluster
// whose spec.kro.managed is true. It is the release the dev loop runs
// (KRO_CHART_VERSION in the Makefile), and the one kroBundle holds: bumping
// kro means replacing the file, this constant and kroBundleSHA256 together.
const KroVersion = "v0.9.3"

// kroBundle is kro's own install manifest for KroVersion, byte for byte as
// released:
//
//	https://github.com/kubernetes-sigs/kro/releases/download/v0.9.3/kro-core-install-manifests.yaml
//
// It holds kro's two CRDs, its ServiceAccount, RBAC and controller
// Deployment, all for the kro-system namespace, which it does not create.
//
//go:embed manifests/v0.9.3/kro-core-install-manifests.yaml
var kroBundle []byte

// kroBundleSHA256 is the checksum of the released file, so that an edit to
// the copy here fails a test.
const kroBundleSHA256 = "224f8d4d189c3888092bc81dda1d0a560fc0ce39a76ea1c0514c0545c7745185"

const (
	// kroNamespace and kroDeploymentName are where the bundle puts kro's
	// controller.
	kroNamespace      = "kro-system"
	kroDeploymentName = "kro"

	// kroFeatureGates is what the operator turns on in a kro it manages:
	// omit(), which the infrastructure add-on's graphs use to leave a
	// volume claim's storage class to the cluster's default
	// (RAILGRID_DEFAULT_STORAGE_CLASS_NAME).
	kroFeatureGates = "CELOmitFunction=true"

	// kroRGDCRDName is the CRD of the kind the infrastructure add-on writes
	// its Templates as, and kroRGDVersion the version it writes them in.
	kroRGDCRDName = "resourcegraphdefinitions.kro.run"
	kroRGDVersion = "v1alpha1"

	// kroNameLabel marks kro's objects in the bundle and in its chart; it
	// is how a kro the operator did not install is found.
	kroNameLabel  = "app.kubernetes.io/name"
	kroNameValue  = "kro"
	kroVersionTag = "app.kubernetes.io/version"

	// kroWorkloadsRoleName is the ClusterRole the operator adds beside the
	// bundle. See kroWorkloadsRole.
	kroWorkloadsRoleName = "railgrid:kro:workloads"

	// fieldOwner is the field manager of everything the operator applies
	// to a runtime cluster.
	fieldOwner = resources.ManagedBy
)

var crdGVK = schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}

// kroState is what a pass found of kro on a cluster.
type kroState struct {
	// ready says kro can take ResourceGraphDefinitions: its CRD is
	// established and its controller is available.
	ready bool
	// installed says kro's CRD and controller were both found, ready or
	// not.
	installed bool
	// version is the release of the controller found, empty when there is
	// none or its image does not tell.
	version string
	// message says what is missing when ready is false, and what was found
	// when it is true.
	message string
}

// parseKroBundle returns the objects of kroBundle in the order of the file,
// which has the CRDs first.
func parseKroBundle() ([]*unstructured.Unstructured, error) {
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(kroBundle), 4096)
	var objects []*unstructured.Unstructured
	for {
		object := &unstructured.Unstructured{}
		if err := decoder.Decode(&object.Object); err != nil {
			if errors.Is(err, io.EOF) {
				return objects, nil
			}
			return nil, fmt.Errorf("reading the kro %s manifest: %w", KroVersion, err)
		}
		// The file separates its objects with comment-only documents.
		if len(object.Object) == 0 {
			continue
		}
		objects = append(objects, object)
	}
}

// kroNamespaceObject is the namespace the bundle's objects live in. The
// bundle leaves it to whoever applies it, as the chart does to helm's
// --create-namespace.
func kroNamespaceObject() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]any{"name": kroNamespace},
	}}
}

// kroWorkloadsRole lets kro manage the objects of the graphs it runs.
//
// The released manifest installs kro in its "aggregation" mode: the
// controller may touch only its own kinds, plus whatever ClusterRoles
// labelled rbac.kro.run/aggregate-to-controller grant. A Template's graph is
// arbitrary objects (Deployments, Services, HTTPRoutes, the instance kinds
// kro generates, ...), so this role grants everything, which is what the
// chart's default "unrestricted" mode, the one the dev loop runs, grants too.
// kro is cluster-admin on a runtime cluster either way; the cluster is
// dedicated to running tenant workloads through it.
func kroWorkloadsRole() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1",
		"kind":       "ClusterRole",
		"metadata": map[string]any{
			"name": kroWorkloadsRoleName,
			"labels": map[string]any{
				"rbac.kro.run/aggregate-to-controller": "true",
				resources.LabelManagedBy:               resources.ManagedBy,
				resources.LabelPartOf:                  resources.PartOf,
			},
			"annotations": map[string]any{
				"kubernetes.io/description": "Lets the kro controller manage the objects of the graphs the railgrid infrastructure add-on runs. Aggregated into kro:controller.",
			},
		},
		"rules": []any{
			map[string]any{
				"apiGroups": []any{"*"},
				"resources": []any{"*"},
				"verbs":     []any{"*"},
			},
		},
	}}
}

// installKro applies the pinned kro to the cluster: the namespace, the
// released bundle, and the role that lets kro run graphs. It is a
// server-side apply with the operator as field manager, so it is the same
// call whether kro is absent, older or already there, and it takes back
// whatever was changed by hand.
func installKro(ctx context.Context, c client.Client) error {
	bundle, err := parseKroBundle()
	if err != nil {
		return err
	}
	if err := enableKroFeatureGates(bundle); err != nil {
		return err
	}
	objects := append([]*unstructured.Unstructured{kroNamespaceObject(), kroWorkloadsRole()}, bundle...)
	for _, object := range objects {
		if err := c.Apply(ctx, client.ApplyConfigurationFromUnstructured(object), client.FieldOwner(fieldOwner), client.ForceOwnership); err != nil {
			return fmt.Errorf("applying %s %s: %w", object.GetKind(), client.ObjectKeyFromObject(object), err)
		}
	}
	return nil
}

// enableKroFeatureGates adds kroFeatureGates to the arguments of the
// bundle's controller, which the released file runs with none.
func enableKroFeatureGates(bundle []*unstructured.Unstructured) error {
	for _, object := range bundle {
		if object.GetKind() != "Deployment" || object.GetName() != kroDeploymentName {
			continue
		}
		containers, _, err := unstructured.NestedSlice(object.Object, "spec", "template", "spec", "containers")
		if err != nil {
			return fmt.Errorf("reading the kro %s Deployment: %w", KroVersion, err)
		}
		for i := range containers {
			container, _ := containers[i].(map[string]any)
			if container["name"] != kroDeploymentName {
				continue
			}
			args, _ := container["args"].([]any)
			container["args"] = append(args, "--feature-gates", kroFeatureGates)
			return unstructured.SetNestedSlice(object.Object, containers, "spec", "template", "spec", "containers")
		}
	}
	return fmt.Errorf("the kro %s manifest has no %s controller container to set feature gates on", KroVersion, kroDeploymentName)
}

// observeKro reports the kro found on the cluster. With anyNamespace false
// the controller is the one the bundle installs; with it true it is any
// Deployment carrying kro's name label, wherever its administrator put it.
func observeKro(ctx context.Context, c client.Client, anyNamespace bool) (kroState, error) {
	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(crdGVK)
	if err := c.Get(ctx, types.NamespacedName{Name: kroRGDCRDName}, crd); err != nil {
		if apierrors.IsNotFound(err) {
			return kroState{message: fmt.Sprintf("The CustomResourceDefinition %s does not exist", kroRGDCRDName)}, nil
		}
		return kroState{}, fmt.Errorf("reading the CustomResourceDefinition %s: %w", kroRGDCRDName, err)
	}

	deployment, err := kroDeployment(ctx, c, anyNamespace)
	if err != nil {
		return kroState{}, err
	}
	if deployment == nil {
		where := fmt.Sprintf("Deployment %s/%s does not exist", kroNamespace, kroDeploymentName)
		if anyNamespace {
			where = fmt.Sprintf("no Deployment labelled %s=%s was found in any namespace", kroNameLabel, kroNameValue)
		}
		return kroState{message: fmt.Sprintf("The CustomResourceDefinition %s exists, but kro's controller does not: %s", kroRGDCRDName, where)}, nil
	}

	state := kroState{installed: true, version: kroVersionOf(deployment)}
	name := client.ObjectKeyFromObject(deployment)
	if problem := crdProblem(crd); problem != "" {
		state.message = fmt.Sprintf("The CustomResourceDefinition %s %s", kroRGDCRDName, problem)
		return state, nil
	}
	if problem := deploymentProblem(deployment); problem != "" {
		state.message = fmt.Sprintf("kro's controller, Deployment %s, is not available: %s", name, problem)
		return state, nil
	}
	state.ready = true
	version := state.version
	if version == "" {
		version = "of a version its image does not tell"
	}
	state.message = fmt.Sprintf("kro %s is available (Deployment %s)", version, name)
	return state, nil
}

// kroDeployment is kro's controller Deployment, or nil when there is none.
// Of several carrying the label, an available one wins, then the first by
// namespace and name, so that passes agree.
func kroDeployment(ctx context.Context, c client.Client, anyNamespace bool) (*appsv1.Deployment, error) {
	if !anyNamespace {
		deployment := &appsv1.Deployment{}
		key := types.NamespacedName{Namespace: kroNamespace, Name: kroDeploymentName}
		if err := c.Get(ctx, key, deployment); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, nil
			}
			return nil, fmt.Errorf("reading Deployment %s: %w", key, err)
		}
		return deployment, nil
	}

	var deployments appsv1.DeploymentList
	if err := c.List(ctx, &deployments, client.MatchingLabels{kroNameLabel: kroNameValue}); err != nil {
		return nil, fmt.Errorf("listing Deployments labelled %s=%s in every namespace: %w", kroNameLabel, kroNameValue, err)
	}
	if len(deployments.Items) == 0 {
		return nil, nil
	}
	items := deployments.Items
	sort.SliceStable(items, func(i, j int) bool {
		iAvailable, jAvailable := deploymentProblem(&items[i]) == "", deploymentProblem(&items[j]) == ""
		if iAvailable != jAvailable {
			return iAvailable
		}
		if items[i].Namespace != items[j].Namespace {
			return items[i].Namespace < items[j].Namespace
		}
		return items[i].Name < items[j].Name
	})
	return &items[0], nil
}

// crdProblem says why the ResourceGraphDefinition CRD cannot be used yet, or
// nothing when it can: it is established and serves the version the
// infrastructure add-on writes.
func crdProblem(crd *unstructured.Unstructured) string {
	versions, _, _ := unstructured.NestedSlice(crd.Object, "spec", "versions")
	served := false
	for _, v := range versions {
		version, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if name, _, _ := unstructured.NestedString(version, "name"); name != kroRGDVersion {
			continue
		}
		served, _, _ = unstructured.NestedBool(version, "served")
	}
	if !served {
		return fmt.Sprintf("does not serve %s, the version the infrastructure add-on uses", kroRGDVersion)
	}
	conditions, _, _ := unstructured.NestedSlice(crd.Object, "status", "conditions")
	for _, c := range conditions {
		condition, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if conditionType, _, _ := unstructured.NestedString(condition, "type"); conditionType != "Established" {
			continue
		}
		if status, _, _ := unstructured.NestedString(condition, "status"); status == "True" {
			return ""
		}
	}
	return "is not established yet"
}

// deploymentProblem says why a Deployment is not available, or nothing when
// it is: its controller has seen the current spec and every replica runs it
// and is available.
func deploymentProblem(deployment *appsv1.Deployment) string {
	want := int32(1)
	if deployment.Spec.Replicas != nil {
		want = *deployment.Spec.Replicas
	}
	status := deployment.Status
	switch {
	case want == 0:
		return "it is scaled to 0 replicas"
	case status.ObservedGeneration < deployment.Generation:
		return "its rollout has not started"
	case status.UpdatedReplicas < want:
		return fmt.Sprintf("%d of %d replicas are updated", status.UpdatedReplicas, want)
	case status.AvailableReplicas < want:
		return fmt.Sprintf("%d of %d replicas are available", status.AvailableReplicas, want)
	}
	return ""
}

// kroVersionOf is the release a kro Deployment runs: the tag of its
// controller's image, or, when the image is named by digest alone, the
// version its labels claim.
func kroVersionOf(deployment *appsv1.Deployment) string {
	containers := deployment.Spec.Template.Spec.Containers
	image := ""
	for i := range containers {
		if i == 0 || containers[i].Name == kroDeploymentName {
			image = containers[i].Image
		}
		if containers[i].Name == kroDeploymentName {
			break
		}
	}
	if tag := imageTag(image); tag != "" {
		return tag
	}
	if version := deployment.Spec.Template.Labels[kroVersionTag]; version != "" {
		return version
	}
	return deployment.Labels[kroVersionTag]
}

// imageTag is the tag of an image reference, empty when it has none.
func imageTag(image string) string {
	if at := strings.Index(image, "@"); at >= 0 {
		image = image[:at]
	}
	colon := strings.LastIndex(image, ":")
	// A colon before the last slash is a registry's port.
	if colon < 0 || colon < strings.LastIndex(image, "/") {
		return ""
	}
	return image[colon+1:]
}

// normalizeKroVersion spells a kro version the way kro tags its releases:
// its chart is 0.9.3 where its image is v0.9.3, and either names the same
// release.
func normalizeKroVersion(version string) string {
	version = strings.TrimSpace(version)
	if version == "" {
		return ""
	}
	return "v" + strings.TrimPrefix(version, "v")
}
