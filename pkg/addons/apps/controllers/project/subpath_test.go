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
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/buildrun"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

// A monorepo project with spec.repository.subPath imports only files under
// that subdirectory (stripped to the working copy root), does not write a
// workflow file inside the subdirectory, and commits writes and deletions
// strictly prefixed back under subPath.
func TestReconcileSubPathImportAndCommit(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Repository.Adopted = true
	p.Spec.Repository.SubPath = "addons/billing"
	p.Spec.Environments = nil

	repo := adoptedRepository()
	code := &codeAddon{}
	server := httptest.NewServer(code)
	t.Cleanup(server.Close)

	w := newFullWorkspace(t, p, repo, scaffoldTemplate("application"))
	w.config = &rest.Config{Host: server.URL + "/clusters/" + testCluster}
	files := appsworkspace.NewFileStore(t.TempDir())
	files.RequireContextLedger()
	fetched := 0
	r := &Reconciler{
		Files: files,
		Fetch: scaffoldFetch(&fetched),
		Checkout: func(_ context.Context, _ codecommit.CheckoutRequest) (codecommit.Checkout, error) {
			return codecommit.Checkout{
				Ref:       "main",
				CommitSHA: "abc123",
				Files: []codecommit.CheckoutFile{
					{Path: "README.md", Content: "monorepo root"},
					{Path: "addons/billing/go.mod", Content: "module billing\n"},
					{Path: "addons/billing/main.go", Content: "package main\n"},
					{Path: "addons/billing-extra/main.go", Content: "package extra\n"},
					{Path: "addons/other/secret.go", Content: "package other\n"},
				},
			}, nil
		},
	}

	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	got := w.project(t, "shop")
	paths := readWorkingCopy(t, w, files, got)
	slices.Sort(paths)
	if !slices.Equal(paths, []string{"go.mod", "main.go"}) {
		t.Fatalf("working copy = %v, want only [go.mod main.go]", paths)
	}
	if fetched != 0 {
		t.Errorf("fetched scaffold %d times for adopted monorepo subPath, want 0", fetched)
	}
	if len(code.calls) != 0 {
		t.Errorf("unexpected commit calls right after clean import: %v", code.calls)
	}

	// Modify main.go and delete go.mod in the working copy, then reconcile.
	ctx := appsworkspace.ContextWithLedger(t.Context(), projectledger.FromControllerClient(w.client))
	scope := workingCopy(testCluster, got)
	if _, err := files.PutFile(ctx, scope, appsworkspace.PutOptions{Path: "main.go", Data: []byte("package main // v2\n")}); err != nil {
		t.Fatal(err)
	}
	if _, err := files.AddUncommittedPaths(ctx, scope, []string{"main.go"}); err != nil {
		t.Fatal(err)
	}
	goMod, err := files.ReadFile(ctx, scope, appsworkspace.ReadOptions{Path: "go.mod"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := files.DeleteFile(ctx, scope, appsworkspace.DeleteOptions{Path: "go.mod", ExpectedVersion: goMod.Version}); err != nil {
		t.Fatal(err)
	}

	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	if verbs := code.verbs(); !slices.Equal(verbs, []string{codecommit.StageBundleAction, codecommit.Action}) {
		t.Fatalf("code verbs = %v, want stage then commit", verbs)
	}
	stagedFiles, _ := code.calls[0].input["files"].([]any)
	if len(stagedFiles) != 2 {
		t.Fatalf("staged files = %v, want 2", stagedFiles)
	}
	var gotWrites, gotDeletes []string
	for _, raw := range stagedFiles {
		f := raw.(map[string]any)
		if del, _ := f["delete"].(bool); del {
			gotDeletes = append(gotDeletes, f["path"].(string))
		} else {
			gotWrites = append(gotWrites, f["path"].(string))
		}
	}
	if !slices.Equal(gotWrites, []string{"addons/billing/main.go"}) || !slices.Equal(gotDeletes, []string{"addons/billing/go.mod"}) {
		t.Errorf("wire paths writes=%v deletes=%v, want [addons/billing/main.go] and [addons/billing/go.mod]", gotWrites, gotDeletes)
	}
	msg, _ := code.calls[1].input["message"].(string)
	if !strings.Contains(msg, "addons/billing/main.go") || !strings.Contains(msg, "addons/billing/go.mod") {
		t.Errorf("commit message %q did not reference subPath-scoped paths", msg)
	}

	// Local pending commit keeps working-copy paths so settlement clears them.
	got = w.project(t, "shop")
	if got.Status.Workspace == nil || got.Status.Workspace.PendingCommit == nil {
		t.Fatalf("missing pending commit in status: %+v", got.Status.Workspace)
	}
	pending := got.Status.Workspace.PendingCommit
	if !slices.Equal(pending.Paths, []string{"go.mod", "main.go"}) {
		t.Errorf("pending local paths = %v, want [go.mod main.go]", pending.Paths)
	}
	landed := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": "shop"},
		"status": map[string]any{"phase": commitPhaseSucceeded, "commitSHA": strings.Repeat("e", 40)},
	}}
	landed.SetGroupVersionKind(repositoryCommitGVK)
	landed.SetName(pending.Name)
	if err := w.client.Create(t.Context(), landed); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	got = w.project(t, "shop")
	if got.Status.Workspace != nil && (got.Status.Workspace.PendingCommit != nil || len(got.Status.Workspace.UncommittedPaths) != 0) {
		t.Errorf("unsettled workspace after commit landed: %+v", got.Status.Workspace)
	}
}

// A monorepo subPath project checks its per-subPath workflow first and falls
// back cleanly to the shared root build workflow when the per-subPath file
// does not exist.
func TestReconcileSubPathBuildWorkflowFallback(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	p.Spec.Repository.SubPath = "addons/billing"
	p.Spec.Environments = nil

	commit := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1",
		"kind":       "RepositoryCommit",
		"metadata":   map[string]any{"name": "c1", "labels": map[string]any{codev1alpha1.LabelRepository: "shop"}},
		"spec":       map[string]any{"repositoryRef": "shop"},
		"status":     map[string]any{"phase": "Succeeded", "commitSHA": "abc123"},
	}}
	w := newFullWorkspace(t, p, scaffoldTemplate("application"), commit)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	r := &Reconciler{Now: func() time.Time { return now }}

	// Pass 1: requests per-subPath workflow build-addons-billing.yml.
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	subReq := buildrun.RequestName(p, "abc123", "build-addons-billing.yml")
	if _, err := w.get(t, repositoryBuildStatusGVK, subReq); err != nil {
		t.Fatalf("expected per-subPath build request %q: %v", subReq, err)
	}

	// Per-subPath workflow not found -> code marks Failed -> falls back to build.yml.
	answer(t, w, subReq, map[string]any{"phase": "Failed"})
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	rootReq := buildrun.RequestName(p, "abc123", "build.yml")
	if _, err := w.get(t, repositoryBuildStatusGVK, rootReq); err != nil {
		t.Fatalf("expected root fallback build request %q: %v", rootReq, err)
	}
	answer(t, w, rootReq, map[string]any{"phase": "Succeeded", "run": map[string]any{"found": true, "runID": int64(42), "status": "completed", "conclusion": "success"}})
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	b := w.project(t, "shop").Status.Build
	if b == nil || b.Workflow != "build.yml" || b.Run == nil || b.Run.RunID != 42 {
		t.Errorf("status.build = %+v, want build.yml run 42", b)
	}
}

// Invalid / traversal subPaths are rejected across repository claim, seed,
// build, and commit without creating a Repository or calling checkout/commit.
func TestReconcileRejectsTraversalSubPath(t *testing.T) {
	for _, bad := range []string{"/etc", "../escape", "addons/../other", ".", "..", "addons\\billing", "addons/billing/"} {
		t.Run(bad, func(t *testing.T) {
			p := newProject(t)
			p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
			p.Spec.Repository.SubPath = bad
			p.Spec.Environments = nil

			commit := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "code.railgrid.ai/v1alpha1",
				"kind":       "RepositoryCommit",
				"metadata":   map[string]any{"name": "c1", "labels": map[string]any{codev1alpha1.LabelRepository: "shop"}},
				"spec":       map[string]any{"repositoryRef": "shop"},
				"status":     map[string]any{"phase": "Succeeded", "commitSHA": "abc123"},
			}}
			w := newFullWorkspace(t, p, scaffoldTemplate("application"), commit)
			files := appsworkspace.NewFileStore(t.TempDir())
			files.RequireContextLedger()
			r := &Reconciler{
				Files: files,
				Checkout: func(context.Context, codecommit.CheckoutRequest) (codecommit.Checkout, error) {
					t.Fatalf("checkout called for invalid subPath %q", bad)
					return codecommit.Checkout{}, nil
				},
			}
			if _, err := w.reconcileWith(t, r, "shop"); err != nil {
				t.Fatal(err)
			}
			if _, err := w.get(t, bindings.RepositoryGVK, "shop"); !apierrors.IsNotFound(err) {
				t.Errorf("Repository created despite invalid subPath %q: %v", bad, err)
			}
			got := w.project(t, "shop")
			claimed := meta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.ProjectConditionRepositoryClaimed)
			if claimed == nil || claimed.Status != metav1.ConditionFalse || claimed.Reason != "InvalidSubPath" {
				t.Errorf("RepositoryClaimed = %+v, want InvalidSubPath", claimed)
			}
			seeded := meta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.ProjectConditionSourceSeeded)
			if seeded == nil || seeded.Status != metav1.ConditionFalse || seeded.Reason != seedFailedReason {
				t.Errorf("SourceSeeded = %+v, want SeedFailed", seeded)
			}
			buildList := &unstructured.UnstructuredList{}
			buildList.SetGroupVersionKind(repositoryBuildStatusGVK.GroupVersion().WithKind("RepositoryBuildStatusList"))
			if err := w.client.List(t.Context(), buildList); err != nil {
				t.Fatal(err)
			}
			if len(buildList.Items) != 0 {
				t.Errorf("created %d build requests for invalid subPath %q", len(buildList.Items), bad)
			}
		})
	}
}

// When a monorepo checkout reports global truncation (host tree truncation,
// file-count cap, or total-size cap — even on sibling directories outside
// subPath), importing into subPath fails closed without recording
// status.seed.importing or writing a partial tree.
func TestReconcileSubPathImportFailsClosedOnTruncation(t *testing.T) {
	for name, skipped := range map[string][]string{
		"tree truncated": {"(tree truncated by the host: repository has more entries than the tree API returns)"},
		"file-count cap": {"addons/other/file501.go (file-count cap)"},
		"total-size cap": {"addons/other/huge.txt (total-size cap)"},
		"more skipped":   {"(more paths skipped)"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProject(t)
			p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
			p.Spec.Repository.Adopted = true
			p.Spec.Repository.SubPath = "addons/billing"
			p.Spec.Environments = nil

			w := newFullWorkspace(t, p, adoptedRepository(), scaffoldTemplate("application"))
			files := appsworkspace.NewFileStore(t.TempDir())
			files.RequireContextLedger()
			r := &Reconciler{
				Files: files,
				Checkout: func(_ context.Context, _ codecommit.CheckoutRequest) (codecommit.Checkout, error) {
					return codecommit.Checkout{
						Ref:       "main",
						CommitSHA: "abc123",
						Files: []codecommit.CheckoutFile{
							{Path: "addons/billing/main.go", Content: "package main\n"},
						},
						Skipped: skipped,
					}, nil
				},
			}
			if _, err := w.reconcileWith(t, r, "shop"); err == nil {
				t.Fatalf("expected retryable error on truncated monorepo checkout (%s)", name)
			}
			got := w.project(t, "shop")
			if got.Status.Seed != nil && got.Status.Seed.Importing != nil {
				t.Errorf("status.seed.importing recorded despite truncation: %+v", got.Status.Seed.Importing)
			}
			seeded := meta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.ProjectConditionSourceSeeded)
			if seeded == nil || seeded.Status != metav1.ConditionFalse || seeded.Reason != seedFailedReason || !strings.Contains(seeded.Message, "truncated") {
				t.Errorf("SourceSeeded = %+v, want SeedFailed mentioning truncated", seeded)
			}
			if paths := readWorkingCopy(t, w, files, got); len(paths) != 0 {
				t.Errorf("working copy modified on truncated checkout: %v", paths)
			}
		})
	}
}
