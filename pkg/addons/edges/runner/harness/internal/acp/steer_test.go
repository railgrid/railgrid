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

package acp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

type fakeSteerServer struct {
	conn *Conn
	in   *io.PipeReader
	out  *io.PipeWriter
	mu   sync.Mutex
}

func newFakeSteerServer(t *testing.T) *fakeSteerServer {
	t.Helper()
	clientR, serverW := io.Pipe()
	serverR, clientW := io.Pipe()
	conn := NewConn("test ACP", clientW, clientR)
	t.Cleanup(func() {
		conn.Close()
		_ = clientW.Close()
		_ = serverW.Close()
		_ = serverR.Close()
	})
	return &fakeSteerServer{conn: conn, in: serverR, out: serverW}
}

func (f *fakeSteerServer) readMsg(t *testing.T) map[string]any {
	t.Helper()
	dec := json.NewDecoder(f.in)
	var msg map[string]any
	if err := dec.Decode(&msg); err != nil {
		t.Fatalf("server readMsg: %v", err)
	}
	return msg
}

func (f *fakeSteerServer) writeMsg(t *testing.T, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal server msg: %v", err)
	}
	data = append(data, '\n')
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.out.Write(data); err != nil {
		t.Fatalf("server writeMsg: %v", err)
	}
}

func TestParseCapabilitiesSteering(t *testing.T) {
	top := ParseCapabilities(json.RawMessage(`{"_meta":{"steering":{"supported":true}}}`))
	if !top.Steering {
		t.Fatal("expected top-level _meta.steering.supported to set Steering=true")
	}
	nested := ParseCapabilities(json.RawMessage(`{"agentCapabilities":{"_meta":{"steering":{"supported":true}}}}`))
	if !nested.Steering {
		t.Fatal("expected agentCapabilities._meta.steering.supported to set Steering=true")
	}
	absent := ParseCapabilities(json.RawMessage(`{"agentCapabilities":{"loadSession":true}}`))
	if absent.Steering {
		t.Fatal("expected missing steering meta to leave Steering=false")
	}
}

func TestPromptWithExtSteerInjectsAndKeepsPromptAlive(t *testing.T) {
	srv := newFakeSteerServer(t)
	var events []harness.Event
	var eventsMu sync.Mutex
	state := &RunState{
		ShortName:   "claude",
		DisplayName: "Claude Code",
		MsgIDPrefix: "claude",
		SessionID:   "sess-1",
		AttemptID:   "att-1",
		Emit: func(e harness.Event) error {
			eventsMu.Lock()
			events = append(events, e)
			eventsMu.Unlock()
			return nil
		},
	}
	state.PendingText.WriteString("initial commentary")

	steerCh := make(chan harness.SteerRequest, 2)
	doneCh := make(chan struct {
		resp WireMessage
		err  error
	}, 1)

	go func() {
		resp, err := srv.conn.PromptWithExtSteer(
			context.Background(),
			map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
			steerCh,
			SteerExtMethod,
			func(instr string) map[string]any { return ExtSteerParams("sess-1", instr) },
			state.OnSteerAccepted,
			state.Handle,
			nil,
		)
		doneCh <- struct {
			resp WireMessage
			err  error
		}{resp, err}
	}()

	req1 := srv.readMsg(t)
	if req1["method"] != "session/prompt" {
		t.Fatalf("req1 method = %v, want session/prompt", req1["method"])
	}
	id1 := req1["id"]

	// First steer injected.
	reply1 := make(chan error, 1)
	steerCh <- harness.SteerRequest{Instructions: "steer one", Reply: reply1}
	req2 := srv.readMsg(t)
	if req2["method"] != SteerExtMethod {
		t.Fatalf("req2 method = %v, want %s", req2["method"], SteerExtMethod)
	}
	params2, _ := req2["params"].(map[string]any)
	meta2, _ := params2["_meta"].(map[string]any)
	steeringMeta, _ := meta2["steering"].(map[string]any)
	if steeringMeta["idleBehavior"] != "promptRequired" {
		t.Fatalf("idleBehavior = %v, want promptRequired", steeringMeta["idleBehavior"])
	}
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      req2["id"],
		"result":  map[string]any{"outcome": "injected"},
	})
	if err := <-reply1; err != nil {
		t.Fatalf("reply1 = %v, want nil", err)
	}
	if state.ActiveMsgID != "" || state.PendingText.Len() != 0 {
		t.Fatalf("OnSteerAccepted did not flush commentary ActiveMsgID=%q PendingText=%q", state.ActiveMsgID, state.PendingText.String())
	}

	// Second steer injected (multi-steer chain).
	reply2 := make(chan error, 1)
	steerCh <- harness.SteerRequest{Instructions: "steer two", Reply: reply2}
	req3 := srv.readMsg(t)
	if req3["method"] != SteerExtMethod {
		t.Fatalf("req3 method = %v, want %s", req3["method"], SteerExtMethod)
	}
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      req3["id"],
		"result":  map[string]any{"outcome": "injected"},
	})
	if err := <-reply2; err != nil {
		t.Fatalf("reply2 = %v, want nil", err)
	}

	// Original session/prompt still owns the turn completion.
	state.PendingText.WriteString("STEERED_FINAL")
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      id1,
		"result":  map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 15, "outputTokens": 7}},
	})
	out := <-doneCh
	if out.err != nil {
		t.Fatalf("PromptWithExtSteer err = %v", out.err)
	}
	res, err := state.CompletePrompt(out.resp.Result)
	if err != nil {
		t.Fatalf("CompletePrompt: %v", err)
	}
	if res.Phase != "completed" {
		t.Fatalf("phase = %q, want completed", res.Phase)
	}
	eventsMu.Lock()
	defer eventsMu.Unlock()
	var sawCommentary, sawFinal bool
	for _, ev := range events {
		if ev.Type == "message" && strings.Contains(string(ev.Data), "initial commentary") {
			sawCommentary = true
		}
		if ev.Type == "result" && strings.Contains(string(ev.Data), "STEERED_FINAL") {
			sawFinal = true
		}
	}
	if !sawCommentary || !sawFinal {
		t.Fatalf("events missing commentary=%v or final=%v: %+v", sawCommentary, sawFinal, events)
	}
}

func TestPromptWithExtSteerPromptRequiredAndRPCErrorsKeepTurnAlive(t *testing.T) {
	srv := newFakeSteerServer(t)
	steerCh := make(chan harness.SteerRequest, 2)
	doneCh := make(chan error, 1)

	go func() {
		_, err := srv.conn.PromptWithExtSteer(
			context.Background(),
			map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
			steerCh,
			SteerExtMethod,
			func(instr string) map[string]any { return ExtSteerParams("sess-1", instr) },
			nil,
			nil,
			nil,
		)
		doneCh <- err
	}()

	req1 := srv.readMsg(t)
	id1 := req1["id"]

	// promptRequired outcome.
	reply1 := make(chan error, 1)
	steerCh <- harness.SteerRequest{Instructions: "too late", Reply: reply1}
	req2 := srv.readMsg(t)
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      req2["id"],
		"result":  map[string]any{"outcome": "promptRequired", "reason": "noRunningTurn"},
	})
	if err := <-reply1; err == nil || !strings.Contains(err.Error(), "noRunningTurn") {
		t.Fatalf("reply1 = %v, want promptRequired error containing noRunningTurn", err)
	}

	// RPC error -32601.
	reply2 := make(chan error, 1)
	steerCh <- harness.SteerRequest{Instructions: "unsupported", Reply: reply2}
	req3 := srv.readMsg(t)
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      req3["id"],
		"error":   map[string]any{"code": -32601, "message": "method not found"},
	})
	if err := <-reply2; err == nil || !IsRPCMethodNotFound(err) {
		t.Fatalf("reply2 = %v, want RPC -32601", err)
	}

	// RPC error -32603 waiting for permission.
	reply3 := make(chan error, 1)
	steerCh <- harness.SteerRequest{Instructions: "blocked", Reply: reply3}
	req4 := srv.readMsg(t)
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      req4["id"],
		"error":   map[string]any{"code": -32603, "message": "waiting for permission answer"},
	})
	if err := <-reply3; !errors.Is(err, harness.ErrSteerWaitingForInput) {
		t.Fatalf("reply3 = %v, want ErrSteerWaitingForInput", err)
	}

	// Original prompt completes cleanly.
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      id1,
		"result":  map[string]any{"stopReason": "end_turn"},
	})
	if err := <-doneCh; err != nil {
		t.Fatalf("PromptWithExtSteer err = %v", err)
	}
}

func TestPromptWithExtSteerPermissionRaceAndTurnFinishUnblockReply(t *testing.T) {
	t.Run("permission race keeps late injected reply authoritative", func(t *testing.T) {
		srv := newFakeSteerServer(t)
		steerCh := make(chan harness.SteerRequest, 1)
		permBlocked := make(chan struct{})
		releasePerm := make(chan struct{})
		accepted := make(chan struct{}, 1)
		doneCh := make(chan error, 1)

		go func() {
			_, err := srv.conn.PromptWithExtSteer(
				context.Background(),
				map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
				steerCh,
				SteerExtMethod,
				func(instr string) map[string]any { return ExtSteerParams("sess-1", instr) },
				func(json.RawMessage) error {
					accepted <- struct{}{}
					return nil
				},
				func(msg WireMessage) error {
					if msg.Method == "session/request_permission" {
						close(permBlocked)
						<-releasePerm
					}
					return nil
				},
				nil,
			)
			doneCh <- err
		}()

		req1 := srv.readMsg(t)
		id1 := req1["id"]

		reply := make(chan error, 1)
		steerCh <- harness.SteerRequest{Instructions: "redirect", Reply: reply}
		req2 := srv.readMsg(t)
		id2 := req2["id"]

		srv.writeMsg(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      99,
			"method":  "session/request_permission",
			"params":  map[string]any{"toolCall": map[string]any{"title": "bash"}},
		})
		<-permBlocked

		// Pending steer must remain alive across the permission prompt so the
		// adapter's own reply stays authoritative.
		select {
		case err := <-reply:
			t.Fatalf("steer reply settled prematurely while permission prompt was active: %v", err)
		case <-time.After(50 * time.Millisecond):
		}

		close(releasePerm)
		srv.writeMsg(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      id2,
			"result":  map[string]any{"outcome": "injected"},
		})
		select {
		case err := <-reply:
			if err != nil {
				t.Fatalf("reply = %v, want nil for injected steer", err)
			}
		case <-time.After(time.Second):
			t.Fatal("steer reply did not settle after injected response")
		}
		select {
		case <-accepted:
		case <-time.After(time.Second):
			t.Fatal("onSteerAccepted was not called for injected steer")
		}

		srv.writeMsg(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      id1,
			"result":  map[string]any{"stopReason": "end_turn"},
		})
		if err := <-doneCh; err != nil {
			t.Fatalf("PromptWithExtSteer err = %v", err)
		}
	})

	t.Run("permission race keeps adapter waiting rejection authoritative", func(t *testing.T) {
		srv := newFakeSteerServer(t)
		steerCh := make(chan harness.SteerRequest, 1)
		permBlocked := make(chan struct{})
		releasePerm := make(chan struct{})
		accepted := false
		doneCh := make(chan error, 1)

		go func() {
			_, err := srv.conn.PromptWithExtSteer(
				context.Background(),
				map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
				steerCh,
				SteerExtMethod,
				func(instr string) map[string]any { return ExtSteerParams("sess-1", instr) },
				func(json.RawMessage) error {
					accepted = true
					return nil
				},
				func(msg WireMessage) error {
					if msg.Method == "session/request_permission" {
						close(permBlocked)
						<-releasePerm
					}
					return nil
				},
				nil,
			)
			doneCh <- err
		}()

		req1 := srv.readMsg(t)
		id1 := req1["id"]

		reply := make(chan error, 1)
		steerCh <- harness.SteerRequest{Instructions: "redirect", Reply: reply}
		req2 := srv.readMsg(t)
		id2 := req2["id"]

		srv.writeMsg(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      99,
			"method":  "session/request_permission",
			"params":  map[string]any{"toolCall": map[string]any{"title": "bash"}},
		})
		<-permBlocked
		close(releasePerm)

		srv.writeMsg(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      id2,
			"error":   map[string]any{"code": -32603, "message": "waiting for permission answer"},
		})
		select {
		case err := <-reply:
			if !errors.Is(err, harness.ErrSteerWaitingForInput) {
				t.Fatalf("reply = %v, want ErrSteerWaitingForInput", err)
			}
		case <-time.After(time.Second):
			t.Fatal("steer reply did not settle after -32603 rejection")
		}
		if accepted {
			t.Fatal("onSteerAccepted must not be called when adapter rejects steer")
		}

		srv.writeMsg(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      id1,
			"result":  map[string]any{"stopReason": "end_turn"},
		})
		if err := <-doneCh; err != nil {
			t.Fatalf("PromptWithExtSteer err = %v", err)
		}
	})

	t.Run("turn finishes before steer reply", func(t *testing.T) {
		srv := newFakeSteerServer(t)
		steerCh := make(chan harness.SteerRequest, 1)
		doneCh := make(chan error, 1)

		go func() {
			_, err := srv.conn.PromptWithExtSteer(
				context.Background(),
				map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
				steerCh,
				SteerExtMethod,
				func(instr string) map[string]any { return ExtSteerParams("sess-1", instr) },
				nil,
				nil,
				nil,
			)
			doneCh <- err
		}()

		req1 := srv.readMsg(t)
		reply := make(chan error, 1)
		steerCh <- harness.SteerRequest{Instructions: "redirect", Reply: reply}
		_ = srv.readMsg(t)

		srv.writeMsg(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      req1["id"],
			"result":  map[string]any{"stopReason": "end_turn"},
		})
		if err := <-reply; err == nil {
			t.Fatal("expected error when turn finishes before steer reply")
		}
		if err := <-doneCh; err != nil {
			t.Fatalf("PromptWithExtSteer err = %v", err)
		}
	})
}

func TestPromptWithExtSteerContextCancelUnblocksReplyAndCancelsSession(t *testing.T) {
	srv := newFakeSteerServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	steerCh := make(chan harness.SteerRequest, 1)
	cancelled := make(chan struct{}, 1)
	doneCh := make(chan error, 1)

	go func() {
		_, err := srv.conn.PromptWithExtSteer(
			ctx,
			map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
			steerCh,
			SteerExtMethod,
			func(instr string) map[string]any { return ExtSteerParams("sess-1", instr) },
			nil,
			nil,
			func() { cancelled <- struct{}{} },
		)
		doneCh <- err
	}()

	_ = srv.readMsg(t)
	reply := make(chan error, 1)
	steerCh <- harness.SteerRequest{Instructions: "redirect", Reply: reply}
	_ = srv.readMsg(t)

	cancel()
	select {
	case err := <-reply:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("reply = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("steer reply did not unblock on context cancel")
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("onCancel was not called")
	}
	if err := <-doneCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("done err = %v, want context.Canceled", err)
	}
}

func TestPromptWithSteerWaitsForActiveResponseAfterSteerResponse(t *testing.T) {
	srv := newFakeSteerServer(t)
	state := &RunState{
		ShortName:   "antigravity",
		DisplayName: "Antigravity",
		MsgIDPrefix: "agy",
		SessionID:   "sess-agy",
		AttemptID:   "att-agy",
		Emit:        func(harness.Event) error { return nil },
	}
	steerCh := make(chan harness.SteerRequest, 1)
	doneCh := make(chan struct {
		resp WireMessage
		err  error
	}, 1)
	go func() {
		resp, err := srv.conn.PromptWithSteer(
			context.Background(),
			map[string]any{"sessionId": "sess-agy", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
			steerCh,
			func(instr string) map[string]any {
				return map[string]any{"sessionId": "sess-agy", "prompt": []map[string]any{{"type": "text", "text": instr}}}
			},
			state.OnSteerAccepted,
			state.Handle,
			nil,
		)
		doneCh <- struct {
			resp WireMessage
			err  error
		}{resp, err}
	}()

	req1 := srv.readMsg(t)
	reply := make(chan error, 1)
	steerCh <- harness.SteerRequest{Instructions: "STEER_CONFIRMED_42", Reply: reply}
	req2 := srv.readMsg(t)

	// Steer response arrives FIRST with non-error result: PromptWithSteer must
	// acknowledge the steer and KEEP waiting for activeID (req1).
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      req2["id"],
		"result":  map[string]any{"stopReason": "end_turn"},
	})
	select {
	case err := <-reply:
		if err != nil {
			t.Fatalf("steer reply = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("steer reply blocked")
	}
	select {
	case out := <-doneCh:
		t.Fatalf("PromptWithSteer returned prematurely on steer response: %+v", out)
	case <-time.After(50 * time.Millisecond):
	}

	// Now complete the original active prompt.
	state.PendingText.WriteString("STEER_CONFIRMED_42")
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      req1["id"],
		"result":  map[string]any{"stopReason": "end_turn"},
	})
	out := <-doneCh
	if out.err != nil {
		t.Fatalf("PromptWithSteer err = %v", out.err)
	}
	res, err := state.CompletePrompt(out.resp.Result)
	if err != nil {
		t.Fatalf("CompletePrompt: %v", err)
	}
	if res.Final != "STEER_CONFIRMED_42" {
		t.Fatalf("Final = %q, want STEER_CONFIRMED_42", res.Final)
	}
}

func TestPromptWithExtSteerUnregistersPendingOnCancel(t *testing.T) {
	srv := newFakeSteerServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	steerCh := make(chan harness.SteerRequest, 1)
	doneCh := make(chan error, 1)
	go func() {
		_, err := srv.conn.PromptWithExtSteer(
			ctx,
			map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "go"}}},
			steerCh,
			SteerExtMethod,
			func(instr string) map[string]any { return ExtSteerParams("sess-1", instr) },
			nil,
			nil,
			nil,
		)
		doneCh <- err
	}()
	_ = srv.readMsg(t)
	reply := make(chan error, 1)
	steerCh <- harness.SteerRequest{Instructions: "steer", Reply: reply}
	_ = srv.readMsg(t)
	cancel()
	if err := <-doneCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("done err = %v, want context.Canceled", err)
	}
	<-reply
	srv.conn.pendingMu.Lock()
	left := len(srv.conn.pending)
	srv.conn.pendingMu.Unlock()
	if left != 0 {
		t.Fatalf("c.pending leaked %d entries after cancel", left)
	}
}
