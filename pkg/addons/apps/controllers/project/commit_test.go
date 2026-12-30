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
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/store"
	storememory "github.com/railgrid/railgrid/pkg/addons/apps/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// codeAddon is the code add-on's commit verbs, as a test server: it records
// what it was asked and answers the way the add-on does.
type codeAddon struct {
	mu    sync.Mutex
	calls []codeCall
	fail  string
}

type codeCall struct {
	path  string
	input map[string]any
}

func (a *codeAddon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Input map[string]any `json:"input"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	a.mu.Lock()
	a.calls = append(a.calls, codeCall{path: r.URL.Path, input: body.Input})
	fail := a.fail
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if fail != "" {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"` + fail + `","message":"refused"}}`))
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/"+codecommit.StageBundleAction):
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"bundleRef": "bundle-1", "bundleDigest": "sha256:bundle-1", "fileCount": 1}})
	case strings.HasSuffix(r.URL.Path, "/"+codecommit.Action):
		name := codecommit.KeyedCommitName(testCluster, body.Input["repositoryUID"].(string), body.Input["requestID"].(string))
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"commit": map[string]any{"name": name, "uid": "commit-uid"}}})
	default:
		http.NotFound(w, r)
	}
}

func (a *codeAddon) verbs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, call := range a.calls {
		out = append(out, call.path[strings.LastIndex(call.path, "/")+1:])
	}
	return out
}

// commitFixture is a workspace with a project whose Repository is Ready, its
// working copy and the code add-on.
type commitFixture struct {
	*workspace
	files *appsworkspace.FileStore
	store store.Store
	code  *codeAddon
	scope appsworkspace.Scope
}

func newCommitFixture(t *testing.T, annotations map[string]string) *commitFixture {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{InstanceGVK, bindings.RepositoryGVK, connectionGVK, repositoryCommitGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Project")} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-shop", Finalizers: []string{appsv1alpha1.ProjectFinalizer}, Annotations: annotations},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Shop",
			Repository:  &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "shop", Name: "shop", ConnectionRef: "github"},
		},
	}
	repo := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"connectionRef": "github", "name": "shop"},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}}
	repo.SetGroupVersionKind(bindings.RepositoryGVK)
	repo.SetName("shop")
	repo.SetUID("uid-repo")
	repo.SetLabels(map[string]string{bindings.ProjectLabel: "shop"})
	repo.SetAnnotations(map[string]string{bindings.RepositoryProjectUIDAnnotation: "uid-shop"})

	code := &codeAddon{}
	server := httptest.NewServer(code)
	t.Cleanup(server.Close)
	c := fake.NewClientBuilder().
		WithScheme(appsscheme.NewScheme()).
		WithRESTMapper(mapper).
		WithObjects(p, repo).
		WithStatusSubresource(&appsv1alpha1.Project{}).
		Build()
	files := appsworkspace.NewFileStore(t.TempDir())
	files.RequireContextLedger()
	return &commitFixture{
		workspace: &workspace{client: c, config: &rest.Config{Host: server.URL + "/clusters/" + testCluster}},
		files:     files,
		store:     storememory.New(),
		code:      code,
		scope:     appsworkspace.Scope{Cluster: testCluster, ProjectName: "shop", ProjectUID: "uid-shop"},
	}
}

func (f *commitFixture) reconcile(t *testing.T) error {
	t.Helper()
	r := &Reconciler{Files: f.files, Store: f.store, clusters: f.workspace}
	_, err := r.Reconcile(t.Context(), mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "shop"}}})
	return err
}

func (f *commitFixture) ctx(t *testing.T) context.Context {
	return appsworkspace.ContextWithLedger(t.Context(), projectledger.FromControllerClient(f.client))
}

// write puts a file into the working copy the way a verb does: the bytes,
// then the path uncommitted.
func (f *commitFixture) write(t *testing.T, path, content string) {
	t.Helper()
	ctx := f.ctx(t)
	if _, err := f.files.PutFile(ctx, f.scope, appsworkspace.PutOptions{Path: path, Data: []byte(content)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.files.AddUncommittedPaths(ctx, f.scope, []string{path}); err != nil {
		t.Fatal(err)
	}
}

func (f *commitFixture) ledger(t *testing.T) *appsv1alpha1.ProjectWorkspaceStatus {
	t.Helper()
	ws := f.project(t, "shop").Status.Workspace
	if ws == nil {
		return &appsv1alpha1.ProjectWorkspaceStatus{}
	}
	return ws
}

func (f *commitFixture) landCommit(t *testing.T, name, phase string) {
	t.Helper()
	commit := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": "shop"},
		"status": map[string]any{"phase": phase, "commitSHA": strings.Repeat("d", 40)},
	}}
	commit.SetGroupVersionKind(repositoryCommitGVK)
	commit.SetName(name)
	if err := f.client.Create(t.Context(), commit); err != nil {
		t.Fatal(err)
	}
}

// The working copy's uncommitted paths are staged, reserved and committed
// as one keyed request, followed to its RepositoryCommit, and settled when
// it lands.
func TestCommitConvergence(t *testing.T) {
	f := newCommitFixture(t, nil)
	f.write(t, "index.html", "<h1>shop</h1>")

	if err := f.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if got := f.code.verbs(); !slices.Equal(got, []string{codecommit.StageBundleAction, codecommit.Action}) {
		t.Fatalf("code add-on calls %v, want stage then commit", got)
	}
	stage := f.code.calls[0]
	if stage.path != "/clusters/"+testCluster+"/apis/code.railgrid.ai/v1alpha1/repositories/shop/"+codecommit.StageBundleAction || stage.input["repositoryUID"] != "uid-repo" {
		t.Errorf("stage %+v", stage)
	}
	commit := f.code.calls[1].input
	if commit["bundleRef"] != "bundle-1" || commit["requestID"] == "" || commit["files"] != nil || !strings.HasPrefix(commit["message"].(string), "Update index.html") {
		t.Errorf("commit input %v", commit)
	}
	ledger := f.ledger(t)
	if ledger.PendingCommit == nil || ledger.PendingCommit.Name == "" || ledger.PendingCommit.BundleRef != "bundle-1" ||
		!slices.Equal(ledger.PendingCommit.Paths, []string{"index.html"}) {
		t.Fatalf("pending commit %+v", ledger.PendingCommit)
	}
	if !slices.Equal(ledger.UncommittedPaths, []string{"index.html"}) {
		t.Errorf("uncommitted %v before the commit landed", ledger.UncommittedPaths)
	}

	// While its RepositoryCommit is not to be seen, the same request is
	// replayed, never staged again: the code add-on answers it with the
	// same commit.
	if err := f.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if got := f.code.verbs(); !slices.Equal(got, []string{codecommit.StageBundleAction, codecommit.Action, codecommit.Action}) ||
		f.code.calls[2].input["requestID"] != commit["requestID"] || f.code.calls[2].input["bundleRef"] != "bundle-1" {
		t.Errorf("a commit in flight was asked anew: %v", f.code.calls)
	}
	if f.ledger(t).PendingCommit.Name != ledger.PendingCommit.Name {
		t.Errorf("the replay bound another commit")
	}

	f.landCommit(t, ledger.PendingCommit.Name, commitPhaseSucceeded)
	if err := f.reconcile(t); err != nil {
		t.Fatal(err)
	}
	ledger = f.ledger(t)
	if ledger.PendingCommit != nil || len(ledger.UncommittedPaths) != 0 {
		t.Errorf("after the commit landed: pending %+v uncommitted %v", ledger.PendingCommit, ledger.UncommittedPaths)
	}
}

// An edit made after the commit left stays uncommitted when it lands.
func TestCommitKeepsALaterEdit(t *testing.T) {
	f := newCommitFixture(t, nil)
	f.write(t, "a.txt", "one")
	if err := f.reconcile(t); err != nil {
		t.Fatal(err)
	}
	pending := f.ledger(t).PendingCommit
	f.write(t, "a.txt", "two")
	f.landCommit(t, pending.Name, commitPhaseSucceeded)
	if err := f.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if got := f.ledger(t).UncommittedPaths; !slices.Equal(got, []string{"a.txt"}) {
		t.Errorf("uncommitted %v, want the later edit", got)
	}
}

// A failed RepositoryCommit is kept through a cooldown, not replayed at once.
func TestCommitFailureCoolsDown(t *testing.T) {
	f := newCommitFixture(t, nil)
	f.write(t, "a.txt", "one")
	if err := f.reconcile(t); err != nil {
		t.Fatal(err)
	}
	pending := f.ledger(t).PendingCommit
	f.landCommit(t, pending.Name, commitPhaseFailed)
	if err := f.reconcile(t); err != nil {
		t.Fatal(err)
	}
	got := f.ledger(t).PendingCommit
	if got == nil || got.BlockedReason != repositoryCommitFailedReason || got.BlockedAt == nil {
		t.Errorf("pending %+v, want blocked in its cooldown", got)
	}
	if calls := len(f.code.verbs()); calls != 2 {
		t.Errorf("the failed commit was replayed at once: %v", f.code.verbs())
	}
}

// A permanent refusal blocks the request instead of retrying it forever.
func TestCommitRefusalBlocks(t *testing.T) {
	f := newCommitFixture(t, nil)
	f.write(t, "a.txt", "one")
	f.code.fail = "action_forbidden"
	_ = f.reconcile(t)
	if got := f.code.verbs(); !slices.Equal(got, []string{codecommit.StageBundleAction}) {
		t.Fatalf("calls %v", got)
	}
	// Staging was refused: nothing was reserved, and the paths stay dirty.
	if ledger := f.ledger(t); ledger.PendingCommit != nil || !slices.Equal(ledger.UncommittedPaths, []string{"a.txt"}) {
		t.Errorf("ledger %+v", ledger)
	}
}

// A Repository a person attached gets the whole working copy as its first
// commit, once: the annotation is cleared when the paths are in the ledger.
func TestInitializeRepository(t *testing.T) {
	f := newCommitFixture(t, map[string]string{bindings.InitializeRepositoryAnnotation: "shop"})
	if _, err := f.files.PutFile(f.ctx(t), f.scope, appsworkspace.PutOptions{Path: "kept.txt", Data: []byte("from before")}); err != nil {
		t.Fatal(err)
	}
	if err := f.files.ClearUncommittedPaths(f.ctx(t), f.scope); err != nil {
		t.Fatal(err)
	}
	if err := f.reconcile(t); err != nil {
		t.Fatal(err)
	}
	p := f.project(t, "shop")
	if _, ok := p.Annotations[bindings.InitializeRepositoryAnnotation]; ok {
		t.Errorf("the request is still there: %v", p.Annotations)
	}
	if pending := f.ledger(t).PendingCommit; pending == nil || !slices.Contains(pending.Paths, "kept.txt") {
		t.Errorf("pending %+v, want the working copy committed", pending)
	}
}

// Deleting a project deletes its working copy and its stored rows.
func TestTeardownDeletesTheWorkingCopy(t *testing.T) {
	f := newCommitFixture(t, nil)
	f.write(t, "a.txt", "one")
	if err := f.store.PutProjectThumbnail(t.Context(), store.Scope{Cluster: testCluster, ProjectName: "shop", ProjectUID: "uid-shop"},
		store.ProjectThumbnail{PreviewRevision: 1, Variant: "v", ContentType: store.ContentTypePNG, SHA256: "d", Data: []byte("x"), CapturedAt: metav1.Now().Time}); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Delete(t.Context(), f.project(t, "shop")); err != nil {
		t.Fatal(err)
	}
	if err := f.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if exists, err := f.files.SourceTreeExists(f.ctx(t), f.scope); err != nil || exists {
		t.Errorf("the working copy is still there: %v %v", exists, err)
	}
	if _, err := f.store.GetProjectThumbnail(t.Context(), store.Scope{Cluster: testCluster, ProjectName: "shop", ProjectUID: "uid-shop"}); err == nil {
		t.Errorf("the thumbnail is still there")
	}
}

func TestCommitMessage(t *testing.T) {
	if got := commitMessage([]string{"web/index.html"}, nil); !strings.HasPrefix(got, "Update web/index.html\n") {
		t.Errorf("one file: %q", got)
	}
	if got := commitMessage([]string{"web/a", "api/b"}, []string{"web/c"}); !strings.HasPrefix(got, "Update 2 files, delete 1 file in web, api\n") {
		t.Errorf("several: %q", got)
	}
	many := make([]string, 200)
	for i := range many {
		many[i] = strings.Repeat("x", 30) + "/" + string(rune('a'+i%26))
	}
	if got := commitMessage(many, nil); utf8.RuneCountInString(got) > commitMessageMaxLength+40 || !strings.Contains(got, "more") {
		t.Errorf("many files: %d runes", utf8.RuneCountInString(got))
	}
}

func TestCommitSkipCIAnnotation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		annotations map[string]string
		wantSkipCI  bool
	}{
		{name: "default leaves promotion CI enabled"},
		{name: "explicit false leaves promotion CI enabled", annotations: map[string]string{skipCICommitsAnnotation: "false"}},
		{name: "opt-in true appends skip ci", annotations: map[string]string{skipCICommitsAnnotation: "true"}, wantSkipCI: true},
		{name: "opt-in is case-insensitive and trimmed", annotations: map[string]string{skipCICommitsAnnotation: " TRUE "}, wantSkipCI: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommitFixture(t, tc.annotations)
			f.write(t, "index.html", "<h1>shop</h1>")
			if err := f.reconcile(t); err != nil {
				t.Fatal(err)
			}
			if got := f.code.verbs(); !slices.Equal(got, []string{codecommit.StageBundleAction, codecommit.Action}) {
				t.Fatalf("code calls = %v, want stage then commit", got)
			}
			msg := f.code.calls[1].input["message"].(string)
			subject, _, _ := strings.Cut(msg, "\n")
			if got := strings.Contains(subject, skipCIToken); got != tc.wantSkipCI {
				t.Errorf("subject %q: contains %q = %v, want %v", subject, skipCIToken, got, tc.wantSkipCI)
			}
			if utf8.RuneCountInString(msg) > 512 {
				t.Errorf("message length = %d, exceeds 512", utf8.RuneCountInString(msg))
			}
		})
	}
}

func TestAppendSkipCI(t *testing.T) {
	// Idempotent if already present.
	already := "Update index.html [skip ci]\n\n- index.html"
	if got := appendSkipCI(already); got != already {
		t.Errorf("appendSkipCI was not idempotent: %q", got)
	}
	// Long subject + body stays within 512 runes and keeps [skip ci] on subject.
	long := strings.Repeat("a", 200) + "\n\n" + strings.Repeat("b", 400)
	got := appendSkipCI(long)
	subject, _, _ := strings.Cut(got, "\n")
	if !strings.HasSuffix(subject, " "+skipCIToken) {
		t.Errorf("long subject missing suffix: %q", subject)
	}
	if utf8.RuneCountInString(subject) > commitSubjectMaxLength {
		t.Errorf("subject length = %d, want <= %d", utf8.RuneCountInString(subject), commitSubjectMaxLength)
	}
	if utf8.RuneCountInString(got) > 512 {
		t.Errorf("total length = %d, want <= 512", utf8.RuneCountInString(got))
	}
}

var _ client.Object = &appsv1alpha1.Project{}
