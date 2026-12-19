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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_FAKE_AGY") != "1" {
		return
	}
	args := os.Args[1:]
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	os.Exit(runFakeAgy(args))
}

func runFakeAgy(args []string) int {
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("agy 1.5.16")
		return 0
	}
	scenario := os.Getenv("FAKE_AGY_SCENARIO")
	stateDir := os.Getenv("FAKE_AGY_STATE_DIR")
	if len(args) > 0 && args[0] == "models" {
		if stateDir != "" {
			if prev, _ := os.ReadFile(filepath.Join(stateDir, "models-calls")); true {
				_ = os.WriteFile(filepath.Join(stateDir, "models-calls"), append(prev, 'x'), 0o600)
			}
		}
		if scenario == "probe-login-required" {
			fmt.Fprintln(os.Stderr, "Error: Please sign in to view available models.")
			return 1
		}
		if scenario == "models-empty" {
			fmt.Println("Fetching available models...")
			return 0
		}
		fmt.Println("Fetching available models...")
		fmt.Println("gemini-4-hydrogen-high\tGemini 4 Hydrogen (High)")
		fmt.Println("gemini-4-hydrogen-xhigh\tGemini 4 Hydrogen (XHigh)")
		fmt.Println("gemini-4-hydrogen-medium\tGemini 4 Hydrogen (Medium)")
		fmt.Println("gemini-4-hydrogen-low\tGemini 4 Hydrogen (Low)")
		fmt.Println("gemini-pro-orchestrator-neon\tOrchestrator (Neon)")
		return 0
	}
	if stateDir != "" {
		_ = os.WriteFile(filepath.Join(stateDir, "args.json"), mustMarshal(args), 0o600)
		_ = os.WriteFile(filepath.Join(stateDir, "env.json"), mustMarshal(os.Environ()), 0o600)
		if gac := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"); gac != "" {
			if data, err := os.ReadFile(gac); err == nil {
				_ = os.WriteFile(filepath.Join(stateDir, "seen-adc.json"), data, 0o600)
			}
		}
		if home := os.Getenv("HOME"); home != "" {
			settingsPath := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
			if data, err := os.ReadFile(settingsPath); err == nil {
				_ = os.WriteFile(filepath.Join(stateDir, "seen-settings.json"), data, 0o600)
			}
			hostMarker := filepath.Join(home, "host-oauth-token.txt")
			if _, err := os.Stat(hostMarker); err == nil {
				_ = os.WriteFile(filepath.Join(stateDir, "saw-host-marker"), []byte("1"), 0o600)
			}
		}
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 2<<20)
	var requests []map[string]any
	sessionID := "agy-sess-1"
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
			_ = os.WriteFile(filepath.Join(stateDir, "requests.json"), mustMarshal(requests), 0o600)
		}
		method, _ := req["method"].(string)
		id := req["id"]
		switch method {
		case "initialize":
			result := map[string]any{"protocolVersion": 1}
			if scenario == "system-prompt-append" {
				result["agentCapabilities"] = map[string]any{
					"_meta": map[string]any{
						"antigravity": map[string]any{
							"systemPrompt": map[string]any{"append": true},
						},
					},
				}
			}
			if scenario == "prompt-capabilities" {
				result["agentCapabilities"] = map[string]any{
					"promptCapabilities": map[string]any{
						"image":           true,
						"audio":           true,
						"embeddedContext": true,
					},
				}
			}
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		case "session/list":
			switch scenario {
			case "probe-login-required":
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32000, "message": "Authentication required"}})
			case "probe-hang-if-token-present":
				if home := os.Getenv("HOME"); home != "" {
					if _, err := os.Stat(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")); err == nil {
						time.Sleep(5 * time.Second)
						continue
					}
				}
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessions": []any{}}})
			default:
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessions": []any{}}})
			}
		case "session/new":
			result := map[string]any{"sessionId": sessionID}
			if scenario == "accept-edits" {
				result["configOptions"] = []map[string]any{{
					"id":           "mode",
					"currentValue": "default",
					"options":      []map[string]any{{"value": "default"}, {"value": "accept-edits"}},
				}}
			}
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		case "session/resume":
			params, _ := req["params"].(map[string]any)
			sid, _ := params["sessionId"].(string)
			if scenario == "missing-session" {
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32002, "message": "session not found"}})
				continue
			}
			if scenario == "foreign-session" {
				sid = "foreign-sess-999"
			}
			sessionID = sid
			result := map[string]any{"sessionId": sessionID}
			if scenario == "accept-edits" {
				result["configOptions"] = []map[string]any{{
					"id":           "mode",
					"currentValue": "accept-edits",
					"options":      []map[string]any{{"value": "default"}, {"value": "accept-edits"}},
				}}
			}
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		case "session/set_config_option":
			writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
		case "session/prompt":
			switch scenario {
			case "auth-required":
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32000, "message": "Authentication required"}})
			case "permission-allow", "permission-deny":
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      "perm-1",
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": sessionID,
						"toolCall": map[string]any{
							"toolCallId": "tc-1",
							"title":      "Bash",
							"kind":       "execute",
							"rawInput":   map[string]any{"command": "echo hi"},
						},
						"options": []map[string]any{
							{"optionId": "allow-once", "name": "Allow once", "kind": "allow_once"},
							{"optionId": "reject-once", "name": "Reject once", "kind": "reject_once"},
						},
					},
				})
				if !scanner.Scan() {
					return 3
				}
				var permResp map[string]any
				_ = json.Unmarshal(scanner.Bytes(), &permResp)
				if stateDir != "" {
					_ = os.WriteFile(filepath.Join(stateDir, "perm-response.json"), mustMarshal(permResp), 0o600)
				}
				outcome, _ := permResp["result"].(map[string]any)["outcome"].(map[string]any)
				chosen, _ := outcome["optionId"].(string)
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "verdict=" + chosen},
						},
					},
				})
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
			case "elicitation":
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      "elicit-1",
					"method":  "elicitation/create",
					"params": map[string]any{
						"sessionId": sessionID,
						"message":   "Which target environment?",
						"questions": []map[string]any{{"id": "env", "prompt": "Which target environment?"}},
					},
				})
			case "cancel":
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "waiting"},
						},
					},
				})
				if !scanner.Scan() {
					return 0
				}
				var cancelMsg map[string]any
				_ = json.Unmarshal(scanner.Bytes(), &cancelMsg)
				if stateDir != "" {
					_ = os.WriteFile(filepath.Join(stateDir, "cancel-msg.json"), mustMarshal(cancelMsg), 0o600)
				}
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "cancelled"}})
			case "echo-secret":
				secret := os.Getenv("GEMINI_API_KEY")
				if secret == "" {
					secret = "none"
				}
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "leaked=" + secret},
						},
					},
				})
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
			case "unknown-request":
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      "srv-req-1",
					"method":  "fs/read_text_file",
					"params":  map[string]any{"sessionId": sessionID, "path": "/etc/hosts"},
				})
				if !scanner.Scan() {
					return 4
				}
				var errResp map[string]any
				_ = json.Unmarshal(scanner.Bytes(), &errResp)
				if stateDir != "" {
					_ = os.WriteFile(filepath.Join(stateDir, "unknown-req-resp.json"), mustMarshal(errResp), 0o600)
				}
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
			case "permission-cancel":
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      "perm-cancel-1",
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": sessionID,
						"toolCall":  map[string]any{"toolCallId": "tc-1", "title": "Bash"},
						"options": []map[string]any{
							{"optionId": "allow-once", "name": "Allow once", "kind": "allow_once"},
							{"optionId": "reject-once", "name": "Reject once", "kind": "reject_once"},
						},
					},
				})
				if scanner.Scan() {
					if stateDir != "" {
						_ = os.WriteFile(filepath.Join(stateDir, "perm-cancel-resp.json"), scanner.Bytes(), 0o600)
					}
				}
			case "flood-early-exit":
				for i := 0; i < 200; i++ {
					writeRPC(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sessionID,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "x"},
							},
						},
					})
				}
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      "elicit-flood",
					"method":  "elicitation/create",
					"params": map[string]any{
						"sessionId": sessionID,
						"message":   "Stop early?",
					},
				})
			case "clarification-usage":
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content": map[string]any{
								"type": "text",
								"text": harness.ClarificationOpen + "\nWhich region?\n" + harness.ClarificationClose,
							},
						},
					},
				})
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"stopReason": "end_turn",
						"usage":      map[string]any{"inputTokens": 123, "outputTokens": 45},
					},
				})
			case "large-output":
				big := strings.Repeat("a", 80<<10)
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": big},
						},
					},
				})
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"stopReason": "end_turn",
						"usage":      map[string]any{"inputTokens": 999, "outputTokens": 88},
					},
				})
			case "multiline-adc-secret":
				gac, _ := os.ReadFile(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"))
				var doc map[string]any
				_ = json.Unmarshal(gac, &doc)
				pk, _ := doc["private_key"].(string)
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "key=" + pk},
						},
					},
				})
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      "elicit-sec",
					"method":  "elicitation/create",
					"params": map[string]any{
						"sessionId": sessionID,
						"message":   "Confirm with " + pk,
						"questions": []map[string]any{{
							"id":     "q1",
							"prompt": "Prompt " + pk,
							"options": []map[string]any{{
								"label":       "Label " + pk,
								"description": "Desc " + pk,
							}},
						}},
					},
				})
			default:
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "tc-1",
							"title":         "ReadFile",
							"status":        "in_progress",
							"rawInput":      map[string]any{"path": "README.md"},
						},
					},
				})
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "tool_call_update",
							"toolCallId":    "tc-1",
							"status":        "completed",
							"rawOutput":     map[string]any{"ok": true},
						},
					},
				})
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "done"},
						},
					},
				})
				writeRPC(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"stopReason": "end_turn",
						"usage":      map[string]any{"inputTokens": 42, "outputTokens": 7},
					},
				})
			}
		}
	}
	if scenario == "nonzero-exit-after-turn" {
		return 1
	}
	return 0
}

func writeRPC(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func mustMarshal(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func fakeAgyBinary(t *testing.T, scenario string) (binary string, stateDir string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	stateDir = filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(dir, "agy")
	script := fmt.Sprintf("#!/bin/sh\nexport GO_WANT_FAKE_AGY=1\nexport FAKE_AGY_SCENARIO=%q\nexport FAKE_AGY_STATE_DIR=%q\nexec %q -test.run=^TestHelperProcess$ -- \"$@\"\n", scenario, stateDir, exe)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return wrapper, stateDir
}

func TestProbeHostAuthStates(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "success")
		info, err := New(Config{Binary: bin, Home: t.TempDir(), AllowHostAuth: false}).Probe(context.Background())
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if !info.Ready || info.Version != "1.5.16" || info.HostAuth != "disabled" {
			t.Fatalf("info = %+v", info)
		}
	})
	t.Run("login_required", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "probe-login-required")
		info, err := New(Config{Binary: bin, Home: t.TempDir(), AllowHostAuth: true}).Probe(context.Background())
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if !info.Ready || info.HostAuth != "login_required" {
			t.Fatalf("info = %+v", info)
		}
	})
	t.Run("ready", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "success")
		info, err := New(Config{Binary: bin, Home: t.TempDir(), AllowHostAuth: true}).Probe(context.Background())
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if !info.Ready || info.HostAuth != "ready" {
			t.Fatalf("info = %+v", info)
		}
	})
}

func TestRunHostAuthOptInAndCredentialIsolation(t *testing.T) {
	t.Run("host auth rejected when disabled", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "success")
		res, err := New(Config{Binary: bin, Home: t.TempDir(), AllowHostAuth: false}).Run(context.Background(), harness.Launch{
			AttemptID:    "a1",
			Workdir:      t.TempDir(),
			Instructions: "hello",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityHost},
		}, nil)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Phase != "failed" || !strings.Contains(res.Blocker, "not enabled") {
			t.Fatalf("res = %+v", res)
		}
		if _, err := os.Stat(filepath.Join(stateDir, "requests.json")); err == nil {
			t.Fatal("agy should not have been launched when host auth is disabled")
		}
	})

	t.Run("host auth succeeds when enabled", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "success")
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "host-oauth-token.txt"), []byte("host-session"), 0o600); err != nil {
			t.Fatal(err)
		}
		var events []harness.Event
		res, err := New(Config{Binary: bin, Home: home, AllowHostAuth: true}).Run(context.Background(), harness.Launch{
			AttemptID:       "a2",
			Workdir:         t.TempDir(),
			Instructions:    "hello",
			Model:           "gemini-4-neon",
			ReasoningEffort: "xhigh",
			Credential:      harness.Credential{Kind: harness.CredentialAntigravityHost},
		}, func(e harness.Event) error {
			events = append(events, e)
			return nil
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Phase != "completed" || res.SessionID != "agy-sess-1" {
			t.Fatalf("res = %+v", res)
		}
		if _, err := os.Stat(filepath.Join(stateDir, "saw-host-marker")); err != nil {
			t.Fatalf("host auth turn did not use host home: %v", err)
		}
		if len(events) == 0 {
			t.Fatal("expected emitted events")
		}
	})

	t.Run("apikey isolates from host home and redacts key", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "echo-secret")
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "host-oauth-token.txt"), []byte("host-session"), 0o600); err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var events []harness.Event
		res, err := New(Config{Binary: bin, Home: home, AllowHostAuth: true}).Run(context.Background(), harness.Launch{
			AttemptID:    "a3",
			Workdir:      t.TempDir(),
			Instructions: "hello",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaSuperSecretKey"},
		}, func(e harness.Event) error {
			mu.Lock()
			events = append(events, e)
			mu.Unlock()
			return nil
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Phase != "completed" {
			t.Fatalf("res = %+v", res)
		}
		if _, err := os.Stat(filepath.Join(stateDir, "saw-host-marker")); err == nil {
			t.Fatal("apikey launch saw host home OAuth marker!")
		}
		rawSettings, err := os.ReadFile(filepath.Join(stateDir, "seen-settings.json"))
		if err != nil || !strings.Contains(string(rawSettings), `"modelProvider": "gemini"`) {
			t.Fatalf("apikey settings = %q, err=%v", rawSettings, err)
		}
		for _, e := range events {
			if strings.Contains(e.Message, "AIzaSuperSecretKey") || strings.Contains(string(e.Data), "AIzaSuperSecretKey") {
				t.Fatalf("secret leaked in event: %+v", e)
			}
		}
	})

	t.Run("adc materializes ephemeral file and cleans up", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "success")
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "host-oauth-token.txt"), []byte("host-session"), 0o600); err != nil {
			t.Fatal(err)
		}
		adcJSON := `{"type":"service_account","project_id":"proj-1","private_key":"secret-key-material"}`
		res, err := New(Config{Binary: bin, Home: home, AllowHostAuth: true}).Run(context.Background(), harness.Launch{
			AttemptID:    "a4",
			Workdir:      t.TempDir(),
			Instructions: "hello",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityADC, Value: adcJSON},
		}, nil)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Phase != "completed" {
			t.Fatalf("res = %+v", res)
		}
		if _, err := os.Stat(filepath.Join(stateDir, "saw-host-marker")); err == nil {
			t.Fatal("adc launch saw host home OAuth marker!")
		}
		seenADC, err := os.ReadFile(filepath.Join(stateDir, "seen-adc.json"))
		if err != nil || !strings.Contains(string(seenADC), "proj-1") {
			t.Fatalf("seen-adc = %q, err=%v", seenADC, err)
		}
		envRaw, _ := os.ReadFile(filepath.Join(stateDir, "env.json"))
		if !strings.Contains(string(envRaw), "AGY_ADC_AUTH=true") || !strings.Contains(string(envRaw), "GOOGLE_CLOUD_PROJECT=proj-1") {
			t.Fatalf("env missing ADC variables: %s", envRaw)
		}
		var envList []string
		_ = json.Unmarshal(envRaw, &envList)
		for _, kv := range envList {
			if after, ok := strings.CutPrefix(kv, "GOOGLE_APPLICATION_CREDENTIALS="); ok {
				if _, err := os.Stat(after); !os.IsNotExist(err) {
					t.Fatalf("ephemeral ADC file was not deleted: %s", after)
				}
			}
		}
	})
}

func TestRunPermissionsClarificationMCPResumeAndCancel(t *testing.T) {
	t.Run("permission asker allow and unattended deny", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "permission-allow")
		var asked harness.PermissionRequest
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "p1",
			Workdir:      t.TempDir(),
			Instructions: "run cmd",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "k"},
			Permissions: permissionFunc(func(_ context.Context, req harness.PermissionRequest) (harness.PermissionVerdict, error) {
				asked = req
				return harness.PermissionVerdict{Allow: true}, nil
			}),
		}, nil)
		if err != nil || res.Phase != "completed" {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		if asked.Tool != "Bash" || !strings.Contains(asked.Input, "echo hi") {
			t.Fatalf("asked = %+v", asked)
		}
		permResp, _ := os.ReadFile(filepath.Join(stateDir, "perm-response.json"))
		if !strings.Contains(string(permResp), `"allow-once"`) {
			t.Fatalf("perm response = %s", permResp)
		}

		// Without PermissionAsker, must deny automatically.
		bin2, stateDir2 := fakeAgyBinary(t, "permission-deny")
		res2, err := New(Config{Binary: bin2, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "p2",
			Workdir:      t.TempDir(),
			Instructions: "run cmd",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "k"},
		}, nil)
		if err != nil || res2.Phase != "completed" {
			t.Fatalf("res2=%+v err=%v", res2, err)
		}
		permResp2, _ := os.ReadFile(filepath.Join(stateDir2, "perm-response.json"))
		if !strings.Contains(string(permResp2), `"reject-once"`) {
			t.Fatalf("unattended perm response = %s", permResp2)
		}
	})

	t.Run("elicitation maps to clarification needs_input", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "elicitation")
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "e1",
			Workdir:      t.TempDir(),
			Instructions: "deploy",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "k"},
		}, nil)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Phase != "needs_input" || res.Clarification == nil || !strings.Contains(res.Clarification.Text, "Which target environment") {
			t.Fatalf("res = %+v", res)
		}
	})

	t.Run("resume and mcp servers", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "success")
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "r1",
			Workdir:      t.TempDir(),
			SessionID:    "sess-prev",
			Instructions: "continue",
			Credential: harness.Credential{
				Kind:       harness.CredentialAntigravityAPIKey,
				Value:      "k",
				MCPServers: []harness.MCPServer{{Name: "agent", URL: "https://mcp.example/sse", Token: "tok-123"}},
			},
		}, nil)
		if err != nil || res.Phase != "completed" || res.SessionID != "sess-prev" {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		rawReqs, _ := os.ReadFile(filepath.Join(stateDir, "requests.json"))
		if !strings.Contains(string(rawReqs), `"session/resume"`) || !strings.Contains(string(rawReqs), `"Bearer tok-123"`) {
			t.Fatalf("requests = %s", rawReqs)
		}
	})

	t.Run("foreign session on resume is rejected", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "foreign-session")
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "r2",
			Workdir:      t.TempDir(),
			SessionID:    "sess-prev",
			Instructions: "continue",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "k"},
		}, nil)
		if err != nil || res.Phase != "failed" || !strings.Contains(res.Blocker, "foreign session") {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})

	t.Run("host auth error returns actionable needs_input", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "auth-required")
		res, err := New(Config{Binary: bin, Home: t.TempDir(), AllowHostAuth: true}).Run(context.Background(), harness.Launch{
			AttemptID:    "h1",
			Workdir:      t.TempDir(),
			Instructions: "hi",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityHost},
		}, nil)
		if err != nil || res.Phase != "needs_input" || !strings.Contains(res.Blocker, "railgrid-agent harness login antigravity") {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})

	t.Run("cancel sends session/cancel", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "cancel")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(ctx, harness.Launch{
			AttemptID:    "c1",
			Workdir:      t.TempDir(),
			Instructions: "wait",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
		}, func(e harness.Event) error {
			if e.Type == "message" {
				cancel()
			}
			return nil
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Phase != "cancelled" {
			t.Fatalf("res = %+v, want cancelled", res)
		}
		rawCancel, err := os.ReadFile(filepath.Join(stateDir, "cancel-msg.json"))
		if err != nil || !strings.Contains(string(rawCancel), `"session/cancel"`) {
			t.Fatalf("cancel msg = %s, err=%v", rawCancel, err)
		}
	})
}

func TestIteration1RegressionFixes(t *testing.T) {
	t.Run("unknown server request receives JSON-RPC -32601 error", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "unknown-request")
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "unk-1",
			Workdir:      t.TempDir(),
			Instructions: "hi",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
		}, nil)
		if err != nil || res.Phase != "completed" {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		resp, err := os.ReadFile(filepath.Join(stateDir, "unknown-req-resp.json"))
		if err != nil || !strings.Contains(string(resp), `-32601`) {
			t.Fatalf("unknown req resp = %s, err=%v", resp, err)
		}
	})

	t.Run("cancelled permission request responds with cancelled outcome", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "permission-cancel")
		ctx, cancel := context.WithCancel(context.Background())
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(ctx, harness.Launch{
			AttemptID:    "pc-1",
			Workdir:      t.TempDir(),
			Instructions: "hi",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
			Permissions: permissionFunc(func(_ context.Context, _ harness.PermissionRequest) (harness.PermissionVerdict, error) {
				cancel()
				return harness.PermissionVerdict{}, context.Canceled
			}),
		}, nil)
		if err != nil || res.Phase != "cancelled" {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		raw, err := os.ReadFile(filepath.Join(stateDir, "perm-cancel-resp.json"))
		if err != nil || !strings.Contains(string(raw), `"cancelled"`) {
			t.Fatalf("perm cancel resp = %s, err=%v", raw, err)
		}
	})

	t.Run("flooded stdout with early exit closes cleanly", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "flood-early-exit")
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "fld-1",
			Workdir:      t.TempDir(),
			Instructions: "hi",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
		}, nil)
		if err != nil || res.Phase != "needs_input" {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})

	t.Run("clarification marker still emits result with usage", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "clarification-usage")
		var events []harness.Event
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "cu-1",
			Workdir:      t.TempDir(),
			Instructions: "hi",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
		}, func(e harness.Event) error {
			events = append(events, e)
			return nil
		})
		if err != nil || res.Phase != "needs_input" || res.Clarification == nil {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		var sawNeedsInput, sawResultWithUsage bool
		for _, e := range events {
			if e.Type == "needs_input" {
				sawNeedsInput = true
			}
			if e.Type == "result" && strings.Contains(string(e.Data), `"input_tokens":123`) {
				sawResultWithUsage = true
			}
		}
		if !sawNeedsInput || !sawResultWithUsage {
			t.Fatalf("events = %+v", events)
		}
	})

	t.Run("large result text keeps bounded result payload with usage", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "large-output")
		var events []harness.Event
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "big-1",
			Workdir:      t.TempDir(),
			Instructions: "hi",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
		}, func(e harness.Event) error {
			events = append(events, e)
			return nil
		})
		if err != nil || res.Phase != "completed" {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		var sawResult bool
		for _, e := range events {
			if e.Type == "result" {
				sawResult = true
				if !strings.Contains(string(e.Data), `"type":"result"`) || !strings.Contains(string(e.Data), `"input_tokens":999`) {
					t.Fatalf("result payload lost structure or usage: %s", string(e.Data))
				}
			}
		}
		if !sawResult {
			t.Fatal("missing result event")
		}
	})

	t.Run("redacts multiline ADC private_key in JSON data and clarification questions", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "multiline-adc-secret")
		adcJSON := `{"type":"service_account","project_id":"proj-1","private_key":"-----BEGIN KEY-----\nSECRET_LINE_1\nSECRET_LINE_2\n-----END KEY-----\n"}`
		var events []harness.Event
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "sec-1",
			Workdir:      t.TempDir(),
			Instructions: "hi",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityADC, Value: adcJSON},
		}, func(e harness.Event) error {
			events = append(events, e)
			return nil
		})
		if err != nil || res.Phase != "needs_input" || res.Clarification == nil {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		if strings.Contains(res.Blocker, "SECRET_LINE_1") ||
			strings.Contains(res.Clarification.Text, "SECRET_LINE_1") ||
			strings.Contains(res.Clarification.Questions[0].Prompt, "SECRET_LINE_1") ||
			strings.Contains(res.Clarification.Questions[0].Options[0].Label, "SECRET_LINE_1") ||
			strings.Contains(res.Clarification.Questions[0].Options[0].Description, "SECRET_LINE_1") {
			t.Fatalf("secret leaked in result clarification: %+v", res.Clarification)
		}
		for _, e := range events {
			if strings.Contains(string(e.Data), "SECRET_LINE_1") || strings.Contains(e.Message, "SECRET_LINE_1") {
				t.Fatalf("escaped secret leaked in event: %+v", e)
			}
		}
	})

	t.Run("accept-edits config option is applied when advertised", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "accept-edits")
		res, err := New(Config{Binary: bin, Home: t.TempDir(), PermissionMode: PermissionAcceptEdits}).Run(context.Background(), harness.Launch{
			AttemptID:    "ae-1",
			Workdir:      t.TempDir(),
			Instructions: "hi",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
		}, nil)
		if err != nil || res.Phase != "completed" {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		rawReqs, _ := os.ReadFile(filepath.Join(stateDir, "requests.json"))
		if !strings.Contains(string(rawReqs), `"configId":"mode"`) || !strings.Contains(string(rawReqs), `"value":"accept-edits"`) {
			t.Fatalf("requests missing accept-edits mode config option: %s", rawReqs)
		}
	})

	t.Run("per-launch permission mode lowering and ceiling", func(t *testing.T) {
		tests := []struct {
			name          string
			ceiling       PermissionMode
			requested     string
			sessionID     string
			wantSkipFlag  bool
			wantModeValue string
		}{
			{"bypass + empty keeps bypass", PermissionBypass, "", "", true, ""},
			{"bypass + bypass keeps bypass", PermissionBypass, string(PermissionBypass), "", true, ""},
			{"bypass + acceptEdits lowers to accept-edits", PermissionBypass, string(PermissionAcceptEdits), "", false, "accept-edits"},
			{"bypass + default resets to default", PermissionBypass, string(PermissionDefault), "sess-1", false, "default"},
			{"acceptEdits + bypass capped at accept-edits", PermissionAcceptEdits, string(PermissionBypass), "", false, "accept-edits"},
			{"acceptEdits + default resets to default", PermissionAcceptEdits, string(PermissionDefault), "sess-1", false, "default"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				bin, stateDir := fakeAgyBinary(t, "accept-edits")
				res, err := New(Config{Binary: bin, Home: t.TempDir(), PermissionMode: tc.ceiling}).Run(context.Background(), harness.Launch{
					AttemptID:      "pm-1",
					Workdir:        t.TempDir(),
					SessionID:      tc.sessionID,
					Instructions:   "hi",
					Credential:     harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
					PermissionMode: tc.requested,
				}, nil)
				if err != nil || res.Phase != "completed" {
					t.Fatalf("res=%+v err=%v", res, err)
				}
				rawArgs, _ := os.ReadFile(filepath.Join(stateDir, "args.json"))
				if got := strings.Contains(string(rawArgs), `"--dangerously-skip-permissions"`); got != tc.wantSkipFlag {
					t.Errorf("args %s skip flag = %v, want %v", rawArgs, got, tc.wantSkipFlag)
				}
				rawReqs, _ := os.ReadFile(filepath.Join(stateDir, "requests.json"))
				gotAccept := strings.Contains(string(rawReqs), `"configId":"mode"`) && strings.Contains(string(rawReqs), `"value":"accept-edits"`)
				gotDefault := strings.Contains(string(rawReqs), `"configId":"mode"`) && strings.Contains(string(rawReqs), `"value":"default"`)
				if gotAccept != (tc.wantModeValue == "accept-edits") {
					t.Errorf("requests %s accept-edits = %v, want %v", rawReqs, gotAccept, tc.wantModeValue == "accept-edits")
				}
				if gotDefault != (tc.wantModeValue == "default") {
					t.Errorf("requests %s default = %v, want %v", rawReqs, gotDefault, tc.wantModeValue == "default")
				}
			})
		}
		bin, _ := fakeAgyBinary(t, "accept-edits")
		if _, err := New(Config{Binary: bin, Home: t.TempDir(), PermissionMode: PermissionBypass}).Run(context.Background(), harness.Launch{
			AttemptID:      "pm-bad",
			Workdir:        t.TempDir(),
			Instructions:   "hi",
			Credential:     harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
			PermissionMode: "yolo",
		}, nil); err == nil || !strings.Contains(err.Error(), "permission mode") {
			t.Fatalf("expected invalid launch permission mode error, got %v", err)
		}
	})

	t.Run("Probe and ProbeHostAuth pass --log-file and invalidate cache on token change", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "success")
		home := t.TempDir()
		adapter := New(Config{Binary: bin, Home: home, AllowHostAuth: true}).(*Adapter)
		if _, err := adapter.Probe(context.Background()); err != nil {
			t.Fatalf("Probe: %v", err)
		}
		argsRaw, _ := os.ReadFile(filepath.Join(stateDir, "args.json"))
		if !strings.Contains(string(argsRaw), `"--log-file"`) {
			t.Fatalf("Probe did not pass --log-file: %s", argsRaw)
		}

		// Warm cache, remove requests.json, verify cached call avoids spawning.
		if got := adapter.ProbeHostAuth(context.Background()); got != hostAuthReady {
			t.Fatalf("first ProbeHostAuth = %q, want ready", got)
		}
		_ = os.Remove(filepath.Join(stateDir, "requests.json"))
		if got := adapter.ProbeHostAuth(context.Background()); got != hostAuthReady {
			t.Fatalf("cached ProbeHostAuth = %q, want ready", got)
		}
		if _, err := os.Stat(filepath.Join(stateDir, "requests.json")); err == nil {
			t.Fatal("cached ProbeHostAuth unexpectedly spawned agy")
		}

		// Touching oauth token invalidates cache immediately.
		cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(cliDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cliDir, "antigravity-oauth-token"), []byte("tok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := adapter.ProbeHostAuth(context.Background()); got != hostAuthReady {
			t.Fatalf("invalidated ProbeHostAuth = %q, want ready", got)
		}
		if _, err := os.Stat(filepath.Join(stateDir, "requests.json")); err != nil {
			t.Fatalf("token change did not invalidate ProbeHostAuth cache: %v", err)
		}
	})

	t.Run("ProbeHostAuth preserves prior ready state on transient timeout", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "probe-hang-if-token-present")
		home := t.TempDir()
		adapter := New(Config{Binary: bin, Home: home, AllowHostAuth: true}).(*Adapter)
		info, err := adapter.Probe(context.Background())
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if info.HostAuth != hostAuthReady {
			t.Fatalf("initial HostAuth = %q, want ready", info.HostAuth)
		}

		// Force cache invalidation via token write, then trigger a probe timeout.
		cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(cliDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cliDir, "antigravity-oauth-token"), []byte("tok"), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if got := adapter.ProbeHostAuth(ctx); got != hostAuthReady {
			t.Fatalf("ProbeHostAuth on timeout = %q, want preserved %q", got, hostAuthReady)
		}
	})

	t.Run("completed turn ignores non-zero child exit after stdin closes", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "nonzero-exit-after-turn")
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "a-nonzero",
			Workdir:      t.TempDir(),
			Instructions: "hello",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "k"},
		}, nil)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Phase != "completed" || res.SessionID != "agy-sess-1" {
			t.Fatalf("res = %+v, want completed agy-sess-1", res)
		}
	})

	t.Run("ensureHomeDir inspects .gemini and .agents subdirs while allowing agy-managed trees", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			rel  string
		}{
			{name: "antigravity-cli mcp_config.json", rel: filepath.Join(".gemini", "antigravity-cli", "mcp_config.json")},
			{name: "antigravity-cli hooks.json", rel: filepath.Join(".gemini", "antigravity-cli", "hooks.json")},
			{name: "antigravity-cli plugins dir", rel: filepath.Join(".gemini", "antigravity-cli", "plugins")},
			{name: ".gemini hooks.json", rel: filepath.Join(".gemini", "hooks.json")},
			{name: ".agents mcp_config.json", rel: filepath.Join(".agents", "mcp_config.json")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				full := filepath.Join(home, tc.rel)
				if strings.HasSuffix(tc.name, "dir") {
					if err := os.MkdirAll(full, 0o700); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, []byte("{}"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := ensureHomeDir(home); err == nil || !strings.Contains(err.Error(), "interactive configuration") {
					t.Fatalf("ensureHomeDir(%s) = %v, want interactive configuration error", tc.rel, err)
				}
			})
		}

		t.Run("symlink inside .gemini/antigravity-cli", func(t *testing.T) {
			home := t.TempDir()
			cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
			if err := os.MkdirAll(cliDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), filepath.Join(cliDir, "linked")); err != nil {
				t.Fatal(err)
			}
			if err := ensureHomeDir(home); err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("ensureHomeDir symlink = %v, want symlink error", err)
			}
		})

		t.Run("agy-managed config and builtin trees allowed", func(t *testing.T) {
			home := t.TempDir()
			for _, dir := range []string{
				filepath.Join(home, ".gemini", "config"),
				filepath.Join(home, ".gemini", "antigravity-cli", "builtin", "plugins"),
			} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(home, ".gemini", "config", "mcp_config.json"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := ensureHomeDir(home); err != nil {
				t.Fatalf("ensureHomeDir unexpectedly rejected agy-managed layout: %v", err)
			}
		})
	})

	t.Run("writeRunnerSettings refuses symlinked settings dir or file", func(t *testing.T) {
		home := t.TempDir()
		target := t.TempDir()
		if err := os.Symlink(target, filepath.Join(home, ".gemini")); err != nil {
			t.Fatal(err)
		}
		a := &Adapter{}
		if err := a.writeRunnerSettings(home, "gemini"); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink error for .gemini, got %v", err)
		}
	})

	t.Run("ensureHomeDir allows relative cli.log symlink under .gemini/antigravity-cli", func(t *testing.T) {
		home := t.TempDir()
		cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(filepath.Join(cliDir, "log"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("log", "cli-20261213_194435.log"), filepath.Join(cliDir, "cli.log")); err != nil {
			t.Fatal(err)
		}
		if err := ensureHomeDir(home); err != nil {
			t.Fatalf("ensureHomeDir rejected valid cli.log symlink: %v", err)
		}
	})

	t.Run("ensureHomeDir rejects escaping cli.log symlink", func(t *testing.T) {
		home := t.TempDir()
		cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(cliDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "secret.log"), filepath.Join(cliDir, "cli.log")); err != nil {
			t.Fatal(err)
		}
		if err := ensureHomeDir(home); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("ensureHomeDir escaping symlink = %v, want symlink error", err)
		}
	})

	t.Run("parseModelsCatalog normalizes effort-suffixed models", func(t *testing.T) {
		raw := []byte("Fetching available models...\n" +
			"gemini-4-hydrogen-high\tGemini 4 Hydrogen (High)\n" +
			"gemini-4-hydrogen-xhigh\tGemini 4 Hydrogen (Extra)\n" +
			"gemini-4-hydrogen-minimal\tGemini 4 Hydrogen (Minimal)\n" +
			"gemini-4-hydrogen-medium\tGemini 4 Hydrogen (Medium)\n" +
			"gemini-4-hydrogen-low\tGemini 4 Hydrogen (Low)\n" +
			"gemini-pro-orchestrator-neon\tOrchestrator (Neon)\n")
		got := parseModelsCatalog(raw)
		if len(got) != 2 {
			t.Fatalf("len(parseModelsCatalog) = %d, want 2: %+v", len(got), got)
		}
		if got[0].ID != "gemini-4-hydrogen" || got[0].DisplayName != "Gemini 4 Hydrogen" || got[0].DefaultReasoningEffort != "high" {
			t.Fatalf("got[0] = %+v, want gemini-4-hydrogen / Gemini 4 Hydrogen / high", got[0])
		}
		if want := []string{"minimal", "low", "medium", "high", "xhigh"}; !slices.Equal(got[0].ReasoningEfforts, want) {
			t.Fatalf("got[0].ReasoningEfforts = %v, want %v", got[0].ReasoningEfforts, want)
		}
		if got[1].ID != "gemini-pro-orchestrator-neon" || got[1].DisplayName != "Orchestrator (Neon)" || len(got[1].ReasoningEfforts) != 0 {
			t.Fatalf("got[1] = %+v, want orchestrator with no efforts", got[1])
		}
	})

	t.Run("resolveSessionModelAndEffort maps base and effort against configOptions", func(t *testing.T) {
		suffixedResp := json.RawMessage(`{"configOptions":[{"id":"model","options":[{"value":"gemini-4-hydrogen-low"},{"value":"gemini-4-hydrogen-medium"},{"value":"gemini-4-hydrogen-high"},{"value":"gemini-4-hydrogen-xhigh"}]}]}`)
		if m, tLevel, err := resolveSessionModelAndEffort(suffixedResp, "gemini-4-hydrogen", "low"); err != nil || m != "gemini-4-hydrogen-low" || tLevel != "" {
			t.Fatalf("bare + low = (%q, %q, %v), want (gemini-4-hydrogen-low, \"\", nil)", m, tLevel, err)
		}
		if m, tLevel, err := resolveSessionModelAndEffort(suffixedResp, "gemini-4-hydrogen", ""); err != nil || m != "gemini-4-hydrogen-high" || tLevel != "" {
			t.Fatalf("bare + empty = (%q, %q, %v), want (gemini-4-hydrogen-high, \"\", nil)", m, tLevel, err)
		}
		if m, tLevel, err := resolveSessionModelAndEffort(suffixedResp, "gemini-4-hydrogen-high", "xhigh"); err != nil || m != "gemini-4-hydrogen-xhigh" || tLevel != "" {
			t.Fatalf("legacy suffixed + override = (%q, %q, %v), want (gemini-4-hydrogen-xhigh, \"\", nil)", m, tLevel, err)
		}

		subsetResp := json.RawMessage(`{"configOptions":[{"id":"model","options":[{"value":"gemini-4-hydrogen-low"},{"value":"gemini-4-hydrogen-high"}]}]}`)
		if _, _, err := resolveSessionModelAndEffort(subsetResp, "gemini-4-hydrogen", "medium"); err == nil || !strings.Contains(err.Error(), "low, high") {
			t.Fatalf("unsupported effort on suffixed-only options = %v, want error listing supported levels", err)
		}

		splitResp := json.RawMessage(`{"configOptions":[{"id":"model","options":[{"value":"gemini-4-hydrogen"}]},{"id":"thinking_level","options":[{"value":"Low"},{"value":"High"}]}]}`)
		if m, tLevel, err := resolveSessionModelAndEffort(splitResp, "gemini-4-hydrogen", "low"); err != nil || m != "gemini-4-hydrogen" || tLevel != "Low" {
			t.Fatalf("split configOptions = (%q, %q, %v), want (gemini-4-hydrogen, Low, nil)", m, tLevel, err)
		}

		noThinkingResp := json.RawMessage(`{"configOptions":[{"id":"model","options":[{"value":"gemini-pro-orchestrator-neon"}]}]}`)
		if m, tLevel, err := resolveSessionModelAndEffort(noThinkingResp, "gemini-pro-orchestrator-neon", "high"); err != nil || m != "gemini-pro-orchestrator-neon" || tLevel != "" {
			t.Fatalf("bare without thinking_level option = (%q, %q, %v), want (gemini-pro-orchestrator-neon, \"\", nil)", m, tLevel, err)
		}

		if m, tLevel, err := resolveSessionModelAndEffort(nil, "gemini-4-hydrogen", "high"); err != nil || m != "gemini-4-hydrogen" || tLevel != "High" {
			t.Fatalf("empty configOptions fallback = (%q, %q, %v), want (gemini-4-hydrogen, High, nil)", m, tLevel, err)
		}
	})

	t.Run("Probe and ProbeModels populate normalized model catalog when hostAuth ready", func(t *testing.T) {
		bin, _ := fakeAgyBinary(t, "default")
		home := t.TempDir()
		adapter := New(Config{Binary: bin, Home: home, AllowHostAuth: true})
		info, err := adapter.Probe(context.Background())
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if info.HostAuth != hostAuthReady {
			t.Fatalf("info.HostAuth = %q, want %q", info.HostAuth, hostAuthReady)
		}
		if len(info.Models) != 2 || info.Models[0].ID != "gemini-4-hydrogen" {
			t.Fatalf("info.Models = %+v, want 2 normalized models", info.Models)
		}
		catProber, ok := adapter.(harness.ModelCatalogProber)
		if !ok {
			t.Fatal("adapter does not implement ModelCatalogProber")
		}
		if models, err := catProber.ProbeModels(context.Background()); err != nil || len(models) != 2 || models[0].ID != "gemini-4-hydrogen" {
			t.Fatalf("ProbeModels = %+v, err=%v, want 2 normalized models", models, err)
		}

		// Aging the model catalog cache past modelCatalogCacheTTL must re-probe
		// even if hostAuthCacheAt was freshly updated by ProbeHostAuth.
		rawAdapter := adapter.(*Adapter)
		rawAdapter.hostAuthMu.Lock()
		rawAdapter.hostAuthCacheModels[0].ID = "stale-marker"
		rawAdapter.hostAuthCacheModelsAt = time.Now().Add(-modelCatalogCacheTTL - time.Second)
		rawAdapter.hostAuthMu.Unlock()
		if gotState := rawAdapter.ProbeHostAuth(context.Background()); gotState != hostAuthReady {
			t.Fatalf("ProbeHostAuth = %q, want %q", gotState, hostAuthReady)
		}
		if refreshed, err := catProber.ProbeModels(context.Background()); err != nil || len(refreshed) != 2 || refreshed[0].ID != "gemini-4-hydrogen" {
			t.Fatalf("expired model catalog should re-probe after ProbeHostAuth, got %+v, err=%v", refreshed, err)
		}
	})

	t.Run("ProbeModels caches legitimately empty catalog", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "models-empty")
		home := t.TempDir()
		adapter := New(Config{Binary: bin, Home: home, AllowHostAuth: true})
		info, err := adapter.Probe(context.Background())
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if info.HostAuth != hostAuthReady || len(info.Models) != 0 {
			t.Fatalf("info = %+v, want ready with 0 models", info)
		}
		catProber := adapter.(harness.ModelCatalogProber)
		models, err := catProber.ProbeModels(context.Background())
		if err != nil || len(models) != 0 {
			t.Fatalf("ProbeModels = (%+v, %v), want (empty, nil)", models, err)
		}
		calls, err := os.ReadFile(filepath.Join(stateDir, "models-calls"))
		if err != nil {
			t.Fatalf("read models-calls: %v", err)
		}
		if len(calls) != 1 {
			t.Fatalf("models probe invoked %d times, want 1 (cached empty catalog)", len(calls))
		}
	})
}

func TestSubagentVisibilityAndCommentarySplitting(t *testing.T) {
	t.Run("extracts ACP content output and promotes invoke_subagent", func(t *testing.T) {
		var events []harness.Event
		s := &runState{
			sessionID: "root-sess",
			attemptID: "att-1",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		mustHandle := func(method string, params map[string]any) {
			t.Helper()
			raw, _ := json.Marshal(params)
			if err := s.handle(wireMessage{Method: method, Params: raw}); err != nil {
				t.Fatalf("%s: %v", method, err)
			}
		}

		// Pre-tool commentary chunk.
		mustHandle("session/update", map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]any{"type": "text", "text": "Spawning subagent now."},
			},
		})
		// Spawn invoke_subagent (flushes commentary, emits subagent started).
		mustHandle("session/update", map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "call-sub-1",
				"title":         "Run invoke_subagent",
				"status":        "in_progress",
				"rawInput": map[string]any{
					"TypeName": "research",
					"Role":     "Verification Researcher",
					"Prompt":   "Read README.md",
				},
			},
		})
		// Tool completion with ACP content block containing conversationId.
		mustHandle("session/update", map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    "call-sub-1",
				"status":        "completed",
				"content": []map[string]any{{
					"type": "content",
					"content": map[string]any{
						"type": "text",
						"text": "Created the following subagent:\n{\"conversationId\":\"conv-child-1\"}",
					},
				}},
			},
		})
		// Child ACP update routed via conversationId.
		mustHandle("session/update", map[string]any{
			"sessionId": "conv-child-1",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "child-tc-1",
				"title":         "read_file",
				"status":        "in_progress",
				"rawInput":      map[string]any{"Path": "README.md"},
			},
		})
		// Normal tool call using ACP content block output.
		mustHandle("session/update", map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "call-read-1",
				"title":         "read_file",
				"status":        "completed",
				"content": []map[string]any{{
					"type": "text",
					"text": "line1\nline2",
				}},
			},
		})
		// Final post-tool reply.
		mustHandle("session/update", map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]any{"type": "text", "text": "Here is the final answer."},
			},
		})
		res, err := s.completePrompt(json.RawMessage(`{"stopReason":"end_turn"}`))
		if err != nil || res.Phase != "completed" {
			t.Fatalf("completePrompt = %+v, %v", res, err)
		}

		var sawCommentary, sawToolOutput, sawResult bool
		var subActions []string
		for _, e := range events {
			if e.Type == "tool_use" && strings.Contains(string(e.Data), "invoke_subagent") {
				t.Fatalf("invoke_subagent should not emit raw tool_use: %+v", e)
			}
			if e.Type == "tool_use" && strings.Contains(string(e.Data), "line1\\nline2") {
				sawToolOutput = true
			}
			if e.Type == "message" && strings.Contains(string(e.Data), `"phase":"commentary"`) {
				if strings.Contains(string(e.Data), "Spawning subagent now.") {
					sawCommentary = true
				}
			}
			if e.Type == "subagent_progress" {
				var sub harness.SubagentEvent
				if err := json.Unmarshal(e.Data, &sub); err == nil {
					subActions = append(subActions, sub.Action)
				}
			}
			if e.Type == "result" {
				sawResult = true
				if e.Message != "Here is the final answer." {
					t.Fatalf("final result = %q, want post-tool reply only", e.Message)
				}
			}
		}
		if !sawCommentary || !sawToolOutput || !sawResult {
			t.Fatalf("missing expected events: commentary=%v toolOutput=%v result=%v", sawCommentary, sawToolOutput, sawResult)
		}
		if strings.Join(subActions, ",") != "started,updated,tool,completed" {
			t.Fatalf("subagent actions = %v, want started,updated,tool,completed", subActions)
		}
	})

	t.Run("manage_subagents kill cancels open subagent and foreign sessions are rejected", func(t *testing.T) {
		var events []harness.Event
		s := &runState{
			sessionID: "root-sess",
			attemptID: "att-2",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		mustHandle := func(params map[string]any) error {
			raw, _ := json.Marshal(params)
			return s.handle(wireMessage{Method: "session/update", Params: raw})
		}
		if err := mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "call-sub-1",
				"title":         "Run invoke_subagent",
				"status":        "completed",
				"rawInput":      map[string]any{"TypeName": "research", "Role": "Worker"},
				"content":       `{"conversationId":"conv-kill-1"}`,
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    "call-mgr-1",
				"title":         "Run manage_subagents",
				"status":        "completed",
				"rawInput":      map[string]any{"Action": "kill", "ConversationIds": []string{"conv-kill-1"}},
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := mustHandle(map[string]any{
			"sessionId": "unknown-foreign-sess",
			"update":    map[string]any{"sessionUpdate": "agent_message_chunk"},
		}); err == nil || !strings.Contains(err.Error(), "foreign session") {
			t.Fatalf("expected foreign session error, got %v", err)
		}
		var sawCancelled bool
		for _, e := range events {
			if e.Type == "subagent_progress" && strings.Contains(string(e.Data), `"action":"cancelled"`) {
				sawCancelled = true
			}
		}
		if !sawCancelled {
			t.Fatal("expected cancelled subagent event on manage_subagents kill")
		}
	})

	t.Run("tool_call_update preserves names caches manage_subagents and handles JSON-string rawOutput", func(t *testing.T) {
		var events []harness.Event
		s := &runState{
			sessionID: "root-sess",
			attemptID: "att-3",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		mustHandle := func(params map[string]any) {
			raw, _ := json.Marshal(params)
			if err := s.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
				t.Fatal(err)
			}
		}
		// 1. invoke_subagent starts pending without rawInput, then update has rawInput + kind:"other" + JSON-string rawOutput.
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "call-inv",
				"title":         "Run invoke_subagent",
				"kind":          "other",
				"status":        "pending",
			},
		})
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    "call-inv",
				"kind":          "other",
				"status":        "in_progress",
				"rawInput":      map[string]any{"TypeName": "research", "Role": "Deep Diver", "Prompt": "Check"},
				"rawOutput":     "Created:\n{\"conversationId\":\"conv-upd-1\"}",
			},
		})
		// Child tool call updates with kind:"read" and empty title must retain "read_file".
		mustHandle(map[string]any{
			"sessionId": "conv-upd-1",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "c-tc-1",
				"title":         "read_file",
				"kind":          "read",
				"status":        "pending",
			},
		})
		mustHandle(map[string]any{
			"sessionId": "conv-upd-1",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "c-tc-pending",
				"title":         "search",
				"kind":          "other",
				"status":        "pending",
			},
		})
		mustHandle(map[string]any{
			"sessionId": "conv-upd-1",
			"update": map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    "c-tc-1",
				"kind":          "read",
				"status":        "completed",
				"rawOutput":     "",
				"content":       []map[string]any{{"type": "tool_result", "content": []map[string]any{{"type": "text", "text": "nested content"}}}},
			},
		})
		// 2. Two-phase manage_subagents: rawInput on in_progress, omitted on completed status:"success".
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "call-kill",
				"title":         "Run manage_subagents",
				"kind":          "other",
				"status":        "in_progress",
				"rawInput":      map[string]any{"Action": "kill", "ConversationIds": []string{"conv-upd-1"}},
			},
		})
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    "call-kill",
				"kind":          "other",
				"status":        "success",
			},
		})
		// Post-close child updates are ignored.
		countBefore := len(events)
		mustHandle(map[string]any{
			"sessionId": "conv-upd-1",
			"update": map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]any{"type": "text", "text": "late text"},
			},
		})
		if len(events) != countBefore {
			t.Fatalf("expected closed child updates to be ignored, got %d new events", len(events)-countBefore)
		}

		var sawRole, sawPendingAsInProgress, sawNestedTool, sawCancelled bool
		for _, e := range events {
			if e.Type == "tool_use" && strings.Contains(string(e.Data), `"call-inv"`) {
				t.Fatalf("invoke_subagent leaked raw tool_use: %+v", e)
			}
			if e.Type != "subagent_progress" {
				continue
			}
			var ev harness.SubagentEvent
			if err := json.Unmarshal(e.Data, &ev); err != nil {
				t.Fatal(err)
			}
			if ev.Action == harness.SubagentActionUpdated && ev.Role == "Deep Diver" {
				sawRole = true
			}
			if ev.Action == harness.SubagentActionTool && ev.Tool != nil && ev.Tool.ID == "c-tc-pending" && ev.Tool.Status == "in_progress" {
				sawPendingAsInProgress = true
			}
			if ev.Action == harness.SubagentActionTool && ev.Tool != nil && ev.Tool.Name == "read_file" && ev.Tool.Status == "completed" && ev.Tool.Result == "nested content" {
				sawNestedTool = true
			}
			if ev.Action == harness.SubagentActionCancelled && ev.SubagentID == "call-inv" {
				sawCancelled = true
			}
		}
		if !sawRole || !sawPendingAsInProgress || !sawNestedTool || !sawCancelled {
			t.Fatalf("missing expected flags: role=%v pending=%v tool=%v cancelled=%v", sawRole, sawPendingAsInProgress, sawNestedTool, sawCancelled)
		}
	})

	t.Run("needs_input does not mark open subagent completed and 256-cap child does not fail foreign", func(t *testing.T) {
		var events []harness.Event
		s := &runState{
			sessionID: "root-sess",
			attemptID: "att-4",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		for i := range maxTrackedSubagents {
			s.ensureSubagent(fmt.Sprintf("sub-%d", i))
		}
		raw, _ := json.Marshal(map[string]any{
			"sessionId": "child-over-cap",
			"update": map[string]any{
				"sessionUpdate":   "agent_message_chunk",
				"parentSessionId": "root-sess",
				"content":         map[string]any{"type": "text", "text": "hi"},
			},
		})
		if err := s.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
			t.Fatalf("capped verified child should not fail root turn: %v", err)
		}
		eventsBefore := len(events)
		s.pendingText.WriteString(harness.ClarificationOpen + "Choice?" + harness.ClarificationClose)
		res, err := s.completePrompt(json.RawMessage(`{"stopReason":"end_turn"}`))
		if err != nil || res.Phase != "needs_input" {
			t.Fatalf("completePrompt = %+v, %v", res, err)
		}
		for _, e := range events[eventsBefore:] {
			if e.Type == "subagent_progress" && strings.Contains(string(e.Data), `"action":"completed"`) {
				t.Fatalf("needs_input must not mark open subagent completed: %s", e.Data)
			}
		}
	})

	t.Run("split-session merge closes both aliases on failure and empty rawOutput falls through to content", func(t *testing.T) {
		var events []harness.Event
		s := &runState{
			sessionID: "root-sess",
			attemptID: "att-5",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		mustHandle := func(params map[string]any) {
			raw, _ := json.Marshal(params)
			if err := s.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
				t.Fatal(err)
			}
		}
		// Child starts streaming before invoke_subagent reports conversationId.
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "call-merge-1",
				"title":         "Run invoke_subagent",
				"kind":          "other",
				"status":        "in_progress",
				"rawInput":      map[string]any{"TypeName": "research", "Role": "Merger"},
			},
		})
		mustHandle(map[string]any{
			"sessionId": "conv-merge-1",
			"update": map[string]any{
				"sessionUpdate":   "tool_call",
				"parentSessionId": "root-sess",
				"toolCallId":      "c-tc-1",
				"title":           "read_file",
				"status":          "completed",
				"rawOutput":       map[string]any{},
				"content":         []map[string]any{{"type": "text", "text": "from content"}},
			},
		})
		// invoke_subagent fails in the same update delivering conversationId.
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    "call-merge-1",
				"kind":          "other",
				"status":        "failed",
				"rawOutput":     map[string]any{"conversationId": "conv-merge-1", "error": "subagent crashed"},
			},
		})
		// Also verify later failure on already-merged subagent closes both aliases.
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "call-merge-2",
				"title":         "Run invoke_subagent",
				"status":        "in_progress",
			},
		})
		mustHandle(map[string]any{
			"sessionId": "conv-merge-2",
			"update": map[string]any{
				"sessionUpdate":   "agent_message_chunk",
				"parentSessionId": "root-sess",
				"content":         map[string]any{"type": "text", "text": "working"},
			},
		})
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    "call-merge-2",
				"status":        "in_progress",
				"content":       `{"conversationId":"conv-merge-2"}`,
			},
		})
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    "call-merge-2",
				"status":        "failed",
				"content":       "late crash",
			},
		})

		failedIDs := map[string]bool{}
		var sawContentFallback bool
		for _, e := range events {
			if e.Type != "subagent_progress" {
				continue
			}
			var ev harness.SubagentEvent
			if err := json.Unmarshal(e.Data, &ev); err != nil {
				t.Fatal(err)
			}
			if ev.Action == harness.SubagentActionTool && ev.Tool != nil && ev.Tool.Result == "from content" {
				sawContentFallback = true
			}
			if ev.Action == harness.SubagentActionFailed {
				failedIDs[ev.SubagentID] = true
			}
		}
		if !sawContentFallback {
			t.Fatal("empty {} rawOutput failed to fall through to content")
		}
		for _, id := range []string{"call-merge-1", "conv-merge-1", "call-merge-2", "conv-merge-2"} {
			if !failedIDs[id] {
				t.Fatalf("missing failed event for %q; got failedIDs=%v", id, failedIDs)
			}
		}
	})

	t.Run("structured type objects preserved, mixed text+conversationId links, and sub.closed propagates to existing", func(t *testing.T) {
		var events []harness.Event
		s := &runState{
			sessionID: "root-sess",
			attemptID: "att-6",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		mustHandle := func(params map[string]any) {
			raw, _ := json.Marshal(params)
			if err := s.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
				t.Fatal(err)
			}
		}
		// 1. Structured object with "type" and "message" must NOT be erased.
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    "tc-struct",
				"title":         "run_cmd",
				"status":        "failed",
				"rawOutput":     map[string]any{"type": "error", "message": "permission denied"},
			},
		})
		// 2. invoke_subagent fails FIRST (closing sub before conversationId arrives), THEN a child session starts under conv-late,
		// then another invoke_subagent fails in an update carrying BOTH "text" and "conversationId" -> must still extract conv-late & close existing.
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "call-preclosed",
				"title":         "Run invoke_subagent",
				"status":        "failed",
				"rawOutput":     "initial error",
			},
		})
		mustHandle(map[string]any{
			"sessionId": "conv-preclosed",
			"update": map[string]any{
				"sessionUpdate":   "agent_message_chunk",
				"parentSessionId": "root-sess",
				"content":         map[string]any{"type": "text", "text": "racing child"},
			},
		})
		mustHandle(map[string]any{
			"sessionId": "root-sess",
			"update": map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    "call-preclosed",
				"status":        "failed",
				"rawOutput":     map[string]any{"text": "Created", "conversationId": "conv-preclosed"},
			},
		})

		var sawStructOutput, sawExistingClosed bool
		for _, e := range events {
			if e.Type == "tool_use" && strings.Contains(string(e.Data), "permission denied") {
				sawStructOutput = true
			}
			if e.Type == "subagent_progress" {
				var ev harness.SubagentEvent
				if err := json.Unmarshal(e.Data, &ev); err == nil && ev.SubagentID == "conv-preclosed" && ev.Action == harness.SubagentActionFailed {
					sawExistingClosed = true
				}
			}
		}
		if !sawStructOutput {
			t.Fatal("structured JSON object with 'type' field was erased by extractToolOutput")
		}
		if !sawExistingClosed {
			t.Fatal("sub.closed + mixed text/conversationId did not propagate failure closure to existing")
		}
	})

	t.Run("throttles rapid subagent message chunks and flushes before tool_call", func(t *testing.T) {
		var events []harness.Event
		s := &runState{
			sessionID: "root-sess",
			attemptID: "att-burst",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		mustHandle := func(params map[string]any) {
			raw, _ := json.Marshal(params)
			if err := s.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
				t.Fatal(err)
			}
		}
		for i := range 50 {
			mustHandle(map[string]any{
				"sessionId": "conv-burst",
				"update": map[string]any{
					"sessionUpdate":   "agent_message_chunk",
					"parentSessionId": "root-sess",
					"content":         map[string]any{"type": "text", "text": fmt.Sprintf("c%d ", i)},
				},
			})
		}
		var burstMsgs int
		for _, e := range events {
			var ev harness.SubagentEvent
			if e.Type == "subagent_progress" && json.Unmarshal(e.Data, &ev) == nil && ev.Action == harness.SubagentActionMessage {
				burstMsgs++
			}
		}
		if burstMsgs != 1 {
			t.Fatalf("subagent message events during tight chunk burst = %d, want 1", burstMsgs)
		}
		mustHandle(map[string]any{
			"sessionId": "conv-burst",
			"update": map[string]any{
				"sessionUpdate":   "tool_call",
				"parentSessionId": "root-sess",
				"toolCallId":      "c-tc-burst",
				"title":           "read_file",
				"status":          "in_progress",
			},
		})
		var msgs []string
		for _, e := range events {
			var ev harness.SubagentEvent
			if e.Type == "subagent_progress" && json.Unmarshal(e.Data, &ev) == nil && ev.Action == harness.SubagentActionMessage {
				msgs = append(msgs, ev.Text)
			}
		}
		if len(msgs) != 2 || !strings.Contains(msgs[1], "c49 ") {
			t.Fatalf("flushed commentary messages = %+v, want full accumulated text through c49", msgs)
		}
	})
}

func TestAntigravityThoughtChunks(t *testing.T) {
	var events []harness.Event
	secret := "super-secret-token-value-123"
	emit := redactingEmit(func(e harness.Event) error {
		events = append(events, e)
		return nil
	}, []string{secret})
	s := &runState{
		sessionID: "sess-thought",
		attemptID: "att-thought",
		emit:      emit,
	}
	mustHandle := func(update map[string]any) {
		raw, _ := json.Marshal(map[string]any{
			"sessionId": "sess-thought",
			"update":    update,
		})
		if err := s.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
			t.Fatal(err)
		}
	}

	mustHandle(map[string]any{
		"sessionUpdate": "agent_thought_chunk",
		"content":       map[string]any{"type": "text", "text": "Checking " + harness.ClarificationOpen + "ignored" + harness.ClarificationClose + " "},
	})
	mustHandle(map[string]any{
		"sessionUpdate": "agent_thought_chunk",
		"content":       map[string]any{"type": "text", "text": "with " + secret},
	})
	mustHandle(map[string]any{
		"sessionUpdate": "agent_thought_chunk",
		"content":       map[string]any{"type": "text", "text": ""},
	})
	mustHandle(map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    "tc-1",
		"title":         "read_file",
		"status":        "in_progress",
	})
	mustHandle(map[string]any{
		"sessionUpdate": "agent_thought_chunk",
		"content":       map[string]any{"type": "text", "text": "After tool."},
	})
	mustHandle(map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": "Final answer."},
	})
	mustHandle(map[string]any{
		"sessionUpdate": "agent_thought_chunk",
		"content":       map[string]any{"type": "text", "text": "After message."},
	})

	res, err := s.completePrompt(json.RawMessage(`{"stopReason":"end_turn"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.Phase != "completed" || res.Clarification != nil {
		t.Fatalf("completePrompt = %+v, want completed with no clarification", res)
	}

	type reasoningPayload struct {
		Type     string `json:"type"`
		Delta    string `json:"delta"`
		ItemID   string `json:"itemId"`
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
	}
	var got []reasoningPayload
	var finalResult string
	for _, e := range events {
		switch e.Type {
		case "reasoning":
			if e.Message != "" {
				t.Fatalf("reasoning event.Message = %q, want empty", e.Message)
			}
			var p reasoningPayload
			if err := json.Unmarshal(e.Data, &p); err != nil {
				t.Fatalf("unmarshal reasoning data: %v", err)
			}
			if p.Type != "railgrid.reasoning" || p.ThreadID != "sess-thought" || p.TurnID != "att-thought" {
				t.Fatalf("unexpected reasoning payload: %+v", p)
			}
			if strings.Contains(p.Delta, secret) {
				t.Fatalf("secret leaked in reasoning delta: %q", p.Delta)
			}
			got = append(got, p)
		case "result":
			var r struct {
				Result string `json:"result"`
			}
			if err := json.Unmarshal(e.Data, &r); err != nil {
				t.Fatalf("unmarshal result data: %v", err)
			}
			finalResult = r.Result
		}
	}
	if finalResult != "Final answer." {
		t.Fatalf("final result = %q, want %q", finalResult, "Final answer.")
	}
	if len(got) != 4 {
		t.Fatalf("reasoning events = %d (%+v), want 4", len(got), got)
	}
	wantIDs := []string{"agy-thought-1", "agy-thought-1", "agy-thought-2", "agy-thought-3"}
	for i, wantID := range wantIDs {
		if got[i].ItemID != wantID {
			t.Fatalf("reasoning[%d].ItemID = %q, want %q", i, got[i].ItemID, wantID)
		}
	}
	if !strings.Contains(got[1].Delta, "[redacted]") {
		t.Fatalf("reasoning[1].Delta = %q, want redacted placeholder", got[1].Delta)
	}
}

func TestAntigravitySubagentThoughtChunks(t *testing.T) {
	prevInterval := antigravitySubagentDeltaInterval
	antigravitySubagentDeltaInterval = time.Hour
	t.Cleanup(func() { antigravitySubagentDeltaInterval = prevInterval })

	var events []harness.Event
	s := &runState{
		sessionID: "root-sess",
		attemptID: "att-sub-thought",
		emit:      func(e harness.Event) error { events = append(events, e); return nil },
	}
	mustHandle := func(params map[string]any) {
		raw, _ := json.Marshal(params)
		if err := s.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
			t.Fatal(err)
		}
	}

	mustHandle(map[string]any{
		"sessionId": "root-sess",
		"update": map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "call-sub-1",
			"title":         "invoke_subagent",
			"status":        "completed",
			"rawInput":      map[string]any{"TypeName": "research", "Role": "Thinker"},
			"content":       `{"conversationId":"conv-think"}`,
		},
	})
	mustHandle(map[string]any{
		"sessionId": "conv-think",
		"update": map[string]any{
			"sessionUpdate": "agent_thought_chunk",
			"content":       map[string]any{"type": "text", "text": "Step one. "},
		},
	})
	// Second chunk is buffered under throttle interval until message chunk flushes it.
	mustHandle(map[string]any{
		"sessionId": "conv-think",
		"update": map[string]any{
			"sessionUpdate": "agent_thought_chunk",
			"content":       map[string]any{"type": "text", "text": "Step two."},
		},
	})
	mustHandle(map[string]any{
		"sessionId": "conv-think",
		"update": map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": "Subagent answer."},
		},
	})
	mustHandle(map[string]any{
		"sessionId": "conv-think",
		"update": map[string]any{
			"sessionUpdate": "agent_thought_chunk",
			"content":       map[string]any{"type": "text", "text": "Trailing thought."},
		},
	})
	mustHandle(map[string]any{
		"sessionId": "conv-think",
		"update": map[string]any{
			"sessionUpdate": "session_completed",
		},
	})

	var reasoning []harness.SubagentEvent
	var completedText string
	for _, ev := range events {
		if ev.Type != "subagent_progress" {
			continue
		}
		var sub harness.SubagentEvent
		if err := json.Unmarshal(ev.Data, &sub); err != nil {
			t.Fatal(err)
		}
		switch sub.Action {
		case harness.SubagentActionReasoning:
			reasoning = append(reasoning, sub)
		case harness.SubagentActionCompleted:
			completedText = sub.Text
		}
	}
	if completedText != "Subagent answer." {
		t.Fatalf("completed text = %q, want %q (thoughts leaked into final?)", completedText, "Subagent answer.")
	}
	if len(reasoning) != 3 {
		t.Fatalf("reasoning events = %d (%+v), want 3", len(reasoning), reasoning)
	}
	if reasoning[0].MessageID != "call-sub-1-thought-1" || reasoning[0].Text != "Step one. " {
		t.Fatalf("reasoning[0] = %+v", reasoning[0])
	}
	if reasoning[1].MessageID != "call-sub-1-thought-1" || reasoning[1].Text != "Step one. Step two." {
		t.Fatalf("reasoning[1] = %+v", reasoning[1])
	}
	if reasoning[2].MessageID != "call-sub-1-thought-2" || reasoning[2].Text != "Trailing thought." {
		t.Fatalf("reasoning[2] = %+v", reasoning[2])
	}
}

func TestAntigravityDiffContentBlocks(t *testing.T) {
	t.Run("create edit delete unified diffs", func(t *testing.T) {
		createRaw := json.RawMessage(`[{"type":"diff","path":"hello.txt","oldText":"","newText":"line1\nline2\n"}]`)
		gotCreate := extractToolOutput(nil, createRaw)
		if !strings.Contains(gotCreate, "--- /dev/null\n+++ b/hello.txt\n@@ -0,0 +1,2 @@\n+line1\n+line2") {
			t.Fatalf("create diff = %q", gotCreate)
		}

		deleteRaw := json.RawMessage(`[{"type":"diff","path":"old.txt","oldText":"gone1\ngone2\n","newText":""}]`)
		gotDelete := extractToolOutput(nil, deleteRaw)
		if !strings.Contains(gotDelete, "--- a/old.txt\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-gone1\n-gone2") {
			t.Fatalf("delete diff = %q", gotDelete)
		}

		absRaw := json.RawMessage(`[{"type":"diff","path":"/tmp/note.txt","oldText":"old\n","newText":"new\n"}]`)
		gotAbs := extractToolOutput(nil, absRaw)
		if !strings.Contains(gotAbs, "--- a/tmp/note.txt\n+++ b/tmp/note.txt\n") {
			t.Fatalf("abs path diff = %q, want no double slash", gotAbs)
		}

		editOld := strings.Join([]string{"1", "2", "3", "4", "old", "6", "7", "8", "9"}, "\n") + "\n"
		editNew := strings.Join([]string{"1", "2", "3", "4", "new", "6", "7", "8", "9"}, "\n") + "\n"
		editJSON, _ := json.Marshal([]map[string]any{{"type": "diff", "path": "a/b.go", "oldText": editOld, "newText": editNew}})
		gotEdit := extractToolOutput(nil, editJSON)
		if !strings.Contains(gotEdit, "--- a/a/b.go\n+++ b/a/b.go\n@@ -2,7 +2,7 @@\n 2\n 3\n 4\n-old\n+new\n 6\n 7\n 8") {
			t.Fatalf("edit diff = %q", gotEdit)
		}
		if strings.Contains(gotEdit, "\n 1\n") || strings.Contains(gotEdit, "\n 9") {
			t.Fatalf("edit diff included lines outside 3-line context: %q", gotEdit)
		}
	})

	t.Run("large diff falls back to affix diff without quadratic DP", func(t *testing.T) {
		oldLines := make([]string, 700)
		newLines := make([]string, 700)
		for i := range 700 {
			oldLines[i] = fmt.Sprintf("line-%d", i)
			newLines[i] = fmt.Sprintf("line-%d", i)
		}
		newLines[350] = "changed-350"
		got := formatUnifiedDiff("big.txt", strings.Join(oldLines, "\n"), strings.Join(newLines, "\n"))
		if !strings.Contains(got, "--- a/big.txt\n+++ b/big.txt") || !strings.Contains(got, "-line-350\n+changed-350") {
			t.Fatalf("large diff missing expected change: %q", got[:min(len(got), 300)])
		}
	})

	t.Run("handleToolCallUpdate emits formatted diff output", func(t *testing.T) {
		var events []harness.Event
		s := &runState{
			sessionID: "sess-diff",
			attemptID: "att-diff",
			emit:      func(e harness.Event) error { events = append(events, e); return nil },
		}
		raw, _ := json.Marshal(map[string]any{
			"sessionId": "sess-diff",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "tc-diff-1",
				"title":         "edit_file",
				"status":        "completed",
				"content": []map[string]any{{
					"type":    "diff",
					"path":    "note.txt",
					"oldText": "before\n",
					"newText": "after\n",
				}},
			},
		})
		if err := s.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0].Type != "tool_use" {
			t.Fatalf("events = %+v, want 1 tool_use", events)
		}
		if !strings.Contains(string(events[0].Data), "--- a/note.txt") || !strings.Contains(string(events[0].Data), "+after") {
			t.Fatalf("tool_use data missing formatted diff: %s", events[0].Data)
		}
	})
}

func TestAntigravityMultimodalPromptBlocks(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "pixel.png")
	audioPath := filepath.Join(dir, "clip.wav")
	txtPath := filepath.Join(dir, "notes.txt")
	bigPath := filepath.Join(dir, "big.txt")
	symPath := filepath.Join(dir, "link.png")
	imgBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3}
	audioBytes := []byte("RIFFfakewav")
	txtBytes := []byte("hello embedded context")
	if err := os.WriteFile(imgPath, imgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(audioPath, audioBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(txtPath, txtBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bigPath, bytes.Repeat([]byte("x"), int(maxInlineTextBytes)+10), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(imgPath, symPath); err != nil {
		t.Fatal(err)
	}

	files := []harness.InputFile{
		{ID: "i1", Name: "pixel.png", MediaType: "image/png; charset=binary", Path: imgPath},
		{ID: "a1", Name: "clip.wav", MediaType: "audio/wav", Path: audioPath},
		{ID: "t1", Name: "notes.txt", MediaType: "text/plain", Path: txtPath},
		{ID: "b1", Name: "big.txt", MediaType: "text/plain", Path: bigPath},
		{ID: "s1", Name: "link.png", MediaType: "image/png", Path: symPath},
	}

	// Unadvertised capabilities keep text-only prompt.
	plainBlocks := buildPromptBlocks("hello", dir, files, promptCapabilities{})
	if len(plainBlocks) != 1 || plainBlocks[0]["type"] != "text" {
		t.Fatalf("unadvertised blocks = %+v, want single text block", plainBlocks)
	}

	// Advertised capabilities embed image, audio, and resource while skipping big + symlink.
	bin, stateDir := fakeAgyBinary(t, "prompt-capabilities")
	res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
		AttemptID:    "mm-1",
		Workdir:      dir,
		Instructions: "inspect attachments",
		InputFiles:   files,
		Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	rawReqs, err := os.ReadFile(filepath.Join(stateDir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reqs []struct {
		Method string `json:"method"`
		Params struct {
			Prompt []map[string]any `json:"prompt"`
		} `json:"params"`
	}
	if err := json.Unmarshal(rawReqs, &reqs); err != nil {
		t.Fatal(err)
	}
	var prompt []map[string]any
	for _, r := range reqs {
		if r.Method == "session/prompt" {
			prompt = r.Params.Prompt
			break
		}
	}
	if len(prompt) != 4 {
		t.Fatalf("prompt blocks = %d (%+v), want 4 (text, image, audio, resource)", len(prompt), prompt)
	}
	if prompt[0]["type"] != "text" || prompt[1]["type"] != "image" || prompt[1]["mimeType"] != "image/png" ||
		prompt[2]["type"] != "audio" || prompt[2]["mimeType"] != "audio/wav" ||
		prompt[3]["type"] != "resource" {
		t.Fatalf("unexpected prompt block types: %+v", prompt)
	}
	resObj, _ := prompt[3]["resource"].(map[string]any)
	if resObj["text"] != string(txtBytes) || resObj["mimeType"] != "text/plain" || !strings.HasPrefix(resObj["uri"].(string), "file://") {
		t.Fatalf("unexpected embedded resource: %+v", resObj)
	}

	// Aggregate budget cap stops embedding further images after maxInlineTotalBytes.
	largeImgPath := filepath.Join(dir, "large.png")
	if err := os.WriteFile(largeImgPath, make([]byte, maxInlineImageBytes-100), 0o600); err != nil {
		t.Fatal(err)
	}
	capped := buildPromptBlocks("cap", dir, []harness.InputFile{
		{ID: "l1", Name: "large1.png", MediaType: "image/png", Path: largeImgPath},
		{ID: "l2", Name: "large2.png", MediaType: "image/png", Path: largeImgPath},
	}, promptCapabilities{Image: true})
	if len(capped) != 2 {
		t.Fatalf("aggregate budget cap produced %d blocks, want 2 (text + 1 image)", len(capped))
	}

	// Paths outside workdir are rejected, and image/svg+xml routes to resource (not raster image).
	outsidePath := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outsidePath, imgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	svgPath := filepath.Join(dir, "icon.svg")
	if err := os.WriteFile(svgPath, []byte("<svg></svg>"), 0o600); err != nil {
		t.Fatal(err)
	}
	routed := buildPromptBlocks("route", dir, []harness.InputFile{
		{ID: "o1", Name: "secret.png", MediaType: "image/png", Path: outsidePath},
		{ID: "v1", Name: "icon.svg", MediaType: "image/svg+xml", Path: svgPath},
	}, promptCapabilities{Image: true, EmbeddedContext: true})
	if len(routed) != 2 || routed[1]["type"] != "resource" {
		t.Fatalf("routed blocks = %+v, want [text, resource(svg)] with outside path skipped", routed)
	}
}

func TestAntigravityRichToolCallUpdates(t *testing.T) {
	var events []harness.Event
	s := &runState{
		sessionID: "sess-rich",
		attemptID: "att-rich",
		emit:      func(e harness.Event) error { events = append(events, e); return nil },
	}
	mustHandle := func(update map[string]any) {
		raw, _ := json.Marshal(map[string]any{"sessionId": "sess-rich", "update": update})
		if err := s.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
			t.Fatal(err)
		}
	}

	line := 42
	mustHandle(map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    "tc-rich-1",
		"title":         "run_command",
		"kind":          "execute",
		"status":        "in_progress",
		"rawInput":      map[string]any{"CommandLine": "go test ./..."},
		"locations":     []map[string]any{{"path": "/repo/main.go", "line": line}},
	})
	// Partial update omits kind, rawInput, and locations; streams terminal output.
	mustHandle(map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    "tc-rich-1",
		"status":        "in_progress",
		"content":       []map[string]any{{"type": "terminal", "terminalId": "term-9", "output": "ok pkg/a"}},
	})
	// Final update has only terminalId (no output text).
	mustHandle(map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    "tc-rich-1",
		"status":        "completed",
		"content":       []map[string]any{{"type": "terminal", "terminalId": "term-9"}},
	})

	if len(events) != 3 {
		t.Fatalf("events = %d, want 3", len(events))
	}
	var p1, p2, p3 struct {
		Item struct {
			Kind      string            `json:"kind"`
			Command   string            `json:"command"`
			Output    string            `json:"output"`
			Locations []acpToolLocation `json:"locations"`
		} `json:"item"`
	}
	_ = json.Unmarshal(events[0].Data, &p1)
	_ = json.Unmarshal(events[1].Data, &p2)
	_ = json.Unmarshal(events[2].Data, &p3)

	if p1.Item.Kind != "execute" || len(p1.Item.Locations) != 1 || p1.Item.Locations[0].Path != "/repo/main.go" || *p1.Item.Locations[0].Line != 42 {
		t.Fatalf("start item = %+v", p1.Item)
	}
	if p2.Item.Kind != "execute" || !strings.Contains(p2.Item.Command, "go test") || len(p2.Item.Locations) != 1 || p2.Item.Output != "ok pkg/a" {
		t.Fatalf("partial update did not inherit fields or extract terminal output: %+v", p2.Item)
	}
	if p3.Item.Output != "[terminal term-9]" {
		t.Fatalf("terminal id fallback = %q, want [terminal term-9]", p3.Item.Output)
	}
}

func TestAntigravityPlanUpdates(t *testing.T) {
	var events []harness.Event
	s := &runState{
		sessionID: "sess-plan",
		attemptID: "att-plan",
		emit:      func(e harness.Event) error { events = append(events, e); return nil },
	}
	mustHandle := func(update map[string]any) {
		raw, _ := json.Marshal(map[string]any{
			"sessionId": "sess-plan",
			"update":    update,
		})
		if err := s.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
			t.Fatal(err)
		}
	}

	// ACP entries format with mixed statuses, blank entry, and long content.
	longText := strings.Repeat("a", maxPlanStepRunes+25)
	entries := []map[string]any{
		{"content": "Inspect\n  codebase", "priority": "high", "status": "done"},
		{"content": "   ", "status": "pending"},
		{"content": "Apply fix", "status": "inProgress"},
		{"content": longText, "status": "queued"},
	}
	for range maxPlanSteps + 5 {
		entries = append(entries, map[string]any{"content": "extra", "status": "pending"})
	}
	mustHandle(map[string]any{
		"sessionUpdate": "plan",
		"entries":       entries,
	})

	// Steps format with title + activeForm.
	mustHandle(map[string]any{
		"sessionUpdate": "plan",
		"steps": []map[string]any{
			{"title": "Run tests", "activeForm": "Running tests", "status": "in_progress"},
		},
	})

	// Empty plan emits nothing.
	mustHandle(map[string]any{
		"sessionUpdate": "plan",
		"entries":       []map[string]any{{"content": "  ", "status": "pending"}},
	})

	if len(events) != 2 {
		t.Fatalf("plan events = %d, want 2", len(events))
	}
	for _, ev := range events {
		if ev.Type != "plan" || ev.Message != "" {
			t.Fatalf("unexpected plan event header: %+v", ev)
		}
	}
	var p1 struct {
		Type  string        `json:"type"`
		Steps []acpPlanStep `json:"steps"`
	}
	if err := json.Unmarshal(events[0].Data, &p1); err != nil {
		t.Fatal(err)
	}
	if p1.Type != "railgrid.plan" || len(p1.Steps) != maxPlanSteps {
		t.Fatalf("plan 1 = %+v, want type=railgrid.plan and %d steps", p1, maxPlanSteps)
	}
	if p1.Steps[0].Content != "Inspect codebase" || p1.Steps[0].Status != "completed" {
		t.Fatalf("step 0 = %+v", p1.Steps[0])
	}
	if p1.Steps[1].Content != "Apply fix" || p1.Steps[1].Status != "in_progress" {
		t.Fatalf("step 1 = %+v", p1.Steps[1])
	}
	if len([]rune(p1.Steps[2].Content)) != maxPlanStepRunes || p1.Steps[2].Status != "pending" {
		t.Fatalf("step 2 = %+v (runes=%d)", p1.Steps[2], len([]rune(p1.Steps[2].Content)))
	}

	var p2 struct {
		Type  string        `json:"type"`
		Steps []acpPlanStep `json:"steps"`
	}
	if err := json.Unmarshal(events[1].Data, &p2); err != nil {
		t.Fatal(err)
	}
	if p2.Type != "railgrid.plan" || len(p2.Steps) != 1 || p2.Steps[0].Content != "Run tests" || p2.Steps[0].ActiveForm != "Running tests" || p2.Steps[0].Status != "in_progress" {
		t.Fatalf("plan 2 = %+v", p2)
	}
}

func TestAntigravitySystemPromptAppendAndFallback(t *testing.T) {
	t.Run("advertised sends _meta.antigravity.systemPrompt.append on new and resume", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			sessionID string
			wantMeth  string
		}{
			{name: "new", wantMeth: "session/new"},
			{name: "resume", sessionID: "agy-sess-1", wantMeth: "session/resume"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bin, stateDir := fakeAgyBinary(t, "system-prompt-append")
				res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
					AttemptID:    "sp-1",
					Workdir:      t.TempDir(),
					SessionID:    tc.sessionID,
					SystemPrompt: "Be concise.",
					Instructions: "Summarize the diff.",
					Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
				}, nil)
				if err != nil || res.Phase != "completed" {
					t.Fatalf("Run = %+v, %v", res, err)
				}
				rawReqs, err := os.ReadFile(filepath.Join(stateDir, "requests.json"))
				if err != nil {
					t.Fatal(err)
				}
				var reqs []struct {
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if err := json.Unmarshal(rawReqs, &reqs); err != nil {
					t.Fatal(err)
				}
				var sawSession, sawPrompt bool
				for _, req := range reqs {
					if req.Method == tc.wantMeth {
						sawSession = true
						meta, _ := req.Params["_meta"].(map[string]any)
						agy, _ := meta["antigravity"].(map[string]any)
						sp, _ := agy["systemPrompt"].(map[string]any)
						appendText, _ := sp["append"].(string)
						if !strings.Contains(appendText, "Be concise.") || !strings.Contains(appendText, clarificationSystemPrompt) {
							t.Fatalf("%s _meta.antigravity.systemPrompt.append = %q", tc.wantMeth, appendText)
						}
					}
					if req.Method == "session/prompt" {
						sawPrompt = true
						blocks, _ := req.Params["prompt"].([]any)
						first, _ := blocks[0].(map[string]any)
						text, _ := first["text"].(string)
						if text != "Summarize the diff." {
							t.Fatalf("session/prompt text = %q, want exact launch.Instructions", text)
						}
					}
				}
				if !sawSession || !sawPrompt {
					t.Fatalf("missing expected calls: session=%v prompt=%v", sawSession, sawPrompt)
				}
			})
		}
	})

	t.Run("fallback prepends systemPrompt and clarificationPreamble when unadvertised", func(t *testing.T) {
		bin, stateDir := fakeAgyBinary(t, "success")
		res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
			AttemptID:    "sp-fb",
			Workdir:      t.TempDir(),
			SystemPrompt: "Be concise.",
			Instructions: "Summarize the diff.",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "AIzaTestApiKey12345"},
		}, nil)
		if err != nil || res.Phase != "completed" {
			t.Fatalf("Run = %+v, %v", res, err)
		}
		rawReqs, err := os.ReadFile(filepath.Join(stateDir, "requests.json"))
		if err != nil {
			t.Fatal(err)
		}
		var reqs []struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal(rawReqs, &reqs); err != nil {
			t.Fatal(err)
		}
		for _, req := range reqs {
			if req.Method == "session/new" {
				if _, hasMeta := req.Params["_meta"]; hasMeta {
					t.Fatalf("session/new unexpectedly carried _meta: %+v", req.Params["_meta"])
				}
			}
			if req.Method == "session/prompt" {
				blocks, _ := req.Params["prompt"].([]any)
				first, _ := blocks[0].(map[string]any)
				text, _ := first["text"].(string)
				if !strings.HasPrefix(text, "[standing instructions]\nBe concise.\n\n"+clarificationPreamble) || !strings.HasSuffix(text, "Summarize the diff.") {
					t.Fatalf("fallback prompt text = %q", text)
				}
			}
		}
	})
}

func TestAntigravityRound1RegressionFixes(t *testing.T) {
	// 1. extractToolOutput prefers diff over rawOutput, and prefers rawOutput over bare [terminal id].
	diffBlock := json.RawMessage(`[{"type":"diff","path":"/repo/a.go","oldText":"old\n","newText":"new\n"}]`)
	rawSummary := json.RawMessage(`"Edited a.go"`)
	if got := extractToolOutput(rawSummary, diffBlock); !strings.Contains(got, "--- a/repo/a.go") || !strings.Contains(got, "-old") {
		t.Fatalf("extractToolOutput dropped diff in favor of rawOutput: %q", got)
	}
	bareTerm := json.RawMessage(`[{"type":"terminal","terminalId":"t1"}]`)
	if got := extractToolOutput(json.RawMessage(`"hello stdout"`), bareTerm); got != "hello stdout" {
		t.Fatalf("extractToolOutput let bare terminal placeholder shadow rawOutput: %q", got)
	}

	// 2. computeDiffOps strips prefix/suffix before DP limit on >700-line files.
	lines := make([]string, 720)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i+1)
	}
	oldLarge := strings.Join(lines, "\n") + "\n"
	lines[40] = "line 41 CHANGED"
	lines[60] = "line 61 CHANGED"
	newLarge := strings.Join(lines, "\n") + "\n"
	largeDiff := formatUnifiedDiff("/repo/big.go", oldLarge, newLarge)
	if strings.Count(largeDiff, "@@ ") != 2 {
		t.Fatalf("expected 2 compact hunks on >700-line file, got:\n%s", largeDiff)
	}

	// 3. Trailing-newline-only diff and CRLF stripping.
	tnl := formatUnifiedDiff("/repo/f.txt", "alpha\n", "alpha")
	if !strings.Contains(tnl, "No newline at end of file") {
		t.Fatalf("expected trailing newline diff, got %q", tnl)
	}
	crlf := formatUnifiedDiff("/repo/c.txt", "a\r\nb\r\n", "a\r\nc\r\n")
	if strings.Contains(crlf, "\r") {
		t.Fatalf("expected CR stripped from diff, got %q", crlf)
	}

	// 4. Malformed locations JSON does not drop update; empty {} rawInput does not wipe command.
	var events []harness.Event
	s := &runState{
		sessionID: "sess-r1",
		attemptID: "att-r1",
		emit:      func(e harness.Event) error { events = append(events, e); return nil },
	}
	must := func(update map[string]any) {
		raw, _ := json.Marshal(map[string]any{"sessionId": "sess-r1", "update": update})
		if err := s.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
			t.Fatal(err)
		}
	}
	must(map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    "tc-r1",
		"title":         "run",
		"status":        "in_progress",
		"rawInput":      map[string]any{"cmd": "ls"},
		"locations":     "not-an-array",
	})
	must(map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    "tc-r1",
		"status":        "completed",
		"rawInput":      map[string]any{},
		"output":        "ok",
	})
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2 (malformed locations must not drop tool event)", len(events))
	}
	var payload struct {
		Item struct {
			Command string `json:"command"`
			Status  string `json:"status"`
		} `json:"item"`
	}
	_ = json.Unmarshal(events[1].Data, &payload)
	if !strings.Contains(payload.Item.Command, "ls") || payload.Item.Status != "completed" {
		t.Fatalf("empty {} rawInput wiped cached command: %+v", payload.Item)
	}

	// 5. Untyped JSON object with error/exit_code preserves error diagnostics.
	errObj := json.RawMessage(`{"output":"partial","error":"permission denied","exit_code":1}`)
	if got := extractToolOutput(errObj, nil); !strings.Contains(got, "permission denied") || !strings.Contains(got, "exit_code") {
		t.Fatalf("extractToolOutput dropped sibling error diagnostics: %q", got)
	}

	// 6. Late duplicate tool_call_update after completion does not split final prose,
	//    and trailing root-session thought preserves "Done." instead of concatenating s.text.
	var evs []harness.Event
	rs := &runState{
		sessionID: "sess-r2",
		attemptID: "att-r2",
		emit:      func(e harness.Event) error { evs = append(evs, e); return nil },
	}
	send := func(update map[string]any) {
		raw, _ := json.Marshal(map[string]any{"sessionId": "sess-r2", "update": update})
		if err := rs.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
			t.Fatal(err)
		}
	}
	send(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Checking files."}})
	send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "tc-dup", "title": "ls", "status": "in_progress"})
	send(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "tc-dup", "status": "completed"})
	send(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Do"}})
	send(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "tc-dup", "status": "completed"})
	send(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "ne."}})
	send(map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]any{"type": "text", "text": "All good."}})
	if _, err := rs.completePrompt(nil); err != nil {
		t.Fatal(err)
	}
	if len(evs) == 0 || evs[len(evs)-1].Message != "Done." {
		t.Fatalf("completePrompt final event Message = %q, want %q", evs[len(evs)-1].Message, "Done.")
	}

	// 7. Cancelled invoke_subagent closes as SubagentActionCancelled instead of settling completed.
	var cancelEvents []harness.Event
	cs := &runState{
		sessionID: "sess-cancel",
		attemptID: "att-cancel",
		emit:      func(e harness.Event) error { cancelEvents = append(cancelEvents, e); return nil },
	}
	sendCancel := func(update map[string]any) {
		raw, _ := json.Marshal(map[string]any{"sessionId": "sess-cancel", "update": update})
		if err := cs.handle(wireMessage{Method: "session/update", Params: raw}); err != nil {
			t.Fatal(err)
		}
	}
	sendCancel(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "sub-c1", "title": "invoke_subagent", "status": "in_progress", "rawInput": map[string]any{"TypeName": "research", "Role": "Scout"}})
	sendCancel(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "sub-c1", "title": "invoke_subagent", "status": "cancelled"})
	if _, err := cs.completePrompt(nil); err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, ev := range cancelEvents {
		if ev.Type != "subagent_progress" {
			continue
		}
		var sub harness.SubagentEvent
		if json.Unmarshal(ev.Data, &sub) == nil {
			actions = append(actions, sub.Action)
		}
	}
	if len(actions) < 2 || actions[len(actions)-1] != harness.SubagentActionCancelled {
		t.Fatalf("cancelled invoke_subagent actions = %v, want terminal %q", actions, harness.SubagentActionCancelled)
	}
}

type permissionFunc func(context.Context, harness.PermissionRequest) (harness.PermissionVerdict, error)

func (f permissionFunc) AskPermission(ctx context.Context, req harness.PermissionRequest) (harness.PermissionVerdict, error) {
	return f(ctx, req)
}
