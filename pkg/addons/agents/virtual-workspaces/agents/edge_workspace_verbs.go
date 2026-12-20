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

// Local folder workspace inspection and cleanup verbs on an Agent:
//
//	GET    agents/{name}/workspace/{sessionId}/git/status
//	GET    agents/{name}/workspace/{sessionId}/git/diff?folderId=...&path=...&scope=...
//	DELETE agents/{name}/workspace/{sessionId}

import (
	"context"
	"errors"
	"net/http"
	"strings"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// EdgeWorkspaces is what the workspace verb needs of engine.Adapter.
type EdgeWorkspaces interface {
	SessionWorkspaceGitStatus(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string) (engine.SessionWorkspaceGitStatusResponse, error)
	SessionWorkspaceGitDiff(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID, folderID, relPath, diffScope string) (runner.WorkspaceGitDiff, error)
	DiscardSessionWorkspace(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string) error
}

func (s *Server) edgeWorkspace(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.EdgeWorkspaces == nil {
		writeStatus(w, http.StatusNotImplemented, "NotImplemented", "this add-on runs without local folder workspace inspection")
		return
	}
	who, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok || who.GetName() == "" {
		writeStatus(w, http.StatusForbidden, "Forbidden", "no authenticated caller")
		return
	}
	tail := strings.Trim(strings.TrimPrefix(c.Tail, "/"), "/")
	parts := strings.Split(tail, "/")
	if len(parts) < 1 || parts[0] == "" {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "session ID is required")
		return
	}
	sessionID := parts[0]

	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	scope := assistant.Scope{Cluster: c.Cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	viewer := assistant.Viewer{User: who.GetName(), Groups: who.GetGroups()}

	switch {
	case len(parts) == 3 && parts[1] == "git" && parts[2] == "status" && r.Method == http.MethodGet:
		res, err := s.opts.EdgeWorkspaces.SessionWorkspaceGitStatus(r.Context(), scope, viewer, c.Cluster, &agent, sessionID)
		if err != nil {
			writeEdgeWorkspaceErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	case len(parts) == 3 && parts[1] == "git" && parts[2] == "diff" && r.Method == http.MethodGet:
		q := r.URL.Query()
		res, err := s.opts.EdgeWorkspaces.SessionWorkspaceGitDiff(r.Context(), scope, viewer, c.Cluster, &agent, sessionID, q.Get("folderId"), q.Get("path"), q.Get("scope"))
		if err != nil {
			writeEdgeWorkspaceErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	case len(parts) == 1 && r.Method == http.MethodDelete:
		if err := s.opts.EdgeWorkspaces.DiscardSessionWorkspace(r.Context(), scope, viewer, c.Cluster, &agent, sessionID); err != nil {
			writeEdgeWorkspaceErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeStatus(w, http.StatusNotFound, "NotFound", "unknown workspace route")
	}
}

func writeEdgeWorkspaceErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, assistantstore.ErrNotFound):
		writeStatus(w, http.StatusNotFound, "NotFound", err.Error())
	case errors.Is(err, engine.ErrWorkspaceNotBound), errors.Is(err, engine.ErrWorkspaceDirectMode):
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
	default:
		writeStatus(w, http.StatusBadGateway, "BadGateway", err.Error())
	}
}
