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

package harness

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
)

type mcpRefreshFakeRunner struct {
	fakeRunner
	caps   runner.Capabilities
	mu     sync.Mutex
	pushed []runner.RefreshMCPTokensRequest
	fn     func(runner.RefreshMCPTokensRequest) (runner.Receipt, error)
	got    chan runner.RefreshMCPTokensRequest
}

func (f *mcpRefreshFakeRunner) Capabilities(context.Context) (runner.Capabilities, error) {
	return f.caps, nil
}

func (f *mcpRefreshFakeRunner) RefreshMCPTokens(_ context.Context, req runner.RefreshMCPTokensRequest) (runner.Receipt, error) {
	f.mu.Lock()
	f.pushed = append(f.pushed, req)
	fn := f.fn
	got := f.got
	f.mu.Unlock()
	if got != nil {
		select {
		case got <- req:
		default:
		}
	}
	if fn != nil {
		return fn(req)
	}
	return f.current(), nil
}

func TestNextMCPTokenRefreshDelay(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	if d := nextMCPTokenRefreshDelay(now, time.Time{}, false); d != defaultMCPTokenRefreshInterval {
		t.Fatalf("zero expiry delay = %s, want %s", d, defaultMCPTokenRefreshInterval)
	}
	if d := nextMCPTokenRefreshDelay(now, now.Add(10*time.Minute), false); d != 4*time.Minute {
		t.Fatalf("10m remaining delay = %s, want 4m", d)
	}
	if d := nextMCPTokenRefreshDelay(now, now.Add(6*time.Minute), false); d != 2*time.Minute {
		t.Fatalf("6m remaining delay = %s, want 2m", d)
	}
	if d := nextMCPTokenRefreshDelay(now, now.Add(2*time.Minute), false); d != 0 {
		t.Fatalf("2m remaining initial delay = %s, want 0", d)
	}
	if d := nextMCPTokenRefreshDelay(now, now.Add(2*time.Minute), true); d != minMCPTokenRefreshInterval {
		t.Fatalf("2m remaining afterSuccess delay = %s, want %s", d, minMCPTokenRefreshInterval)
	}
}

func TestMCPTokenRefreshPushesImmediatelyWhenNearExpiry(t *testing.T) {
	fr := &mcpRefreshFakeRunner{
		caps: runner.Capabilities{Verification: []string{runner.MCPTokenRefreshCapability}},
		got:  make(chan runner.RefreshMCPTokensRequest, 2),
	}
	var calls atomic.Int32
	tr := &run{
		runner: fr,
		cfg: Config{
			MCPServers:        []runner.MCPServer{{Name: "platform", URL: "https://hub.example/mcp", Token: "old"}},
			MCPTokenExpiresAt: time.Now().Add(time.Minute),
			RefreshMCPTokens: func(context.Context) (map[string]string, time.Time, error) {
				calls.Add(1)
				return map[string]string{"platform": "fresh-tok"}, time.Now().Add(10 * time.Minute), nil
			},
		},
	}
	stop := tr.startMCPTokenRefresh(context.Background(), dispatch.Position{TaskID: "t1", AttemptID: "a1", Epoch: 2})
	defer stop()

	select {
	case req := <-fr.got:
		if req.TaskID != "t1" || req.AttemptID != "a1" || req.AttemptEpoch != 2 || req.Tokens["platform"] != "fresh-tok" {
			t.Fatalf("unexpected refresh req: %+v", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for immediate MCP token refresh push")
	}
}

func TestMCPTokenRefreshNoOpWithoutCapability(t *testing.T) {
	fr := &mcpRefreshFakeRunner{
		caps: runner.Capabilities{Verification: []string{runner.SteerCapability}},
		got:  make(chan runner.RefreshMCPTokensRequest, 1),
	}
	var refreshed atomic.Bool
	tr := &run{
		runner: fr,
		cfg: Config{
			MCPServers:        []runner.MCPServer{{Name: "platform", URL: "https://hub.example/mcp", Token: "old"}},
			MCPTokenExpiresAt: time.Now().Add(time.Second),
			RefreshMCPTokens: func(context.Context) (map[string]string, time.Time, error) {
				refreshed.Store(true)
				return map[string]string{"platform": "fresh"}, time.Now().Add(10 * time.Minute), nil
			},
		},
	}
	stop := tr.startMCPTokenRefresh(context.Background(), dispatch.Position{TaskID: "t1", AttemptID: "a1", Epoch: 1})
	stop()
	if refreshed.Load() || len(fr.got) != 0 {
		t.Fatal("expected no-op on runner without mcp-token-refresh-v1 capability")
	}
}

func TestMCPTokenRefreshStopsOnStaleAttempt(t *testing.T) {
	done := make(chan struct{}, 1)
	fr := &mcpRefreshFakeRunner{
		caps: runner.Capabilities{Verification: []string{runner.MCPTokenRefreshCapability}},
		fn: func(runner.RefreshMCPTokensRequest) (runner.Receipt, error) {
			done <- struct{}{}
			return runner.Receipt{}, &runner.Error{Code: runner.ErrorStaleAttempt, Message: "done"}
		},
	}
	tr := &run{
		runner: fr,
		cfg: Config{
			MCPServers:        []runner.MCPServer{{Name: "platform", URL: "https://hub.example/mcp", Token: "old"}},
			MCPTokenExpiresAt: time.Now().Add(time.Second),
			RefreshMCPTokens: func(context.Context) (map[string]string, time.Time, error) {
				return map[string]string{"platform": "fresh"}, time.Now().Add(10 * time.Minute), nil
			},
		},
	}
	stop := tr.startMCPTokenRefresh(context.Background(), dispatch.Position{TaskID: "t1", AttemptID: "a1", Epoch: 1})
	defer stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stale attempt refresh")
	}
	time.Sleep(30 * time.Millisecond)
	fr.mu.Lock()
	count := len(fr.pushed)
	fr.mu.Unlock()
	if count != 1 {
		t.Fatalf("pushed %d times, want 1 (should stop on ErrorStaleAttempt)", count)
	}
}

func TestCredentialRefreshesMCPServerTokens(t *testing.T) {
	tr := &run{
		cfg: Config{
			MCPServers: []runner.MCPServer{
				{Name: "platform", URL: "https://hub.example/mcp", Token: "stale-tok"},
			},
			RefreshMCPTokens: func(context.Context) (map[string]string, time.Time, error) {
				return map[string]string{"platform": "rotated-tok"}, time.Now().Add(10 * time.Minute), nil
			},
		},
	}
	cred := tr.credential(context.Background())
	if len(cred.MCPServers) != 1 || cred.MCPServers[0].Token != "rotated-tok" {
		t.Fatalf("credential MCPServers = %+v, want rotated-tok", cred.MCPServers)
	}

	// Falls back to existing token when RefreshMCPTokens fails transiently.
	tr.cfg.RefreshMCPTokens = func(context.Context) (map[string]string, time.Time, error) {
		return nil, time.Time{}, errors.New("boom")
	}
	cred = tr.credential(context.Background())
	if len(cred.MCPServers) != 1 || cred.MCPServers[0].Token != "stale-tok" {
		t.Fatalf("fallback credential MCPServers = %+v, want stale-tok", cred.MCPServers)
	}
}

func TestRemoteRefreshMCPTokens(t *testing.T) {
	const (
		cluster = "c1"
		edge    = "box"
		hname   = "claude"
	)
	edgePath := "/clusters/" + cluster + "/apis/edges.railgrid.ai/v1alpha1/linuxservers/" + edge
	capsPath := edgePath + "/harness/" + hname + "/runner/v1/capabilities"
	refreshPath := edgePath + "/harness/" + hname + "/runner/v1/attempts/attempt-1/mcp-tokens"

	var gotMethod, gotPath string
	var gotBody runner.RefreshMCPTokensRequest
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case edgePath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "edges.railgrid.ai/v1alpha1",
				"kind":       "LinuxServer",
				"metadata":   map[string]any{"name": edge},
				"status":     map[string]any{"harnesses": []any{map[string]any{"name": hname, "enabled": true}}},
			})
		case capsPath:
			_ = json.NewEncoder(w).Encode(runner.Capabilities{
				ProtocolVersion: runner.ProtocolVersion,
				RunnerID:        "runner-1",
				Ready:           true,
				Verification:    []string{runner.MCPTokenRefreshCapability},
			})
		case refreshPath:
			gotMethod, gotPath = r.Method, r.URL.Path
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Errorf("decode body: %v", err)
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(runner.Receipt{
				ProtocolVersion: runner.ProtocolVersion,
				TaskID:          "task-1",
				AttemptID:       "attempt-1",
				AttemptEpoch:    3,
				Phase:           runner.PhaseRunning,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	remote, err := NewRemote(Config{
		REST: &rest.Config{
			Host:            srv.URL + "/clusters/" + cluster,
			BearerToken:     "tenant-token",
			TLSClientConfig: rest.TLSClientConfig{CAData: caPEM},
		},
		Edge: client.EdgeRef{
			Cluster:  cluster,
			Kind:     client.KindLinuxServer,
			Edge:     edge,
			Harness:  hname,
			RunnerID: "runner-1",
		},
	})
	if err != nil {
		t.Fatalf("NewRemote: %v", err)
	}
	var refresher MCPTokenRefresher = remote
	receipt, err := refresher.RefreshMCPTokens(context.Background(), runner.RefreshMCPTokensRequest{
		RequestID:    "req-remote",
		TaskID:       "task-1",
		AttemptID:    "attempt-1",
		AttemptEpoch: 3,
		Tokens:       map[string]string{"platform": "tok-remote"},
	})
	if err != nil {
		t.Fatalf("Remote.RefreshMCPTokens: %v", err)
	}
	if gotMethod != http.MethodPost || !strings.HasSuffix(gotPath, "/attempts/attempt-1/mcp-tokens") {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if gotBody.ProtocolVersion != runner.ProtocolVersion || gotBody.Tokens["platform"] != "tok-remote" {
		t.Fatalf("body = %+v", gotBody)
	}
	if receipt.AttemptID != "attempt-1" || receipt.AttemptEpoch != 3 || receipt.Phase != runner.PhaseRunning {
		t.Fatalf("receipt = %+v", receipt)
	}
}
