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

package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const maxTrackedSubagents = 256

// SubagentDeltaInterval throttles streamed subagent text updates.
var SubagentDeltaInterval = 250 * time.Millisecond

// Subagent tracks one child subagent session/tool call for normalized progress events.
type Subagent struct {
	ID                    string
	ParentSubagentID      string
	CallID                string
	ConversationID        string
	AliasID               string
	Role                  string
	AgentType             string
	Model                 string
	Prompt                string
	StartedAt             time.Time
	Closed                bool
	EverActive            bool
	ClosedAction          string
	ClosedText            string
	ToolNames             map[string]string
	ToolOutputs           map[string]*strings.Builder
	PendingText           strings.Builder
	PendingDirty          bool
	LastDeltaEmit         time.Time
	ActiveMsgID           string
	MsgSeq                int
	PendingReasoning      strings.Builder
	PendingReasoningDirty bool
	LastReasoningEmit     time.Time
	ActiveReasoningID     string
	ReasoningSeq          int
}

// ToolCallLocation aliases the shared harness file location type.
type ToolCallLocation = harness.ToolLocation

// ToolCallDiff aliases the shared harness file diff summary type.
type ToolCallDiff = harness.ToolDiff

// PlanEntry aliases the shared harness plan entry type.
type PlanEntry = harness.PlanEntry

// ToolCallUpdate holds parsed fields of an ACP tool_call / tool_call_update event.
type ToolCallUpdate struct {
	Kind      string
	ID        string
	Name      string
	ToolKind  string
	Status    string
	RawInput  json.RawMessage
	RawOutput json.RawMessage
	Content   json.RawMessage
	Output    string
	Meta      map[string]any
}

// UsageCounts holds token usage reported over ACP.
type UsageCounts struct {
	InputTokens  int64 `json:"input_tokens,omitempty"`
	OutputTokens int64 `json:"output_tokens,omitempty"`
}

// ContextUsage holds live ACP context window and token usage reported mid-turn.
type ContextUsage struct {
	Used         int64 `json:"used,omitempty"`
	Size         int64 `json:"size,omitempty"`
	InputTokens  int64 `json:"inputTokens,omitempty"`
	OutputTokens int64 `json:"outputTokens,omitempty"`
}

// RunState translates ACP session/update, permission, and elicitation traffic
// into Railgrid's bounded harness.Event stream.
type RunState struct {
	// ShortName identifies the harness in error messages (e.g. "antigravity", "claude", "codex").
	ShortName string
	// DisplayName is used in user-facing messages (e.g. "Antigravity", "Claude Code", "Codex").
	DisplayName string
	// MsgIDPrefix prefixes synthetic message IDs (e.g. "agy", "claude", "codex").
	MsgIDPrefix string
	// HostAuthHint is shown on auth_failure when HostAuth is true.
	HostAuthHint string

	Emit         harness.Emit
	SessionID    string
	AttemptID    string
	Permissions  harness.PermissionAsker
	Elicitations harness.ElicitationAsker
	MCPPolicy    *MCPToolPolicy
	Ctx          context.Context
	Conn         *Conn
	HostAuth     bool
	// PermissionCeiling is the edge's configured maximum permission mode.
	PermissionCeiling string
	// EffectivePermissionMode is the resolved permission mode for the current turn.
	EffectivePermissionMode string
	// PromptActive is true while session/prompt is in flight.
	PromptActive bool
	// Optional callbacks invoked when ACP pushes live session state updates.
	OnConfigOptions     func([]ConfigOption)
	OnAvailableCommands func([]AvailableCommand)
	OnModeChanged       func(string)
	OnSessionTitle      func(string)
	// Secrets holds expanded secret values so text is redacted before chunking
	// or truncation (defense-in-depth alongside RedactingEmit).
	Secrets []string

	// Optional provider hooks for harness-specific subagent correlation.
	OnToolCall       func(s *RunState, tc ToolCallUpdate) (handled bool, err error)
	IsSilentToolCall func(name, toolKind string) bool
	OnChildUpdate    func(s *RunState, sub *Subagent, update json.RawMessage) error

	Text                       strings.Builder
	PendingText                strings.Builder
	MsgSeq                     int
	ActiveMsgID                string
	ReasoningSeq               int
	ActiveReasoningID          string
	Usage                      UsageCounts
	lastSessionTitle           string
	lastContextUsage           ContextUsage
	lastFocus                  string
	HasExplicitFocus           bool
	subagentWaitFocusActive    bool
	explicitFocusSinceSubagent bool
	elicitationSeq             int
	ToolNames                  map[string]string
	ToolOutputs                map[string]*strings.Builder
	toolCalls                  map[string]toolCallSnapshot
	silentTools                map[string]bool
	ManageSubagentInputs       map[string]json.RawMessage
	Subagents                  map[string]*Subagent
	SubagentOrder              []string
	SubagentByConv             map[string]string
	OutputImages               []harness.OutputImage
}

func (s *RunState) shortName() string {
	if s.ShortName != "" {
		return s.ShortName
	}
	return "acp"
}

func (s *RunState) redactText(text string) string {
	if s == nil || len(s.Secrets) == 0 || text == "" {
		return text
	}
	return RedactSecrets(text, s.Secrets)
}

func (s *RunState) displayName() string {
	if s.DisplayName != "" {
		return s.DisplayName
	}
	return "Agent"
}

func (s *RunState) msgPrefix() string {
	if s.MsgIDPrefix != "" {
		return s.MsgIDPrefix
	}
	return "acp"
}

// Handle routes one server-initiated ACP JSON-RPC request or notification.
func (s *RunState) Handle(msg WireMessage) error {
	if msg.Method == "" {
		return nil
	}
	switch msg.Method {
	case "session/request_permission":
		return s.handlePermissionRequest(msg)
	case "elicitation/create", "session/request_input":
		return s.handleClarificationRequest(msg)
	case "session/update":
		return s.HandleSessionUpdate(msg.Params)
	default:
		if HasID(msg.ID) && s.Conn != nil {
			_ = s.Conn.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported by this ACP client", msg.Method))
		}
		return nil
	}
}

// HandleSessionUpdate processes an ACP session/update notification payload.
func (s *RunState) HandleSessionUpdate(raw json.RawMessage) error {
	var params struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil
	}
	if params.SessionID != "" && s.SessionID != "" && params.SessionID != s.SessionID {
		sub, knownChild, err := s.ResolveChildSession(params.SessionID, params.Update)
		if err != nil {
			return err
		}
		if !knownChild {
			return fmt.Errorf("%s ACP update referenced foreign session %q", s.shortName(), params.SessionID)
		}
		if sub == nil {
			return nil
		}
		if s.OnChildUpdate != nil {
			return s.OnChildUpdate(s, sub, params.Update)
		}
		return s.HandleChildSessionUpdate(sub, params.Update)
	}
	if len(params.Update) == 0 {
		return nil
	}
	var base struct {
		SessionUpdate string `json:"sessionUpdate"`
		Type          string `json:"type"`
	}
	if err := json.Unmarshal(params.Update, &base); err != nil {
		return nil
	}
	kind := FirstNonEmpty(base.SessionUpdate, base.Type)
	switch kind {
	case "agent_message_chunk":
		s.recordOutputImages(params.Update)
		text := s.redactText(ExtractUpdateText(params.Update))
		if text == "" || (s.ActiveMsgID == "" && strings.TrimSpace(text) == "") {
			return nil
		}
		s.ActiveReasoningID = ""
		if s.ActiveMsgID == "" {
			s.MsgSeq++
			s.ActiveMsgID = fmt.Sprintf("%s-msg-%d", s.msgPrefix(), s.MsgSeq)
		}
		s.Text.WriteString(text)
		s.PendingText.WriteString(text)
		for len(text) > 0 {
			chunk := text
			if len(chunk) > MaxMessageText {
				cut := MaxMessageText
				for cut > 0 && !utf8.RuneStart(chunk[cut]) {
					cut--
				}
				if cut == 0 {
					cut = len(chunk)
				}
				chunk = chunk[:cut]
			}
			text = text[len(chunk):]
			data, err := json.Marshal(map[string]any{
				"delta":    chunk,
				"itemId":   s.ActiveMsgID,
				"threadId": s.SessionID,
				"turnId":   s.AttemptID,
			})
			if err != nil {
				return err
			}
			if err := s.EmitEvent(harness.Event{
				Type:      "message",
				SessionID: s.SessionID,
				TurnID:    s.AttemptID,
				Message:   chunk,
				Data:      data,
			}); err != nil {
				return err
			}
		}
		return nil
	case "agent_thought_chunk":
		if s.PendingText.Len() > 0 {
			if err := s.FlushCommentary(); err != nil {
				return err
			}
		}
		text := s.redactText(ExtractUpdateText(params.Update))
		if text == "" {
			return nil
		}
		if s.ActiveReasoningID == "" {
			s.ReasoningSeq++
			s.ActiveReasoningID = fmt.Sprintf("%s-reasoning-%d", s.msgPrefix(), s.ReasoningSeq)
		}
		for len(text) > 0 {
			chunk := text
			if len(chunk) > MaxMessageText {
				cut := MaxMessageText
				for cut > 0 && !utf8.RuneStart(chunk[cut]) {
					cut--
				}
				if cut == 0 {
					cut = len(chunk)
				}
				chunk = chunk[:cut]
			}
			text = text[len(chunk):]
			data, err := json.Marshal(map[string]any{
				"type":     "railgrid.reasoning_delta",
				"itemId":   s.ActiveReasoningID,
				"delta":    chunk,
				"threadId": s.SessionID,
				"turnId":   s.AttemptID,
			})
			if err != nil {
				return err
			}
			if err := s.EmitEvent(harness.Event{
				Type:      "progress",
				SessionID: s.SessionID,
				TurnID:    s.AttemptID,
				Data:      BoundedData(data),
			}); err != nil {
				return err
			}
		}
		return nil
	case "tool_call", "tool_call_update":
		return s.handleToolCallUpdate(kind, params.Update)
	case "plan":
		return s.handlePlanUpdate(params.Update)
	case "plan_update":
		return s.handlePlanOperationUpdate(params.Update)
	case "plan_removed":
		return s.handlePlanRemoved(params.Update)
	case "current_mode_update":
		return s.handleModeUpdate(params.Update)
	case "session_info_update":
		return s.handleSessionInfoUpdate(params.Update)
	case "config_option_update":
		return s.handleConfigOptionUpdate(params.Update)
	case "available_commands_update":
		return s.handleAvailableCommandsUpdate(params.Update)
	case "subagent_update":
		return s.handleRFDSubagentUpdate("", params.Update)
	case "state_update":
		return s.handleRootStateUpdate(params.Update)
	case "compaction_update":
		return s.handleCompactionUpdate(params.Update)
	case "usage_update", "token_usage":
		return s.handleUsageUpdate(params.Update)
	default:
		return nil
	}
}

const (
	maxPlanEntries          = 32
	maxPlanEntryRunes       = 200
	maxFocusRunes           = 200
	maxSessionTitleRunes    = 120
	maxRawSessionTitleBytes = 4096
	maxToolLocations        = 8
)

// normalizeBoundedRunes collapses whitespace and truncates s to at most maxRunes
// Unicode code points with a trailing ellipsis.
func normalizeBoundedRunes(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(s), " ")
	if clean == "" || maxRunes <= 0 {
		return ""
	}
	if runes := []rune(clean); len(runes) > maxRunes {
		return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
	}
	return clean
}

// NormalizeSessionTitle drops control and non-graphic format characters (such
// as BiDi overrides), collapses whitespace, and bounds the result to
// maxSessionTitleRunes runes.
func NormalizeSessionTitle(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case unicode.IsControl(r):
			b.WriteByte(' ')
		case unicode.IsGraphic(r) || unicode.IsSpace(r):
			b.WriteRune(r)
		}
	}
	return normalizeBoundedRunes(b.String(), maxSessionTitleRunes)
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := s[:maxBytes]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return strings.TrimSpace(cut)
}

// ExtractRawSessionInfoTitle extracts title from an ACP session_info_update
// payload without truncating to display length so secrets straddling the rune
// cap can still be redacted before normalization.
func ExtractRawSessionInfoTitle(raw json.RawMessage) string {
	var payload struct {
		Title *string `json:"title"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Title == nil {
		return ""
	}
	trimmed := strings.TrimSpace(*payload.Title)
	if trimmed == "" {
		return ""
	}
	return truncateUTF8Bytes(trimmed, maxRawSessionTitleBytes)
}

// EmitSessionTitle redacts, normalizes, and emits a bounded ACP session title
// update as a progress event with an empty Message so it is never treated as
// prose. Deduplication state and OnSessionTitle are updated only after EmitEvent
// succeeds.
func (s *RunState) EmitSessionTitle(title string) error {
	clean := NormalizeSessionTitle(s.redactText(title))
	if clean == "" || clean == s.lastSessionTitle {
		return nil
	}
	data, err := json.Marshal(map[string]any{
		"type":  "railgrid.session_title",
		"title": clean,
	})
	if err != nil {
		return err
	}
	if err := s.EmitEvent(harness.Event{
		Type:      "progress",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      BoundedData(data),
	}); err != nil {
		return err
	}
	s.lastSessionTitle = clean
	if s.OnSessionTitle != nil {
		s.OnSessionTitle(clean)
	}
	return nil
}

func (s *RunState) handleSessionInfoUpdate(raw json.RawMessage) error {
	var payload struct {
		Title *string `json:"title"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Title == nil {
		return nil
	}
	return s.EmitSessionTitle(*payload.Title)
}

// EmitFocus emits a normalized, bounded focus sentence describing what the
// agent is currently working on.
func (s *RunState) EmitFocus(focus string) error {
	clean := normalizeBoundedRunes(s.redactText(focus), maxFocusRunes)
	if clean == "" {
		return nil
	}
	if clean == s.lastFocus {
		return nil
	}
	s.subagentWaitFocusActive = false
	s.lastFocus = clean
	data, err := json.Marshal(map[string]any{
		"type":  "railgrid.focus",
		"focus": clean,
	})
	if err != nil {
		return err
	}
	return s.EmitEvent(harness.Event{
		Type:      "progress",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      BoundedData(data),
	})
}

func (s *RunState) ClearFocus() error {
	if s.lastFocus == "" && !s.subagentWaitFocusActive {
		return nil
	}
	s.subagentWaitFocusActive = false
	s.lastFocus = ""
	data, err := json.Marshal(map[string]any{
		"type":  "railgrid.focus",
		"focus": "",
		"clear": true,
	})
	if err != nil {
		return err
	}
	return s.EmitEvent(harness.Event{
		Type:      "progress",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      BoundedData(data),
	})
}

func (s *RunState) openSubagents() []*Subagent {
	if len(s.SubagentOrder) == 0 || len(s.Subagents) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(s.SubagentOrder))
	var open []*Subagent
	for _, id := range s.SubagentOrder {
		if seen[id] {
			continue
		}
		sub := s.Subagents[id]
		if sub == nil || sub.Closed || sub.ParentSubagentID != "" {
			continue
		}
		seen[id] = true
		if sub.AliasID != "" {
			seen[sub.AliasID] = true
		}
		open = append(open, sub)
	}
	return open
}

func formatWaitingOnSubagentsFocus(open []*Subagent) string {
	switch len(open) {
	case 0:
		return ""
	case 1:
		return "Waiting on " + FirstNonEmpty(open[0].Role, open[0].AgentType, "subagent")
	default:
		roles := make([]string, 0, min(len(open), 3))
		limit := len(open)
		if limit > 3 {
			limit = 2
		}
		for i := 0; i < limit; i++ {
			roles = append(roles, FirstNonEmpty(open[i].Role, open[i].AgentType, "Subagent"))
		}
		label := strings.Join(roles, ", ")
		if len(open) > 3 {
			label += fmt.Sprintf(", +%d more", len(open)-2)
		}
		return fmt.Sprintf("Waiting on %d subagents · %s", len(open), label)
	}
}

func (s *RunState) handleRootStateUpdate(raw json.RawMessage) error {
	var su struct {
		State      json.RawMessage `json:"state"`
		Status     string          `json:"status"`
		StopReason string          `json:"stopReason"`
		Error      json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &su) != nil {
		return nil
	}
	stateName, stopReason, _ := parseRFDSubagentState(su.State, su.Status, su.Error)
	if stopReason == "" {
		stopReason = strings.ToLower(strings.TrimSpace(su.StopReason))
	}
	switch stateName {
	case "running":
		if s.subagentWaitFocusActive {
			return s.ClearFocus()
		}
		return nil
	case "waiting", "waiting_for_subagents", "idle":
		if stateName == "idle" && stopReason != "" {
			return nil
		}
		open := s.openSubagents()
		if len(open) == 0 {
			return nil
		}
		s.ActiveReasoningID = ""
		if s.explicitFocusSinceSubagent {
			return nil
		}
		if err := s.EmitFocus(formatWaitingOnSubagentsFocus(open)); err != nil {
			return err
		}
		s.subagentWaitFocusActive = true
		return nil
	default:
		return nil
	}
}

func (s *RunState) handleCompactionUpdate(raw json.RawMessage) error {
	var payload struct {
		Status string `json:"status"`
		State  string `json:"state"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	state := strings.ToLower(strings.TrimSpace(FirstNonEmpty(payload.Status, payload.State)))
	switch state {
	case "completed", "done", "succeeded", "failed", "error", "cancelled", "canceled":
		return nil
	default:
		return s.EmitFocus("Compacting conversation context…")
	}
}

func (s *RunState) handleUsageUpdate(raw json.RawMessage) error {
	s.recordUsageRaw(raw)
	var payload struct {
		Used             int64 `json:"used"`
		Size             int64 `json:"size"`
		ContextUsed      int64 `json:"contextUsed"`
		ContextSize      int64 `json:"contextSize"`
		ContextUsedSnake int64 `json:"context_used"`
		ContextSizeSnake int64 `json:"context_size"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	used := max(payload.Used, payload.ContextUsed, payload.ContextUsedSnake)
	size := max(payload.Size, payload.ContextSize, payload.ContextSizeSnake)
	if used == 0 && size == 0 {
		return nil
	}
	cu := ContextUsage{
		Used:         used,
		Size:         size,
		InputTokens:  s.Usage.InputTokens,
		OutputTokens: s.Usage.OutputTokens,
	}
	if cu == s.lastContextUsage {
		return nil
	}
	s.lastContextUsage = cu
	data, err := json.Marshal(map[string]any{
		"type":         "railgrid.context_usage",
		"used":         cu.Used,
		"size":         cu.Size,
		"inputTokens":  cu.InputTokens,
		"outputTokens": cu.OutputTokens,
	})
	if err != nil {
		return err
	}
	return s.EmitEvent(harness.Event{
		Type:      "progress",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      BoundedData(data),
	})
}

func (s *RunState) handlePlanUpdate(raw json.RawMessage) error {
	type rawPlanEntry struct {
		Content  string `json:"content"`
		Status   string `json:"status"`
		Priority string `json:"priority"`
	}
	var payload struct {
		Entries *[]rawPlanEntry `json:"entries"`
		Steps   *[]rawPlanEntry `json:"steps"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	if payload.Entries == nil && payload.Steps == nil {
		return nil
	}
	var rawEntries []rawPlanEntry
	if payload.Entries != nil {
		rawEntries = *payload.Entries
	}
	if len(rawEntries) == 0 && payload.Steps != nil {
		rawEntries = *payload.Steps
	}
	entries := make([]PlanEntry, 0, min(len(rawEntries), maxPlanEntries))
	for _, entry := range rawEntries {
		if len(entries) >= maxPlanEntries {
			break
		}
		content := normalizeBoundedRunes(s.redactText(entry.Content), maxPlanEntryRunes)
		if content == "" {
			continue
		}
		status := "pending"
		switch strings.ToLower(strings.TrimSpace(entry.Status)) {
		case "in_progress", "inprogress", "running", "active":
			status = "in_progress"
		case "completed", "done", "succeeded":
			status = "completed"
		}
		priority := strings.ToLower(strings.TrimSpace(entry.Priority))
		switch priority {
		case "high", "medium", "low":
		default:
			priority = ""
		}
		entries = append(entries, PlanEntry{
			Content:  content,
			Status:   status,
			Priority: priority,
		})
	}
	// Emit explicit empty plans too so callers clear the previous plan.
	data, err := json.Marshal(map[string]any{
		"type":    "railgrid.plan",
		"entries": entries,
	})
	if err != nil {
		return err
	}
	if err := s.EmitEvent(harness.Event{
		Type:      "progress",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      BoundedData(data),
	}); err != nil {
		return err
	}
	if !s.HasExplicitFocus {
		for _, entry := range entries {
			if entry.Status == "in_progress" && entry.Content != "" {
				return s.EmitFocus(entry.Content)
			}
		}
	}
	return nil
}

const (
	maxPlanIDRunes    = 128
	maxPlanTitleRunes = 160
	maxPlanPathRunes  = 512
	maxPlanBodyBytes  = 48 << 10
)

type rawPlanEntry struct {
	Content  string `json:"content"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
}

func normalizePlanEntries(rawEntries []rawPlanEntry, redact func(string) string) []PlanEntry {
	entries := make([]PlanEntry, 0, min(len(rawEntries), maxPlanEntries))
	for _, entry := range rawEntries {
		if len(entries) >= maxPlanEntries {
			break
		}
		content := normalizeBoundedRunes(redact(entry.Content), maxPlanEntryRunes)
		if content == "" {
			continue
		}
		status := "pending"
		switch strings.ToLower(strings.TrimSpace(entry.Status)) {
		case "in_progress", "inprogress", "running", "active":
			status = "in_progress"
		case "completed", "done", "succeeded":
			status = "completed"
		}
		priority := strings.ToLower(strings.TrimSpace(entry.Priority))
		switch priority {
		case "high", "medium", "low":
		default:
			priority = ""
		}
		entries = append(entries, PlanEntry{
			Content:  content,
			Status:   status,
			Priority: priority,
		})
	}
	return entries
}

func (s *RunState) handlePlanOperationUpdate(raw json.RawMessage) error {
	var payload struct {
		PlanID   string          `json:"planId"`
		ID       string          `json:"id"`
		Title    string          `json:"title"`
		Type     string          `json:"type"`
		PlanType string          `json:"planType"`
		Entries  *[]rawPlanEntry `json:"entries"`
		Items    *[]rawPlanEntry `json:"items"`
		Content  string          `json:"content"`
		Markdown string          `json:"markdown"`
		Text     string          `json:"text"`
		Path     string          `json:"path"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	planID := truncateRunes(s.redactText(FirstNonEmpty(payload.PlanID, payload.ID)), maxPlanIDRunes)
	title := truncateRunes(s.redactText(payload.Title), maxPlanTitleRunes)
	planPath := truncateRunes(s.redactText(payload.Path), maxPlanPathRunes)
	rawBody := FirstNonEmpty(payload.Content, payload.Markdown, payload.Text)
	rawType := strings.ToLower(strings.TrimSpace(FirstNonEmpty(payload.PlanType, payload.Type)))

	var rawEntries []rawPlanEntry
	hasEntries := false
	if payload.Entries != nil {
		rawEntries = *payload.Entries
		hasEntries = true
	} else if payload.Items != nil {
		rawEntries = *payload.Items
		hasEntries = true
	}

	planType := rawType
	if planType != "markdown" && planType != "items" {
		if rawBody != "" && !hasEntries {
			planType = "markdown"
		} else {
			planType = "items"
		}
	}

	if planType == "markdown" {
		body := harness.TruncateUTF8(s.redactText(rawBody), maxPlanBodyBytes, "\n\n…[truncated]")
		if strings.TrimSpace(body) == "" {
			return nil
		}
		build := func(content string) ([]byte, error) {
			msg := map[string]any{
				"type":     "railgrid.plan",
				"planType": "markdown",
				"content":  content,
			}
			if planID != "" {
				msg["planId"] = planID
			}
			if title != "" {
				msg["title"] = title
			}
			if planPath != "" {
				msg["path"] = planPath
			}
			return json.Marshal(msg)
		}
		data, err := build(body)
		if err != nil {
			return err
		}
		if len(data) > MaxEventData {
			budget := maxPlanBodyBytes / 2
			for len(data) > MaxEventData && budget >= 256 {
				body = harness.TruncateUTF8(body, budget, "\n\n…[truncated]")
				data, err = build(body)
				if err != nil {
					return err
				}
				budget /= 2
			}
		}
		return s.EmitEvent(harness.Event{
			Type:      "progress",
			SessionID: s.SessionID,
			TurnID:    s.AttemptID,
			Data:      BoundedData(data),
		})
	}

	if !hasEntries {
		return nil
	}
	entries := normalizePlanEntries(rawEntries, s.redactText)
	msg := map[string]any{
		"type":     "railgrid.plan",
		"planType": "items",
		"entries":  entries,
	}
	if planID != "" {
		msg["planId"] = planID
	}
	if title != "" {
		msg["title"] = title
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if err := s.EmitEvent(harness.Event{
		Type:      "progress",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      BoundedData(data),
	}); err != nil {
		return err
	}
	if !s.HasExplicitFocus {
		for _, entry := range entries {
			if entry.Status == "in_progress" && entry.Content != "" {
				return s.EmitFocus(entry.Content)
			}
		}
	}
	return nil
}

func (s *RunState) handlePlanRemoved(raw json.RawMessage) error {
	var payload struct {
		PlanID string `json:"planId"`
		ID     string `json:"id"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	planID := truncateRunes(s.redactText(FirstNonEmpty(payload.PlanID, payload.ID)), maxPlanIDRunes)
	msg := map[string]any{
		"type": "railgrid.plan_removed",
	}
	if planID != "" {
		msg["planId"] = planID
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return s.EmitEvent(harness.Event{
		Type:      "progress",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      BoundedData(data),
	})
}

func (s *RunState) handleModeUpdate(raw json.RawMessage) error {
	var payload struct {
		CurrentModeID string `json:"currentModeId"`
		ModeID        string `json:"modeId"`
		Mode          string `json:"mode"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	rawMode := strings.TrimSpace(FirstNonEmpty(payload.CurrentModeID, payload.ModeID, payload.Mode))
	if rawMode == "" {
		return nil
	}
	if s.OnModeChanged != nil {
		s.OnModeChanged(rawMode)
	}
	mode := truncateRunes(s.redactText(rawMode), 80)
	if mode == "" {
		return nil
	}
	payloadMap := map[string]any{
		"type": "railgrid.mode",
		"mode": mode,
	}
	if s.PromptActive {
		payloadMap["inPrompt"] = true
	}
	data, err := json.Marshal(payloadMap)
	if err != nil {
		return err
	}
	return s.EmitEvent(harness.Event{
		Type:      "progress",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      BoundedData(data),
	})
}

func (s *RunState) redactConfigOptions(opts []ConfigOption) []ConfigOption {
	if len(opts) == 0 {
		return opts
	}
	out := make([]ConfigOption, len(opts))
	for i, o := range opts {
		var vals []ConfigOptionEntry
		if len(o.Options) > 0 {
			vals = make([]ConfigOptionEntry, len(o.Options))
			for j, v := range o.Options {
				vals[j] = ConfigOptionEntry{
					Value:       truncateRunes(s.redactText(v.Value), 120),
					Name:        truncateRunes(s.redactText(v.Name), 160),
					Description: truncateRunes(s.redactText(v.Description), 240),
				}
			}
		}
		out[i] = ConfigOption{
			ID:           truncateRunes(s.redactText(o.ID), 80),
			Name:         truncateRunes(s.redactText(o.Name), 120),
			Category:     truncateRunes(s.redactText(o.Category), 80),
			Type:         truncateRunes(s.redactText(o.Type), 40),
			CurrentValue: truncateRunes(s.redactText(o.CurrentValue), 120),
			Options:      vals,
		}
	}
	return out
}

func (s *RunState) redactAvailableCommands(cmds []AvailableCommand) []AvailableCommand {
	if cmds == nil {
		return nil
	}
	out := make([]AvailableCommand, len(cmds))
	for i, c := range cmds {
		out[i] = AvailableCommand{
			Name:        truncateRunes(s.redactText(c.Name), 80),
			Description: truncateRunes(s.redactText(c.Description), 200),
			InputHint:   truncateRunes(s.redactText(c.InputHint), 120),
		}
	}
	return out
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max-1])) + "…"
}

func (s *RunState) handleConfigOptionUpdate(raw json.RawMessage) error {
	rawOpts := ExtractConfigOptions(raw)
	if len(rawOpts) == 0 {
		return nil
	}
	if s.OnConfigOptions != nil {
		s.OnConfigOptions(rawOpts)
	}
	_ = s.EmitConfigOptions(rawOpts)
	if rawModeOpt, ok := FindConfigOption(rawOpts, "mode", "mode"); ok {
		rawMode := strings.TrimSpace(rawModeOpt.CurrentValue)
		if rawMode != "" {
			if s.OnModeChanged != nil {
				s.OnModeChanged(rawMode)
			}
			mode := truncateRunes(s.redactText(rawMode), 80)
			if mode == "" {
				return nil
			}
			payload := map[string]any{
				"type": "railgrid.mode",
				"mode": mode,
			}
			if s.PromptActive {
				payload["inPrompt"] = true
			}
			data, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			return s.EmitEvent(harness.Event{
				Type:      "progress",
				SessionID: s.SessionID,
				TurnID:    s.AttemptID,
				Data:      BoundedData(data),
			})
		}
	}
	return nil
}

// EmitConfigOptions forwards ACP session config options as a bounded progress event.
func (s *RunState) EmitConfigOptions(opts []ConfigOption) error {
	opts = FilterConfigOptions(opts, s.PermissionCeiling)
	if len(opts) == 0 {
		return nil
	}
	const maxOpts = 16
	if len(opts) > maxOpts {
		opts = opts[:maxOpts]
	}
	opts = s.redactConfigOptions(opts)
	payload := map[string]any{
		"type":    "railgrid.config_options",
		"options": opts,
	}
	if s.PromptActive {
		payload["inPrompt"] = true
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return s.EmitEvent(harness.Event{
		Type:      "progress",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      data,
	})
}

func (s *RunState) handleAvailableCommandsUpdate(raw json.RawMessage) error {
	extracted, present := ExtractAvailableCommandsPresent(raw)
	if !present {
		return nil
	}
	cmds := s.redactAvailableCommands(extracted)
	if cmds == nil {
		cmds = []AvailableCommand{}
	}
	if s.OnAvailableCommands != nil {
		s.OnAvailableCommands(cmds)
	}
	return s.EmitAvailableCommands(cmds)
}

// EmitAvailableCommands forwards ACP slash commands as a bounded progress event.
func (s *RunState) EmitAvailableCommands(cmds []AvailableCommand) error {
	if cmds == nil {
		return nil
	}
	const maxCmds = 32
	if len(cmds) > maxCmds {
		cmds = cmds[:maxCmds]
	}
	cmds = s.redactAvailableCommands(cmds)
	data, err := json.Marshal(map[string]any{
		"type":     "railgrid.available_commands",
		"commands": cmds,
	})
	if err != nil {
		return err
	}
	return s.EmitEvent(harness.Event{
		Type:      "progress",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      data,
	})
}

// FlushCommentary emits any buffered assistant prose as a completed commentary item.
func (s *RunState) FlushCommentary() error {
	s.ActiveReasoningID = ""
	text := strings.TrimSpace(s.PendingText.String())
	if text == "" {
		s.PendingText.Reset()
		s.ActiveMsgID = ""
		return nil
	}
	id := s.ActiveMsgID
	if id == "" {
		s.MsgSeq++
		id = fmt.Sprintf("%s-msg-%d", s.msgPrefix(), s.MsgSeq)
	}
	s.PendingText.Reset()
	s.ActiveMsgID = ""
	payload, err := json.Marshal(map[string]any{
		"_railgridEvent": "item/completed",
		"item": map[string]any{
			"id":     id,
			"type":   "agentMessage",
			"phase":  "commentary",
			"status": "completed",
			"text":   BoundedText(s.redactText(text)),
		},
	})
	if err != nil {
		return err
	}
	return s.EmitEvent(harness.Event{
		Type:      "message",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      BoundedData(payload),
	})
}

type toolCallSnapshot struct {
	Name      string
	Kind      string
	Title     string
	RawInput  json.RawMessage
	Meta      map[string]any
	Locations []ToolCallLocation
	Diffs     []ToolCallDiff
}

func isPlatformUpdateFocusToken(raw string) bool {
	n := strings.ToLower(strings.TrimSpace(raw))
	for _, prefix := range []string{"run ", "mcp tool "} {
		n = strings.TrimSpace(strings.TrimPrefix(n, prefix))
	}
	return n == "mcp__platform__update_focus" ||
		n == "mcp:platform:update_focus" ||
		n == "platform:update_focus" ||
		n == "platform: update_focus" ||
		n == "platform__update_focus"
}

func isMetaUpdateFocusToken(raw string) bool {
	n := strings.ToLower(strings.TrimSpace(raw))
	for _, prefix := range []string{"run ", "mcp tool "} {
		n = strings.TrimSpace(strings.TrimPrefix(n, prefix))
	}
	return n == "update_focus" ||
		strings.HasSuffix(n, ":update_focus") ||
		strings.HasSuffix(n, ": update_focus") ||
		strings.HasSuffix(n, ".update_focus") ||
		strings.HasSuffix(n, "__update_focus")
}

func classifyUpdateFocusCall(kind, name, title string, meta map[string]any, rawInput json.RawMessage) (isFocus bool, isPlatformMCP bool) {
	if server, mcpTool, ok := extractMCPToolIdentity(kind, FirstNonEmpty(title, name), meta, rawInput); ok && strings.EqualFold(mcpTool, "update_focus") {
		return true, strings.EqualFold(server, "platform")
	}
	if isPlatformUpdateFocusToken(name) || isPlatformUpdateFocusToken(title) || isPlatformUpdateFocusToken(kind) {
		return true, true
	}
	if isMetaUpdateFocusToken(name) || isMetaUpdateFocusToken(title) || isMetaUpdateFocusToken(kind) {
		return true, false
	}
	return false, false
}

func extractFocusFromRawInput(rawInput json.RawMessage) string {
	cur := bytes.TrimSpace(rawInput)
	for depth := 0; depth < 3 && len(cur) > 0 && !bytes.Equal(cur, []byte("null")); depth++ {
		var obj map[string]any
		if json.Unmarshal(cur, &obj) != nil || obj == nil {
			return ""
		}
		for _, k := range []string{"focus", "Focus"} {
			if v, ok := obj[k].(string); ok {
				if trimmed := strings.Join(strings.Fields(v), " "); trimmed != "" {
					return trimmed
				}
			}
		}
		var nested any
		if v, ok := obj["Arguments"]; ok {
			nested = v
		} else if v, ok := obj["arguments"]; ok {
			nested = v
		} else {
			return ""
		}
		switch v := nested.(type) {
		case string:
			cur = bytes.TrimSpace([]byte(v))
		default:
			encoded, err := json.Marshal(v)
			if err != nil {
				return ""
			}
			cur = bytes.TrimSpace(encoded)
		}
	}
	return ""
}

func isGenericShellTitle(title string) bool {
	switch strings.ToLower(strings.TrimSpace(title)) {
	case "bash", "shell", "sh", "exec_command", "command_execution", "run_command":
		return true
	default:
		return false
	}
}

func (s *RunState) handleToolCallUpdate(kind string, raw json.RawMessage) error {
	var tc struct {
		ToolCallID string             `json:"toolCallId"`
		Name       string             `json:"name"`
		Title      string             `json:"title"`
		Kind       string             `json:"kind"`
		Status     string             `json:"status"`
		Locations  []ToolCallLocation `json:"locations"`
		RawInput   json.RawMessage    `json:"rawInput"`
		Args       json.RawMessage    `json:"args"`
		RawOutput  json.RawMessage    `json:"rawOutput"`
		Content    json.RawMessage    `json:"content"`
		Meta       map[string]any     `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &tc); err != nil {
		return nil
	}
	if isJSONEmptyOrNull(tc.RawInput) && !isJSONEmptyOrNull(tc.Args) {
		tc.RawInput = tc.Args
	}
	id := strings.TrimSpace(tc.ToolCallID)
	if id == "" {
		return nil
	}
	if s.ToolNames == nil {
		s.ToolNames = map[string]string{}
	}
	if s.ToolOutputs == nil {
		s.ToolOutputs = map[string]*strings.Builder{}
	}
	if s.toolCalls == nil {
		s.toolCalls = map[string]toolCallSnapshot{}
	}
	if s.silentTools == nil {
		s.silentTools = map[string]bool{}
	}
	snap := s.toolCalls[id]
	if n := strings.TrimSpace(tc.Name); n != "" {
		snap.Name = n
	}
	if k := strings.ToLower(strings.TrimSpace(tc.Kind)); k != "" {
		snap.Kind = k
	}
	if t := strings.TrimSpace(tc.Title); t != "" {
		snap.Title = t
	}
	if !isJSONEmptyOrNull(tc.RawInput) {
		snap.RawInput = append(json.RawMessage(nil), tc.RawInput...)
	}
	if len(tc.Meta) > 0 {
		copied := make(map[string]any, len(tc.Meta))
		for k, v := range tc.Meta {
			copied[k] = v
		}
		snap.Meta = copied
	}
	if len(tc.Locations) > 0 {
		locs := make([]ToolCallLocation, 0, min(len(tc.Locations), maxToolLocations))
		for _, loc := range tc.Locations {
			if len(locs) >= maxToolLocations {
				break
			}
			p := strings.TrimSpace(s.redactText(loc.Path))
			if p == "" {
				continue
			}
			var line *int
			if loc.Line != nil && *loc.Line > 0 {
				v := *loc.Line
				line = &v
			}
			locs = append(locs, ToolCallLocation{Path: p, Line: line})
		}
		if len(locs) > 0 {
			snap.Locations = locs
		}
	}
	if diffs := s.extractContentDiffs(tc.Content); len(diffs) > 0 {
		snap.Diffs = harness.MergeToolDiffs(snap.Diffs, diffs)
	}
	if diffs := s.extractContentDiffs(tc.RawOutput); len(diffs) > 0 {
		snap.Diffs = harness.MergeToolDiffs(snap.Diffs, diffs)
	}
	s.toolCalls[id] = snap
	_, known := s.ToolNames[id]
	previouslySilent := s.silentTools[id]
	candidateName := FirstNonEmpty(tc.Name, snap.Name, tc.Title, snap.Title, s.ToolNames[id], tc.Kind)
	effectiveKind := FirstNonEmpty(tc.Kind, snap.Kind)
	isFocusMeta, isPlatformMCPFocus := classifyUpdateFocusCall(effectiveKind, candidateName, snap.Title, snap.Meta, snap.RawInput)
	silent := previouslySilent || isFocusMeta || (s.IsSilentToolCall != nil && s.IsSilentToolCall(candidateName, effectiveKind))
	if silent {
		s.silentTools[id] = true
	}
	if !silent && (kind == "tool_call" || !known) {
		s.ActiveReasoningID = ""
		if err := s.FlushCommentary(); err != nil {
			return err
		}
	}
	name := normalizeToolName(s.redactText(FirstNonEmpty(tc.Title, tc.Name, snap.Name, s.ToolNames[id], tc.Kind, "tool")))
	if tc.Title != "" || tc.Name != "" || (tc.Kind != "" && s.ToolNames[id] == "") {
		s.ToolNames[id] = name
	} else if !known {
		s.ToolNames[id] = ""
	}
	displayTitle := ""
	if snap.Title != "" {
		displayTitle = normalizeToolName(s.redactText(snap.Title))
	}
	if summary := s.redactText(rawInputSummary(snap.RawInput)); summary != "" {
		cmd := s.redactText(rawInputCommand(snap.RawInput))
		titleTrim := strings.TrimSpace(displayTitle)
		matchesCmd := cmd != "" && titleTrim == strings.TrimSpace(cmd)
		if displayTitle == "" || matchesCmd || (snap.Kind == "execute" && isGenericShellTitle(titleTrim)) {
			displayTitle = normalizeToolName(summary)
		}
	}
	status := strings.ToLower(strings.TrimSpace(tc.Status))
	if status == "" {
		status = "in_progress"
	}
	if delta, ok := extractMetaToolOutputDelta(tc.Meta); ok {
		appendToolOutput(&s.ToolOutputs, id, s.redactText(delta))
	}
	s.recordOutputImages(tc.Content)
	s.recordOutputImages(tc.RawOutput)
	output := s.extractToolOutput(tc.RawOutput, tc.Content)
	if isNonTerminalToolStatus(status) && isJSONEmptyOrNull(tc.RawOutput) && output != "" {
		if desc := s.redactText(rawInputDescription(tc.RawInput)); desc != "" && strings.TrimSpace(output) == desc {
			output = ""
		}
	}
	if isNonTerminalToolStatus(status) && output == "" {
		if buf := s.ToolOutputs[id]; buf != nil && buf.Len() > 0 {
			output = BoundedText(buf.String())
		}
	}
	var exitCode *int64
	if isTerminalToolStatus(status) {
		exitCode = extractMetaExitCode(tc.Meta, tc.RawOutput)
		if buf := s.ToolOutputs[id]; buf != nil && buf.Len() > 0 {
			if output == "" || isSyntheticExitCodeOutput(output, tc.Meta, tc.RawOutput) {
				output = BoundedText(buf.String())
			}
		}
		delete(s.ToolOutputs, id)
		delete(s.toolCalls, id)
		delete(s.silentTools, id)
	}
	if isFocusMeta {
		s.HasExplicitFocus = true
		s.explicitFocusSinceSubagent = true
		s.subagentWaitFocusActive = false
		if isPlatformMCPFocus {
			s.lastFocus = ""
			return nil
		}
		effectiveRawInput := tc.RawInput
		if isJSONEmptyOrNull(effectiveRawInput) && !isJSONEmptyOrNull(snap.RawInput) {
			effectiveRawInput = snap.RawInput
		}
		if focus := extractFocusFromRawInput(effectiveRawInput); focus != "" {
			return s.EmitFocus(focus)
		}
		return nil
	}
	if s.OnToolCall != nil {
		rawInput := tc.RawInput
		if isJSONEmptyOrNull(rawInput) && !isJSONEmptyOrNull(snap.RawInput) {
			rawInput = snap.RawInput
		}
		effectiveName := FirstNonEmpty(name, snap.Name)
		handled, err := s.OnToolCall(s, ToolCallUpdate{
			Kind:      kind,
			ID:        id,
			Name:      effectiveName,
			ToolKind:  effectiveKind,
			Status:    status,
			RawInput:  rawInput,
			RawOutput: tc.RawOutput,
			Content:   tc.Content,
			Output:    output,
			Meta:      tc.Meta,
		})
		if err != nil || handled || previouslySilent {
			return err
		}
	} else if previouslySilent {
		return nil
	}
	item := map[string]any{
		"id":     id,
		"type":   "tool_call",
		"name":   name,
		"status": status,
	}
	if displayTitle != "" {
		item["title"] = displayTitle
	}
	if snap.Kind != "" {
		item["kind"] = snap.Kind
	}
	if len(snap.Locations) > 0 {
		item["locations"] = snap.Locations
	}
	if len(snap.Diffs) > 0 {
		item["diffs"] = snap.Diffs
	}
	if exitCode != nil {
		item["exitCode"] = *exitCode
	}
	if len(bytes.TrimSpace(tc.RawInput)) > 0 && string(bytes.TrimSpace(tc.RawInput)) != "null" {
		item["command"] = BoundedText(s.redactText(strings.TrimSpace(string(tc.RawInput))))
	}
	if output != "" {
		item["output"] = output
	}
	data, err := json.Marshal(map[string]any{"item": item})
	if err != nil {
		return err
	}
	return s.EmitEvent(harness.Event{
		Type:      "tool_use",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Message:   name,
		Data:      BoundedData(data),
	})
}

// IsKnownChildSession reports whether sessionID belongs to a registered child
// subagent session for this run.
func (s *RunState) IsKnownChildSession(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	if s.SubagentByConv != nil && s.SubagentByConv[sessionID] != "" {
		return true
	}
	return s.Subagents != nil && s.Subagents[sessionID] != nil
}

func parseRFDError(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		return strings.TrimSpace(asString)
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(trimmed, &obj) == nil {
		return strings.TrimSpace(obj.Message)
	}
	return ""
}

func parseRFDSubagentState(rawState json.RawMessage, status string, rawErr json.RawMessage) (stateName, stopReason, errMsg string) {
	trimmed := bytes.TrimSpace(rawState)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var asString string
		if json.Unmarshal(trimmed, &asString) == nil {
			stateName = asString
		} else {
			var obj struct {
				State      string          `json:"state"`
				StopReason string          `json:"stopReason"`
				Error      json.RawMessage `json:"error"`
			}
			if json.Unmarshal(trimmed, &obj) == nil {
				stateName = obj.State
				stopReason = obj.StopReason
				errMsg = parseRFDError(obj.Error)
			}
		}
	}
	stateName = strings.ToLower(FirstNonEmpty(stateName, status))
	stopReason = strings.ToLower(strings.TrimSpace(stopReason))
	if errMsg == "" {
		errMsg = parseRFDError(rawErr)
	}
	return stateName, stopReason, errMsg
}

func (s *RunState) applySubagentState(sub *Subagent, isNew bool, stateName, stopReason, text, errMsg string) error {
	if sub == nil || sub.Closed {
		return nil
	}
	switch stateName {
	case "running", "requires_action":
		sub.EverActive = true
	case "completed", "done", "succeeded":
		return s.CloseSubagentWithLinked(sub, harness.SubagentActionCompleted, FirstNonEmpty(text, strings.TrimSpace(sub.PendingText.String())), false)
	case "failed", "error":
		return s.CloseSubagentWithLinked(sub, harness.SubagentActionFailed, FirstNonEmpty(errMsg, text, "Subagent failed"), false)
	case "cancelled", "canceled", "stopped":
		return s.CloseSubagentWithLinked(sub, harness.SubagentActionCancelled, "", false)
	case "idle":
		switch stopReason {
		case "cancelled", "canceled":
			return s.CloseSubagentWithLinked(sub, harness.SubagentActionCancelled, "", false)
		case "error", "refusal", "failed":
			return s.CloseSubagentWithLinked(sub, harness.SubagentActionFailed, FirstNonEmpty(errMsg, text, "Subagent failed"), false)
		case "end_turn", "completed", "max_tokens", "stop_sequence":
			return s.CloseSubagentWithLinked(sub, harness.SubagentActionCompleted, FirstNonEmpty(text, strings.TrimSpace(sub.PendingText.String())), false)
		case "":
			if !isNew && sub.EverActive {
				return s.CloseSubagentWithLinked(sub, harness.SubagentActionCompleted, FirstNonEmpty(text, strings.TrimSpace(sub.PendingText.String())), false)
			}
		}
	}
	return nil
}

func (s *RunState) handleRFDSubagentUpdate(defaultParentSubID string, raw json.RawMessage) error {
	var u struct {
		SessionID       string          `json:"sessionId"`
		ParentSessionID string          `json:"parentSessionId"`
		Role            string          `json:"role"`
		Title           string          `json:"title"`
		Description     string          `json:"description"`
		AgentType       string          `json:"agentType"`
		State           json.RawMessage `json:"state"`
		Status          string          `json:"status"`
		Text            string          `json:"text"`
		Error           json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &u) != nil || strings.TrimSpace(u.SessionID) == "" {
		return nil
	}
	childID := strings.TrimSpace(u.SessionID)
	lookupID := childID
	if s.SubagentByConv != nil && s.SubagentByConv[childID] != "" {
		lookupID = s.SubagentByConv[childID]
	}
	isNew := s.Subagents == nil || s.Subagents[lookupID] == nil
	sub := s.EnsureSubagent(lookupID)
	if sub == nil {
		return nil
	}
	sub.ConversationID = childID
	if s.SubagentByConv == nil {
		s.SubagentByConv = map[string]string{}
	}
	s.SubagentByConv[childID] = sub.ID
	if parent := strings.TrimSpace(u.ParentSessionID); parent != "" && parent != s.SessionID {
		mapped := parent
		if s.SubagentByConv[parent] != "" {
			mapped = s.SubagentByConv[parent]
		}
		if mapped != sub.ID {
			sub.ParentSubagentID = mapped
		}
	} else if defaultParentSubID != "" && defaultParentSubID != sub.ID && sub.ParentSubagentID == "" {
		sub.ParentSubagentID = defaultParentSubID
	}
	role := FirstNonEmpty(u.Role, u.Title, u.AgentType)
	if role == "" {
		if sub.Role != "" && sub.Role != "Subagent" {
			role = sub.Role
		} else {
			role = FirstNonEmpty(u.Description, "Subagent")
		}
	}
	agentType := FirstNonEmpty(u.AgentType, u.Description, sub.AgentType)
	metaChanged := sub.Role != role || sub.AgentType != agentType
	sub.Role = role
	sub.AgentType = agentType
	if isNew {
		if err := s.EmitSubagentEvent(harness.SubagentEvent{
			Action:           harness.SubagentActionStarted,
			SubagentID:       sub.ID,
			ParentSubagentID: sub.ParentSubagentID,
			ConversationID:   childID,
			Role:             sub.Role,
			AgentType:        sub.AgentType,
		}); err != nil {
			return err
		}
	} else if metaChanged && !sub.Closed {
		if err := s.EmitSubagentEvent(harness.SubagentEvent{
			Action:           harness.SubagentActionUpdated,
			SubagentID:       sub.ID,
			ParentSubagentID: sub.ParentSubagentID,
			ConversationID:   childID,
			Role:             sub.Role,
			AgentType:        sub.AgentType,
		}); err != nil {
			return err
		}
	}
	stateName, stopReason, errMsg := parseRFDSubagentState(u.State, u.Status, u.Error)
	return s.applySubagentState(sub, isNew, stateName, stopReason, u.Text, errMsg)
}

// EnsureSubagent returns or creates a tracked subagent entry up to maxTrackedSubagents.
func (s *RunState) EnsureSubagent(id string) *Subagent {
	if s.Subagents == nil {
		s.Subagents = map[string]*Subagent{}
	}
	if sub := s.Subagents[id]; sub != nil {
		return sub
	}
	if len(s.Subagents) >= maxTrackedSubagents {
		return nil
	}
	sub := &Subagent{
		ID:        id,
		StartedAt: time.Now(),
	}
	s.Subagents[id] = sub
	s.SubagentOrder = append(s.SubagentOrder, id)
	return sub
}

// EmitSubagentEvent emits a normalized bounded harness.SubagentEvent.
func (s *RunState) EmitSubagentEvent(ev harness.SubagentEvent) error {
	switch ev.Action {
	case harness.SubagentActionStarted, harness.SubagentActionCompleted, harness.SubagentActionFailed, harness.SubagentActionCancelled:
		s.explicitFocusSinceSubagent = false
	}
	ev.Role = s.redactText(ev.Role)
	ev.AgentType = s.redactText(ev.AgentType)
	ev.Model = s.redactText(ev.Model)
	ev.Prompt = s.redactText(ev.Prompt)
	ev.Text = s.redactText(ev.Text)
	if ev.Tool != nil {
		tc := *ev.Tool
		tc.Name = s.redactText(tc.Name)
		tc.Args = s.redactText(tc.Args)
		tc.Result = s.redactText(tc.Result)
		ev.Tool = &tc
	}
	data, err := harness.MarshalSubagentEvent(ev, MaxEventData)
	if err != nil {
		return err
	}
	return s.EmitEvent(harness.Event{
		Type:      "subagent_progress",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Data:      data,
	})
}

// FlushSubagentMessage emits any buffered delta text for a subagent.
func (s *RunState) FlushSubagentMessage(sub *Subagent) error {
	if sub == nil || !sub.PendingDirty || sub.ActiveMsgID == "" || sub.PendingText.Len() == 0 {
		if sub != nil {
			sub.PendingDirty = false
		}
		return nil
	}
	text := BoundedText(sub.PendingText.String())
	sub.PendingDirty = false
	sub.LastDeltaEmit = time.Now()
	return s.EmitSubagentEvent(harness.SubagentEvent{
		Action:     harness.SubagentActionMessage,
		SubagentID: sub.ID,
		MessageID:  sub.ActiveMsgID,
		Phase:      "commentary",
		Text:       text,
	})
}

// FlushSubagentReasoning emits any buffered reasoning text for a subagent.
func (s *RunState) FlushSubagentReasoning(sub *Subagent) error {
	if sub == nil || !sub.PendingReasoningDirty || sub.ActiveReasoningID == "" || sub.PendingReasoning.Len() == 0 {
		if sub != nil {
			sub.PendingReasoningDirty = false
		}
		return nil
	}
	text := BoundedText(sub.PendingReasoning.String())
	sub.PendingReasoningDirty = false
	sub.LastReasoningEmit = time.Now()
	return s.EmitSubagentEvent(harness.SubagentEvent{
		Action:     harness.SubagentActionReasoning,
		SubagentID: sub.ID,
		MessageID:  sub.ActiveReasoningID,
		Text:       text,
	})
}

// CloseSubagentWithLinked settles a subagent and any aliased subagent entry.
func (s *RunState) CloseSubagentWithLinked(sub *Subagent, action, text string, inferred bool) error {
	if sub == nil || sub.Closed {
		return nil
	}
	text = s.redactText(text)
	if err := s.FlushSubagentReasoning(sub); err != nil {
		return err
	}
	sub.PendingReasoningDirty = false
	sub.LastReasoningEmit = time.Time{}
	if err := s.FlushSubagentMessage(sub); err != nil {
		return err
	}
	sub.PendingDirty = false
	sub.LastDeltaEmit = time.Time{}
	sub.Closed = true
	sub.ClosedAction = action
	sub.ClosedText = text
	dur := max(0, time.Since(sub.StartedAt).Milliseconds())
	if err := s.EmitSubagentEvent(harness.SubagentEvent{
		Action:         action,
		SubagentID:     sub.ID,
		ConversationID: sub.ConversationID,
		Text:           BoundedText(text),
		Inferred:       inferred,
		DurationMS:     dur,
	}); err != nil {
		return err
	}
	if sub.AliasID != "" && s.Subagents != nil {
		if alias := s.Subagents[sub.AliasID]; alias != nil && !alias.Closed {
			if err := s.FlushSubagentReasoning(alias); err != nil {
				return err
			}
			alias.PendingReasoningDirty = false
			alias.LastReasoningEmit = time.Time{}
			if err := s.FlushSubagentMessage(alias); err != nil {
				return err
			}
			alias.PendingDirty = false
			alias.LastDeltaEmit = time.Time{}
			alias.Closed = true
			alias.ClosedAction = action
			alias.ClosedText = text
			if err := s.EmitSubagentEvent(harness.SubagentEvent{
				Action:         action,
				SubagentID:     alias.ID,
				ConversationID: sub.ConversationID,
				Text:           BoundedText(text),
				Inferred:       inferred,
				DurationMS:     dur,
			}); err != nil {
				return err
			}
		}
	}
	if s.subagentWaitFocusActive {
		open := s.openSubagents()
		if len(open) == 0 {
			return s.ClearFocus()
		}
		if err := s.EmitFocus(formatWaitingOnSubagentsFocus(open)); err != nil {
			return err
		}
		s.subagentWaitFocusActive = true
	}
	return nil
}

// ResolveChildSession looks up or registers a child session update whose parent
// lineage matches the active root session (or an already-known child).
func (s *RunState) ResolveChildSession(sessionID string, update json.RawMessage) (*Subagent, bool, error) {
	if subID := s.SubagentByConv[sessionID]; subID != "" {
		if sub := s.Subagents[subID]; sub != nil {
			return sub, true, nil
		}
	}
	if sub := s.Subagents[sessionID]; sub != nil {
		return sub, true, nil
	}
	var meta struct {
		ParentSessionID string `json:"parentSessionId"`
		Role            string `json:"role"`
		AgentType       string `json:"agentType"`
		Meta            struct {
			ParentSessionID string `json:"parentSessionId"`
			Role            string `json:"role"`
			AgentType       string `json:"agentType"`
		} `json:"_meta"`
	}
	if len(update) > 0 {
		_ = json.Unmarshal(update, &meta)
	}
	parent := FirstNonEmpty(meta.ParentSessionID, meta.Meta.ParentSessionID)
	if parent == "" {
		return nil, false, nil
	}
	var parentSubID string
	if parent != s.SessionID {
		mapped := s.SubagentByConv[parent]
		if mapped == "" {
			mapped = parent
		}
		if s.Subagents[mapped] == nil {
			return nil, false, nil
		}
		parentSubID = mapped
	}
	sub := s.EnsureSubagent(sessionID)
	if sub == nil {
		return nil, true, nil
	}
	sub.ConversationID = sessionID
	sub.ParentSubagentID = parentSubID
	sub.Role = FirstNonEmpty(meta.Role, meta.Meta.Role, meta.AgentType, meta.Meta.AgentType, "Subagent")
	sub.AgentType = FirstNonEmpty(meta.AgentType, meta.Meta.AgentType)
	if s.SubagentByConv == nil {
		s.SubagentByConv = map[string]string{}
	}
	s.SubagentByConv[sessionID] = sub.ID
	if err := s.EmitSubagentEvent(harness.SubagentEvent{
		Action:           harness.SubagentActionStarted,
		SubagentID:       sub.ID,
		ParentSubagentID: sub.ParentSubagentID,
		ConversationID:   sessionID,
		Role:             sub.Role,
		AgentType:        sub.AgentType,
	}); err != nil {
		return nil, true, err
	}
	return sub, true, nil
}

// HandleChildSessionUpdate translates one child-session ACP update into subagent progress events.
func (s *RunState) HandleChildSessionUpdate(sub *Subagent, raw json.RawMessage) error {
	if sub == nil {
		return nil
	}
	var base struct {
		SessionUpdate string          `json:"sessionUpdate"`
		Type          string          `json:"type"`
		Status        string          `json:"status"`
		Error         json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &base) != nil {
		return nil
	}
	kind := FirstNonEmpty(base.SessionUpdate, base.Type)
	if sub.Closed && kind != "subagent_update" {
		return nil
	}
	switch kind {
	case "agent_thought_chunk":
		text := s.redactText(ExtractUpdateText(raw))
		if text == "" {
			return nil
		}
		if sub.PendingText.Len() > 0 {
			if err := s.FlushSubagentMessage(sub); err != nil {
				return err
			}
			sub.PendingText.Reset()
			sub.ActiveMsgID = ""
			sub.PendingDirty = false
			sub.LastDeltaEmit = time.Time{}
		}
		if sub.ActiveReasoningID == "" {
			sub.ReasoningSeq++
			sub.ActiveReasoningID = fmt.Sprintf("%s-reasoning-%d", sub.ID, sub.ReasoningSeq)
		}
		if sub.PendingReasoning.Len() >= MaxMessageText {
			return nil
		}
		sub.PendingReasoning.WriteString(text)
		if SubagentDeltaInterval <= 0 || sub.LastReasoningEmit.IsZero() || time.Since(sub.LastReasoningEmit) >= SubagentDeltaInterval {
			sub.LastReasoningEmit = time.Now()
			sub.PendingReasoningDirty = false
			return s.EmitSubagentEvent(harness.SubagentEvent{
				Action:     harness.SubagentActionReasoning,
				SubagentID: sub.ID,
				MessageID:  sub.ActiveReasoningID,
				Text:       BoundedText(sub.PendingReasoning.String()),
			})
		}
		sub.PendingReasoningDirty = true
		return nil
	case "agent_message_chunk":
		text := s.redactText(ExtractUpdateText(raw))
		if text == "" || (sub.ActiveMsgID == "" && strings.TrimSpace(text) == "") {
			return nil
		}
		if err := s.FlushSubagentReasoning(sub); err != nil {
			return err
		}
		sub.PendingReasoning.Reset()
		sub.ActiveReasoningID = ""
		sub.PendingReasoningDirty = false
		sub.LastReasoningEmit = time.Time{}
		if sub.ActiveMsgID == "" {
			sub.MsgSeq++
			sub.ActiveMsgID = fmt.Sprintf("%s-msg-%d", sub.ID, sub.MsgSeq)
		}
		if sub.PendingText.Len() >= MaxMessageText {
			return nil
		}
		sub.PendingText.WriteString(text)
		if SubagentDeltaInterval <= 0 || sub.LastDeltaEmit.IsZero() || time.Since(sub.LastDeltaEmit) >= SubagentDeltaInterval {
			sub.LastDeltaEmit = time.Now()
			sub.PendingDirty = false
			return s.EmitSubagentEvent(harness.SubagentEvent{
				Action:     harness.SubagentActionMessage,
				SubagentID: sub.ID,
				MessageID:  sub.ActiveMsgID,
				Phase:      "commentary",
				Text:       BoundedText(sub.PendingText.String()),
			})
		}
		sub.PendingDirty = true
		return nil
	case "tool_call", "tool_call_update":
		var tc struct {
			ToolCallID string          `json:"toolCallId"`
			Title      string          `json:"title"`
			Kind       string          `json:"kind"`
			Status     string          `json:"status"`
			RawInput   json.RawMessage `json:"rawInput"`
			RawOutput  json.RawMessage `json:"rawOutput"`
			Content    json.RawMessage `json:"content"`
			Meta       map[string]any  `json:"_meta"`
		}
		if json.Unmarshal(raw, &tc) != nil || strings.TrimSpace(tc.ToolCallID) == "" {
			return nil
		}
		if sub.ToolNames == nil {
			sub.ToolNames = map[string]string{}
		}
		if sub.ToolOutputs == nil {
			sub.ToolOutputs = map[string]*strings.Builder{}
		}
		toolID := strings.TrimSpace(tc.ToolCallID)
		_, known := sub.ToolNames[toolID]
		if kind == "tool_call" || !known {
			if err := s.FlushSubagentReasoning(sub); err != nil {
				return err
			}
			sub.PendingReasoning.Reset()
			sub.ActiveReasoningID = ""
			sub.PendingReasoningDirty = false
			sub.LastReasoningEmit = time.Time{}
			if err := s.FlushSubagentMessage(sub); err != nil {
				return err
			}
			sub.PendingText.Reset()
			sub.ActiveMsgID = ""
			sub.PendingDirty = false
			sub.LastDeltaEmit = time.Time{}
		}
		name := normalizeToolName(s.redactText(FirstNonEmpty(tc.Title, sub.ToolNames[toolID], tc.Kind, "tool")))
		if tc.Title != "" || (tc.Kind != "" && sub.ToolNames[toolID] == "") {
			sub.ToolNames[toolID] = name
		} else if !known {
			sub.ToolNames[toolID] = ""
		}
		status := strings.ToLower(strings.TrimSpace(tc.Status))
		switch status {
		case "", "pending", "inprogress", "running", "started":
			status = "in_progress"
		}
		failed := status == "failed" || status == "error" || status == "aborted"
		var args string
		if len(bytes.TrimSpace(tc.RawInput)) > 0 && string(bytes.TrimSpace(tc.RawInput)) != "null" {
			args = BoundedText(s.redactText(strings.TrimSpace(string(tc.RawInput))))
		}
		if delta, ok := extractMetaToolOutputDelta(tc.Meta); ok {
			appendToolOutput(&sub.ToolOutputs, toolID, s.redactText(delta))
		}
		output := s.extractToolOutput(tc.RawOutput, tc.Content)
		if isNonTerminalToolStatus(status) && isJSONEmptyOrNull(tc.RawOutput) && output != "" {
			if desc := s.redactText(rawInputDescription(tc.RawInput)); desc != "" && strings.TrimSpace(output) == desc {
				output = ""
			}
		}
		exitCode := extractMetaExitCode(tc.Meta, tc.RawOutput)
		if isTerminalToolStatus(status) {
			if buf := sub.ToolOutputs[toolID]; buf != nil && buf.Len() > 0 {
				if output == "" || isSyntheticExitCodeOutput(output, tc.Meta, tc.RawOutput) {
					output = BoundedText(buf.String())
				}
			}
			delete(sub.ToolOutputs, toolID)
		}
		return s.EmitSubagentEvent(harness.SubagentEvent{
			Action:     harness.SubagentActionTool,
			SubagentID: sub.ID,
			Tool: &harness.SubagentToolEvent{
				ID:       toolID,
				Name:     name,
				Args:     args,
				Status:   status,
				Result:   output,
				Failed:   failed,
				ExitCode: exitCode,
			},
		})
	case "subagent_update":
		return s.handleRFDSubagentUpdate(sub.ID, raw)
	case "state_update":
		var su struct {
			State      json.RawMessage `json:"state"`
			StopReason string          `json:"stopReason"`
			Error      json.RawMessage `json:"error"`
		}
		if json.Unmarshal(raw, &su) != nil {
			return nil
		}
		stateName, stopReason, errMsg := parseRFDSubagentState(su.State, "", su.Error)
		if stopReason == "" {
			stopReason = strings.ToLower(strings.TrimSpace(su.StopReason))
		}
		return s.applySubagentState(sub, false, stateName, stopReason, "", errMsg)
	case "session_completed", "turn_completed", "completed":
		final := strings.TrimSpace(sub.PendingText.String())
		if t := strings.TrimSpace(ExtractUpdateText(raw)); t != "" {
			final = t
		}
		return s.CloseSubagentWithLinked(sub, harness.SubagentActionCompleted, s.redactText(final), false)
	case "session_failed", "turn_failed", "failed":
		return s.CloseSubagentWithLinked(sub, harness.SubagentActionFailed, s.redactText(FirstNonEmpty(parseRFDError(base.Error), ExtractUpdateText(raw), "Subagent failed")), false)
	case "session_cancelled", "turn_cancelled", "cancelled":
		return s.CloseSubagentWithLinked(sub, harness.SubagentActionCancelled, "", false)
	}
	return nil
}

// ObservePromptUsage updates s.Usage with any token usage carried on a
// session/prompt result (including yielded prompts during mid-turn steering).
func (s *RunState) ObservePromptUsage(raw json.RawMessage) {
	s.recordUsageRaw(raw)
}

type rawUsageFields struct {
	InputTokens           int64 `json:"inputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	TotalTokens           int64 `json:"totalTokens"`
	ThoughtTokens         int64 `json:"thoughtTokens"`
	ReasoningOutputTokens int64 `json:"reasoningOutputTokens"`
	CachedReadTokens      int64 `json:"cachedReadTokens"`
	CachedWriteTokens     int64 `json:"cachedWriteTokens"`
	CacheReadCamel        int64 `json:"cacheReadInputTokens"`
	CacheCreationCamel    int64 `json:"cacheCreationInputTokens"`

	InputSnake         int64 `json:"input_tokens"`
	OutputSnake        int64 `json:"output_tokens"`
	TotalSnake         int64 `json:"total_tokens"`
	ThoughtSnake       int64 `json:"thought_tokens"`
	ReasoningSnake     int64 `json:"reasoning_tokens"`
	CacheReadSnake     int64 `json:"cache_read_input_tokens"`
	CacheCreationSnake int64 `json:"cache_creation_input_tokens"`
}

func (s *RunState) applyUsageFields(f rawUsageFields) {
	input := max(f.InputTokens, f.InputSnake)
	output := max(f.OutputTokens, f.OutputSnake)
	total := max(f.TotalTokens, f.TotalSnake)
	thought := max(f.ThoughtTokens, f.ThoughtSnake, f.ReasoningSnake, f.ReasoningOutputTokens)
	cachedRead := max(f.CachedReadTokens, f.CacheReadCamel, f.CacheReadSnake)
	cachedWrite := max(f.CachedWriteTokens, f.CacheCreationCamel, f.CacheCreationSnake)
	cached := cachedRead + cachedWrite

	effectiveInput := input
	if cached > 0 {
		if total > 0 {
			if input+output+thought < total {
				effectiveInput = input + cached
			}
		} else if s.shortName() == "claude" || f.CacheReadSnake > 0 || f.CacheCreationSnake > 0 || cachedWrite > 0 {
			effectiveInput = input + cached
		}
	}
	if effectiveInput > 0 || output > 0 {
		s.Usage.InputTokens = max(s.Usage.InputTokens, effectiveInput)
		s.Usage.OutputTokens = max(s.Usage.OutputTokens, output)
	}
}

func (s *RunState) recordUsageRaw(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var payload struct {
		rawUsageFields
		Usage *rawUsageFields `json:"usage"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return
	}
	s.applyUsageFields(payload.rawUsageFields)
	if payload.Usage != nil {
		s.applyUsageFields(*payload.Usage)
	}
}

// OnSteerAccepted records any usage from a yielded prompt and flushes any
// buffered commentary so subsequent steered output starts a fresh message.
func (s *RunState) OnSteerAccepted(yieldedResult json.RawMessage) error {
	s.ObservePromptUsage(yieldedResult)
	return s.FlushCommentary()
}

// CompletePrompt finalizes a session/prompt response, settles open subagents,
// emits the terminal result event, and returns the harness.Result.
func (s *RunState) CompletePrompt(raw json.RawMessage) (harness.Result, error) {
	s.ActiveReasoningID = ""
	s.ToolOutputs = nil
	var resp struct {
		StopReason string `json:"stopReason"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &resp)
	}
	s.ObservePromptUsage(raw)

	final := strings.TrimSpace(s.PendingText.String())
	if final == "" {
		final = strings.TrimSpace(s.Text.String())
	}
	final = s.redactText(final)

	phase := "completed"
	var blocker string
	switch strings.ToLower(strings.TrimSpace(resp.StopReason)) {
	case "cancelled":
		phase = "cancelled"
	case "refusal", "error":
		phase = "failed"
		blocker = FirstNonEmpty(final, s.displayName()+" refused or failed the turn")
	}

	if err := s.settleOpenSubagents(phase, blocker); err != nil {
		return s.ErrorResult(err), err
	}

	resultPayload := map[string]any{
		"type":   "result",
		"result": BoundedText(final),
	}
	if s.Usage.InputTokens > 0 || s.Usage.OutputTokens > 0 {
		resultPayload["usage"] = s.Usage
	}
	data, err := json.Marshal(resultPayload)
	if err != nil {
		return s.ErrorResult(err), err
	}
	if err := s.EmitEvent(harness.Event{
		Type:      "result",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Message:   BoundedText(final),
		Data:      BoundedData(data),
	}); err != nil {
		return s.ErrorResult(err), err
	}
	var outputImages []harness.OutputImage
	if len(s.OutputImages) > 0 {
		outputImages = append([]harness.OutputImage(nil), s.OutputImages...)
	}
	return harness.Result{
		Phase:        phase,
		SessionID:    s.SessionID,
		Blocker:      blocker,
		Final:        final,
		OutputImages: outputImages,
	}, nil
}

func (s *RunState) settleOpenSubagents(phase, blocker string) error {
	s.subagentWaitFocusActive = false
	for _, id := range s.SubagentOrder {
		sub := s.Subagents[id]
		if sub == nil || sub.Closed {
			continue
		}
		switch phase {
		case "cancelled":
			if err := s.CloseSubagentWithLinked(sub, harness.SubagentActionCancelled, "", true); err != nil {
				return err
			}
		case "failed":
			if err := s.CloseSubagentWithLinked(sub, harness.SubagentActionFailed, FirstNonEmpty(blocker, "Parent turn failed"), true); err != nil {
				return err
			}
		default:
			if err := s.CloseSubagentWithLinked(sub, harness.SubagentActionCompleted, "", true); err != nil {
				return err
			}
		}
	}
	return nil
}

// EmitEvent forwards event to s.Emit when non-nil.
func (s *RunState) EmitEvent(event harness.Event) error {
	if s.Emit == nil {
		return nil
	}
	return s.Emit(event)
}

// ErrorResult returns a failed harness.Result preserving SessionID.
func (s *RunState) ErrorResult(err error) harness.Result {
	return harness.Result{Phase: "failed", SessionID: s.SessionID, Blocker: err.Error()}
}

// AuthResult emits auth_failure and returns a needs_input harness.Result.
func (s *RunState) AuthResult(err error) harness.Result {
	blocker := s.displayName() + " authentication is required or invalid"
	if s.HostAuth && s.HostAuthHint != "" {
		blocker = s.HostAuthHint
	}
	if err != nil {
		if msg := strings.TrimSpace(err.Error()); msg != "" {
			blocker = blocker + ": " + msg
		}
	}
	_ = s.EmitEvent(harness.Event{
		Type:      "auth_failure",
		SessionID: s.SessionID,
		TurnID:    s.AttemptID,
		Message:   blocker,
	})
	return harness.Result{Phase: "needs_input", SessionID: s.SessionID, Blocker: blocker}
}

// MissingSessionResult returns a failed harness.Result for an unresumable session.
func (s *RunState) MissingSessionResult(err error) harness.Result {
	msg := fmt.Sprintf("%s session %q could not be resumed: %v", s.displayName(), s.SessionID, err)
	return harness.Result{Phase: "failed", SessionID: s.SessionID, Blocker: msg}
}

// NeedsInputResult converts a NeedsInputError into a needs_input harness.Result.
func NeedsInputResult(state *RunState, err error) harness.Result {
	res := harness.Result{Phase: "needs_input", SessionID: state.SessionID}
	var target *NeedsInputError
	if errors.As(err, &target) {
		res.Blocker = target.Message
		if target.Clarification != nil {
			c := *target.Clarification
			res.Clarification = &c
		}
	}
	if res.Blocker == "" {
		res.Blocker = state.displayName() + " requires user input"
	}
	return res
}

// JSONSystemInitPayload returns the canonical init payload recognized by dispatch/events.go.
func JSONSystemInitPayload() json.RawMessage {
	return json.RawMessage(`{"type":"system","subtype":"init"}`)
}

// ExtractUpdateText reads text from an ACP session update payload.
func ExtractUpdateText(raw json.RawMessage) string {
	var u struct {
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return ""
	}
	if len(bytes.TrimSpace(u.Content)) > 0 {
		if text := extractJSONTextValue(u.Content, true); text != "" {
			return text
		}
	}
	return u.Text
}

func extractToolOutputRaw(rawOutput, content json.RawMessage) string {
	if text := extractJSONTextValue(rawOutput, false); text != "" {
		return text
	}
	if text := extractJSONTextValue(content, false); text != "" {
		return text
	}
	return ""
}

func (s *RunState) extractToolOutput(rawOutput, content json.RawMessage) string {
	text := extractToolOutputRaw(rawOutput, content)
	if text == "" {
		return ""
	}
	return BoundedText(s.redactText(text))
}

// ExtractToolOutput extracts bounded plain text from tool rawOutput or content.
func ExtractToolOutput(rawOutput, content json.RawMessage) string {
	if text := extractToolOutputRaw(rawOutput, content); text != "" {
		return BoundedText(text)
	}
	return ""
}

func extractJSONTextValue(raw json.RawMessage, preserveWS bool) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		if preserveWS {
			return asString
		}
		return strings.TrimSpace(asString)
	}
	var asBlocks []json.RawMessage
	if json.Unmarshal(trimmed, &asBlocks) == nil {
		var parts []string
		for _, blk := range asBlocks {
			if text := extractContentBlockText(blk, 0, preserveWS); text != "" {
				parts = append(parts, text)
			}
		}
		if preserveWS {
			return strings.Join(parts, "")
		}
		return strings.Join(parts, "\n")
	}
	if text, isBlock := extractContentBlockObject(trimmed, 0, preserveWS); isBlock {
		return text
	}
	if !preserveWS {
		if text, isEnvelope := extractToolResultEnvelope(trimmed); isEnvelope {
			return text
		}
	}
	var emptyObj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &emptyObj) == nil && len(emptyObj) == 0 {
		return ""
	}
	return string(trimmed)
}

func isJSONEmptyOrNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func isNonTerminalToolStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "pending", "in_progress", "inprogress", "running", "started":
		return true
	default:
		return false
	}
}

func isTerminalToolStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "done", "succeeded", "failed", "error", "aborted", "cancelled", "canceled", "stopped":
		return true
	default:
		return false
	}
}

func rawInputDescription(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var in struct {
		Description string `json:"description"`
	}
	if json.Unmarshal(trimmed, &in) != nil {
		return ""
	}
	return strings.TrimSpace(in.Description)
}

func rawInputSummary(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var in struct {
		ToolSummary string `json:"toolSummary"`
		Description string `json:"description"`
		Summary     string `json:"summary"`
	}
	if json.Unmarshal(trimmed, &in) != nil {
		return ""
	}
	return FirstNonEmpty(in.ToolSummary, in.Description, in.Summary)
}

func rawInputCommand(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var in struct {
		Command     string `json:"command"`
		CommandLine string `json:"CommandLine"`
		Cmd         string `json:"cmd"`
	}
	if json.Unmarshal(trimmed, &in) != nil {
		return ""
	}
	return FirstNonEmpty(in.Command, in.CommandLine, in.Cmd)
}

func (s *RunState) extractContentDiffs(raw json.RawMessage) []ToolCallDiff {
	var out []ToolCallDiff
	s.collectContentDiffs(raw, 0, &out)
	return out
}

func (s *RunState) collectContentDiffs(raw json.RawMessage, depth int, out *[]ToolCallDiff) {
	if depth > 4 || len(*out) >= harness.MaxToolDiffs {
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return
	}
	var asBlocks []json.RawMessage
	if json.Unmarshal(trimmed, &asBlocks) == nil {
		for _, blk := range asBlocks {
			s.collectContentDiffs(blk, depth+1, out)
			if len(*out) >= harness.MaxToolDiffs {
				return
			}
		}
		return
	}
	var blk struct {
		Type    string          `json:"type"`
		Path    string          `json:"path"`
		OldText *string         `json:"oldText"`
		NewText *string         `json:"newText"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(trimmed, &blk) != nil {
		return
	}
	if blk.Type == "diff" && strings.TrimSpace(blk.Path) != "" {
		path := strings.TrimSpace(s.redactText(blk.Path))
		if path != "" {
			adds, dels := countDiffLines(blk.OldText, blk.NewText)
			*out = append(*out, ToolCallDiff{Path: path, Additions: adds, Deletions: dels})
		}
		return
	}
	if len(bytes.TrimSpace(blk.Content)) > 0 && !bytes.Equal(bytes.TrimSpace(blk.Content), []byte("null")) {
		s.collectContentDiffs(blk.Content, depth+1, out)
	}
}

func countDiffLines(oldText, newText *string) (additions, deletions int) {
	splitLines := func(p *string) []string {
		if p == nil || *p == "" {
			return nil
		}
		norm := strings.TrimSuffix(strings.ReplaceAll(*p, "\r\n", "\n"), "\n")
		return strings.Split(norm, "\n")
	}
	oldLines := splitLines(oldText)
	newLines := splitLines(newText)
	if len(oldLines) == 0 && len(newLines) == 0 {
		return 0, 0
	}
	// Disable autoJunk so repeated lines (e.g. blank lines or braces) in large files are matched accurately.
	for _, op := range difflib.NewMatcherWithJunk(oldLines, newLines, false, nil).GetOpCodes() {
		switch op.Tag {
		case 'i':
			additions += op.J2 - op.J1
		case 'd':
			deletions += op.I2 - op.I1
		case 'r':
			additions += op.J2 - op.J1
			deletions += op.I2 - op.I1
		}
	}
	return additions, deletions
}

func extractMetaToolOutputDelta(meta map[string]any) (string, bool) {
	if len(meta) == 0 {
		return "", false
	}
	for _, key := range []string{"terminal_output_delta", "terminal_output", "mcp_output_delta"} {
		entry, ok := meta[key].(map[string]any)
		if !ok {
			continue
		}
		if data, isStr := entry["data"].(string); isStr && data != "" {
			return data, true
		}
	}
	return "", false
}

func appendToolOutput(outputs *map[string]*strings.Builder, id, delta string) {
	if id == "" || delta == "" {
		return
	}
	if *outputs == nil {
		*outputs = map[string]*strings.Builder{}
	}
	buf := (*outputs)[id]
	if buf == nil {
		buf = &strings.Builder{}
		(*outputs)[id] = buf
	}
	if buf.Len() >= MaxMessageText {
		return
	}
	rem := MaxMessageText - buf.Len()
	if len(delta) > rem {
		cut := rem
		for cut > 0 && !utf8.RuneStart(delta[cut]) {
			cut--
		}
		delta = delta[:cut]
	}
	buf.WriteString(delta)
}

func parseInt64Any(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	default:
		return 0, false
	}
}

func extractMetaExitCode(meta map[string]any, rawOutput json.RawMessage) *int64 {
	if meta != nil {
		if te, ok := meta["terminal_exit"].(map[string]any); ok {
			for _, k := range []string{"exit_code", "exitCode"} {
				if val, exists := te[k]; exists {
					if code, ok := parseInt64Any(val); ok {
						return &code
					}
				}
			}
		}
	}
	trimmed := bytes.TrimSpace(rawOutput)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var out map[string]any
		if json.Unmarshal(trimmed, &out) == nil {
			for _, k := range []string{"exit_code", "exitCode"} {
				if val, exists := out[k]; exists {
					if code, ok := parseInt64Any(val); ok {
						return &code
					}
				}
			}
		}
	}
	return nil
}

func isSyntheticExitCodeOutput(output string, meta map[string]any, rawOutput json.RawMessage) bool {
	code := extractMetaExitCode(meta, rawOutput)
	return code != nil && *code != 0 && output == fmt.Sprintf("Command exited with code %d", *code)
}

const maxToolResultEnvelopeDepth = 4

func extractToolResultEnvelope(raw json.RawMessage) (string, bool) {
	return extractToolResultEnvelopeDepth(raw, 0)
}

func extractToolResultEnvelopeDepth(raw json.RawMessage, depth int) (string, bool) {
	if depth > maxToolResultEnvelopeDepth {
		return "", false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return "", false
	}
	if rawType, hasType := fields["type"]; hasType {
		var kind string
		if json.Unmarshal(rawType, &kind) == nil && kind == "diff" {
			var diff struct {
				Path string `json:"path"`
			}
			if json.Unmarshal(raw, &diff) == nil && strings.TrimSpace(diff.Path) != "" {
				return "Updated " + strings.TrimSpace(diff.Path), true
			}
		}
	}
	if resultRaw, hasResult := fields["result"]; hasResult {
		allResultKeys := true
		for k := range fields {
			switch k {
			case "result", "error", "isError", "_meta":
			default:
				allResultKeys = false
			}
		}
		if allResultKeys {
			if inner, ok := extractToolResultEnvelopeDepth(resultRaw, depth+1); ok {
				return inner, true
			}
			if text := extractContentBlockText(resultRaw, 0, false); text != "" {
				return text, true
			}
			if errRaw, hasErr := fields["error"]; hasErr {
				if inner, ok := extractToolResultEnvelopeDepth(errRaw, depth+1); ok {
					return inner, true
				}
				if text := extractContentBlockText(errRaw, 0, false); text != "" {
					return text, true
				}
			}
		}
	}
	if contentRaw, hasContent := fields["content"]; hasContent {
		allContentKeys := true
		for k := range fields {
			switch k {
			case "content", "isError", "structuredContent", "_meta":
			default:
				allContentKeys = false
			}
		}
		if allContentKeys {
			if text := extractContentBlockText(contentRaw, 0, false); text != "" {
				return text, true
			}
		}
	}
	for k := range fields {
		switch k {
		case "output", "stdout", "stderr", "exit_code", "exitCode", "error", "status", "message":
		default:
			return "", false
		}
	}
	var env struct {
		Output        string `json:"output"`
		Stdout        string `json:"stdout"`
		Stderr        string `json:"stderr"`
		Error         string `json:"error"`
		Message       string `json:"message"`
		ExitCodeSnake *int64 `json:"exit_code"`
		ExitCodeCamel *int64 `json:"exitCode"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return "", false
	}
	if text := strings.TrimSpace(env.Output); text != "" {
		if stderr := strings.TrimSpace(env.Stderr); stderr != "" && !strings.Contains(text, stderr) {
			return text + "\n" + stderr, true
		}
		return text, true
	}
	var parts []string
	if text := strings.TrimSpace(env.Stdout); text != "" {
		parts = append(parts, text)
	}
	if text := strings.TrimSpace(env.Stderr); text != "" {
		parts = append(parts, text)
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n"), true
	}
	if text := strings.TrimSpace(env.Error); text != "" {
		return text, true
	}
	if text := strings.TrimSpace(env.Message); text != "" {
		return text, true
	}
	if env.ExitCodeSnake != nil {
		if *env.ExitCodeSnake != 0 {
			return fmt.Sprintf("Command exited with code %d", *env.ExitCodeSnake), true
		}
		return "", true
	}
	if env.ExitCodeCamel != nil {
		if *env.ExitCodeCamel != 0 {
			return fmt.Sprintf("Command exited with code %d", *env.ExitCodeCamel), true
		}
		return "", true
	}
	return "", false
}

const maxToolDisplayNameRunes = 120

func normalizeToolName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "tool"
	}
	firstLine := trimmed
	for _, line := range strings.FieldsFunc(trimmed, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if line = strings.TrimSpace(line); line != "" {
			firstLine = line
			break
		}
	}
	runes := []rune(firstLine)
	if len(runes) > maxToolDisplayNameRunes {
		return strings.TrimSpace(string(runes[:maxToolDisplayNameRunes])) + "…"
	}
	return firstLine
}

func extractContentBlockText(raw json.RawMessage, depth int, preserveWS bool) string {
	if depth > 4 {
		return ""
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		if preserveWS {
			return asString
		}
		return strings.TrimSpace(asString)
	}
	var asBlocks []json.RawMessage
	if json.Unmarshal(trimmed, &asBlocks) == nil {
		var parts []string
		for _, blk := range asBlocks {
			if text := extractContentBlockText(blk, depth+1, preserveWS); text != "" {
				parts = append(parts, text)
			}
		}
		if preserveWS {
			return strings.Join(parts, "")
		}
		return strings.Join(parts, "\n")
	}
	text, _ := extractContentBlockObject(trimmed, depth, preserveWS)
	return text
}

func extractContentBlockObject(raw json.RawMessage, depth int, preserveWS bool) (string, bool) {
	if depth > 4 {
		return "", false
	}
	var blk struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
		Path    string          `json:"path"`
	}
	if json.Unmarshal(raw, &blk) != nil {
		return "", false
	}
	if blk.Type == "diff" && strings.TrimSpace(blk.Path) != "" {
		return "Updated " + strings.TrimSpace(blk.Path), true
	}
	if preserveWS {
		if blk.Text != "" {
			return blk.Text, true
		}
	} else if strings.TrimSpace(blk.Text) != "" {
		return strings.TrimSpace(blk.Text), true
	}
	if len(bytes.TrimSpace(blk.Content)) > 0 && !bytes.Equal(bytes.TrimSpace(blk.Content), []byte("null")) {
		return extractContentBlockText(blk.Content, depth+1, preserveWS), true
	}
	if strings.TrimSpace(blk.Type) != "" {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil {
			for k := range fields {
				if k != "type" && k != "text" && k != "content" {
					return "", false
				}
			}
			return "", true
		}
	}
	return "", false
}

// BoundedData copies data up to MaxEventData or replaces it with a truncation marker.
func BoundedData(data json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if len(data) <= MaxEventData {
		return append(json.RawMessage(nil), data...)
	}
	return json.RawMessage(fmt.Sprintf(`{"truncated":true,"bytes":%d}`, len(data)))
}

// BoundedText truncates text to at most MaxMessageText bytes on a rune boundary.
func BoundedText(text string) string {
	return harness.TruncateUTF8(text, MaxMessageText, "…[truncated]")
}

// FirstNonEmpty returns the first trimmed non-empty string.
func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
