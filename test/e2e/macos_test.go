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
	"fmt"
	"os"
	"path/filepath"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
)

var macOSServersGVR = schema.GroupVersionResource{Group: "edges.railgrid.ai", Version: "v1alpha1", Resource: "macosservers"}

// macHarness connects a MacOSServer whose edge asks for Claude Code, on a
// machine where a fake one is installed, and reaches its runner as a
// consumer add-on does: the runner client, naming the edge's kind, through
// the Mac's harness verb. The agent is the same binary; its credential says
// it is a Mac's. Its sshd stands in for the Mac's Remote Login, so the
// agent hands SSH credentials over as a Mac with Remote Login on does.
func macHarness(t *testing.T, owner, stranger *caller, cluster string, sshPort int, common []string) {
	ctx := t.Context()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude-agent-acp"), []byte(fakeClaude), 0o755); err != nil {
		t.Fatal(err)
	}

	macs := owner.cluster(t, cluster).Resource(macOSServersGVR)
	harness := map[string]any{"mode": "explicit", "enabled": []any{"claude"}}
	if _, err := macs.Create(ctx, object("edges.railgrid.ai/v1alpha1", "MacOSServer", "mini", map[string]any{"harness": harness}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a Mac edge with a harness: %v", err)
	}
	credential := agentCredential(t, owner, cluster, "macosservers", "mini")
	startAgentEnv(t, "mini", []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"RAILGRID_ACP_INSTALL_OFFLINE=1",
	}, append([]string{
		"--credential", credential.encoded,
		"--ssh-port", fmt.Sprint(sshPort), "--ssh-user", "tester", "--ssh-password", "secret",
	}, common...)...)

	wait(t, "the Mac to connect and offer a ready claude", func(ctx context.Context) (bool, error) {
		edge, err := macs.Get(ctx, "mini", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		connected, _, _ := unstructured.NestedBool(edge.Object, "status", "connected")
		hostKey, _, _ := unstructured.NestedString(edge.Object, "status", "sshHostKey")
		harnesses, _, _ := unstructured.NestedSlice(edge.Object, "status", "harnesses")
		for _, h := range harnesses {
			status, _ := h.(map[string]any)
			if connected && hostKey != "" && status["name"] == "claude" && status["ready"] == true {
				return true, nil
			}
		}
		return false, fmt.Errorf("connected=%t sshHostKey=%q status.harnesses=%v", connected, hostKey, harnesses)
	})

	ref := client.EdgeRef{Cluster: cluster, Kind: client.KindMacOSServer, Edge: "mini", Harness: "claude"}
	remote, err := client.New(owner.config("/clusters/"+cluster), ref, client.AllowInsecureTLS())
	if err != nil {
		t.Fatal(err)
	}
	caps, err := remote.Capabilities(ctx)
	if err != nil {
		t.Fatalf("the Mac's runner through its harness verb: %v", err)
	}
	if !caps.Ready || len(caps.Harnesses) != 1 || caps.Harnesses[0].Version != "9.9.9" {
		t.Fatalf("capabilities = %+v", caps)
	}

	// The Mac is not a Linux server of the same name.
	if _, err := owner.cluster(t, cluster).Resource(linuxServersGVR).Get(ctx, "mini", metav1.GetOptions{}); err == nil {
		t.Fatal("the Mac is also a LinuxServer")
	}
	// Nobody else reaches the runner.
	other, err := client.New(stranger.config("/clusters/"+cluster), ref, client.AllowInsecureTLS())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Capabilities(ctx); err == nil {
		t.Fatal("another organization reached this one's Mac")
	}
}
