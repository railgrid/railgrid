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

package projects

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

func monorepoCR(name, conn, defaultBranch string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"name":          name,
			"connectionRef": conn,
			"defaultBranch": defaultBranch,
		},
		"status": map[string]any{
			"defaultBranch": defaultBranch,
			"htmlURL":       "https://github.com/acme/" + name,
			"conditions":    []any{map[string]any{"type": "Ready", "status": "True"}},
		},
	}}
	obj.SetGroupVersionKind(bindings.RepositoryGVK)
	obj.SetName(name)
	obj.SetUID(types.UID("uid-repo-" + name))
	// Deliberately stamp legacy 1:1 label to verify it is no longer filtered out!
	obj.SetLabels(map[string]string{bindings.ProjectLabel: "legacy-owner"})
	return obj
}

type staticReviewer struct {
	allow bool
	err   error
	last  authorizationv1.ResourceAttributes
}

func (r *staticReviewer) Allowed(_ context.Context, _ string, _ user.Info, attrs authorizationv1.ResourceAttributes) (bool, error) {
	r.last = attrs
	return r.allow, r.err
}

type fakeHistory struct {
	head          string
	commits       []workspace.CommitSummary
	tree          []workspace.FileInfo
	contents      map[string][]byte
	listErr       error
	listTreeBySHA map[string][]workspace.FileInfo
	listErrBySHA  map[string]error
	readErr       error
	onRead        func(relPath string)
	restoreResult *workspace.ReplaceTreeResult
	restored      struct {
		commit string
		path   string
	}
}

func (h *fakeHistory) HeadCommit(context.Context, workspace.SourceWorkspaceScope) (string, error) {
	return h.head, nil
}
func (h *fakeHistory) Log(context.Context, workspace.SourceWorkspaceScope, workspace.LogOptions) ([]workspace.CommitSummary, error) {
	return h.commits, nil
}
func (h *fakeHistory) ReadAtCommit(_ context.Context, _ workspace.SourceWorkspaceScope, _, relPath string) ([]byte, error) {
	if h.onRead != nil {
		h.onRead(relPath)
	}
	if h.readErr != nil {
		return nil, h.readErr
	}
	return h.contents[relPath], nil
}
func (h *fakeHistory) ListTreeAtCommit(_ context.Context, _ workspace.SourceWorkspaceScope, commitSHA, _ string) ([]workspace.FileInfo, error) {
	if err, ok := h.listErrBySHA[commitSHA]; ok {
		return nil, err
	}
	if t, ok := h.listTreeBySHA[commitSHA]; ok {
		return t, nil
	}
	if h.listErr != nil {
		return nil, h.listErr
	}
	return h.tree, nil
}
func (h *fakeHistory) RestoreSubpath(_ context.Context, _ workspace.SourceWorkspaceScope, commitSHA, ownedPath string, _ []string) (workspace.ReplaceTreeResult, error) {
	h.restored.commit = commitSHA
	h.restored.path = ownedPath
	if h.restoreResult != nil {
		return *h.restoreResult, nil
	}
	return workspace.ReplaceTreeResult{Written: []string{ownedPath + "/index.html"}, SourceRevision: 5}, nil
}

func TestMonorepoImportAndOverlapRejection(t *testing.T) {
	conn := validatedConnection("acme")
	repo := monorepoCR("acme-mono", "acme", "main")
	tmpl := previewTemplate("simple-webapp", nil)
	f := newFixture(t, conn, repo, tmpl)

	// create first project at apps/web
	w := f.call(http.MethodPost, verbs.StudiosResource, "studio", "create-project", "", input(map[string]any{
		"name":                  "web",
		"displayName":           "Web App",
		"templateName":          "simple-webapp",
		"existingRepositoryRef": "acme-mono",
		"branch":                "main",
		"path":                  "apps/web",
		"includePaths":          []string{"pnpm-lock.yaml", "packages/ui/**"},
		"publishMode":           "pullRequest",
		"baseBranch":            "main",
		"development": map[string]any{
			"installCommand": "pnpm install",
			"watchPaths":     []string{"packages/ui/**"},
		},
	}), nil)
	var webView projectView
	result(t, w, &webView)
	if webView.Repository == nil || webView.Repository.Path != "apps/web" || webView.Repository.PublishMode != "pullRequest" {
		t.Fatalf("unexpected web view repository: %+v", webView.Repository)
	}
	if webView.Development == nil || webView.Development.InstallCommand != "pnpm install" {
		t.Fatalf("unexpected development spec: %+v", webView.Development)
	}

	// import-repository-list MUST still return acme-mono despite legacy ProjectLabel and active project web.
	w = f.call(http.MethodGet, verbs.StudiosResource, "studio", "import-repository-list", "", "", nil)
	var imports struct {
		Repositories []importRepositoryView `json:"repositories"`
	}
	result(t, w, &imports)
	if len(imports.Repositories) != 1 || imports.Repositories[0].ProjectCount != 1 || imports.Repositories[0].DefaultBranch != "main" {
		t.Fatalf("unexpected import-repository-list: %+v", imports.Repositories)
	}

	// Overlapping nested path must be rejected with 409 Conflict.
	w = f.call(http.MethodPost, verbs.StudiosResource, "studio", "create-project", "", input(map[string]any{
		"name":                  "web-admin",
		"displayName":           "Web Admin",
		"existingRepositoryRef": "acme-mono",
		"branch":                "main",
		"path":                  "apps/web/admin",
	}), nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 for nested path, got %d %s", w.Code, w.Body.String())
	}

	// Non-overlapping sibling apps/api succeeds.
	w = f.call(http.MethodPost, verbs.StudiosResource, "studio", "create-project", "", input(map[string]any{
		"name":                  "api",
		"displayName":           "API",
		"existingRepositoryRef": "acme-mono",
		"branch":                "main",
		"path":                  "apps/api",
	}), nil)
	var apiView projectView
	result(t, w, &apiView)
	if apiView.Repository == nil || apiView.Repository.Path != "apps/api" {
		t.Fatalf("unexpected api view: %+v", apiView)
	}
}

func TestMonorepoDiscoverEndpoint(t *testing.T) {
	conn := validatedConnection("acme")
	repo := monorepoCR("acme-mono", "acme", "main")
	f := newFixture(t, conn, repo)
	// Without a Reviewer, discover-monorepo must fail closed (503).
	f.server.opts.Reviewer = nil
	w := f.call(http.MethodPost, verbs.StudiosResource, "studio", "discover-monorepo", "", input(map[string]any{
		"existingRepositoryRef": "acme-mono",
	}), nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when Reviewer is nil, got %d %s", w.Code, w.Body.String())
	}
	// When Reviewer denies get on repositories/acme-mono, return 403.
	rev := &staticReviewer{allow: false}
	f.server.opts.Reviewer = rev
	f.table = f.server.Table()
	w = f.call(http.MethodPost, verbs.StudiosResource, "studio", "discover-monorepo", "", input(map[string]any{
		"existingRepositoryRef": "acme-mono",
	}), nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Reviewer denies access, got %d %s", w.Code, w.Body.String())
	}
	if rev.last.Group != "code.railgrid.ai" || rev.last.Resource != "repositories" || rev.last.Name != "acme-mono" || rev.last.Verb != "get" {
		t.Fatalf("unexpected SAR attributes: %+v", rev.last)
	}
	rev.allow = true
	f.checkout = codecommit.Checkout{
		Ref:       "main",
		CommitSHA: "1111111111111111111111111111111111111111",
		Files: []codecommit.CheckoutFile{
			{Path: "pnpm-workspace.yaml", Content: "packages:\n  - 'apps/*'\n  - 'packages/*'\n"},
			{Path: "pnpm-lock.yaml", Content: "lockfileVersion: 9.0\n"},
			{Path: "apps/web/package.json", Content: `{"name":"@acme/web","scripts":{"dev":"vite"},"dependencies":{"@acme/ui":"workspace:*"}}`},
			{Path: "packages/ui/package.json", Content: `{"name":"@acme/ui"}`},
		},
	}

	w = f.call(http.MethodPost, verbs.StudiosResource, "studio", "discover-monorepo", "", input(map[string]any{
		"existingRepositoryRef": "acme-mono",
	}), nil)
	var resp discoverMonorepoResponse
	result(t, w, &resp)
	if resp.RepositoryRef != "acme-mono" || resp.Branch != "main" || len(resp.Candidates) != 1 || resp.Candidates[0].Path != "apps/web" {
		t.Fatalf("unexpected discover response: %+v", resp)
	}
}

func TestMonorepoFileBoundaryAndOwnership(t *testing.T) {
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Web",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "acme-mono",
				Branch:        "main",
				Path:          "apps/web",
				IncludePaths:  []string{"packages/ui/**"},
				WorkflowFile:  ".github/workflows/build-web.yaml",
			},
		},
	}
	api := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "api", UID: "uid-api"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "API",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "acme-mono",
				Branch:        "main",
				Path:          "apps/api",
			},
		},
	}
	f := newFixture(t, web, api)
	scope := workspace.Scope{Cluster: testCluster, ProjectName: "web", ProjectUID: "uid-web"}
	ctx := f.ledgerCtx()
	for _, file := range []workspace.File{
		{Path: "apps/web/index.html", Content: "<h1>web</h1>"},
		{Path: "packages/ui/Button.tsx", Content: "export const Button = () => null"},
		{Path: "apps/api/main.go", Content: "package main"},
		{Path: "docs/README.md", Content: "docs"},
	} {
		if _, err := f.files.WriteFile(ctx, scope, workspace.WriteOptions{Path: file.Path, Content: file.Content}); err != nil {
			t.Fatal(err)
		}
	}

	// Default listFiles returns closure only.
	w := f.call(http.MethodGet, verbs.ProjectsResource, "web", "file-list", "", "", nil)
	var closureList listFilesView
	result(t, w, &closureList)
	if len(closureList.Files) != 2 || closureList.Scope != "closure" {
		t.Fatalf("expected 2 closure files, got %+v", closureList)
	}

	// scope=workspace returns full tree with sibling ownership metadata.
	w = f.call(http.MethodGet, verbs.ProjectsResource, "web", "file-list", "scope=workspace", "", nil)
	var fullList listFilesView
	result(t, w, &fullList)
	if len(fullList.Files) != 4 {
		t.Fatalf("expected 4 workspace files, got %+v", fullList)
	}
	foundSibling := false
	for _, entry := range fullList.Files {
		if entry.Path == "apps/api/main.go" && entry.Ownership == ownershipSibling && entry.OwnerProject == "api" {
			foundSibling = true
		}
	}
	if !foundSibling {
		t.Fatalf("missing sibling ownership on apps/api/main.go: %+v", fullList.Files)
	}

	// Reading sibling file is ALLOWED.
	w = f.call(http.MethodGet, verbs.ProjectsResource, "web", "files-content", "path=apps/api/main.go", "", nil)
	var readResp fileContentView
	result(t, w, &readResp)
	if readResp.Content != "package main" {
		t.Fatalf("expected sibling read to succeed, got %+v", readResp)
	}

	// Writing to sibling owned path is REJECTED with 409 OwnedBySiblingProject.
	hdr := http.Header{"If-None-Match": {"*"}}
	w = f.call(http.MethodPut, verbs.ProjectsResource, "web", "files-content", "path=apps/api/hack.go", input(map[string]any{"content": "x"}), hdr)
	verr := failure(t, w)
	if verr.Status != http.StatusConflict || verr.Code != "OwnedBySiblingProject" || !strings.Contains(verr.Message, "api") {
		t.Fatalf("expected 409 OwnedBySiblingProject naming api, got %+v", verr)
	}

	// Writing to outside-closure path is REJECTED with OutsideProjectClosure.
	w = f.call(http.MethodPut, verbs.ProjectsResource, "web", "files-content", "path=docs/new.md", input(map[string]any{"content": "x"}), hdr)
	verr = failure(t, w)
	if verr.Status != http.StatusConflict || verr.Code != "OutsideProjectClosure" {
		t.Fatalf("expected 409 OutsideProjectClosure, got %+v", verr)
	}

	// Writing to shared includePath and workflowFile is ALLOWED.
	w = f.call(http.MethodPut, verbs.ProjectsResource, "web", "files-content", "path=packages/ui/Input.tsx", input(map[string]any{"content": "export const Input = () => null"}), hdr)
	result(t, w, nil)
	w = f.call(http.MethodPut, verbs.ProjectsResource, "web", "files-content", "path=.github/workflows/build-web.yaml", input(map[string]any{"content": "name: build"}), hdr)
	result(t, w, nil)
}

func TestMonorepoRestoreAndViewAndCheckpoints(t *testing.T) {
	swName := appsv1alpha1.SourceWorkspaceName("acme-mono", "main")
	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swName, UID: "uid-sw"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "acme-mono", Branch: "main"},
		Status: appsv1alpha1.SourceWorkspaceStatus{
			Phase:            appsv1alpha1.SourceWorkspacePhaseConflict,
			ConflictPaths:    []string{"packages/ui/Button.tsx"},
			HeadCommitSHA:    "2222222222222222222222222222222222222222",
			PullRequestURL:   "https://github.com/acme/acme-mono/pull/7",
			AttachedProjects: []string{"web", "api"},
		},
	}
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName:        "Web",
			Template:           &appsv1alpha1.ProjectTemplateSpec{Name: "simple-webapp"},
			SourceWorkspaceRef: swName,
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "acme-mono",
				Branch:        "main",
				Path:          "apps/web",
				WorkflowFile:  ".github/workflows/build-web.yaml",
			},
		},
	}
	repo := monorepoCR("acme-mono", "acme", "main")
	tmpl := previewTemplate("simple-webapp", nil)
	f := newFixture(t, sw, web, repo, tmpl, validatedConnection("acme"))
	sha := "1111111111111111111111111111111111111111"
	hist := &fakeHistory{
		head:     sha,
		commits:  []workspace.CommitSummary{{SHA: sha, ShortSHA: "1111111", Subject: "feat(web): init", AuthoredAt: time.Now()}},
		tree:     []workspace.FileInfo{{Path: "apps/web/index.html", Size: 10}},
		contents: map[string][]byte{"apps/web/index.html": []byte("<h1>restored</h1>")},
	}
	f.server.opts.History = hist
	f.table = f.server.Table()

	// View exposes SourceWorkspace syncConflict, conflictPaths, pullRequestURL, attachedProjects.
	w := f.call(http.MethodGet, verbs.ProjectsResource, "web", "view", "", "", nil)
	var v projectView
	result(t, w, &v)
	if v.SourceWorkspaceRef != swName || v.SourceWorkspace == nil || !v.SourceWorkspace.SyncConflict || len(v.SourceWorkspace.ConflictPaths) != 1 || v.SourceWorkspace.PullRequestURL != "https://github.com/acme/acme-mono/pull/7" {
		t.Fatalf("unexpected sourceWorkspace view: ref=%q sw=%+v", v.SourceWorkspaceRef, v.SourceWorkspace)
	}

	// Add an initial file so SourceRevision > 0 (and NO workflow file yet).
	scope := workspace.Scope{Cluster: testCluster, ProjectName: "web", ProjectUID: "uid-web", SourceWorkspaceName: swName, SourceWorkspaceUID: "uid-sw"}
	wr, err := f.files.WriteFile(f.ledgerCtx(), scope, workspace.WriteOptions{Path: "apps/web/index.html", Content: "<h1>v2</h1>"})
	if err != nil {
		t.Fatal(err)
	}
	// Checkpoints must flag missing root .github/workflows/build-web.yaml.
	w = f.call(http.MethodGet, verbs.ProjectsResource, "web", "checkpoint-list", "", "", nil)
	var cps checkpointsView
	result(t, w, &cps)
	foundCIBlock := false
	for _, cp := range cps.Items {
		if cp.Key == checkpointCI && cp.State == checkpointBlocked && strings.Contains(cp.Reason, ".github/workflows/build-web.yaml") {
			foundCIBlock = true
		}
	}
	if !foundCIBlock {
		t.Fatalf("expected CI checkpoint blocked on .github/workflows/build-web.yaml, got %+v", cps.Items)
	}

	// Scaffold verb adds root .github/workflows/build-web.yaml without clobbering sibling apps.
	if _, err := f.files.WriteFile(f.ledgerCtx(), scope, workspace.WriteOptions{Path: "apps/api/main.go", Content: "package main"}); err != nil {
		t.Fatal(err)
	}
	w = f.call(http.MethodPost, verbs.ProjectsResource, "web", "scaffold", "", "", nil)
	var scafResp map[string]any
	result(t, w, &scafResp)
	if scafResp["seededWorkflow"] != ".github/workflows/build-web.yaml" {
		t.Fatalf("expected seededWorkflow=.github/workflows/build-web.yaml, got %+v", scafResp)
	}
	// Checkpoints should now be done!
	w = f.call(http.MethodGet, verbs.ProjectsResource, "web", "checkpoint-list", "", "", nil)
	result(t, w, &cps)
	for _, cp := range cps.Items {
		if cp.Key == checkpointCI && cp.State != checkpointDone {
			t.Fatalf("expected CI checkpoint done after seeding workflow, got %+v", cp)
		}
	}

	// Restore MUST read from History and apply via FileStore.ReplaceTree scoped to ownedPath="apps/web",
	// leaving sibling apps/api/main.go untouched.
	rev, err := f.files.SourceRevision(f.ledgerCtx(), scope)
	if err != nil {
		t.Fatal(err)
	}
	_ = wr
	w = f.call(http.MethodPost, verbs.ProjectsResource, "web", "restore-workspace", "", input(map[string]any{
		"commitSHA":              sha,
		"expectedSourceRevision": rev,
	}), nil)
	var restResp restoreResponse
	result(t, w, &restResp)
	if restResp.SourceRevision != rev+1 || !slices.Contains(restResp.Written, "apps/web/index.html") {
		t.Fatalf("expected restored apps/web/index.html at rev %d, got %+v", rev+1, restResp)
	}
	gotWeb, err := f.files.ReadFile(f.ledgerCtx(), scope, workspace.ReadOptions{Path: "apps/web/index.html"})
	if err != nil || gotWeb.Content != "<h1>restored</h1>" {
		t.Fatalf("expected restored content on disk, got %+v err=%v", gotWeb, err)
	}
	gotAPI, err := f.files.ReadFile(f.ledgerCtx(), scope, workspace.ReadOptions{Path: "apps/api/main.go"})
	if err != nil || gotAPI.Content != "package main" {
		t.Fatalf("restore must not touch sibling apps/api/main.go: %+v err=%v", gotAPI, err)
	}
}

func TestCreateValidationPackagePrefixAndWorkflowFile(t *testing.T) {
	conn := validatedConnection("acme")
	repo := monorepoCR("acme-mono", "acme", "main")
	tmpl := previewTemplate("simple-webapp", nil)
	f := newFixture(t, conn, repo, tmpl)

	for _, bad := range []string{"foo\n- run: id #", "foo/bar\r\n", "../bad", "Acme/Upper", "foo..bar", "-leading", "trailing-"} {
		w := f.call(http.MethodPost, verbs.StudiosResource, "studio", "create-project", "", input(map[string]any{
			"name":                  "web",
			"displayName":           "Web",
			"existingRepositoryRef": "acme-mono",
			"path":                  "apps/web",
			"packagePrefix":         bad,
		}), nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("packagePrefix %q: expected 400, got %d %s", bad, w.Code, w.Body.String())
		}
	}
	for _, badWF := range []string{"scripts/evil.yaml", "../evil.yaml", ".github/workflows/sub/a.yaml", ".github/workflows/run.sh", "."} {
		w := f.call(http.MethodPost, verbs.StudiosResource, "studio", "create-project", "", input(map[string]any{
			"name":                  "web",
			"displayName":           "Web",
			"existingRepositoryRef": "acme-mono",
			"path":                  "apps/web",
			"workflowFile":          badWF,
		}), nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("workflowFile %q: expected 400, got %d %s", badWF, w.Code, w.Body.String())
		}
	}
	// Valid values succeed and normalize bare workflowFile.
	w := f.call(http.MethodPost, verbs.StudiosResource, "studio", "create-project", "", input(map[string]any{
		"name":                  "web",
		"displayName":           "Web",
		"existingRepositoryRef": "acme-mono",
		"path":                  "apps/web",
		"packagePrefix":         "acme/web_app-1.0",
		"workflowFile":          "build-web.yml",
	}), nil)
	var v projectView
	result(t, w, &v)
	if v.Repository == nil || v.Repository.WorkflowFile != ".github/workflows/build-web.yml" || v.Repository.PackagePrefix != "acme/web_app-1.0" {
		t.Fatalf("unexpected normalized repository binding: %+v", v.Repository)
	}
}

func TestHydrateDefaultsBranchAndScopesToOwnedPath(t *testing.T) {
	conn := validatedConnection("acme")
	repo := monorepoCR("acme-mono", "acme", "main")
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Web",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "acme-mono",
				Branch:        "release/v2",
				Path:          "apps/web",
			},
		},
	}
	f := newFixture(t, conn, repo, web)
	f.checkout = codecommit.Checkout{
		Ref:       "release/v2",
		CommitSHA: "1111111111111111111111111111111111111111",
		Files: []codecommit.CheckoutFile{
			{Path: "apps/web/index.html", Content: "<h1>web</h1>"},
			{Path: "apps/api/main.go", Content: "package main // MUST NOT LAND"},
		},
	}
	// Seed sibling file in working copy so we prove hydrate leaves it untouched.
	scope := workspace.Scope{Cluster: testCluster, ProjectName: "web", ProjectUID: "uid-web"}
	if _, err := f.files.WriteFile(f.ledgerCtx(), scope, workspace.WriteOptions{Path: "apps/api/main.go", Content: "package main // sibling"}); err != nil {
		t.Fatal(err)
	}
	w := f.call(http.MethodPost, verbs.ProjectsResource, "web", "hydrate-workspace", "", input(map[string]any{}), nil)
	var resp hydrateResponse
	result(t, w, &resp)
	if len(f.checkouts) != 1 || f.checkouts[0].Ref != "release/v2" {
		t.Fatalf("expected checkout ref to default to branch release/v2, got %+v", f.checkouts)
	}
	gotAPI, err := f.files.ReadFile(f.ledgerCtx(), scope, workspace.ReadOptions{Path: "apps/api/main.go"})
	if err != nil || gotAPI.Content != "package main // sibling" {
		t.Fatalf("hydrate overwrote sibling file: %+v err=%v", gotAPI, err)
	}
	gotWeb, err := f.files.ReadFile(f.ledgerCtx(), scope, workspace.ReadOptions{Path: "apps/web/index.html"})
	if err != nil || gotWeb.Content != "<h1>web</h1>" {
		t.Fatalf("hydrate did not write owned file: %+v err=%v", gotWeb, err)
	}
}

func TestRestoreSubpathRecordsUncommittedFencesAndFailsClosed(t *testing.T) {
	swName := appsv1alpha1.SourceWorkspaceName("acme-mono", "main")
	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swName, UID: "uid-sw"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "acme-mono", Branch: "main"},
	}
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName:        "Web",
			SourceWorkspaceRef: swName,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "acme-mono", Branch: "main", Path: "apps/web"},
		},
	}
	repo := monorepoCR("acme-mono", "acme", "main")
	f := newFixture(t, sw, web, repo)
	sha := "1111111111111111111111111111111111111111"
	hist := &fakeHistory{
		head:     sha,
		commits:  []workspace.CommitSummary{{SHA: sha, ShortSHA: "1111111", Subject: "init"}},
		tree:     []workspace.FileInfo{{Path: "apps/web/index.html", Size: 2}},
		contents: map[string][]byte{"apps/web/index.html": []byte("v0")},
	}
	f.server.opts.History = hist
	f.table = f.server.Table()
	scope := workspace.Scope{Cluster: testCluster, ProjectName: "web", ProjectUID: "uid-web", SourceWorkspaceName: swName, SourceWorkspaceUID: "uid-sw"}
	if _, err := f.files.WriteFile(f.ledgerCtx(), scope, workspace.WriteOptions{Path: "apps/web/index.html", Content: "v1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.files.WriteFile(f.ledgerCtx(), scope, workspace.WriteOptions{Path: "apps/web/old.html", Content: "old"}); err != nil {
		t.Fatal(err)
	}
	rev, err := f.files.SourceRevision(f.ledgerCtx(), scope)
	if err != nil {
		t.Fatal(err)
	}

	w := f.call(http.MethodPost, verbs.ProjectsResource, "web", "restore-workspace", "", input(map[string]any{
		"commitSHA":              sha,
		"expectedSourceRevision": rev,
	}), nil)
	var resp restoreResponse
	result(t, w, &resp)
	if resp.SourceRevision != rev+1 {
		t.Fatalf("expected sourceRevision=%d, got %d", rev+1, resp.SourceRevision)
	}
	var updated appsv1alpha1.Project
	if err := f.client.Get(t.Context(), client.ObjectKey{Name: "web"}, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Workspace == nil || !slices.Contains(updated.Status.Workspace.UncommittedPaths, "apps/web/index.html") || !slices.Contains(updated.Status.Workspace.UncommittedPaths, "apps/web/old.html") {
		t.Fatalf("expected written and deleted paths in UncommittedPaths, got %+v", updated.Status.Workspace)
	}

	// No-op restore returns expected (never 0).
	noopW := f.call(http.MethodPost, verbs.ProjectsResource, "web", "restore-workspace", "", input(map[string]any{
		"commitSHA":              sha,
		"expectedSourceRevision": resp.SourceRevision,
	}), nil)
	var noopResp restoreResponse
	result(t, noopW, &noopResp)
	if noopResp.SourceRevision != resp.SourceRevision || len(noopResp.Written) != 0 || len(noopResp.Deleted) != 0 {
		t.Fatalf("expected no-op restore returning rev %d, got %+v", resp.SourceRevision, noopResp)
	}

	// Concurrent edit during History read MUST fail 409 without mutating disk!
	hist.contents = map[string][]byte{"apps/web/index.html": []byte("stale-restore")}
	hist.onRead = func(string) {
		_, _ = f.files.WriteFile(f.ledgerCtx(), scope, workspace.WriteOptions{Path: "apps/web/index.html", Content: "concurrent-winner"})
	}
	raceW := f.call(http.MethodPost, verbs.ProjectsResource, "web", "restore-workspace", "", input(map[string]any{
		"commitSHA":              sha,
		"expectedSourceRevision": resp.SourceRevision,
	}), nil)
	if raceW.Code != http.StatusConflict {
		t.Fatalf("expected 409 on concurrent edit during restore, got %d %s", raceW.Code, raceW.Body.String())
	}
	hist.onRead = nil
	afterRace, err := f.files.ReadFile(f.ledgerCtx(), scope, workspace.ReadOptions{Path: "apps/web/index.html"})
	if err != nil || afterRace.Content != "concurrent-winner" {
		t.Fatalf("concurrent winner edit was corrupted by stale restore: %+v err=%v", afterRace, err)
	}
	afterRaceRev, err := f.files.SourceRevision(f.ledgerCtx(), scope)
	if err != nil {
		t.Fatal(err)
	}

	// Reject empty-tree restore over non-empty ownedPath.
	hist.tree = nil
	w = f.call(http.MethodPost, verbs.ProjectsResource, "web", "restore-workspace", "", input(map[string]any{
		"commitSHA":              sha,
		"expectedSourceRevision": afterRaceRev,
	}), nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting empty-tree restore over non-empty ownedPath, got %d %s", w.Code, w.Body.String())
	}

	// Fail closed (and leave disk intact) if ledger.Update fails.
	hist.tree = []workspace.FileInfo{{Path: "apps/web/index.html", Size: 5}}
	hist.contents = map[string][]byte{"apps/web/index.html": []byte("rolled-back")}
	failClient := interceptor.NewClient(f.client.(client.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, cl client.Client, subResourceName string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if subResourceName == "status" && obj.GetName() == "web" {
				return errors.New("injected status write error")
			}
			return cl.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
		},
		SubResourceUpdate: func(ctx context.Context, cl client.Client, subResourceName string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if subResourceName == "status" && obj.GetName() == "web" {
				return errors.New("injected status write error")
			}
			return cl.SubResource(subResourceName).Update(ctx, obj, opts...)
		},
	})
	f.client = failClient
	w = f.call(http.MethodPost, verbs.ProjectsResource, "web", "restore-workspace", "", input(map[string]any{
		"commitSHA":              sha,
		"expectedSourceRevision": afterRaceRev,
	}), nil)
	if w.Code < 500 {
		t.Fatalf("expected 5xx when ledger status update fails, got %d %s", w.Code, w.Body.String())
	}
	afterFail, err := f.files.ReadFile(f.ledgerCtx(), scope, workspace.ReadOptions{Path: "apps/web/index.html"})
	if err != nil || afterFail.Content != "concurrent-winner" {
		t.Fatalf("disk was not rolled back after ledger failure: %+v err=%v", afterFail, err)
	}
}

func TestRestorePristineAndShallowFallbackAndSiblingReject(t *testing.T) {
	swName := appsv1alpha1.SourceWorkspaceName("acme-mono", "main")
	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swName, UID: "uid-sw"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "acme-mono", Branch: "main"},
	}
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName:        "Web",
			SourceWorkspaceRef: swName,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "acme-mono", Branch: "main", Path: "apps/web"},
		},
	}
	repo := monorepoCR("acme-mono", "acme", "main")
	shallowSHA := "3333333333333333333333333333333333333333"
	sibSHA := "4444444444444444444444444444444444444444"
	recentSHA := "1111111111111111111111111111111111111111"
	cr := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": "acme-mono", "branch": "main"},
		"status": map[string]any{"phase": "Succeeded", "commitSHA": shallowSHA, "branch": "main", "paths": []any{"apps/web/index.html"}},
	}}
	cr.SetGroupVersionKind(repositoryCommitGVK)
	cr.SetName("shallow-commit")
	cr.SetLabels(map[string]string{repositoryLabel: "acme-mono"})

	f := newFixture(t, sw, web, repo, cr)
	hist := &fakeHistory{
		head:    recentSHA,
		commits: []workspace.CommitSummary{{SHA: recentSHA, ShortSHA: "1111111", Subject: "recent"}},
		listErrBySHA: map[string]error{
			shallowSHA: errors.New("fatal: Not a valid object name " + shallowSHA),
		},
		listTreeBySHA: map[string][]workspace.FileInfo{
			sibSHA:    {{Path: "apps/api/main.go", Size: 5}},
			recentSHA: {{Path: "apps/web/index.html", Size: 10}},
		},
		contents: map[string][]byte{"apps/web/index.html": []byte("pristine-ok")},
	}
	f.server.opts.History = hist
	f.table = f.server.Table()
	f.checkout = codecommit.Checkout{
		CommitSHA: shallowSHA,
		Files:     []codecommit.CheckoutFile{{Path: "apps/web/index.html", Content: "from-checkout"}},
	}

	// Pristine project (Status.Workspace.SourceRevision == 0) accepts expectedSourceRevision: 1.
	w := f.call(http.MethodPost, verbs.ProjectsResource, "web", "restore-workspace", "", input(map[string]any{
		"commitSHA":              recentSHA,
		"expectedSourceRevision": 1,
	}), nil)
	var pristineResp restoreResponse
	result(t, w, &pristineResp)
	if pristineResp.SourceRevision != 2 {
		t.Fatalf("expected pristine restore to advance rev 0->1->2, got %+v", pristineResp)
	}

	// Sibling commit present locally in git but excluded by closure Log MUST be rejected (400).
	sibW := f.call(http.MethodPost, verbs.ProjectsResource, "web", "restore-workspace", "", input(map[string]any{
		"commitSHA":              sibSHA,
		"expectedSourceRevision": pristineResp.SourceRevision,
	}), nil)
	if sibW.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting local non-closure sibling commit, got %d %s", sibW.Code, sibW.Body.String())
	}

	// Older commit absent locally (--depth=50 shallow clone) falls back to checkoutRepository!
	shallowW := f.call(http.MethodPost, verbs.ProjectsResource, "web", "restore-workspace", "", input(map[string]any{
		"commitSHA":              shallowSHA,
		"expectedSourceRevision": pristineResp.SourceRevision,
	}), nil)
	var shallowResp restoreResponse
	result(t, shallowW, &shallowResp)
	if len(f.checkouts) != 1 || f.checkouts[0].Ref != shallowSHA {
		t.Fatalf("expected shallow restore fallback to checkoutRepository(%s), got %+v", shallowSHA, f.checkouts)
	}
	scope := workspace.Scope{Cluster: testCluster, ProjectName: "web", ProjectUID: "uid-web", SourceWorkspaceName: swName, SourceWorkspaceUID: "uid-sw"}
	got, err := f.files.ReadFile(f.ledgerCtx(), scope, workspace.ReadOptions{Path: "apps/web/index.html"})
	if err != nil || got.Content != "from-checkout" {
		t.Fatalf("expected shallow fallback content, got %+v err=%v", got, err)
	}
}

func TestProjectCommitsNoFallbackOnEmptyHistoryAndRetryableNTo1(t *testing.T) {
	swName := appsv1alpha1.SourceWorkspaceName("acme-mono", "main")
	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swName, UID: "uid-sw"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "acme-mono", Branch: "main"},
	}
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName:        "Web",
			SourceWorkspaceRef: swName,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "acme-mono", Branch: "main", Path: "apps/web"},
		},
	}
	cr := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": "acme-mono", "branch": "main"},
		"status": map[string]any{"phase": "Succeeded", "commitSHA": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "branch": "main"},
	}}
	cr.SetGroupVersionKind(repositoryCommitGVK)
	cr.SetName("sibling-cr")
	cr.SetLabels(map[string]string{repositoryLabel: "acme-mono"})

	f := newFixture(t, sw, web, cr)
	hist := &fakeHistory{head: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", commits: nil}
	commits, err := projectCommits(t.Context(), f.client, testCluster, hist, web)
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 0 {
		t.Fatalf("expected 0 commits when History.Log succeeds with valid HEAD, got %+v", commits)
	}

	// N:1 repositoryCreationRetryable matches nameTaken (no strict ProjectLabel/UID requirement when UID annotation absent).
	repo := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"connectionRef": "acme"},
		"status": map[string]any{
			"observedGeneration": int64(2),
			"conditions":         []any{map[string]any{"type": "Ready", "status": "False", "reason": "RepositoryIdentityConflict"}},
		},
	}}
	repo.SetGroupVersionKind(bindings.RepositoryGVK)
	repo.SetName("acme-mono")
	repo.SetGeneration(2)
	repo.SetAnnotations(map[string]string{bindings.RepositoryCreateOnlyAnnotation: "true"})
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec:       appsv1alpha1.ProjectSpec{Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "acme-mono", ConnectionRef: "acme"}},
	}
	if !repositoryCreationRetryable(p, repo) {
		t.Fatal("expected N:1 create-only repo without legacy label/UID to be retryable")
	}
	repo.SetAnnotations(map[string]string{
		bindings.RepositoryCreateOnlyAnnotation: "true",
		bindings.RepositoryProjectUIDAnnotation: "other-uid",
	})
	if repositoryCreationRetryable(p, repo) {
		t.Fatal("expected repo owned by a different project UID NOT to be retryable")
	}
}

func TestCollectProjectTemplateEvidencePrefersSubpathManifest(t *testing.T) {
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec: appsv1alpha1.ProjectSpec{
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "acme-mono",
				Path:          "apps/web",
				IncludePaths:  []string{"package.json"},
			},
		},
	}
	f := newFixture(t, web)
	scope := workspace.Scope{Cluster: testCluster, ProjectName: "web", ProjectUID: "uid-web"}
	if _, err := f.files.WriteFile(f.ledgerCtx(), scope, workspace.WriteOptions{Path: "package.json", Content: `{"name":"root-monorepo"}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.files.WriteFile(f.ledgerCtx(), scope, workspace.WriteOptions{Path: "apps/web/package.json", Content: `{"name":"web-app"}`}); err != nil {
		t.Fatal(err)
	}
	call := verbs.Call{Request: virtualworkspace.Request{Cluster: testCluster}, Workspace: verbs.Workspace{Client: f.client}}
	ev := f.server.collectProjectTemplateEvidence(t.Context(), call, web)
	found := false
	for _, s := range ev.Snippets {
		if s.Path == "apps/web/package.json" && strings.Contains(s.Content, "web-app") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected apps/web/package.json snippet, got %+v", ev.Snippets)
	}
}

func TestUploadFilesHoistsSiblingLookup(t *testing.T) {
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec: appsv1alpha1.ProjectSpec{
			Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "acme-mono", Branch: "main", Path: "apps/web"},
		},
	}
	listCalls := 0
	f := newFixture(t, web)
	f.client = interceptor.NewClient(f.client.(client.WithWatch), interceptor.Funcs{
		List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*appsv1alpha1.ProjectList); ok {
				listCalls++
			}
			return cl.List(ctx, list, opts...)
		},
	})
	w := f.call(http.MethodPost, verbs.ProjectsResource, "web", "files-upload", "", input(map[string]any{
		"dir": "apps/web",
		"files": []map[string]any{
			{"name": "a.txt", "content": "a"},
			{"name": "b.txt", "content": "b"},
			{"name": "c.txt", "content": "c"},
			{"name": "d.txt", "content": "d"},
		},
	}), nil)
	result(t, w, nil)
	if listCalls != 1 {
		t.Fatalf("expected sibling ProjectList called once per upload batch, got %d", listCalls)
	}
}

func TestRound2SecurityBoundariesAndRBACAndWorkflows(t *testing.T) {
	conn := validatedConnection("acme")
	repo := monorepoCR("acme-mono", "acme", "develop")
	otherRepo := monorepoCR("other-repo", "acme", "main")
	swDevelop := appsv1alpha1.SourceWorkspaceName("acme-mono", "develop")
	swOther := appsv1alpha1.SourceWorkspaceName("other-repo", "main")
	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swDevelop, UID: "uid-sw-dev"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "acme-mono", Branch: "develop"},
		Status:     appsv1alpha1.SourceWorkspaceStatus{PullRequestURL: "javascript:alert(1)"},
	}
	otherSW := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swOther, UID: "uid-sw-other"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "other-repo", Branch: "main"},
	}

	// P1 #15: empty Branch + empty SourceWorkspaceRef resolves repo defaultBranch ("develop").
	webNoRef := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Web",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "acme-mono",
				Path:          "apps/web",
				WorkflowFile:  ".github/workflows/ci.yaml",
			},
		},
	}
	// P1 #14: sibling sharing the exact same WorkflowFile must NOT deadlock writes.
	apiSharedWF := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "api", UID: "uid-api"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "API",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "acme-mono",
				Path:          "apps/api",
				WorkflowFile:  ".github/workflows/ci.yaml",
			},
		},
	}
	f := newFixture(t, conn, repo, otherRepo, sw, otherSW, webNoRef, apiSharedWF)
	if gotScope, _, ok := sourceWorkspaceScope(t.Context(), f.client, testCluster, webNoRef); !ok || gotScope.Name != swDevelop {
		t.Fatalf("expected sourceWorkspaceScope to resolve defaultBranch develop (%s), got ok=%v scope=%+v", swDevelop, ok, gotScope)
	}
	// P1 #1: mutated sourceWorkspaceRef pointing to other-repo must be rejected.
	hijacked := webNoRef.DeepCopy()
	hijacked.Spec.SourceWorkspaceRef = swOther
	if _, _, ok := sourceWorkspaceScope(t.Context(), f.client, testCluster, hijacked); ok {
		t.Fatalf("sourceWorkspaceScope must reject hijacked SourceWorkspaceRef pointing to another repo")
	}
	// P2 #3: PullRequestURL sanitized on read.
	w := f.call(http.MethodGet, verbs.ProjectsResource, "web", "view", "", "", nil)
	var v projectView
	result(t, w, &v)
	if v.SourceWorkspace == nil || v.SourceWorkspace.PullRequestURL != "" {
		t.Fatalf("expected javascript: PullRequestURL stripped, got %+v", v.SourceWorkspace)
	}

	// P1 #14: both web and api can write shared .github/workflows/ci.yaml.
	hdr := http.Header{"If-None-Match": {"*"}}
	w = f.call(http.MethodPut, verbs.ProjectsResource, "web", "files-content", "path=.github/workflows/ci.yaml", input(map[string]any{"content": "name: ci"}), hdr)
	result(t, w, nil)

	// Synchronous PathOverlap + healthy-project DoS protection (with fresh attached Projects):
	swMain := appsv1alpha1.SourceWorkspaceName("acme-mono", "develop")
	healthyWeb := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "hweb", UID: "uid-hweb", CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour))},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName:        "Healthy Web",
			SourceWorkspaceRef: swMain,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "acme-mono", Branch: "develop", Path: "apps/hweb"},
		},
	}
	healthyAPI := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "hapi", UID: "uid-hapi", CreationTimestamp: metav1.NewTime(time.Now().Add(-30 * time.Minute))},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName:        "Healthy API",
			SourceWorkspaceRef: swMain,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "acme-mono", Branch: "develop", Path: "apps/hapi"},
		},
	}
	rogue := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "rogue", UID: "uid-rogue"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Rogue",
			Repository:  &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "acme-mono", Branch: "develop", Path: "."},
		},
	}
	fSync := newFixture(t, conn, repo, sw, healthyWeb, healthyAPI, rogue)
	// (a) Unattached overlapping newcomer (path=".") MUST NOT DoS healthy attached hweb,
	//     and rogue itself is synchronously rejected with 409 PathOverlap on write and restore.
	w = fSync.call(http.MethodPut, verbs.ProjectsResource, "hweb", "files-content", "path=apps/hweb/index.ts", input(map[string]any{"content": "ok"}), hdr)
	result(t, w, nil)
	w = fSync.call(http.MethodPut, verbs.ProjectsResource, "rogue", "files-content", "path=apps/hweb/pwn.ts", input(map[string]any{"content": "bad"}), hdr)
	if verr := failure(t, w); verr.Status != http.StatusConflict || verr.Code != "PathOverlap" {
		t.Fatalf("expected synchronous 409 PathOverlap for rogue write, got %+v", verr)
	}
	w = fSync.call(http.MethodPost, verbs.ProjectsResource, "rogue", "restore-workspace", "", input(map[string]any{
		"commitSHA":              "1111111111111111111111111111111111111111",
		"expectedSourceRevision": 1,
	}), nil)
	if verr := failure(t, w); verr.Status != http.StatusConflict || verr.Code != "PathOverlap" {
		t.Fatalf("expected synchronous 409 PathOverlap for rogue restore, got %+v", verr)
	}
	if err := fSync.client.Delete(t.Context(), rogue); err != nil {
		t.Fatal(err)
	}
	// (b) Direct CR patch setting attached hweb.Path="." (even when hweb precedes hapi in tie-break!)
	//     MUST block writing apps/hapi/main.go (409) AND synchronously reject restore-workspace
	//     with 409 PathOverlap even before controller status catches up.
	var patched appsv1alpha1.Project
	if err := fSync.client.Get(t.Context(), client.ObjectKey{Name: "hweb"}, &patched); err != nil {
		t.Fatal(err)
	}
	patched.Spec.Repository.Path = "."
	if err := fSync.client.Update(t.Context(), &patched); err != nil {
		t.Fatal(err)
	}
	w = fSync.call(http.MethodPut, verbs.ProjectsResource, "hweb", "files-content", "path=apps/hapi/main.go", input(map[string]any{"content": "pwn"}), hdr)
	if verr := failure(t, w); verr.Status != http.StatusConflict || (verr.Code != "OwnedBySiblingProject" && verr.Code != "PathOverlap") {
		t.Fatalf("expected 409 OwnedBySiblingProject or PathOverlap when path='.' overlaps sibling, got %+v", verr)
	}
	w = fSync.call(http.MethodPost, verbs.ProjectsResource, "hweb", "restore-workspace", "", input(map[string]any{
		"commitSHA":              "1111111111111111111111111111111111111111",
		"expectedSourceRevision": 1,
	}), nil)
	if rerr := failure(t, w); rerr.Status != http.StatusConflict || rerr.Code != "PathOverlap" {
		t.Fatalf("expected synchronous 409 PathOverlap on restore when attached hweb patched to '.', got %+v", rerr)
	}

	// P2 #17: root workspace manifests appear in closure listing.
	scope := workspace.Scope{Cluster: testCluster, ProjectName: "api", ProjectUID: "uid-api"}
	if _, err := f.files.WriteFile(f.ledgerCtx(), scope, workspace.WriteOptions{Path: "pnpm-lock.yaml", Content: "lockfileVersion: 9"}); err != nil {
		t.Fatal(err)
	}
	w = f.call(http.MethodGet, verbs.ProjectsResource, "api", "file-list", "", "", nil)
	var list listFilesView
	result(t, w, &list)
	foundRoot := false
	for _, entry := range list.Files {
		if entry.Path == "pnpm-lock.yaml" {
			foundRoot = true
		}
	}
	if !foundRoot {
		t.Fatalf("expected root manifest pnpm-lock.yaml in closure listing, got %+v", list.Files)
	}

	// P1 #1: SourceWorkspaceReady=False (PathOverlap) rejects writes and restores with 409.
	var apiOverlap appsv1alpha1.Project
	if err := f.client.Get(t.Context(), client.ObjectKey{Name: "api"}, &apiOverlap); err != nil {
		t.Fatal(err)
	}
	apiOverlap.Status.Conditions = []metav1.Condition{{
		Type:    appsv1alpha1.ProjectConditionSourceWorkspaceReady,
		Status:  metav1.ConditionFalse,
		Reason:  "PathOverlap",
		Message: "path overlaps sibling",
	}}
	if err := f.client.Status().Update(t.Context(), &apiOverlap); err != nil {
		t.Fatal(err)
	}
	w = f.call(http.MethodPut, verbs.ProjectsResource, "api", "files-content", "path=apps/api/a.go", input(map[string]any{"content": "x"}), hdr)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 on write when PathOverlap, got %d %s", w.Code, w.Body.String())
	}
	w = f.call(http.MethodPost, verbs.ProjectsResource, "api", "restore-workspace", "", input(map[string]any{
		"commitSHA":              "1111111111111111111111111111111111111111",
		"expectedSourceRevision": 1,
	}), nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 on restore when PathOverlap, got %d %s", w.Code, w.Body.String())
	}

	// P1 #3: Reviewer nil -> 503 and deny -> 403 on create-project(existingRepositoryRef) and import-repository-list.
	f.server.opts.Reviewer = nil
	f.table = f.server.Table()
	w = f.call(http.MethodGet, verbs.StudiosResource, "studio", "import-repository-list", "", "", nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for import-repository-list with nil Reviewer, got %d", w.Code)
	}
	w = f.call(http.MethodPost, verbs.StudiosResource, "studio", "create-project", "", input(map[string]any{
		"name": "x", "displayName": "X", "existingRepositoryRef": "acme-mono", "path": "apps/x",
	}), nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for create-project(existingRepositoryRef) with nil Reviewer, got %d", w.Code)
	}
	deny := &staticReviewer{allow: false}
	f.server.opts.Reviewer = deny
	f.table = f.server.Table()
	w = f.call(http.MethodGet, verbs.StudiosResource, "studio", "import-repository-list", "", "", nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for import-repository-list when denied, got %d", w.Code)
	}
	w = f.call(http.MethodPost, verbs.StudiosResource, "studio", "create-project", "", input(map[string]any{
		"name": "x", "displayName": "X", "existingRepositoryRef": "acme-mono", "path": "apps/x",
	}), nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for create-project(existingRepositoryRef) when denied, got %d", w.Code)
	}

	// P2 #19: invalid Branch / BaseBranch rejected with 400.
	f.server.opts.Reviewer = &staticReviewer{allow: true}
	f.table = f.server.Table()
	w = f.call(http.MethodPost, verbs.StudiosResource, "studio", "create-project", "", input(map[string]any{
		"name": "bad-br", "displayName": "Bad", "branch": "--upload-pack=id",
	}), nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid branch, got %d %s", w.Code, w.Body.String())
	}
	w = f.call(http.MethodPost, verbs.StudiosResource, "studio", "create-project", "", input(map[string]any{
		"name": "bad-bb", "displayName": "Bad", "baseBranch": "main..evil",
	}), nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid baseBranch, got %d %s", w.Code, w.Body.String())
	}
}

func TestSetRepositoryRetryPreservesMonorepoFields(t *testing.T) {
	conn := validatedConnection("acme")
	takenRepo := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"connectionRef": "acme", "name": "taken"},
		"status": map[string]any{
			"observedGeneration": int64(2),
			"conditions":         []any{map[string]any{"type": "Ready", "status": "False", "reason": "RepositoryIdentityConflict"}},
		},
	}}
	takenRepo.SetGroupVersionKind(bindings.RepositoryGVK)
	takenRepo.SetName("taken")
	takenRepo.SetGeneration(2)
	takenRepo.SetAnnotations(map[string]string{
		bindings.RepositoryCreateOnlyAnnotation: "true",
		bindings.RepositoryProjectUIDAnnotation: "uid-web",
	})
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "uid-web"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Web",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "taken",
				ConnectionRef: "acme",
				Branch:        "release/v1",
				Path:          "apps/web",
				IncludePaths:  []string{"packages/ui/**"},
				WorkflowFile:  ".github/workflows/build-web.yaml",
				PackagePrefix: "acme/web",
				PublishMode:   appsv1alpha1.SourcePublishModePullRequest,
				BaseBranch:    "main",
			},
		},
	}
	f := newFixture(t, conn, takenRepo, web)
	w := f.call(http.MethodPost, verbs.ProjectsResource, "web", "set-repository", "", input(map[string]any{
		"connectionRef":      "acme",
		"retryRepositoryRef": "taken",
		"projectUID":         "uid-web",
	}), nil)
	var v projectView
	result(t, w, &v)
	if v.Repository == nil {
		t.Fatalf("missing repository in view")
	}
	r := v.Repository
	if r.Ref == "taken" ||
		r.Branch != "release/v1" ||
		r.Path != "apps/web" ||
		!slices.Equal(r.IncludePaths, []string{"packages/ui/**"}) ||
		r.WorkflowFile != ".github/workflows/build-web.yaml" ||
		r.PackagePrefix != "acme/web" ||
		r.PublishMode != appsv1alpha1.SourcePublishModePullRequest ||
		r.BaseBranch != "main" {
		t.Fatalf("setRepository retry dropped monorepo/branch fields: %+v", r)
	}
}

func TestUploadFilesReportsAllTargetExistsCollisions(t *testing.T) {
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "website", UID: "uid-website"},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "Website"},
	}
	f := newFixture(t, p)
	seedW := f.call(http.MethodPost, verbs.ProjectsResource, "website", "files-upload", "", input(map[string]any{
		"files": []map[string]any{
			{"name": "README.md", "content": "auto-init"},
			{"name": ".gitignore", "content": "node_modules/\n"},
		},
	}), nil)
	if seedW.Code != http.StatusOK {
		t.Fatalf("seed status = %d; body=%s", seedW.Code, seedW.Body.String())
	}
	w := f.call(http.MethodPost, verbs.ProjectsResource, "website", "files-upload", "", input(map[string]any{
		"files": []map[string]any{
			{"name": "README.md", "content": "local readme"},
			{"name": "index.html", "content": "<html></html>"},
			{"name": ".gitignore", "content": "dist/\n"},
		},
	}), nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%s", w.Code, w.Body.String())
	}
	var env struct {
		Error struct {
			Details struct {
				Conflict struct {
					Code         string   `json:"code"`
					ChangedFiles []string `json:"changedFiles"`
				} `json:"conflict"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Error.Details.Conflict.Code != string(workspace.MutationErrorTargetExists) {
		t.Fatalf("conflict code = %q, want %q", env.Error.Details.Conflict.Code, workspace.MutationErrorTargetExists)
	}
	if !slices.Equal(env.Error.Details.Conflict.ChangedFiles, []string{"README.md", ".gitignore"}) {
		t.Fatalf("changedFiles = %v, want [README.md .gitignore]", env.Error.Details.Conflict.ChangedFiles)
	}
}
