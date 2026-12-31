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
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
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
		// Round 1: first read("{}") is novel -> compaction #1 resets counter to 0.
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
		compactStep("summary 1"),
		// After compaction #1 (count=0): no steering yet; repeat same read.
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("after 1st compaction: got %d steering messages, want 0", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r2", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("summary 2"),
		// After compaction #2 (count=1): still no steering yet; repeat same read.
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("after 2nd compaction: got %d steering messages, want 0", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r3", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("summary 3"),
		// After compaction #3 (count=2): read-only steering injected once after summary.
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after 3rd compaction: got %d steering messages, want 1", got)
			}
			last := req.Messages[len(req.Messages)-1]
			if last.Content != compactionReadOnlySteeringNotice {
				return llm.Response{}, fmt.Errorf("after 3rd compaction: expected read-only steering last, got %+v", last)
			}
			if !runtime.IsSummary(req.Messages[len(req.Messages)-2]) {
				return llm.Response{}, fmt.Errorf("after 3rd compaction: expected summary before steering, got %+v", req.Messages)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r4", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("summary 4"),
		// After compaction #4 (count=3): steering re-injected once (not duplicated), user message preserved.
		func(req llm.Request) (llm.Response, error) {
			if err := runtime.ValidatePairing(req.Messages); err != nil {
				return llm.Response{}, err
			}
			if got := countSteeringMessages(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after 4th compaction: got %d steering messages, want 1", got)
			}
			if req.Messages[0].Role != runtime.RoleUser || req.Messages[0].Content != "do it" {
				return llm.Response{}, fmt.Errorf("after 4th compaction: lost user message: %+v", req.Messages)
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
	if len(s.compacted) != 4 {
		t.Fatalf("expected 4 compactions, got %d", len(s.compacted))
	}
	for i, retained := range s.retained {
		if slices.Contains(retained, compactionSteeringNotice) || slices.Contains(retained, compactionReadOnlySteeringNotice) {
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
		// Compaction 1: first read("{}") is novel (count=0).
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
		compactStep("s1"),
		// Compaction 2: repeated read("{}") (count=1, no steer).
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: "{}"}),
		compactStep("s2"),
		// Compaction 3: repeated read("{}") (count=2, steered).
		calls(runtime.ToolCall{ID: "r3", Name: "read", Arguments: "{}"}),
		compactStep("s3"),
		// Model heeds steering and executes a succeeding write tool -> counter resets to 0 and SeenReads clears.
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 || req.Messages[len(req.Messages)-1].Content != compactionSteeringNotice {
				return llm.Response{}, fmt.Errorf("expected write-capable steering after 2nd no-progress compaction, got %+v", req.Messages[len(req.Messages)-1])
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "w1", Name: "write", Arguments: `{"step":1}`}}}, nil
		},
		// Write's large output triggers compaction 4 -> counter is 0.
		compactStep("s4"),
		// Re-reading "{}" after the write is novel again because SeenReads was cleared -> compaction 5 stays at 0.
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("after write reset: got %d steering messages, want 0", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r4", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s5"),
		// Repeating "{}" without another write increments counter to 1 (no steering yet).
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("after post-write novel read: got %d steering messages, want 0", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r5", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s6"),
		// Repeating "{}" again increments counter to 2 (steered, does NOT stop).
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("at count=1: got %d steering messages, want 0", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r6", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s7"),
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("at count=2: got %d steering messages, want 1", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "w2", Name: "write", Arguments: `{"step":2}`}}}, nil
		},
		// Compaction 8 total, reset again by w2 -> no steering, completes cleanly.
		compactStep("s8"),
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("after 2nd reset: got %d steering messages, want 0", got)
			}
			return llm.Response{Content: "completed across 8 compactions"}, nil
		},
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != "completed across 8 compactions" {
		t.Fatalf("outcome %+v", out)
	}
	if len(s.compacted) != 8 || writeRuns.Load() != 2 {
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
		// Compaction 1: first read is novel (count=0).
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
		compactStep("s1"),
		// Compaction 2: repeat read (count=1).
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: "{}"}),
		compactStep("s2"),
		// Compaction 3: repeat read (count=2, steered).
		calls(runtime.ToolCall{ID: "r3", Name: "read", Arguments: "{}"}),
		compactStep("s3"),
		// Write fails + repeat read fills context -> counter advances to 3 (still steered).
		calls(
			runtime.ToolCall{ID: "w1", Name: "write", Arguments: "{}"},
			runtime.ToolCall{ID: "r4", Name: "read", Arguments: "{}"},
		),
		compactStep("s4"),
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after failed write + 3rd no-progress compaction: got %d steering messages, want 1", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r5", Name: "read", Arguments: "{}"}}}, nil
		},
		// 4th consecutive no-progress compaction trips the circuit breaker.
		compactStep("s5"),
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != compactionLoopNotice {
		t.Fatalf("outcome %+v, want compactionLoopNotice", out)
	}
	if writeRuns.Load() != 1 || len(s.compacted) != 5 {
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
		// Compaction 1: first read is novel (count=0).
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
		compactStep("s1"),
		// Compaction 2: repeat read (count=1).
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: "{}"}),
		compactStep("s2"),
		// Compaction 3: repeat read (count=2, steered).
		calls(runtime.ToolCall{ID: "r3", Name: "read", Arguments: "{}"}),
		compactStep("s3"),
		calls(runtime.ToolCall{ID: "w1", Name: "write", Arguments: "{}"}),
		// After user denies w1, model repeats read -> compaction #4 (count=3, steered).
		calls(runtime.ToolCall{ID: "r4", Name: "read", Arguments: "{}"}),
		compactStep("s4"),
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("after resume + 3rd no-progress compaction: got %d steering, want 1", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r5", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s5"),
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
	if writeRuns.Load() != 0 || len(s.compacted) != 5 {
		t.Fatalf("writeRuns=%d compacted=%d", writeRuns.Load(), len(s.compacted))
	}
	last := s.messages[len(s.messages)-1]
	if last.StopReason != runtime.StopReasonCompactionLoop {
		t.Fatalf("expected StopReasonCompactionLoop, got %+v", last)
	}
}

func TestCompactionLoopCircuitBreakerExitsCleanlyAfterFourCompactions(t *testing.T) {
	var readRuns, writeRuns atomic.Int32
	largeRead := strings.Repeat("data ", 350)
	ts := ledgered(t,
		tool("read", assistant.ToolRead, tools.ApprovalNever, &readRuns, func(json.RawMessage) (string, error) {
			return largeRead, nil
		}),
		tool("write", assistant.ToolWrite, tools.ApprovalNever, &writeRuns, nil),
	)

	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		// Compaction 1: first read("{}") is novel (count=0).
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
		compactStep("s1"),
		// Compaction 2: repeat read("{}") (count=1).
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 0 {
				return llm.Response{}, errors.New("unexpected steering after novel read compaction")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r2", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s2"),
		// Compaction 3: repeat read("{}") (count=2, steered).
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 0 {
				return llm.Response{}, errors.New("unexpected steering at count=1")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r3", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s3"),
		// Compaction 4: repeat read("{}") (count=3, steered).
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, errors.New("expected steering at count=2")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r4", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s4"),
		// Compaction 5: repeat read("{}") (count=4) -> stop without issuing step 11.
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, errors.New("expected steering at count=3")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r5", Name: "read", Arguments: "{}"}}}, nil
		},
		compactStep("s5"),
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != compactionLoopNotice {
		t.Fatalf("outcome %+v, want StatusCompleted with compactionLoopNotice", out)
	}
	if len(s.compacted) != 5 {
		t.Fatalf("expected 5 compactions, got %d", len(s.compacted))
	}
	if len(model.reqs) != 10 {
		t.Fatalf("expected 10 model requests (5 work + 5 compactions), got %d", len(model.reqs))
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

func TestReadOnlyAgentNovelReadsCompactBeyondThreshold(t *testing.T) {
	var readRuns atomic.Int32
	largeRead := strings.Repeat("page-content ", 140)
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &readRuns, func(json.RawMessage) (string, error) {
		return largeRead, nil
	}))

	steps := make([]func(llm.Request) (llm.Response, error), 0, 14)
	for page := 1; page <= 6; page++ {
		p := page
		steps = append(steps,
			func(req llm.Request) (llm.Response, error) {
				if got := countSteeringMessages(req.Messages); got != 0 {
					return llm.Response{}, fmt.Errorf("page %d: unexpected steering message on novel read progress", p)
				}
				return llm.Response{ToolCalls: []runtime.ToolCall{{
					ID:        fmt.Sprintf("r%d", p),
					Name:      "read",
					Arguments: fmt.Sprintf(`{"page":%d}`, p),
				}}}, nil
			},
			compactStep(fmt.Sprintf("s%d", p)),
		)
	}
	steps = append(steps, func(req llm.Request) (llm.Response, error) {
		if got := countSteeringMessages(req.Messages); got != 0 {
			return llm.Response{}, fmt.Errorf("final: unexpected steering message")
		}
		return llm.Response{Content: "synthesized all 6 pages"}, nil
	})

	s := &sink{}
	out, err := newRuntime(&scripted{window: 400, steps: steps}).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != "synthesized all 6 pages" {
		t.Fatalf("outcome %+v", out)
	}
	if len(s.compacted) != 6 || readRuns.Load() != 6 {
		t.Fatalf("compacted=%d readRuns=%d, want 6/6", len(s.compacted), readRuns.Load())
	}
	if last := s.messages[len(s.messages)-1]; last.StopReason != "" {
		t.Fatalf("unexpected stopReason %q", last.StopReason)
	}
}

func TestReadOnlyAgentRepeatedReadsTripCircuitBreaker(t *testing.T) {
	var readRuns atomic.Int32
	largeRead := strings.Repeat("page-content ", 140)
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &readRuns, func(json.RawMessage) (string, error) {
		return largeRead, nil
	}))

	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: `{"page": 1}`}),
		compactStep("s1"),
		// Equivalent JSON key/whitespace repeats match the canonical signature.
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: `{"page":1}`}),
		compactStep("s2"),
		calls(runtime.ToolCall{ID: "r3", Name: "read", Arguments: `{"page":1}`}),
		compactStep("s3"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, errors.New("expected read-only steering message")
			}
			last := req.Messages[len(req.Messages)-1]
			if last.Content != compactionReadOnlySteeringNotice {
				return llm.Response{}, fmt.Errorf("got steering %q, want read-only notice", last.Content)
			}
			if strings.Contains(strings.ToLower(last.Content), "edit") || strings.Contains(strings.ToLower(last.Content), "mutating") {
				return llm.Response{}, fmt.Errorf("read-only steering instructed writes: %q", last.Content)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r4", Name: "read", Arguments: `{"page":1}`}}}, nil
		},
		compactStep("s4"),
		calls(runtime.ToolCall{ID: "r5", Name: "read", Arguments: `{"page":1}`}),
		compactStep("s5"),
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != compactionLoopNotice {
		t.Fatalf("outcome %+v", out)
	}
	if last := s.messages[len(s.messages)-1]; last.StopReason != runtime.StopReasonCompactionLoop {
		t.Fatalf("expected StopReasonCompactionLoop, got %+v", last)
	}
}

func TestCompactionLoopCircuitBreakerViaContextOverflow(t *testing.T) {
	var readRuns atomic.Int32
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &readRuns, nil))
	overflow := func(llm.Request) (llm.Response, error) {
		return llm.Response{}, &llm.OverflowError{Model: "m", Err: &llm.APIError{Status: 400, Code: "context_length_exceeded"}}
	}

	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		// Overflow 1 -> compact #1 (count=1, no steer) -> first read (novel -> resets counter).
		overflow,
		compactStep("s1"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 0 {
				return llm.Response{}, errors.New("unexpected steering after 1st overflow compaction")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r1", Name: "read", Arguments: "{}"}}}, nil
		},
		// Overflow 2 -> compact #2 (count=0 because r1 was novel) -> repeat read.
		overflow,
		compactStep("s2"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 0 {
				return llm.Response{}, errors.New("unexpected steering after novel read")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r2", Name: "read", Arguments: "{}"}}}, nil
		},
		// Overflow 3 -> compact #3 (count=1) -> repeat read.
		overflow,
		compactStep("s3"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 0 {
				return llm.Response{}, errors.New("unexpected steering at count=1")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r3", Name: "read", Arguments: "{}"}}}, nil
		},
		// Overflow 4 -> compact #4 (count=2, steered) -> repeat read.
		overflow,
		compactStep("s4"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, errors.New("expected steering at count=2")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r4", Name: "read", Arguments: "{}"}}}, nil
		},
		// Overflow 5 -> compact #5 (count=3, steered) -> repeat read.
		overflow,
		compactStep("s5"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, errors.New("expected steering at count=3")
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r5", Name: "read", Arguments: "{}"}}}, nil
		},
		// Overflow 6 -> compact #6 (count=4) -> exits cleanly before retrying stream.
		overflow,
		compactStep("s6"),
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != compactionLoopNotice {
		t.Fatalf("outcome %+v", out)
	}
	if len(s.compacted) != 6 {
		t.Fatalf("expected 6 compactions, got %d", len(s.compacted))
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
		calls(runtime.ToolCall{ID: "r3", Name: "read", Arguments: "{}"}),
		compactStep("s3"),
		func(req llm.Request) (llm.Response, error) {
			if countSteeringMessages(req.Messages) != 1 {
				return llm.Response{}, errors.New("expected steering after 2nd no-progress compaction")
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

func TestReadCallSignaturePreservesLargeIntegers(t *testing.T) {
	sigA := readCallSignature("read", `{"id":9007199254740992}`)
	sigB := readCallSignature("read", `{"id":9007199254740993}`)
	if sigA == sigB {
		t.Fatalf("expected distinct signatures for large integers beyond float64 precision, both got %q", sigA)
	}
	if readCallSignature("read", `{"a":1,"b":2}`) != readCallSignature("read", `{ "b" : 2 , "a" : 1 }`) {
		t.Fatal("expected canonical key-order and whitespace equivalence")
	}
	if readCallSignature("read", "") != readCallSignature("read", "{}") {
		t.Fatal("expected empty args to match empty object")
	}
	bad1 := readCallSignature("read", "{not-json")
	bad2 := readCallSignature("read", "{not-json")
	if !strings.HasPrefix(bad1, "raw:") || bad1 != bad2 || strings.Contains(bad1, "not-json") {
		t.Fatalf("unexpected non-JSON fallback signature: %q", bad1)
	}
}

func TestTier1PruningAvoidsFullCompaction(t *testing.T) {
	var runs atomic.Int32
	big := strings.Repeat("x", 3200) // ~800 tokens, > pruneMinToolBytes (2 KiB)
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
		return big, nil
	}))
	// window=6000 => budget=4500 tokens. 6 rounds * ~800 tokens = ~4800 > 4500.
	// Pruning rounds 1 and 2 brings history to ~3200 < 4500 without summarizing.
	steps := []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: `{"path":"a.go"}`}),
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: `{"path":"b.go"}`}),
		calls(runtime.ToolCall{ID: "r3", Name: "read", Arguments: `{"path":"c.go"}`}),
		calls(runtime.ToolCall{ID: "r4", Name: "read", Arguments: `{"path":"d.go"}`}),
		calls(runtime.ToolCall{ID: "r5", Name: "read", Arguments: `{"path":"e.go"}`}),
		calls(runtime.ToolCall{ID: "r6", Name: "read", Arguments: `{"path":"f.go"}`}),
		func(req llm.Request) (llm.Response, error) {
			if err := runtime.ValidatePairing(req.Messages); err != nil {
				return llm.Response{}, err
			}
			var cleared, kept int
			for _, m := range req.Messages {
				if m.Role != runtime.RoleTool {
					continue
				}
				if strings.HasPrefix(m.Content, prunedToolOutputPrefix) {
					cleared++
				} else if m.Content == big {
					kept++
				}
			}
			if cleared < 2 || kept != pruneRetainToolRounds {
				return llm.Response{}, fmt.Errorf("expected cleared>=2 and kept=%d, got cleared=%d kept=%d", pruneRetainToolRounds, cleared, kept)
			}
			if !strings.Contains(req.Messages[2].Content, "read(a.go)") {
				return llm.Response{}, fmt.Errorf("expected cleared stub to include target, got %q", req.Messages[2].Content)
			}
			return llm.Response{Content: "finished without summarizing"}, nil
		},
	}

	s := &sink{}
	out, err := newRuntime(&scripted{window: 6000, steps: steps}).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != "finished without summarizing" {
		t.Fatalf("outcome %+v", out)
	}
	if len(s.compacted) != 0 {
		t.Fatalf("expected 0 full compactions when pruning suffices, got %d", len(s.compacted))
	}
}

func TestTier1DoesNotMutatePrefixWhileUnderBudget(t *testing.T) {
	var runs atomic.Int32
	big := strings.Repeat("y", 3000)
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
		return big, nil
	}))
	var steps []func(llm.Request) (llm.Response, error)
	for i := 1; i <= 6; i++ {
		steps = append(steps, calls(runtime.ToolCall{ID: fmt.Sprintf("r%d", i), Name: "read", Arguments: fmt.Sprintf(`{"path":"f%d.go"}`, i)}))
	}
	steps = append(steps, func(req llm.Request) (llm.Response, error) {
		for _, m := range req.Messages {
			if m.Role == runtime.RoleTool && strings.HasPrefix(m.Content, prunedToolOutputPrefix) {
				return llm.Response{}, fmt.Errorf("unexpected pruning while under budget: %q", m.Content)
			}
		}
		return llm.Response{Content: "untouched"}, nil
	})
	s := &sink{}
	out, err := newRuntime(&scripted{window: 20000, steps: steps}).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
}

func TestTier1FallsThroughToTier2WhenInsufficient(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &runs, func(raw json.RawMessage) (string, error) {
		var a struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(raw, &a)
		switch a.Path {
		case "1.go":
			// > 2 KiB and saves ~538 tokens >= minPruneSavings (450), so Tier-1 runs.
			return strings.Repeat("a", 2200), nil
		case "5.go":
			// Pushes total over 4500 budget even after r1 is pruned (~4587 > 4500).
			return strings.Repeat("e", 10800), nil
		default:
			return strings.Repeat("b", 2500), nil
		}
	}))
	model := &scripted{window: 6000, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: `{"path":"1.go"}`}),
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: `{"path":"2.go"}`}),
		calls(runtime.ToolCall{ID: "r3", Name: "read", Arguments: `{"path":"3.go"}`}),
		calls(runtime.ToolCall{ID: "r4", Name: "read", Arguments: `{"path":"4.go"}`}),
		calls(runtime.ToolCall{ID: "r5", Name: "read", Arguments: `{"path":"5.go"}`}),
		func(req llm.Request) (llm.Response, error) {
			if len(req.Tools) != 0 || len(req.Messages) == 0 || req.Messages[len(req.Messages)-1].Content != runtime.CompactionPrompt {
				return llm.Response{}, fmt.Errorf("expected compaction request, got tools=%d len=%d", len(req.Tools), len(req.Messages))
			}
			// Verify Tier-1 actually pruned r1 before Tier-2 compaction ran.
			if !strings.HasPrefix(req.Messages[2].Content, prunedToolOutputPrefix) {
				return llm.Response{}, fmt.Errorf("expected r1 pruned before Tier-2 compaction, got %q", req.Messages[2].Content[:min(80, len(req.Messages[2].Content))])
			}
			return llm.Response{Content: "handoff after pruning"}, nil
		},
		func(req llm.Request) (llm.Response, error) {
			if err := runtime.ValidatePairing(req.Messages); err != nil {
				return llm.Response{}, err
			}
			return llm.Response{Content: "ok"}, nil
		},
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "ok" {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if len(s.compacted) != 1 {
		t.Fatalf("expected 1 compaction after pruning proved insufficient, got %d", len(s.compacted))
	}
}

func TestTier1SkipsSmallSavingsAndFallsThroughToTier2(t *testing.T) {
	var runs atomic.Int32
	r1Body := strings.Repeat("s", 2200) // ~550 tokens: > 2 KiB, but saves < minPruneSavings (750) for window=10000
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &runs, func(raw json.RawMessage) (string, error) {
		var a struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(raw, &a)
		switch a.Path {
		case "1.go":
			return r1Body, nil
		case "5.go":
			return strings.Repeat("z", 27000), nil
		default:
			return strings.Repeat("m", 500), nil
		}
	}))
	model := &scripted{window: 10000, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: `{"path":"1.go"}`}),
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: `{"path":"2.go"}`}),
		calls(runtime.ToolCall{ID: "r3", Name: "read", Arguments: `{"path":"3.go"}`}),
		calls(runtime.ToolCall{ID: "r4", Name: "read", Arguments: `{"path":"4.go"}`}),
		calls(runtime.ToolCall{ID: "r5", Name: "read", Arguments: `{"path":"5.go"}`}),
		func(req llm.Request) (llm.Response, error) {
			if len(req.Tools) != 0 || req.Messages[len(req.Messages)-1].Content != runtime.CompactionPrompt {
				return llm.Response{}, fmt.Errorf("expected compaction request, got tools=%d", len(req.Tools))
			}
			// Savings (~538) < minPruneSavings (750), so r1 must stay untouched.
			if req.Messages[2].Content != r1Body {
				return llm.Response{}, fmt.Errorf("expected small-savings prune skipped, got len=%d", len(req.Messages[2].Content))
			}
			return llm.Response{Content: "compacted directly"}, nil
		},
		say("done"),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "done" {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if len(s.compacted) != 1 {
		t.Fatalf("expected 1 compaction, got %d", len(s.compacted))
	}
}

func TestContextOverflowPrunesBeforeCompacting(t *testing.T) {
	var runs atomic.Int32
	big := strings.Repeat("p", 8000) // ~2000 tokens >= minPruneSavings (1500) for window=20000
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &runs, func(raw json.RawMessage) (string, error) {
		var a struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(raw, &a)
		if a.Path == "1.go" {
			return big, nil
		}
		return "ok", nil
	}))
	overflow := &llm.OverflowError{Model: "m", Err: &llm.APIError{Status: 400, Code: "context_length_exceeded"}}
	model := &scripted{window: 20000, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: `{"path":"1.go"}`}),
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: `{"path":"2.go"}`}),
		calls(runtime.ToolCall{ID: "r3", Name: "read", Arguments: `{"path":"3.go"}`}),
		calls(runtime.ToolCall{ID: "r4", Name: "read", Arguments: `{"path":"4.go"}`}),
		calls(runtime.ToolCall{ID: "r5", Name: "read", Arguments: `{"path":"5.go"}`}),
		// First overflow -> prunes r1 without consuming compaction retry budget.
		func(llm.Request) (llm.Response, error) { return llm.Response{}, overflow },
		// Retry sees pruned r1 and still overflows -> triggers compaction attempt #1.
		func(req llm.Request) (llm.Response, error) {
			if !strings.HasPrefix(req.Messages[2].Content, prunedToolOutputPrefix) {
				return llm.Response{}, fmt.Errorf("expected r1 pruned on overflow retry, got len=%d", len(req.Messages[2].Content))
			}
			return llm.Response{}, overflow
		},
		compactStep("overflow compact 1"),
		// Second post-prune overflow -> triggers compaction attempt #2 (proving prune didn't consume it).
		func(llm.Request) (llm.Response, error) { return llm.Response{}, overflow },
		compactStep("overflow compact 2"),
		say("recovered after prune and 2 compactions"),
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "recovered after prune and 2 compactions" {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if len(s.compacted) != 2 {
		t.Fatalf("expected 2 compactions, got %d", len(s.compacted))
	}
}

func TestTier2TailPreservingCompaction(t *testing.T) {
	var runs atomic.Int32
	keep1 := "small-keep1-" + strings.Repeat("1", 1200)
	keep2 := "small-keep2-" + strings.Repeat("2", 1200)
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &runs, func(raw json.RawMessage) (string, error) {
		var a struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(raw, &a)
		switch a.Path {
		case "big.go":
			// Just below budget (30000 tokens): keeps r1+r2+r3 running until r3 pushes past budget.
			return strings.Repeat("b", 118000), nil
		case "keep1.go":
			return keep1, nil
		default:
			return keep2, nil
		}
	}))
	// window=40000 => budget=30000, tailBudget=3000 tokens.
	model := &scripted{window: 40000, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: `{"path":"big.go"}`}),
		calls(runtime.ToolCall{ID: "r2", Name: "read", Arguments: `{"path":"keep1.go"}`}),
		calls(runtime.ToolCall{ID: "r3", Name: "read", Arguments: `{"path":"keep2.go"}`}),
		compactStep("summary with tail"),
		func(req llm.Request) (llm.Response, error) {
			if err := runtime.ValidatePairing(req.Messages); err != nil {
				return llm.Response{}, err
			}
			// [user("do it"), summary, asst(r2), tool(keep1), asst(r3), tool(keep2)]
			if len(req.Messages) != 6 {
				return llm.Response{}, fmt.Errorf("expected 6 messages with 2 tail rounds, got %d: %+v", len(req.Messages), req.Messages)
			}
			if !runtime.IsSummary(req.Messages[1]) {
				return llm.Response{}, fmt.Errorf("expected summary at index 1, got %+v", req.Messages[1])
			}
			if req.Messages[3].Content != keep1 || req.Messages[5].Content != keep2 {
				return llm.Response{}, fmt.Errorf("expected newest 2 rounds preserved verbatim, got len=%d and len=%d", len(req.Messages[3].Content), len(req.Messages[5].Content))
			}
			return llm.Response{Content: "tail preserved"}, nil
		},
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "tail preserved" {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if len(s.compacted) != 1 || !slices.Contains(s.retained[0], "do it") {
		t.Fatalf("unexpected compaction record: compacted=%v retained=%v", s.compacted, s.retained)
	}
}

func TestExtractRecentToolTailCapsAndBoundaries(t *testing.T) {
	smallGroup := []runtime.Message{
		{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "c1", Name: "read", Arguments: "{}"}}},
		{Role: runtime.RoleTool, ToolCallID: "c1", Name: "read", Content: "ok"},
	}
	bigGroup := []runtime.Message{
		{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "c2", Name: "read", Arguments: "{}"}}},
		{Role: runtime.RoleTool, ToolCallID: "c2", Name: "read", Content: strings.Repeat("x", 4000)},
	}
	// Oversized newest group returns nil without splitting.
	if tail := extractRecentToolTail(bigGroup, 2, 100); tail != nil {
		t.Fatalf("expected oversized group dropped whole, got %+v", tail)
	}
	// Does not cross backward over a newer user message.
	withUser := append(append([]runtime.Message(nil), smallGroup...), runtime.Message{Role: runtime.RoleUser, Content: "new instruction"})
	if tail := extractRecentToolTail(withUser, 2, 1000); tail != nil {
		t.Fatalf("expected tail to stop at user message, got %+v", tail)
	}
	// Keeps only newest group that fits budget when older group pushes over budget.
	two := append(append([]runtime.Message(nil), bigGroup...), smallGroup...)
	tail := extractRecentToolTail(two, 2, 100)
	if len(tail) != 2 || tail[1].ToolCallID != "c1" {
		t.Fatalf("expected only newest small group retained, got %+v", tail)
	}
}

func TestTier2DropsTailOnContextOverflow(t *testing.T) {
	var runs atomic.Int32
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
		return "small result", nil
	}))
	model := &scripted{window: 40000, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: `{"path":"a.go"}`}),
		func(llm.Request) (llm.Response, error) {
			return llm.Response{}, &llm.OverflowError{Model: "m", Err: &llm.APIError{Status: 400, Code: "context_length_exceeded"}}
		},
		compactStep("overflow summary"),
		func(req llm.Request) (llm.Response, error) {
			// On overflow, preserveTail=false so no tool tail is retained.
			if len(req.Messages) != 2 || !runtime.IsSummary(req.Messages[1]) {
				return llm.Response{}, fmt.Errorf("expected tail dropped on context overflow, got %+v", req.Messages)
			}
			return llm.Response{Content: "recovered"}, nil
		},
	}}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "recovered" {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
}

func TestNoWastedCompactionAtMaxToolRounds(t *testing.T) {
	var runs atomic.Int32
	large := strings.Repeat("data ", 350)
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
		return large, nil
	}))
	// Only 1 step: if compaction ran at Rounds==maxRounds, scripted model would fail with unexpected extra call.
	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "r1", Name: "read", Arguments: "{}"}),
	}}
	in := input(ts)
	in.Limits.MaxToolRounds = 1
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != toolLimitNotice {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if len(s.compacted) != 0 {
		t.Fatalf("expected 0 compactions at maxToolRounds, got %d", len(s.compacted))
	}
}

func TestBriefToolTargetCallToolEnvelope(t *testing.T) {
	got := briefToolTarget(`{"name":"code__read_file","arguments":{"path":"pkg/foo/bar.go"}}`)
	want := "code__read_file: pkg/foo/bar.go"
	if got != want {
		t.Fatalf("briefToolTarget = %q, want %q", got, want)
	}
	if gotNoInner := briefToolTarget(`{"name":"code__list_repos","arguments":{}}`); gotNoInner != "code__list_repos" {
		t.Fatalf("briefToolTarget without inner target = %q, want code__list_repos", gotNoInner)
	}
	if gotTop := briefToolTarget(`{"path":"pkg/a.go"}`); gotTop != "pkg/a.go" {
		t.Fatalf("briefToolTarget top-level = %q, want pkg/a.go", gotTop)
	}
}

func TestPruneToolResultsClearsStaleShortImageResults(t *testing.T) {
	msgs := []runtime.Message{
		{Role: runtime.RoleUser, Content: "inspect screenshots"},
		{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "s1", Name: "web__browser_take_screenshot", Arguments: `{}`}}},
		{Role: runtime.RoleTool, ToolCallID: "s1", Name: "web__browser_take_screenshot", Content: "screenshot taken", Images: []runtime.Image{{MediaType: "image/png", Data: []byte("png-data")}}},
	}
	for i := range pruneRetainToolRounds {
		id := fmt.Sprintf("r%d", i+1)
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "read", Arguments: `{}`}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "read", Content: "ok"},
		)
	}
	l := &loop{st: &state{Messages: msgs}}
	pruned := l.pruneToolResults(500)
	if pruned != 1 {
		t.Fatalf("pruned = %d, want 1", pruned)
	}
	if len(l.st.Messages[2].Images) != 0 {
		t.Fatalf("expected stale image cleared, got %d images", len(l.st.Messages[2].Images))
	}
	if !strings.Contains(l.st.Messages[2].Content, "screenshot taken") || !strings.Contains(l.st.Messages[2].Content, clearedToolImageNotice) {
		t.Fatalf("unexpected cleared image content: %q", l.st.Messages[2].Content)
	}
	// Running again must not re-prune or double-append the notice.
	if prunedAgain := l.pruneToolResults(1); prunedAgain != 0 {
		t.Fatalf("expected 0 pruned on second pass, got %d", prunedAgain)
	}
}

func TestEstimateIncludesTurnSystemAndCalibration(t *testing.T) {
	turnPart := strings.Repeat("t", 400) // 100 tokens
	msgs := []runtime.Message{
		{Role: runtime.RoleUser, Content: "hello"},
		{Role: runtime.RoleAssistant, Content: "world"},
	}
	l := &loop{
		in: runtime.Input{
			System:     []string{strings.Repeat("s", 80)}, // 20 tokens
			TurnSystem: []string{turnPart},
		},
		st: &state{Messages: msgs},
	}

	baseWithoutTurn := tokens(strings.Repeat("s", 80)) + messagesTokens(msgs)
	gotWithTurn := l.estimate()
	if gotWithTurn != baseWithoutTurn+tokens(turnPart) {
		t.Fatalf("estimate() with TurnSystem = %d, want %d", gotWithTurn, baseWithoutTurn+tokens(turnPart))
	}

	// Calibration overrides lower runes/4 heuristic and adds new messages after lastMsgCount.
	l.lastInputTokens = 5000
	l.lastMsgCount = 1
	wantCalibrated := 5000 + messagesTokens(msgs[1:])
	if got := l.estimate(); got != wantCalibrated {
		t.Fatalf("calibrated estimate() = %d, want %d", got, wantCalibrated)
	}

	// estimateFixed ignores Messages and lastInputTokens calibration, and restores both.
	wantFixed := tokens(strings.Repeat("s", 80)) + tokens(turnPart)
	if got := l.estimateFixed(); got != wantFixed {
		t.Fatalf("estimateFixed() = %d, want %d", got, wantFixed)
	}
	if l.lastInputTokens != 5000 || l.lastMsgCount != 1 || len(l.st.Messages) != 2 {
		t.Fatalf("estimateFixed did not restore state: lastInputTokens=%d lastMsgCount=%d msgs=%d", l.lastInputTokens, l.lastMsgCount, len(l.st.Messages))
	}

	// Calibration is ignored when lastMsgCount > len(Messages).
	l.lastMsgCount = len(l.st.Messages) + 1
	if got := l.estimate(); got != gotWithTurn {
		t.Fatalf("estimate() with stale lastMsgCount = %d, want heuristic %d", got, gotWithTurn)
	}
}

func TestCalibrationTriggersTier1PruningAndResetsAfterPruneAndCompact(t *testing.T) {
	// Window=6000 => budget=4500, minPruneSavings=450.
	// Raw runes/4 heuristic of 5 rounds (~2200 bytes each => ~550 tokens each) is ~2800 < 4500,
	// so ONLY the provider-reported InputTokens=4400 triggers Tier-1 pruning.
	big := strings.Repeat("x", 2200)
	msgs := []runtime.Message{{Role: runtime.RoleUser, Content: "inspect"}}
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("r%d", i)
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "read", Arguments: fmt.Sprintf(`{"path":"f%d.go"}`, i)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "read", Content: big},
		)
	}

	l := &loop{
		r:               New(Options{ContextWindow: 6000}),
		client:          &scripted{window: 6000, steps: []func(llm.Request) (llm.Response, error){say("summary")}},
		sink:            &sink{},
		st:              &state{Messages: msgs},
		lastInputTokens: 4400,
		lastMsgCount:    len(msgs) - 1,
	}

	if l.estimate() <= l.budget() {
		t.Fatalf("expected calibrated estimate %d > budget %d", l.estimate(), l.budget())
	}
	if pruned := l.pruneToolResults(l.minPruneSavings()); pruned != 1 {
		t.Fatalf("pruneToolResults = %d, want 1", pruned)
	}
	if l.lastInputTokens >= 4400 || l.lastInputTokens <= 0 || l.lastMsgCount != len(msgs)-1 {
		t.Fatalf("expected calibration decremented by pruned bytes before lastMsgCount, got input=%d count=%d", l.lastInputTokens, l.lastMsgCount)
	}

	// Verify calibration also resets after compact().
	l.lastInputTokens = 4400
	l.lastMsgCount = len(l.st.Messages)
	if err := l.compact(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if l.lastInputTokens != 0 || l.lastMsgCount != 0 {
		t.Fatalf("expected calibration reset after compact, got input=%d count=%d", l.lastInputTokens, l.lastMsgCount)
	}
}

type usageScriptedClient struct {
	window int64
	steps  []func(llm.Request) (llm.Response, error)
	reqs   []llm.Request
}

func (c *usageScriptedClient) Stream(_ context.Context, req llm.Request, _ func(llm.Delta)) (llm.Response, error) {
	req.Messages = append([]runtime.Message(nil), req.Messages...)
	c.reqs = append(c.reqs, req)
	if len(c.steps) == 0 {
		return llm.Response{}, errors.New("script exhausted")
	}
	step := c.steps[0]
	c.steps = c.steps[1:]
	return step(req)
}

func (c *usageScriptedClient) ContextWindow() int64 { return c.window }

func TestCalibratedUsageFromStreamTriggersTier1Pruning(t *testing.T) {
	var runs atomic.Int32
	big := strings.Repeat("d", 2500) // ~625 tokens; > pruneMinToolBytes and >= minPruneSavings (450)
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
		return big, nil
	}))
	// window=6000 => budget=4500. Heuristic for 5 rounds is ~3200 < 4500.
	// Step 5 reports InputTokens=4400; adding round 5's tool reply pushes calibrated estimate > 4500.
	client := &usageScriptedClient{window: 6000, steps: []func(llm.Request) (llm.Response, error){
		func(llm.Request) (llm.Response, error) {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r1", Name: "read", Arguments: `{"path":"1.go"}`}}, Usage: assistant.Usage{InputTokens: 500, Completeness: assistant.UsageComplete}}, nil
		},
		func(llm.Request) (llm.Response, error) {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r2", Name: "read", Arguments: `{"path":"2.go"}`}}, Usage: assistant.Usage{InputTokens: 1200, Completeness: assistant.UsageComplete}}, nil
		},
		func(llm.Request) (llm.Response, error) {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r3", Name: "read", Arguments: `{"path":"3.go"}`}}, Usage: assistant.Usage{InputTokens: 2000, Completeness: assistant.UsageComplete}}, nil
		},
		func(llm.Request) (llm.Response, error) {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r4", Name: "read", Arguments: `{"path":"4.go"}`}}, Usage: assistant.Usage{InputTokens: 2800, Completeness: assistant.UsageComplete}}, nil
		},
		func(llm.Request) (llm.Response, error) {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r5", Name: "read", Arguments: `{"path":"5.go"}`}}, Usage: assistant.Usage{InputTokens: 4400, Completeness: assistant.UsageComplete}}, nil
		},
		func(req llm.Request) (llm.Response, error) {
			if !strings.HasPrefix(req.Messages[2].Content, prunedToolOutputPrefix) {
				return llm.Response{}, fmt.Errorf("expected r1 pruned via calibrated estimate, got len=%d", len(req.Messages[2].Content))
			}
			return llm.Response{Content: "pruned via usage calibration", Usage: assistant.Usage{InputTokens: 2600, Completeness: assistant.UsageComplete}}, nil
		},
	}}
	rt := New(Options{NewClient: func([]resolve.Settings) (Client, error) { return client, nil }})
	s := &sink{}
	out, err := rt.Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "pruned via usage calibration" {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if len(s.compacted) != 0 {
		t.Fatalf("expected Tier-1 pruning without full compaction, got %d compactions", len(s.compacted))
	}
}

func TestCompactionOmitsDynamicSystem(t *testing.T) {
	var runs atomic.Int32
	large := strings.Repeat("d", 1600)
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
		return large, nil
	}))
	in := input(ts)
	in.TurnSystem = []string{"<turn_context>volatile annotation and slash skill</turn_context>"}
	in.CacheKey = "cache-key-1"

	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		func(req llm.Request) (llm.Response, error) {
			if !slices.Equal(req.DynamicSystem, in.TurnSystem) {
				return llm.Response{}, fmt.Errorf("work request DynamicSystem = %q, want %q", req.DynamicSystem, in.TurnSystem)
			}
			if req.CacheKey != in.CacheKey {
				return llm.Response{}, fmt.Errorf("work request CacheKey = %q, want %q", req.CacheKey, in.CacheKey)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r1", Name: "read", Arguments: "{}"}}}, nil
		},
		func(req llm.Request) (llm.Response, error) {
			if len(req.Tools) != 0 || len(req.Messages) == 0 || req.Messages[len(req.Messages)-1].Content != runtime.CompactionPrompt {
				return llm.Response{}, fmt.Errorf("expected compaction request, got tools=%d", len(req.Tools))
			}
			if len(req.DynamicSystem) != 0 {
				return llm.Response{}, fmt.Errorf("compaction request must omit DynamicSystem, got %q", req.DynamicSystem)
			}
			if req.CacheKey != in.CacheKey {
				return llm.Response{}, fmt.Errorf("compaction request CacheKey = %q, want %q", req.CacheKey, in.CacheKey)
			}
			return llm.Response{Content: "clean summary"}, nil
		},
		func(req llm.Request) (llm.Response, error) {
			if !slices.Equal(req.DynamicSystem, in.TurnSystem) {
				return llm.Response{}, fmt.Errorf("post-compaction work request DynamicSystem = %q, want %q", req.DynamicSystem, in.TurnSystem)
			}
			return llm.Response{Content: "done"}, nil
		},
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "done" {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if len(s.compacted) != 1 {
		t.Fatalf("expected 1 compaction, got %d", len(s.compacted))
	}
}

func TestPartialPrunePreservesCalibrationAboveBudget(t *testing.T) {
	// window=6000 => budget=4500, minPruneSavings=450.
	// Raw runes/4 heuristic for 5 rounds (~2200 bytes each) is ~2800 < 4500.
	// Provider reported InputTokens=6000 at lastMsgCount=len(msgs)-1; pruning r1
	// saves ~538 tokens, leaving calibrated estimate well above 4500.
	big := strings.Repeat("x", 2200)
	msgs := []runtime.Message{{Role: runtime.RoleUser, Content: "inspect"}}
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("r%d", i)
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "read", Arguments: fmt.Sprintf(`{"path":"f%d.go"}`, i)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "read", Content: big},
		)
	}

	l := &loop{
		r:               New(Options{ContextWindow: 6000}),
		client:          &scripted{window: 6000, steps: []func(llm.Request) (llm.Response, error){say("summary")}},
		sink:            &sink{},
		st:              &state{Messages: msgs},
		lastInputTokens: 6000,
		lastMsgCount:    len(msgs) - 1,
	}

	origToolTokens := tokens(msgs[2].Content)
	if pruned := l.pruneToolResults(l.minPruneSavings()); pruned != 1 {
		t.Fatalf("pruneToolResults = %d, want 1", pruned)
	}
	wantSaved := origToolTokens - tokens(l.st.Messages[2].Content)
	if l.lastInputTokens != 6000-int64(wantSaved) {
		t.Fatalf("lastInputTokens = %d, want %d", l.lastInputTokens, 6000-int64(wantSaved))
	}
	if l.estimate() <= l.budget() {
		t.Fatalf("expected calibrated estimate %d to remain > budget %d after partial prune", l.estimate(), l.budget())
	}

	// compact() still zeroes lastInputTokens and lastMsgCount.
	if err := l.compact(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if l.lastInputTokens != 0 || l.lastMsgCount != 0 {
		t.Fatalf("expected calibration reset after compact, got input=%d count=%d", l.lastInputTokens, l.lastMsgCount)
	}

	// Subtraction clamps at 0 when savedBeforeCalib exceeds lastInputTokens.
	msgs2 := []runtime.Message{{Role: runtime.RoleUser, Content: "inspect"}}
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("r%d", i)
		msgs2 = append(msgs2,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "read", Arguments: fmt.Sprintf(`{"path":"f%d.go"}`, i)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "read", Content: big},
		)
	}
	l2 := &loop{
		r:               New(Options{ContextWindow: 6000}),
		st:              &state{Messages: msgs2},
		lastInputTokens: 100,
		lastMsgCount:    len(msgs2),
	}
	if pruned := l2.pruneToolResults(1); pruned != 1 {
		t.Fatalf("pruneToolResults (clamp) = %d, want 1", pruned)
	}
	if l2.lastInputTokens != 0 {
		t.Fatalf("expected clamped lastInputTokens = 0, got %d", l2.lastInputTokens)
	}

	// End-to-end: loop.run() proceeds to Tier-2 compaction after partial prune
	// when calibrated usage remains over budget despite low runes/4 heuristic.
	var runs atomic.Int32
	ts := ledgered(t, tool("read", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
		return big, nil
	}))
	client := &usageScriptedClient{window: 6000, steps: []func(llm.Request) (llm.Response, error){
		func(llm.Request) (llm.Response, error) {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r1", Name: "read", Arguments: `{"path":"1.go"}`}}, Usage: assistant.Usage{InputTokens: 800, Completeness: assistant.UsageComplete}}, nil
		},
		func(llm.Request) (llm.Response, error) {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r2", Name: "read", Arguments: `{"path":"2.go"}`}}, Usage: assistant.Usage{InputTokens: 1600, Completeness: assistant.UsageComplete}}, nil
		},
		func(llm.Request) (llm.Response, error) {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r3", Name: "read", Arguments: `{"path":"3.go"}`}}, Usage: assistant.Usage{InputTokens: 2400, Completeness: assistant.UsageComplete}}, nil
		},
		func(llm.Request) (llm.Response, error) {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r4", Name: "read", Arguments: `{"path":"4.go"}`}}, Usage: assistant.Usage{InputTokens: 3200, Completeness: assistant.UsageComplete}}, nil
		},
		func(llm.Request) (llm.Response, error) {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "r5", Name: "read", Arguments: `{"path":"5.go"}`}}, Usage: assistant.Usage{InputTokens: 6000, Completeness: assistant.UsageComplete}}, nil
		},
		func(req llm.Request) (llm.Response, error) {
			if len(req.Tools) != 0 || len(req.Messages) == 0 || req.Messages[len(req.Messages)-1].Content != runtime.CompactionPrompt {
				return llm.Response{}, fmt.Errorf("expected Tier-2 compaction after partial calibrated prune, got tools=%d len=%d", len(req.Tools), len(req.Messages))
			}
			if !strings.HasPrefix(req.Messages[2].Content, prunedToolOutputPrefix) {
				return llm.Response{}, fmt.Errorf("expected r1 pruned before Tier-2 compaction, got len=%d", len(req.Messages[2].Content))
			}
			return llm.Response{Content: "compacted after partial prune"}, nil
		},
		func(llm.Request) (llm.Response, error) {
			return llm.Response{Content: "done after tier2"}, nil
		},
	}}
	rt := New(Options{NewClient: func([]resolve.Settings) (Client, error) { return client, nil }})
	s := &sink{}
	out, err := rt.Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "done after tier2" {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if len(s.compacted) != 1 {
		t.Fatalf("expected 1 compaction after partial calibrated prune, got %d", len(s.compacted))
	}
}

func TestRepeatedIdenticalWriteDoesNotResetCompactionCounter(t *testing.T) {
	var writeRuns atomic.Int32
	largeOutput := strings.Repeat("status-unchanged ", 120)
	ts := ledgered(t,
		tool("exec", assistant.ToolWrite, tools.ApprovalNever, &writeRuns, func(raw json.RawMessage) (string, error) {
			if strings.Contains(string(raw), `"changed"`) {
				return "changed: " + largeOutput, nil
			}
			return largeOutput, nil
		}),
	)

	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		// First exec("{}") is novel -> compaction #1 resets counter to 0.
		calls(runtime.ToolCall{ID: "w1", Name: "exec", Arguments: `{"cmd":"status"}`}),
		compactStep("s1"),
		// Identical exec + identical output -> does NOT reset counter (count=1).
		calls(runtime.ToolCall{ID: "w2", Name: "exec", Arguments: `{"cmd":"status"}`}),
		compactStep("s2"),
		// Identical exec + identical output -> count=2 (steered).
		calls(runtime.ToolCall{ID: "w3", Name: "exec", Arguments: `{"cmd":"status"}`}),
		compactStep("s3"),
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 1 {
				return llm.Response{}, fmt.Errorf("expected steering after repeated identical write calls, got %d", got)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "w4", Name: "exec", Arguments: `{"cmd":"status"}`}}}, nil
		},
		compactStep("s4"),
		// 4th no-progress compaction trips compaction loop breaker.
		calls(runtime.ToolCall{ID: "w5", Name: "exec", Arguments: `{"cmd":"status"}`}),
		compactStep("s5"),
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != runtime.StatusCompleted || out.Final != compactionLoopNotice {
		t.Fatalf("outcome %+v, want compactionLoopNotice", out)
	}
	if last := s.messages[len(s.messages)-1]; last.StopReason != runtime.StopReasonCompactionLoop {
		t.Fatalf("expected StopReasonCompactionLoop, got %+v", last)
	}

	// Verify a write call with the same args whose output CHANGES does reset the counter.
	var callNum atomic.Int32
	ts2 := ledgered(t,
		tool("exec", assistant.ToolWrite, tools.ApprovalNever, &atomic.Int32{}, func(json.RawMessage) (string, error) {
			return fmt.Sprintf("out-%d %s", callNum.Add(1), largeOutput), nil
		}),
	)
	var steps []func(llm.Request) (llm.Response, error)
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("c%d", i)
		steps = append(steps,
			func(req llm.Request) (llm.Response, error) {
				if got := countSteeringMessages(req.Messages); got != 0 {
					return llm.Response{}, fmt.Errorf("unexpected steering when write output changed")
				}
				return llm.Response{ToolCalls: []runtime.ToolCall{{ID: id, Name: "exec", Arguments: `{"cmd":"status"}`}}}, nil
			},
			compactStep("sum"),
		)
	}
	steps = append(steps, say("output changed each time"))
	out2, err := newRuntime(&scripted{window: 400, steps: steps}).Start(context.Background(), turn, input(ts2), &sink{})
	if err != nil || out2.Final != "output changed each time" {
		t.Fatalf("changing write output outcome %+v err=%v", out2, err)
	}
}

func TestCompactionFiltersAllSyntheticUserMessages(t *testing.T) {
	msgs := []runtime.Message{
		{Role: runtime.RoleUser, Content: "real user task"},
		{Role: runtime.RoleAssistant, Content: "part 1"},
		{Role: runtime.RoleUser, Content: outputContinuationPrompt},
		{Role: runtime.RoleAssistant, Content: "part 2"},
		{Role: runtime.RoleUser, Content: toolErrorSteeringPrefix + " failed 2 times for \"read\"."},
		{Role: runtime.RoleUser, Content: compactionSteeringNotice},
		{Role: runtime.RoleUser, Content: compactionReadOnlySteeringNotice},
		{Role: runtime.RoleUser, Content: "   \t\n  "},
	}
	retained := recentUserMessages(msgs, 1000)
	if !slices.Equal(retained, []string{"real user task"}) {
		t.Fatalf("recentUserMessages = %q, want [real user task]", retained)
	}
	if got := latestUser(msgs); got != "real user task" {
		t.Fatalf("latestUser = %q, want real user task", got)
	}

	// Trailing whitespace-only user message must not fail compact()'s keeps(replacement, latest) check.
	l := &loop{
		in:     runtime.Input{System: []string{"you help"}},
		st:     &state{Messages: msgs},
		r:      New(Options{ContextWindow: 2000}),
		client: &scripted{window: 2000, steps: []func(llm.Request) (llm.Response, error){compactStep("summary")}},
		sink:   &sink{},
	}
	if err := l.compact(context.Background(), false); err != nil {
		t.Fatalf("compact failed with trailing whitespace-only user message: %v", err)
	}
	if !keeps(l.st.Messages, "real user task") {
		t.Fatalf("expected real user task preserved: %+v", l.st.Messages)
	}
}

func TestCompactBudgetsPendingToolErrorSteer(t *testing.T) {
	pendingSteer := toolErrorSteeringPrefix + " " + strings.Repeat("try a different approach ", 12) // ~75 tokens + 8 = ~83 tokens

	t.Run("subtracts PendingToolErrorSteer from room", func(t *testing.T) {
		// Window=400 => budget=300. fixed ("you help")=2, SummaryPrefix (~96), summary("sum")=1 => baseRoom ~201.
		// older (~105 tokens) + latest (~61 tokens) would BOTH fit in baseRoom (~166 <= 201),
		// but with pendingSteer (~83 tokens) subtracted, room ~118 only fits latest.
		older := strings.Repeat("oldmsg ", 55)  // ~97 tokens + 8 = 105
		latest := strings.Repeat("curmsg ", 30) // ~53 tokens + 8 = 61
		msgs := []runtime.Message{
			{Role: runtime.RoleUser, Content: older},
			{Role: runtime.RoleAssistant, Content: "ack"},
			{Role: runtime.RoleUser, Content: latest},
			{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "t1", Name: "read", Arguments: "{}"}}},
			{Role: runtime.RoleTool, ToolCallID: "t1", Name: "read", Content: strings.Repeat("x", 240)},
		}
		l := &loop{
			in:     runtime.Input{System: []string{"you help"}},
			st:     &state{Messages: msgs, PendingToolErrorSteer: pendingSteer},
			r:      New(Options{ContextWindow: 400}),
			client: &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){compactStep("sum")}},
			sink:   &sink{},
		}
		if err := l.compact(context.Background(), true); err != nil {
			t.Fatalf("compact: %v", err)
		}
		if !keeps(l.st.Messages, latest) {
			t.Fatalf("expected latest user message kept")
		}
		if keeps(l.st.Messages, older) {
			t.Fatalf("expected older user message dropped when PendingToolErrorSteer reduces room")
		}
		if got := l.st.Messages[len(l.st.Messages)-1].Content; got != pendingSteer {
			t.Fatalf("expected PendingToolErrorSteer appended last, got %q", got)
		}
		if est, b := l.estimate(), l.budget(); est > b {
			t.Fatalf("post-compaction estimate %d exceeded budget %d", est, b)
		}
	})

	t.Run("subtracts PendingToolErrorSteer from tail remaining", func(t *testing.T) {
		// Window=800 => budget=600, 10% tail cap=60. baseRoom ~501.
		// latest (~378 tokens) leaves ~115 tokens without steer (enough for ~51-token tail),
		// but with pendingSteer (~103 tokens) remaining drops to ~12, forcing tail omission.
		longSteer := toolErrorSteeringPrefix + " " + strings.Repeat("switch tool strategy now ", 14)
		latest := strings.Repeat("task ", 296) // 370 tokens + 8 = 378
		makeMsgs := func() []runtime.Message {
			return []runtime.Message{
				{Role: runtime.RoleUser, Content: latest},
				{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "t1", Name: "read", Arguments: "{}"}}},
				{Role: runtime.RoleTool, ToolCallID: "t1", Name: "read", Content: strings.Repeat("x", 100)},
			}
		}
		hasToolMsg := func(ms []runtime.Message) bool {
			for _, m := range ms {
				if m.Role == runtime.RoleTool {
					return true
				}
			}
			return false
		}

		// Control: without PendingToolErrorSteer, the tail fits and is kept.
		ctrl := &loop{
			in:     runtime.Input{System: []string{"you help"}},
			st:     &state{Messages: makeMsgs()},
			r:      New(Options{ContextWindow: 800}),
			client: &scripted{window: 800, steps: []func(llm.Request) (llm.Response, error){compactStep("sum")}},
			sink:   &sink{},
		}
		if err := ctrl.compact(context.Background(), true); err != nil {
			t.Fatalf("control compact: %v", err)
		}
		if !hasToolMsg(ctrl.st.Messages) {
			t.Fatalf("expected control compact without PendingToolErrorSteer to retain tool tail")
		}

		// With PendingToolErrorSteer, remaining shrinks below tail size so tail is omitted and total stays within budget.
		steered := &loop{
			in:     runtime.Input{System: []string{"you help"}},
			st:     &state{Messages: makeMsgs(), PendingToolErrorSteer: longSteer},
			r:      New(Options{ContextWindow: 800}),
			client: &scripted{window: 800, steps: []func(llm.Request) (llm.Response, error){compactStep("sum")}},
			sink:   &sink{},
		}
		if err := steered.compact(context.Background(), true); err != nil {
			t.Fatalf("steered compact: %v", err)
		}
		if hasToolMsg(steered.st.Messages) {
			t.Fatalf("expected tool tail omitted when PendingToolErrorSteer consumes remaining budget")
		}
		if est, b := steered.estimate(), steered.budget(); est > b {
			t.Fatalf("steered post-compaction estimate %d exceeded budget %d", est, b)
		}
	})

	t.Run("preserves latest user message via baseRoom fallback when PendingToolErrorSteer is large", func(t *testing.T) {
		// latest (~135 tokens) fits in baseRoom (~201) but not in baseRoom - pendingSteer (~118).
		bigLatest := strings.Repeat("task ", 108) // ~135 tokens
		msgs := []runtime.Message{
			{Role: runtime.RoleUser, Content: bigLatest},
			{Role: runtime.RoleAssistant, Content: "working"},
		}
		l := &loop{
			in:     runtime.Input{System: []string{"you help"}},
			st:     &state{Messages: msgs, PendingToolErrorSteer: pendingSteer},
			r:      New(Options{ContextWindow: 400}),
			client: &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){compactStep("sum")}},
			sink:   &sink{},
		}
		if err := l.compact(context.Background(), true); err != nil {
			t.Fatalf("compact failed when latest fits in baseRoom: %v", err)
		}
		if !keeps(l.st.Messages, bigLatest) {
			t.Fatalf("latest user message dropped despite baseRoom fallback")
		}
	})
}

func TestTightBudgetCompactionShrinksOrOmitsLedgerToKeepLatestUser(t *testing.T) {
	// Window=400 => budget=300 tokens. Reserve room for fixed + summaryPrefix (~96) + summary (~10) + large latestUser (~150),
	// leaving ~30 tokens (~120 bytes) — far smaller than a full 3200-byte ledger!
	bigUserPrompt := strings.Repeat("important-task ", 40) // 600 chars = 150 tokens
	msgs := []runtime.Message{{Role: runtime.RoleUser, Content: bigUserPrompt}}
	// Populate enough tool calls to produce a > 2500-byte ledger if uncapped.
	for i := 1; i <= 20; i++ {
		id := fmt.Sprintf("w%d", i)
		path := fmt.Sprintf("pkg/service/module_%02d/%s.go", i, strings.Repeat("segment_", 8))
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "write_file", Arguments: fmt.Sprintf(`{"path":%q}`, path)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "write_file", Content: fmt.Sprintf("ok toolout-spill_%02d", i)},
		)
	}

	s := &sink{}
	l := &loop{
		in:     runtime.Input{System: []string{"you help"}},
		st:     &state{Messages: msgs},
		r:      New(Options{ContextWindow: 400}),
		client: &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){compactStep("concise summary")}},
		sink:   s,
	}

	if err := l.compact(context.Background(), false); err != nil {
		t.Fatalf("compact failed under tight budget with large ledger: %v", err)
	}
	if !keeps(l.st.Messages, bigUserPrompt) {
		t.Fatalf("latest user message dropped: %+v", l.st.Messages)
	}
	if len(s.compacted) != 1 || len(s.retained) != 1 || !slices.Contains(s.retained[0], bigUserPrompt) {
		t.Fatalf("unexpected compaction record: compacted=%q retained=%q", s.compacted, s.retained)
	}
}

func TestNovelDifferentWriteClearsSeenWrites(t *testing.T) {
	var runs atomic.Int32
	large := strings.Repeat("fmt-output ", 140)
	ts := ledgered(t,
		tool("format", assistant.ToolWrite, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
			return large, nil
		}),
		tool("edit_file", assistant.ToolWrite, tools.ApprovalNever, &runs, func(raw json.RawMessage) (string, error) {
			return "edited " + string(raw) + " " + large, nil
		}),
	)

	// Re-running format after a different novel write (edit_file) must count as forward progress
	// and keep NoProgressCompactions at 0 across > compactionStopThreshold compactions.
	model := &scripted{window: 400, steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "f1", Name: "format", Arguments: `{}`}),
		compactStep("s1"),
		calls(runtime.ToolCall{ID: "e1", Name: "edit_file", Arguments: `{"n":1}`}),
		compactStep("s2"),
		calls(runtime.ToolCall{ID: "f2", Name: "format", Arguments: `{}`}),
		compactStep("s3"),
		calls(runtime.ToolCall{ID: "e2", Name: "edit_file", Arguments: `{"n":2}`}),
		compactStep("s4"),
		calls(runtime.ToolCall{ID: "f3", Name: "format", Arguments: `{}`}),
		compactStep("s5"),
		func(req llm.Request) (llm.Response, error) {
			if got := countSteeringMessages(req.Messages); got != 0 {
				return llm.Response{}, fmt.Errorf("unexpected compaction steering after alternating novel writes: %d", got)
			}
			return llm.Response{Content: "all novel writes progressed"}, nil
		},
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "all novel writes progressed" {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
}
