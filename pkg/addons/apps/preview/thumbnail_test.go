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
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/backend"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/authentication/appauth"
)

const previewOrigin = "https://demo.preview.example"

type previewSandbox struct {
	target         development.Target
	bound          bool
	desiredAccess  string
	observedAccess string
}

func (s previewSandbox) PreviewOf(context.Context, verbs.Call, *appsv1alpha1.Project) (development.AuthorizePreviewResponse, bool, error) {
	return development.AuthorizePreviewResponse{
		Target:         s.target,
		Ready:          true,
		PreviewURL:     "https://shop-dev.apps.example.test",
		DesiredAccess:  s.desiredAccess,
		ObservedAccess: s.observedAccess,
	}, s.bound, nil
}

func TestPreviewHandoffCallsTheAccessVerb(t *testing.T) {
	var gotPath, gotMethod string
	var gotBody map[string]json.RawMessage
	infra := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"verb":"access","result":{"url":"https://console.example.test/services/authentication/apps/handoff?code=one-use","private":true}}`)
	}))
	defer infra.Close()

	sandbox := previewSandbox{bound: true, target: development.Target{
		ResourceName: "shop-dev", Resource: "instances", APIVersion: "infrastructure.railgrid.ai/v1alpha1",
	}}
	call := verbs.Call{Workspace: verbs.Workspace{Config: &rest.Config{Host: infra.URL + "/clusters/c1"}}}
	got, err := PreviewHandoff(context.Background(), sandbox, call, &appsv1alpha1.Project{})
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://console.example.test/services/authentication/apps/handoff?code=one-use" {
		t.Fatalf("handoff = %q", got)
	}
	if gotMethod != http.MethodPost || gotPath != "/clusters/c1/apis/infrastructure.railgrid.ai/v1alpha1/instances/shop-dev/access" || gotBody["input"] == nil {
		t.Fatalf("infrastructure was asked %s %s with %v", gotMethod, gotPath, gotBody)
	}
}

func TestPreviewHandoffRejectsNonHTTPSURL(t *testing.T) {
	infra := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"verb":"access","result":{"url":"http://insecure.example.test/handoff","private":true}}`)
	}))
	defer infra.Close()

	sandbox := previewSandbox{bound: true, target: development.Target{
		ResourceName: "shop-dev", Resource: "instances", APIVersion: "infrastructure.railgrid.ai/v1alpha1",
	}}
	call := verbs.Call{Workspace: verbs.Workspace{Config: &rest.Config{Host: infra.URL}}}
	if _, err := PreviewHandoff(context.Background(), sandbox, call, &appsv1alpha1.Project{}); err == nil {
		t.Fatal("expected error for non-https handoff URL")
	}
}

func TestPreviewHandoffWithoutAnInstance(t *testing.T) {
	call := verbs.Call{Workspace: verbs.Workspace{Config: &rest.Config{Host: "https://unused.example.test"}}}
	if _, err := PreviewHandoff(context.Background(), previewSandbox{}, call, &appsv1alpha1.Project{}); err == nil {
		t.Fatal("a handoff without a development instance")
	}
	if _, err := PreviewHandoff(context.Background(), nil, call, &appsv1alpha1.Project{}); err == nil {
		t.Fatal("a handoff without a sandbox")
	}
}

func TestPreviewTargetAndThumbnailOptions(t *testing.T) {
	p := &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "cat-club"}}

	if _, err := PreviewTarget(context.Background(), nil, verbs.Call{}, p); err == nil {
		t.Fatal("expected error for nil sandbox")
	}

	unbound, err := PreviewTarget(context.Background(), previewSandbox{bound: false}, verbs.Call{}, p)
	if err != nil {
		t.Fatal(err)
	}
	if unbound.Ready || !strings.Contains(unbound.Message, "no development preview") {
		t.Fatalf("unexpected unbound target: %+v", unbound)
	}

	var gotPath string
	infra := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"verb":"access","result":{"url":"https://console.example.test/handoff?code=1"}}`)
	}))
	defer infra.Close()

	opts := NewThumbnailOptions(previewSandbox{
		bound:          true,
		desiredAccess:  bindings.AccessPublic,
		observedAccess: bindings.AccessPrivate,
		target: development.Target{
			APIVersion:   "infrastructure.railgrid.ai/v1alpha1",
			Resource:     "instances",
			ResourceName: "cat-club-dev",
		},
	}, backend.Backend{})
	call := verbs.Call{Workspace: verbs.Workspace{Config: &rest.Config{Host: infra.URL}}}

	target, err := opts.Preview(context.Background(), call, p)
	if err != nil {
		t.Fatal(err)
	}
	if !target.Ready || target.PreviewURL != "https://shop-dev.apps.example.test" || !target.Private {
		t.Fatalf("unexpected bound target: %+v", target)
	}

	handoffURL, err := opts.Handoff(context.Background(), call, p, "")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/apis/infrastructure.railgrid.ai/v1alpha1/instances/cat-club-dev/access" {
		t.Fatalf("unexpected path: %q", gotPath)
	}
	if handoffURL != "https://console.example.test/handoff?code=1" {
		t.Fatalf("unexpected handoff URL: %q", handoffURL)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type fakeBrowser struct {
	mu          sync.Mutex
	navURLs     []string
	resizes     [][2]int
	failHandoff bool
	failNavText string
}

func newFakeBrowserConfig(t *testing.T) (*fakeBrowser, *rest.Config) {
	t.Helper()
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 32, 18)))
	img := buf.Bytes()
	fb := &fakeBrowser{}

	mux := http.NewServeMux()
	mux.Handle("/apis/infrastructure.railgrid.ai/v1alpha1/instances/apps-browser/proxy", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: "fake-playwright"}, nil)
		s.AddTool(&mcp.Tool{Name: toolResize, InputSchema: json.RawMessage(`{"type":"object"}`)},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				var args struct {
					Width  int `json:"width"`
					Height int `json:"height"`
				}
				_ = json.Unmarshal(req.Params.Arguments, &args)
				fb.mu.Lock()
				fb.resizes = append(fb.resizes, [2]int{args.Width, args.Height})
				fb.mu.Unlock()
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Resized"}}}, nil
			})
		s.AddTool(&mcp.Tool{Name: toolNavigate, InputSchema: json.RawMessage(`{"type":"object"}`)},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				var args map[string]any
				_ = json.Unmarshal(req.Params.Arguments, &args)
				u, _ := args["url"].(string)
				fb.mu.Lock()
				fb.navURLs = append(fb.navURLs, u)
				fail := fb.failHandoff && strings.Contains(u, "fail-handoff")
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
		s.AddTool(&mcp.Tool{Name: toolScreenshot, InputSchema: json.RawMessage(`{"type":"object"}`), Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
			func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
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

func TestCaptureThumbnail(t *testing.T) {
	fb, config := newFakeBrowserConfig(t)
	var initBody []byte
	config = rest.CopyConfig(config)
	config.WrapTransport = func(rt http.RoundTripper) http.RoundTripper {
		return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodPost && req.Body != nil {
				raw, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				req.Body = io.NopCloser(bytes.NewReader(raw))
				if len(initBody) == 0 && strings.Contains(string(raw), `"method":"initialize"`) {
					initBody = raw
				}
			}
			return rt.RoundTrip(req)
		})
	}
	capture := CaptureThumbnail(ThumbnailOptions{
		Preview: func(context.Context, verbs.Call, *appsv1alpha1.Project) (Target, error) {
			return Target{Ready: true, PreviewURL: previewOrigin + "/"}, nil
		},
	})
	call := verbs.Call{Workspace: verbs.Workspace{Config: config}}
	shot, err := capture(context.Background(), call, &appsv1alpha1.Project{}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := png.Decode(bytes.NewReader(shot)); err != nil {
		t.Fatalf("not a PNG: %v", err)
	}
	fb.mu.Lock()
	resizes := append([][2]int(nil), fb.resizes...)
	fb.mu.Unlock()
	if len(resizes) != 1 || resizes[0] != [2]int{thumbnailViewportWidth, thumbnailViewportHeight} {
		t.Fatalf("resizes = %v, want [[%d %d]]", resizes, thumbnailViewportWidth, thumbnailViewportHeight)
	}
	var initReq struct {
		Params struct {
			Capabilities map[string]any `json:"capabilities"`
		} `json:"params"`
	}
	if err := json.Unmarshal(initBody, &initReq); err != nil {
		t.Fatalf("decode initialize request: %v (%s)", err, string(initBody))
	}
	if _, hasRoots := initReq.Params.Capabilities["roots"]; hasRoots {
		t.Fatalf("initialize advertised roots capability (%s); Playwright MCP stalls on roots/list when DisableStandaloneSSE is true", string(initBody))
	}

	down := CaptureThumbnail(ThumbnailOptions{Preview: func(context.Context, verbs.Call, *appsv1alpha1.Project) (Target, error) {
		return Target{Ready: true, PreviewURL: previewOrigin + "/"}, nil
	}})
	if _, err := down(context.Background(), verbs.Call{Workspace: verbs.Workspace{Config: &rest.Config{Host: "http://127.0.0.1:1"}}}, &appsv1alpha1.Project{}, 3); err == nil {
		t.Fatal("capture without a browser succeeded")
	}

	if got := appauth.RedactURLs("go https://hub.example/services/authentication/apps/gate/authorize?state=s&code=c&cluster=x."); got != "go https://hub.example/services/authentication/apps/gate/authorize?state=[redacted]&code=c&cluster=x." {
		t.Errorf("redact = %q", got)
	}
}

func TestCaptureThumbnailNilConfigAndPrivate(t *testing.T) {
	fb, config := newFakeBrowserConfig(t)

	// Nil workspace config must fail cleanly rather than panicking in lock().
	capturePublic := CaptureThumbnail(ThumbnailOptions{
		Preview: func(context.Context, verbs.Call, *appsv1alpha1.Project) (Target, error) {
			return Target{Ready: true, PreviewURL: previewOrigin + "/"}, nil
		},
	})
	if _, err := capturePublic(context.Background(), verbs.Call{}, &appsv1alpha1.Project{}, 1); err == nil {
		t.Fatal("expected error for nil workspace config")
	}

	// Private preview without Handoff must error.
	capturePrivateNoHandoff := CaptureThumbnail(ThumbnailOptions{
		Preview: func(context.Context, verbs.Call, *appsv1alpha1.Project) (Target, error) {
			return Target{Ready: true, PreviewURL: previewOrigin + "/", Private: true}, nil
		},
	})
	if _, err := capturePrivateNoHandoff(context.Background(), verbs.Call{Workspace: verbs.Workspace{Config: config}}, &appsv1alpha1.Project{}, 1); err == nil {
		t.Fatal("expected error for private preview without handoff")
	}

	// Private preview navigates to handoff first, then preview root, and returns PNG.
	handoffURL := "https://console.example.test/auth/apps/preview-handoff?state=s1&code=c1"
	capturePrivate := CaptureThumbnail(ThumbnailOptions{
		Preview: func(context.Context, verbs.Call, *appsv1alpha1.Project) (Target, error) {
			return Target{Ready: true, PreviewURL: previewOrigin + "/subpath", Private: true}, nil
		},
		Handoff: func(context.Context, verbs.Call, *appsv1alpha1.Project, string) (string, error) {
			return handoffURL, nil
		},
	})
	shot, err := capturePrivate(context.Background(), verbs.Call{Workspace: verbs.Workspace{Config: config}}, &appsv1alpha1.Project{}, 1)
	if err != nil {
		t.Fatalf("private CaptureThumbnail: %v", err)
	}
	if _, err := png.Decode(bytes.NewReader(shot)); err != nil {
		t.Fatalf("private shot not PNG: %v", err)
	}
	fb.mu.Lock()
	navs := append([]string(nil), fb.navURLs...)
	fb.mu.Unlock()
	if len(navs) != 2 || navs[0] != handoffURL || navs[1] != previewOrigin+"/" {
		t.Fatalf("navigated URLs = %v, want [%q %q]", navs, handoffURL, previewOrigin+"/")
	}

	// Failed handoff navigation on current and legacy handoff paths redacts state and code in the error.
	fb.mu.Lock()
	fb.failHandoff = true
	fb.mu.Unlock()
	for _, path := range []string{
		"/services/authentication/apps/handoff",
		"/auth/apps/preview-handoff",
	} {
		handoffErrURL := "https://console.example.test" + path + "?fail-handoff=1&state=topsecret&code=secretcode"
		captureFailHandoff := CaptureThumbnail(ThumbnailOptions{
			Preview: func(context.Context, verbs.Call, *appsv1alpha1.Project) (Target, error) {
				return Target{Ready: true, PreviewURL: previewOrigin + "/", Private: true}, nil
			},
			Handoff: func(context.Context, verbs.Call, *appsv1alpha1.Project, string) (string, error) {
				return handoffErrURL, nil
			},
		})
		_, err = captureFailHandoff(context.Background(), verbs.Call{Workspace: verbs.Workspace{Config: config}}, &appsv1alpha1.Project{}, 1)
		if err == nil {
			t.Fatalf("expected error when handoff navigation fails (%s)", path)
		}
		if strings.Contains(err.Error(), "topsecret") || strings.Contains(err.Error(), "secretcode") || !strings.Contains(err.Error(), "state=[redacted]") || !strings.Contains(err.Error(), "code=[redacted]") {
			t.Fatalf("handoff error (%s) was not redacted properly: %v", path, err)
		}
	}

	// Failed preview navigation also redacts callback secrets.
	fb.mu.Lock()
	fb.failHandoff = false
	fb.failNavText = "Error: redirect failed at https://console.example.test/__railgrid/auth/callback?state=navsecret&code=navcode"
	fb.mu.Unlock()
	_, err = capturePublic(context.Background(), verbs.Call{Workspace: verbs.Workspace{Config: config}}, &appsv1alpha1.Project{}, 1)
	if err == nil {
		t.Fatal("expected error when preview navigation fails")
	}
	if strings.Contains(err.Error(), "navsecret") || strings.Contains(err.Error(), "navcode") || !strings.Contains(err.Error(), "state=[redacted]") || !strings.Contains(err.Error(), "code=[redacted]") {
		t.Fatalf("preview navigation error was not redacted properly: %v", err)
	}

	// rootTargetURL rejects non-http(s) schemes.
	for _, bad := range []string{"file:///etc/passwd", "javascript:alert(1)", "ftp://example.test/"} {
		if _, err := rootTargetURL(bad); err == nil {
			t.Fatalf("rootTargetURL(%q) succeeded, want error", bad)
		}
	}
}
