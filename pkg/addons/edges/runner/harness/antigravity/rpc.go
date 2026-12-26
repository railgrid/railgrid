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

package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

type wireMessage = acp.WireMessage

// runState wraps the shared acp.RunState with Antigravity's invoke_subagent /
// manage_subagents tool correlation hook. It retains the unexported struct fields
// used by antigravity_contract_test.go.
type runState struct {
	*acp.RunState
	emit        harness.Emit
	sessionID   string
	attemptID   string
	permissions harness.PermissionAsker
	ctx         context.Context
	conn        *acp.Conn
	hostAuth    bool
	pendingText strings.Builder
}

func newRunState(
	emit harness.Emit,
	sessionID, attemptID string,
	permissions harness.PermissionAsker,
	ctx context.Context,
	conn *acp.Conn,
	hostAuth bool,
) *runState {
	rs := &acp.RunState{
		ShortName:        "antigravity",
		DisplayName:      "Antigravity",
		MsgIDPrefix:      "agy",
		HostAuthHint:     "Antigravity host login expired or missing; sign in with `agy acp --login` on this edge",
		Emit:             emit,
		SessionID:        sessionID,
		AttemptID:        attemptID,
		Permissions:      permissions,
		Ctx:              ctx,
		Conn:             conn,
		HostAuth:         hostAuth,
		OnToolCall:       antigravityOnToolCall,
		IsSilentToolCall: antigravityIsSilentToolCall,
	}
	return &runState{
		RunState:    rs,
		emit:        emit,
		sessionID:   sessionID,
		attemptID:   attemptID,
		permissions: permissions,
		ctx:         ctx,
		conn:        conn,
		hostAuth:    hostAuth,
	}
}

func (s *runState) ensureInit() {
	if s.RunState == nil {
		s.RunState = &acp.RunState{
			ShortName:        "antigravity",
			DisplayName:      "Antigravity",
			MsgIDPrefix:      "agy",
			HostAuthHint:     "Antigravity host login expired or missing; sign in with `agy acp --login` on this edge",
			Emit:             s.emit,
			SessionID:        s.sessionID,
			AttemptID:        s.attemptID,
			Permissions:      s.permissions,
			Ctx:              s.ctx,
			Conn:             s.conn,
			HostAuth:         s.hostAuth,
			OnToolCall:       antigravityOnToolCall,
			IsSilentToolCall: antigravityIsSilentToolCall,
		}
	}
}

func (s *runState) handle(msg wireMessage) error {
	s.ensureInit()
	return s.Handle(msg)
}

func (s *runState) ensureSubagent(id string) *acp.Subagent {
	s.ensureInit()
	return s.EnsureSubagent(id)
}

func (s *runState) onSteerAccepted(yieldedResult json.RawMessage) error {
	s.ensureInit()
	if s.pendingText.Len() > 0 {
		s.PendingText.WriteString(s.pendingText.String())
		s.pendingText.Reset()
	}
	return s.OnSteerAccepted(yieldedResult)
}

func (s *runState) completePrompt(raw json.RawMessage) (harness.Result, error) {
	s.ensureInit()
	if s.pendingText.Len() > 0 {
		s.PendingText.WriteString(s.pendingText.String())
		s.pendingText.Reset()
	}
	return s.CompletePrompt(raw)
}

func antigravityIsSilentToolCall(name, toolKind string) bool {
	return isUpdateStepsTool(name) || isUpdateStepsTool(toolKind)
}

func antigravityOnToolCall(s *acp.RunState, tc acp.ToolCallUpdate) (bool, error) {
	if isUpdateStepsTool(tc.Name) || isUpdateStepsTool(tc.ToolKind) {
		if !s.HasExplicitFocus {
			if active := extractActiveStepTitle(tc.RawInput); active != "" {
				return true, s.EmitFocus(active)
			}
		}
		return true, nil
	}
	if isInvokeSubagentTool(tc.Name) || isInvokeSubagentTool(tc.ToolKind) || (s.Subagents != nil && s.Subagents[tc.ID] != nil) {
		return true, handleInvokeSubagent(s, tc.ID, tc.Status, tc.RawInput, tc.RawOutput, tc.Content, tc.Output, tc.Meta)
	}
	if isManageSubagentsTool(tc.Name) || isManageSubagentsTool(tc.ToolKind) || (s.ManageSubagentInputs != nil && s.ManageSubagentInputs[tc.ID] != nil) {
		if err := handleManageSubagents(s, tc.ID, tc.Status, tc.RawInput); err != nil {
			return true, err
		}
	}
	return false, nil
}

const maxTrackedSubagents = 256

type invokeSubagentInput struct {
	TypeName         string `json:"TypeName"`
	TypeNameLower    string `json:"typeName"`
	Role             string `json:"Role"`
	RoleLower        string `json:"role"`
	Prompt           string `json:"Prompt"`
	PromptLower      string `json:"prompt"`
	Model            string `json:"Model"`
	ModelLower       string `json:"model"`
	ParentSubagentID string `json:"parentSubagentID"`
}

func handleInvokeSubagent(s *acp.RunState, id, status string, rawInput, rawOutput, rawContent json.RawMessage, output string, meta map[string]any) error {
	isNew := s.Subagents[id] == nil
	sub := s.EnsureSubagent(id)
	if sub == nil {
		return nil
	}
	sub.CallID = id
	var in invokeSubagentInput
	hasInput := len(bytes.TrimSpace(rawInput)) > 0 && !bytes.Equal(bytes.TrimSpace(rawInput), []byte("null")) && json.Unmarshal(rawInput, &in) == nil
	if isNew {
		sub.AgentType = firstNonEmpty(in.TypeName, in.TypeNameLower)
		sub.Role = firstNonEmpty(in.Role, in.RoleLower, sub.AgentType, "Subagent")
		sub.Prompt = acp.BoundedText(firstNonEmpty(in.Prompt, in.PromptLower))
		sub.Model = firstNonEmpty(in.Model, in.ModelLower)
		sub.ParentSubagentID = strings.TrimSpace(in.ParentSubagentID)
		if err := s.EmitSubagentEvent(harness.SubagentEvent{
			Action:           harness.SubagentActionStarted,
			SubagentID:       sub.ID,
			ParentSubagentID: sub.ParentSubagentID,
			CallID:           sub.CallID,
			Role:             sub.Role,
			AgentType:        sub.AgentType,
			Model:            sub.Model,
			Prompt:           sub.Prompt,
		}); err != nil {
			return err
		}
	} else if hasInput {
		metaChanged := false
		if v := firstNonEmpty(in.TypeName, in.TypeNameLower); v != "" && sub.AgentType == "" {
			sub.AgentType = v
			metaChanged = true
		}
		if v := firstNonEmpty(in.Role, in.RoleLower, sub.AgentType); v != "" && (sub.Role == "" || sub.Role == "Subagent") {
			sub.Role = v
			metaChanged = true
		}
		if v := acp.BoundedText(firstNonEmpty(in.Prompt, in.PromptLower)); v != "" && sub.Prompt == "" {
			sub.Prompt = v
			metaChanged = true
		}
		if v := firstNonEmpty(in.Model, in.ModelLower); v != "" && sub.Model == "" {
			sub.Model = v
			metaChanged = true
		}
		if v := strings.TrimSpace(in.ParentSubagentID); v != "" && sub.ParentSubagentID == "" {
			sub.ParentSubagentID = v
			metaChanged = true
		}
		if metaChanged {
			if err := s.EmitSubagentEvent(harness.SubagentEvent{
				Action:           harness.SubagentActionUpdated,
				SubagentID:       sub.ID,
				ParentSubagentID: sub.ParentSubagentID,
				CallID:           sub.CallID,
				Role:             sub.Role,
				AgentType:        sub.AgentType,
				Model:            sub.Model,
				Prompt:           sub.Prompt,
			}); err != nil {
				return err
			}
		}
	}
	if convID := extractConversationID(output, meta, rawOutput, rawContent); convID != "" && convID != sub.ConversationID {
		if s.SubagentByConv == nil {
			s.SubagentByConv = map[string]string{}
		}
		if existingID := s.SubagentByConv[convID]; existingID != "" && existingID != sub.ID {
			if existing := s.Subagents[existingID]; existing != nil {
				sub.ConversationID = convID
				if sub.Role != "" && (existing.Role == "" || existing.Role == "Subagent") {
					existing.Role = sub.Role
				}
				if sub.AgentType != "" && existing.AgentType == "" {
					existing.AgentType = sub.AgentType
				}
				if sub.Model != "" && existing.Model == "" {
					existing.Model = sub.Model
				}
				if sub.Prompt != "" && existing.Prompt == "" {
					existing.Prompt = sub.Prompt
				}
				if sub.ParentSubagentID != "" && existing.ParentSubagentID == "" {
					existing.ParentSubagentID = sub.ParentSubagentID
				}
				if sub.CallID != "" && existing.CallID == "" {
					existing.CallID = sub.CallID
				}
				existing.AliasID = sub.ID
				sub.AliasID = existing.ID
				if err := s.EmitSubagentEvent(harness.SubagentEvent{
					Action:           harness.SubagentActionUpdated,
					SubagentID:       existing.ID,
					ParentSubagentID: existing.ParentSubagentID,
					CallID:           existing.CallID,
					ConversationID:   convID,
					Role:             existing.Role,
					AgentType:        existing.AgentType,
					Model:            existing.Model,
					Prompt:           existing.Prompt,
				}); err != nil {
					return err
				}
				if err := s.EmitSubagentEvent(harness.SubagentEvent{
					Action:         harness.SubagentActionUpdated,
					SubagentID:     sub.ID,
					ConversationID: convID,
				}); err != nil {
					return err
				}
				if existing.Closed && !sub.Closed {
					action := firstNonEmpty(existing.ClosedAction, harness.SubagentActionCompleted)
					sub.Closed = true
					sub.ClosedAction = action
					sub.ClosedText = existing.ClosedText
					if err := s.EmitSubagentEvent(harness.SubagentEvent{
						Action:         action,
						SubagentID:     sub.ID,
						ConversationID: convID,
						Text:           acp.BoundedText(existing.ClosedText),
					}); err != nil {
						return err
					}
				} else if sub.Closed && !existing.Closed {
					action := firstNonEmpty(sub.ClosedAction, harness.SubagentActionCompleted)
					existing.Closed = true
					existing.ClosedAction = action
					existing.ClosedText = sub.ClosedText
					if err := s.EmitSubagentEvent(harness.SubagentEvent{
						Action:         action,
						SubagentID:     existing.ID,
						ConversationID: convID,
						Text:           acp.BoundedText(sub.ClosedText),
					}); err != nil {
						return err
					}
				}
			} else {
				sub.ConversationID = convID
				s.SubagentByConv[convID] = sub.ID
				if err := s.EmitSubagentEvent(harness.SubagentEvent{
					Action:         harness.SubagentActionUpdated,
					SubagentID:     sub.ID,
					ConversationID: convID,
				}); err != nil {
					return err
				}
			}
		} else {
			sub.ConversationID = convID
			s.SubagentByConv[convID] = sub.ID
			if err := s.EmitSubagentEvent(harness.SubagentEvent{
				Action:         harness.SubagentActionUpdated,
				SubagentID:     sub.ID,
				ConversationID: convID,
			}); err != nil {
				return err
			}
		}
	}
	if !sub.Closed && (status == "failed" || status == "error" || status == "aborted") {
		return s.CloseSubagentWithLinked(sub, harness.SubagentActionFailed, output, false)
	}
	return nil
}

func handleManageSubagents(s *acp.RunState, id, status string, rawInput json.RawMessage) error {
	trimmedInput := bytes.TrimSpace(rawInput)
	hasRawInput := len(trimmedInput) > 0 && !bytes.Equal(trimmedInput, []byte("null"))
	if status != "completed" && status != "succeeded" && status != "success" && status != "done" {
		if hasRawInput && id != "" {
			if s.ManageSubagentInputs == nil {
				s.ManageSubagentInputs = map[string]json.RawMessage{}
			}
			if _, exists := s.ManageSubagentInputs[id]; exists || len(s.ManageSubagentInputs) < maxTrackedSubagents {
				s.ManageSubagentInputs[id] = append(json.RawMessage(nil), trimmedInput...)
			}
		}
		return nil
	}
	effectiveInput := trimmedInput
	if !hasRawInput && s.ManageSubagentInputs != nil {
		effectiveInput = s.ManageSubagentInputs[id]
	}
	if s.ManageSubagentInputs != nil && id != "" {
		delete(s.ManageSubagentInputs, id)
	}
	var in struct {
		Action          string   `json:"Action"`
		ActionLower     string   `json:"action"`
		ConversationIDs []string `json:"ConversationIds"`
		ConversationLo  []string `json:"conversationIds"`
	}
	if len(effectiveInput) == 0 || json.Unmarshal(effectiveInput, &in) != nil {
		return nil
	}
	action := strings.ToLower(firstNonEmpty(in.Action, in.ActionLower))
	switch action {
	case "kill_all":
		for _, subID := range s.SubagentOrder {
			sub := s.Subagents[subID]
			if err := s.CloseSubagentWithLinked(sub, harness.SubagentActionCancelled, "", false); err != nil {
				return err
			}
		}
	case "kill":
		targets := in.ConversationIDs
		if len(targets) == 0 {
			targets = in.ConversationLo
		}
		for _, convID := range targets {
			subID := s.SubagentByConv[strings.TrimSpace(convID)]
			if subID == "" {
				subID = strings.TrimSpace(convID)
			}
			sub := s.Subagents[subID]
			if err := s.CloseSubagentWithLinked(sub, harness.SubagentActionCancelled, "", false); err != nil {
				return err
			}
		}
	}
	return nil
}

func normalizeToolToken(name string) string {
	trimmed := strings.TrimSpace(name)
	trimmed = strings.TrimPrefix(trimmed, "Run ")
	trimmed = strings.TrimPrefix(trimmed, "run ")
	return strings.ToLower(strings.TrimSpace(trimmed))
}

func isInvokeSubagentTool(name string) bool {
	n := normalizeToolToken(name)
	return n == "invoke_subagent" || strings.HasSuffix(n, ":invoke_subagent") || strings.HasSuffix(n, ".invoke_subagent")
}

func isManageSubagentsTool(name string) bool {
	n := normalizeToolToken(name)
	return n == "manage_subagents" || strings.HasSuffix(n, ":manage_subagents") || strings.HasSuffix(n, ".manage_subagents")
}

func isUpdateStepsTool(name string) bool {
	n := normalizeToolToken(name)
	return n == "update_steps" || strings.HasSuffix(n, ":update_steps") || strings.HasSuffix(n, ".update_steps")
}

func extractActiveStepTitle(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var in struct {
		Steps []struct {
			Title   string `json:"title"`
			Content string `json:"content"`
			Status  string `json:"status"`
		} `json:"steps"`
	}
	if json.Unmarshal(trimmed, &in) != nil {
		return ""
	}
	for _, st := range in.Steps {
		switch strings.ToLower(strings.TrimSpace(st.Status)) {
		case "in_progress", "inprogress", "running", "active":
			if title := firstNonEmpty(st.Title, st.Content); title != "" {
				return title
			}
		}
	}
	return ""
}

func extractConversationID(output string, meta map[string]any, rawPayloads ...json.RawMessage) string {
	if meta != nil {
		if id, _ := meta["conversationId"].(string); strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
		if id, _ := meta["conversation_id"].(string); strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
	}
	if id := extractConversationIDFromText(output); id != "" {
		return id
	}
	for _, raw := range rawPayloads {
		if id := extractConversationIDFromRaw(raw, 0); id != "" {
			return id
		}
	}
	return ""
}

func extractConversationIDFromRaw(raw json.RawMessage, depth int) string {
	if depth > 4 {
		return ""
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		return extractConversationIDFromText(asString)
	}
	var asArray []json.RawMessage
	if json.Unmarshal(trimmed, &asArray) == nil {
		for _, elem := range asArray {
			if id := extractConversationIDFromRaw(elem, depth+1); id != "" {
				return id
			}
		}
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(trimmed, &obj) == nil && obj != nil {
		if id, _ := obj["conversationId"].(string); strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
		if id, _ := obj["conversation_id"].(string); strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
	}
	return extractConversationIDFromText(string(trimmed))
}

func extractConversationIDFromText(output string) string {
	if output == "" {
		return ""
	}
	for idx := 0; idx < len(output); idx++ {
		if output[idx] != '{' {
			continue
		}
		var obj map[string]any
		dec := json.NewDecoder(strings.NewReader(output[idx:]))
		if dec.Decode(&obj) == nil && obj != nil {
			if id, _ := obj["conversationId"].(string); strings.TrimSpace(id) != "" {
				return strings.TrimSpace(id)
			}
			if id, _ := obj["conversation_id"].(string); strings.TrimSpace(id) != "" {
				return strings.TrimSpace(id)
			}
		}
	}
	return ""
}
