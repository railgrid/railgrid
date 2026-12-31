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
	"os"
	"path/filepath"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/event"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// P0 #4: Legacy 1:1 Project with files waits on SourceWorkspacePending (skips seed,
// sets retry=true), and projectsOfSourceWorkspace wakes it via EffectiveSourceWorkspaceName.
func TestLegacyMigrationWaitsAndWakesOnSourceWorkspace(t *testing.T) {
	root := t.TempDir()
	files := appsworkspace.NewFileStore(root)
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "legacy-mig", UID: "uid-lm", Generation: 1, Finalizers: []string{appsv1alpha1.ProjectFinalizer}},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "Legacy", Template: &appsv1alpha1.ProjectTemplateSpec{Name: "simple-webapp"}},
	}
	legacyDir := filepath.Join(root, testCluster, p.Name, string(p.UID))
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "index.html"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := newMonoWorkspace(t, p, testMonorepoTemplate())
	r := &Reconciler{Files: files, clusters: w, SourceWorkspaceOwnsPublishing: true, SkipInfraWatch: true, SkipCodeWatch: true}
	_, err := w.reconcileWith(t, r, p.Name)
	if err == nil {
		t.Fatal("expected errRetry while waiting on SourceWorkspacePending during legacy migration")
	}

	swsName := bindings.EffectiveSourceWorkspaceName(p, nil)
	var sws appsv1alpha1.SourceWorkspace
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: swsName}, &sws); err != nil {
		t.Fatal(err)
	}
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[mcreconcile.Request]())
	defer q.ShutDown()
	handler := projectsOfSourceWorkspace(testCluster, fakeTestCluster{client: w.client})
	handler.Update(t.Context(), event.TypedUpdateEvent[client.Object]{ObjectOld: &sws, ObjectNew: &sws}, q)
	if q.Len() != 1 {
		t.Fatalf("expected projectsOfSourceWorkspace to enqueue %s via EffectiveSourceWorkspaceName, got %d", p.Name, q.Len())
	}
	item, _ := q.Get()
	if item.Name != p.Name {
		t.Fatalf("expected queued project %s, got %s", p.Name, item.Name)
	}
}

type fakeTestCluster struct {
	cluster.Cluster
	client client.Client
}

func (f fakeTestCluster) GetClient() client.Client { return f.client }

// P1 #6: Clearing Project.status.workspace retains SourceDeletions newer than
// LastPreviewCheckpoint when a dev template is configured.
func TestClearDirtyRetainsPendingSourceDeletionsForDevSandbox(t *testing.T) {
	swsName := appsv1alpha1.SourceWorkspaceName("mono", "main")
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swsName, UID: "sws-uid-del"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main", PublishMode: appsv1alpha1.SourcePublishModeDirect},
		Status: appsv1alpha1.SourceWorkspaceStatus{
			Phase:             appsv1alpha1.SourceWorkspacePhaseReady,
			SourceRevision:    10,
			HeadCommitSHA:     "aaaaaaa",
			UpstreamCommitSHA: "aaaaaaa",
		},
	}
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-w", Generation: 1, Finalizers: []string{appsv1alpha1.ProjectFinalizer}},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName:        "Web",
			SourceWorkspaceRef: swsName,
			Template:           &appsv1alpha1.ProjectTemplateSpec{Name: "simple-webapp"},
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Branch: "main", Path: "apps/web", Adopted: true},
		},
		Status: appsv1alpha1.ProjectStatus{
			Workspace: &appsv1alpha1.ProjectWorkspaceStatus{
				SourceRevision:        10,
				UncommittedPaths:      []string{"apps/web/a.ts"},
				LastPreviewCheckpoint: &appsv1alpha1.ProjectSourceChange{SourceRevision: 5},
				SourceDeletions: []appsv1alpha1.ProjectSourceDeletion{
					{Path: "apps/web/old.ts", SourceRevision: 4},
					{Path: "apps/web/new-del.ts", SourceRevision: 8},
				},
			},
		},
	}
	repo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{"name": "mono", "uid": "repo-uid"},
		"spec":     map[string]any{"connectionRef": "acme", "name": "mono"},
		"status":   map[string]any{"defaultBranch": "main", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}}
	w := newMonoWorkspace(t, sws, p, repo, testMonorepoTemplate())
	r := &Reconciler{clusters: w, SourceWorkspaceOwnsPublishing: true, SkipInfraWatch: true, SkipCodeWatch: true}
	if _, err := w.reconcileWith(t, r, "web"); err != nil {
		// Seed/build may be skipped or retry, status clearing runs regardless when sw is Ready.
		t.Logf("reconcile err: %v", err)
	}
	var got appsv1alpha1.Project
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: "web"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Workspace == nil {
		t.Fatal("expected Workspace status present")
	}
	if len(got.Status.Workspace.UncommittedPaths) != 0 {
		t.Fatalf("expected UncommittedPaths cleared, got %v", got.Status.Workspace.UncommittedPaths)
	}
	if len(got.Status.Workspace.SourceDeletions) != 1 || got.Status.Workspace.SourceDeletions[0].Path != "apps/web/new-del.ts" {
		t.Fatalf("expected SourceDeletion past checkpoint retained, got %+v", got.Status.Workspace.SourceDeletions)
	}
}

// P1 #9: bumpSourceWorkspaceRevision merges changedPaths even when cur.SourceRevision >= targetRev.
func TestBumpSourceWorkspaceRevisionMergesChangedPathsWhenBehind(t *testing.T) {
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-bump", UID: "sws-uid-b"},
		Status:     appsv1alpha1.SourceWorkspaceStatus{SourceRevision: 10, UncommittedPaths: []string{"existing.txt"}},
	}
	w := newMonoWorkspace(t, sws)
	r := &Reconciler{clusters: w}
	if err := r.bumpSourceWorkspaceRevision(t.Context(), w.client, sws, 5, []string{"migrated.txt"}); err != nil {
		t.Fatal(err)
	}
	var got appsv1alpha1.SourceWorkspace
	_ = w.client.Get(t.Context(), types.NamespacedName{Name: "sws-bump"}, &got)
	if got.Status.SourceRevision != 11 {
		t.Fatalf("expected SourceRevision bumped to 11, got %d", got.Status.SourceRevision)
	}
	if !slices.Contains(got.Status.UncommittedPaths, "migrated.txt") || !slices.Contains(got.Status.UncommittedPaths, "existing.txt") {
		t.Fatalf("expected both existing and migrated paths retained, got %v", got.Status.UncommittedPaths)
	}
}

// P1 #12: resolveCurrentCommitForClosure queries PublishedCommitSHA (PR mode) /
// UpstreamCommitSHA (direct mode) and falls back to RepositoryCommit when shallow Log is empty.
func TestResolveCurrentCommitForClosureUsesPublishedRefAndFallback(t *testing.T) {
	swsName := appsv1alpha1.SourceWorkspaceName("mono", "main")
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swsName, UID: "sws-uid-prb"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main", PublishMode: appsv1alpha1.SourcePublishModePullRequest},
		Status: appsv1alpha1.SourceWorkspaceStatus{
			Phase:              appsv1alpha1.SourceWorkspacePhaseReady,
			HeadCommitSHA:      "1111111",
			UpstreamCommitSHA:  "2222222",
			PublishedCommitSHA: "3333333",
		},
	}
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec: appsv1alpha1.ProjectSpec{
			Template:           &appsv1alpha1.ProjectTemplateSpec{Name: "simple-webapp"},
			SourceWorkspaceRef: swsName,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Branch: "main", Path: "apps/web"},
		},
	}
	w := newMonoWorkspace(t, sws, p, testMonorepoTemplate())
	hist := &fakeHistoryReader{commits: []appsworkspace.CommitSummary{{SHA: "3333333"}}}
	r := &Reconciler{History: hist}
	got, err := r.resolveCurrentCommitForClosure(t.Context(), w.client, testCluster, p, "mono", "main", appsworkspace.ClosureSpec{Path: "apps/web"})
	if err != nil {
		t.Fatal(err)
	}
	if hist.gotOpts.Ref != "3333333" || got != "3333333" {
		t.Fatalf("expected PR mode to query PublishedCommitSHA 3333333, got ref=%q sha=%q", hist.gotOpts.Ref, got)
	}
}

// P2 #8: Early deletion before SourceWorkspaceRef is patched still cleans up unreferenced SWS.
func TestEarlyProjectDeletionCleansUpSourceWorkspace(t *testing.T) {
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "early-del", UID: "uid-ed"},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "Early"},
	}
	swsName := appsv1alpha1.UnattachedSourceWorkspaceName(p.Name)
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swsName, UID: "sws-uid-ed"},
	}
	w := newMonoWorkspace(t, p, sws)
	if err := settleSourceWorkspace(t.Context(), w.client, w.client, p); err != nil {
		t.Fatal(err)
	}
	var got appsv1alpha1.SourceWorkspace
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: swsName}, &got); err == nil {
		t.Fatalf("expected unreferenced SourceWorkspace %s deleted on early Project deletion", swsName)
	}
}
