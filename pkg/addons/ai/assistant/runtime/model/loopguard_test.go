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
	"sync/atomic"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func countToolErrorSteering(messages []runtime.Message) int {
	n := 0
	for _, m := range messages {
		if m.Role == runtime.RoleUser && strings.HasPrefix(m.Content, toolErrorSteeringPrefix) {
			n++
		}
	}
	return n
}

func TestRepeatedIdenticalToolErrorSteersAtTwoAndStopsAtFour(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("edit_file", assistant.ToolWrite, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
		return "", errors.New("target string not found")
	}))

	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		// Fail #1: canonical args {"a":1,"b":2}
		calls(runtime.ToolCall{ID: "e1", Name: "edit_file", Arguments: `{"a":1,"b":2}`}),
		// Fail #2: equivalent JSON args with different key order/whitespace -> steers after round 2.
		func(req llm.Request) (llm.Response, error) {
			if got := countToolErrorSteering(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("after 1 error: got %d steering, want 0", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "e2", Name: "edit_file", Arguments: `{ "b": 2, "a": 1 }`}}}, nil
		},
		// After fail #2: targeted steering naming edit_file is injected.
		func(req llm.Request) (llm.Response, error) {
			if err := runtime.ValidatePairing(req.Messages); err != nil {
				return llm.Response{}, err
			}
			if got := countToolErrorSteering(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after 2 identical errors: got %d steering, want 1", got)
			}
			last := req.Messages[len(req.Messages)-1]
			if !strings.HasPrefix(last.Content, toolErrorSteeringPrefix) || !strings.Contains(last.Content, "edit_file") {
				return llm.Response{}, fmt.Errorf("unexpected steering message: %q", last.Content)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "e3", Name: "edit_file", Arguments: `{"a":1,"b":2}`}}}, nil
		},
		// After fail #3: no duplicate steering injected.
		func(req llm.Request) (llm.Response, error) {
			if got := countToolErrorSteering(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after 3 identical errors: got %d steering, want 1", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "e4", Name: "edit_file", Arguments: `{"a":1,"b":2}`}}}, nil
		},
		// Must not be reached: fail #4 stops cleanly before the next model request.
		say("should not reach"),
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || !strings.Contains(out.Final, "edit_file") {
		t.Fatalf("outcome %+v", out)
	}
	if runs.Load() != 4 || len(model.reqs) != 4 {
		t.Fatalf("runs=%d reqs=%d, want 4/4", runs.Load(), len(model.reqs))
	}
	last := s.messages[len(s.messages)-1]
	if last.Phase != assistant.PhaseFinal || last.StopReason != runtime.StopReasonToolErrorLoop || !strings.Contains(last.Content, "edit_file") {
		t.Fatalf("final assistant message %+v", last)
	}
	var st state
	if err := json.Unmarshal(s.lastCheckpoint(), &st); err != nil {
		t.Fatal(err)
	}
	if st.ConsecutiveToolErrors != 4 {
		t.Fatalf("checkpointed ConsecutiveToolErrors=%d, want 4", st.ConsecutiveToolErrors)
	}
}

func TestMixedConsecutiveToolErrorsSteerAtFourAndStopAtEight(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t,
		tool("tool_a", assistant.ToolRead, tools.ApprovalNever, &runs, func(raw json.RawMessage) (string, error) {
			return "", fmt.Errorf("boom %s", string(raw))
		}),
		tool("tool_b", assistant.ToolWrite, tools.ApprovalNever, &runs, func(raw json.RawMessage) (string, error) {
			return "", fmt.Errorf("fail %s", string(raw))
		}),
	)

	var steps []func(llm.Request) (llm.Response, error)
	for i := 1; i <= 8; i++ {
		idx := i
		name := "tool_a"
		if idx%2 == 0 {
			name = "tool_b"
		}
		steps = append(steps, func(req llm.Request) (llm.Response, error) {
			wantSteer := 0
			if idx >= 5 {
				wantSteer = 1
			}
			if got := countToolErrorSteering(req.Messages); got != wantSteer {
				return llm.Response{}, fmt.Errorf("before call %d: got %d steering, want %d", idx, got, wantSteer)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{
				ID:        fmt.Sprintf("c%d", idx),
				Name:      name,
				Arguments: fmt.Sprintf(`{"n":%d}`, idx),
			}}}, nil
		})
	}
	steps = append(steps, say("unreachable"))

	s := &sink{}
	out, err := newRuntime(&scripted{steps: steps}).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted {
		t.Fatalf("outcome %+v", out)
	}
	if runs.Load() != 8 {
		t.Fatalf("runs = %d, want 8", runs.Load())
	}
	last := s.messages[len(s.messages)-1]
	if last.Phase != assistant.PhaseFinal || last.StopReason != runtime.StopReasonToolErrorLoop {
		t.Fatalf("final message %+v", last)
	}
}

func TestSucceedingToolResetsErrorCounters(t *testing.T) {
	var runs atomic.Int32
	var shouldFail atomic.Bool
	shouldFail.Store(true)
	ts := ledgered(t,
		tool("flaky", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
			if shouldFail.Load() {
				return "", errors.New("temporary error")
			}
			return "ok", nil
		}),
		tool("other_fail", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
			return "", errors.New("still failing")
		}),
		tool("write_ok", assistant.ToolWrite, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
			return "written", nil
		}),
	)

	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		// 3 failures on flaky (repeated=3, consecutive=3), then flaky succeeds -> resets both.
		calls(runtime.ToolCall{ID: "f1", Name: "flaky", Arguments: `{"x":1}`}),
		calls(runtime.ToolCall{ID: "f2", Name: "flaky", Arguments: `{"x":1}`}),
		calls(runtime.ToolCall{ID: "f3", Name: "flaky", Arguments: `{"x":1}`}),
		func(llm.Request) (llm.Response, error) {
			shouldFail.Store(false)
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "f4", Name: "flaky", Arguments: `{"x":2}`}}}, nil
		},
		// Fail flaky 3 more times (would have stopped if not reset) + 2 fails on other_fail.
		func(llm.Request) (llm.Response, error) {
			shouldFail.Store(true)
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "f5", Name: "flaky", Arguments: `{"x":1}`}}}, nil
		},
		calls(runtime.ToolCall{ID: "f6", Name: "flaky", Arguments: `{"x":1}`}),
		calls(runtime.ToolCall{ID: "o1", Name: "other_fail", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "o2", Name: "other_fail", Arguments: `{}`}),
		// Novel write clears ALL repeated errors (including other_fail and flaky).
		calls(runtime.ToolCall{ID: "w1", Name: "write_ok", Arguments: `{"path":"a.go"}`}),
		// 2 more fails on other_fail should NOT stop because novel write cleared its repeated error count.
		calls(runtime.ToolCall{ID: "o3", Name: "other_fail", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "o4", Name: "other_fail", Arguments: `{}`}),
		say("recovered cleanly"),
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "recovered cleanly" {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
}

func TestNoOpPollingLoopSteersAtSixAndStopsAtEight(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("poll_job", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
		return `{"status":"pending"}`, nil
	}))

	var steps []func(llm.Request) (llm.Response, error)
	for i := 1; i <= 8; i++ {
		idx := i
		steps = append(steps, func(req llm.Request) (llm.Response, error) {
			wantSteer := 0
			if idx >= 7 {
				wantSteer = 1
			}
			if got := countToolErrorSteering(req.Messages); got != wantSteer {
				return llm.Response{}, fmt.Errorf("before poll %d: got %d steering, want %d", idx, got, wantSteer)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: fmt.Sprintf("p%d", idx), Name: "poll_job", Arguments: `{"id":"job-1"}`}}}, nil
		})
	}
	steps = append(steps, say("unreachable"))

	s := &sink{}
	out, err := newRuntime(&scripted{steps: steps}).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if runs.Load() != 8 {
		t.Fatalf("runs = %d, want 8", runs.Load())
	}
	last := s.messages[len(s.messages)-1]
	if last.StopReason != runtime.StopReasonToolErrorLoop || !strings.Contains(last.Content, "poll_job") {
		t.Fatalf("expected StopReasonToolErrorLoop naming poll_job, got %+v", last)
	}

	// Changing output on the same call must NOT trip the polling guard.
	var n atomic.Int32
	ts2 := ledgered(t, tool("poll_job", assistant.ToolRead, tools.ApprovalNever, &atomic.Int32{}, func(json.RawMessage) (string, error) {
		return fmt.Sprintf(`{"progress":%d}`, n.Add(1)), nil
	}))
	var steps2 []func(llm.Request) (llm.Response, error)
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("q%d", i)
		steps2 = append(steps2, func(req llm.Request) (llm.Response, error) {
			if got := countToolErrorSteering(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("unexpected steering when poll output changes")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: id, Name: "poll_job", Arguments: `{"id":"job-1"}`}}}, nil
		})
	}
	steps2 = append(steps2, say("job finished"))
	out2, err := newRuntime(&scripted{steps: steps2}).Start(context.Background(), turn, input(ts2), &sink{})
	if err != nil || out2.Final != "job finished" {
		t.Fatalf("changing output outcome %+v err=%v", out2, err)
	}
}

func TestOscillationLoopSteersAtSixAndStopsAtEight(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t,
		tool("get_a", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) { return "same-a", nil }),
		tool("get_b", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) { return "same-b", nil }),
	)

	var steps []func(llm.Request) (llm.Response, error)
	for i := 1; i <= 8; i++ {
		idx := i
		name := "get_a"
		if idx%2 == 0 {
			name = "get_b"
		}
		steps = append(steps, func(req llm.Request) (llm.Response, error) {
			wantSteer := 0
			if idx >= 7 {
				wantSteer = 1
			}
			if got := countToolErrorSteering(req.Messages); got != wantSteer {
				return llm.Response{}, fmt.Errorf("before osc call %d: got %d steering, want %d", idx, got, wantSteer)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: fmt.Sprintf("o%d", idx), Name: name, Arguments: `{}`}}}, nil
		})
	}
	steps = append(steps, say("unreachable"))

	s := &sink{}
	out, err := newRuntime(&scripted{steps: steps}).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if runs.Load() != 8 {
		t.Fatalf("runs = %d, want 8", runs.Load())
	}
	last := s.messages[len(s.messages)-1]
	if last.StopReason != runtime.StopReasonToolErrorLoop || !strings.Contains(last.Content, "get_a") || !strings.Contains(last.Content, "get_b") {
		t.Fatalf("expected StopReasonToolErrorLoop naming get_a and get_b, got %+v", last)
	}
}

func TestCheckpointResumePreservesLoopGuardState(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("broken", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
		return "", errors.New("broken pipe")
	}))

	// Start runs 3 identical failures then crashes on the 4th model call.
	model1 := &scripted{steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "b1", Name: "broken", Arguments: `{"k":"v"}`}),
		calls(runtime.ToolCall{ID: "b2", Name: "broken", Arguments: `{"k":"v"}`}),
		calls(runtime.ToolCall{ID: "b3", Name: "broken", Arguments: `{"k":"v"}`}),
		func(llm.Request) (llm.Response, error) { return llm.Response{}, errors.New("worker died") },
	}}
	s1 := &sink{}
	if _, err := newRuntime(model1).Start(context.Background(), turn, input(ts), s1); err == nil {
		t.Fatal("expected worker crash error")
	}

	var st state
	if err := json.Unmarshal(s1.lastCheckpoint(), &st); err != nil {
		t.Fatal(err)
	}
	if st.ConsecutiveToolErrors != 3 || len(st.RepeatedToolErrors) != 1 {
		t.Fatalf("checkpointed loop guard state = %+v", st)
	}

	// Resume runs 1 more failure -> hits repeated=4 immediately and stops cleanly!
	model2 := &scripted{steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "b4", Name: "broken", Arguments: `{"k":"v"}`}),
		say("unreachable"),
	}}
	s2 := &sink{}
	out, err := newRuntime(model2).Resume(context.Background(), turn, runtime.Resumption{
		State: s1.lastCheckpoint(),
		Input: runtime.Input{System: []string{"you help"}, Tools: ts},
	}, s2)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("resumed outcome %+v err=%v", out, err)
	}
	last := s2.messages[len(s2.messages)-1]
	if last.StopReason != runtime.StopReasonToolErrorLoop || !strings.Contains(last.Content, "broken") {
		t.Fatalf("resumed final message %+v", last)
	}
}

func TestCallToolErrorLoopInterleavedWithDifferentDeferredToolSuccess(t *testing.T) {
	var runs atomic.Int32
	callTool := tools.Tool{
		Name:     tools.CallToolName,
		Effect:   assistant.ToolWrite,
		Approval: tools.ApprovalNever,
		EffectForArgs: func(raw string) assistant.ToolEffect {
			if strings.Contains(raw, `"github__get_file"`) {
				return assistant.ToolRead
			}
			return assistant.ToolWrite
		},
		Exec: func(_ context.Context, raw json.RawMessage) (string, error) {
			runs.Add(1)
			if strings.Contains(string(raw), `"jira__update"`) {
				return "", errors.New("403 forbidden")
			}
			return "file contents", nil
		},
	}
	ts := ledgered(t, callTool)

	jiraCall := func(id string) runtime.ToolCall {
		return runtime.ToolCall{ID: id, Name: tools.CallToolName, Arguments: `{"name":"jira__update","arguments":{"issue":"PROJ-1"}}`}
	}
	ghCall := func(id string, n int) runtime.ToolCall {
		return runtime.ToolCall{ID: id, Name: tools.CallToolName, Arguments: fmt.Sprintf(`{"name":"github__get_file","arguments":{"path":"f%d.go"}}`, n)}
	}

	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		// Fail #1 on jira__update
		calls(jiraCall("j1")),
		// Unrelated deferred read github__get_file succeeds -> must NOT clear jira__update repeated errors
		calls(ghCall("g1", 1)),
		// Fail #2 on jira__update -> repeated=2 -> steers naming jira__update (not "call_tool")
		calls(jiraCall("j2")),
		func(req llm.Request) (llm.Response, error) {
			if got := countToolErrorSteering(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after 2 jira__update errors interleaved with github__get_file: got %d steering, want 1", got)
			}
			last := req.Messages[len(req.Messages)-1]
			if !strings.Contains(last.Content, `"jira__update"`) {
				return llm.Response{}, fmt.Errorf("expected steering to name deferred tool jira__update, got %q", last.Content)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{ghCall("g2", 2)}}, nil
		},
		// Fail #3 on jira__update
		calls(jiraCall("j3")),
		// Another unrelated deferred read succeeds
		calls(ghCall("g3", 3)),
		// Fail #4 on jira__update -> must stop cleanly naming jira__update
		calls(jiraCall("j4")),
		say("unreachable"),
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	last := s.messages[len(s.messages)-1]
	if last.StopReason != runtime.StopReasonToolErrorLoop || !strings.Contains(last.Content, `"jira__update"`) {
		t.Fatalf("expected StopReasonToolErrorLoop naming jira__update, got %+v", last)
	}

	// Also verify A<->B oscillation between two deferred call_tool targets names both deferred tools.
	oscTool := tools.Tool{
		Name:     tools.CallToolName,
		Effect:   assistant.ToolRead,
		Approval: tools.ApprovalNever,
		Exec: func(_ context.Context, raw json.RawMessage) (string, error) {
			if strings.Contains(string(raw), `"github__status"`) {
				return "gh-same", nil
			}
			return "jira-same", nil
		},
	}
	var oscSteps []func(llm.Request) (llm.Response, error)
	for i := 1; i <= 8; i++ {
		idx := i
		target := "github__status"
		if idx%2 == 0 {
			target = "jira__status"
		}
		oscSteps = append(oscSteps, func(req llm.Request) (llm.Response, error) {
			if idx == 7 {
				last := req.Messages[len(req.Messages)-1]
				if !strings.Contains(last.Content, `"github__status"`) || !strings.Contains(last.Content, `"jira__status"`) {
					return llm.Response{}, fmt.Errorf("expected oscillation steering naming both deferred tools, got %q", last.Content)
				}
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{
				ID:        fmt.Sprintf("osc%d", idx),
				Name:      tools.CallToolName,
				Arguments: fmt.Sprintf(`{"name":%q,"arguments":{}}`, target),
			}}}, nil
		})
	}
	oscSteps = append(oscSteps, say("unreachable"))
	sOsc := &sink{}
	outOsc, err := newRuntime(&scripted{steps: oscSteps}).Start(context.Background(), turn, input(ledgered(t, oscTool)), sOsc)
	if err != nil || outOsc.Status != runtime.StatusCompleted {
		t.Fatalf("osc outcome %+v err=%v", outOsc, err)
	}
	lastOsc := sOsc.messages[len(sOsc.messages)-1]
	if lastOsc.StopReason != runtime.StopReasonToolErrorLoop || !strings.Contains(lastOsc.Content, `"github__status"`) || !strings.Contains(lastOsc.Content, `"jira__status"`) {
		t.Fatalf("expected oscillation stop naming both deferred tools, got %+v", lastOsc)
	}
}

func TestToolErrorLoopStopsBeforeParkingSubsequentCall(t *testing.T) {
	var failRuns, approveRuns atomic.Int32
	ts := ledgered(t,
		tool("broken_write", assistant.ToolWrite, tools.ApprovalNever, &failRuns, func(json.RawMessage) (string, error) {
			return "", errors.New("broken")
		}),
		tool("deploy", assistant.ToolWrite, tools.ApprovalOnRequest, &approveRuns, nil),
	)

	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "f1", Name: "broken_write", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "f2", Name: "broken_write", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "f3", Name: "broken_write", Arguments: `{}`}),
		// 4th failure hits stop=4 before subsequent approval call -> must stop cleanly, NOT park!
		calls(
			runtime.ToolCall{ID: "f4", Name: "broken_write", Arguments: `{}`},
			runtime.ToolCall{ID: "p1", Name: "deploy", Arguments: `{}`},
		),
		say("unreachable"),
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Parked != nil {
		t.Fatalf("expected stop without parking, got %+v", out)
	}
	if failRuns.Load() != 4 || approveRuns.Load() != 0 {
		t.Fatalf("failRuns=%d approveRuns=%d, want 4/0", failRuns.Load(), approveRuns.Load())
	}
	last := s.messages[len(s.messages)-1]
	if last.StopReason != runtime.StopReasonToolErrorLoop || !strings.Contains(last.Content, "broken_write") {
		t.Fatalf("final message %+v", last)
	}
}

func TestToolErrorLoopStopsBeforeParkingParallelReadBatch(t *testing.T) {
	for _, tc := range []struct {
		name        string
		batch       []runtime.ToolCall
		skippedIDs  []string
		wantStarted []string
	}{
		{
			name: "broken_read then ask_user",
			batch: []runtime.ToolCall{
				{ID: "f4", Name: "broken_read", Arguments: `{}`},
				{ID: "q1", Name: tools.AskUserName, Arguments: `{"question":"continue?"}`},
			},
			skippedIDs:  []string{"q1"},
			wantStarted: []string{"f1", "f2", "f3", "f4", "q1"},
		},
		{
			name: "broken_read then ask_user then read2",
			batch: []runtime.ToolCall{
				{ID: "f4", Name: "broken_read", Arguments: `{}`},
				{ID: "q1", Name: tools.AskUserName, Arguments: `{"question":"continue?"}`},
				{ID: "r1", Name: "read2", Arguments: `{}`},
			},
			skippedIDs:  []string{"q1", "r1"},
			wantStarted: []string{"f1", "f2", "f3", "f4", "q1", "r1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var failRuns, read2Runs atomic.Int32
			set, _ := tools.AskUser().Open(context.Background(), tools.TurnInfo{})
			ts := ledgered(t, append(set.Tools,
				tool("broken_read", assistant.ToolRead, tools.ApprovalNever, &failRuns, func(json.RawMessage) (string, error) {
					return "", errors.New("broken")
				}),
				tool("read2", assistant.ToolRead, tools.ApprovalNever, &read2Runs, func(json.RawMessage) (string, error) {
					return "ok", nil
				}),
			)...)

			model := &scripted{steps: []func(llm.Request) (llm.Response, error){
				calls(runtime.ToolCall{ID: "f1", Name: "broken_read", Arguments: `{}`}),
				calls(runtime.ToolCall{ID: "f2", Name: "broken_read", Arguments: `{}`}),
				calls(runtime.ToolCall{ID: "f3", Name: "broken_read", Arguments: `{}`}),
				calls(tc.batch...),
				say("unreachable"),
			}}

			s := &sink{}
			out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
			if err != nil {
				t.Fatal(err)
			}
			if out.Status != runtime.StatusCompleted || out.Parked != nil {
				t.Fatalf("expected stop without parking, got %+v", out)
			}
			if failRuns.Load() != 4 {
				t.Fatalf("failRuns = %d, want 4", failRuns.Load())
			}
			last := s.messages[len(s.messages)-1]
			if last.Phase != assistant.PhaseFinal || last.StopReason != runtime.StopReasonToolErrorLoop || !strings.Contains(last.Content, "broken_read") {
				t.Fatalf("final message %+v", last)
			}

			// Every started tool call must have a matching ToolEnd (no item left in progress).
			if len(s.started) != len(tc.wantStarted) {
				t.Fatalf("started = %v, want %v", s.started, tc.wantStarted)
			}
			if len(s.ended) != len(s.started) {
				t.Fatalf("ended %d calls for %d started calls: started=%v ended=%+v", len(s.ended), len(s.started), s.started, s.ended)
			}
			endedByID := make(map[string]runtime.ToolResult, len(s.ended))
			for _, r := range s.ended {
				endedByID[r.Call.ID] = r
			}
			for _, id := range s.started {
				if _, ok := endedByID[id]; !ok {
					t.Errorf("started tool call %q has no matching ToolEnd", id)
				}
			}
			for _, id := range tc.skippedIDs {
				res := endedByID[id]
				if !res.Error || res.Result != toolErrorLoopSkippedNotice {
					t.Errorf("skipped call %q ToolEnd = %+v, want error %q", id, res, toolErrorLoopSkippedNotice)
				}
			}

			// Checkpointed messages and pending queue must remain cleanly paired.
			var st state
			if err := json.Unmarshal(s.lastCheckpoint(), &st); err != nil {
				t.Fatal(err)
			}
			if len(st.Pending) != 0 || st.Parked != nil {
				t.Fatalf("checkpointed Pending=%+v Parked=%+v, want empty/nil", st.Pending, st.Parked)
			}
			if err := runtime.ValidatePairing(st.Messages); err != nil {
				t.Fatalf("checkpointed messages failed ValidatePairing: %v", err)
			}
		})
	}
}

func TestEnsurePendingToolErrorSteerDeduplicatesTrailingUserSuffix(t *testing.T) {
	const steer = toolErrorSteeringPrefix + " failed 2 times for \"broken\" with the same arguments and error."

	t.Run("trailing user suffix with user steering message", func(t *testing.T) {
		l := &loop{st: &state{
			PendingToolErrorSteer: steer,
			Messages: []runtime.Message{
				{Role: runtime.RoleUser, Content: "do it"},
				{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "c1", Name: "broken"}}},
				{Role: runtime.RoleTool, ToolCallID: "c1", Name: "broken", Content: "error: boom"},
				{Role: runtime.RoleUser, Content: steer},
				{Role: runtime.RoleUser, Content: "user steering M"},
			},
		}}
		l.ensurePendingToolErrorSteer()
		if got := countToolErrorSteering(l.st.Messages); got != 1 {
			t.Fatalf("got %d steering messages, want 1: %+v", got, l.st.Messages)
		}
		if len(l.st.Messages) != 5 {
			t.Fatalf("len(Messages) = %d, want 5", len(l.st.Messages))
		}
	})

	t.Run("stops scan at non-user boundary", func(t *testing.T) {
		l := &loop{st: &state{
			PendingToolErrorSteer: steer,
			Messages: []runtime.Message{
				{Role: runtime.RoleUser, Content: "do it"},
				{Role: runtime.RoleUser, Content: steer},
				{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "c2", Name: "broken"}}},
				{Role: runtime.RoleTool, ToolCallID: "c2", Name: "broken", Content: "error: boom"},
				{Role: runtime.RoleUser, Content: "user steering M"},
			},
		}}
		l.ensurePendingToolErrorSteer()
		if got := countToolErrorSteering(l.st.Messages); got != 2 {
			t.Fatalf("got %d steering messages, want 2: %+v", got, l.st.Messages)
		}
		if last := l.st.Messages[len(l.st.Messages)-1]; last.Role != runtime.RoleUser || last.Content != steer {
			t.Fatalf("last message = %+v, want steer", last)
		}
	})

	t.Run("crash recovery resume with user steering does not duplicate", func(t *testing.T) {
		var runs atomic.Int32
		ts := ledgered(t, tool("broken", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
			return "", errors.New("boom")
		}))

		// Fail twice -> PendingToolErrorSteer injected & checkpointed before 3rd ask crashes.
		model1 := &scripted{steps: []func(llm.Request) (llm.Response, error){
			calls(runtime.ToolCall{ID: "b1", Name: "broken", Arguments: `{}`}),
			calls(runtime.ToolCall{ID: "b2", Name: "broken", Arguments: `{}`}),
			func(llm.Request) (llm.Response, error) { return llm.Response{}, errors.New("worker crashed") },
		}}
		s1 := &sink{}
		if _, err := newRuntime(model1).Start(context.Background(), turn, input(ts), s1); err == nil {
			t.Fatal("expected crash error")
		}

		// Resume with a user steering message arriving during recovery.
		model2 := &scripted{steps: []func(llm.Request) (llm.Response, error){
			func(req llm.Request) (llm.Response, error) {
				if err := runtime.ValidatePairing(req.Messages); err != nil {
					return llm.Response{}, err
				}
				if got := countToolErrorSteering(req.Messages); got != 1 {
					return llm.Response{}, fmt.Errorf("got %d tool-error steering messages on resume, want 1: %+v", got, req.Messages)
				}
				n := len(req.Messages)
				if n < 2 || !strings.HasPrefix(req.Messages[n-2].Content, toolErrorSteeringPrefix) || req.Messages[n-1].Content != "please try another path" {
					return llm.Response{}, fmt.Errorf("unexpected trailing messages: %+v", req.Messages[max(0, n-3):])
				}
				return llm.Response{Content: "recovered cleanly"}, nil
			},
		}}
		s2 := &sink{steering: []runtime.Message{{Role: runtime.RoleUser, Content: "please try another path"}}}
		out, err := newRuntime(model2).Resume(context.Background(), turn, runtime.Resumption{
			State: s1.lastCheckpoint(),
			Input: runtime.Input{System: []string{"you help"}, Tools: ts},
		}, s2)
		if err != nil || out.Status != runtime.StatusCompleted || out.Final != "recovered cleanly" {
			t.Fatalf("resume outcome %+v err=%v", out, err)
		}
	})
}

func TestToolErrorSteeringPersistsAcrossParkResumeAndCompaction(t *testing.T) {
	t.Run("across park and resume", func(t *testing.T) {
		var failRuns, approveRuns atomic.Int32
		ts := ledgered(t,
			tool("broken_write", assistant.ToolWrite, tools.ApprovalNever, &failRuns, func(json.RawMessage) (string, error) {
				return "", errors.New("still failing")
			}),
			tool("deploy", assistant.ToolWrite, tools.ApprovalOnRequest, &approveRuns, nil),
		)

		model := &scripted{steps: []func(llm.Request) (llm.Response, error){
			calls(runtime.ToolCall{ID: "f1", Name: "broken_write", Arguments: `{}`}),
			// Call 1 crosses repeated=2, call 2 parks for approval.
			calls(
				runtime.ToolCall{ID: "f2", Name: "broken_write", Arguments: `{}`},
				runtime.ToolCall{ID: "p1", Name: "deploy", Arguments: `{}`},
			),
			// After resume (deploy denied), steering for broken_write must still be delivered!
			func(req llm.Request) (llm.Response, error) {
				if err := runtime.ValidatePairing(req.Messages); err != nil {
					return llm.Response{}, err
				}
				if got := countToolErrorSteering(req.Messages); got != 1 {
					return llm.Response{}, fmt.Errorf("expected steering preserved across park/resume, got %d in %+v", got, req.Messages)
				}
				last := req.Messages[len(req.Messages)-1]
				if !strings.Contains(last.Content, `"broken_write"`) {
					return llm.Response{}, fmt.Errorf("unexpected steering content: %q", last.Content)
				}
				return llm.Response{Content: "heeded steering after resume"}, nil
			},
		}}

		rt := newRuntime(model)
		s := &sink{}
		out, err := rt.Start(context.Background(), turn, input(ts), s)
		if err != nil || out.Status != runtime.StatusParked || out.Parked.CallID != "p1" {
			t.Fatalf("start outcome %+v err=%v", out, err)
		}
		out, err = rt.Resume(context.Background(), turn, runtime.Resumption{
			State:    out.Parked.State,
			Decision: &runtime.Decision{Kind: assistant.RequestApproval, CallID: "p1", Approved: false, Note: "hold off"},
			Input:    runtime.Input{System: []string{"you help"}, Tools: ts},
		}, s)
		if err != nil || out.Status != runtime.StatusCompleted || out.Final != "heeded steering after resume" {
			t.Fatalf("resume outcome %+v err=%v", out, err)
		}
	})

	t.Run("across immediate compaction", func(t *testing.T) {
		var failRuns atomic.Int32
		bigErr := strings.Repeat("detailed validation error ", 60) // ~1560 bytes -> forces compaction at window=400
		ts := ledgered(t, tool("broken_write", assistant.ToolWrite, tools.ApprovalNever, &failRuns, func(json.RawMessage) (string, error) {
			return "", errors.New(bigErr)
		}))

		model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
			calls(runtime.ToolCall{ID: "f1", Name: "broken_write", Arguments: `{}`}),
			compactStep("summary after fail 1"),
			calls(runtime.ToolCall{ID: "f2", Name: "broken_write", Arguments: `{}`}),
			// Fail #2 triggers repeated=2 steering AND immediately triggers compaction before next ask.
			compactStep("summary after fail 2"),
			func(req llm.Request) (llm.Response, error) {
				if err := runtime.ValidatePairing(req.Messages); err != nil {
					return llm.Response{}, err
				}
				if got := countToolErrorSteering(req.Messages); got != 1 {
					return llm.Response{}, fmt.Errorf("expected tool error steering re-injected after compaction, got %d in %+v", got, req.Messages)
				}
				last := req.Messages[len(req.Messages)-1]
				if !strings.Contains(last.Content, `"broken_write"`) || !isSyntheticUserMessage(last) {
					return llm.Response{}, fmt.Errorf("unexpected post-compaction steering: %+v", last)
				}
				return llm.Response{Content: "heeded steering after compaction"}, nil
			},
		}}

		s := &sink{}
		out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
		if err != nil || out.Status != runtime.StatusCompleted || out.Final != "heeded steering after compaction" {
			t.Fatalf("outcome %+v err=%v", out, err)
		}
		if len(s.compacted) != 2 {
			t.Fatalf("expected 2 compactions, got %d", len(s.compacted))
		}
		// Synthetic tool-error steering must never leak into durable retained user messages.
		for i, retained := range s.retained {
			for _, msg := range retained {
				if strings.HasPrefix(msg, toolErrorSteeringPrefix) {
					t.Errorf("compaction %d leaked tool error steering into retained: %q", i+1, retained)
				}
			}
		}
	})
}

func TestRequestInputResetsConsecutiveErrorsAndPollingLoops(t *testing.T) {
	var errRuns, pollRuns atomic.Int32
	set, _ := tools.AskUser().Open(context.Background(), tools.TurnInfo{})
	ts := ledgered(t, append(set.Tools,
		tool("fail_once", assistant.ToolRead, tools.ApprovalNever, &errRuns, func(raw json.RawMessage) (string, error) {
			return "", fmt.Errorf("err %s", string(raw))
		}),
		tool("poll", assistant.ToolRead, tools.ApprovalNever, &pollRuns, func(json.RawMessage) (string, error) {
			return "still-waiting", nil
		}),
	)...)

	// 7 consecutive distinct errors (just under stop=8, already steered at 4), then ask_user.
	// Answering ask_user resets ConsecutiveToolErrors and ToolErrorSteered so 3 more errors don't stop or re-steer prematurely.
	var steps []func(llm.Request) (llm.Response, error)
	for i := 1; i <= 7; i++ {
		idx := i
		steps = append(steps, calls(runtime.ToolCall{ID: fmt.Sprintf("e%d", idx), Name: "fail_once", Arguments: fmt.Sprintf(`{"n":%d}`, idx)}))
	}
	steps = append(steps,
		calls(runtime.ToolCall{ID: "ask1", Name: tools.AskUserName, Arguments: `{"question":"help?"}`}),
		// After user answers ask_user, 3 more consecutive errors must NOT stop (would have been 8..10 without reset).
		calls(runtime.ToolCall{ID: "e8", Name: "fail_once", Arguments: `{"n":8}`}),
		calls(runtime.ToolCall{ID: "e9", Name: "fail_once", Arguments: `{"n":9}`}),
		calls(runtime.ToolCall{ID: "e10", Name: "fail_once", Arguments: `{"n":10}`}),
		// Also run 7 identical polls, then ask_user, then 5 more identical polls -> ask_user resets RecentToolLoops.
		calls(runtime.ToolCall{ID: "p1", Name: "poll", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "p2", Name: "poll", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "p3", Name: "poll", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "p4", Name: "poll", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "p5", Name: "poll", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "p6", Name: "poll", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "p7", Name: "poll", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "ask2", Name: tools.AskUserName, Arguments: `{"question":"keep waiting?"}`}),
		calls(runtime.ToolCall{ID: "p8", Name: "poll", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "p9", Name: "poll", Arguments: `{}`}),
		calls(runtime.ToolCall{ID: "p10", Name: "poll", Arguments: `{}`}),
		say("completed after human guidance"),
	)

	rt := newRuntime(&scripted{steps: steps})
	s := &sink{}
	out, err := rt.Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusParked || out.Parked.CallID != "ask1" {
		t.Fatalf("first park outcome %+v err=%v", out, err)
	}
	out, err = rt.Resume(context.Background(), turn, runtime.Resumption{
		State:    out.Parked.State,
		Decision: &runtime.Decision{Kind: assistant.RequestInput, CallID: "ask1", Answer: "try v2"},
		Input:    runtime.Input{System: []string{"you help"}, Tools: ts},
	}, s)
	if err != nil || out.Status != runtime.StatusParked || out.Parked.CallID != "ask2" {
		t.Fatalf("second park outcome %+v err=%v", out, err)
	}
	out, err = rt.Resume(context.Background(), turn, runtime.Resumption{
		State:    out.Parked.State,
		Decision: &runtime.Decision{Kind: assistant.RequestInput, CallID: "ask2", Answer: "yes keep going"},
		Input:    runtime.Input{System: []string{"you help"}, Tools: ts},
	}, s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "completed after human guidance" {
		t.Fatalf("final outcome %+v err=%v", out, err)
	}
}

func TestNormalizeToolErrorUTF8SafeTruncation(t *testing.T) {
	// 200 3-byte Japanese runes = 600 bytes > 512.
	longUTF8 := "error: " + strings.Repeat("漢", 200)
	got := normalizeToolError(longUTF8)
	if len(got) > 512 {
		t.Fatalf("len = %d, want <= 512", len(got))
	}
	if !strings.HasPrefix(got, "漢") || len(got)%3 != 0 {
		t.Fatalf("truncated mid-rune: len=%d", len(got))
	}
}
