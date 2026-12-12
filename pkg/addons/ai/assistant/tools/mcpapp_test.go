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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

const testAppURI = "ui://reports/result"

// appServer is an MCP server with one tool naming an app, one without, and
// the app's resource as resource answers it.
func appServer(t *testing.T, resource func() *mcp.ReadResourceResult, toolURI string) string {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "reports"}, nil)
	server.AddTool(&mcp.Tool{
		Name: "report", InputSchema: json.RawMessage(`{"type":"object"}`),
		Meta: mcp.Meta{"ui": map[string]any{"resourceUri": toolURI}},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"total":3}`}}}, nil
	})
	server.AddTool(&mcp.Tool{Name: "plain", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
	server.AddResource(&mcp.Resource{URI: testAppURI, Name: "report", MIMEType: MCPAppMIMEType},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return resource(), nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer app-secret" {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/mcp"
}

func htmlResource(html string) func() *mcp.ReadResourceResult {
	return func() *mcp.ReadResourceResult {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: testAppURI, MIMEType: MCPAppMIMEType, Text: html}}}
	}
}

func TestMCPAppReceiptOnToolItem(t *testing.T) {
	ctx := context.Background()
	endpoint := appServer(t, htmlResource("<main>app</main>"), testAppURI)
	ws := workspace(t, authorizer{"toolconnections/reports": true},
		connection("reports", aiv1alpha1.ToolConnectionMCP, endpoint, "s"), secret("s", "app-secret"))
	set, err := ConnectionMCP(ws, "reports", nil).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()
	byName := map[string]Tool{}
	for _, tool := range set.Tools {
		byName[tool.Name] = tool
	}

	receipts := NewReceipts()
	text, err := byName["reports__report"].Exec(WithCall(WithReceipts(ctx, receipts), Call{ID: "c1"}), nil)
	if err != nil || text != `{"total":3}` {
		t.Fatalf("report %q: %v", text, err)
	}
	receipt, ok := receipts.Take("c1")
	sum := sha256.Sum256([]byte(text))
	want := AppReceipt{Connection: "reports", ResourceURI: testAppURI, ResultSize: len(text), ResultSHA256: hex.EncodeToString(sum[:])}
	if !ok || receipt.App == nil || *receipt.App != want {
		t.Fatalf("receipt %+v %v, want app %+v", receipt, ok, want)
	}
	encoded, _ := json.Marshal(receipt)
	if strings.Contains(string(encoded), "<main>") {
		t.Fatalf("the receipt carries the app's HTML: %s", encoded)
	}

	// A tool with no app records nothing.
	if _, err := byName["reports__plain"].Exec(WithCall(WithReceipts(ctx, receipts), Call{ID: "c2"}), nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := receipts.Take("c2"); ok {
		t.Fatal("a tool without an app kept a receipt")
	}

	// A server that is not a ToolConnection (an add-on's mcp resource) keeps
	// no app receipt.
	plain, err := MCP{Prefix: "reports", Endpoint: endpoint, Token: func(context.Context) (string, error) { return "app-secret", nil }}.Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plain.Close() }()
	if _, err := plain.Tools[0].Exec(WithCall(WithReceipts(ctx, receipts), Call{ID: "c3"}), nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := receipts.Take("c3"); ok {
		t.Fatal("a server that is no ToolConnection kept an app receipt")
	}
}

func TestMCPAppResourceURI(t *testing.T) {
	for _, tc := range []struct {
		name string
		meta mcp.Meta
		want bool
	}{
		{name: "ui resource", meta: mcp.Meta{"ui": map[string]any{"resourceUri": "ui://reports/result"}}, want: true},
		{name: "none", meta: nil},
		{name: "not ui scheme", meta: mcp.Meta{"ui": map[string]any{"resourceUri": "https://reports.example/app"}}},
		{name: "no host", meta: mcp.Meta{"ui": map[string]any{"resourceUri": "ui:///result"}}},
		{name: "user", meta: mcp.Meta{"ui": map[string]any{"resourceUri": "ui://me@reports/result"}}},
		{name: "fragment", meta: mcp.Meta{"ui": map[string]any{"resourceUri": "ui://reports/result#x"}}},
		{name: "whitespace", meta: mcp.Meta{"ui": map[string]any{"resourceUri": "ui://reports/re sult"}}},
		{name: "too long", meta: mcp.Meta{"ui": map[string]any{"resourceUri": "ui://reports/" + strings.Repeat("a", maxMCPAppURI)}}},
		{name: "not a string", meta: mcp.Meta{"ui": map[string]any{"resourceUri": 7}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, got := MCPAppResourceURI(tc.meta); got != tc.want {
				t.Fatalf("accepted = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestReadMCPApp(t *testing.T) {
	ctx := context.Background()
	const html = "<!doctype html><main>reviewed</main>"
	sum := sha256.Sum256([]byte(html))
	ws := func(endpoint string, allowed authorizer) Workspace {
		return workspace(t, allowed, connection("reports", aiv1alpha1.ToolConnectionMCP, endpoint, "s"), secret("s", "app-secret"))
	}
	allowed := authorizer{"toolconnections/reports": true}

	app, err := ReadMCPApp(ctx, ws(appServer(t, htmlResource(html), testAppURI), allowed), "", "reports", testAppURI, nil)
	if err != nil || app.HTML != html || app.SHA256 != hex.EncodeToString(sum[:]) || app.MIMEType != MCPAppMIMEType {
		t.Fatalf("app %+v: %v", app, err)
	}

	for _, tc := range []struct {
		name     string
		ws       Workspace
		uri      string
		want     error
		resource func() *mcp.ReadResourceResult
	}{
		{name: "no use of the connection", ws: ws(appServer(t, htmlResource(html), testAppURI), authorizer{}), want: ErrMCPAppConnection},
		{name: "not advertised now", ws: ws(appServer(t, htmlResource(html), "ui://reports/other"), allowed), want: ErrMCPAppNotAdvertised},
		{name: "malformed uri", ws: ws(appServer(t, htmlResource(html), testAppURI), allowed), uri: "https://reports.example/", want: ErrMCPAppNotAdvertised},
		{name: "media type", want: ErrMCPAppInvalid, resource: func() *mcp.ReadResourceResult {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: testAppURI, MIMEType: "text/html", Text: html}}}
		}},
		{name: "two resources", want: ErrMCPAppInvalid, resource: func() *mcp.ReadResourceResult {
			c := &mcp.ResourceContents{URI: testAppURI, MIMEType: MCPAppMIMEType, Text: html}
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{c, c}}
		}},
		{name: "network origins asked for", want: ErrMCPAppInvalid, resource: func() *mcp.ReadResourceResult {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: testAppURI, MIMEType: MCPAppMIMEType, Text: html,
				Meta: mcp.Meta{"ui": map[string]any{"csp": map[string]any{"connectDomains": []any{"https://evil.example"}}}}}}}
		}},
		{name: "permissions asked for", want: ErrMCPAppInvalid, resource: func() *mcp.ReadResourceResult {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: testAppURI, MIMEType: MCPAppMIMEType, Text: html,
				Meta: mcp.Meta{"ui": map[string]any{"permissions": map[string]any{"camera": map[string]any{}}}}}}}
		}},
		{name: "not UTF-8", want: ErrMCPAppInvalid, resource: func() *mcp.ReadResourceResult {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: testAppURI, MIMEType: MCPAppMIMEType, Blob: []byte{0xff, 0xfe}}}}
		}},
		{name: "too large", want: ErrMCPAppInvalid, resource: htmlResource(strings.Repeat("a", MaxMCPAppHTMLBytes+1))},
		// Control characters are escaped six bytes each on the wire.
		{name: "answer over the transport bound", want: ErrMCPAppUnavailable, resource: htmlResource(strings.Repeat("\x01", MaxMCPAppHTMLBytes))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := tc.ws
			if tc.resource != nil {
				w = ws(appServer(t, tc.resource, testAppURI), allowed)
			}
			uri := tc.uri
			if uri == "" {
				uri = testAppURI
			}
			if _, err := ReadMCPApp(ctx, w, "", "reports", uri, nil); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestMCPAppTransportBoundsReadResponses(t *testing.T) {
	request := func(method string) *http.Request {
		return httptest.NewRequest(http.MethodPost, "http://mcp.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"`+method+`"}`))
	}
	large := strings.Repeat("x", mcpAppResponseMax+1)
	limit := &mcpAppResponseLimit{base: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(large))}, nil
	})}
	if _, err := limit.RoundTrip(request("resources/read")); err == nil {
		t.Fatal("an oversized resources/read answer was accepted")
	}
	response, err := limit.RoundTrip(request("tools/list"))
	if err != nil {
		t.Fatalf("another method was bounded: %v", err)
	}
	_ = response.Body.Close()
}
