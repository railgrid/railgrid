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

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// ErrSubagentForbidden is returned when a caller fails turnToken or delegation-grant authorization.
var ErrSubagentForbidden = errors.New("delegated subagent operation forbidden")

// ResolveTurnRequest verifies an MCP turn's HMAC token and mints a delegation grant.
type ResolveTurnRequest struct {
	Cluster     string
	Agent       *agentsv1alpha1.Agent
	TurnID      string
	TurnToken   string
	TargetGroup string
	Grantee     string
}

// ResolvedParent is the verified parent thread metadata returned by resolve-turn.
type ResolvedParent struct {
	AgentRef            string                `json:"agentRef"`
	SessionID           string                `json:"sessionId"`
	ItemSeq             int64                 `json:"itemSeq"`
	Actor               string                `json:"actor"`
	Visibility          string                `json:"visibility"`
	Title               string                `json:"title,omitempty"`
	EdgeWorkspace       *EdgeWorkspaceSetting `json:"edgeWorkspace,omitempty"`
	WorkspaceKey        string                `json:"workspaceKey,omitempty"`
	Branch              string                `json:"branch,omitempty"`
	HasUncommittedEdits bool                  `json:"hasUncommittedEdits"`
}

// WakeSessionRequest wakes a parent session with a compact AddonEvent turn.
type WakeSessionRequest struct {
	Cluster        string
	Agent          *agentsv1alpha1.Agent
	SessionID      string
	IdempotencyKey string
	Source         string
	Summary        string
	Tone           string
	Content        string
	Owner          string
	Caller         string
	Viewer         assistant.Viewer
}

// WakeSessionResult reports the admitted wake turn.
type WakeSessionResult struct {
	SessionID string `json:"sessionId"`
	TurnID    string `json:"turnId"`
	Status    string `json:"status"`
}

// SteerSubagentRequest steers an active turn on a delegated subagent session.
type SteerSubagentRequest struct {
	Cluster         string
	Agent           *agentsv1alpha1.Agent
	SessionID       string
	TurnID          string
	ClientRequestID string
	Content         string
	Caller          string
}

// UpdateSubagentGroupRequest updates groupStatus and/or workerState across
// delegated subagent sessions attached to a parent session and group.
type UpdateSubagentGroupRequest struct {
	Cluster         string
	ParentSessionID string
	ParentAgentRef  string
	GroupID         string
	Role            string
	GroupStatus     *agentsv1alpha1.RunSubagentGroupStatus
	WorkerState     *string
	Model           *string
	Caller          string
	Viewer          assistant.Viewer
}

// UpdateSubagentGroupResult reports how many child sessions were updated.
type UpdateSubagentGroupResult struct {
	UpdatedCount int      `json:"updatedCount"`
	Sessions     []string `json:"sessions,omitempty"`
}

// ListSubagentChildrenRequest lists delegated subagent child sessions linked
// to a parent session across agents in the cluster.
type ListSubagentChildrenRequest struct {
	Cluster         string
	ParentSessionID string
	ParentAgentRef  string
	GroupID         string
	Viewer          assistant.Viewer
}

// SubagentPendingRequest summarizes a pending approval or input request on a
// child subagent session so the Workbench can render it directly.
type SubagentPendingRequest struct {
	ID        string          `json:"id"`
	TurnID    string          `json:"turnId"`
	Kind      string          `json:"kind"`
	Prompt    string          `json:"prompt"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
}

// SubagentChildEntry is one authorized delegated subagent child session.
type SubagentChildEntry struct {
	AgentRef        string                             `json:"agentRef"`
	SessionID       string                             `json:"sessionId"`
	Title           string                             `json:"title"`
	Visibility      string                             `json:"visibility"`
	CreatedBy       string                             `json:"createdBy,omitempty"`
	ParentSessionID string                             `json:"parentSessionId"`
	ParentAgentRef  string                             `json:"parentAgentRef,omitempty"`
	ParentItemSeq   int64                              `json:"parentItemSeq"`
	Subagent        agentsv1alpha1.RunSubagentSettings `json:"subagent"`
	ActiveTurnID    string                             `json:"activeTurnId,omitempty"`
	ActiveTurnState string                             `json:"activeTurnState,omitempty"`
	WorkspaceKey    string                             `json:"workspaceKey,omitempty"`
	Branch          string                             `json:"branch,omitempty"`
	PendingRequests []SubagentPendingRequest           `json:"pendingRequests,omitempty"`
	CreatedAt       time.Time                          `json:"createdAt"`
	UpdatedAt       time.Time                          `json:"updatedAt"`
}

// SigningKey returns the adapter's signing key used for turnToken HMACs.
func (a *Adapter) SigningKey() []byte { return a.signingKey }

// ResolveTurn verifies the HMAC turnToken for an MCP call, checks that it
// refers to an interactive chat (or AddonEvent) turn on agent, mints a
// delegation grant for req.Grantee when set, and returns parent metadata.
func (a *Adapter) ResolveTurn(ctx context.Context, req ResolveTurnRequest) (ResolvedParent, error) {
	if req.Agent == nil {
		return ResolvedParent{}, fmt.Errorf("%w: agent is required", ErrSubagentForbidden)
	}
	turnID := strings.TrimSpace(req.TurnID)
	turnToken := strings.TrimSpace(req.TurnToken)
	targetGroup := strings.TrimSpace(req.TargetGroup)
	if turnID == "" || turnToken == "" || targetGroup == "" {
		return ResolvedParent{}, fmt.Errorf("%w: turnId, turnToken, and targetGroup are required", ErrSubagentForbidden)
	}
	if !VerifyTurnToken(a.signingKey, req.Cluster, string(req.Agent.UID), turnID, targetGroup, turnToken) {
		return ResolvedParent{}, fmt.Errorf("%w: invalid turn token", ErrSubagentForbidden)
	}
	turn, err := a.store.GetTurn(ctx, req.Cluster, turnID)
	if err != nil {
		return ResolvedParent{}, err
	}
	if turn.Cluster != req.Cluster {
		return ResolvedParent{}, fmt.Errorf("%w: turn does not belong to cluster %q", ErrSubagentForbidden, req.Cluster)
	}
	if !turn.Status.Active() {
		return ResolvedParent{}, fmt.Errorf("%w: turn is no longer active", ErrSubagentForbidden)
	}
	if !chat(turn.Trigger) {
		return ResolvedParent{}, fmt.Errorf("%w: only interactive chat turns may delegate parent threads", ErrSubagentForbidden)
	}
	actor := strings.TrimSpace(turn.Actor)
	if actor == "" || actor == "system" || strings.HasPrefix(actor, "system:") {
		return ResolvedParent{}, fmt.Errorf("%w: turn lacks a verified human actor", ErrSubagentForbidden)
	}
	scope := assistant.Scope{
		Cluster:   req.Cluster,
		OwnerKind: OwnerKind,
		Owner:     req.Agent.Name,
		OwnerUID:  string(req.Agent.UID),
	}
	sess, err := a.store.GetSession(ctx, scope, assistant.Viewer{System: true}, turn.SessionID)
	if err != nil {
		if errors.Is(err, assistantstore.ErrNotFound) {
			return ResolvedParent{}, fmt.Errorf("%w: turn does not belong to agent %q", ErrSubagentForbidden, req.Agent.Name)
		}
		return ResolvedParent{}, err
	}
	if grantee := strings.TrimSpace(req.Grantee); grantee != "" && a.hooks != nil && a.hooks.Store != nil {
		if err := a.hooks.Store.PutDelegationGrant(ctx, req.Cluster, grantee, req.Agent.Name, sess.ID, actor); err != nil {
			return ResolvedParent{}, fmt.Errorf("recording delegation grant: %w", err)
		}
	}
	return a.buildResolvedParent(ctx, scope, req.Agent, sess, actor), nil
}

// WakeSession admits an AddonEvent turn on sessionID when the caller holds an
// active delegation grant (for private sessions) or may act on a shared session.
// Returns assistantstore.ErrTurnActive when a turn is already running.
func (a *Adapter) WakeSession(ctx context.Context, req WakeSessionRequest) (WakeSessionResult, error) {
	if req.Agent == nil {
		return WakeSessionResult{}, fmt.Errorf("%w: agent is required", ErrSubagentForbidden)
	}
	sessionID := strings.TrimSpace(req.SessionID)
	summary := strings.TrimSpace(req.Summary)
	content := strings.TrimSpace(req.Content)
	if sessionID == "" || summary == "" || content == "" {
		return WakeSessionResult{}, fmt.Errorf("%w: sessionId, summary, and content are required", assistantstore.ErrInvalid)
	}
	scope := assistant.Scope{
		Cluster:   req.Cluster,
		OwnerKind: OwnerKind,
		Owner:     req.Agent.Name,
		OwnerUID:  string(req.Agent.UID),
	}
	sess, err := a.store.GetSession(ctx, scope, assistant.Viewer{System: true}, sessionID)
	if err != nil {
		return WakeSessionResult{}, err
	}
	actor := sess.CreatedBy
	isServiceAccount := strings.HasPrefix(req.Caller, "system:serviceaccount:")
	if sess.Visibility == assistant.VisibilityPrivate {
		allowed := req.Viewer.System || (req.Viewer.User != "" && req.Viewer.User == sess.CreatedBy)
		if !allowed && req.Caller != "" && a.hooks != nil && a.hooks.Store != nil {
			okGrant, gerr := a.hooks.Store.HasDelegationGrant(ctx, req.Cluster, req.Caller, req.Agent.Name, sess.ID, sess.CreatedBy)
			if gerr != nil {
				return WakeSessionResult{}, fmt.Errorf("checking delegation grant: %w", gerr)
			}
			allowed = okGrant
		}
		if !allowed {
			return WakeSessionResult{}, fmt.Errorf("%w: missing delegation grant to wake private session", ErrSubagentForbidden)
		}
	} else if isServiceAccount && !req.Viewer.System {
		grantOwner := strings.TrimSpace(req.Owner)
		if grantOwner == "" {
			grantOwner = sess.CreatedBy
		}
		allowed := false
		if a.hooks != nil && a.hooks.Store != nil && grantOwner != "" {
			okGrant, gerr := a.hooks.Store.HasDelegationGrant(ctx, req.Cluster, req.Caller, req.Agent.Name, sess.ID, grantOwner)
			if gerr != nil {
				return WakeSessionResult{}, fmt.Errorf("checking delegation grant: %w", gerr)
			}
			allowed = okGrant
		}
		if !allowed {
			return WakeSessionResult{}, fmt.Errorf("%w: missing delegation grant to wake shared session", ErrSubagentForbidden)
		}
		actor = grantOwner
	} else if strings.TrimSpace(req.Viewer.User) != "" && !isServiceAccount {
		actor = req.Viewer.User
	}
	if actor == "" {
		actor = "system"
	}
	eventData := map[string]any{
		"addonEvent": map[string]any{
			"source":  strings.TrimSpace(req.Source),
			"summary": summary,
			"tone":    strings.TrimSpace(req.Tone),
		},
	}
	rawData, err := json.Marshal(eventData)
	if err != nil {
		return WakeSessionResult{}, err
	}
	viewer := assistant.Viewer{System: true, User: actor}
	turn, err := a.engine.StartTurn(ctx, scope, viewer, sess.ID, assistantengine.TurnRequest{
		Content:         content,
		Data:            rawData,
		Trigger:         agentsv1alpha1.RunTriggerAddonEvent,
		ClientRequestID: strings.TrimSpace(req.IdempotencyKey),
	})
	if err != nil {
		return WakeSessionResult{}, err
	}
	return WakeSessionResult{
		SessionID: sess.ID,
		TurnID:    turn.ID,
		Status:    string(turn.Status),
	}, nil
}

// SteerSubagent checks whether req.Caller holds a valid delegation grant for a
// private delegated subagent session and, if so, steers its active turn.
// Returns (false, nil) when the session is not a granted private subagent so
// callers can fall through to standard human chat steering.
func (a *Adapter) SteerSubagent(ctx context.Context, req SteerSubagentRequest) (bool, assistant.Item, error) {
	if req.Agent == nil || req.Caller == "" || req.SessionID == "" {
		return false, assistant.Item{}, nil
	}
	scope := assistant.Scope{
		Cluster:   req.Cluster,
		OwnerKind: OwnerKind,
		Owner:     req.Agent.Name,
		OwnerUID:  string(req.Agent.UID),
	}
	sess, err := a.store.GetSession(ctx, scope, assistant.Viewer{System: true}, req.SessionID)
	if err != nil {
		if errors.Is(err, assistantstore.ErrNotFound) {
			return false, assistant.Item{}, nil
		}
		return true, assistant.Item{}, err
	}
	sub, ok := ParseSubagentSettings(sess.Settings)
	if !ok {
		return false, assistant.Item{}, nil
	}
	isSA := strings.HasPrefix(req.Caller, "system:serviceaccount:")
	if sess.Visibility != assistant.VisibilityPrivate && !isSA {
		return false, assistant.Item{}, nil
	}
	pAgent := sub.ParentAgentRef
	if pAgent == "" {
		pAgent = req.Agent.Name
	}
	owner := sub.Owner
	if owner == "" {
		owner = sess.CreatedBy
	}
	okGrant := false
	if a.hooks != nil && a.hooks.Store != nil {
		granted, gerr := a.hooks.Store.HasDelegationGrant(ctx, req.Cluster, req.Caller, pAgent, sub.ParentSessionID, owner)
		if gerr != nil {
			return true, assistant.Item{}, fmt.Errorf("checking delegation grant: %w", gerr)
		}
		okGrant = granted
	}
	if !okGrant {
		if isSA {
			return true, assistant.Item{}, fmt.Errorf("%w: missing delegation grant to steer subagent session", ErrSubagentForbidden)
		}
		return false, assistant.Item{}, nil
	}
	item, err := a.engine.Steer(ctx, scope, assistant.Viewer{System: true, User: owner}, sess.ID, assistantengine.SteerRequest{
		TurnID:          req.TurnID,
		ClientRequestID: req.ClientRequestID,
		Content:         req.Content,
	})
	return true, item, err
}

func (a *Adapter) buildResolvedParent(ctx context.Context, scope assistant.Scope, agent *agentsv1alpha1.Agent, sess assistant.Session, actor string) ResolvedParent {
	out := ResolvedParent{
		AgentRef:   agent.Name,
		SessionID:  sess.ID,
		ItemSeq:    sess.ItemSeq,
		Actor:      actor,
		Visibility: string(sess.Visibility),
		Title:      sess.Title,
	}
	if ew, ok := EdgeWorkspaceFromSettings(sess.Settings); ok {
		out.EdgeWorkspace = ew
		if rec, hasRec := EdgeWorkspaceReceiptFromState(sess.RuntimeState); hasRec {
			out.WorkspaceKey = strings.TrimSpace(rec.WorkspaceKey)
			out.Branch = strings.TrimSpace(rec.Branch)
		}
		if out.WorkspaceKey == "" {
			out.WorkspaceKey = ownWorkspaceKey(sess.RuntimeState)
		}
		if agent.Spec.Runtime.Harness != nil {
			if status, err := a.SessionWorkspaceGitStatus(ctx, scope, assistant.Viewer{System: true}, scope.Cluster, agent, sess.ID); err == nil {
				for _, f := range status.Folders {
					if !f.Clean {
						out.HasUncommittedEdits = true
						break
					}
				}
			}
		}
	}
	return out
}

func (a *Adapter) clusterAgentScopes(ctx context.Context, cluster string) ([]assistant.Scope, error) {
	if a.hooks == nil {
		return nil, errors.New("hooks not configured")
	}
	c, err := a.hooks.workspace(ctx, cluster)
	if err != nil {
		return nil, err
	}
	var list agentsv1alpha1.AgentList
	if err := c.List(ctx, &list); err != nil {
		return nil, err
	}
	scopes := make([]assistant.Scope, 0, len(list.Items))
	for i := range list.Items {
		ag := &list.Items[i]
		scopes = append(scopes, assistant.Scope{
			Cluster:   cluster,
			OwnerKind: OwnerKind,
			Owner:     ag.Name,
			OwnerUID:  string(ag.UID),
		})
	}
	return scopes, nil
}

// UpdateSubagentGroup merges groupStatus and/or workerState onto matching
// delegated subagent sessions across agents in the cluster.
func (a *Adapter) UpdateSubagentGroup(ctx context.Context, req UpdateSubagentGroupRequest) (UpdateSubagentGroupResult, error) {
	parentSessionID := strings.TrimSpace(req.ParentSessionID)
	groupID := strings.TrimSpace(req.GroupID)
	if parentSessionID == "" || groupID == "" {
		return UpdateSubagentGroupResult{}, fmt.Errorf("%w: parentSessionId and groupId are required", assistantstore.ErrInvalid)
	}
	if req.GroupStatus == nil && req.WorkerState == nil && req.Model == nil {
		return UpdateSubagentGroupResult{}, fmt.Errorf("%w: groupStatus, workerState, or model is required", assistantstore.ErrInvalid)
	}
	if req.WorkerState != nil {
		switch strings.TrimSpace(*req.WorkerState) {
		case "", "working", "waiting", "blocked", "done", "failed":
		default:
			return UpdateSubagentGroupResult{}, fmt.Errorf("%w: invalid workerState %q", assistantstore.ErrInvalid, *req.WorkerState)
		}
	}
	if req.GroupStatus != nil {
		if err := runs.ValidateSubagentGroupStatus(req.GroupStatus); err != nil {
			return UpdateSubagentGroupResult{}, fmt.Errorf("%w: %v", assistantstore.ErrInvalid, err)
		}
	}
	if req.Model != nil {
		m := strings.TrimSpace(*req.Model)
		if m != "" && !agentsv1alpha1.ValidHarnessModelID(m) {
			return UpdateSubagentGroupResult{}, fmt.Errorf("%w: invalid model %q", assistantstore.ErrInvalid, m)
		}
	}
	parentAgentFilter := strings.TrimSpace(req.ParentAgentRef)
	roleFilter := strings.TrimSpace(req.Role)
	scopes, err := a.clusterAgentScopes(ctx, req.Cluster)
	if err != nil {
		return UpdateSubagentGroupResult{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var updated []string
	var sawDenied bool
	for _, scope := range scopes {
		for _, archived := range []bool{false, true} {
			continueToken := ""
			for {
				page, err := a.store.ListSessions(ctx, scope, assistant.Viewer{System: true}, assistantstore.ListSessionsOptions{
					Archived: archived,
					SettingsMatch: map[string]string{
						"kind":            sessionKindSubagent,
						"parentSessionId": parentSessionID,
					},
					Limit:    assistantstore.MaxLimit,
					Continue: continueToken,
				})
				if err != nil {
					return UpdateSubagentGroupResult{}, err
				}
				for _, sess := range page.Sessions {
					sub, ok := ParseSubagentSettings(sess.Settings)
					if !ok || sub.Subagent == nil || sub.Subagent.GroupID != groupID {
						continue
					}
					effectiveParent := strings.TrimSpace(sub.ParentAgentRef)
					if effectiveParent == "" {
						effectiveParent = scope.Owner
					}
					if parentAgentFilter != "" && effectiveParent != parentAgentFilter {
						continue
					}
					if roleFilter != "" && sub.Subagent.Role != roleFilter {
						continue
					}
					allowed := req.Viewer.System || (req.Viewer.User != "" && req.Viewer.User == sess.CreatedBy)
					if !allowed && req.Caller != "" && a.hooks != nil && a.hooks.Store != nil {
						owner := sub.Owner
						if owner == "" {
							owner = sess.CreatedBy
						}
						okGrant, gerr := a.hooks.Store.HasDelegationGrant(ctx, req.Cluster, req.Caller, effectiveParent, sub.ParentSessionID, owner)
						if gerr != nil {
							return UpdateSubagentGroupResult{}, fmt.Errorf("checking delegation grant: %w", gerr)
						}
						allowed = okGrant
					}
					if !allowed {
						sawDenied = true
						continue
					}
					nextSub := sub.Subagent.DeepCopy()
					if req.GroupStatus != nil {
						gs := req.GroupStatus.DeepCopy()
						if gs.UpdatedAt == "" {
							gs.UpdatedAt = now
						}
						nextSub.GroupStatus = gs
					}
					if req.WorkerState != nil {
						nextSub.WorkerState = strings.TrimSpace(*req.WorkerState)
					}
					if req.Model != nil {
						nextSub.Model = strings.TrimSpace(*req.Model)
					}
					patch, err := json.Marshal(map[string]any{"subagent": nextSub})
					if err != nil {
						return UpdateSubagentGroupResult{}, err
					}
					if _, err := a.engine.EditSession(ctx, scope, assistant.Viewer{System: true}, sess.ID, assistantstore.SessionUpdate{
						SettingsPatch: patch,
					}); err != nil {
						return UpdateSubagentGroupResult{}, err
					}
					updated = append(updated, sess.ID)
				}
				if page.Continue == "" {
					break
				}
				continueToken = page.Continue
			}
		}
	}
	if len(updated) == 0 && sawDenied {
		return UpdateSubagentGroupResult{}, fmt.Errorf("%w: missing delegation grant for group %q", ErrSubagentForbidden, groupID)
	}
	return UpdateSubagentGroupResult{UpdatedCount: len(updated), Sessions: updated}, nil
}

// ListSubagentChildren enumerates delegated subagent child sessions matching
// parentSessionId across all agents in the cluster, filtered by req.Viewer.
func (a *Adapter) ListSubagentChildren(ctx context.Context, req ListSubagentChildrenRequest) ([]SubagentChildEntry, error) {
	parentSessionID := strings.TrimSpace(req.ParentSessionID)
	if parentSessionID == "" {
		return nil, fmt.Errorf("%w: parentSessionId is required", assistantstore.ErrInvalid)
	}
	parentAgentFilter := strings.TrimSpace(req.ParentAgentRef)
	groupFilter := strings.TrimSpace(req.GroupID)
	scopes, err := a.clusterAgentScopes(ctx, req.Cluster)
	if err != nil {
		return nil, err
	}
	var out []SubagentChildEntry
	for _, scope := range scopes {
		continueToken := ""
		for {
			page, err := a.store.ListSessions(ctx, scope, req.Viewer, assistantstore.ListSessionsOptions{
				SettingsMatch: map[string]string{
					"kind":            sessionKindSubagent,
					"parentSessionId": parentSessionID,
				},
				Limit:    assistantstore.MaxLimit,
				Continue: continueToken,
			})
			if err != nil {
				return nil, err
			}
			for _, sess := range page.Sessions {
				sub, ok := ParseSubagentSettings(sess.Settings)
				if !ok || sub.Subagent == nil {
					continue
				}
				effectiveParent := strings.TrimSpace(sub.ParentAgentRef)
				if effectiveParent == "" {
					effectiveParent = scope.Owner
				}
				if parentAgentFilter != "" && effectiveParent != parentAgentFilter {
					continue
				}
				if groupFilter != "" && sub.Subagent.GroupID != groupFilter {
					continue
				}
				entry := SubagentChildEntry{
					AgentRef:        scope.Owner,
					SessionID:       sess.ID,
					Title:           sess.Title,
					Visibility:      string(sess.Visibility),
					CreatedBy:       sess.CreatedBy,
					ParentSessionID: sub.ParentSessionID,
					ParentAgentRef:  sub.ParentAgentRef,
					ParentItemSeq:   sub.ParentItemSeq,
					Subagent:        *sub.Subagent,
					CreatedAt:       sess.CreatedAt,
					UpdatedAt:       sess.UpdatedAt,
				}
				if rec, hasRec := EdgeWorkspaceReceiptFromState(sess.RuntimeState); hasRec {
					entry.WorkspaceKey = strings.TrimSpace(rec.WorkspaceKey)
					entry.Branch = strings.TrimSpace(rec.Branch)
				}
				if entry.WorkspaceKey == "" {
					entry.WorkspaceKey = ownWorkspaceKey(sess.RuntimeState)
				}
				if sess.ActiveTurnID != "" {
					entry.ActiveTurnID = sess.ActiveTurnID
					if turn, terr := a.store.GetTurn(ctx, req.Cluster, sess.ActiveTurnID); terr == nil {
						entry.ActiveTurnState = string(turn.Status)
					}
				}
				if reqs, rerr := a.store.ListRequests(ctx, scope, assistantstore.RequestFilter{SessionID: sess.ID, State: assistant.RequestPending}); rerr == nil && len(reqs) > 0 {
					entry.PendingRequests = make([]SubagentPendingRequest, 0, len(reqs))
					for _, pr := range reqs {
						entry.PendingRequests = append(entry.PendingRequests, SubagentPendingRequest{
							ID:        pr.ID,
							TurnID:    pr.TurnID,
							Kind:      string(pr.Kind),
							Prompt:    pr.Prompt,
							Payload:   pr.Payload,
							CreatedAt: pr.CreatedAt,
						})
					}
				}
				out = append(out, entry)
			}
			if page.Continue == "" {
				break
			}
			continueToken = page.Continue
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].SessionID < out[j].SessionID
	})
	return out, nil
}
