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

package dispatch

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// stream accumulates what one attempt's event stream said, so the terminal
// receipt only has to supply the phase.
//
// Three things are accumulated because a caller asks for three: everything the
// attempt produced (Summary.Text), the presentation answer (Summary.Final), and
// what it cost (Summary.Usage).
type stream struct {
	obs                Observer
	messages           map[string]bool
	lastTextID         string
	lastTextClassified bool

	text     strings.Builder
	tailText strings.Builder
	final    string
	usage    Usage
	// usageAtStart is the accumulated usage in a restored checkpoint. Summary
	// reports only the delta observed after that checkpoint; Snapshot reports
	// the total through its cursor.
	usageAtStart Usage

	// tools tracks tool-call ids already announced, so a payload seen twice
	// (started then completed) produces one ToolStart and one ToolEnd rather
	// than two of either.
	tools     map[string]toolInFlight
	subagents map[string]*SubagentState
	// Codex reports a whole-turn duration and completed command items report
	// their own durations. The assistant segment gets only the remainder so
	// adding its time and the current Codex turn's tool times does not count the
	// same work twice. A clarification resume starts a new Codex turn; a
	// permission verdict resumes the existing one.
	toolDuration time.Duration
	turnDuration time.Duration
	codexTurnID  string
	turnStarted  bool
	// Codex tokenUsage.total is cumulative for its native thread. Track the
	// latest total snapshot so an identical update does not add tokenUsage.last
	// twice; distinct cumulative snapshots identify distinct model calls.
	codexTotalTokens int64
	codexTotalSeen   bool
	codexLast        string
	// cursor is the last event cursor consumed, which is where a reconnect
	// resumes and what a checkpoint records.
	cursor     uint64
	recovering bool
	// clarification is what the harness is asking, when it asked.
	clarification            *runner.Clarification
	clarificationFromReceipt bool
}

type toolInFlight struct {
	name   string
	args   string
	meta   ToolMeta
	output string
	ended  bool
}

const streamSnapshotVersion = 1

type toolSnapshot struct {
	Name  string   `json:"name,omitempty"`
	Args  string   `json:"args,omitempty"`
	Meta  ToolMeta `json:"meta,omitempty"`
	Ended bool     `json:"ended,omitempty"`
}

type streamSnapshot struct {
	Messages                 map[string]bool           `json:"messages,omitempty"`
	LastTextID               string                    `json:"lastTextID,omitempty"`
	LastTextClassified       bool                      `json:"lastTextClassified,omitempty"`
	Version                  int                       `json:"version"`
	Text                     string                    `json:"text,omitempty"`
	TailText                 string                    `json:"tailText,omitempty"`
	HasTailText              bool                      `json:"hasTailText,omitempty"`
	Final                    string                    `json:"final,omitempty"`
	Tools                    map[string]toolSnapshot   `json:"tools,omitempty"`
	Subagents                map[string]*SubagentState `json:"subagents,omitempty"`
	ToolDurationNS           int64                     `json:"toolDurationNS,omitempty"`
	TurnDurationNS           int64                     `json:"turnDurationNS,omitempty"`
	CodexTurnID              string                    `json:"codexTurnID,omitempty"`
	TurnStarted              bool                      `json:"turnStarted,omitempty"`
	CodexTotalTokens         int64                     `json:"codexTotalTokens,omitempty"`
	CodexTotalSeen           bool                      `json:"codexTotalSeen,omitempty"`
	CodexLast                string                    `json:"codexLast,omitempty"`
	Clarification            *runner.Clarification     `json:"clarification,omitempty"`
	ClarificationFromReceipt bool                      `json:"clarificationFromReceipt,omitempty"`
}

func newStream(obs Observer, cursor uint64) *stream {
	if obs == nil {
		obs = Noop{}
	}
	return &stream{obs: obs, tools: map[string]toolInFlight{}, subagents: map[string]*SubagentState{}, messages: map[string]bool{}, cursor: cursor}
}

func restoreStream(obs Observer, snap Snapshot) (*stream, error) {
	s := newStream(obs, snap.Position.Cursor)
	s.usage = snap.Usage
	s.usageAtStart = snap.Usage
	if len(snap.State) == 0 {
		return s, nil
	}
	var restored streamSnapshot
	if err := json.Unmarshal(snap.State, &restored); err != nil {
		return nil, fmt.Errorf("restoring dispatch snapshot: %w", err)
	}
	if restored.Version != streamSnapshotVersion {
		return nil, fmt.Errorf("restoring dispatch snapshot: unsupported version %d", restored.Version)
	}
	s.text.WriteString(restored.Text)
	if restored.HasTailText {
		s.tailText.WriteString(restored.TailText)
	} else {
		s.tailText.WriteString(restored.Text)
	}
	s.final = restored.Final
	if restored.Messages != nil {
		s.messages = restored.Messages
	}
	s.lastTextID = restored.LastTextID
	s.lastTextClassified = restored.LastTextClassified
	s.tools = make(map[string]toolInFlight, len(restored.Tools))
	for id, tool := range restored.Tools {
		s.tools[id] = toolInFlight{name: tool.Name, args: tool.Args, meta: tool.Meta, ended: tool.Ended}
	}
	if len(restored.Subagents) > 0 {
		s.subagents = cloneSubagentsMap(restored.Subagents)
	}
	s.toolDuration = time.Duration(restored.ToolDurationNS)
	s.turnDuration = time.Duration(restored.TurnDurationNS)
	s.codexTurnID = restored.CodexTurnID
	s.turnStarted = restored.TurnStarted
	s.codexTotalTokens = restored.CodexTotalTokens
	s.codexTotalSeen = restored.CodexTotalSeen
	s.codexLast = restored.CodexLast
	s.clarification = restored.Clarification
	s.clarificationFromReceipt = restored.ClarificationFromReceipt
	s.recovering = true
	return s, nil
}

func (s *stream) snapshot(pos Position) Snapshot {
	tools := make(map[string]toolSnapshot, len(s.tools))
	for id, tool := range s.tools {
		tools[id] = toolSnapshot{Name: tool.name, Args: tool.args, Meta: tool.meta, Ended: tool.ended}
	}
	state := streamSnapshot{
		Messages: s.messages, LastTextID: s.lastTextID, LastTextClassified: s.lastTextClassified,
		Version: streamSnapshotVersion, Text: s.text.String(), TailText: s.tailText.String(), HasTailText: true, Final: s.final, Tools: tools,
		Subagents:      boundedSubagentsSnapshot(s.subagents),
		ToolDurationNS: int64(s.toolDuration), TurnDurationNS: int64(s.turnDuration),
		CodexTurnID: s.codexTurnID, TurnStarted: s.turnStarted,
		CodexTotalTokens: s.codexTotalTokens, CodexTotalSeen: s.codexTotalSeen,
		CodexLast: s.codexLast, Clarification: s.clarification,
		ClarificationFromReceipt: s.clarificationFromReceipt,
	}
	raw, err := json.Marshal(state)
	if err != nil {
		// All fields above are JSON primitives or runner protocol structs. Keep a
		// valid versioned state even if that contract changes unexpectedly.
		raw = json.RawMessage("{}")
	}
	return Snapshot{Position: s.position(pos), Usage: s.usage, State: raw}
}

// SubagentIDs returns the subagent IDs already observed in this snapshot.
func (s Snapshot) SubagentIDs() []string {
	if len(s.State) == 0 {
		return nil
	}
	var restored streamSnapshot
	if err := json.Unmarshal(s.State, &restored); err != nil || len(restored.Subagents) == 0 {
		return nil
	}
	ids := make([]string, 0, len(restored.Subagents))
	for id := range restored.Subagents {
		ids = append(ids, id)
	}
	return ids
}

func usageDelta(total, start Usage) Usage {
	delta := Usage{
		InputTokens:  total.InputTokens - start.InputTokens,
		OutputTokens: total.OutputTokens - start.OutputTokens,
		CostMicros:   total.CostMicros - start.CostMicros,
	}
	if delta.InputTokens < 0 {
		delta.InputTokens = 0
	}
	if delta.OutputTokens < 0 {
		delta.OutputTokens = 0
	}
	if delta.CostMicros < 0 {
		delta.CostMicros = 0
	}
	return delta
}

// observe maps one protocol event onto the observer and the accumulators, and
// reports whether it was terminal.
//
// The runner normalizes adapter event types to progress. Native payloads and
// explicit message markers retain the semantic boundaries; legacy progress
// without that structure stays line-oriented text.
func (s *stream) observe(event runner.Event) (terminal bool) {
	s.cursor = event.Cursor
	switch event.Type {
	case runner.EventAccepted, runner.EventStarted, runner.EventArtifact:
		// Lifecycle and artifact bookkeeping, not progress to show. Artifacts
		// are named on the terminal receipt, which is where a caller that
		// exports them reads them.
		return false
	case runner.EventProgress:
		s.progress(event)
		return false
	case runner.EventCheckpoint:
		// The position a caller persists is its own — the attempt and cursor
		// this follow can be re-joined at — not whatever the harness put in the
		// event. Follow offers it through Observer.Checkpoint.
		return false
	case runner.EventNeedsInput:
		s.observeClarification(event)
		return true
	case runner.EventCompleted, runner.EventFailed, runner.EventCancelled:
		if event.Type == runner.EventCompleted {
			// A completed event carries the runner's own blocker field, which is
			// empty on success; the answer arrived in the harness's result
			// record. Cost, when the harness reported any, may be on either.
			s.observeCodexTurn(event.Data)
			s.observeUsage(event.Data)
		}
		return true
	default:
		s.progress(event)
		return false
	}
}

func (s *stream) observeReceipt(receipt runner.Receipt) {
	s.turnStarted = s.turnStarted || receipt.SessionID != ""
	if receipt.Clarification != nil {
		s.clarification = receipt.Clarification
		s.clarificationFromReceipt = true
		return
	}
	if s.clarificationFromReceipt {
		s.clarification = nil
	}
	s.clarificationFromReceipt = false
}

func (s *stream) progress(event runner.Event) {
	if turnID, ok := codexTurnStarted(event.Data); ok && turnID != s.codexTurnID {
		// A clarification resume launches a new native Codex turn in the same
		// attempt. Previous tool results have already been reported to the sink,
		// so only tools from this turn belong in the duration subtraction. A
		// permission verdict keeps the child and its current turn alive and does
		// not produce another turn/started event.
		s.codexTurnID = turnID
		s.toolDuration = 0
		s.turnDuration = 0
	}
	s.observeCodexTurn(event.Data)
	// Some harnesses emit usage as a separate progress update rather than on
	// the final result record (Codex reports tokenUsage this way).
	s.observeUsage(event.Data)
	// A harness result record: the final answer plus, for Claude Code, the cost
	// fields. Recognised by its own payload rather than by the event type,
	// which the runner already flattened.
	if final, ok := resultRecord(event.Data); ok {
		if text := strings.TrimSpace(final); text != "" {
			s.final = text
			return
		}
		if text := strings.TrimSpace(event.Message); text != "" {
			s.final = text
		}
		return
	}
	// A turn-completion payload (Codex) carries a status word, not prose. Its
	// message is the phase name, which is not something to stream at a person.
	if turnCompletion(event.Data) {
		return
	}
	// The runner records tool approval decisions as ordinary progress messages.
	// They describe control flow, not assistant-authored transcript content.
	if runnerLifecycleMessage(event.Message) {
		return
	}
	if ev, ok := parseSubagentEvent(event.Data); ok {
		s.observeSubagent(ev)
		return
	}
	if delta, ok := reasoningDelta(event.Data); ok {
		if delta != "" {
			if observer, ok := s.obs.(ReasoningObserver); ok {
				observer.Reasoning(delta)
			}
		}
		return
	}
	if plan, ok := parsePlanUpdate(event.Data); ok {
		if puo, ok := s.obs.(PlanUpdateObserver); ok {
			puo.PlanUpdate(plan)
		} else if plan.PlanType != "markdown" {
			if po, ok := s.obs.(PlanObserver); ok {
				po.Plan(plan.Entries)
			}
		}
		return
	}
	if planID, ok := parsePlanRemoved(event.Data); ok {
		if puo, ok := s.obs.(PlanUpdateObserver); ok {
			puo.PlanRemoved(planID)
		}
		return
	}
	if mode, inPrompt, ok := modeUpdate(event.Data); ok {
		if mode != "" {
			if mto, ok := s.obs.(ModeTransitionObserver); ok {
				mto.ModeChanged(mode, inPrompt)
			} else if mo, ok := s.obs.(ModeObserver); ok {
				mo.Mode(mode)
			}
		}
		return
	}
	if opts, inPrompt, ok := configOptionsUpdate(event.Data); ok {
		if len(opts) > 0 {
			if cto, ok := s.obs.(ConfigOptionsTransitionObserver); ok {
				cto.ConfigOptionsChanged(opts, inPrompt)
			} else if smo, ok := s.obs.(SessionMetaObserver); ok {
				smo.ConfigOptions(opts)
			}
		}
		return
	}
	if cmds, ok := availableCommandsUpdate(event.Data); ok {
		if smo, ok := s.obs.(SessionMetaObserver); ok {
			smo.AvailableCommands(cmds)
		}
		return
	}
	if title, ok := sessionTitleUpdate(event.Data); ok {
		if title != "" {
			if sto, ok := s.obs.(SessionTitleObserver); ok {
				sto.SessionTitle(title)
			}
		}
		return
	}
	if focus, clear, ok := focusUpdate(event.Data); ok {
		if focus != "" || clear {
			if fo, ok := s.obs.(FocusObserver); ok {
				fo.Focus(focus)
			}
		}
		return
	}
	if cu, ok := contextUsageUpdate(event.Data); ok {
		if cuo, ok := s.obs.(ContextUsageObserver); ok {
			cuo.ContextUsage(cu)
		}
		return
	}
	// Classify completed assistant messages without replaying Codex deltas.
	if message, ok := completedMessage(event.Data); ok {
		if message.ID != "" && s.messages[s.codexTurnID+"/"+message.ID] {
			return
		}
		// Claude sends complete text blocks, not deltas. Its normalized shape
		// carries no command inputs or private reasoning blocks.
		var record struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(event.Data, &record)
		if record.Type == "railgrid.assistant_message" {
			text := message.Content
			if !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			s.text.WriteString(text)
			if message.Phase != "commentary" {
				s.tailText.WriteString(text)
			}
			s.obs.Text(text)
		}
		s.message(message)
		return
	}
	var record struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(event.Data, &record)
	if record.Type == "railgrid.tool_use" {
		return
	}
	if item, ok := toolItem(event.Data); ok {
		s.tool(item)
		return
	}
	// A Codex thread/start result or a Claude Code system/init record is
	// lifecycle data. Its human-readable message ("… session ready") is useful
	// to a runner log, but it is not assistant content.
	if codexSessionStarted(event.Data) || claudeSessionStarted(event.Data) || strings.TrimSpace(event.Message) == "Codex session ready" {
		return
	}
	if delta, ok := reasoningDelta(event.Data); ok {
		if delta != "" {
			if ro, ok := s.obs.(ReasoningObserver); ok {
				ro.Reasoning(delta)
			}
		}
		return
	}
	// Codex sends the same text in Message and in Data.delta. The JSON-RPC
	// payload identifies this as an app-server text delta, so concatenate it
	// byte-for-byte instead of applying the line-oriented behavior used for
	// generic harness progress.
	if delta, ok := codexMessageDelta(event.Data); ok {
		if event.Message != delta {
			return
		}
		if delta != "" {
			id := deltaMessageID(event.Data)
			if id != "" {
				id = s.codexTurnID + "/" + id
			}
			if id != "" && s.lastTextID != "" && id != s.lastTextID {
				s.text.WriteString("\n\n")
				if s.tailText.Len() > 0 {
					s.tailText.WriteString("\n\n")
				}
				if _, structured := s.obs.(MessageObserver); !structured || !s.lastTextClassified {
					s.obs.Text("\n\n")
				}
			}
			if id != "" && id != s.lastTextID {
				s.lastTextID = id
				s.lastTextClassified = false
			}
			s.text.WriteString(delta)
			s.tailText.WriteString(delta)
			s.obs.Text(delta)
		}
		return
	}
	if raw := event.Message; strings.TrimSpace(raw) != "" {
		text := raw
		if s.text.Len() > 0 && !strings.HasSuffix(s.text.String(), "\n") {
			text = "\n\n" + text
		}
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		s.text.WriteString(text)
		tail := raw
		if s.tailText.Len() > 0 && !strings.HasSuffix(s.tailText.String(), "\n") {
			tail = "\n\n" + tail
		}
		if !strings.HasSuffix(tail, "\n") {
			tail += "\n"
		}
		s.tailText.WriteString(tail)
		s.obs.Text(text)
	}
}

func runnerLifecycleMessage(message string) bool {
	switch strings.ToLower(strings.TrimSpace(message)) {
	case "permission granted", "permission denied", "turn steered":
		return true
	default:
		return false
	}
}

// reasoningDelta recognizes the normalized reasoning payload emitted by
// adapters that forward model thinking separately from assistant prose.
func reasoningDelta(data json.RawMessage) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	var rec struct {
		Type  string  `json:"type"`
		Delta *string `json:"delta"`
	}
	if json.Unmarshal(data, &rec) != nil || (rec.Type != "railgrid.reasoning" && rec.Type != "railgrid.reasoning_delta") || rec.Delta == nil {
		return "", false
	}
	return *rec.Delta, true
}

func parsePlanUpdate(data json.RawMessage) (PlanUpdate, bool) {
	if len(data) == 0 {
		return PlanUpdate{}, false
	}
	var rec struct {
		Type     string      `json:"type"`
		PlanID   string      `json:"planId"`
		PlanType string      `json:"planType"`
		Title    string      `json:"title"`
		Entries  []PlanEntry `json:"entries"`
		Content  string      `json:"content"`
		Path     string      `json:"path"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Type != "railgrid.plan" {
		return PlanUpdate{}, false
	}
	planType := strings.ToLower(strings.TrimSpace(rec.PlanType))
	if planType == "" {
		if strings.TrimSpace(rec.Content) != "" && len(rec.Entries) == 0 {
			planType = "markdown"
		} else {
			planType = "items"
		}
	}
	return PlanUpdate{
		PlanID:   strings.TrimSpace(rec.PlanID),
		PlanType: planType,
		Title:    strings.TrimSpace(rec.Title),
		Entries:  rec.Entries,
		Content:  rec.Content,
		Path:     strings.TrimSpace(rec.Path),
	}, true
}

func parsePlanRemoved(data json.RawMessage) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	var rec struct {
		Type   string `json:"type"`
		PlanID string `json:"planId"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Type != "railgrid.plan_removed" {
		return "", false
	}
	return strings.TrimSpace(rec.PlanID), true
}

func modeUpdate(data json.RawMessage) (string, bool, bool) {
	if len(data) == 0 {
		return "", false, false
	}
	var rec struct {
		Type     string `json:"type"`
		Mode     string `json:"mode"`
		InPrompt bool   `json:"inPrompt"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Type != "railgrid.mode" {
		return "", false, false
	}
	return strings.TrimSpace(rec.Mode), rec.InPrompt, true
}

func configOptionsUpdate(data json.RawMessage) ([]ConfigOption, bool, bool) {
	if len(data) == 0 {
		return nil, false, false
	}
	var rec struct {
		Type     string         `json:"type"`
		Options  []ConfigOption `json:"options"`
		InPrompt bool           `json:"inPrompt"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Type != "railgrid.config_options" {
		return nil, false, false
	}
	return rec.Options, rec.InPrompt, true
}

func availableCommandsUpdate(data json.RawMessage) ([]AvailableCommand, bool) {
	if len(data) == 0 {
		return nil, false
	}
	var rec struct {
		Type     string             `json:"type"`
		Commands []AvailableCommand `json:"commands"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Type != "railgrid.available_commands" {
		return nil, false
	}
	return rec.Commands, true
}

func sessionTitleUpdate(data json.RawMessage) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	var rec struct {
		Type  string `json:"type"`
		Title string `json:"title"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Type != "railgrid.session_title" {
		return "", false
	}
	return strings.TrimSpace(rec.Title), true
}

func focusUpdate(data json.RawMessage) (string, bool, bool) {
	if len(data) == 0 {
		return "", false, false
	}
	var rec struct {
		Type  string `json:"type"`
		Focus string `json:"focus"`
		Clear bool   `json:"clear"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Type != "railgrid.focus" {
		return "", false, false
	}
	return strings.TrimSpace(rec.Focus), rec.Clear, true
}

func contextUsageUpdate(data json.RawMessage) (ContextUsage, bool) {
	if len(data) == 0 {
		return ContextUsage{}, false
	}
	var rec struct {
		Type         string `json:"type"`
		Used         int64  `json:"used"`
		Size         int64  `json:"size"`
		InputTokens  int64  `json:"inputTokens"`
		OutputTokens int64  `json:"outputTokens"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Type != "railgrid.context_usage" {
		return ContextUsage{}, false
	}
	return ContextUsage{
		Used:         rec.Used,
		Size:         rec.Size,
		InputTokens:  rec.InputTokens,
		OutputTokens: rec.OutputTokens,
	}, true
}

// codexMessageDelta recognizes the data shape Codex's app-server emits for
// item/agentMessage/delta. The type field was flattened to runner progress by
// the adapter boundary, so this payload is how the normalizer distinguishes a
// text fragment from ordinary progress prose.
func codexMessageDelta(data json.RawMessage) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	var rec struct {
		Delta *string `json:"delta"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Delta == nil {
		return "", false
	}
	return *rec.Delta, true
}

// codexSessionStarted recognizes the thread/start result in the Codex
// app-server protocol. runner preserves its payload while normalizing the
// adapter's lifecycle event to progress.
func codexSessionStarted(data json.RawMessage) bool {
	if len(data) == 0 {
		return false
	}
	var rec struct {
		Thread json.RawMessage `json:"thread"`
	}
	if json.Unmarshal(data, &rec) != nil {
		return false
	}
	return len(rec.Thread) > 0 && strings.TrimSpace(string(rec.Thread)) != "null"
}

// claudeSessionStarted recognises the Claude Code harness's session event,
// whose payload is the stream's raw system/init record.
func claudeSessionStarted(data json.RawMessage) bool {
	if len(data) == 0 {
		return false
	}
	var rec struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
	}
	if json.Unmarshal(data, &rec) != nil {
		return false
	}
	return rec.Type == "system" && rec.Subtype == "init"
}

func (s *stream) observeClarification(event runner.Event) {
	if s.clarificationFromReceipt {
		// Inspect's current receipt outranks retained needs_input events, which
		// may include earlier questions when recovery starts before their cursor.
		return
	}
	// A needs_input event replaces an earlier event-derived fallback. Recovery
	// can replay several parks after an old checkpoint; the last one is current.
	s.clarification = nil
	if c, ok := clarificationOf(event.Data); ok {
		s.clarification = c
		return
	}
	if msg := strings.TrimSpace(event.Message); msg != "" {
		s.clarification = &runner.Clarification{Text: msg}
	}
}

func mergeToolMeta(base, next ToolMeta) ToolMeta {
	if next.Title != "" {
		base.Title = next.Title
	}
	if next.Kind != "" {
		base.Kind = next.Kind
	}
	if len(next.Locations) > 0 {
		base.Locations = next.Locations
	}
	if len(next.Diffs) > 0 {
		base.Diffs = harness.MergeToolDiffs(base.Diffs, next.Diffs)
	}
	return base
}

// tool announces a tool item, once as a start and once as an end.
func (s *stream) tool(item harnessItem) {
	seen, known := s.tools[item.ID]
	if !known {
		seen = toolInFlight{name: item.Name, args: item.Args, meta: item.Meta}
		if !item.Done && item.Result != "" {
			seen.output = item.Result
		}
		s.tools[item.ID] = seen
		s.tailText.Reset()
		if tmo, ok := s.obs.(ToolMetaObserver); ok {
			tmo.ToolStartWithMeta(item.ID, item.Name, item.Args, item.Meta)
		} else {
			s.obs.ToolStart(item.ID, item.Name, item.Args)
		}
		seen = s.tools[item.ID]
		if !item.Done && seen.output != "" {
			if tuo, ok := s.obs.(ToolUpdateObserver); ok {
				tuo.ToolUpdate(item.ID, seen.name, seen.args, seen.meta, seen.output)
			}
		}
	} else {
		prevMeta := seen.meta
		prevName := seen.name
		prevArgs := seen.args
		seen.meta = mergeToolMeta(seen.meta, item.Meta)
		if item.Name != "" && (seen.name == "" || (item.Meta.Title != "" && item.Meta.Title != prevMeta.Title) || seen.name == "tool") {
			seen.name = item.Name
		}
		if item.Args != "" && (seen.args == "" || item.Args != seen.args) {
			seen.args = item.Args
		}
		s.tools[item.ID] = seen
		if !item.Done && !seen.ended {
			metaChanged := seen.meta.Title != prevMeta.Title ||
				seen.meta.Kind != prevMeta.Kind ||
				len(seen.meta.Locations) != len(prevMeta.Locations) ||
				len(seen.meta.Diffs) != len(prevMeta.Diffs)
			if !metaChanged && len(seen.meta.Locations) > 0 {
				for i := range seen.meta.Locations {
					if seen.meta.Locations[i].Path != prevMeta.Locations[i].Path ||
						(seen.meta.Locations[i].Line == nil) != (prevMeta.Locations[i].Line == nil) ||
						(seen.meta.Locations[i].Line != nil && *seen.meta.Locations[i].Line != *prevMeta.Locations[i].Line) {
						metaChanged = true
						break
					}
				}
			}
			if !metaChanged && len(seen.meta.Diffs) > 0 {
				for i := range seen.meta.Diffs {
					if seen.meta.Diffs[i] != prevMeta.Diffs[i] {
						metaChanged = true
						break
					}
				}
			}
			outputChanged := item.Result != "" && item.Result != seen.output
			if outputChanged {
				seen.output = item.Result
			}
			s.tools[item.ID] = seen
			changed := metaChanged || seen.name != prevName || seen.args != prevArgs || outputChanged
			if changed {
				if tuo, ok := s.obs.(ToolUpdateObserver); ok {
					tuo.ToolUpdate(item.ID, seen.name, seen.args, seen.meta, seen.output)
				}
			}
		}
	}
	if !item.Done || seen.ended {
		return
	}
	seen.ended = true
	s.tools[item.ID] = seen
	s.toolDuration += item.Duration
	result := item.Result
	if result == "" {
		result = seen.output
	}
	s.obs.ToolEnd(ToolResult{
		ID: item.ID, Name: seen.name, Args: seen.args,
		Result: result, Failed: item.Failed, ExitCode: item.ExitCode, Duration: item.Duration,
		Meta: seen.meta,
	})
}

// endOpenTools closes any tool the stream never reported finishing, so a
// transcript does not keep a call open forever because the attempt ended
// between an item's start and its completion.
func (s *stream) endOpenTools() {
	for id, t := range s.tools {
		if t.ended {
			continue
		}
		t.ended = true
		s.tools[id] = t
		s.obs.ToolEnd(ToolResult{ID: id, Name: t.name, Args: t.args,
			Result: "the attempt ended before this tool call reported a result", Failed: true, OutcomeUnknown: true,
			Meta: t.meta})
	}
}

// ---- payload readers ---------------------------------------------------------
//
// Every reader below is tolerant by construction: it decodes the subset it
// understands and reports "not mine" for anything else. Harness stream formats
// gain record types between releases, and a turn that failed because a payload
// grew a field would be worse than a turn whose progress was a little coarser.

// resultRecord recognises a harness result record and returns its final text.
// Claude Code's `result` record is the shape; `type` is read only to avoid
// mistaking some other record that happens to carry a "result" key.
func resultRecord(data json.RawMessage) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	var rec struct {
		Type       string          `json:"type"`
		ResultText json.RawMessage `json:"result"`
	}
	if json.Unmarshal(data, &rec) != nil {
		return "", false
	}
	if rec.Type != "result" {
		return "", false
	}
	var text string
	if len(rec.ResultText) > 0 {
		// `result` is a string on a normal turn and an object on some error
		// subtypes; only the string form is an answer.
		_ = json.Unmarshal(rec.ResultText, &text)
	}
	return text, true
}

// turnCompletion recognises a Codex turn/completed payload.
func turnCompletion(data json.RawMessage) bool {
	if len(data) == 0 {
		return false
	}
	var rec struct {
		Turn *turnEnvelope `json:"turn"`
	}
	if json.Unmarshal(data, &rec) != nil {
		return false
	}
	return rec.Turn != nil
}

// observeCodexTurn tracks the app-server turn boundary and its measured whole
// turn duration. Tool durations are subtracted when the assistant boundary is
// reported so the caller's worked-time accumulator does not double-count
// command execution.
func (s *stream) observeCodexTurn(data json.RawMessage) {
	if len(data) == 0 {
		return
	}
	var rec struct {
		Turn *turnEnvelope `json:"turn"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Turn == nil {
		return
	}
	switch strings.ToLower(strings.TrimSpace(rec.Turn.Status)) {
	case "inprogress", "in_progress", "running", "started", "completed":
		s.turnStarted = true
	}
	if strings.EqualFold(strings.TrimSpace(rec.Turn.Status), "completed") {
		if duration := durationFromMillis(rec.Turn.DurationMS); duration > 0 {
			s.turnDuration = duration
		}
	}
}

// codexTurnStarted recognizes the event payload the Codex adapter emits for
// turn/started. The runner flattens its type to progress, so the thread, turn id
// and in-progress status are the remaining marker. Repeated in-progress records
// for the same turn do not reset duration accounting.
func codexTurnStarted(data json.RawMessage) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	var rec struct {
		ThreadID string `json:"threadId"`
		Turn     struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"turn"`
	}
	if json.Unmarshal(data, &rec) != nil || strings.TrimSpace(rec.ThreadID) == "" {
		return "", false
	}
	if !strings.EqualFold(strings.TrimSpace(rec.Turn.Status), "inProgress") {
		return "", false
	}
	turnID := strings.TrimSpace(rec.Turn.ID)
	return turnID, turnID != ""
}

// harnessItem is one tool call as a harness reported it.
type harnessItem struct {
	ID       string
	Name     string
	Args     string
	Result   string
	Duration time.Duration
	ExitCode *int64
	Meta     ToolMeta
	Done     bool
	Failed   bool
}

// toolItemTypes are the item types that ARE a tool call. Anything else an item
// payload can be (an assistant message, a reasoning block) is not one, and
// announcing it as a tool would put prose in a transcript's tool column.
var toolItemTypes = map[string]bool{ //nolint:gochecknoglobals // immutable type table
	"command_execution": true,
	"commandExecution":  true,
	"file_change":       true,
	"fileChange":        true,
	"mcp_tool_call":     true,
	"mcpToolCall":       true,
	"tool_call":         true,
	"toolCall":          true,
	"web_search":        true,
	"webSearch":         true,
}

// toolItem recognises an item payload that describes a tool call.
func toolItem(data json.RawMessage) (harnessItem, bool) {
	if len(data) == 0 {
		return harnessItem{}, false
	}
	var rec struct {
		Item *struct {
			ID               string         `json:"id"`
			Type             string         `json:"type"`
			Name             string         `json:"name"`
			Title            string         `json:"title"`
			Kind             string         `json:"kind"`
			Tool             string         `json:"tool"`
			Command          string         `json:"command"`
			Status           string         `json:"status"`
			Output           string         `json:"output"`
			Result           string         `json:"result"`
			AggregatedOutput string         `json:"aggregatedOutput"`
			Locations        []ToolLocation `json:"locations"`
			Diffs            []ToolDiff     `json:"diffs"`
			ExitCode         *int64         `json:"exitCode"`
			CLIExitCode      *int64         `json:"exit_code"`
			DurationMS       *int64         `json:"durationMs"`
		} `json:"item"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Item == nil {
		return harnessItem{}, false
	}
	if !toolItemTypes[rec.Item.Type] {
		return harnessItem{}, false
	}
	item := harnessItem{
		ID:       strings.TrimSpace(rec.Item.ID),
		Name:     firstNonEmpty(rec.Item.Name, rec.Item.Tool, rec.Item.Type),
		Args:     strings.TrimSpace(rec.Item.Command),
		Result:   firstNonBlank(rec.Item.AggregatedOutput, rec.Item.Output, rec.Item.Result),
		Duration: durationFromMillis(rec.Item.DurationMS),
		Meta: ToolMeta{
			Title:     strings.TrimSpace(rec.Item.Title),
			Kind:      strings.ToLower(strings.TrimSpace(rec.Item.Kind)),
			Locations: rec.Item.Locations,
			Diffs:     rec.Item.Diffs,
		},
	}
	if item.ID == "" {
		// Without an id there is nothing to correlate a start with an end, so
		// the item is reported as one completed call rather than as a call that
		// never finishes.
		item.ID = item.Name
		item.Done = true
	}
	switch strings.ToLower(strings.TrimSpace(rec.Item.Status)) {
	case "completed", "success", "succeeded", "done":
		item.Done = true
	case "failed", "error", "aborted", "cancelled", "canceled", "stopped":
		item.Done, item.Failed = true, true
	}
	exitCode := rec.Item.ExitCode
	if exitCode == nil {
		exitCode = rec.Item.CLIExitCode
	}
	if exitCode != nil {
		item.ExitCode = exitCode
		item.Failed = item.Failed || *exitCode != 0
		if rec.Item.Type == "commandExecution" || rec.Item.Type == "command_execution" {
			item.Done = true
		}
	}
	return item, true
}

// clarificationOf reads a clarification out of a needs_input payload.
func clarificationOf(data json.RawMessage) (*runner.Clarification, bool) {
	if len(data) == 0 {
		return nil, false
	}
	var rec struct {
		Clarification *runner.Clarification `json:"clarification"`
		Question      string                `json:"question"`
		Prompt        string                `json:"prompt"`
		ID            string                `json:"id"`
	}
	if json.Unmarshal(data, &rec) != nil {
		return nil, false
	}
	if rec.Clarification != nil && strings.TrimSpace(rec.Clarification.Text) != "" {
		return rec.Clarification, true
	}
	if text := firstNonEmpty(rec.Question, rec.Prompt); text != "" {
		return &runner.Clarification{ID: rec.ID, Text: text}, true
	}
	return nil, false
}

// observeUsage adds whatever a payload reported spending.
//
// Claude Code's result record carries both tokens and a price it was charged;
// Codex reports tokens and no price. Where there is no cost the cost stays
// zero — see Usage.
func (s *stream) observeUsage(data json.RawMessage) {
	if len(data) == 0 {
		return
	}
	var rec struct {
		TotalCostUSD *float64      `json:"total_cost_usd"`
		CostUSD      *float64      `json:"cost_usd"`
		Usage        *tokenCounts  `json:"usage"`
		Turn         *turnEnvelope `json:"turn"`
		TokenUsage   *tokenUsage   `json:"tokenUsage"`
	}
	if json.Unmarshal(data, &rec) != nil {
		return
	}
	if rec.TokenUsage != nil {
		s.observeCodexUsage(rec.TokenUsage)
		return
	}
	counts := rec.Usage
	if counts == nil && rec.Turn != nil {
		counts = rec.Turn.Usage
	}
	if counts != nil {
		s.usage.InputTokens += counts.input()
		s.usage.OutputTokens += counts.output()
	}
	cost := rec.TotalCostUSD
	if cost == nil {
		cost = rec.CostUSD
	}
	if cost == nil && rec.Turn != nil {
		cost = rec.Turn.TotalCostUSD
	}
	if cost != nil && *cost > 0 && !math.IsInf(*cost, 0) && !math.IsNaN(*cost) {
		s.usage.CostMicros += int64(math.Round(*cost * 1e6))
	}
}

// observeCodexUsage adds each distinct model-call update once. tokenUsage.last
// is for one model call; total is cumulative across a native thread and is used
// only to detect duplicate updates and identify a new call.
func (s *stream) observeCodexUsage(usage *tokenUsage) {
	if !s.turnStarted || usage == nil || usage.Last == nil {
		return
	}
	if total, ok := usage.Total.cumulativeTokens(); ok {
		if s.codexTotalSeen && total <= s.codexTotalTokens {
			return
		}
		s.codexTotalTokens, s.codexTotalSeen = total, true
	} else {
		// Older app-server versions may omit total. De-duplicate identical
		// last-call reports rather than billing a repeated notification twice.
		raw, err := json.Marshal(usage.Last)
		if err != nil || string(raw) == s.codexLast {
			return
		}
		s.codexLast = string(raw)
	}
	s.usage.InputTokens += usage.Last.input()
	s.usage.OutputTokens += usage.Last.output()
}

type turnEnvelope struct {
	Status       string       `json:"status"`
	DurationMS   *int64       `json:"durationMs"`
	Usage        *tokenCounts `json:"usage"`
	TotalCostUSD *float64     `json:"total_cost_usd"`
}

// tokenUsage is the Codex app-server's last-model-call report plus the
// cumulative native-thread total. The normalizer bills each last-call update
// once and uses total only to recognize a repeated update.
type tokenUsage struct {
	Last  *tokenCounts `json:"last"`
	Total *tokenCounts `json:"total"`
}

// tokenCounts reads both spellings. Claude's snake_case cache fields are
// additive to input_tokens; Codex's camelCase cached/reasoning fields are
// subsets of inputTokens/outputTokens and are intentionally not added again.
type tokenCounts struct {
	TotalTokens       *int64 `json:"totalTokens"`
	InputTokens       *int64 `json:"input_tokens"`
	OutputTokens      *int64 `json:"output_tokens"`
	InputTokensCamel  *int64 `json:"inputTokens"`
	OutputTokensCamel *int64 `json:"outputTokens"`
	// Cache reads and writes are input tokens the harness was charged for, so
	// they are counted as input rather than dropped.
	CacheCreation *int64 `json:"cache_creation_input_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
}

func (t *tokenCounts) input() int64 {
	return deref(t.InputTokens) + deref(t.InputTokensCamel) +
		deref(t.CacheCreation) + deref(t.CacheRead)
}

func (t *tokenCounts) output() int64 {
	return deref(t.OutputTokens) + deref(t.OutputTokensCamel)
}

func (t *tokenCounts) cumulativeTokens() (int64, bool) {
	if t == nil {
		return 0, false
	}
	if t.TotalTokens != nil && *t.TotalTokens >= 0 {
		return *t.TotalTokens, true
	}
	if t.InputTokens != nil || t.OutputTokens != nil || t.InputTokensCamel != nil || t.OutputTokensCamel != nil {
		return t.input() + t.output(), true
	}
	return 0, false
}

func deref(v *int64) int64 {
	if v == nil || *v < 0 {
		return 0
	}
	return *v
}

func durationFromMillis(value *int64) time.Duration {
	if value == nil || *value <= 0 {
		return 0
	}
	const maxDurationMillis = int64(1<<63-1) / int64(time.Millisecond)
	if *value > maxDurationMillis {
		return time.Duration(1<<63 - 1)
	}
	return time.Duration(*value) * time.Millisecond
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// firstNonBlank returns the original content so command output keeps its
// leading and trailing whitespace, including a final newline.
func firstNonBlank(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
