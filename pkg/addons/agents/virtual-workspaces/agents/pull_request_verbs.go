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
	"errors"
	"net/http"
	"strings"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/client-go/rest"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// SessionPullRequests is what the pull-requests verb needs of engine.Adapter.
type SessionPullRequests interface {
	ListSessionPullRequests(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, workspaceConfig *rest.Config, sessionID string) ([]engine.TrackedPullRequest, bool, error)
	DismissSessionPullRequest(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID, prKey string) error
}

func (s *Server) sessionPullRequests(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.PullRequests == nil {
		writeStatus(w, http.StatusNotImplemented, "NotImplemented", "this add-on runs without session pull request tracking")
		return
	}
	who, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok || strings.TrimSpace(who.GetName()) == "" {
		writeStatus(w, http.StatusForbidden, "Forbidden", "no authenticated caller")
		return
	}
	caller := strings.TrimSpace(who.GetName())
	sessionID := strings.TrimSpace(r.URL.Query().Get("sessionId"))
	if sessionID == "" {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "sessionId query parameter is required")
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	scope := assistant.Scope{Cluster: c.Cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	viewer := assistant.Viewer{User: caller, Groups: who.GetGroups()}

	if r.Method == http.MethodDelete {
		prKey := strings.TrimSpace(r.URL.Query().Get("key"))
		if prKey == "" {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "key query parameter is required")
			return
		}
		if err := s.opts.PullRequests.DismissSessionPullRequest(r.Context(), scope, viewer, sessionID, prKey); err != nil {
			writeSessionPRError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Gate live code.railgrid.ai/v1alpha1 pullrequests enrichment on the
	// caller's own RBAC permission so the add-on never acts as a confused deputy.
	var codeCfg *rest.Config
	if s.opts.Reviewer == nil {
		codeCfg = c.config
	} else if allowed, err := s.opts.Reviewer.Allowed(r.Context(), c.Cluster, who, authorizationv1.ResourceAttributes{
		Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "pullrequests", Verb: "list",
	}); err == nil && allowed {
		codeCfg = c.config
	}

	items, canDismiss, err := s.opts.PullRequests.ListSessionPullRequests(r.Context(), scope, viewer, codeCfg, sessionID)
	if err != nil {
		writeSessionPRError(w, err)
		return
	}
	if canDismiss && s.opts.Reviewer != nil {
		allowed, err := s.opts.Reviewer.Allowed(r.Context(), c.Cluster, who, authorizationv1.ResourceAttributes{
			Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version, Resource: "agents", Subresource: "pull-requests", Name: agent.Name, Verb: "delete",
		})
		if err != nil || !allowed {
			canDismiss = false
		}
	}
	if items == nil {
		items = []engine.TrackedPullRequest{}
	}
	writeList(w, items, map[string]any{"canDismiss": canDismiss})
}

func writeSessionPRError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, assistantstore.ErrNotFound):
		writeStatus(w, http.StatusNotFound, "NotFound", err.Error())
	case errors.Is(err, assistantengine.ErrForbidden):
		writeStatus(w, http.StatusForbidden, "Forbidden", err.Error())
	case errors.Is(err, assistantengine.ErrInvalid), errors.Is(err, store.ErrInvalid):
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
	default:
		writeError(w, err)
	}
}
