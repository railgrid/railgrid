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
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/buildrun"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/pullcredential"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

var (
	templateGVK = schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Template"}
	commitGVK   = repositoryCommitGVK
)

// newFullWorkspace is newWorkspace knowing every kind the reconciler's newer
// passes read: Templates, commits and build requests.
func newFullWorkspace(t *testing.T, objects ...client.Object) *workspace {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		InstanceGVK, bindings.RepositoryGVK, connectionGVK, templateGVK, commitGVK, repositoryBuildStatusGVK,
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

// scaffoldTemplate is a Template with a scaffold and a build workflow.
func scaffoldTemplate(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1", "kind": "Template",
		"metadata": map[string]any{"name": name},
		"spec": map[string]any{"development": map[string]any{
			"components": map[string]any{"web": map[string]any{"workspacePath": "web", "port": "3000"}},
			"scaffold":   map[string]any{"repository": "github.com/acme/scaffold", "ref": "v1"},
			"build":      map[string]any{"workflowPath": ".github/workflows/build.yml"},
		}},
	}}
}

func scaffoldFetch(calls *int) func(context.Context, string, string) ([]appsworkspace.File, error) {
	return func(context.Context, string, string) ([]appsworkspace.File, error) {
		*calls++
		return []appsworkspace.File{
			{Path: "web/package.json", Content: "{}"},
			{Path: "web/index.js", Content: "console.log('hi')"},
			{Path: ".github/workflows/build.yml", Content: "on: push"},
		}, nil
	}
}

func readWorkingCopy(t *testing.T, w *workspace, files *appsworkspace.FileStore, p *appsv1alpha1.Project) []string {
	t.Helper()
	ctx := appsworkspace.ContextWithLedger(t.Context(), projectledger.FromControllerClient(w.client))
	list, err := files.ListFiles(ctx, workingCopy(testCluster, p), appsworkspace.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range list.Files {
		out = append(out, f.Path)
	}
	return out
}

// A new project with a Template gets the scaffold in its working copy,
// marked uncommitted in the same write, once: status.seed records it.
func TestReconcileSeedsTheScaffold(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Repository = nil
	w := newFullWorkspace(t, p, scaffoldTemplate("application"))
	files := appsworkspace.NewFileStore(t.TempDir())
	files.RequireContextLedger()
	fetched := 0
	r := &Reconciler{Files: files, Fetch: scaffoldFetch(&fetched)}
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	got := w.project(t, "shop")
	if got.Status.Seed == nil || got.Status.Seed.Template != "application" {
		t.Fatalf("status.seed %+v", got.Status.Seed)
	}
	seeded := meta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.ProjectConditionSourceSeeded)
	if seeded == nil || seeded.Status != metav1.ConditionTrue || !strings.Contains(seeded.Message, "3 files") {
		t.Errorf("SourceSeeded %+v", seeded)
	}
	if paths := readWorkingCopy(t, w, files, got); len(paths) != 3 {
		t.Errorf("working copy %v", paths)
	}
	if ws := got.Status.Workspace; ws == nil || len(ws.UncommittedPaths) != 3 {
		t.Errorf("uncommitted paths %+v, want every seeded file in the transaction's own ledger write", ws)
	}
	// Seeded once per Template.
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	if fetched != 1 {
		t.Errorf("fetched the scaffold %d times", fetched)
	}
}

// A project that imports a Repository gets its tree once it holds the claim
// and the Repository is Ready, then the Template's build workflow.
func TestReconcileImportsAnAdoptedRepository(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Repository.Adopted = true
	repo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{"name": "shop", "uid": "repo-uid"},
		"spec":     map[string]any{"connectionRef": "acme", "name": "shop"},
		"status":   map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}}
	w := newFullWorkspace(t, p, repo, scaffoldTemplate("application"))
	files := appsworkspace.NewFileStore(t.TempDir())
	files.RequireContextLedger()
	fetched := 0
	var asked codecommit.CheckoutRequest
	r := &Reconciler{Files: files, Fetch: scaffoldFetch(&fetched), Checkout: func(_ context.Context, req codecommit.CheckoutRequest) (codecommit.Checkout, error) {
		asked = req
		return codecommit.Checkout{Ref: "main", CommitSHA: "abc123", Files: []codecommit.CheckoutFile{{Path: "web/server.go", Content: "package main"}}}, nil
	}}
	// The added build workflow is then committed, which this workspace's
	// code add-on cannot answer: that is retried, the seed is not.
	if _, err := w.reconcileWith(t, r, "shop"); err != nil && err != errRetry {
		t.Fatal(err)
	}
	if asked.RepositoryUID != "repo-uid" || asked.RepositoryRef != "shop" {
		t.Errorf("checkout %+v", asked)
	}
	got := w.project(t, "shop")
	if s := got.Status.Seed; s == nil || s.RepositoryUID != "repo-uid" || s.CommitSHA != "abc123" || s.Template != "application" {
		t.Fatalf("status.seed %+v", got.Status.Seed)
	}
	paths := strings.Join(readWorkingCopy(t, w, files, got), ",")
	if !strings.Contains(paths, "web/server.go") || !strings.Contains(paths, ".github/workflows/build.yml") || strings.Contains(paths, "web/index.js") {
		t.Errorf("working copy %s, want the imported tree and the build workflow only", paths)
	}
}

// A seed that fails is a condition, and retried; nothing is rolled back.
func TestReconcileReportsAFailedSeed(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Repository = nil
	w := newFullWorkspace(t, p, scaffoldTemplate("application"))
	files := appsworkspace.NewFileStore(t.TempDir())
	files.RequireContextLedger()
	r := &Reconciler{Files: files, Fetch: func(context.Context, string, string) ([]appsworkspace.File, error) {
		return nil, context.DeadlineExceeded
	}}
	if _, err := w.reconcileWith(t, r, "shop"); err == nil {
		t.Fatal("a failed seed was not retried")
	}
	got := w.project(t, "shop")
	seeded := meta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.ProjectConditionSourceSeeded)
	if seeded == nil || seeded.Status != metav1.ConditionFalse || seeded.Reason != seedFailedReason {
		t.Errorf("SourceSeeded %+v", seeded)
	}
	if got.Status.Seed != nil && got.Status.Seed.Template != "" {
		t.Errorf("a failed seed was recorded: %+v", got.Status.Seed)
	}
	if got.DeletionTimestamp != nil {
		t.Error("the project was deleted")
	}
}

// The CI run of the current commit is asked for by one RepositoryBuildStatus
// the project owns, mirrored into status.build, and the request deleted.
func TestReconcileObservesTheBuildOfTheCurrentCommit(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	commit := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "RepositoryCommit",
		"metadata": map[string]any{"name": "c1", "labels": map[string]any{codev1alpha1.LabelRepository: "shop"}},
		"spec":     map[string]any{"repositoryRef": "shop"},
		"status":   map[string]any{"phase": "Succeeded", "commitSHA": "abc123"},
	}}
	stale := buildrun.Request(p, "shop", buildrun.DefaultWorkflow, "old")
	w := newFullWorkspace(t, p, scaffoldTemplate("application"), commit, stale)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	r := &Reconciler{Now: func() time.Time { return now }}
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	name := buildrun.RequestName(p, "abc123", "build.yml")
	request, err := w.get(t, repositoryBuildStatusGVK, name)
	if err != nil {
		t.Fatalf("the build request: %v", err)
	}
	if owners := request.GetOwnerReferences(); len(owners) != 1 || owners[0].UID != p.UID {
		t.Errorf("request owners %v", owners)
	}
	if _, err := w.get(t, repositoryBuildStatusGVK, stale.GetName()); !apierrors.IsNotFound(err) {
		t.Errorf("the request of another commit: %v", err)
	}
	if b := w.project(t, "shop").Status.Build; b == nil || b.Request != name || b.CommitSHA != "abc123" || b.Workflow != "build.yml" {
		t.Fatalf("status.build %+v", b)
	}

	// The code add-on answers: a run still going.
	request.Object["status"] = map[string]any{"phase": "Succeeded", "run": map[string]any{"found": true, "runID": int64(7), "status": "in_progress"}}
	if err := w.client.Update(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	result, err := w.reconcileWith(t, r, "shop")
	if err != nil {
		t.Fatal(err)
	}
	b := w.project(t, "shop").Status.Build
	if b == nil || b.Request != "" || b.Run == nil || b.Run.RunID != 7 || b.Run.Status != "in_progress" {
		t.Fatalf("status.build %+v", b)
	}
	if _, err := w.get(t, repositoryBuildStatusGVK, name); !apierrors.IsNotFound(err) {
		t.Errorf("the answered request: %v", err)
	}
	if result.RequeueAfter <= 0 || result.RequeueAfter > buildPollInterval {
		t.Errorf("requeue after %v, want the git host asked again within %v", result.RequeueAfter, buildPollInterval)
	}

	// Asked again once the interval passed.
	now = now.Add(buildPollInterval + time.Second)
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.get(t, repositoryBuildStatusGVK, name); err != nil {
		t.Errorf("the run in progress was not asked about again: %v", err)
	}
}

// A pull credential no binding names any more is deleted, and a Secret of
// the credential's name this project does not own is neither handed over
// nor renewed.
func TestReconcilePullCredentialOwnership(t *testing.T) {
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
	controller := true
	owner := []metav1.OwnerReference{{APIVersion: appsv1alpha1.SchemeGroupVersion.String(), Kind: "Project", Name: "shop", UID: p.UID, Controller: &controller}}
	orphan := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: pullcredential.SourceSecretName("shop-old"), Namespace: pullcredential.Namespace,
		Labels: map[string]string{appsv1alpha1.OwnerLabel: appsv1alpha1.Owner}, OwnerReferences: owner,
	}}
	foreign := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: pullcredential.SourceSecretName("shop-prod"), Namespace: pullcredential.Namespace,
			Labels: map[string]string{appsv1alpha1.OwnerLabel: appsv1alpha1.Owner}},
		Data: map[string][]byte{pullcredential.DockerConfigKey: []byte(`{"auths":{"ghcr.io":{}}}`)},
	}
	w := newFullWorkspace(t, p, orphan, foreign)
	if _, err := w.reconcileWith(t, &Reconciler{}, "shop"); err != nil {
		t.Fatal(err)
	}
	if err := w.client.Get(t.Context(), client.ObjectKeyFromObject(orphan), &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Errorf("a credential no binding names: %v", err)
	}
	if err := w.client.Get(t.Context(), client.ObjectKeyFromObject(foreign), &corev1.Secret{}); err != nil {
		t.Errorf("a Secret the project does not own was deleted: %v", err)
	}
	status := w.project(t, "shop").Status.Environments[0].Bindings[0]
	if !strings.Contains(status.Outputs[pullCredentialOutput], "not this project's") {
		t.Errorf("binding status %+v", status)
	}
	inst, err := w.get(t, InstanceGVK, "shop-prod")
	if err != nil {
		t.Fatal(err)
	}
	if ref, _, _ := unstructured.NestedString(inst.Object, "spec", "imagePullSecretRef", "name"); ref != "" {
		t.Errorf("a foreign Secret was handed over: %q", ref)
	}
}

// buildFixture is a project with a Template that declares a build workflow,
// one succeeded commit, and a reconciler on a clock the test moves.
func buildFixture(t *testing.T) (*workspace, *Reconciler, *time.Time, *appsv1alpha1.Project) {
	t.Helper()
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	commit := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "RepositoryCommit",
		"metadata": map[string]any{"name": "c1", "labels": map[string]any{codev1alpha1.LabelRepository: "shop"}},
		"spec":     map[string]any{"repositoryRef": "shop"},
		"status":   map[string]any{"phase": "Succeeded", "commitSHA": "abc123"},
	}}
	tmpl := scaffoldTemplate("application")
	_ = unstructured.SetNestedField(tmpl.Object, "", "spec", "development", "build", "workflowPath")
	w := newFullWorkspace(t, p, tmpl, commit)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	r := &Reconciler{Now: func() time.Time { return now }}
	return w, r, &now, p
}

// answer has the code add-on answer the project's build request.
func answer(t *testing.T, w *workspace, name string, status map[string]any) {
	t.Helper()
	request, err := w.get(t, repositoryBuildStatusGVK, name)
	if err != nil {
		t.Fatalf("the build request %s: %v", name, err)
	}
	request.Object["status"] = status
	if err := w.client.Update(t.Context(), request); err != nil {
		t.Fatal(err)
	}
}

// A run the git host has not registered yet is asked about again, until a
// bound after the commit was first asked about; then the commit has no run.
func TestReconcileAsksAgainForARunNotFoundYet(t *testing.T) {
	w, r, now, p := buildFixture(t)
	name := buildrun.RequestName(p, "abc123", buildrun.DefaultWorkflow)
	reconcileOK := func() reconcile.Result {
		t.Helper()
		result, err := w.reconcileWith(t, r, "shop")
		if err != nil && err != errRetry {
			t.Fatal(err)
		}
		return result
	}
	reconcileOK()
	answer(t, w, name, map[string]any{"phase": "Succeeded", "run": map[string]any{"found": false}})
	if result := reconcileOK(); result.RequeueAfter <= 0 || result.RequeueAfter > buildPollInterval {
		t.Fatalf("requeue %v, want the run asked about again", result.RequeueAfter)
	}
	*now = now.Add(buildPollInterval + time.Second)
	reconcileOK()
	if _, err := w.get(t, repositoryBuildStatusGVK, name); err != nil {
		t.Fatalf("not asked again: %v", err)
	}
	// Past the bound, "no run" is the answer.
	*now = now.Add(buildNotFoundBound)
	answer(t, w, name, map[string]any{"phase": "Succeeded", "run": map[string]any{"found": false}})
	if result := reconcileOK(); result.RequeueAfter != 0 {
		t.Errorf("requeue %v after the bound", result.RequeueAfter)
	}
	*now = now.Add(time.Hour)
	reconcileOK()
	if _, err := w.get(t, repositoryBuildStatusGVK, name); err == nil {
		t.Error("a settled commit was asked about again")
	}
}

// A lookup that fails on every workflow is retried from the first one,
// backing off.
func TestReconcileRetriesAFailedLookupFromThePrimaryWorkflow(t *testing.T) {
	w, r, now, p := buildFixture(t)
	primary := buildrun.RequestName(p, "abc123", buildrun.DefaultWorkflow)
	legacy := buildrun.RequestName(p, "abc123", buildrun.LegacyWorkflow)
	step := func() reconcile.Result {
		t.Helper()
		result, err := w.reconcileWith(t, r, "shop")
		if err != nil && err != errRetry {
			t.Fatal(err)
		}
		return result
	}
	step()
	answer(t, w, primary, map[string]any{"phase": "Failed"})
	step() // moves on to the legacy workflow
	step()
	answer(t, w, legacy, map[string]any{"phase": "Failed"})
	first := step()
	b := w.project(t, "shop").Status.Build
	if b == nil || b.Error != BuildUnavailable || b.FailedLookups != 1 || b.Workflow != buildrun.DefaultWorkflow {
		t.Fatalf("status.build %+v", b)
	}
	*now = now.Add(first.RequeueAfter + time.Second)
	step()
	answer(t, w, primary, map[string]any{"phase": "Failed"})
	step()
	step()
	answer(t, w, legacy, map[string]any{"phase": "Failed"})
	second := step()
	if second.RequeueAfter <= first.RequeueAfter {
		t.Errorf("no backoff: %v then %v", first.RequeueAfter, second.RequeueAfter)
	}
}

// adoptedRepository is a Ready, unclaimed Repository to import.
func adoptedRepository() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{"name": "shop", "uid": "repo-uid"},
		"spec":     map[string]any{"connectionRef": "acme", "name": "shop"},
		"status":   map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}}
}

// Two projects importing one Repository: the first claim wins, the second
// is told so and imports nothing.
func TestReconcileLosesTheClaimRace(t *testing.T) {
	first := newProject(t)
	first.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	first.Spec.Repository.Adopted = true
	second := newProject(t)
	second.Name, second.UID = "shop-again", "uid-2"
	second.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	second.Spec.Repository.Adopted = true
	second.Spec.Environments = nil
	w := newFullWorkspace(t, first, second, adoptedRepository(), scaffoldTemplate("application"))
	files := appsworkspace.NewFileStore(t.TempDir())
	files.RequireContextLedger()
	checkouts := 0
	fetched := 0
	r := &Reconciler{Files: files, Fetch: scaffoldFetch(&fetched), Checkout: func(context.Context, codecommit.CheckoutRequest) (codecommit.Checkout, error) {
		checkouts++
		return codecommit.Checkout{CommitSHA: "abc"}, nil
	}}
	if _, err := w.reconcileWith(t, r, "shop"); err != nil && err != errRetry {
		t.Fatal(err)
	}
	if _, err := w.reconcileWith(t, r, "shop-again"); err != nil && err != errRetry {
		t.Fatal(err)
	}
	got := w.project(t, "shop-again")
	claimed := meta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.ProjectConditionRepositoryClaimed)
	seeded := meta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.ProjectConditionSourceSeeded)
	if claimed == nil || claimed.Reason != "ClaimedByAnotherProject" || seeded == nil || seeded.Reason != seedNoClaimReason {
		t.Errorf("the loser's conditions: claimed %+v seeded %+v", claimed, seeded)
	}
	if checkouts != 1 {
		t.Errorf("%d imports, want the winner's only", checkouts)
	}
}

// A working copy written before the import is not overwritten; one written
// by the import itself, whose record was lost, is recorded as the import.
func TestReconcileTellsAWriteBeforeTheSeedFromALostRecord(t *testing.T) {
	for _, tc := range []struct {
		name      string
		importing *appsv1alpha1.ProjectSeedImport
		wantSHA   string
		message   string
	}{
		{name: "someone wrote first", message: "already has content"},
		{name: "the import landed, its record did not", importing: &appsv1alpha1.ProjectSeedImport{RepositoryUID: "repo-uid", CommitSHA: "abc"}, wantSHA: "abc", message: "Imported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProject(t)
			p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
			p.Spec.Repository.Adopted = true
			p.Spec.Template = nil
			p.Spec.Environments = nil
			p.Status.Workspace = &appsv1alpha1.ProjectWorkspaceStatus{SourceRevision: 2}
			p.Status.Seed = &appsv1alpha1.ProjectSeedStatus{Importing: tc.importing}
			repo := adoptedRepository()
			repo.SetLabels(map[string]string{bindings.ProjectLabel: "shop"})
			repo.SetAnnotations(map[string]string{bindings.RepositoryProjectUIDAnnotation: "uid-1", bindings.RepositoryAdoptedAnnotation: "true"})
			w := newFullWorkspace(t, p, repo)
			files := appsworkspace.NewFileStore(t.TempDir())
			files.RequireContextLedger()
			r := &Reconciler{Files: files, Checkout: func(context.Context, codecommit.CheckoutRequest) (codecommit.Checkout, error) {
				t.Error("a written working copy was imported over")
				return codecommit.Checkout{}, nil
			}}
			if _, err := w.reconcileWith(t, r, "shop"); err != nil && err != errRetry {
				t.Fatal(err)
			}
			got := w.project(t, "shop")
			if s := got.Status.Seed; s == nil || s.RepositoryUID != "repo-uid" || s.CommitSHA != tc.wantSHA || s.Importing != nil {
				t.Errorf("status.seed %+v", got.Status.Seed)
			}
			seeded := meta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.ProjectConditionSourceSeeded)
			if seeded == nil || !strings.Contains(seeded.Message, tc.message) {
				t.Errorf("SourceSeeded %+v", seeded)
			}
		})
	}
}
