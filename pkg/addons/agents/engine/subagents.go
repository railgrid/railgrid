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
	"math"
	"slices"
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

// ErrWakeRateLimited is a wake refused because the session has had
// MaxAddonEventTurnsPerHour wake turns in the last hour: an add-on waking
// a session, whose turn calls the add-on, which wakes it again, is bounded
// here, whatever its grant says.
var ErrWakeRateLimited = errors.New("too many wake turns on the session in the last hour")

// MaxAddonEventTurnsPerHour is how many AddonEvent turns a session admits in
// a rolling hour. A group of workers each reporting back fits comfortably;
// a wake loop does not.
const MaxAddonEventTurnsPerHour = 20

// maxWakeCountItems is the page WakeSession reads a session's transcript in,
// newest first, to count its recent wake turns. A turn writes its input and
// then any number of messages, tool calls and reasoning items, so the count
// pages back to the start of the hour and does not stop at one page.
const maxWakeCountItems = 200

// AgentFilter says whether a caller may see one Agent of the workspace, by
// name: what the virtual workspace asked kcp of the Agent a verb was called
// on, asked again of every other Agent a cross-agent listing would reach.
// nil admits every Agent.
type AgentFilter func(ctx context.Context, agentName string) (bool, error)

// InspectTurnRequest verifies an MCP turn's HMAC token without requiring an
// agent path name or minting any delegation grant.
type InspectTurnRequest struct {
	Cluster     string
	TurnID      string
	TurnToken   string
	TargetGroup string
}

// ResolvedTurn is the verified, read-only metadata returned by the
// workspace-level resolve-turn endpoint.
type ResolvedTurn struct {
	AgentRef         string `json:"agentRef"`
	AgentUID         string `json:"agentUid"`
	SessionID        string `json:"sessionId"`
	TurnID           string `json:"turnId"`
	Actor            string `json:"actor"`
	CreatedBy        string `json:"createdBy"`
	ThreadVisibility string `json:"threadVisibility"`
	Trigger          string `json:"trigger"`
	// IsInteractive is true only for human-present chat turns ("" or "chat"),
	// matching PersonOfTurn. Unattended triggers (including AddonEvent wake
	// turns, where WakeSession sets Actor to sess.CreatedBy with no human
	// present), schedules, and channels are false.
	IsInteractive bool `json:"isInteractive"`
}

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
	// AgentAllowed limits the Agents whose sessions are reached (AgentFilter).
	AgentAllowed AgentFilter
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
	// AgentAllowed limits the Agents whose sessions are listed (AgentFilter).
	AgentAllowed AgentFilter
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

// InspectTurn verifies the HMAC turnToken for an active turn in req.Cluster
// and returns read-only turn/session metadata. It accepts all active triggers,
// mints no delegation grant, and performs no git status checks.
//
// Missing turns/sessions, inactive turns, non-Agent sessions, and invalid
// tokens all return the same ErrSubagentForbidden error so callers cannot probe
// for turn ID existence.
func (a *Adapter) InspectTurn(ctx context.Context, req InspectTurnRequest) (ResolvedTurn, error) {
	deny := func() (ResolvedTurn, error) {
		return ResolvedTurn{}, fmt.Errorf("%w: invalid or inactive turn", ErrSubagentForbidden)
	}
	cluster := strings.TrimSpace(req.Cluster)
	turnID := strings.TrimSpace(req.TurnID)
	turnToken := strings.TrimSpace(req.TurnToken)
	targetGroup := strings.TrimSpace(req.TargetGroup)
	if cluster == "" || turnID == "" || turnToken == "" || targetGroup == "" {
		return deny()
	}
	turn, err := a.store.GetTurn(ctx, cluster, turnID)
	if err != nil {
		if errors.Is(err, assistantstore.ErrNotFound) {
			return deny()
		}
		return ResolvedTurn{}, err
	}
	if turn.Cluster != cluster || !turn.Status.Active() {
		return deny()
	}
	sess, err := a.store.GetSessionByID(ctx, cluster, turn.SessionID)
	if err != nil {
		if errors.Is(err, assistantstore.ErrNotFound) {
			return deny()
		}
		return ResolvedTurn{}, err
	}
	if sess.Scope.Cluster != cluster || sess.Scope.OwnerKind != OwnerKind {
		return deny()
	}
	if !VerifyTurnToken(a.signingKey, cluster, sess.Scope.OwnerUID, turnID, targetGroup, turnToken) {
		return deny()
	}
	return ResolvedTurn{
		AgentRef:         sess.Scope.Owner,
		AgentUID:         sess.Scope.OwnerUID,
		SessionID:        sess.ID,
		TurnID:           turn.ID,
		Actor:            strings.TrimSpace(turn.Actor),
		CreatedBy:        strings.TrimSpace(sess.CreatedBy),
		ThreadVisibility: string(sess.Visibility),
		Trigger:          turn.Trigger,
		// Match PersonOfTurn's human-present interactive check ("" or "chat")
		// rather than chat(turn.Trigger). WakeSession sets turn.Actor =
		// sess.CreatedBy on RunTriggerAddonEvent wake turns even when no human
		// is present, so treating AddonEvent as interactive would let RBAC
		// gates grant live-human access to unattended wake turns. Schedules,
		// channels, and other non-chat triggers are likewise excluded.
		IsInteractive: turn.Trigger == "" || turn.Trigger == "chat",
	}, nil
}

// ResolveTurn verifies the HMAC turnToken for an MCP call, checks that it
// refers to an interactive chat (or AddonEvent) turn on agent, mints a
// delegation grant for req.Grantee when set, and returns parent metadata.
//
// The grant lasts store.DelegationGrantTTL and is refreshed by every
// resolve-turn of a later turn of the session, so an add-on the agent keeps
// calling keeps it, and one it stopped calling loses it. A wake turn
// (AddonEvent) resolves like a chat turn: the add-on acting for the session's
// creator is the point of delegation, no person need be present; what bounds
// an add-on waking a session whose turn wakes it again is WakeSession's rate
// limit, not this check.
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
	// The grant is on the actor's behalf: the person the turn runs for, or
	// the one who created the session a wake continued. A turn the system
	// runs for nobody (a purge's, a sweep's) delegates nothing.
	actor := strings.TrimSpace(turn.Actor)
	if actor == "" || actor == "system" || strings.HasPrefix(actor, "system:") {
		return ResolvedParent{}, fmt.Errorf("%w: turn has no actor to delegate for", ErrSubagentForbidden)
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
	if err := a.checkWakeRate(ctx, scope, sess.ID); err != nil {
		return WakeSessionResult{}, err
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

// checkWakeRate refuses a wake once the session has had
// MaxAddonEventTurnsPerHour wake turns in the last hour. A wake turn is
// known by its input item: StartTurn records TurnRequest.Data on it, and a
// wake's Data is the addonEvent (WakeSession).
func (a *Adapter) checkWakeRate(ctx context.Context, scope assistant.Scope, sessionID string) error {
	if a.engine == nil {
		return nil
	}
	since := time.Now().Add(-time.Hour)
	recent := 0
	before := int64(math.MaxInt64)
	for {
		items, err := a.engine.Items(ctx, scope, assistant.Viewer{System: true}, sessionID, assistantstore.ListOptions{
			Before: before,
			Limit:  maxWakeCountItems,
		})
		if err != nil {
			return fmt.Errorf("counting the session's wake turns: %w", err)
		}
		for _, it := range slices.Backward(items) {
			if it.CreatedAt.Before(since) {
				return nil
			}
			if it.Type != assistant.ItemUserMessage || !isWakeInput(it.Data) {
				continue
			}
			recent++
			if recent >= MaxAddonEventTurnsPerHour {
				return fmt.Errorf("%w: %d in the last hour", ErrWakeRateLimited, recent)
			}
		}
		if len(items) < maxWakeCountItems || items[0].Seq >= before {
			return nil
		}
		before = items[0].Seq
	}
}

// isWakeInput reports whether a turn's input Data is a wake's (WakeSession).
func isWakeInput(data json.RawMessage) bool {
	if len(data) == 0 {
		return false
	}
	var d struct {
		AddonEvent json.RawMessage `json:"addonEvent"`
	}
	return json.Unmarshal(data, &d) == nil && len(d.AddonEvent) > 0 && string(d.AddonEvent) != "null"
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
	pAgent, owner := sub.GrantSubject(req.Agent.Name, sess.CreatedBy)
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

// clusterAgentScopes is the scope of every Agent of the workspace, read as
// the add-on. The add-on's own work (a promotion cascading to children, a
// worktree's owners) passes nil for allowed; a caller's listing passes what
// kcp lets them see (AgentFilter), so the one Agent kcp authorized the verb
// on does not open every Agent's sessions to them.
func (a *Adapter) clusterAgentScopes(ctx context.Context, cluster string, allowed AgentFilter) ([]assistant.Scope, error) {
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
		if allowed != nil {
			ok, err := allowed(ctx, ag.Name)
			if err != nil {
				return nil, fmt.Errorf("checking access to agent %q: %w", ag.Name, err)
			}
			if !ok {
				continue
			}
		}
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
	scopes, err := a.clusterAgentScopes(ctx, req.Cluster, req.AgentAllowed)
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
					Archived:      archived,
					IncludeHidden: true,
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
					effectiveParent, owner := sub.GrantSubject(scope.Owner, sess.CreatedBy)
					if parentAgentFilter != "" && effectiveParent != parentAgentFilter {
						continue
					}
					if roleFilter != "" && sub.Subagent.Role != roleFilter {
						continue
					}
					allowed := req.Viewer.System || (req.Viewer.User != "" && req.Viewer.User == sess.CreatedBy)
					if !allowed && req.Caller != "" && a.hooks != nil && a.hooks.Store != nil {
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
	// The caller's access to an Agent is checked once the Agent turns out to
	// hold a matching child, not for every Agent of the workspace: this runs
	// on every Workbench poll, and each check is an access review.
	scopes, err := a.clusterAgentScopes(ctx, req.Cluster, nil)
	if err != nil {
		return nil, err
	}
	var out []SubagentChildEntry
	for _, scope := range scopes {
		continueToken := ""
		agentChecked := req.AgentAllowed == nil
	pages:
		for {
			page, err := a.store.ListSessions(ctx, scope, req.Viewer, assistantstore.ListSessionsOptions{
				IncludeHidden: true,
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
				if !agentChecked {
					ok, err := req.AgentAllowed(ctx, scope.Owner)
					if err != nil {
						return nil, fmt.Errorf("checking access to agent %q: %w", scope.Owner, err)
					}
					if !ok {
						break pages
					}
					agentChecked = true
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
