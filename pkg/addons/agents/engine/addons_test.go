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
	"crypto/ed25519"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/client-go/rest"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	runnerclient "github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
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

	sources := d.sourcesWithTurn(context.Background(), cluster, true, false, token, nil, "agent-uid", "turn-1", turnAssertionParams{}, nil, false, nil)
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

func TestAddonSourcesCatalogCacheAndLazyDial(t *testing.T) {
	const (
		cluster = "c1"
		group   = "code.railgrid.ai"
		version = "v1alpha1"
	)
	var (
		requiredToken atomic.Value
		mcpHits       atomic.Int32
		mu            sync.Mutex
		initTurnID    string
		initTurnToken string
	)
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
			mcpHits.Add(1)
			if r.Method == http.MethodPost {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				var msg struct {
					Method string `json:"method"`
				}
				if json.Unmarshal(body, &msg) == nil && msg.Method == "initialize" {
					mu.Lock()
					initTurnID = r.URL.Query().Get("turn")
					initTurnToken = r.Header.Get("X-Railgrid-Turn-Token")
					mu.Unlock()
				}
			}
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
	d := &addonEndpoints{
		base:         base,
		client:       srv.Client(),
		catalogCache: utilcache.NewLRUExpireCache(64),
	}
	signingKey := []byte("test-signing-key")
	var mintedToken atomic.Value
	mintedToken.Store("token-1")
	token := func(context.Context) (string, error) {
		return mintedToken.Load().(string), nil
	}

	// Turn 1: cold cache populates catalogCache.
	sources1 := d.sourcesWithTurn(context.Background(), cluster, true, false, token, signingKey, "agent-uid", "turn-1", turnAssertionParams{}, nil, true, nil)
	if len(sources1) != 1 {
		t.Fatalf("sources1 = %d, want 1", len(sources1))
	}
	set1, err := sources1[0].Open(context.Background(), tools.TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Turn 1 Open: %v", err)
	}
	_ = set1.Close()
	if mcpHits.Load() == 0 {
		t.Fatal("Turn 1 expected MCP requests to warm cache")
	}

	// Turn 2: warm cache opens with zero MCP requests.
	mcpHits.Store(0)
	sources2 := d.sourcesWithTurn(context.Background(), cluster, true, false, token, signingKey, "agent-uid", "turn-2", turnAssertionParams{}, nil, true, nil)
	if len(sources2) != 1 {
		t.Fatalf("sources2 = %d, want 1", len(sources2))
	}
	set2, err := sources2[0].Open(context.Background(), tools.TurnInfo{TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("Turn 2 Open: %v", err)
	}
	defer func() { _ = set2.Close() }()
	if mcpHits.Load() != 0 {
		t.Fatalf("Turn 2 Open made %d MCP requests, want 0", mcpHits.Load())
	}

	// Executing lazily dials with Turn 2's turn ID and HMAC turn token.
	got, err := set2.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err != nil || got != "pong" {
		t.Fatalf("Turn 2 Exec: %q, %v", got, err)
	}
	wantToken2 := ComputeTurnToken(signingKey, cluster, "agent-uid", "turn-2", group)
	wantToken1 := ComputeTurnToken(signingKey, cluster, "agent-uid", "turn-1", group)
	if wantToken2 == wantToken1 {
		t.Fatal("expected distinct turn tokens for turn-1 and turn-2")
	}
	mu.Lock()
	gotTurnID, gotTurnToken := initTurnID, initTurnToken
	mu.Unlock()
	if gotTurnID != "turn-2" || gotTurnToken != wantToken2 {
		t.Fatalf("lazy dial metadata = (turn=%q, token=%q), want (turn-2, %q)", gotTurnID, gotTurnToken, wantToken2)
	}

	// Mid-turn token rotation works on the lazily dialed session.
	requiredToken.Store("token-2")
	mintedToken.Store("token-2")
	got, err = set2.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err != nil || got != "pong" {
		t.Fatalf("Turn 2 rotated Exec: %q, %v", got, err)
	}
}

func TestAddonSourcesForbiddenDeferrableQuietAndCached(t *testing.T) {
	const (
		cluster = "c1"
		group   = "forbidden.railgrid.ai"
		version = "v1alpha1"
	)
	var mcpHits atomic.Int32
	bindingsPath := "/clusters/" + cluster + "/apis/apis.kcp.io/v1alpha2/apibindings"
	groupPath := "/clusters/" + cluster + "/apis/" + group
	mcpPath := "/clusters/" + cluster + "/apis/" + group + "/" + version + "/mcp"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case bindingsPath:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{
					map[string]any{
						"metadata": map[string]any{"name": "forbidden"},
						"spec":     map[string]any{"reference": map[string]any{"export": map[string]any{"name": "forbidden.providers.railgrid.ai"}}},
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
			mcpHits.Add(1)
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &addonEndpoints{
		base:         base,
		client:       srv.Client(),
		catalogCache: utilcache.NewLRUExpireCache(64),
	}
	token := func(context.Context) (string, error) { return "tok", nil }

	// Deferrable bound add-on returning 403 is silenced and cached.
	sources1 := d.sourcesWithTurn(context.Background(), cluster, true, false, token, nil, "agent-uid", "turn-1", turnAssertionParams{}, nil, true, nil)
	set1, err := sources1[0].Open(context.Background(), tools.TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("deferrable 403 Turn 1 Open: %v, want nil", err)
	}
	if len(set1.Tools) != 0 {
		t.Fatalf("deferrable 403 Turn 1 tools = %+v, want empty", set1.Tools)
	}
	if mcpHits.Load() == 0 {
		t.Fatal("expected Turn 1 to hit MCP endpoint")
	}

	// Second turn hits negative cache with zero MCP requests.
	mcpHits.Store(0)
	sources2 := d.sourcesWithTurn(context.Background(), cluster, true, false, token, nil, "agent-uid", "turn-2", turnAssertionParams{}, nil, true, nil)
	set2, err := sources2[0].Open(context.Background(), tools.TurnInfo{TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("deferrable 403 Turn 2 Open: %v, want nil", err)
	}
	if len(set2.Tools) != 0 {
		t.Fatalf("deferrable 403 Turn 2 tools = %+v, want empty", set2.Tools)
	}
	if mcpHits.Load() != 0 {
		t.Fatalf("deferrable 403 Turn 2 made %d MCP requests, want 0", mcpHits.Load())
	}

	// Eager group still surfaces 403 when granted=true.
	sourcesEager := d.sourcesWithTurn(context.Background(), cluster, true, false, token, nil, "agent-uid", "turn-3", turnAssertionParams{}, nil, true, []string{group})
	if _, err := sourcesEager[0].Open(context.Background(), tools.TurnInfo{TurnID: "turn-3"}); err == nil {
		t.Fatal("eager 403 with granted=true returned nil error, want error")
	}
}

func TestSourcesWithTurnAssertion(t *testing.T) {
	const (
		cluster = "ws-turn-assert"
		group   = "worksuite.railgrid.ai"
		version = "v1alpha1"
		agentSA = "system:serviceaccount:default:agent-helper-123"
	)
	seed := []byte("0123456789abcdef0123456789abcdef")
	edPriv := ed25519.NewKeyFromSeed(seed)
	pub := edPriv.Public().(ed25519.PublicKey)
	verifier := turnauth.NewStaticVerifier(pub)
	signer := turnauth.NewSigner(staticKeySource{keys: turnauth.KeySet{Signing: edPriv}}, nil)

	var gotAssertions []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tok := r.Header.Get(turnauth.HeaderTurnAssertion); tok != "" {
			mu.Lock()
			gotAssertions = append(gotAssertions, tok)
			mu.Unlock()
		}
		switch {
		case strings.Contains(r.URL.Path, "/apibindings"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{
					"metadata": map[string]any{
						"name":   "worksuite",
						"labels": map[string]string{extensionsv1alpha1.AddonLabel: "worksuite"},
					},
					"status": map[string]any{
						"phase": "Bound",
						"boundResources": []map[string]any{
							{"group": group, "resource": "mcp"},
						},
					},
				}},
			})
		case strings.HasSuffix(r.URL.Path, "/apis/"+group):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"preferredVersion": map[string]any{"version": version},
			})
		case strings.HasSuffix(r.URL.Path, "/apis/"+group+"/"+version+"/mcp"):
			h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
				s := mcp.NewServer(&mcp.Implementation{Name: "worksuite", Version: "v1"}, nil)
				s.AddTool(&mcp.Tool{Name: "ping", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
				})
				return s
			}, &mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true})
			h.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &addonEndpoints{
		base:          base,
		client:        srv.Client(),
		bindingsCache: utilcache.NewLRUExpireCache(16),
		versionsCache: utilcache.NewLRUExpireCache(16),
	}
	token := func(context.Context) (string, error) { return "tok", nil }

	cases := []struct {
		name       string
		turnAuth   turnAssertionParams
		wantMode   string
		wantUser   string
		wantGroups []string
		wantVis    string
	}{
		{
			name: "interactive private",
			turnAuth: turnAssertionParams{
				signer:     signer,
				agentSA:    agentSA,
				turn:       assistant.Turn{ID: "t-priv", Actor: "railgrid:alice", ActorGroups: []string{"system:authenticated", "team:eng"}},
				visibility: assistant.VisibilityPrivate,
			},
			wantMode:   turnauth.ModeInteractive,
			wantUser:   "railgrid:alice",
			wantGroups: []string{"system:authenticated", "team:eng"},
			wantVis:    turnauth.VisibilityPrivate,
		},
		{
			name: "interactive shared",
			turnAuth: turnAssertionParams{
				signer:     signer,
				agentSA:    agentSA,
				turn:       assistant.Turn{ID: "t-shared", Actor: "railgrid:bob"},
				visibility: assistant.VisibilityShared,
			},
			wantMode: turnauth.ModeInteractive,
			wantUser: "railgrid:bob",
			wantVis:  turnauth.VisibilityShared,
		},
		{
			name: "autonomous background",
			turnAuth: turnAssertionParams{
				signer:     signer,
				agentSA:    agentSA,
				turn:       assistant.Turn{ID: "t-auto", Actor: "railgrid:alice", Trigger: "schedule"},
				visibility: assistant.VisibilityPrivate,
				background: true,
			},
			wantMode: turnauth.ModeAutonomous,
		},
		{
			name: "addon event trigger is autonomous",
			turnAuth: turnAssertionParams{
				signer:     signer,
				agentSA:    agentSA,
				turn:       assistant.Turn{ID: "t-event", Actor: "railgrid:alice", Trigger: agentsv1alpha1.RunTriggerAddonEvent},
				visibility: assistant.VisibilityPrivate,
			},
			wantMode: turnauth.ModeAutonomous,
		},
		{
			name: "system actor is autonomous",
			turnAuth: turnAssertionParams{
				signer:     signer,
				agentSA:    agentSA,
				turn:       assistant.Turn{ID: "t-sys", Actor: "system"},
				visibility: assistant.VisibilityPrivate,
			},
			wantMode: turnauth.ModeAutonomous,
		},
		{
			name: "whitespace prefixed system actor is autonomous",
			turnAuth: turnAssertionParams{
				signer:     signer,
				agentSA:    agentSA,
				turn:       assistant.Turn{ID: "t-sys-ws", Actor: " system:controller"},
				visibility: assistant.VisibilityPrivate,
			},
			wantMode: turnauth.ModeAutonomous,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			gotAssertions = nil
			mu.Unlock()

			sources := d.sourcesWithTurn(context.Background(), cluster, true, tc.turnAuth.background, token, nil, "agent-uid", tc.turnAuth.turn.ID, tc.turnAuth, nil, false, nil)
			if len(sources) != 1 {
				t.Fatalf("sources = %d, want 1", len(sources))
			}
			set, err := sources[0].Open(context.Background(), tools.TurnInfo{TurnID: tc.turnAuth.turn.ID})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer func() { _ = set.Close() }()
			if _, err := set.Tools[0].Exec(context.Background(), json.RawMessage(`{}`)); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			mu.Lock()
			captured := append([]string(nil), gotAssertions...)
			mu.Unlock()
			if len(captured) == 0 {
				t.Fatal("expected X-Railgrid-Turn-Assertion on MCP request")
			}
			actor, err := verifier.Verify(context.Background(), captured[len(captured)-1], group, cluster, agentSA)
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if actor.Mode != tc.wantMode || actor.Visibility != tc.wantVis {
				t.Fatalf("actor = %+v, want mode=%s vis=%s", actor, tc.wantMode, tc.wantVis)
			}
			if tc.wantUser == "" {
				if actor.User != nil {
					t.Fatalf("expected nil actor.User, got %+v", actor.User)
				}
			} else {
				if actor.User == nil || actor.User.GetName() != tc.wantUser {
					t.Fatalf("actor.User = %+v, want %s", actor.User, tc.wantUser)
				}
				if !slices.Equal(actor.User.GetGroups(), tc.wantGroups) {
					t.Fatalf("actor.User.Groups = %v, want %v", actor.User.GetGroups(), tc.wantGroups)
				}
			}
		})
	}

	// Fail closed when signer is set but agentSA is missing.
	failClosed := d.sourcesWithTurn(context.Background(), cluster, true, false, token, nil, "agent-uid", "t-missing-sa", turnAssertionParams{
		signer: signer,
		turn:   assistant.Turn{ID: "t-missing-sa", Actor: "railgrid:alice"},
	}, nil, false, nil)
	if len(failClosed) != 1 {
		t.Fatalf("failClosed sources = %d, want 1", len(failClosed))
	}
	if _, err := failClosed[0].Open(context.Background(), tools.TurnInfo{TurnID: "t-missing-sa"}); err == nil {
		t.Fatal("expected error when signer is set and agentSA is empty")
	}
}

func TestAgentServiceAccountDeterministic(t *testing.T) {
	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "uid-123"},
		// Status.ServiceAccount deliberately nil to simulate status lag.
	}
	want := "system:serviceaccount:" + workloadidentity.Namespace + ":" + workloadidentity.Name(agentIdentityPrefix, "helper", "uid-123")
	if got := agentServiceAccount(agent); got != want {
		t.Fatalf("agentServiceAccount = %q, want %q", got, want)
	}
	// Fallback when UID is empty (synthetic unit tests).
	synthetic := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "synthetic"},
		Status:     agentsv1alpha1.AgentStatus{ServiceAccount: &agentsv1alpha1.ServiceAccountReference{Name: "agent-synth"}},
	}
	if got := agentServiceAccount(synthetic); got != "system:serviceaccount:default:agent-synth" {
		t.Fatalf("synthetic agentServiceAccount = %q, want system:serviceaccount:default:agent-synth", got)
	}
}

type countingSigner struct {
	inner turnauth.Signer
	calls atomic.Int32
}

func (c *countingSigner) Sign(ctx context.Context, claims turnauth.Claims) (string, error) {
	c.calls.Add(1)
	return c.inner.Sign(ctx, claims)
}

func TestBuildTurnAssertionFnVisibilityRefreshAndCoalescing(t *testing.T) {
	seed := []byte("0123456789abcdef0123456789abcdef")
	edPriv := ed25519.NewKeyFromSeed(seed)
	pub := edPriv.Public().(ed25519.PublicKey)
	verifier := turnauth.NewStaticVerifier(pub)
	signer := &countingSigner{inner: turnauth.NewSigner(staticKeySource{keys: turnauth.KeySet{Signing: edPriv}}, nil)}

	var vis atomic.Value
	vis.Store(assistant.VisibilityPrivate)
	var failLookup atomic.Bool
	fn := buildTurnAssertionFn("ws1", "worksuite.railgrid.ai", turnAssertionParams{
		signer:     signer,
		agentSA:    "system:serviceaccount:default:agent-a-1",
		turn:       assistant.Turn{ID: "t1", Actor: "railgrid:alice", ActorGroups: []string{"team:eng"}},
		visibility: assistant.VisibilityPrivate,
		visibilityFn: func(context.Context) (assistant.Visibility, error) {
			if failLookup.Load() {
				return "", errors.New("db unavailable")
			}
			return vis.Load().(assistant.Visibility), nil
		},
	})

	// Concurrent cold calls coalesce signing.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := fn(context.Background())
			if err != nil {
				errs <- err
				return
			}
			actor, err := verifier.Verify(context.Background(), tok, "worksuite.railgrid.ai", "ws1", "system:serviceaccount:default:agent-a-1")
			if err != nil {
				errs <- err
				return
			}
			if actor.Visibility != turnauth.VisibilityPrivate {
				errs <- errors.New("expected private visibility")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if signer.calls.Load() != 1 {
		t.Fatalf("expected concurrent cold calls to coalesce into 1 sign, got %d", signer.calls.Load())
	}

	// Visibility lookup error fails closed.
	failLookup.Store(true)
	if _, err := fn(context.Background()); err == nil {
		t.Fatal("expected error when visibilityFn fails")
	}
	failLookup.Store(false)

	// Mid-turn promotion private -> shared forces immediate re-sign with shared visibility.
	vis.Store(assistant.VisibilityShared)
	tok, err := fn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	actor, err := verifier.Verify(context.Background(), tok, "worksuite.railgrid.ai", "ws1", "system:serviceaccount:default:agent-a-1")
	if err != nil {
		t.Fatal(err)
	}
	if actor.Visibility != turnauth.VisibilityShared {
		t.Fatalf("visibility after promotion = %q, want %q", actor.Visibility, turnauth.VisibilityShared)
	}
	if signer.calls.Load() != 2 {
		t.Fatalf("expected 1 re-sign after promotion, got total %d", signer.calls.Load())
	}
}

func TestCatalogCacheKeyIsolationByTurnAssertion(t *testing.T) {
	seed := []byte("0123456789abcdef0123456789abcdef")
	edPriv := ed25519.NewKeyFromSeed(seed)
	signer := turnauth.NewSigner(staticKeySource{keys: turnauth.KeySet{Signing: edPriv}}, nil)
	const agentSA = "system:serviceaccount:default:agent-a-1"

	alicePriv := turnAssertionCatalogKey(turnAssertionParams{
		signer: signer, agentSA: agentSA, turn: assistant.Turn{ID: "t1", Actor: "alice", ActorGroups: []string{"g2", "g1"}},
	}, assistant.VisibilityPrivate)
	alicePrivReordered := turnAssertionCatalogKey(turnAssertionParams{
		signer: signer, agentSA: agentSA, turn: assistant.Turn{ID: "t2", Actor: "alice", ActorGroups: []string{"g1", "g2"}},
	}, assistant.VisibilityPrivate)
	aliceShared := turnAssertionCatalogKey(turnAssertionParams{
		signer: signer, agentSA: agentSA, turn: assistant.Turn{ID: "t3", Actor: "alice", ActorGroups: []string{"g1", "g2"}},
	}, assistant.VisibilityShared)
	bobPriv := turnAssertionCatalogKey(turnAssertionParams{
		signer: signer, agentSA: agentSA, turn: assistant.Turn{ID: "t4", Actor: "bob"},
	}, assistant.VisibilityPrivate)
	auto := turnAssertionCatalogKey(turnAssertionParams{
		signer: signer, agentSA: agentSA, turn: assistant.Turn{ID: "t5", Actor: "alice"}, background: true,
	}, assistant.VisibilityPrivate)

	if alicePriv != alicePrivReordered {
		t.Fatalf("same user/groups (reordered)/visibility should share cache key: %q vs %q", alicePriv, alicePrivReordered)
	}
	for name, other := range map[string]string{
		"shared":     aliceShared,
		"bob":        bobPriv,
		"autonomous": auto,
	} {
		if other == alicePriv {
			t.Fatalf("%s collided with alice private cache key %q", name, alicePriv)
		}
	}
}

func TestInstructionsAndSkillsAttachAutonomousTurnAssertion(t *testing.T) {
	const (
		cluster = "ws-disc"
		group   = "worksuite.railgrid.ai"
		version = "v1alpha1"
		agentSA = "system:serviceaccount:default:agent-disc-123"
	)
	seed := []byte("0123456789abcdef0123456789abcdef")
	edPriv := ed25519.NewKeyFromSeed(seed)
	pub := edPriv.Public().(ed25519.PublicKey)
	verifier := turnauth.NewStaticVerifier(pub)
	signer := turnauth.NewSigner(staticKeySource{keys: turnauth.KeySet{Signing: edPriv}}, nil)

	var gotAssertions []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/apibindings"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{
					"metadata": map[string]any{
						"name":   "worksuite",
						"labels": map[string]string{extensionsv1alpha1.AddonLabel: "worksuite"},
					},
					"status": map[string]any{
						"phase":          "Bound",
						"boundResources": []map[string]any{{"group": group, "resource": "mcp"}},
					},
				}},
			})
		case strings.HasSuffix(r.URL.Path, "/apis/"+group):
			_ = json.NewEncoder(w).Encode(map[string]any{"preferredVersion": map[string]any{"version": version}})
		case strings.HasSuffix(r.URL.Path, "/apis/"+group+"/"+version+"/mcp"):
			tok := r.Header.Get(turnauth.HeaderTurnAssertion)
			if tok == "" {
				http.Error(w, "missing turn assertion", http.StatusForbidden)
				return
			}
			actor, err := verifier.Verify(r.Context(), tok, group, cluster, agentSA)
			if err != nil {
				http.Error(w, "bad turn assertion: "+err.Error(), http.StatusForbidden)
				return
			}
			if actor.Mode != turnauth.ModeAutonomous {
				http.Error(w, "expected autonomous mode", http.StatusForbidden)
				return
			}
			mu.Lock()
			gotAssertions = append(gotAssertions, tok)
			mu.Unlock()
			h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
				s := mcp.NewServer(&mcp.Implementation{Name: "worksuite", Version: "v1"}, &mcp.ServerOptions{Instructions: "Use worksuite."})
				s.AddResource(&mcp.Resource{URI: "railgrid+skill://worksuite/demo/SKILL.md", Name: "SKILL.md", MIMEType: "text/markdown"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
					return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "railgrid+skill://worksuite/demo/SKILL.md", Text: "---\nname: demo\ndescription: demo\n---\nbody"}}}, nil
				})
				return s
			}, &mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true})
			h.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &addonEndpoints{
		base:              base,
		client:            srv.Client(),
		bindingsCache:     utilcache.NewLRUExpireCache(16),
		versionsCache:     utilcache.NewLRUExpireCache(16),
		instructionsCache: utilcache.NewLRUExpireCache(16),
		skillsCache:       utilcache.NewLRUExpireCache(16),
		turnSigner:        signer,
	}
	_, lines := d.instructions(context.Background(), cluster, true, func(context.Context) (string, error) { return "tok", nil }, agentSA)
	if len(lines) != 1 || !strings.Contains(lines[0], "Use worksuite.") {
		t.Fatalf("instructions = %v, want to contain Use worksuite.", lines)
	}
	srcs, err := d.skillSources(context.Background(), cluster, "tok", agentSA, nil)
	if err != nil || len(srcs) != 1 {
		t.Fatalf("skillSources = %d, err=%v", len(srcs), err)
	}
	mu.Lock()
	n := len(gotAssertions)
	mu.Unlock()
	if n < 2 {
		t.Fatalf("expected autonomous assertions on both instructions and skills calls, got %d", n)
	}
	// Missing agentSA fails closed when turnSigner is configured.
	if _, lines := d.instructions(context.Background(), cluster, true, func(context.Context) (string, error) { return "tok", nil }, ""); len(lines) != 0 {
		t.Fatalf("expected empty instructions when agentSA missing, got %v", lines)
	}
	if srcs, err := d.skillSources(context.Background(), cluster, "tok", "", nil); err != nil || len(srcs) != 0 {
		t.Fatalf("expected empty skillSources when agentSA missing, got %v %v", srcs, err)
	}
}

type staticKeySource struct{ keys turnauth.KeySet }

func (s staticKeySource) Keys(context.Context) (turnauth.KeySet, error) { return s.keys, nil }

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
