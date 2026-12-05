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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/rest"
)

const previewOrigin = "https://demo.preview.example"

// page is one page of the fake preview.
type page struct {
	title   string
	tree    string
	console string
	// links maps a ref to where clicking it goes.
	links map[string]string
}

// fakeBrowser speaks Playwright MCP's contract behind the proxy verb's
// path: every MCP session is a context of its own, as --isolated makes it.
type fakeBrowser struct {
	t     *testing.T
	pages map[string]page

	mu    sync.Mutex
	calls []string
	// sessions counts contexts opened.
	sessions int
}

func newFakeBrowser(t *testing.T) (*fakeBrowser, *rest.Config) {
	t.Helper()
	f := &fakeBrowser{t: t, pages: map[string]page{
		"/": {title: "Todo", tree: "- heading \"Todos\" [level=1]\n- button \"Add todo\" [ref=e2]\n- textbox \"New todo\" [ref=e3]\n- link \"Next\" [ref=e4]\n- link \"Away\" [ref=e5]", console: "[ERROR] boom\n[LOG] ready",
			links: map[string]string{"e4": previewOrigin + "/next", "e5": "https://evil.example/"}},
		"/next": {title: "Next", tree: "- heading \"Next page\" [level=1]"},
	}}
	mux := http.NewServeMux()
	mux.Handle("/apis/infrastructure.railgrid.ai/v1alpha1/instances/apps-browser/proxy", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return f.server()
	}, nil))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, &rest.Config{Host: srv.URL}
}

func (f *fakeBrowser) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeBrowser) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeBrowser) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func failure(s string) *mcp.CallToolResult {
	r := text(s)
	r.IsError = true
	return r
}

func pngBytes() []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 32, 18)))
	return b.Bytes()
}

// server is one session: its own current page.
func (f *fakeBrowser) server() *mcp.Server {
	f.mu.Lock()
	f.sessions++
	f.mu.Unlock()
	current := "about:blank"
	var mu sync.Mutex
	snapshot := func() string {
		u, _ := url.Parse(current)
		p, ok := f.pages[u.Path]
		if !ok || !strings.HasPrefix(current, previewOrigin) {
			p = page{title: "Elsewhere", tree: "- heading \"Elsewhere\""}
		}
		return fmt.Sprintf("### Page state\n- Page URL: %s\n- Page Title: %s\n- Page Snapshot:\n```yaml\n%s\n```", current, p.title, p.tree)
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "fake-playwright"}, nil)
	add := func(name string, readOnly bool, h func(args map[string]any) *mcp.CallToolResult) {
		s.AddTool(&mcp.Tool{Name: name, Description: "fake " + name, InputSchema: json.RawMessage(`{"type":"object"}`), Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly}},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				var args map[string]any
				_ = json.Unmarshal(req.Params.Arguments, &args)
				mu.Lock()
				defer mu.Unlock()
				f.record(name + " " + string(req.Params.Arguments))
				return h(args), nil
			})
	}
	add(toolNavigate, false, func(args map[string]any) *mcp.CallToolResult {
		target, _ := args["url"].(string)
		u, err := url.Parse(target)
		if err != nil || strings.Contains(u.Path, "broken") {
			return failure("### Error\nError: net::ERR_CONNECTION_REFUSED at " + target)
		}
		if strings.HasPrefix(u.Path, "/auth/apps/preview-handoff") {
			current = previewOrigin + "/__railgrid/auth/callback?code=secret&state=secret"
			return text("### Result\nSigned in")
		}
		current = target
		return text(snapshot())
	})
	add(toolSnapshot, true, func(map[string]any) *mcp.CallToolResult { return text(snapshot()) })
	add(toolConsole, true, func(map[string]any) *mcp.CallToolResult {
		u, _ := url.Parse(current)
		return text(f.pages[u.Path].console)
	})
	add(toolTabs, true, func(map[string]any) *mcp.CallToolResult {
		return text(fmt.Sprintf("### Open tabs\n- 0: (current) [Tab](%s)", current))
	})
	add(toolScreenshot, true, func(map[string]any) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Took a screenshot"}, &mcp.ImageContent{Data: pngBytes(), MIMEType: "image/png"}}}
	})
	add("browser_click", false, func(args map[string]any) *mcp.CallToolResult {
		ref := strings.TrimPrefix(fmt.Sprint(args["target"]), "aria-ref=")
		u, _ := url.Parse(current)
		if to, ok := f.pages[u.Path].links[ref]; ok {
			current = to
		}
		return text("### Result\nClicked")
	})
	add("browser_type", false, func(map[string]any) *mcp.CallToolResult { return text("Typed") })
	add("browser_press_key", false, func(map[string]any) *mcp.CallToolResult { return text("Pressed") })
	add("browser_hover", false, func(map[string]any) *mcp.CallToolResult { return text("Hovered") })
	add("browser_evaluate", false, func(map[string]any) *mcp.CallToolResult { return text("evaluated") })
	return s
}
