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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/mcpproxy"
)

// Remote MCP servers ride inside the harness credential, so they are dispatch
// data on exactly the same terms: the runner owns one shared loopback proxy
// that ACP adapters bind per session (never double-proxying), requests through
// the proxy inject the upstream bearer on both start and resume, nothing the
// runner writes down holds the bearer or the URL that carries it, and a retry
// with a freshly minted bearer is the same request.
func TestCredentialMCPServersReachTheLaunchAndNothingDurable(t *testing.T) {
	source, commit := testGitSource(t)
	var (
		authMu   sync.Mutex
		seenAuth []string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		authMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	serverURL := upstream.URL + "/services/agents/config/mcp-url-marker"

	proxy, err := mcpproxy.New(upstream.Client().Transport)
	if err != nil {
		t.Fatalf("mcpproxy.New: %v", err)
	}
	defer func() { _ = proxy.Close() }()

	seen := make(chan []harness.MCPServer, 2)
	var runs atomic.Int32
	adapter := &fakeAdapter{run: func(_ context.Context, launch harness.Launch, _ harness.Emit) (harness.Result, error) {
		servers := append([]harness.MCPServer(nil), launch.Credential.MCPServers...)
		if len(servers) == 1 {
			proxied, secret, err := proxy.UpdateSession("session-mcp", servers)
			if err != nil {
				return harness.Result{}, err
			}
			if launch.OnMCPProxyKey != nil {
				launch.OnMCPProxyKey("session-mcp")
			}
			seen <- proxied
			// Verify proxy rejects wrong secret and forwards valid secret with upstream bearer.
			badReq, _ := http.NewRequest(http.MethodPost, proxied[0].URL, nil)
			badReq.Header.Set("Authorization", "Bearer wrong-nonce")
			if resp, err := http.DefaultClient.Do(badReq); err != nil {
				t.Errorf("bad nonce request failed: %v", err)
			} else {
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusUnauthorized {
					t.Errorf("bad nonce status = %d, want 401", resp.StatusCode)
				}
			}
			goodReq, _ := http.NewRequest(http.MethodPost, proxied[0].URL, nil)
			goodReq.Header.Set("Authorization", "Bearer "+secret)
			if resp, err := http.DefaultClient.Do(goodReq); err != nil {
				t.Errorf("proxied request failed: %v", err)
			} else {
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Errorf("proxied status = %d, want 200", resp.StatusCode)
				}
			}
		} else {
			seen <- servers
		}
		if runs.Add(1) == 1 {
			return harness.Result{Phase: string(runner.PhaseNeedsInput), SessionID: "session-mcp", Clarification: &harness.Clarification{ID: "clarification-mcp", Text: "Which change?"}}, nil
		}
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "session-mcp"}, nil
	}}
	stateDir := t.TempDir()
	testRunner, err := New(Config{
		RunnerID: "test-runner",
		Version:  "test",
		StateDir: stateDir,
		Token:    "test-token",
		Listen:   "127.0.0.1:0",
		MCPProxy: proxy,
		Repositories: map[string]RepositoryConfig{
			"repo": {Source: source, BaseCommit: commit},
		},
	}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = testRunner.Close() })

	const (
		firstToken  = "mcp-bearer-for-the-first-launch"
		secondToken = "mcp-bearer-for-the-resume"
	)
	request := testStartRequest(commit)
	request.HarnessCredential.MCPServers = []runner.MCPServer{{Name: "agent-config", URL: serverURL, Token: firstToken}}
	receipt, err := testRunner.Start(context.Background(), request)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForPhase(t, testRunner, receipt.AttemptID, runner.PhaseNeedsInput)
	got := <-seen
	if len(got) != 1 || got[0].Name != "agent-config" || !strings.HasPrefix(got[0].URL, "http://127.0.0.1:") || !strings.Contains(got[0].URL, "/mcp/") || !strings.HasSuffix(got[0].URL, "/agent-config") || got[0].Token == "" || got[0].Token == firstToken {
		t.Fatalf("launch servers = %+v, want loopback proxy with attempt nonce", got)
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
	if len(got) != 1 || got[0].Token == "" || got[0].Token == secondToken {
		t.Fatalf("resumed launch servers = %+v, want loopback proxy with attempt nonce", got)
	}

	authMu.Lock()
	gotAuth := append([]string(nil), seenAuth...)
	authMu.Unlock()
	if !reflect.DeepEqual(gotAuth, []string{"Bearer " + firstToken, "Bearer " + secondToken}) {
		t.Fatalf("upstream Authorization headers = %v, want [%q %q]", gotAuth, "Bearer "+firstToken, "Bearer "+secondToken)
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
	for _, want := range []string{RemoteMCPCapability, RemoteMCPToolsCapability, runner.MCPTokenRefreshCapability} {
		found := false
		for _, capability := range capabilities.Verification {
			found = found || capability == want
		}
		if !found {
			t.Fatalf("verification capabilities = %v, want %s", capabilities.Verification, want)
		}
	}
}

// The tools a server pre-approves reach the launch as they were sent.
func TestCredentialMCPServerAllowedToolsReachTheLaunch(t *testing.T) {
	credential, err := harnessCredentialOf(&runner.HarnessCredential{Kind: string(harness.CredentialClaudeHost), MCPServers: []runner.MCPServer{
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
		{"oversized token", withToken(strings.Repeat("x", mcpproxy.MaxTokenBytes+1)), "oversized"},
		{"allowed tools", withTools("skills_search", "skills_read"), ""},
		{"too many allowed tools", withTools(strings.Fields(strings.Repeat("tool ", maxMCPServerAllowedTools+1))...), "more than"},
		{"empty allowed tool", withTools(""), "not a tool name"},
		// A pattern is not a tool: a wildcard would pre-approve what was not named.
		{"wildcard allowed tool", withTools("*"), "not a tool name"},
		{"pattern allowed tool", withTools("skills_search(x)"), "not a tool name"},
	} {
		t.Run(test.name, func(t *testing.T) {
			credential, err := harnessCredentialOf(&runner.HarnessCredential{Kind: string(harness.CredentialClaudeHost), MCPServers: test.servers})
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
