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

package mcpproxy

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestProxyAuthRotationSSEAndRedirect(t *testing.T) {
	var mu sync.Mutex
	var gotAuths []string
	var gotPaths []string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuths = append(gotAuths, r.Header.Get("Authorization"))
		gotPaths = append(gotPaths, r.URL.RequestURI())
		mu.Unlock()
		switch r.URL.Query().Get("kind") {
		case "sse":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "data: chunk-1\n\n")
			flusher.Flush()
			_, _ = fmt.Fprint(w, "data: chunk-2\n\n")
			flusher.Flush()
		case "redir":
			w.Header().Set("Location", "http://evil.example/steal")
			w.WriteHeader(http.StatusFound)
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer upstream.Close()

	proxy, err := New(upstream.Client().Transport)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = proxy.Close() }()

	proxied, secret1, err := proxy.UpdateSession("sess-1", []harness.MCPServer{
		{Name: "docs", URL: upstream.URL + "/mcp?target=1", Token: "upstream-tok-1", AllowedTools: []string{"search"}},
	})
	if err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	if len(proxied) != 1 || proxied[0].Token != secret1 || !strings.HasPrefix(proxied[0].URL, proxy.BaseURL()) {
		t.Fatalf("unexpected proxied server: %+v", proxied)
	}
	proxyURL := proxied[0].URL

	// Missing or wrong bearer -> 401.
	for _, hdr := range []string{"", "Bearer wrong"} {
		req, _ := http.NewRequest(http.MethodPost, proxyURL, nil)
		if hdr != "" {
			req.Header.Set("Authorization", hdr)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("auth %q: got %d, want 401", hdr, resp.StatusCode)
		}
	}

	// Unauthenticated unknown session / server -> 401 (no route-existence oracle).
	for _, u := range []string{proxy.BaseURL() + "/mcp/missing/docs", proxy.BaseURL() + "/mcp/sess-1/missing"} {
		resp, err := http.Get(u) //nolint:gosec // test loopback URL
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated url %s: got %d, want 401", u, resp.StatusCode)
		}
	}

	// Authenticated trailing path suffix / traversal -> rejected (401/404).
	for _, suffix := range []string{"/../other", "/%2e%2e/secrets", "/extra", "/"} {
		suffixReq, _ := http.NewRequest(http.MethodPost, proxyURL+suffix, nil)
		suffixReq.Header.Set("Authorization", "Bearer "+secret1)
		suffixResp, err := http.DefaultClient.Do(suffixReq)
		if err != nil {
			t.Fatal(err)
		}
		_ = suffixResp.Body.Close()
		if suffixResp.StatusCode != http.StatusUnauthorized && suffixResp.StatusCode != http.StatusNotFound {
			t.Fatalf("trailing suffix %q: got %d, want 401 or 404", suffix, suffixResp.StatusCode)
		}
	}

	// Valid request delivers upstream-tok-1 and merges query while preserving target params.
	req, _ := http.NewRequest(http.MethodPost, proxyURL+"?x=1&target=spoof", nil)
	req.Header.Set("Authorization", "Bearer "+secret1)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("first call: status=%d body=%q", resp.StatusCode, body)
	}

	// In-place token rotation via UpdateTokens keeps URL and local secret identical.
	if err := proxy.UpdateTokens("sess-1", map[string]string{"docs": "upstream-tok-2"}); err != nil {
		t.Fatalf("UpdateTokens: %v", err)
	}
	if err := proxy.UpdateTokens("sess-1", map[string]string{"nope": "tok"}); err == nil {
		t.Fatal("expected error for unknown server")
	}
	if err := proxy.UpdateTokens("sess-1", map[string]string{"docs": "bad token"}); err == nil {
		t.Fatal("expected error for whitespace in token")
	}

	// Streaming SSE passes through immediately with rotated token.
	sseReq, _ := http.NewRequest(http.MethodGet, proxyURL+"?kind=sse", nil)
	sseReq.Header.Set("Authorization", "Bearer "+secret1)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(sseResp.Body)
	var lines []string
	for scanner.Scan() {
		if l := scanner.Text(); l != "" {
			lines = append(lines, l)
		}
	}
	_ = sseResp.Body.Close()
	if len(lines) != 2 || lines[0] != "data: chunk-1" || lines[1] != "data: chunk-2" {
		t.Fatalf("SSE lines = %v", lines)
	}

	// Replace via UpdateSession preserves local contract too.
	proxied2, secret2, err := proxy.UpdateSession("sess-1", []harness.MCPServer{
		{Name: "docs", URL: upstream.URL + "/mcp?target=1", Token: "upstream-tok-3"},
	})
	if err != nil {
		t.Fatalf("UpdateSession rotate: %v", err)
	}
	if secret2 != secret1 || proxied2[0].URL != proxyURL {
		t.Fatalf("rotation changed proxy contract: url=%s/%s secret=%s/%s", proxied2[0].URL, proxyURL, secret2, secret1)
	}

	// Redirect is NOT followed (never leaks bearer token to redirect target).
	noFollow := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	redirReq, _ := http.NewRequest(http.MethodGet, proxyURL+"?kind=redir", nil)
	redirReq.Header.Set("Authorization", "Bearer "+secret1)
	redirResp, err := noFollow.Do(redirReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusFound {
		t.Fatalf("redirect status = %d, want 302 passthrough", redirResp.StatusCode)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotAuths) != 3 || gotAuths[0] != "Bearer upstream-tok-1" || gotAuths[1] != "Bearer upstream-tok-2" || gotAuths[2] != "Bearer upstream-tok-3" {
		t.Fatalf("upstream auth headers = %v", gotAuths)
	}
	if gotPaths[0] != "/mcp?target=1&x=1" || gotPaths[1] != "/mcp?kind=sse&target=1" || gotPaths[2] != "/mcp?kind=redir&target=1" {
		t.Fatalf("upstream paths = %v", gotPaths)
	}

	// ClearSessionServers keeps the secret valid so stray idle calls get 404
	// and flips SawClearedRequest so the pool recycles poisoned harnesses.
	if proxy.SawClearedRequest("sess-1") {
		t.Fatal("SawClearedRequest should be false before ClearSessionServers")
	}
	proxy.ClearSessionServers("sess-1")
	if proxy.SawClearedRequest("sess-1") {
		t.Fatal("SawClearedRequest should be false immediately after ClearSessionServers")
	}
	clearedReq, _ := http.NewRequest(http.MethodPost, proxyURL, nil)
	clearedReq.Header.Set("Authorization", "Bearer "+secret1)
	clearedResp, err := http.DefaultClient.Do(clearedReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = clearedResp.Body.Close()
	if clearedResp.StatusCode != http.StatusNotFound {
		t.Fatalf("after ClearSessionServers: got %d, want 404", clearedResp.StatusCode)
	}
	if !proxy.SawClearedRequest("sess-1") {
		t.Fatal("SawClearedRequest should be true after 404 on cleared route")
	}

	// UpdateSession resets SawClearedRequest once routes are restored.
	if _, _, err := proxy.UpdateSession("sess-1", []harness.MCPServer{{
		Name:  "platform",
		URL:   upstream.URL + "/mcp?target=1",
		Token: "upstream-tok-3",
	}}); err != nil {
		t.Fatalf("UpdateSession reset: %v", err)
	}
	if proxy.SawClearedRequest("sess-1") {
		t.Fatal("SawClearedRequest should reset to false after UpdateSession")
	}

	// RemoveSession immediately revokes the secret so requests get 401.
	proxy.RemoveSession("sess-1")
	afterReq, _ := http.NewRequest(http.MethodPost, proxyURL, nil)
	afterReq.Header.Set("Authorization", "Bearer "+secret1)
	afterResp, err := http.DefaultClient.Do(afterReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = afterResp.Body.Close()
	if afterResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("after RemoveSession: got %d, want 401", afterResp.StatusCode)
	}
}

func TestProxyValidationRejectsUnsafeKeysURLsAndEmptyServers(t *testing.T) {
	proxy, err := New(nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = proxy.Close() }()

	for _, badKey := range []string{"", ".", "..", "a/b", `a\b`} {
		if _, _, err := proxy.UpdateSession(badKey, []harness.MCPServer{{Name: "docs", URL: "https://example.com/mcp", Token: "t"}}); err == nil {
			t.Fatalf("expected error for invalid sessionKey %q", badKey)
		}
	}
	for _, badURL := range []string{"http://example.com/mcp", "https://example.com/mcp#frag"} {
		if _, _, err := proxy.UpdateSession("sess-val", []harness.MCPServer{{Name: "docs", URL: badURL, Token: "t"}}); err == nil {
			t.Fatalf("expected error for invalid upstream URL %q", badURL)
		}
	}
	proxied, secret, err := proxy.UpdateSession("sess-empty", nil)
	if err != nil {
		t.Fatalf("empty servers UpdateSession: %v", err)
	}
	if len(proxied) != 0 || secret != "" {
		t.Fatalf("expected empty result for empty servers, got proxied=%+v secret=%q", proxied, secret)
	}
}
