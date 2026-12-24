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

package harnessplane

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

// probeFixture serves one capabilities document on loopback and returns a child
// pointed at it.
func probeFixture(t *testing.T, body string) (*child, *string) {
	t.Helper()
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/runner/v1/capabilities" {
			t.Errorf("probed %s, want /runner/v1/capabilities", r.URL.Path)
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)

	_, rawPort, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil {
		t.Fatal(err)
	}
	c := newChild(HarnessClaude, port, childConfig{
		EdgeName:      "build-01",
		Executable:    "/nonexistent",
		Account:       RunAsAccount{Home: "/tmp", UID: InheritUID, GID: InheritUID},
		ProbeDeadline: 50 * time.Millisecond,
		ProbeTimeout:  50 * time.Millisecond,
		HTTPClient:    srv.Client(),
	})
	c.bearer = "the-runner-bearer"
	return c, &auth
}

// TestProbeReadsTheHarnessVersionAndReadiness: the harness advertises its OWN
// name ("claude-code") while spec.harness selects it as "claude". Matching the
// two would report every Claude Code runner as never ready, so the single entry
// of a single-harness runner is read as-is.
func TestProbeReadsTheHarnessVersionAndReadiness(t *testing.T) {
	c, auth := probeFixture(t, `{"protocolVersion":"`+runner.ProtocolVersion+
		`","version":"v0.2.7","runnerID":"build-01-claude","harnesses":[{"name":"claude-code","version":"2.1.273","ready":true}]}`)

	if err := c.probe(context.Background()); err != nil {
		t.Fatalf("probe: %v", err)
	}
	observed := c.snapshot()
	if !observed.Ready || observed.Version != "2.1.273" {
		t.Fatalf("observed = %+v, want ready with version 2.1.273", observed)
	}
	if *auth != "Bearer the-runner-bearer" {
		t.Errorf("probe sent Authorization %q, want the runner's own bearer", *auth)
	}
}

// TestProbeCarriesTheHarnessReasonsThrough: "not ready, and here is why" is what
// an operator acts on, so the reasons reach the heartbeat instead of being
// flattened into a bare false.
func TestProbeCarriesTheHarnessReasonsThrough(t *testing.T) {
	c, _ := probeFixture(t, `{"protocolVersion":"`+runner.ProtocolVersion+
		`","harnesses":[{"name":"claude-code","ready":false,"reasons":["claude executable not found"]}]}`)

	if err := c.probe(context.Background()); err != nil {
		t.Fatalf("probe: %v", err)
	}
	observed := c.snapshot()
	if observed.Ready || len(observed.Reasons) != 1 || !strings.Contains(observed.Reasons[0], "not found") {
		t.Fatalf("observed = %+v, want not-ready with the harness's reason", observed)
	}
}

// TestProbeRefusesAForeignProtocol: something else listening on the port is not
// this agent's runner, and reporting it ready would advertise a service the
// agent neither built nor configures.
func TestProbeRefusesAForeignProtocol(t *testing.T) {
	c, _ := probeFixture(t, `{"protocolVersion":"runner/v99","harnesses":[{"name":"claude-code","ready":true}]}`)

	if err := c.probe(context.Background()); err == nil {
		t.Fatal("a foreign protocol version was accepted")
	}
	if observed := c.snapshot(); observed.Ready {
		t.Error("a failed probe left readiness set")
	}
}

func TestProbeReadsHostAuthStatus(t *testing.T) {
	c, _ := probeFixture(t, `{"protocolVersion":"`+runner.ProtocolVersion+
		`","harnesses":[{"name":"antigravity","version":"1.5.16","ready":true,"hostAuth":"login_required"}]}`)
	if err := c.probe(context.Background()); err != nil {
		t.Fatalf("probe: %v", err)
	}
	observed := c.snapshot()
	if !observed.Ready || observed.HostAuth != "login_required" {
		t.Fatalf("observed = %+v, want ready with hostAuth=login_required", observed)
	}
}

// TestRenderConfigPinsTheListenerToLoopback: the enrollment is the only place the
// runner's address is decided, and a runner bound anywhere else would be
// reachable without the tunnel's authorization.
func TestRenderConfigPinsTheListenerToLoopback(t *testing.T) {
	c := newChild(HarnessCodex, 8788, childConfig{EdgeName: "build-01"})
	body, err := c.renderConfig()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"listen": "127.0.0.1:8788"`, `"runnerID": "build-01-codex"`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("runner.json lacks %s:\n%s", want, body)
		}
	}
	if strings.Contains(string(body), "maximumCapacity") {
		t.Errorf("runner.json sets maximumCapacity; supervised runners default to unlimited:\n%s", body)
	}
	if strings.Contains(string(body), "repositories") {
		t.Errorf("runner.json enrolls a repository; the caller names one per attempt:\n%s", body)
	}
}

// TestChildArgsCarryNoCredential: the caller sends its own harness credential
// with each attempt, so nothing about authentication may appear on the command
// line of a code-execution child (where every local account can read it).
func TestChildArgsCarryNoCredential(t *testing.T) {
	c := newChild(HarnessClaude, 8787, childConfig{EdgeName: "build-01", StateRoot: "/home/railgrid-runner/.railgrid/runner",
		Account: RunAsAccount{Home: "/home/railgrid-runner", UID: InheritUID, GID: InheritUID}})
	args := strings.Join(c.childArgs("/opt/bin/claude-agent-acp"), " ")
	// --token-file is fine and expected: it is the runner's OWN bearer, which the
	// agent generated and which never leaves the host. What must not be here is
	// anything about a harness identity or an isolated home override.
	for _, forbidden := range []string{"credential", "apiKey", "oauth", "--claude-home", "--claude-binary "} {
		if strings.Contains(args, forbidden) {
			t.Errorf("child args mention %q: %s", forbidden, args)
		}
	}
	for _, want := range []string{"--harness claude", "--claude-acp-binary /opt/bin/claude-agent-acp", "--claude-host-auth=false"} {
		if !strings.Contains(args, want) {
			t.Errorf("child args lack %q: %s", want, args)
		}
	}
	c.hostAuth = true
	if got := strings.Join(c.childArgs("/opt/bin/claude-agent-acp"), " "); !strings.Contains(got, "--claude-host-auth=true") {
		t.Errorf("child args missing --claude-host-auth=true: %s", got)
	}

	codex := newChild(HarnessCodex, 8788, childConfig{EdgeName: "build-01", StateRoot: "/home/railgrid-runner/.railgrid/runner",
		Account: RunAsAccount{Home: "/home/railgrid-runner", UID: InheritUID, GID: InheritUID}})
	codex.permissionMode = PermissionAcceptEdits
	if got := strings.Join(codex.childArgs("/opt/bin/codex-acp"), " "); !strings.Contains(got, "--codex-host-auth=false") || strings.Contains(got, "--codex-home") || strings.Contains(got, "--codex-binary ") || !strings.Contains(got, "--codex-acp-binary /opt/bin/codex-acp") {
		t.Errorf("unexpected codex child args: %s", got)
	}
	codex.hostAuth = true
	if got := strings.Join(codex.childArgs("/opt/bin/codex-acp"), " "); !strings.Contains(got, "--codex-host-auth=true") {
		t.Errorf("codex child args missing --codex-host-auth=true: %s", got)
	}

	agy := newChild(HarnessAntigravity, 8789, childConfig{EdgeName: "build-01", StateRoot: "/home/railgrid-runner/.railgrid/runner",
		Account: RunAsAccount{Home: "/home/railgrid-runner", UID: InheritUID, GID: InheritUID}})
	agy.permissionMode = PermissionAcceptEdits
	if got := strings.Join(agy.childArgs("/opt/bin/agy"), " "); !strings.Contains(got, "--antigravity-host-auth=false") || strings.Contains(got, "--antigravity-home") {
		t.Errorf("unexpected antigravity child args: %s", got)
	}
	agy.hostAuth = true
	if got := strings.Join(agy.childArgs("/opt/bin/agy"), " "); !strings.Contains(got, "--antigravity-host-auth=true") || !strings.Contains(got, "--antigravity-binary /opt/bin/agy") {
		t.Errorf("child args missing host-auth or binary flags: %s", got)
	}
}

func TestTruncateModelsPreservesValidUTF8(t *testing.T) {
	prefix := strings.Repeat("a", maxHarnessDisplayName-1)
	name := prefix + "é" // 2-byte UTF-8 rune crossing byte limit 128
	got := truncateModels([]HarnessModel{{
		ID:          "gemini-4-hydrogen",
		DisplayName: name,
	}})
	if len(got) != 1 {
		t.Fatalf("len(truncateModels) = %d, want 1", len(got))
	}
	if !utf8.ValidString(got[0].DisplayName) {
		t.Fatalf("truncated DisplayName is invalid UTF-8: %q", got[0].DisplayName)
	}
	if len(got[0].DisplayName) != maxHarnessDisplayName-1 {
		t.Fatalf("len(DisplayName) = %d, want %d", len(got[0].DisplayName), maxHarnessDisplayName-1)
	}
}

func TestTruncateModelsEnforcesAdmissionCaps(t *testing.T) {
	if got := truncateModels([]HarnessModel{{ID: ""}, {ID: "   "}}); got != nil {
		t.Fatalf("empty-only models = %+v, want nil", got)
	}

	manyEfforts := make([]string, maxHarnessEfforts+4)
	for i := range manyEfforts {
		manyEfforts[i] = "effort-" + strconv.Itoa(i)
	}
	longEffort := strings.Repeat("e", maxHarnessEffortBytes+10)
	manyEfforts[0] = longEffort

	input := make([]HarnessModel, 0, maxHarnessModels+5)
	input = append(input, HarnessModel{
		ID:                     strings.Repeat("m", maxHarnessModelID+20),
		DisplayName:            strings.Repeat("d", maxHarnessDisplayName+10),
		ReasoningEfforts:       manyEfforts,
		DefaultReasoningEffort: longEffort,
	})
	for i := 1; i < maxHarnessModels+5; i++ {
		input = append(input, HarnessModel{ID: "model-" + strconv.Itoa(i)})
	}

	got := truncateModels(input)
	if len(got) != maxHarnessModels {
		t.Fatalf("len(truncateModels) = %d, want %d", len(got), maxHarnessModels)
	}
	if len(got[0].ID) != maxHarnessModelID {
		t.Fatalf("len(got[0].ID) = %d, want %d", len(got[0].ID), maxHarnessModelID)
	}
	if len(got[0].DisplayName) != maxHarnessDisplayName {
		t.Fatalf("len(got[0].DisplayName) = %d, want %d", len(got[0].DisplayName), maxHarnessDisplayName)
	}
	if len(got[0].ReasoningEfforts) != maxHarnessEfforts {
		t.Fatalf("len(got[0].ReasoningEfforts) = %d, want %d", len(got[0].ReasoningEfforts), maxHarnessEfforts)
	}
	if len(got[0].ReasoningEfforts[0]) != maxHarnessEffortBytes {
		t.Fatalf("len(got[0].ReasoningEfforts[0]) = %d, want %d", len(got[0].ReasoningEfforts[0]), maxHarnessEffortBytes)
	}
	if len(got[0].DefaultReasoningEffort) != maxHarnessEffortBytes {
		t.Fatalf("len(got[0].DefaultReasoningEffort) = %d, want %d", len(got[0].DefaultReasoningEffort), maxHarnessEffortBytes)
	}
}

// TestChildEnvCarriesTheHubCAAndNothingElseOfTheAgents: a harness connects to
// kcp itself for its MCP servers, so the CA the agent verifies kcp with goes
// with it while Railgrid's internal credentials stay stripped and non-inherited
// accounts keep their assigned HOME.
func TestChildEnvCarriesTheHubCAAndNothingElseOfTheAgents(t *testing.T) {
	t.Setenv("RAILGRID_AGENT_CREDENTIAL", "secret")
	oldCA, hadCA := os.LookupEnv("NODE_EXTRA_CA_CERTS")
	_ = os.Unsetenv("NODE_EXTRA_CA_CERTS")
	t.Cleanup(func() {
		if hadCA {
			_ = os.Setenv("NODE_EXTRA_CA_CERTS", oldCA)
		} else {
			_ = os.Unsetenv("NODE_EXTRA_CA_CERTS")
		}
	})
	plain := newChild(HarnessClaude, 8788, childConfig{EdgeName: "build-01", StateRoot: "/state", Account: RunAsAccount{Home: "/home/r"}})
	plainEnv := plain.childEnv()
	for _, item := range plainEnv {
		if strings.HasPrefix(item, "RAILGRID_AGENT_CREDENTIAL=") {
			t.Errorf("a runner is given %s", item)
		}
		if strings.HasPrefix(strings.ToUpper(item), "NODE_EXTRA_CA_CERTS=") {
			t.Errorf("a runner with no hub CA is given %s", item)
		}
	}
	if !slices.Contains(plainEnv, "HOME=/home/r") {
		t.Errorf("the runner's environment is %v, want HOME=/home/r", plainEnv)
	}
	withCA := newChild(HarnessClaude, 8788, childConfig{EdgeName: "build-01", StateRoot: "/state", Account: RunAsAccount{Home: "/home/r"}, HubCA: []byte("pem")})
	env := withCA.childEnv()
	for _, item := range env {
		if strings.HasPrefix(item, "RAILGRID_AGENT_CREDENTIAL=") {
			t.Errorf("a runner is given %s", item)
		}
	}
	if !slices.Contains(env, "HOME=/home/r") {
		t.Errorf("the runner's environment is %v, want HOME=/home/r", env)
	}
	want := "NODE_EXTRA_CA_CERTS=" + withCA.hubCAPath()
	caCount := 0
	for _, item := range env {
		if strings.HasPrefix(strings.ToUpper(item), "NODE_EXTRA_CA_CERTS=") {
			caCount++
		}
	}
	if caCount != 1 || !slices.Contains(env, want) {
		t.Errorf("the runner's environment is %v, want exactly one %s", env, want)
	}
}
