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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

const testCluster = "ws1"

type fakeClusters struct {
	client client.Client
	config *rest.Config
}

func (f *fakeClusters) GetCluster(_ context.Context, name multicluster.ClusterName) (cluster.Cluster, error) {
	if name != testCluster {
		return nil, fmt.Errorf("unknown cluster %s", name)
	}
	return fakeCluster{f: f}, nil
}

type fakeCluster struct {
	cluster.Cluster
	f *fakeClusters
}

func (c fakeCluster) GetClient() client.Client { return c.f.client }
func (c fakeCluster) GetConfig() *rest.Config  { return c.f.config }

type fakeCodeClient struct {
	creds         appsworkspace.CloneCredentials
	staged        []SnapshotPayload
	published     []string
	publishErr    error
	branchHeads   map[string]string
	prCreated     int
	prInfo        PullRequestInfo
}

func (f *fakeCodeClient) MintCloneToken(_ context.Context, _ RepoIdentity) (appsworkspace.CloneCredentials, error) {
	return f.creds, nil
}
func (f *fakeCodeClient) BranchHead(_ context.Context, _ RepoIdentity, branch string) (string, error) {
	return f.branchHeads[branch], nil
}
func (f *fakeCodeClient) StageSnapshot(_ context.Context, _ RepoIdentity, snap SnapshotPayload) (string, error) {
	f.staged = append(f.staged, snap)
	return fmt.Sprintf("bundle-%d", len(f.staged)), nil
}
func (f *fakeCodeClient) PublishSnapshot(_ context.Context, _ RepoIdentity, _, branch, _ string) error {
	if f.publishErr != nil {
		return f.publishErr
	}
	f.published = append(f.published, branch)
	return nil
}
func (f *fakeCodeClient) FindOrCreatePullRequest(_ context.Context, _ RepoIdentity, head, base, _, _, _ string) (PullRequestInfo, error) {
	f.prCreated++
	if f.prInfo.Number == 0 {
		f.prInfo = PullRequestInfo{Number: 42, URL: "https://github.com/acme/mono/pull/42", Head: head, Base: base, State: "open"}
	}
	return f.prInfo, nil
}

func initTestRemote(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "origin.git")
	workDir := filepath.Join(tmp, "work")
	runGit(t, tmp, "init", "--bare", "-b", "main", bareDir)
	runGit(t, tmp, "clone", "file://"+bareDir, workDir)
	runGit(t, workDir, "config", "user.name", "Seed")
	runGit(t, workDir, "config", "user.email", "seed@example.com")
	for rel, content := range files {
		full := filepath.Join(workDir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, workDir, "add", "-A")
	runGit(t, workDir, "commit", "-m", "initial")
	runGit(t, workDir, "push", "origin", "main")
	return "file://" + bareDir, bareDir
}

func pushUpstream(t *testing.T, bareDir string, files map[string]string) {
	t.Helper()
	workDir := t.TempDir()
	runGit(t, workDir, "clone", "file://"+bareDir, ".")
	runGit(t, workDir, "config", "user.name", "Up")
	runGit(t, workDir, "config", "user.email", "up@example.com")
	for rel, content := range files {
		full := filepath.Join(workDir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, workDir, "add", "-A")
	runGit(t, workDir, "commit", "-m", "upstream edit")
	runGit(t, workDir, "push", "origin", "main")
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func newTestClient(objects ...client.Object) client.Client {
	mapper := apimeta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		bindings.RepositoryGVK,
		connectionGVK,
		appsv1alpha1.SchemeGroupVersion.WithKind("Project"),
		appsv1alpha1.SchemeGroupVersion.WithKind("SourceWorkspace"),
	} {
		mapper.Add(gvk, apimeta.RESTScopeRoot)
	}
	return fake.NewClientBuilder().
		WithScheme(appsscheme.NewScheme()).
		WithRESTMapper(mapper).
		WithObjects(objects...).
		WithStatusSubresource(&appsv1alpha1.SourceWorkspace{}, &appsv1alpha1.Project{}).
		Build()
}

func readyRepo(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{"name": name, "uid": "repo-uid-1"},
		"spec":     map[string]any{"connectionRef": "acme", "owner": "acme", "name": name},
		"status":   map[string]any{"defaultBranch": "main", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}}
}

func TestReconcileUnattachedAndFinalizer(t *testing.T) {
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-local-a", UID: "sws-uid-1", Generation: 1},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{Branch: "main"},
	}
	proj := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "proj-a", UID: "p-1"},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "A", SourceWorkspaceRef: "sws-local-a"},
	}
	c := newTestClient(sws, proj)
	gitStore := appsworkspace.NewGitFileStore(t.TempDir())
	gitStore.AllowFileProtocol = true
	r := &Reconciler{Git: gitStore, clusters: &fakeClusters{client: c}}
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "sws-local-a"}}}

	// Pass 1 adds finalizer.
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	// Pass 2 initializes unattached git checkout.
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	var got appsv1alpha1.SourceWorkspace
	if err := c.Get(t.Context(), types.NamespacedName{Name: "sws-local-a"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != appsv1alpha1.SourceWorkspacePhaseUnattached || !slices.Equal(got.Status.AttachedProjects, []string{"proj-a"}) {
		t.Fatalf("unexpected unattached status: %+v", got.Status)
	}
	dir, _ := gitStore.CheckoutDir(appsworkspace.SourceWorkspaceScope{Cluster: testCluster, Name: "sws-local-a", UID: "sws-uid-1"})
	if !dirExists(filepath.Join(dir, ".git")) {
		t.Fatalf("expected .git initialized at %s", dir)
	}

	// Delete removes checkout directory and finalizer.
	if err := c.Delete(t.Context(), &got); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected checkout dir removed, got err=%v", err)
	}
	if err := c.Get(t.Context(), types.NamespacedName{Name: "sws-local-a"}, &got); !apierrors.IsNotFound(err) {
		t.Fatalf("expected CR removed, got %v", err)
	}
}

func TestReconcileDirectPublishPullRequestAndConflict(t *testing.T) {
	remoteURL, bareDir := initTestRemote(t, map[string]string{
		"apps/web/app.ts": "v1\n",
		"apps/api/api.go": "package api\n",
	})
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-mono", UID: "sws-uid-2", Generation: 1, Finalizers: []string{appsv1alpha1.SourceWorkspaceFinalizer}},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main", PublishMode: appsv1alpha1.SourcePublishModePullRequest, BaseBranch: "main"},
	}
	c := newTestClient(sws, readyRepo("mono"))
	gitStore := appsworkspace.NewGitFileStore(t.TempDir())
	gitStore.AllowFileProtocol = true
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	gitStore.Now = func() time.Time { return now }
	code := &fakeCodeClient{creds: appsworkspace.CloneCredentials{RemoteURL: remoteURL}, branchHeads: map[string]string{}}
	r := &Reconciler{Git: gitStore, Code: code, clusters: &fakeClusters{client: c}, Now: func() time.Time { return now }}
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "sws-mono"}}}

	// Initial clone.
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	dir, _ := gitStore.CheckoutDir(appsworkspace.SourceWorkspaceScope{Cluster: testCluster, Name: "sws-mono", UID: "sws-uid-2"})

	// Local edit triggers PR-mode snapshot publish + FindOrCreatePullRequest.
	if err := os.WriteFile(filepath.Join(dir, "apps/web/app.ts"), []byte("local-v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	var got appsv1alpha1.SourceWorkspace
	_ = c.Get(t.Context(), types.NamespacedName{Name: "sws-mono"}, &got)
	if len(code.staged) != 1 || !slices.Equal(code.published, []string{"railgrid/sws-mono"}) || code.prCreated != 1 || got.Status.PullRequestRef != "#42" {
		t.Fatalf("PR mode publish mismatch: staged=%d published=%v prCreated=%d status=%+v", len(code.staged), code.published, code.prCreated, got.Status)
	}

	// Upstream conflicting edit pauses auto-publish and sets SyncConflict=True.
	pushUpstream(t, bareDir, map[string]string{"apps/web/app.ts": "upstream-conflict\n"})
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(t.Context(), types.NamespacedName{Name: "sws-mono"}, &got)
	if got.Status.Phase != appsv1alpha1.SourceWorkspacePhaseConflict || !apimeta.IsStatusConditionTrue(got.Status.Conditions, appsv1alpha1.SourceWorkspaceConditionSyncConflict) || !slices.Contains(got.Status.ConflictPaths, "apps/web/app.ts") {
		t.Fatalf("expected SyncConflict status, got %+v", got.Status)
	}
	if len(code.published) != 1 {
		t.Fatalf("auto-publish must pause on conflict; got published=%v", code.published)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "apps/web/app.ts"))
	if !strings.Contains(string(data), "local-v2") {
		t.Fatalf("conflict must not overwrite local edit, got %q", string(data))
	}
}

func TestReconcileRetriesPublishWhenCleanAndAhead(t *testing.T) {
	remoteURL, _ := initTestRemote(t, map[string]string{
		"apps/web/app.ts": "v1\n",
	})
	sws := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-retry", UID: "sws-uid-3", Generation: 1, Finalizers: []string{appsv1alpha1.SourceWorkspaceFinalizer}},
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
		publishErr:  fmt.Errorf("transient network failure"),
	}
	r := &Reconciler{Git: gitStore, Code: code, clusters: &fakeClusters{client: c}, Now: func() time.Time { return now }}
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "sws-retry"}}}

	// Initial clone.
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	dir, _ := gitStore.CheckoutDir(appsworkspace.SourceWorkspaceScope{Cluster: testCluster, Name: "sws-retry", UID: "sws-uid-3"})
	if err := os.WriteFile(filepath.Join(dir, "apps/web/app.ts"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Pass 1: commits locally, PublishSnapshot fails transiently.
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	var got appsv1alpha1.SourceWorkspace
	_ = c.Get(t.Context(), types.NamespacedName{Name: "sws-retry"}, &got)
	if got.Status.Phase != appsv1alpha1.SourceWorkspacePhaseError || len(code.published) != 0 {
		t.Fatalf("expected transient publish error, got phase=%s published=%v", got.Status.Phase, code.published)
	}

	// Pass 2: working tree is now clean and ahead of upstream; retry MUST still push the bundle.
	code.publishErr = nil
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(t.Context(), types.NamespacedName{Name: "sws-retry"}, &got)
	if len(code.published) != 1 || got.Status.Phase != appsv1alpha1.SourceWorkspacePhaseReady || got.Status.HeadCommitSHA != got.Status.UpstreamCommitSHA {
		t.Fatalf("expected clean-ahead retry to publish commit, got published=%v status=%+v", code.published, got.Status)
	}
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}
