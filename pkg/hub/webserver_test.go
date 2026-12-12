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

package hub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestWebHandler: what the hub's public address answers, path by path. The
// sign-in and the app sign-in are one handler, the MCP endpoints another,
// everything else is the console, and the webhook's prefix is not the
// console's to answer.
func TestWebHandler(t *testing.T) {
	t.Parallel()
	named := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(name)) })
	}
	handler := webHandler(nil, webHandlers{authentication: named("authentication"), mcp: named("mcp"), console: named("console")})

	for path, want := range map[string]string{
		"/":                                    "console",
		"/login":                               "console",
		"/addons/edges/main.js":                "console",
		"/organization-addons/o1/a/d/main.js":  "console",
		"/mcp-app-sandbox.html":                "console",
		"/app-access":                          "console",
		"/services/authentication/config":      "authentication",
		"/services/authentication":             "authentication",
		"/auth/apps/identity/jwks":             "authentication",
		"/auth/apps":                           "authentication",
		"/services/mcp/clusters/abc/mcp":       "mcp",
		"/services/mcp":                        "mcp",
		"/services/authenticationx":            "console",
		"/services/mcpx":                       "console",
		"/services/tenancy/clusters/root/apis": "console",
		"/healthz":                             "ok",
		"/readyz":                              "ok",
		"/livez":                               "ok",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://console.example"+path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("%s: %d %q, want 200 %q", path, rec.Code, rec.Body.String(), want)
		}
	}
	// Impersonate-* headers are refused on every path, by whoever sends them.
	for _, path := range []string{"/", "/services/authentication/config", "/services/mcp/clusters/abc/mcp", "/services/billing/webhook"} {
		req := httptest.NewRequest(http.MethodGet, "https://console.example"+path, nil)
		req.Header.Set("Impersonate-User", "someone")
		req.Header.Set("Authorization", "Bearer x")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "impersonate") {
			t.Errorf("%s with Impersonate-User: %d %q, want 403 refusing impersonation", path, rec.Code, rec.Body.String())
		}
	}
	// Under the webhook's prefix only the webhook itself is anything.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://console.example/services/billing/other", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("/services/billing/other: %d, want 404", rec.Code)
	}
}

// TestWebHandlerWithoutConsole: a hub built without the console still serves
// the sign-in; the console's paths are not found.
func TestWebHandlerWithoutConsole(t *testing.T) {
	t.Parallel()
	auth := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("authentication")) })
	handler := webHandler(nil, webHandlers{authentication: auth, mcp: http.NotFoundHandler()})
	for path, want := range map[string]int{"/": http.StatusNotFound, "/services/authentication/config": http.StatusOK} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://console.example"+path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
}

// TestOriginOf: a public address is an https://host[:port] and nothing more.
func TestOriginOf(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://console.example.com":      "https://console.example.com",
		"https://console.example.com/":     "https://console.example.com",
		"https://127.0.0.1:8443":           "https://127.0.0.1:8443",
		"http://localhost:8443":            "http://localhost:8443",
		"https://console.example.com/path": "",
		"https://user@console.example.com": "",
		"https://console.example.com?x=1":  "",
		"console.example.com":              "",
		"":                                 "",
		"ftp://console.example.com":        "",
	} {
		got, err := originOf(raw)
		if (err != nil) != (want == "") || got != want {
			t.Errorf("originOf(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
}
