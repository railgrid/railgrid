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
	"context"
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
	model          string
	prompt         string
	startedAt      time.Time
	startedAtMs    int64
	startedEmitted bool
	settled        bool
	hydrating      bool
	hydrated       bool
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
			Item json.RawMessage `json:"item"`
		}
		if json.Unmarshal(msg.Params, &p) == nil && len(p.Item) > 0 {
			var kindProbe struct {
				ID     string `json:"id"`
				Type   string `json:"type"`
				Text   string `json:"text"`
				Phase  string `json:"phase"`
				Status string `json:"status"`
			}
			if json.Unmarshal(p.Item, &kindProbe) == nil {
				switch {
				case kindProbe.Type == "agentMessage" || kindProbe.Type == "assistant_message" || kindProbe.Type == "assistantMessage":
					if msg.Method == "item/completed" && strings.TrimSpace(kindProbe.Text) != "" {
						child.lastMsg = boundedSubagentText(kindProbe.Text)
						msgID := firstNonEmpty(kindProbe.ID, child.activeMsgID)
						if msgID == "" {
							child.msgSeq++
							msgID = fmt.Sprintf("%s-msg-%d", id, child.msgSeq)
						}
						child.msgBuf.Reset()
						child.activeMsgID = ""
						child.msgDirty = false
						child.lastDeltaEmit = time.Time{}
						ev.Action = harness.SubagentActionMessage
						ev.MessageID = msgID
						ev.Phase = codexMessagePhase(kindProbe.Phase)
						ev.Text = child.lastMsg
					}
				case isCodexChildToolType(kindProbe.Type):
					var toolItem codexToolItem
					if json.Unmarshal(p.Item, &toolItem) == nil {
						if msg.Method == "item/started" {
							if err := s.flushChildMessage(id, parentSubID, child); err != nil {
								return ev, err
							}
							child.msgBuf.Reset()
							child.activeMsgID = ""
							child.msgDirty = false
							child.lastDeltaEmit = time.Time{}
						}
						defaultStatus := "in_progress"
						if msg.Method == "item/completed" {
							defaultStatus = "completed"
						}
						ev.Action = harness.SubagentActionTool
						ev.Tool = subagentToolFromCodexItem(toolItem, defaultStatus)
					}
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
	case "command_execution", "commandExecution", "file_change", "fileChange", "mcp_tool_call", "mcpToolCall", "tool_call", "toolCall", "dynamic_tool_call", "dynamicToolCall", "function_call_output", "functionCallOutput", "web_search", "webSearch":
		return true
	default:
		return false
	}
}

type codexToolItem struct {
	ID               string          `json:"id"`
	Type             string          `json:"type"`
	Status           string          `json:"status"`
	Name             string          `json:"name"`
	Tool             string          `json:"tool"`
	Server           string          `json:"server"`
	Command          json.RawMessage `json:"command"`
	Arguments        json.RawMessage `json:"arguments"`
	Changes          json.RawMessage `json:"changes"`
	Query            string          `json:"query"`
	Output           json.RawMessage `json:"output"`
	Result           json.RawMessage `json:"result"`
	Error            json.RawMessage `json:"error"`
	ContentItems     json.RawMessage `json:"contentItems"`
	AggregatedOutput json.RawMessage `json:"aggregatedOutput"`
	ExitCode         *int64          `json:"exitCode"`
	CLIExitCode      *int64          `json:"exit_code"`
	DurationMS       *int64          `json:"durationMs"`
	Success          *bool           `json:"success"`
}

func subagentToolFromCodexItem(item codexToolItem, defaultStatus string) *harness.SubagentToolEvent {
	toolName := firstNonEmpty(item.Name, item.Tool)
	if item.Server != "" && toolName != "" && !strings.Contains(toolName, ":") {
		toolName = item.Server + ":" + toolName
	}
	toolName = firstNonEmpty(toolName, item.Type, "tool")
	toolID := firstNonEmpty(item.ID, toolName)
	status := strings.ToLower(strings.TrimSpace(item.Status))
	if status == "" || status == "inprogress" {
		status = defaultStatus
	}
	if status == "" {
		status = "in_progress"
	}
	exitCode := item.ExitCode
	if exitCode == nil {
		exitCode = item.CLIExitCode
	}
	failed := status == "failed" || status == "error" || status == "aborted" ||
		(exitCode != nil && *exitCode != 0) ||
		(item.Success != nil && !*item.Success)
	if failed {
		status = "failed"
	}
	var dur int64
	if item.DurationMS != nil && *item.DurationMS > 0 {
		dur = *item.DurationMS
	}
	args := boundedSubagentText(strings.TrimSpace(firstNonEmpty(
		decodeCodexJSONText(item.Command),
		decodeCodexJSONText(item.Arguments),
		decodeCodexJSONText(item.Changes),
		strings.TrimSpace(item.Query),
	)))
	result := boundedSubagentText(firstNonEmpty(
		decodeCodexJSONText(item.AggregatedOutput),
		decodeCodexJSONText(item.Output),
		decodeCodexJSONText(item.Result),
		decodeCodexJSONText(item.ContentItems),
		decodeCodexJSONText(item.Error),
	))
	return &harness.SubagentToolEvent{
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

func codexMessagePhase(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "final", "final_answer", "finalanswer":
		return "final"
	default:
		return "commentary"
	}
}

func roleFromAgentPath(agentPath string) string {
	parts := strings.FieldsFunc(strings.TrimSpace(agentPath), func(r rune) bool { return r == '/' })
	if len(parts) == 0 {
		return "Subagent"
	}
	last := strings.TrimSpace(parts[len(parts)-1])
	if last == "" || last == "root" {
		return "Subagent"
	}
	return last
}

func (s *runState) ensureTrackedSubagent(id, parentID, role, agentType, model string, startedAtMs int64) *childThread {
	if id == "" || id == s.sessionID || len(id) > maxClarificationField {
		return nil
	}
	if parentID == "" {
		parentID = s.sessionID
	}
	if s.children == nil {
		s.children = make(map[string]*childThread)
	}
	child := s.children[id]
	if child == nil {
		if len(s.children) >= maxChildThreads {
			return nil
		}
		startedAt := time.Now()
		if startedAtMs > 0 {
			startedAt = time.UnixMilli(startedAtMs)
		}
		child = &childThread{
			parentID:    parentID,
			role:        firstNonEmpty(strings.TrimSpace(role), "Subagent"),
			agentType:   strings.TrimSpace(agentType),
			model:       strings.TrimSpace(model),
			startedAt:   startedAt,
			startedAtMs: startedAtMs,
		}
		s.children[id] = child
		return child
	}
	if r := strings.TrimSpace(role); r != "" && (child.role == "" || child.role == "Subagent") {
		child.role = r
	}
	if at := strings.TrimSpace(agentType); at != "" && child.agentType == "" {
		child.agentType = at
	}
	if m := strings.TrimSpace(model); m != "" && child.model == "" {
		child.model = m
	}
	if startedAtMs > 0 && child.startedAtMs == 0 {
		child.startedAtMs = startedAtMs
		child.startedAt = time.UnixMilli(startedAtMs)
	}
	return child
}

func (s *runState) parentSubagentIDFor(child *childThread) string {
	if child == nil || child.parentID == "" || child.parentID == s.sessionID {
		return ""
	}
	return child.parentID
}

// handleRootSubagentItem translates Codex v2 root-thread collaboration items
// (`subAgentActivity` and `collabAgentToolCall`) into canonical `railgrid.subagent`
// events and suppresses raw noisy items from the parent stream. When a child
// finishes without having streamed its own child notifications over stdio, it
// best-effort hydrates the child's turns/steps via `thread/read`.
func (s *runState) handleRootSubagentItem(msg wireMessage) (bool, error) {
	var p struct {
		ThreadID string          `json:"threadId"`
		Item     json.RawMessage `json:"item"`
	}
	if json.Unmarshal(msg.Params, &p) != nil || len(p.Item) == 0 {
		return false, nil
	}
	var base struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(p.Item, &base) != nil {
		return false, nil
	}
	switch base.Type {
	case "subAgentActivity":
		var act struct {
			Kind          string `json:"kind"`
			AgentThreadID string `json:"agentThreadId"`
			AgentPath     string `json:"agentPath"`
			Model         string `json:"model"`
			StartedAtMs   int64  `json:"startedAtMs"`
			CompletedAtMs int64  `json:"completedAtMs"`
		}
		if json.Unmarshal(p.Item, &act) != nil {
			return true, nil
		}
		id := strings.TrimSpace(act.AgentThreadID)
		if id == "" || id == s.sessionID {
			return true, nil
		}
		parentID := firstNonEmpty(strings.TrimSpace(p.ThreadID), s.sessionID)
		child := s.ensureTrackedSubagent(id, parentID, roleFromAgentPath(act.AgentPath), "", act.Model, act.StartedAtMs)
		if child == nil {
			return true, nil
		}
		parentSubID := s.parentSubagentIDFor(child)
		switch act.Kind {
		case "started", "interacted":
			if !child.startedEmitted || (act.Kind == "interacted" && child.settled) {
				child.startedEmitted = true
				child.settled = false
				child.hydrated = false
				return true, s.emitSubagent(harness.SubagentEvent{
					Type:             harness.SubagentEventType,
					Action:           harness.SubagentActionStarted,
					SubagentID:       id,
					ParentSubagentID: parentSubID,
					ThreadID:         id,
					Method:           msg.Method,
					Role:             child.role,
					AgentType:        child.agentType,
					Model:            child.model,
					Prompt:           child.prompt,
				})
			}
			return true, nil
		case "completed", "interrupted":
			if child.settled {
				return true, nil
			}
			if !child.startedEmitted {
				child.startedEmitted = true
				if err := s.emitSubagent(harness.SubagentEvent{
					Type:             harness.SubagentEventType,
					Action:           harness.SubagentActionStarted,
					SubagentID:       id,
					ParentSubagentID: parentSubID,
					ThreadID:         id,
					Method:           msg.Method,
					Role:             child.role,
					AgentType:        child.agentType,
					Model:            child.model,
					Prompt:           child.prompt,
				}); err != nil {
					return true, err
				}
			}
			if s.conn != nil && !child.hydrating && !child.hydrated {
				if err := s.hydrateChildThread(id, parentSubID, child); err != nil {
					return true, err
				}
			}
			var durMS int64
			if act.CompletedAtMs > 0 && child.startedAtMs > 0 && act.CompletedAtMs >= child.startedAtMs {
				durMS = act.CompletedAtMs - child.startedAtMs
			} else if !child.startedAt.IsZero() {
				durMS = max(0, time.Since(child.startedAt).Milliseconds())
			}
			child.settled = true
			action := harness.SubagentActionCompleted
			finalText := boundedSubagentText(child.lastMsg)
			if act.Kind == "interrupted" {
				action = harness.SubagentActionCancelled
				finalText = ""
			}
			return true, s.emitSubagent(harness.SubagentEvent{
				Type:             harness.SubagentEventType,
				Action:           action,
				SubagentID:       id,
				ParentSubagentID: parentSubID,
				ThreadID:         id,
				Method:           msg.Method,
				Text:             finalText,
				DurationMS:       durMS,
			})
		}
		return true, nil

	case "collabAgentToolCall":
		var col struct {
			Tool              string `json:"tool"`
			Prompt            string `json:"prompt"`
			Model             string `json:"model"`
			ReceiverThreadIDs []string
			AgentsStates      map[string]struct {
				Status  string `json:"status"`
				Message string `json:"message"`
			} `json:"agentsStates"`
		}
		if json.Unmarshal(p.Item, &col) != nil {
			return true, nil
		}
		parentID := firstNonEmpty(strings.TrimSpace(p.ThreadID), s.sessionID)
		prompt := boundedSubagentText(strings.TrimSpace(col.Prompt))
		seen := make(map[string]bool, len(col.ReceiverThreadIDs)+len(col.AgentsStates))
		var targetIDs []string
		for _, tid := range col.ReceiverThreadIDs {
			tid = strings.TrimSpace(tid)
			if tid != "" && !seen[tid] {
				seen[tid] = true
				targetIDs = append(targetIDs, tid)
			}
		}
		for tid := range col.AgentsStates {
			tid = strings.TrimSpace(tid)
			if tid != "" && !seen[tid] {
				seen[tid] = true
				targetIDs = append(targetIDs, tid)
			}
		}
		for _, tid := range targetIDs {
			child := s.ensureTrackedSubagent(tid, parentID, "", "", col.Model, 0)
			if child == nil {
				continue
			}
			promptChanged := false
			if prompt != "" && child.prompt == "" {
				child.prompt = prompt
				promptChanged = true
			}
			if state, ok := col.AgentsStates[tid]; ok && strings.TrimSpace(state.Message) != "" {
				child.lastMsg = boundedSubagentText(strings.TrimSpace(state.Message))
			}
			parentSubID := s.parentSubagentIDFor(child)
			if col.Tool == "spawnAgent" && !child.startedEmitted {
				child.startedEmitted = true
				if err := s.emitSubagent(harness.SubagentEvent{
					Type:             harness.SubagentEventType,
					Action:           harness.SubagentActionStarted,
					SubagentID:       tid,
					ParentSubagentID: parentSubID,
					ThreadID:         tid,
					Method:           msg.Method,
					Role:             child.role,
					AgentType:        child.agentType,
					Model:            child.model,
					Prompt:           child.prompt,
				}); err != nil {
					return true, err
				}
			} else if child.startedEmitted && promptChanged {
				if err := s.emitSubagent(harness.SubagentEvent{
					Type:             harness.SubagentEventType,
					Action:           harness.SubagentActionUpdated,
					SubagentID:       tid,
					ParentSubagentID: parentSubID,
					ThreadID:         tid,
					Method:           msg.Method,
					Prompt:           child.prompt,
				}); err != nil {
					return true, err
				}
			}
		}
		return true, nil

	default:
		return false, nil
	}
}

func extractCodexUserPrompt(content []struct {
	Type string `json:"type"`
	Text string `json:"text"`
}) string {
	var parts []string
	for _, block := range content {
		t := strings.TrimSpace(block.Text)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "<environment_context>") || strings.HasPrefix(t, "<multi_agent_") || strings.HasPrefix(t, "<permissions ") {
			continue
		}
		if idx := strings.Index(t, "\nPayload:\n"); idx >= 0 {
			t = strings.TrimSpace(t[idx+len("\nPayload:\n"):])
		}
		if t != "" {
			parts = append(parts, t)
		}
	}
	return boundedSubagentText(strings.Join(parts, "\n"))
}

func (s *runState) hydrateChildThread(id, parentSubID string, child *childThread) error {
	if s.conn == nil || child == nil {
		return nil
	}
	child.hydrating = true
	child.hydrated = true
	defer func() { child.hydrating = false }()

	baseCtx := s.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	readCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
	defer cancel()

	resp, err := s.conn.call(readCtx, "thread/read", map[string]any{
		"threadId":     id,
		"includeTurns": true,
	}, s.handle)
	if err != nil {
		// Best-effort hydration: keep root turn resilient if thread/read is unavailable.
		return nil
	}
	var parsed struct {
		Thread struct {
			Name          string `json:"name"`
			AgentNickname string `json:"agentNickname"`
			AgentRole     string `json:"agentRole"`
			Model         string `json:"model"`
			Turns         []struct {
				ID         string            `json:"id"`
				Items      []json.RawMessage `json:"items"`
				DurationMS *int64            `json:"durationMs"`
			} `json:"turns"`
		} `json:"thread"`
	}
	if json.Unmarshal(resp.Result, &parsed) != nil {
		return nil
	}

	metaUpdated := false
	if role := strings.TrimSpace(firstNonEmpty(parsed.Thread.Name, parsed.Thread.AgentNickname, parsed.Thread.AgentRole)); role != "" && (child.role == "" || child.role == "Subagent") {
		child.role = role
		metaUpdated = true
	}
	if at := strings.TrimSpace(parsed.Thread.AgentRole); at != "" && child.agentType == "" {
		child.agentType = at
		metaUpdated = true
	}
	if m := strings.TrimSpace(parsed.Thread.Model); m != "" && child.model == "" {
		child.model = m
		metaUpdated = true
	}
	if metaUpdated {
		if err := s.emitSubagent(harness.SubagentEvent{
			Type:             harness.SubagentEventType,
			Action:           harness.SubagentActionUpdated,
			SubagentID:       id,
			ParentSubagentID: parentSubID,
			ThreadID:         id,
			Method:           "thread/read",
			Role:             child.role,
			AgentType:        child.agentType,
			Model:            child.model,
		}); err != nil {
			return err
		}
	}

	for _, turn := range parsed.Thread.Turns {
		for _, rawItem := range turn.Items {
			var probe struct {
				ID      string `json:"id"`
				Type    string `json:"type"`
				Text    string `json:"text"`
				Phase   string `json:"phase"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal(rawItem, &probe) != nil {
				continue
			}
			switch {
			case probe.Type == "userMessage":
				if prompt := extractCodexUserPrompt(probe.Content); prompt != "" && child.prompt == "" {
					child.prompt = prompt
					if err := s.emitSubagent(harness.SubagentEvent{
						Type:             harness.SubagentEventType,
						Action:           harness.SubagentActionUpdated,
						SubagentID:       id,
						ParentSubagentID: parentSubID,
						ThreadID:         id,
						Method:           "thread/read",
						Prompt:           prompt,
					}); err != nil {
						return err
					}
				}
			case isCodexChildToolType(probe.Type):
				var toolItem codexToolItem
				if json.Unmarshal(rawItem, &toolItem) == nil {
					if err := s.emitSubagent(harness.SubagentEvent{
						Type:             harness.SubagentEventType,
						Action:           harness.SubagentActionTool,
						SubagentID:       id,
						ParentSubagentID: parentSubID,
						ThreadID:         id,
						Method:           "thread/read",
						Tool:             subagentToolFromCodexItem(toolItem, "completed"),
					}); err != nil {
						return err
					}
				}
			case probe.Type == "agentMessage" || probe.Type == "assistant_message" || probe.Type == "assistantMessage":
				if strings.TrimSpace(probe.Text) == "" {
					continue
				}
				child.lastMsg = boundedSubagentText(probe.Text)
				msgID := probe.ID
				if msgID == "" {
					child.msgSeq++
					msgID = fmt.Sprintf("%s-msg-%d", id, child.msgSeq)
				}
				if err := s.emitSubagent(harness.SubagentEvent{
					Type:             harness.SubagentEventType,
					Action:           harness.SubagentActionMessage,
					SubagentID:       id,
					ParentSubagentID: parentSubID,
					ThreadID:         id,
					Method:           "thread/read",
					MessageID:        msgID,
					Phase:            codexMessagePhase(probe.Phase),
					Text:             child.lastMsg,
				}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
