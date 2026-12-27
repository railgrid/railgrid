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

package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_FAKE_CLAUDE_ACP") != "1" {
		return
	}
	args := os.Args[1:]
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	os.Exit(runFakeClaudeACP(args))
}

func runFakeClaudeACP(args []string) int {
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("0.118.1")
		return 0
	}
	scenario := os.Getenv("FAKE_CLAUDE_SCENARIO")
	stateDir := os.Getenv("FAKE_CLAUDE_STATE_DIR")
	if stateDir != "" {
		if f, err := os.OpenFile(filepath.Join(stateDir, "spawns"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString("x")
			_ = f.Close()
		}
		_ = os.WriteFile(filepath.Join(stateDir, "env.json"), mustJSON(os.Environ()), 0o600)
		if home := os.Getenv("CLAUDE_CONFIG_DIR"); home == "" {
			home = os.Getenv("HOME")
			if home != "" {
				if _, err := os.Stat(filepath.Join(home, "host-auth-marker")); err == nil {
					_ = os.WriteFile(filepath.Join(stateDir, "saw-host-marker"), []byte("1"), 0o600)
				}
			}
		} else if _, err := os.Stat(filepath.Join(home, "host-auth-marker")); err == nil {
			_ = os.WriteFile(filepath.Join(stateDir, "saw-host-marker"), []byte("1"), 0o600)
		}
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 2<<20)
	var requests []map[string]any
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req map[string]any
		if json.Unmarshal([]byte(line), &req) != nil {
			return 2
		}
		requests = append(requests, req)
		if stateDir != "" {
			_ = os.WriteFile(filepath.Join(stateDir, "requests.json"), mustJSON(requests), 0o600)
		}
		method, _ := req["method"].(string)
		id := req["id"]
		switch method {
		case "initialize":
			caps := map[string]any{
				"loadSession": true,
				"auth":        map[string]any{"status": map[string]any{}},
				"sessionCapabilities": map[string]any{
					"resume":       map[string]any{},
					"options":      map[string]any{},
					"systemPrompt": map[string]any{"mode": map[string]any{"override": map[string]any{}}},
				},
			}
			if scenario == "load-only" {
				caps["sessionCapabilities"] = map[string]any{"options": map[string]any{}}
			}
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
				"protocolVersion":   1,
				"agentCapabilities": caps,
			}})
		case "auth/status":
			state := "unauthenticated"
			if scenario == "host-ready" {
				state = "authenticated"
			}
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"state": state}})
		case "session/options":
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": fakeClaudeOptions()})
		case "session/new", "session/resume", "session/load":
			if scenario == "gate-startup" && stateDir != "" {
				_ = os.WriteFile(filepath.Join(stateDir, "startup-entered"), []byte("1"), 0o600)
				gate := filepath.Join(stateDir, "startup-release")
				for i := 0; i < 400; i++ {
					if _, err := os.Stat(gate); err == nil {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			if scenario == "auth-error" {
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32000, "message": "Authentication required"}})
				continue
			}
			if method == "session/load" {
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params":  map[string]any{"sessionId": "claude-sess-1", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "text": "REPLAYED_OLD"}},
				})
			}
			res := fakeClaudeOptions()
			res["sessionId"] = "claude-sess-1"
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": res})
		case "session/set_config_option":
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
		case "session/prompt":
			if scenario == "session-title" {
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "claude-sess-1",
						"update": map[string]any{
							"sessionUpdate": "session_info_update",
							"title":         "Claude ACP Title",
						},
					},
				})
			}
			if scenario == "secret-leak" {
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "claude-sess-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "leaked sk-ant-secret and Bearer mcp-tok-secret"},
						},
					},
				})
			}
			if scenario == "mcp-permission" {
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      901,
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "claude-sess-1",
						"toolCall": map[string]any{
							"toolCallId": "tc-1",
							"title":      "mcp__docs__search",
							"rawInput":   map[string]any{"q": "hello"},
							"_meta":      map[string]any{"claudeCode": map[string]any{"toolName": "mcp__docs__search"}},
						},
						"options": []map[string]any{
							{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"},
							{"optionId": "reject_once", "name": "Deny", "kind": "reject_once"},
						},
					},
				})
				var permResp map[string]any
				if scanner.Scan() {
					_ = json.Unmarshal(scanner.Bytes(), &permResp)
					if stateDir != "" {
						_ = os.WriteFile(filepath.Join(stateDir, "perm1.json"), mustJSON(permResp), 0o600)
					}
				}
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      902,
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "claude-sess-1",
						"toolCall": map[string]any{
							"toolCallId": "tc-2",
							"title":      "mcp__docs__delete",
							"rawInput":   map[string]any{"id": "1"},
							"_meta":      map[string]any{"claudeCode": map[string]any{"toolName": "mcp__docs__delete"}},
						},
						"options": []map[string]any{
							{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"},
							{"optionId": "reject_once", "name": "Deny", "kind": "reject_once"},
						},
					},
				})
				if scanner.Scan() {
					_ = json.Unmarshal(scanner.Bytes(), &permResp)
					if stateDir != "" {
						_ = os.WriteFile(filepath.Join(stateDir, "perm2.json"), mustJSON(permResp), 0o600)
					}
				}
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      903,
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "claude-sess-1",
						"toolCall": map[string]any{
							"toolCallId": "tc-3",
							"title":      "mcp__docs__search",
							"rawInput":   map[string]any{"q": "spoofed-without-meta"},
						},
						"options": []map[string]any{
							{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"},
							{"optionId": "reject_once", "name": "Deny", "kind": "reject_once"},
						},
					},
				})
				if scanner.Scan() {
					_ = json.Unmarshal(scanner.Bytes(), &permResp)
					if stateDir != "" {
						_ = os.WriteFile(filepath.Join(stateDir, "perm3.json"), mustJSON(permResp), 0o600)
					}
				}
			}
			writeRPC(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "claude-sess-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "done from claude acp"},
					},
				},
			})
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
		}
	}
	return 0
}

func fakeClaudeOptions() map[string]any {
	return map[string]any{
		"modes": map[string]any{"currentModeId": "auto"},
		"configOptions": []map[string]any{
			{
				"id": "model", "category": "model", "currentValue": "default",
				"options": []map[string]any{
					{"value": "default", "name": "Default"},
					{"value": "opus", "name": "Opus 5.5"},
					{"value": "sonnet", "name": "Sonnet 5.5"},
				},
			},
			{
				"id": "effort", "category": "thought_level", "currentValue": "high",
				"options": []map[string]any{
					{"value": "default", "name": "Default"},
					{"value": "low", "name": "Low"},
					{"value": "medium", "name": "Medium"},
					{"value": "high", "name": "High"},
					{"value": "max", "name": "Max"},
				},
			},
		},
	}
}

func writeRPC(v any) {
	data, _ := json.Marshal(v)
	fmt.Println(string(data))
}

func mustJSON(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}

func makeFakeClaudeScript(t *testing.T, stateDir, scenario string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-claude-agent-acp")
	script := fmt.Sprintf("#!/bin/sh\nexport GO_WANT_FAKE_CLAUDE_ACP=1\nexport FAKE_CLAUDE_SCENARIO=%q\nexport FAKE_CLAUDE_STATE_DIR=%q\nexec %q -test.run=TestHelperProcess -- \"$@\"\n",
		scenario, stateDir, os.Args[0])
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake script: %v", err)
	}
	return bin
}

func TestClaudeProbeAndHostAuth(t *testing.T) {
	home := t.TempDir()
	stateDir := t.TempDir()
	bin := makeFakeClaudeScript(t, stateDir, "host-ready")
	adapter := New(Config{
		Binary:        bin,
		Home:          home,
		AllowHostAuth: true,
	})
	info, err := adapter.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !info.Ready || info.Version != "0.118.1" || info.HostAuth != "ready" {
		t.Fatalf("unexpected info: %+v", info)
	}
	if len(info.Models) != 2 || info.Models[0].ID != "opus" || !slices.Contains(info.Models[0].ReasoningEfforts, "max") {
		t.Fatalf("unexpected models: %+v", info.Models)
	}
	if got := adapter.(harness.HostAuthProber).ProbeHostAuth(context.Background()); got != "ready" {
		t.Fatalf("ProbeHostAuth = %q, want ready", got)
	}
}

func TestClaudeRunIsolationModesAndRedaction(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "host-auth-marker"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	workdir := t.TempDir()
	bin := makeFakeClaudeScript(t, stateDir, "secret-leak")
	adapter := New(Config{
		Binary:         bin,
		Home:           home,
		PermissionMode: PermissionAcceptEdits,
		AllowedTools:   []string{"Bash(git *)"},
		AllowHostAuth:  true,
	})
	var events []harness.Event
	res, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:       "att-1",
		Workdir:         workdir,
		Instructions:    "say hi",
		Model:           "sonnet",
		ReasoningEffort: "max",
		Credential: harness.Credential{
			Kind: harness.CredentialClaudeHost,
			MCPServers: []harness.MCPServer{
				{Name: "workspace", URL: "https://reserved.example", Token: "dropped-tok"},
				{Name: "docs", URL: "https://docs.example/mcp", Token: "mcp-tok-secret", AllowedTools: []string{"search"}},
			},
		},
	}, func(ev harness.Event) error {
		events = append(events, ev)
		return nil
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Phase != "completed" || res.SessionID != "claude-sess-1" {
		t.Fatalf("unexpected result: %+v", res)
	}
	// Verify secrets were redacted from emitted events.
	for _, ev := range events {
		if strings.Contains(ev.Message, "mcp-tok-secret") || strings.Contains(string(ev.Data), "mcp-tok-secret") {
			t.Fatalf("secret leaked in event: %+v", ev)
		}
	}
	// Verify session/new omits settingSources/strict-mcp-config/disable-slash-commands, sets mode=acceptEdits, effort=high, and drops "workspace".
	rawReqs, _ := os.ReadFile(filepath.Join(stateDir, "requests.json"))
	var reqs []map[string]any
	_ = json.Unmarshal(rawReqs, &reqs)
	var sawNew, sawMode, sawEffort bool
	for _, req := range reqs {
		switch req["method"] {
		case "session/new":
			sawNew = true
			params := req["params"].(map[string]any)
			mcps := params["mcpServers"].([]any)
			if len(mcps) != 1 || mcps[0].(map[string]any)["name"] != "docs" {
				t.Fatalf("unexpected mcpServers: %+v", mcps)
			}
			opts := params["_meta"].(map[string]any)["claudeCode"].(map[string]any)["options"].(map[string]any)
			if _, ok := opts["settingSources"]; ok {
				t.Fatalf("settingSources should not be forced: %+v", opts["settingSources"])
			}
			if opts["allowDangerouslySkipPermissions"] != false {
				t.Fatalf("allowDangerouslySkipPermissions = %v, want false", opts["allowDangerouslySkipPermissions"])
			}
			ea := opts["extraArgs"].(map[string]any)
			if _, ok := ea["strict-mcp-config"]; ok {
				t.Fatalf("unexpected strict-mcp-config in extraArgs: %+v", ea)
			}
			if _, ok := ea["disable-slash-commands"]; ok {
				t.Fatalf("unexpected disable-slash-commands in extraArgs: %+v", ea)
			}
			if _, ok := ea["no-chrome"]; !ok {
				t.Fatalf("missing no-chrome in extraArgs: %+v", ea)
			}
		case "session/set_config_option":
			p := req["params"].(map[string]any)
			if p["configId"] == "mode" && p["value"] == "acceptEdits" {
				sawMode = true
			}
			if p["configId"] == "effort" && p["value"] == "max" {
				sawEffort = true
			}
		}
	}
	if !sawNew || !sawMode || !sawEffort {
		t.Fatalf("missing expected RPCs: sawNew=%v sawMode=%v sawEffort=%v", sawNew, sawMode, sawEffort)
	}
}

func TestClaudePerToolMCPAllowlistAndLoadReplaySuppression(t *testing.T) {
	home := t.TempDir()
	stateDir := t.TempDir()
	workdir := t.TempDir()
	bin := makeFakeClaudeScript(t, stateDir, "mcp-permission")
	adapter := New(Config{Binary: bin, Home: home, AllowHostAuth: true})
	res, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:    "att-2",
		Workdir:      workdir,
		Instructions: "call docs",
		Credential: harness.Credential{
			Kind: harness.CredentialClaudeHost,
			MCPServers: []harness.MCPServer{
				{Name: "docs", URL: "https://docs.example/mcp", Token: "tok-1", AllowedTools: []string{"search"}},
			},
		},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("Run: res=%+v err=%v", res, err)
	}
	raw1, _ := os.ReadFile(filepath.Join(stateDir, "perm1.json"))
	raw2, _ := os.ReadFile(filepath.Join(stateDir, "perm2.json"))
	raw3, _ := os.ReadFile(filepath.Join(stateDir, "perm3.json"))
	if !strings.Contains(string(raw1), `"allow_once"`) {
		t.Fatalf("allowlisted MCP tool was not auto-allowed: %s", raw1)
	}
	if !strings.Contains(string(raw2), `"reject_once"`) {
		t.Fatalf("non-allowlisted MCP tool was not denied when unattended: %s", raw2)
	}
	if !strings.Contains(string(raw3), `"reject_once"`) {
		t.Fatalf("spoofed title without _meta toolName was not denied: %s", raw3)
	}

	// Verify session/load fallback suppresses replayed updates.
	loadState := t.TempDir()
	loadBin := makeFakeClaudeScript(t, loadState, "load-only")
	loadAdapter := New(Config{Binary: loadBin, Home: t.TempDir(), AllowHostAuth: true})
	var seen []string
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = loadAdapter.Run(ctx, harness.Launch{
		AttemptID:    "att-3",
		Workdir:      workdir,
		SessionID:    "claude-sess-1",
		Instructions: "continue",
		Credential:   harness.Credential{Kind: harness.CredentialClaudeHost},
	}, func(ev harness.Event) error {
		seen = append(seen, ev.Message)
		return nil
	})
	if err != nil {
		t.Fatalf("load-only Run: %v", err)
	}
	for _, msg := range seen {
		if strings.Contains(msg, "REPLAYED_OLD") {
			t.Fatalf("replayed session/load update leaked: %v", seen)
		}
	}
}

func TestClaudeHostAuthRefusedWhenDisabledAndAcceptsInteractiveHome(t *testing.T) {
	home := t.TempDir()
	bin := makeFakeClaudeScript(t, t.TempDir(), "host-ready")
	adapter := New(Config{Binary: bin, Home: home, AllowHostAuth: false})
	res, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:    "att-4",
		Workdir:      t.TempDir(),
		Instructions: "hi",
		Credential:   harness.Credential{Kind: harness.CredentialClaudeHost},
	}, nil)
	if err != nil || res.Phase != "failed" {
		t.Fatalf("expected failed refusal when AllowHostAuth=false, got res=%+v err=%v", res, err)
	}

	userConfig := t.TempDir()
	for _, f := range []string{"settings.json", "CLAUDE.md", "mcp.json"} {
		if err := os.WriteFile(filepath.Join(userConfig, f), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(userConfig, "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(userConfig, "linked-dir")); err != nil {
		t.Fatal(err)
	}
	interactiveAdapter := New(Config{Binary: bin, Home: userConfig, AllowHostAuth: true})
	if info, err := interactiveAdapter.Probe(context.Background()); err != nil || !info.Ready {
		t.Fatalf("expected interactive Claude home to be accepted, got info=%+v err=%v", info, err)
	}
}

func TestClaudeNativeHostAuthAndRejectsBYO(t *testing.T) {
	fakeUserHome := t.TempDir()
	t.Setenv("HOME", fakeUserHome)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	claudeDir := filepath.Join(fakeUserHome, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"tok"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeUserHome, ".claude.json"), []byte(`{"oauthAccount":{"email":"dev@example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	bin := makeFakeClaudeScript(t, stateDir, "basic")
	// Fake CLI verifies CLAUDE_CONFIG_DIR is unset for native host auth and exits non-zero
	// with no JSON so ProbeHostAuth also exercises the credential-file fallback path.
	fakeCLI := filepath.Join(t.TempDir(), "fake-claude")
	if err := os.WriteFile(fakeCLI, []byte("#!/bin/sh\nif [ -n \"$CLAUDE_CONFIG_DIR\" ]; then echo '{\"loggedIn\":false}'; exit 0; fi\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	adapter := New(Config{Binary: bin, CLIBinary: fakeCLI, AllowHostAuth: true}).(*Adapter)
	if got := adapter.ProbeHostAuth(context.Background()); got != "ready" {
		t.Fatalf("native ProbeHostAuth = %q, want ready", got)
	}
	// Verify native host-auth Run does not pass CLAUDE_CONFIG_DIR to the child process.
	hostRes, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:    "att-native-host",
		Workdir:      t.TempDir(),
		Instructions: "hi",
		Credential:   harness.Credential{Kind: harness.CredentialClaudeHost},
	}, nil)
	if err != nil || hostRes.Phase != "completed" {
		t.Fatalf("native host Run: res=%+v err=%v", hostRes, err)
	}
	var childEnv []string
	rawEnv, err := os.ReadFile(filepath.Join(stateDir, "env.json"))
	if err != nil {
		t.Fatalf("reading child env.json: %v", err)
	}
	if err := json.Unmarshal(rawEnv, &childEnv); err != nil {
		t.Fatalf("decoding child env.json: %v", err)
	}
	if env := envToMap(childEnv); env["CLAUDE_CONFIG_DIR"] != "" {
		t.Fatalf("native host child unexpectedly received CLAUDE_CONFIG_DIR=%q", env["CLAUDE_CONFIG_DIR"])
	}
	// Verify removed BYO credential kinds are refused.
	for _, kind := range []harness.CredentialKind{"claude-oauth", "claude-apikey"} {
		res, err := adapter.Run(context.Background(), harness.Launch{
			AttemptID:    "att-byo",
			Workdir:      t.TempDir(),
			Instructions: "hi",
			Credential:   harness.Credential{Kind: kind, Value: "sk-ant-byo"},
		}, nil)
		if err != nil || res.Phase != "needs_input" {
			t.Fatalf("expected non-host kind %q refusal, got res=%+v err=%v", kind, res, err)
		}
	}
}

func TestClaudeOversizedAccountFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude.json")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxClaudeJSONInspectBytes + 1024); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	sig1, oversized := claudeAccountSignature(path)
	if !oversized || !strings.HasPrefix(sig1, "2:") {
		t.Fatalf("oversized claudeAccountSignature = (%q, %v), want (\"2:...\", true)", sig1, oversized)
	}
	// Fallback must be indeterminate rather than falsely reporting login_required.
	if got, def := probeHostAuthCredentialFiles("", dir); def || got != "" {
		t.Fatalf("oversized probeHostAuthCredentialFiles = (%q, %v), want (\"\", false)", got, def)
	}
}

func TestAdapterSupportsSteer(t *testing.T) {
	var adapter harness.SteerCapable = (*Adapter)(nil)
	if !adapter.SupportsSteer() {
		t.Fatal("claude adapter must advertise SupportsSteer() == true")
	}
}

func TestClaudeNativeSystemPrompt(t *testing.T) {
	stateDir := t.TempDir()
	bin := makeFakeClaudeScript(t, stateDir, "basic")
	res, err := New(Config{Binary: bin, Home: t.TempDir(), AllowHostAuth: true}).Run(context.Background(), harness.Launch{
		AttemptID:    "att-sys",
		Workdir:      t.TempDir(),
		SystemPrompt: "You are Railgrid Claude.",
		Instructions: "Build a todo app.",
		Credential:   harness.Credential{Kind: harness.CredentialClaudeHost},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("Run: res=%+v err=%v", res, err)
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reqs []map[string]any
	if err := json.Unmarshal(raw, &reqs); err != nil {
		t.Fatal(err)
	}
	var foundNew, foundPrompt bool
	for _, r := range reqs {
		params, _ := r["params"].(map[string]any)
		switch r["method"] {
		case "session/new":
			foundNew = true
			sp, _ := params["systemPrompt"].(map[string]any)
			content, _ := sp["content"].([]any)
			if sp["mode"] != "append" || len(content) != 1 {
				t.Fatalf("unexpected session/new systemPrompt: %#v", params["systemPrompt"])
			}
			text, _ := content[0].(map[string]any)["text"].(string)
			if text != "You are Railgrid Claude." {
				t.Fatalf("systemPrompt = %q, want clean native prompt without clarification preamble", text)
			}
		case "session/prompt":
			foundPrompt = true
			prompt, _ := params["prompt"].([]any)
			text, _ := prompt[0].(map[string]any)["text"].(string)
			if text != "Build a todo app." {
				t.Fatalf("user prompt should be clean, got %q", text)
			}
		}
	}
	if !foundNew || !foundPrompt {
		t.Fatalf("missing session/new (%v) or session/prompt (%v)", foundNew, foundPrompt)
	}
}

func TestIsAuthOutputIgnoresCertificateAuthorityErrors(t *testing.T) {
	if acp.IsAuthOutput([]byte("x509: certificate signed by unknown authority")) {
		t.Fatal("certificate authority error must not be treated as login required")
	}
	if !acp.IsAuthOutput([]byte("Error: Not logged in. Please sign in.")) {
		t.Fatal("expected real not-logged-in error to match isAuthOutput")
	}
}

func TestClaudeProbeHostAuthDoesNotSpawnACPAndCachesModelsBySignature(t *testing.T) {
	home := t.TempDir()
	stateDir := t.TempDir()
	credPath := filepath.Join(home, ".credentials.json")
	if err := os.WriteFile(credPath, []byte(`{"claudeAiOauth":{"accessToken":"tok-1","refreshToken":"ref-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeJSONPath := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(claudeJSONPath, []byte(`{"oauthAccount":{"emailAddress":"dev@example.com"},"numStartups":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cliBin := filepath.Join(t.TempDir(), "fake-claude")
	cliCalls := filepath.Join(stateDir, "cli-calls")
	cliScript := fmt.Sprintf("#!/bin/sh\nprintf 'x' >> %q\necho '{\"loggedIn\":true}'\n", cliCalls)
	if err := os.WriteFile(cliBin, []byte(cliScript), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := makeFakeClaudeScript(t, stateDir, "host-ready")
	adapter := New(Config{
		Binary:        bin,
		CLIBinary:     cliBin,
		Home:          home,
		AllowHostAuth: true,
	}).(*Adapter)

	if _, err := adapter.Probe(context.Background()); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	spawnsAfterProbe, _ := os.ReadFile(filepath.Join(stateDir, "spawns"))
	if len(spawnsAfterProbe) != 1 {
		t.Fatalf("spawns after Probe = %d, want 1", len(spawnsAfterProbe))
	}

	// Expire hostAuthCacheAt and mutate unrelated bookkeeping in .claude.json:
	// ProbeHostAuth must probe locally via CLI and NOT spawn claude-agent-acp.
	adapter.hostAuthMu.Lock()
	adapter.hostAuthCacheAt = time.Now().Add(-hostAuthCacheTTL - time.Second)
	adapter.hostAuthCacheModelsAt = time.Now().Add(-24 * time.Hour)
	adapter.hostAuthMu.Unlock()
	if err := os.WriteFile(claudeJSONPath, []byte(`{"oauthAccount":{"emailAddress":"dev@example.com"},"numStartups":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := adapter.ProbeHostAuth(context.Background()); got != hostAuthReady {
		t.Fatalf("ProbeHostAuth = %q, want %q", got, hostAuthReady)
	}
	if calls, _ := os.ReadFile(cliCalls); len(calls) != 1 {
		t.Fatalf("local claude CLI calls = %d, want 1", len(calls))
	}
	if spawns, _ := os.ReadFile(filepath.Join(stateDir, "spawns")); len(spawns) != len(spawnsAfterProbe) {
		t.Fatalf("ProbeHostAuth spawned claude-agent-acp: got %d spawns, want %d", len(spawns), len(spawnsAfterProbe))
	}

	// ProbeModels with aged timestamp but unchanged credential signature must NOT re-spawn.
	if models, err := adapter.ProbeModels(context.Background()); err != nil || len(models) != 2 {
		t.Fatalf("ProbeModels cached = (%+v, %v), want 2 cached models", models, err)
	}
	if spawns, _ := os.ReadFile(filepath.Join(stateDir, "spawns")); len(spawns) != len(spawnsAfterProbe) {
		t.Fatalf("ProbeModels re-spawned claude-agent-acp on unchanged sig: got %d, want %d", len(spawns), len(spawnsAfterProbe))
	}

	// Modifying .credentials.json invalidates the signature and triggers one fresh ProbeModels spawn.
	if err := os.WriteFile(credPath, []byte(`{"claudeAiOauth":{"accessToken":"tok-2-longer","refreshToken":"ref-2"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if models, err := adapter.ProbeModels(context.Background()); err != nil || len(models) != 2 {
		t.Fatalf("ProbeModels after sig change = (%+v, %v), want 2 models", models, err)
	}
	if spawns, _ := os.ReadFile(filepath.Join(stateDir, "spawns")); len(spawns) != len(spawnsAfterProbe)+1 {
		t.Fatalf("ProbeModels after sig change spawns = %d, want %d", len(spawns), len(spawnsAfterProbe)+1)
	}
}

func TestClaudeProbeHostAuthCredentialFileFallback(t *testing.T) {
	home := t.TempDir()
	// No CLIBinary and empty home -> login_required.
	if got, def := probeHostAuthCredentialFiles(home, ""); !def || got != hostAuthLoginRequired {
		t.Fatalf("empty home = (%q, %v), want (%q, true)", got, def, hostAuthLoginRequired)
	}
	// Expired token with no refresh token -> login_required.
	credPath := filepath.Join(home, ".credentials.json")
	if err := os.WriteFile(credPath, []byte(fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"tok","expiresAt":%d}}`, time.Now().Add(-time.Minute).UnixMilli())), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, def := probeHostAuthCredentialFiles(home, ""); !def || got != hostAuthLoginRequired {
		t.Fatalf("expired token = (%q, %v), want (%q, true)", got, def, hostAuthLoginRequired)
	}
	// Valid refresh token -> ready.
	if err := os.WriteFile(credPath, []byte(`{"claudeAiOauth":{"accessToken":"tok","refreshToken":"ref"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, def := probeHostAuthCredentialFiles(home, ""); !def || got != hostAuthReady {
		t.Fatalf("valid token = (%q, %v), want (%q, true)", got, def, hostAuthReady)
	}
}

func TestClaudeHostHomeSerialization(t *testing.T) {
	home := t.TempDir()
	stateDir := t.TempDir()
	cliBin := filepath.Join(t.TempDir(), "fake-claude")
	if err := os.WriteFile(cliBin, []byte("#!/bin/sh\necho '{\"loggedIn\":true}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := makeFakeClaudeScript(t, stateDir, "gate-startup")
	adapter := New(Config{
		Binary:        bin,
		CLIBinary:     cliBin,
		Home:          home,
		AllowHostAuth: true,
	}).(*Adapter)

	runDone := make(chan error, 1)
	go func() {
		res, err := adapter.Run(context.Background(), harness.Launch{
			AttemptID:    "att-lock",
			Workdir:      t.TempDir(),
			Instructions: "hello",
			Credential:   harness.Credential{Kind: harness.CredentialClaudeHost},
		}, nil)
		if err == nil && res.Phase != "completed" {
			err = fmt.Errorf("unexpected phase %q", res.Phase)
		}
		runDone <- err
	}()

	entered := filepath.Join(stateDir, "startup-entered")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(entered); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(entered); err != nil {
		t.Fatal("Run did not enter startup gate")
	}

	var probeFinished atomic.Bool
	var modelsFinished atomic.Bool
	probeDone := make(chan string, 1)
	modelsDone := make(chan error, 1)
	go func() {
		st := adapter.ProbeHostAuth(context.Background())
		probeFinished.Store(true)
		probeDone <- st
	}()
	go func() {
		_, err := adapter.ProbeModels(context.Background())
		modelsFinished.Store(true)
		modelsDone <- err
	}()

	time.Sleep(60 * time.Millisecond)
	if probeFinished.Load() || modelsFinished.Load() {
		t.Fatalf("probe overlapped with host-auth Run startup (probe=%v models=%v)", probeFinished.Load(), modelsFinished.Load())
	}

	if err := os.WriteFile(filepath.Join(stateDir, "startup-release"), []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-runDone; err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if got := <-probeDone; got != hostAuthReady {
		t.Fatalf("ProbeHostAuth = %q, want %q", got, hostAuthReady)
	}
	if err := <-modelsDone; err != nil {
		t.Fatalf("ProbeModels failed: %v", err)
	}
}

func TestClaudeWarmSessionReuse(t *testing.T) {
	stateDir := t.TempDir()
	bin := makeFakeClaudeScript(t, stateDir, "basic")
	a := New(Config{Binary: bin, Home: t.TempDir(), AllowHostAuth: true, PermissionMode: PermissionAcceptEdits}).(*Adapter)
	defer func() { _ = a.Close() }()
	workdir := t.TempDir()

	res1, err := a.Run(context.Background(), harness.Launch{
		AttemptID:    "claude-warm-1",
		Workdir:      workdir,
		Model:        "sonnet",
		Instructions: "turn 1",
		Credential:   harness.Credential{Kind: harness.CredentialClaudeHost},
	}, nil)
	if err != nil || res1.Phase != "completed" || res1.SessionID == "" {
		t.Fatalf("turn 1: res=%+v err=%v", res1, err)
	}

	res2, err := a.Run(context.Background(), harness.Launch{
		AttemptID:    "claude-warm-2",
		Workdir:      workdir,
		SessionID:    res1.SessionID,
		Model:        "opus",
		Instructions: "turn 2",
		Credential:   harness.Credential{Kind: harness.CredentialClaudeHost},
	}, nil)
	if err != nil || res2.Phase != "completed" || res2.SessionID != res1.SessionID {
		t.Fatalf("turn 2: res=%+v err=%v", res2, err)
	}

	raw, err := os.ReadFile(filepath.Join(stateDir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reqs []map[string]any
	if err := json.Unmarshal(raw, &reqs); err != nil {
		t.Fatal(err)
	}
	var initCount, newCount, resumeCount, promptCount, modeSetCount, modelSetCount int
	for _, r := range reqs {
		switch r["method"] {
		case "initialize":
			initCount++
		case "session/new":
			newCount++
		case "session/resume":
			resumeCount++
		case "session/prompt":
			promptCount++
		case "session/set_config_option":
			p, _ := r["params"].(map[string]any)
			switch p["configId"] {
			case "mode":
				modeSetCount++
			case "model":
				modelSetCount++
			}
		}
	}
	if initCount != 1 || newCount != 1 || resumeCount != 0 || promptCount != 2 {
		t.Fatalf("expected warm reuse (init=1 new=1 resume=0 prompt=2), got init=%d new=%d resume=%d prompt=%d", initCount, newCount, resumeCount, promptCount)
	}
	if modeSetCount != 1 {
		t.Fatalf("expected redundant mode config option skipped on turn 2, got modeSetCount=%d", modeSetCount)
	}
	if modelSetCount != 2 {
		t.Fatalf("expected model change on turn 2 to send set_config_option, got modelSetCount=%d", modelSetCount)
	}
}

func TestClaudeInputDirPassedInAdditionalDirectoriesAndValidated(t *testing.T) {
	stateDir := t.TempDir()
	worktreeRoot := t.TempDir()
	workdir := filepath.Join(worktreeRoot, "task-1", "attempt-1")
	inputDir := filepath.Join(worktreeRoot, ".inputs", "attempt-1")
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(inputDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := makeFakeClaudeScript(t, stateDir, "basic")
	adapter := New(Config{
		Binary:        bin,
		Home:          t.TempDir(),
		WorktreeRoot:  worktreeRoot,
		AllowHostAuth: true,
	}).(*Adapter)
	defer func() { _ = adapter.Close() }()
	// Invalid InputDir outside WorktreeRoot is rejected.
	outside := t.TempDir()
	if _, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:    "attempt-bad",
		Workdir:      workdir,
		InputDir:     outside,
		Instructions: "read file",
		Credential:   harness.Credential{Kind: harness.CredentialClaudeHost},
	}, nil); err == nil {
		t.Fatal("expected invalid InputDir outside WorktreeRoot to be rejected")
	}

	res, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:    "attempt-1",
		Workdir:      workdir,
		InputDir:     inputDir,
		Instructions: "read file",
		Credential:   harness.Credential{Kind: harness.CredentialClaudeHost},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("Run: res=%+v err=%v", res, err)
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reqs []map[string]any
	if err := json.Unmarshal(raw, &reqs); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range reqs {
		if r["method"] != "session/new" {
			continue
		}
		params, _ := r["params"].(map[string]any)
		meta, _ := params["_meta"].(map[string]any)
		cc, _ := meta["claudeCode"].(map[string]any)
		opts, _ := cc["options"].(map[string]any)
		dirs, _ := opts["additionalDirectories"].([]any)
		for _, d := range dirs {
			if d == inputDir {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("session/new did not include InputDir %q in additionalDirectories: %s", inputDir, raw)
	}
}

func TestClaudeSessionInfoUpdateEmitsSessionTitle(t *testing.T) {
	bin := makeFakeClaudeScript(t, t.TempDir(), "session-title")
	a := New(Config{Binary: bin, Home: t.TempDir(), AllowHostAuth: true})
	var titles []string
	res, err := a.Run(context.Background(), harness.Launch{
		AttemptID:    "claude-title-1",
		Workdir:      t.TempDir(),
		Instructions: "hello",
		Credential:   harness.Credential{Kind: harness.CredentialClaudeHost},
	}, func(ev harness.Event) error {
		if ev.Message != "" && strings.Contains(ev.Message, "Claude ACP Title") {
			t.Fatalf("session title leaked into Message: %+v", ev)
		}
		var data struct {
			Type  string `json:"type"`
			Title string `json:"title"`
		}
		if json.Unmarshal(ev.Data, &data) == nil && data.Type == "railgrid.session_title" {
			titles = append(titles, data.Title)
		}
		return nil
	})
	if err != nil || res.Phase != "completed" {
		t.Fatalf("Run: res=%+v err=%v", res, err)
	}
	if len(titles) != 1 || titles[0] != "Claude ACP Title" {
		t.Fatalf("titles = %v, want [Claude ACP Title]", titles)
	}
}

func TestClaudeProbeSessionMetaTransientErrorNotCached(t *testing.T) {
	a := New(Config{Binary: filepath.Join(t.TempDir(), "does-not-exist"), Home: t.TempDir(), AllowHostAuth: true}).(*Adapter)
	if _, err := a.ProbeSessionMeta(context.Background(), t.TempDir()); err == nil {
		t.Fatal("expected error when claude binary is missing")
	}
	a.metaMu.Lock()
	cached := len(a.metaCache)
	a.metaMu.Unlock()
	if cached != 0 {
		t.Fatalf("transient probe failure must not poison metaCache, got %d entries", cached)
	}
}
