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
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestWithSecurityHeadersAllowsConfiguredFrameSources(t *testing.T) {
	t.Parallel()

	handler := WithSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), "", "https://*.preview.localhost:10443")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	csp := rec.Result().Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-src 'self' https://*.preview.localhost:10443;") {
		t.Fatalf("Content-Security-Policy = %q, want configured preview frame source", csp)
	}
	if !strings.Contains(csp, "img-src 'self' data: blob:;") {
		t.Fatalf("Content-Security-Policy = %q, want in-memory blob images allowed", csp)
	}
}

// The CSP is what stops an injected inline script from running in the portal
// document. Pin
// the exact header so 'unsafe-inline' (or any other widening) cannot creep back
// into script-src unnoticed.
func TestWithSecurityHeadersSetsExactContentSecurityPolicy(t *testing.T) {
	t.Parallel()

	handler := WithSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), "")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	const want = "default-src 'self'; " +
		"frame-src 'self'; " +
		"img-src 'self' data: blob:; " +
		"script-src 'self'; " +
		"style-src 'self' 'unsafe-inline'; " +
		"connect-src 'self'; " +
		"font-src 'self' data:; " +
		"object-src 'none'; " +
		"base-uri 'self'; " +
		"frame-ancestors 'self'"
	if got := rec.Result().Header.Get("Content-Security-Policy"); got != want {
		t.Fatalf("Content-Security-Policy = %q, want %q", got, want)
	}
	if got := rec.Result().Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Result().Header.Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
		t.Fatalf("Referrer-Policy = %q, want strict-origin-when-cross-origin", got)
	}
}

func TestPortalFrameSourcesNormalizesConfiguredSources(t *testing.T) {
	t.Parallel()

	got := portalFrameSources([]string{
		"https://*.preview.localhost:10443, https://preview.example.com",
		"https://preview.example.com",
		"https://*.internal.example.com:9443",
	})
	want := []string{
		"'self'",
		"https://*.preview.localhost:10443",
		"https://preview.example.com",
		"https://*.internal.example.com:9443",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("portalFrameSources() = %#v, want %#v", got, want)
	}
}

func TestPortalFrameSourcesRejectsMalformedSourceList(t *testing.T) {
	t.Parallel()

	got := portalFrameSources([]string{
		"https://*.preview.localhost:10443",
		"https://bad.example; frame-src *",
	})
	want := []string{"'self'", "https://*.preview.localhost:10443"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("portalFrameSources() = %#v, want %#v", got, want)
	}
}

func TestPortalFrameSourcesDefaultsToSelf(t *testing.T) {
	t.Parallel()

	got := portalFrameSources(nil)
	want := []string{"'self'"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("portalFrameSources(nil) = %#v, want %#v", got, want)
	}
}

// The console calls kcp's API on another origin, and nothing else: the API's
// origin is in connect-src, over HTTPS and WebSocket, and an address that is
// not one is not.
func TestWithSecurityHeadersAllowsTheAPIOrigin(t *testing.T) {
	t.Parallel()
	for apiURL, want := range map[string]string{
		"https://api.example.com":       "connect-src 'self' https://api.example.com wss://api.example.com;",
		"https://api.example.com:6443/": "connect-src 'self' https://api.example.com:6443 wss://api.example.com:6443;",
		"http://127.0.0.1:6443":         "connect-src 'self' http://127.0.0.1:6443 ws://127.0.0.1:6443;",
		"":                              "connect-src 'self';",
		"api.example.com":               "connect-src 'self';",
	} {
		handler := WithSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}), apiURL)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if csp := rec.Result().Header.Get("Content-Security-Policy"); !strings.Contains(csp, want) {
			t.Errorf("%q: Content-Security-Policy = %q, want %q in it", apiURL, csp, want)
		}
	}
}

// A private app preview's access gate sends its frame through the hub's
// authorize route on the API host, so the API's origin can be framed; a
// configured source still follows it.
func TestWithSecurityHeadersFramesTheAPIOrigin(t *testing.T) {
	t.Parallel()
	for apiURL, want := range map[string]string{
		"https://api.example.com/":   "frame-src 'self' https://api.example.com https://*.apps.example.com;",
		"http://127.0.0.1:6443":      "frame-src 'self' http://127.0.0.1:6443 https://*.apps.example.com;",
		"":                           "frame-src 'self' https://*.apps.example.com;",
		"api.example.com":            "frame-src 'self' https://*.apps.example.com;",
		"https://apps.example.com:1": "frame-src 'self' https://apps.example.com:1 https://*.apps.example.com;",
	} {
		handler := WithSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}), apiURL, "https://*.apps.example.com")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if csp := rec.Result().Header.Get("Content-Security-Policy"); !strings.Contains(csp, want) {
			t.Errorf("%q: Content-Security-Policy = %q, want %q in it", apiURL, csp, want)
		}
	}
}

func TestWithSecurityHeadersHardensPublicSharePaths(t *testing.T) {
	t.Parallel()
	handler := WithSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), "")

	for _, p := range []string{
		"/s/worksuite/abc1234567890123",
		"/S/worksuite/abc1234567890123",
		"//s/worksuite/abc1234567890123",
		"/./s/worksuite/abc1234567890123",
		"/join/abc1234567890123.def456",
		"/JOIN/abc1234567890123.def456",
		"//join/abc1234567890123.def456",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if got := rec.Result().Header.Get("Referrer-Policy"); got != "no-referrer" {
			t.Fatalf("Referrer-Policy on %s = %q, want no-referrer", p, got)
		}
		if got := rec.Result().Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
			t.Fatalf("X-Robots-Tag on %s = %q, want noindex, nofollow", p, got)
		}
		if got := rec.Result().Header.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control on %s = %q, want no-store", p, got)
		}
	}

	tokenRec := httptest.NewRecorder()
	tokenReq := httptest.NewRequest(http.MethodGet, "/addons/worksuite/public-share", nil)
	tokenReq.Header.Set(ShareTokenHeader, "abc1234567890123")
	handler.ServeHTTP(tokenRec, tokenReq)
	if got := tokenRec.Result().Header.Get("Content-Security-Policy"); got != "default-src 'none'; frame-ancestors 'none'" {
		t.Fatalf("token-bearing CSP = %q, want default-src 'none'; frame-ancestors 'none'", got)
	}
	if got := tokenRec.Result().Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("token-bearing Referrer-Policy = %q, want no-referrer", got)
	}

	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/public/org1/addon1/share"},
		{http.MethodPost, "/public/org1/addon1/submit"},
		{http.MethodGet, "/PUBLIC/org1/addon1/share"},
		{http.MethodGet, "//public/org1/addon1/share"},
		{http.MethodPost, "/addons/worksuite/submit"},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if got := rec.Result().Header.Get("Content-Security-Policy"); got != "default-src 'none'; frame-ancestors 'none'" {
			t.Fatalf("%s %s CSP = %q, want %q", tc.method, tc.path, got, "default-src 'none'; frame-ancestors 'none'")
		}
		if got := rec.Result().Header.Get("Referrer-Policy"); got != "no-referrer" {
			t.Fatalf("%s %s Referrer-Policy = %q, want no-referrer", tc.method, tc.path, got)
		}
	}

	normal := httptest.NewRecorder()
	handler.ServeHTTP(normal, httptest.NewRequest(http.MethodGet, "/settings", nil))
	if got := normal.Result().Header.Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
		t.Fatalf("Referrer-Policy on /settings = %q, want strict-origin-when-cross-origin", got)
	}
	if got := normal.Result().Header.Get("X-Robots-Tag"); got != "" {
		t.Fatalf("X-Robots-Tag on /settings = %q, want empty", got)
	}
	if got := normal.Result().Header.Get("Cache-Control"); got != "" {
		t.Fatalf("Cache-Control on /settings = %q, want empty", got)
	}
}
