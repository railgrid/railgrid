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

package sourceworkspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

func TestSourceWorkspaceWatchPredicateFinalizer(t *testing.T) {
	pred := sourceWorkspaceWatchPredicate()
	oldSW := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-1", Generation: 1},
	}
	newSW := oldSW.DeepCopy()
	newSW.Finalizers = []string{appsv1alpha1.SourceWorkspaceFinalizer}
	if !pred.Update(event.UpdateEvent{ObjectOld: oldSW, ObjectNew: newSW}) {
		t.Fatal("expected watch predicate to pass when finalizer is added (P0 #2)")
	}
	// Identical finalizers and no status/gen/annotation change should be filtered out.
	same := newSW.DeepCopy()
	if pred.Update(event.UpdateEvent{ObjectOld: newSW, ObjectNew: same}) {
		t.Fatal("expected identical SourceWorkspace update to be ignored")
	}
}

func TestReconcileUnattachedSetsLocalTreeRevision(t *testing.T) {
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-local-rev", UID: "sws-uid-rev", Generation: 1, Finalizers: []string{appsv1alpha1.SourceWorkspaceFinalizer}},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{Branch: "main"},
	}
	c := newTestClient(sws)
	root := t.TempDir()
	files := appsworkspace.NewFileStore(root)
	gitStore := appsworkspace.NewGitFileStore(root)
	gitStore.AllowFileProtocol = true
	r := &Reconciler{Git: gitStore, Files: files, clusters: &fakeClusters{client: c}}
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "sws-local-rev"}}}

	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	rev, err := files.LocalTreeRevision(t.Context(), appsworkspace.Scope{
		Cluster:             testCluster,
		SourceWorkspaceName: "sws-local-rev",
		SourceWorkspaceUID:  "sws-uid-rev",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rev != 1 {
		t.Fatalf("expected LocalTreeRevision=1 after unattached reconcile, got %d (P0 #4)", rev)
	}
}

func TestReconcileEmptyRemoteInitialPublish(t *testing.T) {
	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "empty.git")
	runGit(t, tmp, "init", "--bare", "-b", "main", bareDir)
	remoteURL := "file://" + bareDir

	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-empty-pub", UID: "sws-uid-ep", Generation: 1, Finalizers: []string{appsv1alpha1.SourceWorkspaceFinalizer}},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main", PublishMode: appsv1alpha1.SourcePublishModeDirect},
	}
	c := newTestClient(sws, readyRepo("mono"))
	gitStore := appsworkspace.NewGitFileStore(t.TempDir())
	gitStore.AllowFileProtocol = true
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	gitStore.Now = func() time.Time { return now }
	code := &fakeCodeClient{creds: appsworkspace.CloneCredentials{RemoteURL: remoteURL}, branchHeads: map[string]string{}}
	r := &Reconciler{Git: gitStore, Code: code, clusters: &fakeClusters{client: c}, Now: func() time.Time { return now }}
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "sws-empty-pub"}}}

	// Create unattached dir first (simulating empty repo checkout).
	scope := appsworkspace.SourceWorkspaceScope{Cluster: testCluster, Name: "sws-empty-pub", UID: "sws-uid-ep"}
	if _, err := gitStore.EnsureCheckout(t.Context(), scope, appsworkspace.CheckoutOptions{Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	dir, _ := gitStore.CheckoutDir(scope)
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if len(code.staged) != 1 || len(code.published) != 1 {
		t.Fatalf("expected initial empty-remote commit to stage and publish, got staged=%d published=%v (P0 #7)", len(code.staged), code.published)
	}
	if code.staged[0].BaseCommit != "" {
		t.Fatalf("expected empty BaseCommit for unborn root snapshot, got %q", code.staged[0].BaseCommit)
	}
	if len(code.staged[0].Bundle) == 0 {
		t.Fatal("expected non-empty bundle for initial empty-remote commit")
	}
}

func TestReconcilePRModeTracksPublishedCommitSHAAndNoRebundleLoop(t *testing.T) {
	remoteURL, _ := initTestRemote(t, map[string]string{"app.txt": "v1\n"})
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-pr-loop", UID: "sws-uid-pr", Generation: 1, Finalizers: []string{appsv1alpha1.SourceWorkspaceFinalizer}},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main", PublishMode: appsv1alpha1.SourcePublishModePullRequest, BaseBranch: "main"},
	}
	c := newTestClient(sws, readyRepo("mono"))
	gitStore := appsworkspace.NewGitFileStore(t.TempDir())
	gitStore.AllowFileProtocol = true
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	gitStore.Now = func() time.Time { return now }
	code := &fakeCodeClient{creds: appsworkspace.CloneCredentials{RemoteURL: remoteURL}, branchHeads: map[string]string{}}
	r := &Reconciler{Git: gitStore, Code: code, clusters: &fakeClusters{client: c}, Now: func() time.Time { return now }}
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "sws-pr-loop"}}}

	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	dir, _ := gitStore.CheckoutDir(appsworkspace.SourceWorkspaceScope{Cluster: testCluster, Name: "sws-pr-loop", UID: "sws-uid-pr"})
	if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	var got appsv1alpha1.SourceWorkspace
	_ = c.Get(t.Context(), types.NamespacedName{Name: "sws-pr-loop"}, &got)
	if got.Status.PublishedCommitSHA == "" || got.Status.PublishedCommitSHA != got.Status.HeadCommitSHA {
		t.Fatalf("expected PublishedCommitSHA == HeadCommitSHA (%q), got %q", got.Status.HeadCommitSHA, got.Status.PublishedCommitSHA)
	}
	// Second reconcile with no new edits MUST NOT re-stage or re-publish.
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if len(code.staged) != 1 || len(code.published) != 1 {
		t.Fatalf("expected no rebundle/republish loop in PR mode, got staged=%d published=%d", len(code.staged), len(code.published))
	}
}

func TestSanitizeHTTPURLAndClampStatus(t *testing.T) {
	if got := sanitizeHTTPURL("javascript:alert(1)"); got != "" {
		t.Fatalf("expected javascript: URL rejected, got %q", got)
	}
	if got := sanitizeHTTPURL("https://github.com/acme/mono/pull/7"); got != "https://github.com/acme/mono/pull/7" {
		t.Fatalf("expected valid https URL preserved, got %q", got)
	}
	s := appsv1alpha1.SourceWorkspaceStatus{
		UncommittedPaths: make([]string, maxUncommittedPaths+50),
		ConflictPaths:    make([]string, maxConflictPaths+10),
		AttachedProjects: make([]string, maxAttachedProjects+5),
		LastSyncError:    strings.Repeat("é", 1500),
		PullRequestURL:   "javascript:evil()",
	}
	clampSourceWorkspaceStatus(&s)
	if len(s.UncommittedPaths) != maxUncommittedPaths || len(s.ConflictPaths) != maxConflictPaths || len(s.AttachedProjects) != maxAttachedProjects {
		t.Fatalf("status slices not clamped: %d %d %d", len(s.UncommittedPaths), len(s.ConflictPaths), len(s.AttachedProjects))
	}
	if len(s.LastSyncError) > maxLastSyncErrorLen {
		t.Fatalf("LastSyncError exceeded cap: %d", len(s.LastSyncError))
	}
	if s.PullRequestURL != "" {
		t.Fatalf("expected unsafe PullRequestURL cleared, got %q", s.PullRequestURL)
	}
}

type strictPRCodeClient struct {
	*fakeCodeClient
	expectedHeads []string
}

func (s *strictPRCodeClient) PublishSnapshot(ctx context.Context, id RepoIdentity, bundleRef, branch, expectedHead string) error {
	if current := s.branchHeads[branch]; current != expectedHead {
		return ErrPushRejected
	}
	last := s.staged[len(s.staged)-1]
	if expectedHead != "" && last.BaseCommit != expectedHead {
		return ErrPushRejected
	}
	s.expectedHeads = append(s.expectedHeads, expectedHead)
	s.branchHeads[branch] = last.Commit
	return s.fakeCodeClient.PublishSnapshot(ctx, id, bundleRef, branch, expectedHead)
}

func TestReconcilePRModeSecondCommitBasesOnPRBranchHead(t *testing.T) {
	remoteURL, _ := initTestRemote(t, map[string]string{"app.txt": "v1\n"})
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-pr-2nd", UID: "sws-uid-pr2", Generation: 1, Finalizers: []string{appsv1alpha1.SourceWorkspaceFinalizer}},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main", PublishMode: appsv1alpha1.SourcePublishModePullRequest, BaseBranch: "main"},
	}
	c := newTestClient(sws, readyRepo("mono"))
	gitStore := appsworkspace.NewGitFileStore(t.TempDir())
	gitStore.AllowFileProtocol = true
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	gitStore.Now = func() time.Time { return now }
	code := &strictPRCodeClient{
		fakeCodeClient: &fakeCodeClient{creds: appsworkspace.CloneCredentials{RemoteURL: remoteURL}, branchHeads: map[string]string{}},
	}
	r := &Reconciler{Git: gitStore, Code: code, clusters: &fakeClusters{client: c}, Now: func() time.Time { return now }}
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "sws-pr-2nd"}}}

	// Initial clone.
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	dir, _ := gitStore.CheckoutDir(appsworkspace.SourceWorkspaceScope{Cluster: testCluster, Name: "sws-pr-2nd", UID: "sws-uid-pr2"})

	// 1st edit -> PR branch created from baseBranch.
	if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if len(code.staged) != 1 || len(code.expectedHeads) != 1 || code.expectedHeads[0] != "" {
		t.Fatalf("unexpected 1st PR publish: staged=%d expectedHeads=%v", len(code.staged), code.expectedHeads)
	}
	firstPRCommit := code.staged[0].Commit

	// 2nd edit -> MUST base directly on firstPRCommit (PR branch head), not baseBranch!
	if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("v3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if len(code.staged) != 2 || len(code.expectedHeads) != 2 {
		t.Fatalf("expected 2nd PR publish to succeed, got staged=%d expectedHeads=%v", len(code.staged), code.expectedHeads)
	}
	if code.staged[1].BaseCommit != firstPRCommit || code.expectedHeads[1] != firstPRCommit {
		t.Fatalf("2nd PR commit must parent on PR branch head %s, got base=%s expectedHead=%s", firstPRCommit, code.staged[1].BaseCommit, code.expectedHeads[1])
	}
	var got appsv1alpha1.SourceWorkspace
	_ = c.Get(t.Context(), types.NamespacedName{Name: "sws-pr-2nd"}, &got)
	if got.Status.Phase != appsv1alpha1.SourceWorkspacePhaseReady || got.Status.PublishedCommitSHA != code.staged[1].Commit {
		t.Fatalf("expected Ready with PublishedCommitSHA=%s, got %+v", code.staged[1].Commit, got.Status)
	}
}
