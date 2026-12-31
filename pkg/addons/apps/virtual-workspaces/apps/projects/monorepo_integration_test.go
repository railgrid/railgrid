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
	return h.contents[relPath], nil
}
func (h *fakeHistory) ListTreeAtCommit(context.Context, workspace.SourceWorkspaceScope, string, string) ([]workspace.FileInfo, error) {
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

	// import-repositories MUST still return acme-mono despite legacy ProjectLabel and active project web.
	w = f.call(http.MethodGet, verbs.StudiosResource, "studio", "import-repositories", "", "", nil)
	var imports struct {
		Repositories []importRepositoryView `json:"repositories"`
	}
	result(t, w, &imports)
	if len(imports.Repositories) != 1 || imports.Repositories[0].ProjectCount != 1 || imports.Repositories[0].DefaultBranch != "main" {
		t.Fatalf("unexpected import-repositories: %+v", imports.Repositories)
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
	w := f.call(http.MethodGet, verbs.ProjectsResource, "web", "files", "", "", nil)
	var closureList listFilesView
	result(t, w, &closureList)
	if len(closureList.Files) != 2 || closureList.Scope != "closure" {
		t.Fatalf("expected 2 closure files, got %+v", closureList)
	}

	// scope=workspace returns full tree with sibling ownership metadata.
	w = f.call(http.MethodGet, verbs.ProjectsResource, "web", "files", "scope=workspace", "", nil)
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
		head:    sha,
		commits: []workspace.CommitSummary{{SHA: sha, ShortSHA: "1111111", Subject: "feat(web): init", AuthoredAt: time.Now()}},
		tree:    []workspace.FileInfo{{Path: "apps/web/index.html", Size: 10}},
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
	w = f.call(http.MethodGet, verbs.ProjectsResource, "web", "checkpoints", "", "", nil)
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
	w = f.call(http.MethodGet, verbs.ProjectsResource, "web", "checkpoints", "", "", nil)
	result(t, w, &cps)
	for _, cp := range cps.Items {
		if cp.Key == checkpointCI && cp.State != checkpointDone {
			t.Fatalf("expected CI checkpoint done after seeding workflow, got %+v", cp)
		}
	}

	// Restore MUST invoke History.RestoreSubpath with ownedPath="apps/web".
	rev, err := f.files.SourceRevision(f.ledgerCtx(), scope)
	if err != nil {
		t.Fatal(err)
	}
	_ = wr
	w = f.call(http.MethodPost, verbs.ProjectsResource, "web", "restore-workspace", "", input(map[string]any{
		"commitSHA":              sha,
		"expectedSourceRevision": rev,
	}), nil)
	result(t, w, nil)
	if hist.restored.commit != sha || hist.restored.path != "apps/web" {
		t.Fatalf("expected RestoreSubpath(%s, apps/web), got %+v", sha, hist.restored)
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
		head:    sha,
		commits: []workspace.CommitSummary{{SHA: sha, ShortSHA: "1111111", Subject: "init"}},
		tree:    []workspace.FileInfo{{Path: "apps/web/index.html", Size: 5}},
		restoreResult: &workspace.ReplaceTreeResult{
			Written:        []string{"apps/web/index.html"},
			Deleted:        []string{"apps/web/old.html"},
			SourceRevision: 0,
		},
	}
	f.server.opts.History = hist
	f.table = f.server.Table()
	scope := workspace.Scope{Cluster: testCluster, ProjectName: "web", ProjectUID: "uid-web", SourceWorkspaceName: swName, SourceWorkspaceUID: "uid-sw"}
	if _, err := f.files.WriteFile(f.ledgerCtx(), scope, workspace.WriteOptions{Path: "apps/web/index.html", Content: "v1"}); err != nil {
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

	// Reject empty-tree restore over non-empty ownedPath.
	hist.tree = nil
	w = f.call(http.MethodPost, verbs.ProjectsResource, "web", "restore-workspace", "", input(map[string]any{
		"commitSHA":              sha,
		"expectedSourceRevision": resp.SourceRevision,
	}), nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting empty-tree restore over non-empty ownedPath, got %d %s", w.Code, w.Body.String())
	}

	// Fail closed if ledger.Update fails.
	hist.tree = []workspace.FileInfo{{Path: "apps/web/index.html", Size: 5}}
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
		"expectedSourceRevision": resp.SourceRevision,
	}), nil)
	if w.Code < 500 {
		t.Fatalf("expected 5xx when ledger status update fails, got %d %s", w.Code, w.Body.String())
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
		bindings.RepositoryCreateOnlyAnnotation:   "true",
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
