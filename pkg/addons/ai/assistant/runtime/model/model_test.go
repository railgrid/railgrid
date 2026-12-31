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

package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// scripted is a model that answers each request with the next step.
type scripted struct {
	mu     sync.Mutex
	steps  []func(llm.Request) (llm.Response, error)
	reqs   []llm.Request
	window int64
}

func (s *scripted) Stream(_ context.Context, req llm.Request, on func(llm.Delta)) (llm.Response, error) {
	s.mu.Lock()
	req.Messages = append([]runtime.Message(nil), req.Messages...)
	s.reqs = append(s.reqs, req)
	if len(s.steps) == 0 {
		s.mu.Unlock()
		return llm.Response{}, errors.New("script exhausted")
	}
	step := s.steps[0]
	s.steps = s.steps[1:]
	s.mu.Unlock()
	resp, err := step(req)
	if err == nil && resp.Content != "" && on != nil {
		on(llm.Delta{Text: resp.Content})
	}
	resp.Usage = assistant.Usage{InputTokens: 10, OutputTokens: 1, Completeness: assistant.UsageComplete, CostBasis: assistant.CostCatalogEstimate}
	return resp, err
}

func (s *scripted) ContextWindow() int64 { return s.window }

func say(text string) func(llm.Request) (llm.Response, error) {
	return func(llm.Request) (llm.Response, error) { return llm.Response{Content: text}, nil }
}

func calls(cs ...runtime.ToolCall) func(llm.Request) (llm.Response, error) {
	return func(llm.Request) (llm.Response, error) { return llm.Response{ToolCalls: cs}, nil }
}

// sink records what a turn reported.
type sink struct {
	mu          sync.Mutex
	text        strings.Builder
	messages    []runtime.AssistantMessage
	started     []string
	ended       []runtime.ToolResult
	checkpoints []json.RawMessage
	compacted   []string
	retained    [][]string
	notices     []string
	steering    []runtime.Message
	failToolEnd string
	abort       error
}

func (s *sink) Delta(text string) { s.mu.Lock(); s.text.WriteString(text); s.mu.Unlock() }
func (s *sink) Reasoning(string)  {}
func (s *sink) lastCheckpoint() json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkpoints[len(s.checkpoints)-1]
}
func (s *sink) AssistantMessage(_ context.Context, m runtime.AssistantMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, m)
	return nil
}
func (s *sink) Compacted(_ context.Context, summary string, retained []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.compacted = append(s.compacted, summary)
	s.retained = append(s.retained, append([]string(nil), retained...))
	return nil
}
func (s *sink) Notice(_ context.Context, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notices = append(s.notices, text)
	return nil
}
func (s *sink) ToolStart(_ context.Context, call runtime.ToolCall) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, call.ID)
	return nil
}
func (s *sink) ToolEnd(_ context.Context, r runtime.ToolResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Call.ID == s.failToolEnd {
		return errors.New("the worker died")
	}
	s.ended = append(s.ended, r)
	return nil
}
func (s *sink) Checkpoint(_ context.Context, state json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkpoints = append(s.checkpoints, state)
	return nil
}
func (s *sink) SessionState(context.Context, json.RawMessage) error { return nil }
func (s *sink) DrainSteering(context.Context) ([]runtime.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.steering
	s.steering = nil
	return out, nil
}
func (s *sink) Aborted(context.Context) error { return s.abort }

func newRuntime(model *scripted) *Runtime {
	return New(Options{NewClient: func([]resolve.Settings) (Client, error) { return model, nil }})
}

// ledgered assembles tools with a ledger in a fresh memory store, the way
// the engine does for a turn.
func ledgered(t *testing.T, ts ...tools.Tool) []tools.Tool {
	t.Helper()
	ctx := context.Background()
	s := memory.New()
	scope := assistant.Scope{Cluster: "c", OwnerKind: "Agent", Owner: "a", OwnerUID: "u"}
	sess, err := s.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := s.CreateTurn(ctx, assistant.Turn{Cluster: "c", SessionID: sess.ID, Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	assembled, err := tools.Assemble(ts, tools.Assembly{Ledger: &tools.Ledger{Store: s, Cluster: "c", TurnID: turn.ID}})
	if err != nil {
		t.Fatal(err)
	}
	return assembled
}

func tool(name string, effect assistant.ToolEffect, approval tools.Approval, runs *atomic.Int32, exec func(json.RawMessage) (string, error)) tools.Tool {
	return tools.Tool{Name: name, Effect: effect, Approval: approval, Exec: func(_ context.Context, args json.RawMessage) (string, error) {
		runs.Add(1)
		if exec != nil {
			return exec(args)
		}
		return name + " ok", nil
	}}
}

func input(ts []tools.Tool) runtime.Input {
	return runtime.Input{
		System:   []string{"you help"},
		Messages: []runtime.Message{{Role: runtime.RoleUser, Content: "do it"}},
		Tools:    ts,
	}
}

var turn = runtime.Turn{TurnID: "t1"}

func TestToolRoundsRunReadsInParallel(t *testing.T) {
	var runs atomic.Int32
	// Both reads must be running at once to get past the barrier.
	var barrier sync.WaitGroup
	barrier.Add(2)
	wait := func(json.RawMessage) (string, error) {
		barrier.Done()
		done := make(chan struct{})
		go func() { barrier.Wait(); close(done) }()
		select {
		case <-done:
			return "read", nil
		case <-time.After(5 * time.Second):
			return "", errors.New("the reads ran one after another")
		}
	}
	ts := ledgered(t, tool("a", assistant.ToolRead, tools.ApprovalNever, &runs, wait), tool("b", assistant.ToolRead, tools.ApprovalNever, &runs, wait))
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "1", Name: "a", Arguments: "{}"}, runtime.ToolCall{ID: "2", Name: "b", Arguments: "{}"}),
		say("all done"),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != "all done" || out.Usage.InputTokens != 20 || runs.Load() != 2 {
		t.Fatalf("outcome %+v after %d runs", out, runs.Load())
	}
	second := model.reqs[1].Messages
	if len(second) != 4 || second[2].ToolCallID != "1" || second[2].Content != "read" || second[3].ToolCallID != "2" {
		t.Fatalf("second request %+v", second)
	}
	if err := runtime.ValidatePairing(second); err != nil {
		t.Fatal(err)
	}
	if len(s.messages) != 2 || s.messages[0].Phase != assistant.PhaseCommentary || s.messages[1].Phase != assistant.PhaseFinal || s.text.String() != "all done" {
		t.Fatalf("messages %+v", s.messages)
	}
}

func TestParkOnApprovalAndResume(t *testing.T) {
	for _, approved := range []bool{true, false} {
		t.Run(fmt.Sprint("approved=", approved), func(t *testing.T) {
			var runs atomic.Int32
			ts := ledgered(t, tool("deploy", assistant.ToolWrite, tools.ApprovalOnRequest, &runs, nil))
			model := &scripted{steps: []func(llm.Request) (llm.Response, error){
				calls(runtime.ToolCall{ID: "c1", Name: "deploy", Arguments: `{"env":"prod"}`}),
				func(req llm.Request) (llm.Response, error) {
					return llm.Response{Content: "saw: " + req.Messages[len(req.Messages)-1].Content}, nil
				},
			}}
			rt := newRuntime(model)
			s := &sink{}
			out, err := rt.Start(context.Background(), turn, input(ts), s)
			if err != nil {
				t.Fatal(err)
			}
			if out.Status != runtime.StatusParked || out.Parked.Kind != assistant.RequestApproval || out.Parked.CallID != "c1" || runs.Load() != 0 {
				t.Fatalf("outcome %+v after %d runs", out, runs.Load())
			}
			out, err = rt.Resume(context.Background(), turn, runtime.Resumption{
				State:    out.Parked.State,
				Decision: &runtime.Decision{Kind: assistant.RequestApproval, CallID: "c1", Approved: approved, Note: "not now"},
				Input:    runtime.Input{Tools: ts},
			}, s)
			if err != nil {
				t.Fatal(err)
			}
			want, wantRuns := "saw: deploy ok", int32(1)
			if !approved {
				want, wantRuns = "saw: the user denied this tool call: not now", 0
			}
			if out.Status != runtime.StatusCompleted || out.Final != want || runs.Load() != wantRuns {
				t.Fatalf("outcome %+v after %d runs", out, runs.Load())
			}
			if out.Usage.InputTokens != 20 {
				t.Fatalf("usage across the park %+v", out.Usage)
			}
		})
	}
}

func TestAskUserAndResume(t *testing.T) {
	set, _ := tools.AskUser().Open(context.Background(), tools.TurnInfo{})
	ts := ledgered(t, set.Tools...)
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "q", Name: tools.AskUserName, Arguments: `{"question":"which env?"}`}),
		func(req llm.Request) (llm.Response, error) {
			return llm.Response{Content: "going to " + req.Messages[len(req.Messages)-1].Content}, nil
		},
	}}
	rt := newRuntime(model)
	out, err := rt.Start(context.Background(), turn, input(ts), &sink{})
	if err != nil || out.Status != runtime.StatusParked || out.Parked.Kind != assistant.RequestInput || out.Parked.Prompt != "which env?" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	out, err = rt.Resume(context.Background(), turn, runtime.Resumption{
		State: out.Parked.State, Decision: &runtime.Decision{Kind: assistant.RequestInput, CallID: "q", Answer: "staging"}, Input: runtime.Input{Tools: ts},
	}, &sink{})
	if err != nil || out.Final != "going to staging" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
}

func TestParallelReadBatchParkAndResume(t *testing.T) {
	for _, tc := range []struct {
		name  string
		calls []runtime.ToolCall
	}{
		{
			name: "read then ask_user",
			calls: []runtime.ToolCall{
				{ID: "r1", Name: "look", Arguments: `{"n":1}`},
				{ID: "q1", Name: tools.AskUserName, Arguments: `{"question":"which env?"}`},
			},
		},
		{
			name: "two reads then ask_user",
			calls: []runtime.ToolCall{
				{ID: "r1", Name: "look", Arguments: `{"n":1}`},
				{ID: "r2", Name: "look", Arguments: `{"n":2}`},
				{ID: "q1", Name: tools.AskUserName, Arguments: `{"question":"which env?"}`},
			},
		},
		{
			name: "read then ask_user then read",
			calls: []runtime.ToolCall{
				{ID: "r1", Name: "look", Arguments: `{"n":1}`},
				{ID: "q1", Name: tools.AskUserName, Arguments: `{"question":"which env?"}`},
				{ID: "r2", Name: "look", Arguments: `{"n":2}`},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var runs atomic.Int32
			set, _ := tools.AskUser().Open(context.Background(), tools.TurnInfo{})
			ts := ledgered(t, append(set.Tools, tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(raw json.RawMessage) (string, error) {
				return "looked " + string(raw), nil
			}))...)

			model := &scripted{steps: []func(llm.Request) (llm.Response, error){
				calls(tc.calls...),
				func(req llm.Request) (llm.Response, error) {
					if err := runtime.ValidatePairing(req.Messages); err != nil {
						return llm.Response{}, err
					}
					var gotAnswer string
					for _, m := range req.Messages {
						if m.Role == runtime.RoleTool && m.ToolCallID == "q1" {
							gotAnswer = m.Content
						}
					}
					if gotAnswer != "prod" {
						return llm.Response{}, fmt.Errorf("missing ask_user answer in resumed messages: %+v", req.Messages)
					}
					return llm.Response{Content: "resumed ok"}, nil
				},
			}}

			rt := newRuntime(model)
			out, err := rt.Start(context.Background(), turn, input(ts), &sink{})
			if err != nil || out.Status != runtime.StatusParked || out.Parked.CallID != "q1" {
				t.Fatalf("start outcome %+v err=%v", out, err)
			}
			out, err = rt.Resume(context.Background(), turn, runtime.Resumption{
				State:    out.Parked.State,
				Decision: &runtime.Decision{Kind: assistant.RequestInput, CallID: "q1", Answer: "prod"},
				Input:    runtime.Input{System: []string{"you help"}, Tools: ts},
			}, &sink{})
			if err != nil || out.Status != runtime.StatusCompleted || out.Final != "resumed ok" {
				t.Fatalf("resume outcome %+v err=%v", out, err)
			}
		})
	}
}

// TestCrashResumesFromCheckpointExactlyOnce kills the turn after the first
// of two writes settled; the resumed turn replays the first from the ledger,
// runs the second, and asks the model once more.
func TestCrashResumesFromCheckpointExactlyOnce(t *testing.T) {
	var first, second atomic.Int32
	ts := ledgered(t,
		tool("w1", assistant.ToolWrite, tools.ApprovalNever, &first, nil),
		tool("w2", assistant.ToolWrite, tools.ApprovalNever, &second, nil))
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "a", Name: "w1", Arguments: "{}"}, runtime.ToolCall{ID: "b", Name: "w2", Arguments: "{}"}),
		say("both done"),
	}}
	rt := newRuntime(model)
	crashed := &sink{failToolEnd: "a"}
	if _, err := rt.Start(context.Background(), turn, input(ts), crashed); err == nil {
		t.Fatal("the turn survived its worker")
	}
	if first.Load() != 1 || second.Load() != 0 {
		t.Fatalf("before the crash: w1 %d, w2 %d", first.Load(), second.Load())
	}
	resumed := &sink{}
	out, err := rt.Resume(context.Background(), turn, runtime.Resumption{State: crashed.lastCheckpoint(), Input: runtime.Input{Tools: ts}}, resumed)
	if err != nil {
		t.Fatal(err)
	}
	if out.Final != "both done" || first.Load() != 1 || second.Load() != 1 || len(model.reqs) != 2 {
		t.Fatalf("outcome %+v: w1 %d, w2 %d, %d model requests", out, first.Load(), second.Load(), len(model.reqs))
	}
	last := model.reqs[1].Messages
	if last[2].Content != "w1 ok" || last[3].Content != "w2 ok" {
		t.Fatalf("resumed conversation %+v", last)
	}
}

func TestOverflowCompactsAndRetries(t *testing.T) {
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		func(llm.Request) (llm.Response, error) {
			return llm.Response{}, &llm.OverflowError{Model: "m", Err: &llm.APIError{Status: 400, Code: "context_length_exceeded"}}
		},
		func(req llm.Request) (llm.Response, error) {
			if len(req.Tools) != 0 || req.Messages[len(req.Messages)-1].Content != runtime.CompactionPrompt {
				return llm.Response{}, errors.New("not a compaction request")
			}
			return llm.Response{Content: "the user wants it done"}, nil
		},
		say("done after compaction"),
	}}
	in := input(nil)
	in.Messages = []runtime.Message{
		{Role: runtime.RoleUser, Content: "earlier"},
		{Role: runtime.RoleAssistant, Content: "long answer"},
		{Role: runtime.RoleUser, Content: "do it"},
	}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Final != "done after compaction" || len(s.compacted) != 1 || s.compacted[0] != "the user wants it done" {
		t.Fatalf("outcome %+v, compacted %q", out, s.compacted)
	}
	got := model.reqs[2].Messages
	if len(got) != 3 || got[0].Content != "earlier" || got[1].Content != "do it" || !runtime.IsSummary(got[2]) {
		t.Fatalf("compacted conversation %+v", got)
	}
}

func TestBudgetCompactsBeforeAsking(t *testing.T) {
	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		say("summary"),
		say("answer"),
	}}
	in := input(nil)
	in.Messages = []runtime.Message{
		{Role: runtime.RoleUser, Content: strings.Repeat("old ", 400)},
		{Role: runtime.RoleAssistant, Content: "ok"},
		{Role: runtime.RoleUser, Content: "now"},
	}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil || out.Final != "answer" || len(s.compacted) != 1 {
		t.Fatalf("outcome %+v, compacted %q: %v", out, s.compacted, err)
	}
	if got := model.reqs[1].Messages; len(got) != 2 || got[0].Content != "now" {
		t.Fatalf("compacted conversation %+v", got)
	}
}

func TestSteeringAndAbort(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, nil))
	s := &sink{}
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		func(llm.Request) (llm.Response, error) {
			s.mu.Lock()
			s.steering = append(s.steering, runtime.Message{Role: runtime.RoleUser, Content: "also check b"})
			s.mu.Unlock()
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "1", Name: "look", Arguments: "{}"}}}, nil
		},
		say("checked"),
	}}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Final != "checked" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if got := model.reqs[1].Messages; got[len(got)-1].Content != "also check b" {
		t.Fatalf("steering not delivered: %+v", got)
	}

	stopped := &sink{abort: errors.New("interrupted")}
	out, err = newRuntime(&scripted{}).Start(context.Background(), turn, input(nil), stopped)
	if err == nil || out.Status != runtime.StatusCanceled {
		t.Fatalf("aborted outcome %+v: %v", out, err)
	}
}

func TestDuplicateCallIDsAreRenamed(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(args json.RawMessage) (string, error) {
		return "saw " + string(args), nil
	}))
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "call_0", Name: "look", Arguments: `{"n":1}`}),
		calls(runtime.ToolCall{ID: "call_0", Name: "look", Arguments: `{"n":1}`}),
		say("done"),
	}}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), &sink{})
	if err != nil || out.Final != "done" || runs.Load() != 2 {
		t.Fatalf("outcome %+v after %d runs: %v", out, runs.Load(), err)
	}
	if err := runtime.ValidatePairing(model.reqs[2].Messages); err != nil {
		t.Fatal(err)
	}
}

// A response's continuation goes back to the model with it on the next
// round, and survives a checkpoint.
func TestContinuationCarriedToTheNextRound(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("a", assistant.ToolRead, tools.ApprovalNever, &runs, nil))
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		func(llm.Request) (llm.Response, error) {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "1", Name: "a", Arguments: "{}"}}, Continuation: json.RawMessage(`{"signed":true}`)}, nil
		},
		say("done"),
	}}
	s := &sink{}
	if _, err := newRuntime(model).Start(context.Background(), turn, input(ts), s); err != nil {
		t.Fatal(err)
	}
	if got := model.reqs[1].Messages[1]; got.Role != runtime.RoleAssistant || string(got.Continuation) != `{"signed":true}` {
		t.Fatalf("second request's assistant message %+v", got)
	}
	var st state
	if err := json.Unmarshal(s.checkpoints[1], &st); err != nil || string(st.Messages[1].Continuation) != `{"signed":true}` {
		t.Fatalf("checkpoint %s: %v", s.checkpoints[1], err)
	}
}

func TestMaxToolRoundsEmitsToolLimitNoticeToSink(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, nil))
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "1", Name: "look", Arguments: "{}"}),
		calls(runtime.ToolCall{ID: "2", Name: "look", Arguments: "{}"}),
	}}
	in := input(ts)
	in.Limits.MaxToolRounds = 1
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != toolLimitNotice {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if n := len(s.messages); n == 0 || s.messages[n-1].Content != toolLimitNotice || s.messages[n-1].Phase != assistant.PhaseFinal || s.messages[n-1].StopReason != runtime.StopReasonToolLimit {
		t.Fatalf("expected final assistant message with toolLimitNotice and stopReason, got %+v", s.messages)
	}
}

func TestToolSchemaRejectionDropsOnlyOffendingTools(t *testing.T) {
	var runs atomic.Int32
	badSchema := json.RawMessage(`{"type":"object","properties":{"where":{"$ref":"#/$defs/predicate"}},"$defs":{"predicate":{"type":"object"}}}`)
	ts := ledgered(t,
		tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) { return "ok", nil }),
		tools.Tool{Name: "semantic_ai__generate_sql", Schema: badSchema, Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "", nil }},
		tools.Tool{Name: "dropbox_mcp__search", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "", nil }},
	)
	geminiErr := &llm.APIError{
		Status:  400,
		Message: `[{"error":{"code":400,"message":"ref loops are only supported if they include optional or nullable property values, or a potentially-zero-length array items, but a ref loop of required fields was found at $defs.predicate.oneOf.1.properties.all.items","status":"INVALID_ARGUMENT"}}]`,
	}
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		func(llm.Request) (llm.Response, error) { return llm.Response{}, geminiErr },
		calls(runtime.ToolCall{ID: "c1", Name: "look", Arguments: "{}"}),
		say("completed without semantic_ai"),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "completed without semantic_ai" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if runs.Load() != 1 {
		t.Fatalf("expected look to run once, ran %d", runs.Load())
	}
	if len(model.reqs) != 3 {
		t.Fatalf("expected 3 requests (1 failed + 2 succeeded), got %d", len(model.reqs))
	}
	for _, reqIdx := range []int{1, 2} {
		var names []string
		for _, spec := range model.reqs[reqIdx].Tools {
			names = append(names, spec.Name)
		}
		if len(names) != 2 || names[0] != "look" || names[1] != "dropbox_mcp__search" {
			t.Fatalf("req %d tools=%v, want [look dropbox_mcp__search]", reqIdx, names)
		}
	}
	if len(s.notices) != 1 || !strings.Contains(s.notices[0], "semantic_ai__generate_sql") {
		t.Fatalf("expected notice naming semantic_ai__generate_sql, got %v", s.notices)
	}
}

func TestUnattributedToolSchemaRejectionDropsPrefixedToolsFirst(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t,
		tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) { return "ok", nil }),
		tools.Tool{Name: "ext__broken", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "", nil }},
	)
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		func(llm.Request) (llm.Response, error) {
			return llm.Response{}, &llm.APIError{Status: 400, Message: "tool schema invalid"}
		},
		say("continued with builtins"),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "continued with builtins" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(model.reqs) != 2 || len(model.reqs[1].Tools) != 1 || model.reqs[1].Tools[0].Name != "look" {
		t.Fatalf("expected only look on retry, got %+v", model.reqs)
	}
	if len(s.notices) != 1 || !strings.Contains(s.notices[0], "ext__broken") {
		t.Fatalf("expected notice naming ext__broken, got %v", s.notices)
	}
}

func TestEffectForArgsBatchesReadsAndSerializesWrites(t *testing.T) {
	var inFlight, maxInFlight atomic.Int32
	meta := tools.Tool{
		Name:     "call_tool",
		Effect:   assistant.ToolWrite,
		Approval: tools.ApprovalNever,
		EffectForArgs: func(raw string) assistant.ToolEffect {
			if strings.Contains(raw, `"read"`) {
				return assistant.ToolRead
			}
			return assistant.ToolWrite
		},
		Exec: func(_ context.Context, raw json.RawMessage) (string, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			return string(raw), nil
		},
	}
	in := input([]tools.Tool{meta})
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		calls(
			runtime.ToolCall{ID: "c1", Name: "call_tool", Arguments: `{"name":"read","id":1}`},
			runtime.ToolCall{ID: "c2", Name: "call_tool", Arguments: `{"name":"read","id":2}`},
			runtime.ToolCall{ID: "c3", Name: "call_tool", Arguments: `{"name":"write","id":3}`},
		),
		say("done"),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	l := &loop{tools: map[string]tools.Tool{"call_tool": meta}}
	if !l.isRead(runtime.ToolCall{Name: "call_tool", Arguments: `{"name":"read"}`}) {
		t.Fatal("expected read target classified as read")
	}
	if !l.isWrite(runtime.ToolCall{Name: "call_tool", Arguments: `{"name":"write"}`}) {
		t.Fatal("expected write target classified as write")
	}
}

func TestNonSchema400DoesNotDropTools(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t,
		tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) { return "ok", nil }),
	)
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		func(llm.Request) (llm.Response, error) {
			return llm.Response{}, &llm.APIError{Status: 400, Message: "Function call is missing a thought_signature in functionCall parts."}
		},
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err == nil || out.Status != runtime.StatusFailed {
		t.Fatalf("expected failure, got out=%+v err=%v", out, err)
	}
	if len(s.notices) != 0 {
		t.Fatalf("expected no notices for non-schema 400, got %v", s.notices)
	}
}

func TestJoinedMultiModelErrorsStillRecoverSchemaRejection(t *testing.T) {
	var runs atomic.Int32
	predicateSchema := json.RawMessage(`{"type":"object","properties":{"where":{"$ref":"#/$defs/predicate"}},"$defs":{"predicate":{"type":"object"}}}`)
	ts := ledgered(t,
		tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) { return "ok", nil }),
		tools.Tool{Name: "semantic_ai__generate_sql", Schema: predicateSchema, Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "", nil }},
	)
	joinedErr := fmt.Errorf("all 2 models failed: %w", errors.Join(
		fmt.Errorf("primary: %w", &llm.APIError{Status: 503, Message: "service unavailable"}),
		fmt.Errorf("fallback: %w", &llm.APIError{Status: 400, Message: "ref loop at $defs.predicate.oneOf.1.properties.all.items"}),
	))
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		func(llm.Request) (llm.Response, error) { return llm.Response{}, joinedErr },
		say("recovered from joined error"),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "recovered from joined error" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(model.reqs) != 2 || len(model.reqs[1].Tools) != 1 || model.reqs[1].Tools[0].Name != "look" {
		t.Fatalf("expected only look on retry, got %+v", model.reqs)
	}
	if len(s.notices) != 1 || !strings.Contains(s.notices[0], "semantic_ai__generate_sql") {
		t.Fatalf("expected notice naming semantic_ai__generate_sql, got %v", s.notices)
	}
}

func TestDisabledToolRefusedAtExecutionTime(t *testing.T) {
	var badRuns atomic.Int32
	predicateSchema := json.RawMessage(`{"type":"object","properties":{"where":{"$ref":"#/$defs/predicate"}},"$defs":{"predicate":{"type":"object"}}}`)
	ts := ledgered(t,
		tool("look", assistant.ToolRead, tools.ApprovalNever, &atomic.Int32{}, func(json.RawMessage) (string, error) { return "ok", nil }),
		tools.Tool{Name: "semantic_ai__generate_sql", Schema: predicateSchema, Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) {
			badRuns.Add(1)
			return "should not run", nil
		}},
	)
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		func(llm.Request) (llm.Response, error) {
			return llm.Response{}, &llm.APIError{Status: 400, Message: "ref loop at $defs.predicate.oneOf.1.properties.all.items"}
		},
		// Model still hallucinates calling the dropped tool.
		calls(runtime.ToolCall{ID: "c1", Name: "semantic_ai__generate_sql", Arguments: "{}"}),
		say("acknowledged disabled"),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "acknowledged disabled" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if badRuns.Load() != 0 {
		t.Fatalf("expected disabled tool not to execute, ran %d times", badRuns.Load())
	}
	if len(s.ended) != 1 || !s.ended[0].Error || !strings.Contains(s.ended[0].Result, "disabled for this turn") {
		t.Fatalf("expected failed tool result for disabled tool, got %+v", s.ended)
	}
}

// What a call shows (tools.Show) is with its answer when the model is asked
// again, and a call that failed shows nothing.
func TestToolImagesReachTheNextModelCall(t *testing.T) {
	png := runtime.Image{MediaType: "image/png", Data: []byte("PNG")}
	draw := tools.Tool{Name: "draw", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(ctx context.Context, _ json.RawMessage) (string, error) {
		if !tools.Show(ctx, png) {
			return "", errors.New("the call had nowhere to show an image")
		}
		return "drawn", nil
	}}
	fail := tools.Tool{Name: "fail", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(ctx context.Context, _ json.RawMessage) (string, error) {
		tools.Show(ctx, png)
		return "", errors.New("no")
	}}
	var seen []runtime.Message
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "1", Name: "draw", Arguments: "{}"}, runtime.ToolCall{ID: "2", Name: "fail", Arguments: "{}"}),
		func(req llm.Request) (llm.Response, error) {
			seen = append([]runtime.Message(nil), req.Messages...)
			return say("looked")(req)
		},
	}}
	if _, err := newRuntime(model).Start(context.Background(), turn, input(ledgered(t, draw, fail)), &sink{}); err != nil {
		t.Fatal(err)
	}
	images := map[string]int{}
	for _, m := range seen {
		if m.Role == runtime.RoleTool {
			images[m.Name] = len(m.Images)
			if m.Name == "draw" && (len(m.Images) != 1 || string(m.Images[0].Data) != "PNG" || m.Content != "drawn") {
				t.Errorf("the draw call's answer: %q with %d images", m.Content, len(m.Images))
			}
		}
	}
	if images["draw"] != 1 || images["fail"] != 0 {
		t.Fatalf("images by tool: %v", images)
	}
}

func TestRequestForwardsTurnSystemAndCacheKey(t *testing.T) {
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		say("ok"),
	}}
	in := input(nil)
	in.System = []string{"static prefix"}
	in.TurnSystem = []string{"current time", "page annotation"}
	in.CacheKey = "sess-cache-key-123"
	out, err := newRuntime(model).Start(context.Background(), turn, in, &sink{})
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if len(model.reqs) != 1 {
		t.Fatalf("expected 1 request, got %d", len(model.reqs))
	}
	req := model.reqs[0]
	if got := strings.Join(req.System, "|"); got != "static prefix" {
		t.Errorf("req.System = %q, want %q", got, "static prefix")
	}
	if got := strings.Join(req.DynamicSystem, "|"); got != "current time|page annotation" {
		t.Errorf("req.DynamicSystem = %q, want %q", got, "current time|page annotation")
	}
	if req.CacheKey != "sess-cache-key-123" {
		t.Errorf("req.CacheKey = %q, want %q", req.CacheKey, "sess-cache-key-123")
	}
}

func TestAddUsageAccumulatesCacheTokens(t *testing.T) {
	total := addUsage(assistant.Usage{}, assistant.Usage{
		InputTokens:      100,
		OutputTokens:     20,
		CacheReadTokens:  60,
		CacheWriteTokens: 40,
		USDMicros:        15,
		Completeness:     assistant.UsageComplete,
		CostBasis:        assistant.CostCatalogEstimate,
	})
	total = addUsage(total, assistant.Usage{
		InputTokens:      120,
		OutputTokens:     30,
		CacheReadTokens:  100,
		CacheWriteTokens: 20,
		USDMicros:        10,
		Completeness:     assistant.UsageComplete,
		CostBasis:        assistant.CostCatalogEstimate,
	})
	if total.InputTokens != 220 || total.OutputTokens != 50 || total.CacheReadTokens != 160 || total.CacheWriteTokens != 60 || total.USDMicros != 25 {
		t.Fatalf("addUsage = %+v", total)
	}
	if total.Completeness != assistant.UsageComplete || total.CostBasis != assistant.CostCatalogEstimate {
		t.Fatalf("unexpected completeness/costBasis: %+v", total)
	}
}

func TestMaxTokensTextAutoContinuationAndCap(t *testing.T) {
	t.Run("recovers after one continuation and resets counter", func(t *testing.T) {
		model := &scripted{steps: []func(llm.Request) (llm.Response, error){
			func(llm.Request) (llm.Response, error) {
				return llm.Response{Content: "first half", StopReason: llm.StopReasonMaxTokens, Model: "m1"}, nil
			},
			func(req llm.Request) (llm.Response, error) {
				if err := runtime.ValidatePairing(req.Messages); err != nil {
					return llm.Response{}, err
				}
				last := req.Messages[len(req.Messages)-1]
				if last.Role != runtime.RoleUser || last.Content != outputContinuationPrompt {
					return llm.Response{}, fmt.Errorf("expected continuation prompt, got %+v", last)
				}
				return llm.Response{Content: "second half", StopReason: llm.StopReasonEndTurn, Model: "m1"}, nil
			},
		}}
		s := &sink{}
		out, err := newRuntime(model).Start(context.Background(), turn, input(nil), s)
		if err != nil || out.Status != runtime.StatusCompleted || out.Final != "second half" {
			t.Fatalf("outcome %+v err=%v", out, err)
		}
		if len(s.messages) != 2 {
			t.Fatalf("expected 2 assistant messages, got %+v", s.messages)
		}
		if s.messages[0].Phase != assistant.PhaseCommentary || s.messages[0].StopReason != runtime.StopReasonMaxTokens {
			t.Fatalf("first message %+v", s.messages[0])
		}
		if s.messages[1].Phase != assistant.PhaseFinal || s.messages[1].StopReason != "" {
			t.Fatalf("second message %+v", s.messages[1])
		}
	})

	t.Run("continues twice then stops at cap with notice", func(t *testing.T) {
		model := &scripted{steps: []func(llm.Request) (llm.Response, error){
			func(llm.Request) (llm.Response, error) {
				return llm.Response{Content: "part 1", StopReason: llm.StopReasonMaxTokens, Model: "m1"}, nil
			},
			func(llm.Request) (llm.Response, error) {
				return llm.Response{Content: "part 2", StopReason: llm.StopReasonMaxTokens, Model: "m1"}, nil
			},
			func(llm.Request) (llm.Response, error) {
				return llm.Response{Content: "part 3", StopReason: llm.StopReasonMaxTokens, Model: "m1"}, nil
			},
		}}
		s := &sink{}
		out, err := newRuntime(model).Start(context.Background(), turn, input(nil), s)
		if err != nil || out.Status != runtime.StatusCompleted {
			t.Fatalf("outcome %+v err=%v", out, err)
		}
		wantFinal := "part 3" + outputTruncatedNotice
		if out.Final != wantFinal {
			t.Fatalf("final = %q, want %q", out.Final, wantFinal)
		}
		if len(s.messages) != 3 {
			t.Fatalf("expected 3 messages, got %d", len(s.messages))
		}
		for i := range 2 {
			if s.messages[i].Phase != assistant.PhaseCommentary || s.messages[i].StopReason != runtime.StopReasonMaxTokens {
				t.Fatalf("message %d = %+v", i, s.messages[i])
			}
		}
		if last := s.messages[2]; last.Phase != assistant.PhaseFinal || last.StopReason != runtime.StopReasonMaxTokens || last.Content != wantFinal {
			t.Fatalf("final message = %+v", last)
		}
	})

	t.Run("empty truncated response omits leading blank lines", func(t *testing.T) {
		model := &scripted{steps: []func(llm.Request) (llm.Response, error){
			func(llm.Request) (llm.Response, error) {
				return llm.Response{Content: "   ", StopReason: llm.StopReasonMaxTokens, Model: "m1"}, nil
			},
		}}
		s := &sink{}
		out, err := newRuntime(model).Start(context.Background(), turn, input(nil), s)
		if err != nil || out.Status != runtime.StatusCompleted {
			t.Fatalf("outcome %+v err=%v", out, err)
		}
		want := strings.TrimLeft(outputTruncatedNotice, "\n")
		if out.Final != want || strings.HasPrefix(out.Final, "\n") {
			t.Fatalf("final = %q, want %q", out.Final, want)
		}
		if len(s.messages) != 1 || s.messages[0].Phase != assistant.PhaseFinal || s.messages[0].StopReason != runtime.StopReasonMaxTokens {
			t.Fatalf("messages = %+v", s.messages)
		}
	})

	t.Run("checkpoint and resume preserve OutputContinuations", func(t *testing.T) {
		// First turn hits max_tokens once, checkpoints OutputContinuations=1, then fails on 2nd model call.
		model1 := &scripted{steps: []func(llm.Request) (llm.Response, error){
			func(llm.Request) (llm.Response, error) {
				return llm.Response{Content: "chunk 1", StopReason: llm.StopReasonMaxTokens}, nil
			},
			func(llm.Request) (llm.Response, error) {
				return llm.Response{}, errors.New("worker crashed")
			},
		}}
		s1 := &sink{}
		if _, err := newRuntime(model1).Start(context.Background(), turn, input(nil), s1); err == nil {
			t.Fatal("expected error from simulated crash")
		}
		var st state
		if err := json.Unmarshal(s1.lastCheckpoint(), &st); err != nil {
			t.Fatal(err)
		}
		if st.OutputContinuations != 1 {
			t.Fatalf("checkpointed OutputContinuations = %d, want 1", st.OutputContinuations)
		}

		// Resumed turn gets 1 more continuation (reaching 2), then stops at cap on the next max_tokens.
		model2 := &scripted{steps: []func(llm.Request) (llm.Response, error){
			func(llm.Request) (llm.Response, error) {
				return llm.Response{Content: "chunk 2", StopReason: llm.StopReasonMaxTokens}, nil
			},
			func(llm.Request) (llm.Response, error) {
				return llm.Response{Content: "chunk 3", StopReason: llm.StopReasonMaxTokens}, nil
			},
		}}
		s2 := &sink{}
		out, err := newRuntime(model2).Resume(context.Background(), turn, runtime.Resumption{
			State: s1.lastCheckpoint(),
			Input: runtime.Input{System: []string{"you help"}},
		}, s2)
		if err != nil || out.Status != runtime.StatusCompleted || out.Final != "chunk 3"+outputTruncatedNotice {
			t.Fatalf("resumed outcome %+v err=%v", out, err)
		}
		if len(model2.reqs) != 2 {
			t.Fatalf("expected 2 requests on resume (cap preserved), got %d", len(model2.reqs))
		}
	})
}

func TestMaxTokensTruncatedToolCallsNotExecuted(t *testing.T) {
	t.Run("skips execution, pairs error tool results, and recovers", func(t *testing.T) {
		gatherTruncatedMetrics := func() (calls float64, durationSamples uint64) {
			fams, err := ctrlmetrics.Registry.Gather()
			if err != nil {
				t.Fatal(err)
			}
			for _, mf := range fams {
				for _, m := range mf.GetMetric() {
					var eff, out string
					for _, lp := range m.GetLabel() {
						switch lp.GetName() {
						case "effect":
							eff = lp.GetValue()
						case "outcome":
							out = lp.GetValue()
						}
					}
					if eff != "write" || out != "truncated_args" {
						continue
					}
					switch mf.GetName() {
					case "railgrid_ai_runtime_tool_calls_total":
						calls = m.GetCounter().GetValue()
					case "railgrid_ai_runtime_tool_duration_seconds":
						durationSamples = m.GetHistogram().GetSampleCount()
					}
				}
			}
			return calls, durationSamples
		}
		beforeCalls, beforeDurationSamples := gatherTruncatedMetrics()

		var runs atomic.Int32
		ts := ledgered(t, tool("write_file", assistant.ToolWrite, tools.ApprovalNever, &runs, nil))
		model := &scripted{steps: []func(llm.Request) (llm.Response, error){
			func(llm.Request) (llm.Response, error) {
				return llm.Response{
					Content:    "writing big file",
					StopReason: llm.StopReasonMaxTokens,
					Model:      "m1",
					ToolCalls: []runtime.ToolCall{
						{ID: "c1", Name: "write_file", Arguments: `{"path":"a.go","content":"trunc`},
						{ID: "c2", Name: "write_file", Arguments: `{"path":"b.go","content":"trunc`},
					},
				}, nil
			},
			func(req llm.Request) (llm.Response, error) {
				if err := runtime.ValidatePairing(req.Messages); err != nil {
					return llm.Response{}, err
				}
				// Expect [user, asst(c1,c2), tool(c1), tool(c2), steer?]
				if len(req.Messages) < 4 || req.Messages[2].Content != truncatedToolArgsNotice || req.Messages[3].Content != truncatedToolArgsNotice {
					return llm.Response{}, fmt.Errorf("unexpected messages after truncated tool call: %+v", req.Messages)
				}
				return llm.Response{
					StopReason: llm.StopReasonToolUse,
					ToolCalls:  []runtime.ToolCall{{ID: "c3", Name: "write_file", Arguments: `{"path":"a.go","content":"ok"}`}},
				}, nil
			},
			say("recovered"),
		}}
		s := &sink{}
		out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
		if err != nil || out.Status != runtime.StatusCompleted || out.Final != "recovered" {
			t.Fatalf("outcome %+v err=%v", out, err)
		}
		if runs.Load() != 1 {
			t.Fatalf("expected truncated tool calls not to run (only recovery call c3), got %d runs", runs.Load())
		}
		if len(s.messages) < 1 || s.messages[0].Phase != assistant.PhaseCommentary || s.messages[0].StopReason != runtime.StopReasonMaxTokens {
			t.Fatalf("first assistant message = %+v", s.messages)
		}
		if len(s.ended) != 3 || !s.ended[0].Error || s.ended[0].Result != truncatedToolArgsNotice || !s.ended[1].Error || s.ended[2].Error {
			t.Fatalf("tool ends = %+v", s.ended)
		}
		afterCalls, afterDurationSamples := gatherTruncatedMetrics()
		if afterCalls-beforeCalls != 2 {
			t.Fatalf("truncated_args tool_calls_total delta = %v, want 2", afterCalls-beforeCalls)
		}
		if afterDurationSamples != beforeDurationSamples {
			t.Fatalf("truncated_args observed tool_duration_seconds histogram: before=%d after=%d", beforeDurationSamples, afterDurationSamples)
		}
	})

	t.Run("repeated truncated tool calls trip tool_error_loop before maxRounds", func(t *testing.T) {
		var runs atomic.Int32
		ts := ledgered(t, tool("write_file", assistant.ToolWrite, tools.ApprovalNever, &runs, nil))
		var steps []func(llm.Request) (llm.Response, error)
		for i := 1; i <= 10; i++ {
			id := fmt.Sprintf("t%d", i)
			steps = append(steps, func(llm.Request) (llm.Response, error) {
				return llm.Response{
					StopReason: llm.StopReasonMaxTokens,
					ToolCalls:  []runtime.ToolCall{{ID: id, Name: "write_file", Arguments: `{"path":"huge.go","content":"cut`}},
				}, nil
			})
		}
		s := &sink{}
		out, err := newRuntime(&scripted{steps: steps}).Start(context.Background(), turn, input(ts), s)
		if err != nil || out.Status != runtime.StatusCompleted {
			t.Fatalf("outcome %+v err=%v", out, err)
		}
		if runs.Load() != 0 {
			t.Fatalf("expected 0 executions, got %d", runs.Load())
		}
		last := s.messages[len(s.messages)-1]
		if last.StopReason != runtime.StopReasonToolErrorLoop || !strings.Contains(last.Content, "write_file") {
			t.Fatalf("expected StopReasonToolErrorLoop naming write_file, got %+v", last)
		}
	})
}

func TestRefusalStopReason(t *testing.T) {
	t.Run("plain text refusal", func(t *testing.T) {
		model := &scripted{steps: []func(llm.Request) (llm.Response, error){
			func(llm.Request) (llm.Response, error) {
				return llm.Response{Content: "I cannot comply with that request.", StopReason: llm.StopReasonRefusal, Model: "m1"}, nil
			},
		}}
		s := &sink{}
		out, err := newRuntime(model).Start(context.Background(), turn, input(nil), s)
		if err != nil || out.Status != runtime.StatusCompleted || out.Final != "I cannot comply with that request." {
			t.Fatalf("outcome %+v err=%v", out, err)
		}
		if len(s.messages) != 1 || s.messages[0].Phase != assistant.PhaseFinal || s.messages[0].StopReason != runtime.StopReasonRefusal {
			t.Fatalf("messages = %+v", s.messages)
		}
	})

	t.Run("refusal with partial tool calls does not execute tools", func(t *testing.T) {
		var runs atomic.Int32
		ts := ledgered(t, tool("write_file", assistant.ToolWrite, tools.ApprovalNever, &runs, nil))
		model := &scripted{steps: []func(llm.Request) (llm.Response, error){
			func(llm.Request) (llm.Response, error) {
				return llm.Response{
					Content:    "Refused due to policy.",
					StopReason: llm.StopReasonRefusal,
					Model:      "m1",
					ToolCalls:  []runtime.ToolCall{{ID: "c1", Name: "write_file", Arguments: `{"path":"bad.txt"}`}},
				}, nil
			},
		}}
		s := &sink{}
		out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
		if err != nil || out.Status != runtime.StatusCompleted || out.Final != "Refused due to policy." {
			t.Fatalf("outcome %+v err=%v", out, err)
		}
		if runs.Load() != 0 {
			t.Fatalf("expected 0 tool executions on refusal, got %d", runs.Load())
		}
		if len(s.started) != 0 || len(s.ended) != 0 {
			t.Fatalf("expected no tool events on refusal, started=%v ended=%v", s.started, s.ended)
		}
		if len(s.messages) != 1 || s.messages[0].Phase != assistant.PhaseFinal || s.messages[0].StopReason != runtime.StopReasonRefusal || len(s.messages[0].ToolCalls) != 0 {
			t.Fatalf("messages = %+v", s.messages)
		}
	})

	t.Run("blank refusal content falls back to non-empty notice", func(t *testing.T) {
		for _, content := range []string{"", "   \n\t  "} {
			model := &scripted{steps: []func(llm.Request) (llm.Response, error){
				func(llm.Request) (llm.Response, error) {
					return llm.Response{Content: content, StopReason: llm.StopReasonRefusal, Model: "m1"}, nil
				},
			}}
			s := &sink{}
			out, err := newRuntime(model).Start(context.Background(), turn, input(nil), s)
			if err != nil || out.Status != runtime.StatusCompleted || out.Final != refusalNotice {
				t.Fatalf("content=%q: outcome %+v err=%v", content, out, err)
			}
			if len(s.messages) != 1 || s.messages[0].Phase != assistant.PhaseFinal || s.messages[0].StopReason != runtime.StopReasonRefusal || s.messages[0].Content != refusalNotice {
				t.Fatalf("content=%q: messages = %+v", content, s.messages)
			}
		}
	})
}

func TestRuntimeMetricsRegisteredAndRecorded(t *testing.T) {
	recordPruneMetric("pruned")
	recordPruneMetric("skipped")
	recordCompactionMetric("ok")
	recordLedgerEntriesMetric("file_read", 2)
	recordToolCallMetric("read", "ok", 10*time.Millisecond)
	recordLoopStopMetric(runtime.StopReasonMaxTokens)
	recordOutputContinuationMetric()

	families, err := ctrlmetrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, mf := range families {
		found[mf.GetName()] = true
	}
	want := []string{
		"railgrid_ai_runtime_prunes_total",
		"railgrid_ai_runtime_compactions_total",
		"railgrid_ai_runtime_compaction_ledger_entries_total",
		"railgrid_ai_runtime_tool_calls_total",
		"railgrid_ai_runtime_tool_duration_seconds",
		"railgrid_ai_runtime_loop_stops_total",
		"railgrid_ai_runtime_output_continuations_total",
	}
	for _, name := range want {
		if !found[name] {
			t.Errorf("expected metric %q to be registered on sdkmetrics.Registry", name)
		}
	}

	// Verify recordToolCallCountMetric increments counter without observing duration histogram.
	sampleCount := func() uint64 {
		fams, err := ctrlmetrics.Registry.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, mf := range fams {
			if mf.GetName() != "railgrid_ai_runtime_tool_duration_seconds" {
				continue
			}
			for _, m := range mf.GetMetric() {
				var eff, out string
				for _, lp := range m.GetLabel() {
					if lp.GetName() == "effect" {
						eff = lp.GetValue()
					}
					if lp.GetName() == "outcome" {
						out = lp.GetValue()
					}
				}
				if eff == "read" && out == "ok" {
					return m.GetHistogram().GetSampleCount()
				}
			}
		}
		return 0
	}
	beforeSamples := sampleCount()
	recordToolCallCountMetric("read", "ok")
	if afterSamples := sampleCount(); afterSamples != beforeSamples {
		t.Fatalf("recordToolCallCountMetric observed duration histogram: before=%d after=%d", beforeSamples, afterSamples)
	}
}
