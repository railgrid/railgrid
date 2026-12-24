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
)

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_FAKE_CODEX_ACP") != "1" {
		return
	}
	args := os.Args[1:]
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	os.Exit(runFakeCodexACP(args))
}

func runFakeCodexACP(args []string) int {
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("@agentclientprotocol/codex-acp 2.16.1")
		return 0
	}
	scenario := os.Getenv("FAKE_CODEX_SCENARIO")
	stateDir := os.Getenv("FAKE_CODEX_STATE_DIR")
	if stateDir == "" && scenario == "gate-prompt" {
		stateDir, _ = os.Getwd()
	}
	if stateDir != "" {
		_ = os.WriteFile(filepath.Join(stateDir, "env.json"), mustJSON(os.Environ()), 0o600)
		if cfg := os.Getenv("CODEX_CONFIG"); cfg != "" {
			_ = os.WriteFile(filepath.Join(stateDir, "codex_config.json"), []byte(cfg), 0o600)
		}
		if home := os.Getenv("CODEX_HOME"); home != "" {
			_ = os.WriteFile(filepath.Join(stateDir, "seen-codex-home"), []byte(home), 0o600)
			if data, err := os.ReadFile(filepath.Join(home, "auth.json")); err == nil {
				_ = os.WriteFile(filepath.Join(stateDir, "seen-auth.json"), data, 0o600)
			}
			if _, err := os.Stat(filepath.Join(home, "host-only-marker")); err == nil {
				_ = os.WriteFile(filepath.Join(stateDir, "saw-host-marker"), []byte("1"), 0o600)
			}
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
					"systemPrompt": map[string]any{},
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
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": fakeCodexOptions()})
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
					"params":  map[string]any{"sessionId": "codex-sess-1", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "text": "REPLAYED_OLD"}},
				})
			}
			res := fakeCodexOptions()
			res["sessionId"] = "codex-sess-1"
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": res})
		case "session/set_config_option":
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
		case "session/prompt":
			if scenario == "gate-prompt" && stateDir != "" {
				_ = os.WriteFile(filepath.Join(stateDir, "prompt-entered"), []byte("1"), 0o600)
				gate := filepath.Join(stateDir, "prompt-release")
				for i := 0; i < 600; i++ {
					if _, err := os.Stat(gate); err == nil {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			if scenario == "mcp-policy" {
				ask := func(permID, toolName string) string {
					writeRPC(map[string]any{
						"jsonrpc": "2.0",
						"id":      permID,
						"method":  "session/request_permission",
						"params": map[string]any{
							"sessionId": "codex-sess-1",
							"toolCall": map[string]any{
								"toolCallId": permID,
								"title":      toolName,
								"_meta":      map[string]any{"toolName": toolName},
							},
							"options": []map[string]any{
								{"optionId": "allow-once", "kind": "allow_once"},
								{"optionId": "reject-once", "kind": "reject_once"},
							},
						},
					})
					if !scanner.Scan() {
						return ""
					}
					var resp map[string]any
					_ = json.Unmarshal(scanner.Bytes(), &resp)
					out, _ := resp["result"].(map[string]any)["outcome"].(map[string]any)
					opt, _ := out["optionId"].(string)
					return opt
				}
				v1 := ask("p-allow", "mcp__rg__ok_tool")
				v2 := ask("p-deny", "mcp__other__blocked_tool")
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "codex-sess-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": fmt.Sprintf("allow=%s,deny=%s", v1, v2)},
						},
					},
				})
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			}
			if scenario == "secret-leak" {
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "codex-sess-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "leaked ghp_secret_tok and Bearer mcp-secret-tok"},
						},
					},
				})
			}
			writeRPC(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "codex-sess-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "done from codex acp"},
					},
				},
			})
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
		}
	}
	return 0
}

func fakeCodexOptions() map[string]any {
	return map[string]any{
		"modes": map[string]any{"currentModeId": "workspace-write"},
		"configOptions": []map[string]any{
			{
				"id": "model", "category": "model", "currentValue": "gpt-6.2-sol",
				"options": []map[string]any{
					{"value": "gpt-6.2-sol", "name": "6.2 Sol"},
					{"value": "gpt-6.2-astra", "name": "6.2 Astra"},
				},
			},
			{
				"id": "reasoning_effort", "category": "thought_level", "currentValue": "medium",
				"options": []map[string]any{
					{"value": "low", "name": "Low"},
					{"value": "medium", "name": "Medium"},
					{"value": "high", "name": "High"},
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

func makeFakeCodexScript(t *testing.T, stateDir, scenario string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-codex-acp")
	script := fmt.Sprintf("#!/bin/sh\nexport GO_WANT_FAKE_CODEX_ACP=1\nexport FAKE_CODEX_SCENARIO=%q\nexport FAKE_CODEX_STATE_DIR=%q\nexec %q -test.run=TestHelperProcess -- \"$@\"\n",
		scenario, stateDir, os.Args[0])
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake script: %v", err)
	}
	return bin
}

func TestCodexProbeAndHostAuth(t *testing.T) {
	home := t.TempDir()
	stateDir := t.TempDir()
	bin := makeFakeCodexScript(t, stateDir, "host-ready")
	adapter := New(Config{
		Binary:        bin,
		CLIBinary:     "/usr/local/bin/codex",
		Home:          home,
		AllowHostAuth: true,
	})
	info, err := adapter.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !info.Ready || info.Version != "2.16.1" || info.HostAuth != "ready" {
		t.Fatalf("unexpected info: %+v", info)
	}
	if len(info.Models) != 2 || info.Models[0].ID != "gpt-6.2-sol" || !slices.Contains(info.Models[0].ReasoningEfforts, "high") {
		t.Fatalf("unexpected models: %+v", info.Models)
	}
	if got := adapter.(harness.HostAuthProber).ProbeHostAuth(context.Background()); got != "ready" {
		t.Fatalf("ProbeHostAuth = %q, want ready", got)
	}
}

func TestCodexEphemeralAuthIsolationConfigAndRedaction(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "host-only-marker"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"host":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	workdir := t.TempDir()
	bin := makeFakeCodexScript(t, stateDir, "secret-leak")
	adapter := New(Config{
		Binary:         bin,
		CLIBinary:      "/usr/local/bin/codex",
		Home:           home,
		PermissionMode: PermissionAcceptEdits,
		AllowHostAuth:  true,
	})
	var events []harness.Event
	res, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:       "att-1",
		Workdir:         workdir,
		Instructions:    "run task",
		Model:           "gpt-6.2-sol",
		ReasoningEffort: "high",
		Credential: harness.Credential{
			Kind:  harness.CredentialCodexAuth,
			Value: `{"access_token":"ephemeral-tok"}`,
			Environment: []harness.EnvironmentVariable{
				{Name: "GH_TOKEN", Value: "ghp_secret_tok"},
			},
			MCPServers: []harness.MCPServer{
				{Name: "platform", URL: "https://platform.example/mcp", Token: "mcp-secret-tok"},
				{Name: "scoped", URL: "https://scoped.example/mcp", Token: "scoped-tok", AllowedTools: []string{"read"}},
			},
		},
	}, func(ev harness.Event) error {
		events = append(events, ev)
		return nil
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Phase != "completed" || res.SessionID != "codex-sess-1" {
		t.Fatalf("unexpected result: %+v", res)
	}
	// Host home marker must NOT be visible to ephemeral codex-auth launch.
	if _, err := os.Stat(filepath.Join(stateDir, "saw-host-marker")); err == nil {
		t.Fatal("ephemeral codex-auth launch saw host home!")
	}
	// Ephemeral auth.json must be removed after Run returns, while host auth.json stays intact.
	if _, err := os.Stat(filepath.Join(home+".auth-home", "auth.json")); err == nil {
		t.Fatal("ephemeral auth.json was not deleted after Run")
	}
	if data, err := os.ReadFile(filepath.Join(home, "auth.json")); err != nil || string(data) != `{"host":true}` {
		t.Fatalf("host auth.json was modified: %q %v", data, err)
	}
	// Verify CODEX_CONFIG carried features, sandbox, and shell_environment_policy.
	rawCfg, err := os.ReadFile(filepath.Join(stateDir, "codex_config.json"))
	if err != nil {
		t.Fatalf("reading codex_config.json: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatal(err)
	}
	features := cfg["features"].(map[string]any)
	if features["apps"] != false || features["plugins"] != false || features["hooks"] != false || features["default_mode_request_user_input"] != true {
		t.Fatalf("unexpected BYO features: %+v", features)
	}
	if cfg["suppress_unstable_features_warning"] != true {
		t.Fatalf("suppress_unstable_features_warning = %v, want true", cfg["suppress_unstable_features_warning"])
	}
	if cfg["sandbox_mode"] != "danger-full-access" {
		t.Fatalf("sandbox_mode = %v, want danger-full-access", cfg["sandbox_mode"])
	}
	sep := cfg["shell_environment_policy"].(map[string]any)
	if sep["inherit"] != "all" || sep["ignore_default_excludes"] != true {
		t.Fatalf("unexpected shell_environment_policy: %+v", sep)
	}
	// Verify only self-gated MCP server attached.
	rawReqs, _ := os.ReadFile(filepath.Join(stateDir, "requests.json"))
	var reqs []map[string]any
	_ = json.Unmarshal(rawReqs, &reqs)
	for _, req := range reqs {
		if req["method"] == "session/new" {
			mcps := req["params"].(map[string]any)["mcpServers"].([]any)
			if len(mcps) != 1 || mcps[0].(map[string]any)["name"] != "platform" {
				t.Fatalf("expected only self-gated MCP server 'platform', got %+v", mcps)
			}
		}
	}
	// Verify secret redaction.
	for _, ev := range events {
		if strings.Contains(ev.Message, "ghp_secret_tok") || strings.Contains(ev.Message, "mcp-secret-tok") ||
			strings.Contains(string(ev.Data), "ghp_secret_tok") || strings.Contains(string(ev.Data), "mcp-secret-tok") {
			t.Fatalf("secret leaked in event: %+v", ev)
		}
	}
}

func TestCodexNativeHostAuthOmitsCodexHomeAndBYOIsolates(t *testing.T) {
	fakeUserHome := t.TempDir()
	t.Setenv("HOME", fakeUserHome)
	t.Setenv("CODEX_HOME", "")
	codexDir := filepath.Join(fakeUserHome, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("[mcp_servers.user]\ncommand = \"npx\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "auth.json"), []byte(`{"host":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	bin := makeFakeCodexScript(t, stateDir, "host-ready")
	credState := t.TempDir()
	a := New(Config{Binary: bin, CredentialStateDir: credState, AllowHostAuth: true}).(*Adapter)
	res, err := a.Run(context.Background(), harness.Launch{
		AttemptID:    "native-host",
		Workdir:      t.TempDir(),
		Instructions: "hi",
		Credential:   harness.Credential{Kind: harness.CredentialCodexHost},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("native host Run: res=%+v err=%v", res, err)
	}
	hostEnv := readEnvMap(t, filepath.Join(stateDir, "env.json"))
	if hostEnv["CODEX_HOME"] != "" {
		t.Fatalf("native host child unexpectedly received CODEX_HOME=%q", hostEnv["CODEX_HOME"])
	}
	var hostCfg map[string]any
	if err := json.Unmarshal([]byte(hostEnv["CODEX_CONFIG"]), &hostCfg); err != nil {
		t.Fatalf("unmarshal host CODEX_CONFIG: %v", err)
	}
	hostFeatures := hostCfg["features"].(map[string]any)
	for _, flag := range []string{"apps", "plugins", "hooks"} {
		if _, ok := hostFeatures[flag]; ok {
			t.Fatalf("native host CODEX_CONFIG unexpectedly disabled %q: %+v", flag, hostFeatures)
		}
	}
	res, err = a.Run(context.Background(), harness.Launch{
		TaskID:       "byo-task",
		AttemptID:    "byo-codex",
		Workdir:      t.TempDir(),
		Instructions: "hi",
		Credential:   harness.Credential{Kind: harness.CredentialCodexAuth, Value: `{"access_token":"tok"}`},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("BYO Run: res=%+v err=%v", res, err)
	}
	wantBYOPrefix := filepath.Join(credState, "auth-home", "tasks") + string(filepath.Separator)
	byoEnv := readEnvMap(t, filepath.Join(stateDir, "env.json"))
	byoHome := byoEnv["CODEX_HOME"]
	if !strings.HasPrefix(byoHome, wantBYOPrefix) {
		t.Fatalf("BYO child CODEX_HOME=%q, want under %q", byoHome, wantBYOPrefix)
	}
	var byoCfg map[string]any
	if err := json.Unmarshal([]byte(byoEnv["CODEX_CONFIG"]), &byoCfg); err != nil {
		t.Fatalf("unmarshal BYO CODEX_CONFIG: %v", err)
	}
	byoFeatures := byoCfg["features"].(map[string]any)
	for _, flag := range []string{"apps", "plugins", "hooks"} {
		if byoFeatures[flag] != false {
			t.Fatalf("BYO CODEX_CONFIG expected %q=false, got %+v", flag, byoFeatures)
		}
	}
	if _, err := os.Stat(filepath.Join(byoHome, "auth.json")); err == nil {
		t.Fatal("BYO auth.json was not deleted after Run")
	}
	if data, err := os.ReadFile(filepath.Join(codexDir, "auth.json")); err != nil || string(data) != `{"host":true}` {
		t.Fatalf("native host auth.json was modified: %q %v", data, err)
	}
}

func TestCodexHostAuthAndUnsupportedEffort(t *testing.T) {
	home := t.TempDir()
	authPath := filepath.Join(home, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"host":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := makeFakeCodexScript(t, t.TempDir(), "host-ready")

	// Disabled host auth must fail.
	disabled := New(Config{Binary: bin, Home: home, AllowHostAuth: false})
	res, err := disabled.Run(context.Background(), harness.Launch{
		AttemptID:    "att-1",
		Workdir:      t.TempDir(),
		Instructions: "hi",
		Credential:   harness.Credential{Kind: harness.CredentialCodexHost},
	}, nil)
	if err != nil || res.Phase != "failed" {
		t.Fatalf("expected failed when AllowHostAuth=false, got res=%+v err=%v", res, err)
	}

	// Enabled host auth must succeed and NOT delete host auth.json.
	enabled := New(Config{Binary: bin, Home: home, AllowHostAuth: true})
	res, err = enabled.Run(context.Background(), harness.Launch{
		AttemptID:    "att-2",
		Workdir:      t.TempDir(),
		Instructions: "hi",
		Credential:   harness.Credential{Kind: harness.CredentialCodexHost},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("expected completed for host auth, got res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(authPath); err != nil {
		t.Fatalf("host auth.json was unexpectedly deleted: %v", err)
	}

	// Unsupported reasoning effort must error.
	_, err = enabled.Run(context.Background(), harness.Launch{
		AttemptID:       "att-3",
		Workdir:         t.TempDir(),
		Instructions:    "hi",
		ReasoningEffort: "xhigh",
		Credential:      harness.Credential{Kind: harness.CredentialCodexHost},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("expected unsupported effort error, got %v", err)
	}
}

func TestAdapterSupportsSteer(t *testing.T) {
	var adapter harness.SteerCapable = (*Adapter)(nil)
	if !adapter.SupportsSteer() {
		t.Fatal("codex adapter must advertise SupportsSteer() == true")
	}
}

type failingPermAsker struct{ called int }

func (f *failingPermAsker) AskPermission(context.Context, harness.PermissionRequest) (harness.PermissionVerdict, error) {
	f.called++
	return harness.PermissionVerdict{Allow: false}, nil
}

func TestCodexMCPPolicyAutoApproveAndDeny(t *testing.T) {
	bin := makeFakeCodexScript(t, t.TempDir(), "mcp-policy")
	asker := &failingPermAsker{}
	var final string
	res, err := New(Config{Binary: bin, Home: t.TempDir(), AllowHostAuth: true}).Run(context.Background(), harness.Launch{
		AttemptID:    "att-mcp",
		Workdir:      t.TempDir(),
		Instructions: "test mcp policy",
		Permissions:  asker,
		Credential: harness.Credential{
			Kind: harness.CredentialCodexHost,
			MCPServers: []harness.MCPServer{
				{Name: "rg", URL: "https://mcp.example/v1", Token: "tok-rg"},
				{Name: "other", URL: "https://other.example/v1", Token: "tok-other", AllowedTools: []string{"only_this"}},
			},
		},
	}, func(e harness.Event) error {
		if e.Type == "result" {
			final = e.Message
		}
		return nil
	})
	if err != nil || res.Phase != "completed" {
		t.Fatalf("Run = %+v, err=%v", res, err)
	}
	if final != "allow=allow-once,deny=reject-once" {
		t.Fatalf("verdicts = %q, want allow=allow-once,deny=reject-once", final)
	}
	if asker.called != 1 {
		t.Fatalf("expected MCPPolicy to auto-approve self-gated rg and prompt once for non-self-gated other, called=%d", asker.called)
	}
}

func TestCodexHostHomeSerialization(t *testing.T) {
	home := t.TempDir()
	stateDir := t.TempDir()
	bin := makeFakeCodexScript(t, stateDir, "gate-startup")
	adapter := New(Config{
		Binary:        bin,
		Home:          home,
		AllowHostAuth: true,
	}).(*Adapter)

	runDone := make(chan error, 1)
	go func() {
		res, err := adapter.Run(context.Background(), harness.Launch{
			AttemptID:    "att-lock",
			Workdir:      t.TempDir(),
			Instructions: "hello",
			Credential:   harness.Credential{Kind: harness.CredentialCodexHost},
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
		t.Fatalf("probe overlapped with codex host-auth Run startup (probe=%v models=%v)", probeFinished.Load(), modelsFinished.Load())
	}

	if err := os.WriteFile(filepath.Join(stateDir, "startup-release"), []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-runDone; err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	<-probeDone
	if err := <-modelsDone; err != nil {
		t.Fatalf("ProbeModels failed: %v", err)
	}
}

func TestCodexNativeSystemPrompt(t *testing.T) {
	stateDir := t.TempDir()
	bin := makeFakeCodexScript(t, stateDir, "basic")
	res, err := New(Config{Binary: bin, Home: t.TempDir(), AllowHostAuth: true}).Run(context.Background(), harness.Launch{
		AttemptID:    "att-sys",
		Workdir:      t.TempDir(),
		SystemPrompt: "You are Railgrid Codex.",
		Instructions: "Build a todo app.",
		Credential:   harness.Credential{Kind: harness.CredentialCodexHost},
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
			if !strings.Contains(text, "You are Railgrid Codex.") || !strings.Contains(text, "Runner protocol:") {
				t.Fatalf("systemPrompt missing expected instructions: %q", text)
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

func TestCodexInputDirValidated(t *testing.T) {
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
	bin := makeFakeCodexScript(t, stateDir, "basic")
	adapter := New(Config{
		Binary:        bin,
		Home:          t.TempDir(),
		WorktreeRoot:  worktreeRoot,
		AllowHostAuth: true,
	})
	outside := t.TempDir()
	if _, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:    "att-bad",
		Workdir:      workdir,
		InputDir:     outside,
		Instructions: "read file",
		Credential:   harness.Credential{Kind: harness.CredentialCodexHost},
	}, nil); err == nil {
		t.Fatal("expected invalid InputDir outside WorktreeRoot to be rejected")
	}
	res, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:    "att-ok",
		Workdir:      workdir,
		InputDir:     inputDir,
		Instructions: "read file",
		Credential:   harness.Credential{Kind: harness.CredentialCodexHost},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("Run with valid InputDir: res=%+v err=%v", res, err)
	}
}

func TestCodexConcurrentEphemeralAuthIsolation(t *testing.T) {
	home := t.TempDir()
	bin := makeFakeCodexScript(t, "", "gate-prompt")
	adapter := New(Config{Binary: bin, Home: home, AllowHostAuth: false})
	workdirA := t.TempDir()
	workdirB := t.TempDir()
	workdirA2 := t.TempDir()

	doneA := make(chan error, 1)
	doneB := make(chan error, 1)
	go func() {
		res, err := adapter.Run(context.Background(), harness.Launch{
			TaskID:       "task-a",
			AttemptID:    "att-a",
			Workdir:      workdirA,
			Instructions: "hello from a",
			Credential:   harness.Credential{Kind: harness.CredentialCodexAuth, Value: `{"access_token":"tok-a"}`},
		}, nil)
		if err == nil && res.Phase != "completed" {
			err = fmt.Errorf("unexpected phase %q", res.Phase)
		}
		doneA <- err
	}()
	go func() {
		res, err := adapter.Run(context.Background(), harness.Launch{
			TaskID:       "task-b",
			AttemptID:    "att-b",
			Workdir:      workdirB,
			Instructions: "hello from b",
			Credential:   harness.Credential{Kind: harness.CredentialCodexAuth, Value: `{"access_token":"tok-b"}`},
		}, nil)
		if err == nil && res.Phase != "completed" {
			err = fmt.Errorf("unexpected phase %q", res.Phase)
		}
		doneB <- err
	}()

	waitFile := func(path string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(path); err == nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", path)
	}
	waitFile(filepath.Join(workdirA, "prompt-entered"))
	waitFile(filepath.Join(workdirB, "prompt-entered"))

	if err := os.WriteFile(filepath.Join(workdirA, "prompt-release"), []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdirB, "prompt-release"), []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-doneA; err != nil {
		t.Fatalf("task-a Run failed: %v", err)
	}
	if err := <-doneB; err != nil {
		t.Fatalf("task-b Run failed: %v", err)
	}

	homeA, err := os.ReadFile(filepath.Join(workdirA, "seen-codex-home"))
	if err != nil {
		t.Fatalf("read homeA: %v", err)
	}
	homeB, err := os.ReadFile(filepath.Join(workdirB, "seen-codex-home"))
	if err != nil {
		t.Fatalf("read homeB: %v", err)
	}
	if string(homeA) == string(homeB) {
		t.Fatalf("task-a and task-b shared CODEX_HOME %q", string(homeA))
	}
	authA, err := os.ReadFile(filepath.Join(workdirA, "seen-auth.json"))
	if err != nil {
		t.Fatalf("read authA: %v", err)
	}
	authB, err := os.ReadFile(filepath.Join(workdirB, "seen-auth.json"))
	if err != nil {
		t.Fatalf("read authB: %v", err)
	}
	if !strings.Contains(string(authA), "tok-a") || strings.Contains(string(authA), "tok-b") {
		t.Fatalf("task-a saw wrong auth.json: %s", authA)
	}
	if !strings.Contains(string(authB), "tok-b") || strings.Contains(string(authB), "tok-a") {
		t.Fatalf("task-b saw wrong auth.json: %s", authB)
	}
	if _, err := os.Stat(filepath.Join(string(homeA), "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("task-a ephemeral auth.json was not removed: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(string(homeB), "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("task-b ephemeral auth.json was not removed: err=%v", err)
	}

	// Second turn on task-a must reuse the same CODEX_HOME for session continuity.
	if err := os.WriteFile(filepath.Join(workdirA2, "prompt-release"), []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := adapter.Run(context.Background(), harness.Launch{
		TaskID:       "task-a",
		AttemptID:    "att-a-2",
		Workdir:      workdirA2,
		Instructions: "follow up from a",
		Credential:   harness.Credential{Kind: harness.CredentialCodexAuth, Value: `{"access_token":"tok-a-2"}`},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("task-a follow-up Run failed: res=%+v err=%v", res, err)
	}
	homeA2, err := os.ReadFile(filepath.Join(workdirA2, "seen-codex-home"))
	if err != nil {
		t.Fatalf("read homeA2: %v", err)
	}
	if string(homeA2) != string(homeA) {
		t.Fatalf("task-a follow-up CODEX_HOME = %q, want %q", string(homeA2), string(homeA))
	}
	if _, err := os.Stat(filepath.Join(string(homeA2), "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("task-a follow-up ephemeral auth.json was not removed: err=%v", err)
	}
}

func TestCodexResumeFallsBackToLegacyAuthHome(t *testing.T) {
	home := t.TempDir()
	authRoot := filepath.Clean(home) + ".auth-home"
	if err := os.MkdirAll(filepath.Join(authRoot, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := makeFakeCodexScript(t, "", "gate-prompt")
	adapter := New(Config{Binary: bin, Home: home, AllowHostAuth: false})

	runTurn := func(taskID, attemptID, sessionID, token string) string {
		t.Helper()
		wd := t.TempDir()
		if err := os.WriteFile(filepath.Join(wd, "prompt-release"), []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := adapter.Run(context.Background(), harness.Launch{
			TaskID:       taskID,
			AttemptID:    attemptID,
			SessionID:    sessionID,
			Workdir:      wd,
			Instructions: "hello",
			Credential:   harness.Credential{Kind: harness.CredentialCodexAuth, Value: fmt.Sprintf(`{"access_token":%q}`, token)},
		}, nil)
		if err != nil || res.Phase != "completed" {
			t.Fatalf("Run(%s): res=%+v err=%v", attemptID, res, err)
		}
		gotHome, err := os.ReadFile(filepath.Join(wd, "seen-codex-home"))
		if err != nil {
			t.Fatalf("read seen-codex-home for %s: %v", attemptID, err)
		}
		if _, err := os.Stat(filepath.Join(string(gotHome), "auth.json")); !os.IsNotExist(err) {
			t.Fatalf("auth.json not removed from %s: err=%v", string(gotHome), err)
		}
		return string(gotHome)
	}

	// Pre-upgrade resumed session falls back to legacy shared authRoot.
	legacyHome := runTurn("task-legacy", "att-legacy-1", "codex-sess-1", "tok-legacy")
	if legacyHome != authRoot {
		t.Fatalf("resumed legacy CODEX_HOME = %q, want %q", legacyHome, authRoot)
	}

	// Fresh conversation uses isolated per-task home even when legacy sessions exist.
	newHome := runTurn("task-new", "att-new-1", "", "tok-new")
	if !strings.HasPrefix(newHome, filepath.Join(authRoot, "tasks")+string(filepath.Separator)) {
		t.Fatalf("fresh turn CODEX_HOME = %q, want under %s", newHome, filepath.Join(authRoot, "tasks"))
	}

	// Follow-up resume on the new task stays in its per-task home.
	newResumeHome := runTurn("task-new", "att-new-2", "codex-sess-1", "tok-new-2")
	if newResumeHome != newHome {
		t.Fatalf("new task resume CODEX_HOME = %q, want %q", newResumeHome, newHome)
	}
}

func TestCodexPrunesOldAndExcessAuthTaskHomes(t *testing.T) {
	home := t.TempDir()
	tasksDir := filepath.Join(filepath.Clean(home)+".auth-home", "tasks")
	if err := os.MkdirAll(tasksDir, 0o700); err != nil {
		t.Fatal(err)
	}

	origRetention, origMax := authTaskHomeRetention, maxAuthTaskHomes
	t.Cleanup(func() {
		authTaskHomeRetention = origRetention
		maxAuthTaskHomes = origMax
	})
	authTaskHomeRetention = 24 * time.Hour
	maxAuthTaskHomes = 2

	now := time.Now()
	mkTask := func(name string, age time.Duration) string {
		t.Helper()
		dir := filepath.Join(tasksDir, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		ts := now.Add(-age)
		if err := os.Chtimes(dir, ts, ts); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	expired := mkTask("expired", 48*time.Hour)
	locked := mkTask("locked", 72*time.Hour)
	excessOld := mkTask("excess-old", 6*time.Hour)
	recent1 := mkTask("recent-1", 2*time.Hour)
	recent2 := mkTask("recent-2", 1*time.Hour)

	adapter := New(Config{Binary: "codex-acp", Home: home}).(*Adapter)
	rel, ok := adapter.homeLocks.TryAcquire(locked)
	if !ok {
		t.Fatal("failed to lock active task home")
	}
	defer rel()

	adapter.pruneAuthTaskHomes(now)

	assertExists := func(path string, want bool) {
		t.Helper()
		_, err := os.Stat(path)
		if want && err != nil {
			t.Fatalf("expected %s to remain, err=%v", filepath.Base(path), err)
		}
		if !want && !os.IsNotExist(err) {
			t.Fatalf("expected %s to be pruned, err=%v", filepath.Base(path), err)
		}
	}
	assertExists(expired, false)
	assertExists(excessOld, false)
	assertExists(locked, true)
	assertExists(recent1, true)
	assertExists(recent2, true)
}
