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

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
)

// pendingSteer is a steering message drained from the assistant store that has
// not yet been accepted by the runner. RequestID is preserved across retries.
type pendingSteer struct {
	RequestID    string `json:"requestID"`
	Instructions string `json:"instructions"`
}

// state is the checkpoint: where the attempt stands, and the park it waits
// on. The runner holds the transcript; the snapshot is the dispatch
// normalizer at the cursor, so a rejoin neither re-reports nor re-bills what
// was already seen.
type state struct {
	// Address is the runner the attempt runs on.
	Address       string            `json:"address"`
	Repository    bool              `json:"repository,omitempty"`
	Snapshot      dispatch.Snapshot `json:"snapshot"`
	Park          *park             `json:"park,omitempty"`
	PendingSteers []pendingSteer    `json:"pendingSteers,omitempty"`
}

// park is what a parked turn waits on.
type park struct {
	Kind assistant.RequestKind `json:"kind"`
	// ID is the runner's id of the question or prompt, which may be empty
	// for a question; CallID is the engine's, never empty.
	ID     string `json:"id,omitempty"`
	CallID string `json:"callID"`
}

// answers reports whether the receipt still waits on this park, so an answer
// to it may be sent.
func (p *park) answers(receipt runner.Receipt) bool {
	if receipt.Permission != nil {
		return p.Kind == assistant.RequestApproval && p.ID != "" && p.ID == receipt.Permission.ID
	}
	if p.Kind != assistant.RequestInput {
		return false
	}
	if receipt.Clarification == nil || receipt.Clarification.ID == "" {
		return p.ID == ""
	}
	return p.ID == receipt.Clarification.ID
}

// session is the session state: the runner task the session is, the epoch
// its latest turn claimed, and the harness session the next turn continues.
// None of it is secret.
type session struct {
	TaskID    string `json:"taskID"`
	Epoch     uint64 `json:"epoch"`
	TurnID    string `json:"turnID,omitempty"`
	AttemptID string `json:"attemptID,omitempty"`
	// SessionID is the harness's own, as the last receipt reported it.
	SessionID string `json:"sessionID,omitempty"`
	// Address is the runner SessionID belongs to.
	Address string `json:"address,omitempty"`
	// HasTurn records whether at least one prompt turn has started in SessionID.
	HasTurn bool `json:"hasTurn,omitempty"`
	// PreOpened marks a logical session created via EnsureSession before its
	// first prompt turn has actually been accepted by the runner.
	PreOpened bool `json:"preOpened,omitempty"`
	// FolderWorkspace records the resolved local folder binding (branch, workdir, mode).
	FolderWorkspace *runner.FolderWorkspaceReceipt `json:"folderWorkspace,omitempty"`
}

func (s session) hasPromptedTurn() bool {
	if s.SessionID == "" {
		return false
	}
	return s.HasTurn || (s.Epoch > 0 && !s.PreOpened)
}

// sessionKey is this runtime's key in the session state, which other
// runtimes of the session may share.
const sessionKey = "harness"

func readSession(raw json.RawMessage) (session, map[string]json.RawMessage, error) {
	others := map[string]json.RawMessage{}
	if len(raw) == 0 {
		return session{}, others, nil
	}
	if err := json.Unmarshal(raw, &others); err != nil {
		// Not an object: no runtime of the kind that shares it wrote it.
		return session{}, map[string]json.RawMessage{}, nil
	}
	var s session
	if own := others[sessionKey]; len(own) > 0 {
		if err := json.Unmarshal(own, &s); err != nil {
			return session{}, nil, fmt.Errorf("harness runtime: reading the session state: %w", err)
		}
	}
	return s, others, nil
}

func (t *run) saveSession(ctx context.Context) error {
	own, err := json.Marshal(t.session)
	if err != nil {
		return err
	}
	t.others[sessionKey] = own
	raw, err := json.Marshal(t.others)
	if err != nil {
		return err
	}
	return t.sink.SessionState(ctx, raw)
}

// observeSession records the harness session a receipt reported, which the
// next turn continues. Losing it costs the next turn its memory, not its
// correctness, so a failure to write it is not the turn's.
func (t *run) observeSession(ctx context.Context, pos dispatch.Position) {
	if t.cfg.Repository != nil || pos.SessionID == "" || pos.TaskID != t.session.TaskID ||
		(pos.SessionID == t.session.SessionID && t.session.Address == t.address && t.session.HasTurn) {
		return
	}
	t.session.SessionID, t.session.Address, t.session.HasTurn = pos.SessionID, t.address, true
	_ = t.saveSession(ctx)
}

func (t *run) observeFolderWorkspace(ctx context.Context, fw *runner.FolderWorkspaceReceipt) {
	if fw == nil || t.cfg.Repository != nil {
		return
	}
	cur, _ := json.Marshal(t.session.FolderWorkspace)
	next, err := json.Marshal(fw)
	if err != nil || string(cur) == string(next) {
		return
	}
	copy := *fw
	copy.AdditionalFolders = append([]runner.ResolvedFolderRef(nil), fw.AdditionalFolders...)
	t.session.FolderWorkspace = &copy
	_ = t.saveSession(ctx)
}

// stateWithSteers renders a checkpoint. A snapshot taken mid-stream carries the
// cursor only; the attempt's coordinates are the turn's.
func (t *run) stateWithSteers(snapshot dispatch.Snapshot, p *park, pending []pendingSteer) (json.RawMessage, error) {
	pos := &snapshot.Position
	pos.TaskID = firstNonEmpty(pos.TaskID, t.pos.TaskID)
	pos.AttemptID = firstNonEmpty(pos.AttemptID, t.pos.AttemptID)
	pos.SessionID = firstNonEmpty(pos.SessionID, t.pos.SessionID)
	if pos.Epoch == 0 {
		pos.Epoch = t.pos.Epoch
	}
	return json.Marshal(state{
		Address:       t.address,
		Repository:    t.cfg.Repository != nil,
		Snapshot:      snapshot,
		Park:          p,
		PendingSteers: pending,
	})
}

func (t *run) checkpoint(ctx context.Context, snapshot dispatch.Snapshot, p *park) error {
	t.steerCkptMu.Lock()
	defer t.steerCkptMu.Unlock()
	raw, err := t.stateWithSteers(snapshot, p, t.snapshotPendingSteers())
	if err != nil {
		return err
	}
	return t.sink.Checkpoint(ctx, raw)
}

// taskID is the session's runner task: the owner's name for a reader, and a
// digest of the whole scope, so a recreated owner or another workspace never
// shares a task.
func taskID(turn runtime.Turn) string {
	return TaskIDForSession(turn.Scope, turn.SessionID)
}

// TaskIDForSession returns the canonical runner taskID for an assistant session.
func TaskIDForSession(scope assistant.Scope, sessionID string) string {
	return identifier(scope.Owner+"-"+sessionID, strings.Join([]string{scope.Cluster, scope.OwnerKind, scope.Owner, scope.OwnerUID, sessionID}, "/"))
}

// AddressForEdge returns the canonical runner address for e.
func AddressForEdge(e client.EdgeRef) string {
	return address(e)
}

var lowerInputIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

func shortDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

// InputFileID maps a raw attachment identifier to a lowercase runner
// input-file identifier (^[a-z0-9][a-z0-9._-]{0,127}$). Valid lowercase IDs
// pass through unchanged; others are deterministically sanitized with a
// SHA-256 suffix over the original ID so distinct or differently-cased IDs
// cannot collide case-insensitively on the runner.
func InputFileID(raw string) string {
	if lowerInputIDPattern.MatchString(raw) {
		return raw
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
		case (r >= 'a' && r <= 'z'), (r >= '0' && r <= '9'), r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	prefix := b.String()
	if prefix == "" || (prefix[0] < 'a' || prefix[0] > 'z') && (prefix[0] < '0' || prefix[0] > '9') {
		prefix = "a" + prefix
	}
	return clip(prefix, 128-17) + "-" + shortDigest(raw)
}

// identifier renders raw as a runner/v1 identifier,
// ^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$, with a digest of salt appended when
// one is given, and of raw when raw has to be shortened.
func identifier(raw, salt string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := b.String()
	if out == "" || !isAlnum(out[0]) {
		out = "x" + out
	}
	switch {
	case salt != "":
		return clip(out, 128-17) + "-" + shortDigest(salt)
	case len(out) > 128:
		return clip(out, 128-17) + "-" + shortDigest(raw)
	}
	return out
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// systemPrompt collects Railgrid's session-invariant standing instructions and
// any system messages for transmission over the harness's native systemPrompt
// channel. Per-turn context (such as /slash-selected skills, attachments, and
// annotations) is passed separately via Config.TurnInstructions so warm pooled
// sessions do not churn their SessionFingerprint across turns.
func systemPrompt(system []string, messages []runtime.Message) string {
	var parts []string
	for _, part := range system {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	for _, m := range messages {
		if m.Role == runtime.RoleSystem {
			if trimmed := strings.TrimSpace(m.Content); trimmed != "" {
				parts = append(parts, trimmed)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

// instructions renders the conversation turn text sent as the user prompt,
// optionally prefixed with turn-scoped instructions (before [the user says]).
// Standing/system instructions are sent separately via systemPrompt. A harness
// continuing its session remembers the conversation, and is sent only what it
// has not seen: the user's words since its last answer.
func instructions(messages []runtime.Message, continuing bool, turnInstructions ...string) string {
	if continuing {
		from := len(messages)
		for from > 0 && messages[from-1].Role == runtime.RoleUser {
			from--
		}
		messages = messages[from:]
	}
	var b strings.Builder
	write := func(label, content string) {
		if content = strings.TrimSpace(content); content == "" {
			return
		}
		b.WriteString(label)
		b.WriteString("\n")
		b.WriteString(content)
		b.WriteString("\n\n")
	}
	for _, m := range messages {
		switch m.Role {
		case runtime.RoleSystem:
			continue
		case runtime.RoleAssistant:
			write("[you said earlier]", m.Content)
		case runtime.RoleTool:
			write("[tool result from earlier]", m.Content)
		default:
			write("[the user says]", m.Content)
		}
	}
	body := strings.TrimSpace(b.String())
	if body == "" {
		return ""
	}
	var prefix []string
	for _, part := range turnInstructions {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			prefix = append(prefix, trimmed)
		}
	}
	if len(prefix) == 0 {
		return body
	}
	return strings.Join(prefix, "\n\n") + "\n\n" + body
}

// usageOf is what the attempt reported spending. A harness does not say
// whether it reported every response, so tokens are partial; a cost is the
// harness's own or none, never estimated from a guessed price.
func usageOf(u dispatch.Usage) assistant.Usage {
	out := assistant.Usage{
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, USDMicros: u.CostMicros,
		Completeness: assistant.UsageUnavailable, CostBasis: assistant.CostUnavailable,
	}
	if u.InputTokens > 0 || u.OutputTokens > 0 || u.CostMicros > 0 {
		out.Completeness = assistant.UsagePartial
	}
	if u.CostMicros > 0 {
		out.CostBasis = assistant.CostProviderReported
	}
	return out
}

// observer reports the attempt's stream to the sink. A sink failure is kept
// and stops the follow at its next safe point.
type observer struct {
	dispatch.Noop
	t   *run
	ctx context.Context
	// open are the calls this follow saw start and not end; nil on a
	// rejoin, whose earlier calls the dispatch normalizer closes itself.
	open          map[string]dispatch.ToolResult
	seenSubagents map[string]bool
	// pending is text since the last message boundary.
	pending  strings.Builder
	duration time.Duration
	err      error
}

func (t *run) observer(ctx context.Context, fresh bool) *observer {
	o := &observer{t: t, ctx: ctx}
	if fresh {
		o.open = map[string]dispatch.ToolResult{}
	}
	return o
}

func (o *observer) seedSubagents(ids []string) {
	if len(ids) == 0 {
		return
	}
	if o.seenSubagents == nil {
		o.seenSubagents = make(map[string]bool, len(ids))
	}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			o.seenSubagents[id] = true
		}
	}
}

func (o *observer) note(err error) {
	if err != nil && o.err == nil {
		o.err = err
	}
}

// PlanEvent, ModeEvent, ConfigOptionsEvent, AvailableCommandsEvent, FocusEvent,
// and ContextUsageEvent are journal extension events emitted for standard ACP
// session metadata updates.
const (
	PlanEvent              assistant.EventType = "x.agents.plan"
	PlanRemovedEvent       assistant.EventType = "x.agents.plan_removed"
	ModeEvent              assistant.EventType = "x.agents.mode"
	ConfigOptionsEvent     assistant.EventType = "x.agents.config_options"
	AvailableCommandsEvent assistant.EventType = "x.agents.available_commands"
	FocusEvent             assistant.EventType = "x.agents.focus"
	ContextUsageEvent      assistant.EventType = "x.agents.context_usage"
)

func toRuntimeLocations(locs []dispatch.ToolLocation) []runtime.ToolLocation {
	if len(locs) == 0 {
		return nil
	}
	out := make([]runtime.ToolLocation, len(locs))
	for i, l := range locs {
		var line *int
		if l.Line != nil {
			v := *l.Line
			line = &v
		}
		out[i] = runtime.ToolLocation{Path: l.Path, Line: line}
	}
	return out
}

func toRuntimeDiffs(diffs []dispatch.ToolDiff) []runtime.ToolDiff {
	if len(diffs) == 0 {
		return nil
	}
	out := make([]runtime.ToolDiff, len(diffs))
	for i, d := range diffs {
		out[i] = runtime.ToolDiff{Path: d.Path, Additions: d.Additions, Deletions: d.Deletions}
	}
	return out
}

func toRuntimeMeta(meta dispatch.ToolMeta) *runtime.ToolMeta {
	locs := toRuntimeLocations(meta.Locations)
	diffs := toRuntimeDiffs(meta.Diffs)
	if len(locs) == 0 && len(diffs) == 0 {
		return nil
	}
	return &runtime.ToolMeta{Locations: locs, Diffs: diffs}
}

var (
	_ dispatch.ReasoningObserver               = (*observer)(nil)
	_ dispatch.ToolMetaObserver                = (*observer)(nil)
	_ dispatch.ToolUpdateObserver              = (*observer)(nil)
	_ dispatch.PlanObserver                    = (*observer)(nil)
	_ dispatch.PlanUpdateObserver              = (*observer)(nil)
	_ dispatch.ModeObserver                    = (*observer)(nil)
	_ dispatch.ModeTransitionObserver          = (*observer)(nil)
	_ dispatch.SessionMetaObserver             = (*observer)(nil)
	_ dispatch.ConfigOptionsTransitionObserver = (*observer)(nil)
	_ dispatch.SessionTitleObserver            = (*observer)(nil)
	_ dispatch.FocusObserver                   = (*observer)(nil)
	_ dispatch.ContextUsageObserver            = (*observer)(nil)
)

func (o *observer) Text(delta string) {
	o.t.sink.Delta(delta)
	o.pending.WriteString(delta)
}

func (o *observer) Reasoning(delta string) {
	o.t.sink.Reasoning(delta)
}

func (o *observer) Plan(entries []dispatch.PlanEntry) {
	o.PlanUpdate(dispatch.PlanUpdate{PlanType: "items", Entries: entries})
}

func (o *observer) PlanUpdate(plan dispatch.PlanUpdate) {
	es, ok := o.t.sink.(runtime.EventSink)
	if !ok {
		return
	}
	out := runtime.Plan{
		PlanID:   plan.PlanID,
		PlanType: plan.PlanType,
		Title:    plan.Title,
		Content:  plan.Content,
		Path:     plan.Path,
	}
	if out.PlanType == "" {
		if strings.TrimSpace(out.Content) != "" && len(plan.Entries) == 0 {
			out.PlanType = "markdown"
		} else {
			out.PlanType = "items"
		}
	}
	if out.PlanType != "markdown" {
		steps := make([]runtime.PlanStep, 0, len(plan.Entries))
		for _, entry := range plan.Entries {
			steps = append(steps, runtime.PlanStep{
				Content:  entry.Content,
				Status:   entry.Status,
				Priority: entry.Priority,
			})
		}
		var data []byte
		var err error
		if out.PlanID == "" && out.Title == "" && out.Path == "" {
			data, err = json.Marshal(struct {
				Steps []runtime.PlanStep `json:"steps"`
			}{Steps: steps})
		} else {
			data, err = json.Marshal(struct {
				PlanID   string             `json:"planId,omitempty"`
				PlanType string             `json:"planType,omitempty"`
				Title    string             `json:"title,omitempty"`
				Steps    []runtime.PlanStep `json:"steps"`
			}{PlanID: out.PlanID, PlanType: out.PlanType, Title: out.Title, Steps: steps})
		}
		if err != nil {
			o.note(err)
			return
		}
		o.note(es.Event(o.ctx, PlanEvent, data))
		return
	}
	data, err := json.Marshal(out)
	if err != nil {
		o.note(err)
		return
	}
	o.note(es.Event(o.ctx, PlanEvent, data))
}

func (o *observer) PlanRemoved(planID string) {
	es, ok := o.t.sink.(runtime.EventSink)
	if !ok {
		return
	}
	payload := struct {
		PlanID string `json:"planId,omitempty"`
	}{PlanID: strings.TrimSpace(planID)}
	data, err := json.Marshal(payload)
	if err != nil {
		o.note(err)
		return
	}
	o.note(es.Event(o.ctx, PlanRemovedEvent, data))
}

func (o *observer) Mode(mode string) {
	o.ModeChanged(mode, false)
}

func (o *observer) ModeChanged(mode string, inPrompt bool) {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return
	}
	if inPrompt && o.t.cfg.OnModeChanged != nil {
		o.t.cfg.OnModeChanged(o.ctx, mode)
	}
	es, ok := o.t.sink.(runtime.EventSink)
	if !ok {
		return
	}
	data, err := json.Marshal(struct {
		Mode string `json:"mode"`
	}{Mode: mode})
	if err != nil {
		o.note(err)
		return
	}
	o.note(es.Event(o.ctx, ModeEvent, data))
}

func (o *observer) ConfigOptions(options []dispatch.ConfigOption) {
	o.ConfigOptionsChanged(options, false)
}

func (o *observer) ConfigOptionsChanged(options []dispatch.ConfigOption, inPrompt bool) {
	if o.t.cfg.Repository != nil {
		return
	}
	if inPrompt && len(options) > 0 && o.t.cfg.OnConfigOptionsChanged != nil {
		o.t.cfg.OnConfigOptionsChanged(o.ctx, options)
	}
	es, ok := o.t.sink.(runtime.EventSink)
	if !ok || len(options) == 0 {
		return
	}
	data, err := json.Marshal(struct {
		Options []dispatch.ConfigOption `json:"options"`
	}{Options: options})
	if err != nil {
		return
	}
	// Informational metadata must never fail an otherwise healthy turn.
	_ = es.Event(o.ctx, ConfigOptionsEvent, data)
}

func (o *observer) AvailableCommands(commands []dispatch.AvailableCommand) {
	if o.t.cfg.Repository != nil {
		return
	}
	es, ok := o.t.sink.(runtime.EventSink)
	if !ok || commands == nil {
		return
	}
	data, err := json.Marshal(struct {
		Commands []dispatch.AvailableCommand `json:"commands"`
	}{Commands: commands})
	if err != nil {
		return
	}
	// Informational metadata must never fail an otherwise healthy turn.
	_ = es.Event(o.ctx, AvailableCommandsEvent, data)
}

func (o *observer) SessionTitle(title string) {
	title = strings.TrimSpace(title)
	if title == "" || o.t.cfg.OnSessionTitle == nil {
		return
	}
	o.t.cfg.OnSessionTitle(o.ctx, title)
}

func (o *observer) Focus(focus string) {
	focus = strings.TrimSpace(focus)
	if focus == "" {
		return
	}
	es, ok := o.t.sink.(runtime.EventSink)
	if !ok {
		return
	}
	data, err := json.Marshal(struct {
		Focus string `json:"focus"`
	}{Focus: focus})
	if err != nil {
		o.note(err)
		return
	}
	o.note(es.Event(o.ctx, FocusEvent, data))
}

func (o *observer) ContextUsage(usage dispatch.ContextUsage) {
	es, ok := o.t.sink.(runtime.EventSink)
	if !ok {
		return
	}
	data, err := json.Marshal(usage)
	if err != nil {
		o.note(err)
		return
	}
	o.note(es.Event(o.ctx, ContextUsageEvent, data))
}

func (o *observer) ToolUpdate(id, name, args string, meta dispatch.ToolMeta, output string) {
	if o.open != nil {
		o.open[id] = dispatch.ToolResult{ID: id, Name: name, Args: args, Meta: meta}
	}
	tus, ok := o.t.sink.(runtime.ToolUpdateSink)
	if !ok {
		return
	}
	o.note(tus.ToolUpdate(o.ctx, runtime.ToolCall{
		ID:        id,
		Name:      name,
		Arguments: args,
		Title:     meta.Title,
		Kind:      meta.Kind,
		Meta:      toRuntimeMeta(meta),
	}, output))
}

func (o *observer) ToolStart(id, name, args string) {
	o.ToolStartWithMeta(id, name, args, dispatch.ToolMeta{})
}

func (o *observer) ToolStartWithMeta(id, name, args string, meta dispatch.ToolMeta) {
	o.pending.Reset()
	if o.open != nil {
		o.open[id] = dispatch.ToolResult{ID: id, Name: name, Args: args, Meta: meta}
	}
	o.note(o.t.sink.ToolStart(o.ctx, runtime.ToolCall{
		ID:        id,
		Name:      name,
		Arguments: args,
		Title:     meta.Title,
		Kind:      meta.Kind,
		Meta:      toRuntimeMeta(meta),
	}))
}

func (o *observer) ToolEnd(r dispatch.ToolResult) {
	delete(o.open, r.ID)
	o.note(o.t.sink.ToolEnd(o.ctx, runtime.ToolResult{
		Call: runtime.ToolCall{
			ID:        r.ID,
			Name:      r.Name,
			Arguments: r.Args,
			Title:     r.Meta.Title,
			Kind:      r.Meta.Kind,
			Meta:      toRuntimeMeta(r.Meta),
		},
		Result:         r.Result,
		Error:          r.Failed,
		ExitCode:       r.ExitCode,
		OutcomeUnknown: r.OutcomeUnknown,
		Duration:       r.Duration,
	}))
}

// Message settles commentary as it completes, before the calls after it.
func (o *observer) Message(m dispatch.Message) {
	if m.Phase != string(assistant.PhaseCommentary) {
		return
	}
	o.pending.Reset()
	o.note(o.t.sink.AssistantMessage(o.ctx, runtime.AssistantMessage{Content: m.Content, Phase: assistant.PhaseCommentary, Model: o.t.model.Model}))
}

func (o *observer) Assistant(a dispatch.AssistantResult) { o.duration = a.Duration }

func (o *observer) Subagent(st dispatch.SubagentState) {
	sink, ok := o.t.sink.(runtime.SubagentSink)
	if !ok {
		return
	}
	if id := strings.TrimSpace(st.ID); id != "" {
		if o.seenSubagents == nil {
			o.seenSubagents = map[string]bool{}
		}
		if !o.seenSubagents[id] {
			o.seenSubagents[id] = true
			o.pending.Reset()
		}
	}
	steps := make([]runtime.SubagentStep, 0, len(st.Steps))
	for _, s := range st.Steps {
		var exitCode *int64
		if s.ExitCode != nil {
			v := *s.ExitCode
			exitCode = &v
		}
		steps = append(steps, runtime.SubagentStep{
			ID:         s.ID,
			Kind:       s.Kind,
			Phase:      s.Phase,
			Text:       s.Text,
			Name:       s.Name,
			Args:       s.Args,
			Status:     s.Status,
			Result:     s.Result,
			Failed:     s.Failed,
			ExitCode:   exitCode,
			DurationMS: s.DurationMS,
		})
	}
	o.note(sink.Subagent(o.ctx, runtime.Subagent{
		ID:               st.ID,
		ParentSubagentID: st.ParentSubagentID,
		CallID:           st.CallID,
		ConversationID:   st.ConversationID,
		Role:             st.Role,
		AgentType:        st.AgentType,
		Model:            st.Model,
		Prompt:           st.Prompt,
		Status:           string(st.Status),
		Steps:            steps,
		Final:            st.Final,
		Error:            st.Error,
		DurationMS:       st.DurationMS,
		Inferred:         st.Inferred,
	}))
}

func (o *observer) Checkpoint(snapshot dispatch.Snapshot) {
	o.note(o.t.checkpoint(o.ctx, snapshot, nil))
}

func (o *observer) Aborted(ctx context.Context) error {
	if o.err != nil {
		return o.err
	}
	return o.t.sink.Aborted(ctx)
}

// flush settles the text a parked turn wrote since its last message.
func (o *observer) flush() error {
	if o == nil {
		return nil
	}
	if text := strings.TrimSpace(o.pending.String()); text != "" {
		o.pending.Reset()
		o.note(o.t.sink.AssistantMessage(o.ctx, runtime.AssistantMessage{Content: text, Phase: assistant.PhaseCommentary, Model: o.t.model.Model}))
	}
	return o.err
}

// finishOpenTools ends the calls this follow saw start and never end, as
// failed with an unknown outcome, so none is left open in the transcript.
func (o *observer) finishOpenTools() bool {
	if len(o.open) == 0 {
		return false
	}
	for _, r := range o.open {
		r.Failed, r.OutcomeUnknown = true, true
		if r.Result == "" {
			r.Result = "[the call's outcome is unknown]"
		}
		o.ToolEnd(r)
	}
	return true
}
