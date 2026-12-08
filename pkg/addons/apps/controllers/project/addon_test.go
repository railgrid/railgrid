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
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
)

// promotedAddon is an add-on project after its first promotion: a
// production binding on a built digest, and the production add-on recorded.
func promotedAddon(t *testing.T) *appsv1alpha1.Project {
	p := newProject(t)
	p.Spec.Template.Name = "addon"
	p.Spec.Repository = nil
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Environments = append(p.Spec.Environments, appsv1alpha1.ProjectEnvironmentSpec{
		Name: bindings.ProductionEnvironment,
		Mode: appsv1alpha1.ProjectEnvironmentModeArtifact,
		Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
			Name: bindings.ProductionBinding, Provider: bindings.DevelopmentProvider,
			Kind: appsv1alpha1.ProjectBindingKindProviderResource, ResourceRef: instanceRef("shop-prod"),
			Values: values(t, map[string]any{"name": "shop-prod", "image": "ghcr.io/acme/shop/addon@sha256:aaa", "railgridMode": "production"}),
		}},
	})
	p.Status.ProductionAddon = &appsv1alpha1.ProjectProductionAddonStatus{Request: "shop-prod", Author: "alice"}
	return p
}

// productionRequest is the project's production AddonRequest as the hub left
// it: named addon, and its kubeconfig written to secret when set.
func productionRequest(t *testing.T, addon, secret string) *unstructured.Unstructured {
	t.Helper()
	obj, err := addonrequests.New("shop-prod", "Shop", "alice", addonrequests.StageProduction, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	labels := obj.GetLabels()
	labels[bindings.ProjectLabel] = "shop"
	obj.SetLabels(labels)
	obj.SetUID("ar-uid")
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

func conditionOf(p *appsv1alpha1.Project, condition string) *metav1.Condition {
	if p.Status.ProductionAddon == nil {
		return nil
	}
	return apimeta.FindStatusCondition(p.Status.ProductionAddon.Conditions, condition)
}

// The production Instance waits for the hub's kubeconfig: it is not made
// while the request has none, and the project says which step it waits at.
// Once the hub has written it, the Instance is made with it, on the
// promoted digest.
func TestReconcileWaitsForTheProductionAddon(t *testing.T) {
	w := newWorkspace(t, promotedAddon(t), productionRequest(t, "addon-1", ""))
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.get(t, InstanceGVK, "shop-prod"); !apierrors.IsNotFound(err) {
		t.Fatalf("a production Instance before the kubeconfig: %v", err)
	}
	if _, err := w.get(t, InstanceGVK, "shop-dev"); err != nil {
		t.Errorf("the development Instance waited too: %v", err)
	}
	p := w.project(t, "shop")
	if c := conditionOf(p, appsv1alpha1.ProductionAddonRequested); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("Requested %+v", c)
	}
	if c := conditionOf(p, appsv1alpha1.ProductionAddonKubeconfigReady); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "WaitingForHub" {
		t.Errorf("KubeconfigReady %+v", c)
	}
	if c := conditionOf(p, appsv1alpha1.ProductionAddonInstanceConfigured); c == nil || c.Status != metav1.ConditionFalse {
		t.Errorf("InstanceConfigured %+v", c)
	}
	if p.Status.ProductionAddon.Addon != "addon-1" || p.Status.ProductionAddon.RequestUID != "ar-uid" {
		t.Errorf("mirrored %+v", p.Status.ProductionAddon)
	}

	// The hub wrote it.
	ar := productionRequest(t, "addon-1", "addon-1-server-kubeconfig")
	current, _ := w.get(t, addonRequestGVK, "shop-prod")
	ar.SetResourceVersion(current.GetResourceVersion())
	if err := w.client.Update(t.Context(), ar); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	inst, err := w.get(t, InstanceGVK, "shop-prod")
	if err != nil {
		t.Fatalf("the production Instance: %v", err)
	}
	got, _, _ := unstructured.NestedMap(inst.Object, "spec", "values")
	kubeconfig, _, _ := unstructured.NestedString(got, "secretFiles", "kubeconfig")
	if kubeconfig != "addon-1-server-kubeconfig" || got["image"] != "ghcr.io/acme/shop/addon@sha256:aaa" || got["railgridMode"] != "production" {
		t.Errorf("production values %v", got)
	}
	p = w.project(t, "shop")
	for _, condition := range []string{appsv1alpha1.ProductionAddonRequested, appsv1alpha1.ProductionAddonKubeconfigReady, appsv1alpha1.ProductionAddonInstanceConfigured} {
		if c := conditionOf(p, condition); c == nil || c.Status != metav1.ConditionTrue {
			t.Errorf("%s %+v", condition, c)
		}
	}
	if p.Status.ProductionAddon.KubeconfigSecret != "addon-1-server-kubeconfig" {
		t.Errorf("mirrored %+v", p.Status.ProductionAddon)
	}

	// The promotion of a new commit rolls the same Instance, keeping the
	// kubeconfig.
	p.Spec.Environments[1].Bindings[0].Values = values(t, map[string]any{"name": "shop-prod", "image": "ghcr.io/acme/shop/addon@sha256:bbb", "railgridMode": "production"})
	if err := w.client.Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	inst, _ = w.get(t, InstanceGVK, "shop-prod")
	got, _, _ = unstructured.NestedMap(inst.Object, "spec", "values")
	kubeconfig, _, _ = unstructured.NestedString(got, "secretFiles", "kubeconfig")
	if got["image"] != "ghcr.io/acme/shop/addon@sha256:bbb" || kubeconfig != "addon-1-server-kubeconfig" {
		t.Errorf("rolled values %v", got)
	}
}

// A request the hub refused, or one that is gone, is said so, and the
// production Instance is not made.
func TestReconcileReportsAProductionAddonItCannotUse(t *testing.T) {
	failed := productionRequest(t, "", "")
	_ = unstructured.SetNestedField(failed.Object, extensionsv1alpha1.AddonRequestPhaseFailed, "status", "phase")
	_ = unstructured.SetNestedField(failed.Object, "The organization has reached its add-on limit.", "status", "message")
	for name, objects := range map[string][]*unstructured.Unstructured{"failed": {failed}, "gone": nil} {
		t.Run(name, func(t *testing.T) {
			w := newWorkspace(t, promotedAddon(t))
			for _, obj := range objects {
				if err := w.client.Create(t.Context(), obj); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.reconcile(t, "shop"); err != nil {
				t.Fatal(err)
			}
			if _, err := w.get(t, InstanceGVK, "shop-prod"); !apierrors.IsNotFound(err) {
				t.Errorf("a production Instance without an add-on: %v", err)
			}
			c := conditionOf(w.project(t, "shop"), appsv1alpha1.ProductionAddonRequested)
			if c == nil || c.Status != metav1.ConditionFalse || c.Message == "" {
				t.Errorf("Requested %+v", c)
			}
		})
	}
}

// An AddonRequest wakes the project it is labelled for.
func TestAddonRequestWakesItsProject(t *testing.T) {
	got := projectOfInstance(t.Context(), productionRequest(t, "", ""))
	if len(got) != 1 || got[0] != (reconcile.Request{NamespacedName: types.NamespacedName{Name: "shop"}}) {
		t.Errorf("requests %v", got)
	}
}

// Deleting the project deletes its production Instance and leaves its
// production add-on: other workspaces may have bound it.
func TestFinalizeLeavesTheProductionAddon(t *testing.T) {
	p := promotedAddon(t)
	now := metav1.Now()
	p.DeletionTimestamp = &now
	w := newWorkspace(t, p, productionRequest(t, "addon-1", "addon-1-server-kubeconfig"), ownedInstance("shop-prod", "addon", nil))
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.get(t, InstanceGVK, "shop-prod"); !apierrors.IsNotFound(err) {
		t.Errorf("the production Instance after the teardown: %v", err)
	}
	if _, err := w.get(t, addonRequestGVK, "shop-prod"); err != nil {
		t.Errorf("the production add-on went with the project: %v", err)
	}
}
