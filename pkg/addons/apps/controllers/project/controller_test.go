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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/pullcredential"
)

const testCluster = "ws1"

// workspace is one workspace that bound the add-on: a fake client knowing
// the claimed kinds, and the address its verbs are called at.
type workspace struct {
	client client.Client
	config *rest.Config
}

func newWorkspace(t *testing.T, objects ...client.Object) *workspace {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{InstanceGVK, bindings.RepositoryGVK, connectionGVK, addonRequestGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Project"), appsv1alpha1.SchemeGroupVersion.WithKind("SourceWorkspace")} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	c := fake.NewClientBuilder().
		WithScheme(appsscheme.NewScheme()).
		WithRESTMapper(mapper).
		WithObjects(objects...).
		WithStatusSubresource(&appsv1alpha1.Project{}, &appsv1alpha1.SourceWorkspace{}).
		Build()
	return &workspace{client: c, config: &rest.Config{Host: "http://127.0.0.1:1"}}
}

func (w *workspace) GetCluster(_ context.Context, name multicluster.ClusterName) (cluster.Cluster, error) {
	if name != testCluster {
		return nil, fmt.Errorf("workspace %s has not bound the add-on", name)
	}
	return engaged{w: w}, nil
}

type engaged struct {
	cluster.Cluster
	w *workspace
}

func (e engaged) GetClient() client.Client     { return e.w.client }
func (e engaged) GetAPIReader() client.Reader  { return e.w.client }
func (e engaged) GetConfig() *rest.Config      { return e.w.config }

func (w *workspace) reconcile(t *testing.T, name string) error {
	t.Helper()
	r := &Reconciler{clusters: w}
	_, err := r.Reconcile(t.Context(), mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}})
	return err
}

func (w *workspace) project(t *testing.T, name string) *appsv1alpha1.Project {
	t.Helper()
	p := &appsv1alpha1.Project{}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: name}, p); err != nil {
		t.Fatalf("Project %s: %v", name, err)
	}
	return p
}

func (w *workspace) get(t *testing.T, gvk schema.GroupVersionKind, name string) (*unstructured.Unstructured, error) {
	t.Helper()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	return obj, w.client.Get(t.Context(), types.NamespacedName{Name: name}, obj)
}

func values(t *testing.T, v map[string]any) runtime.RawExtension {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return runtime.RawExtension{Raw: raw}
}

func instanceRef(name string) *appsv1alpha1.ProjectProviderResourceReference {
	return &appsv1alpha1.ProjectProviderResourceReference{Name: name, APIVersion: "infrastructure.railgrid.ai/v1alpha1", Kind: "Instance", Resource: "instances"}
}

// newProject is a project with a development sandbox and a repository to
// create.
func newProject(t *testing.T) *appsv1alpha1.Project {
	return &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1", Generation: 1},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Shop",
			Template:    &appsv1alpha1.ProjectTemplateSpec{Name: "application"},
			Repository:  &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "shop", Name: "shop", ConnectionRef: "acme"},
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
				Name: bindings.DevelopmentEnvironment,
				Mode: appsv1alpha1.ProjectEnvironmentModeLive,
				Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
					Name:        bindings.DevelopmentBinding,
					Provider:    bindings.DevelopmentProvider,
					Kind:        appsv1alpha1.ProjectBindingKindProviderResource,
					ResourceRef: instanceRef("shop-dev"),
					Values:      values(t, map[string]any{"railgridMode": "development"}),
				}},
			}},
		},
	}
}

// A project gets its finalizer first, then its Instance and its Repository,
// each claimed for it, and a status that says what it saw.
func TestReconcileCreatesTheProjectsObjects(t *testing.T) {
	w := newWorkspace(t, newProject(t))
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.get(t, InstanceGVK, "shop-dev"); !apierrors.IsNotFound(err) {
		t.Fatalf("an Instance before the finalizer: %v", err)
	}
	if p := w.project(t, "shop"); len(p.Finalizers) != 1 || p.Finalizers[0] != appsv1alpha1.ProjectFinalizer {
		t.Fatalf("finalizers %v", p.Finalizers)
	}
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}

	inst, err := w.get(t, InstanceGVK, "shop-dev")
	if err != nil {
		t.Fatalf("the Instance: %v", err)
	}
	if inst.GetLabels()[bindings.ProjectLabel] != "shop" || inst.GetLabels()[bindings.TemplateLabel] != "application" {
		t.Errorf("Instance labels %v", inst.GetLabels())
	}
	if owners := inst.GetOwnerReferences(); len(owners) != 1 || owners[0].UID != "uid-1" || owners[0].Kind != "Project" {
		t.Errorf("Instance owners %v", owners)
	}
	if template, _, _ := unstructured.NestedString(inst.Object, "spec", "template"); template != "application" {
		t.Errorf("Instance template %q", template)
	}
	got, _, _ := unstructured.NestedMap(inst.Object, "spec", "values")
	if got["railgridMode"] != "development" || got[bindings.AccessField] != bindings.AccessPrivate {
		t.Errorf("Instance values %v, want the binding's and a private preview", got)
	}

	repo, err := w.get(t, bindings.RepositoryGVK, "shop")
	if err != nil {
		t.Fatalf("the Repository: %v", err)
	}
	if _, claimed := repo.GetLabels()[bindings.ProjectLabel]; claimed {
		t.Errorf("N:1 Repository must not carry exclusive 1:1 ProjectLabel: %v", repo.GetLabels())
	}
	if repo.GetAnnotations()[bindings.RepositoryCreateOnlyAnnotation] != "true" {
		t.Errorf("Repository annotations %v, want create-only=true", repo.GetAnnotations())
	}
	if connection, _, _ := unstructured.NestedString(repo.Object, "spec", "connectionRef"); connection != "acme" {
		t.Errorf("Repository connection %q", connection)
	}

	p := w.project(t, "shop")
	if p.Status.Phase != appsv1alpha1.ProjectPhaseReady || p.Status.ObservedGeneration != 1 || p.Status.UpdatedAt == nil {
		t.Errorf("status %+v", p.Status)
	}
	if len(p.Status.Environments) != 1 || len(p.Status.Environments[0].Bindings) != 1 || p.Status.Environments[0].Bindings[0].Name != "dev" {
		t.Errorf("environments %+v", p.Status.Environments)
	}

	// Nothing changed: nothing is written.
	before := w.project(t, "shop").ResourceVersion
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if after := w.project(t, "shop").ResourceVersion; after != before {
		t.Errorf("a pass that changed nothing wrote the Project: %s -> %s", before, after)
	}
}

// A project with nothing to run still gets its finalizer, first, and a
// status: its working copy, rows and conversations are torn down with it.
func TestReconcileProjectWithNothingToRun(t *testing.T) {
	w := newWorkspace(t, &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "idea", UID: "uid-2", Generation: 3}, Spec: appsv1alpha1.ProjectSpec{DisplayName: "Idea"}})
	if err := w.reconcile(t, "idea"); err != nil {
		t.Fatal(err)
	}
	if p := w.project(t, "idea"); len(p.Finalizers) != 1 || p.Finalizers[0] != appsv1alpha1.ProjectFinalizer || p.Status.Phase != "" {
		t.Fatalf("after the first pass: finalizers %v, status %+v", p.Finalizers, p.Status)
	}
	if err := w.reconcile(t, "idea"); err != nil {
		t.Fatal(err)
	}
	p := w.project(t, "idea")
	if p.Status.Phase != appsv1alpha1.ProjectPhaseReady || p.Status.ObservedGeneration != 3 {
		t.Errorf("status %+v", p.Status)
	}
}

// ownedInstance is an Instance of the project's, as a pass created it.
func ownedInstance(name, template string, values map[string]any) *unstructured.Unstructured {
	inst := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1",
		"kind":       "Instance",
		"metadata":   map[string]any{"name": name, "labels": map[string]any{bindings.ProjectLabel: "shop"}},
		"spec":       map[string]any{"template": template, "values": values},
	}}
	controller := true
	inst.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: appsv1alpha1.SchemeGroupVersion.String(), Kind: "Project", Name: "shop", UID: "uid-1", Controller: &controller}})
	return inst
}

// An object of a binding's name that is not the project's is reported, never
// adopted: a name is the person's to choose, and someone else's object may
// carry it.
func TestReconcileDoesNotAdoptAnInstanceItDoesNotOwn(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	foreign := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1",
		"kind":       "Instance",
		"metadata":   map[string]any{"name": "shop-dev"},
		"spec":       map[string]any{"template": "other", "values": map[string]any{"owner": "someone"}},
	}}
	w := newWorkspace(t, p, foreign)
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	inst, err := w.get(t, InstanceGVK, "shop-dev")
	if err != nil {
		t.Fatal(err)
	}
	if len(inst.GetLabels()) != 0 || len(inst.GetOwnerReferences()) != 0 {
		t.Errorf("the foreign Instance was adopted: labels %v owners %v", inst.GetLabels(), inst.GetOwnerReferences())
	}
	if template, _, _ := unstructured.NestedString(inst.Object, "spec", "template"); template != "other" {
		t.Errorf("the foreign Instance was changed: template %q", template)
	}
	status := w.project(t, "shop").Status.Environments[0].Bindings[0]
	if status.Phase != "Invalid" || !strings.Contains(status.Outputs["error"], "does not belong") {
		t.Errorf("binding status %+v", status)
	}
}

// A new Template replaces the development Instance the project owns: the old
// one is deleted, and the next pass creates the new one.
func TestReconcileReplacesTheDevelopmentInstanceOfAnotherTemplate(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Template.Name = "nextjs"
	w := newWorkspace(t, p, ownedInstance("shop-dev", "application", map[string]any{"railgridMode": "development"}))
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.get(t, InstanceGVK, "shop-dev"); !apierrors.IsNotFound(err) {
		t.Fatalf("the Instance of the old Template: %v", err)
	}
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	inst, err := w.get(t, InstanceGVK, "shop-dev")
	if err != nil {
		t.Fatal(err)
	}
	if template, _, _ := unstructured.NestedString(inst.Object, "spec", "template"); template != "nextjs" {
		t.Errorf("Instance template %q, want the new one", template)
	}
}

// An Instance no binding asks for any more is deleted; one the project does
// not own is left alone.
func TestReconcilePrunesInstancesNoBindingAsksFor(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	stale := ownedInstance("shop-old", "application", nil)
	unowned := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1", "kind": "Instance",
		"metadata": map[string]any{"name": "shop-mine", "labels": map[string]any{bindings.ProjectLabel: "shop"}},
		"spec":     map[string]any{"template": "application"},
	}}
	w := newWorkspace(t, p, stale, unowned)
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.get(t, InstanceGVK, "shop-old"); !apierrors.IsNotFound(err) {
		t.Errorf("the stale Instance: %v", err)
	}
	if _, err := w.get(t, InstanceGVK, "shop-mine"); err != nil {
		t.Errorf("an Instance the project does not own was deleted: %v", err)
	}
	if _, err := w.get(t, InstanceGVK, "shop-dev"); err != nil {
		t.Errorf("the binding's Instance: %v", err)
	}
}

// An Instance there already keeps what infrastructure computed and takes the
// binding's values, a public preview, the project's sign-in and its owner.
func TestReconcileConvergesAnInstance(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Sharing.Preview.Mode = appsv1alpha1.ProjectSharingModePublic
	p.Spec.Authentication.Enabled = true
	existing := ownedInstance("shop-dev", "application", map[string]any{"railgridMode": "production", "fqdn": "shop.apps.example", "access": "private", "railgridAuthInstanceUID": "x"})
	existing.Object["status"] = map[string]any{"phase": "Ready", "url": "https://shop.apps.example"}
	w := newWorkspace(t, p, existing)
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	inst, err := w.get(t, InstanceGVK, "shop-dev")
	if err != nil {
		t.Fatal(err)
	}
	got, _, _ := unstructured.NestedMap(inst.Object, "spec", "values")
	want := map[string]any{
		"railgridMode": "development", "fqdn": "shop.apps.example", "access": "public",
		bindings.AuthEnabledField: true, bindings.AuthAppIDField: "uid-1/development", bindings.AuthEnvironmentField: "development",
		// infrastructure's own input is kept on the object: the binding
		// only never asks for it.
		"railgridAuthInstanceUID": "x",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("values\n got %v\nwant %v", got, want)
	}
	if inst.GetLabels()[bindings.ProjectLabel] != "shop" || len(inst.GetOwnerReferences()) != 1 {
		t.Errorf("labels %v owners %v", inst.GetLabels(), inst.GetOwnerReferences())
	}
	status := w.project(t, "shop").Status.Environments[0].Bindings[0]
	if status.Phase != "Ready" || status.URL != "https://shop.apps.example" {
		t.Errorf("binding status %+v", status)
	}
}

// A binding that cannot describe its object is reported Invalid, and does
// not stop the rest.
func TestReconcileReportsAnInvalidBinding(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Template = nil
	w := newWorkspace(t, p)
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	status := w.project(t, "shop").Status.Environments[0].Bindings[0]
	if status.Phase != "Invalid" || !strings.Contains(status.Outputs["error"], "template") {
		t.Errorf("binding status %+v", status)
	}
	if _, err := w.get(t, bindings.RepositoryGVK, "shop"); err != nil {
		t.Errorf("the Repository was not created: %v", err)
	}
}

// A Repository that is not this project's is refused, not adopted.
func TestReconcileRefusesARepositoryItDoesNotClaim(t *testing.T) {
	// Under N:1 ownership, a Repository carrying a legacy 1:1 ProjectLabel can
	// still be attached without stealing or clearing the label; conflicts are
	// enforced by non-overlapping (repositoryRef, branch, path).
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Repository.Path = "apps/shop"
	other := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{"name": "shop", "labels": map[string]any{bindings.ProjectLabel: "another"}},
		"spec":     map[string]any{"connectionRef": "acme", "name": "shop"},
	}}
	w := newWorkspace(t, p, other)
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	repo, err := w.get(t, bindings.RepositoryGVK, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if repo.GetLabels()[bindings.ProjectLabel] != "another" {
		t.Errorf("the legacy Repository label was unexpectedly mutated: %v", repo.GetLabels())
	}
	swsCond := meta.FindStatusCondition(w.project(t, "shop").Status.Conditions, appsv1alpha1.ProjectConditionSourceWorkspaceReady)
	if swsCond == nil || swsCond.Status != metav1.ConditionFalse || swsCond.Reason != "SourceWorkspacePending" {
		t.Fatalf("expected SourceWorkspacePending before SourceWorkspace controller marks it Ready, got %+v", swsCond)
	}
	var sw appsv1alpha1.SourceWorkspace
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: w.project(t, "shop").Spec.SourceWorkspaceRef}, &sw); err != nil {
		t.Fatal(err)
	}
	sw.Status.Phase = appsv1alpha1.SourceWorkspacePhaseReady
	if err := w.client.Status().Update(t.Context(), &sw); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	swsCond = meta.FindStatusCondition(w.project(t, "shop").Status.Conditions, appsv1alpha1.ProjectConditionSourceWorkspaceReady)
	if swsCond == nil || swsCond.Status != metav1.ConditionTrue {
		t.Fatalf("expected SourceWorkspaceReady=True once SourceWorkspace is Ready, got %+v", swsCond)
	}
}

// A project that imports a Repository attaches to it without stamping an
// exclusive 1:1 claim label and resolves a SourceWorkspace.
func TestReconcileClaimsAnAdoptedRepository(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Repository.Adopted = true
	repo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{"name": "shop"},
		"spec":     map[string]any{"connectionRef": "acme", "name": "shop"},
	}}
	w := newWorkspace(t, p, repo)
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	got, err := w.get(t, bindings.RepositoryGVK, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if _, claimed := got.GetLabels()[bindings.ProjectLabel]; claimed {
		t.Errorf("adopted N:1 Repository must not carry exclusive ProjectLabel: %v", got.GetLabels())
	}
	claimed := meta.FindStatusCondition(w.project(t, "shop").Status.Conditions, appsv1alpha1.ProjectConditionRepositoryClaimed)
	if claimed == nil || claimed.Status != metav1.ConditionTrue {
		t.Errorf("RepositoryClaimed %+v", claimed)
	}
	if swsRef := w.project(t, "shop").Spec.SourceWorkspaceRef; swsRef == "" {
		t.Errorf("expected SourceWorkspaceRef populated on adopted Project")
	}
}

// An adopted Repository that is not in the workspace is reported, and the
// project goes on without it.
func TestReconcileReportsAMissingAdoptedRepository(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Repository.Adopted = true
	w := newWorkspace(t, p)
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.get(t, bindings.RepositoryGVK, "shop"); !apierrors.IsNotFound(err) {
		t.Errorf("an adopted Repository was created: %v", err)
	}
	claimed := meta.FindStatusCondition(w.project(t, "shop").Status.Conditions, appsv1alpha1.ProjectConditionRepositoryClaimed)
	if claimed == nil || claimed.Reason != "RepositoryNotFound" {
		t.Errorf("RepositoryClaimed %+v", claimed)
	}
}

// A create-only Repository whose name is someone else's on the host is
// replaced under a new name and the old one released.
func TestReconcileRenamesARepositoryWhoseNameIsTaken(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	taken := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{
			"name": "shop", "generation": int64(1),
			"labels":      map[string]any{bindings.ProjectLabel: "shop"},
			"annotations": map[string]any{bindings.RepositoryProjectUIDAnnotation: "uid-1", bindings.RepositoryCreateOnlyAnnotation: "true"},
		},
		"spec": map[string]any{"connectionRef": "acme", "name": "shop"},
		"status": map[string]any{"observedGeneration": int64(1), "conditions": []any{map[string]any{
			"type": "Ready", "status": "False", "reason": "RepositoryIdentityConflict",
		}}},
	}}
	w := newWorkspace(t, p, taken)
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	got := w.project(t, "shop")
	renamed := got.Spec.Repository.RepositoryRef
	if renamed == "shop" || !strings.HasPrefix(renamed, "shop-") || got.Spec.Repository.Name != renamed {
		t.Fatalf("repository binding %+v, want a new name", got.Spec.Repository)
	}
	if got.Annotations[bindings.RepositoryNameAttemptsAnnotation] != "1" || got.Annotations[bindings.InitializeRepositoryAnnotation] != renamed {
		t.Errorf("annotations %v", got.Annotations)
	}
	if _, ok := got.Annotations[bindings.SupersededRepositoryAnnotation]; ok {
		t.Error("the superseded repository is still to be released")
	}
	old, err := w.get(t, bindings.RepositoryGVK, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if _, claimed := old.GetLabels()[bindings.ProjectLabel]; claimed {
		t.Errorf("the old Repository is still claimed: %v", old.GetLabels())
	}
	// The next pass creates the new one.
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.get(t, bindings.RepositoryGVK, renamed); err != nil {
		t.Errorf("the renamed Repository: %v", err)
	}
}

// Deleting a project deletes its Instances and releases its Repository; the
// Repository is deleted only when the deletion asked, and an adopted one
// never.
func TestFinalize(t *testing.T) {
	for _, tc := range []struct {
		name        string
		askDelete   bool
		adopted     bool
		wantDeleted bool
	}{
		{name: "release by default"},
		{name: "delete when asked", askDelete: true, wantDeleted: true},
		{name: "never delete an adopted one", askDelete: true, adopted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProject(t)
			p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
			now := metav1.Now()
			p.DeletionTimestamp = &now
			if tc.askDelete {
				p.Annotations = map[string]string{appsv1alpha1.ProjectDeleteRepositoryAnnotation: "true"}
			}
			annotations := map[string]any{bindings.RepositoryProjectUIDAnnotation: "uid-1"}
			if tc.adopted {
				annotations[bindings.RepositoryAdoptedAnnotation] = "true"
			}
			repo := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
				"metadata": map[string]any{"name": "shop", "labels": map[string]any{bindings.ProjectLabel: "shop"}, "annotations": annotations},
				"spec":     map[string]any{"connectionRef": "acme", "name": "shop"},
			}}
			inst := ownedInstance("shop-dev", "application", nil)
			// A binding that no longer describes its object still had one: it
			// is found by its label and owner.
			p.Spec.Template = nil
			w := newWorkspace(t, p, repo, inst)
			var deletedPolicy string
			var deleteObserved bool
			if tc.askDelete && !tc.adopted {
				base := w.client.(client.WithWatch)
				w.client = interceptor.NewClient(base, interceptor.Funcs{
					Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
						if u, ok := obj.(*unstructured.Unstructured); ok && u.GroupVersionKind() == bindings.RepositoryGVK {
							deleteObserved = true
							stored := &unstructured.Unstructured{}
							stored.SetGroupVersionKind(bindings.RepositoryGVK)
							if err := c.Get(ctx, types.NamespacedName{Name: u.GetName()}, stored); err != nil {
								return err
							}
							deletedPolicy, _, _ = unstructured.NestedString(stored.Object, "spec", "deletionPolicy")
						}
						return c.Delete(ctx, obj, opts...)
					},
				})
			}
			if err := w.reconcile(t, "shop"); err != nil {
				t.Fatal(err)
			}
			if tc.askDelete && !tc.adopted && (!deleteObserved || deletedPolicy != "Delete") {
				t.Errorf("Delete saw observed=%v deletionPolicy=%q, want true/Delete", deleteObserved, deletedPolicy)
			}
			if _, err := w.get(t, InstanceGVK, "shop-dev"); !apierrors.IsNotFound(err) {
				t.Errorf("the Instance after the teardown: %v", err)
			}
			got, err := w.get(t, bindings.RepositoryGVK, "shop")
			switch {
			case tc.wantDeleted && !apierrors.IsNotFound(err):
				t.Errorf("the Repository after a deletion that asked for it: %v", err)
			case !tc.wantDeleted && err != nil:
				t.Errorf("the Repository was deleted: %v", err)
			case !tc.wantDeleted:
				if _, claimed := got.GetLabels()[bindings.ProjectLabel]; claimed {
					t.Errorf("the Repository is still claimed: %v", got.GetLabels())
				}
			}
			// The finalizer was the last thing holding the Project.
			if err := w.client.Get(t.Context(), types.NamespacedName{Name: "shop"}, &appsv1alpha1.Project{}); !apierrors.IsNotFound(err) {
				t.Errorf("the Project after the teardown: %v", err)
			}
		})
	}
}

// A production binding's credential is handed to infrastructure once, and
// its Secret named on the Instance with a digest; an unchanged credential is
// not handed over again.
func TestReconcileHandsOverThePullCredential(t *testing.T) {
	var calls atomic.Int32
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		gotPath = r.URL.Path
		var body struct {
			Input map[string]any `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Input["dockerConfigJSON"] != `{"auths":{"ghcr.io":{}}}` {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"invalid_input"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"result":{"secretRef":{"name":"shop-prod-infra-pull"}}}`))
	}))
	defer server.Close()

	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Repository = nil
	p.Spec.Environments = []appsv1alpha1.ProjectEnvironmentSpec{{
		Name: "production",
		Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
			Name: "prod", Provider: "infrastructure", Kind: appsv1alpha1.ProjectBindingKindProviderResource,
			ResourceRef:        instanceRef("shop-prod"),
			ImagePullSecretRef: &appsv1alpha1.LocalSecretReference{Name: pullcredential.SourceSecretName("shop-prod")},
		}},
	}}
	source := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: pullcredential.SourceSecretName("shop-prod"), Namespace: pullcredential.Namespace,
			Labels:          map[string]string{appsv1alpha1.OwnerLabel: appsv1alpha1.Owner},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: appsv1alpha1.SchemeGroupVersion.String(), Kind: "Project", Name: "shop", UID: "uid-1"}}},
		Data: map[string][]byte{pullcredential.DockerConfigKey: []byte(`{"auths":{"ghcr.io":{}}}`)},
	}
	w := newWorkspace(t, p, source)
	w.config = &rest.Config{Host: server.URL + "/clusters/" + testCluster}

	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if want := "/clusters/ws1/apis/infrastructure.railgrid.ai/v1alpha1/instances/shop-prod/image-pull-credential"; gotPath != want {
		t.Errorf("the hand-over went to %s, want %s", gotPath, want)
	}
	inst, err := w.get(t, InstanceGVK, "shop-prod")
	if err != nil {
		t.Fatal(err)
	}
	if ref, _, _ := unstructured.NestedString(inst.Object, "spec", "imagePullSecretRef", "name"); ref != "shop-prod-infra-pull" {
		t.Errorf("the Instance names %q", ref)
	}
	if inst.GetAnnotations()[pullcredential.DigestAnnotation] == "" {
		t.Error("the Instance records no digest of the credential")
	}
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("handed over %d times, want once", n)
	}
	// The reference survives convergence: it is the hand-over's to write.
	inst, _ = w.get(t, InstanceGVK, "shop-prod")
	if ref, _, _ := unstructured.NestedString(inst.Object, "spec", "imagePullSecretRef", "name"); ref != "shop-prod-infra-pull" {
		t.Errorf("after another pass the Instance names %q", ref)
	}
}

// A credential that is not there is reported on the binding, not retried.
func TestReconcileReportsAMissingPullCredential(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Repository = nil
	p.Spec.Environments[0].Bindings[0].ImagePullSecretRef = &appsv1alpha1.LocalSecretReference{Name: pullcredential.SourceSecretName("shop-dev")}
	w := newWorkspace(t, p)
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatal(err)
	}
	status := w.project(t, "shop").Status.Environments[0].Bindings[0]
	if !strings.Contains(status.Outputs[pullCredentialOutput], "promote again") {
		t.Errorf("binding status %+v", status)
	}
}

func TestProjectOfInstance(t *testing.T) {
	inst := &unstructured.Unstructured{}
	inst.SetLabels(map[string]string{bindings.ProjectLabel: "shop"})
	if got := projectOfInstance(t.Context(), inst); len(got) != 1 || got[0].Name != "shop" {
		t.Errorf("got %v", got)
	}
	if got := projectOfInstance(t.Context(), &unstructured.Unstructured{}); len(got) != 0 {
		t.Errorf("an unlabelled Instance woke %v", got)
	}
}

// The policies are laid onto the Instances: the preview's onto the
// development sandbox, publishing's onto production once one is set, and
// Railgrid Auth onto both.
func TestEffectiveBindingCarriesThePolicies(t *testing.T) {
	p := &appsv1alpha1.Project{}
	p.Name, p.UID = "shop", "uid"
	bindingOf := func(name, values string) appsv1alpha1.ProjectProviderBindingSpec {
		return appsv1alpha1.ProjectProviderBindingSpec{
			Name: name, Provider: bindings.DevelopmentProvider, Kind: appsv1alpha1.ProjectBindingKindProviderResource,
			ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{Resource: "instances"},
			Values:      runtime.RawExtension{Raw: []byte(values)},
		}
	}
	access := func(b appsv1alpha1.ProjectProviderBindingSpec, err error) any {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		values, _ := bindings.Values(b)
		return values[bindings.AccessField]
	}
	prod := bindingOf("prod", `{"access":"public"}`)
	if got := access(effectiveBinding(p, "production", prod)); got != "public" {
		t.Errorf("no publishing policy: production serves %v, want what promotion wrote", got)
	}
	for mode, want := range map[appsv1alpha1.ProjectSharingMode]string{
		appsv1alpha1.ProjectSharingModePrivate: "private",
		appsv1alpha1.ProjectSharingModeShared:  "private",
		appsv1alpha1.ProjectSharingModePublic:  "public",
	} {
		p.Spec.Sharing.Publishing.Mode = mode
		if got := access(effectiveBinding(p, "production", prod)); got != want {
			t.Errorf("publishing %s: production serves %v, want %s", mode, got, want)
		}
		// The preview has its own policy.
		if got := access(effectiveBinding(p, "development", bindingOf("dev", `{}`))); got != "private" {
			t.Errorf("publishing %s changed the preview to %v", mode, got)
		}
	}
	p.Spec.Sharing.Preview.Mode = appsv1alpha1.ProjectSharingModePublic
	if got := access(effectiveBinding(p, "development", bindingOf("dev", `{}`))); got != "public" {
		t.Errorf("a public preview serves %v", got)
	}
	p.Spec.Authentication.Enabled = true
	on, err := effectiveBinding(p, "production", prod)
	if err != nil {
		t.Fatal(err)
	}
	values, _ := bindings.Values(on)
	if values[bindings.AuthEnabledField] != true || values[bindings.AuthAppIDField] != "uid/production" || values[bindings.AuthEnvironmentField] != "production" {
		t.Errorf("Railgrid Auth on production: %v", values)
	}
}

func TestReconcileKindErrorsForInstancesAndRepositories(t *testing.T) {
	infraGR := schema.GroupResource{Group: InstanceGVK.Group, Resource: "instances"}
	repoGR := schema.GroupResource{Group: bindings.RepositoryGVK.Group, Resource: "repositories"}
	const (
		infraQuotaMsg = `admission webhook "enforce.metering.railgrid.ai" denied the request: metering: instances limit exceeded for account o1 (limit 2)`
		repoQuotaMsg  = `admission webhook "enforce.metering.railgrid.ai" denied the request: metering: repositories limit exceeded for account o1 (limit 3)`
	)

	cases := []struct {
		name           string
		targetGVK      schema.GroupVersionKind
		getErr         error
		createErr      error
		wantInstPhase  string
		wantInstSubstr string
		wantInstNot    string
		wantRepoStatus metav1.ConditionStatus
		wantRepoReason string
		wantRepoSubstr string
		wantRepoNot    string
		wantReconcile  string
		wantRequeue    time.Duration
	}{
		{
			name:           "instance NoMatchError",
			targetGVK:      InstanceGVK,
			getErr:         &meta.NoResourceMatchError{PartialResource: infraGR.WithVersion(InstanceGVK.Version)},
			wantInstPhase:  "Invalid",
			wantInstSubstr: "infrastructure add-on is not enabled in this workspace",
		},
		{
			name:           "instance RBAC Forbidden",
			targetGVK:      InstanceGVK,
			getErr:         apierrors.NewForbidden(infraGR, "shop-dev", fmt.Errorf("cannot get resource \"instances\"")),
			wantInstPhase:  "Invalid",
			wantInstSubstr: "infrastructure add-on is not enabled in this workspace",
		},
		{
			name:           "instance metering webhook Forbidden",
			targetGVK:      InstanceGVK,
			createErr:      apierrors.NewForbidden(infraGR, "shop-dev", fmt.Errorf("%s", infraQuotaMsg)),
			wantInstPhase:  "QuotaExceeded",
			wantInstSubstr: "metering: instances limit exceeded for account o1 (limit 2)",
			wantInstNot:    "not enabled",
			wantRequeue:    quotaRetryInterval,
		},
		{
			name:           "repository NoMatchError",
			targetGVK:      bindings.RepositoryGVK,
			getErr:         &meta.NoResourceMatchError{PartialResource: repoGR.WithVersion(bindings.RepositoryGVK.Version)},
			wantRepoStatus: metav1.ConditionFalse,
			wantRepoReason: "CodeUnavailable",
			wantRepoSubstr: "The code add-on is not enabled in this workspace",
		},
		{
			name:           "repository RBAC Forbidden",
			targetGVK:      bindings.RepositoryGVK,
			getErr:         apierrors.NewForbidden(repoGR, "shop", fmt.Errorf("cannot get resource \"repositories\"")),
			wantRepoStatus: metav1.ConditionFalse,
			wantRepoReason: "CodeUnavailable",
			wantRepoSubstr: "The code add-on is not enabled in this workspace",
		},
		{
			name:           "repository metering webhook Forbidden",
			targetGVK:      bindings.RepositoryGVK,
			createErr:      apierrors.NewForbidden(repoGR, "shop", fmt.Errorf("%s", repoQuotaMsg)),
			wantRepoStatus: metav1.ConditionFalse,
			wantRepoReason: "QuotaExceeded",
			wantRepoSubstr: "metering: repositories limit exceeded for account o1 (limit 3)",
			wantRepoNot:    "not enabled",
			wantRequeue:    quotaRetryInterval,
		},
		{
			name:          "instance metering webhook non-quota Forbidden retries",
			targetGVK:     InstanceGVK,
			createErr:     apierrors.NewForbidden(infraGR, "shop-dev", fmt.Errorf(`admission webhook "enforce.metering.railgrid.ai" denied the request: temporary failure`)),
			wantInstPhase: "Pending",
			wantReconcile: errRetry.Error(),
		},
		{
			name:          "repository metering webhook non-quota Forbidden returns error",
			targetGVK:     bindings.RepositoryGVK,
			createErr:     apierrors.NewForbidden(repoGR, "shop", fmt.Errorf(`admission webhook "enforce.metering.railgrid.ai" denied the request: temporary failure`)),
			wantReconcile: "enforce.metering.railgrid.ai",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newProject(t)
			p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
			mapper := meta.NewDefaultRESTMapper(nil)
			for _, gvk := range []schema.GroupVersionKind{InstanceGVK, bindings.RepositoryGVK, connectionGVK, addonRequestGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Project")} {
				mapper.Add(gvk, meta.RESTScopeRoot)
			}
			mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)

			c := fake.NewClientBuilder().
				WithScheme(appsscheme.NewScheme()).
				WithRESTMapper(mapper).
				WithObjects(p).
				WithStatusSubresource(&appsv1alpha1.Project{}).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if tc.getErr != nil && obj.GetObjectKind().GroupVersionKind() == tc.targetGVK {
							return tc.getErr
						}
						return cl.Get(ctx, key, obj, opts...)
					},
					Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
						if tc.createErr != nil && obj.GetObjectKind().GroupVersionKind() == tc.targetGVK {
							return tc.createErr
						}
						return cl.Create(ctx, obj, opts...)
					},
				}).
				Build()
			w := &workspace{client: c, config: &rest.Config{Host: "http://127.0.0.1:1"}}

			r := &Reconciler{clusters: w}
			res, err := r.Reconcile(t.Context(), mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "shop"}}})
			if tc.wantReconcile != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantReconcile) {
					t.Fatalf("reconcile err = %v, want substring %q", err, tc.wantReconcile)
				}
			} else if err != nil {
				t.Fatalf("unexpected reconcile err (want non-retrying): %v", err)
			}
			if res.RequeueAfter != tc.wantRequeue {
				t.Errorf("reconcile RequeueAfter = %v, want %v", res.RequeueAfter, tc.wantRequeue)
			}

			got := w.project(t, "shop")
			if tc.wantInstPhase != "" {
				if len(got.Status.Environments) == 0 || len(got.Status.Environments[0].Bindings) == 0 {
					t.Fatalf("missing binding status: %+v", got.Status.Environments)
				}
				bs := got.Status.Environments[0].Bindings[0]
				if bs.Phase != tc.wantInstPhase {
					t.Errorf("binding phase = %q, want %q (outputs=%v)", bs.Phase, tc.wantInstPhase, bs.Outputs)
				}
				if tc.wantInstSubstr != "" && !strings.Contains(bs.Outputs["error"], tc.wantInstSubstr) {
					t.Errorf("binding error = %q, want substring %q", bs.Outputs["error"], tc.wantInstSubstr)
				}
				if tc.wantInstNot != "" && strings.Contains(bs.Outputs["error"], tc.wantInstNot) {
					t.Errorf("binding error = %q, must not contain %q", bs.Outputs["error"], tc.wantInstNot)
				}
				if got.Status.Environments[0].Phase != tc.wantInstPhase {
					t.Errorf("environment phase = %q, want %q", got.Status.Environments[0].Phase, tc.wantInstPhase)
				}
			}
			if tc.wantRepoReason != "" {
				cond := meta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.ProjectConditionRepositoryClaimed)
				if cond == nil {
					t.Fatalf("missing RepositoryClaimed condition: %+v", got.Status.Conditions)
				}
				if cond.Status != tc.wantRepoStatus || cond.Reason != tc.wantRepoReason {
					t.Errorf("RepositoryClaimed = %+v, want status=%s reason=%s", cond, tc.wantRepoStatus, tc.wantRepoReason)
				}
				if tc.wantRepoSubstr != "" && !strings.Contains(cond.Message, tc.wantRepoSubstr) {
					t.Errorf("RepositoryClaimed message = %q, want substring %q", cond.Message, tc.wantRepoSubstr)
				}
				if tc.wantRepoNot != "" && strings.Contains(cond.Message, tc.wantRepoNot) {
					t.Errorf("RepositoryClaimed message = %q, must not contain %q", cond.Message, tc.wantRepoNot)
				}
			}
		})
	}
}
