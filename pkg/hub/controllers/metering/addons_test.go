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

package metering

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

const meteringPath = "root:railgrid:system:services:metering"

func addonWorkspace(objects ...runtime.Object) dynamic.Interface {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvrAPIBindings: "APIBindingList"}, objects...)
}

func meteringWorkspace(objects ...runtime.Object) dynamic.Interface {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvrConfigMaps: "ConfigMapList"}, objects...)
}

func systemWorkspace(name string) *managementv1alpha1.SystemWorkspace {
	return &managementv1alpha1.SystemWorkspace{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

func newAddonBindings(t *testing.T, metering dynamic.Interface, addons map[string]dynamic.Interface, management ...client.Object) *addonBindings {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := managementv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return &addonBindings{
		client:   fake.NewClientBuilder().WithScheme(scheme).WithObjects(management...).Build(),
		metering: metering,
		addons:   addons,
	}
}

func reconcileAddons(t *testing.T, r *addonBindings) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: kcp.MeteringServiceName}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	return res
}

func exportOf(t *testing.T, binding *unstructured.Unstructured) (path, name string) {
	t.Helper()
	path, _, _ = unstructured.NestedString(binding.Object, "spec", "reference", "export", "path")
	name, _, _ = unstructured.NestedString(binding.Object, "spec", "reference", "export", "name")
	return path, name
}

func TestAddonsAreBoundOnceMeteringIsInstalled(t *testing.T) {
	addons := map[string]dynamic.Interface{"edges": addonWorkspace(), "code": addonWorkspace()}
	r := newAddonBindings(t, meteringWorkspace(endpoints()), addons, systemWorkspace(kcp.MeteringServiceName))
	if res := reconcileAddons(t, r); res != (ctrl.Result{}) {
		t.Fatalf("result = %+v, want none: nothing is left to wait for", res)
	}
	for name, workspace := range addons {
		binding := get(t, workspace, gvrAPIBindings, AddonBindingName)
		if binding == nil {
			t.Fatalf("add-on %s was not bound", name)
		}
		if path, export := exportOf(t, binding); path != meteringPath || export != AddonBindingName {
			t.Errorf("add-on %s is bound to %s:%s", name, path, export)
		}
		if binding.GetLabels()[LabelManagedBy] != FieldManager {
			t.Errorf("add-on %s: labels = %v", name, binding.GetLabels())
		}
	}
	// Again, with the bindings there: nothing changes.
	before := get(t, addons["edges"], gvrAPIBindings, AddonBindingName).GetResourceVersion()
	reconcileAddons(t, r)
	if after := get(t, addons["edges"], gvrAPIBindings, AddonBindingName).GetResourceVersion(); after != before {
		t.Errorf("an existing binding was written again: %s -> %s", before, after)
	}
}

func TestAddonsWaitForMetering(t *testing.T) {
	edges := addonWorkspace()
	// The SystemWorkspace is asked for; metering's init has not run.
	r := newAddonBindings(t, meteringWorkspace(), map[string]dynamic.Interface{"edges": edges}, systemWorkspace(kcp.MeteringServiceName))
	if res := reconcileAddons(t, r); res.RequeueAfter != notInstalledRetry {
		t.Fatalf("RequeueAfter = %v, want %v", res.RequeueAfter, notInstalledRetry)
	}
	if get(t, edges, gvrAPIBindings, AddonBindingName) != nil {
		t.Fatal("an add-on was bound without metering installed")
	}
}

func TestNoSystemWorkspaceBindsNothing(t *testing.T) {
	edges := addonWorkspace()
	deleting := systemWorkspace(kcp.MeteringServiceName)
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	deleting.Finalizers = []string{managementv1alpha1.SystemWorkspaceFinalizer}
	for name, management := range map[string][]client.Object{
		"none":     nil,
		"deleting": {deleting},
	} {
		// Its endpoints are still there: what is asked for decides.
		r := newAddonBindings(t, meteringWorkspace(endpoints()), map[string]dynamic.Interface{"edges": edges}, management...)
		if res := reconcileAddons(t, r); res != (ctrl.Result{}) {
			t.Errorf("%s: result = %+v, want none", name, res)
		}
		if get(t, edges, gvrAPIBindings, AddonBindingName) != nil {
			t.Errorf("%s: an add-on was bound", name)
		}
	}
}

func TestForeignBindingIsLeftAlone(t *testing.T) {
	foreign := addonBinding()
	_ = unstructured.SetNestedField(foreign.Object, "root:elsewhere", "spec", "reference", "export", "path")
	foreign.SetLabels(nil)
	edges := addonWorkspace(foreign)
	r := newAddonBindings(t, meteringWorkspace(endpoints()), map[string]dynamic.Interface{"edges": edges}, systemWorkspace(kcp.MeteringServiceName))
	reconcileAddons(t, r)
	binding := get(t, edges, gvrAPIBindings, AddonBindingName)
	if path, _ := exportOf(t, binding); path != "root:elsewhere" || binding.GetLabels()[LabelManagedBy] != "" {
		t.Errorf("a binding that is not the hub's was rewritten: %v", binding.Object)
	}
}
