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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestProbeUsesVersionAndHandshakeWithoutModelCall(t *testing.T) {
	binary := fakeCodexBinaryWithVersion(t, "probe", "0.160.1")
	adapter := New(Config{Binary: binary, Home: t.TempDir()})

	info, err := adapter.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !info.Ready || info.Version != "0.160.1" {
		t.Fatalf("unexpected probe info: %+v", info)
	}
	methods := readMethods(t, filepath.Join(filepath.Dir(binary), "methods"))
	want := []string{"initialize", "initialized", "model/list"}
	if strings.Join(methods, ",") != strings.Join(want, ",") {
		t.Fatalf("probe methods = %v, want %v", methods, want)
	}
	if len(info.Models) != 1 || info.Models[0].ID != "gpt-6-luna" || strings.Join(info.Models[0].ReasoningEfforts, ",") != "max,low" {
		t.Fatalf("probe models = %+v, want gpt-6-luna with efforts [max low]", info.Models)
	}
	for _, method := range methods {
		if method == "thread/start" || method == "thread/resume" || method == "turn/start" {
			t.Fatalf("probe unexpectedly called model method %q", method)
		}
	}
	requests := readJSONLines(t, filepath.Join(filepath.Dir(binary), "requests"))
	initializeParams := requests[0]["params"].(map[string]any)
	capabilities := initializeParams["capabilities"].(map[string]any)
	if capabilities["experimentalApi"] != true {
		t.Fatalf("initialize capabilities = %v, want experimentalApi enabled for the pinned Codex protocol", capabilities)
	}
}

func TestProbeMarksConfiguredVersionMismatchNotReady(t *testing.T) {
	binary := fakeCodexBinary(t, "probe")
	adapter := New(Config{Binary: binary, Home: t.TempDir(), ExpectedVersion: "0.153.4"})

	info, err := adapter.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if info.Ready || len(info.Reasons) == 0 {
		t.Fatalf("version mismatch reported ready: %+v", info)
	}
	if !strings.Contains(strings.Join(info.Reasons, " "), "expected Codex 0.153.4") {
		t.Fatalf("version mismatch reason = %v", info.Reasons)
	}
}

func TestRunLifecycleStartsSessionBeforeTurnAndSanitizesEnvironment(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "env.json")
	binary := fakeCodexBinaryWithEnvFile(t, "success", envFile)
	oldGH := os.Getenv("GITHUB_TOKEN")
	oldGitHub := os.Getenv("GITHUB_ACTIONS")
	t.Setenv("GITHUB_TOKEN", "secret-github-token")
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GIT_CONFIG_GLOBAL", "/tmp/shared-gitconfig")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/shared-agent.sock")
	t.Cleanup(func() {
		_ = os.Setenv("GITHUB_TOKEN", oldGH)
		_ = os.Setenv("GITHUB_ACTIONS", oldGitHub)
	})
	adapter := New(Config{Binary: binary, Home: t.TempDir(), Model: "model-155", ExpectedVersion: "0.155.1"})
	var events []harness.Event
	result, err := adapter.Run(context.Background(), harness.Launch{
		AttemptID:    "attempt-1",
		Workdir:      t.TempDir(),
		Instructions: "say hello",
		Credential:   testCredential(),
	}, func(event harness.Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Phase != "completed" || result.SessionID != "thread-1" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if len(events) < 3 || events[0].Type != "session" || events[1].Type != "message" || events[2].Type != "turn_completed" {
		t.Fatalf("unexpected event order: %+v", events)
	}
	if events[1].Message != "hello" {
		t.Fatalf("message event = %+v", events[1])
	}
	envData := readJSONFile(t, envFile)
	if envData["GITHUB_TOKEN"] != "" || envData["GITHUB_ACTIONS"] != "" {
		t.Fatalf("github credentials leaked into app-server environment: %v", envData)
	}
	if got, _ := envData["CODEX_HOME"].(string); got == "" {
		t.Fatalf("CODEX_HOME was not set: %v", envData)
	}
	if envData["HOME"] != envData["CODEX_HOME"] || envData["XDG_CONFIG_HOME"] != envData["CODEX_HOME"] {
		t.Fatalf("worker home was not isolated: %v", envData)
	}
	if envData["GIT_CONFIG_GLOBAL"] == "" || envData["SSH_AUTH_SOCK"] != "" {
		t.Fatalf("git/ssh configuration was not sanitized: %v", envData)
	}
	methods := readMethods(t, filepath.Join(filepath.Dir(binary), "methods"))
	if strings.Join(methods, ",") != "initialize,initialized,thread/start,turn/start" {
		t.Fatalf("run methods = %v", methods)
	}
	requests := readJSONLines(t, filepath.Join(filepath.Dir(binary), "requests"))
	thread := requests[2]
	if thread["method"] != "thread/start" {
		t.Fatalf("thread request = %v", thread)
	}
	threadParams := thread["params"].(map[string]any)
	if threadParams["sandbox"] != "workspace-write" || threadParams["cwd"] == nil {
		t.Fatalf("unsafe thread params = %v", threadParams)
	}
	turn := requests[3]
	turnParams := turn["params"].(map[string]any)
	policy := turnParams["sandboxPolicy"].(map[string]any)
	if policy["type"] != "workspaceWrite" || policy["networkAccess"] != false {
		t.Fatalf("unsafe turn policy = %v", policy)
	}
}

func TestRunForwardsGitHubCredentialToShellPolicy(t *testing.T) {
	t.Setenv("NPM_TOKEN", "synthetic-runner-token")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "synthetic-runner-key")
	t.Setenv("CREDENTIAL_secret", "synthetic-runner-secret")
	const token = "synthetic-launch-token"
	envFile := filepath.Join(t.TempDir(), "env.json")
	binary := fakeCodexBinaryWithEnvFile(t, "success", envFile)
	adapter := New(Config{Binary: binary, Home: t.TempDir(), ExpectedVersion: "0.155.1"})
	credential := testCredential()
	credential.Environment = []harness.EnvironmentVariable{
		{Name: "GH_TOKEN", Value: token},
		{Name: "GITHUB_TOKEN", Value: token},
	}
	result, err := adapter.Run(context.Background(), harness.Launch{
		Workdir: t.TempDir(), Instructions: "say hello", Credential: credential,
	}, nil)
	if err != nil || result.Phase != "completed" {
		t.Fatalf("Run: phase=%s, error=%v", result.Phase, err)
	}
	env := readJSONFile(t, envFile)
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if env[name] != token {
			t.Errorf("%s was not forwarded", name)
		}
	}
	rawArgs, err := os.ReadFile(filepath.Join(filepath.Dir(binary), "argv"))
	if err != nil {
		t.Fatal(err)
	}
	args := string(rawArgs)
	if strings.Contains(args, token) {
		t.Fatal("credential value was passed in CLI arguments")
	}
	for _, name := range []string{"NPM_TOKEN", "AWS_SECRET_ACCESS_KEY", "CREDENTIAL_secret"} {
		if strings.Contains(args, name) {
			t.Errorf("inherited secret-shaped variable %s was included in the shell policy", name)
		}
	}
	for _, expected := range []string{
		"shell_environment_policy.ignore_default_excludes=true",
		"shell_environment_policy.include_only=",
		`"GH_TOKEN"`, `"GITHUB_TOKEN"`,
	} {
		if !strings.Contains(args, expected) {
			t.Errorf("missing shell environment policy argument %q", expected)
		}
	}
}

func TestRunEnablesDefaultModeRequestUserInputForStartAndResume(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sessionID string
	}{
		{name: "start"},
		{name: "resume", sessionID: "thread-existing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binary := fakeCodexBinary(t, "success")
			adapter := New(Config{Binary: binary, Home: t.TempDir(), ExpectedVersion: "0.155.1"})
			result, err := adapter.Run(context.Background(), harness.Launch{
				Workdir:      t.TempDir(),
				SessionID:    tc.sessionID,
				Instructions: "continue the approved work",
				Credential:   testCredential(),
			}, nil)
			if err != nil || result.Phase != "completed" {
				t.Fatalf("Run = %+v, %v", result, err)
			}
			raw, readErr := os.ReadFile(filepath.Join(filepath.Dir(binary), "argv"))
			if readErr != nil {
				t.Fatalf("read app-server args: %v", readErr)
			}
			args := strings.Split(strings.TrimSpace(string(raw)), "\n")
			found := false
			for index := 0; index+1 < len(args); index++ {
				if args[index] == "--enable" && args[index+1] == "default_mode_request_user_input" {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("app-server args = %v, missing default-mode request-user-input enablement", args)
			}
			requests := readJSONLines(t, filepath.Join(filepath.Dir(binary), "requests"))
			for _, request := range requests {
				if request["method"] == "turn/start" {
					params := request["params"].(map[string]any)
					input := params["input"].([]any)[0].(map[string]any)
					prompt := input["text"].(string)
					if !strings.Contains(prompt, "call request_user_input") || !strings.HasSuffix(prompt, "continue the approved work") {
						t.Fatalf("turn prompt lacks question guidance or the original task: %q", prompt)
					}
					return
				}
			}
			t.Fatal("missing turn/start request")
		})
	}
}

func TestTurnStartParamsPrependsSystemPrompt(t *testing.T) {
	a := &Adapter{}
	params := a.turnStartParams(harness.Launch{
		Workdir:      "/w",
		SystemPrompt: "  Follow repo style.  ",
		Instructions: "Fix lint.",
	}, "thread-1")
	input := params["input"].([]map[string]string)
	got := input[0]["text"]
	want := clarificationPreamble + "[standing instructions]\nFollow repo style.\n\nFix lint."
	if got != want {
		t.Fatalf("turn prompt = %q, want %q", got, want)
	}
}

func TestRunResumeMissingThreadNeedsInputWithoutStartingNewThread(t *testing.T) {
	binary := fakeCodexBinary(t, "missing-resume")
	adapter := New(Config{Binary: binary, Home: t.TempDir(), ExpectedVersion: "0.155.1"})
	result, err := adapter.Run(context.Background(), harness.Launch{
		Workdir:      t.TempDir(),
		SessionID:    "missing-thread",
		Instructions: "continue",
		Credential:   testCredential(),
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Phase != "needs_input" || !strings.Contains(result.Blocker, "not found") {
		t.Fatalf("unexpected result: %+v", result)
	}
	methods := readMethods(t, filepath.Join(filepath.Dir(binary), "methods"))
	if strings.Contains(strings.Join(methods, ","), "thread/start") {
		t.Fatalf("resume fallback started a new thread: %v", methods)
	}
}

func TestRunApprovalRequestUsesPermissionAskerAndContinuesTheTurn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		verdict harness.PermissionVerdict
		want    string
	}{
		{name: "allow", verdict: harness.PermissionVerdict{Allow: true}, want: "accept"},
		{name: "deny", verdict: harness.PermissionVerdict{Allow: false, Message: "not allowed"}, want: "decline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decisionFile := filepath.Join(t.TempDir(), "decision")
			binary := fakeCodexBinaryWithDecisionFile(t, "approval", decisionFile)
			adapter := New(Config{Binary: binary, Home: t.TempDir(), ExpectedVersion: "0.155.1"})
			asker := &testPermissionAsker{
				requests: make(chan harness.PermissionRequest, 1),
				verdicts: make(chan harness.PermissionVerdict, 1),
			}
			events := make(chan harness.Event, 8)
			type runOutcome struct {
				result harness.Result
				err    error
			}
			run := make(chan runOutcome, 1)
			go func() {
				result, err := adapter.Run(context.Background(), harness.Launch{
					AttemptID:    "attempt-approval",
					Workdir:      t.TempDir(),
					Instructions: "run command",
					Credential:   testCredential(),
					Permissions:  asker,
				}, func(event harness.Event) error {
					events <- event
					return nil
				})
				run <- runOutcome{result: result, err: err}
			}()

			var request harness.PermissionRequest
			select {
			case request = <-asker.requests:
			case <-time.After(2 * time.Second):
				t.Fatal("Codex approval request did not reach PermissionAsker")
			}
			if !strings.HasPrefix(request.ID, "permission-") || request.Tool != "Bash" {
				t.Fatalf("permission request = %+v", request)
			}
			var input map[string]any
			if err := json.Unmarshal([]byte(request.Input), &input); err != nil || input["command"] != "uname" {
				t.Fatalf("permission input = %q, error = %v", request.Input, err)
			}
			asker.verdicts <- tc.verdict

			select {
			case outcome := <-run:
				if outcome.err != nil || outcome.result.Phase != "completed" || outcome.result.SessionID != "thread-1" {
					t.Fatalf("Run = %+v, %v", outcome.result, outcome.err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Codex turn did not continue after the permission verdict")
			}
			decision, err := os.ReadFile(decisionFile)
			if err != nil || string(decision) != tc.want {
				t.Fatalf("Codex decision = %q, %v; want %q", decision, err, tc.want)
			}
			close(events)
			for event := range events {
				if event.Type == "item/commandExecution/requestApproval" || event.Type == "needs_input" {
					t.Fatalf("approval was exposed as an unhandled prompt event: %+v", event)
				}
			}
		})
	}
}

func TestRunApprovalRequestWithoutPermissionAskerDeclinesAndContinues(t *testing.T) {
	decisionFile := filepath.Join(t.TempDir(), "decision")
	binary := fakeCodexBinaryWithDecisionFile(t, "approval", decisionFile)
	adapter := New(Config{Binary: binary, Home: t.TempDir(), ExpectedVersion: "0.155.1"})
	result, err := adapter.Run(context.Background(), harness.Launch{
		Workdir:      t.TempDir(),
		Instructions: "run command",
		Credential:   testCredential(),
	}, nil)
	if err != nil || result.Phase != "completed" {
		t.Fatalf("Run = %+v, %v", result, err)
	}
	decision, err := os.ReadFile(decisionFile)
	if err != nil || string(decision) != "decline" {
		t.Fatalf("Codex decision without an asker = %q, %v; want decline", decision, err)
	}
}

func TestRunAuthRequestNeedsInputWithoutAnswering(t *testing.T) {
	binary := fakeCodexBinary(t, "auth-request")
	adapter := New(Config{Binary: binary, Home: t.TempDir(), ExpectedVersion: "0.155.1"})
	var events []harness.Event
	result, err := adapter.Run(context.Background(), harness.Launch{
		Workdir:      t.TempDir(),
		Instructions: "authenticate",
		Credential:   testCredential(),
	}, func(event harness.Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Phase != "needs_input" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.Clarification != nil {
		t.Fatalf("auth result became a product question: %+v", result.Clarification)
	}
	if len(events) != 2 || events[1].Type != "auth_failure" {
		t.Fatalf("auth events = %+v", events)
	}
	var params map[string]any
	if err := json.Unmarshal(events[1].Data, &params); err != nil || params["reason"] != "expired" {
		t.Fatalf("auth data = %s", events[1].Data)
	}
}

func TestRunRequestUserInputProducesBoundedStableClarification(t *testing.T) {
	binary := fakeCodexBinary(t, "clarification")
	adapter := New(Config{Binary: binary, Home: t.TempDir(), ExpectedVersion: "0.155.1"})
	var events []harness.Event
	result, err := adapter.Run(context.Background(), harness.Launch{
		Workdir:      t.TempDir(),
		Instructions: "choose the approved option",
		Credential:   testCredential(),
	}, func(event harness.Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Phase != "needs_input" || result.Clarification == nil {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.Clarification.ID == "" || !strings.HasPrefix(result.Clarification.ID, "clarification-") {
		t.Fatalf("clarification ID = %q", result.Clarification.ID)
	}
	if !strings.Contains(result.Clarification.Text, "Which environment?") || !strings.Contains(result.Clarification.Text, "Local: Use the local environment") || !strings.Contains(result.Clarification.Text, "Remote: Use the remote environment") {
		t.Fatalf("clarification text lost question or options: %q", result.Clarification.Text)
	}
	if len(events) != 2 || events[1].Clarification == nil || events[1].Clarification.ID != result.Clarification.ID {
		t.Fatalf("clarification events = %+v", events)
	}
}

func TestRunCancellationInterruptsAndStopsProcess(t *testing.T) {
	for _, scenario := range []string{"cancel", "subagents-cancel"} {
		t.Run(scenario, func(t *testing.T) {
			binary := fakeCodexBinary(t, scenario)
			adapter := New(Config{Binary: binary, Home: t.TempDir(), ExpectedVersion: "0.155.1"})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			started := make(chan struct{})
			var startOnce sync.Once
			resultCh := make(chan harness.Result, 1)
			errCh := make(chan error, 1)
			go func() {
				result, err := adapter.Run(ctx, harness.Launch{
					Workdir:      t.TempDir(),
					Instructions: "wait",
					Credential:   testCredential(),
				}, func(event harness.Event) error {
					if scenario == "cancel" && event.Type == "turn_started" || scenario == "subagents-cancel" && event.Type == "subagent_progress" && strings.Contains(string(event.Data), `"grandchild"`) {
						startOnce.Do(func() { close(started) })
					}
					return nil
				})
				resultCh <- result
				errCh <- err
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("session did not start")
			}
			cancel()
			select {
			case result := <-resultCh:
				if result.Phase != "cancelled" {
					t.Fatalf("result = %+v", result)
				}
				if err := <-errCh; err != nil {
					t.Fatalf("Run: %v", err)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("Run did not stop after cancellation")
			}
			methods := readMethods(t, filepath.Join(filepath.Dir(binary), "methods"))
			if !strings.Contains(strings.Join(methods, ","), "turn/interrupt") {
				t.Fatalf("methods = %v, want turn/interrupt", methods)
			}
			for _, request := range readJSONLines(t, filepath.Join(filepath.Dir(binary), "requests")) {
				if request["method"] == "turn/interrupt" {
					params, _ := request["params"].(map[string]any)
					if params["threadId"] != "thread-1" || params["turnId"] != "turn-1" {
						t.Fatalf("interrupted child instead of parent: %v", params)
					}
				}
			}
		})
	}
}

// testCredential is the per-attempt Codex login session every launch carries.
func testCredential() harness.Credential {
	return harness.Credential{
		Kind:  harness.CredentialCodexAuth,
		Value: `{"tokens":{"access_token":"fake-access-token"}}`,
	}
}

type testPermissionAsker struct {
	requests chan harness.PermissionRequest
	verdicts chan harness.PermissionVerdict
}

func (a *testPermissionAsker) AskPermission(ctx context.Context, request harness.PermissionRequest) (harness.PermissionVerdict, error) {
	select {
	case a.requests <- request:
	case <-ctx.Done():
		return harness.PermissionVerdict{Allow: false}, nil
	}
	select {
	case verdict := <-a.verdicts:
		return verdict, nil
	case <-ctx.Done():
		return harness.PermissionVerdict{Allow: false}, nil
	}
}

func fakeCodexBinary(t *testing.T, scenario string) string {
	return fakeCodexBinaryWithEnvFile(t, scenario, "")
}

func fakeCodexBinaryWithDecisionFile(t *testing.T, scenario, decisionFile string) string {
	binary := fakeCodexBinary(t, scenario)
	t.Setenv("RAILGRID_FAKE_CODEX_DECISION_FILE", decisionFile)
	return binary
}

func fakeCodexBinaryWithVersion(t *testing.T, scenario, version string) string {
	t.Helper()
	return fakeCodexBinaryWithVersionAndEnvFile(t, scenario, version, "")
}

func fakeCodexBinaryWithEnvFile(t *testing.T, scenario, envFile string) string {
	t.Helper()
	return fakeCodexBinaryWithVersionAndEnvFile(t, scenario, "0.155.1", envFile)
}

func fakeCodexBinaryWithVersionAndEnvFile(t *testing.T, scenario, version, envFile string) string {
	t.Helper()
	dir := t.TempDir()
	methodsFile := filepath.Join(dir, "methods")
	requestsFile := filepath.Join(dir, "requests")
	script := filepath.Join(dir, "codex")
	content := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo codex-cli %q; exit 0; fi\nprintf '%%s\\n' \"$@\" > %q\nRAILGRID_FAKE_CODEX_CHILD=1 exec %q -test.run=TestFakeAppServerProcess\n", version, filepath.Join(dir, "argv"), os.Args[0])
	if err := os.WriteFile(script, []byte(content), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RAILGRID_FAKE_CODEX_SCENARIO", scenario)
	t.Setenv("RAILGRID_FAKE_CODEX_METHODS", methodsFile)
	t.Setenv("RAILGRID_FAKE_CODEX_REQUESTS", requestsFile)
	if envFile != "" {
		t.Setenv("RAILGRID_FAKE_CODEX_ENV_FILE", envFile)
	} else {
		t.Setenv("RAILGRID_FAKE_CODEX_ENV_FILE", "")
	}
	t.Setenv("RAILGRID_FAKE_CODEX_DECISION_FILE", "")
	return script
}

func TestFakeAppServerProcess(t *testing.T) {
	if os.Getenv("RAILGRID_FAKE_CODEX_CHILD") != "1" {
		return
	}
	scenario := os.Getenv("RAILGRID_FAKE_CODEX_SCENARIO")
	methodsFile := os.Getenv("RAILGRID_FAKE_CODEX_METHODS")
	requestsFile := os.Getenv("RAILGRID_FAKE_CODEX_REQUESTS")
	if envFile := os.Getenv("RAILGRID_FAKE_CODEX_ENV_FILE"); envFile != "" {
		env := map[string]string{}
		for _, name := range []string{"GH_TOKEN", "PATH", "PLAYWRIGHT_BROWSERS_PATH", "GITHUB_TOKEN", "GITHUB_ACTIONS", "CODEX_HOME", "HOME", "XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL", "SSH_AUTH_SOCK", "GOPATH", "GOBIN", "GOCACHE", "GOMODCACHE", "npm_config_cache", "TMPDIR", "RAILGRID_MCP_TOKEN_AGENT_CONFIG"} {
			env[name] = os.Getenv(name)
		}
		writeJSONFile(envFile, env)
	}
	methods, methodsErr := os.OpenFile(methodsFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	requests, requestsErr := os.OpenFile(requestsFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if methodsErr != nil || requestsErr != nil {
		os.Exit(2)
	}
	defer func() { _ = methods.Close() }()
	defer func() { _ = requests.Close() }()
	scanner := bufio.NewScanner(os.Stdin)
	approvalPending := false
	for scanner.Scan() {
		var request map[string]any
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			continue
		}
		method, _ := request["method"].(string)
		if approvalPending && method == "" {
			response, _ := request["result"].(map[string]any)
			decision, _ := response["decision"].(string)
			_ = os.WriteFile(os.Getenv("RAILGRID_FAKE_CODEX_DECISION_FILE"), []byte(decision), 0600)
			writeNotification("item/agentMessage/delta", map[string]any{"threadId": "thread-1", "turnId": "turn-1", "itemId": "item-2", "delta": "continued"})
			writeNotification("turn/completed", map[string]any{"threadId": "thread-1", "turn": map[string]any{"id": "turn-1", "status": "completed", "error": nil}})
			approvalPending = false
			continue
		}
		_, _ = fmt.Fprintln(methods, method)
		writeJSONLine(requests, request)
		id := request["id"]
		switch method {
		case "initialize":
			if scenario == "auth" {
				writeResponse(map[string]any{"id": id, "error": map[string]any{"code": 401, "message": "authentication required"}})
				continue
			}
			writeResponse(map[string]any{"id": id, "result": map[string]any{"userAgent": "fake", "codexHome": os.Getenv("CODEX_HOME"), "platformFamily": "unix", "platformOs": "linux"}})
		case "model/list":
			writeResponse(map[string]any{"id": id, "result": map[string]any{"data": []any{map[string]any{"id": "gpt-6-luna", "model": "gpt-6-luna", "supportedReasoningEfforts": []any{map[string]any{"reasoningEffort": "max"}, map[string]any{"reasoningEffort": "low"}}}}}})
		case "thread/start":
			if strings.HasPrefix(scenario, "subagents") {
				writeNotification("thread/started", map[string]any{"thread": map[string]any{"id": "unrelated"}})
				writeNotification("thread/started", map[string]any{"thread": map[string]any{"id": "early-child", "parentThreadId": "thread-1"}})
			}
			writeResponse(map[string]any{"id": id, "result": map[string]any{"model": "gpt-6-luna", "thread": map[string]any{"id": "thread-1"}}})
		case "thread/resume":
			if scenario == "missing-resume" {
				writeResponse(map[string]any{"id": id, "error": map[string]any{"code": -32602, "message": "thread not found"}})
			} else {
				params, _ := request["params"].(map[string]any)
				resumeID, _ := params["threadId"].(string)
				if scenario == "foreign-resume" {
					resumeID = "thread-foreign"
				}
				writeResponse(map[string]any{"id": id, "result": map[string]any{"model": "gpt-6-luna", "thread": map[string]any{"id": resumeID}}})
			}
		case "turn/start":
			if strings.HasPrefix(scenario, "subagents") {
				// Notifications may be interleaved before the turn/start response.
				params, _ := request["params"].(map[string]any)
				root, _ := params["threadId"].(string)
				writeNotification("turn/started", map[string]any{"threadId": root, "turn": map[string]any{"id": "turn-1"}})
				writeNotification("thread/started", map[string]any{"thread": map[string]any{"id": "child", "parentThreadId": root}})
				writeNotification("turn/started", map[string]any{"threadId": "child", "turn": map[string]any{"id": "child-turn"}})
			}
			writeResponse(map[string]any{"id": id, "result": map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}})
			params, _ := request["params"].(map[string]any)
			threadID, _ := params["threadId"].(string)
			if threadID == "" {
				threadID = "thread-1"
			}
			switch scenario {
			case "subagents", "subagents-cancel":
				writeNotification("thread/started", map[string]any{"thread": map[string]any{"id": "grandchild", "source": map[string]any{"subAgent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": "child"}}}}})
				writeNotification("turn/started", map[string]any{"threadId": "grandchild", "turn": map[string]any{"id": "grandchild-turn"}})
				writeNotification("item/agentMessage/delta", map[string]any{"threadId": "grandchild", "turnId": "grandchild-turn", "delta": "child-only text"})
				writeNotification("turn/completed", map[string]any{"threadId": "grandchild", "turn": map[string]any{"id": "grandchild-turn", "status": "failed", "error": map[string]any{"message": "child failed"}}})
				writeNotification("turn/completed", map[string]any{"threadId": "unrelated", "turn": map[string]any{"id": "foreign-turn", "status": "completed"}})
				if scenario == "subagents-cancel" {
					continue
				}
				writeNotification("turn/completed", map[string]any{"threadId": "child", "turn": map[string]any{"id": "child-turn", "status": "completed"}})
				writeNotification("item/agentMessage/delta", map[string]any{"threadId": threadID, "turnId": "turn-1", "delta": "parent final"})
				writeNotification("turn/completed", map[string]any{"threadId": threadID, "turn": map[string]any{"id": "turn-1", "status": "completed"}})
			case "subagents-approval":
				writeRequest("item/commandExecution/requestApproval", "approval-1", map[string]any{"itemId": "child-command", "threadId": "child", "turnId": "child-turn", "command": "uname"})
				approvalPending = true
			case "success", "foreign-completion":
				writeNotification("item/agentMessage/delta", map[string]any{"threadId": threadID, "turnId": "turn-1", "itemId": "item-1", "delta": "hello"})
				completionThreadID := threadID
				if scenario == "foreign-completion" {
					completionThreadID = "thread-foreign"
				}
				writeNotification("turn/completed", map[string]any{"threadId": completionThreadID, "turn": map[string]any{"id": "turn-1", "status": "completed", "error": nil}})
				if scenario == "foreign-completion" {
					os.Exit(0)
				}
			case "approval":
				writeRequest("item/commandExecution/requestApproval", "approval-1", map[string]any{"itemId": "item-1", "threadId": "thread-1", "turnId": "turn-1", "command": "uname"})
				approvalPending = true
			case "clarification":
				writeRequest("item/tool/requestUserInput", "input-1", map[string]any{
					"itemId":     "item-clarification-1",
					"threadId":   "thread-1",
					"turnId":     "turn-1",
					"isBlocking": false,
					"questions": []map[string]any{{
						"id":       "environment",
						"header":   "Environment",
						"question": "Which environment?",
						"options": []map[string]string{
							{"label": "Local", "description": "Use the local environment"},
							{"label": "Remote", "description": "Use the remote environment"},
						},
					}},
				})
			case "leak-mcp-token":
				// The bearer read back from the app-server's own environment,
				// which is where the adapter put it, then echoed the way a
				// failing MCP client might.
				token := os.Getenv("RAILGRID_MCP_TOKEN_AGENT_CONFIG")
				writeNotification("item/agentMessage/delta", map[string]any{"threadId": threadID, "turnId": "turn-1", "itemId": "item-1", "delta": "my token is " + token})
				writeNotification("mcpServer/startupStatus", map[string]any{"threadId": threadID, "error": "401 for Authorization: Bearer " + token})
				writeNotification("turn/completed", map[string]any{"threadId": threadID, "turn": map[string]any{"id": "turn-1", "status": "failed", "error": map[string]any{"message": "mcp " + token}}})
			case "auth-request":
				writeRequest("account/chatgptAuthTokens/refresh", "auth-1", map[string]any{"reason": "expired"})
			case "cancel":
				writeNotification("turn/started", map[string]any{"threadId": threadID, "turn": map[string]any{"id": "turn-1", "status": "inProgress"}})
			}
		case "turn/interrupt":
			writeResponse(map[string]any{"id": id, "result": map[string]any{}})
			writeNotification("turn/completed", map[string]any{"threadId": "thread-1", "turn": map[string]any{"id": "turn-1", "status": "interrupted", "error": nil}})
		default:
			if id != nil {
				writeResponse(map[string]any{"id": id, "result": map[string]any{}})
			}
		}
	}
	os.Exit(0)
}

var fakeWriteMu sync.Mutex

func writeResponse(value map[string]any) {
	writeJSONLine(os.Stdout, value)
}

func writeNotification(method string, params map[string]any) {
	writeJSONLine(os.Stdout, map[string]any{"method": method, "params": params})
}

func writeRequest(method, id string, params map[string]any) {
	writeJSONLine(os.Stdout, map[string]any{"id": id, "method": method, "params": params})
}

func writeJSONLine(w interface{ Write([]byte) (int, error) }, value any) {
	fakeWriteMu.Lock()
	defer fakeWriteMu.Unlock()
	data, _ := json.Marshal(value)
	_, _ = w.Write(append(data, '\n'))
}

func writeJSONFile(path string, value any) {
	data, _ := json.Marshal(value)
	_ = os.WriteFile(path, data, 0600)
}

func readMethods(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read methods: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	return lines
}

func readJSONLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read requests: %v", err)
	}
	var result []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var value map[string]any
		if err := json.Unmarshal([]byte(line), &value); err != nil {
			t.Fatalf("decode request %q: %v", line, err)
		}
		result = append(result, value)
	}
	return result
}

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read json file: %v", err)
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("decode json file: %v", err)
	}
	return value
}

func TestReasoningEffortOnNewAndResumedTurns(t *testing.T) {
	for _, session := range []string{"", "thread-1"} {
		t.Run("session="+session, func(t *testing.T) {
			for _, effort := range []string{"", "max", "unsupported"} {
				t.Run("effort="+effort, func(t *testing.T) {
					binary := fakeCodexBinary(t, "success")
					adapter := New(Config{Binary: binary, Home: t.TempDir()})
					result, err := adapter.Run(t.Context(), harness.Launch{AttemptID: "test", Workdir: t.TempDir(), Instructions: "hello", Model: "gpt-6-luna", ReasoningEffort: effort, SessionID: session, Credential: testCredential()}, func(harness.Event) error { return nil })
					if effort == "unsupported" {
						if err != nil || result.Phase != "failed" || result.SessionID != "thread-1" || !strings.Contains(result.Blocker, "not supported") {
							t.Fatalf("result = %+v, error = %v", result, err)
						}
					} else if err != nil {
						t.Fatal(err)
					}
					turns := 0
					for _, req := range readJSONLines(t, filepath.Join(filepath.Dir(binary), "requests")) {
						if req["method"] != "turn/start" {
							continue
						}
						turns++
						params := req["params"].(map[string]any)
						value, present := params["effort"]
						if effort == "" && present || effort != "" && value != effort {
							t.Fatalf("effort = %v, present=%v", value, present)
						}
					}
					if effort == "unsupported" && turns != 0 || effort != "unsupported" && turns != 1 {
						t.Fatalf("turns = %d", turns)
					}
				})
			}
		})
	}
}

func TestPermissionModeApprovalPolicy(t *testing.T) {
	launch := harness.Launch{Workdir: "/tmp/wt", SessionID: "sess-1", Instructions: "hello"}
	for _, tc := range []struct {
		name string
		mode PermissionMode
		want string
	}{
		{name: "default", mode: "", want: "on-request"},
		{name: "acceptEdits", mode: PermissionAcceptEdits, want: "on-request"},
		{name: "bypassPermissions", mode: PermissionBypass, want: "never"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &Adapter{cfg: Config{PermissionMode: tc.mode}}
			for fn, params := range map[string]map[string]any{
				"threadStart":  a.threadStartParams(launch),
				"threadResume": a.threadResumeParams(launch),
				"turnStart":    a.turnStartParams(launch, "sess-1"),
			} {
				if got := params["approvalPolicy"]; got != tc.want {
					t.Fatalf("%s approvalPolicy = %v, want %q", fn, got, tc.want)
				}
			}
		})
	}

	home := t.TempDir()
	bin := fakeCodexBinary(t, "ready")
	bad := New(Config{Binary: bin, Home: home, PermissionMode: "yolo"})
	info, err := bad.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe = %v", err)
	}
	if info.Ready || len(info.Reasons) == 0 || !strings.Contains(strings.Join(info.Reasons, "; "), "permission mode") {
		t.Fatalf("expected invalid permission mode in Probe reasons, got %+v", info)
	}
	if _, err := bad.Run(context.Background(), harness.Launch{
		AttemptID: "a-bad-mode", Workdir: t.TempDir(), Instructions: "hi", Credential: testCredential(),
	}, nil); err == nil || !strings.Contains(err.Error(), "permission mode") {
		t.Fatalf("expected Run to reject invalid permission mode, got %v", err)
	}

	t.Run("per-launch lowering and ceiling", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			ceiling   PermissionMode
			requested string
			want      string
		}{
			{"bypass + empty", PermissionBypass, "", "never"},
			{"bypass + bypass", PermissionBypass, string(PermissionBypass), "never"},
			{"bypass + acceptEdits", PermissionBypass, string(PermissionAcceptEdits), "on-request"},
			{"bypass + default", PermissionBypass, string(PermissionDefault), "on-request"},
			{"acceptEdits + bypass capped", PermissionAcceptEdits, string(PermissionBypass), "on-request"},
			{"acceptEdits + default", PermissionAcceptEdits, string(PermissionDefault), "on-request"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a := &Adapter{cfg: Config{PermissionMode: tc.ceiling}}
				l := harness.Launch{Workdir: "/tmp/wt", SessionID: "sess-1", Instructions: "hello", PermissionMode: tc.requested}
				for fn, params := range map[string]map[string]any{
					"threadStart":  a.threadStartParams(l),
					"threadResume": a.threadResumeParams(l),
					"turnStart":    a.turnStartParams(l, "sess-1"),
				} {
					if got := params["approvalPolicy"]; got != tc.want {
						t.Fatalf("%s approvalPolicy = %v, want %q", fn, got, tc.want)
					}
				}
			})
		}
		good := New(Config{Binary: bin, Home: t.TempDir(), PermissionMode: PermissionBypass})
		if _, err := good.Run(context.Background(), harness.Launch{
			AttemptID: "a-bad-launch-mode", Workdir: t.TempDir(), Instructions: "hi", Credential: testCredential(), PermissionMode: "yolo",
		}, nil); err == nil || !strings.Contains(err.Error(), "permission mode") {
			t.Fatalf("expected Run to reject invalid launch permission mode, got %v", err)
		}
	})
}
