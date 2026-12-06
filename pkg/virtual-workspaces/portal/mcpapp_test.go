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
	"regexp"
	"strings"
	"testing"
)

// The proxy document's policy is pinned: every directive is a decision about
// what an operator-reviewed but scripted app may reach once it runs.
func TestMCPAppSandboxSetsItsOwnExactPolicy(t *testing.T) {
	t.Parallel()
	console := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>console</html>")) })
	// Wired as New wires it: the sandbox in front of the console's headers.
	handler := withMCPAppSandbox(WithSecurityHeaders(console))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://kcp"+MCPAppSandboxPath+"?v=1", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != mcpAppSandboxDocument {
		t.Fatalf("sandbox document: %d %q", rec.Code, rec.Body.String())
	}
	const want = "default-src 'none'; " +
		"script-src 'unsafe-inline'; " +
		"style-src 'unsafe-inline'; " +
		"img-src data: blob:; " +
		"font-src data:; " +
		"connect-src 'none'; " +
		"media-src 'none'; " +
		"frame-src about:; " +
		"child-src about:; " +
		"worker-src 'none'; " +
		"manifest-src 'none'; " +
		"object-src 'none'; " +
		"form-action 'none'; " +
		"base-uri 'none'; " +
		"frame-ancestors 'self'; " +
		"sandbox allow-scripts"
	h := rec.Result().Header
	if got := h.Values("Content-Security-Policy"); len(got) != 1 || got[0] != want {
		t.Fatalf("Content-Security-Policy = %q, want only %q", got, want)
	}
	for header, value := range map[string]string{
		"Content-Type":                 "text/html; charset=utf-8",
		"X-Content-Type-Options":       "nosniff",
		"Referrer-Policy":              "no-referrer",
		"Cross-Origin-Resource-Policy": "same-origin",
	} {
		if got := h.Get(header); got != value {
			t.Errorf("%s = %q, want %q", header, got, value)
		}
	}
	if got := h.Get("X-Frame-Options"); got != "" {
		t.Errorf("X-Frame-Options = %q: the console must be able to frame it", got)
	}

	// The console keeps its own policy everywhere else, including a path
	// that only resembles the proxy's.
	for _, path := range []string{PathPrefix + "/", PathPrefix + "/mcp-app-sandbox.html/x", PathPrefix + "/addons/agents/mcp-app-sandbox.html"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://kcp"+path, nil))
		if csp := rec.Result().Header.Get("Content-Security-Policy"); csp != portalContentSecurityPolicy(nil) {
			t.Fatalf("%s: Content-Security-Policy = %q, want the console's", path, csp)
		}
	}

	// Read only.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://kcp"+MCPAppSandboxPath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "http://kcp"+MCPAppSandboxPath, nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Result().Header.Get("Content-Security-Policy") != want {
		t.Fatalf("HEAD: %d %q", rec.Code, rec.Body.String())
	}
}

// The proxy document reflects nothing from the request, frames the app only
// with sandbox="allow-scripts", and relays JSON-RPC without reaching any
// network, storage or credential.
func TestMCPAppSandboxDocument(t *testing.T) {
	t.Parallel()
	doc := mcpAppSandboxDocument
	for _, want := range []string{
		"ui/notifications/sandbox-proxy-ready",
		"ui/notifications/sandbox-resource-ready",
		"appFrame.setAttribute('sandbox', 'allow-scripts')",
		"params.sandbox !== 'allow-scripts'",
		"event.source === window.parent",
		"event.source === appWindow",
		"resourceLoaded = true",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the proxy lacks %q", want)
		}
	}
	if regexp.MustCompile(`(?i)localStorage|sessionStorage|indexedDB|document\.cookie|fetch\(|XMLHttpRequest|WebSocket|EventSource|Authorization|Bearer|allow-same-origin|allow-top-navigation|allow-popups|allow-forms|allow-downloads|window\.open|location\s*=`).MatchString(doc) {
		t.Fatalf("the proxy reaches beyond relaying messages:\n%s", doc)
	}
	if strings.Count(doc, "<script>") != 1 || strings.Contains(doc, "<script src") {
		t.Fatalf("the proxy has one inline script and loads none")
	}
	// Whatever the request carries, the document is the same.
	rec := httptest.NewRecorder()
	mcpAppSandbox(rec, httptest.NewRequest(http.MethodGet, "http://kcp"+MCPAppSandboxPath+"?v=%3Cscript%3Ealert(1)%3C/script%3E", nil))
	if rec.Body.String() != doc {
		t.Fatal("the proxy document changed with the request")
	}
}
