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

package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// Bound ancestry retained from thread/started, including announcements whose
// parent has not arrived yet. Unrelated threads cannot grow this without bound.
const (
	maxChildThreads       = 256
	maxSubagentFieldBytes = 8 << 10
)

var codexSubagentDeltaInterval = 250 * time.Millisecond

type childThread struct {
	parentID       string
	turnID         string
	role           string
	agentType      string
	prompt         string
	startedAt      time.Time
	startedEmitted bool
	settled        bool
	msgBuf         strings.Builder
	msgSeq         int
	activeMsgID    string
	msgDirty       bool
	lastDeltaEmit  time.Time
	lastMsg        string
}

// routeThreadEvent separates app-server's multiplexed thread stream from the
// one root session the runner owns. Only the thread/start or thread/resume
// RESPONSE establishes a new root; an unsolicited notification cannot pin it.
func (s *runState) routeThreadEvent(msg wireMessage) (bool, error) {
	id := firstNonEmpty(threadIDFromParams(msg.Params), threadID(msg.Params))
	if msg.Method == "thread/started" {
		id = threadID(msg.Params)
		s.rememberChild(msg.Params)
	}
	if id == "" || id == s.sessionID {
		return false, nil
	}
	if !s.isChild(id) {
		// A different thread's notification is not evidence that our turn failed.
		// Never approve its requests or forward its payload as our conversation.
		if hasID(msg.ID) {
			return true, s.rejectThreadRequest(msg)
		}
		return true, nil
	}
	child := s.children[id]
	var reopened bool
	switch msg.Method {
	case "turn/started":
		child.turnID = turnID(msg.Params)
		child.startedAt = time.Now()
		child.msgBuf.Reset()
		child.activeMsgID = ""
		child.msgDirty = false
		child.lastDeltaEmit = time.Time{}
		child.lastMsg = ""
		if child.settled {
			child.settled = false
			reopened = true
		}
	case "turn/completed":
		// Child completion, failure and auth errors are progress, not root outcomes.
		completedTurnID := turnID(msg.Params)
		if child.turnID != "" && completedTurnID != "" && completedTurnID != child.turnID {
			return true, nil
		}
		child.turnID = ""
	}
	if isApprovalRequest(msg.Method) && hasID(msg.ID) {
		if child.turnID == "" {
			return true, s.rejectThreadRequest(msg)
		}
		return true, s.handleThreadApprovalRequest(msg, id, child.turnID)
	}
	// Product questions currently stop the process and resume the ROOT. That
	// cannot deliver an answer to a child's pending RPC. Refuse explicitly so
	// the harness can report it to the parent instead of parking the wrong turn.
	if hasID(msg.ID) {
		return true, s.rejectThreadRequest(msg)
	}
	parentSubID := ""
	if child.parentID != "" && child.parentID != s.sessionID {
		parentSubID = child.parentID
	}
	if !child.startedEmitted && msg.Method != "thread/started" {
		child.startedEmitted = true
		if err := s.emitSubagent(harness.SubagentEvent{
			Type:             harness.SubagentEventType,
			Action:           harness.SubagentActionStarted,
			SubagentID:       id,
			ParentSubagentID: parentSubID,
			Role:             child.role,
			AgentType:        child.agentType,
			ThreadID:         id,
			Method:           "thread/started",
		}); err != nil {
			return true, err
		}
	}
	ev, err := s.buildChildSubagentEvent(id, parentSubID, child, msg, reopened)
	if err != nil {
		return true, err
	}
	if ev.Action == "" {
		return true, nil
	}
	return true, s.emitSubagent(ev)
}

func (s *runState) flushChildMessage(id, parentSubID string, child *childThread) error {
	if child == nil || !child.msgDirty || child.activeMsgID == "" || child.msgBuf.Len() == 0 {
		if child != nil {
			child.msgDirty = false
		}
		return nil
	}
	text := boundedSubagentText(child.msgBuf.String())
	child.msgDirty = false
	child.lastDeltaEmit = time.Now()
	return s.emitSubagent(harness.SubagentEvent{
		Type:             harness.SubagentEventType,
		Action:           harness.SubagentActionMessage,
		SubagentID:       id,
		ParentSubagentID: parentSubID,
		ThreadID:         id,
		Method:           "item/agentMessage/delta",
		MessageID:        child.activeMsgID,
		Phase:            "commentary",
		Text:             text,
	})
}

func (s *runState) emitSubagent(ev harness.SubagentEvent) error {
	payload, err := harness.MarshalSubagentEvent(ev, maxEventData)
	if err != nil {
		return err
	}
	return s.emitEvent(harness.Event{
		Type: "subagent_progress", SessionID: s.sessionID, TurnID: s.turnID,
		Data: payload,
	})
}

func (s *runState) buildChildSubagentEvent(id, parentSubID string, child *childThread, msg wireMessage, reopened bool) (harness.SubagentEvent, error) {
	ev := harness.SubagentEvent{
		Type:             harness.SubagentEventType,
		SubagentID:       id,
		ParentSubagentID: parentSubID,
		ThreadID:         id,
		Method:           msg.Method,
	}
	switch msg.Method {
	case "thread/started":
		child.startedEmitted = true
		ev.Action = harness.SubagentActionStarted
		ev.Role = child.role
		ev.AgentType = child.agentType
	case "turn/started":
		var p struct {
			Turn struct {
				Input []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"input"`
			} `json:"turn"`
		}
		var promptText string
		if json.Unmarshal(msg.Params, &p) == nil && len(p.Turn.Input) > 0 {
			var parts []string
			for _, in := range p.Turn.Input {
				if strings.TrimSpace(in.Text) != "" {
					parts = append(parts, strings.TrimSpace(in.Text))
				}
			}
			if len(parts) > 0 {
				promptText = boundedSubagentText(strings.Join(parts, "\n"))
			}
		}
		if reopened {
			ev.Action = harness.SubagentActionStarted
			ev.Role = child.role
			ev.AgentType = child.agentType
			if promptText != "" {
				child.prompt = promptText
				ev.Prompt = promptText
			}
		} else if promptText != "" && child.prompt == "" {
			child.prompt = promptText
			ev.Prompt = child.prompt
			ev.Action = harness.SubagentActionUpdated
		}
	case "item/agentMessage/delta":
		var p struct {
			Delta  string `json:"delta"`
			ItemID string `json:"itemId"`
		}
		if json.Unmarshal(msg.Params, &p) == nil && p.Delta != "" {
			child.lastMsg = ""
			if p.ItemID != "" && child.activeMsgID != "" && child.activeMsgID != p.ItemID {
				if err := s.flushChildMessage(id, parentSubID, child); err != nil {
					return ev, err
				}
				child.msgBuf.Reset()
				child.activeMsgID = p.ItemID
				child.msgDirty = false
				child.lastDeltaEmit = time.Time{}
			}
			if child.msgBuf.Len() < maxSubagentFieldBytes {
				child.msgBuf.WriteString(p.Delta)
			}
			if child.activeMsgID == "" {
				if p.ItemID != "" {
					child.activeMsgID = p.ItemID
				} else {
					child.msgSeq++
					child.activeMsgID = fmt.Sprintf("%s-msg-%d", id, child.msgSeq)
				}
			}
			if codexSubagentDeltaInterval <= 0 || child.lastDeltaEmit.IsZero() || time.Since(child.lastDeltaEmit) >= codexSubagentDeltaInterval {
				child.lastDeltaEmit = time.Now()
				child.msgDirty = false
				ev.Action = harness.SubagentActionMessage
				ev.MessageID = child.activeMsgID
				ev.Phase = "commentary"
				ev.Text = boundedSubagentText(child.msgBuf.String())
			} else {
				child.msgDirty = true
			}
		}
	case "item/started", "item/completed":
		var p struct {
			Item *struct {
				ID               string          `json:"id"`
				Type             string          `json:"type"`
				Text             string          `json:"text"`
				Phase            string          `json:"phase"`
				Status           string          `json:"status"`
				Name             string          `json:"name"`
				Tool             string          `json:"tool"`
				Command          json.RawMessage `json:"command"`
				Output           json.RawMessage `json:"output"`
				Result           json.RawMessage `json:"result"`
				AggregatedOutput json.RawMessage `json:"aggregatedOutput"`
				ExitCode         *int64          `json:"exitCode"`
				CLIExitCode      *int64          `json:"exit_code"`
				DurationMS       *int64          `json:"durationMs"`
			} `json:"item"`
		}
		if json.Unmarshal(msg.Params, &p) == nil && p.Item != nil {
			item := p.Item
			switch {
			case item.Type == "agentMessage" || item.Type == "assistant_message" || item.Type == "assistantMessage":
				if msg.Method == "item/completed" && strings.TrimSpace(item.Text) != "" {
					child.lastMsg = boundedSubagentText(item.Text)
					msgID := firstNonEmpty(item.ID, child.activeMsgID)
					if msgID == "" {
						child.msgSeq++
						msgID = fmt.Sprintf("%s-msg-%d", id, child.msgSeq)
					}
					child.msgBuf.Reset()
					child.activeMsgID = ""
					child.msgDirty = false
					child.lastDeltaEmit = time.Time{}
					phase := "commentary"
					switch strings.ToLower(strings.TrimSpace(item.Phase)) {
					case "final", "final_answer", "finalanswer":
						phase = "final"
					}
					ev.Action = harness.SubagentActionMessage
					ev.MessageID = msgID
					ev.Phase = phase
					ev.Text = child.lastMsg
				}
			case isCodexChildToolType(item.Type):
				if msg.Method == "item/started" {
					if err := s.flushChildMessage(id, parentSubID, child); err != nil {
						return ev, err
					}
					child.msgBuf.Reset()
					child.activeMsgID = ""
					child.msgDirty = false
					child.lastDeltaEmit = time.Time{}
				}
				toolName := firstNonEmpty(item.Name, item.Tool, item.Type)
				toolID := firstNonEmpty(item.ID, toolName)
				status := strings.ToLower(strings.TrimSpace(item.Status))
				if status == "" || status == "inprogress" {
					status = "in_progress"
				}
				if msg.Method == "item/completed" && status == "in_progress" {
					status = "completed"
				}
				exitCode := item.ExitCode
				if exitCode == nil {
					exitCode = item.CLIExitCode
				}
				failed := status == "failed" || status == "error" || status == "aborted" || (exitCode != nil && *exitCode != 0)
				if failed {
					status = "failed"
				}
				var dur int64
				if item.DurationMS != nil && *item.DurationMS > 0 {
					dur = *item.DurationMS
				}
				args := boundedSubagentText(strings.TrimSpace(decodeCodexJSONText(item.Command)))
				result := boundedSubagentText(firstNonEmpty(
					decodeCodexJSONText(item.AggregatedOutput),
					decodeCodexJSONText(item.Output),
					decodeCodexJSONText(item.Result),
				))
				ev.Action = harness.SubagentActionTool
				ev.Tool = &harness.SubagentToolEvent{
					ID:         toolID,
					Name:       toolName,
					Args:       args,
					Status:     status,
					Result:     result,
					Failed:     failed,
					ExitCode:   exitCode,
					DurationMS: dur,
				}
			}
		}
	case "turn/completed":
		var p struct {
			Turn struct {
				Status     string          `json:"status"`
				DurationMS *int64          `json:"durationMs"`
				Error      json.RawMessage `json:"error"`
			} `json:"turn"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		if err := s.flushChildMessage(id, parentSubID, child); err != nil {
			return ev, err
		}
		final := firstNonEmpty(strings.TrimSpace(child.msgBuf.String()), strings.TrimSpace(child.lastMsg))
		child.msgBuf.Reset()
		child.activeMsgID = ""
		child.msgDirty = false
		child.lastDeltaEmit = time.Time{}
		child.settled = true
		var dur int64
		if p.Turn.DurationMS != nil && *p.Turn.DurationMS > 0 {
			dur = *p.Turn.DurationMS
		} else if !child.startedAt.IsZero() {
			dur = max(0, time.Since(child.startedAt).Milliseconds())
		}
		ev.DurationMS = dur
		errBytes := bytes.TrimSpace(p.Turn.Error)
		hasErr := len(errBytes) > 0 && !bytes.Equal(errBytes, []byte("null"))
		if p.Turn.Status == "failed" || hasErr {
			ev.Action = harness.SubagentActionFailed
			ev.Text = extractSafeCodexError(p.Turn.Error, "Subagent turn failed")
		} else if p.Turn.Status == "interrupted" || p.Turn.Status == "cancelled" {
			ev.Action = harness.SubagentActionCancelled
		} else {
			ev.Action = harness.SubagentActionCompleted
			ev.Text = boundedSubagentText(final)
		}
	default:
		if msg.Method == "error" || isAuthNotification(msg.Method) {
			if msg.Method == "error" && isCodexRetryableError(msg.Params) {
				return ev, nil
			}
			child.settled = true
			child.msgDirty = false
			child.lastDeltaEmit = time.Time{}
			ev.Action = harness.SubagentActionFailed
			ev.Text = extractSafeCodexError(msg.Params, "Subagent error")
		}
	}
	return ev, nil
}

func isCodexRetryableError(raw json.RawMessage) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	var obj struct {
		WillRetry bool `json:"willRetry"`
		Error     *struct {
			WillRetry bool `json:"willRetry"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	return obj.WillRetry || (obj.Error != nil && obj.Error.WillRetry)
}

func decodeCodexJSONText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		return strings.TrimSpace(asString)
	}
	return string(trimmed)
}

func isCodexChildToolType(typ string) bool {
	switch typ {
	case "command_execution", "commandExecution", "file_change", "fileChange", "mcp_tool_call", "mcpToolCall", "tool_call", "toolCall", "web_search", "webSearch":
		return true
	default:
		return false
	}
}

func extractSafeCodexError(raw json.RawMessage, fallback string) string {
	safeRaw := raw
	if authData(raw) {
		safeRaw = authEventData(raw)
	}
	var obj struct {
		Message string `json:"message"`
		Error   *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(safeRaw, &obj) == nil {
		if msg := firstNonEmpty(strings.TrimSpace(obj.Message), ""); msg != "" {
			return boundedSubagentText(msg)
		}
		if obj.Error != nil && strings.TrimSpace(obj.Error.Message) != "" {
			return boundedSubagentText(strings.TrimSpace(obj.Error.Message))
		}
	}
	return fallback
}

func boundedSubagentText(text string) string {
	if len(text) <= maxSubagentFieldBytes {
		return text
	}
	cut := maxSubagentFieldBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…[truncated]"
}

func (s *runState) rememberChild(data json.RawMessage) {
	if len(data) > maxEventData {
		return
	}
	var params struct {
		Thread struct {
			ID        string          `json:"id"`
			ParentID  string          `json:"parentThreadId"`
			Name      string          `json:"name"`
			Title     string          `json:"title"`
			Nickname  string          `json:"nickname"`
			AgentRole string          `json:"agentRole"`
			Source    json.RawMessage `json:"source"`
		} `json:"thread"`
	}
	if json.Unmarshal(data, &params) != nil {
		return
	}
	thread := params.Thread
	// source is a tagged union: ordinary sources and internal review/compact
	// subagents can be strings. They must not invalidate parentThreadId.
	var source struct {
		SubAgent json.RawMessage `json:"subAgent"`
	}
	_ = json.Unmarshal(thread.Source, &source)
	var sourceParent, sourceNickname, sourceRole, sourceType string
	var subObj struct {
		ThreadSpawn struct {
			ParentID      string `json:"parent_thread_id"`
			AgentNickname string `json:"agent_nickname"`
			AgentRole     string `json:"agent_role"`
		} `json:"thread_spawn"`
	}
	if json.Unmarshal(source.SubAgent, &subObj) == nil {
		sourceParent = subObj.ThreadSpawn.ParentID
		sourceNickname = subObj.ThreadSpawn.AgentNickname
		sourceRole = subObj.ThreadSpawn.AgentRole
	}
	var subTag string
	if json.Unmarshal(source.SubAgent, &subTag) == nil {
		sourceType = subTag
	}
	if thread.ParentID != "" && sourceParent != "" && thread.ParentID != sourceParent {
		return
	}
	parent := firstNonEmpty(thread.ParentID, sourceParent)
	if thread.ID == "" || parent == "" || thread.ID == parent || thread.ID == s.sessionID ||
		len(thread.ID) > maxClarificationField || len(parent) > maxClarificationField {
		return
	}
	if s.children == nil {
		s.children = make(map[string]*childThread)
	}
	role := firstNonEmpty(thread.Name, thread.Title, thread.Nickname, sourceNickname, thread.AgentRole, sourceRole, sourceType, "Subagent")
	agentType := firstNonEmpty(thread.AgentRole, sourceRole, sourceType)
	// Do not permit later announcements to reparent a known thread.
	if s.children[thread.ID] == nil && len(s.children) < maxChildThreads {
		s.children[thread.ID] = &childThread{
			parentID:  parent,
			role:      role,
			agentType: agentType,
			startedAt: time.Now(),
		}
	}
}

func (s *runState) isChild(id string) bool {
	if s.sessionID == "" {
		return false
	}
	// Bounded traversal also rejects cycles and allows announcements to arrive
	// grandchild first without trusting them until the chain reaches our root.
	for range len(s.children) {
		child := s.children[id]
		if child == nil {
			return false
		}
		if child.parentID == s.sessionID {
			return true
		}
		id = child.parentID
	}
	return false
}

func (s *runState) rejectThreadRequest(msg wireMessage) error {
	if s.conn == nil {
		return errors.New("codex thread request has no app-server connection")
	}
	if codexApprovalTool(msg.Method) != "" {
		return s.conn.respond(msg.ID, map[string]string{"decision": "decline"})
	}
	return s.conn.respondError(msg.ID, -32602, "railgrid cannot route this request to the active root turn")
}
