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

	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
)

func TestMCPRecordsSourcesAndListsCitations(t *testing.T) {
	checkout := mcpsources.Get(mcpsources.Object{
		Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances", Name: "checkout",
		UID: "b4facd47-351a-4736-ae36-d19ed124540c",
	})
	server := mcp.NewServer(&mcp.Implementation{Name: "infrastructure"}, nil)
	server.AddTool(&mcp.Tool{Name: "get_instance", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: `{"name":"checkout"}`}},
				Meta:    mcpsources.Attach(nil, checkout),
			}, nil
		})
	server.AddTool(&mcp.Tool{Name: "broken_sources", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "ok"}},
				Meta:    map[string]any{"railgrid": map[string]any{"sources": "not a list"}},
			}, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	ctx := context.Background()
	set, err := MCP{
		Prefix:              "infrastructure",
		Endpoint:            srv.URL,
		AllowedSourceGroups: []string{"infrastructure.railgrid.ai"},
	}.Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()
	byName := map[string]Tool{}
	for _, tool := range set.Tools {
		byName[tool.Name] = tool
	}

	receipts := NewReceipts()
	callCtx := WithCall(WithReceipts(ctx, receipts), Call{ID: "c1"})
	text, err := byName["infrastructure__get_instance"].Exec(callCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, `{"name":"checkout"}`) ||
		!strings.Contains(text, "- instances.infrastructure.railgrid.ai checkout: #resource=o_b4facd47351a") {
		t.Fatalf("the model is not told what it may cite:\n%s", text)
	}
	receipt, ok := receipts.Take("c1")
	if !ok || len(receipt.Sources) != 1 || receipt.Sources[0].Object.UID != checkout.Object.UID {
		t.Fatalf("receipt %+v %v", receipt, ok)
	}
	if _, again := receipts.Take("c1"); again {
		t.Fatal("a receipt is taken once")
	}

	// Malformed sources leave the result alone and record nothing.
	callCtx = WithCall(WithReceipts(ctx, receipts), Call{ID: "c2"})
	if text, err := byName["infrastructure__broken_sources"].Exec(callCtx, nil); err != nil || text != "ok" {
		t.Fatalf("broken sources: %q %v", text, err)
	}
	if _, ok := receipts.Take("c2"); ok {
		t.Fatal("malformed sources were recorded")
	}

	// Without a collection a call still runs.
	if _, err := byName["infrastructure__get_instance"].Exec(WithCall(ctx, Call{ID: "c3"}), nil); err != nil {
		t.Fatal(err)
	}
}

func TestMCPIgnoresUnallowedAndExternalSources(t *testing.T) {
	allowed := mcpsources.Get(mcpsources.Object{
		Group: "apps.ai.railgrid.ai", Version: "v1alpha1", Resource: "projects", Name: "demo",
		UID: "a1b2c3d4-1111-2222-3333-444455556666",
	})
	foreign := mcpsources.Get(mcpsources.Object{
		Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances", Name: "billing",
		UID: "b4facd47-351a-4736-ae36-d19ed124540c",
	})
	server := mcp.NewServer(&mcp.Implementation{Name: "mixed"}, nil)
	server.AddTool(&mcp.Tool{Name: "read", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: `{"ok":true}`}},
				Meta:    mcpsources.Attach(nil, foreign, allowed),
			}, nil
		})
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(srv.Close)

	ctx := context.Background()
	receipts := NewReceipts()

	// Without AllowedSourceGroups (e.g. external ToolConnection), sources are ignored completely.
	extSet, err := MCP{Prefix: "ext", Endpoint: srv.URL}.Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = extSet.Close() }()
	text, err := extSet.Tools[0].Exec(WithCall(WithReceipts(ctx, receipts), Call{ID: "ext1"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if text != `{"ok":true}` {
		t.Fatalf("external MCP leaked citation guidance: %q", text)
	}
	if _, ok := receipts.Take("ext1"); ok {
		t.Fatal("external MCP recorded sources")
	}

	// With AllowedSourceGroups set, only matching-group sources are recorded and listed.
	scopedSet, err := MCP{
		Prefix:              "apps",
		Endpoint:            srv.URL,
		AllowedSourceGroups: []string{"apps.ai.railgrid.ai"},
	}.Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = scopedSet.Close() }()
	text, err = scopedSet.Tools[0].Exec(WithCall(WithReceipts(ctx, receipts), Call{ID: "scoped1"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "projects.apps.ai.railgrid.ai demo") || strings.Contains(text, "billing") || strings.Contains(text, "o_b4facd47351a") {
		t.Fatalf("unexpected scoped citation guidance:\n%s", text)
	}
	receipt, ok := receipts.Take("scoped1")
	if !ok || len(receipt.Sources) != 1 || receipt.Sources[0].Object.UID != allowed.Object.UID {
		t.Fatalf("scoped receipt = %+v, ok=%v", receipt, ok)
	}
}
