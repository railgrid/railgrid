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
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// TestHelperMuxFakeACPServer runs as a subprocess when RAILGRID_MUX_FAKE_ACP=1.
// It supports multiple concurrent sessions over one stdio connection,
// returning unique sessionIds per session/new, tracking per-session cwd and
// MCP proxy credentials, and handling session/close.
func TestHelperMuxFakeACPServer(t *testing.T) {
	if os.Getenv("RAILGRID_MUX_FAKE_ACP") != "1" {
		return
	}
	type sessState struct {
		id      string
		cwd     string
		mcpURL  string
		mcpAuth string
	}
	var (
		writeMu  sync.Mutex
		stateMu  sync.Mutex
		nextSeq  int
		sessions = map[string]*sessState{}
	)
	send := func(v any) {
		data, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		_, _ = os.Stdout.Write(append(data, '\n'))
		writeMu.Unlock()
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		var req WireMessage
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentCapabilities": map[string]any{
						"sessionCapabilities": map[string]any{
							"resume":       map[string]any{},
							"close":        map[string]any{},
							"systemPrompt": map[string]any{},
						},
					},
				},
			})
		case "session/new":
			var p struct {
				Cwd        string `json:"cwd"`
				MCPServers []struct {
					URL     string `json:"url"`
					Headers []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"headers"`
				} `json:"mcpServers"`
			}
			_ = json.Unmarshal(req.Params, &p)
			stateMu.Lock()
			nextSeq++
			sid := fmt.Sprintf("mux-sess-%d", nextSeq)
			st := &sessState{id: sid, cwd: p.Cwd}
			if len(p.MCPServers) > 0 {
				st.mcpURL = p.MCPServers[0].URL
				for _, h := range p.MCPServers[0].Headers {
					if strings.EqualFold(h.Name, "Authorization") {
						st.mcpAuth = h.Value
					}
				}
			}
			sessions[sid] = st
			stateMu.Unlock()
			if os.Getenv("RAILGRID_MUX_PRE_OPEN_UPDATES") == "1" {
				go func(id json.RawMessage, sessID, cwd string) {
					time.Sleep(20 * time.Millisecond)
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sessID,
							"update": map[string]any{
								"sessionUpdate": "available_commands_update",
								"availableCommands": []map[string]any{
									{"name": "pre-" + sessID, "description": "cwd=" + cwd},
								},
							},
						},
					})
					time.Sleep(20 * time.Millisecond)
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"result": map[string]any{
							"sessionId": sessID,
						},
					})
				}(append(json.RawMessage(nil), req.ID...), sid, p.Cwd)
				continue
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"sessionId": sid,
					"configOptions": []map[string]any{
						{
							"id":           "mode",
							"name":         "Mode",
							"category":     "mode",
							"currentValue": "default",
							"options":      []map[string]any{{"value": "default"}, {"value": "plan"}},
						},
					},
				},
			})
			// Emit an async available_commands_update tagged with this sessionId and cwd basename.
			go func(id, cwd string) {
				time.Sleep(15 * time.Millisecond)
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": id,
						"update": map[string]any{
							"sessionUpdate": "available_commands_update",
							"availableCommands": []map[string]any{
								{"name": "cmd-" + id, "description": "cwd=" + cwd},
							},
						},
					},
				})
			}(sid, p.Cwd)
		case "session/close":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			stateMu.Lock()
			delete(sessions, p.SessionID)
			stateMu.Unlock()
			send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		case "session/prompt":
			var p struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(req.Params, &p)
			go func(id json.RawMessage, sid, text string) {
				stateMu.Lock()
				st := sessions[sid]
				stateMu.Unlock()
				reply := "cwd="
				if st != nil {
					reply += st.cwd
				}
				if text == "call-mcp" && st != nil && st.mcpURL != "" {
					httpReq, _ := http.NewRequest(http.MethodGet, st.mcpURL, nil)
					httpReq.Header.Set("Authorization", st.mcpAuth)
					resp, err := http.DefaultClient.Do(httpReq)
					if err != nil {
						reply = "err:" + err.Error()
					} else {
						body, _ := io.ReadAll(resp.Body)
						_ = resp.Body.Close()
						reply = fmt.Sprintf("%d:%s", resp.StatusCode, string(body))
					}
				}
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sid,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": reply},
						},
					},
				})
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
			}(req.ID, p.SessionID, func() string {
				if len(p.Prompt) > 0 {
					return p.Prompt[0].Text
				}
				return ""
			}())
		}
	}
}

func TestConnDemultiplexesConcurrentCallsAndSessions(t *testing.T) {
	srvR, clientW := io.Pipe()
	clientR, srvW := io.Pipe()
	defer func() {
		_ = srvR.Close()
		_ = clientW.Close()
		_ = clientR.Close()
		_ = srvW.Close()
	}()

	conn := NewConn("mux test", clientW, clientR)
	defer conn.Close()

	var writeMu sync.Mutex
	send := func(v any) {
		data, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		_, _ = srvW.Write(append(data, '\n'))
		writeMu.Unlock()
	}

	// Fake server that receives two concurrent session/prompt calls and replies
	// out-of-order while interleaving session/update + subagent child updates.
	go func() {
		scanner := bufio.NewScanner(srvR)
		var firstReq WireMessage
		haveFirst := false
		for scanner.Scan() {
			var req WireMessage
			if json.Unmarshal(scanner.Bytes(), &req) != nil {
				continue
			}
			if !haveFirst {
				firstReq = req
				haveFirst = true
				continue
			}
			// Got both requests: send updates for both interleaved, then answer
			// the SECOND request before the FIRST to test ID demultiplexing.
			var p1, p2 struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(firstReq.Params, &p1)
			_ = json.Unmarshal(req.Params, &p2)

			// Register a child subagent under sess-1 and emit an update addressed to the child.
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "sess-1",
					"update":    map[string]any{"sessionUpdate": "subagent_update", "sessionId": "child-of-1"},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "sess-2",
					"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "text": "for-2"},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "child-of-1",
					"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "text": "from-child-1"},
				},
			})
			// Answer the second-arriving request first, then the first-arriving request,
			// echoing each request's own sessionId so out-of-order ID demux is verified.
			send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"who": p2.SessionID}})
			send(map[string]any{"jsonrpc": "2.0", "id": firstReq.ID, "result": map[string]any{"who": p1.SessionID}})
		}
	}()

	conn.EnsureSession("sess-1")
	conn.EnsureSession("sess-2")

	var (
		wg         sync.WaitGroup
		mu1, mu2   sync.Mutex
		msgs1      []string
		msgs2      []string
		resp1, r2  WireMessage
		err1, err2 error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		resp1, err1 = conn.Call(context.Background(), "session/prompt", map[string]any{"sessionId": "sess-1"}, func(m WireMessage) error {
			mu1.Lock()
			msgs1 = append(msgs1, string(m.Params))
			mu1.Unlock()
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		r2, err2 = conn.Call(context.Background(), "session/prompt", map[string]any{"sessionId": "sess-2"}, func(m WireMessage) error {
			mu2.Lock()
			msgs2 = append(msgs2, string(m.Params))
			mu2.Unlock()
			return nil
		})
	}()
	wg.Wait()

	if err1 != nil || err2 != nil {
		t.Fatalf("concurrent calls failed: err1=%v err2=%v", err1, err2)
	}
	if !strings.Contains(string(resp1.Result), `"sess-1"`) || !strings.Contains(string(r2.Result), `"sess-2"`) {
		t.Fatalf("responses crossed: resp1=%s resp2=%s", resp1.Result, r2.Result)
	}
	joined1 := strings.Join(msgs1, "\n")
	joined2 := strings.Join(msgs2, "\n")
	if !strings.Contains(joined1, "from-child-1") || strings.Contains(joined1, "for-2") {
		t.Fatalf("sess-1 received unexpected notifications: %s", joined1)
	}
	if !strings.Contains(joined2, "for-2") || strings.Contains(joined2, "from-child-1") {
		t.Fatalf("sess-2 received unexpected notifications: %s", joined2)
	}
}

func TestSessionPoolMultiplexSharesProcessAndIsolatesWorkdirAndMCP(t *testing.T) {
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("A:" + r.Header.Get("Authorization")))
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("B:" + r.Header.Get("Authorization")))
	}))
	defer upstreamB.Close()

	pool, err := NewSessionPool(PoolConfig{EnableMCPProxy: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()

	dirA := t.TempDir()
	dirB := t.TempDir()
	procFP := SessionFingerprint("mux-shared-proc")

	makeSpec := func(cwd, token, upstreamURL string) SessionSpec {
		return SessionSpec{
			Process: ProcessSpec{
				Label:   "mux fake",
				Binary:  os.Args[0],
				Args:    []string{"-test.run=^TestHelperMuxFakeACPServer$"},
				Env:     append(os.Environ(), "RAILGRID_MUX_FAKE_ACP=1"),
				Workdir: cwd,
			},
			Cwd:                cwd,
			Fingerprint:        SessionFingerprint("sess", cwd, token),
			ProcessFingerprint: procFP,
			SupportsMultiplex:  true,
			MCPServers: []harness.MCPServer{{
				Name:  "ws",
				URL:   upstreamURL,
				Token: token,
			}},
		}
	}

	ctx := context.Background()
	hA, reusedA, err := pool.Acquire(ctx, "", makeSpec(dirA, "tok-A", upstreamA.URL), nil)
	if err != nil || reusedA {
		t.Fatalf("Acquire A: reused=%v err=%v", reusedA, err)
	}
	hB, reusedB, err := pool.Acquire(ctx, "", makeSpec(dirB, "tok-B", upstreamB.URL), nil)
	if err != nil || reusedB {
		t.Fatalf("Acquire B: reused=%v err=%v", reusedB, err)
	}

	// Both sessions must share the same OS process PID while keeping distinct SessionIDs and ProxyKeys.
	if hA.PID() == 0 || hA.PID() != hB.PID() {
		t.Fatalf("expected shared PID across multiplexed sessions: pidA=%d pidB=%d", hA.PID(), hB.PID())
	}
	if hA.SessionID == hB.SessionID || hA.ProxyKey == hB.ProxyKey {
		t.Fatalf("expected distinct sessionId/proxyKey: A=(%s,%s) B=(%s,%s)", hA.SessionID, hA.ProxyKey, hB.SessionID, hB.ProxyKey)
	}

	// Run concurrent prompts calling MCP to verify per-session MCP isolation and per-session routing.
	var textA, textB string
	var errA, errB error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errA = hA.Conn.Call(ctx, "session/prompt", map[string]any{
			"sessionId": hA.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "call-mcp"}},
		}, func(m WireMessage) error {
			if strings.Contains(string(m.Params), "agent_message_chunk") {
				textA += string(m.Params)
			}
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		_, errB = hB.Conn.Call(ctx, "session/prompt", map[string]any{
			"sessionId": hB.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "call-mcp"}},
		}, func(m WireMessage) error {
			if strings.Contains(string(m.Params), "agent_message_chunk") {
				textB += string(m.Params)
			}
			return nil
		})
	}()
	wg.Wait()
	if errA != nil || errB != nil {
		t.Fatalf("prompts failed: errA=%v errB=%v", errA, errB)
	}
	if !strings.Contains(textA, "A:Bearer tok-A") || strings.Contains(textA, "tok-B") {
		t.Fatalf("session A got wrong MCP response: %s", textA)
	}
	if !strings.Contains(textB, "B:Bearer tok-B") || strings.Contains(textB, "tok-A") {
		t.Fatalf("session B got wrong MCP response: %s", textB)
	}

	pool.Release(hA.Key, true)
	pool.Release(hB.Key, true)

	// Wait briefly for idle available_commands_update to be captured independently per session.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(hA.AvailableCommands()) > 0 && len(hB.AvailableCommands()) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if cmdsA := hA.AvailableCommands(); len(cmdsA) != 1 || cmdsA[0].Name != "cmd-"+hA.SessionID {
		t.Fatalf("session A idle commands = %+v, want cmd-%s", cmdsA, hA.SessionID)
	}
	if cmdsB := hB.AvailableCommands(); len(cmdsB) != 1 || cmdsB[0].Name != "cmd-"+hB.SessionID {
		t.Fatalf("session B idle commands = %+v, want cmd-%s", cmdsB, hB.SessionID)
	}

	// EvictWorkdir(dirA) must close ONLY session A and keep the shared process + session B alive.
	if err := pool.EvictWorkdir(dirA); err != nil {
		t.Fatalf("EvictWorkdir(dirA): %v", err)
	}
	keys := pool.SessionKeys()
	if !slices.Equal(keys, []string{hB.Key}) {
		t.Fatalf("after EvictWorkdir(dirA), keys = %v, want [%s]", keys, hB.Key)
	}
	if !hB.Alive() {
		t.Fatalf("shared process died when only sibling workdir A was evicted")
	}

	// EvictWorkdir(dirB) closes the final session and stops the shared process.
	if err := pool.EvictWorkdir(dirB); err != nil {
		t.Fatalf("EvictWorkdir(dirB): %v", err)
	}
	if hB.Alive() {
		t.Fatalf("shared process stayed alive after final session was evicted")
	}
}

func TestConnForeignSessionRequestNotMisroutedToUnscoped(t *testing.T) {
	srvR, clientW := io.Pipe()
	clientR, srvW := io.Pipe()
	defer func() {
		_ = srvR.Close()
		_ = clientW.Close()
		_ = clientR.Close()
		_ = srvW.Close()
	}()

	conn := NewConn("mux req isolation", clientW, clientR)
	defer conn.Close()

	var writeMu sync.Mutex
	send := func(v any) {
		data, _ := json.Marshal(v)
		writeMu.Lock()
		_, _ = srvW.Write(append(data, '\n'))
		writeMu.Unlock()
	}

	gotMethodNotFound := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(srvR)
		var newReqID json.RawMessage
		for scanner.Scan() {
			var msg WireMessage
			if json.Unmarshal(scanner.Bytes(), &msg) != nil {
				continue
			}
			if msg.Method == "session/new" {
				newReqID = append(json.RawMessage(nil), msg.ID...)
				// Send a server-initiated request carrying a foreign unregistered sessionId.
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      999,
					"method":  "session/request_permission",
					"params":  map[string]any{"sessionId": "foreign-unregistered"},
				})
				continue
			}
			if msg.Method == "" && string(msg.ID) == "999" {
				gotMethodNotFound <- msg.Error != nil && msg.Error.Code == -32601
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      newReqID,
					"result":  map[string]any{"sessionId": "sess-new-1"},
				})
			}
		}
	}()

	var sawForeignRequest bool
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := conn.Call(ctx, "session/new", map[string]any{"cwd": "/tmp", "mcpServers": []any{}}, func(m WireMessage) error {
		if m.Method == "session/request_permission" {
			sawForeignRequest = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("session/new failed: %v", err)
	}
	if ExtractSessionID(resp.Result) != "sess-new-1" {
		t.Fatalf("unexpected sessionId: %s", resp.Result)
	}
	if sawForeignRequest {
		t.Fatal("foreign session-scoped server request was misrouted to unscoped session/new caller")
	}
	select {
	case ok := <-gotMethodNotFound:
		if !ok {
			t.Fatal("expected -32601 reply to foreign unregistered session request")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for -32601 reply")
	}
}

func TestProbeAndWaitSessionUpdateReplyMethodNotFoundToServerRequests(t *testing.T) {
	srvR, clientW := io.Pipe()
	clientR, srvW := io.Pipe()
	defer func() {
		_ = srvR.Close()
		_ = clientW.Close()
		_ = clientR.Close()
		_ = srvW.Close()
	}()

	conn := NewConn("probe req reply", clientW, clientR)
	defer conn.Close()

	var writeMu sync.Mutex
	send := func(v any) {
		data, _ := json.Marshal(v)
		writeMu.Lock()
		_, _ = srvW.Write(append(data, '\n'))
		writeMu.Unlock()
	}

	repliedToOpenReq := make(chan bool, 1)
	repliedToWaitReq := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(srvR)
		var openReqID json.RawMessage
		for scanner.Scan() {
			var msg WireMessage
			if json.Unmarshal(scanner.Bytes(), &msg) != nil {
				continue
			}
			switch msg.Method {
			case "session/new":
				openReqID = append(json.RawMessage(nil), msg.ID...)
				// Server-initiated connection-level request BEFORE responding to session/new.
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      701,
					"method":  "fs/read_text_file",
					"params":  map[string]any{"path": "/etc/hosts"},
				})
			case "session/close":
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})
			case "":
				if string(msg.ID) == "701" {
					repliedToOpenReq <- msg.Error != nil && msg.Error.Code == -32601
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      openReqID,
						"result":  map[string]any{"sessionId": "probe-s1"},
					})
					// Server-initiated session request during WaitSessionUpdate grace wait.
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      702,
						"method":  "session/request_permission",
						"params":  map[string]any{"sessionId": "probe-s1"},
					})
				} else if string(msg.ID) == "702" {
					repliedToWaitReq <- msg.Error != nil && msg.Error.Code == -32601
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": "probe-s1",
							"update": map[string]any{
								"sessionUpdate":     "available_commands_update",
								"availableCommands": []map[string]any{{"name": "grill-me", "description": "Plan"}},
							},
						},
					})
				}
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, cmds, err := ProbeSessionMetaFromConn(ctx, conn, Capabilities{CloseSession: true}, "/tmp", nil, time.Second)
	if err != nil {
		t.Fatalf("ProbeSessionMetaFromConn: %v", err)
	}
	if len(cmds) != 1 || cmds[0].Name != "grill-me" {
		t.Fatalf("cmds = %+v, want [grill-me]", cmds)
	}
	if !<-repliedToOpenReq {
		t.Fatal("expected -32601 reply to server request during session/new probe")
	}
	if !<-repliedToWaitReq {
		t.Fatal("expected -32601 reply to server request during WaitSessionUpdate")
	}
}

func TestSessionPoolMultiplexConcurrentNewIsolatesPreResponseUpdates(t *testing.T) {
	pool, err := NewSessionPool(PoolConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()

	dirA := t.TempDir()
	dirB := t.TempDir()
	procFP := SessionFingerprint("mux-pre-open-shared")

	makeSpec := func(cwd string) SessionSpec {
		return SessionSpec{
			Process: ProcessSpec{
				Label:   "mux pre-open fake",
				Binary:  os.Args[0],
				Args:    []string{"-test.run=^TestHelperMuxFakeACPServer$"},
				Env:     append(os.Environ(), "RAILGRID_MUX_FAKE_ACP=1", "RAILGRID_MUX_PRE_OPEN_UPDATES=1"),
				Workdir: cwd,
			},
			Cwd:                cwd,
			Fingerprint:        SessionFingerprint("sess", cwd),
			ProcessFingerprint: procFP,
			SupportsMultiplex:  true,
		}
	}

	ctx := context.Background()
	var (
		wg             sync.WaitGroup
		hA, hB         *SessionHandle
		errA, errB     error
		leakedUpdateMu sync.Mutex
		leakedUpdates  int
	)
	openHandle := func(m WireMessage) error {
		if m.Method == "session/update" {
			leakedUpdateMu.Lock()
			leakedUpdates++
			leakedUpdateMu.Unlock()
		}
		return nil
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		hA, _, errA = pool.Acquire(ctx, "", makeSpec(dirA), openHandle)
	}()
	go func() {
		defer wg.Done()
		hB, _, errB = pool.Acquire(ctx, "", makeSpec(dirB), openHandle)
	}()
	wg.Wait()
	if errA != nil || errB != nil {
		t.Fatalf("concurrent Acquire failed: errA=%v errB=%v", errA, errB)
	}
	defer pool.Release(hA.Key, true)
	defer pool.Release(hB.Key, true)

	if leakedUpdates != 0 {
		t.Fatalf("expected 0 raw session/update frames leaked to openHandle before sessionId known, got %d", leakedUpdates)
	}
	if hA.PID() != hB.PID() {
		t.Fatalf("expected shared PID: %d vs %d", hA.PID(), hB.PID())
	}
	if cmdsA := hA.AvailableCommands(); len(cmdsA) != 1 || cmdsA[0].Name != "pre-"+hA.SessionID {
		t.Fatalf("hA commands = %+v, want [pre-%s]", cmdsA, hA.SessionID)
	}
	if cmdsB := hB.AvailableCommands(); len(cmdsB) != 1 || cmdsB[0].Name != "pre-"+hB.SessionID {
		t.Fatalf("hB commands = %+v, want [pre-%s]", cmdsB, hB.SessionID)
	}
}
