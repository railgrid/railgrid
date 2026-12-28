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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// TestHelperFakeACPServer runs as a subprocess when RAILGRID_FAKE_ACP=1.
// It speaks minimal ACP JSON-RPC 2.0 over stdin/stdout so pool tests work
// cross-platform without shell scripts or external binaries.
func TestHelperFakeACPServer(t *testing.T) {
	if os.Getenv("RAILGRID_FAKE_ACP") != "1" {
		return
	}
	var (
		writeMu   sync.Mutex
		initCount int
		newCount  int
		resCount  int
		mcpURL    string
		mcpAuth   string
		sessionID = "fake-sess-1"
		mode      = "default"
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
			initCount++
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentCapabilities": map[string]any{
						"sessionCapabilities": map[string]any{
							"resume":       map[string]any{},
							"systemPrompt": map[string]any{},
						},
					},
				},
			})
		case "session/new", "session/resume":
			if req.Method == "session/new" {
				newCount++
			} else {
				resCount++
				var p struct {
					SessionID string `json:"sessionId"`
				}
				_ = json.Unmarshal(req.Params, &p)
				if p.SessionID != "" {
					sessionID = p.SessionID
				}
			}
			var p struct {
				MCPServers []struct {
					Name    string `json:"name"`
					URL     string `json:"url"`
					Headers []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"headers"`
				} `json:"mcpServers"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if len(p.MCPServers) > 0 {
				mcpURL = p.MCPServers[0].URL
				for _, h := range p.MCPServers[0].Headers {
					if strings.EqualFold(h.Name, "Authorization") {
						mcpAuth = h.Value
					}
				}
			}
			if req.Method == "session/new" && os.Getenv("FAKE_POOL_OPEN_TITLE") != "" && mcpAuth != "" {
				tok := strings.TrimPrefix(mcpAuth, "Bearer ")
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "session_info_update",
							"title":         "Open " + tok + " Title",
						},
					},
				})
				// A trailing foreign-session update must NOT overwrite the matching title.
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "foreign-other",
						"update": map[string]any{
							"sessionUpdate": "session_info_update",
							"title":         "Foreign Clobber Attempt",
						},
					},
				})
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"sessionId": sessionID,
					"configOptions": []map[string]any{
						{
							"id":           "mode",
							"name":         "Mode",
							"category":     "mode",
							"currentValue": mode,
							"options":      []map[string]any{{"value": "default"}, {"value": "plan"}},
						},
					},
					"availableCommands": []map[string]any{
						{"name": "plan", "description": "Plan before editing", "input": map[string]any{"hint": "task"}},
					},
				},
			})
		case "session/set_config_option":
			var p struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.ConfigID == "mode" {
				mode = p.Value
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"configOptions": []map[string]any{
						{
							"id":           "mode",
							"name":         "Mode",
							"category":     "mode",
							"currentValue": mode,
							"options":      []map[string]any{{"value": "default"}, {"value": "plan"}},
						},
					},
				},
			})
		case "session/prompt":
			var p struct {
				Prompt []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(req.Params, &p)
			text := ""
			if len(p.Prompt) > 0 {
				text = p.Prompt[0].Text
			}
			switch text {
			case "emit-idle-secret-title":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
				go func() {
					time.Sleep(30 * time.Millisecond)
					secret := strings.TrimPrefix(mcpAuth, "Bearer ")
					if secret == "" {
						secret = "sk-idle-secret-boundary-token"
					}
					prefix := strings.Repeat("a", maxSessionTitleRunes-10) + " "
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sessionID,
							"update": map[string]any{
								"sessionUpdate": "session_info_update",
								"title":         prefix + secret,
							},
						},
					})
				}()
			case "emit-idle":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
				go func() {
					time.Sleep(30 * time.Millisecond)
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sessionID,
							"update": map[string]any{
								"sessionUpdate": "config_option_update",
								"configOptions": []map[string]any{
									{
										"id":           "mode",
										"category":     "mode",
										"currentValue": "plan",
										"options":      []map[string]any{{"value": "default"}, {"value": "plan"}},
									},
								},
							},
						},
					})
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sessionID,
							"update": map[string]any{
								"sessionUpdate": "available_commands_update",
								"availableCommands": []map[string]any{
									{"name": "review", "description": "Review changes"},
								},
							},
						},
					})
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sessionID,
							"update": map[string]any{
								"sessionUpdate": "current_mode_update",
								"currentModeId": "plan",
							},
						},
					})
				}()
			case "call-mcp":
				status := "no-url"
				if mcpURL != "" {
					httpReq, _ := http.NewRequest(http.MethodGet, mcpURL, nil)
					httpReq.Header.Set("Authorization", mcpAuth)
					resp, err := http.DefaultClient.Do(httpReq)
					if err != nil {
						status = "err:" + err.Error()
					} else {
						body, _ := io.ReadAll(resp.Body)
						_ = resp.Body.Close()
						status = fmt.Sprintf("%d:%s", resp.StatusCode, string(body))
					}
				}
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": status},
						},
					},
				})
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
			default:
				summary := fmt.Sprintf("init=%d new=%d resume=%d mode=%s", initCount, newCount, resCount, mode)
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": summary},
						},
					},
				})
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
			}
		default:
			if HasID(req.ID) {
				send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
			}
		}
	}
	os.Exit(0)
}

func fakePoolSpec(workdir, fingerprint string, mcpServers []harness.MCPServer) SessionSpec {
	return SessionSpec{
		Process: ProcessSpec{
			Label:   "fake ACP",
			Binary:  os.Args[0],
			Args:    []string{"-test.run=^TestHelperFakeACPServer$"},
			Env:     append(os.Environ(), "RAILGRID_FAKE_ACP=1"),
			Workdir: workdir,
		},
		Cwd:          workdir,
		Fingerprint:  fingerprint,
		MCPServers:   mcpServers,
		SystemPrompt: "test system prompt",
	}
}

func runFakePrompt(t *testing.T, ctx context.Context, h *SessionHandle, text string) string {
	t.Helper()
	var out strings.Builder
	_, err := h.Conn.Call(ctx, "session/prompt", map[string]any{
		"sessionId": h.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": text}},
	}, func(msg WireMessage) error {
		if msg.Method == "session/update" {
			var p struct {
				Update json.RawMessage `json:"update"`
			}
			if json.Unmarshal(msg.Params, &p) == nil {
				out.WriteString(ExtractUpdateText(p.Update))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("prompt %q failed: %v", text, err)
	}
	h.MarkPrompted()
	return out.String()
}

func TestSessionPoolWarmReuseConfigAndIdleUpdates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var mu sync.Mutex
	now := time.Unix(1000, 0)
	pool, err := NewSessionPool(PoolConfig{
		IdleTTL:      10 * time.Minute,
		MaxSessions:  4,
		ReapInterval: time.Hour,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
	})
	if err != nil {
		t.Fatalf("NewSessionPool: %v", err)
	}
	defer func() { _ = pool.Close() }()

	workdir := t.TempDir()
	spec := fakePoolSpec(workdir, "fp-1", nil)

	// Turn 1: cold start.
	h1, reused, err := pool.Acquire(ctx, "t-1", spec, nil)
	if err != nil || reused {
		t.Fatalf("Acquire 1: reused=%v err=%v", reused, err)
	}
	if h1.CurrentMode() != "default" {
		t.Fatalf("initial mode = %q, want default", h1.CurrentMode())
	}
	if cmds := h1.AvailableCommands(); len(cmds) != 1 || cmds[0].Name != "plan" || cmds[0].InputHint != "task" {
		t.Fatalf("initial commands = %+v", cmds)
	}

	// Concurrent acquire returns ErrSessionBusy.
	if _, _, err := pool.Acquire(ctx, "t-1", spec, nil); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("concurrent Acquire = %v, want ErrSessionBusy", err)
	}

	// SetConfigOptionIfChanged skips redundant RPC and sends when changed.
	if changed, _, err := h1.SetConfigOptionIfChanged(ctx, "mode", "default", nil); err != nil || changed {
		t.Fatalf("redundant SetConfigOptionIfChanged = (%v, %v), want (false, nil)", changed, err)
	}
	if changed, _, err := h1.SetConfigOptionIfChanged(ctx, "mode", "plan", nil); err != nil || !changed || h1.CurrentMode() != "plan" {
		t.Fatalf("changed SetConfigOptionIfChanged = (%v, %v, mode=%q)", changed, err, h1.CurrentMode())
	}
	if changed, _, err := h1.SetConfigOptionIfChanged(ctx, "mode", "default", nil); err != nil || !changed {
		t.Fatalf("reset SetConfigOptionIfChanged = (%v, %v)", changed, err)
	}

	pid1 := h1.PID()
	out1 := runFakePrompt(t, ctx, h1, "hello")
	if out1 != "init=1 new=1 resume=0 mode=default" {
		t.Fatalf("out1 = %q", out1)
	}

	// Trigger idle notifications while released.
	runFakePrompt(t, ctx, h1, "emit-idle")
	pool.Release("t-1", true)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h1.CurrentMode() == "plan" && len(h1.AvailableCommands()) == 1 && h1.AvailableCommands()[0].Name == "review" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if h1.CurrentMode() != "plan" || len(h1.AvailableCommands()) != 1 || h1.AvailableCommands()[0].Name != "review" {
		t.Fatalf("idle updates did not apply: mode=%q cmds=%+v", h1.CurrentMode(), h1.AvailableCommands())
	}

	// Turn 2: warm reuse keeps exact same PID and does not re-initialize or re-open.
	h2, reused, err := pool.Acquire(ctx, "t-1", spec, nil)
	if err != nil || !reused || h2.PID() != pid1 {
		t.Fatalf("Acquire 2: reused=%v pid=%d/%d err=%v", reused, h2.PID(), pid1, err)
	}
	out2 := runFakePrompt(t, ctx, h2, "hello again")
	if out2 != "init=1 new=1 resume=0 mode=default" {
		t.Fatalf("out2 = %q", out2)
	}
	pool.Release("t-1", true)

	// Fingerprint mismatch recycles process and calls session/resume with persisted SessionID.
	h3, reused, err := pool.Acquire(ctx, "t-1", fakePoolSpec(workdir, "fp-2", nil), nil)
	if err != nil || reused || h3.PID() == pid1 {
		t.Fatalf("Acquire fingerprint change: reused=%v pid=%d/%d err=%v", reused, h3.PID(), pid1, err)
	}
	out3 := runFakePrompt(t, ctx, h3, "after-recycle")
	if out3 != "init=1 new=0 resume=1 mode=default" {
		t.Fatalf("out3 = %q", out3)
	}
	pid3 := h3.PID()
	pool.Release("t-1", true)

	// Kill child while idle; next Acquire recovers cleanly via session/resume.
	_ = h3.Process.Cmd.Process.Kill()
	select {
	case <-h3.Conn.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for killed child Conn.Done")
	}
	h4, reused, err := pool.Acquire(ctx, "t-1", fakePoolSpec(workdir, "fp-2", nil), nil)
	if err != nil || reused || h4.PID() == pid3 {
		t.Fatalf("Acquire after crash: reused=%v pid=%d/%d err=%v", reused, h4.PID(), pid3, err)
	}
	out4 := runFakePrompt(t, ctx, h4, "after-crash")
	if out4 != "init=1 new=0 resume=1 mode=default" {
		t.Fatalf("out4 = %q", out4)
	}
	pool.Release("t-1", true)

	// Idle TTL eviction.
	mu.Lock()
	now = now.Add(11 * time.Minute)
	mu.Unlock()
	if reaped := pool.Reap(); reaped != 1 {
		t.Fatalf("Reap = %d, want 1", reaped)
	}
	if len(pool.SessionKeys()) != 0 {
		t.Fatalf("expected empty pool after Reap, got %v", pool.SessionKeys())
	}
}

func TestSessionPoolMCPTokenRotationAndLRUEviction(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var authSeq atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		authSeq.Store(auth)
		_, _ = w.Write([]byte(auth))
	}))
	defer upstream.Close()

	pool, err := NewSessionPool(PoolConfig{
		IdleTTL:        10 * time.Minute,
		MaxSessions:    2,
		ReapInterval:   time.Hour,
		EnableMCPProxy: true,
	})
	if err != nil {
		t.Fatalf("NewSessionPool: %v", err)
	}
	defer func() { _ = pool.Close() }()

	workdir := t.TempDir()
	spec1 := fakePoolSpec(workdir, "fp-mcp", []harness.MCPServer{
		{Name: "ws", URL: upstream.URL + "/mcp", Token: "tok-turn-1"},
	})
	h1, reused, err := pool.Acquire(ctx, "s-mcp", spec1, nil)
	if err != nil || reused {
		t.Fatalf("Acquire 1: reused=%v err=%v", reused, err)
	}
	if got := runFakePrompt(t, ctx, h1, "call-mcp"); got != "200:Bearer tok-turn-1" {
		t.Fatalf("turn 1 MCP result = %q, want 200:Bearer tok-turn-1", got)
	}
	pid := h1.PID()
	pool.Release("s-mcp", true)

	// Rotate MCP token on Turn 2 while reusing the exact same ACP PID.
	spec2 := fakePoolSpec(workdir, "fp-mcp", []harness.MCPServer{
		{Name: "ws", URL: upstream.URL + "/mcp", Token: "tok-turn-2"},
	})
	h2, reused, err := pool.Acquire(ctx, "s-mcp", spec2, nil)
	if err != nil || !reused || h2.PID() != pid {
		t.Fatalf("Acquire 2: reused=%v pid=%d/%d err=%v", reused, h2.PID(), pid, err)
	}
	if got := runFakePrompt(t, ctx, h2, "call-mcp"); got != "200:Bearer tok-turn-2" {
		t.Fatalf("turn 2 MCP result = %q, want 200:Bearer tok-turn-2", got)
	}
	pool.Release("s-mcp", true)

	// Fill MaxSessions=2 and acquire a 3rd session -> oldest idle (s-mcp) is evicted.
	hB, _, err := pool.Acquire(ctx, "s-b", fakePoolSpec(workdir, "fp-b", nil), nil)
	if err != nil {
		t.Fatalf("Acquire s-b: %v", err)
	}
	pool.Release("s-b", true)
	hC, _, err := pool.Acquire(ctx, "s-c", fakePoolSpec(workdir, "fp-c", nil), nil)
	if err != nil {
		t.Fatalf("Acquire s-c: %v", err)
	}
	pool.Release("s-c", true)

	keys := pool.SessionKeys()
	if len(keys) != 2 || keys[0] != "s-b" || keys[1] != "s-c" {
		t.Fatalf("after LRU eviction keys = %v, want [s-b s-c] (hB=%d hC=%d)", keys, hB.PID(), hC.PID())
	}
}

func TestSessionPoolEmptyKeyAutoKeysAndRotatesProxySecret(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Header.Get("Authorization")))
	}))
	defer upstream.Close()

	pool, err := NewSessionPool(PoolConfig{
		IdleTTL:        10 * time.Minute,
		MaxSessions:    2,
		ReapInterval:   time.Hour,
		EnableMCPProxy: true,
	})
	if err != nil {
		t.Fatalf("NewSessionPool: %v", err)
	}
	defer func() { _ = pool.Close() }()

	workdir := t.TempDir()
	h1, reused, err := pool.Acquire(ctx, "", fakePoolSpec(workdir, "fp-auto", []harness.MCPServer{
		{Name: "ws", URL: upstream.URL + "/mcp", Token: "tok-a"},
	}), nil)
	if err != nil || reused {
		t.Fatalf("Acquire empty key: reused=%v err=%v", reused, err)
	}
	if h1.Key != h1.SessionID || h1.ProxyKey == "" || h1.ProxyKey == h1.SessionID {
		t.Fatalf("unexpected keys on auto-keyed handle: key=%q sessionID=%q proxyKey=%q", h1.Key, h1.SessionID, h1.ProxyKey)
	}
	if got := runFakePrompt(t, ctx, h1, "call-mcp"); got != "200:Bearer tok-a" {
		t.Fatalf("turn 1 MCP = %q, want 200:Bearer tok-a", got)
	}
	pid := h1.PID()
	pool.Release(h1.Key, true)

	// Turn 2 acquires by returned SessionID and rotates the upstream token via ProxyKey.
	h2, reused, err := pool.Acquire(ctx, h1.SessionID, fakePoolSpec(workdir, "fp-auto", []harness.MCPServer{
		{Name: "ws", URL: upstream.URL + "/mcp", Token: "tok-b"},
	}), nil)
	if err != nil || !reused || h2.PID() != pid {
		t.Fatalf("Acquire by SessionID: reused=%v pid=%d/%d err=%v", reused, h2.PID(), pid, err)
	}
	if got := runFakePrompt(t, ctx, h2, "call-mcp"); got != "200:Bearer tok-b" {
		t.Fatalf("turn 2 MCP = %q, want 200:Bearer tok-b", got)
	}
	pool.Release(h2.Key, true)
}

func TestSessionPoolEvictWorkdirAdditionalDirsAndIdleClearsProxy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	pool, err := NewSessionPool(PoolConfig{
		IdleTTL:        10 * time.Minute,
		MaxSessions:    2,
		ReapInterval:   time.Hour,
		EnableMCPProxy: true,
	})
	if err != nil {
		t.Fatalf("NewSessionPool: %v", err)
	}
	defer func() { _ = pool.Close() }()

	workdir := t.TempDir()
	extraDir := t.TempDir()
	spec := fakePoolSpec(workdir, "fp-evict", []harness.MCPServer{
		{Name: "ws", URL: upstream.URL + "/mcp", Token: "tok-evict"},
	})
	spec.AdditionalDirs = []string{extraDir}
	h, _, err := pool.Acquire(ctx, "s-evict", spec, nil)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	proxyURL := pool.mcpProxy.BaseURL() + "/mcp/" + h.ProxyKey + "/ws"
	proxyToken := h.ProxySecret
	pool.Release("s-evict", true)

	// Idle Release clears upstream MCP routes so stray calls receive 404.
	req, _ := http.NewRequest(http.MethodPost, proxyURL, nil)
	req.Header.Set("Authorization", "Bearer "+proxyToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("idle proxy call status = %d, want 404", resp.StatusCode)
	}

	// EvictWorkdir matches AdditionalDirs as well as Workdir.
	if err := pool.EvictWorkdir(extraDir); err != nil {
		t.Fatalf("EvictWorkdir(extraDir): %v", err)
	}
	if keys := pool.SessionKeys(); len(keys) != 0 {
		t.Fatalf("expected session evicted via AdditionalDirs, got %v", keys)
	}
}

func TestSessionPoolIdleTitleRedactionOpenDeferAndNoWarmReemit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := NewSessionPool(PoolConfig{
		IdleTTL:        10 * time.Minute,
		MaxSessions:    2,
		ReapInterval:   time.Hour,
		EnableMCPProxy: true,
	})
	if err != nil {
		t.Fatalf("NewSessionPool: %v", err)
	}
	defer func() { _ = pool.Close() }()

	workdir := t.TempDir()
	spec := fakePoolSpec(workdir, "fp-title", []harness.MCPServer{
		{Name: "ws", URL: "http://127.0.0.1:1/mcp", Token: "tok-upstream"},
	})
	spec.Process.Env = append(spec.Process.Env, "FAKE_POOL_OPEN_TITLE=1")

	extractTitles := func(events []harness.Event) []string {
		var titles []string
		for _, ev := range events {
			var data struct {
				Type  string `json:"type"`
				Title string `json:"title"`
			}
			if json.Unmarshal(ev.Data, &data) == nil && data.Type == "railgrid.session_title" {
				titles = append(titles, data.Title)
			}
		}
		return titles
	}

	// Turn 1: session_info_update during session/new must be deferred until after
	// "session" ready event and redacted with the proxy secret.
	var ev1 []harness.Event
	res1, err := RunTurn(ctx, TurnSpec{
		Pool:       pool,
		SessionKey: "s-title",
		Session:    spec,
		State: &RunState{
			ShortName: "fake",
			AttemptID: "att-1",
			Emit: func(ev harness.Event) error {
				ev1 = append(ev1, ev)
				return nil
			},
		},
		RawInstructions: "emit-idle-secret-title",
	})
	if err != nil || res1.Phase != "completed" {
		t.Fatalf("turn 1: res=%+v err=%v", res1, err)
	}
	if len(ev1) < 2 || ev1[0].Type != "session" {
		t.Fatalf("expected session event before deferred title, got %+v", ev1)
	}
	t1 := extractTitles(ev1)
	if len(t1) != 1 || t1[0] != "Open [redacted] Title" {
		t.Fatalf("turn 1 titles = %q, want [Open [redacted] Title]", t1)
	}

	// Wait for idle boundary-straddling secret title to be cached.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h, ok := pool.entries["s-title"]; ok && h.handle.PendingSessionTitle() != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if h, ok := pool.entries["s-title"]; !ok || h.handle.PendingSessionTitle() == "" {
		t.Fatal("timed out waiting for idle pending session title")
	}

	// Turn 2: flushes idle title with full redaction BEFORE 120-rune truncation.
	var ev2 []harness.Event
	res2, err := RunTurn(ctx, TurnSpec{
		Pool:       pool,
		SessionKey: "s-title",
		Session:    spec,
		State: &RunState{
			ShortName: "fake",
			AttemptID: "att-2",
			Emit: func(ev harness.Event) error {
				ev2 = append(ev2, ev)
				return nil
			},
		},
		RawInstructions: "hello",
	})
	if err != nil || res2.Phase != "completed" {
		t.Fatalf("turn 2: res=%+v err=%v", res2, err)
	}
	t2 := extractTitles(ev2)
	wantBoundary := strings.Repeat("a", maxSessionTitleRunes-10) + " [redacte…"
	if len(t2) != 1 || t2[0] != wantBoundary {
		t.Fatalf("turn 2 titles = %q, want [%q]", t2, wantBoundary)
	}

	// Turn 3: warm reuse with no new idle title must NOT re-emit railgrid.session_title.
	var ev3 []harness.Event
	res3, err := RunTurn(ctx, TurnSpec{
		Pool:       pool,
		SessionKey: "s-title",
		Session:    spec,
		State: &RunState{
			ShortName: "fake",
			AttemptID: "att-3",
			Emit: func(ev harness.Event) error {
				ev3 = append(ev3, ev)
				return nil
			},
		},
		RawInstructions: "hello again",
	})
	if err != nil || res3.Phase != "completed" {
		t.Fatalf("turn 3: res=%+v err=%v", res3, err)
	}
	if t3 := extractTitles(ev3); len(t3) != 0 {
		t.Fatalf("expected no redundant title emit on warm turn 3, got %q", t3)
	}

	// Verify RecordPendingTitle revert (A -> B -> A) clears stale pendingTitle
	// and SessionTitle() prefers pendingTitle over emittedTitle.
	h := &SessionHandle{}
	h.MarkSessionTitleEmitted("Title A")
	h.RecordPendingTitle("Title B")
	if got := h.SessionTitle(); got != "Title B" {
		t.Fatalf("SessionTitle() = %q, want pending Title B", got)
	}
	h.RecordPendingTitle("Title A")
	if got := h.PendingSessionTitle(); got != "" {
		t.Fatalf("PendingSessionTitle() after revert = %q, want empty", got)
	}
	if got := h.SessionTitle(); got != "Title A" {
		t.Fatalf("SessionTitle() after revert = %q, want Title A", got)
	}
}

func TestSessionPoolZeroTurnRecycleUsesNewSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := NewSessionPool(PoolConfig{
		IdleTTL:      10 * time.Minute,
		MaxSessions:  4,
		ReapInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewSessionPool: %v", err)
	}
	defer func() { _ = pool.Close() }()

	workdir := t.TempDir()
	spec1 := fakePoolSpec(workdir, "fp-open", nil)
	info, err := pool.OpenOrAttach(ctx, "", spec1, nil, "", 0, nil)
	if err != nil || info.SessionID == "" {
		t.Fatalf("OpenOrAttach: info=%+v err=%v", info, err)
	}

	// Changing fingerprint on a 0-turn pre-opened handle must open a fresh
	// session/new (resume=0), not attempt session/resume on an un-prompted ID.
	spec2 := fakePoolSpec(workdir, "fp-turn-1", nil)
	h, reused, err := pool.Acquire(ctx, info.SessionID, spec2, nil)
	if err != nil || reused {
		t.Fatalf("Acquire after fingerprint mismatch: reused=%v err=%v", reused, err)
	}
	defer pool.Release(h.Key, true)
	out := runFakePrompt(t, ctx, h, "hello")
	if out != "init=1 new=1 resume=0 mode=default" {
		t.Fatalf("expected fresh session/new (resume=0), got %q", out)
	}
}

func TestEvictWorkdirActiveSharedSessionDefersCloseToRelease(t *testing.T) {
	ctx := context.Background()
	pool, err := NewSessionPool(PoolConfig{
		IdleTTL:      10 * time.Minute,
		MaxSessions:  4,
		ReapInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewSessionPool: %v", err)
	}
	defer func() { _ = pool.Close() }()

	workdir := t.TempDir()
	spec := fakePoolSpec(workdir, "fp-shared", nil)
	spec.SupportsMultiplex = true
	h, _, err := pool.Acquire(ctx, "", spec, nil)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := pool.EvictWorkdir(workdir); err != nil {
		t.Fatalf("EvictWorkdir: %v", err)
	}
	pool.mu.Lock()
	entry := pool.entries[h.Key]
	marked := entry != nil && entry.evictOnRelease
	pool.mu.Unlock()
	if !marked {
		t.Fatal("expected active shared session entry to stay tracked with evictOnRelease=true")
	}
	pool.Release(h.Key, true)
	pool.mu.Lock()
	_, stillPresent := pool.entries[h.Key]
	pool.mu.Unlock()
	if stillPresent {
		t.Fatal("expected session marked evictOnRelease to be removed and closed on Release")
	}
}

func TestSessionPoolZeroTurnRecycleReservesKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := NewSessionPool(PoolConfig{
		IdleTTL:      10 * time.Minute,
		MaxSessions:  4,
		ReapInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewSessionPool: %v", err)
	}
	defer func() { _ = pool.Close() }()

	workdir := t.TempDir()
	spec1 := fakePoolSpec(workdir, "fp-open", nil)
	info, err := pool.OpenOrAttach(ctx, "", spec1, nil, "", 0, nil)
	if err != nil || info.SessionID == "" {
		t.Fatalf("OpenOrAttach: info=%+v err=%v", info, err)
	}

	// Hold a coldStart lock during recycle so we can test a concurrent Acquire(ctx, key).
	entered := make(chan struct{})
	release := make(chan struct{})
	spec2 := fakePoolSpec(workdir, "fp-turn-1", nil)
	spec2.ColdStartLock = func(context.Context) (func(), error) {
		close(entered)
		<-release
		return func() {}, nil
	}

	type acquireRes struct {
		h   *SessionHandle
		err error
	}
	done := make(chan acquireRes, 1)
	go func() {
		h, _, err := pool.Acquire(ctx, info.SessionID, spec2, nil)
		done <- acquireRes{h: h, err: err}
	}()

	<-entered
	_, _, busyErr := pool.Acquire(ctx, info.SessionID, spec2, nil)
	close(release)

	res := <-done
	if res.err != nil {
		t.Fatalf("first Acquire during 0-turn recycle failed: %v", res.err)
	}
	pool.Release(res.h.Key, true)
	if !errors.Is(busyErr, ErrSessionBusy) {
		t.Fatalf("concurrent Acquire(ctx, key) err = %v, want ErrSessionBusy", busyErr)
	}
}

func TestSessionPoolRecyclesAfterIdleMCPCleared404(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Header.Get("Authorization")))
	}))
	defer upstream.Close()

	pool, err := NewSessionPool(PoolConfig{
		IdleTTL:        10 * time.Minute,
		MaxSessions:    2,
		ReapInterval:   time.Hour,
		EnableMCPProxy: true,
	})
	if err != nil {
		t.Fatalf("NewSessionPool: %v", err)
	}
	defer func() { _ = pool.Close() }()

	workdir := t.TempDir()
	spec1 := fakePoolSpec(workdir, "fp-mcp-recycle", []harness.MCPServer{
		{Name: "ws", URL: upstream.URL + "/mcp", Token: "tok-turn-1"},
	})
	h1, reused, err := pool.Acquire(ctx, "s-mcp-recycle", spec1, nil)
	if err != nil || reused {
		t.Fatalf("Acquire 1: reused=%v err=%v", reused, err)
	}
	if got := runFakePrompt(t, ctx, h1, "call-mcp"); got != "200:Bearer tok-turn-1" {
		t.Fatalf("turn 1 MCP result = %q, want 200:Bearer tok-turn-1", got)
	}
	pid := h1.PID()
	sessionID := h1.SessionID
	proxyKey := h1.ProxyKey
	proxySecret := h1.ProxySecret
	pool.Release("s-mcp-recycle", true)

	// Simulate an idle harness calling its cleared MCP proxy route between turns.
	idleURL := fmt.Sprintf("%s/mcp/%s/ws", pool.mcpProxy.BaseURL(), proxyKey)
	idleReq, err := http.NewRequestWithContext(ctx, http.MethodPost, idleURL, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	idleReq.Header.Set("Authorization", "Bearer "+proxySecret)
	idleResp, err := http.DefaultClient.Do(idleReq)
	if err != nil {
		t.Fatalf("idle MCP request: %v", err)
	}
	_ = idleResp.Body.Close()
	if idleResp.StatusCode != http.StatusNotFound {
		t.Fatalf("idle MCP request status = %d, want 404", idleResp.StatusCode)
	}

	// Same Fingerprint on Turn 2 must recycle the process and resume SessionID.
	spec2 := fakePoolSpec(workdir, "fp-mcp-recycle", []harness.MCPServer{
		{Name: "ws", URL: upstream.URL + "/mcp", Token: "tok-turn-2"},
	})
	h2, reused, err := pool.Acquire(ctx, "s-mcp-recycle", spec2, nil)
	if err != nil {
		t.Fatalf("Acquire 2: %v", err)
	}
	if reused {
		t.Fatalf("Acquire 2 unexpectedly reused poisoned PID %d after idle 404", pid)
	}
	if h2.PID() == pid {
		t.Fatalf("Acquire 2 kept same PID %d, want recycled process", pid)
	}
	if h2.SessionID != sessionID {
		t.Fatalf("Acquire 2 SessionID = %q, want %q", h2.SessionID, sessionID)
	}
	if got := runFakePrompt(t, ctx, h2, "call-mcp"); got != "200:Bearer tok-turn-2" {
		t.Fatalf("turn 2 MCP result = %q, want 200:Bearer tok-turn-2", got)
	}
	pool.Release("s-mcp-recycle", true)
}
