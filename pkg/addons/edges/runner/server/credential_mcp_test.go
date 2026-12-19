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

package server

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// Remote MCP servers ride inside the harness credential, so they are dispatch
// data on exactly the same terms: the launch sees them, nothing the runner
// writes down holds the bearer or the URL that carries it, a retry with a
// freshly minted bearer is the same request, and a resume refreshes what the
// relaunched harness is handed.
func TestCredentialMCPServersReachTheLaunchAndNothingDurable(t *testing.T) {
	source, commit := testGitSource(t)
	seen := make(chan []harness.MCPServer, 2)
	var runs atomic.Int32
	adapter := &fakeAdapter{run: func(_ context.Context, launch harness.Launch, _ harness.Emit) (harness.Result, error) {
		seen <- append([]harness.MCPServer(nil), launch.Credential.MCPServers...)
		if runs.Add(1) == 1 {
			return harness.Result{Phase: string(runner.PhaseNeedsInput), SessionID: "session-mcp", Clarification: &harness.Clarification{ID: "clarification-mcp", Text: "Which change?"}}, nil
		}
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "session-mcp"}, nil
	}}
	stateDir := t.TempDir()
	testRunner := newTestRunnerAt(t, adapter, stateDir, source, commit)

	const (
		firstToken  = "mcp-bearer-for-the-first-launch"
		secondToken = "mcp-bearer-for-the-resume"
		serverURL   = "https://hub.example/services/agents/config/mcp-url-marker"
	)
	request := testStartRequest(commit)
	request.HarnessCredential.MCPServers = []runner.MCPServer{{Name: "agent-config", URL: serverURL, Token: firstToken}}
	receipt, err := testRunner.Start(context.Background(), request)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForPhase(t, testRunner, receipt.AttemptID, runner.PhaseNeedsInput)
	got := <-seen
	if len(got) != 1 || !reflect.DeepEqual(got[0], harness.MCPServer{Name: "agent-config", URL: serverURL, Token: firstToken}) {
		t.Fatalf("launch servers = %+v, want the brought server", got)
	}

	// A retry carrying a freshly minted bearer is the same request.
	request.HarnessCredential.MCPServers[0].Token = "mcp-bearer-minted-again"
	if _, err := testRunner.Start(context.Background(), request); err != nil {
		t.Fatalf("a retry with a different bearer was refused: %v", err)
	}

	checkpoint, err := testRunner.Inspect(context.Background(), receipt.AttemptID)
	if err != nil || checkpoint.Clarification == nil {
		t.Fatalf("checkpoint = %+v, %v", checkpoint, err)
	}
	resumeCredential := testHarnessCredential()
	resumeCredential.MCPServers = []runner.MCPServer{{Name: "agent-config", URL: serverURL, Token: secondToken}}
	if _, err := testRunner.Resume(context.Background(), runner.ResumeRequest{
		HarnessCredential: resumeCredential,
		ProtocolVersion:   runner.ProtocolVersion,
		RequestID:         "resume-mcp",
		TaskID:            checkpoint.TaskID,
		AttemptID:         checkpoint.AttemptID,
		AttemptEpoch:      checkpoint.AttemptEpoch,
		SessionID:         checkpoint.SessionID,
		ClarificationID:   checkpoint.Clarification.ID,
		Resolution:        "the answer",
	}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	waitForPhase(t, testRunner, receipt.AttemptID, runner.PhaseCompleted)
	got = <-seen
	if len(got) != 1 || got[0].Token != secondToken {
		t.Fatalf("resumed launch servers = %+v, want the bearer the resume brought", got)
	}

	// Nothing durable: not the journal, not the state, not a worktree.
	if err := filepath.Walk(stateDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, secret := range []string{firstToken, secondToken, "mcp-bearer-minted-again", "mcp-url-marker"} {
			if strings.Contains(string(body), secret) {
				t.Errorf("%s holds %q", path, secret)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialMCPServersAdvertised(t *testing.T) {
	source, commit := testGitSource(t)
	testRunner := newTestRunner(t, &fakeAdapter{}, source, commit)
	capabilities := testRunner.Capabilities()
	for _, want := range []string{RemoteMCPCapability, RemoteMCPToolsCapability, runner.SystemPromptCapability} {
		found := false
		for _, capability := range capabilities.Verification {
			found = found || capability == want
		}
		if !found {
			t.Fatalf("verification capabilities = %v, want %s", capabilities.Verification, want)
		}
	}
}

func TestSystemPromptForwardedOnStartAndResume(t *testing.T) {
	source, commit := testGitSource(t)
	var seen []string
	var mu sync.Mutex
	adapter := &fakeAdapter{
		run: func(_ context.Context, launch harness.Launch, _ harness.Emit) (harness.Result, error) {
			mu.Lock()
			seen = append(seen, launch.SystemPrompt)
			count := len(seen)
			mu.Unlock()
			if count == 1 {
				return harness.Result{
					Phase:         string(runner.PhaseNeedsInput),
					SessionID:     "sess-sp-1",
					Clarification: &harness.Clarification{ID: "clar-1", Text: "Which branch?"},
				}, nil
			}
			return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "sess-sp-1"}, nil
		},
	}
	testRunner := newTestRunner(t, adapter, source, commit)
	request := testStartRequest(commit)
	request.SystemPrompt = "Keep edits minimal."

	receipt, err := testRunner.Start(context.Background(), request)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		cur, iErr := testRunner.Inspect(context.Background(), receipt.AttemptID)
		if iErr == nil && cur.Phase == runner.PhaseNeedsInput {
			receipt = cur
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for needs_input, last=%+v err=%v", cur, iErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := testRunner.Resume(context.Background(), runner.ResumeRequest{
		ProtocolVersion:   runner.ProtocolVersion,
		RequestID:         "resume-sp-1",
		TaskID:            receipt.TaskID,
		AttemptID:         receipt.AttemptID,
		AttemptEpoch:      receipt.AttemptEpoch,
		SessionID:         receipt.SessionID,
		ClarificationID:   "clar-1",
		Resolution:        "main",
		HarnessCredential: testHarnessCredential(),
	}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(seen)
		mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for resumed launch, seen=%v", seen)
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(seen, []string{"Keep edits minimal.", "Keep edits minimal."}) {
		t.Fatalf("launch SystemPrompts = %q, want preserved across Start and Resume", seen)
	}
}

// The tools a server pre-approves reach the launch as they were sent.
func TestCredentialMCPServerAllowedToolsReachTheLaunch(t *testing.T) {
	credential, err := harnessCredentialOf(&runner.HarnessCredential{Kind: string(harness.CredentialClaudeOAuth), Value: "tok", MCPServers: []runner.MCPServer{
		{Name: "agent", URL: "https://hub.example/mcp", Token: "tok"},
		{Name: "workspace", URL: "https://hub.example/mcp", Token: "tok", AllowedTools: []string{"skills_search", "skills_read"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := credential.MCPServers; len(got) != 2 || len(got[0].AllowedTools) != 0 || !reflect.DeepEqual(got[1].AllowedTools, []string{"skills_search", "skills_read"}) {
		t.Fatalf("servers = %+v", got)
	}
	if got := harness.SelfGated(credential.MCPServers); len(got) != 1 || got[0].Name != "agent" {
		t.Fatalf("the servers that gate themselves = %+v, want only agent", got)
	}
}

func TestCredentialMCPServersValidation(t *testing.T) {
	valid := func(name string) runner.MCPServer {
		return runner.MCPServer{Name: name, URL: "https://hub.example/mcp", Token: "tok"}
	}
	withURL := func(raw string) []runner.MCPServer {
		server := valid("agent")
		server.URL = raw
		return []runner.MCPServer{server}
	}
	withTools := func(tools ...string) []runner.MCPServer {
		server := valid("workspace")
		server.AllowedTools = tools
		return []runner.MCPServer{server}
	}
	withToken := func(token string) []runner.MCPServer {
		server := valid("agent")
		server.Token = token
		return []runner.MCPServer{server}
	}
	for _, test := range []struct {
		name    string
		servers []runner.MCPServer
		wantErr string
	}{
		{"none", nil, ""},
		{"one", []runner.MCPServer{valid("agent-config")}, ""},
		{"four", []runner.MCPServer{valid("a"), valid("b"), valid("c"), valid("d")}, ""},
		{"too many", []runner.MCPServer{valid("a"), valid("b"), valid("c"), valid("d"), valid("e")}, "more than"},
		{"upper-case name", []runner.MCPServer{valid("Agent")}, "not a lower-case server name"},
		{"leading digit", []runner.MCPServer{valid("1agent")}, "not a lower-case server name"},
		{"underscore", []runner.MCPServer{valid("agent_config")}, "not a lower-case server name"},
		{"long name", []runner.MCPServer{valid("a" + strings.Repeat("b", 32))}, "not a lower-case server name"},
		{"empty name", []runner.MCPServer{valid("")}, "not a lower-case server name"},
		// The permission server's key: a caller's server under it would
		// replace the permission gate in the one config a launch writes.
		{"reserved", []runner.MCPServer{valid("railgrid")}, "reserved"},
		{"duplicate", []runner.MCPServer{valid("agent"), valid("agent")}, "twice"},
		{"loopback http", withURL("http://127.0.0.1:8080/mcp"), ""},
		{"localhost http", withURL("http://localhost:8080/mcp"), ""},
		{"ipv6 loopback http", withURL("http://[::1]:8080/mcp"), ""},
		{"remote http", withURL("http://hub.example/mcp"), "must be https"},
		{"other scheme", withURL("ftp://hub.example/mcp"), "not https"},
		{"no host", withURL("https:///mcp"), "no host"},
		{"relative", withURL("/mcp"), "no host"},
		{"userinfo", withURL("https://user:pass@hub.example/mcp"), "userinfo"},
		{"fragment", withURL("https://hub.example/mcp#frag"), "fragment"},
		{"unparsable", withURL("https://hub.example/%zz"), "does not parse"},
		{"empty token", withToken(""), "is empty"},
		{"space in token", withToken("a b"), "invalid whitespace"},
		{"newline in token", withToken("a\nb"), "invalid whitespace"},
		{"nul in token", withToken("a\x00b"), "invalid whitespace"},
		{"oversized token", withToken(strings.Repeat("x", maxMCPServerTokenBytes+1)), "oversized"},
		{"allowed tools", withTools("skills_search", "skills_read"), ""},
		{"too many allowed tools", withTools(strings.Fields(strings.Repeat("tool ", maxMCPServerAllowedTools+1))...), "more than"},
		{"empty allowed tool", withTools(""), "not a tool name"},
		// A pattern is not a tool: a wildcard would pre-approve what was not named.
		{"wildcard allowed tool", withTools("*"), "not a tool name"},
		{"pattern allowed tool", withTools("skills_search(x)"), "not a tool name"},
	} {
		t.Run(test.name, func(t *testing.T) {
			credential, err := harnessCredentialOf(&runner.HarnessCredential{Kind: string(harness.CredentialClaudeOAuth), Value: "tok", MCPServers: test.servers})
			switch {
			case test.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)):
				t.Fatalf("error = %v, want one containing %q", err, test.wantErr)
			case test.wantErr == "" && len(credential.MCPServers) != len(test.servers):
				t.Fatalf("servers = %+v, want %d", credential.MCPServers, len(test.servers))
			}
		})
	}
}
