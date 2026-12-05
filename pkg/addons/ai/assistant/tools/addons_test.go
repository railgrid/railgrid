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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/rest"
)

// fakeKCP serves the owner's workspace c1 to the bearer owner-token: two
// bound add-ons with an mcp resource (one of them the add-on running the
// turn), one without, one not bound yet, and the infrastructure add-on's
// endpoint itself.
func fakeKCP(t *testing.T) string {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "infrastructure"}, nil)
	server.AddTool(&mcp.Tool{Name: "list_templates", InputSchema: json.RawMessage(`{"type":"object"}`), Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "e2e-app"}}}, nil
		})
	endpoint := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	binding := func(name, export, phase string, resources ...string) map[string]any {
		var bound []any
		for _, r := range resources {
			group, resource, _ := strings.Cut(r, "/")
			bound = append(bound, map[string]any{"group": group, "resource": resource})
		}
		return map[string]any{
			"metadata": map[string]any{"name": name},
			"spec":     map[string]any{"reference": map[string]any{"export": map[string]any{"name": export}}},
			"status":   map[string]any{"phase": phase, "boundResources": bound},
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer owner-token" {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/clusters/c1/apis/apis.kcp.io/v1alpha2/apibindings":
			if r.URL.Query().Get("labelSelector") == "" {
				http.Error(w, "unfiltered", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{
				binding("infrastructure", "infrastructure.providers.railgrid.ai", "Bound", "infrastructure.railgrid.ai/instances", "infrastructure.railgrid.ai/mcp"),
				binding("apps", "apps.providers.railgrid.ai", "Bound", "apps.ai.railgrid.ai/projects", "apps.ai.railgrid.ai/mcp"),
				binding("code", "code.providers.railgrid.ai", "Bound", "code.railgrid.ai/repositories"),
				binding("edges", "edges.providers.railgrid.ai", "Binding", "edges.railgrid.ai/mcp"),
			}})
		case "/clusters/c1/apis/infrastructure.railgrid.ai":
			_ = json.NewEncoder(w).Encode(map[string]any{"preferredVersion": map[string]any{"version": "v1alpha1"}})
		case "/clusters/c1/apis/infrastructure.railgrid.ai/v1alpha1/mcp":
			endpoint.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// The add-ons' tools of a workspace are found and called as the owner: only
// bound add-ons with an mcp resource, never the one running the turn.
func TestAddonEndpoints(t *testing.T) {
	ctx := context.Background()
	// The add-on's own kubeconfig addresses its own workspace.
	endpoints, err := NewAddonEndpoints(&rest.Config{Host: fakeKCP(t) + "/clusters/root:addons:apps", BearerToken: "the-addon's"}, "apps.providers.railgrid.ai")
	if err != nil {
		t.Fatal(err)
	}
	sources := endpoints.Sources(ctx, "c1", func(context.Context) (string, error) { return "owner-token", nil })
	if len(sources) != 1 {
		t.Fatalf("%d sources", len(sources))
	}
	set, err := sources[0].Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()
	if len(set.Tools) != 1 || set.Tools[0].Name != "infrastructure__list_templates" {
		t.Fatalf("tools %+v", set.Tools)
	}
	if got, err := set.Tools[0].Exec(ctx, json.RawMessage(`{}`)); err != nil || got != "e2e-app" {
		t.Fatalf("list_templates %q: %v", got, err)
	}

	// A token kcp does not take is a source that says so.
	sources = endpoints.Sources(ctx, "c1", func(context.Context) (string, error) { return "stranger", nil })
	if len(sources) != 1 {
		t.Fatalf("%d sources", len(sources))
	}
	if _, err := sources[0].Open(ctx, TurnInfo{}); err == nil || !strings.Contains(err.Error(), "apibindings") {
		t.Fatalf("a refused listing opened: %v", err)
	}
}

// An add-on's mcp the owner may not use offers no tools and no failure; a
// server that fails otherwise is still a failure the transcript tells.
func TestForbiddenMCPIsNone(t *testing.T) {
	for status, wantErr := range map[int]bool{http.StatusForbidden: false, http.StatusInternalServerError: true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, http.StatusText(status), status)
		}))
		set, err := MCP{Prefix: "edges", Endpoint: srv.URL, ForbiddenIsNone: true}.Open(context.Background(), TurnInfo{})
		srv.Close()
		if (err != nil) != wantErr || len(set.Tools) != 0 {
			t.Errorf("%d: %d tools, %v; want an error: %v", status, len(set.Tools), err, wantErr)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer srv.Close()
	if _, err := (MCP{Prefix: "connection", Endpoint: srv.URL}).Open(context.Background(), TurnInfo{}); err == nil {
		t.Error("a ToolConnection's server refusing is no failure")
	}
}
