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
	"image"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

type fakeRegionBrowser struct {
	mu          sync.Mutex
	calls       []string
	evalResult  string
	failHandoff bool
	failNavText string
	width       int
	height      int
}

func newFakeRegionBrowser(t *testing.T, imgWidth, imgHeight int) (*fakeRegionBrowser, *rest.Config) {
	t.Helper()
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, imgWidth, imgHeight)))
	img := buf.Bytes()
	fb := &fakeRegionBrowser{width: imgWidth, height: imgHeight}

	mux := http.NewServeMux()
	mux.Handle("/apis/infrastructure.railgrid.ai/v1alpha1/instances/apps-browser/proxy", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: "fake-playwright"}, nil)
		s.AddTool(&mcp.Tool{Name: toolResize, InputSchema: json.RawMessage(`{"type":"object"}`)},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				fb.mu.Lock()
				fb.calls = append(fb.calls, toolResize+" "+string(req.Params.Arguments))
				fb.mu.Unlock()
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Resized"}}}, nil
			})
		s.AddTool(&mcp.Tool{Name: toolNavigate, InputSchema: json.RawMessage(`{"type":"object"}`)},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				var args map[string]any
				_ = json.Unmarshal(req.Params.Arguments, &args)
				u, _ := args["url"].(string)
				fb.mu.Lock()
				fb.calls = append(fb.calls, toolNavigate+" "+u)
				fail := fb.failHandoff && strings.Contains(u, "handoff")
				failNavText := fb.failNavText
				fb.mu.Unlock()
				if fail {
					return &mcp.CallToolResult{
						IsError: true,
						Content: []mcp.Content{&mcp.TextContent{Text: "Error: navigation failed at " + u}},
					}, nil
				}
				if failNavText != "" {
					return &mcp.CallToolResult{
						IsError: true,
						Content: []mcp.Content{&mcp.TextContent{Text: failNavText}},
					}, nil
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Navigated"}}}, nil
			})
		s.AddTool(&mcp.Tool{Name: toolEvaluate, InputSchema: json.RawMessage(`{"type":"object"}`)},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				fb.mu.Lock()
				fb.calls = append(fb.calls, toolEvaluate+" "+string(req.Params.Arguments))
				res := fb.evalResult
				fb.mu.Unlock()
				if res == "" {
					res = "### Result\nnull"
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: res}}}, nil
			})
		s.AddTool(&mcp.Tool{Name: toolScreenshot, InputSchema: json.RawMessage(`{"type":"object"}`), Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
			func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				fb.mu.Lock()
				fb.calls = append(fb.calls, toolScreenshot)
				fb.mu.Unlock()
				return &mcp.CallToolResult{Content: []mcp.Content{
					&mcp.TextContent{Text: "Took a screenshot"},
					&mcp.ImageContent{Data: img, MIMEType: "image/png"},
				}}, nil
			})
		return s
	}, nil))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return fb, &rest.Config{Host: srv.URL}
}

func TestCaptureRegionPublicAndPrivate(t *testing.T) {
	fb, config := newFakeRegionBrowser(t, 400, 300)
	fb.evalResult = `### Result
"{\"x\":100,\"y\":80,\"width\":80,\"height\":40}"`
	p := &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "demo"}}
	call := verbs.Call{Workspace: verbs.Workspace{Config: config}}

	o := RegionOptions{
		Preview: func(context.Context, verbs.Call, *appsv1alpha1.Project) (Target, error) {
			return Target{Ready: true, PreviewURL: previewOrigin}, nil
		},
	}
	shot, err := CaptureRegion(context.Background(), call, p, o, Region{
		Path:            "/next",
		ViewportWidth:   400,
		ViewportHeight:  300,
		Locator:         "#add",
		LocatorStrategy: "css",
		Rect:            Rect{X: 10, Y: 10, Width: 20, Height: 20},
	})
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(shot))
	if err != nil {
		t.Fatal(err)
	}
	// Located rect is 80x40 with 24px padding on all sides at 1x scale.
	if b := img.Bounds(); b.Dx() != 80+2*regionPadding || b.Dy() != 40+2*regionPadding {
		t.Errorf("crop bounds = %v, want %dx%d", b, 80+2*regionPadding, 40+2*regionPadding)
	}
	fb.mu.Lock()
	calls := slices.Clone(fb.calls)
	fb.mu.Unlock()
	if !slices.ContainsFunc(calls, func(c string) bool {
		return strings.HasPrefix(c, toolNavigate+" "+previewOrigin+"/next")
	}) {
		t.Errorf("missing navigate to /next in %v", calls)
	}
	if !slices.ContainsFunc(calls, func(c string) bool {
		return strings.HasPrefix(c, toolEvaluate) && strings.Contains(c, "#add")
	}) {
		t.Errorf("element was not located via evaluate in %v", calls)
	}

	// Private preview signs in via Handoff before navigating.
	var handedOff bool
	o.Preview = func(context.Context, verbs.Call, *appsv1alpha1.Project) (Target, error) {
		return Target{Ready: true, PreviewURL: previewOrigin, Private: true}, nil
	}
	o.Handoff = func(context.Context, verbs.Call, *appsv1alpha1.Project, string) (string, error) {
		handedOff = true
		return "https://hub.example/services/authentication/apps/handoff?state=topsecret&code=secretcode", nil
	}
	if _, err := CaptureRegion(context.Background(), call, p, o, Region{
		Path: "/", ViewportWidth: 400, ViewportHeight: 300, Rect: Rect{X: 10, Y: 10, Width: 20, Height: 20},
	}); err != nil {
		t.Fatal(err)
	}
	if !handedOff {
		t.Error("expected private preview handoff to be called")
	}

	// Failed handoff redacts auth query secrets from the returned error.
	fb.mu.Lock()
	fb.failHandoff = true
	fb.mu.Unlock()
	_, err = CaptureRegion(context.Background(), call, p, o, Region{
		Path: "/", ViewportWidth: 400, ViewportHeight: 300, Rect: Rect{X: 10, Y: 10, Width: 20, Height: 20},
	})
	if err == nil || strings.Contains(err.Error(), "topsecret") || strings.Contains(err.Error(), "secretcode") {
		t.Fatalf("expected redacted handoff error, got %v", err)
	}
	if !strings.Contains(err.Error(), "state=[redacted]") || !strings.Contains(err.Error(), "code=[redacted]") {
		t.Fatalf("expected [redacted] markers in %v", err)
	}
}

func TestRegionTargetURL(t *testing.T) {
	if got, err := regionTargetURL(previewOrigin, "/todos/new"); err != nil || got != previewOrigin+"/todos/new" {
		t.Errorf("valid path: got %q err %v", got, err)
	}
	if got, err := regionTargetURL(previewOrigin, ""); err != nil || got != previewOrigin+"/" {
		t.Errorf("empty path: got %q err %v", got, err)
	}
	for _, bad := range []string{"//evil.example/", "/a/../b", "/a?q=1", "/a#frag", "https://evil.example/", `a\b`, "relative"} {
		if _, err := regionTargetURL(previewOrigin, bad); err == nil {
			t.Errorf("expected error for invalid path %q", bad)
		}
	}
}

func TestCropPNG(t *testing.T) {
	var src bytes.Buffer
	// A 2x screenshot of a 400x300 viewport.
	if err := png.Encode(&src, image.NewRGBA(image.Rect(0, 0, 800, 600))); err != nil {
		t.Fatal(err)
	}
	out, err := cropPNG(src.Bytes(), 400, Rect{X: 100, Y: 100, Width: 50, Height: 10})
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(out))
	if b := img.Bounds(); b.Dx() != (50+2*regionPadding)*2 || b.Dy() != (10+2*regionPadding)*2 {
		t.Errorf("crop bounds = %v, want %dx%d", b, (50+2*regionPadding)*2, (10+2*regionPadding)*2)
	}
	if _, err := cropPNG(src.Bytes(), 400, Rect{X: 5000, Y: 5000, Width: 1, Height: 1}); err == nil {
		t.Error("expected error for rectangle off the page")
	}
	if _, err := cropPNG(src.Bytes(), 400, Rect{X: math.NaN(), Y: 0, Width: 10, Height: 10}); err == nil {
		t.Error("expected error for NaN rect")
	}
	if _, err := cropPNG(src.Bytes(), 400, Rect{X: 10, Y: 10, Width: 0, Height: 10}); err == nil {
		t.Error("expected error for empty rect")
	}
}

func TestParseRect(t *testing.T) {
	for in, ok := range map[string]bool{
		"### Result\n\"{\\\"x\\\":1,\\\"y\\\":2,\\\"width\\\":3,\\\"height\\\":4}\"": true,
		`{"x":1,"y":2,"width":3,"height":4}`:                                         true,
		`{"x":1,"y":2,"width":0,"height":4}`:                                         false,
		"### Result\nnull":                                                           false,
	} {
		if _, got := parseRect(in); got != ok {
			t.Errorf("parseRect(%q) = %v, want %v", in, got, ok)
		}
	}
}
