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

package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/runnercli"
)

// TestMain makes this test binary the agent's runner too: the harness plane
// starts its own executable as `<exe> runner ...`, as railgrid-agent does.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		if err := runnercli.Command(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeClaudeScript is a minimal Claude ACP adapter (`claude-agent-acp`) that
// answers initialize, auth/status, and session/options so wiring tests run
// deterministically without network downloads.
const fakeClaudeScript = `#!/usr/bin/env python3
import json, sys
if len(sys.argv) > 1 and sys.argv[1] == "--version":
    print("9.9.9")
    sys.exit(0)
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method")
    if mid is None:
        continue
    if method == "initialize":
        result = {
            "protocolVersion": 1,
            "agentInfo": {"name": "claude-agent-acp", "version": "9.9.9"},
            "agentCapabilities": {
                "loadSession": True,
                "sessionCapabilities": {"options": {}},
                "auth": {"status": {}},
            },
        }
    elif method == "auth/status":
        result = {"state": "unauthenticated"}
    elif method == "session/options":
        result = {"configOptions": []}
    else:
        result = {}
    sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": result}) + "\n")
    sys.stdout.flush()
`

// A server's agent, end to end on this machine: it reads spec.harness from
// its edge in kcp, finds the installed CLI on its PATH, runs a runner for it,
// and serves that runner through the tunnel's harness route.
func TestServerAgentRunsAndServesItsHarness(t *testing.T) {
	serverAgentRunsAndServesItsHarness(t, agentapi.ResourceLinuxServers, "LinuxServer")
}

// A Mac's agent does the same, with its edge a MacOSServer. On a Mac, this
// runs the runner as a darwin child of the agent, as railgrid-agent does.
func TestMacAgentRunsAndServesItsHarness(t *testing.T) {
	serverAgentRunsAndServesItsHarness(t, agentapi.ResourceMacOSServers, "MacOSServer")
}

func serverAgentRunsAndServesItsHarness(t *testing.T, resource, kind string) {
	if os.Geteuid() == 0 {
		t.Skip("a root agent runs its runners as another account")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude-agent-acp"), []byte(fakeClaudeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("RAILGRID_ACP_INSTALL_OFFLINE", "1")

	// kcp, with the edge asking for claude only.
	watched := make(chan struct{}, 1)
	kcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer edge-token" || r.URL.Path != "/clusters/c1/apis/edges.railgrid.ai/v1alpha1/"+resource {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		if r.URL.Query().Get("fieldSelector") != "metadata.name=box" {
			http.Error(w, "the agent lists more than its own edge", http.StatusBadRequest)
			return
		}
		edge := `{"apiVersion":"edges.railgrid.ai/v1alpha1","kind":"` + kind + `","metadata":{"name":"box","resourceVersion":"1"},"spec":{"harness":{"mode":"explicit","enabled":["claude"]}}}`
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("watch") != "true" {
			_, _ = io.WriteString(w, `{"apiVersion":"edges.railgrid.ai/v1alpha1","kind":"`+kind+`List","metadata":{"resourceVersion":"1"},"items":[`+edge+`]}`)
			return
		}
		select {
		case watched <- struct{}{}:
		default:
		}
		// A watch that starts with the list, as client-go asks for one.
		if r.URL.Query().Get("sendInitialEvents") == "true" {
			_, _ = io.WriteString(w, `{"type":"ADDED","object":`+edge+`}`+"\n")
			_, _ = io.WriteString(w, `{"type":"BOOKMARK","object":{"apiVersion":"edges.railgrid.ai/v1alpha1","kind":"`+kind+`","metadata":{"resourceVersion":"1","annotations":{"k8s.io/initial-events-end":"true"}}}}`+"\n")
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer kcp.Close()

	ctx, cancel := context.WithCancel(context.Background())
	a := &agent{
		opts:       Options{StateDir: t.TempDir(), Harness: "none"},
		credential: agentapi.Credential{Token: "edge-token", HubURL: kcp.URL, ClusterID: "c1", Resource: resource, Name: "box"},
		log:        klog.Background(),
	}
	manager := a.startHarness(ctx)
	if manager == nil {
		t.Fatal("no harness plane")
	}
	defer func() {
		cancel()
		<-a.harnessStopped
	}()

	// The flag seeded "none"; the edge says claude, and wins.
	handler := serverHandler(1, manager)
	deadline := time.Now().Add(30 * time.Second)
	for {
		statuses := manager.Statuses()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/harness/claude/runner/v1/capabilities", nil))
		if recorder.Code == http.StatusOK && strings.Contains(recorder.Body.String(), `"version":"9.9.9"`) &&
			statuses[0].Name == "claude" && statuses[0].Ready && statuses[0].Version == "9.9.9" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the runner never answered through the tunnel: %d %s; statuses %+v", recorder.Code, recorder.Body, statuses)
		}
		time.Sleep(200 * time.Millisecond)
		if err := manager.Reconcile(ctx); err != nil {
			t.Logf("reconcile: %v", err)
		}
	}
	select {
	case <-watched:
	default:
		t.Error("the agent does not watch its edge")
	}
	for _, status := range manager.Statuses() {
		if status.Name == "codex" && status.Enabled {
			t.Error("codex is enabled; the edge asked for claude only")
		}
	}
}
