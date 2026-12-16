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

package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestRunSubagentsPreservesRootOnStartAndResume(t *testing.T) {
	for _, session := range []string{"", "thread-existing"} {
		t.Run("session="+session, func(t *testing.T) {
			binary := fakeCodexBinary(t, "subagents")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var events []harness.Event
			result, err := New(Config{Binary: binary, Home: t.TempDir()}).Run(ctx, harness.Launch{
				Workdir: t.TempDir(), Instructions: "delegate", SessionID: session, Credential: testCredential(),
			}, func(e harness.Event) error { events = append(events, e); return nil })
			root := firstNonEmpty(session, "thread-1")
			if err != nil || result.Phase != "completed" || result.SessionID != root {
				t.Fatalf("Run = %+v, %v", result, err)
			}
			var messages []string
			childProgress, completions := 0, 0
			for _, e := range events {
				if e.SessionID != root {
					t.Fatalf("foreign runner event: %+v", e)
				}
				if e.Type == "message" {
					messages = append(messages, e.Message)
				}
				if e.Type == "subagent_progress" {
					childProgress++
					if e.TurnID != "turn-1" {
						t.Fatalf("child overwrote parent turn: %+v", e)
					}
				}
				if e.Type == "turn_completed" {
					completions++
					if e.TurnID != "turn-1" {
						t.Fatalf("foreign completion: %+v", e)
					}
				}
			}
			if strings.Join(messages, ",") != "parent final" || childProgress < 5 || completions != 1 {
				t.Fatalf("messages=%v child progress=%d completions=%d", messages, childProgress, completions)
			}
		})
	}
}

func TestRunChildApprovalUsesChildCoordinates(t *testing.T) {
	decisionFile := filepath.Join(t.TempDir(), "decision")
	binary := fakeCodexBinaryWithDecisionFile(t, "subagents-approval", decisionFile)
	asker := &testPermissionAsker{requests: make(chan harness.PermissionRequest, 1), verdicts: make(chan harness.PermissionVerdict, 1)}
	asker.verdicts <- harness.PermissionVerdict{Allow: true}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := New(Config{Binary: binary, Home: t.TempDir()}).Run(ctx, harness.Launch{
		AttemptID: "attempt", Workdir: t.TempDir(), Instructions: "delegate", Credential: testCredential(), Permissions: asker,
	}, nil)
	if err != nil || result.Phase != "completed" || result.SessionID != "thread-1" {
		t.Fatalf("Run = %+v, %v", result, err)
	}
	select {
	case request := <-asker.requests:
		if request.ID != stablePermissionID("attempt", "item/commandExecution/requestApproval", "child", "child-turn", "child-command", "") {
			t.Fatalf("child request = %+v", request)
		}
		if !strings.Contains(request.Input, `"threadId":"child"`) {
			t.Fatalf("child identity lost: %s", request.Input)
		}
	default:
		t.Fatal("child approval did not reach permission broker")
	}
	decision, err := os.ReadFile(decisionFile)
	if err != nil || string(decision) != "accept" {
		t.Fatalf("decision=%q, %v", decision, err)
	}
}

func threadMessage(method, payload string) wireMessage {
	return wireMessage{Method: method, Params: json.RawMessage(payload)}
}

func TestThreadRoutingValidatesAncestryAndIsolatesControls(t *testing.T) {
	var events []harness.Event
	var output bytes.Buffer
	asker := &permissionAskerSpy{}
	s := runState{sessionID: "root", turnID: "root-turn", permissions: asker, conn: &rpcConn{stdin: &output}, emit: func(e harness.Event) error { events = append(events, e); return nil }}
	for _, msg := range []wireMessage{
		threadMessage("thread/started", `{"thread":{"id":"grandchild","parentThreadId":"child"}}`),
		threadMessage("turn/completed", `{"threadId":"grandchild","turn":{"id":"early","status":"completed"}}`),
		threadMessage("thread/started", `{"thread":{"id":"child","source":{"subagent":{"thread_spawn":{"parent_thread_id":"root"}}}}}`),
		threadMessage("turn/started", `{"threadId":"grandchild","turn":{"id":"child-turn"}}`),
		threadMessage("error", `{"threadId":"grandchild","turnId":"child-turn","error":{"message":"authentication required","accessToken":"secret-value"}}`),
		threadMessage("item/completed", `{"threadId":"grandchild","turnId":"child-turn","item":{"type":"requestUserInput"}}`),
	} {
		if err := s.handle(msg); err != nil {
			t.Fatal(err)
		}
	}
	if !s.isChild("grandchild") || s.done || s.turnID != "root-turn" || s.phase != "" {
		t.Fatalf("parent state changed: %+v", s)
	}
	for _, e := range events {
		if e.Type != "subagent_progress" || e.Clarification != nil || strings.Contains(string(e.Data), "secret-value") {
			t.Fatalf("unsafe child event: %+v", e)
		}
	}
	// Unknown, stale, unsupported and child-question RPCs must be answered,
	// without approving anything or parking/failing the root.
	requests := []wireMessage{
		threadMessage("item/commandExecution/requestApproval", `{"threadId":"unknown","turnId":"x","itemId":"i"}`),
		threadMessage("item/commandExecution/requestApproval", `{"threadId":"grandchild","turnId":"stale-turn","itemId":"i"}`),
		threadMessage("item/permissions/requestApproval", `{"threadId":"grandchild","turnId":"child-turn","itemId":"i"}`),
		threadMessage("item/tool/requestUserInput", `{"threadId":"grandchild","turnId":"child-turn","itemId":"i","questions":[]}`),
	}
	for i, msg := range requests {
		msg.ID = json.RawMessage(fmt.Sprint(i + 1))
		if err := s.handle(msg); err != nil {
			t.Fatal(err)
		}
	}
	if asker.calls != 0 || s.done || s.turnID != "root-turn" {
		t.Fatalf("child control escaped: calls=%d state=%+v", asker.calls, s)
	}
	lines := bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n"))
	if len(lines) != len(requests) {
		t.Fatalf("responses=%s", output.Bytes())
	}
	for i, line := range lines {
		var response struct {
			ID     int `json:"id"`
			Result struct {
				Decision string `json:"decision"`
			} `json:"result"`
			Error *rpcError `json:"error"`
		}
		if err := json.Unmarshal(line, &response); err != nil {
			t.Fatal(err)
		}
		if response.ID != i+1 || (response.Result.Decision != "decline" && response.Error == nil) {
			t.Fatalf("unsafe response: %s", line)
		}
	}
}

func TestThreadRoutingCannotAdoptUnsolicitedRoot(t *testing.T) {
	s := runState{}
	if err := s.handle(threadMessage("thread/started", `{"thread":{"id":"foreign"}}`)); err != nil {
		t.Fatal(err)
	}
	if s.sessionID != "" {
		t.Fatalf("unsolicited root adopted: %q", s.sessionID)
	}
}

func TestThreadRoutingBoundsAncestryAndRejectsCycles(t *testing.T) {
	s := runState{sessionID: "root"}
	for i := 0; i < maxChildThreads+10; i++ {
		msg := threadMessage("thread/started", fmt.Sprintf(`{"thread":{"id":"child-%d","parentThreadId":"child-%d"}}`, i, (i+1)%maxChildThreads))
		if err := s.handle(msg); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.children) != maxChildThreads || s.isChild("child-0") {
		t.Fatalf("unbounded or cyclic ancestry: %d", len(s.children))
	}
}

func TestChildProgressEmitFailureStopsRun(t *testing.T) {
	failure := errors.New("output limit")
	s := runState{sessionID: "root", emit: func(harness.Event) error { return failure }}
	err := s.handle(threadMessage("thread/started", `{"thread":{"id":"child","parentThreadId":"root"}}`))
	if !errors.Is(err, failure) {
		t.Fatalf("emit failure=%v", err)
	}
}

func TestThreadAncestryHandlesSourceUnionAndRejectsReparenting(t *testing.T) {
	for _, source := range []string{`"appServer"`, `{"subAgent":"review"}`, `{"subAgent":"compact"}`, `null`} {
		t.Run(source, func(t *testing.T) {
			s := runState{sessionID: "root"}
			msg := threadMessage("thread/started", fmt.Sprintf(`{"thread":{"id":"child","parentThreadId":"root","source":%s}}`, source))
			if err := s.handle(msg); err != nil {
				t.Fatal(err)
			}
			if !s.isChild("child") {
				t.Fatalf("source union invalidated explicit parent: %s", source)
			}
			if err := s.handle(threadMessage("thread/started", `{"thread":{"id":"child","parentThreadId":"unrelated"}}`)); err != nil {
				t.Fatal(err)
			}
			if !s.isChild("child") {
				t.Fatal("known child was reparented")
			}
		})
	}
	s := runState{sessionID: "root"}
	if err := s.handle(threadMessage("thread/started", `{"thread":{"id":"conflict","parentThreadId":"root","source":{"subAgent":{"thread_spawn":{"parent_thread_id":"unrelated"}}}}}`)); err != nil {
		t.Fatal(err)
	}
	if s.isChild("conflict") {
		t.Fatal("conflicting ancestry accepted")
	}
}

func TestChildApprovalRequiresAnActiveTurn(t *testing.T) {
	var output bytes.Buffer
	asker := &permissionAskerSpy{}
	s := runState{sessionID: "root", turnID: "parent-turn", permissions: asker, conn: &rpcConn{stdin: &output}}
	for _, msg := range []wireMessage{
		threadMessage("thread/started", `{"thread":{"id":"child","parentThreadId":"root"}}`),
		threadMessage("turn/started", `{"threadId":"child","turn":{"id":"current-turn"}}`),
		threadMessage("turn/completed", `{"threadId":"child","turn":{"id":"old-turn","status":"completed"}}`),
	} {
		if err := s.handle(msg); err != nil {
			t.Fatal(err)
		}
	}
	approval := threadMessage("item/commandExecution/requestApproval", `{"threadId":"child","turnId":"current-turn","itemId":"command"}`)
	approval.ID = json.RawMessage(`1`)
	if err := s.handle(approval); err != nil {
		t.Fatal(err)
	}
	if asker.calls != 1 || !strings.Contains(output.String(), `"accept"`) {
		t.Fatalf("valid child approval rejected: %s", output.String())
	}
	if err := s.handle(threadMessage("turn/completed", `{"threadId":"child","turn":{"id":"current-turn","status":"completed"}}`)); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := s.handle(approval); err != nil {
		t.Fatal(err)
	}
	if asker.calls != 1 || !strings.Contains(output.String(), `"decline"`) {
		t.Fatalf("completed child turn approved: %s", output.String())
	}
	// turn/completed without turn.id must also clear active child.turnID.
	if err := s.handle(threadMessage("turn/started", `{"threadId":"child","turn":{"id":"turn-no-id"}}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.handle(threadMessage("turn/completed", `{"threadId":"child","turn":{"status":"completed"}}`)); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	approval2 := threadMessage("item/commandExecution/requestApproval", `{"threadId":"child","turnId":"turn-no-id","itemId":"command"}`)
	approval2.ID = json.RawMessage(`2`)
	if err := s.handle(approval2); err != nil {
		t.Fatal(err)
	}
	if asker.calls != 1 || !strings.Contains(output.String(), `"decline"`) {
		t.Fatalf("turn completed without turn.id left child.turnID active: %s", output.String())
	}
}

func TestThreadRoutingEmitsNormalizedSubagentEvents(t *testing.T) {
	var events []harness.Event
	s := runState{
		sessionID: "root",
		turnID:    "root-turn",
		emit:      func(e harness.Event) error { events = append(events, e); return nil },
	}
	msgs := []wireMessage{
		threadMessage("thread/started", `{"thread":{"id":"child","parentThreadId":"root","source":{"subAgent":{"thread_spawn":{"parent_thread_id":"root","agent_nickname":"Explorer","agent_role":"explorer"}}}}}`),
		threadMessage("turn/started", `{"threadId":"child","turn":{"id":"c-turn","input":[{"type":"text","text":"Find callers"}]}}`),
		threadMessage("item/started", `{"threadId":"child","turnId":"c-turn","item":{"id":"cmd-1","type":"commandExecution","command":"rg foo","status":"inProgress"}}`),
		threadMessage("item/completed", `{"threadId":"child","turnId":"c-turn","item":{"id":"cmd-1","type":"commandExecution","command":"rg foo","status":"completed","aggregatedOutput":"bar.go:1","exitCode":0,"durationMs":42}}`),
		threadMessage("item/completed", `{"threadId":"child","turnId":"c-turn","item":{"id":"msg-1","type":"agentMessage","phase":"final_answer","text":"Found in bar.go"}}`),
		threadMessage("thread/started", `{"thread":{"id":"grand","parentThreadId":"child","name":"Verifier"}}`),
		threadMessage("turn/completed", `{"threadId":"child","turn":{"id":"c-turn","status":"completed","durationMs":120}}`),
	}
	for _, msg := range msgs {
		if err := s.handle(msg); err != nil {
			t.Fatal(err)
		}
	}
	var parsed []harness.SubagentEvent
	for _, e := range events {
		if e.Type != "subagent_progress" {
			continue
		}
		var sub harness.SubagentEvent
		if err := json.Unmarshal(e.Data, &sub); err != nil {
			t.Fatalf("unmarshal SubagentEvent: %v", err)
		}
		parsed = append(parsed, sub)
	}
	if len(parsed) != len(msgs) {
		t.Fatalf("parsed=%d want %d", len(parsed), len(msgs))
	}
	if parsed[0].Action != harness.SubagentActionStarted || parsed[0].Role != "Explorer" || parsed[0].AgentType != "explorer" {
		t.Fatalf("started = %+v", parsed[0])
	}
	if parsed[1].Prompt != "Find callers" {
		t.Fatalf("turn/started prompt = %+v", parsed[1])
	}
	if parsed[3].Action != harness.SubagentActionTool || parsed[3].Tool == nil || parsed[3].Tool.Result != "bar.go:1" || parsed[3].Tool.DurationMS != 42 {
		t.Fatalf("tool completed = %+v", parsed[3])
	}
	if parsed[4].Action != harness.SubagentActionMessage || parsed[4].Phase != "final" || parsed[4].Text != "Found in bar.go" {
		t.Fatalf("message = %+v", parsed[4])
	}
	if parsed[5].SubagentID != "grand" || parsed[5].ParentSubagentID != "child" || parsed[5].Role != "Verifier" {
		t.Fatalf("grandchild = %+v", parsed[5])
	}
	if parsed[6].Action != harness.SubagentActionCompleted || parsed[6].Text != "Found in bar.go" || parsed[6].DurationMS != 120 {
		t.Fatalf("completed = %+v", parsed[6])
	}
}

func TestThreadRoutingFixes(t *testing.T) {
	t.Run("auth words in outputDelta do not fail and noop deltas are suppressed", func(t *testing.T) {
		var events []harness.Event
		s := runState{
			sessionID: "root",
			turnID:    "root-turn",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		msgs := []wireMessage{
			threadMessage("thread/started", `{"thread":{"id":"child","parentThreadId":"root","name":"Worker"}}`),
			threadMessage("turn/started", `{"threadId":"child","turn":{"id":"t1","input":[]}}`),
			threadMessage("item/commandExecution/outputDelta", `{"threadId":"child","delta":"author login auth credential check"}`),
			threadMessage("error", `{"threadId":"child","willRetry":true,"message":"transient auth retry"}`),
			threadMessage("item/completed", `{"threadId":"child","item":{"id":"mcp-1","type":"mcpToolCall","name":"lookup","status":"completed","result":{"content":[{"type":"text","text":"ok"}]}}}`),
			threadMessage("turn/completed", `{"threadId":"child","turn":{"id":"t1","status":"completed"}}`),
		}
		for _, msg := range msgs {
			if err := s.handle(msg); err != nil {
				t.Fatal(err)
			}
		}
		var actions []string
		var sawMCP bool
		for _, e := range events {
			if e.Type != "subagent_progress" {
				continue
			}
			var sub harness.SubagentEvent
			if err := json.Unmarshal(e.Data, &sub); err != nil {
				t.Fatal(err)
			}
			actions = append(actions, sub.Action)
			if sub.Action == harness.SubagentActionFailed {
				t.Fatalf("unexpected failed event: %+v", sub)
			}
			if sub.Action == harness.SubagentActionTool && sub.Tool != nil && sub.Tool.ID == "mcp-1" && strings.Contains(sub.Tool.Result, "ok") {
				sawMCP = true
			}
		}
		if !sawMCP {
			t.Fatal("expected mcpToolCall with object result to decode cleanly")
		}
		if strings.Join(actions, ",") != "started,tool,completed" {
			t.Fatalf("actions = %v, want started,tool,completed", actions)
		}
	})

	t.Run("multi-turn child resets message state and itemId change resets buffer", func(t *testing.T) {
		var events []harness.Event
		s := runState{
			sessionID: "root",
			turnID:    "root-turn",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		msgs := []wireMessage{
			threadMessage("thread/started", `{"thread":{"id":"child","parentThreadId":"root","name":"Worker"}}`),
			threadMessage("turn/started", `{"threadId":"child","turn":{"id":"t1","input":[{"type":"text","text":"Turn 1"}]}}`),
			threadMessage("item/agentMessage/delta", `{"threadId":"child","itemId":"m1","delta":"Part 1"}`),
			threadMessage("item/agentMessage/delta", `{"threadId":"child","itemId":"m2","delta":"Part 2"}`),
			threadMessage("turn/completed", `{"threadId":"child","turn":{"id":"t1","status":"completed"}}`),
			threadMessage("turn/started", `{"threadId":"child","turn":{"id":"t2","input":[{"type":"text","text":"Turn 2"}]}}`),
			threadMessage("turn/completed", `{"threadId":"child","turn":{"id":"t2","status":"completed"}}`),
		}
		for _, msg := range msgs {
			if err := s.handle(msg); err != nil {
				t.Fatal(err)
			}
		}
		var parsed []harness.SubagentEvent
		for _, e := range events {
			var sub harness.SubagentEvent
			if err := json.Unmarshal(e.Data, &sub); err != nil {
				t.Fatal(err)
			}
			parsed = append(parsed, sub)
		}
		if parsed[3].MessageID != "m2" || parsed[3].Text != "Part 2" {
			t.Fatalf("itemId switch did not reset buffer: %+v", parsed[3])
		}
		if parsed[4].Action != harness.SubagentActionCompleted || parsed[4].Text != "Part 2" {
			t.Fatalf("turn 1 completion = %+v", parsed[4])
		}
		if parsed[5].Action != harness.SubagentActionStarted || parsed[5].Prompt != "Turn 2" {
			t.Fatalf("turn 2 reopen = %+v", parsed[5])
		}
		if parsed[6].Action != harness.SubagentActionCompleted || parsed[6].Text != "" {
			t.Fatalf("turn 2 should not inherit stale turn 1 lastMsg: %+v", parsed[6])
		}
	})

	t.Run("oversized SubagentEvent preserves envelope below maxEventData", func(t *testing.T) {
		var events []harness.Event
		s := runState{
			sessionID: "root",
			turnID:    "root-turn",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		huge := strings.Repeat(`"`, maxEventData) // expands 2x under JSON escaping
		if err := s.emitSubagent(harness.SubagentEvent{
			Action:     harness.SubagentActionStarted,
			SubagentID: "sub-huge",
			Role:       strings.Repeat("R", 1000),
			Prompt:     huge,
		}); err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || len(events[0].Data) > maxEventData {
			t.Fatalf("event len = %d (> %d)", len(events[0].Data), maxEventData)
		}
		var decoded harness.SubagentEvent
		if err := json.Unmarshal(events[0].Data, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.Type != harness.SubagentEventType || decoded.Action != harness.SubagentActionStarted || decoded.SubagentID != "sub-huge" {
			t.Fatalf("envelope corrupted: %+v", decoded)
		}
	})

	t.Run("ignores stale turn/completed, prefers newer msgBuf over lastMsg, and fits 4 escaping fields", func(t *testing.T) {
		var events []harness.Event
		s := runState{
			sessionID: "root",
			turnID:    "root-turn",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		msgs := []wireMessage{
			threadMessage("thread/started", `{"thread":{"id":"child","parentThreadId":"root","name":"Worker"}}`),
			threadMessage("turn/started", `{"threadId":"child","turn":{"id":"t2","input":[]}}`),
			// Stale turn/completed for an older turnId must not settle active t2.
			threadMessage("turn/completed", `{"threadId":"child","turn":{"id":"t1","status":"completed"}}`),
			// Earlier completed message sets lastMsg, then newer delta streams into msgBuf before t2 completes.
			threadMessage("item/completed", `{"threadId":"child","item":{"id":"m1","type":"agentMessage","phase":"commentary","text":"Older message"}}`),
			threadMessage("item/agentMessage/delta", `{"threadId":"child","itemId":"m2","delta":"Newer streamed answer"}`),
			threadMessage("turn/completed", `{"threadId":"child","turn":{"id":"t2","status":"completed"}}`),
		}
		for _, msg := range msgs {
			if err := s.handle(msg); err != nil {
				t.Fatal(err)
			}
		}
		var completed []harness.SubagentEvent
		for _, e := range events {
			var sub harness.SubagentEvent
			if err := json.Unmarshal(e.Data, &sub); err != nil {
				t.Fatal(err)
			}
			if sub.Action == harness.SubagentActionCompleted {
				completed = append(completed, sub)
			}
		}
		if len(completed) != 1 || completed[0].Text != "Newer streamed answer" {
			t.Fatalf("completed = %+v", completed)
		}

		// 4 fields each filled with 300 KiB of '<' (6x JSON expansion) must still fit <= maxEventData.
		hugeLT := strings.Repeat("<", 300<<10)
		data, err := harness.MarshalSubagentEvent(harness.SubagentEvent{
			Action:     harness.SubagentActionTool,
			SubagentID: "sub-4x",
			Prompt:     hugeLT,
			Text:       hugeLT,
			Tool: &harness.SubagentToolEvent{
				ID:     "t1",
				Name:   "bash",
				Args:   hugeLT,
				Result: hugeLT,
			},
		}, maxEventData)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) > maxEventData {
			t.Fatalf("MarshalSubagentEvent len = %d > %d", len(data), maxEventData)
		}
	})

	t.Run("throttles rapid message deltas and flushes full text on tool boundary", func(t *testing.T) {
		var events []harness.Event
		s := runState{
			sessionID: "root",
			turnID:    "root-turn",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		if err := s.handle(threadMessage("thread/started", `{"thread":{"id":"child","parentThreadId":"root","name":"Worker"}}`)); err != nil {
			t.Fatal(err)
		}
		for i := range 50 {
			params, _ := json.Marshal(map[string]any{
				"threadId": "child",
				"itemId":   "m-burst",
				"delta":    fmt.Sprintf("w%d ", i),
			})
			if err := s.handle(wireMessage{Method: "item/agentMessage/delta", Params: params}); err != nil {
				t.Fatal(err)
			}
		}
		var deltaMsgsBeforeTool int
		for _, e := range events {
			var ev harness.SubagentEvent
			if json.Unmarshal(e.Data, &ev) == nil && ev.Action == harness.SubagentActionMessage {
				deltaMsgsBeforeTool++
			}
		}
		if deltaMsgsBeforeTool != 1 {
			t.Fatalf("message events during tight delta burst = %d, want 1 (leading edge)", deltaMsgsBeforeTool)
		}
		// Tool boundary must flush accumulated text from all 50 deltas before emitting the tool step.
		if err := s.handle(threadMessage("item/started", `{"threadId":"child","item":{"id":"tc-1","type":"command_execution","command":"pwd"}}`)); err != nil {
			t.Fatal(err)
		}
		var msgTexts []string
		for _, e := range events {
			var ev harness.SubagentEvent
			if json.Unmarshal(e.Data, &ev) == nil && ev.Action == harness.SubagentActionMessage {
				msgTexts = append(msgTexts, ev.Text)
			}
		}
		if len(msgTexts) != 2 || !strings.Contains(msgTexts[1], "w49 ") {
			t.Fatalf("flushed commentary messages = %+v, want final flushed delta with w49", msgTexts)
		}
	})

	t.Run("translates v2 subAgentActivity + collabAgentToolCall and hydrates child turns via thread/read", func(t *testing.T) {
		var events []harness.Event
		rpcOutR, rpcOutW := io.Pipe()
		rpcInR, rpcInW := io.Pipe()
		defer rpcOutR.Close()
		defer rpcInW.Close()

		conn := newRPCConn(rpcOutW, rpcInR)
		// Respond to outbound thread/read RPC with rich child turns/items.
		go func() {
			dec := json.NewDecoder(rpcOutR)
			for {
				var req struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
					Params struct {
						ThreadID     string `json:"threadId"`
						IncludeTurns bool   `json:"includeTurns"`
					} `json:"params"`
				}
				if err := dec.Decode(&req); err != nil {
					return
				}
				if req.Method == "thread/read" && req.Params.ThreadID == "child-v2" && req.Params.IncludeTurns {
					resp, _ := json.Marshal(map[string]any{
						"id": req.ID,
						"result": map[string]any{
							"thread": map[string]any{
								"id":            "child-v2",
								"agentNickname": "Maxwell",
								"agentRole":     "explorer",
								"model":         "gpt-6-luna",
								"turns": []map[string]any{
									{
										"id": "ct-1",
										"items": []map[string]any{
											{
												"type": "userMessage",
												"id":   "u-1",
												"content": []map[string]any{
													{"type": "text", "text": "<environment_context><cwd>/tmp</cwd></environment_context>"},
													{"type": "text", "text": "Message Type: NEW_TASK\nPayload:\nRun pwd cleanly"},
												},
											},
											{
												"type":             "commandExecution",
												"id":               "cmd-1",
												"command":          "/usr/bin/zsh -lc pwd",
												"status":           "completed",
												"exitCode":         0,
												"durationMs":       15,
												"aggregatedOutput": "/workspace/sub\n",
											},
											{
												"type":  "agentMessage",
												"id":    "am-1",
												"phase": "final_answer",
												"text":  "The current directory is /workspace/sub.",
											},
										},
									},
								},
							},
						},
					})
					_, _ = rpcInW.Write(append(resp, '\n'))
				}
			}
		}()

		s := runState{
			sessionID: "root",
			turnID:    "root-turn",
			ctx:       context.Background(),
			conn:      conn,
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}

		// Parent receives subAgentActivity (started item/started + duplicate item/completed), collabAgentToolCall, then subAgentActivity (completed).
		msgs := []wireMessage{
			threadMessage("item/started", `{"threadId":"root","item":{"type":"subAgentActivity","id":"act-1","kind":"started","agentThreadId":"child-v2","agentPath":"/root/cwd_check","model":"gpt-6-luna","startedAtMs":1000}}`),
			threadMessage("item/completed", `{"threadId":"root","item":{"type":"subAgentActivity","id":"act-1","kind":"started","agentThreadId":"child-v2","agentPath":"/root/cwd_check","model":"gpt-6-luna","startedAtMs":1000}}`),
			threadMessage("item/completed", `{"threadId":"root","item":{"type":"collabAgentToolCall","id":"col-1","tool":"wait","status":"completed","senderThreadId":"root","receiverThreadIds":["child-v2"],"prompt":"Run pwd cleanly","agentsStates":{"child-v2":{"status":"completed"}}}}`),
			threadMessage("item/started", `{"threadId":"root","item":{"type":"subAgentActivity","id":"act-2","kind":"completed","agentThreadId":"child-v2","agentPath":"/root/cwd_check","startedAtMs":1000,"completedAtMs":2250}}`),
			threadMessage("item/completed", `{"threadId":"root","item":{"type":"subAgentActivity","id":"act-2","kind":"completed","agentThreadId":"child-v2","agentPath":"/root/cwd_check","startedAtMs":1000,"completedAtMs":2250}}`),
		}
		for _, m := range msgs {
			if err := s.handle(m); err != nil {
				t.Fatal(err)
			}
		}

		var subs []harness.SubagentEvent
		for _, e := range events {
			if e.Type != "subagent_progress" {
				t.Fatalf("unexpected non-subagent event leaked to parent: %+v", e)
			}
			var sub harness.SubagentEvent
			if err := json.Unmarshal(e.Data, &sub); err != nil {
				t.Fatal(err)
			}
			subs = append(subs, sub)
		}
		var sawStarted, sawTool, sawMsg, sawCompleted bool
		for _, ev := range subs {
			switch ev.Action {
			case harness.SubagentActionStarted:
				if sawStarted {
					t.Fatalf("duplicate started emitted: %+v", subs)
				}
				sawStarted = ev.Role == "cwd_check" && ev.Model == "gpt-6-luna"
			case harness.SubagentActionTool:
				if ev.Tool != nil && ev.Tool.Args == "/usr/bin/zsh -lc pwd" && strings.Contains(ev.Tool.Result, "/workspace/sub") {
					sawTool = true
				}
			case harness.SubagentActionMessage:
				if ev.Phase == "final" && ev.Text == "The current directory is /workspace/sub." {
					sawMsg = true
				}
			case harness.SubagentActionCompleted:
				if sawCompleted {
					t.Fatalf("duplicate completed emitted: %+v", subs)
				}
				sawCompleted = ev.DurationMS == 1250 && ev.Text == "The current directory is /workspace/sub."
			}
		}
		if !sawStarted || !sawTool || !sawMsg || !sawCompleted {
			t.Fatalf("missing hydrated codex subagent lifecycle events: started=%v tool=%v msg=%v completed=%v; all=%+v", sawStarted, sawTool, sawMsg, sawCompleted, subs)
		}
	})
}
