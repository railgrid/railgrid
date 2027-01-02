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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"k8s.io/apimachinery/pkg/types"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

const (
	sessionKindSubagent = "subagent"

	contextModeParentSnapshot = "parent-snapshot"
	contextModeArtifactsOnly  = "artifacts-only"
	contextModeNone           = "none"
)

// DelegatedSubagentSettings mirrors the generic session.settings JSON stored on
// kind: "subagent" child sessions.
type DelegatedSubagentSettings struct {
	Kind            string                              `json:"kind"`
	ParentSessionID string                              `json:"parentSessionId"`
	ParentAgentRef  string                              `json:"parentAgentRef,omitempty"`
	ParentItemSeq   int64                               `json:"parentItemSeq,omitempty"`
	Owner           string                              `json:"owner,omitempty"`
	Subagent        *agentsv1alpha1.RunSubagentSettings `json:"subagent,omitempty"`
}

// ParseSubagentSettings decodes kind: "subagent" session settings using exact
// lowercase keys so case-folded or Unicode EqualFold keys are never honored.
func ParseSubagentSettings(raw json.RawMessage) (DelegatedSubagentSettings, bool) {
	if len(raw) == 0 {
		return DelegatedSubagentSettings{}, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return DelegatedSubagentSettings{}, false
	}
	var parsed DelegatedSubagentSettings
	if v, ok := fields["kind"]; ok {
		if err := json.Unmarshal(v, &parsed.Kind); err != nil {
			return DelegatedSubagentSettings{}, false
		}
	}
	if v, ok := fields["parentSessionId"]; ok {
		if err := json.Unmarshal(v, &parsed.ParentSessionID); err != nil {
			return DelegatedSubagentSettings{}, false
		}
	}
	if strings.TrimSpace(parsed.Kind) != sessionKindSubagent || strings.TrimSpace(parsed.ParentSessionID) == "" {
		return DelegatedSubagentSettings{}, false
	}
	if v, ok := fields["parentAgentRef"]; ok {
		if err := json.Unmarshal(v, &parsed.ParentAgentRef); err != nil {
			return DelegatedSubagentSettings{}, false
		}
	}
	if v, ok := fields["parentItemSeq"]; ok {
		if err := json.Unmarshal(v, &parsed.ParentItemSeq); err != nil {
			return DelegatedSubagentSettings{}, false
		}
	}
	if v, ok := fields["owner"]; ok {
		if err := json.Unmarshal(v, &parsed.Owner); err != nil {
			return DelegatedSubagentSettings{}, false
		}
	}
	if v, ok := fields["subagent"]; ok && len(v) > 0 && string(v) != "null" {
		var sub agentsv1alpha1.RunSubagentSettings
		if err := json.Unmarshal(v, &sub); err != nil {
			return DelegatedSubagentSettings{}, false
		}
		parsed.Subagent = &sub
	}
	return parsed, true
}

// GrantSubject is the (parentAgent, owner) a delegation grant on this
// subagent session names: its parentAgentRef, else the Agent the session is
// on; its owner, else the session's creator. Every HasDelegationGrant check
// on an existing subagent session takes them from here.
func (d DelegatedSubagentSettings) GrantSubject(sessionAgent, createdBy string) (parentAgent, owner string) {
	parentAgent = strings.TrimSpace(d.ParentAgentRef)
	if parentAgent == "" {
		parentAgent = sessionAgent
	}
	owner = strings.TrimSpace(d.Owner)
	if owner == "" {
		owner = createdBy
	}
	return parentAgent, owner
}

// subagentAllowsParentUI reports whether a delegated subagent session may
// inspect parent UI mockups via read_ui (false for contextMode: "none").
func subagentAllowsParentUI(raw json.RawMessage) bool {
	sub, ok := ParseSubagentSettings(raw)
	if !ok || sub.Subagent == nil {
		return false
	}
	return strings.TrimSpace(sub.Subagent.ContextMode) != contextModeNone
}

// IsHiddenChildSession reports whether raw session settings belong to a hidden
// child session (side-question or delegated subagent).
func IsHiddenChildSession(raw json.RawMessage) bool {
	if _, ok := parseSideQuestionSettings(raw); ok {
		return true
	}
	_, ok := ParseSubagentSettings(raw)
	return ok
}

// ComputeTurnToken derives a turn- and target-addon-scoped HMAC-SHA256 hex token.
// Returns "" when key is empty (tests or unconfigured signing key).
func ComputeTurnToken(key []byte, cluster, agentUID, turnID, targetGroup string) string {
	if len(key) == 0 || cluster == "" || agentUID == "" || turnID == "" || targetGroup == "" {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(cluster + "\x00" + agentUID + "\x00" + turnID + "\x00" + targetGroup))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyTurnToken checks token against the expected HMAC for (cluster, agentUID, turnID, targetGroup).
func VerifyTurnToken(key []byte, cluster, agentUID, turnID, targetGroup, token string) bool {
	expected := ComputeTurnToken(key, cluster, agentUID, turnID, targetGroup)
	if expected == "" || token == "" {
		return false
	}
	return hmac.Equal([]byte(expected), []byte(strings.TrimSpace(token)))
}

// ComputeGatewayTurnProof derives a per-turn HMAC-SHA256 hex proof authorizing
// a harness launch's MCP connection to act as turnID on the agents MCP gateway
// and self-configuration endpoint. Returns "" when key or any tuple element is empty.
func ComputeGatewayTurnProof(key []byte, cluster, agentUID, turnID string) string {
	if len(key) == 0 || cluster == "" || agentUID == "" || turnID == "" {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("gateway-turn-v1:" + cluster + ":" + agentUID + ":" + turnID))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyGatewayTurnProof checks proof against the expected HMAC for
// (cluster, agentUID, turnID).
func VerifyGatewayTurnProof(key []byte, cluster, agentUID, turnID, proof string) bool {
	expected := ComputeGatewayTurnProof(key, cluster, agentUID, turnID)
	if expected == "" || proof == "" {
		return false
	}
	return hmac.Equal([]byte(expected), []byte(strings.TrimSpace(proof)))
}

// RunSubagentAuthAnnotation holds the HMAC signature authorizing a Run CR to
// create or continue a delegated subagent session.
const RunSubagentAuthAnnotation = "agents.ai.railgrid.ai/subagent-auth"

// SubagentAuthTuple holds the exact fields bound into RunSubagentAuthAnnotation.
// Creation runs (SessionID == "") bind GroupID, ContextMode, and EdgeWorkspace
// in addition to RunName/RunUID so a copied annotation cannot be replayed onto
// another Run CR or used to escalate contextMode or edgeWorkspace reuse.
type SubagentAuthTuple struct {
	Cluster         string
	AgentUID        string
	RunName         string
	RunUID          string
	ParentAgent     string
	ParentSessionID string
	Owner           string
	Visibility      string
	SessionID       string
	GroupID         string
	ContextMode     string
	EdgeWorkspace   *agentsv1alpha1.RunEdgeWorkspaceSettings
}

// ComputeSubagentAuthSignature derives an HMAC-SHA256 hex signature binding a
// Run CR to the delegated subagent tuple that passed HasDelegationGrant in
// agents/run. Returns "" when required binding fields are missing.
func ComputeSubagentAuthSignature(key []byte, t SubagentAuthTuple) string {
	if len(key) == 0 || t.Cluster == "" || t.AgentUID == "" || t.RunName == "" || t.ParentAgent == "" || t.ParentSessionID == "" {
		return ""
	}
	var ewFolder, ewMode, ewBaseRef, ewReuse string
	if t.SessionID == "" && t.EdgeWorkspace != nil {
		ewFolder = strings.TrimSpace(t.EdgeWorkspace.PrimaryFolderID)
		ewMode = strings.TrimSpace(t.EdgeWorkspace.Mode)
		ewBaseRef = strings.TrimSpace(t.EdgeWorkspace.BaseRef)
		ewReuse = strings.TrimSpace(t.EdgeWorkspace.ReuseWorkspaceKey)
	}
	var groupID, contextMode string
	if t.SessionID == "" {
		groupID = strings.TrimSpace(t.GroupID)
		contextMode = strings.TrimSpace(t.ContextMode)
	}
	mac := hmac.New(sha256.New, key)
	parts := []string{
		"railgrid-agents-subagent-auth-v2:" + t.Cluster,
		t.AgentUID,
		t.RunName,
		t.RunUID,
		t.ParentAgent,
		t.ParentSessionID,
		t.Owner,
		t.Visibility,
		t.SessionID,
		groupID,
		contextMode,
		ewFolder,
		ewMode,
		ewBaseRef,
		ewReuse,
	}
	_, _ = mac.Write([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifySubagentAuthSignature checks sig against ComputeSubagentAuthSignature in constant time.
func VerifySubagentAuthSignature(key []byte, t SubagentAuthTuple, sig string) bool {
	expected := ComputeSubagentAuthSignature(key, t)
	if expected == "" || strings.TrimSpace(sig) == "" {
		return false
	}
	return hmac.Equal([]byte(expected), []byte(strings.TrimSpace(sig)))
}

// VerifySubagentContinuationSignature verifies a continuation Run signature,
// allowing a one-way private -> shared session promotion that happened between
// signing and execution (while never allowing shared -> private).
func VerifySubagentContinuationSignature(key []byte, t SubagentAuthTuple, sig string) bool {
	if t.SessionID == "" {
		return false
	}
	if VerifySubagentAuthSignature(key, t, sig) {
		return true
	}
	if t.Visibility == "shared" {
		t.Visibility = "private"
		return VerifySubagentAuthSignature(key, t, sig)
	}
	return false
}

// parentScopeFor returns the assistant.Scope of parentAgentRef within childScope.Cluster.
func (a *Adapter) parentScopeFor(ctx context.Context, childScope assistant.Scope, parentAgentRef string) (assistant.Scope, bool) {
	parentAgentRef = strings.TrimSpace(parentAgentRef)
	if parentAgentRef == "" || parentAgentRef == childScope.Owner {
		return childScope, true
	}
	if a.hooks == nil {
		return assistant.Scope{}, false
	}
	c, err := a.hooks.workspace(ctx, childScope.Cluster)
	if err != nil {
		return assistant.Scope{}, false
	}
	var parentAgent agentsv1alpha1.Agent
	if err := c.Get(ctx, types.NamespacedName{Name: parentAgentRef}, &parentAgent); err != nil {
		return assistant.Scope{}, false
	}
	return assistant.Scope{
		Cluster:   childScope.Cluster,
		OwnerKind: OwnerKind,
		Owner:     parentAgent.Name,
		OwnerUID:  string(parentAgent.UID),
	}, true
}

// parentContextSystemPrompts builds any parent-conversation system prompt blocks
// for side-question or delegated subagent sessions.
func (a *Adapter) parentContextSystemPrompts(ctx context.Context, tc assistantengine.TurnContext) []string {
	if sqBlocks := a.sideQuestionSystemPrompts(ctx, tc); len(sqBlocks) > 0 {
		return sqBlocks
	}
	sub, ok := ParseSubagentSettings(tc.Session.Settings)
	if !ok || sub.Subagent == nil {
		return nil
	}
	switch strings.TrimSpace(sub.Subagent.ContextMode) {
	case contextModeArtifactsOnly:
		// Independent boundary: never inject parent transcript lines.
		return []string{"This delegated worker session runs independently without the parent conversation transcript. Use read_ui if you need to inspect parent UI mockups referenced by your task."}
	case contextModeNone:
		return nil
	case contextModeParentSnapshot:
		parentID := strings.TrimSpace(sub.ParentSessionID)
		if parentID == "" || parentID == tc.Session.ID || a.engine == nil {
			return nil
		}
		parentScope, found := a.parentScopeFor(ctx, tc.Session.Scope, sub.ParentAgentRef)
		if !found {
			return nil
		}
		actor := strings.TrimSpace(tc.Turn.Actor)
		if actor == "" {
			return nil
		}
		viewer := assistant.Viewer{User: actor}
		parent, err := a.engine.Session(ctx, parentScope, viewer, parentID)
		if err != nil || (tc.Session.Visibility == assistant.VisibilityShared && parent.Visibility == assistant.VisibilityPrivate) {
			return nil
		}
		cutoff := sub.ParentItemSeq
		if cutoff <= 0 || (parent.ItemSeq > 0 && cutoff > parent.ItemSeq) {
			cutoff = parent.ItemSeq
		}
		if cutoff <= 0 {
			return nil
		}
		before := int64(math.MaxInt64)
		if cutoff < math.MaxInt64 {
			before = cutoff + 1
		}
		items, err := a.engine.Items(ctx, parentScope, viewer, parentID, assistantstore.ListOptions{
			Before: before,
			Limit:  maxSideQuestionParentItems,
		})
		if err != nil {
			return nil
		}
		formatted := formatSideQuestionParentItems(items, cutoff)
		if len(formatted) == 0 {
			return nil
		}
		var b strings.Builder
		b.WriteString("Read-only snapshot of the parent conversation up to the moment this delegated worker was started:\n")
		fmt.Fprintf(&b, "<parent_conversation_context session_id=%q title=%q>\n", parent.ID, parent.Title)
		for i, line := range formatted {
			if i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(line)
		}
		b.WriteString("\n</parent_conversation_context>")
		return []string{b.String()}
	default:
		return nil
	}
}
