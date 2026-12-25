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
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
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
		geminiDir := ""
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "--gemini-dir" {
				geminiDir = args[i+1]
				break
			}
		}
		if geminiDir == "" {
			if home := os.Getenv("HOME"); home != "" {
				geminiDir = filepath.Join(home, ".gemini")
			}
		}
		if geminiDir != "" {
			settingsPath := filepath.Join(geminiDir, "antigravity-cli", "settings.json")
			if data, err := os.ReadFile(settingsPath); err == nil {
				_ = os.WriteFile(filepath.Join(stateDir, "seen-settings.json"), data, 0o600)
			}
			hostMarker := filepath.Join(filepath.Dir(geminiDir), "host-oauth-token.txt")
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
			if scenario == "native-system-prompt" {
				result["agentCapabilities"] = map[string]any{
					"_meta": map[string]any{
						"antigravity": map[string]any{
							"systemPrompt": map[string]any{"append": true},
						},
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
			case "mcp-policy":
				ask := func(permID, toolName string) string {
					writeRPC(map[string]any{
						"jsonrpc": "2.0",
						"id":      permID,
						"method":  "session/request_permission",
						"params": map[string]any{
							"sessionId": sessionID,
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
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": fmt.Sprintf("allow=%s,deny=%s", v1, v2)},
						},
					},
				})
				writeRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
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
		res, err := New(Config{Binary: bin, Home: home, AllowedTools: []string{"Bash(git *)"}, AllowHostAuth: true}).Run(context.Background(), harness.Launch{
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
		if err != nil {
			t.Fatalf("reading apikey settings: %v", err)
		}
		var settings map[string]any
		if err := json.Unmarshal(rawSettings, &settings); err != nil {
			t.Fatalf("decoding apikey settings %q: %v", rawSettings, err)
		}
		if settings["modelProvider"] != "gemini" || settings["enableTerminalSandbox"] != true {
			t.Fatalf("apikey settings = %q, want modelProvider=gemini and enableTerminalSandbox=true", rawSettings)
		}
		perms, _ := settings["permissions"].(map[string]any)
		allow, _ := perms["allow"].([]any)
		if len(allow) != 1 || allow[0] != "Bash(git *)" {
			t.Fatalf("apikey settings permissions.allow = %#v, want [\"Bash(git *)\"]", perms["allow"])
		}
		rawArgs, _ := os.ReadFile(filepath.Join(stateDir, "args.json"))
		var launchArgs []string
		if err := json.Unmarshal(rawArgs, &launchArgs); err != nil {
			t.Fatalf("unmarshal args.json: %v", err)
		}
		if slices.Contains(launchArgs, "--sandbox") {
			t.Fatalf("default launch args unexpectedly included --sandbox: %v", launchArgs)
		}
		if !slices.Contains(launchArgs, "--gemini-dir") {
			t.Fatalf("BYO launch args missing --gemini-dir: %v", launchArgs)
		}
		if !slices.Contains(launchArgs, "--include-default-customizations=false") {
			t.Fatalf("BYO launch args missing --include-default-customizations=false: %v", launchArgs)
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
		bin, stateDir := fakeAgyBinary(t, "elicitation")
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
		rawReqs, _ := os.ReadFile(filepath.Join(stateDir, "requests.json"))
		if !strings.Contains(string(rawReqs), `"elicitation":{"form":{}}`) {
			t.Fatalf("expected initialize to advertise elicitation.form, requests = %s", rawReqs)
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
		if err != nil || res.Phase != "needs_input" || !strings.Contains(res.Blocker, "agy acp --login") {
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

		// Write token and expire TTL while keeping the cached sig aligned: a transient
		// timeout with unchanged credentials preserves prior "ready" state.
		cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(cliDir, 0o700); err != nil {
			t.Fatal(err)
		}
		tokPath := filepath.Join(cliDir, "antigravity-oauth-token")
		if err := os.WriteFile(tokPath, []byte("tok"), 0o600); err != nil {
			t.Fatal(err)
		}
		adapter.hostAuthMu.Lock()
		adapter.hostAuthCacheSig = hostAuthFileSignature(home)
		adapter.hostAuthCacheAt = time.Now().Add(-hostAuthCacheTTL - time.Second)
		adapter.hostAuthMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if got := adapter.ProbeHostAuth(ctx); got != hostAuthReady {
			t.Fatalf("ProbeHostAuth on timeout with unchanged sig = %q, want preserved %q", got, hostAuthReady)
		}

		// Changing the token invalidates the cached signature; on timeout we must not
		// fail open to the prior "ready" state.
		if err := os.WriteFile(tokPath, []byte("tok-changed"), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx2, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel2()
		if got := adapter.ProbeHostAuth(ctx2); got != hostAuthLoginRequired {
			t.Fatalf("ProbeHostAuth on timeout with changed sig = %q, want %q", got, hostAuthLoginRequired)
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

	t.Run("native host home accepts interactive customizations and preserves settings.json", func(t *testing.T) {
		fakeUserHome := t.TempDir()
		t.Setenv("HOME", fakeUserHome)
		cliDir := filepath.Join(fakeUserHome, ".gemini", "antigravity-cli")
		for _, dir := range []string{
			filepath.Join(cliDir, "plugins"),
			filepath.Join(fakeUserHome, ".gemini"),
			filepath.Join(fakeUserHome, ".agents"),
		} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		for _, f := range []string{
			filepath.Join(cliDir, "mcp_config.json"),
			filepath.Join(cliDir, "hooks.json"),
			filepath.Join(fakeUserHome, ".gemini", "hooks.json"),
			filepath.Join(fakeUserHome, ".agents", "mcp_config.json"),
		} {
			if err := os.WriteFile(f, []byte(`{"user":true}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		settingsPath := filepath.Join(cliDir, "settings.json")
		originalSettings := []byte(`{"userSetting":true}`)
		if err := os.WriteFile(settingsPath, originalSettings, 0o600); err != nil {
			t.Fatal(err)
		}

		bin, stateDir := fakeAgyBinary(t, "success")
		credState := t.TempDir()
		a := New(Config{Binary: bin, CredentialStateDir: credState, PermissionMode: PermissionAcceptEdits, AllowedTools: []string{"Bash(git *)"}, AllowHostAuth: true})
		info, err := a.Probe(context.Background())
		if err != nil || !info.Ready {
			t.Fatalf("native Probe failed: info=%+v err=%v", info, err)
		}
		res, err := a.Run(context.Background(), harness.Launch{
			AttemptID:    "native-agy",
			Workdir:      t.TempDir(),
			Instructions: "hello",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityHost},
		}, nil)
		if err != nil || res.Phase != "completed" {
			t.Fatalf("native Run failed: res=%+v err=%v", res, err)
		}
		rawArgs, _ := os.ReadFile(filepath.Join(stateDir, "args.json"))
		var launchArgs []string
		if err := json.Unmarshal(rawArgs, &launchArgs); err != nil {
			t.Fatalf("unmarshal args.json: %v", err)
		}
		for _, forbidden := range []string{"--gemini-dir", "--include-default-customizations=false", "--sandbox", "--dangerously-skip-permissions"} {
			if slices.Contains(launchArgs, forbidden) {
				t.Fatalf("native host launch args unexpectedly included %s: %v", forbidden, launchArgs)
			}
		}
		if got, err := os.ReadFile(settingsPath); err != nil || string(got) != string(originalSettings) {
			t.Fatalf("host settings.json was modified: got=%q err=%v", got, err)
		}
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

func TestAntigravityHostHomeSerialization(t *testing.T) {
	bin, stateDir := fakeAgyBinary(t, "gate-startup")
	home := t.TempDir()
	adapter := New(Config{Binary: bin, Home: home, AllowHostAuth: true}).(*Adapter)

	runDone := make(chan error, 1)
	go func() {
		res, err := adapter.Run(context.Background(), harness.Launch{
			AttemptID:    "att-lock",
			Workdir:      t.TempDir(),
			Instructions: "hello",
			Credential:   harness.Credential{Kind: harness.CredentialAntigravityHost},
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
		t.Fatalf("probe overlapped with antigravity host-auth Run startup (probe=%v models=%v)", probeFinished.Load(), modelsFinished.Load())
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
	emit := acp.RedactingEmit(func(e harness.Event) error {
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
		case "progress":
			var p reasoningPayload
			if err := json.Unmarshal(e.Data, &p); err != nil || p.Type == "" {
				continue
			}
			if e.Message != "" {
				t.Fatalf("reasoning event.Message = %q, want empty", e.Message)
			}
			if p.Type != "railgrid.reasoning_delta" || p.ThreadID != "sess-thought" || p.TurnID != "att-thought" {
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
	wantIDs := []string{"agy-reasoning-1", "agy-reasoning-1", "agy-reasoning-2", "agy-reasoning-3"}
	for i, wantID := range wantIDs {
		if got[i].ItemID != wantID {
			t.Fatalf("reasoning[%d].ItemID = %q, want %q", i, got[i].ItemID, wantID)
		}
	}
	if !strings.Contains(got[1].Delta, "[redacted]") {
		t.Fatalf("reasoning[1].Delta = %q, want redacted placeholder", got[1].Delta)
	}
}

type permissionFunc func(context.Context, harness.PermissionRequest) (harness.PermissionVerdict, error)

func (f permissionFunc) AskPermission(ctx context.Context, req harness.PermissionRequest) (harness.PermissionVerdict, error) {
	return f(ctx, req)
}

func TestAntigravityMCPPolicyAutoApproveAndDeny(t *testing.T) {
	bin, _ := fakeAgyBinary(t, "mcp-policy")
	called := 0
	var final string
	res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
		AttemptID:    "att-mcp",
		Workdir:      t.TempDir(),
		Instructions: "test mcp policy",
		Permissions: permissionFunc(func(context.Context, harness.PermissionRequest) (harness.PermissionVerdict, error) {
			called++
			return harness.PermissionVerdict{Allow: false}, nil
		}),
		Credential: harness.Credential{
			Kind:  harness.CredentialAntigravityAPIKey,
			Value: "k",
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
	if called != 1 {
		t.Fatalf("expected MCPPolicy to auto-approve self-gated rg and prompt once for non-self-gated other, called=%d", called)
	}
}

func TestIsAuthOutputIgnoresCertificateAuthorityErrors(t *testing.T) {
	if acp.IsAuthOutput([]byte("x509: certificate signed by unknown authority")) {
		t.Fatal("certificate authority error must not be treated as login required")
	}
	if !acp.IsAuthOutput([]byte("unauthenticated: please sign in")) {
		t.Fatal("expected real unauthenticated error to match isAuthOutput")
	}
}

func TestAntigravityNativeSystemPrompt(t *testing.T) {
	bin, stateDir := fakeAgyBinary(t, "native-system-prompt")
	res, err := New(Config{Binary: bin, Home: t.TempDir()}).Run(context.Background(), harness.Launch{
		AttemptID:    "att-sys",
		Workdir:      t.TempDir(),
		SystemPrompt: "You are Railgrid Antigravity.",
		Instructions: "Build a todo app.",
		Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "k"},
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
			meta, _ := params["_meta"].(map[string]any)
			agy, _ := meta["antigravity"].(map[string]any)
			sp, _ := agy["systemPrompt"].(map[string]any)
			text, _ := sp["append"].(string)
			if !strings.Contains(text, "You are Railgrid Antigravity.") || !strings.Contains(text, "Runner protocol:") {
				t.Fatalf("_meta.antigravity.systemPrompt.append missing expected instructions: %#v", params["_meta"])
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

func TestAntigravityInputDirValidatedAndNotAddedAsWorkspaceFolder(t *testing.T) {
	bin, stateDir := fakeAgyBinary(t, "native-system-prompt")
	worktreeRoot := t.TempDir()
	workdir := filepath.Join(worktreeRoot, "task-1", "attempt-1")
	inputDir := filepath.Join(worktreeRoot, ".inputs", "attempt-1")
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(inputDir, 0o700); err != nil {
		t.Fatal(err)
	}
	adapter := New(Config{
		Binary:       bin,
		Home:         t.TempDir(),
		WorktreeRoot: worktreeRoot,
	})
	outside := t.TempDir()
	if _, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:    "att-bad",
		Workdir:      workdir,
		InputDir:     outside,
		Instructions: "read file",
		Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "k"},
	}, nil); err == nil {
		t.Fatal("expected invalid InputDir outside WorktreeRoot to be rejected")
	}
	res, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:    "att-ok",
		Workdir:      workdir,
		InputDir:     inputDir,
		Instructions: "read file",
		Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "k"},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("Run with valid InputDir: res=%+v err=%v", res, err)
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Additional workspace folders attached to this session:") {
		t.Fatalf("InputDir must not be listed as an additional workspace folder: %s", raw)
	}
}

func TestAntigravityMediaRootsAndFinal(t *testing.T) {
	bin, _ := fakeAgyBinary(t, "native-system-prompt")
	home := t.TempDir()
	res, err := New(Config{Binary: bin, Home: home}).Run(context.Background(), harness.Launch{
		AttemptID:    "att-media",
		Workdir:      t.TempDir(),
		SystemPrompt: "Test.",
		Instructions: "Generate a cat.",
		Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "k"},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("Run: res=%+v err=%v", res, err)
	}
	if res.SessionID == "" {
		t.Fatal("expected non-empty SessionID")
	}
	if res.Final == "" {
		t.Fatalf("expected Final to be captured on completed result, got %+v", res)
	}
	if len(res.MediaRoots) == 0 {
		t.Fatalf("expected MediaRoots to include session brain dir, got %+v", res.MediaRoots)
	}
	wantCLI := filepath.Join(home+".apikey-home", ".gemini", "antigravity-cli", "brain", res.SessionID)
	wantLegacy := filepath.Join(home+".apikey-home", ".gemini", "antigravity", "brain", res.SessionID)
	if res.MediaRoots[0] != wantCLI || res.MediaRoots[1] != wantLegacy {
		t.Fatalf("MediaRoots = %v, want [%s %s]", res.MediaRoots, wantCLI, wantLegacy)
	}
	if len(res.MediaFreshRoots) != 2 {
		t.Fatalf("MediaFreshRoots len = %d, want 2: %+v", len(res.MediaFreshRoots), res.MediaFreshRoots)
	}
	if res.MediaFreshRoots[0].Dir != filepath.Join(home+".apikey-home", ".gemini", "antigravity-cli", "brain") || res.MediaFreshRoots[0].NotBefore.IsZero() {
		t.Fatalf("unexpected MediaFreshRoots[0]: %+v", res.MediaFreshRoots[0])
	}

	// Unit-check subagent conversation IDs and path-traversal rejection.
	subs := map[string]*acp.Subagent{
		"ok":  {ConversationID: "sub-uuid-1234"},
		"bad": {ConversationID: "../escape"},
		"sl":  {ConversationID: "a/b"},
	}
	roots, _ := antigravityMediaRoots(home, "root-sess", subs, res.MediaFreshRoots[0].NotBefore)
	hasSub := false
	for _, r := range roots {
		if strings.Contains(r, "escape") || strings.Contains(r, "a/b") {
			t.Fatalf("unsafe subagent conversation ID leaked into MediaRoots: %q", r)
		}
		if r == filepath.Join(home, ".gemini", "antigravity-cli", "brain", "sub-uuid-1234") {
			hasSub = true
		}
	}
	if !hasSub {
		t.Fatalf("expected subagent brain dir in MediaRoots: %v", roots)
	}
}

func TestAntigravityMediaRootsNativeHostAuth(t *testing.T) {
	bin, _ := fakeAgyBinary(t, "native-system-prompt")
	nativeHome := t.TempDir()
	t.Setenv("HOME", nativeHome)
	res, err := New(Config{Binary: bin, Home: "", AllowHostAuth: true}).Run(context.Background(), harness.Launch{
		AttemptID:    "att-media-host",
		Workdir:      t.TempDir(),
		SystemPrompt: "Test.",
		Instructions: "Generate a cat.",
		Credential:   harness.Credential{Kind: harness.CredentialAntigravityHost},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("Run: res=%+v err=%v", res, err)
	}
	if res.SessionID == "" {
		t.Fatal("expected non-empty SessionID")
	}
	wantCLI := filepath.Join(nativeHome, ".gemini", "antigravity-cli", "brain", res.SessionID)
	wantLegacy := filepath.Join(nativeHome, ".gemini", "antigravity", "brain", res.SessionID)
	if len(res.MediaRoots) < 2 || res.MediaRoots[0] != wantCLI || res.MediaRoots[1] != wantLegacy {
		t.Fatalf("MediaRoots = %v, want [%s %s]", res.MediaRoots, wantCLI, wantLegacy)
	}
	wantFreshCLI := filepath.Join(nativeHome, ".gemini", "antigravity-cli", "brain")
	wantFreshLegacy := filepath.Join(nativeHome, ".gemini", "antigravity", "brain")
	if len(res.MediaFreshRoots) != 2 ||
		res.MediaFreshRoots[0].Dir != wantFreshCLI || res.MediaFreshRoots[0].NotBefore.IsZero() ||
		res.MediaFreshRoots[1].Dir != wantFreshLegacy || res.MediaFreshRoots[1].NotBefore.IsZero() {
		t.Fatalf("unexpected MediaFreshRoots: %+v", res.MediaFreshRoots)
	}

	// BYO credentials with empty Home must never leak nativeHome into MediaRoots or MediaFreshRoots.
	byoRes, err := New(Config{Binary: bin, Home: "", CredentialStateDir: t.TempDir()}).Run(context.Background(), harness.Launch{
		AttemptID:    "att-media-byo-no-leak",
		Workdir:      t.TempDir(),
		SystemPrompt: "Test.",
		Instructions: "Generate a cat.",
		Credential:   harness.Credential{Kind: harness.CredentialAntigravityAPIKey, Value: "k"},
	}, nil)
	if err != nil || byoRes.Phase != "completed" {
		t.Fatalf("BYO Run: res=%+v err=%v", byoRes, err)
	}
	for _, r := range byoRes.MediaRoots {
		if strings.HasPrefix(r, nativeHome) {
			t.Fatalf("BYO credential leaked nativeHome into MediaRoots: %q (nativeHome=%q)", r, nativeHome)
		}
	}
	for _, fr := range byoRes.MediaFreshRoots {
		if strings.HasPrefix(fr.Dir, nativeHome) {
			t.Fatalf("BYO credential leaked nativeHome into MediaFreshRoots: %q (nativeHome=%q)", fr.Dir, nativeHome)
		}
	}
}
