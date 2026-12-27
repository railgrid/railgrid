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
//	GET    agents/{name}/workspace/_edge/browse?path=...
//	GET    agents/{name}/workspace/_edge/branches?folderId=...
//	GET    agents/{name}/workspace/_edge/worktrees?primaryFolderId=...&additionalFolderIds=...
//	GET    agents/{name}/workspace/_edge/session-meta?folderId=...
//	POST   agents/{name}/workspace/{sessionId}/session
//	POST   agents/{name}/workspace/{sessionId}/config
//	GET    agents/{name}/workspace/{sessionId}/git/status
//	GET    agents/{name}/workspace/{sessionId}/git/diff?folderId=...&path=...&scope=...
//	GET    agents/{name}/workspace/{sessionId}/files/list?folderId=...&path=...
//	GET    agents/{name}/workspace/{sessionId}/files/read?folderId=...&path=...
//	POST   agents/{name}/workspace/{sessionId}/files/resolve
//	DELETE agents/{name}/workspace/{sessionId}

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	authorizationv1 "k8s.io/api/authorization/v1"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	runnerclient "github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// EdgeWorkspaces is what the workspace verb needs of engine.Adapter.
type EdgeWorkspaces interface {
	SessionWorkspaceGitStatus(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string) (engine.SessionWorkspaceGitStatusResponse, error)
	SessionWorkspaceGitDiff(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID, folderID, relPath, diffScope string) (runner.WorkspaceGitDiff, error)
	SessionWorkspaceFilesList(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID, folderID, relPath string) (runner.WorkspaceFileList, error)
	SessionWorkspaceFileRead(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID, folderID, relPath string) (runner.WorkspaceFileContent, error)
	SessionWorkspaceFilesResolve(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string, paths []string) (runner.WorkspaceFileResolveResponse, error)
	DiscardSessionWorkspace(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string) error
	BrowseEdgeFolders(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, dirPath string) (runner.FolderBrowseResponse, error)
	ListEdgeFolderBranches(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, folderID string) (runner.FolderBranchesResponse, error)
	ListEdgeFolderWorkspaces(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, primaryFolderID string, additionalFolderIDs []string) (runner.FolderWorktreesResponse, error)
	EdgeSessionMeta(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, folderID string) (engine.EdgeSessionMetaResponse, error)
	EnsureSession(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string) (runner.SessionInfo, error)
	SetSessionConfigOption(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID, configID, value string) (engine.SessionConfigUpdateResult, error)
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
		writeStatus(w, http.StatusBadRequest, "BadRequest", "workspace path is required")
		return
	}

	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}

	if parts[0] == "_edge" {
		if r.Method != http.MethodGet || len(parts) != 2 {
			writeStatus(w, http.StatusNotFound, "NotFound", "unknown _edge workspace route")
			return
		}
		q := r.URL.Query()
		switch parts[1] {
		case "browse":
			if !s.mayAccessAgentEdge(w, r, c, &agent, "patch") {
				return
			}
			res, err := s.opts.EdgeWorkspaces.BrowseEdgeFolders(r.Context(), c.Cluster, &agent, q.Get("path"))
			if err != nil {
				writeEdgeWorkspaceErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, res)
		case "branches":
			if !s.mayAccessAgentEdge(w, r, c, &agent, "get") {
				return
			}
			folderID := strings.TrimSpace(q.Get("folderId"))
			if folderID == "" || !runs.ValidEdgeIdentifier(folderID) {
				writeStatus(w, http.StatusBadRequest, "BadRequest", "folderId is required and must be a valid identifier")
				return
			}
			res, err := s.opts.EdgeWorkspaces.ListEdgeFolderBranches(r.Context(), c.Cluster, &agent, folderID)
			if err != nil {
				writeEdgeWorkspaceErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, res)
		case "worktrees":
			if !s.mayAccessAgentEdge(w, r, c, &agent, "get") {
				return
			}
			primaryID := strings.TrimSpace(q.Get("primaryFolderId"))
			if primaryID == "" || !runs.ValidEdgeIdentifier(primaryID) {
				writeStatus(w, http.StatusBadRequest, "BadRequest", "primaryFolderId is required and must be a valid identifier")
				return
			}
			var addIDs []string
			if raw := strings.TrimSpace(q.Get("additionalFolderIds")); raw != "" {
				for _, p := range strings.Split(raw, ",") {
					if tp := strings.TrimSpace(p); tp != "" {
						if !runs.ValidEdgeIdentifier(tp) {
							writeStatus(w, http.StatusBadRequest, "BadRequest", "invalid additionalFolderIds entry")
							return
						}
						addIDs = append(addIDs, tp)
					}
				}
			}
			scope := assistant.Scope{Cluster: c.Cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
			viewer := assistant.Viewer{User: who.GetName(), Groups: who.GetGroups()}
			res, err := s.opts.EdgeWorkspaces.ListEdgeFolderWorkspaces(r.Context(), scope, viewer, c.Cluster, &agent, primaryID, addIDs)
			if err != nil {
				writeEdgeWorkspaceErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, res)
		case "session-meta":
			if !s.mayAccessAgentEdge(w, r, c, &agent, "get") {
				return
			}
			for key := range q {
				if key != "folderId" {
					writeStatus(w, http.StatusBadRequest, "BadRequest", "unsupported query parameter")
					return
				}
			}
			folderID := strings.TrimSpace(q.Get("folderId"))
			if folderID != "" && !runs.ValidEdgeIdentifier(folderID) {
				writeStatus(w, http.StatusBadRequest, "BadRequest", "folderId must be a valid identifier")
				return
			}
			res, err := s.opts.EdgeWorkspaces.EdgeSessionMeta(r.Context(), c.Cluster, &agent, folderID)
			if err != nil {
				writeEdgeWorkspaceErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, res)
		default:
			writeStatus(w, http.StatusNotFound, "NotFound", "unknown _edge workspace route")
		}
		return
	}

	sessionID := parts[0]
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
	case len(parts) == 3 && parts[1] == "files" && parts[2] == "list" && r.Method == http.MethodGet:
		q := r.URL.Query()
		res, err := s.opts.EdgeWorkspaces.SessionWorkspaceFilesList(r.Context(), scope, viewer, c.Cluster, &agent, sessionID, q.Get("folderId"), q.Get("path"))
		if err != nil {
			writeEdgeWorkspaceErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	case len(parts) == 3 && parts[1] == "files" && parts[2] == "read" && r.Method == http.MethodGet:
		q := r.URL.Query()
		relPath := strings.TrimSpace(q.Get("path"))
		if relPath == "" {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "path is required")
			return
		}
		res, err := s.opts.EdgeWorkspaces.SessionWorkspaceFileRead(r.Context(), scope, viewer, c.Cluster, &agent, sessionID, q.Get("folderId"), relPath)
		if err != nil {
			writeEdgeWorkspaceErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	case len(parts) == 3 && parts[1] == "files" && parts[2] == "resolve" && r.Method == http.MethodPost:
		var req runner.WorkspaceFileResolveRequest
		dec := json.NewDecoder(io.LimitReader(r.Body, 256<<10))
		if err := dec.Decode(&req); err != nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "invalid resolve request JSON")
			return
		}
		res, err := s.opts.EdgeWorkspaces.SessionWorkspaceFilesResolve(r.Context(), scope, viewer, c.Cluster, &agent, sessionID, req.Paths)
		if err != nil {
			writeEdgeWorkspaceErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	case len(parts) == 2 && parts[1] == "session" && r.Method == http.MethodPost:
		res, err := s.opts.EdgeWorkspaces.EnsureSession(r.Context(), scope, viewer, c.Cluster, &agent, sessionID)
		if err != nil {
			writeEdgeWorkspaceErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	case len(parts) == 2 && parts[1] == "config" && r.Method == http.MethodPost:
		var req runner.SessionConfigRequest
		dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
		if err := dec.Decode(&req); err != nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "invalid session config request JSON")
			return
		}
		configID := strings.TrimSpace(req.ConfigID)
		value := strings.TrimSpace(req.Value)
		if configID == "" || value == "" || len(configID) > 128 || len(value) > 128 ||
			strings.ContainsAny(configID, "\x00\r\n") || strings.ContainsAny(value, "\x00\r\n") {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "configId and value are required and must be bounded strings")
			return
		}
		res, err := s.opts.EdgeWorkspaces.SetSessionConfigOption(r.Context(), scope, viewer, c.Cluster, &agent, sessionID, configID, value)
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

func (s *Server) mayAccessAgentEdge(w http.ResponseWriter, r *http.Request, c *call, agent *agentsv1alpha1.Agent, verb string) bool {
	if s.opts.Reviewer == nil {
		return true
	}
	if agent == nil || agent.Spec.Runtime.Harness == nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "agent is not a harness agent")
		return false
	}
	who, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok {
		writeStatus(w, http.StatusUnauthorized, "Unauthorized", "the caller is not known")
		return false
	}
	resource := "linuxservers"
	switch agent.Spec.Runtime.Harness.EdgeRef.Kind {
	case "MacOSServer":
		resource = "macosservers"
	case "WindowsServer":
		resource = "windowsservers"
	}
	allowed, err := s.opts.Reviewer.Allowed(r.Context(), c.Cluster, who, authorizationv1.ResourceAttributes{
		Group:    edgesv1alpha1.GroupName,
		Version:  edgesv1alpha1.Version,
		Resource: resource,
		Verb:     verb,
		Name:     agent.Spec.Runtime.Harness.EdgeRef.Name,
	})
	if err != nil {
		writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "could not ask kcp about the caller")
		return false
	}
	if !allowed {
		writeStatus(w, http.StatusForbidden, "Forbidden", "you do not have permission to access this edge resource")
		return false
	}
	return true
}

func writeEdgeWorkspaceErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, assistantstore.ErrNotFound):
		writeStatus(w, http.StatusNotFound, "NotFound", err.Error())
	case errors.Is(err, engine.ErrWorkspaceForbidden):
		writeStatus(w, http.StatusForbidden, "Forbidden", err.Error())
	case errors.Is(err, engine.ErrWorkspaceBusy):
		writeStatus(w, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, engine.ErrWorkspaceNotBound), errors.Is(err, engine.ErrWorkspaceDirectMode), errors.Is(err, engine.ErrWorkspaceExternal), errors.Is(err, engine.ErrWorkspaceInvalid):
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
	default:
		var httpErr *runnerclient.HTTPError
		if errors.As(err, &httpErr) {
			switch httpErr.StatusCode {
			case http.StatusForbidden:
				if pe, ok := httpErr.ProtocolError(); ok && pe.Code == runner.ErrorForbidden && strings.TrimSpace(pe.Message) != "" {
					writeStatus(w, http.StatusForbidden, "Forbidden", strings.TrimSpace(pe.Message))
					return
				}
			case http.StatusNotFound:
				writeStatus(w, http.StatusNotFound, "NotFound", httpErr.Error())
				return
			case http.StatusConflict:
				writeStatus(w, http.StatusConflict, "Conflict", httpErr.Error())
				return
			case http.StatusBadRequest:
				writeStatus(w, http.StatusBadRequest, "BadRequest", httpErr.Error())
				return
			}
		}
		var protoErr *runner.Error
		if errors.As(err, &protoErr) {
			switch protoErr.Code {
			case runner.ErrorNotFound:
				writeStatus(w, http.StatusNotFound, "NotFound", protoErr.Message)
				return
			case runner.ErrorForbidden:
				writeStatus(w, http.StatusForbidden, "Forbidden", protoErr.Message)
				return
			case runner.ErrorBusy:
				writeStatus(w, http.StatusConflict, "Conflict", protoErr.Message)
				return
			case runner.ErrorInvalidRequest:
				writeStatus(w, http.StatusBadRequest, "BadRequest", protoErr.Message)
				return
			}
		}
		writeStatus(w, http.StatusBadGateway, "BadGateway", err.Error())
	}
}
