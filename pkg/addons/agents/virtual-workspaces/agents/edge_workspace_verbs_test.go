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

package agents

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	runnerclient "github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	runnerharness "github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type fakeEdgeWorkspaces struct {
	statusRes       engine.SessionWorkspaceGitStatusResponse
	statusErr       error
	diffRes         runner.WorkspaceGitDiff
	diffErr         error
	deleteErr       error
	browseRes       runner.FolderBrowseResponse
	browseErr       error
	branchesRes     runner.FolderBranchesResponse
	branchesErr     error
	worktreesRes    runner.FolderWorktreesResponse
	worktreesErr    error
	filesListRes    runner.WorkspaceFileList
	filesListErr    error
	fileReadRes     runner.WorkspaceFileContent
	fileReadErr     error
	filesResolveRes runner.WorkspaceFileResolveResponse
	filesResolveErr error
	sessionMetaRes  engine.EdgeSessionMetaResponse
	sessionMetaErr  error
	lastMetaFolder  string
	ensureSessRes   runner.SessionInfo
	ensureSessErr   error
	setConfigRes    engine.SessionConfigUpdateResult
	setConfigErr    error
}

func (f *fakeEdgeWorkspaces) SessionWorkspaceGitStatus(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string) (engine.SessionWorkspaceGitStatusResponse, error) {
	return f.statusRes, f.statusErr
}

func (f *fakeEdgeWorkspaces) SessionWorkspaceGitDiff(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string, string, string, string) (runner.WorkspaceGitDiff, error) {
	return f.diffRes, f.diffErr
}

func (f *fakeEdgeWorkspaces) SessionWorkspaceFilesList(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string, string, string) (runner.WorkspaceFileList, error) {
	return f.filesListRes, f.filesListErr
}

func (f *fakeEdgeWorkspaces) SessionWorkspaceFileRead(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string, string, string) (runner.WorkspaceFileContent, error) {
	return f.fileReadRes, f.fileReadErr
}

func (f *fakeEdgeWorkspaces) SessionWorkspaceFilesResolve(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string, []string) (runner.WorkspaceFileResolveResponse, error) {
	return f.filesResolveRes, f.filesResolveErr
}

func (f *fakeEdgeWorkspaces) DiscardSessionWorkspace(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string) error {
	return f.deleteErr
}

func (f *fakeEdgeWorkspaces) BrowseEdgeFolders(context.Context, string, *agentsv1alpha1.Agent, string) (runner.FolderBrowseResponse, error) {
	return f.browseRes, f.browseErr
}

func (f *fakeEdgeWorkspaces) ListEdgeFolderBranches(context.Context, string, *agentsv1alpha1.Agent, string) (runner.FolderBranchesResponse, error) {
	return f.branchesRes, f.branchesErr
}

func (f *fakeEdgeWorkspaces) ListEdgeFolderWorkspaces(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string, []string) (runner.FolderWorktreesResponse, error) {
	return f.worktreesRes, f.worktreesErr
}

func (f *fakeEdgeWorkspaces) EdgeSessionMeta(_ context.Context, _ string, _ *agentsv1alpha1.Agent, folderID string) (engine.EdgeSessionMetaResponse, error) {
	f.lastMetaFolder = folderID
	return f.sessionMetaRes, f.sessionMetaErr
}

func (f *fakeEdgeWorkspaces) EnsureSession(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string) (runner.SessionInfo, error) {
	return f.ensureSessRes, f.ensureSessErr
}

func (f *fakeEdgeWorkspaces) SetSessionConfigOption(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string, string, string) (engine.SessionConfigUpdateResult, error) {
	return f.setConfigRes, f.setConfigErr
}

func callEdgeWorkspaceVerb(t *testing.T, svc EdgeWorkspaces, method, tail string) *httptest.ResponseRecorder {
	return callEdgeWorkspaceVerbBody(t, svc, method, tail, "")
}

func callEdgeWorkspaceVerbBody(t *testing.T, svc EdgeWorkspaces, method, tail, body string) *httptest.ResponseRecorder {
	t.Helper()
	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "codex", UID: "agent-uid"},
	}
	c := fakes.Client(agent)
	s := New(Options{Clusters: fakes.Manager{C: c}, EdgeWorkspaces: svc})
	req := httptest.NewRequest(method, "/workspace/"+tail, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	tailPath, _, _ := strings.Cut(tail, "?")
	ctx := virtualworkspace.WithRequest(req.Context(), virtualworkspace.Request{
		Cluster:  "c1",
		Group:    agentsv1alpha1.GroupName,
		Version:  agentsv1alpha1.Version,
		Resource: "agents",
		Name:     "codex",
		Verb:     "workspace",
		Tail:     tailPath,
	})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func TestEdgeWorkspaceVerbs(t *testing.T) {
	t.Run("git status", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			statusRes: engine.SessionWorkspaceGitStatusResponse{
				WorkspaceKey:    "ws-1",
				Mode:            "worktree",
				PrimaryFolderID: "railgrid",
				Folders:         []runner.WorkspaceGitStatus{{FolderID: "railgrid", Mode: "worktree", Branch: "railgrid/ws-1", Clean: true}},
			},
		}, http.MethodGet, "sess-1/git/status")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d %s", w.Code, w.Body)
		}
		var got engine.SessionWorkspaceGitStatusResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.PrimaryFolderID != "railgrid" || len(got.Folders) != 1 {
			t.Fatalf("unexpected status response: %+v", got)
		}
	})

	t.Run("git diff", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			diffRes: runner.WorkspaceGitDiff{FolderID: "railgrid", Path: "README.md", Scope: "working", UnifiedDiff: "+hello\n"},
		}, http.MethodGet, "sess-1/git/diff?folderId=railgrid&path=README.md&scope=working")
		if w.Code != http.StatusOK {
			t.Fatalf("diff = %d %s", w.Code, w.Body)
		}
	})

	t.Run("discard worktree 204", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{}, http.MethodDelete, "sess-1")
		if w.Code != http.StatusNoContent {
			t.Fatalf("delete = %d %s", w.Code, w.Body)
		}
	})

	t.Run("discard direct refused 400", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{deleteErr: engine.ErrWorkspaceDirectMode}, http.MethodDelete, "sess-1")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("delete direct = %d %s, want 400", w.Code, w.Body)
		}
	})

	t.Run("unbound session 400", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{statusErr: engine.ErrWorkspaceNotBound}, http.MethodGet, "sess-1/git/status")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("unbound = %d %s, want 400", w.Code, w.Body)
		}
	})

	t.Run("missing session 404", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{statusErr: assistantstore.ErrNotFound}, http.MethodGet, "sess-1/git/status")
		if w.Code != http.StatusNotFound {
			t.Fatalf("missing = %d %s, want 404", w.Code, w.Body)
		}
	})

	t.Run("discard external refused 400", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{deleteErr: engine.ErrWorkspaceExternal}, http.MethodDelete, "sess-1")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("delete external = %d %s, want 400", w.Code, w.Body)
		}
	})

	t.Run("edge browse", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			browseRes: runner.FolderBrowseResponse{
				Roots:   []string{"/repos"},
				Path:    "/repos",
				Entries: []runner.BrowseEntry{{Name: "railgrid", Path: "/repos/railgrid", IsGitRepo: true}},
			},
		}, http.MethodGet, "_edge/browse?path=/repos")
		if w.Code != http.StatusOK {
			t.Fatalf("browse = %d %s", w.Code, w.Body)
		}
		var got runner.FolderBrowseResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Entries) != 1 || got.Entries[0].Name != "railgrid" {
			t.Fatalf("unexpected browse response: %+v", got)
		}
	})

	t.Run("edge branches", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			branchesRes: runner.FolderBranchesResponse{
				FolderID:      "railgrid",
				CurrentBranch: "main",
				Branches:      []runner.FolderBranch{{Name: "main", Current: true}},
			},
		}, http.MethodGet, "_edge/branches?folderId=railgrid")
		if w.Code != http.StatusOK {
			t.Fatalf("branches = %d %s", w.Code, w.Body)
		}
	})

	t.Run("edge worktrees", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			worktreesRes: runner.FolderWorktreesResponse{
				Worktrees: []runner.WorktreeSummary{{Name: "ext-wt", Path: "/repos/ext-wt", External: true}},
			},
		}, http.MethodGet, "_edge/worktrees?primaryFolderId=railgrid")
		if w.Code != http.StatusOK {
			t.Fatalf("worktrees = %d %s", w.Code, w.Body)
		}
	})

	t.Run("files list", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			filesListRes: runner.WorkspaceFileList{
				FolderID: "railgrid",
				Path:     "src",
				Entries:  []runner.WorkspaceFileEntry{{Name: "main.go", Path: "src/main.go", Size: 42}},
			},
		}, http.MethodGet, "sess-1/files/list?folderId=railgrid&path=src")
		if w.Code != http.StatusOK {
			t.Fatalf("files list = %d %s", w.Code, w.Body)
		}
		var got runner.WorkspaceFileList
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Entries) != 1 || got.Entries[0].Path != "src/main.go" {
			t.Fatalf("unexpected files list: %+v", got)
		}
	})

	t.Run("files read", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			fileReadRes: runner.WorkspaceFileContent{
				FolderID: "railgrid",
				Path:     "src/main.go",
				Content:  "package main\n",
				Size:     13,
			},
		}, http.MethodGet, "sess-1/files/read?folderId=railgrid&path=src/main.go")
		if w.Code != http.StatusOK {
			t.Fatalf("files read = %d %s", w.Code, w.Body)
		}
	})

	t.Run("files read missing path 400", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{}, http.MethodGet, "sess-1/files/read?folderId=railgrid")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("files read missing path = %d %s, want 400", w.Code, w.Body)
		}
	})

	t.Run("runner policy 403 maps to 403 Forbidden", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			fileReadErr: &runnerclient.HTTPError{
				StatusCode: http.StatusForbidden,
				Body:       []byte(`{"code":"forbidden","retryable":false,"message":".git directory cannot be accessed"}`),
			},
		}, http.MethodGet, "sess-1/files/read?folderId=railgrid&path=.git/config")
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), ".git directory cannot be accessed") {
			t.Fatalf("policy 403 = %d %s, want 403 with policy message", w.Code, w.Body)
		}
	})

	t.Run("runner ErrorNotFound maps to 404", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			fileReadErr: &runner.Error{Code: runner.ErrorNotFound, Message: "path not found in workspace"},
		}, http.MethodGet, "sess-1/files/read?folderId=railgrid&path=missing.txt")
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "path not found in workspace") {
			t.Fatalf("not found = %d %s, want 404", w.Code, w.Body)
		}
	})

	t.Run("runner ErrorInvalidRequest maps to 400", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			fileReadErr: &runner.Error{Code: runner.ErrorInvalidRequest, Message: "path must be a safe relative path"},
		}, http.MethodGet, "sess-1/files/read?folderId=railgrid&path=../escape")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid request = %d %s, want 400", w.Code, w.Body)
		}
	})

	t.Run("non-policy 403 stays 502 BadGateway", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			fileReadErr: &runnerclient.HTTPError{
				StatusCode: http.StatusForbidden,
				Body:       []byte(`<html>proxy denied</html>`),
			},
		}, http.MethodGet, "sess-1/files/read?folderId=railgrid&path=README.md")
		if w.Code != http.StatusBadGateway {
			t.Fatalf("non-policy 403 = %d %s, want 502", w.Code, w.Body)
		}
	})

	t.Run("files resolve", func(t *testing.T) {
		w := callEdgeWorkspaceVerbBody(t, &fakeEdgeWorkspaces{
			filesResolveRes: runner.WorkspaceFileResolveResponse{
				Matches: []runner.WorkspaceFileResolveMatch{{
					Input:    "src/main.go",
					FolderID: "railgrid",
					Path:     "src/main.go",
					HostPath: "/repos/railgrid/src/main.go",
				}},
			},
		}, http.MethodPost, "sess-1/files/resolve", `{"paths":["src/main.go","missing.go"]}`)
		if w.Code != http.StatusOK {
			t.Fatalf("files resolve = %d %s", w.Code, w.Body)
		}
		var got runner.WorkspaceFileResolveResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Matches) != 1 || got.Matches[0].Path != "src/main.go" {
			t.Fatalf("unexpected resolve response: %+v", got)
		}
	})

	t.Run("files resolve invalid JSON 400", func(t *testing.T) {
		w := callEdgeWorkspaceVerbBody(t, &fakeEdgeWorkspaces{}, http.MethodPost, "sess-1/files/resolve", `{bad`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("files resolve bad JSON = %d %s, want 400", w.Code, w.Body)
		}
	})

	t.Run("files resolve unbound 400", func(t *testing.T) {
		w := callEdgeWorkspaceVerbBody(t, &fakeEdgeWorkspaces{
			filesResolveErr: engine.ErrWorkspaceNotBound,
		}, http.MethodPost, "sess-1/files/resolve", `{"paths":["src/main.go"]}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("files resolve unbound = %d %s, want 400", w.Code, w.Body)
		}
	})

	t.Run("ensure session", func(t *testing.T) {
		w := callEdgeWorkspaceVerb(t, &fakeEdgeWorkspaces{
			ensureSessRes: runner.SessionInfo{SessionID: "acp-1", Warm: true},
		}, http.MethodPost, "sess-1/session")
		if w.Code != http.StatusOK {
			t.Fatalf("ensure session = %d %s, want 200", w.Code, w.Body)
		}
	})

	t.Run("edge session-meta", func(t *testing.T) {
		svc := &fakeEdgeWorkspaces{
			sessionMetaRes: engine.EdgeSessionMetaResponse{
				Harness: "antigravity",
				ConfigOptions: []runnerharness.ConfigOption{
					{ID: "mode", Name: "Mode", CurrentValue: "default"},
				},
				AvailableCommands: []runnerharness.AvailableCommand{
					{Name: "grill-me", Description: "Interview me to align on a plan."},
				},
			},
		}
		w := callEdgeWorkspaceVerb(t, svc, http.MethodGet, "_edge/session-meta?folderId=railgrid")
		if w.Code != http.StatusOK {
			t.Fatalf("session-meta = %d %s, want 200", w.Code, w.Body)
		}
		if svc.lastMetaFolder != "railgrid" {
			t.Fatalf("lastMetaFolder = %q, want railgrid", svc.lastMetaFolder)
		}
		var got engine.EdgeSessionMetaResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Harness != "antigravity" || len(got.AvailableCommands) != 1 || got.AvailableCommands[0].Name != "grill-me" {
			t.Fatalf("unexpected session-meta: %+v", got)
		}

		// Empty folderId is permitted for global defaults.
		wGlobal := callEdgeWorkspaceVerb(t, svc, http.MethodGet, "_edge/session-meta")
		if wGlobal.Code != http.StatusOK || svc.lastMetaFolder != "" {
			t.Fatalf("global session-meta = %d folder=%q", wGlobal.Code, svc.lastMetaFolder)
		}

		// Raw filesystem paths and unsupported query parameters are rejected with 400.
		if bad := callEdgeWorkspaceVerb(t, svc, http.MethodGet, "_edge/session-meta?folderId=/etc/passwd"); bad.Code != http.StatusBadRequest {
			t.Fatalf("raw path folderId = %d, want 400", bad.Code)
		}
		if bad := callEdgeWorkspaceVerb(t, svc, http.MethodGet, "_edge/session-meta?path=/etc/passwd"); bad.Code != http.StatusBadRequest {
			t.Fatalf("unsupported path param = %d, want 400", bad.Code)
		}
	})

	t.Run("session config update and validation", func(t *testing.T) {
		w := callEdgeWorkspaceVerbBody(t, &fakeEdgeWorkspaces{
			setConfigRes: engine.SessionConfigUpdateResult{AppliedLive: true},
		}, http.MethodPost, "sess-1/config", `{"configId":"mode","value":"plan"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("session config = %d %s, want 200", w.Code, w.Body)
		}
		bad := callEdgeWorkspaceVerbBody(t, &fakeEdgeWorkspaces{}, http.MethodPost, "sess-1/config", `{"configId":"","value":"plan"}`)
		if bad.Code != http.StatusBadRequest {
			t.Fatalf("session config bad = %d %s, want 400", bad.Code, bad.Body)
		}
		forbidden := callEdgeWorkspaceVerbBody(t, &fakeEdgeWorkspaces{
			setConfigErr: &runner.Error{Code: runner.ErrorForbidden, Message: "exceeds edge ceiling"},
		}, http.MethodPost, "sess-1/config", `{"configId":"mode","value":"bypassPermissions"}`)
		if forbidden.Code != http.StatusForbidden {
			t.Fatalf("session config forbidden = %d %s, want 403", forbidden.Code, forbidden.Body)
		}
	})
}
