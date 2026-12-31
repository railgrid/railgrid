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

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/railgrid/railgrid/pkg/addons/agents/scheme"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsbackend "github.com/railgrid/railgrid/pkg/addons/apps/backend"
)

func studio(search, browser string) *appsv1alpha1.Studio {
	st := &appsv1alpha1.Studio{ObjectMeta: metav1.ObjectMeta{Name: appsv1alpha1.StudioName}}
	if search != "" {
		st.Status.Search = &appsv1alpha1.StudioServiceStatus{Instance: appsv1alpha1.SearchInstanceName, Phase: search}
	}
	if browser != "" {
		st.Status.Browser = &appsv1alpha1.StudioServiceStatus{Instance: appsv1alpha1.BrowserInstanceName, Phase: browser}
	}
	return st
}

func TestStudioToolsGating(t *testing.T) {
	config := &rest.Config{Host: "https://hub.example/clusters/abc"}
	cases := []struct {
		name                  string
		studio                *appsv1alpha1.Studio
		wantSearch, wantBrows bool
	}{
		{name: "no studio"},
		{name: "both ready", studio: studio(appsv1alpha1.StudioServiceReady, appsv1alpha1.StudioServiceReady), wantSearch: true, wantBrows: true},
		{name: "search pending", studio: studio(appsv1alpha1.StudioServicePending, appsv1alpha1.StudioServiceReady), wantBrows: true},
		{name: "browser disabled", studio: studio(appsv1alpha1.StudioServiceReady, appsv1alpha1.StudioServiceDisabled), wantSearch: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := fake.NewClientBuilder().WithScheme(scheme.NewScheme())
			if tc.studio != nil {
				b = b.WithObjects(tc.studio)
			}
			search, browser := studioTools(context.Background(), b.Build(), config, appsbackend.Backends{}, studioBrowserOptions{})
			if got := search != nil; got != tc.wantSearch {
				t.Fatalf("search offered = %v, want %v", got, tc.wantSearch)
			}
			if got := browser != nil; got != tc.wantBrows {
				t.Fatalf("browser offered = %v, want %v", got, tc.wantBrows)
			}
			if search != nil && search.Endpoint != "https://hub.example/clusters/abc/apis/infrastructure.railgrid.ai/v1alpha1/instances/apps-search/proxy" {
				t.Fatalf("search endpoint = %q", search.Endpoint)
			}
			if sb, ok := browser.(studioBrowser); ok {
				if sb.mcp.Endpoint != "https://hub.example/clusters/abc/apis/infrastructure.railgrid.ai/v1alpha1/instances/apps-browser/proxy" || !sb.mcp.NoRoots || !sb.mcp.ShowImages {
					t.Fatalf("browser = %+v", sb.mcp)
				}
			} else if tc.wantBrows {
				t.Fatalf("expected studioBrowser, got %T", browser)
			}
		})
	}
}

// Services the operator provides are reached at their own addresses, and
// never with the add-on's credential.
func TestStudioToolsProvided(t *testing.T) {
	var gotPath, gotAuth string
	searxng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]string{{"title": "Railgrid", "url": "https://railgrid.ai", "content": "platform"}}})
	}))
	defer searxng.Close()
	backends, err := appsbackend.FromEnv(func(name string) string {
		return map[string]string{
			appsbackend.EnvSearchURL:  searxng.URL,
			appsbackend.EnvBrowserURL: "http://browser.example:8931/mcp",
		}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme.NewScheme()).
		WithObjects(studio(appsv1alpha1.StudioServiceReady, appsv1alpha1.StudioServiceReady)).Build()
	config := &rest.Config{Host: "https://hub.example/clusters/abc", BearerToken: "addon-token"}
	shared, browser := studioTools(context.Background(), c, config, backends, studioBrowserOptions{})
	sb, ok := browser.(studioBrowser)
	if !ok || sb.mcp.Endpoint != "http://browser.example:8931/mcp" || !sb.mcp.NoRoots || !sb.mcp.ShowImages {
		t.Fatalf("browser = %+v", browser)
	}
	set, err := tools.Web{Shared: shared}.Open(context.Background(), tools.TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range set.Tools {
		if set.Tools[i].Name != "web_search" {
			continue
		}
		if _, err := set.Tools[i].Exec(context.Background(), json.RawMessage(`{"query":"railgrid"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if gotPath != "/search" || gotAuth != "" {
		t.Fatalf("search path %q, Authorization %q", gotPath, gotAuth)
	}
}

// The shared search goes through the instance proxy as the add-on: the
// add-on's credential, not the agent's, and no connection named.
func TestStudioSearchThroughProxy(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]string{{"title": "Railgrid", "url": "https://railgrid.ai", "content": "platform"}}})
	}))
	defer hub.Close()
	config := &rest.Config{Host: hub.URL + "/clusters/abc", BearerToken: "addon-token"}
	c := fake.NewClientBuilder().WithScheme(scheme.NewScheme()).
		WithObjects(studio(appsv1alpha1.StudioServiceReady, "")).Build()
	shared, _ := studioTools(context.Background(), c, config, appsbackend.Backends{}, studioBrowserOptions{})
	set, err := tools.Web{Shared: shared}.Open(context.Background(), tools.TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	var searchTool *tools.Tool
	for i := range set.Tools {
		if set.Tools[i].Name == "web_search" {
			searchTool = &set.Tools[i]
		}
	}
	if searchTool == nil {
		t.Fatalf("no web_search in %d tools", len(set.Tools))
	}
	out, err := searchTool.Exec(context.Background(), json.RawMessage(`{"query":"railgrid"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/clusters/abc/apis/infrastructure.railgrid.ai/v1alpha1/instances/apps-search/proxy/search" {
		t.Fatalf("path = %q", gotPath)
	}
	if !strings.Contains(gotQuery, "format=json") || !strings.Contains(gotQuery, "q=railgrid") {
		t.Fatalf("query = %q", gotQuery)
	}
	if gotAuth != "Bearer addon-token" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if !strings.Contains(out, "https://railgrid.ai") {
		t.Fatalf("output = %q", out)
	}
}

func makeTestInstance(name, appURL, access string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "infrastructure.railgrid.ai/v1alpha1",
			"kind":       "Instance",
			"metadata":   map[string]any{"name": name},
			"spec": map[string]any{
				"values": map[string]any{"access": access},
			},
			"status": map[string]any{
				"url": appURL,
			},
		},
	}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Instance"})
	return u
}

type countingReader struct {
	client.Reader
	listCalls int
	listErr   error
}

func (r *countingReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	r.listCalls++
	if r.listErr != nil {
		return r.listErr
	}
	return r.Reader.List(ctx, list, opts...)
}

func TestOriginOf(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://Example.COM:443/path", "https://example.com"},
		{"http://example.com:80/", "http://example.com"},
		{"https://example.com:8443/a", "https://example.com:8443"},
		{"http://[::1]:8080/x", "http://[::1]:8080"},
		{"https://[::1]:443/x", "https://[::1]"},
		{"  https://calc-dev.apps.example.test/  ", "https://calc-dev.apps.example.test"},
		{"javascript:alert(1)", ""},
		{"file:///etc/passwd", ""},
		{"not-a-url", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := originOf(tc.in); got != tc.want {
			t.Errorf("originOf(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStudioBrowserPrivatePreviewAuthAndCaching(t *testing.T) {
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	var navigated []string
	var failHandoff bool
	var leakAuthInOutput bool
	var failNavWithToken bool
	browserSrv := mcp.NewServer(&mcp.Implementation{Name: "playwright"}, nil)
	browserSrv.AddTool(&mcp.Tool{
		Name:        "browser_navigate",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"}}}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &in)
		navigated = append(navigated, in.URL)
		if failHandoff && strings.Contains(in.URL, "/handoff") {
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: "failed opening " + in.URL}},
			}, nil
		}
		if failNavWithToken {
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: "redirect failed https://console.example.test/services/authentication/apps/handoff?token=nav-token-secret&code=nav-code-secret"}},
			}, nil
		}
		if leakAuthInOutput {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "redirected via https://console.example.test/__railgrid/auth/callback?state=out-state&code=out-code&token=out-token"}},
			}, nil
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "navigated to " + in.URL}},
		}, nil
	})
	browserSrv.AddTool(&mcp.Tool{
		Name:        "browser_take_screenshot",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"filename":{"type":"string"}}}`),
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "captured"},
				&mcp.ImageContent{MIMEType: "image/png", Data: pngBytes},
			},
		}, nil
	})
	mcpHTTP := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return browserSrv }, nil))
	t.Cleanup(mcpHTTP.Close)

	var accessCalls int
	var gotAuth string
	accessStatus := http.StatusOK
	handoffURL := "https://console.example.test/services/authentication/apps/handoff?code=one-use-secret&token=handoff-token-secret"
	kcpHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/clusters/abc/apis/infrastructure.railgrid.ai/v1alpha1/instances/calc-dev/access" ||
			r.URL.Path == "/clusters/abc/apis/infrastructure.railgrid.ai/v1alpha1/instances/retry-dev/access" {
			accessCalls++
			gotAuth = r.Header.Get("Authorization")
			if accessStatus != http.StatusOK {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(accessStatus)
				_, _ = w.Write([]byte(`{"verb":"access","error":{"code":"forbidden","message":"forbidden"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"verb": "access",
				"result": map[string]any{
					"url":     handoffURL,
					"private": true,
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(kcpHTTP.Close)

	backends, err := appsbackend.FromEnv(func(name string) string {
		if name == appsbackend.EnvBrowserURL {
			return mcpHTTP.URL
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	baseReader := fake.NewClientBuilder().WithScheme(scheme.NewScheme()).
		WithObjects(
			studio("", appsv1alpha1.StudioServiceReady),
			makeTestInstance("calc-dev", "https://calc-dev.apps.example.test", "private"),
			makeTestInstance("retry-dev", "https://retry-dev.apps.example.test", "private"),
			makeTestInstance("pub-dev", "https://pub-dev.apps.example.test", "public"),
		).Build()
	reader := &countingReader{Reader: baseReader}
	addonCfg := &rest.Config{Host: kcpHTTP.URL + "/clusters/abc", BearerToken: "addon-token"}
	agentCfg := &rest.Config{Host: kcpHTTP.URL + "/clusters/abc", BearerToken: "agent-sa-token"}

	var persisted []tools.ImageReceipt
	nowTime := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	_, browser := studioTools(context.Background(), reader, addonCfg, backends, studioBrowserOptions{
		AgentConfig: func(context.Context) (*rest.Config, error) { return agentCfg, nil },
		PersistImage: func(_ context.Context, _ tools.TurnInfo, filename, mediaType string, data []byte) (*tools.ImageReceipt, error) {
			rec := tools.ImageReceipt{ID: "att-1", Filename: filename, ContentType: mediaType, SizeBytes: int64(len(data)), SHA256: "abc"}
			persisted = append(persisted, rec)
			return &rec, nil
		},
		Now: func() time.Time { return nowTime },
	})
	set, err := browser.Open(context.Background(), tools.TurnInfo{SessionID: "s1", TurnID: "t1", Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	if joined := strings.Join(set.Instructions, "\n"); !strings.Contains(joined, "never ask the user to sign in") {
		t.Fatalf("missing browser instructions: %q", joined)
	}
	byName := map[string]tools.Tool{}
	for _, tool := range set.Tools {
		byName[tool.Name] = tool
	}
	nav := byName["web__browser_navigate"]
	shot := byName["web__browser_take_screenshot"]

	// 1. Private preview navigates to handoff first, then target URL, using Agent SA token.
	if _, err := nav.Exec(context.Background(), json.RawMessage(`{"url":"https://calc-dev.apps.example.test/page"}`)); err != nil {
		t.Fatalf("private navigate failed: %v", err)
	}
	if accessCalls != 1 || gotAuth != "Bearer agent-sa-token" {
		t.Fatalf("accessCalls=%d gotAuth=%q", accessCalls, gotAuth)
	}
	if len(navigated) != 2 || navigated[0] != handoffURL || navigated[1] != "https://calc-dev.apps.example.test/page" {
		t.Fatalf("unexpected navigation sequence: %v", navigated)
	}

	// 2. Second navigation to same origin reuses cached session without re-calling access verb.
	if _, err := nav.Exec(context.Background(), json.RawMessage(`{"url":"https://calc-dev.apps.example.test/other"}`)); err != nil {
		t.Fatalf("second navigate failed: %v", err)
	}
	if accessCalls != 1 {
		t.Fatalf("expected cached origin to skip access call, got %d", accessCalls)
	}

	// 3. Public instance and external URL skip access verb and negatively cache per turn.
	listsBefore := reader.listCalls
	for _, target := range []string{
		"https://pub-dev.apps.example.test/",
		"https://pub-dev.apps.example.test/sub",
		"https://example.org/",
		"https://example.org/about",
	} {
		if _, err := nav.Exec(context.Background(), json.RawMessage(`{"url":"`+target+`"}`)); err != nil {
			t.Fatalf("navigate %s failed: %v", target, err)
		}
	}
	if accessCalls != 1 {
		t.Fatalf("public/external navigation should not call access verb, got %d", accessCalls)
	}
	if got := reader.listCalls - listsBefore; got != 2 {
		t.Fatalf("expected 1 List call per unique non-private origin (2 total), got %d", got)
	}

	// 3b. Transient List errors must not poison the negative cache.
	reader.listErr = errors.New("temporary kcp timeout")
	navigated = nil
	if _, err := nav.Exec(context.Background(), json.RawMessage(`{"url":"https://retry-dev.apps.example.test/"}`)); err != nil {
		t.Fatalf("navigate during transient list error failed: %v", err)
	}
	if accessCalls != 1 {
		t.Fatalf("transient list error should skip access verb, got %d", accessCalls)
	}
	reader.listErr = nil
	navigated = nil
	if _, err := nav.Exec(context.Background(), json.RawMessage(`{"url":"https://retry-dev.apps.example.test/page"}`)); err != nil {
		t.Fatalf("retry navigate after transient list error failed: %v", err)
	}
	if accessCalls != 2 || len(navigated) != 2 || navigated[0] != handoffURL || navigated[1] != "https://retry-dev.apps.example.test/page" {
		t.Fatalf("expected retry-dev to authenticate after list recovered: accessCalls=%d navigated=%v", accessCalls, navigated)
	}

	// 3c. Navigate tool output redacts state, code, and token on auth URLs.
	leakAuthInOutput = true
	out, err := nav.Exec(context.Background(), json.RawMessage(`{"url":"https://example.org/cb"}`))
	leakAuthInOutput = false
	if err != nil {
		t.Fatalf("navigate with auth output failed: %v", err)
	}
	for _, secret := range []string{"out-state", "out-code", "out-token"} {
		if strings.Contains(out, secret) {
			t.Fatalf("navigate output leaked %q: %q", secret, out)
		}
	}
	if !strings.Contains(out, "state=[redacted]&code=[redacted]&token=[redacted]") {
		t.Fatalf("navigate output missing redacted markers: %q", out)
	}

	// 3d. Navigate tool errors redact token and code on auth URLs.
	failNavWithToken = true
	_, err = nav.Exec(context.Background(), json.RawMessage(`{"url":"https://example.org/err"}`))
	failNavWithToken = false
	if err == nil || strings.Contains(err.Error(), "nav-token-secret") || strings.Contains(err.Error(), "nav-code-secret") ||
		!strings.Contains(err.Error(), "token=[redacted]&code=[redacted]") {
		t.Fatalf("expected redacted navigate error with token/code, got: %v", err)
	}

	// 4. Screenshot forwards image to model and persists receipt.
	receipts := tools.NewReceipts()
	shotCtx, shown := tools.WithShown(tools.WithCall(tools.WithReceipts(context.Background(), receipts), tools.Call{ID: "shot-1"}))
	if _, err := shot.Exec(shotCtx, json.RawMessage(`{"filename":"calculator-app.png"}`)); err != nil {
		t.Fatalf("screenshot failed: %v", err)
	}
	if imgs := shown.Take(); len(imgs) != 1 || imgs[0].MediaType != "image/png" {
		t.Fatalf("expected 1 shown image, got %d", len(imgs))
	}
	if len(persisted) != 1 || persisted[0].Filename != "calculator-app.png" {
		t.Fatalf("unexpected persisted images: %+v", persisted)
	}
	rec, ok := receipts.Take("shot-1")
	if !ok || len(rec.Images) != 1 || rec.Images[0].ID != "att-1" {
		t.Fatalf("unexpected shot receipt: ok=%v rec=%+v", ok, rec)
	}

	// 5. Handoff failure redacts ?code= and ?token= secrets.
	nowTime = nowTime.Add(handoffReuseTTL + time.Minute)
	failHandoff = true
	_, err = nav.Exec(context.Background(), json.RawMessage(`{"url":"https://calc-dev.apps.example.test/"}`))
	if err == nil || strings.Contains(err.Error(), "one-use-secret") || strings.Contains(err.Error(), "handoff-token-secret") ||
		!strings.Contains(err.Error(), "code=[redacted]&token=[redacted]") {
		t.Fatalf("expected redacted handoff error, got: %v", err)
	}

	// 6. 403 Forbidden from instances/access returns clear permission error and does not navigate.
	failHandoff = false
	accessStatus = http.StatusForbidden
	navigated = nil
	_, err = nav.Exec(context.Background(), json.RawMessage(`{"url":"https://calc-dev.apps.example.test/"}`))
	if err == nil || !strings.Contains(err.Error(), "does not have permission") ||
		!strings.Contains(err.Error(), "instead of making the preview public") || len(navigated) != 0 {
		t.Fatalf("expected 403 permission error without navigating, err=%v navigated=%v", err, navigated)
	}
}

func TestStudioBrowserDeferrableCatalogCacheAndLazyDial(t *testing.T) {
	var (
		mcpHits   atomic.Int32
		mu        sync.Mutex
		navigated []string
	)
	browserSrv := mcp.NewServer(&mcp.Implementation{Name: "playwright"}, nil)
	browserSrv.AddTool(&mcp.Tool{
		Name:        "browser_navigate",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"}}}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &in)
		mu.Lock()
		navigated = append(navigated, in.URL)
		mu.Unlock()
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "landed on https://console.example.test/__railgrid/auth/callback?state=s-secret&code=c-secret&token=t-secret"}},
		}, nil
	})
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return browserSrv }, nil)
	mcpHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mcpHits.Add(1)
		mcpHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(mcpHTTP.Close)

	var accessCalls atomic.Int32
	handoffURL := "https://console.example.test/services/authentication/apps/handoff?code=one-use-secret&token=handoff-token-secret"
	kcpHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/clusters/abc/apis/infrastructure.railgrid.ai/v1alpha1/instances/calc-dev/access" {
			accessCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"verb": "access",
				"result": map[string]any{
					"url":     handoffURL,
					"private": true,
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(kcpHTTP.Close)

	backends, err := appsbackend.FromEnv(func(name string) string {
		if name == appsbackend.EnvBrowserURL {
			return mcpHTTP.URL
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	reader := fake.NewClientBuilder().WithScheme(scheme.NewScheme()).
		WithObjects(
			studio("", appsv1alpha1.StudioServiceReady),
			makeTestInstance("calc-dev", "https://calc-dev.apps.example.test", "private"),
		).Build()
	addonCfg := &rest.Config{Host: kcpHTTP.URL + "/clusters/abc", BearerToken: "addon-token"}
	agentCfg := &rest.Config{Host: kcpHTTP.URL + "/clusters/abc", BearerToken: "agent-sa-token"}
	cache := addonCatalogCache{cache: utilcache.NewLRUExpireCache(16)}

	_, browser := studioTools(context.Background(), reader, addonCfg, backends, studioBrowserOptions{
		AgentConfig:  func(context.Context) (*rest.Config, error) { return agentCfg, nil },
		Deferrable:   true,
		CatalogCache: cache,
	})
	sb, ok := browser.(studioBrowser)
	if !ok {
		t.Fatalf("expected studioBrowser, got %T", browser)
	}
	wantKey := "studio-browser\x00" + mcpHTTP.URL
	if sb.mcp.CatalogKey != wantKey {
		t.Fatalf("default CatalogKey = %q, want %q", sb.mcp.CatalogKey, wantKey)
	}

	_, browserExplicit := studioTools(context.Background(), reader, addonCfg, backends, studioBrowserOptions{
		Deferrable:   true,
		CatalogCache: cache,
		CatalogKey:   "studio-browser\x00cluster-abc",
	})
	sbExplicit, ok := browserExplicit.(studioBrowser)
	if !ok {
		t.Fatalf("expected studioBrowser, got %T", browserExplicit)
	}
	wantExplicitKey := "studio-browser\x00cluster-abc\x00" + mcpHTTP.URL
	if sbExplicit.mcp.CatalogKey != wantExplicitKey {
		t.Fatalf("explicit CatalogKey = %q, want %q", sbExplicit.mcp.CatalogKey, wantExplicitKey)
	}

	assertDeferredInstructions := func(t *testing.T, set tools.Set) {
		t.Helper()
		eager := strings.Join(set.Instructions, "\n")
		group := strings.Join(set.GroupInstructions[studioBrowserPrefix], "\n")
		for _, want := range []string{
			"headless, per-turn isolated browser",
			"never ask the user to sign in",
			"web__browser_take_screenshot",
		} {
			if strings.Contains(eager, want) {
				t.Fatalf("eager Instructions unexpectedly contained %q: %q", want, eager)
			}
			if !strings.Contains(group, want) {
				t.Fatalf("GroupInstructions[%q] missing %q: %q", studioBrowserPrefix, want, group)
			}
		}
	}

	// Turn 1: cold cache populates catalog and defers the 3 custom browser instructions.
	set1, err := browser.Open(context.Background(), tools.TurnInfo{SessionID: "s1", TurnID: "t1", Actor: "alice"})
	if err != nil {
		t.Fatalf("Turn 1 Open: %v", err)
	}
	_ = set1.Close()
	if mcpHits.Load() == 0 {
		t.Fatal("Turn 1 expected MCP requests to warm catalog cache")
	}
	assertDeferredInstructions(t, set1)

	// Turn 2: warm cache opens with 0 HTTP requests, preserves deferred instructions,
	// and wraps web__browser_navigate with private-preview auth and URL redaction.
	mcpHits.Store(0)
	set2, err := browser.Open(context.Background(), tools.TurnInfo{SessionID: "s1", TurnID: "t2", Actor: "alice"})
	if err != nil {
		t.Fatalf("Turn 2 Open: %v", err)
	}
	defer func() { _ = set2.Close() }()
	if mcpHits.Load() != 0 {
		t.Fatalf("Turn 2 Open made %d MCP HTTP requests, want 0", mcpHits.Load())
	}
	assertDeferredInstructions(t, set2)

	var nav *tools.Tool
	for i := range set2.Tools {
		if set2.Tools[i].Name == "web__browser_navigate" {
			nav = &set2.Tools[i]
			break
		}
	}
	if nav == nil {
		t.Fatalf("Turn 2 missing web__browser_navigate in %+v", set2.Tools)
	}
	if mcpHits.Load() != 0 {
		t.Fatalf("expected no lazy dial before tool execution, got %d requests", mcpHits.Load())
	}

	out, err := nav.Exec(context.Background(), json.RawMessage(`{"url":"https://calc-dev.apps.example.test/page"}`))
	if err != nil {
		t.Fatalf("Turn 2 web__browser_navigate failed: %v", err)
	}
	if mcpHits.Load() == 0 {
		t.Fatal("expected lazy dial HTTP requests on first browser tool execution")
	}
	if accessCalls.Load() != 1 {
		t.Fatalf("accessCalls = %d, want 1", accessCalls.Load())
	}
	mu.Lock()
	gotNav := append([]string(nil), navigated...)
	mu.Unlock()
	if len(gotNav) != 2 || gotNav[0] != handoffURL || gotNav[1] != "https://calc-dev.apps.example.test/page" {
		t.Fatalf("unexpected navigation sequence: %v", gotNav)
	}
	for _, secret := range []string{"s-secret", "c-secret", "t-secret"} {
		if strings.Contains(out, secret) {
			t.Fatalf("navigate output leaked %q: %q", secret, out)
		}
	}
	if !strings.Contains(out, "state=[redacted]&code=[redacted]&token=[redacted]") {
		t.Fatalf("navigate output missing redacted markers: %q", out)
	}
}
