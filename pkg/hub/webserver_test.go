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

// TestWebHandler: the hub's public address is the console, its configuration
// and health, and nothing else; every API is kcp's.
func TestWebHandler(t *testing.T) {
	t.Parallel()
	console := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("console")) })
	handler := webHandler("https://api.example.com/", "v1.2.3", false, console)

	for path, want := range map[string]string{
		"/":                                   "console",
		"/login":                              "console",
		"/addons/edges/main.js":               "console",
		"/organization-addons/o1/a/d/main.js": "console",
		"/mcp-app-sandbox.html":               "console",
		"/app-access":                         "console",
		"/servicesx":                          "console",
		"/config.json":                        `{"apiUrl":"https://api.example.com","release":"v1.2.3"}`,
		"/healthz":                            "ok",
		"/readyz":                             "ok",
		"/livez":                              "ok",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://console.example"+path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("%s: %d %q, want 200 %q", path, rec.Code, rec.Body.String(), want)
		}
	}
	// kcp's paths are not the console's: a client that sends them here gets
	// a not-found, not the console's page.
	for _, path := range []string{"/services/authentication/config", "/services/mcp/clusters/abc/mcp", "/services/tenancy/apis", "/clusters/abc/apis/x/v1/things", "/apis", "/api/v1"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://console.example"+path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, rec.Code)
		}
	}
	// Impersonate-* headers are refused on every path, by whoever sends them.
	for _, path := range []string{"/", "/config.json", "/addons/edges/main.js"} {
		req := httptest.NewRequest(http.MethodGet, "https://console.example"+path, nil)
		req.Header.Set("Impersonate-User", "someone")
		req.Header.Set("Authorization", "Bearer x")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "impersonate") {
			t.Errorf("%s with Impersonate-User: %d %q, want 403 refusing impersonation", path, rec.Code, rec.Body.String())
		}
	}
}

// TestWebHandlerWithoutConsole: a hub built without the console still
// answers health and its configuration; the console's paths are not found.
func TestWebHandlerWithoutConsole(t *testing.T) {
	t.Parallel()
	handler := webHandler("https://api.example.com", "dev", false, nil)
	for path, want := range map[string]int{"/": http.StatusNotFound, "/config.json": http.StatusOK, "/readyz": http.StatusOK} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://console.example"+path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
}

// TestWebHandlerConfigWithoutRelease: a build that is no release names none,
// so the console loads the add-ons' scripts from their plain addresses.
func TestWebHandlerConfigWithoutRelease(t *testing.T) {
	t.Parallel()
	for _, release := range []string{"", "dev"} {
		rec := httptest.NewRecorder()
		webHandler("https://api.example.com", release, false, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://console.example/config.json", nil))
		if want := `{"apiUrl":"https://api.example.com"}`; rec.Body.String() != want {
			t.Errorf("release %q: %q, want %q", release, rec.Body.String(), want)
		}
	}
}

func TestWebHandlerConfigTelemetry(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	webHandler("https://api.example.com", "v1.2.3", true, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://console.example/config.json", nil))
	if want := `{"apiUrl":"https://api.example.com","release":"v1.2.3","telemetry":true}`; rec.Body.String() != want {
		t.Errorf("telemetry enabled: %q, want %q", rec.Body.String(), want)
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
