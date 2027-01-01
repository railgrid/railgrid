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
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
	runnerharness "github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const secret = "sk-ant-oat-secret"

// fakeRunner is one attempt's worth of scripted protocol, recording what was
// dispatched.
type fakeRunner struct {
	mu sync.Mutex

	starts  []runner.StartRequest
	resumes []runner.ResumeRequest
	cancels []runner.CancelRequest

	// receipt answers every call; phases, when set, is what Inspect walks
	// through, one per call, holding the last.
	receipt       runner.Receipt
	phases        []runner.Phase
	resumeReceipt *runner.Receipt
	events        []runner.Event
	// resumeEvents are written once a resume is accepted.
	resumeEvents []runner.Event

	startErr   error
	inspectErr error
	cancelErr  error
	onStart    func(runner.StartRequest) (runner.Receipt, []runner.Event)
	onCancel   func(context.Context, runner.CancelRequest) (runner.Receipt, error)
	// eventsErrorAfter fails a stream after the event with that cursor.
	eventsErrorAfter uint64
	inspects         int
}

func (f *fakeRunner) Start(_ context.Context, req runner.StartRequest) (runner.Receipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, req)
	if f.startErr != nil {
		return runner.Receipt{}, f.startErr
	}
	if f.onStart != nil {
		r, evs := f.onStart(req)
		f.receipt = r
		f.events = evs
	}
	return f.current(), nil
}

func (f *fakeRunner) Resume(_ context.Context, req runner.ResumeRequest) (runner.Receipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumes = append(f.resumes, req)
	if f.resumeReceipt != nil {
		f.receipt = *f.resumeReceipt
	}
	f.events = append(f.events, f.resumeEvents...)
	f.resumeEvents = nil
	return f.current(), nil
}

func (f *fakeRunner) Cancel(ctx context.Context, req runner.CancelRequest) (runner.Receipt, error) {
	f.mu.Lock()
	f.cancels = append(f.cancels, req)
	hook := f.onCancel
	cancelErr := f.cancelErr
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, req)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if cancelErr != nil {
		return runner.Receipt{}, cancelErr
	}
	f.receipt.Phase, f.phases = runner.PhaseCancelled, nil
	return f.current(), nil
}

func (f *fakeRunner) Inspect(_ context.Context, _ string) (runner.Receipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inspects++
	if f.inspectErr != nil {
		err := f.inspectErr
		f.inspectErr = nil
		return runner.Receipt{}, err
	}
	if len(f.phases) > 0 {
		f.receipt.Phase = f.phases[0]
		if len(f.phases) > 1 {
			f.phases = f.phases[1:]
		}
	}
	return f.current(), nil
}

func (f *fakeRunner) current() runner.Receipt {
	r := f.receipt
	if len(f.events) > 0 {
		r.Cursor = f.events[len(f.events)-1].Cursor
	}
	return r
}

func (f *fakeRunner) Events(_ context.Context, _ string, after uint64) (dispatch.Stream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []runner.Event
	for _, e := range f.events {
		if e.Cursor > after && (f.eventsErrorAfter == 0 || e.Cursor <= f.eventsErrorAfter) {
			out = append(out, e)
		}
	}
	s := &sliceStream{events: out}
	if f.eventsErrorAfter > after {
		s.err = errors.New("simulated stream loss")
	}
	return s, nil
}

type sliceStream struct {
	events []runner.Event
	i      int
	err    error
}

func (s *sliceStream) Next(ctx context.Context) (runner.Event, error) {
	if err := ctx.Err(); err != nil {
		return runner.Event{}, err
	}
	if s.i >= len(s.events) {
		if s.err != nil {
			return runner.Event{}, s.err
		}
		return runner.Event{}, io.EOF
	}
	e := s.events[s.i]
	s.i++
	return e, nil
}

func (s *sliceStream) Close() error { return nil }

// sink records what a turn reported.
type sink struct {
	mu          sync.Mutex
	deltas      []string
	reasoning   []string
	messages    []runtime.AssistantMessage
	started     []string
	ended       []runtime.ToolResult
	checkpoints []json.RawMessage
	sessions    []json.RawMessage
	subagents   []runtime.Subagent
	events      []struct {
		typ  assistant.EventType
		data json.RawMessage
	}
	abort   error
	onAbort func()
}

func (s *sink) Delta(text string) { s.mu.Lock(); s.deltas = append(s.deltas, text); s.mu.Unlock() }
func (s *sink) Reasoning(text string) {
	s.mu.Lock()
	s.reasoning = append(s.reasoning, text)
	s.mu.Unlock()
}
func (s *sink) AssistantMessage(_ context.Context, m runtime.AssistantMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, m)
	return nil
}
func (s *sink) Compacted(context.Context, string, []string) error { return nil }

func (s *sink) ToolStart(_ context.Context, call runtime.ToolCall) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, call.ID+":"+call.Name)
	return nil
}
func (s *sink) ToolEnd(_ context.Context, r runtime.ToolResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = append(s.ended, r)
	return nil
}
func (s *sink) Checkpoint(_ context.Context, state json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkpoints = append(s.checkpoints, state)
	return nil
}
func (s *sink) SessionState(_ context.Context, state json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions = append(s.sessions, state)
	return nil
}
func (s *sink) DrainSteering(context.Context) ([]runtime.Message, error) { return nil, nil }
func (s *sink) Aborted(context.Context) error {
	if s.abort != nil && s.onAbort != nil {
		s.onAbort()
	}
	return s.abort
}
func (s *sink) Subagent(_ context.Context, sub runtime.Subagent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subagents = append(s.subagents, sub)
	return nil
}

func (s *sink) Event(_ context.Context, typ assistant.EventType, data json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, struct {
		typ  assistant.EventType
		data json.RawMessage
	}{typ: typ, data: append(json.RawMessage(nil), data...)})
	return nil
}

func (s *sink) lastSession() json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sessions) == 0 {
		return nil
	}
	return s.sessions[len(s.sessions)-1]
}

func event(cursor uint64, typ, message, data string) runner.Event {
	e := runner.Event{Cursor: cursor, Type: typ, Message: message, AttemptEpoch: 1}
	if data != "" {
		e.Data = json.RawMessage(data)
	}
	return e
}

func newRuntime(f *fakeRunner) *Runtime {
	return New(Options{NewRunner: func(Config) (dispatch.Runner, error) { return f, nil }, CancelTimeout: 5 * time.Second})
}

func claude() resolve.Settings {
	return resolve.Settings{Model: "claude", Type: aiv1alpha1.ModelProviderClaudeCode, ModelID: "sonnet", AuthMode: aiv1alpha1.ModelProviderAuthHost}
}

func config() Config {
	return Config{Edge: client.EdgeRef{Cluster: "c1", Edge: "build-1"}, Provenance: map[string]any{"agent": "scout"}}
}

func input(content string, state json.RawMessage) runtime.Input {
	return runtime.Input{
		System:   []string{"you are scout"},
		Messages: []runtime.Message{{Role: runtime.RoleUser, Content: content}},
		// The harness owns its tools: these are never offered to it.
		Tools:        []tools.Tool{{Name: "web_search"}},
		Models:       []resolve.Settings{claude()},
		SessionState: state,
		Config:       config(),
	}
}

func resumption(state json.RawMessage, d *runtime.Decision, session json.RawMessage) runtime.Resumption {
	in := input("", session)
	in.Messages = nil
	return runtime.Resumption{State: state, Decision: d, Input: in}
}

var scope = assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "scout", OwnerUID: "uid-1"}

func turnOf(id string) runtime.Turn {
	return runtime.Turn{Scope: scope, SessionID: "chat", TurnID: id, Actor: "alice"}
}

func readOwn(t *testing.T, raw json.RawMessage) session {
	t.Helper()
	s, _, err := readSession(raw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func noSecret(t *testing.T, what string, blobs ...json.RawMessage) {
	t.Helper()
	for _, b := range blobs {
		if strings.Contains(string(b), secret) {
			t.Fatalf("%s carries the credential: %s", what, b)
		}
	}
}

func TestStartStreamsAndCompletes(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
		events: []runner.Event{
			event(1, runner.EventProgress, "looking", ""),
			event(2, runner.EventProgress, "", `{"item":{"id":"i1","type":"command_execution","command":"go test ./...","status":"in_progress"}}`),
			event(3, runner.EventProgress, "", `{"item":{"id":"i1","type":"command_execution","command":"go test ./...","status":"completed","output":"ok"}}`),
			event(4, runner.EventProgress, "done", `{"type":"result","result":"all green","total_cost_usd":0.1234,"usage":{"input_tokens":1000,"output_tokens":200,"cache_read_input_tokens":50}}`),
			event(5, runner.EventCompleted, "", ""),
		},
	}
	s := &sink{}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("run the tests", nil), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != "all green" || len(out.Result) != 0 {
		t.Fatalf("outcome %+v", out)
	}
	if out.Usage != (assistant.Usage{InputTokens: 1050, OutputTokens: 200, USDMicros: 123400, Completeness: assistant.UsagePartial, CostBasis: assistant.CostProviderReported}) {
		t.Fatalf("usage %+v", out.Usage)
	}
	if len(f.starts) != 1 {
		t.Fatalf("starts %d", len(f.starts))
	}
	req := f.starts[0]
	switch {
	case req.WorkspaceID != req.TaskID || req.RepositoryID != "" || req.ExportGitResult:
		t.Fatalf("not a persistent workspace attempt: %+v", req)
	case req.AttemptID != "t1" || req.AttemptEpoch != 1 || req.SessionID != "" || !req.AskPermission || req.Limits.MaxTurns != 1:
		t.Fatalf("start %+v", req)
	case req.RequiredHarness != "claude-code" || req.Model != "sonnet":
		t.Fatalf("harness %q model %q", req.RequiredHarness, req.Model)
	case req.HarnessCredential == nil || req.HarnessCredential.Kind != string(runnerharness.CredentialClaudeHost) || req.HarnessCredential.Value != "":
		t.Fatalf("credential %+v", req.HarnessCredential)
	case !strings.Contains(req.SystemPrompt, "you are scout") || strings.Contains(req.Instructions, "you are scout") || !strings.Contains(req.Instructions, "run the tests") || strings.Contains(req.Instructions, "web_search"):
		t.Fatalf("systemPrompt=%q instructions=%q", req.SystemPrompt, req.Instructions)
	}
	var envelope struct {
		Provenance map[string]any `json:"provenance"`
	}
	if err := json.Unmarshal(req.ApprovedInput, &envelope); err != nil || envelope.Provenance["agent"] != "scout" ||
		envelope.Provenance["turnID"] != "t1" || envelope.Provenance["ownerUID"] != "uid-1" {
		t.Fatalf("approved input %s: %v", req.ApprovedInput, err)
	}

	if !strings.Contains(strings.Join(s.deltas, ""), "looking") {
		t.Fatalf("deltas %q", s.deltas)
	}
	if len(s.started) != 1 || s.started[0] != "i1:command_execution" || len(s.ended) != 1 || s.ended[0].Result != "ok" {
		t.Fatalf("tools %v %+v", s.started, s.ended)
	}
	last := s.messages[len(s.messages)-1]
	if last.Phase != assistant.PhaseFinal || last.Content != "all green" || last.Model != "claude" {
		t.Fatalf("final message %+v", last)
	}
	// The epoch was claimed before the dispatch; the harness session is the
	// receipt's.
	if len(s.sessions) != 2 || readOwn(t, s.sessions[0]).Epoch != 1 || readOwn(t, s.sessions[1]).SessionID != "sess-1" {
		t.Fatalf("session states %s", s.sessions)
	}
	if len(s.checkpoints) == 0 {
		t.Fatal("the attempt was never checkpointed")
	}
	noSecret(t, "a checkpoint", s.checkpoints...)
	noSecret(t, "the session state", s.sessions...)
}

func TestConsecutiveTurnsChainOntoTheReceiptsSession(t *testing.T) {
	first := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-forked"},
		events:  []runner.Event{event(1, runner.EventCompleted, "", "")},
	}
	s1 := &sink{}
	if _, err := newRuntime(first).Start(context.Background(), turnOf("t1"), input("turn one", nil), s1); err != nil {
		t.Fatal(err)
	}
	second := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t2", AttemptEpoch: 2, Phase: runner.PhaseCompleted, SessionID: "sess-forked"},
		events:  []runner.Event{event(1, runner.EventCompleted, "", "")},
	}
	in := input("turn two", s1.lastSession())
	in.Messages = []runtime.Message{
		{Role: runtime.RoleUser, Content: "turn one"}, {Role: runtime.RoleAssistant, Content: "did one"},
		{Role: runtime.RoleUser, Content: "turn two"},
	}
	if _, err := newRuntime(second).Start(context.Background(), turnOf("t2"), in, &sink{}); err != nil {
		t.Fatal(err)
	}
	req := second.starts[0]
	if req.TaskID != first.starts[0].TaskID || req.AttemptEpoch != 2 || req.SessionID != "sess-forked" || req.AttemptID != "t2" {
		t.Fatalf("second start %+v", req)
	}
	if strings.Contains(req.Instructions, "turn one") || !strings.Contains(req.Instructions, "turn two") || strings.Contains(req.Instructions, "you are scout") {
		t.Fatalf("a continued session is sent what it has not seen only: %q", req.Instructions)
	}
	if !strings.Contains(req.SystemPrompt, "you are scout") {
		t.Fatalf("a continued session must still receive systemPrompt on every turn: %q", req.SystemPrompt)
	}
}

func TestParkOnPermissionThenResume(t *testing.T) {
	parked := runner.Receipt{
		AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
		Permission: &runner.PermissionRequest{ID: "permission-9", Tool: "Bash", Input: `{"command":"rm -rf /tmp/x"}`},
	}
	f := &fakeRunner{receipt: parked, events: []runner.Event{
		event(1, runner.EventProgress, "looking at the tree", ""),
		event(2, runner.EventNeedsInput, "the harness is asking permission to use Bash", ""),
	}}
	s := &sink{}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("clean up", nil), s)
	if err != nil {
		t.Fatal(err)
	}
	p := out.Parked
	if out.Status != runtime.StatusParked || p == nil || p.Kind != assistant.RequestApproval || p.CallID != "permission-9" ||
		!strings.Contains(p.Prompt, "Bash") || !strings.Contains(string(p.Payload), "rm -rf") {
		t.Fatalf("outcome %+v", out)
	}
	if m := s.messages[len(s.messages)-1]; m.Phase != assistant.PhaseCommentary || !strings.Contains(m.Content, "looking at the tree") {
		t.Fatalf("the text before the park was not settled: %+v", s.messages)
	}
	noSecret(t, "the parked state", p.State)

	for _, tc := range []struct {
		name     string
		decision runtime.Decision
		verdict  string
	}{
		{"approved", runtime.Decision{Kind: assistant.RequestApproval, CallID: "permission-9", Approved: true}, runner.PermissionAllow},
		{"denied", runtime.Decision{Kind: assistant.RequestApproval, CallID: "permission-9", Note: "not on production"}, runner.PermissionDeny},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{
				receipt: parked, phases: []runner.Phase{runner.PhaseNeedsInput, runner.PhaseCompleted},
				resumeReceipt: &runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseRunning, SessionID: "sess-1"},
				events: []runner.Event{
					event(1, runner.EventProgress, "looking at the tree", ""),
					event(2, runner.EventNeedsInput, "the harness is asking permission to use Bash", ""),
					event(3, runner.EventProgress, "removed it", ""),
					event(4, runner.EventCompleted, "", ""),
				},
			}
			d := tc.decision
			out, err := newRuntime(r).Resume(context.Background(), turnOf("t1"), resumption(p.State, &d, s.lastSession()), &sink{})
			if err != nil {
				t.Fatal(err)
			}
			if out.Status != runtime.StatusCompleted || len(r.resumes) != 1 || len(r.starts) != 0 {
				t.Fatalf("outcome %+v after %d resumes", out, len(r.resumes))
			}
			req := r.resumes[0]
			if req.PermissionID != "permission-9" || req.PermissionDecision != tc.verdict || req.ClarificationID != "" ||
				req.Resolution != tc.decision.Note || req.AttemptEpoch != 1 || req.HarnessCredential == nil || req.HarnessCredential.Kind != string(runnerharness.CredentialClaudeHost) || req.HarnessCredential.Value != "" {
				t.Fatalf("resume %+v", req)
			}
		})
	}
}

func TestParkOnQuestionThenResume(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{
			AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
			Clarification: &runner.Clarification{ID: "clar-7", Text: "Minor or patch?", Questions: []runnerharness.Question{{ID: "version", Prompt: "Which?"}}},
		},
		events: []runner.Event{event(1, runner.EventNeedsInput, "Claude Code asked a question", "")},
	}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("cut a release", nil), &sink{})
	if err != nil {
		t.Fatal(err)
	}
	p := out.Parked
	if p == nil || p.Kind != assistant.RequestInput || p.CallID != "clar-7" || p.Prompt != "Minor or patch?" || !strings.Contains(string(p.Payload), "version") {
		t.Fatalf("outcome %+v", out)
	}
	r := &fakeRunner{
		receipt: f.receipt, phases: []runner.Phase{runner.PhaseNeedsInput, runner.PhaseCompleted},
		events: []runner.Event{event(1, runner.EventNeedsInput, "", ""), event(2, runner.EventCompleted, "", "")},
	}
	d := &runtime.Decision{Kind: assistant.RequestInput, CallID: "clar-7", Answer: "patch"}
	if out, err := newRuntime(r).Resume(context.Background(), turnOf("t1"), resumption(p.State, d, nil), &sink{}); err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(r.resumes) != 1 || r.resumes[0].ClarificationID != "clar-7" || r.resumes[0].Resolution != "patch" || r.resumes[0].PermissionID != "" {
		t.Fatalf("resumes %+v", r.resumes)
	}

	// An answer to a park the attempt is no longer on is not sent: the turn
	// rejoins and parks on what the attempt waits on now.
	moved := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
			Clarification: &runner.Clarification{ID: "clar-8", Text: "And the changelog?"}},
		events: []runner.Event{event(1, runner.EventNeedsInput, "", ""), event(2, runner.EventNeedsInput, "", "")},
	}
	out, err = newRuntime(moved).Resume(context.Background(), turnOf("t1"), resumption(p.State, d, nil), &sink{})
	if err != nil || len(moved.resumes) != 0 || out.Parked == nil || out.Parked.CallID != "clar-8" {
		t.Fatalf("outcome %+v after %d resumes: %v", out, len(moved.resumes), err)
	}
}

// A worker that died mid-attempt is followed on from its checkpoint: the
// runner's tail only, nothing reported or billed twice, nothing dispatched.
func TestCrashThenRejoinFromSnapshot(t *testing.T) {
	prefix := []runner.Event{
		event(1, runner.EventProgress, "", `{"turn":{"status":"inProgress"}}`),
		event(2, runner.EventProgress, "The result is done.", `{"threadId":"thread-1","turnId":"turn-1","itemId":"msg-1","delta":"The result is done."}`),
		event(3, runner.EventProgress, "", `{"tokenUsage":{"last":{"inputTokens":600,"outputTokens":10},"total":{"inputTokens":600,"outputTokens":10}}}`),
		event(4, runner.EventProgress, "", `{"item":{"id":"exec-1","type":"commandExecution","command":"go test ./...","status":"inProgress"}}`),
		event(5, runner.EventProgress, "", `{"item":{"id":"msg-1","type":"agentMessage","text":"The result is done.","phase":"final_answer"}}`),
		event(6, runner.EventCheckpoint, "", ""),
	}
	initial := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseRunning, SessionID: "sess-1"},
		events:  prefix, eventsErrorAfter: 6,
	}
	// The worker loses the stream after the runner's checkpoint, and dies
	// with it: what it leaves is its last checkpoint.
	s := &sink{}
	if _, err := newRuntime(initial).Start(context.Background(), turnOf("t1"), input("run tests", nil), s); err == nil || len(initial.cancels) != 0 {
		t.Fatalf("the lost stream ended the turn with %v, %d cancels", err, len(initial.cancels))
	}
	var st state
	if err := json.Unmarshal(s.checkpoints[len(s.checkpoints)-1], &st); err != nil || st.Snapshot.Position.Cursor != 6 || st.Snapshot.Position.AttemptID != "t1" {
		t.Fatalf("checkpoint %+v: %v", st, err)
	}

	recovered := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
		events: append(append([]runner.Event(nil), prefix...),
			event(7, runner.EventProgress, "", `{"item":{"id":"exec-1","type":"commandExecution","command":"go test ./...","status":"completed","durationMs":850,"aggregatedOutput":"ok"}}`),
			event(8, runner.EventProgress, "completed", `{"turn":{"id":"turn-1","status":"completed","durationMs":1340}}`),
			event(9, runner.EventCompleted, "", ""),
		),
	}
	rs := &sink{}
	out, err := newRuntime(recovered).Resume(context.Background(), turnOf("t1"), resumption(s.checkpoints[len(s.checkpoints)-1], nil, s.lastSession()), rs)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != "The result is done." || len(recovered.starts) != 0 || len(recovered.resumes) != 0 {
		t.Fatalf("recovered %+v", out)
	}
	if len(rs.deltas) != 0 || len(rs.started) != 0 || len(rs.ended) != 1 || rs.ended[0].Call.ID != "exec-1" {
		t.Fatalf("recovery re-reported: deltas %q starts %v ends %+v", rs.deltas, rs.started, rs.ended)
	}
	if out.Usage.InputTokens != 600 || out.Usage.OutputTokens != 10 {
		t.Fatalf("usage %+v", out.Usage)
	}
}

// A worker that died after dispatching and before its first checkpoint
// starts the turn again: it finds the attempt it dispatched instead of
// dispatching another, and dispatches with the epoch it claimed when the
// runner never heard of it.
func TestRestartedStartFindsItsAttempt(t *testing.T) {
	claimed, _ := json.Marshal(map[string]any{"harness": session{TaskID: taskID(turnOf("t1")), Epoch: 3, TurnID: "t1", AttemptID: "t1"}})

	found := &fakeRunner{
		receipt: runner.Receipt{TaskID: taskID(turnOf("t1")), AttemptID: "t1", AttemptEpoch: 3, Phase: runner.PhaseCompleted},
		events:  []runner.Event{event(1, runner.EventProgress, "done", ""), event(2, runner.EventCompleted, "", "")},
	}
	out, err := newRuntime(found).Start(context.Background(), turnOf("t1"), input("hi", claimed), &sink{})
	if err != nil || out.Status != runtime.StatusCompleted || len(found.starts) != 0 {
		t.Fatalf("outcome %+v after %d starts: %v", out, len(found.starts), err)
	}

	unknown := &fakeRunner{
		inspectErr: &runner.Error{Code: runner.ErrorUnavailable, Message: "attempt not found"},
		receipt:    runner.Receipt{AttemptID: "t1", AttemptEpoch: 3, Phase: runner.PhaseCompleted},
		events:     []runner.Event{event(1, runner.EventCompleted, "", "")},
	}
	s := &sink{}
	if _, err := newRuntime(unknown).Start(context.Background(), turnOf("t1"), input("hi", claimed), s); err != nil {
		t.Fatal(err)
	}
	if len(unknown.starts) != 1 || unknown.starts[0].AttemptEpoch != 3 || len(s.sessions) != 0 {
		t.Fatalf("starts %+v, session writes %d", unknown.starts, len(s.sessions))
	}
}

func TestStaleEpochRefused(t *testing.T) {
	f := &fakeRunner{startErr: &runner.Error{Code: runner.ErrorStaleAttempt, Message: "attempt epoch is obsolete"}}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("hi", nil), &sink{})
	var refusal *runner.Error
	if out.Status != runtime.StatusFailed || !errors.As(err, &refusal) || refusal.Code != runner.ErrorStaleAttempt {
		t.Fatalf("outcome %+v: %v", out, err)
	}

	// A parked turn whose session a later turn has taken is not resumed.
	ahead, _ := json.Marshal(map[string]any{"harness": session{TaskID: taskID(turnOf("t1")), Epoch: 5, TurnID: "t5", AttemptID: "t5"}})
	st, _ := json.Marshal(state{Address: "c1/build-1/claude", Snapshot: dispatch.Snapshot{Position: dispatch.Position{
		TaskID: taskID(turnOf("t1")), AttemptID: "t1", Epoch: 4, Cursor: 2,
	}}})
	r := &fakeRunner{}
	out, err = newRuntime(r).Resume(context.Background(), turnOf("t1"), resumption(st, nil, ahead), &sink{})
	if !errors.Is(err, ErrSuperseded) || out.Status != runtime.StatusFailed || r.inspects != 0 {
		t.Fatalf("outcome %+v: %v", out, err)
	}
}

func TestStopReachesTheRunner(t *testing.T) {
	f := &fakeRunner{receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseRunning, SessionID: "sess-1"}}
	rt := newRuntime(f)
	s := &sink{}
	done := make(chan struct{})
	var out runtime.Outcome
	var err error
	go func() {
		defer close(done)
		out, err = rt.Start(context.Background(), turnOf("t1"), input("long job", nil), s)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		started := len(f.starts) > 0
		f.mu.Unlock()
		if started || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := rt.Stop(context.Background(), turnOf("t1")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the turn did not stop")
	}
	if out.Status != runtime.StatusCanceled || err == nil {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(f.cancels) != 1 || f.cancels[0].AttemptID != "t1" || f.cancels[0].AttemptEpoch != 1 {
		t.Fatalf("cancels %+v", f.cancels)
	}
}

func TestUsageAsReported(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted},
		events: []runner.Event{
			event(1, runner.EventProgress, "the answer", `{"delta":"the answer"}`),
			event(2, runner.EventProgress, "completed", `{"turn":{"id":"t1","status":"completed","usage":{"inputTokens":500,"outputTokens":60}}}`),
			event(3, runner.EventCompleted, "", ""),
		},
	}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("hi", nil), &sink{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Usage != (assistant.Usage{InputTokens: 500, OutputTokens: 60, Completeness: assistant.UsagePartial, CostBasis: assistant.CostUnavailable}) {
		t.Fatalf("tokens without a price: %+v", out.Usage)
	}
	if u := usageOf(dispatch.Usage{}); u.Completeness != assistant.UsageUnavailable || u.CostBasis != assistant.CostUnavailable {
		t.Fatalf("nothing reported: %+v", u)
	}
}

func TestRepositoryAttempt(t *testing.T) {
	f := &fakeRunner{
		inspectErr: &runner.Error{Code: runner.ErrorUnavailable, Message: "attempt not found"},
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted,
			Artifacts: []runner.Artifact{{ID: "a1", Name: "git-result.json"}}},
		events: []runner.Event{event(1, runner.EventCompleted, "", "")},
	}
	cfg := config()
	cfg.Repository = &Repository{
		RepositoryID: "repo-1", BaseCommit: strings.Repeat("a", 40),
		Source: &runner.RepositorySource{RemoteURL: "https://example.com/r.git", Token: "clone-token"},
	}
	in := input("fix the bug", nil)
	in.Config = &cfg
	s := &sink{}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), in, s)
	if err != nil {
		t.Fatal(err)
	}
	req := f.starts[0]
	if req.TaskID != "t1" || req.AttemptEpoch != 1 || req.WorkspaceID != "" || req.SessionID != "" || !req.ExportGitResult || req.AskPermission || req.Repository == nil {
		t.Fatalf("start %+v", req)
	}
	var result Result
	if err := json.Unmarshal(out.Result, &result); err != nil || result.RepositoryID != "repo-1" || len(result.Artifacts) != 1 {
		t.Fatalf("result %s: %v", out.Result, err)
	}
	if len(s.sessions) != 0 {
		t.Fatal("a repository attempt is no turn of the session's harness conversation")
	}
	noSecret(t, "a checkpoint", s.checkpoints...)
	for _, c := range s.checkpoints {
		if strings.Contains(string(c), "clone-token") {
			t.Fatalf("a checkpoint carries the clone token: %s", c)
		}
	}
}

func TestConfiguration(t *testing.T) {
	apiKey := resolve.Settings{Model: "claude", Type: aiv1alpha1.ModelProviderClaudeCode, ModelID: "sonnet", SecretKey: aiv1alpha1.SecretKeyAPIKey, APIKey: "sk-test"}
	codex := resolve.Settings{Model: "codex", Type: aiv1alpha1.ModelProviderCodex, APIKey: "{}"}
	claudeHost := resolve.Settings{Model: "claude-host", Type: aiv1alpha1.ModelProviderClaudeCode, AuthMode: aiv1alpha1.ModelProviderAuthHost}
	claudeHostWithSecret := resolve.Settings{Model: "claude-host-bad", Type: aiv1alpha1.ModelProviderClaudeCode, AuthMode: aiv1alpha1.ModelProviderAuthHost, APIKey: "oops"}
	codexHost := resolve.Settings{Model: "codex-host", Type: aiv1alpha1.ModelProviderCodex, AuthMode: aiv1alpha1.ModelProviderAuthHost}
	codexHostWithSecret := resolve.Settings{Model: "codex-host-bad", Type: aiv1alpha1.ModelProviderCodex, AuthMode: aiv1alpha1.ModelProviderAuthHost, APIKey: "oops"}
	agyHost := resolve.Settings{Model: "agy-host", Type: aiv1alpha1.ModelProviderAntigravity, AuthMode: aiv1alpha1.ModelProviderAuthHost}
	agyHostWithSecret := resolve.Settings{Model: "agy-host-bad", Type: aiv1alpha1.ModelProviderAntigravity, AuthMode: aiv1alpha1.ModelProviderAuthHost, APIKey: "oops"}
	agyAPIKey := resolve.Settings{Model: "agy-key", Type: aiv1alpha1.ModelProviderAntigravity, SecretKey: aiv1alpha1.SecretKeyAPIKey, APIKey: "AIza"}
	agyADC := resolve.Settings{Model: "agy-adc", Type: aiv1alpha1.ModelProviderAntigravity, SecretKey: aiv1alpha1.SecretKeyADC, APIKey: `{"type":"service_account"}`}
	chat := resolve.Settings{Model: "gpt", Type: aiv1alpha1.ModelProviderOpenAI, APIKey: "k"}
	for _, tc := range []struct {
		name    string
		model   resolve.Settings
		config  any
		kind    runnerharness.CredentialKind
		harness string
		fails   bool
	}{
		{name: "claude api key rejected", model: apiKey, config: config(), fails: true},
		{name: "claude host", model: claudeHost, config: config(), kind: runnerharness.CredentialClaudeHost, harness: "claude-code"},
		{name: "claude host rejects secret", model: claudeHostWithSecret, config: config(), fails: true},
		{name: "codex byo rejected", model: codex, config: config(), fails: true},
		{name: "codex host", model: codexHost, config: config(), kind: runnerharness.CredentialCodexHost, harness: "codex"},
		{name: "codex host rejects secret", model: codexHostWithSecret, config: config(), fails: true},
		{name: "antigravity host", model: agyHost, config: config(), kind: runnerharness.CredentialAntigravityHost, harness: "antigravity"},
		{name: "antigravity host rejects secret", model: agyHostWithSecret, config: config(), fails: true},
		{name: "antigravity apikey rejected", model: agyAPIKey, config: config(), fails: true},
		{name: "antigravity adc rejected", model: agyADC, config: config(), fails: true},
		{name: "an API model", model: chat, config: config(), fails: true},
		{name: "no configuration", model: claude(), config: nil, fails: true},
		{name: "another harness", model: claude(), config: Config{Edge: client.EdgeRef{Cluster: "c1", Edge: "e", Harness: "codex"}}, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRunner{receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted}, events: []runner.Event{event(1, runner.EventCompleted, "", "")}}
			in := input("hi", nil)
			in.Models, in.Config = []resolve.Settings{tc.model}, tc.config
			_, err := newRuntime(f).Start(context.Background(), turnOf("t1"), in, &sink{})
			if tc.fails {
				if err == nil || len(f.starts) != 0 {
					t.Fatalf("dispatched with %v", err)
				}
				return
			}
			if err != nil || f.starts[0].HarnessCredential.Kind != string(tc.kind) || f.starts[0].RequiredHarness != tc.harness {
				t.Fatalf("start %+v: %v", f.starts, err)
			}
		})
	}
}

func TestIdentifier(t *testing.T) {
	long := strings.Repeat("x", 300)
	for _, id := range []string{identifier("a b/c", ""), identifier("-x", ""), identifier(long, ""), taskID(turnOf("t1"))} {
		if len(id) > 128 || !isAlnum(id[0]) || strings.ContainsAny(id, " /") {
			t.Fatalf("identifier %q", id)
		}
	}
	other := turnOf("t1")
	other.Scope.OwnerUID = "uid-2"
	if taskID(other) == taskID(turnOf("t1")) {
		t.Fatal("a recreated owner shares the task")
	}
}

func TestResumeAbortedCancelsOnRunner(t *testing.T) {
	parked := runner.Receipt{
		AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
		Permission: &runner.PermissionRequest{ID: "permission-9", Tool: "Bash", Input: `{"command":"pwd"}`},
	}
	f := &fakeRunner{receipt: parked, events: []runner.Event{
		event(1, runner.EventNeedsInput, "permission", ""),
	}}
	rt := newRuntime(f)
	s := &sink{}
	out, err := rt.Start(context.Background(), turnOf("t1"), input("run pwd", nil), s)
	if err != nil || out.Status != runtime.StatusParked {
		t.Fatalf("park outcome %+v: %v", out, err)
	}

	r := &fakeRunner{receipt: parked}
	cancelRT := newRuntime(r)
	abortErr := errors.New("interrupted")
	out, err = cancelRT.Resume(context.Background(), turnOf("t1"), resumption(out.Parked.State, nil, s.lastSession()), &sink{
		abort:   abortErr,
		onAbort: func() { _ = cancelRT.Stop(context.Background(), turnOf("t1")) },
	})
	if out.Status != runtime.StatusCanceled || !errors.Is(err, abortErr) {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(r.resumes) != 0 || len(r.cancels) != 1 || r.cancels[0].AttemptID != "t1" || r.cancels[0].AttemptEpoch != 1 {
		t.Fatalf("resumes %d cancels %+v", len(r.resumes), r.cancels)
	}
}

func TestResumeStoreErrorLeavesAttemptRunning(t *testing.T) {
	parked := runner.Receipt{
		AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
		Permission: &runner.PermissionRequest{ID: "permission-9", Tool: "Bash", Input: `{"command":"pwd"}`},
	}
	f := &fakeRunner{receipt: parked, events: []runner.Event{
		event(1, runner.EventNeedsInput, "permission", ""),
	}}
	s := &sink{}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("run pwd", nil), s)
	if err != nil || out.Status != runtime.StatusParked {
		t.Fatalf("park outcome %+v: %v", out, err)
	}

	r := &fakeRunner{receipt: parked}
	storeErr := errors.New("temporary store outage")
	out, err = newRuntime(r).Resume(context.Background(), turnOf("t1"), resumption(out.Parked.State, nil, s.lastSession()), &sink{abort: storeErr})
	if out.Status != runtime.StatusFailed || !errors.Is(err, storeErr) {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(r.cancels) != 0 || len(r.resumes) != 0 {
		t.Fatalf("expected transient store error to leave attempt untouched: cancels %+v resumes %d", r.cancels, len(r.resumes))
	}
}

func TestResumeShutdownLeavesAttemptRunning(t *testing.T) {
	parked := runner.Receipt{
		AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
		Permission: &runner.PermissionRequest{ID: "permission-9", Tool: "Bash", Input: `{"command":"pwd"}`},
	}
	f := &fakeRunner{receipt: parked, events: []runner.Event{
		event(1, runner.EventNeedsInput, "permission", ""),
	}}
	s := &sink{}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("run pwd", nil), s)
	if err != nil || out.Status != runtime.StatusParked {
		t.Fatalf("park outcome %+v: %v", out, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &fakeRunner{receipt: parked}
	out, err = newRuntime(r).Resume(ctx, turnOf("t1"), resumption(out.Parked.State, nil, s.lastSession()), &sink{abort: context.Canceled})
	if out.Status != runtime.StatusCanceled || !errors.Is(err, context.Canceled) {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(r.cancels) != 0 || len(r.resumes) != 0 {
		t.Fatalf("expected shutdown to leave attempt untouched: cancels %+v resumes %d", r.cancels, len(r.resumes))
	}
}

func TestStartAbortedAfterDispatchCancelsOnRunner(t *testing.T) {
	claimed, _ := json.Marshal(map[string]any{"harness": session{TaskID: taskID(turnOf("t1")), Epoch: 3, TurnID: "t1", AttemptID: "t1"}})
	f := &fakeRunner{receipt: runner.Receipt{TaskID: taskID(turnOf("t1")), AttemptID: "t1", AttemptEpoch: 3, Phase: runner.PhaseRunning}}
	rt := newRuntime(f)
	abortErr := errors.New("interrupted")
	s := &sink{
		abort:   abortErr,
		onAbort: func() { _ = rt.Stop(context.Background(), turnOf("t1")) },
	}
	out, err := rt.Start(context.Background(), turnOf("t1"), input("hi", claimed), s)
	if out.Status != runtime.StatusCanceled || !errors.Is(err, abortErr) {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(f.starts) != 0 || len(f.cancels) != 1 || f.cancels[0].AttemptID != "t1" || f.cancels[0].AttemptEpoch != 3 {
		t.Fatalf("starts %d cancels %+v", len(f.starts), f.cancels)
	}
}

func TestSubagentEventsReachSink(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
		events: []runner.Event{
			event(1, runner.EventProgress, "", `{"type":"railgrid.subagent","action":"started","subagentID":"sub-1","role":"Explorer","agentType":"research","prompt":"Check files"}`),
			event(2, runner.EventProgress, "", `{"type":"railgrid.subagent","action":"tool","subagentID":"sub-1","tool":{"id":"tc-1","name":"read_file","status":"completed","result":"ok"}}`),
			event(3, runner.EventProgress, "", `{"type":"railgrid.subagent","action":"completed","subagentID":"sub-1","text":"All good","durationMs":150}`),
			event(4, runner.EventCompleted, "", ""),
		},
	}
	s := &sink{}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("explore", nil), s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("Start = %+v, %v", out, err)
	}
	if len(s.subagents) != 3 {
		t.Fatalf("subagents = %d, want 3", len(s.subagents))
	}
	last := s.subagents[2]
	if last.ID != "sub-1" || last.Status != "completed" || last.Final != "All good" || len(last.Steps) != 1 || last.Steps[0].Result != "ok" {
		t.Fatalf("final subagent = %+v", last)
	}
}

func TestReasoningEventsReachSinkWithoutAlteringFinal(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
		events: []runner.Event{
			event(1, runner.EventProgress, "", `{"type":"railgrid.reasoning","delta":"Thinking... ","itemId":"agy-thought-1"}`),
			event(2, runner.EventProgress, "", `{"type":"railgrid.reasoning_delta","delta":"done.","itemId":"r1"}`),
			event(3, runner.EventProgress, "Final answer.", `{"itemId":"agy-msg-1","delta":"Final answer."}`),
			event(4, runner.EventProgress, "Final answer.", `{"type":"result","result":"Final answer."}`),
			event(5, runner.EventCompleted, "", ""),
		},
	}
	s := &sink{}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("hi", nil), s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("Start = %+v, %v", out, err)
	}
	if got := strings.Join(s.reasoning, ""); got != "Thinking... done." {
		t.Fatalf("reasoning = %q, want %q", got, "Thinking... done.")
	}
	if out.Final != "Final answer." {
		t.Fatalf("Final = %q, want %q", out.Final, "Final answer.")
	}
}

func TestACPPlanModeAndToolMetaForwardedToSink(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
		events: []runner.Event{
			event(1, runner.EventProgress, "", `{"type":"railgrid.plan","entries":[{"content":"Inspect handlers","status":"in_progress","priority":"high"}]}`),
			event(2, runner.EventProgress, "", `{"type":"railgrid.mode","mode":"accept-edits"}`),
			event(3, runner.EventProgress, "", `{"item":{"id":"tc-1","type":"tool_call","name":"go test","title":"Run tests","kind":"execute","status":"in_progress","locations":[{"path":"pkg/a.go","line":7}]}}`),
			event(4, runner.EventProgress, "", `{"item":{"id":"tc-1","type":"tool_call","name":"go test","status":"failed","exitCode":1,"output":"FAIL","diffs":[{"path":"pkg/a.go","additions":2,"deletions":1}]}}`),
			event(5, runner.EventProgress, "", `{"type":"railgrid.plan","entries":[]}`),
			event(6, runner.EventProgress, "Done.", `{"type":"result","result":"Done."}`),
			event(7, runner.EventCompleted, "", ""),
		},
	}
	s := &sink{}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("hi", nil), s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("Start = %+v, %v", out, err)
	}
	if len(s.events) != 3 || s.events[0].typ != PlanEvent || s.events[1].typ != ModeEvent || s.events[2].typ != PlanEvent {
		t.Fatalf("unexpected journaled events: %+v", s.events)
	}
	if !strings.Contains(string(s.events[0].data), "Inspect handlers") || !strings.Contains(string(s.events[1].data), "accept-edits") {
		t.Fatalf("unexpected event payloads: plan=%s mode=%s", string(s.events[0].data), string(s.events[1].data))
	}
	if string(s.events[2].data) != `{"steps":[]}` {
		t.Fatalf("expected empty plan clear payload {\"steps\":[]}, got %s", string(s.events[2].data))
	}
	if len(s.ended) != 1 {
		t.Fatalf("expected 1 tool end, got %d", len(s.ended))
	}
	tr := s.ended[0]
	if tr.Call.Title != "Run tests" || tr.Call.Kind != "execute" || tr.Call.Meta == nil || len(tr.Call.Meta.Locations) != 1 || len(tr.Call.Meta.Diffs) != 1 {
		t.Fatalf("tool metadata not forwarded: %+v", tr.Call)
	}
	if !tr.Error || tr.ExitCode == nil || *tr.ExitCode != 1 {
		t.Fatalf("expected error with exitCode 1, got %+v", tr)
	}
}

func TestACPFocusAndClearForwardedToSink(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
		events: []runner.Event{
			event(1, runner.EventProgress, "", `{"type":"railgrid.focus","focus":"Running tests"}`),
			event(2, runner.EventProgress, "", `{"type":"railgrid.focus","focus":"","clear":true}`),
			event(3, runner.EventProgress, "Done.", `{"type":"result","result":"Done."}`),
			event(4, runner.EventCompleted, "", ""),
		},
	}
	s := &sink{}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("hi", nil), s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("Start = %+v, %v", out, err)
	}
	if len(s.events) != 2 || s.events[0].typ != FocusEvent || s.events[1].typ != FocusEvent {
		t.Fatalf("unexpected focus events: %+v", s.events)
	}
	if string(s.events[0].data) != `{"focus":"Running tests"}` {
		t.Fatalf("focus set payload = %s, want {\"focus\":\"Running tests\"}", string(s.events[0].data))
	}
	if string(s.events[1].data) != `{"focus":"","clear":true}` {
		t.Fatalf("focus clear payload = %s, want {\"focus\":\"\",\"clear\":true}", string(s.events[1].data))
	}
}

func TestACPSessionTitleInvokesCallbackWithoutExtraEventsOrProse(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
		events: []runner.Event{
			event(1, runner.EventProgress, "", `{"type":"railgrid.session_title","title":"Debug ACP Titles"}`),
			event(2, runner.EventProgress, "Done.", `{"type":"result","result":"Done."}`),
			event(3, runner.EventCompleted, "", ""),
		},
	}
	var got []string
	in := input("hi", nil)
	cfg := in.Config.(Config)
	cfg.OnSessionTitle = func(_ context.Context, title string) {
		got = append(got, title)
	}
	in.Config = cfg
	s := &sink{}
	out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), in, s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("Start = %+v, %v", out, err)
	}
	if len(got) != 1 || got[0] != "Debug ACP Titles" {
		t.Fatalf("OnSessionTitle calls = %v, want [Debug ACP Titles]", got)
	}
	if len(s.events) != 0 {
		t.Fatalf("expected no extra extension events for session title, got %+v", s.events)
	}
	if out.Final != "Done." {
		t.Fatalf("Final = %q, want %q", out.Final, "Done.")
	}
}

func TestParkAfterToolOrSubagentDoesNotDuplicateCommentary(t *testing.T) {
	permPark := runner.Receipt{
		AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
		Permission: &runner.PermissionRequest{ID: "permission-1", Tool: "Bash", Input: `{"command":"ls"}`},
	}

	t.Run("tool start clears pending before park", func(t *testing.T) {
		f := &fakeRunner{
			receipt: permPark,
			events: []runner.Event{
				event(1, runner.EventProgress, "Let me check.", ""),
				event(2, runner.EventProgress, "", `{"item":{"id":"c1","type":"command_execution","command":"ls","status":"in_progress"}}`),
				event(3, runner.EventNeedsInput, "permission", ""),
			},
		}
		s := &sink{}
		out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("check", nil), s)
		if err != nil || out.Status != runtime.StatusParked {
			t.Fatalf("Start = %+v, %v", out, err)
		}
		if len(s.messages) != 0 {
			t.Fatalf("expected no commentary flushed on park after ToolStart, got %+v", s.messages)
		}
	})

	t.Run("post-tool text still flushes on park", func(t *testing.T) {
		f := &fakeRunner{
			receipt: permPark,
			events: []runner.Event{
				event(1, runner.EventProgress, "Before tool.", ""),
				event(2, runner.EventProgress, "", `{"item":{"id":"c1","type":"command_execution","command":"ls","status":"in_progress"}}`),
				event(3, runner.EventProgress, "Need approval.", ""),
				event(4, runner.EventNeedsInput, "permission", ""),
			},
		}
		s := &sink{}
		out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("check", nil), s)
		if err != nil || out.Status != runtime.StatusParked {
			t.Fatalf("Start = %+v, %v", out, err)
		}
		if len(s.messages) != 1 || s.messages[0].Phase != assistant.PhaseCommentary || s.messages[0].Content != "Need approval." {
			t.Fatalf("flushed messages = %+v, want single Need approval. commentary", s.messages)
		}
	})

	t.Run("new subagent clears pending before park", func(t *testing.T) {
		f := &fakeRunner{
			receipt: permPark,
			events: []runner.Event{
				event(1, runner.EventProgress, "Before helper.", ""),
				event(2, runner.EventProgress, "", `{"type":"railgrid.subagent","action":"started","subagentID":"sub-1","role":"Explorer"}`),
				event(3, runner.EventNeedsInput, "permission", ""),
			},
		}
		s := &sink{}
		out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("check", nil), s)
		if err != nil || out.Status != runtime.StatusParked {
			t.Fatalf("Start = %+v, %v", out, err)
		}
		if len(s.messages) != 0 {
			t.Fatalf("expected no commentary flushed on park after new Subagent, got %+v", s.messages)
		}
	})

	t.Run("known subagent update preserves pending text", func(t *testing.T) {
		f := &fakeRunner{
			receipt: permPark,
			events: []runner.Event{
				event(1, runner.EventProgress, "Before helper.", ""),
				event(2, runner.EventProgress, "", `{"type":"railgrid.subagent","action":"started","subagentID":"sub-1","role":"Explorer"}`),
				event(3, runner.EventProgress, "Waiting on helper.", ""),
				event(4, runner.EventProgress, "", `{"type":"railgrid.subagent","action":"tool","subagentID":"sub-1","tool":{"id":"tc-1","name":"read_file","status":"completed","result":"ok"}}`),
				event(5, runner.EventNeedsInput, "permission", ""),
			},
		}
		s := &sink{}
		out, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("check", nil), s)
		if err != nil || out.Status != runtime.StatusParked {
			t.Fatalf("Start = %+v, %v", out, err)
		}
		if len(s.messages) != 1 || s.messages[0].Phase != assistant.PhaseCommentary || s.messages[0].Content != "Waiting on helper." {
			t.Fatalf("flushed messages = %+v, want single Waiting on helper. commentary", s.messages)
		}
	})

	t.Run("resume seeds known subagents so updates preserve post-resume text", func(t *testing.T) {
		clarPark := runner.Receipt{
			AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
			Clarification: &runner.Clarification{ID: "q-1", Text: "Continue?"},
		}
		f := &fakeRunner{
			receipt: clarPark,
			events: []runner.Event{
				event(1, runner.EventProgress, "Before helper.", ""),
				event(2, runner.EventProgress, "", `{"type":"railgrid.subagent","action":"started","subagentID":"sub-1","role":"Explorer"}`),
				event(3, runner.EventNeedsInput, "question", ""),
			},
		}
		s1 := &sink{}
		first, err := newRuntime(f).Start(context.Background(), turnOf("t1"), input("check", nil), s1)
		if err != nil || first.Status != runtime.StatusParked {
			t.Fatalf("Start = %+v, %v", first, err)
		}
		secondPark := runner.Receipt{
			AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
			Clarification: &runner.Clarification{ID: "q-2", Text: "Next?"},
		}
		r := &fakeRunner{
			receipt:       clarPark,
			phases:        []runner.Phase{runner.PhaseNeedsInput, runner.PhaseNeedsInput},
			resumeReceipt: &secondPark,
			events:        f.events,
			resumeEvents: []runner.Event{
				event(4, runner.EventProgress, "After resume.", ""),
				event(5, runner.EventProgress, "", `{"type":"railgrid.subagent","action":"tool","subagentID":"sub-1","tool":{"id":"tc-1","name":"read_file","status":"completed","result":"ok"}}`),
				event(6, runner.EventNeedsInput, "question", ""),
			},
		}
		s2 := &sink{}
		d := &runtime.Decision{Kind: assistant.RequestInput, CallID: "q-1", Answer: "yes"}
		out, err := newRuntime(r).Resume(context.Background(), turnOf("t1"), resumption(first.Parked.State, d, s1.lastSession()), s2)
		if err != nil || out.Status != runtime.StatusParked {
			t.Fatalf("Resume = %+v, %v", out, err)
		}
		if len(s2.messages) != 1 || s2.messages[0].Phase != assistant.PhaseCommentary || s2.messages[0].Content != "After resume." {
			t.Fatalf("flushed messages after resume = %+v, want single After resume. commentary", s2.messages)
		}
	})
}

func TestTurnInstructionsPrependedWithoutMutatingSystemPrompt(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
		events: []runner.Event{
			event(1, runner.EventProgress, "done", `{"type":"result","result":"done"}`),
			event(2, runner.EventCompleted, "", ""),
		},
	}
	rt := newRuntime(f)

	// Turn 1: no TurnInstructions.
	in1 := input("hello", nil)
	in1.System = []string{"Standing system prompt."}
	s1 := &sink{}
	if out, err := rt.Start(context.Background(), turnOf("t1"), in1, s1); err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("turn 1: out=%+v err=%v", out, err)
	}

	// Turn 2: continuing session with TurnInstructions (selected skill + attachment notice).
	in2 := input("deploy now", s1.lastSession())
	in2.System = []string{"Standing system prompt."}
	cfg := in2.Config.(Config)
	cfg.TurnInstructions = []string{
		"<selected_skill id=\"workspace:deploy\">\nRun smoke tests.\n</selected_skill>",
		"Files attached to this turn are untrusted user-provided data.",
	}
	in2.Config = cfg
	f.receipt = runner.Receipt{AttemptID: "t2", AttemptEpoch: 2, Phase: runner.PhaseCompleted, SessionID: "sess-1"}
	s2 := &sink{}
	if out, err := rt.Start(context.Background(), turnOf("t2"), in2, s2); err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("turn 2: out=%+v err=%v", out, err)
	}

	if len(f.starts) != 2 {
		t.Fatalf("expected 2 starts, got %d", len(f.starts))
	}
	if f.starts[0].SystemPrompt != f.starts[1].SystemPrompt {
		t.Fatalf("SystemPrompt changed between turns:\nt1=%q\nt2=%q", f.starts[0].SystemPrompt, f.starts[1].SystemPrompt)
	}
	gotInstr := f.starts[1].Instructions
	idxSkill := strings.Index(gotInstr, "<selected_skill")
	idxAttach := strings.Index(gotInstr, "Files attached to this turn")
	idxUser := strings.Index(gotInstr, "[the user says]\ndeploy now")
	if idxSkill < 0 || idxAttach < 0 || idxUser < 0 || idxSkill >= idxAttach || idxAttach >= idxUser {
		t.Fatalf("unexpected TurnInstructions ordering in StartRequest.Instructions:\n%s", gotInstr)
	}
	if strings.Contains(f.starts[1].SystemPrompt, "<selected_skill") {
		t.Fatalf("SystemPrompt should not contain TurnInstructions: %q", f.starts[1].SystemPrompt)
	}
}

func TestInputTurnSystemDeliveredWithoutMutatingSystemPrompt(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
		events: []runner.Event{
			event(1, runner.EventProgress, "done", `{"type":"result","result":"done"}`),
			event(2, runner.EventCompleted, "", ""),
		},
	}
	rt := newRuntime(f)

	in := input("run checks", nil)
	in.System = []string{"Standing system prompt."}
	in.TurnSystem = []string{"<turn_system>from runtime input</turn_system>"}
	cfg := in.Config.(Config)
	cfg.TurnInstructions = []string{"<turn_instruction>from harness config</turn_instruction>"}
	in.Config = cfg

	if out, err := rt.Start(context.Background(), turnOf("t1"), in, &sink{}); err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if len(f.starts) != 1 {
		t.Fatalf("expected 1 start, got %d", len(f.starts))
	}
	gotInstr := f.starts[0].Instructions
	idxTurnSys := strings.Index(gotInstr, "<turn_system>from runtime input</turn_system>")
	idxTurnCfg := strings.Index(gotInstr, "<turn_instruction>from harness config</turn_instruction>")
	idxUser := strings.Index(gotInstr, "[the user says]\nrun checks")
	if idxTurnSys < 0 || idxTurnCfg < 0 || idxUser < 0 || idxTurnSys >= idxTurnCfg || idxTurnCfg >= idxUser {
		t.Fatalf("unexpected TurnSystem ordering in StartRequest.Instructions:\n%s", gotInstr)
	}
	if strings.Contains(f.starts[0].SystemPrompt, "<turn_system>") {
		t.Fatalf("SystemPrompt should not contain TurnSystem: %q", f.starts[0].SystemPrompt)
	}
}
