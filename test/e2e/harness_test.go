//go:build e2e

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

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
)

// fakeClaude is a Claude Code ACP adapter (`claude-agent-acp`) that needs no
// account: it answers --version and speaks enough ACP JSON-RPC 2.0 over stdio
// to complete a turn saying hello.
const fakeClaude = `#!/bin/sh
if [ "$1" = "--version" ]; then echo "9.9.9"; exit 0; fi
s=11111111-2222-3333-4444-555555555555
while IFS= read -r line; do
  id=$(printf '%s\n' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p')
  [ -n "$id" ] || continue
  case "$line" in
    *'"method":"initialize"'*|*'"method": "initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"resume":{},"options":{}}}}}\n' "$id"
      ;;
    *'"method":"session/new"'*|*'"method": "session/new"'*|*'"method":"session/resume"'*|*'"method": "session/resume"'*|*'"method":"session/load"'*|*'"method": "session/load"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"%s","configOptions":[{"id":"mode","category":"mode","currentValue":"acceptEdits","options":[{"value":"acceptEdits","name":"Accept Edits"},{"value":"bypassPermissions","name":"Bypass"}]}]}}\n' "$id" "$s"
      ;;
    *'"method":"session/set_config_option"'*|*'"method": "session/set_config_option"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"configOptions":[]}}\n' "$id"
      ;;
    *'"method":"session/prompt"'*|*'"method": "session/prompt"'*)
      printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"%s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello from the fake harness"}}}}\n' "$s"
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id"
      ;;
    *)
      printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id"
      ;;
  esac
done
`

// harnessRunner connects a server whose edge asks for Claude Code, on a
// machine where a fake one is installed, and drives a turn on it the way a
// consumer add-on does: the runner client, as the caller, through the edge's
// harness verb.
func harnessRunner(t *testing.T, owner, stranger *caller, cluster string, sshPort int, common []string) {
	ctx := t.Context()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude-agent-acp"), []byte(fakeClaude), 0o755); err != nil {
		t.Fatal(err)
	}

	servers := owner.cluster(t, cluster).Resource(linuxServersGVR)
	harness := map[string]any{"mode": "explicit", "enabled": []any{"claude"}}
	if _, err := servers.Create(ctx, object("edges.railgrid.ai/v1alpha1", "LinuxServer", "coder", map[string]any{"harness": harness}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a server edge with a harness: %v", err)
	}
	credential := agentCredential(t, owner, cluster, "linuxservers", "coder")
	// The fake is first on the agent's PATH, which is where the agent looks
	// for an installed harness.
	startAgentEnv(t, "coder", []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"RAILGRID_ACP_INSTALL_OFFLINE=1",
	}, append([]string{
		"--credential", credential.encoded,
		"--ssh-port", fmt.Sprint(sshPort), "--ssh-user", "tester", "--ssh-password", "secret",
	}, common...)...)

	// The agent reports what the machine offers.
	wait(t, "the edge to offer a ready claude", func(ctx context.Context) (bool, error) {
		edge, err := servers.Get(ctx, "coder", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		harnesses, _, _ := unstructured.NestedSlice(edge.Object, "status", "harnesses")
		conditions, _, _ := unstructured.NestedSlice(edge.Object, "status", "conditions")
		ready := false
		for _, c := range conditions {
			condition, _ := c.(map[string]any)
			ready = ready || (condition["type"] == "HarnessReady" && condition["status"] == "True")
		}
		for _, h := range harnesses {
			status, _ := h.(map[string]any)
			if status["name"] == "claude" && status["enabled"] == true && status["ready"] == true && status["version"] == "9.9.9" && ready {
				return true, nil
			}
		}
		return false, fmt.Errorf("status.harnesses=%v HarnessReady=%t", harnesses, ready)
	})

	// The runner, as the owner, through the verb.
	ref := client.EdgeRef{Cluster: cluster, Edge: "coder", Harness: "claude"}
	remote, err := client.New(owner.config("/clusters/"+cluster), ref, client.AllowInsecureTLS())
	if err != nil {
		t.Fatal(err)
	}
	caps, err := remote.Capabilities(ctx)
	if err != nil {
		t.Fatalf("the runner's capabilities through the harness verb: %v", err)
	}
	if !caps.Ready || len(caps.Harnesses) != 1 || caps.Harnesses[0].Version != "9.9.9" {
		t.Fatalf("capabilities = %+v", caps)
	}

	// A turn, in a workspace the runner keeps, with a credential the fake
	// takes for granted.
	receipt, err := remote.Start(ctx, runner.StartRequest{
		RequestID:         "start-1",
		TaskID:            "e2e",
		AttemptID:         "attempt-1",
		AttemptEpoch:      1,
		WorkspaceID:       "e2e",
		Instructions:      "Say hello.",
		ApprovedInput:     json.RawMessage(`{"provenance":{"source":"e2e"}}`),
		HarnessCredential: &runner.HarnessCredential{Kind: "claude-apikey", Value: "not-a-real-key"},
	})
	if err != nil {
		t.Fatalf("starting a turn through the harness verb: %v", err)
	}
	deadline := time.Now().Add(eventually)
	for !receipt.Phase.IsTerminal() && time.Now().Before(deadline) {
		time.Sleep(poll)
		if receipt, err = remote.Inspect(ctx, receipt.AttemptID); err != nil {
			t.Fatalf("inspecting the turn: %v", err)
		}
	}
	if receipt.Phase != runner.PhaseCompleted {
		t.Fatalf("the turn ended %s: %+v", receipt.Phase, receipt)
	}
	// Its events, streamed back through the verb.
	stream, err := remote.Events(ctx, receipt.AttemptID, 0)
	if err != nil {
		t.Fatalf("reading the turn's events: %v", err)
	}
	defer stream.Close() //nolint:errcheck
	var said strings.Builder
	for {
		event, err := stream.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("reading the turn's events: %v", err)
		}
		said.WriteString(event.Message)
		said.Write(event.Data)
		if event.Type == runner.EventCompleted {
			break
		}
	}
	if !strings.Contains(said.String(), "hello from the fake harness") {
		t.Fatalf("the turn's events = %s", said.String())
	}

	// A repository attempt, as a repository run dispatches one.
	repositoryAttempt(t, remote, bin)

	// Nobody else reaches the runner.
	other, err := client.New(stranger.config("/clusters/"+cluster), ref, client.AllowInsecureTLS())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Capabilities(ctx); err == nil {
		t.Fatal("another organization reached this one's runner")
	}
}
