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

package antigravity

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
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

type fakeRPCServer struct {
	conn *acp.Conn
	in   *io.PipeReader
	out  *io.PipeWriter
	mu   sync.Mutex
}

func newFakeRPC(t *testing.T) *fakeRPCServer {
	t.Helper()
	clientR, serverW := io.Pipe()
	serverR, clientW := io.Pipe()
	conn := acp.NewConn("antigravity ACP", clientW, clientR)
	t.Cleanup(func() {
		conn.Close()
		_ = clientW.Close()
		_ = serverW.Close()
		_ = serverR.Close()
	})
	return &fakeRPCServer{conn: conn, in: serverR, out: serverW}
}

func (f *fakeRPCServer) readMsg(t *testing.T) map[string]any {
	t.Helper()
	dec := json.NewDecoder(f.in)
	var msg map[string]any
	if err := dec.Decode(&msg); err != nil {
		t.Fatalf("server readMsg: %v", err)
	}
	return msg
}

func (f *fakeRPCServer) writeMsg(t *testing.T, v any) {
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

func TestPromptWithSteerYieldsAndCompletesOnSteeredPrompt(t *testing.T) {
	if !(*Adapter)(nil).SupportsSteer() {
		t.Fatal("antigravity adapter must advertise SupportsSteer() == true")
	}
	srv := newFakeRPC(t)
	var events []harness.Event
	var eventsMu sync.Mutex
	state := newRunState(func(e harness.Event) error {
		eventsMu.Lock()
		events = append(events, e)
		eventsMu.Unlock()
		return nil
	}, "sess-1", "att-1", nil, context.Background(), srv.conn, false)
	state.PendingText.WriteString("initial commentary")

	steerCh := make(chan harness.SteerRequest, 2)
	doneCh := make(chan struct {
		resp acp.WireMessage
		err  error
	}, 1)

	go func() {
		resp, err := srv.conn.PromptWithSteer(
			context.Background(),
			map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
			steerCh,
			func(instr string) map[string]any {
				return map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": instr}}}
			},
			state.onSteerAccepted,
			state.handle,
			nil,
		)
		doneCh <- struct {
			resp acp.WireMessage
			err  error
		}{resp, err}
	}()

	req1 := srv.readMsg(t)
	if req1["method"] != "session/prompt" {
		t.Fatalf("req1 method = %v", req1["method"])
	}
	id1 := req1["id"]

	// Send first steer.
	reply1 := make(chan error, 1)
	steerCh <- harness.SteerRequest{Instructions: "steer one", Reply: reply1}
	req2 := srv.readMsg(t)
	id2 := req2["id"]
	if id2 == id1 {
		t.Fatalf("steer prompt reused id %v", id1)
	}
	// Yield prompt 1 without usage.
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      id1,
		"result":  map[string]any{"stopReason": "end_turn"},
	})
	if err := <-reply1; err != nil {
		t.Fatalf("reply1 = %v, want nil", err)
	}
	if state.ActiveMsgID != "" || state.PendingText.Len() != 0 {
		t.Fatalf("steer did not flush commentary ActiveMsgID=%q PendingText=%q", state.ActiveMsgID, state.PendingText.String())
	}

	// Send second steer (multi-steer chain).
	reply2 := make(chan error, 1)
	steerCh <- harness.SteerRequest{Instructions: "steer two", Reply: reply2}
	req3 := srv.readMsg(t)
	id3 := req3["id"]
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      id2,
		"result":  map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 12, "outputTokens": 4}},
	})
	if err := <-reply2; err != nil {
		t.Fatalf("reply2 = %v, want nil", err)
	}

	// Complete prompt 3 with final steered answer.
	state.PendingText.WriteString("STEERED_FINAL")
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      id3,
		"result":  map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 20, "outputTokens": 8}},
	})
	out := <-doneCh
	if out.err != nil {
		t.Fatalf("PromptWithSteer err = %v", out.err)
	}
	res, err := state.completePrompt(out.resp.Result)
	if err != nil {
		t.Fatalf("completePrompt: %v", err)
	}
	if res.Phase != "completed" {
		t.Fatalf("phase = %q, want completed", res.Phase)
	}
	if state.Usage.InputTokens != 20 || state.Usage.OutputTokens != 8 {
		t.Fatalf("usage = %+v, want 20/8", state.Usage)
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

func TestPromptWithSteerWaitingForPermissionRejectsCleanly(t *testing.T) {
	srv := newFakeRPC(t)
	steerCh := make(chan harness.SteerRequest, 1)
	doneCh := make(chan error, 1)

	go func() {
		_, err := srv.conn.PromptWithSteer(
			context.Background(),
			map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
			steerCh,
			func(instr string) map[string]any {
				return map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": instr}}}
			},
			nil,
			nil,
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
		"id":      id2,
		"error": map[string]any{
			"code":    -32603,
			"message": "Can't add this prompt to session sess-1: the running prompt is waiting for a permission or question answer",
		},
	})
	if err := <-reply; !errors.Is(err, harness.ErrSteerWaitingForInput) {
		t.Fatalf("reply = %v, want ErrSteerWaitingForInput", err)
	}

	// Original prompt must still complete cleanly.
	srv.writeMsg(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      id1,
		"result":  map[string]any{"stopReason": "end_turn"},
	})
	if err := <-doneCh; err != nil {
		t.Fatalf("PromptWithSteer err = %v", err)
	}
}

func TestPromptWithSteerPermissionRaceAuthoritativeReply(t *testing.T) {
	t.Run("yielded after permission prompt", func(t *testing.T) {
		srv := newFakeRPC(t)
		steerCh := make(chan harness.SteerRequest, 1)
		permBlocked := make(chan struct{})
		releasePerm := make(chan struct{})
		accepted := make(chan struct{}, 1)
		doneCh := make(chan error, 1)

		go func() {
			_, err := srv.conn.PromptWithSteer(
				context.Background(),
				map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
				steerCh,
				func(instr string) map[string]any {
					return map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": instr}}}
				},
				func(json.RawMessage) error {
					accepted <- struct{}{}
					return nil
				},
				func(msg acp.WireMessage) error {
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

		select {
		case err := <-reply:
			t.Fatalf("steer reply settled prematurely while permission prompt was active: %v", err)
		case <-time.After(50 * time.Millisecond):
		}

		close(releasePerm)
		// Adapter yields id1 after accepting the steer.
		srv.writeMsg(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      id1,
			"result":  map[string]any{"stopReason": "end_turn"},
		})
		select {
		case err := <-reply:
			if err != nil {
				t.Fatalf("reply = %v, want nil when steer yields id1", err)
			}
		case <-time.After(time.Second):
			t.Fatal("steer reply did not settle after id1 yield")
		}
		select {
		case <-accepted:
		case <-time.After(time.Second):
			t.Fatal("onSteerAccepted was not called when steer yielded id1")
		}

		srv.writeMsg(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      id2,
			"result":  map[string]any{"stopReason": "end_turn"},
		})
		if err := <-doneCh; err != nil {
			t.Fatalf("PromptWithSteer err = %v", err)
		}
	})

	t.Run("rejected after permission prompt", func(t *testing.T) {
		srv := newFakeRPC(t)
		steerCh := make(chan harness.SteerRequest, 1)
		permBlocked := make(chan struct{})
		releasePerm := make(chan struct{})
		accepted := false
		doneCh := make(chan error, 1)

		go func() {
			_, err := srv.conn.PromptWithSteer(
				context.Background(),
				map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
				steerCh,
				func(instr string) map[string]any {
					return map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": instr}}}
				},
				func(json.RawMessage) error {
					accepted = true
					return nil
				},
				func(msg acp.WireMessage) error {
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
			"error":   map[string]any{"code": -32603, "message": "waiting for permission"},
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
			t.Fatalf("PromptWithSteer err = %v", err)
		}
	})
}

func TestPromptWithSteerContextCancelUnblocksReplyAndCancelsSession(t *testing.T) {
	srv := newFakeRPC(t)
	ctx, cancel := context.WithCancel(context.Background())
	steerCh := make(chan harness.SteerRequest, 1)
	cancelled := make(chan struct{}, 1)
	doneCh := make(chan error, 1)

	go func() {
		_, err := srv.conn.PromptWithSteer(
			ctx,
			map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": "first"}}},
			steerCh,
			func(instr string) map[string]any {
				return map[string]any{"sessionId": "sess-1", "prompt": []map[string]any{{"type": "text", "text": instr}}}
			},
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
