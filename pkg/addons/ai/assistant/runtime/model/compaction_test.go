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
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func compactStep(summary string) func(llm.Request) (llm.Response, error) {
	return func(req llm.Request) (llm.Response, error) {
		if len(req.Tools) != 0 || len(req.Messages) == 0 || req.Messages[len(req.Messages)-1].Content != runtime.CompactionPrompt {
			return llm.Response{}, fmt.Errorf("expected compaction request, got tools=%d last=%+v", len(req.Tools), req.Messages)
		}
		return llm.Response{Content: summary}, nil
	}
}

func countSteeringMessages(messages []runtime.Message) int {
	n := 0
	for _, m := range messages {
		if isCompactionSteering(m) {
			n++
		}
	}
	return n
}

func TestCompactionSteeringAfterTwoNoProgressCompactions(t *testing.T) {
	var readRuns atomic.Int32
	largeRead := strings.Repeat("data ", 350)
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &readRuns, func(json.RawMessage) (string, error) {
		return largeRead, nil
	}))

	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		// Round 1: read fills budget -> compaction #1.
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
		compactStep("summary 1"),
		// After compaction #1 (count=1): no steering yet.
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("after 1st compaction: got %d steering messages, want 0", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r2", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("summary 2"),
		// After compaction #2 (count=2): steering injected once after summary.
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after 2nd compaction: got %d steering messages, want 1", got)
			}
			last := req.Messages[len(req.Messages)-1]
			if !isCompactionSteering(last) {
				return llm.Response{}, fmt.Errorf("after 2nd compaction: expected steering last, got %+v", last)
			}
			if !runtime.IsSummary(req.Messages[len(req.Messages)-2]) {
				return llm.Response{}, fmt.Errorf("after 2nd compaction: expected summary before steering, got %+v", req.Messages)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r3", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("summary 3"),
		// After compaction #3 (count=3): steering re-injected once (not duplicated), user message preserved.
		func(req llm.Request) (llm.Response, error) {
			if err := runtime.ValidatePairing(req.Messages); err != nil {
				return llm.Response{}, err
			}
			if got := countSteeringMessages(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after 3rd compaction: got %d steering messages, want 1", got)
			}
			if req.Messages[0].Role != runtime.RoleUser || req.Messages[0].Content != "do it" {
				return llm.Response{}, fmt.Errorf("after 3rd compaction: lost user message: %+v", req.Messages)
			}
			return llm.Response{Content: "done after steering"}, nil
		},
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != "done after steering" {
		t.Fatalf("outcome %+v", out)
	}
	if len(s.compacted) != 3 {
		t.Fatalf("expected 3 compactions, got %d", len(s.compacted))
	}
	for i, retained := range s.retained {
		if slices.Contains(retained, compactionSteeringNotice) {
			t.Errorf("compaction %d leaked synthetic steering reminder into retained user messages: %q", i+1, retained)
		}
		if !slices.Contains(retained, "do it") {
			t.Errorf("compaction %d dropped user message: %q", i+1, retained)
		}
	}
}

func TestCompactionCounterResetsOnSucceedingWriteTool(t *testing.T) {
	var readRuns, writeRuns atomic.Int32
	largeOutput := strings.Repeat("data ", 350)
	ts := ledgered(t,
		tool("read", assistant.ToolRead, tools.ApprovalNever, &readRuns, func(json.RawMessage) (string, error) {
			return largeOutput, nil
		}),
		tool("write", assistant.ToolWrite, tools.ApprovalNever, &writeRuns, func(json.RawMessage) (string, error) {
			return largeOutput, nil
		}),
	)

	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		// Compaction 1 (count=1, no steer).
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
		compactStep("s1"),
		// Compaction 2 (count=2, steered).
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: "{}"}),
		compactStep("s2"),
		// Model heeds steering and executes a succeeding write tool -> counter resets to 0.
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, fmt.Errorf("expected steering after 2nd compaction")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "w1", Name: "write", Arguments: "{}"}}}, nil
		},
		// Write's large output triggers compaction 3 -> counter is 1 (NOT 3), so NO steering.
		compactStep("s3"),
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("after reset + 1st compaction: got %d steering messages, want 0", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r3", Name: "read", Arguments: "{}"}}}, nil
		},
		// Compaction 4 total, but only 2nd since reset -> steering injected, does NOT stop!
		compactStep("s4"),
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after reset + 2nd compaction: got %d steering messages, want 1", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "w2", Name: "write", Arguments: "{}"}}}, nil
		},
		// Compaction 5 total, 1st since second reset -> no steering, completes cleanly.
		compactStep("s5"),
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("after 2nd reset + 1st compaction: got %d steering messages, want 0", got)
			}
			return llm.Response{Content: "completed across 5 compactions"}, nil
		},
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != "completed across 5 compactions" {
		t.Fatalf("outcome %+v", out)
	}
	if len(s.compacted) != 5 || writeRuns.Load() != 2 {
		t.Fatalf("compacted=%d writeRuns=%d", len(s.compacted), writeRuns.Load())
	}
	if last := s.messages[len(s.messages)-1]; last.StopReason != "" {
		t.Fatalf("unexpected stopReason %q on normal completion", last.StopReason)
	}
}

func TestFailedWriteToolDoesNotResetCompactionCounter(t *testing.T) {
	var readRuns, writeRuns atomic.Int32
	largeOutput := strings.Repeat("data ", 350)
	ts := ledgered(t,
		tool("read", assistant.ToolRead, tools.ApprovalNever, &readRuns, func(json.RawMessage) (string, error) {
			return largeOutput, nil
		}),
		tool("write", assistant.ToolWrite, tools.ApprovalNever, &writeRuns, func(json.RawMessage) (string, error) {
			return "", errors.New("edit rejected: target not found")
		}),
	)

	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
		compactStep("s1"),
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: "{}"}),
		compactStep("s2"),
		// Write fails + read fills context -> counter stays 2, next compaction makes it 3 (still steered).
		calls(
			runtime.ToolCall{ID: "w1", Name: "write", Arguments: "{}"},
			runtime.ToolCall{ID: "r3", Name: "read", Arguments: "{}"},
		),
		compactStep("s3"),
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after failed write + 3rd compaction: got %d steering messages, want 1", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r4", Name: "read", Arguments: "{}"}}}, nil
		},
		// 4th compaction trips the circuit breaker.
		compactStep("s4"),
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != compactionLoopNotice {
		t.Fatalf("outcome %+v, want compactionLoopNotice", out)
	}
	if writeRuns.Load() != 1 || len(s.compacted) != 4 {
		t.Fatalf("writeRuns=%d compacted=%d", writeRuns.Load(), len(s.compacted))
	}
	last := s.messages[len(s.messages)-1]
	if last.Phase != assistant.PhaseFinal || last.StopReason != runtime.StopReasonCompactionLoop || last.Content != compactionLoopNotice {
		t.Fatalf("final assistant message %+v", last)
	}
}

func TestDeniedWriteApprovalPreservesCompactionCounterAcrossResume(t *testing.T) {
	var readRuns, writeRuns atomic.Int32
	largeOutput := strings.Repeat("data ", 350)
	ts := ledgered(t,
		tool("read", assistant.ToolRead, tools.ApprovalNever, &readRuns, func(json.RawMessage) (string, error) {
			return largeOutput, nil
		}),
		tool("write", assistant.ToolWrite, tools.ApprovalOnRequest, &writeRuns, nil),
	)

	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
		compactStep("s1"),
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: "{}"}),
		compactStep("s2"),
		calls(runtime.ToolCall{ID: "w1", Name: "write", Arguments: "{}"}),
		// After user denies w1, model reads again -> compaction #3 (count=3, steered).
		calls(runtime.ToolCall{ID: "r3", Name: "read", Arguments: "{}"}),
		compactStep("s3"),
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after resume + 3rd compaction: got %d steering, want 1", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r4", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s4"),
	}}

	rt := newRuntime(model)
	s := &sink{}
	out, err := rt.Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusParked || out.Parked.CallID != "w1" {
		t.Fatalf("start outcome %+v err=%v", out, err)
	}
	out, err = rt.Resume(context.Background(), turn, runtime.Resumption{
		State:    out.Parked.State,
		Decision: &runtime.Decision{Kind: assistant.RequestApproval, CallID: "w1", Approved: false, Note: "skip"},
		Input:    runtime.Input{System: []string{"you help"}, Tools: ts},
	}, s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != compactionLoopNotice {
		t.Fatalf("resumed outcome %+v", out)
	}
	if writeRuns.Load() != 0 || len(s.compacted) != 4 {
		t.Fatalf("writeRuns=%d compacted=%d", writeRuns.Load(), len(s.compacted))
	}
	last := s.messages[len(s.messages)-1]
	if last.StopReason != runtime.StopReasonCompactionLoop {
		t.Fatalf("expected StopReasonCompactionLoop, got %+v", last)
	}
}

func TestCompactionLoopCircuitBreakerExitsCleanlyAfterFourCompactions(t *testing.T) {
	var readRuns atomic.Int32
	largeRead := strings.Repeat("data ", 350)
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &readRuns, func(json.RawMessage) (string, error) {
		return largeRead, nil
	}))

	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
		compactStep("s1"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 0 {
				return llm.Response{}, errors.New("unexpected steering after 1st compaction")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r2", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s2"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, errors.New("expected steering after 2nd compaction")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r3", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s3"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, errors.New("expected steering after 3rd compaction")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r4", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s4"),
		// No step 9: runtime must exit cleanly without issuing a 5th model work request.
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != compactionLoopNotice {
		t.Fatalf("outcome %+v, want StatusCompleted with compactionLoopNotice", out)
	}
	if len(s.compacted) != 4 {
		t.Fatalf("expected 4 compactions, got %d", len(s.compacted))
	}
	if len(model.reqs) != 8 {
		t.Fatalf("expected 8 model requests (4 work + 4 compactions), got %d", len(model.reqs))
	}
	last := s.messages[len(s.messages)-1]
	if last.Content != compactionLoopNotice || last.Phase != assistant.PhaseFinal || last.StopReason != runtime.StopReasonCompactionLoop {
		t.Fatalf("final message %+v", last)
	}
	var st state
	if err := json.Unmarshal(s.lastCheckpoint(), &st); err != nil {
		t.Fatal(err)
	}
	if st.NoProgressCompactions != compactionStopThreshold {
		t.Fatalf("checkpointed NoProgressCompactions=%d, want %d", st.NoProgressCompactions, compactionStopThreshold)
	}
}

func TestCompactionLoopCircuitBreakerViaContextOverflow(t *testing.T) {
	var readRuns atomic.Int32
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &readRuns, nil))
	overflow := func(llm.Request) (llm.Response, error) {
		return llm.Response{}, &llm.OverflowError{Model: "m", Err: &llm.APIError{Status: 400, Code: "context_length_exceeded"}}
	}

	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		// Overflow 1 -> compact #1 (count=1, no steer) -> read.
		overflow,
		compactStep("s1"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 0 {
				return llm.Response{}, errors.New("unexpected steering after 1st overflow compaction")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r1", Name: "read", Arguments: "{}"}}}, nil
		},
		// Overflow 2 -> compact #2 (count=2, steered) -> read.
		overflow,
		compactStep("s2"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, errors.New("expected steering after 2nd overflow compaction")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r2", Name: "read", Arguments: "{}"}}}, nil
		},
		// Overflow 3 -> compact #3 (count=3, steered) -> read.
		overflow,
		compactStep("s3"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, errors.New("expected steering after 3rd overflow compaction")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r3", Name: "read", Arguments: "{}"}}}, nil
		},
		// Overflow 4 -> compact #4 (count=4) -> exits cleanly before retrying stream.
		overflow,
		compactStep("s4"),
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != compactionLoopNotice {
		t.Fatalf("outcome %+v", out)
	}
	if len(s.compacted) != 4 {
		t.Fatalf("expected 4 compactions, got %d", len(s.compacted))
	}
	last := s.messages[len(s.messages)-1]
	if last.Content != compactionLoopNotice || last.Phase != assistant.PhaseFinal || last.StopReason != runtime.StopReasonCompactionLoop {
		t.Fatalf("final message %+v", last)
	}
}

func TestCompactionSteeringPreservesLargeLatestUserMessage(t *testing.T) {
	var readRuns atomic.Int32
	largeRead := strings.Repeat("data ", 350)
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &readRuns, func(json.RawMessage) (string, error) {
		return largeRead, nil
	}))
	// ~130 tokens: fits in baseRoom (~170 tokens for window=400), but would not fit
	// if steering tokens (~75) were subtracted unconditionally.
	bigPrompt := strings.Repeat("build ", 86)
	in := input(ts)
	in.Messages = []runtime.Message{{Role: runtime.RoleUser, Content: bigPrompt}}

	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
		compactStep("s1"),
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: "{}"}),
		compactStep("s2"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, errors.New("expected steering after 2nd compaction")
			}
			if !keeps(req.Messages, bigPrompt) {
				return llm.Response{}, errors.New("latest user message was dropped")
			}
			return llm.Response{Content: "kept prompt and steered"}, nil
		},
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != "kept prompt and steered" {
		t.Fatalf("outcome %+v", out)
	}
}
