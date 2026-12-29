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

package portal

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace/vwtest"
	"github.com/railgrid/railgrid/pkg/util/ratelimit"
)

func TestSPAHandler(t *testing.T) {
	t.Parallel()
	dist := fstest.MapFS{
		"index.html":    {Data: []byte("<html>console</html>")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	}
	handler := spaHandler(dist)

	for name, tc := range map[string]struct {
		path string
		want string
	}{
		"bare address serves the application without a redirect": {"", "<html>console</html>"},
		"root":                             {"/", "<html>console</html>"},
		"existing asset":                   {"/assets/app.js", "console.log(1)"},
		"client-side route falls back":     {"/org-1/ws-1/settings", "<html>console</html>"},
		"missing asset falls back":         {"/assets/gone.js", "<html>console</html>"},
		"traversal stays inside the build": {"/../../etc/passwd", "<html>console</html>"},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://kcp"+tc.path, nil))
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d (Location %q), want 200", recorder.Code, recorder.Header().Get("Location"))
			}
			if got := strings.TrimSpace(recorder.Body.String()); got != tc.want {
				t.Fatalf("body = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNewWithoutBuildOrDevURLFails(t *testing.T) {
	t.Parallel()
	if _, err := embeddedDist(); err == nil {
		t.Skip("built with portal_embed")
	}
	if _, err := New(Options{}); err == nil {
		t.Fatal("expected an error when no console is available")
	}
	// The add-ons' micro-frontends do not depend on the console's build.
	handler, err := New(Options{AddonUI: func(context.Context, string) (*AddonUIFiles, error) { return nil, nil }})
	if err != nil {
		t.Fatalf("with add-ons to serve: %v", err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://kcp/", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("the console without a build: %d, want 503", recorder.Code)
	}
}

// An add-on's micro-frontend is read from kcp, as the hub, and served from
// the console's own path. Only single files of the add-on's ui resource are
// reachable, only by reading, nothing about the caller goes upstream, and
// what kcp says about anything that is not a file stays with the hub.
func TestAddonUI(t *testing.T) {
	t.Parallel()
	var seen http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		switch r.URL.Path {
		case "/clusters/root:addons:edges/apis/edges.railgrid.ai/v1alpha1/ui/main.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Header().Set("Set-Cookie", "a=b")
			_, _ = w.Write([]byte("bundle"))
		case "/clusters/root:addons:edges/apis/edges.railgrid.ai/v1alpha1/ui/oauth-start":
			http.Redirect(w, r, "https://github.example/authorize?"+r.URL.RawQuery, http.StatusFound)
		case "/clusters/root:addons:edges/apis/edges.railgrid.ai/v1alpha1/ui/oauth-callback":
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte("result for " + r.URL.Query().Get("state")))
		case "/clusters/root:addons:edges/apis/edges.railgrid.ai/v1alpha1/ui/broken.js":
			http.Error(w, `{"kind":"Status","message":"internal detail"}`, http.StatusInternalServerError)
		default:
			http.Error(w, `{"kind":"Status","message":"forbidden detail"}`, http.StatusForbidden)
		}
	}))
	t.Cleanup(upstream.Close)
	base, err := url.Parse(upstream.URL + "/clusters/root:addons:edges/apis/edges.railgrid.ai/v1alpha1/ui")
	if err != nil {
		t.Fatal(err)
	}
	// The hub's own credential, added by its transport.
	asHub := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer hub")
		return http.DefaultTransport.RoundTrip(r)
	})

	handler, err := New(Options{DevURL: "http://127.0.0.1:1", AddonUI: func(_ context.Context, name string) (*AddonUIFiles, error) {
		if name != "edges" {
			return nil, nil
		}
		return &AddonUIFiles{URL: base, Transport: asHub}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	get := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://kcp"+path, nil)
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Cookie", "session=secret")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}

	got := get(http.MethodGet, AddonsPrefix+"edges/main.js")
	if got.Code != http.StatusOK || got.Body.String() != "bundle" {
		t.Fatalf("the bundle: %d %q", got.Code, got.Body.String())
	}
	if seen.Get("Authorization") != "Bearer hub" || seen.Get("Cookie") != "" {
		t.Fatalf("kcp was asked with %v, want the hub's credential and none of the caller's", seen)
	}
	if got.Header().Get("Set-Cookie") != "" || got.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("response headers: %v", got.Header())
	}
	// An object that is not a file gets its query, and may redirect the
	// browser; one the add-on says not to store is not.
	if got := get(http.MethodGet, AddonsPrefix+"edges/oauth-start?state=s1"); got.Code != http.StatusFound || got.Header().Get("Location") != "https://github.example/authorize?state=s1" {
		t.Fatalf("oauth-start: %d to %q", got.Code, got.Header().Get("Location"))
	}
	if got := get(http.MethodGet, AddonsPrefix+"edges/oauth-callback?state=s1&code=c"); got.Body.String() != "result for s1" || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("oauth-callback: %d %q %v", got.Code, got.Body.String(), got.Header())
	}
	for path, want := range map[string]int{
		AddonsPrefix + "edges/missing.js":      http.StatusNotFound,
		AddonsPrefix + "edges/broken.js":       http.StatusBadGateway,
		AddonsPrefix + "edges/":                http.StatusNotFound,
		AddonsPrefix + "edges/assets/a.css":    http.StatusNotFound,
		AddonsPrefix + "edges/../main.js":      http.StatusNotFound,
		AddonsPrefix + "edges/a/../../healthz": http.StatusNotFound,
		AddonsPrefix + "widgets/main.js":       http.StatusNotFound,
		AddonsPrefix + "Edges:other/main.js":   http.StatusNotFound,
	} {
		got := get(http.MethodGet, path)
		if got.Code != want || strings.Contains(got.Body.String(), "detail") {
			t.Errorf("GET %s = %d %q, want %d and nothing kcp said", path, got.Code, got.Body.String(), want)
		}
	}
	if code := get(http.MethodPost, AddonsPrefix+"edges/main.js").Code; code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d, want 405", code)
	}
}

func TestAddonUIShareTokenForwardingAndRateLimit(t *testing.T) {
	t.Parallel()
	var seenToken string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenToken = r.Header.Get(ShareTokenHeader)
		if r.URL.Query().Get("missing") == "1" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("busy") == "1" {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
			w.Header().Set("Retry-After", "1")
			http.Error(w, "service busy", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "private, NO-STORE")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)
	base, err := url.Parse(upstream.URL + "/clusters/root:addons:worksuite/apis/worksuite.railgrid.ai/v1alpha1/ui")
	if err != nil {
		t.Fatal(err)
	}
	allow := true
	var seenIP string
	handler, err := New(Options{
		DevURL: "http://127.0.0.1:1",
		AddonUI: func(_ context.Context, name string) (*AddonUIFiles, error) {
			if name != "worksuite" {
				return nil, nil
			}
			return &AddonUIFiles{URL: base, Transport: http.DefaultTransport}, nil
		},
		ShareTokenLimiter: func(ip string) bool {
			seenIP = ip
			return allow
		},
		ClientIP: func(*http.Request) string { return "203.0.113.10" },
	})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "http://console"+AddonsPrefix+"worksuite/public-share", nil)
	req.Header.Set(ShareTokenHeader, "secret-token-value")
	req.Header.Set("Authorization", "Bearer user-should-be-stripped")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || seenToken != "secret-token-value" || seenIP != "203.0.113.10" {
		t.Fatalf("allowed share request: code=%d token=%q ip=%q", rec.Code, seenToken, seenIP)
	}
	if rec.Header().Get("Cache-Control") != "private, NO-STORE" {
		t.Fatalf("Cache-Control = %q, want private, NO-STORE preserved", rec.Header().Get("Cache-Control"))
	}
	if got := rec.Result().Header.Values("X-Content-Type-Options"); len(got) != 1 || got[0] != "nosniff" {
		t.Fatalf("X-Content-Type-Options values = %v, want [nosniff]", got)
	}
	if got := rec.Result().Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
	if got := rec.Result().Header.Get("Content-Security-Policy"); got != "default-src 'none'; frame-ancestors 'none'" {
		t.Fatalf("Content-Security-Policy = %q, want default-src 'none'; frame-ancestors 'none'", got)
	}
	if got := rec.Result().Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
		t.Fatalf("X-Robots-Tag = %q, want noindex, nofollow", got)
	}

	// Token-bearing 404 rewrite must keep Cache-Control: no-store and X-Robots-Tag.
	missingReq := httptest.NewRequest(http.MethodGet, "http://console"+AddonsPrefix+"worksuite/public-share?missing=1", nil)
	missingReq.Header.Set(ShareTokenHeader, "secret-token-value")
	missingRec := httptest.NewRecorder()
	handler.ServeHTTP(missingRec, missingReq)
	if missingRec.Code != http.StatusNotFound || missingRec.Header().Get("Cache-Control") != "no-store" || missingRec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("token-bearing 404: code=%d cache-control=%q robots=%q", missingRec.Code, missingRec.Header().Get("Cache-Control"), missingRec.Header().Get("X-Robots-Tag"))
	}
	if got := missingRec.Result().Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("token-bearing 404 Referrer-Policy = %q, want no-referrer", got)
	}
	if got := missingRec.Result().Header.Get("Content-Security-Policy"); got != "default-src 'none'; frame-ancestors 'none'" {
		t.Fatalf("token-bearing 404 Content-Security-Policy = %q, want default-src 'none'; frame-ancestors 'none'", got)
	}

	// Upstream 503 preserves status, Retry-After, X-Robots-Tag, and Cache-Control: no-store even without token header.
	busyReq := httptest.NewRequest(http.MethodGet, "http://console"+AddonsPrefix+"worksuite/public-share?busy=1", nil)
	busyRec := httptest.NewRecorder()
	handler.ServeHTTP(busyRec, busyReq)
	if busyRec.Code != http.StatusServiceUnavailable || busyRec.Header().Get("Retry-After") != "1" || busyRec.Header().Get("Cache-Control") != "no-store" || busyRec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("upstream 503: code=%d retry-after=%q cache-control=%q robots=%q", busyRec.Code, busyRec.Header().Get("Retry-After"), busyRec.Header().Get("Cache-Control"), busyRec.Header().Get("X-Robots-Tag"))
	}

	// Non-share extensionless UI handlers (such as OAuth callbacks) must not be
	// throttled by the share-token rate limiter.
	allow = false
	seenIP = ""
	noHeaderReq := httptest.NewRequest(http.MethodGet, "http://console"+AddonsPrefix+"worksuite/oauth-callback", nil)
	noHeaderRec := httptest.NewRecorder()
	handler.ServeHTTP(noHeaderRec, noHeaderReq)
	if noHeaderRec.Code != http.StatusOK || seenIP != "" {
		t.Fatalf("non-share extensionless handler: code=%d ip=%q, want 200 and limiter not called", noHeaderRec.Code, seenIP)
	}

	req2 := httptest.NewRequest(http.MethodGet, "http://console"+AddonsPrefix+"worksuite/public-share", nil)
	req2.Header.Set(ShareTokenHeader, "secret-token-value")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests || rec2.Header().Get("Retry-After") != "1" || rec2.Header().Get("Cache-Control") != "no-store" || rec2.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("rate-limited share request: code=%d retry-after=%q cache-control=%q robots=%q", rec2.Code, rec2.Header().Get("Retry-After"), rec2.Header().Get("Cache-Control"), rec2.Header().Get("X-Robots-Tag"))
	}

	// Default ClientIP fallback strips port when ClientIP is nil.
	defaultIP := ""
	defaultHandler, err := New(Options{
		DevURL: "http://127.0.0.1:1",
		AddonUI: func(_ context.Context, name string) (*AddonUIFiles, error) {
			return &AddonUIFiles{URL: base, Transport: http.DefaultTransport}, nil
		},
		ShareTokenLimiter: func(ip string) bool {
			defaultIP = ip
			return true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	fallbackReq := httptest.NewRequest(http.MethodGet, "http://console"+AddonsPrefix+"worksuite/public-share", nil)
	fallbackReq.RemoteAddr = "198.51.100.7:54321"
	fallbackReq.Header.Set(ShareTokenHeader, "tok")
	fallbackRec := httptest.NewRecorder()
	defaultHandler.ServeHTTP(fallbackRec, fallbackReq)
	if defaultIP != "198.51.100.7" {
		t.Fatalf("default ClientIP fallback = %q, want 198.51.100.7", defaultIP)
	}
}

func TestDevURLZeroLengthBody(t *testing.T) {
	t.Parallel()
	var seenBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream body: %v", err)
		}
		seenBody = string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(upstream.Close)

	handler, err := New(Options{DevURL: upstream.URL})
	if err != nil {
		t.Fatalf("New(DevURL): %v", err)
	}

	// Zero-length non-nil body (as HTTP/2 server requests deliver) succeeds.
	req := httptest.NewRequest(http.MethodGet, "https://kcp/assets/app.js", io.NopCloser(strings.NewReader("")))
	req.ProtoMajor = 2
	req.ContentLength = 0
	req.GetBody = nil
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("zero-length GET = %d %q, want 200 ok", rec.Code, rec.Body.String())
	}

	// Non-empty body still streams through.
	postReq := httptest.NewRequest(http.MethodPost, "https://kcp/api", strings.NewReader("hello"))
	postRec := httptest.NewRecorder()
	handler.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK || seenBody != "hello" {
		t.Fatalf("POST = %d body=%q, want 200 hello", postRec.Code, seenBody)
	}
}

func TestDevProxyPublicShareCacheControlNoStore(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>"))
	}))
	t.Cleanup(upstream.Close)

	handler, err := New(Options{DevURL: upstream.URL})
	if err != nil {
		t.Fatalf("New(DevURL): %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "https://console/s/worksuite/abc1234567890123", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /s/worksuite/abc = %d, want 200", rec.Code)
	}
	if got := rec.Result().Header.Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
		t.Fatalf("Cache-Control values = %v, want [no-store]", got)
	}
	if got := rec.Result().Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
	if got := rec.Result().Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
		t.Fatalf("X-Robots-Tag = %q, want noindex, nofollow", got)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPublicHandlersIngress(t *testing.T) {
	t.Parallel()
	var (
		mu          sync.Mutex
		seenMethod  string
		seenPath    string
		seenQuery   string
		seenHeaders http.Header
		seenBody    string
		resolveHits atomic.Int32
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seenMethod = r.Method
		seenPath = r.URL.Path
		seenQuery = r.URL.RawQuery
		seenHeaders = r.Header.Clone()
		seenBody = string(body)
		localBody := seenBody
		mu.Unlock()

		// Plant headers that portal must strip or overwrite.
		w.Header().Set("Set-Cookie", "evil=1; Path=/")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src *")
		w.Header().Set("Referrer-Policy", "unsafe-url")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Robots-Tag", "index, follow")

		switch r.URL.Path {
		case "/clusters/root:org1:addon-intake/apis/intake.example.com/v1/ui/share":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"share":"ok"}`))
		case "/clusters/root:org1:addon-intake/apis/intake.example.com/v1/ui/submit":
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", "POST")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"received":` + localBody + `}`))
		case "/clusters/root:org1:addon-intake/apis/intake.example.com/v1/ui/get-only":
			if r.Method == http.MethodPost {
				w.Header().Set("Allow", "GET, HEAD")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			_, _ = w.Write([]byte("read-only"))
		case "/clusters/root:org1:addon-intake/apis/intake.example.com/v1/ui/redirect":
			http.Redirect(w, r, "https://example.com/done", http.StatusFound)
		case "/clusters/root:org1:addon-intake/apis/intake.example.com/v1/ui/js-sneak":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			_, _ = w.Write([]byte("alert(1)"))
		case "/clusters/root:org1:addon-intake/apis/intake.example.com/v1/ui/api-error":
			code, _ := strconv.Atoi(r.URL.Query().Get("code"))
			if code == http.StatusMethodNotAllowed {
				w.Header().Set("Allow", "GET, HEAD")
			}
			if code == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "5")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":{"code":"AddonErr","status":` + strconv.Itoa(code) + `}}`))
		case "/clusters/root:org1:addon-intake/apis/intake.example.com/v1/ui/kcp-forbidden":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"secret kcp internal detail","reason":"Forbidden","code":403}`))
		case "/clusters/root:org1:addon-intake/apis/intake.example.com/v1/ui/internal-err":
			http.Error(w, "secret stack trace", http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"unknown kcp object","reason":"NotFound","code":404}`))
		}
	}))
	t.Cleanup(upstream.Close)

	base, err := url.Parse(upstream.URL + "/clusters/root:org1:addon-intake/apis/intake.example.com/v1/ui")
	if err != nil {
		t.Fatal(err)
	}
	asHub := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer hub-service-token")
		return http.DefaultTransport.RoundTrip(r)
	})

	allow := true
	var limitedIP string
	resolve := func(_ context.Context, org, addonName string) (*AddonUIFiles, error) {
		resolveHits.Add(1)
		if org == "org1" && addonName == "addon-intake" {
			return &AddonUIFiles{URL: base, Transport: asHub}, nil
		}
		return nil, nil
	}

	handler, err := New(Options{
		DevURL:               "http://127.0.0.1:1",
		PublicHandlerUI:      resolve,
		PublicHandlerLimiter: func(ip string) bool { limitedIP = ip; return allow },
		ClientIP:             func(*http.Request) string { return "198.51.100.42" },
	})
	if err != nil {
		t.Fatal(err)
	}

	assertPublicHardening := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		h := rec.Result().Header
		if got := h.Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
		if got := h.Get("X-Robots-Tag"); got != "noindex, nofollow" {
			t.Errorf("X-Robots-Tag = %q, want noindex, nofollow", got)
		}
		if got := h.Get("Set-Cookie"); got != "" {
			t.Errorf("Set-Cookie = %q, want stripped", got)
		}
		if got := h.Values("X-Content-Type-Options"); len(got) != 1 || got[0] != "nosniff" {
			t.Errorf("X-Content-Type-Options = %v, want [nosniff]", got)
		}
		if got := h.Values("Content-Security-Policy"); len(got) != 1 || got[0] != shareDataCSP {
			t.Errorf("Content-Security-Policy = %v, want [%s]", got, shareDataCSP)
		}
		if got := h.Values("Referrer-Policy"); len(got) != 1 || got[0] != "no-referrer" {
			t.Errorf("Referrer-Policy = %v, want [no-referrer]", got)
		}
	}

	// 1. GET /public/<org>/<addon>/<handler> forwards share token and strips browser Cookie & Authorization.
	req := httptest.NewRequest(http.MethodGet, "http://console"+PublicHandlersPrefix+"org1/addon-intake/share?v=1", nil)
	req.Header.Set("Cookie", "session=browser-secret")
	req.Header.Set("Authorization", "Bearer browser-secret")
	req.Header.Set(ShareTokenHeader, "cap-token-xyz")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"share":"ok"}` {
		t.Fatalf("GET /public share: %d %q", rec.Code, rec.Body.String())
	}
	mu.Lock()
	gotMethod, gotPath, gotQuery, gotHeaders := seenMethod, seenPath, seenQuery, seenHeaders
	mu.Unlock()
	if gotMethod != http.MethodGet || gotPath != "/clusters/root:org1:addon-intake/apis/intake.example.com/v1/ui/share" || gotQuery != "v=1" || gotHeaders.Get(ShareTokenHeader) != "cap-token-xyz" {
		t.Fatalf("upstream GET saw method=%q path=%q query=%q token=%q", gotMethod, gotPath, gotQuery, gotHeaders.Get(ShareTokenHeader))
	}
	if gotHeaders.Get("Cookie") != "" || gotHeaders.Get("Authorization") != "Bearer hub-service-token" {
		t.Fatalf("browser credentials leaked upstream: cookie=%q auth=%q", gotHeaders.Get("Cookie"), gotHeaders.Get("Authorization"))
	}
	if limitedIP != "198.51.100.42|public/org1/addon-intake" {
		t.Fatalf("limiter key = %q, want 198.51.100.42|public/org1/addon-intake", limitedIP)
	}
	assertPublicHardening(t, rec)

	// 2. HEAD /public/<org>/<addon>/<handler> works.
	headRec := httptest.NewRecorder()
	handler.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, "http://console"+PublicHandlersPrefix+"org1/addon-intake/share", nil))
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD /public share: %d", headRec.Code)
	}
	assertPublicHardening(t, headRec)

	// 3. POST /public/<org>/<addon>/<handler> forwards Content-Type, X-Railgrid-Share-Token, and body while stripping Cookie & Authorization.
	postReq := httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-intake/submit", strings.NewReader(`{"name":"Ada"}`))
	postReq.Header.Set("Content-Type", "application/json")
	postReq.Header.Set(ShareTokenHeader, "cap-post-1")
	postReq.Header.Set("Cookie", "session=nope")
	postReq.Header.Set("Authorization", "Bearer nope")
	postRec := httptest.NewRecorder()
	handler.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusCreated || postRec.Body.String() != `{"received":{"name":"Ada"}}` {
		t.Fatalf("POST /public submit: %d %q", postRec.Code, postRec.Body.String())
	}
	mu.Lock()
	postHeaders := seenHeaders
	mu.Unlock()
	if postHeaders.Get("Content-Type") != "application/json" || postHeaders.Get(ShareTokenHeader) != "cap-post-1" ||
		postHeaders.Get("Cookie") != "" || postHeaders.Get("Authorization") != "Bearer hub-service-token" {
		t.Fatalf("POST upstream headers: %v", postHeaders)
	}
	assertPublicHardening(t, postRec)

	// 4. POST on GET-only handler preserves 405 and Allow header cleanly.
	getOnlyPost := httptest.NewRecorder()
	handler.ServeHTTP(getOnlyPost, httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-intake/get-only", strings.NewReader(`{}`)))
	if getOnlyPost.Code != http.StatusMethodNotAllowed || getOnlyPost.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST /public get-only: %d Allow=%q, want 405 Allow=GET, HEAD", getOnlyPost.Code, getOnlyPost.Header().Get("Allow"))
	}
	assertPublicHardening(t, getOnlyPost)

	// 5. Redirects still strip Set-Cookie/security duplicates and stamp no-store + noindex.
	redirRec := httptest.NewRecorder()
	handler.ServeHTTP(redirRec, httptest.NewRequest(http.MethodGet, "http://console"+PublicHandlersPrefix+"org1/addon-intake/redirect", nil))
	if redirRec.Code != http.StatusFound || redirRec.Header().Get("Location") != "https://example.com/done" {
		t.Fatalf("redirect: %d Location=%q", redirRec.Code, redirRec.Header().Get("Location"))
	}
	assertPublicHardening(t, redirRec)

	// 6. main.js and all static asset extensions are ALWAYS refused on /public/ without invoking resolver.
	hitsBefore := resolveHits.Load()
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		for _, scriptPath := range []string{
			PublicHandlersPrefix + "org1/addon-intake/main.js",
			PublicHandlersPrefix + "org1/addon-intake/MAIN.JS",
			PublicHandlersPrefix + "org1/addon-intake/main.js.map",
			PublicHandlersPrefix + "org1/addon-intake/chunk.js",
			PublicHandlersPrefix + "org1/addon-intake/mod.mjs",
			PublicHandlersPrefix + "org1/addon-intake/index.html",
			PublicHandlersPrefix + "org1/addon-intake/styles.css",
			PublicHandlersPrefix + "org1/addon-intake/runtime.wasm",
			PublicHandlersPrefix + "org1/addon-intake/manifest.json",
			PublicHandlersPrefix + "org1/addon-intake/robots.txt",
			PublicHandlersPrefix + "org1/addon-intake/../main.js",
			PublicHandlersPrefix + "org1/addon-intake/a/b",
			PublicHandlersPrefix + "Org1/addon-intake/share",
			PublicHandlersPrefix + "org1/addon-intake/",
		} {
			r := httptest.NewRequest(method, "http://console"+scriptPath, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s: %d, want 404", method, scriptPath, rec.Code)
			}
			assertPublicHardening(t, rec)
		}
	}
	if resolveHits.Load() != hitsBefore {
		t.Fatalf("refused script/invalid paths invoked resolver (%d -> %d)", hitsBefore, resolveHits.Load())
	}

	// 7. Upstream attempting to serve JavaScript MIME type under an extensionless /public/ route is blocked.
	jsSneakRec := httptest.NewRecorder()
	handler.ServeHTTP(jsSneakRec, httptest.NewRequest(http.MethodGet, "http://console"+PublicHandlersPrefix+"org1/addon-intake/js-sneak", nil))
	if jsSneakRec.Code != http.StatusNotFound || strings.Contains(jsSneakRec.Body.String(), "alert") {
		t.Fatalf("js-sneak: %d %q, want 404 with sanitized body", jsSneakRec.Code, jsSneakRec.Body.String())
	}
	assertPublicHardening(t, jsSneakRec)

	// 8. Unsupported HTTP methods return 405 with Allow: GET, HEAD, POST.
	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, "http://console"+PublicHandlersPrefix+"org1/addon-intake/submit", nil))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD, POST" {
			t.Errorf("%s /public: %d Allow=%q, want 405 Allow=GET, HEAD, POST", method, rec.Code, rec.Header().Get("Allow"))
		}
		assertPublicHardening(t, rec)
	}

	// 9. Preserve add-on error status codes (400/401/403/404/405/413/422/429) without leaking raw kcp Status JSON.
	for _, code := range []int{400, 401, 403, 404, 405, 413, 422, 429} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-intake/api-error?code="+strconv.Itoa(code), strings.NewReader(`{}`))
		handler.ServeHTTP(rec, req)
		if rec.Code != code || !strings.Contains(rec.Body.String(), `"AddonErr"`) {
			t.Errorf("POST api-error %d: got %d %q", code, rec.Code, rec.Body.String())
		}
		if code == http.StatusTooManyRequests && rec.Header().Get("Retry-After") != "5" {
			t.Errorf("429 Retry-After = %q, want 5", rec.Header().Get("Retry-After"))
		}
		assertPublicHardening(t, rec)
	}
	for _, statusPath := range []string{"kcp-forbidden", "unknown-path"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-intake/"+statusPath, strings.NewReader(`{}`)))
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Status") || strings.Contains(rec.Body.String(), "kcp") {
			t.Errorf("POST %s: got %d %q, want sanitized 404 without kcp Status JSON", statusPath, rec.Code, rec.Body.String())
		}
		assertPublicHardening(t, rec)
	}
	internalRec := httptest.NewRecorder()
	handler.ServeHTTP(internalRec, httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-intake/internal-err", strings.NewReader(`{}`)))
	if internalRec.Code != http.StatusBadGateway || strings.Contains(internalRec.Body.String(), "stack trace") {
		t.Fatalf("POST internal-err: %d %q, want 502 without details", internalRec.Code, internalRec.Body.String())
	}
	assertPublicHardening(t, internalRec)

	// 10. Body > 4 MiB returns 413 for both known Content-Length and chunked transfer.
	tooBig := bytes.Repeat([]byte("a"), int(virtualworkspace.MaxUIRouteBodyBytes)+1)
	bigRec := httptest.NewRecorder()
	handler.ServeHTTP(bigRec, httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-intake/submit", bytes.NewReader(tooBig)))
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST >4MiB (known len): %d, want 413", bigRec.Code)
	}
	assertPublicHardening(t, bigRec)

	chunkedReq := httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-intake/submit", io.NopCloser(bytes.NewReader(tooBig)))
	chunkedReq.ContentLength = -1
	chunkedRec := httptest.NewRecorder()
	handler.ServeHTTP(chunkedRec, chunkedReq)
	if chunkedRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST >4MiB (chunked): %d, want 413", chunkedRec.Code)
	}
	assertPublicHardening(t, chunkedRec)

	// 11. Rate limiting returns 429 on /public/ for both GET and POST.
	allow = false
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rlRec := httptest.NewRecorder()
		handler.ServeHTTP(rlRec, httptest.NewRequest(method, "http://console"+PublicHandlersPrefix+"org1/addon-intake/share", nil))
		if rlRec.Code != http.StatusTooManyRequests || rlRec.Header().Get("Retry-After") != "1" {
			t.Errorf("%s rate-limited /public: %d Retry-After=%q, want 429 Retry-After=1", method, rlRec.Code, rlRec.Header().Get("Retry-After"))
		}
		assertPublicHardening(t, rlRec)
	}

	// 12. Fallback to OrganizationAddons resolver when PublicHandlerUI is unset, and 404 when neither is configured.
	orgAddons := NewOrganizationAddons(resolve, staticKey)
	fallbackHandler, err := New(Options{
		DevURL:             "http://127.0.0.1:1",
		OrganizationAddons: orgAddons,
	})
	if err != nil {
		t.Fatal(err)
	}
	fbRec := httptest.NewRecorder()
	fallbackHandler.ServeHTTP(fbRec, httptest.NewRequest(http.MethodGet, "http://console"+PublicHandlersPrefix+"org1/addon-intake/share", nil))
	if fbRec.Code != http.StatusOK || fbRec.Body.String() != `{"share":"ok"}` {
		t.Fatalf("OrganizationAddons fallback /public: %d %q", fbRec.Code, fbRec.Body.String())
	}

	console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("spa-console")) }))
	t.Cleanup(console.Close)
	offHandler, err := New(Options{DevURL: console.URL})
	if err != nil {
		t.Fatal(err)
	}
	offRec := httptest.NewRecorder()
	offHandler.ServeHTTP(offRec, httptest.NewRequest(http.MethodGet, "http://console"+PublicHandlersPrefix+"org1/addon-intake/share", nil))
	if offRec.Code != http.StatusNotFound || strings.Contains(offRec.Body.String(), "spa-console") {
		t.Fatalf("/public with no resolver: %d %q, want 404", offRec.Code, offRec.Body.String())
	}
	assertPublicHardening(t, offRec)
}

func TestAddonUIPostRoutes(t *testing.T) {
	t.Parallel()
	var (
		mu          sync.Mutex
		seenHeaders http.Header
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		seenHeaders = r.Header.Clone()
		mu.Unlock()
		w.Header().Set("Set-Cookie", "bad=1")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src *")
		w.Header().Set("Referrer-Policy", "unsafe-url")

		switch r.URL.Path {
		case "/clusters/root:addons:worksuite/apis/worksuite.railgrid.ai/v1alpha1/ui/submit":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"echo":` + string(b) + `}`))
		case "/clusters/root:addons:worksuite/apis/worksuite.railgrid.ai/v1alpha1/ui/get-only":
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		case "/clusters/root:addons:worksuite/apis/worksuite.railgrid.ai/v1alpha1/ui/validate-err":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":"invalid email"}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"kcp denied detail","reason":"Forbidden","code":403}`))
		}
	}))
	t.Cleanup(upstream.Close)

	base, err := url.Parse(upstream.URL + "/clusters/root:addons:worksuite/apis/worksuite.railgrid.ai/v1alpha1/ui")
	if err != nil {
		t.Fatal(err)
	}
	allow := true
	handler, err := New(Options{
		DevURL: "http://127.0.0.1:1",
		AddonUI: func(_ context.Context, name string) (*AddonUIFiles, error) {
			if name != "worksuite" {
				return nil, nil
			}
			return &AddonUIFiles{URL: base, Transport: http.DefaultTransport}, nil
		},
		ShareTokenLimiter: func(string) bool { return allow },
		ClientIP:          func(*http.Request) string { return "203.0.113.99" },
	})
	if err != nil {
		t.Fatal(err)
	}

	// POST to non-static handler forwards body, Content-Type, X-Railgrid-Share-Token and strips Cookie/Authorization.
	req := httptest.NewRequest(http.MethodPost, "http://console"+AddonsPrefix+"worksuite/submit", strings.NewReader(`{"ok":1}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(ShareTokenHeader, "tok-post")
	req.Header.Set("Cookie", "session=secret")
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || rec.Body.String() != `{"echo":{"ok":1}}` {
		t.Fatalf("POST /addons submit: %d %q", rec.Code, rec.Body.String())
	}
	mu.Lock()
	gotPostHeaders := seenHeaders
	mu.Unlock()
	if gotPostHeaders.Get("Content-Type") != "application/json" || gotPostHeaders.Get(ShareTokenHeader) != "tok-post" ||
		gotPostHeaders.Get("Cookie") != "" || gotPostHeaders.Get("Authorization") != "" {
		t.Fatalf("upstream headers: %v", gotPostHeaders)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" ||
		rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("Content-Security-Policy") != shareDataCSP {
		t.Fatalf("POST /addons response headers: %v", rec.Header())
	}

	// Static assets refuse POST with 405 before reaching upstream.
	for _, asset := range []string{"main.js", "chunk.js", "styles.css", "index.html", "icon.svg", "bundle.wasm"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://console"+AddonsPrefix+"worksuite/"+asset, strings.NewReader(`{}`)))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("POST /addons/worksuite/%s: %d Allow=%q, want 405 Allow=GET, HEAD", asset, rec.Code, rec.Header().Get("Allow"))
		}
	}

	// GET-only handler returns 405; add-on 422 is preserved; raw kcp Status JSON is sanitized to 404.
	getOnlyRec := httptest.NewRecorder()
	handler.ServeHTTP(getOnlyRec, httptest.NewRequest(http.MethodPost, "http://console"+AddonsPrefix+"worksuite/get-only", strings.NewReader(`{}`)))
	if getOnlyRec.Code != http.StatusMethodNotAllowed || getOnlyRec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST get-only: %d Allow=%q, want 405", getOnlyRec.Code, getOnlyRec.Header().Get("Allow"))
	}

	valErrRec := httptest.NewRecorder()
	handler.ServeHTTP(valErrRec, httptest.NewRequest(http.MethodPost, "http://console"+AddonsPrefix+"worksuite/validate-err", strings.NewReader(`{}`)))
	if valErrRec.Code != http.StatusUnprocessableEntity || !strings.Contains(valErrRec.Body.String(), "invalid email") {
		t.Fatalf("POST validate-err: %d %q, want 422", valErrRec.Code, valErrRec.Body.String())
	}

	unknownRec := httptest.NewRecorder()
	handler.ServeHTTP(unknownRec, httptest.NewRequest(http.MethodPost, "http://console"+AddonsPrefix+"worksuite/unknown", strings.NewReader(`{}`)))
	if unknownRec.Code != http.StatusNotFound || strings.Contains(unknownRec.Body.String(), "Status") || strings.Contains(unknownRec.Body.String(), "kcp") {
		t.Fatalf("POST unknown: %d %q, want sanitized 404", unknownRec.Code, unknownRec.Body.String())
	}

	// Body > 4 MiB returns 413.
	tooBig := bytes.Repeat([]byte("a"), int(virtualworkspace.MaxUIRouteBodyBytes)+1)
	bigRec := httptest.NewRecorder()
	handler.ServeHTTP(bigRec, httptest.NewRequest(http.MethodPost, "http://console"+AddonsPrefix+"worksuite/submit", bytes.NewReader(tooBig)))
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST /addons >4MiB: %d, want 413", bigRec.Code)
	}

	// POST is rate-limited even without X-Railgrid-Share-Token.
	allow = false
	rlRec := httptest.NewRecorder()
	handler.ServeHTTP(rlRec, httptest.NewRequest(http.MethodPost, "http://console"+AddonsPrefix+"worksuite/submit", strings.NewReader(`{}`)))
	if rlRec.Code != http.StatusTooManyRequests || rlRec.Header().Get("Retry-After") != "1" ||
		rlRec.Header().Get("Cache-Control") != "no-store" || rlRec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("rate-limited POST /addons: %d headers=%v", rlRec.Code, rlRec.Header())
	}
}

type hubOnlyReviews struct{}

func (hubOnlyReviews) TokenReview(_ context.Context, _ string, review *authenticationv1.TokenReview) error {
	if review.Spec.Token == "hub-admin" {
		review.Status = authenticationv1.TokenReviewStatus{
			Authenticated: true,
			User:          authenticationv1.UserInfo{Username: "system:hub"},
		}
	}
	return nil
}

func (hubOnlyReviews) SubjectAccessReview(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
	review.Status.Allowed = review.Spec.User == "system:hub"
	return nil
}

// TestPublicHandlersEndToEndWithWorkspaces wires portal.New directly in front
// of a real virtualworkspace.Workspaces server to verify end-to-end GET/POST,
// 405 on GET-only handlers, 413 over MaxBodyBytes, and raw Kubernetes Status
// JSON suppression on unknown paths.
func TestPublicHandlersEndToEndWithWorkspaces(t *testing.T) {
	t.Parallel()
	certs, err := vwtest.Generate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vwServer, err := virtualworkspace.New(virtualworkspace.Options{
		Name:         "intake",
		ClientCAFile: certs.CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			virtualworkspace.Workspaces("intake", http.NotFoundHandler(), virtualworkspace.WorkspacesOptions{
				Group:    "intake.example.com",
				Reviewer: virtualworkspace.NewReviewer(hubOnlyReviews{}),
				UI: fstest.MapFS{
					"main.js":       {Data: []byte("console.log('secret')")},
					"main.js.map":   {Data: []byte(`{"version":3}`)},
					"index.html":    {Data: []byte("<html>secret</html>")},
					"styles.css":    {Data: []byte("body{}")},
					"module.wasm":   {Data: []byte("wasm-bytes")},
					"manifest.json": {Data: []byte(`{"secret":true}`)},
					"LICENSE":       {Data: []byte("extensionless-static-file")},
				},
				UIHandlers: map[string]http.Handler{
					"get-only": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						_, _ = w.Write([]byte("hello"))
					}),
				},
				UIRoutes: map[string]virtualworkspace.UIRoute{
					"submit": {
						Methods:        []string{http.MethodPost},
						MaxBodyBytes:   64,
						RateLimitClass: virtualworkspace.RateLimitClassStrict,
						Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							body, err := io.ReadAll(r.Body)
							if err != nil {
								var maxErr *http.MaxBytesError
								if errors.As(err, &maxErr) {
									http.Error(w, "too big", http.StatusRequestEntityTooLarge)
									return
								}
								http.Error(w, err.Error(), http.StatusBadRequest)
								return
							}
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusCreated)
							_, _ = w.Write(body)
						}),
					},
				},
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(vwServer.Handler())
	t.Cleanup(upstream.Close)

	base, err := url.Parse(upstream.URL + "/clusters/addonowncluster/apis/intake.example.com/v1/ui")
	if err != nil {
		t.Fatal(err)
	}
	asHub := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer hub-admin")
		return http.DefaultTransport.RoundTrip(r)
	})
	portalHandler, err := New(Options{
		DevURL: "http://127.0.0.1:1",
		PublicHandlerUI: func(_ context.Context, org, addonName string) (*AddonUIFiles, error) {
			if org == "org1" && addonName == "addon-intake" {
				return &AddonUIFiles{URL: base, Transport: asHub}, nil
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// GET on GET-only handler -> 200; POST on GET-only handler -> 405 with Allow: GET, HEAD.
	rec := httptest.NewRecorder()
	portalHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://console/public/org1/addon-intake/get-only", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "hello" {
		t.Fatalf("GET get-only: %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	portalHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://console/public/org1/addon-intake/get-only", strings.NewReader(`{}`)))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST get-only: %d Allow=%q, want 405 Allow=GET, HEAD", rec.Code, rec.Header().Get("Allow"))
	}

	// POST on submit -> 201; POST over 64 bytes -> 413; GET on submit -> 405 with Allow: POST.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://console/public/org1/addon-intake/submit", strings.NewReader(`{"ok":true}`))
	req.Header.Set("Content-Type", "application/json")
	portalHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || rec.Body.String() != `{"ok":true}` {
		t.Fatalf("POST submit: %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	portalHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://console/public/org1/addon-intake/submit", bytes.NewReader(bytes.Repeat([]byte("x"), 65))))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST submit >64B: %d, want 413", rec.Code)
	}
	rec = httptest.NewRecorder()
	portalHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://console/public/org1/addon-intake/submit", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
		t.Fatalf("GET submit: %d Allow=%q, want 405 Allow=POST", rec.Code, rec.Header().Get("Allow"))
	}

	// POST on unknown route triggers virtualworkspace Authorize 403 kcp Status JSON; portal suppresses Status JSON and returns 404.
	rec = httptest.NewRecorder()
	portalHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://console/public/org1/addon-intake/does-not-exist", strings.NewReader(`{}`)))
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Status") || strings.Contains(rec.Body.String(), "not served by this add-on") {
		t.Fatalf("POST unknown route: %d %q, want sanitized 404", rec.Code, rec.Body.String())
	}

	// main.js, static assets (.map/.html/.css/.wasm/.json), and even extensionless static UI.Files (LICENSE) are NEVER served on /public/.
	for _, staticFile := range []string{"main.js", "main.js.map", "index.html", "styles.css", "module.wasm", "manifest.json", "LICENSE"} {
		rec = httptest.NewRecorder()
		portalHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://console/public/org1/addon-intake/"+staticFile, nil))
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), "extensionless") {
			t.Fatalf("GET %s on /public: %d %q, want 404", staticFile, rec.Code, rec.Body.String())
		}
	}

	// End-to-end strict RateLimitClass enforcement propagates 429 through portal.
	// (2 prior POSTs hit submit above: 201 and 413; 3 more succeed and the 6th hits 429.)
	saw429 := false
	for i := 0; i < 6; i++ {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "http://console/public/org1/addon-intake/submit", strings.NewReader(`{"i":1}`))
		req.Header.Set("Content-Type", "application/json")
		portalHandler.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			saw429 = true
			if rec.Header().Get("Retry-After") != "1" || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
				t.Fatalf("propagated 429 headers: %v", rec.Header())
			}
			break
		}
	}
	if !saw429 {
		t.Fatal("expected strict RateLimitClass to trigger 429 end-to-end through portal")
	}
}

func gzipString(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestCompressedKubeStatusJSONSanitized verifies that browser Accept-Encoding: gzip
// cannot bypass Kubernetes/kcp Status JSON sanitization on /public/ or POST /addons/,
// both via transparent http.Transport decompression and via defense-in-depth gzip/unknown
// Content-Encoding inspection inside ModifyResponse.
func TestCompressedKubeStatusJSONSanitized(t *testing.T) {
	t.Parallel()
	const kcpStatus = `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"secret kcp internal detail","reason":"Forbidden","code":403}`
	gzipStatus := gzipString(t, kcpStatus)
	gzipAddonErr := gzipString(t, `{"error":"invalid field"}`)

	var (
		mu              sync.Mutex
		sawIfNoneMatch  string
		sawRange        string
		sawAcceptEncVal string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sawIfNoneMatch = r.Header.Get("If-None-Match")
		sawRange = r.Header.Get("Range")
		sawAcceptEncVal = r.Header.Get("Accept-Encoding")
		mu.Unlock()

		switch {
		case strings.HasSuffix(r.URL.Path, "/kcp-gzip"):
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write(gzipStatus)
		case strings.HasSuffix(r.URL.Path, "/kcp-br"):
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "br")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("raw-brotli-secret"))
		case strings.HasSuffix(r.URL.Path, "/addon-gzip-422"):
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write(gzipAddonErr)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}
	}))
	t.Cleanup(upstream.Close)

	base, err := url.Parse(upstream.URL + "/clusters/root:org1:addon-1/apis/intake.example.com/v1/ui")
	if err != nil {
		t.Fatal(err)
	}
	// Transport with DisableCompression forces raw Content-Encoding: gzip into ModifyResponse
	// to also test the defense-in-depth gzip inspector directly.
	rawTransport := http.DefaultTransport.(*http.Transport).Clone()
	rawTransport.DisableCompression = true
	t.Cleanup(rawTransport.CloseIdleConnections)

	for _, tc := range []struct {
		name      string
		transport http.RoundTripper
	}{
		{name: "default-transport", transport: http.DefaultTransport},
		{name: "raw-compressed-response", transport: rawTransport},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, err := New(Options{
				DevURL: "http://127.0.0.1:1",
				AddonUI: func(_ context.Context, name string) (*AddonUIFiles, error) {
					if name != "worksuite" {
						return nil, nil
					}
					return &AddonUIFiles{URL: base, Transport: tc.transport}, nil
				},
				PublicHandlerUI: func(_ context.Context, org, name string) (*AddonUIFiles, error) {
					if org != "org1" || name != "addon-1" {
						return nil, nil
					}
					return &AddonUIFiles{URL: base, Transport: tc.transport}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			for _, reqCase := range []struct {
				method, target string
			}{
				{http.MethodGet, "http://console" + PublicHandlersPrefix + "org1/addon-1/kcp-gzip"},
				{http.MethodPost, "http://console" + PublicHandlersPrefix + "org1/addon-1/kcp-gzip"},
				{http.MethodPost, "http://console" + AddonsPrefix + "worksuite/kcp-gzip"},
			} {
				req := httptest.NewRequest(reqCase.method, reqCase.target, strings.NewReader(`{}`))
				req.Header.Set("Accept-Encoding", "gzip")
				req.Header.Set("If-None-Match", `W/"123"`)
				req.Header.Set("Range", "bytes=0-10")
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)

				if rec.Code != http.StatusNotFound {
					t.Errorf("%s %s: status = %d, want 404 (body=%q)", reqCase.method, reqCase.target, rec.Code, rec.Body.String())
				}
				if rec.Header().Get("Content-Encoding") != "" {
					t.Errorf("%s %s: Content-Encoding = %q, want empty", reqCase.method, reqCase.target, rec.Header().Get("Content-Encoding"))
				}
				if strings.Contains(rec.Body.String(), "Status") || strings.Contains(rec.Body.String(), "secret") {
					t.Errorf("%s %s: leaked kcp Status body %q", reqCase.method, reqCase.target, rec.Body.String())
				}
				if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
					t.Errorf("%s %s: missing public hardening headers: %v", reqCase.method, reqCase.target, rec.Header())
				}
				mu.Lock()
				inm, rng, ae := sawIfNoneMatch, sawRange, sawAcceptEncVal
				mu.Unlock()
				if inm != "" || rng != "" {
					t.Errorf("%s %s: validator headers leaked upstream: If-None-Match=%q Range=%q", reqCase.method, reqCase.target, inm, rng)
				}
				if tc.name == "raw-compressed-response" && ae != "" {
					t.Errorf("%s %s: browser Accept-Encoding forwarded upstream as %q, want omitted", reqCase.method, reqCase.target, ae)
				}
			}

			// Unknown Content-Encoding (br) on 403 fails closed to sanitized 404.
			brReq := httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-1/kcp-br", strings.NewReader(`{}`))
			brReq.Header.Set("Accept-Encoding", "br")
			brRec := httptest.NewRecorder()
			handler.ServeHTTP(brRec, brReq)
			if brRec.Code != http.StatusNotFound || strings.Contains(brRec.Body.String(), "secret") || brRec.Header().Get("Content-Encoding") != "" {
				t.Errorf("unknown encoding 403: code=%d ce=%q body=%q, want sanitized 404", brRec.Code, brRec.Header().Get("Content-Encoding"), brRec.Body.String())
			}

			// Genuine gzipped add-on 422 JSON error is preserved cleanly.
			errReq := httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-1/addon-gzip-422", strings.NewReader(`{}`))
			errReq.Header.Set("Accept-Encoding", "gzip")
			errRec := httptest.NewRecorder()
			handler.ServeHTTP(errRec, errReq)
			if errRec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("addon gzipped 422: code=%d, want 422", errRec.Code)
			}
			body := errRec.Body.Bytes()
			if errRec.Header().Get("Content-Encoding") == "gzip" {
				zr, err := gzip.NewReader(bytes.NewReader(body))
				if err != nil {
					t.Fatalf("gunzip preserved 422: %v", err)
				}
				body, err = io.ReadAll(zr)
				_ = zr.Close()
				if err != nil {
					t.Fatalf("read gunzipped 422: %v", err)
				}
			}
			if string(body) != `{"error":"invalid field"}` {
				t.Fatalf("addon gzipped 422 body = %q, want {\"error\":\"invalid field\"}", string(body))
			}
		})
	}
}

// TestPublicWebhookHeadersForwardedAndSensitiveHeadersStripped verifies that
// webhook signature and delivery headers pass through /public/ and POST /addons/
// while sensitive credential, proxy-spoofing, hop-by-hop, and internal signal
// headers are strictly stripped, and that uncompressed 4xx bodies > 64 KiB fail
// closed cleanly.
func TestPublicWebhookHeadersForwardedAndSensitiveHeadersStripped(t *testing.T) {
	t.Parallel()
	var (
		mu      sync.Mutex
		lastHdr http.Header
	)
	bigStatusBody := `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"` + strings.Repeat("secret-", 12000) + `"}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastHdr = r.Header.Clone()
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/big-403") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(bigStatusBody))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"verified":true}`))
	}))
	t.Cleanup(upstream.Close)

	base, err := url.Parse(upstream.URL + "/clusters/root:org1:addon-1/apis/hooks.example.com/v1/ui")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := New(Options{
		DevURL: "http://127.0.0.1:1",
		AddonUI: func(_ context.Context, name string) (*AddonUIFiles, error) {
			if name == "worksuite" {
				return &AddonUIFiles{URL: base, Transport: http.DefaultTransport}, nil
			}
			return nil, nil
		},
		PublicHandlerUI: func(_ context.Context, org, name string) (*AddonUIFiles, error) {
			if org == "org1" && name == "addon-1" {
				return &AddonUIFiles{URL: base, Transport: http.DefaultTransport}, nil
			}
			return nil, nil
		},
		ClientIP: func(*http.Request) string { return "198.51.100.77" },
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{
		"http://console" + PublicHandlersPrefix + "org1/addon-1/webhook",
		"http://console" + AddonsPrefix + "worksuite/webhook",
	} {
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"event":"invoice.paid"}`))
		// Legitimate webhook / delivery / capability headers that MUST be forwarded:
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Stripe-Signature", "t=1700000000,v1=deadbeef")
		req.Header.Set("X-Hub-Signature-256", "sha256=abcdef123456")
		req.Header.Set("X-GitHub-Event", "push")
		req.Header.Set("X-Slack-Signature", "v0=slackhash")
		req.Header.Set("X-Slack-Request-Timestamp", "1700000000")
		req.Header.Set("Svix-Id", "msg_123")
		req.Header.Set("Svix-Timestamp", "1700000000")
		req.Header.Set("Svix-Signature", "v1,sig")
		req.Header.Set("Idempotency-Key", "idem-42")
		req.Header.Set(ShareTokenHeader, "share-cap-1")
		// Sensitive / spoofable / hop-by-hop headers that MUST be stripped:
		req.Header.Set("Cookie", "session=secret-cookie")
		req.Header.Set("Authorization", "Bearer secret-jwt")
		req.Header.Set("Proxy-Authorization", "Basic secret")
		req.Header.Set("X-Remote-User", "system:admin")
		req.Header.Set("X-Remote-Group", "system:masters")
		req.Header.Set("X-Remote-Extra-Email", "forged@example.com")
		req.Header.Set("Impersonate-User", "root")
		req.Header.Set("X-Forwarded-For", "1.2.3.4")
		req.Header.Set("X-Forwarded-Host", "evil.example.com")
		req.Header.Set("X-Real-IP", "1.2.3.4")
		req.Header.Set("Forwarded", "for=1.2.3.4")
		req.Header.Set("Connection", "X-Custom-Hop")
		req.Header.Set("X-Custom-Hop", "drop-me")
		req.Header.Set("X-Railgrid-Client-IP", "9.9.9.9")
		req.Header.Set("X-Railgrid-Public-Route", "false")
		req.Header.Set("X-Railgrid-Turn-Token", "turn-secret")
		req.Header.Set("X-Railgrid-App-Identity", "forged-app")
		req.Header.Set("X-Railgrid-Workspace", "forged-ws")
		req.Header.Set("X-Kcp-Virtual-Resource-Hops", "99")
		req.Header.Set("X-Kubernetes-Sharded-Request", "true")

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s: %d %q, want 200", target, rec.Code, rec.Body.String())
		}
		mu.Lock()
		got := lastHdr
		mu.Unlock()

		for k, want := range map[string]string{
			"Content-Type":              "application/json",
			"Stripe-Signature":          "t=1700000000,v1=deadbeef",
			"X-Hub-Signature-256":       "sha256=abcdef123456",
			"X-GitHub-Event":            "push",
			"X-Slack-Signature":         "v0=slackhash",
			"X-Slack-Request-Timestamp": "1700000000",
			"Svix-Id":                   "msg_123",
			"Svix-Timestamp":            "1700000000",
			"Svix-Signature":            "v1,sig",
			"Idempotency-Key":           "idem-42",
			ShareTokenHeader:            "share-cap-1",
		} {
			if got.Get(k) != want {
				t.Errorf("%s: header %s = %q, want %q", target, k, got.Get(k), want)
			}
		}
		for _, stripped := range []string{
			"Cookie", "Authorization", "Proxy-Authorization",
			"X-Remote-User", "X-Remote-Group", "X-Remote-Extra-Email",
			"Impersonate-User", "X-Forwarded-For", "X-Forwarded-Host",
			"X-Real-IP", "Forwarded", "X-Custom-Hop",
			"X-Railgrid-Turn-Token", "X-Railgrid-App-Identity", "X-Railgrid-Workspace",
			"X-Kcp-Virtual-Resource-Hops", "X-Kubernetes-Sharded-Request",
		} {
			if v := got.Get(stripped); v != "" {
				t.Errorf("%s: sensitive header %s leaked upstream as %q", target, stripped, v)
			}
		}
		// Hub overwrites X-Railgrid-Client-IP with the resolved IP (never the spoofed 9.9.9.9).
		if got.Get(virtualworkspace.ClientIPHeader) != "198.51.100.77" {
			t.Errorf("%s: %s = %q, want 198.51.100.77", target, virtualworkspace.ClientIPHeader, got.Get(virtualworkspace.ClientIPHeader))
		}
		wantPublicHeader := ""
		if strings.Contains(target, PublicHandlersPrefix) {
			wantPublicHeader = "true"
		}
		if got.Get(virtualworkspace.PublicRouteHeader) != wantPublicHeader {
			t.Errorf("%s: %s = %q, want %q", target, virtualworkspace.PublicRouteHeader, got.Get(virtualworkspace.PublicRouteHeader), wantPublicHeader)
		}
	}

	// Uncompressed 4xx body > 64 KiB fails closed to sanitized 404 (matching gzip path).
	bigRec := httptest.NewRecorder()
	handler.ServeHTTP(bigRec, httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-1/big-403", strings.NewReader(`{}`)))
	if bigRec.Code != http.StatusNotFound || strings.Contains(bigRec.Body.String(), "secret") || strings.Contains(bigRec.Body.String(), "Status") {
		t.Fatalf("oversized uncompressed 403: code=%d len=%d, want sanitized 404", bigRec.Code, bigRec.Body.Len())
	}
}

// TestAddonUIGetPublicRouteClientIPAnd429Propagation verifies that GET /addons/<core-addon>/<route>
// stamps hub-resolved X-Railgrid-Client-IP (isolating per-IP strict rate-limit buckets over kcp
// mTLS) and preserves upstream 429 Too Many Requests + Retry-After + Cache-Control: no-store +
// X-Robots-Tag: noindex, nofollow rather than rewriting 429 to 404.
func TestAddonUIGetPublicRouteClientIPAnd429Propagation(t *testing.T) {
	t.Parallel()
	certs, err := vwtest.Generate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vwServer, err := virtualworkspace.New(virtualworkspace.Options{
		Name:         "worksuite",
		ClientCAFile: certs.CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			virtualworkspace.Workspaces("worksuite", http.NotFoundHandler(), virtualworkspace.WorkspacesOptions{
				Group:    "worksuite.railgrid.ai",
				Reviewer: virtualworkspace.NewReviewer(hubOnlyReviews{}),
				UI:       fstest.MapFS{"main.js": {Data: []byte("bundle")}},
				UIRoutes: map[string]virtualworkspace.UIRoute{
					"strict-share": {
						Methods:        []string{http.MethodGet, http.MethodHead},
						RateLimitClass: virtualworkspace.RateLimitClassStrict,
						Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
							w.Header().Set("Content-Type", "application/json")
							_, _ = w.Write([]byte(`{"ok":true}`))
						}),
					},
				},
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate kcp forwarding to vwServer over kcp-vouched mTLS (setting X-Remote-User)
	// while recording the X-Railgrid-Client-IP forwarded by portal on GET /addons/.
	var (
		mu            sync.Mutex
		seenClientIPs []string
		vwHandler     = vwServer.Handler()
		currentClient = "203.0.113.10"
	)
	kcpBridge := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		seenClientIPs = append(seenClientIPs, r.Header.Get(virtualworkspace.ClientIPHeader))
		mu.Unlock()
		req := r.Clone(r.Context())
		req.RemoteAddr = "10.0.0.2:4444"
		certs.Vouch(req)
		req.Header.Set("X-Remote-User", "system:hub")
		rec := httptest.NewRecorder()
		vwHandler.ServeHTTP(rec, req)
		return rec.Result(), nil
	})

	base, err := url.Parse("https://kcp.internal/clusters/addonowncluster/apis/worksuite.railgrid.ai/v1alpha1/ui")
	if err != nil {
		t.Fatal(err)
	}
	portalHandler, err := New(Options{
		DevURL: "http://127.0.0.1:1",
		AddonUI: func(_ context.Context, name string) (*AddonUIFiles, error) {
			if name == "worksuite" {
				return &AddonUIFiles{URL: base, Transport: kcpBridge}, nil
			}
			return nil, nil
		},
		ClientIP: func(*http.Request) string {
			mu.Lock()
			defer mu.Unlock()
			return currentClient
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Client 1 exhausts strict burst (5) on GET /addons/worksuite/strict-share and receives 429 + Retry-After: 1.
	saw429 := false
	for i := 0; i < 10; i++ {
		req := httptest.NewRequest(http.MethodGet, "http://console"+AddonsPrefix+"worksuite/strict-share", nil)
		// Spoofed X-Railgrid-Client-IP on GET /addons/ must be ignored/overwritten by hub.
		req.Header.Set(virtualworkspace.ClientIPHeader, "9.9.9.9")
		rec := httptest.NewRecorder()
		portalHandler.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			saw429 = true
			if rec.Header().Get("Retry-After") != "1" ||
				rec.Header().Get("Cache-Control") != "no-store" ||
				rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
				t.Fatalf("GET /addons 429 headers = %v, want Retry-After=1, no-store, noindex", rec.Header())
			}
			break
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /addons/worksuite/strict-share attempt %d: code=%d %q, want 200 or 429", i+1, rec.Code, rec.Body.String())
		}
	}
	if !saw429 {
		t.Fatal("expected GET /addons/worksuite/strict-share to propagate 429 after exhausting strict burst")
	}

	// Client 2 gets its own isolated bucket via hub-stamped X-Railgrid-Client-IP and succeeds with 200.
	mu.Lock()
	currentClient = "203.0.113.11"
	mu.Unlock()
	rec2 := httptest.NewRecorder()
	portalHandler.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "http://console"+AddonsPrefix+"worksuite/strict-share", nil))
	if rec2.Code != http.StatusOK || rec2.Body.String() != `{"ok":true}` {
		t.Fatalf("client 2 GET /addons/worksuite/strict-share: code=%d %q, want 200 (isolated bucket)", rec2.Code, rec2.Body.String())
	}

	mu.Lock()
	ips := append([]string(nil), seenClientIPs...)
	mu.Unlock()
	if len(ips) < 2 || ips[0] != "203.0.113.10" || ips[len(ips)-1] != "203.0.113.11" {
		t.Fatalf("seenClientIPs = %v, want hub-resolved IPs 203.0.113.10 then 203.0.113.11", ips)
	}
}

func TestPublicHandlerLimiterTenantIsolation(t *testing.T) {
	t.Parallel()
	base, err := url.Parse("https://kcp.internal/clusters/root:org:addon/apis/intake.example.com/v1/ui")
	if err != nil {
		t.Fatal(err)
	}
	asHub := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
		}, nil
	})
	limiter := ratelimit.NewIPRateLimiter(time.Minute, 2)
	handler, err := New(Options{
		DevURL: "http://127.0.0.1:1",
		PublicHandlerUI: func(_ context.Context, org, addonName string) (*AddonUIFiles, error) {
			if (org == "org1" || org == "org2") && addonName == "addon-intake" {
				return &AddonUIFiles{URL: base, Transport: asHub}, nil
			}
			return nil, nil
		},
		PublicHandlerLimiter: limiter.Allow,
		ClientIP:             func(*http.Request) string { return "198.51.100.42" },
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-intake/hook", strings.NewReader(`{}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("org1 request %d: got %d, want 200", i+1, rec.Code)
		}
	}
	rec429 := httptest.NewRecorder()
	handler.ServeHTTP(rec429, httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-intake/hook", strings.NewReader(`{}`)))
	if rec429.Code != http.StatusTooManyRequests {
		t.Fatalf("org1 request 3: got %d, want 429", rec429.Code)
	}
	recOrg2 := httptest.NewRecorder()
	handler.ServeHTTP(recOrg2, httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org2/addon-intake/hook", strings.NewReader(`{}`)))
	if recOrg2.Code != http.StatusOK {
		t.Fatalf("org2 request from same shared IP: got %d, want 200 (tenant-isolated bucket)", recOrg2.Code)
	}
}

func TestPublicHandlerUnknownTargetFloodBounded(t *testing.T) {
	t.Parallel()
	base, err := url.Parse("https://kcp.internal/clusters/root:org:addon/apis/intake.example.com/v1/ui")
	if err != nil {
		t.Fatal(err)
	}
	asHub := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
		}, nil
	})

	t.Run("public unknown org rotation", func(t *testing.T) {
		t.Parallel()
		var (
			resolveCalls atomic.Int32
			limiterMu    sync.Mutex
			limiterKeys  []string
		)
		lookupLimiter := ratelimit.NewIPRateLimiter(time.Minute, 3)
		handler, err := New(Options{
			DevURL: "http://127.0.0.1:1",
			PublicHandlerUI: func(_ context.Context, org, addonName string) (*AddonUIFiles, error) {
				if org == "org1" && addonName == "addon-intake" {
					return &AddonUIFiles{URL: base, Transport: asHub}, nil
				}
				resolveCalls.Add(1)
				return nil, nil
			},
			PublicLookupLimiter: lookupLimiter.Allow,
			PublicHandlerLimiter: func(key string) bool {
				limiterMu.Lock()
				limiterKeys = append(limiterKeys, key)
				limiterMu.Unlock()
				return true
			},
			ClientIP: func(*http.Request) string { return "198.51.100.50" },
		})
		if err != nil {
			t.Fatal(err)
		}

		// Warm cache for the legitimate tenant using one lookup token.
		warmRec := httptest.NewRecorder()
		handler.ServeHTTP(warmRec, httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-intake/hook", strings.NewReader(`{}`)))
		if warmRec.Code != http.StatusOK {
			t.Fatalf("warm valid org1: got %d, want 200", warmRec.Code)
		}
		limiterMu.Lock()
		limiterKeys = nil
		limiterMu.Unlock()

		saw429 := 0
		for i := 0; i < 25; i++ {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"o"+strconv.Itoa(i)+"/addon-x/hook", strings.NewReader(`{}`)))
			if rec.Code == http.StatusTooManyRequests {
				saw429++
				if rec.Header().Get("Retry-After") != "1" ||
					rec.Header().Get("Cache-Control") != "no-store" ||
					rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
					t.Fatalf("429 headers = %v", rec.Header())
				}
			} else if rec.Code != http.StatusNotFound {
				t.Fatalf("unknown org %d: got %d, want 404 or 429", i, rec.Code)
			}
		}
		if got := resolveCalls.Load(); got > 2 {
			t.Fatalf("unknown org resolve calls = %d, want <= 2 (remaining burst after warming org1)", got)
		}
		if saw429 == 0 {
			t.Fatal("expected 429s under unknown org rotation flood")
		}
		limiterMu.Lock()
		unknownLimiterCalls := len(limiterKeys)
		limiterMu.Unlock()
		if unknownLimiterCalls != 0 {
			t.Fatalf("PublicHandlerLimiter called %d times for unknown orgs, want 0", unknownLimiterCalls)
		}

		// Cached valid org still succeeds via its isolated bucket even after unknown-lookup burst is exhausted.
		validRec := httptest.NewRecorder()
		handler.ServeHTTP(validRec, httptest.NewRequest(http.MethodPost, "http://console"+PublicHandlersPrefix+"org1/addon-intake/hook", strings.NewReader(`{}`)))
		if validRec.Code != http.StatusOK {
			t.Fatalf("cached valid org1 after flood: got %d, want 200", validRec.Code)
		}
	})

	t.Run("core addons POST unknown rotation", func(t *testing.T) {
		t.Parallel()
		var (
			resolveCalls atomic.Int32
			limiterCalls atomic.Int32
		)
		lookupLimiter := ratelimit.NewIPRateLimiter(time.Minute, 3)
		handler, err := New(Options{
			DevURL: "http://127.0.0.1:1",
			AddonUI: func(_ context.Context, _ string) (*AddonUIFiles, error) {
				resolveCalls.Add(1)
				return nil, nil
			},
			PublicLookupLimiter: lookupLimiter.Allow,
			PublicHandlerLimiter: func(_ string) bool {
				limiterCalls.Add(1)
				return true
			},
			ClientIP: func(*http.Request) string { return "198.51.100.51" },
		})
		if err != nil {
			t.Fatal(err)
		}
		saw429 := 0
		for i := 0; i < 25; i++ {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://console"+AddonsPrefix+"unknown"+strconv.Itoa(i)+"/hook", strings.NewReader(`{}`)))
			if rec.Code == http.StatusTooManyRequests {
				saw429++
			} else if rec.Code != http.StatusNotFound {
				t.Fatalf("unknown core addon %d: got %d, want 404 or 429", i, rec.Code)
			}
		}
		if got := resolveCalls.Load(); got > 3 {
			t.Fatalf("unknown core addon resolve calls = %d, want <= 3", got)
		}
		if saw429 == 0 {
			t.Fatal("expected 429s under unknown core addon POST flood")
		}
		if got := limiterCalls.Load(); got != 0 {
			t.Fatalf("PublicHandlerLimiter called %d times for unknown core addons, want 0", got)
		}
	})
}
