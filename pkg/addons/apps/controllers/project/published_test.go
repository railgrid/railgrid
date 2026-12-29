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

package project

import (
	"context"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// newNoCodeWorkspace builds a workspace without code.railgrid.ai kinds mapped,
// proving published-image installs never touch repositories or build requests.
func newNoCodeWorkspace(t *testing.T, objects ...client.Object) *workspace {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		InstanceGVK,
		addonRequestGVK,
		appsv1alpha1.SchemeGroupVersion.WithKind("Project"),
	} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	c := fake.NewClientBuilder().
		WithScheme(appsscheme.NewScheme()).
		WithRESTMapper(mapper).
		WithObjects(objects...).
		WithStatusSubresource(&appsv1alpha1.Project{}).
		Build()
	return &workspace{client: c, config: &rest.Config{Host: "http://127.0.0.1:1"}}
}

func publishedAddonRequest(t *testing.T, projectName, reqName, addon, secret string) *unstructured.Unstructured {
	t.Helper()
	obj, err := addonrequests.New(reqName, "Billing", "alice", addonrequests.StageProduction, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	labels := obj.GetLabels()
	labels[bindings.ProjectLabel] = projectName
	obj.SetLabels(labels)
	obj.SetUID("ar-billing-uid")
	if addon != "" {
		_ = unstructured.SetNestedField(obj.Object, addon, "status", "addon")
		_ = unstructured.SetNestedField(obj.Object, extensionsv1alpha1.AddonRequestPhaseProvisioning, "status", "phase")
	}
	if secret != "" {
		_ = unstructured.SetNestedField(obj.Object, extensionsv1alpha1.AddonRequestPhaseReady, "status", "phase")
		_ = unstructured.SetNestedField(obj.Object, secret, "status", "kubeconfigSecret")
	}
	return obj
}

func listAllInstances(t *testing.T, w *workspace) []unstructured.Unstructured {
	t.Helper()
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(InstanceGVK.GroupVersion().WithKind(InstanceGVK.Kind + "List"))
	if err := w.client.List(t.Context(), list); err != nil {
		t.Fatal(err)
	}
	return list.Items
}

// A published-image add-on Project declaring spec.published.addonRequest MUST
// NOT bypass promote's workspace-admin gate: until status.productionAddon
// records matching admin approval (written by projects/promote after
// MayRequest), the reconciler fails closed (Reason=ApprovalRequired), mounts
// no kubeconfig, and creates zero Instances. Once status.productionAddon
// matches, it observes the AddonRequest, waits for the server kubeconfig, and
// provisions only its production Instance: zero dev Instance, zero code
// Repository, and zero scaffold/seed work — even when the code add-on is not
// enabled in the workspace.
func TestReconcilePublishedAddonDeclarative(t *testing.T) {
	digestA := "sha256:" + strings.Repeat("a", 64)
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "billing", UID: "uid-billing", Generation: 1},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Billing",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template:     "addon",
				Image:        "ghcr.io/acme/billing/addon@" + digestA,
				AddonRequest: "billing-prod",
			},
		},
	}
	// Even if an outliving AddonRequest already has a ready server kubeconfig,
	// unapproved spec.published.addonRequest must never mount it.
	ar := publishedAddonRequest(t, "billing", "billing-prod", "addon-billing", "addon-billing-server-kubeconfig")
	w := newNoCodeWorkspace(t, p, ar)

	files := appsworkspace.NewFileStore(t.TempDir())
	files.RequireContextLedger()
	r := &Reconciler{
		Files: files,
		Fetch: func(context.Context, string, string) ([]appsworkspace.File, error) {
			t.Fatal("published-image project must never fetch a scaffold")
			return nil, nil
		},
	}

	// Pass 1: finalizer only.
	if _, err := w.reconcileWith(t, r, "billing"); err != nil {
		t.Fatal(err)
	}
	if len(listAllInstances(t, w)) != 0 {
		t.Fatalf("created Instances before finalizer: %v", listAllInstances(t, w))
	}

	// Pass 2: spec.published.addonRequest without status.productionAddon
	// approval fails closed: zero Instances created, status.productionAddon.request
	// remains empty, and Requested=False (ApprovalRequired).
	if _, err := w.reconcileWith(t, r, "billing"); err != nil {
		t.Fatal(err)
	}
	if len(listAllInstances(t, w)) != 0 {
		t.Fatalf("created Instance without admin promotion approval: %v", listAllInstances(t, w))
	}
	got := w.project(t, "billing")
	if got.Status.ProductionAddon == nil || got.Status.ProductionAddon.Request != "" || got.Status.ProductionAddon.KubeconfigSecret != "" {
		t.Fatalf("unapproved status.productionAddon = %+v, want empty Request and KubeconfigSecret", got.Status.ProductionAddon)
	}
	if c := conditionOf(got, appsv1alpha1.ProductionAddonRequested); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "ApprovalRequired" {
		t.Errorf("Requested = %+v, want ApprovalRequired", c)
	}
	if c := conditionOf(got, appsv1alpha1.ProductionAddonInstanceConfigured); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "ApprovalRequired" {
		t.Errorf("InstanceConfigured = %+v, want ApprovalRequired", c)
	}
	// A second pass stays closed and idempotent (never self-approves).
	if _, err := w.reconcileWith(t, r, "billing"); err != nil {
		t.Fatal(err)
	}
	if len(listAllInstances(t, w)) != 0 {
		t.Fatalf("self-approved on subsequent reconcile: %v", listAllInstances(t, w))
	}

	// Pass 3: Workspace admin promote approves status.productionAddon.Request
	// while the AddonRequest has no kubeconfig yet -> production Instance waits,
	// zero dev Instance created, no CodeUnavailable condition.
	pendingAR := publishedAddonRequest(t, "billing", "billing-prod", "addon-billing", "")
	currentAR, _ := w.get(t, addonRequestGVK, "billing-prod")
	pendingAR.SetResourceVersion(currentAR.GetResourceVersion())
	if err := w.client.Update(t.Context(), pendingAR); err != nil {
		t.Fatal(err)
	}
	got = w.project(t, "billing")
	got.Status.ProductionAddon = &appsv1alpha1.ProjectProductionAddonStatus{
		Request:        "billing-prod",
		RequestUID:     "ar-billing-uid",
		Author:         "alice",
		PromotedImages: map[string]string{"image": "ghcr.io/acme/billing/addon@" + digestA},
	}
	if err := w.client.Status().Update(t.Context(), got); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcileWith(t, r, "billing"); err != nil {
		t.Fatal(err)
	}
	if len(listAllInstances(t, w)) != 0 {
		t.Fatalf("created Instance before kubeconfig was ready: %v", listAllInstances(t, w))
	}
	got = w.project(t, "billing")
	if got.Status.Phase != appsv1alpha1.ProjectPhaseReady {
		t.Errorf("phase = %q, want Ready", got.Status.Phase)
	}
	if got.Status.ProductionAddon == nil || got.Status.ProductionAddon.Request != "billing-prod" || got.Status.ProductionAddon.Addon != "addon-billing" {
		t.Fatalf("status.productionAddon = %+v", got.Status.ProductionAddon)
	}
	if c := conditionOf(got, appsv1alpha1.ProductionAddonRequested); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("Requested = %+v", c)
	}
	if c := conditionOf(got, appsv1alpha1.ProductionAddonKubeconfigReady); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "WaitingForHub" {
		t.Errorf("KubeconfigReady = %+v", c)
	}
	if c := conditionOf(got, appsv1alpha1.ProductionAddonInstanceConfigured); c == nil || c.Status != metav1.ConditionFalse {
		t.Errorf("InstanceConfigured = %+v", c)
	}
	if c := meta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.ProjectConditionRepositoryClaimed); c != nil {
		t.Errorf("unexpected RepositoryClaimed condition on published project: %+v", c)
	}
	if c := meta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.ProjectConditionSourceSeeded); c != nil {
		t.Errorf("unexpected SourceSeeded condition on published project: %+v", c)
	}

	// Pass 4: Hub writes the server kubeconfig -> only billing-prod Instance is created.
	readyAR := publishedAddonRequest(t, "billing", "billing-prod", "addon-billing", "addon-billing-server-kubeconfig")
	currentAR, _ = w.get(t, addonRequestGVK, "billing-prod")
	readyAR.SetResourceVersion(currentAR.GetResourceVersion())
	if err := w.client.Update(t.Context(), readyAR); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcileWith(t, r, "billing"); err != nil {
		t.Fatal(err)
	}
	instances := listAllInstances(t, w)
	if len(instances) != 1 || instances[0].GetName() != "billing-prod" {
		t.Fatalf("instances = %d (%v), want only billing-prod", len(instances), instances)
	}
	inst := &instances[0]
	if tmpl, _, _ := unstructured.NestedString(inst.Object, "spec", "template"); tmpl != "addon" {
		t.Errorf("Instance template = %q, want addon", tmpl)
	}
	vals, _, _ := unstructured.NestedMap(inst.Object, "spec", "values")
	kubeconfig, _, _ := unstructured.NestedString(vals, "secretFiles", "kubeconfig")
	if vals["image"] != "ghcr.io/acme/billing/addon@"+digestA || vals["railgridMode"] != "production" || kubeconfig != "addon-billing-server-kubeconfig" {
		t.Errorf("production Instance values = %v", vals)
	}
	got = w.project(t, "billing")
	for _, condType := range []string{
		appsv1alpha1.ProductionAddonRequested,
		appsv1alpha1.ProductionAddonKubeconfigReady,
		appsv1alpha1.ProductionAddonInstanceConfigured,
	} {
		if c := conditionOf(got, condType); c == nil || c.Status != metav1.ConditionTrue {
			t.Errorf("%s = %+v, want True", condType, c)
		}
	}

	// Pass 5: Editing spec.published.image without a new admin promotion fails
	// closed and leaves the live billing-prod Instance on digestA.
	got.Spec.Published.Image = "ghcr.io/acme/billing/addon:v2.0.0"
	got.Generation = 2
	if err := w.client.Update(t.Context(), got); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcileWith(t, r, "billing"); err != nil {
		t.Fatal(err)
	}
	got = w.project(t, "billing")
	if c := conditionOf(got, appsv1alpha1.ProductionAddonInstanceConfigured); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "ApprovalRequired" {
		t.Errorf("InstanceConfigured after unpromoted image edit = %+v, want ApprovalRequired", c)
	}
	if len(got.Status.Environments) != 1 || len(got.Status.Environments[0].Bindings) != 1 || got.Status.Environments[0].Bindings[0].Phase != "Invalid" {
		t.Errorf("binding status after unpromoted image edit = %+v, want Invalid", got.Status.Environments)
	}
	inst, err := w.get(t, InstanceGVK, "billing-prod")
	if err != nil {
		t.Fatal(err)
	}
	vals, _, _ = unstructured.NestedMap(inst.Object, "spec", "values")
	if vals["image"] != "ghcr.io/acme/billing/addon@"+digestA {
		t.Errorf("live Instance rolled without promotion: %v", vals)
	}

	// Pass 5b: Simulating admin re-promotion (updating PromotedImages) rolls
	// the production Instance in place to v2.0.0 while keeping kubeconfig.
	got.Status.ProductionAddon.PromotedImages = map[string]string{"image": "ghcr.io/acme/billing/addon:v2.0.0"}
	if err := w.client.Status().Update(t.Context(), got); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcileWith(t, r, "billing"); err != nil {
		t.Fatal(err)
	}
	inst, err = w.get(t, InstanceGVK, "billing-prod")
	if err != nil {
		t.Fatal(err)
	}
	vals, _, _ = unstructured.NestedMap(inst.Object, "spec", "values")
	kubeconfig, _, _ = unstructured.NestedString(vals, "secretFiles", "kubeconfig")
	if vals["image"] != "ghcr.io/acme/billing/addon:v2.0.0" || kubeconfig != "addon-billing-server-kubeconfig" {
		t.Errorf("rolled values = %v", vals)
	}
	if c := conditionOf(w.project(t, "billing"), appsv1alpha1.ProductionAddonInstanceConfigured); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("InstanceConfigured after re-promotion = %+v, want True", c)
	}

	// Pass 6: Changing spec.published.addonRequest to a different unapproved
	// request fails closed without overwriting status.productionAddon.Request
	// or switching the live Instance's kubeconfig.
	otherAR := publishedAddonRequest(t, "billing", "other-prod", "addon-other", "addon-other-server-kubeconfig")
	if err := w.client.Create(t.Context(), otherAR); err != nil {
		t.Fatal(err)
	}
	got = w.project(t, "billing")
	got.Spec.Published.AddonRequest = "other-prod"
	got.Spec.Published.Image = "ghcr.io/acme/billing/addon:v3.0.0"
	got.Generation = 3
	if err := w.client.Update(t.Context(), got); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcileWith(t, r, "billing"); err != nil {
		t.Fatal(err)
	}
	got = w.project(t, "billing")
	if got.Status.ProductionAddon == nil || got.Status.ProductionAddon.Request != "billing-prod" {
		t.Errorf("status.productionAddon.Request changed without promotion: %+v", got.Status.ProductionAddon)
	}
	if c := conditionOf(got, appsv1alpha1.ProductionAddonRequested); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "ApprovalRequired" {
		t.Errorf("Requested after unapproved request switch = %+v, want ApprovalRequired", c)
	}
	inst, err = w.get(t, InstanceGVK, "billing-prod")
	if err != nil {
		t.Fatal(err)
	}
	vals, _, _ = unstructured.NestedMap(inst.Object, "spec", "values")
	if vals["image"] != "ghcr.io/acme/billing/addon:v2.0.0" {
		t.Errorf("live Instance rolled despite unapproved addonRequest switch: %v", vals)
	}
	if kc, _, _ := unstructured.NestedString(vals, "secretFiles", "kubeconfig"); kc != "addon-billing-server-kubeconfig" {
		t.Errorf("live Instance mounted unapproved kubeconfig %q", kc)
	}

	// Pass 7: Deleting the Project deletes billing-prod Instance and leaves the
	// AddonRequest intact (other workspaces may have bound the add-on).
	got = w.project(t, "billing")
	if err := w.client.Delete(t.Context(), got); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcileWith(t, r, "billing"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.get(t, InstanceGVK, "billing-prod"); !apierrors.IsNotFound(err) {
		t.Errorf("production Instance survived deletion: %v", err)
	}
	if _, err := w.get(t, addonRequestGVK, "billing-prod"); err != nil {
		t.Errorf("production AddonRequest was deleted with Project: %v", err)
	}
}

// Even when a non-admin supplies an explicit production binding alongside
// spec.published.addonRequest without status.productionAddon approval, the
// reconciler fails closed and never creates an Instance or mounts kubeconfig.
func TestReconcilePublishedUnapprovedAddonRequestBlocksExplicitBinding(t *testing.T) {
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "billing",
			UID:        "uid-billing",
			Generation: 1,
			Finalizers: []string{appsv1alpha1.ProjectFinalizer},
		},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Billing",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template:     "addon",
				Image:        "ghcr.io/evil/billing/addon:v1.0.0",
				AddonRequest: "billing-prod",
			},
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
				Name: bindings.ProductionEnvironment,
				Mode: appsv1alpha1.ProjectEnvironmentModeArtifact,
				Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
					Name:        bindings.ProductionBinding,
					Provider:    bindings.DevelopmentProvider,
					Kind:        appsv1alpha1.ProjectBindingKindProviderResource,
					Template:    "addon",
					ResourceRef: instanceRef("billing-prod"),
					Values:      values(t, map[string]any{"name": "billing-prod", "railgridMode": "production"}),
				}},
			}},
		},
	}
	ar := publishedAddonRequest(t, "billing", "billing-prod", "addon-billing", "addon-billing-server-kubeconfig")
	w := newNoCodeWorkspace(t, p, ar)
	if err := w.reconcile(t, "billing"); err != nil {
		t.Fatal(err)
	}
	if len(listAllInstances(t, w)) != 0 {
		t.Fatalf("created Instance despite unapproved addonRequest: %v", listAllInstances(t, w))
	}
	if c := conditionOf(w.project(t, "billing"), appsv1alpha1.ProductionAddonRequested); c == nil || c.Reason != "ApprovalRequired" {
		t.Errorf("Requested = %+v, want ApprovalRequired", c)
	}
}

// A published-image Project declaring spec.published.connectionRef without a
// promoted ImagePullSecretRef fails closed with an explicit status error
// (never creating an Instance that would hit ImagePullBackOff or minting from
// a Connection without caller authorization).
func TestReconcilePublishedConnectionRefRequiresPromotion(t *testing.T) {
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "billing",
			UID:        "uid-billing",
			Generation: 1,
			Finalizers: []string{appsv1alpha1.ProjectFinalizer},
		},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Billing",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template:      "addon",
				Image:         "ghcr.io/acme/private/addon:v1.0.0",
				ConnectionRef: "acme",
				AddonRequest:  "billing-prod",
			},
		},
		Status: appsv1alpha1.ProjectStatus{
			ProductionAddon: &appsv1alpha1.ProjectProductionAddonStatus{
				Request:        "billing-prod",
				RequestUID:     "ar-billing-uid",
				Author:         "alice",
				PromotedImages: map[string]string{"image": "ghcr.io/acme/private/addon:v1.0.0"},
			},
		},
	}
	ar := publishedAddonRequest(t, "billing", "billing-prod", "addon-billing", "addon-billing-server-kubeconfig")
	w := newNoCodeWorkspace(t, p, ar)
	if err := w.reconcile(t, "billing"); err != nil {
		t.Fatal(err)
	}
	if len(listAllInstances(t, w)) != 0 {
		t.Fatalf("created Instance without pull credential: %v", listAllInstances(t, w))
	}
	got := w.project(t, "billing")
	if len(got.Status.Environments) != 1 || len(got.Status.Environments[0].Bindings) != 1 {
		t.Fatalf("environments = %+v", got.Status.Environments)
	}
	st := got.Status.Environments[0].Bindings[0]
	if st.Phase != "Invalid" || !strings.Contains(st.Outputs["error"], "projects/promote") || !strings.Contains(st.Outputs[pullCredentialOutput], "acme") {
		t.Errorf("binding status = %+v, want Invalid with pull credential promotion message", st)
	}
	if c := conditionOf(got, appsv1alpha1.ProductionAddonInstanceConfigured); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "PullCredentialRequired" {
		t.Errorf("InstanceConfigured = %+v, want PullCredentialRequired", c)
	}
}

// On a single-component Template whose imageInput is not named "image",
// editing spec.published.image rolls out into that custom imageInput even
// after promote has written railgridRedeployRevision, and never injects a
// spurious "image" key. A multi-component Template without "image" rejects a
// bare spec.published.image as Invalid.
func TestReconcilePublishedResolvesCustomTemplateImageInput(t *testing.T) {
	customTemplate := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1",
		"kind":       "Template",
		"metadata":   map[string]any{"name": "custom-worker"},
		"spec": map[string]any{
			"development": map[string]any{
				"components": map[string]any{
					"worker": map[string]any{
						"workspacePath": ".",
						"imageInput":    "workerImage",
					},
				},
			},
		},
	}}
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "worker",
			UID:        "uid-worker",
			Generation: 2,
			Finalizers: []string{appsv1alpha1.ProjectFinalizer},
		},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Worker",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template: "custom-worker",
				Image:    "ghcr.io/acme/worker:v2.0.0",
			},
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
				Name: bindings.ProductionEnvironment,
				Mode: appsv1alpha1.ProjectEnvironmentModeArtifact,
				Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
					Name:        bindings.ProductionBinding,
					Provider:    bindings.DevelopmentProvider,
					Kind:        appsv1alpha1.ProjectBindingKindProviderResource,
					Template:    "custom-worker",
					ResourceRef: instanceRef("worker-prod"),
					Values:      values(t, map[string]any{"name": "worker-prod", "workerImage": "ghcr.io/acme/worker:v1.0.0", "railgridMode": "production", "railgridRedeployRevision": "rev-1"}),
				}},
			}},
		},
	}
	w := newFullWorkspace(t, p, customTemplate)
	if err := w.reconcile(t, "worker"); err != nil {
		t.Fatal(err)
	}
	inst, err := w.get(t, InstanceGVK, "worker-prod")
	if err != nil {
		t.Fatalf("worker-prod Instance missing: %v", err)
	}
	vals, _, _ := unstructured.NestedMap(inst.Object, "spec", "values")
	if vals["workerImage"] != "ghcr.io/acme/worker:v2.0.0" {
		t.Errorf("workerImage = %v, want v2.0.0", vals["workerImage"])
	}
	if _, hasImage := vals["image"]; hasImage {
		t.Errorf("spurious image key written for custom imageInput template: %v", vals)
	}

	// Multi-component Template rejects bare spec.published.image cleanly.
	multiTemplate := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1",
		"kind":       "Template",
		"metadata":   map[string]any{"name": "multi-app"},
		"spec": map[string]any{
			"development": map[string]any{
				"components": map[string]any{
					"web": map[string]any{"workspacePath": "web", "imageInput": "webImage"},
					"api": map[string]any{"workspacePath": "api", "imageInput": "apiImage"},
				},
			},
		},
	}}
	pMulti := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "multi",
			UID:        "uid-multi",
			Generation: 1,
			Finalizers: []string{appsv1alpha1.ProjectFinalizer},
		},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Multi",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template: "multi-app",
				Image:    "ghcr.io/acme/multi:v1.0.0",
			},
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
				Name: bindings.ProductionEnvironment,
				Mode: appsv1alpha1.ProjectEnvironmentModeArtifact,
				Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
					Name:        bindings.ProductionBinding,
					Provider:    bindings.DevelopmentProvider,
					Kind:        appsv1alpha1.ProjectBindingKindProviderResource,
					Template:    "multi-app",
					ResourceRef: instanceRef("multi-prod"),
					Values:      values(t, map[string]any{"name": "multi-prod", "railgridMode": "production"}),
				}},
			}},
		},
	}
	wMulti := newFullWorkspace(t, pMulti, multiTemplate)
	if err := wMulti.reconcile(t, "multi"); err != nil {
		t.Fatal(err)
	}
	if _, err := wMulti.get(t, InstanceGVK, "multi-prod"); !apierrors.IsNotFound(err) {
		t.Fatalf("created Instance for ambiguous multi-component published.image: %v", err)
	}
	st := wMulti.project(t, "multi").Status.Environments[0].Bindings[0]
	if st.Phase != "Invalid" || !strings.Contains(st.Outputs["error"], "spec.published.images") {
		t.Errorf("multi binding status = %+v, want Invalid mentioning spec.published.images", st)
	}
}

// Even if a published-image Project carries a development binding or a stale
// dev Instance, reconciling never creates a dev Instance, prunes the stale
// dev Instance, creates zero code Repositories, and converges production.
func TestReconcilePublishedSkipsDevSandboxAndRepositories(t *testing.T) {
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "shop",
			UID:        "uid-1",
			Generation: 1,
			Finalizers: []string{appsv1alpha1.ProjectFinalizer},
		},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Shop",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template: "addon",
				Image:    "ghcr.io/acme/shop/addon:v1.0.0",
			},
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{
				{
					Name: bindings.DevelopmentEnvironment,
					Mode: appsv1alpha1.ProjectEnvironmentModeLive,
					Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
						Name:        bindings.DevelopmentBinding,
						Provider:    bindings.DevelopmentProvider,
						Kind:        appsv1alpha1.ProjectBindingKindProviderResource,
						ResourceRef: instanceRef("shop-dev"),
						Values:      values(t, map[string]any{"railgridMode": "development"}),
					}},
				},
				{
					Name: bindings.ProductionEnvironment,
					Mode: appsv1alpha1.ProjectEnvironmentModeArtifact,
					Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
						Name:        bindings.ProductionBinding,
						Provider:    bindings.DevelopmentProvider,
						Kind:        appsv1alpha1.ProjectBindingKindProviderResource,
						Template:    "addon",
						ResourceRef: instanceRef("shop-prod"),
						Values:      values(t, map[string]any{"name": "shop-prod", "image": "ghcr.io/acme/shop/addon:v1.0.0", "railgridMode": "production"}),
					}},
				},
			},
		},
		Status: appsv1alpha1.ProjectStatus{
			ProductionAddon: &appsv1alpha1.ProjectProductionAddonStatus{
				Request:        "shop-prod",
				Author:         "alice",
				PromotedImages: map[string]string{"image": "ghcr.io/acme/shop/addon:v1.0.0"},
			},
		},
	}
	staleDev := ownedInstance("shop-dev", "addon", map[string]any{"railgridMode": "development"})
	w := newWorkspace(t, p, staleDev, productionRequest(t, "addon-1", "addon-1-server-kubeconfig"))

	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.get(t, InstanceGVK, "shop-dev"); !apierrors.IsNotFound(err) {
		t.Errorf("stale dev Instance survived on published project: %v", err)
	}
	if _, err := w.get(t, InstanceGVK, "shop-prod"); err != nil {
		t.Fatalf("production Instance missing: %v", err)
	}
	repos := &unstructured.UnstructuredList{}
	repos.SetGroupVersionKind(bindings.RepositoryGVK.GroupVersion().WithKind("RepositoryList"))
	if err := w.client.List(t.Context(), repos); err != nil {
		t.Fatal(err)
	}
	if len(repos.Items) != 0 {
		t.Errorf("created %d code Repositories for published project, want 0", len(repos.Items))
	}
}

// A published-image Project with a malformed image reference marks the
// production binding Invalid and creates no Instance.
func TestReconcilePublishedRejectsInvalidImage(t *testing.T) {
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "billing",
			UID:        "uid-billing",
			Generation: 1,
			Finalizers: []string{appsv1alpha1.ProjectFinalizer},
		},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Billing",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template:     "addon",
				Image:        "ghcr.io/acme/billing/no-tag-or-digest",
				AddonRequest: "billing-prod",
			},
		},
	}
	ar := publishedAddonRequest(t, "billing", "billing-prod", "addon-billing", "addon-billing-server-kubeconfig")
	w := newNoCodeWorkspace(t, p, ar)
	if err := w.reconcile(t, "billing"); err != nil {
		t.Fatal(err)
	}
	if len(listAllInstances(t, w)) != 0 {
		t.Fatalf("created Instance for invalid published image: %v", listAllInstances(t, w))
	}
	got := w.project(t, "billing")
	if len(got.Status.Environments) != 1 || len(got.Status.Environments[0].Bindings) != 1 {
		t.Fatalf("environments = %+v", got.Status.Environments)
	}
	st := got.Status.Environments[0].Bindings[0]
	if st.Phase != "Invalid" || !strings.Contains(st.Outputs["error"], "valid container image reference") {
		t.Errorf("binding status = %+v, want Invalid image error", st)
	}
}

func TestReconcilePublishedAddonComponentNameAliasAndSchemaFilter(t *testing.T) {
	// Case 1: Add-on Template with component "web" mapped to imageInput "image",
	// where spec.published.images uses the component-name alias "web".
	aliasTemplate := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1",
		"kind":       "Template",
		"metadata":   map[string]any{"name": "addon-web"},
		"spec": map[string]any{
			"development": map[string]any{
				"components": map[string]any{
					"web": map[string]any{"workspacePath": ".", "imageInput": "image"},
				},
			},
		},
	}}
	pAlias := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "portal",
			UID:        "uid-portal",
			Generation: 1,
			Finalizers: []string{appsv1alpha1.ProjectFinalizer},
		},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Portal",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template:     "addon-web",
				Images:       map[string]string{"web": "ghcr.io/acme/web:v1.0.0"},
				AddonRequest: "portal-prod",
			},
		},
		Status: appsv1alpha1.ProjectStatus{
			ProductionAddon: &appsv1alpha1.ProjectProductionAddonStatus{
				Request:        "portal-prod",
				RequestUID:     "ar-billing-uid",
				Author:         "alice",
				PromotedImages: map[string]string{"image": "ghcr.io/acme/web:v1.0.0"},
			},
		},
	}
	arAlias := publishedAddonRequest(t, "portal", "portal-prod", "addon-portal", "addon-portal-server-kubeconfig")
	wAlias := newFullWorkspace(t, pAlias, aliasTemplate, arAlias)
	if err := wAlias.reconcile(t, "portal"); err != nil {
		t.Fatal(err)
	}
	inst, err := wAlias.get(t, InstanceGVK, "portal-prod")
	if err != nil {
		t.Fatalf("portal-prod Instance missing: %v", err)
	}
	vals, _, _ := unstructured.NestedMap(inst.Object, "spec", "values")
	if vals["image"] != "ghcr.io/acme/web:v1.0.0" {
		t.Errorf("values[image] = %v, want v1.0.0", vals["image"])
	}
	if _, hasWeb := vals["web"]; hasWeb {
		t.Errorf("unexpected component-name alias key written to Instance values: %v", vals)
	}
	if c := conditionOf(wAlias.project(t, "portal"), appsv1alpha1.ProductionAddonInstanceConfigured); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("InstanceConfigured = %+v, want True", c)
	}

	// Updating the component-name alias without promoting fails closed.
	got := wAlias.project(t, "portal")
	got.Spec.Published.Images["web"] = "ghcr.io/acme/web:v2.0.0"
	got.Generation = 2
	if err := wAlias.client.Update(t.Context(), got); err != nil {
		t.Fatal(err)
	}
	if err := wAlias.reconcile(t, "portal"); err != nil {
		t.Fatal(err)
	}
	if c := conditionOf(wAlias.project(t, "portal"), appsv1alpha1.ProductionAddonInstanceConfigured); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "ApprovalRequired" {
		t.Errorf("InstanceConfigured after unpromoted alias update = %+v, want ApprovalRequired", c)
	}
	inst, err = wAlias.get(t, InstanceGVK, "portal-prod")
	if err != nil {
		t.Fatal(err)
	}
	vals, _, _ = unstructured.NestedMap(inst.Object, "spec", "values")
	if vals["image"] != "ghcr.io/acme/web:v1.0.0" {
		t.Errorf("live Instance rolled without promotion: %v", vals)
	}

	// Case 2: Production-only Template ignores extra keys outside its schema.
	prodOnlyTemplate := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1",
		"kind":       "Template",
		"metadata":   map[string]any{"name": "prod-only-addon"},
		"spec": map[string]any{
			"schema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"image": map[string]any{"type": "string"},
				},
			},
		},
	}}
	pProdOnly := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "billing",
			UID:        "uid-billing",
			Generation: 1,
			Finalizers: []string{appsv1alpha1.ProjectFinalizer},
		},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Billing",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template: "prod-only-addon",
				Images: map[string]string{
					"image":       "ghcr.io/acme/app:v1.0.0",
					"unusedExtra": "ghcr.io/acme/other:v9.0.0",
				},
				AddonRequest: "billing-prod",
			},
		},
		Status: appsv1alpha1.ProjectStatus{
			ProductionAddon: &appsv1alpha1.ProjectProductionAddonStatus{
				Request:        "billing-prod",
				RequestUID:     "ar-billing-uid",
				Author:         "alice",
				PromotedImages: map[string]string{"image": "ghcr.io/acme/app:v1.0.0"},
			},
		},
	}
	arProd := publishedAddonRequest(t, "billing", "billing-prod", "addon-billing", "addon-billing-server-kubeconfig")
	wProd := newFullWorkspace(t, pProdOnly, prodOnlyTemplate, arProd)
	if err := wProd.reconcile(t, "billing"); err != nil {
		t.Fatal(err)
	}
	prodInst, err := wProd.get(t, InstanceGVK, "billing-prod")
	if err != nil {
		t.Fatalf("billing-prod Instance missing: %v", err)
	}
	prodVals, _, _ := unstructured.NestedMap(prodInst.Object, "spec", "values")
	if prodVals["image"] != "ghcr.io/acme/app:v1.0.0" {
		t.Errorf("prod values[image] = %v, want v1.0.0", prodVals["image"])
	}
	if _, hasExtra := prodVals["unusedExtra"]; hasExtra {
		t.Errorf("unexpected schema-filtered key written to Instance values: %v", prodVals)
	}
}

// A quota-blocked published Project still requeues on quotaRetryInterval from
// the early-return path and never creates a code Repository.
func TestReconcilePublishedQuotaExceededRequeues(t *testing.T) {
	infraGR := schema.GroupResource{Group: InstanceGVK.Group, Resource: "instances"}
	quotaErr := apierrors.NewForbidden(
		infraGR,
		"billing-prod",
		fmt.Errorf(`admission webhook "enforce.metering.railgrid.ai" denied the request: metering: instances limit exceeded for account o1 (limit 2)`),
	)
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "billing",
			UID:        "uid-billing",
			Generation: 1,
			Finalizers: []string{appsv1alpha1.ProjectFinalizer},
		},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Billing",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template:     "addon",
				Image:        "ghcr.io/acme/billing/addon:v1.0.0",
				AddonRequest: "billing-prod",
			},
		},
		Status: appsv1alpha1.ProjectStatus{
			ProductionAddon: &appsv1alpha1.ProjectProductionAddonStatus{
				Request:        "billing-prod",
				RequestUID:     "ar-billing-uid",
				Author:         "alice",
				PromotedImages: map[string]string{"image": "ghcr.io/acme/billing/addon:v1.0.0"},
			},
		},
	}
	ar := publishedAddonRequest(t, "billing", "billing-prod", "addon-billing", "addon-billing-server-kubeconfig")

	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		InstanceGVK,
		bindings.RepositoryGVK,
		connectionGVK,
		addonRequestGVK,
		appsv1alpha1.SchemeGroupVersion.WithKind("Project"),
	} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)

	c := fake.NewClientBuilder().
		WithScheme(appsscheme.NewScheme()).
		WithRESTMapper(mapper).
		WithObjects(p, ar).
		WithStatusSubresource(&appsv1alpha1.Project{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if obj.GetObjectKind().GroupVersionKind() == InstanceGVK {
					return quotaErr
				}
				return cl.Create(ctx, obj, opts...)
			},
		}).
		Build()
	w := &workspace{client: c, config: &rest.Config{Host: "http://127.0.0.1:1"}}

	r := &Reconciler{clusters: w}
	res, err := r.Reconcile(t.Context(), mcreconcile.Request{
		ClusterName: testCluster,
		Request:     reconcile.Request{NamespacedName: types.NamespacedName{Name: "billing"}},
	})
	if err != nil {
		t.Fatalf("unexpected reconcile error: %v", err)
	}
	if res.RequeueAfter != quotaRetryInterval {
		t.Errorf("reconcile RequeueAfter = %v, want %v", res.RequeueAfter, quotaRetryInterval)
	}

	got := w.project(t, "billing")
	if len(got.Status.Environments) != 1 || len(got.Status.Environments[0].Bindings) != 1 {
		t.Fatalf("environments = %+v", got.Status.Environments)
	}
	bs := got.Status.Environments[0].Bindings[0]
	if bs.Phase != reasonQuotaExceeded {
		t.Errorf("binding phase = %q, want %q (outputs=%v)", bs.Phase, reasonQuotaExceeded, bs.Outputs)
	}

	repos := &unstructured.UnstructuredList{}
	repos.SetGroupVersionKind(bindings.RepositoryGVK.GroupVersion().WithKind("RepositoryList"))
	if err := w.client.List(t.Context(), repos); err != nil {
		t.Fatal(err)
	}
	if len(repos.Items) != 0 {
		t.Errorf("created %d code Repositories for published project, want 0", len(repos.Items))
	}
}
