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
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

type failingPRCodeClient struct {
	*strictPRCodeClient
	failPR bool
}

func (f *failingPRCodeClient) FindOrCreatePullRequest(ctx context.Context, id RepoIdentity, head, base, commitSHA, title, body string) (PullRequestInfo, error) {
	if f.failPR {
		return PullRequestInfo{}, errors.New("github API 502")
	}
	return f.strictPRCodeClient.FindOrCreatePullRequest(ctx, id, head, base, commitSHA, title, body)
}

// P0 #3(a) & #3(c): Fresh clone/restart preserves existing PR branch (does not
// revert to base branch or fail missing remoteHead), and retries FindOrCreatePullRequest
// even when CommitLocal returns an empty bundle (expectedHead == pub.CommitSHA).
func TestReconcilePRModeRestartAndPRCreationRetry(t *testing.T) {
	remoteURL, bareDir := initTestRemote(t, map[string]string{"app.txt": "v1\n"})
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-pr-rec", UID: "sws-uid-prr", Generation: 1, Finalizers: []string{appsv1alpha1.SourceWorkspaceFinalizer}},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main", PublishMode: appsv1alpha1.SourcePublishModePullRequest, BaseBranch: "main"},
	}
	c := newTestClient(sws, readyRepo("mono"))
	gitStore1 := appsworkspace.NewGitFileStore(t.TempDir())
	gitStore1.AllowFileProtocol = true
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	gitStore1.Now = func() time.Time { return now }
	code := &failingPRCodeClient{
		strictPRCodeClient: &strictPRCodeClient{
			fakeCodeClient: &fakeCodeClient{creds: appsworkspace.CloneCredentials{RemoteURL: remoteURL}, branchHeads: map[string]string{}},
		},
		failPR: true,
	}
	r1 := &Reconciler{Git: gitStore1, Code: code, clusters: &fakeClusters{client: c}, Now: func() time.Time { return now }}
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "sws-pr-rec"}}}

	// Initial clone.
	if _, err := r1.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	dir1, _ := gitStore1.CheckoutDir(appsworkspace.SourceWorkspaceScope{Cluster: testCluster, Name: "sws-pr-rec", UID: "sws-uid-prr"})
	if err := os.WriteFile(filepath.Join(dir1, "app.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Pass 1: pushes P1 to PR branch, then FindOrCreatePullRequest fails transiently.
	res, err := r1.Reconcile(t.Context(), req)
	if err != nil || res.RequeueAfter != retryRequeueDelay {
		t.Fatalf("expected requeue after transient PR failure, got res=%+v err=%v", res, err)
	}
	var got appsv1alpha1.SourceWorkspace
	_ = c.Get(t.Context(), types.NamespacedName{Name: "sws-pr-rec"}, &got)
	if got.Status.Phase != appsv1alpha1.SourceWorkspacePhaseError || got.Status.PullRequestURL != "" {
		t.Fatalf("expected Error with empty PR URL, got %+v", got.Status)
	}
	p1 := code.staged[0].Commit
	// Push P1 into bare remote's railgrid/sws-pr-rec ref so a fresh clone can fetch it.
	runGit(t, dir1, "push", "origin", p1+":refs/heads/railgrid/sws-pr-rec")

	// Pass 2: retry PR creation on same checkout (CommitLocal returns empty bundle).
	code.failPR = false
	if _, err := r1.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(t.Context(), types.NamespacedName{Name: "sws-pr-rec"}, &got)
	if got.Status.Phase != appsv1alpha1.SourceWorkspacePhaseReady || got.Status.PullRequestURL == "" || got.Status.PullRequestRef != "#42" {
		t.Fatalf("expected PR creation retry to succeed, got %+v", got.Status)
	}
	if len(code.staged) != 1 {
		t.Fatalf("expected no duplicate snapshot stage on PR retry, got %d", len(code.staged))
	}

	// Pass 3: simulate replica restart with brand-new empty checkout root (P1 absent locally).
	gitStore2 := appsworkspace.NewGitFileStore(t.TempDir())
	gitStore2.AllowFileProtocol = true
	gitStore2.Now = func() time.Time { return now }
	r2 := &Reconciler{Git: gitStore2, Code: code, clusters: &fakeClusters{client: c}, Now: func() time.Time { return now }}
	if _, err := r2.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if len(code.staged) != 1 {
		t.Fatalf("clean fresh-clone restart must not overwrite existing PR branch, got staged=%d", len(code.staged))
	}
	// New edit on fresh clone must fetch railgrid/sws-pr-rec and base cleanly on P1.
	dir2, _ := gitStore2.CheckoutDir(appsworkspace.SourceWorkspaceScope{Cluster: testCluster, Name: "sws-pr-rec", UID: "sws-uid-prr"})
	if err := os.WriteFile(filepath.Join(dir2, "app.txt"), []byte("v3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	_ = bareDir
	if len(code.staged) != 2 || code.staged[1].BaseCommit != p1 {
		t.Fatalf("expected 2nd PR edit after restart to base on %s, got staged=%+v", p1, code.staged)
	}
}

// P0 #3(b): Base branch advancing M0 -> M1 does NOT cause an infinite rebase/PR commit storm.
func TestReconcilePRModeBaseBranchAdvanceNoInfiniteLoop(t *testing.T) {
	remoteURL, bareDir := initTestRemote(t, map[string]string{
		"apps/web/app.ts": "v1\n",
		"apps/api/api.go": "package api\n",
	})
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-pr-base", UID: "sws-uid-prb", Generation: 1, Finalizers: []string{appsv1alpha1.SourceWorkspaceFinalizer}},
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
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "sws-pr-base"}}}

	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	dir, _ := gitStore.CheckoutDir(appsworkspace.SourceWorkspaceScope{Cluster: testCluster, Name: "sws-pr-base", UID: "sws-uid-prb"})
	if err := os.WriteFile(filepath.Join(dir, "apps/web/app.ts"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if len(code.staged) != 1 {
		t.Fatalf("expected 1 PR commit, got %d", len(code.staged))
	}

	// Base branch advances on a disjoint file (M0 -> M1).
	pushUpstream(t, bareDir, map[string]string{"apps/api/api.go": "package api // v2\n"})
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	afterAdvance := len(code.staged)
	// Subsequent reconciles MUST settle without creating more PR commits!
	for range 3 {
		if _, err := r.Reconcile(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
	if len(code.staged) != afterAdvance {
		t.Fatalf("PR mode looped on base-branch advance: staged grew from %d to %d", afterAdvance, len(code.staged))
	}
}

// P1 #8 & P2 #6: ErrPushRejected surfaces real message + pullRequest guidance and
// requeues with conflictRequeueDelay (not 5s); ErrPushForbidden stops retrying.
func TestReconcilePushRejectedAndForbiddenBehavior(t *testing.T) {
	remoteURL, _ := initTestRemote(t, map[string]string{"app.txt": "v1\n"})
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-prot", UID: "sws-uid-prot", Generation: 1, Finalizers: []string{appsv1alpha1.SourceWorkspaceFinalizer}},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main", PublishMode: appsv1alpha1.SourcePublishModeDirect},
	}
	c := newTestClient(sws, readyRepo("mono"))
	gitStore := appsworkspace.NewGitFileStore(t.TempDir())
	gitStore.AllowFileProtocol = true
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	gitStore.Now = func() time.Time { return now }
	code := &fakeCodeClient{
		creds:       appsworkspace.CloneCredentials{RemoteURL: remoteURL},
		branchHeads: map[string]string{},
		publishErr:  errors.Join(ErrPushRejected, errors.New("GH006: Protected branch update failed")),
	}
	r := &Reconciler{Git: gitStore, Code: code, clusters: &fakeClusters{client: c}, Now: func() time.Time { return now }}
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "sws-prot"}}}

	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	dir, _ := gitStore.CheckoutDir(appsworkspace.SourceWorkspaceScope{Cluster: testCluster, Name: "sws-prot", UID: "sws-uid-prot"})
	if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.RequeueAfter != conflictRequeueDelay {
		t.Fatalf("expected conflictRequeueDelay (%v), got %v", conflictRequeueDelay, res.RequeueAfter)
	}
	var got appsv1alpha1.SourceWorkspace
	_ = c.Get(t.Context(), types.NamespacedName{Name: "sws-prot"}, &got)
	if !strings.Contains(got.Status.LastSyncError, "GH006") || !strings.Contains(got.Status.LastSyncError, "publishMode: pullRequest") {
		t.Fatalf("expected real rejection message + pullRequest guidance, got %q", got.Status.LastSyncError)
	}

	// ErrPushForbidden stops periodic retries.
	code.publishErr = errors.Join(ErrPushForbidden, errors.New("read-only token"))
	res, err = r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.RequeueAfter != 0 {
		t.Fatalf("expected no periodic retry for ErrPushForbidden, got %v", res.RequeueAfter)
	}
	_ = c.Get(t.Context(), types.NamespacedName{Name: "sws-prot"}, &got)
	cond := apimeta.FindStatusCondition(got.Status.Conditions, appsv1alpha1.SourceWorkspaceConditionReady)
	if cond == nil || cond.Reason != "PushForbidden" {
		t.Fatalf("expected PushForbidden condition, got %+v", cond)
	}
}
