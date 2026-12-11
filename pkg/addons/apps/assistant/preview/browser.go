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

package preview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/rest"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// The Studio's browser is an infrastructure Instance (apps-browser) running
// the Playwright MCP server with --isolated, so every MCP session is a
// browser context of its own. Its proxy verb's upstream is the MCP endpoint,
// so the add-on speaks streamable HTTP MCP to
// instances/apps-browser/proxy on its client config for the workspace, as
// itself; the browser has no URL or credential of its own.

// Playwright MCP tools the server-owned flows use.
const (
	toolNavigate   = "browser_navigate"
	toolSnapshot   = "browser_snapshot"
	toolConsole    = "browser_console_messages"
	toolScreenshot = "browser_take_screenshot"
	toolTabs       = "browser_tabs"
)

// errBrowserUnavailable is a browser that could not be reached.
var errBrowserUnavailable = errors.New("no shared browser is ready in this workspace")

// endpoint is the proxy verb on the Studio's browser Instance.
func endpoint(config *rest.Config) string {
	return strings.TrimSuffix(config.Host, "/") + "/apis/infrastructure.railgrid.ai/v1alpha1/instances/" +
		url.PathEscape(appsv1alpha1.BrowserInstanceName) + "/proxy"
}

// session is one Playwright MCP session: one isolated browser context.
type session struct {
	mcp *mcp.ClientSession
}

// connect opens a session on the workspace's browser.
func connect(ctx context.Context, config *rest.Config) (*session, error) {
	if config == nil {
		return nil, errors.New("preview browser: no client config")
	}
	httpClient, err := rest.HTTPClientFor(config)
	if err != nil {
		return nil, fmt.Errorf("preview browser: %w", err)
	}
	// Disable the SDK's default "roots" capability: when roots is advertised,
	// Playwright MCP attempts a roots/list server->client call on the first tool
	// invocation, which stalls indefinitely when DisableStandaloneSSE is set.
	client := mcp.NewClient(&mcp.Implementation{Name: "railgrid-apps", Version: "v1"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{},
	})
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint(config), HTTPClient: httpClient, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errBrowserUnavailable, err)
	}
	return &session{mcp: cs}, nil
}

func (s *session) close() {
	if s != nil && s.mcp != nil {
		_ = s.mcp.Close()
	}
}

// listTools is the browser's tool catalog.
func (s *session) listTools(ctx context.Context) ([]*mcp.Tool, error) {
	var out []*mcp.Tool
	params := &mcp.ListToolsParams{}
	// The catalog is one page; an unbounded cursor is refused.
	for page := 0; page < 8; page++ {
		listed, err := s.mcp.ListTools(ctx, params)
		if err != nil {
			return nil, err
		}
		out = append(out, listed.Tools...)
		if listed.NextCursor == "" {
			return out, nil
		}
		params = &mcp.ListToolsParams{Cursor: listed.NextCursor}
	}
	return nil, errors.New("preview browser tools/list exceeded the catalog page limit")
}

// content is a tool result flattened: its text, its first image, and the
// receipt the model may see (the result without image bytes).
type content struct {
	text      string
	image     []byte
	imageMIME string
	isError   bool
	// receipt is the native result as JSON, image blocks left out.
	receipt map[string]any
}

// call invokes one tool. A tool that reports isError is a result, not an
// error, so the caller can classify it.
func (s *session) call(ctx context.Context, name string, args map[string]any) (content, error) {
	if args == nil {
		args = map[string]any{}
	}
	result, err := s.mcp.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return content{}, err
	}
	out := content{isError: result.IsError, receipt: map[string]any{}}
	var texts []string
	var blocks []any
	for _, block := range result.Content {
		switch b := block.(type) {
		case *mcp.TextContent:
			texts = append(texts, b.Text)
			blocks = append(blocks, map[string]any{"type": "text", "text": b.Text})
		case *mcp.ImageContent:
			if out.image == nil {
				out.image, out.imageMIME = b.Data, b.MIMEType
			}
		}
	}
	out.text = strings.Join(texts, "\n")
	out.receipt["content"] = blocks
	if result.IsError {
		out.receipt["isError"] = true
	}
	if result.StructuredContent != nil {
		out.receipt["structuredContent"] = result.StructuredContent
	}
	return out, nil
}

// receiptJSON encodes a receipt.
func receiptJSON(receipt map[string]any) string {
	raw, err := json.Marshal(receipt)
	if err != nil {
		return `{"status":"unavailable","summary":"the browser result could not be encoded"}`
	}
	return string(raw)
}

// locks serializes the server-owned flows (inspection, interaction, a
// thumbnail) on one workspace's browser, so its single Chromium is not
// asked for two navigations at once. Native sessions are isolated contexts
// and take only their own lock.
var locks sync.Map // endpoint -> chan struct{}

func lock(ctx context.Context, config *rest.Config) (func(), error) {
	actual, _ := locks.LoadOrStore(endpoint(config), make(chan struct{}, 1))
	gate := actual.(chan struct{})
	select {
	case gate <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-gate }) }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}
