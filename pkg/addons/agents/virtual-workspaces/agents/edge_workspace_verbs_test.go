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
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type fakeEdgeWorkspaces struct {
	statusRes engine.SessionWorkspaceGitStatusResponse
	statusErr error
	diffRes   runner.WorkspaceGitDiff
	diffErr   error
	deleteErr error
}

func (f *fakeEdgeWorkspaces) SessionWorkspaceGitStatus(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string) (engine.SessionWorkspaceGitStatusResponse, error) {
	return f.statusRes, f.statusErr
}

func (f *fakeEdgeWorkspaces) SessionWorkspaceGitDiff(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string, string, string, string) (runner.WorkspaceGitDiff, error) {
	return f.diffRes, f.diffErr
}

func (f *fakeEdgeWorkspaces) DiscardSessionWorkspace(context.Context, assistant.Scope, assistant.Viewer, string, *agentsv1alpha1.Agent, string) error {
	return f.deleteErr
}

func callEdgeWorkspaceVerb(t *testing.T, svc EdgeWorkspaces, method, tail string) *httptest.ResponseRecorder {
	t.Helper()
	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "codex", UID: "agent-uid"},
	}
	c := fakes.Client(agent)
	s := New(Options{Clusters: fakes.Manager{C: c}, EdgeWorkspaces: svc})
	req := httptest.NewRequest(method, "/workspace/"+tail, nil)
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
}
