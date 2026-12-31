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

package adk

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

	openaimodel "github.com/cloudwego/eino-ext/components/model/openai"
	einoadk "github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/filesystem"
	fsmiddleware "github.com/cloudwego/eino/adk/middlewares/filesystem"
	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"google.golang.org/genai"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// step answers one model request.
type step func(input []*schema.Message, opts []einomodel.Option) (*schema.Message, error)

// scripted is an eino chat model that answers each request with the next
// step, and records what it was asked.
type scripted struct {
	mu    sync.Mutex
	steps []step
	reqs  [][]*schema.Message
	tools [][]*schema.ToolInfo
}

func (s *scripted) next(input []*schema.Message, opts []einomodel.Option) (*schema.Message, error) {
	s.mu.Lock()
	s.reqs = append(s.reqs, append([]*schema.Message(nil), input...))
	s.tools = append(s.tools, einomodel.GetCommonOptions(nil, opts...).Tools)
	if len(s.steps) == 0 {
		s.mu.Unlock()
		return nil, errors.New("script exhausted")
	}
	st := s.steps[0]
	s.steps = s.steps[1:]
	s.mu.Unlock()
	out, err := st(input, opts)
	if err != nil {
		return nil, err
	}
	finish := "stop"
	if len(out.ToolCalls) > 0 {
		finish = "tool_calls"
	}
	out.ResponseMeta = &schema.ResponseMeta{FinishReason: finish, Usage: &schema.TokenUsage{PromptTokens: 10, CompletionTokens: 1, TotalTokens: 11}}
	return out, nil
}

func (s *scripted) Generate(_ context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.Message, error) {
	return s.next(input, opts)
}

// Stream sends the content a word at a time, then the calls and the finish.
func (s *scripted) Stream(_ context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	out, err := s.next(input, opts)
	if err != nil {
		return nil, err
	}
	var chunks []*schema.Message
	for _, word := range strings.SplitAfter(out.Content, " ") {
		if word != "" {
			chunks = append(chunks, &schema.Message{Role: schema.Assistant, Content: word})
		}
	}
	chunks = append(chunks, &schema.Message{Role: schema.Assistant, ToolCalls: out.ToolCalls, ResponseMeta: out.ResponseMeta})
	return schema.StreamReaderFromArray(chunks), nil
}

func (s *scripted) requests() [][]*schema.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]*schema.Message(nil), s.reqs...)
}

func say(text string) step {
	return func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
		return schema.AssistantMessage(text, nil), nil
	}
}

func call(cs ...runtime.ToolCall) step {
	return func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
		var out []schema.ToolCall
		for i, c := range cs {
			index := i
			out = append(out, schema.ToolCall{Index: &index, ID: c.ID, Type: "function", Function: schema.FunctionCall{Name: c.Name, Arguments: c.Arguments}})
		}
		return schema.AssistantMessage("", out), nil
	}
}

// echo answers with the last message the model was sent.
func echo(prefix string) step {
	return func(input []*schema.Message, _ []einomodel.Option) (*schema.Message, error) {
		return schema.AssistantMessage(prefix+input[len(input)-1].Content, nil), nil
	}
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
	steering    []runtime.Message
	notices     []string
	events      []string
	failToolEnd string
	abort       error
}

var (
	_ runtime.EventSink  = (*sink)(nil)
	_ runtime.NoticeSink = (*sink)(nil)
)

func (s *sink) Delta(text string) { s.mu.Lock(); s.text.WriteString(text); s.mu.Unlock() }
func (s *sink) Reasoning(string)  {}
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
	s.retained = append(s.retained, retained)
	return nil
}
func (s *sink) ToolStart(_ context.Context, c runtime.ToolCall) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, c.ID)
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
func (s *sink) Aborted(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.abort
}
func (s *sink) Event(_ context.Context, typ assistant.EventType, data json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, string(typ)+" "+string(data))
	return nil
}
func (s *sink) Notice(_ context.Context, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notices = append(s.notices, text)
	return nil
}

func (s *sink) steer(text string) {
	s.mu.Lock()
	s.steering = append(s.steering, runtime.Message{Role: runtime.RoleUser, Content: text})
	s.mu.Unlock()
}

func (s *sink) lastCheckpoint() json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkpoints[len(s.checkpoints)-1]
}

func newRuntime(models ...*scripted) *Runtime {
	return New(Options{
		Backoff: time.Millisecond,
		NewModel: func(_ context.Context, s resolve.Settings) (einomodel.BaseChatModel, error) {
			for i, m := range models {
				if s.Model == fmt.Sprint("m", i) {
					return m, nil
				}
			}
			return nil, fmt.Errorf("no model %s", s.Model)
		},
	})
}

// ledgered assembles tools with a ledger in a fresh memory store, the way
// the engine does for a turn.
func ledgered(t *testing.T, ts ...tools.Tool) []tools.Tool {
	t.Helper()
	ctx := context.Background()
	s := memory.New()
	scope := assistant.Scope{Cluster: "c", OwnerKind: "Project", Owner: "p", OwnerUID: "u"}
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

func models(n int) []resolve.Settings {
	out := make([]resolve.Settings, n)
	for i := range out {
		out[i] = resolve.Settings{Model: fmt.Sprint("m", i), ModelID: fmt.Sprint("model-", i)}
	}
	return out
}

func input(ts []tools.Tool) runtime.Input {
	return runtime.Input{
		System:   []string{"you help"},
		Messages: []runtime.Message{{Role: runtime.RoleUser, Content: "do it"}},
		Tools:    ts,
		Models:   models(1),
	}
}

var turn = runtime.Turn{TurnID: "t1"}

func TestToolRound(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t,
		tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(args json.RawMessage) (string, error) { return "saw " + string(args), nil }),
		tool("fail", assistant.ToolWrite, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
			return "", errors.New("no luck, token=abc123")
		}))
	model := &scripted{steps: []step{
		call(runtime.ToolCall{ID: "1", Name: "look", Arguments: ` {"b":1, "a":2} `}, runtime.ToolCall{ID: "2", Name: "fail", Arguments: "{}"}),
		say("all done here"),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != "all done here" || runs.Load() != 2 {
		t.Fatalf("outcome %+v after %d runs", out, runs.Load())
	}
	if out.Usage.InputTokens != 20 || out.Usage.Completeness != assistant.UsageComplete {
		t.Fatalf("usage %+v", out.Usage)
	}
	reqs := model.requests()
	if len(reqs) != 2 || reqs[0][0].Role != schema.System || reqs[0][0].Content != "you help" {
		t.Fatalf("requests %+v", reqs)
	}
	second := reqs[1]
	// system, user, assistant(calls), two results in the model's order
	if len(second) != 5 || second[3].ToolCallID != "1" || second[3].Content != `saw {"a":2,"b":1}` || second[4].ToolCallID != "2" {
		t.Fatalf("second request %+v", second)
	}
	if !strings.HasPrefix(second[4].Content, "error: no luck") || strings.Contains(second[4].Content, "abc123") {
		t.Fatalf("a failed call is shown redacted: %q", second[4].Content)
	}
	if len(s.messages) != 2 || s.messages[0].Phase != assistant.PhaseCommentary || len(s.messages[0].ToolCalls) != 2 ||
		s.messages[1].Phase != assistant.PhaseFinal || s.messages[1].Model != "m0" || s.text.String() != "all done here" {
		t.Fatalf("messages %+v, text %q", s.messages, s.text.String())
	}
	if len(s.started) != 2 || len(s.ended) != 2 {
		t.Fatalf("tool items started %v ended %+v", s.started, s.ended)
	}
	for _, r := range s.ended {
		if r.Call.ID == "2" && !r.Error {
			t.Fatalf("failed call reported as success: %+v", r)
		}
	}
	if len(model.tools[0]) != 2 {
		t.Fatalf("tools offered %+v", model.tools[0])
	}
}

func TestReadsRunInParallel(t *testing.T) {
	var runs atomic.Int32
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
	model := &scripted{steps: []step{
		call(runtime.ToolCall{ID: "1", Name: "a", Arguments: "{}"}, runtime.ToolCall{ID: "2", Name: "b", Arguments: "{}"}),
		echo("last: "),
	}}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), &sink{})
	if err != nil || out.Final != "last: read" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
}

func TestDuplicateAndMissingCallIDsAreRenamed(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(args json.RawMessage) (string, error) {
		return "saw " + string(args), nil
	}))
	model := &scripted{steps: []step{
		call(runtime.ToolCall{ID: "call_0", Name: "look", Arguments: `{"n":1}`}),
		call(runtime.ToolCall{ID: "call_0", Name: "look", Arguments: `{"n":1}`}, runtime.ToolCall{Name: "look", Arguments: `{"n":2}`}),
		say("done"),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Final != "done" || runs.Load() != 3 {
		t.Fatalf("outcome %+v after %d runs: %v", out, runs.Load(), err)
	}
	seen := map[string]bool{}
	for _, id := range s.started {
		if seen[id] || id == "" {
			t.Fatalf("call ids %v", s.started)
		}
		seen[id] = true
	}
	var history []runtime.Message
	for _, m := range model.requests()[2] {
		rm := runtime.Message{Role: runtime.Role(m.Role), Content: m.Content, ToolCallID: m.ToolCallID}
		for _, c := range m.ToolCalls {
			rm.ToolCalls = append(rm.ToolCalls, runtime.ToolCall{ID: c.ID, Name: c.Function.Name})
		}
		if m.Role != schema.System {
			history = append(history, rm)
		}
	}
	if err := runtime.ValidatePairing(history); err != nil {
		t.Fatal(err)
	}
}

func TestParkOnApprovalAndResume(t *testing.T) {
	for _, approved := range []bool{true, false} {
		t.Run(fmt.Sprint("approved=", approved), func(t *testing.T) {
			var runs atomic.Int32
			ts := ledgered(t, tool("deploy", assistant.ToolWrite, tools.ApprovalOnRequest, &runs, nil))
			model := &scripted{steps: []step{
				call(runtime.ToolCall{ID: "c1", Name: "deploy", Arguments: `{"env":"prod"}`}),
				echo("saw: "),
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
			var payload tools.ApprovalPayload
			if err := json.Unmarshal(out.Parked.Payload, &payload); err != nil || payload.Tool != "deploy" || payload.CallID != "c1" {
				t.Fatalf("payload %s: %v", out.Parked.Payload, err)
			}
			// The adapter handed the parked state to the sink too.
			if string(s.lastCheckpoint()) != string(out.Parked.State) {
				t.Fatal("the parked checkpoint did not reach the sink")
			}
			resumed := &sink{}
			out, err = rt.Resume(context.Background(), turn, runtime.Resumption{
				State:    out.Parked.State,
				Decision: &runtime.Decision{Kind: assistant.RequestApproval, CallID: "c1", Approved: approved, Note: "not now"},
				Input:    runtime.Input{System: []string{"you help, now"}, Tools: ts, Models: models(1)},
			}, resumed)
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
			last := model.requests()[1]
			if last[0].Role != schema.System || last[0].Content != "you help, now" {
				t.Fatalf("a resume speaks with the prompt it was given now: %+v", last[0])
			}
			if len(resumed.ended) != 1 || resumed.ended[0].Error == approved {
				t.Fatalf("settled %+v", resumed.ended)
			}
		})
	}
}

func TestParkedWithoutDecisionParksAgain(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("deploy", assistant.ToolWrite, tools.ApprovalAlways, &runs, nil))
	model := &scripted{steps: []step{call(runtime.ToolCall{ID: "c1", Name: "deploy", Arguments: `{}`})}}
	rt := newRuntime(model)
	out, err := rt.Start(context.Background(), turn, input(ts), &sink{})
	if err != nil || out.Status != runtime.StatusParked {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	out, err = rt.Resume(context.Background(), turn, runtime.Resumption{State: out.Parked.State, Input: runtime.Input{Tools: ts, Models: models(1)}}, &sink{})
	if err != nil || out.Status != runtime.StatusParked || out.Parked.CallID != "c1" || runs.Load() != 0 {
		t.Fatalf("outcome %+v after %d runs: %v", out, runs.Load(), err)
	}
}

func TestAskUserAndResume(t *testing.T) {
	set, _ := tools.AskUser().Open(context.Background(), tools.TurnInfo{})
	ts := ledgered(t, set.Tools...)
	model := &scripted{steps: []step{
		call(runtime.ToolCall{ID: "q", Name: tools.AskUserName, Arguments: `{"question":"which env?"}`}),
		echo("going to "),
	}}
	rt := newRuntime(model)
	out, err := rt.Start(context.Background(), turn, input(ts), &sink{})
	if err != nil || out.Status != runtime.StatusParked || out.Parked.Kind != assistant.RequestInput || out.Parked.Prompt != "which env?" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	s := &sink{}
	out, err = rt.Resume(context.Background(), turn, runtime.Resumption{
		State: out.Parked.State, Decision: &runtime.Decision{Kind: assistant.RequestInput, CallID: "q", Answer: "staging"}, Input: runtime.Input{Tools: ts, Models: models(1)},
	}, s)
	if err != nil || out.Final != "going to staging" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(s.ended) != 1 || s.ended[0].Result != "staging" || s.ended[0].Error {
		t.Fatalf("answered call %+v", s.ended)
	}
}

// TestCrashResumesFromCheckpointExactlyOnce kills the turn while the calls
// of a response run; the resumed turn replays the response instead of
// asking the model again, the ledger answers the call that settled, and no
// call runs twice.
func TestCrashResumesFromCheckpointExactlyOnce(t *testing.T) {
	var first, second atomic.Int32
	ts := ledgered(t,
		tool("w1", assistant.ToolWrite, tools.ApprovalNever, &first, nil),
		tool("w2", assistant.ToolWrite, tools.ApprovalNever, &second, nil))
	model := &scripted{steps: []step{
		call(runtime.ToolCall{ID: "a", Name: "w1", Arguments: "{}"}, runtime.ToolCall{ID: "b", Name: "w2", Arguments: "{}"}),
		func(input []*schema.Message, _ []einomodel.Option) (*schema.Message, error) {
			var results []string
			for _, m := range input {
				if m.Role == schema.Tool {
					results = append(results, m.ToolCallID+"="+m.Content)
				}
			}
			return schema.AssistantMessage(strings.Join(results, ","), nil), nil
		},
	}}
	rt := newRuntime(model)
	crashed := &sink{failToolEnd: "a"}
	if _, err := rt.Start(context.Background(), turn, input(ts), crashed); err == nil {
		t.Fatal("the turn survived its worker")
	}
	if first.Load() != 1 {
		t.Fatalf("before the crash: w1 ran %d times", first.Load())
	}
	resumed := &sink{}
	out, err := rt.Resume(context.Background(), turn, runtime.Resumption{State: crashed.lastCheckpoint(), Input: runtime.Input{Tools: ts, Models: models(1)}}, resumed)
	if err != nil {
		t.Fatal(err)
	}
	if out.Final != "a=w1 ok,b=w2 ok" || first.Load() != 1 || second.Load() != 1 || len(model.requests()) != 2 {
		t.Fatalf("outcome %+v: w1 %d, w2 %d, %d model requests", out, first.Load(), second.Load(), len(model.requests()))
	}
	// The replayed response was reported before the crash, not again.
	if len(resumed.messages) != 1 || resumed.messages[0].Phase != assistant.PhaseFinal {
		t.Fatalf("resumed messages %+v", resumed.messages)
	}
}

// TestCrashBeforeTheResponseAsksAgain recovers from the checkpoint taken
// before a model request: the request is asked again.
func TestCrashBeforeTheResponseAsksAgain(t *testing.T) {
	model := &scripted{steps: []step{
		func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
			return nil, &openaimodel.APIError{HTTPStatusCode: 400, Message: "bad request"}
		},
		say("second try"),
	}}
	rt := newRuntime(model)
	crashed := &sink{}
	if _, err := rt.Start(context.Background(), turn, input(nil), crashed); err == nil {
		t.Fatal("a refused request succeeded")
	}
	out, err := rt.Resume(context.Background(), turn, runtime.Resumption{State: crashed.lastCheckpoint(), Input: runtime.Input{System: []string{"you help"}, Models: models(1)}}, &sink{})
	if err != nil || out.Final != "second try" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if got := model.requests()[1]; len(got) != 2 || got[0].Content != "you help" || got[1].Content != "do it" {
		t.Fatalf("recovered request %+v", got)
	}
}

func TestSummarizationOnLongTranscript(t *testing.T) {
	model := &scripted{steps: []step{
		func(input []*schema.Message, opts []einomodel.Option) (*schema.Message, error) {
			if last := input[len(input)-1]; last.Content != runtime.CompactionPrompt {
				return nil, fmt.Errorf("not a compaction request: %q", last.Content)
			}
			if tools := einomodel.GetCommonOptions(nil, opts...).Tools; len(tools) != 0 {
				return nil, errors.New("a compaction request offered tools")
			}
			return schema.AssistantMessage("the user wants it done", nil), nil
		},
		say("answer"),
	}}
	in := input(nil)
	in.Models[0].ContextWindow = 400
	in.Messages = []runtime.Message{
		{Role: runtime.RoleUser, Content: strings.Repeat("old ", 400)},
		{Role: runtime.RoleAssistant, Content: "ok"},
		{Role: runtime.RoleUser, Content: "now"},
	}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil || out.Final != "answer" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	// The newest user messages are kept whole while they fit, and the one
	// that does not is cut to what is left.
	if len(s.compacted) != 1 || s.compacted[0] != "the user wants it done" || len(s.retained[0]) != 2 ||
		!strings.HasSuffix(s.retained[0][0], "[... user message truncated during compaction ...]") || s.retained[0][1] != "now" {
		t.Fatalf("compacted %q retaining %q", s.compacted, s.retained)
	}
	got := model.requests()[1]
	if len(got) != 4 || got[0].Role != schema.System || got[1].Content != s.retained[0][0] || got[2].Content != "now" ||
		!runtime.IsSummary(runtime.Message{Role: runtime.RoleUser, Content: got[3].Content}) {
		t.Fatalf("compacted conversation %+v", got)
	}
	if n := tokens(got[1].Content); n > 300 {
		t.Fatalf("the retained message is %d tokens, past the budget", n)
	}
	if out.Usage.InputTokens != 20 {
		t.Fatalf("the summary request is counted: %+v", out.Usage)
	}
}

func TestOverflowReducesAndRetries(t *testing.T) {
	model := &scripted{steps: []step{
		func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
			return nil, &openaimodel.APIError{HTTPStatusCode: 400, Message: "This model's maximum context length is 8192 tokens"}
		},
		say("done after trimming"),
	}}
	in := input(nil)
	in.Messages = []runtime.Message{
		{Role: runtime.RoleUser, Content: "earlier"},
		{Role: runtime.RoleAssistant, Content: "long answer"},
		{Role: runtime.RoleUser, Content: "do it"},
	}
	out, err := newRuntime(model).Start(context.Background(), turn, in, &sink{})
	if err != nil || out.Final != "done after trimming" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	reqs := model.requests()
	if len(reqs) != 2 || len(reqs[0]) != 4 || len(reqs[1]) != 3 || reqs[1][0].Role != schema.System || reqs[1][1].Content != "long answer" {
		t.Fatalf("requests %+v", reqs)
	}
}

func TestRetryableFailureIsRetried(t *testing.T) {
	model := &scripted{steps: []step{
		func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
			return nil, &openaimodel.APIError{HTTPStatusCode: 503, Message: "overloaded"}
		},
		say("after a retry"),
	}}
	out, err := newRuntime(model).Start(context.Background(), turn, input(nil), &sink{})
	if err != nil || out.Final != "after a retry" || len(model.requests()) != 2 {
		t.Fatalf("outcome %+v after %d requests: %v", out, len(model.requests()), err)
	}
}

func TestFallbackModelAnswers(t *testing.T) {
	primary := &scripted{steps: []step{
		func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
			return nil, &openaimodel.APIError{HTTPStatusCode: 401, Message: "bad key"}
		},
	}}
	fallback := &scripted{steps: []step{say("from the fallback")}}
	in := input(nil)
	in.Models = models(2)
	s := &sink{}
	out, err := newRuntime(primary, fallback).Start(context.Background(), turn, in, s)
	if err != nil || out.Final != "from the fallback" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if s.messages[0].Model != "m1" {
		t.Fatalf("answered by %q", s.messages[0].Model)
	}
}

func TestSteering(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, nil))
	s := &sink{}
	model := &scripted{steps: []step{
		func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
			s.steer("also check b")
			return call(runtime.ToolCall{ID: "1", Name: "look", Arguments: "{}"})(nil, nil)
		},
		// Steering that arrives with the answer carries the turn on.
		func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
			s.steer("and c")
			return schema.AssistantMessage("checked b", nil), nil
		},
		echo("then: "),
	}}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Final != "then: and c" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	reqs := model.requests()
	if got := reqs[1]; got[len(got)-1].Content != "also check b" || got[len(got)-2].Role != schema.Tool {
		t.Fatalf("steering not delivered before the next request: %+v", got)
	}
	if got := reqs[2]; got[len(got)-2].Content != "checked b" || got[len(got)-1].Content != "and c" {
		t.Fatalf("steering after the answer: %+v", got)
	}
	if len(s.messages) != 3 || s.messages[1].Phase != assistant.PhaseCommentary || s.messages[2].Phase != assistant.PhaseFinal {
		t.Fatalf("phases %+v", s.messages)
	}
}

func TestAbort(t *testing.T) {
	stopped := &sink{abort: errors.New("interrupted")}
	out, err := newRuntime(&scripted{}).Start(context.Background(), turn, input(nil), stopped)
	if err == nil || err.Error() != "interrupted" || out.Status != runtime.StatusCanceled {
		t.Fatalf("aborted outcome %+v: %v", out, err)
	}
}

func TestAbortBeforeACall(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("w", assistant.ToolWrite, tools.ApprovalNever, &runs, nil))
	s := &sink{}
	model := &scripted{steps: []step{
		func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
			s.mu.Lock()
			s.abort = errors.New("interrupted")
			s.mu.Unlock()
			return call(runtime.ToolCall{ID: "1", Name: "w", Arguments: "{}"})(nil, nil)
		},
	}}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err == nil || out.Status != runtime.StatusCanceled || runs.Load() != 0 {
		t.Fatalf("aborted outcome %+v after %d runs: %v", out, runs.Load(), err)
	}
}

func TestStopCancelsARunningCall(t *testing.T) {
	started := make(chan struct{})
	var runs atomic.Int32
	ts := ledgered(t, tools.Tool{Name: "slow", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(ctx context.Context, _ json.RawMessage) (string, error) {
		runs.Add(1)
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}})
	model := &scripted{steps: []step{call(runtime.ToolCall{ID: "1", Name: "slow", Arguments: "{}"})}}
	rt := newRuntime(model)
	go func() {
		<-started
		_ = rt.Stop(context.Background(), turn)
	}()
	done := make(chan struct{})
	var out runtime.Outcome
	var err error
	go func() {
		out, err = rt.Start(context.Background(), turn, input(ts), &sink{})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not stop the turn")
	}
	if err == nil || out.Status != runtime.StatusCanceled {
		t.Fatalf("stopped outcome %+v: %v", out, err)
	}
}

func TestMaxIterationsEndsWithNotice(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, nil))
	model := &scripted{steps: []step{
		call(runtime.ToolCall{ID: "1", Name: "look", Arguments: "{}"}),
		call(runtime.ToolCall{ID: "2", Name: "look", Arguments: "{}"}),
		call(runtime.ToolCall{ID: "3", Name: "look", Arguments: "{}"}),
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

func TestOutcomeCanceledOnMaxIterationsRespectsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ts := &turnState{sink: &sink{}}
	out, err := ts.outcome(ctx, einoadk.ErrExceedMaxIterations)
	if !errors.Is(err, context.Canceled) || out.Status != runtime.StatusCanceled {
		t.Fatalf("expected StatusCanceled on canceled ctx, got out=%+v err=%v", out, err)
	}
}

func TestUnknownToolIsAFailedCall(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, nil))
	model := &scripted{steps: []step{
		call(runtime.ToolCall{ID: "1", Name: "nope", Arguments: "{}"}),
		echo("saw: "),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Final != `saw: error: unknown tool "nope"` {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(s.ended) != 1 || !s.ended[0].Error {
		t.Fatalf("settled %+v", s.ended)
	}
}

func TestWriteTodosIsAPlanEvent(t *testing.T) {
	model := &scripted{steps: []step{
		call(runtime.ToolCall{ID: "1", Name: writeTodosTool, Arguments: `{"todos":[{"content":"Read","activeForm":"Reading","status":"in_progress"},{"content":"Write","activeForm":"Writing","status":"pending"}]}`}),
		say("planned"),
	}}
	in := input(nil)
	in.Config = &TurnOptions{WriteTodos: true}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil || out.Final != "planned" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(s.events) != 1 || !strings.HasPrefix(s.events[0], string(PlanEvent)+` {"steps":[{"content":"Read","activeForm":"Reading","status":"in_progress"}`) {
		t.Fatalf("events %q", s.events)
	}
	if len(s.started) != 1 || len(s.ended) != 1 {
		t.Fatalf("the write_todos call reached the transcript: %v %+v", s.started, s.ended)
	}
}

func TestTurnOptions(t *testing.T) {
	in := input(nil)
	in.Config = "nonsense"
	if _, err := newRuntime(&scripted{}).Start(context.Background(), turn, in, &sink{}); err == nil {
		t.Fatal("a foreign runtime config was accepted")
	}
	if _, err := newRuntime(&scripted{}).Resume(context.Background(), turn, runtime.Resumption{State: json.RawMessage(`{"version":9}`)}, &sink{}); err == nil {
		t.Fatal("a state of another version was accepted")
	}
}

func TestReductionClearsOldResults(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(args json.RawMessage) (string, error) {
		return strings.Repeat("payload ", 100) + string(args), nil
	}), tool("edit", assistant.ToolWrite, tools.ApprovalNever, &runs, nil))
	model := &scripted{steps: []step{
		call(runtime.ToolCall{ID: "1", Name: "look", Arguments: `{"n":1}`}),
		call(runtime.ToolCall{ID: "2", Name: "edit", Arguments: `{}`}),
		call(runtime.ToolCall{ID: "3", Name: "look", Arguments: `{"n":3}`}),
		say("done"),
	}}
	in := input(ts)
	in.Config = TurnOptions{Reduction: Reduction{
		MaxTokens: 100, RetainGroups: 1,
		Rewrite: func(_ context.Context, call *schema.Message, results []*schema.Message) ([]*schema.Message, error) {
			if call.ToolCalls[0].Function.Name != "edit" {
				return append([]*schema.Message{call}, results...), nil
			}
			return []*schema.Message{SyntheticMessage(schema.UserMessage("Edit evidence: the edit succeeded."))}, nil
		},
	}}
	out, err := newRuntime(model).Start(context.Background(), turn, in, &sink{})
	if err != nil || out.Final != "done" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	last := model.requests()[3]
	var cleared, kept, evidence bool
	for _, m := range last {
		switch {
		case m.Role == schema.Tool && m.ToolCallID == "1" && m.Content == "[Old tool result content cleared]":
			cleared = true
		case m.Role == schema.Tool && m.ToolCallID == "3" && strings.HasSuffix(m.Content, `{"n":3}`):
			kept = true
		case m.Role == schema.User && m.Content == "Edit evidence: the edit succeeded." && synthetic(m):
			evidence = true
		}
	}
	if !cleared || !kept || !evidence {
		t.Fatalf("cleared %v kept %v evidence %v in %+v", cleared, kept, evidence, last)
	}
}

func TestFilesystemHook(t *testing.T) {
	backend := filesystem.NewInMemoryBackend()
	if err := backend.Write(context.Background(), &filesystem.WriteRequest{FilePath: "/README.md", Content: "hello from the workspace"}); err != nil {
		t.Fatal(err)
	}
	model := &scripted{steps: []step{
		call(runtime.ToolCall{ID: "1", Name: "read_file", Arguments: `{"file_path":"/README.md"}`}),
		echo("read: "),
	}}
	in := input(nil)
	prompt := "Files are under /."
	in.Config = &TurnOptions{Filesystem: &fsmiddleware.MiddlewareConfig{Backend: backend, CustomSystemPrompt: &prompt}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil || !strings.Contains(out.Final, "hello from the workspace") {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(s.started) != 1 || len(s.ended) != 1 || s.ended[0].Call.Name != "read_file" {
		t.Fatalf("the filesystem call reached the transcript: %v %+v", s.started, s.ended)
	}
	if first := model.requests()[0][0]; first.Role != schema.System || first.Content != "you help\nFiles are under /." {
		t.Fatalf("the filesystem middleware's prompt follows the turn's: %q", first.Content)
	}
}

func TestOutputCap(t *testing.T) {
	var caps []int
	model := &scripted{steps: []step{func(_ []*schema.Message, opts []einomodel.Option) (*schema.Message, error) {
		if n := einomodel.GetCommonOptions(nil, opts...).MaxTokens; n != nil {
			caps = append(caps, *n)
		}
		return schema.AssistantMessage("ok", nil), nil
	}}}
	in := input(nil)
	in.Limits.MaxOutputTokens = 9000
	in.Models[0].MaxOutputTokens = 2048
	if out, err := newRuntime(model).Start(context.Background(), turn, in, &sink{}); err != nil || out.Final != "ok" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(caps) != 1 || caps[0] != 2048 {
		t.Fatalf("caps %v, want the model's own 2048", caps)
	}
}

func TestBridgeFailureIsolatesBadToolWithNotice(t *testing.T) {
	var runs atomic.Int32
	model := &scripted{steps: []step{
		call(runtime.ToolCall{ID: "1", Name: "look", Arguments: "{}"}),
		say("done"),
	}}
	in := input([]tools.Tool{
		{Name: "broken", Schema: json.RawMessage(`{not json`), Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "", nil }},
		tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) { return "ok", nil }),
	})
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "done" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if runs.Load() != 1 {
		t.Fatalf("expected look to run once, ran %d", runs.Load())
	}
	if len(model.tools) == 0 || len(model.tools[0]) != 1 || model.tools[0][0].Name != "look" {
		t.Fatalf("expected only look passed to model, got %+v", model.tools)
	}
	if len(s.notices) != 1 || !strings.Contains(s.notices[0], "broken") {
		t.Fatalf("expected notice naming broken tool, got %v", s.notices)
	}
}

type lazyStreamErrorModel struct {
	mu    sync.Mutex
	tools [][]*schema.ToolInfo
	calls int
}

func (m *lazyStreamErrorModel) Generate(context.Context, []*schema.Message, ...einomodel.Option) (*schema.Message, error) {
	return nil, errors.New("unexpected Generate call")
}

func (m *lazyStreamErrorModel) Stream(_ context.Context, _ []*schema.Message, opts ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	m.mu.Lock()
	m.calls++
	n := m.calls
	m.tools = append(m.tools, einomodel.GetCommonOptions(nil, opts...).Tools)
	m.mu.Unlock()

	reader, writer := schema.Pipe[*schema.Message](1)
	go func() {
		defer writer.Close()
		if n == 1 {
			// Mimic eino-ext/gemini returning HTTP 400 lazily on first Recv().
			writer.Send(nil, genai.APIError{
				Code:    400,
				Message: "ref loops are only supported if they include optional or nullable property values, or a potentially-zero-length array items, but a ref loop of required fields was found at $defs.predicate.oneOf.1.properties.all.items",
				Status:  "INVALID_ARGUMENT",
			})
			return
		}
		if n == 2 {
			idx := 0
			writer.Send(&schema.Message{
				Role:      schema.Assistant,
				ToolCalls: []schema.ToolCall{{Index: &idx, ID: "c1", Type: "function", Function: schema.FunctionCall{Name: "look", Arguments: "{}"}}},
				ResponseMeta: &schema.ResponseMeta{
					FinishReason: "tool_calls",
					Usage:        &schema.TokenUsage{PromptTokens: 10, CompletionTokens: 1, TotalTokens: 11},
				},
			}, nil)
			return
		}
		writer.Send(&schema.Message{
			Role:    schema.Assistant,
			Content: "recovered after dropping predicate tool",
			ResponseMeta: &schema.ResponseMeta{
				FinishReason: "stop",
				Usage:        &schema.TokenUsage{PromptTokens: 12, CompletionTokens: 3, TotalTokens: 15},
			},
		}, nil)
	}()
	return reader, nil
}

func TestADKLazyStreamSchemaRejectionDropsOffendingTool(t *testing.T) {
	var runs atomic.Int32
	predicateSchema := json.RawMessage(`{"type":"object","properties":{"where":{"$ref":"#/$defs/predicate"}},"$defs":{"predicate":{"type":"object"}}}`)
	in := input([]tools.Tool{
		tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) { return "ok", nil }),
		{Name: "semantic_ai__generate_sql", Schema: predicateSchema, Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "", nil }},
		{Name: "dropbox_mcp__search", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "", nil }},
	})
	m := &lazyStreamErrorModel{}
	rt := New(Options{NewModel: func(context.Context, resolve.Settings) (einomodel.BaseChatModel, error) { return m, nil }})
	s := &sink{}
	out, err := rt.Start(context.Background(), turn, in, s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "recovered after dropping predicate tool" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if runs.Load() != 1 {
		t.Fatalf("expected look to run once, ran %d", runs.Load())
	}
	if len(m.tools) != 3 {
		t.Fatalf("expected 3 model stream calls, got %d", len(m.tools))
	}
	for _, callIdx := range []int{1, 2} {
		var names []string
		for _, ti := range m.tools[callIdx] {
			names = append(names, ti.Name)
		}
		if len(names) != 2 || names[0] != "look" || names[1] != "dropbox_mcp__search" {
			t.Fatalf("call %d tools=%v, want [look dropbox_mcp__search]", callIdx, names)
		}
	}
	if len(s.notices) != 1 || !strings.Contains(s.notices[0], "semantic_ai__generate_sql") {
		t.Fatalf("expected notice naming semantic_ai__generate_sql, got %v", s.notices)
	}
}

func TestADKNonSchema400DoesNotDropTools(t *testing.T) {
	var runs atomic.Int32
	in := input([]tools.Tool{
		tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) { return "ok", nil }),
	})
	model := &scripted{steps: []step{
		func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
			return nil, genai.APIError{Code: 400, Message: "Function call is missing a thought_signature in functionCall parts."}
		},
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err == nil || out.Status != runtime.StatusFailed {
		t.Fatalf("expected failure, got out=%+v err=%v", out, err)
	}
	if len(s.notices) != 0 {
		t.Fatalf("expected no notices for non-schema 400, got %v", s.notices)
	}
}

type nilStreamModel struct{}

func (nilStreamModel) Generate(context.Context, []*schema.Message, ...einomodel.Option) (*schema.Message, error) {
	return nil, errors.New("unexpected Generate")
}

func (nilStreamModel) Stream(context.Context, []*schema.Message, ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, nil
}

func TestToolSchemaModelPrunesAllowedAndDeferredToolsAndGuardsNilStream(t *testing.T) {
	t.Run("prunes AllowedToolNames and DeferredTools", func(t *testing.T) {
		m := &toolSchemaModel{disabled: map[string]bool{"bad": true}}
		opts := []einomodel.Option{
			einomodel.WithTools([]*schema.ToolInfo{{Name: "good"}, {Name: "bad"}}),
			einomodel.WithDeferredTools([]*schema.ToolInfo{{Name: "def_good"}, {Name: "bad"}}),
			einomodel.WithToolChoice(schema.ToolChoiceAllowed, "good", "bad"),
		}
		callOpts, active := m.filterOpts(opts)
		if len(active) != 2 || active[0].Name != "good" || active[1].Name != "def_good" {
			t.Fatalf("unexpected active tools: %+v", active)
		}
		co := einomodel.GetCommonOptions(nil, callOpts...)
		if len(co.Tools) != 1 || co.Tools[0].Name != "good" {
			t.Fatalf("unexpected Tools: %+v", co.Tools)
		}
		if len(co.DeferredTools) != 1 || co.DeferredTools[0].Name != "def_good" {
			t.Fatalf("unexpected DeferredTools: %+v", co.DeferredTools)
		}
		if len(co.AllowedToolNames) != 1 || co.AllowedToolNames[0] != "good" {
			t.Fatalf("unexpected AllowedToolNames: %v", co.AllowedToolNames)
		}
	})

	t.Run("Stream guards nil reader without panic", func(t *testing.T) {
		m := &toolSchemaModel{BaseChatModel: nilStreamModel{}}
		if _, err := m.Stream(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "no response stream") {
			t.Fatalf("expected error for nil stream, got %v", err)
		}
	})

	t.Run("downgrades ToolChoiceForced when all tools are disabled", func(t *testing.T) {
		m := &toolSchemaModel{disabled: map[string]bool{"bad": true}}
		opts := []einomodel.Option{
			einomodel.WithTools([]*schema.ToolInfo{{Name: "bad"}}),
			einomodel.WithToolChoice(schema.ToolChoiceForced, "bad"),
		}
		callOpts, active := m.filterOpts(opts)
		if len(active) != 0 {
			t.Fatalf("expected no active tools, got %+v", active)
		}
		co := einomodel.GetCommonOptions(nil, callOpts...)
		if co.ToolChoice == nil || *co.ToolChoice != schema.ToolChoiceAllowed {
			t.Fatalf("expected ToolChoiceAllowed, got %v", co.ToolChoice)
		}
		if len(co.AllowedToolNames) != 0 {
			t.Fatalf("expected empty AllowedToolNames, got %v", co.AllowedToolNames)
		}
	})
}

func TestADKDisabledToolRefusedAtExecutionTime(t *testing.T) {
	var badRuns atomic.Int32
	predicateSchema := json.RawMessage(`{"type":"object","properties":{"where":{"$ref":"#/$defs/predicate"}},"$defs":{"predicate":{"type":"object"}}}`)
	in := input([]tools.Tool{
		tool("look", assistant.ToolRead, tools.ApprovalNever, &atomic.Int32{}, func(json.RawMessage) (string, error) { return "ok", nil }),
		{Name: "semantic_ai__generate_sql", Schema: predicateSchema, Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) {
			badRuns.Add(1)
			return "should not run", nil
		}},
	})
	model := &scripted{steps: []step{
		func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
			return nil, genai.APIError{Code: 400, Message: "ref loop at $defs.predicate.oneOf.1.properties.all.items"}
		},
		call(runtime.ToolCall{ID: "c1", Name: "semantic_ai__generate_sql", Arguments: "{}"}),
		say("acknowledged disabled"),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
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

type lazyOverflowModel struct {
	mu       sync.Mutex
	requests [][]*schema.Message
	calls    int
}

func (m *lazyOverflowModel) Generate(context.Context, []*schema.Message, ...einomodel.Option) (*schema.Message, error) {
	return nil, errors.New("unexpected Generate")
}

func (m *lazyOverflowModel) Stream(_ context.Context, input []*schema.Message, _ ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	m.mu.Lock()
	m.calls++
	n := m.calls
	m.requests = append(m.requests, append([]*schema.Message(nil), input...))
	m.mu.Unlock()

	reader, writer := schema.Pipe[*schema.Message](1)
	go func() {
		defer writer.Close()
		if n == 1 {
			writer.Send(nil, genai.APIError{
				Code:    400,
				Message: "context_length_exceeded: too many tokens",
				Status:  "INVALID_ARGUMENT",
			})
			return
		}
		writer.Send(&schema.Message{
			Role:    schema.Assistant,
			Content: "survived lazy overflow",
			ResponseMeta: &schema.ResponseMeta{
				FinishReason: "stop",
				Usage:        &schema.TokenUsage{PromptTokens: 8, CompletionTokens: 3, TotalTokens: 11},
			},
		}, nil)
	}()
	return reader, nil
}

func TestADKLazyStreamOverflowTriggersEviction(t *testing.T) {
	in := input([]tools.Tool{
		tool("look", assistant.ToolRead, tools.ApprovalNever, &atomic.Int32{}, func(json.RawMessage) (string, error) { return "ok", nil }),
	})
	in.Messages = []runtime.Message{
		{Role: runtime.RoleUser, Content: "oldest question"},
		{Role: runtime.RoleAssistant, Content: "oldest answer"},
		{Role: runtime.RoleUser, Content: "latest question"},
	}
	m := &lazyOverflowModel{}
	rt := New(Options{NewModel: func(context.Context, resolve.Settings) (einomodel.BaseChatModel, error) { return m, nil }})
	s := &sink{}
	out, err := rt.Start(context.Background(), turn, in, s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "survived lazy overflow" {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	if len(s.notices) != 0 {
		t.Fatalf("expected no disabled-tool notices on overflow, got %v", s.notices)
	}
	if len(m.requests) != 2 || len(m.requests[1]) >= len(m.requests[0]) {
		t.Fatalf("expected overflowModel to evict oldest message on retry, req lens=%d -> %d", len(m.requests[0]), len(m.requests[1]))
	}
}

func TestTurnSystemAppendedToInstruction(t *testing.T) {
	model := &scripted{steps: []step{say("ok")}}
	in := input(nil)
	in.System = []string{"standing system"}
	in.TurnSystem = []string{"turn guidance"}

	out, err := newRuntime(model).Start(context.Background(), turn, in, &sink{})
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("outcome %+v: %v", out, err)
	}
	reqs := model.requests()
	if len(reqs) != 1 || len(reqs[0]) == 0 || reqs[0][0].Role != schema.System {
		t.Fatalf("expected leading system message, got %+v", reqs)
	}
	sys := reqs[0][0].Content
	idxSys := strings.Index(sys, "standing system")
	idxTurn := strings.Index(sys, "turn guidance")
	if idxSys < 0 || idxTurn < 0 || idxSys >= idxTurn {
		t.Fatalf("expected System followed by TurnSystem in instruction, got %q", sys)
	}
}

func TestAddUsageAccumulatesCacheTokens(t *testing.T) {
	total := addUsage(assistant.Usage{
		InputTokens:      100,
		OutputTokens:     20,
		CacheReadTokens:  40,
		CacheWriteTokens: 10,
		USDMicros:        5,
		Completeness:     assistant.UsageComplete,
		CostBasis:        assistant.CostCatalogEstimate,
	}, assistant.Usage{
		InputTokens:      50,
		OutputTokens:     15,
		CacheReadTokens:  25,
		CacheWriteTokens: 5,
		USDMicros:        3,
		Completeness:     assistant.UsageComplete,
		CostBasis:        assistant.CostCatalogEstimate,
	})
	if total.InputTokens != 150 || total.OutputTokens != 35 || total.CacheReadTokens != 65 || total.CacheWriteTokens != 15 || total.USDMicros != 8 {
		t.Fatalf("unexpected accumulated usage: %+v", total)
	}
}
