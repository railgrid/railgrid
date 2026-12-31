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
	"os"
	"path/filepath"
	"testing"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

type fakeHistoryReader struct {
	head    string
	commits []appsworkspace.CommitSummary
	gotOpts appsworkspace.LogOptions
}

func (f *fakeHistoryReader) HeadCommit(context.Context, appsworkspace.SourceWorkspaceScope) (string, error) {
	return f.head, nil
}
func (f *fakeHistoryReader) Log(_ context.Context, _ appsworkspace.SourceWorkspaceScope, opts appsworkspace.LogOptions) ([]appsworkspace.CommitSummary, error) {
	f.gotOpts = opts
	return f.commits, nil
}
func (f *fakeHistoryReader) ReadAtCommit(context.Context, appsworkspace.SourceWorkspaceScope, string, string) ([]byte, error) {
	return nil, nil
}
func (f *fakeHistoryReader) ListTreeAtCommit(context.Context, appsworkspace.SourceWorkspaceScope, string, string) ([]appsworkspace.FileInfo, error) {
	return nil, nil
}
func (f *fakeHistoryReader) RestoreSubpath(context.Context, appsworkspace.SourceWorkspaceScope, string, string, []string) (appsworkspace.ReplaceTreeResult, error) {
	return appsworkspace.ReplaceTreeResult{}, nil
}

func TestReconcileBuildUsesHistoryReader(t *testing.T) {
	swsName := appsv1alpha1.SourceWorkspaceName("mono", "main")
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swsName, UID: "sws-uid-h"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main"},
		Status:     appsv1alpha1.SourceWorkspaceStatus{Phase: appsv1alpha1.SourceWorkspacePhaseReady, HeadCommitSHA: "abcdef1234567", UpstreamCommitSHA: "abcdef1234567"},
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
	hist := &fakeHistoryReader{
		head:    "abcdef1234567",
		commits: []appsworkspace.CommitSummary{{SHA: "abcdef1234567"}},
	}
	r := &Reconciler{History: hist}
	got, err := r.resolveCurrentCommitForClosure(t.Context(), w.client, testCluster, p, "mono", "main", appsworkspace.ClosureSpec{
		Path:         "apps/web",
		WorkflowFile: ".github/workflows/build-web.yaml",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "abcdef1234567" {
		t.Fatalf("expected commit from History.Log, got %q (P0 #1)", got)
	}
	if len(hist.gotOpts.ClosurePaths) == 0 || hist.gotOpts.ClosurePaths[0] != "apps/web" {
		t.Fatalf("expected path-scoped closure in History.Log, got %v", hist.gotOpts.ClosurePaths)
	}
}

func TestEnsureSourceWorkspaceMigratesLegacyFilesAndLocalFilesBeforeDelete(t *testing.T) {
	root := t.TempDir()
	files := appsworkspace.NewFileStore(root)

	// 1. Pre-upgrade legacy 1:1 Project dir (SourceWorkspaceRef == "").
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "legacy-app", UID: "uid-legacy", Generation: 1, Finalizers: []string{appsv1alpha1.ProjectFinalizer}},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "Legacy"},
		Status:     appsv1alpha1.ProjectStatus{Workspace: &appsv1alpha1.ProjectWorkspaceStatus{SourceRevision: 4}},
	}
	legacyScope := appsworkspace.Scope{Cluster: testCluster, ProjectName: p.Name, ProjectUID: string(p.UID)}
	legacyDir := filepath.Join(root, testCluster, p.Name, string(p.UID))
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "hello.txt"), []byte("from-legacy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := newMonoWorkspace(t, p)
	r := &Reconciler{Files: files, clusters: w}

	// First pass creates unattached SWS (Phase == "") and MUST NOT patch SourceWorkspaceRef yet.
	res, err := r.ensureSourceWorkspace(t.Context(), w.client, testCluster, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Spec.SourceWorkspaceRef != "" || res.condition == nil || res.condition.Reason != "SourceWorkspacePending" {
		t.Fatalf("expected migration to wait until SWS is Unattached/Ready, got ref=%q cond=%+v (P0 #6)", p.Spec.SourceWorkspaceRef, res.condition)
	}

	// Mark unattached SWS as Unattached (assign UID since fake client doesn't).
	swsName := bindings.EffectiveSourceWorkspaceName(p, nil)
	var sws appsv1alpha1.SourceWorkspace
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: swsName}, &sws); err != nil {
		t.Fatal(err)
	}
	sws.UID = "sws-uid-local"
	if err := w.client.Update(t.Context(), &sws); err != nil {
		t.Fatal(err)
	}
	sws.Status.Phase = appsv1alpha1.SourceWorkspacePhaseUnattached
	if err := w.client.Status().Update(t.Context(), &sws); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ensureSourceWorkspace(t.Context(), w.client, testCluster, p, nil); err != nil {
		t.Fatal(err)
	}
	if p.Spec.SourceWorkspaceRef != swsName {
		t.Fatalf("expected SourceWorkspaceRef patched to %q, got %q", swsName, p.Spec.SourceWorkspaceRef)
	}
	newScope := appsworkspace.Scope{Cluster: testCluster, SourceWorkspaceName: sws.Name, SourceWorkspaceUID: string(sws.UID)}
	data, err := os.ReadFile(filepath.Join(root, "sourceworkspaces", testCluster, sws.Name, string(sws.UID), "hello.txt"))
	if err != nil || string(data) != "from-legacy\n" {
		t.Fatalf("legacy file not migrated: data=%q err=%v (P0 #6)", string(data), err)
	}
	if rev, _ := files.LocalTreeRevision(t.Context(), newScope); rev != 4 {
		t.Fatalf("expected tree revision seeded to 4, got %d", rev)
	}
	_ = legacyScope

	// 2. Bind repository (set-repository): must migrate from sws-local-* BEFORE deleting old SWS (P0 #5).
	repo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{"name": "new-repo", "uid": "repo-uid"},
		"spec":     map[string]any{"connectionRef": "acme", "name": "new-repo"},
		"status":   map[string]any{"defaultBranch": "main", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}}
	if err := w.client.Create(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	p.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "new-repo", Branch: "main", Adopted: true}
	if err := w.client.Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	newSWSName := bindings.EffectiveSourceWorkspaceName(p, repo)
	if _, err := r.ensureSourceWorkspace(t.Context(), w.client, testCluster, p, repo); err != nil {
		t.Fatal(err)
	}
	if p.Spec.SourceWorkspaceRef != swsName {
		t.Fatalf("must not switch away before target SWS is Ready (P0 #5)")
	}
	var newSWS appsv1alpha1.SourceWorkspace
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: newSWSName}, &newSWS); err != nil {
		t.Fatal(err)
	}
	newSWS.UID = "sws-uid-new"
	if err := w.client.Update(t.Context(), &newSWS); err != nil {
		t.Fatal(err)
	}
	newSWS.Status.Phase = appsv1alpha1.SourceWorkspacePhaseReady
	if err := w.client.Status().Update(t.Context(), &newSWS); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ensureSourceWorkspace(t.Context(), w.client, testCluster, p, repo); err != nil {
		t.Fatal(err)
	}
	migratedPath := filepath.Join(root, "sourceworkspaces", testCluster, newSWS.Name, string(newSWS.UID), "hello.txt")
	if got, err := os.ReadFile(migratedPath); err != nil || string(got) != "from-legacy\n" {
		t.Fatalf("local file lost across set-repository: got=%q err=%v (P0 #5)", string(got), err)
	}
}

func TestSourceWorkspacePublishedHelper(t *testing.T) {
	direct := &appsv1alpha1.SourceWorkspace{
		Spec:   appsv1alpha1.SourceWorkspaceSpec{PublishMode: appsv1alpha1.SourcePublishModeDirect},
		Status: appsv1alpha1.SourceWorkspaceStatus{HeadCommitSHA: "aaa", UpstreamCommitSHA: "aaa"},
	}
	if !sourceWorkspacePublished(direct) {
		t.Fatal("expected direct mode published when Head == Upstream")
	}
	pr := &appsv1alpha1.SourceWorkspace{
		Spec:   appsv1alpha1.SourceWorkspaceSpec{PublishMode: appsv1alpha1.SourcePublishModePullRequest},
		Status: appsv1alpha1.SourceWorkspaceStatus{HeadCommitSHA: "bbb", UpstreamCommitSHA: "aaa", PublishedCommitSHA: "bbb"},
	}
	if !sourceWorkspacePublished(pr) {
		t.Fatal("expected PR mode published when Head == PublishedCommitSHA (P0 #11)")
	}
	pr.Status.PublishedCommitSHA = "ccc"
	if sourceWorkspacePublished(pr) {
		t.Fatal("expected PR mode NOT published when Head != PublishedCommitSHA")
	}
}

func TestSiblingPublishModeConflictDoesNotThrash(t *testing.T) {
	swsName := appsv1alpha1.SourceWorkspaceName("mono", "main")
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swsName, UID: "sws-uid"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main", PublishMode: appsv1alpha1.SourcePublishModeDirect},
		Status:     appsv1alpha1.SourceWorkspaceStatus{Phase: appsv1alpha1.SourceWorkspacePhaseReady},
	}
	p1 := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-1"},
		Spec: appsv1alpha1.ProjectSpec{
			SourceWorkspaceRef: swsName,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Branch: "main", Path: "apps/web", PublishMode: appsv1alpha1.SourcePublishModeDirect},
		},
	}
	p2 := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "api", UID: "uid-2"},
		Spec: appsv1alpha1.ProjectSpec{
			SourceWorkspaceRef: swsName,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Branch: "main", Path: "apps/api", PublishMode: appsv1alpha1.SourcePublishModePullRequest},
		},
	}
	w := newMonoWorkspace(t, sws, p1, p2)
	r := &Reconciler{clusters: w}
	res, err := r.ensureSourceWorkspace(t.Context(), w.client, testCluster, p2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.condition == nil || res.condition.Reason != "PublishModeConflict" {
		t.Fatalf("expected PublishModeConflict condition, got %+v (P1 #7)", res.condition)
	}
	var gotSW appsv1alpha1.SourceWorkspace
	_ = w.client.Get(t.Context(), types.NamespacedName{Name: swsName}, &gotSW)
	if gotSW.Spec.PublishMode != appsv1alpha1.SourcePublishModeDirect {
		t.Fatalf("SourceWorkspace spec should not be overwritten on sibling conflict: got %q", gotSW.Spec.PublishMode)
	}
	_ = apimeta.IsStatusConditionTrue
}

func TestUpgradeCleanLegacyProjectPreservesRevision(t *testing.T) {
	root := t.TempDir()
	files := appsworkspace.NewFileStore(root)

	swsName := appsv1alpha1.UnattachedSourceWorkspaceName("clean-legacy")
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swsName, UID: "sws-uid-clean"},
		Status:     appsv1alpha1.SourceWorkspaceStatus{Phase: appsv1alpha1.SourceWorkspacePhaseUnattached, SourceRevision: 1},
	}
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "clean-legacy", UID: "uid-clean", Generation: 1, Finalizers: []string{appsv1alpha1.ProjectFinalizer}},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "Clean Legacy"},
		Status:     appsv1alpha1.ProjectStatus{Workspace: &appsv1alpha1.ProjectWorkspaceStatus{SourceRevision: 5}},
	}
	// Identical file already present in both legacy and target SWS dirs (len(migrated) == 0).
	for _, dir := range []string{
		filepath.Join(root, testCluster, p.Name, string(p.UID)),
		filepath.Join(root, "sourceworkspaces", testCluster, sws.Name, string(sws.UID)),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "same.txt"), []byte("identical\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w := newMonoWorkspace(t, sws, p)
	r := &Reconciler{Files: files, clusters: w}
	if _, err := r.ensureSourceWorkspace(t.Context(), w.client, testCluster, p, nil); err != nil {
		t.Fatal(err)
	}
	var gotSW appsv1alpha1.SourceWorkspace
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: swsName}, &gotSW); err != nil {
		t.Fatal(err)
	}
	if gotSW.Status.SourceRevision != 5 {
		t.Fatalf("expected SourceWorkspace.Status.SourceRevision advanced to 5, got %d", gotSW.Status.SourceRevision)
	}
	newScope := appsworkspace.Scope{Cluster: testCluster, SourceWorkspaceName: sws.Name, SourceWorkspaceUID: string(sws.UID)}
	if rev, err := files.LocalTreeRevision(t.Context(), newScope); err != nil || rev != 5 {
		t.Fatalf("expected LocalTreeRevision seeded to 5, got %d (err=%v)", rev, err)
	}
}
