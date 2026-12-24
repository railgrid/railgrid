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

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestMCPAuthProxyRotatesTokensPreservesQueryAndFlushesSSE(t *testing.T) {
	var requiredToken atomic.Value
	requiredToken.Store("tok-1")

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		want := "Bearer " + requiredToken.Load().(string)
		if r.Header.Get("Authorization") != want {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/apis/agents/mcp" {
			http.Error(w, "bad path: "+r.URL.Path, http.StatusBadRequest)
			return
		}
		q := r.URL.Query()
		if q.Get("tools") != "workspace" || q.Get("turn") != "turn-1" || q.Get("extra") != "yes" {
			http.Error(w, "bad query: "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("stream") == "1" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: hello\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(30 * time.Millisecond)
			_, _ = io.WriteString(w, "data: world\n\n")
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()

	// Do not follow redirects in proxy: verify upstream 302 passes through without leaking token.
	redirectUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, upstream.URL+"/should-not-follow", http.StatusFound)
	}))
	defer redirectUpstream.Close()

	source, commit := testGitSource(t)
	proxiedCh := make(chan []harness.MCPServer, 1)
	release := make(chan struct{})
	adapter := &fakeAdapter{run: func(_ context.Context, launch harness.Launch, _ harness.Emit) (harness.Result, error) {
		proxiedCh <- launch.Credential.MCPServers
		<-release
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "sess-1"}, nil
	}}
	testRunner := newTestRunner(t, adapter, source, commit)

	req := testStartRequest(commit)
	req.HarnessCredential.MCPServers = []runner.MCPServer{
		{Name: "platform", URL: upstream.URL + "/apis/agents/mcp?tools=workspace&turn=turn-1", Token: "tok-1"},
		{Name: "redir", URL: redirectUpstream.URL + "/start", Token: "tok-1"},
	}
	receipt, err := testRunner.Start(context.Background(), req)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	proxied := <-proxiedCh
	if len(proxied) != 2 {
		t.Fatalf("proxied = %+v, want 2 servers", proxied)
	}
	platformProxy := proxied[0]
	redirProxy := proxied[1]

	// Incoming query cannot override target query params (tools, turn), and extra is merged.
	httpReq, err := http.NewRequest(http.MethodGet, platformProxy.URL+"?turn=evil&extra=yes", nil)
	if err != nil {
		t.Fatal(err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+platformProxy.Token)
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initial proxied status = %d, want 200", resp.StatusCode)
	}

	// Path suffixes, trailing slashes, and traversal attempts must be refused
	// with 404 before reaching upstream.
	hitsBefore := upstreamHits.Load()
	for _, suffix := range []string{"/../other", "/../../api/v1/secrets", "/%2e%2e/%2e%2e/secrets", "/extra/subpath", "/"} {
		badReq, err := http.NewRequest(http.MethodGet, platformProxy.URL+suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		badReq.Header.Set("Authorization", "Bearer "+platformProxy.Token)
		badResp, err := http.DefaultClient.Do(badReq)
		if err != nil {
			t.Fatalf("suffix %q request error: %v", suffix, err)
		}
		_ = badResp.Body.Close()
		if badResp.StatusCode != http.StatusNotFound {
			t.Fatalf("suffix %q status = %d, want 404", suffix, badResp.StatusCode)
		}
	}
	if got := upstreamHits.Load(); got != hitsBefore {
		t.Fatalf("upstream was hit %d times by rejected path suffixes", got-hitsBefore)
	}

	// Redirect from upstream is returned as-is (not followed with bearer token).
	noRedirectClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	rReq, _ := http.NewRequest(http.MethodGet, redirProxy.URL, nil)
	rReq.Header.Set("Authorization", "Bearer "+redirProxy.Token)
	rResp, err := noRedirectClient.Do(rReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = rResp.Body.Close()
	if rResp.StatusCode != http.StatusFound {
		t.Fatalf("redirect status = %d, want 302", rResp.StatusCode)
	}

	// Rotate required token on upstream; old token now 401s.
	requiredToken.Store("tok-2")
	httpReq, _ = http.NewRequest(http.MethodGet, platformProxy.URL+"?extra=yes", nil)
	httpReq.Header.Set("Authorization", "Bearer "+platformProxy.Token)
	resp, err = http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("before refresh status = %d, want 401", resp.StatusCode)
	}

	// Push rotated token over the runner's HTTP /mcp-tokens mutation endpoint.
	payload, _ := json.Marshal(runner.RefreshMCPTokensRequest{
		ProtocolVersion: runner.ProtocolVersion,
		RequestID:       "refresh-1",
		TaskID:          receipt.TaskID,
		AttemptID:       receipt.AttemptID,
		AttemptEpoch:    receipt.AttemptEpoch,
		Tokens:          map[string]string{"platform": "tok-2"},
	})
	mutReq, _ := http.NewRequest(http.MethodPost, "/runner/v1/attempts/"+receipt.AttemptID+"/mcp-tokens", bytes.NewReader(payload))
	mutReq.Header.Set("Authorization", "Bearer "+testRunner.cfg.Token)
	mutReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	testRunner.Handler().ServeHTTP(rec, mutReq)
	if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
		t.Fatalf("HTTP /mcp-tokens status = %d body=%s", rec.Code, rec.Body.String())
	}

	// Streaming SSE request succeeds with tok-2 and flushes immediately.
	sseReq, _ := http.NewRequest(http.MethodGet, platformProxy.URL+"?extra=yes&stream=1", nil)
	sseReq.Header.Set("Authorization", "Bearer "+platformProxy.Token)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	if sseResp.StatusCode != http.StatusOK {
		_ = sseResp.Body.Close()
		t.Fatalf("SSE status after refresh = %d, want 200", sseResp.StatusCode)
	}
	reader := bufio.NewReader(sseResp.Body)
	firstLine, err := reader.ReadString('\n')
	_ = sseResp.Body.Close()
	if err != nil || strings.TrimSpace(firstLine) != "data: hello" {
		t.Fatalf("SSE first line = %q err=%v", firstLine, err)
	}

	// Validation errors: unknown server, empty/bad token, wrong epoch.
	for _, tc := range []struct {
		name string
		req  runner.RefreshMCPTokensRequest
		code string
	}{
		{"empty tokens", runner.RefreshMCPTokensRequest{ProtocolVersion: runner.ProtocolVersion, RequestID: "e1", TaskID: receipt.TaskID, AttemptID: receipt.AttemptID, AttemptEpoch: receipt.AttemptEpoch}, runner.ErrorInvalidRequest},
		{"unknown server", runner.RefreshMCPTokensRequest{ProtocolVersion: runner.ProtocolVersion, RequestID: "e2", TaskID: receipt.TaskID, AttemptID: receipt.AttemptID, AttemptEpoch: receipt.AttemptEpoch, Tokens: map[string]string{"nope": "tok-3"}}, runner.ErrorInvalidRequest},
		{"bad token", runner.RefreshMCPTokensRequest{ProtocolVersion: runner.ProtocolVersion, RequestID: "e3", TaskID: receipt.TaskID, AttemptID: receipt.AttemptID, AttemptEpoch: receipt.AttemptEpoch, Tokens: map[string]string{"platform": "bad token"}}, runner.ErrorInvalidRequest},
		{"wrong epoch", runner.RefreshMCPTokensRequest{ProtocolVersion: runner.ProtocolVersion, RequestID: "e4", TaskID: receipt.TaskID, AttemptID: receipt.AttemptID, AttemptEpoch: receipt.AttemptEpoch + 1, Tokens: map[string]string{"platform": "tok-3"}}, runner.ErrorStaleAttempt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := testRunner.RefreshMCPTokens(context.Background(), tc.req)
			var proto *runner.Error
			if !errors.As(err, &proto) || proto.Code != tc.code {
				t.Fatalf("err = %v, want code %s", err, tc.code)
			}
		})
	}

	// Finish attempt: proxy shuts down and further refreshes return ErrorStaleAttempt.
	close(release)
	waitForPhase(t, testRunner, receipt.AttemptID, runner.PhaseCompleted)

	_, err = testRunner.RefreshMCPTokens(context.Background(), runner.RefreshMCPTokensRequest{
		ProtocolVersion: runner.ProtocolVersion,
		RequestID:       "after-done",
		TaskID:          receipt.TaskID,
		AttemptID:       receipt.AttemptID,
		AttemptEpoch:    receipt.AttemptEpoch,
		Tokens:          map[string]string{"platform": "tok-3"},
	})
	var proto *runner.Error
	if !errors.As(err, &proto) || proto.Code != runner.ErrorStaleAttempt {
		t.Fatalf("after completion err = %v, want %s", err, runner.ErrorStaleAttempt)
	}

	closedReq, _ := http.NewRequest(http.MethodGet, platformProxy.URL, nil)
	closedReq.Header.Set("Authorization", "Bearer "+platformProxy.Token)
	if closedResp, err := http.DefaultClient.Do(closedReq); err == nil {
		_ = closedResp.Body.Close()
		t.Fatalf("expected closed proxy listener to refuse connection, got status %d", closedResp.StatusCode)
	}
}
