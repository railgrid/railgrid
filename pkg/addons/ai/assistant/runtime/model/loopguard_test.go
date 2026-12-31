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
