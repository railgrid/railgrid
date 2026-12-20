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
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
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
		(pos.SessionID == t.session.SessionID && t.session.Address == t.address) {
		return
	}
	t.session.SessionID, t.session.Address = pos.SessionID, t.address
	_ = t.saveSession(ctx)
}

// state renders a checkpoint. A snapshot taken mid-stream carries the cursor
// only; the attempt's coordinates are the turn's.
func (t *run) state(snapshot dispatch.Snapshot, p *park) (json.RawMessage, error) {
	return t.stateWithSteers(snapshot, p, nil)
}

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
	raw, err := t.state(snapshot, p)
	if err != nil {
		return err
	}
	return t.sink.Checkpoint(ctx, raw)
}

// taskID is the session's runner task: the owner's name for a reader, and a
// digest of the whole scope, so a recreated owner or another workspace never
// shares a task.
func taskID(turn runtime.Turn) string {
	s := turn.Scope
	return identifier(s.Owner+"-"+turn.SessionID, strings.Join([]string{s.Cluster, s.OwnerKind, s.Owner, s.OwnerUID, turn.SessionID}, "/"))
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
	digest := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])[:16]
	}
	switch {
	case salt != "":
		return clip(out, 128-17) + "-" + digest(salt)
	case len(out) > 128:
		return clip(out, 128-17) + "-" + digest(raw)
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

// instructions renders the conversation as the one prompt a launch takes.
// The system prompt comes first every time, so the harness hears the
// authority the turn has now. A harness continuing its session remembers
// the conversation, and is sent only what it has not seen: the user's words
// since its last answer.
func instructions(system []string, messages []runtime.Message, continuing bool) string {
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
	for _, part := range system {
		write("[standing instructions]", part)
	}
	for _, m := range messages {
		switch m.Role {
		case runtime.RoleSystem:
			write("[standing instructions]", m.Content)
		case runtime.RoleAssistant:
			write("[you said earlier]", m.Content)
		case runtime.RoleTool:
			write("[tool result from earlier]", m.Content)
		default:
			write("[the user says]", m.Content)
		}
	}
	return strings.TrimSpace(b.String())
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
	open map[string]dispatch.ToolResult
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

func (o *observer) note(err error) {
	if err != nil && o.err == nil {
		o.err = err
	}
}

func (o *observer) Text(delta string) {
	o.t.sink.Delta(delta)
	o.pending.WriteString(delta)
}

func (o *observer) Reasoning(delta string) {
	o.t.sink.Reasoning(delta)
}

func (o *observer) Plan(steps []dispatch.PlanStep) {
	if len(steps) == 0 {
		return
	}
	sink, ok := o.t.sink.(runtime.EventSink)
	if !ok {
		return
	}
	data, err := json.Marshal(struct {
		Steps []dispatch.PlanStep `json:"steps"`
	}{Steps: steps})
	if err != nil {
		o.note(err)
		return
	}
	o.note(sink.Event(o.ctx, "x.apps.plan", data))
}

var (
	_ dispatch.ReasoningObserver  = (*observer)(nil)
	_ dispatch.PlanObserver       = (*observer)(nil)
	_ dispatch.ToolUpdateObserver = (*observer)(nil)
)

func toRuntimeToolLocations(src []dispatch.ToolLocation) []runtime.ToolLocation {
	if len(src) == 0 {
		return nil
	}
	out := make([]runtime.ToolLocation, len(src))
	for i, loc := range src {
		cp := runtime.ToolLocation{Path: loc.Path}
		if loc.Line != nil {
			v := *loc.Line
			cp.Line = &v
		}
		out[i] = cp
	}
	return out
}

func cloneDispatchToolLocations(src []dispatch.ToolLocation) []dispatch.ToolLocation {
	if len(src) == 0 {
		return nil
	}
	out := make([]dispatch.ToolLocation, len(src))
	for i, loc := range src {
		cp := dispatch.ToolLocation{Path: loc.Path}
		if loc.Line != nil {
			v := *loc.Line
			cp.Line = &v
		}
		out[i] = cp
	}
	return out
}

func (o *observer) ToolStart(id, name, args string) {
	if o.open != nil {
		o.open[id] = dispatch.ToolResult{ID: id, Name: name, Args: args}
	}
	o.note(o.t.sink.ToolStart(o.ctx, runtime.ToolCall{ID: id, Name: name, Arguments: args}))
}

func (o *observer) ToolUpdate(u dispatch.ToolUpdate) {
	call := runtime.ToolCall{
		ID:        u.ID,
		Name:      u.Name,
		Kind:      u.Kind,
		Arguments: u.Args,
		Locations: toRuntimeToolLocations(u.Locations),
	}
	if o.open != nil {
		if cur, ok := o.open[u.ID]; ok {
			if u.Name != "" {
				cur.Name = u.Name
			}
			if u.Kind != "" {
				cur.Kind = u.Kind
			}
			if u.Args != "" {
				cur.Args = u.Args
			}
			if len(u.Locations) > 0 {
				cur.Locations = cloneDispatchToolLocations(u.Locations)
			}
			o.open[u.ID] = cur
			call = runtime.ToolCall{
				ID:        cur.ID,
				Name:      cur.Name,
				Kind:      cur.Kind,
				Arguments: cur.Args,
				Locations: toRuntimeToolLocations(cur.Locations),
			}
		}
	}
	sink, ok := o.t.sink.(runtime.ToolUpdateSink)
	if !ok {
		return
	}
	o.note(sink.ToolUpdate(o.ctx, runtime.ToolUpdate{
		Call:   call,
		Result: u.Result,
	}))
}

func (o *observer) ToolEnd(r dispatch.ToolResult) {
	delete(o.open, r.ID)
	o.note(o.t.sink.ToolEnd(o.ctx, runtime.ToolResult{
		Call: runtime.ToolCall{
			ID:        r.ID,
			Name:      r.Name,
			Kind:      r.Kind,
			Arguments: r.Args,
			Locations: toRuntimeToolLocations(r.Locations),
		},
		Result: r.Result, Error: r.Failed, Duration: r.Duration,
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
	if text := o.pending.String(); strings.TrimSpace(text) != "" {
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
