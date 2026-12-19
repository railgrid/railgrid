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

package studio

import (
	"context"
	"fmt"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/backend"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
)

const testCluster = "ws1"

type workspace struct{ client client.Client }

func newWorkspace(objects ...client.Object) *workspace {
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{instanceGVK, modelGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Studio")} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	return &workspace{client: fake.NewClientBuilder().
		WithScheme(appsscheme.NewScheme()).
		WithRESTMapper(mapper).
		WithObjects(objects...).
		WithStatusSubresource(&appsv1alpha1.Studio{}).
		Build()}
}

func (w *workspace) GetCluster(_ context.Context, name multicluster.ClusterName) (cluster.Cluster, error) {
	if name != testCluster {
		return nil, fmt.Errorf("workspace %s has not bound the add-on", name)
	}
	return engaged{client: w.client}, nil
}

type engaged struct {
	cluster.Cluster
	client client.Client
}

func (e engaged) GetClient() client.Client { return e.client }

func (w *workspace) reconcile(t *testing.T) {
	t.Helper()
	w.reconcileWith(t, backend.Backends{})
}

func (w *workspace) reconcileWith(t *testing.T, backends backend.Backends) {
	t.Helper()
	r := &Reconciler{clusters: w, Backends: backends}
	if _, err := r.Reconcile(t.Context(), mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: appsv1alpha1.StudioName}}}); err != nil {
		t.Fatal(err)
	}
}

func (w *workspace) instance(t *testing.T, name string) (*unstructured.Unstructured, error) {
	t.Helper()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(instanceGVK)
	return obj, w.client.Get(t.Context(), types.NamespacedName{Name: name}, obj)
}

func (w *workspace) studio(t *testing.T) *appsv1alpha1.Studio {
	t.Helper()
	st := &appsv1alpha1.Studio{}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: appsv1alpha1.StudioName}, st); err != nil {
		t.Fatal(err)
	}
	return st
}

func newStudio(spec appsv1alpha1.StudioSpec) *appsv1alpha1.Studio {
	return &appsv1alpha1.Studio{
		ObjectMeta: metav1.ObjectMeta{Name: appsv1alpha1.StudioName, UID: "studio-uid", Finalizers: []string{appsv1alpha1.StudioFinalizer}},
		Spec:       spec,
	}
}

// Both services are on by default: each gets its Instance, owned by the
// Studio, and is Pending until it is Ready.
func TestReconcileProvisionsTheSharedServices(t *testing.T) {
	w := newWorkspace(newStudio(appsv1alpha1.StudioSpec{Browser: appsv1alpha1.StudioService{Size: "medium"}}))
	w.reconcile(t)
	for name, want := range map[string][2]string{
		appsv1alpha1.SearchInstanceName:  {"searxng", "small"},
		appsv1alpha1.BrowserInstanceName: {"browser", "medium"},
	} {
		inst, err := w.instance(t, name)
		if err != nil {
			t.Fatalf("Instance %s: %v", name, err)
		}
		template, _, _ := unstructured.NestedString(inst.Object, "spec", "template")
		size, _, _ := unstructured.NestedString(inst.Object, "spec", "values", "size")
		if template != want[0] || size != want[1] || inst.GetLabels()[StudioLabel] != appsv1alpha1.StudioName {
			t.Errorf("Instance %s: template %q size %q labels %v", name, template, size, inst.GetLabels())
		}
		if owners := inst.GetOwnerReferences(); len(owners) != 1 || owners[0].UID != "studio-uid" {
			t.Errorf("Instance %s owners %v", name, owners)
		}
	}
	st := w.studio(t)
	if st.Status.Phase != appsv1alpha1.StudioServicePending || st.Status.Search == nil || st.Status.Search.Phase != appsv1alpha1.StudioServicePending {
		t.Errorf("status %+v", st.Status)
	}

	// Ready Instances make a Ready Studio.
	for _, name := range []string{appsv1alpha1.SearchInstanceName, appsv1alpha1.BrowserInstanceName} {
		inst, _ := w.instance(t, name)
		_ = unstructured.SetNestedField(inst.Object, "Ready", "status", "phase")
		if err := w.client.Update(t.Context(), inst); err != nil {
			t.Fatal(err)
		}
	}
	w.reconcile(t)
	if st := w.studio(t); st.Status.Phase != appsv1alpha1.StudioServiceReady || st.Status.Browser.Phase != appsv1alpha1.StudioServiceReady {
		t.Errorf("status %+v", st.Status)
	}
}

// studioInstance is a service's Instance as the Studio created it.
func studioInstance(name, template, size string) *unstructured.Unstructured {
	controller := true
	inst := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1", "kind": "Instance",
		"metadata": map[string]any{"name": name, "labels": map[string]any{StudioLabel: appsv1alpha1.StudioName}},
		"spec":     map[string]any{"template": template, "values": map[string]any{"name": name, "size": size, "computed": "kept"}},
	}}
	inst.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: appsv1alpha1.SchemeGroupVersion.String(), Kind: "Studio", Name: appsv1alpha1.StudioName, UID: "studio-uid", Controller: &controller}})
	return inst
}

// A size changed in the spec, or a hand edit, is converged on the Instance
// the Studio owns; what infrastructure computed is kept.
func TestReconcileConvergesAServiceInstance(t *testing.T) {
	w := newWorkspace(newStudio(appsv1alpha1.StudioSpec{Search: appsv1alpha1.StudioService{Size: "large"}}),
		studioInstance(appsv1alpha1.SearchInstanceName, "searxng", "small"))
	w.reconcile(t)
	inst, err := w.instance(t, appsv1alpha1.SearchInstanceName)
	if err != nil {
		t.Fatal(err)
	}
	values, _, _ := unstructured.NestedMap(inst.Object, "spec", "values")
	if values["size"] != "large" || values["computed"] != "kept" {
		t.Errorf("values %v", values)
	}
}

// An Instance of a service's name that is not the Studio's is reported,
// never adopted, changed or deleted.
func TestReconcileLeavesAForeignInstanceAlone(t *testing.T) {
	foreign := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1", "kind": "Instance",
		"metadata": map[string]any{"name": appsv1alpha1.SearchInstanceName},
		"spec":     map[string]any{"template": "mine", "values": map[string]any{"size": "tiny"}},
	}}
	w := newWorkspace(newStudio(appsv1alpha1.StudioSpec{}), foreign)
	w.reconcile(t)
	inst, err := w.instance(t, appsv1alpha1.SearchInstanceName)
	if err != nil {
		t.Fatal(err)
	}
	if template, _, _ := unstructured.NestedString(inst.Object, "spec", "template"); template != "mine" || len(inst.GetOwnerReferences()) != 0 {
		t.Errorf("the foreign Instance was taken over: %v", inst.Object)
	}
	if st := w.studio(t); st.Status.Search == nil || st.Status.Search.Phase != appsv1alpha1.StudioServicePending {
		t.Errorf("search status %+v", st.Status.Search)
	}

	// Disabling the service or deleting the Studio leaves it too.
	st := w.studio(t)
	st.Spec.Search.Disabled = true
	if err := w.client.Update(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	w.reconcile(t)
	if _, err := w.instance(t, appsv1alpha1.SearchInstanceName); err != nil {
		t.Errorf("a disabled service deleted an Instance that is not the Studio's: %v", err)
	}
}

// A service turned off has no Instance.
func TestReconcileDisablesAService(t *testing.T) {
	search := studioInstance(appsv1alpha1.SearchInstanceName, "searxng", "small")
	w := newWorkspace(newStudio(appsv1alpha1.StudioSpec{Search: appsv1alpha1.StudioService{Disabled: true}}), search)
	w.reconcile(t)
	if _, err := w.instance(t, appsv1alpha1.SearchInstanceName); !apierrors.IsNotFound(err) {
		t.Errorf("the search Instance of a disabled service: %v", err)
	}
	if st := w.studio(t); st.Status.Search.Phase != appsv1alpha1.StudioServiceDisabled {
		t.Errorf("search status %+v", st.Status.Search)
	}
}

// A service the operator provides needs no Instance: the Studio runs none,
// deletes the one it ran before, and reports the service Ready. The other
// service is not affected, and turning a provided one off still does.
func TestReconcileProvidedBrowser(t *testing.T) {
	provided, err := backend.Provided(backend.EnvBrowserURL, backend.EnvBrowserToken, "http://browser.example:8931/mcp", "")
	if err != nil {
		t.Fatal(err)
	}
	backends := backend.Backends{Browser: provided}
	old := studioInstance(appsv1alpha1.BrowserInstanceName, "browser", "small")
	w := newWorkspace(newStudio(appsv1alpha1.StudioSpec{}), old)
	w.reconcileWith(t, backends)
	if _, err := w.instance(t, appsv1alpha1.BrowserInstanceName); !apierrors.IsNotFound(err) {
		t.Errorf("the browser Instance of a provided browser: %v", err)
	}
	if _, err := w.instance(t, appsv1alpha1.SearchInstanceName); err != nil {
		t.Errorf("the search Instance: %v", err)
	}
	st := w.studio(t)
	if got := st.Status.Browser; got == nil || got.Phase != appsv1alpha1.StudioServiceReady || got.Instance != "" {
		t.Errorf("browser status %+v", got)
	}

	st.Spec.Browser.Disabled = true
	if err := w.client.Update(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	w.reconcileWith(t, backends)
	if got := w.studio(t).Status.Browser; got.Phase != appsv1alpha1.StudioServiceDisabled {
		t.Errorf("browser status of a disabled service %+v", got)
	}
}

// With both services provided the Studio creates nothing through the
// infrastructure add-on, and is Ready.
func TestReconcileProvidedServices(t *testing.T) {
	search, err := backend.Provided(backend.EnvSearchURL, backend.EnvSearchToken, "http://search.example:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	browser, err := backend.Provided(backend.EnvBrowserURL, backend.EnvBrowserToken, "http://browser.example:8931/mcp", "")
	if err != nil {
		t.Fatal(err)
	}
	w := newWorkspace(newStudio(appsv1alpha1.StudioSpec{}), studioInstance(appsv1alpha1.SearchInstanceName, "searxng", "small"))
	w.reconcileWith(t, backend.Backends{Search: search, Browser: browser})
	for _, name := range []string{appsv1alpha1.SearchInstanceName, appsv1alpha1.BrowserInstanceName} {
		if _, err := w.instance(t, name); !apierrors.IsNotFound(err) {
			t.Errorf("Instance %s of a provided service: %v", name, err)
		}
	}
	st := w.studio(t)
	if st.Status.Phase != appsv1alpha1.StudioServiceReady || st.Status.Search.Phase != appsv1alpha1.StudioServiceReady || st.Status.Browser.Phase != appsv1alpha1.StudioServiceReady {
		t.Errorf("status %+v", st.Status)
	}
}

// The default model is reported found only when the workspace has it.
func TestReconcileReportsTheDefaultModel(t *testing.T) {
	w := newWorkspace(newStudio(appsv1alpha1.StudioSpec{DefaultModel: "gpt"}))
	w.reconcile(t)
	if c := meta.FindStatusCondition(w.studio(t).Status.Conditions, appsv1alpha1.StudioConditionDefaultModel); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "NotFound" {
		t.Fatalf("condition %+v", c)
	}
	model := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "ai.railgrid.ai/v1alpha1", "kind": "Model", "metadata": map[string]any{"name": "gpt"},
	}}
	if err := w.client.Create(t.Context(), model); err != nil {
		t.Fatal(err)
	}
	w.reconcile(t)
	if c := meta.FindStatusCondition(w.studio(t).Status.Conditions, appsv1alpha1.StudioConditionDefaultModel); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("condition %+v", c)
	}
}

// Deleting the Studio deletes its Instances.
func TestFinalize(t *testing.T) {
	st := newStudio(appsv1alpha1.StudioSpec{})
	now := metav1.Now()
	st.DeletionTimestamp = &now
	search := studioInstance(appsv1alpha1.SearchInstanceName, "searxng", "small")
	w := newWorkspace(st, search)
	w.reconcile(t)
	if _, err := w.instance(t, appsv1alpha1.SearchInstanceName); !apierrors.IsNotFound(err) {
		t.Errorf("the search Instance after the Studio went: %v", err)
	}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: appsv1alpha1.StudioName}, &appsv1alpha1.Studio{}); !apierrors.IsNotFound(err) {
		t.Errorf("the Studio after its teardown: %v", err)
	}
}
