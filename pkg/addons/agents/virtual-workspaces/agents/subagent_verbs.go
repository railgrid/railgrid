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

// Generic delegated subagent verbs on an Agent:
//
//	POST agents/{name}/resolve-turn           verify MCP turnToken & mint delegation grant
//	POST agents/{name}/wake                   admit an AddonEvent turn (409 when parent turn active)
//	POST agents/{name}/update-subagent-group  merge groupStatus and/or workerState onto child sessions
//	GET  agents/{name}/children               list delegated subagent child sessions for a parent session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Subagents is what the delegated subagent verbs and granted steer intercept
// need of engine.Adapter.
type Subagents interface {
	ResolveTurn(ctx context.Context, req engine.ResolveTurnRequest) (engine.ResolvedParent, error)
	WakeSession(ctx context.Context, req engine.WakeSessionRequest) (engine.WakeSessionResult, error)
	SteerSubagent(ctx context.Context, req engine.SteerSubagentRequest) (bool, assistant.Item, error)
	UpdateSubagentGroup(ctx context.Context, req engine.UpdateSubagentGroupRequest) (engine.UpdateSubagentGroupResult, error)
	ListSubagentChildren(ctx context.Context, req engine.ListSubagentChildrenRequest) ([]engine.SubagentChildEntry, error)
}

type resolveTurnRequest struct {
	TurnID      string `json:"turnId"`
	TurnToken   string `json:"turnToken"`
	TargetGroup string `json:"targetGroup"`
}

func (s *Server) resolveTurn(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.Subagents == nil {
		writeStatus(w, http.StatusNotImplemented, "NotImplemented", "this add-on runs without delegated subagent support")
		return
	}
	var in resolveTurnRequest
	if !decode(w, r, &in) {
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	res, err := s.opts.Subagents.ResolveTurn(r.Context(), engine.ResolveTurnRequest{
		Cluster:     c.Cluster,
		Agent:       &agent,
		TurnID:      in.TurnID,
		TurnToken:   in.TurnToken,
		TargetGroup: in.TargetGroup,
		Grantee:     c.caller,
	})
	if err != nil {
		writeSubagentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type wakeRequest struct {
	SessionID      string `json:"sessionId"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	Source         string `json:"source,omitempty"`
	Summary        string `json:"summary"`
	Tone           string `json:"tone,omitempty"`
	Content        string `json:"content"`
	Owner          string `json:"owner,omitempty"`
}

func (s *Server) wakeAgent(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.Subagents == nil {
		writeStatus(w, http.StatusNotImplemented, "NotImplemented", "this add-on runs without delegated subagent support")
		return
	}
	var in wakeRequest
	if !decode(w, r, &in) {
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	res, err := s.opts.Subagents.WakeSession(r.Context(), engine.WakeSessionRequest{
		Cluster:        c.Cluster,
		Agent:          &agent,
		SessionID:      in.SessionID,
		IdempotencyKey: in.IdempotencyKey,
		Source:         in.Source,
		Summary:        in.Summary,
		Tone:           in.Tone,
		Content:        in.Content,
		Owner:          in.Owner,
		Caller:         c.caller,
		Viewer:         callerViewer(r),
	})
	if err != nil {
		writeSubagentError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

type updateSubagentGroupRequest struct {
	ParentSessionID string                               `json:"parentSessionId"`
	ParentAgentRef  string                               `json:"parentAgentRef,omitempty"`
	GroupID         string                               `json:"groupId"`
	Role            string                               `json:"role,omitempty"`
	GroupStatus     *agentsv1alpha1.RunSubagentGroupStatus `json:"groupStatus,omitempty"`
	WorkerState     *string                              `json:"workerState,omitempty"`
	Model           *string                              `json:"model,omitempty"`
}

func (s *Server) updateSubagentGroup(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.Subagents == nil {
		writeStatus(w, http.StatusNotImplemented, "NotImplemented", "this add-on runs without delegated subagent support")
		return
	}
	var in updateSubagentGroupRequest
	if !decode(w, r, &in) {
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	parentAgent := strings.TrimSpace(in.ParentAgentRef)
	if parentAgent != "" && parentAgent != agent.Name {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "parentAgentRef must match the agent in the request path")
		return
	}
	res, err := s.opts.Subagents.UpdateSubagentGroup(r.Context(), engine.UpdateSubagentGroupRequest{
		Cluster:         c.Cluster,
		ParentSessionID: in.ParentSessionID,
		ParentAgentRef:  agent.Name,
		GroupID:         in.GroupID,
		Role:            in.Role,
		GroupStatus:     in.GroupStatus,
		WorkerState:     in.WorkerState,
		Model:           in.Model,
		Caller:          c.caller,
		Viewer:          callerViewer(r),
	})
	if err != nil {
		writeSubagentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) listChildren(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.Subagents == nil {
		writeStatus(w, http.StatusNotImplemented, "NotImplemented", "this add-on runs without delegated subagent support")
		return
	}
	parentSessionID := strings.TrimSpace(r.URL.Query().Get("parentSessionId"))
	if parentSessionID == "" {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "parentSessionId query parameter is required")
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	parentAgent := strings.TrimSpace(r.URL.Query().Get("parentAgentRef"))
	if parentAgent != "" && parentAgent != agent.Name {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "parentAgentRef must match the agent in the request path")
		return
	}
	items, err := s.opts.Subagents.ListSubagentChildren(r.Context(), engine.ListSubagentChildrenRequest{
		Cluster:         c.Cluster,
		ParentSessionID: parentSessionID,
		ParentAgentRef:  agent.Name,
		GroupID:         strings.TrimSpace(r.URL.Query().Get("groupId")),
		Viewer:          callerViewer(r),
	})
	if err != nil {
		writeSubagentError(w, err)
		return
	}
	writeList(w, items, nil)
}

// maybeSteerGrantedSubagent intercepts POST agents/{name}/steer when the caller
// holds a valid delegation grant for a private kind: "subagent" session.
// Returns true if the request was handled and the caller should return.
func (s *Server) maybeSteerGrantedSubagent(w http.ResponseWriter, r *http.Request, req virtualworkspace.Request) bool {
	if s.opts.Subagents == nil || r.Method != http.MethodPost || req.Tail != "" {
		return false
	}
	who, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok || strings.TrimSpace(who.GetName()) == "" {
		return false
	}
	const maxSteerBody = 256 << 10
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxSteerBody+1))
	if err != nil {
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), r.Body))
		return false
	}
	if len(raw) > maxSteerBody {
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), r.Body))
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var payload struct {
		SessionID       string `json:"sessionId"`
		TurnID          string `json:"turnId"`
		ClientRequestID string `json:"clientRequestId"`
		Content         string `json:"content"`
		Input           *struct {
			SessionID       string `json:"sessionId"`
			TurnID          string `json:"turnId"`
			ClientRequestID string `json:"clientRequestId"`
			Content         string `json:"content"`
		} `json:"input"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	sessionID := strings.TrimSpace(payload.SessionID)
	turnID := strings.TrimSpace(payload.TurnID)
	clientReqID := strings.TrimSpace(payload.ClientRequestID)
	content := payload.Content
	if sessionID == "" && payload.Input != nil {
		sessionID = strings.TrimSpace(payload.Input.SessionID)
		if turnID == "" {
			turnID = strings.TrimSpace(payload.Input.TurnID)
		}
		if clientReqID == "" {
			clientReqID = strings.TrimSpace(payload.Input.ClientRequestID)
		}
		content = payload.Input.Content
	}
	if sessionID == "" || strings.TrimSpace(content) == "" {
		return false
	}
	ws, err := s.opts.Clusters.GetCluster(r.Context(), multicluster.ClusterName(req.Cluster))
	if err != nil {
		return false
	}
	c := &call{Request: req, client: ws.GetClient(), caller: who.GetName()}
	var agent agentsv1alpha1.Agent
	if err := c.client.Get(r.Context(), types.NamespacedName{Name: c.Name}, &agent); err != nil {
		return false
	}
	handled, item, err := s.opts.Subagents.SteerSubagent(r.Context(), engine.SteerSubagentRequest{
		Cluster:         req.Cluster,
		Agent:           &agent,
		SessionID:       sessionID,
		TurnID:          turnID,
		ClientRequestID: clientReqID,
		Content:         content,
		Caller:          who.GetName(),
	})
	if !handled {
		return false
	}
	if err != nil {
		writeSubagentError(w, err)
		return true
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": map[string]any{"item": item}})
	return true
}

func callerViewer(r *http.Request) assistant.Viewer {
	if who, ok := virtualworkspace.CallerFrom(r.Context()); ok {
		return assistant.Viewer{User: who.GetName(), Groups: who.GetGroups()}
	}
	return assistant.Viewer{}
}

func writeSubagentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, engine.ErrSubagentForbidden), errors.Is(err, assistantengine.ErrForbidden):
		writeStatus(w, http.StatusForbidden, "Forbidden", err.Error())
	case errors.Is(err, assistantstore.ErrTurnActive), errors.Is(err, assistantengine.ErrNoActiveTurn):
		writeStatus(w, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, assistantstore.ErrNotFound):
		writeStatus(w, http.StatusNotFound, "NotFound", err.Error())
	case errors.Is(err, assistantstore.ErrInvalid), errors.Is(err, assistantengine.ErrInvalid):
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
	default:
		writeError(w, err)
	}
}
