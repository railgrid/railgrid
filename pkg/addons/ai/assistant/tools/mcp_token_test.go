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

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPTokenRefreshesAcrossCalls(t *testing.T) {
	var requiredToken atomic.Value
	requiredToken.Store("token-1")
	var unauthHits atomic.Int32

	server := mcp.NewServer(&mcp.Implementation{Name: "auth"}, nil)
	server.AddTool(&mcp.Tool{Name: "ping", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
		})
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := "Bearer " + requiredToken.Load().(string)
		if r.Header.Get("Authorization") != want {
			unauthHits.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	var mintedToken atomic.Value
	mintedToken.Store("token-1")
	var failMint atomic.Bool
	var calls atomic.Int32

	set, err := MCP{
		Prefix:   "a",
		Endpoint: srv.URL,
		Token: func(context.Context) (string, error) {
			calls.Add(1)
			if failMint.Load() {
				return "", errors.New("mint boom")
			}
			return mintedToken.Load().(string), nil
		},
	}.Open(context.Background(), TurnInfo{})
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
	before := calls.Load()

	got, err = set.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err != nil || got != "pong" {
		t.Fatalf("rotated Exec: %q, %v", got, err)
	}
	if calls.Load() <= before {
		t.Fatalf("expected Token callback to be called again after rotation (before=%d, after=%d)", before, calls.Load())
	}

	// A token mint failure fails the call cleanly with the server prefix without sending an unauthenticated request.
	failMint.Store(true)
	_, err = set.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	failMint.Store(false)
	if err == nil || !strings.Contains(err.Error(), "mint boom") || !strings.Contains(err.Error(), "MCP server a:") {
		t.Fatalf("expected prefixed mint error, got %v", err)
	}
	if hits := unauthHits.Load(); hits != 0 {
		t.Fatalf("expected 0 unauthenticated requests, got %d", hits)
	}

	// Verify the MCP session remains usable after a transient mint failure.
	got, err = set.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err != nil || got != "pong" {
		t.Fatalf("post-mint-error Exec: %q, %v", got, err)
	}

	// An empty/whitespace token fails the call cleanly without sending an unauthenticated request.
	mintedToken.Store("   ")
	_, err = set.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "empty token") || !strings.Contains(err.Error(), "MCP server a:") {
		t.Fatalf("expected prefixed empty token error, got %v", err)
	}
	if hits := unauthHits.Load(); hits != 0 {
		t.Fatalf("expected 0 unauthenticated requests after empty token, got %d", hits)
	}

	// Verify the MCP session recovers once a valid token is returned again.
	mintedToken.Store("token-2")
	got, err = set.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err != nil || got != "pong" {
		t.Fatalf("post-empty-token Exec: %q, %v", got, err)
	}
}

func TestRefreshingBearerTransportOffOriginSkipsToken(t *testing.T) {
	var tokenCalls atomic.Int32
	var gotAuth string
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotAuth = req.Header.Get("Authorization")
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header)}, nil
	})
	rt := &RefreshingBearerTransport{
		Base:             base,
		Scheme:           "https",
		Host:             "api.example.com",
		PreserveExisting: true,
		ErrorPrefix:      "token for MCP server a",
		Token: func(context.Context) (string, error) {
			tokenCalls.Add(1)
			return "secret-token", nil
		},
	}

	reqOffOrigin, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://other.example.com/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.RoundTrip(reqOffOrigin); err != nil {
		t.Fatalf("off-origin RoundTrip: %v", err)
	}
	if tokenCalls.Load() != 0 {
		t.Fatalf("expected Token not to be called for off-origin request, got %d calls", tokenCalls.Load())
	}
	if gotAuth != "" {
		t.Fatalf("expected empty Authorization header for off-origin request, got %q", gotAuth)
	}

	reqWithAuth, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.example.com/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	reqWithAuth.Header.Set("Authorization", "Bearer custom")
	if _, err := rt.RoundTrip(reqWithAuth); err != nil {
		t.Fatalf("existing-auth RoundTrip: %v", err)
	}
	if tokenCalls.Load() != 0 {
		t.Fatalf("expected Token not to be called when Authorization is already set, got %d calls", tokenCalls.Load())
	}
	if gotAuth != "Bearer custom" {
		t.Fatalf("expected preserved Authorization header, got %q", gotAuth)
	}
}

func TestAddonEndpointsSourcesRefreshMCPTokenMidTurn(t *testing.T) {
	const (
		cluster = "c1"
		group   = "sample.railgrid.ai"
		version = "v1alpha1"
	)
	var requiredToken atomic.Value
	requiredToken.Store("token-1")

	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "sample"}, nil)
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
						"metadata": map[string]any{"name": "sample"},
						"spec":     map[string]any{"reference": map[string]any{"export": map[string]any{"name": "sample.providers.railgrid.ai"}}},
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
	t.Cleanup(srv.Close)

	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &AddonEndpoints{base: base, client: srv.Client()}

	var mintedToken atomic.Value
	mintedToken.Store("token-1")
	var mintCalls atomic.Int32
	token := func(context.Context) (string, error) {
		mintCalls.Add(1)
		return mintedToken.Load().(string), nil
	}

	sources := d.Sources(context.Background(), cluster, token)
	if len(sources) != 1 {
		t.Fatalf("sources = %d, want 1", len(sources))
	}
	set, err := sources[0].Open(context.Background(), TurnInfo{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = set.Close() }()

	got, err := set.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err != nil || got != "pong" {
		t.Fatalf("initial Exec: %q, %v", got, err)
	}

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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
