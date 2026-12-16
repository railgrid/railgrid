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

package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	maxTrackedSubagents = 256
	maxPendingSends     = 64
)

var (
	reToolsUsedTag = regexp.MustCompile(`(?s)<tools-used-before-summary>.*?</tools-used-before-summary>`)
	reUsageTag     = regexp.MustCompile(`(?s)<usage>(.*?)</usage>`)
	reAgentIDLine  = regexp.MustCompile(`(?m)^\s*agentId:\s*([A-Za-z0-9._-]+)(?:\s+\([^\n]*\))?\s*$`)
	reDurationMS   = regexp.MustCompile(`(?m)^\s*duration_ms:\s*(\d+)\s*$`)
	reAgentSummary = regexp.MustCompile(`^Agent\s+"([^"]+)"`)
)

// streamRecord is the subset of one `--output-format stream-json` line this
// adapter reads. Unknown record types are ignored rather than rejected: the
// stream gains record types between Claude Code releases, and a runner that
// failed a turn because it saw a new one would be useless.
type streamRecord struct {
	ParentToolUseID string          `json:"parent_tool_use_id"`
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	SessionID       string          `json:"session_id"`
	IsError         bool            `json:"is_error"`
	NumTurns        int             `json:"num_turns"`
	Result          string          `json:"result"`
	Message         json.RawMessage `json:"message"`
	Model           string          `json:"model"`
}

// assistantMessage is the Anthropic message envelope carried by assistant and
// user records.
type assistantMessage struct {
	ID      string           `json:"id"`
	Role    string           `json:"role"`
	Content []messageContent `json:"content"`
}

type messageContent struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	ID        string          `json:"id"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

type claudeSubagent struct {
	id               string
	parentSubagentID string
	conversationID   string
	role             string
	agentType        string
	model            string
	runInBackground  bool
	startedAt        time.Time
	closed           bool
	toolNames        map[string]string
}

type pendingSendMessage struct {
	callID  string
	to      string
	summary string
	message string
}

// runState accumulates what the stream said and turns it into one Result.
type runState struct {
	emit             harness.Emit
	sessionID        string
	credential       credential
	subagents        map[string]*claudeSubagent
	subagentOrder    []string
	subagentByConv   map[string]string
	sendTargetByCall map[string]string
	pendingSends     []pendingSendMessage

	// result is set by the terminal `result` record. Its absence after a clean
	// stream is itself a failure: a turn that produced no result is not a turn
	// that succeeded.
	result   *harness.Result
	lastText string
	total    int
}

// consume parses the stream line by line. Both the per-line and the total
// stream size are bounded: a harness that streams without end must not be able
// to exhaust the runner's memory.
func (s *runState) consume(stdout io.Reader) error {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64<<10), maxWireLine)
	for scanner.Scan() {
		line := scanner.Bytes()
		s.total += len(line)
		if s.total > maxStreamBytes {
			return errors.New("the Claude Code event stream exceeded its oversized-stream bound")
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if !utf8.Valid(line) {
			continue
		}
		var record streamRecord
		if err := json.Unmarshal(line, &record); err != nil {
			// A non-JSON line on stdout is noise from a wrapper script, not a
			// protocol violation. Dropping it is safer than failing the turn.
			continue
		}
		if err := s.handle(record, line); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return errors.New("a Claude Code stream line exceeded its oversized-line bound")
		}
		return fmt.Errorf("reading the Claude Code event stream: %w", s.credential.redactError(err))
	}
	return nil
}

func (s *runState) handle(record streamRecord, raw []byte) error {
	if err := s.observeSessionID(record.SessionID); err != nil {
		return err
	}
	switch record.Type {
	case "system":
		if record.Subtype != "init" {
			return nil
		}
		return s.emitEvent(harness.Event{
			Type:      "session",
			SessionID: s.sessionID,
			Message:   "Claude Code session ready",
			Data:      s.boundedData(raw),
		})
	case "assistant":
		// Claude forwards subagent messages on the session stream with this
		// attribution field (including nested agents). They are not root prose
		// and must not supply lastText, our fallback final answer/clarification.
		// Unlike Codex's thread notifications, this does not require accepting
		// records from a different session.
		if record.ParentToolUseID != "" {
			return s.handleSubagentAssistant(record)
		}
		return s.handleAssistant(record)
	case "user":
		return s.handleUser(record)
	case "result":
		return s.handleResult(record, raw)
	default:
		return nil
	}
}

// handleAssistant emits the root turn's prose and a NAME-ONLY summary of each
// top-level tool use (`railgrid.tool_use`). Top-level tool inputs keep that
// compact name-only wire contract; see handleSubagentAssistant for subagent steps.
func (s *runState) handleAssistant(record streamRecord) error {
	var message assistantMessage
	if len(record.Message) == 0 || json.Unmarshal(record.Message, &message) != nil {
		return nil
	}
	phase := "final"
	for _, content := range message.Content {
		if content.Type == "tool_use" {
			phase = "commentary"
			break
		}
	}
	for index, content := range message.Content {
		switch content.Type {
		case "text":
			text := content.Text
			if strings.TrimSpace(text) == "" {
				continue
			}
			s.lastText = text
			text = boundedText(redact(text, s.credential))
			id := message.ID
			if id != "" {
				id = fmt.Sprintf("%s:%d", id, index)
			}
			data, err := json.Marshal(map[string]string{"type": "railgrid.assistant_message", "id": id, "phase": phase, "text": text})
			if err != nil {
				return err
			}
			if err := s.emitEvent(harness.Event{
				Type:      "message",
				SessionID: s.sessionID,
				Message:   text,
				Data:      s.boundedData(data),
			}); err != nil {
				return err
			}
		case "tool_use":
			name := strings.TrimSpace(content.Name)
			if name == "" {
				name = "tool"
			}
			if isClaudeSubagentTool(name) && strings.TrimSpace(content.ID) != "" {
				if err := s.startSubagent(content.ID, "", content.Input); err != nil {
					return err
				}
				continue
			}
			if strings.EqualFold(name, "SendMessage") {
				if err := s.recordSendMessage(content.ID, content.Input); err != nil {
					return err
				}
			}
			name = boundedText(redact(name, s.credential))
			data, err := json.Marshal(map[string]string{"type": "railgrid.tool_use", "name": name})
			if err != nil {
				return err
			}
			if err := s.emitEvent(harness.Event{
				Type:      "tool_use",
				SessionID: s.sessionID,
				Message:   name,
				Data:      s.boundedData(data),
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func isClaudeSubagentTool(name string) bool {
	trimmed := strings.TrimSpace(name)
	return strings.EqualFold(trimmed, "Agent") || strings.EqualFold(trimmed, "Task")
}

func (s *runState) emitSubagent(ev harness.SubagentEvent) error {
	data, err := harness.MarshalSubagentEvent(ev, maxEventData)
	if err != nil {
		return err
	}
	return s.emitEvent(harness.Event{
		Type:      "subagent_progress",
		SessionID: s.sessionID,
		Data:      data,
	})
}

func (s *runState) indexSubagentConversation(sub *claudeSubagent) {
	if sub == nil || sub.conversationID == "" {
		return
	}
	if s.subagentByConv == nil {
		s.subagentByConv = map[string]string{}
	}
	if _, exists := s.subagentByConv[sub.conversationID]; exists || len(s.subagentByConv) < maxTrackedSubagents {
		s.subagentByConv[sub.conversationID] = sub.id
	}
}

func (s *runState) findSubagentByTarget(target string) *claudeSubagent {
	target = strings.TrimSpace(target)
	if target == "" || s.subagents == nil {
		return nil
	}
	if sub := s.subagents[target]; sub != nil {
		return sub
	}
	if s.subagentByConv != nil {
		if id := s.subagentByConv[target]; id != "" && s.subagents[id] != nil {
			return s.subagents[id]
		}
	}
	for _, id := range s.subagentOrder {
		if sub := s.subagents[id]; sub != nil && sub.conversationID == target {
			return sub
		}
	}
	return nil
}

func (s *runState) resolveTrackedSubagentID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if s.sendTargetByCall != nil {
		if targetID := s.sendTargetByCall[id]; targetID != "" {
			return targetID
		}
	}
	return id
}

func (s *runState) startSubagent(id, parentSubagentID string, rawInput json.RawMessage, overrides ...func(*claudeSubagent, *string)) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	if s.subagents == nil {
		s.subagents = map[string]*claudeSubagent{}
	}
	if s.subagents[id] != nil {
		return nil
	}
	if len(s.subagents) >= maxTrackedSubagents {
		return nil
	}
	var in struct {
		Description     string `json:"description"`
		Name            string `json:"name"`
		SubagentType    string `json:"subagent_type"`
		Prompt          string `json:"prompt"`
		Model           string `json:"model"`
		RunInBackground bool   `json:"run_in_background"`
	}
	if len(rawInput) > 0 && string(rawInput) != "null" {
		_ = json.Unmarshal(rawInput, &in)
	}
	agentType := boundedText(redact(strings.TrimSpace(in.SubagentType), s.credential))
	role := boundedText(redact(firstNonEmpty(strings.TrimSpace(in.Description), strings.TrimSpace(in.Name), agentType, "Subagent"), s.credential))
	prompt := boundedText(redact(strings.TrimSpace(in.Prompt), s.credential))
	model := boundedText(redact(strings.TrimSpace(in.Model), s.credential))
	sub := &claudeSubagent{
		id:               id,
		parentSubagentID: strings.TrimSpace(parentSubagentID),
		role:             role,
		agentType:        agentType,
		model:            model,
		runInBackground:  in.RunInBackground,
		startedAt:        time.Now(),
		toolNames:        map[string]string{},
	}
	for _, fn := range overrides {
		if fn != nil {
			fn(sub, &prompt)
		}
	}
	s.subagents[id] = sub
	s.subagentOrder = append(s.subagentOrder, id)
	s.indexSubagentConversation(sub)
	return s.emitSubagent(harness.SubagentEvent{
		Action:           harness.SubagentActionStarted,
		SubagentID:       sub.id,
		ParentSubagentID: sub.parentSubagentID,
		CallID:           sub.id,
		ConversationID:   sub.conversationID,
		Role:             sub.role,
		AgentType:        sub.agentType,
		Model:            sub.model,
		Prompt:           prompt,
	})
}

func (s *runState) recordSendMessage(callID string, rawInput json.RawMessage) error {
	if len(rawInput) == 0 || string(rawInput) == "null" {
		return nil
	}
	var in struct {
		To      string `json:"to"`
		Summary string `json:"summary"`
		Message string `json:"message"`
		Content string `json:"content"`
		Prompt  string `json:"prompt"`
	}
	if json.Unmarshal(rawInput, &in) != nil {
		return nil
	}
	to := boundedText(redact(strings.TrimSpace(in.To), s.credential))
	summary := boundedText(redact(strings.TrimSpace(in.Summary), s.credential))
	msg := boundedText(redact(firstNonEmpty(strings.TrimSpace(in.Message), strings.TrimSpace(in.Content), strings.TrimSpace(in.Prompt)), s.credential))
	if to == "" && msg == "" && summary == "" {
		return nil
	}
	callID = strings.TrimSpace(callID)
	if existing := s.findSubagentByTarget(to); existing != nil {
		existing.closed = false
		existing.startedAt = time.Now()
		if callID != "" {
			if s.sendTargetByCall == nil {
				s.sendTargetByCall = map[string]string{}
			}
			if _, ok := s.sendTargetByCall[callID]; ok || len(s.sendTargetByCall) < maxTrackedSubagents {
				s.sendTargetByCall[callID] = existing.id
			}
		}
		return s.emitSubagent(harness.SubagentEvent{
			Action:           harness.SubagentActionStarted,
			SubagentID:       existing.id,
			ParentSubagentID: existing.parentSubagentID,
			CallID:           existing.id,
			ConversationID:   existing.conversationID,
			Role:             existing.role,
			AgentType:        existing.agentType,
			Model:            existing.model,
			Prompt:           firstNonEmpty(msg, summary),
		})
	}
	if len(s.pendingSends) >= maxPendingSends {
		s.pendingSends = append([]pendingSendMessage(nil), s.pendingSends[1:]...)
	}
	s.pendingSends = append(s.pendingSends, pendingSendMessage{
		callID:  callID,
		to:      to,
		summary: summary,
		message: msg,
	})
	return nil
}

func (s *runState) popPendingSend(callID string) *pendingSendMessage {
	if len(s.pendingSends) == 0 {
		return nil
	}
	if callID != "" {
		for i, item := range s.pendingSends {
			if item.callID == callID {
				s.pendingSends = append(s.pendingSends[:i], s.pendingSends[i+1:]...)
				return &item
			}
		}
	}
	picked := s.pendingSends[0]
	s.pendingSends = s.pendingSends[1:]
	return &picked
}

// handleSubagentAssistant emits subagent activity attributed via
// parent_tool_use_id. Unlike root `railgrid.tool_use` events, `railgrid.subagent`
// events deliberately include bounded, credential-redacted task prompts, tool
// inputs (`Args`), and tool outputs (`Result` in `handleUser`) so the session's
// Subagent Workbench matches Codex, Antigravity, and the model runtime within
// the session's visibility/RBAC boundary. Every string passes through `redact`
// and `boundedText` and is marshaled under `maxEventData`.
func (s *runState) handleSubagentAssistant(record streamRecord) error {
	parentID := s.resolveTrackedSubagentID(record.ParentToolUseID)
	if parentID == "" {
		return nil
	}
	if s.subagents == nil || s.subagents[parentID] == nil {
		send := s.popPendingSend(parentID)
		if err := s.startSubagent(parentID, "", nil, func(sub *claudeSubagent, prompt *string) {
			if send == nil {
				return
			}
			if send.to != "" {
				sub.conversationID = send.to
			}
			if *prompt == "" {
				*prompt = firstNonEmpty(send.message, send.summary)
			}
		}); err != nil {
			return err
		}
	}
	sub := s.subagents[parentID]
	if sub == nil {
		return nil
	}
	var message assistantMessage
	if len(record.Message) == 0 || json.Unmarshal(record.Message, &message) != nil {
		return nil
	}
	phase := "final"
	for _, content := range message.Content {
		if content.Type == "tool_use" {
			phase = "commentary"
			break
		}
	}
	for index, content := range message.Content {
		switch content.Type {
		case "text":
			if strings.TrimSpace(content.Text) == "" {
				continue
			}
			text := boundedText(redact(content.Text, s.credential))
			msgID := message.ID
			if msgID != "" {
				msgID = fmt.Sprintf("%s:%d", msgID, index)
			}
			if err := s.emitSubagent(harness.SubagentEvent{
				Action:     harness.SubagentActionMessage,
				SubagentID: sub.id,
				MessageID:  msgID,
				Phase:      phase,
				Text:       text,
			}); err != nil {
				return err
			}
		case "tool_use":
			name := strings.TrimSpace(content.Name)
			if name == "" {
				name = "tool"
			}
			if isClaudeSubagentTool(name) && strings.TrimSpace(content.ID) != "" {
				if err := s.startSubagent(content.ID, sub.id, content.Input); err != nil {
					return err
				}
				continue
			}
			name = boundedText(redact(name, s.credential))
			toolID := strings.TrimSpace(content.ID)
			if toolID == "" {
				toolID = name
			}
			sub.toolNames[toolID] = name
			var args string
			if len(bytes.TrimSpace(content.Input)) > 0 && string(bytes.TrimSpace(content.Input)) != "null" {
				args = boundedText(redact(strings.TrimSpace(string(content.Input)), s.credential))
			}
			if err := s.emitSubagent(harness.SubagentEvent{
				Action:     harness.SubagentActionTool,
				SubagentID: sub.id,
				Tool: &harness.SubagentToolEvent{
					ID:     toolID,
					Name:   name,
					Args:   args,
					Status: "in_progress",
				},
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *runState) handleUser(record streamRecord) error {
	var rawMessage struct {
		ID      string          `json:"id"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if len(record.Message) == 0 || json.Unmarshal(record.Message, &rawMessage) != nil {
		return nil
	}
	trimmedContent := bytes.TrimSpace(rawMessage.Content)
	if len(trimmedContent) == 0 || string(trimmedContent) == "null" {
		return nil
	}
	if trimmedContent[0] == '"' {
		var textContent string
		if json.Unmarshal(trimmedContent, &textContent) == nil && strings.Contains(textContent, "<task-notification>") {
			return s.handleTaskNotification(textContent)
		}
		return nil
	}
	var blocks []messageContent
	if json.Unmarshal(trimmedContent, &blocks) != nil {
		return nil
	}
	parentID := s.resolveTrackedSubagentID(record.ParentToolUseID)
	for _, content := range blocks {
		if content.Type == "text" {
			if strings.Contains(content.Text, "<task-notification>") {
				if err := s.handleTaskNotification(content.Text); err != nil {
					return err
				}
			}
			continue
		}
		if content.Type != "tool_result" {
			continue
		}
		toolUseID := strings.TrimSpace(content.ToolUseID)
		if toolUseID == "" {
			continue
		}
		rawResult := extractToolResultText(content.Content)
		if sub := s.subagents[toolUseID]; sub != nil {
			if !sub.closed {
				cleanText, convID, parsedDur := parseClaudeSubagentResult(rawResult)
				cleanText = boundedText(redact(cleanText, s.credential))
				if convID != "" {
					sub.conversationID = boundedText(redact(convID, s.credential))
					s.indexSubagentConversation(sub)
				}
				if !content.IsError && (sub.runInBackground || isClaudeAsyncAgentLaunch(rawResult)) {
					if sub.conversationID != "" {
						if err := s.emitSubagent(harness.SubagentEvent{
							Action:         harness.SubagentActionUpdated,
							SubagentID:     sub.id,
							ConversationID: sub.conversationID,
						}); err != nil {
							return err
						}
					}
					continue
				}
				sub.closed = true
				durMS := parsedDur
				if durMS <= 0 {
					durMS = max(0, time.Since(sub.startedAt).Milliseconds())
				}
				action := harness.SubagentActionCompleted
				if content.IsError {
					action = harness.SubagentActionFailed
				}
				if err := s.emitSubagent(harness.SubagentEvent{
					Action:         action,
					SubagentID:     sub.id,
					ConversationID: sub.conversationID,
					Text:           cleanText,
					DurationMS:     durMS,
				}); err != nil {
					return err
				}
			}
			continue
		}
		// Forward bounded, credential-redacted subagent tool results to match
		// handleSubagentAssistant and the other subagent-capable harnesses.
		resultText := boundedText(redact(rawResult, s.credential))
		if parentID != "" {
			if sub := s.subagents[parentID]; sub != nil {
				status := "completed"
				if content.IsError {
					status = "failed"
				}
				if err := s.emitSubagent(harness.SubagentEvent{
					Action:     harness.SubagentActionTool,
					SubagentID: sub.id,
					Tool: &harness.SubagentToolEvent{
						ID:     toolUseID,
						Name:   firstNonEmpty(sub.toolNames[toolUseID], "tool"),
						Status: status,
						Result: resultText,
						Failed: content.IsError,
					},
				}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func isClaudeAsyncAgentLaunch(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "async agent launched") ||
		strings.Contains(lower, "running in the background")
}

func (s *runState) handleTaskNotification(raw string) error {
	toolUseID := s.resolveTrackedSubagentID(extractXMLTag(raw, "tool-use-id"))
	taskID := strings.TrimSpace(extractXMLTag(raw, "task-id"))
	status := strings.ToLower(strings.TrimSpace(extractXMLTag(raw, "status")))
	summary := strings.TrimSpace(extractXMLTag(raw, "summary"))
	result := boundedText(redact(strings.TrimSpace(extractXMLTag(raw, "result")), s.credential))

	var target *claudeSubagent
	if toolUseID != "" && s.subagents != nil {
		if sub := s.subagents[toolUseID]; sub != nil {
			if sub.closed {
				return nil
			}
			target = sub
		}
	}
	if target == nil && taskID != "" {
		if sub := s.findSubagentByTarget(taskID); sub != nil {
			if sub.closed {
				return nil
			}
			target = sub
		}
	}
	if target == nil && toolUseID == "" {
		var openIDs []string
		for _, id := range s.subagentOrder {
			sub := s.subagents[id]
			if sub != nil && !sub.closed && sub.conversationID == "" {
				openIDs = append(openIDs, id)
			}
		}
		if len(openIDs) == 1 {
			target = s.subagents[openIDs[0]]
		}
	}
	if target == nil {
		return nil
	}
	if taskID != "" && target.conversationID == "" {
		target.conversationID = boundedText(redact(taskID, s.credential))
		s.indexSubagentConversation(target)
	}
	var updatedRole string
	if m := reAgentSummary.FindStringSubmatch(summary); len(m) == 2 {
		if candidate := boundedText(redact(strings.TrimSpace(m[1]), s.credential)); candidate != "" && (target.role == "" || target.role == "Subagent") {
			target.role = candidate
			updatedRole = candidate
		}
	}
	target.closed = true
	action := harness.SubagentActionCompleted
	switch status {
	case "failed", "error":
		action = harness.SubagentActionFailed
	case "cancelled", "canceled", "stopped":
		action = harness.SubagentActionCancelled
	}
	return s.emitSubagent(harness.SubagentEvent{
		Action:         action,
		SubagentID:     target.id,
		ConversationID: target.conversationID,
		Role:           updatedRole,
		Text:           result,
		DurationMS:     max(0, time.Since(target.startedAt).Milliseconds()),
	})
}

func extractXMLTag(raw, tag string) string {
	openTag := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	start := strings.Index(raw, openTag)
	if start < 0 {
		return ""
	}
	rest := raw[start+len(openTag):]
	end := strings.Index(rest, closeTag)
	if end < 0 {
		return ""
	}
	return rest[:end]
}

func parseClaudeSubagentResult(raw string) (text, conversationID string, durationMS int64) {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	if m := reAgentIDLine.FindStringSubmatch(s); len(m) == 2 {
		conversationID = strings.TrimSpace(m[1])
	}
	if m := reUsageTag.FindStringSubmatch(s); len(m) == 2 {
		if dm := reDurationMS.FindStringSubmatch(m[1]); len(dm) == 2 {
			if v, err := strconv.ParseInt(dm[1], 10, 64); err == nil && v > 0 {
				durationMS = v
			}
		}
	}
	s = reToolsUsedTag.ReplaceAllString(s, "")
	s = reUsageTag.ReplaceAllString(s, "")
	s = reAgentIDLine.ReplaceAllString(s, "")

	const handBackMarker = "[Subagent hand-back]"
	const reportMarker = "The report follows:"
	if strings.Contains(s, handBackMarker) {
		if idx := strings.Index(s, reportMarker); idx >= 0 {
			body := s[idx+len(reportMarker):]
			body = strings.TrimPrefix(body, "\n")
			lines := strings.Split(body, "\n")
			for i, line := range lines {
				lines[i] = strings.TrimPrefix(line, "  ")
			}
			s = strings.Join(lines, "\n")
		}
	}
	text = strings.TrimSpace(s)
	return text, conversationID, durationMS
}

func extractToolResultText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return ""
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		return strings.TrimSpace(asString)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(trimmed, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if strings.TrimSpace(b.Text) != "" {
				parts = append(parts, strings.TrimSpace(b.Text))
			}
		}
		return strings.Join(parts, "\n")
	}
	var single struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(trimmed, &single) == nil && strings.TrimSpace(single.Text) != "" {
		return strings.TrimSpace(single.Text)
	}
	return string(trimmed)
}

// handleResult maps the terminal record. The session id is carried in every
// outcome so a caller can resume instead of starting a second conversation.
func (s *runState) handleResult(record streamRecord, raw []byte) error {
	final := strings.TrimSpace(record.Result)
	if final == "" {
		final = s.lastText
	}
	result := harness.Result{SessionID: s.sessionID}

	switch {
	case record.IsError || record.Subtype == "error_during_execution":
		result.Phase = "failed"
		result.Blocker = boundedText(redact(firstNonEmpty(final, "Claude Code reported an error"), s.credential))
	case record.Subtype == "error_max_turns":
		// Not a failure of the work: the turn budget ran out and the session
		// can be resumed, which is what needs_input means here.
		result.Phase = "needs_input"
		result.Blocker = "Claude Code reached its turn limit before finishing"
	default:
		result.Phase = "completed"
	}

	// A clarification marker in the final message outranks "completed": the
	// model is asking, not answering.
	if clarification := parseClarification(s.sessionID, final); clarification != nil && result.Phase == "completed" {
		result.Phase = "needs_input"
		result.Clarification = clarification
		result.Blocker = "Claude Code asked a product question"
		if err := s.emitEvent(harness.Event{
			Type:          "needs_input",
			SessionID:     s.sessionID,
			Message:       "Claude Code asked a product question",
			Clarification: clarification,
		}); err != nil {
			return err
		}
	}

	s.result = &result
	if result.Phase != "needs_input" {
		if err := s.settleOpenSubagents(result.Phase == "failed"); err != nil {
			return err
		}
	}
	return s.emitEvent(harness.Event{
		Type:      "result",
		SessionID: s.sessionID,
		Message:   boundedText(redact(final, s.credential)),
		Data:      s.boundedData(raw),
	})
}

func (s *runState) settleOpenSubagents(failed bool) error {
	if len(s.subagents) == 0 {
		return nil
	}
	ids := make([]string, 0, len(s.subagents))
	for id, sub := range s.subagents {
		if sub != nil && !sub.closed {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		sub := s.subagents[id]
		sub.closed = true
		action := harness.SubagentActionCompleted
		if failed {
			action = harness.SubagentActionFailed
		}
		if err := s.emitSubagent(harness.SubagentEvent{
			Action:         action,
			SubagentID:     sub.id,
			ConversationID: sub.conversationID,
			DurationMS:     max(0, time.Since(sub.startedAt).Milliseconds()),
			Inferred:       true,
		}); err != nil {
			return err
		}
	}
	return nil
}

// observeSessionID pins the session identity. A record naming a different
// session than the one we resumed is a protocol violation, not a surprise to
// absorb: it would mean the turn ran against somebody else's conversation.
func (s *runState) observeSessionID(sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	if s.sessionID == "" {
		s.sessionID = sessionID
		return nil
	}
	if s.sessionID != sessionID {
		return fmt.Errorf("a Claude Code event referenced foreign session %q", sessionID)
	}
	return nil
}

func (s *runState) emitEvent(event harness.Event) error {
	if s.emit == nil {
		return nil
	}
	return s.emit(event)
}

// terminalResult returns the parsed result, defaulting the session id.
func (s *runState) terminalResult() harness.Result {
	result := *s.result
	if result.SessionID == "" {
		result.SessionID = s.sessionID
	}
	return result
}

// boundedData forwards the raw record when it is small enough to be useful and
// a size marker when it is not. The credential cannot appear in a record the
// harness produced, but it is redacted anyway — cheap, and the alternative is
// reasoning about every future record type.
func (s *runState) boundedData(raw []byte) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if len(raw) > maxEventData {
		return json.RawMessage(fmt.Sprintf(`{"truncated":true,"bytes":%d}`, len(raw)))
	}
	cleaned := redact(string(raw), s.credential)
	if !json.Valid([]byte(cleaned)) {
		return json.RawMessage(`{"redacted":true}`)
	}
	return json.RawMessage(cleaned)
}

// failed builds a failure Result that still carries the session id, so a caller
// can inspect or resume the conversation that failed.
func failed(state *runState, err error) harness.Result {
	return harness.Result{
		Phase:     "failed",
		SessionID: state.sessionID,
		Blocker:   boundedText(redact(state.credential.redactError(err).Error(), state.credential)),
	}
}

func boundedText(text string) string {
	if len(text) <= maxMessageText {
		return text
	}
	// Cut on a rune boundary so the message stays valid UTF-8.
	cut := maxMessageText
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…[truncated]"
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
