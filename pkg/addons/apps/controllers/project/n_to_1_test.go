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
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
)

func newMonoWorkspace(t *testing.T, objects ...client.Object) *workspace {
	t.Helper()
	mapper := apimeta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		InstanceGVK, bindings.RepositoryGVK, connectionGVK, addonRequestGVK,
		appsv1alpha1.SchemeGroupVersion.WithKind("Project"),
		appsv1alpha1.SchemeGroupVersion.WithKind("SourceWorkspace"),
	} {
		mapper.Add(gvk, apimeta.RESTScopeRoot)
	}
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), apimeta.RESTScopeNamespace)
	c := fake.NewClientBuilder().
		WithScheme(appsscheme.NewScheme()).
		WithRESTMapper(mapper).
		WithObjects(objects...).
		WithStatusSubresource(&appsv1alpha1.Project{}, &appsv1alpha1.SourceWorkspace{}).
		Build()
	return &workspace{client: c, config: &rest.Config{Host: "http://127.0.0.1:1"}}
}

func TestNToOneSharedRepositoryAndPathOverlap(t *testing.T) {
	repo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{"name": "mono", "uid": "repo-uid"},
		"spec":     map[string]any{"connectionRef": "acme", "name": "mono"},
		"status":   map[string]any{"defaultBranch": "main", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}}
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web", Generation: 1, Finalizers: []string{appsv1alpha1.ProjectFinalizer}},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Web",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono",
				Branch:        "main",
				Path:          "apps/web",
				IncludePaths:  []string{"pnpm-workspace.yaml", "packages/ui/**"},
				Adopted:       true,
			},
		},
	}
	api := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "api", UID: "uid-api", Generation: 1, Finalizers: []string{appsv1alpha1.ProjectFinalizer}},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "API",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono",
				Branch:        "main",
				Path:          "apps/api",
				IncludePaths:  []string{"pnpm-workspace.yaml", "packages/ui/**"}, // overlapping includePaths allowed
				Adopted:       true,
			},
		},
	}
	nested := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "nested", UID: "uid-nested", Generation: 1, Finalizers: []string{appsv1alpha1.ProjectFinalizer}},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Nested",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono",
				Branch:        "main",
				Path:          "apps/web/sub", // overlaps web
				Adopted:       true,
			},
		},
	}
	root := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "root", UID: "uid-root", Generation: 1, Finalizers: []string{appsv1alpha1.ProjectFinalizer}},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Root",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono",
				Branch:        "main",
				Path:          ".", // overlaps web and api
				Adopted:       true,
			},
		},
	}

	w := newMonoWorkspace(t, repo, web, api)
	if err := w.reconcile(t, "web"); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "api"); err != nil {
		t.Fatal(err)
	}
	gotWeb := w.project(t, "web")
	gotAPI := w.project(t, "api")
	wantSWS := appsv1alpha1.SourceWorkspaceName("mono", "main")
	if gotWeb.Spec.SourceWorkspaceRef != wantSWS || gotAPI.Spec.SourceWorkspaceRef != wantSWS {
		t.Fatalf("expected both Projects to share %q, got web=%q api=%q", wantSWS, gotWeb.Spec.SourceWorkspaceRef, gotAPI.Spec.SourceWorkspaceRef)
	}
	// Before SourceWorkspace reaches Ready, both Projects report SourceWorkspacePending.
	for _, p := range []*appsv1alpha1.Project{gotWeb, gotAPI} {
		cond := apimeta.FindStatusCondition(p.Status.Conditions, appsv1alpha1.ProjectConditionSourceWorkspaceReady)
		if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "SourceWorkspacePending" {
			t.Fatalf("%s: expected SourceWorkspacePending before Ready, got %+v", p.Name, cond)
		}
	}
	// Once SourceWorkspace controller marks it Ready, both siblings report True.
	var sharedSW appsv1alpha1.SourceWorkspace
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: wantSWS}, &sharedSW); err != nil {
		t.Fatal(err)
	}
	sharedSW.Status.Phase = appsv1alpha1.SourceWorkspacePhaseReady
	if err := w.client.Status().Update(t.Context(), &sharedSW); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "web"); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "api"); err != nil {
		t.Fatal(err)
	}
	gotWeb = w.project(t, "web")
	gotAPI = w.project(t, "api")
	if !apimeta.IsStatusConditionTrue(gotWeb.Status.Conditions, appsv1alpha1.ProjectConditionSourceWorkspaceReady) ||
		!apimeta.IsStatusConditionTrue(gotAPI.Status.Conditions, appsv1alpha1.ProjectConditionSourceWorkspaceReady) {
		t.Fatalf("expected SourceWorkspaceReady=True on both siblings")
	}

	// Overlapping nested and root newcomers must be rejected cleanly without
	// affecting already-attached siblings.
	if err := w.client.Create(t.Context(), nested); err != nil {
		t.Fatal(err)
	}
	if err := w.client.Create(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "nested"); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "root"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"nested", "root"} {
		cond := apimeta.FindStatusCondition(w.project(t, name).Status.Conditions, appsv1alpha1.ProjectConditionSourceWorkspaceReady)
		if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "PathOverlap" {
			t.Fatalf("%s: expected PathOverlap condition, got %+v", name, cond)
		}
	}
	// Reconciling existing web must remain Ready even while conflicting newcomer exists.
	if err := w.reconcile(t, "web"); err != nil {
		t.Fatal(err)
	}
	if !apimeta.IsStatusConditionTrue(w.project(t, "web").Status.Conditions, appsv1alpha1.ProjectConditionSourceWorkspaceReady) {
		t.Fatalf("existing attached Project web must not be disrupted by overlapping newcomer")
	}

	// Overlapping path on a DIFFERENT branch is allowed.
	otherBranch := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web-next", UID: "uid-web-next", Generation: 1, Finalizers: []string{appsv1alpha1.ProjectFinalizer}},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Web Next",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono",
				Branch:        "next",
				Path:          "apps/web",
				Adopted:       true,
			},
		},
	}
	if err := w.client.Create(t.Context(), otherBranch); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "web-next"); err != nil {
		t.Fatal(err)
	}
	if got := w.project(t, "web-next"); got.Spec.SourceWorkspaceRef != appsv1alpha1.SourceWorkspaceName("mono", "next") {
		t.Fatalf("expected separate SourceWorkspace for branch next, got %q", got.Spec.SourceWorkspaceRef)
	}
}

func TestReferenceCountedTeardown(t *testing.T) {
	swsName := appsv1alpha1.SourceWorkspaceName("shared", "main")
	repo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{"name": "shared", "uid": "repo-uid"},
		"spec":     map[string]any{"connectionRef": "acme", "name": "shared"},
	}}
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swsName, UID: "sws-uid"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "shared", Branch: "main"},
	}
	projA := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "proj-a",
			UID:         "uid-a",
			Finalizers:  []string{appsv1alpha1.ProjectFinalizer},
			Annotations: map[string]string{appsv1alpha1.ProjectDeleteRepositoryAnnotation: "true"},
		},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName:        "A",
			SourceWorkspaceRef: swsName,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "shared", Branch: "main", Path: "apps/a"},
		},
	}
	projB := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "proj-b",
			UID:         "uid-b",
			Finalizers:  []string{appsv1alpha1.ProjectFinalizer},
			Annotations: map[string]string{appsv1alpha1.ProjectDeleteRepositoryAnnotation: "true"},
		},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName:        "B",
			SourceWorkspaceRef: swsName,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "shared", Branch: "main", Path: "apps/b"},
		},
	}

	w := newMonoWorkspace(t, repo, sws, projA, projB)

	// Deleting A while B still references shared SourceWorkspace/Repository MUST keep both.
	if err := w.client.Delete(t.Context(), projA); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "proj-a"); err != nil {
		t.Fatal(err)
	}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: "proj-a"}, &appsv1alpha1.Project{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected proj-a deleted, got %v", err)
	}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: swsName}, &appsv1alpha1.SourceWorkspace{}); err != nil {
		t.Fatalf("shared SourceWorkspace must NOT be deleted while proj-b remains: %v", err)
	}
	if _, err := w.get(t, bindings.RepositoryGVK, "shared"); err != nil {
		t.Fatalf("shared Repository must NOT be deleted while proj-b remains: %v", err)
	}

	// Deleting B (last referencing Project) deletes SourceWorkspace and Repository (opt-in annotation set).
	if err := w.client.Delete(t.Context(), projB); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "proj-b"); err != nil {
		t.Fatal(err)
	}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: swsName}, &appsv1alpha1.SourceWorkspace{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected unreferenced SourceWorkspace deleted, got %v", err)
	}
	if _, err := w.get(t, bindings.RepositoryGVK, "shared"); !apierrors.IsNotFound(err) {
		t.Fatalf("expected unreferenced Repository deleted with opt-in annotation, got %v", err)
	}
}

func TestProjectsOfRepositoryFansOutEvenWithLegacyLabel(t *testing.T) {
	repo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{
			"name":   "legacy",
			"labels": map[string]any{bindings.ProjectLabel: "proj-a"},
		},
	}}
	projA := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "proj-a"},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "A", Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "legacy"}},
	}
	projB := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "proj-b"},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "B", Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "legacy", Path: "apps/b"}},
	}
	w := newMonoWorkspace(t, repo, projA, projB)
	cl := engaged{w: w}
	var got []reconcile.Request
	for _, p := range bindings.ProjectsForRepository([]appsv1alpha1.Project{*projA, *projB}, "legacy") {
		got = append(got, reconcile.Request{NamespacedName: types.NamespacedName{Name: p.Name}})
	}
	if len(got) != 2 {
		t.Fatalf("expected fan-out to both projects, got %v", got)
	}
	// Verify projectsNaming helper directly against client.
	naming := projectsNaming(t.Context(), cl, "legacy")
	if len(naming) != 2 {
		t.Fatalf("expected projectsNaming to return 2 projects, got %v", naming)
	}
}

func TestSourceWorkspacePublishModePropagationAndLocalCleanup(t *testing.T) {
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "solo", UID: "uid-solo", Generation: 1, Finalizers: []string{appsv1alpha1.ProjectFinalizer}},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "Solo"},
	}
	repo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{"name": "solo-repo", "uid": "repo-uid"},
		"spec":     map[string]any{"connectionRef": "acme", "name": "solo-repo"},
		"status":   map[string]any{"defaultBranch": "main", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}}
	w := newMonoWorkspace(t, p, repo)

	// Start repo-less: creates sws-local-*.
	if err := w.reconcile(t, "solo"); err != nil {
		t.Fatal(err)
	}
	localName := w.project(t, "solo").Spec.SourceWorkspaceRef
	if localName == "" {
		t.Fatalf("expected unattached SourceWorkspaceRef created")
	}

	// Bind repository with pullRequest mode -> switches ref & deletes old sws-local-*.
	gotP := w.project(t, "solo")
	gotP.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{
		RepositoryRef: "solo-repo",
		Branch:        "main",
		Adopted:       true,
		PublishMode:   appsv1alpha1.SourcePublishModePullRequest,
		BaseBranch:    "develop",
	}
	if err := w.client.Update(t.Context(), gotP); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "solo"); err != nil {
		t.Fatal(err)
	}
	newName := w.project(t, "solo").Spec.SourceWorkspaceRef
	if newName == localName {
		t.Fatalf("expected SourceWorkspaceRef to switch from %q", localName)
	}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: localName}, &appsv1alpha1.SourceWorkspace{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected unreferenced local SourceWorkspace %q deleted, got %v", localName, err)
	}

	// Update publishMode & baseBranch -> propagated to existing SourceWorkspace.
	gotP = w.project(t, "solo")
	gotP.Spec.Repository.PublishMode = appsv1alpha1.SourcePublishModeDirect
	gotP.Spec.Repository.BaseBranch = "main"
	if err := w.client.Update(t.Context(), gotP); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcile(t, "solo"); err != nil {
		t.Fatal(err)
	}
	var sws appsv1alpha1.SourceWorkspace
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: newName}, &sws); err != nil {
		t.Fatal(err)
	}
	if sws.Spec.PublishMode != appsv1alpha1.SourcePublishModeDirect || sws.Spec.BaseBranch != "main" {
		t.Fatalf("expected updated publishMode/baseBranch propagated, got %+v", sws.Spec)
	}
}
