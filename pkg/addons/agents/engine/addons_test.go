// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package engine

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/rest"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	runnerclient "github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
)

func TestAddonEndpointsExcludesAgentsMCPIncludesFoldedAppsMCP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []any{
				map[string]any{
					"metadata": map[string]any{"name": "agents"},
					"spec":     map[string]any{"reference": map[string]any{"export": map[string]any{"name": agentsv1alpha1.APIExportName}}},
					"status": map[string]any{
						"phase": "Bound",
						"boundResources": []any{
							map[string]any{"group": agentsv1alpha1.GroupName, "resource": "mcp"},
							map[string]any{"group": appsv1alpha1.GroupName, "resource": "mcp"},
						},
					},
				},
				map[string]any{
					"metadata": map[string]any{"name": "code"},
					"spec":     map[string]any{"reference": map[string]any{"export": map[string]any{"name": "code.providers.railgrid.ai"}}},
					"status": map[string]any{
						"phase": "Bound",
						"boundResources": []any{
							map[string]any{"group": "code.railgrid.ai", "resource": "mcp"},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	base, _ := url.Parse(srv.URL)
	d := &addonEndpoints{base: base, client: srv.Client()}
	got, err := d.bindings(context.Background(), "c1", "tok")
	if err != nil {
		t.Fatal(err)
	}
	want := []boundAddon{
		{prefix: "apps", group: appsv1alpha1.GroupName, binding: "agents"},
		{prefix: "code", group: "code.railgrid.ai", binding: "code"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestWorkspaceWithTokenRefreshesPerRequest(t *testing.T) {
	var (
		mu       sync.Mutex
		seenAuth []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var priorWrapped atomic.Bool
	d := &addonEndpoints{
		base: base,
		anonymous: &rest.Config{
			Host: base.String(),
			WrapTransport: func(rt http.RoundTripper) http.RoundTripper {
				return roundTripFunc(func(req *http.Request) (*http.Response, error) {
					priorWrapped.Store(true)
					if req.Header.Get("X-Prior") != "1" {
						t.Errorf("prior wrapper lost header")
					}
					return rt.RoundTrip(req)
				})
			},
		},
	}

	var currentToken atomic.Value
	currentToken.Store("token-1")
	cfg := d.workspaceWithToken("c1", func(context.Context) (string, time.Time, error) {
		return currentToken.Load().(string), time.Now().Add(time.Minute), nil
	})
	if cfg.Host != srv.URL+"/clusters/c1" {
		t.Fatalf("Host = %q, want %q", cfg.Host, srv.URL+"/clusters/c1")
	}
	if cfg.BearerToken != "" || cfg.BearerTokenFile != "" {
		t.Fatalf("static bearer fields must be empty, got BearerToken=%q BearerTokenFile=%q", cfg.BearerToken, cfg.BearerTokenFile)
	}
	if cfg.WrapTransport == nil {
		t.Fatal("WrapTransport must be set")
	}

	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	req1, err := http.NewRequest(http.MethodGet, cfg.Host+"/test", nil)
	if err != nil {
		t.Fatal(err)
	}
	req1.Header.Set("X-Prior", "1")
	resp, err := hc.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if req1.Header.Get("Authorization") != "" {
		t.Fatalf("original request was mutated: Authorization=%q", req1.Header.Get("Authorization"))
	}

	currentToken.Store("  token-2  ")
	req2, err := http.NewRequest(http.MethodGet, cfg.Host+"/test", nil)
	if err != nil {
		t.Fatal(err)
	}
	req2.Header.Set("X-Prior", "1")
	resp, err = hc.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	if !priorWrapped.Load() {
		t.Fatal("pre-existing WrapTransport was not preserved")
	}
	want := []string{"Bearer token-1", "Bearer token-2"}
	mu.Lock()
	gotAuth := append([]string(nil), seenAuth...)
	mu.Unlock()
	if strings.Join(gotAuth, ",") != strings.Join(want, ",") {
		t.Fatalf("seen Authorization headers = %v, want %v", gotAuth, want)
	}

	// Mint errors and empty tokens must fail cleanly and close req.Body.
	mintErr := errors.New("mint boom")
	for _, tc := range []struct {
		name string
		mint func(context.Context) (string, time.Time, error)
		want string
	}{
		{"nil minter", nil, "no token minter"},
		{"mint error", func(context.Context) (string, time.Time, error) { return "", time.Time{}, mintErr }, "mint boom"},
		{"empty token", func(context.Context) (string, time.Time, error) { return "   ", time.Time{}, nil }, "empty token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errCfg := d.workspaceWithToken("c1", tc.mint)
			errClient, err := rest.HTTPClientFor(errCfg)
			if err != nil {
				t.Fatal(err)
			}
			body := &trackingReadCloser{Reader: strings.NewReader("payload")}
			req, err := http.NewRequest(http.MethodPost, errCfg.Host+"/test", body)
			if err != nil {
				t.Fatal(err)
			}
			_, err = errClient.Do(req)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
			if !body.closed.Load() {
				t.Fatal("expected request body to be closed on error")
			}
		})
	}

	// Wrapping a nil base transport must not panic.
	rt := cfg.WrapTransport(nil)
	reqNilBase, err := http.NewRequest(http.MethodGet, cfg.Host+"/test", nil)
	if err != nil {
		t.Fatal(err)
	}
	reqNilBase.Header.Set("X-Prior", "1")
	resp, err = rt.RoundTrip(reqNilBase)
	if err != nil {
		t.Fatalf("WrapTransport(nil) RoundTrip failed: %v", err)
	}
	_ = resp.Body.Close()
}

func TestWorkspaceWithTokenRotatesWithRunnerClient(t *testing.T) {
	var requiredToken atomic.Value
	requiredToken.Store("token-1")

	const (
		cluster = "c1"
		edge    = "box"
		harness = "claude"
	)
	edgePath := "/clusters/" + cluster + "/apis/edges.railgrid.ai/v1alpha1/linuxservers/" + edge
	capsPath := edgePath + "/harness/" + harness + "/runner/v1/capabilities"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantAuth := "Bearer " + requiredToken.Load().(string)
		if r.Header.Get("Authorization") != wantAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case edgePath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "edges.railgrid.ai/v1alpha1",
				"kind":       "LinuxServer",
				"metadata":   map[string]any{"name": edge},
				"status": map[string]any{
					"harnesses": []any{map[string]any{"name": harness, "enabled": true}},
				},
			})
		case capsPath:
			_ = json.NewEncoder(w).Encode(runner.Capabilities{
				ProtocolVersion: runner.ProtocolVersion,
				RunnerID:        "runner-1",
				Ready:           true,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	d := &addonEndpoints{
		base: base,
		anonymous: &rest.Config{
			Host:            base.String(),
			TLSClientConfig: rest.TLSClientConfig{CAData: caPEM},
		},
	}

	var mintedToken atomic.Value
	mintedToken.Store("token-1")
	cfg := d.workspaceWithToken(cluster, func(context.Context) (string, time.Time, error) {
		return mintedToken.Load().(string), time.Now().Add(time.Minute), nil
	})
	rc, err := runnerclient.New(cfg, runnerclient.EdgeRef{
		Cluster:  cluster,
		Kind:     runnerclient.KindLinuxServer,
		Edge:     edge,
		Harness:  harness,
		RunnerID: "runner-1",
	})
	if err != nil {
		t.Fatalf("runnerclient.New: %v", err)
	}

	caps, err := rc.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("initial Capabilities: %v", err)
	}
	if caps.RunnerID != "runner-1" {
		t.Fatalf("RunnerID = %q, want runner-1", caps.RunnerID)
	}

	// Simulate token expiry and rotation mid-turn, including full edge re-discovery.
	requiredToken.Store("token-2")
	mintedToken.Store("token-2")
	rc.Invalidate()

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := rc.Capabilities(context.Background())
			if err != nil {
				errs <- err
				return
			}
			if got.RunnerID != "runner-1" {
				errs <- errors.New("unexpected runner id: " + got.RunnerID)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("rotated concurrent Capabilities: %v", err)
	}
}

func TestAddonSourcesRefreshMCPTokenMidTurn(t *testing.T) {
	const (
		cluster = "c1"
		group   = "code.railgrid.ai"
		version = "v1alpha1"
	)
	var requiredToken atomic.Value
	requiredToken.Store("token-1")

	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "code"}, nil)
	mcpServer.AddTool(&mcp.Tool{Name: "ping", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
		})
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer }, nil)

	bindingsPath := "/clusters/" + cluster + "/apis/apis.kcp.io/v1alpha2/apibindings"
	groupPath := "/clusters/" + cluster + "/apis/" + group
	mcpPath := "/clusters/" + cluster + "/apis/" + group + "/" + version + "/mcp"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantAuth := "Bearer " + requiredToken.Load().(string)
		if r.Header.Get("Authorization") != wantAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case bindingsPath:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{
					map[string]any{
						"metadata": map[string]any{"name": "code"},
						"spec":     map[string]any{"reference": map[string]any{"export": map[string]any{"name": "code.providers.railgrid.ai"}}},
						"status": map[string]any{
							"phase": "Bound",
							"boundResources": []any{
								map[string]any{"group": group, "resource": "mcp"},
							},
						},
					},
				},
			})
		case groupPath:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"preferredVersion": map[string]any{"version": version},
			})
		case mcpPath:
			mcpHandler.ServeHTTP(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &addonEndpoints{base: base, client: srv.Client()}

	var mintedToken atomic.Value
	mintedToken.Store("token-1")
	var mintCalls atomic.Int32
	token := func(context.Context) (string, error) {
		mintCalls.Add(1)
		return mintedToken.Load().(string), nil
	}

	sources := d.sources(context.Background(), cluster, true, false, token, nil, "agent-uid", "turn-1")
	if len(sources) != 1 {
		t.Fatalf("sources = %d, want 1", len(sources))
	}
	set, err := sources[0].Open(context.Background(), tools.TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = set.Close() }()

	got, err := set.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err != nil || got != "pong" {
		t.Fatalf("initial Exec: %q, %v", got, err)
	}

	// Simulate token expiry and rotation mid-turn.
	requiredToken.Store("token-2")
	mintedToken.Store("token-2")
	before := mintCalls.Load()

	got, err = set.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err != nil || got != "pong" {
		t.Fatalf("rotated Exec: %q, %v", got, err)
	}
	if mintCalls.Load() <= before {
		t.Fatalf("expected token callback to be invoked again after rotation (before=%d, after=%d)", before, mintCalls.Load())
	}
}

type trackingReadCloser struct {
	io.Reader
	closed atomic.Bool
}

func (r *trackingReadCloser) Close() error {
	r.closed.Store(true)
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
