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

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"

	sdkmetrics "github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
)

func metricCounterValue(t *testing.T, name string, labelName, labelVal string) float64 {
	t.Helper()
	ensureMCPMetrics()
	g, ok := sdkmetrics.Registry.(prometheus.Gatherer)
	if !ok {
		t.Fatal("sdkmetrics.Registry does not implement prometheus.Gatherer")
	}
	fams, err := g.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, fam := range fams {
		if fam.GetName() != name {
			continue
		}
		for _, m := range fam.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == labelName && lp.GetValue() == labelVal {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func metricHistogramCount(t *testing.T, name string, labelName, labelVal string) uint64 {
	t.Helper()
	ensureMCPMetrics()
	g, ok := sdkmetrics.Registry.(prometheus.Gatherer)
	if !ok {
		t.Fatal("sdkmetrics.Registry does not implement prometheus.Gatherer")
	}
	fams, err := g.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, fam := range fams {
		if fam.GetName() != name {
			continue
		}
		for _, m := range fam.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == labelName && lp.GetValue() == labelVal {
					return m.GetHistogram().GetSampleCount()
				}
			}
		}
	}
	return 0
}

func TestIsMCPSessionBroken(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "context canceled", err: context.Canceled, want: false},
		{name: "wrapped context canceled", err: fmt.Errorf("call failed: %w", context.Canceled), want: false},
		{name: "deadline exceeded", err: context.DeadlineExceeded, want: false},
		{name: "wrapped deadline exceeded", err: fmt.Errorf("timeout: %w", context.DeadlineExceeded), want: false},
		{name: "session closed sentinel", err: errMCPSessionClosed, want: false},
		{name: "wrapped session closed sentinel", err: fmt.Errorf("lazy: %w", errMCPSessionClosed), want: false},
		{name: "401 unauthorized text", err: errors.New(`sending "tools/call": Unauthorized`), want: false},
		{name: "403 forbidden text", err: errors.New(`sending "tools/call": Forbidden`), want: false},
		{name: "unauthorized wrapping eof-like text", err: errors.New("401 Unauthorized: connection closed"), want: false},
		{name: "forbidden wrapping 404-like text", err: errors.New("403 Forbidden: session not found"), want: false},
		{name: "generic error", err: errors.New("invalid argument foo"), want: false},
		{name: "mcp.ErrSessionMissing", err: fmt.Errorf("post: %w", mcp.ErrSessionMissing), want: true},
		{name: "mcp.ErrConnectionClosed", err: fmt.Errorf("write: %w", mcp.ErrConnectionClosed), want: true},
		{name: "io.EOF", err: io.EOF, want: true},
		{name: "io.ErrUnexpectedEOF", err: &url.Error{Op: "Post", URL: "http://example", Err: io.ErrUnexpectedEOF}, want: true},
		{name: "ECONNRESET", err: fmt.Errorf("read: %w", syscall.ECONNRESET), want: true},
		{name: "EPIPE", err: fmt.Errorf("write: %w", syscall.EPIPE), want: true},
		{name: "net.ErrClosed", err: fmt.Errorf("socket: %w", net.ErrClosed), want: true},
		{name: "session not found case insensitive", err: errors.New("Session Not Found"), want: true},
		{name: "session expired", err: errors.New("SESSION EXPIRED on upstream"), want: true},
		{name: "unknown session", err: errors.New("Unknown Session id"), want: true},
		{name: "404 string", err: errors.New("HTTP 404 from server"), want: false},
		{name: "bare eof string", err: errors.New("oneOf schema validation failed"), want: false},
		{name: "jsonrpc error with 404", err: &jsonrpc.Error{Code: -32602, Message: "resource 404 not found"}, want: false},
		{name: "jsonrpc error with oneOf", err: &jsonrpc.Error{Code: -32602, Message: "value did not match oneOf schema"}, want: false},
		{name: "jsonrpc error with session not found", err: &jsonrpc.Error{Code: -32000, Message: "session not found in backend db"}, want: false},
		{name: "wrapped jsonrpc error with connection reset", err: fmt.Errorf("calling %q: %w", "tools/call", &jsonrpc.Error{Code: -32000, Message: "connection reset by downstream"}), want: false},
		{name: "rate limit exceeded", err: errors.New("rate limit exceeded"), want: false},
		{name: "quota exceeded", err: errors.New("quota exceeded"), want: false},
		{name: "context deadline exceeded string", err: errors.New("context deadline exceeded"), want: false},
		{name: "connection reset string", err: errors.New("Connection Reset by peer"), want: true},
		{name: "broken pipe string", err: errors.New("Broken Pipe"), want: true},
		{name: "connection closed string", err: errors.New("Connection Closed"), want: true},
		{name: "unexpected eof string", err: errors.New("unexpected EOF reading body"), want: true},
		{name: "delimited eof string", err: errors.New("reading response: EOF"), want: true},
		{name: "ECONNABORTED", err: fmt.Errorf("read: %w", syscall.ECONNABORTED), want: true},
		{name: "streamable sse terminated without response", err: errors.New(`calling "tools/call": request terminated without response`), want: true},
		{name: "streamable failed to reconnect", err: errors.New(`calling "tools/call": failed to reconnect (session ID: abc): dial tcp`), want: true},
		{name: "streamable retries without progress", err: errors.New(`calling "tools/call": exceeded 5 retries without progress (session ID: abc)`), want: true},
		{name: "v-wrapped net.ErrClosed", err: errors.New("failed to read body: read tcp 127.0.0.1:1: use of closed network connection"), want: true},
		{name: "http2 goaway", err: errors.New("http2: server sent GOAWAY and closed the connection"), want: true},
		{name: "http2 client connection lost", err: errors.New("http2: client connection lost"), want: true},
		{name: "http2 client conn is closed", err: errors.New("http2: client conn is closed"), want: true},
		{name: "http2 response body closed", err: errors.New("http2: response body closed"), want: true},
		{name: "http2 stream error", err: errors.New("stream error: stream ID 3; INTERNAL_ERROR"), want: true},
		{name: "closed idle connection", err: errors.New("http: server closed idle connection"), want: true},
		// go-sdk wraps http.Client.Do errors with jsonrpc2.ErrRejected (-32005, "rejected by transport").
		{
			name: "ErrRejected wrapping http2 goaway",
			err:  fmt.Errorf("calling %q: %w: %w", "tools/call", &jsonrpc.Error{Code: -32005, Message: "rejected by transport"}, errors.New("http2: server sent GOAWAY and closed the connection")),
			want: true,
		},
		{
			name: "ErrRejected wrapping http2 client connection lost",
			err:  fmt.Errorf("calling %q: %w: %w", "tools/call", &jsonrpc.Error{Code: -32005, Message: "rejected by transport"}, errors.New("http2: client connection lost")),
			want: true,
		},
		{
			name: "ErrRejected wrapping http2 stream error",
			err:  fmt.Errorf("calling %q: %w: %w", "tools/call", &jsonrpc.Error{Code: -32005, Message: "rejected by transport"}, errors.New("stream error: stream ID 3; INTERNAL_ERROR")),
			want: true,
		},
		{
			name: "ErrRejected wrapping closed idle connection",
			err:  fmt.Errorf("calling %q: %w: %w", "tools/call", &jsonrpc.Error{Code: -32005, Message: "rejected by transport"}, errors.New("http: server closed idle connection")),
			want: true,
		},
		{
			name: "non-ErrRejected jsonrpc error with code -32005",
			err:  &jsonrpc.Error{Code: -32005, Message: "custom error: connection reset"},
			want: false,
		},
		{name: "HTTP 410 Gone", err: errors.New(`sending "tools/call": Gone`), want: true},
		{name: "jsonrpc error with gone", err: &jsonrpc.Error{Code: -32000, Message: "resource: gone"}, want: false},
		{
			name: "ErrConnectionClosed wrapping unauthorized (call 2 after 401)",
			err:  fmt.Errorf("calling %q: %w: sending %q: Unauthorized", "tools/call", mcp.ErrConnectionClosed, "tools/call"),
			want: false,
		},
		{
			name: "ErrConnectionClosed wrapping forbidden (call 2 after 403)",
			err:  fmt.Errorf("calling %q: %w: sending %q: Forbidden", "tools/call", mcp.ErrConnectionClosed, "tools/call"),
			want: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isMCPSessionBroken(tc.err); got != tc.want {
				t.Fatalf("isMCPSessionBroken(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

type reconnectTestServer struct {
	server *httptest.Server

	initCount atomic.Int32
	callCount atomic.Int32
	readExec  atomic.Int32
	writeExec atomic.Int32

	mu                      sync.Mutex
	deadSessions            map[string]bool
	firstSession            string
	dropFirstCall           bool
	dropCallsRemaining      int
	goneFirstCall           bool
	hijackFirst             bool
	sseDropFirst            bool
	unauthCalls             bool
	forbiddenCalls          bool
	appErrCalls             bool
	appErrAfterFirstSession bool
	failInit                bool
	rpcErrMsg               string
	blockCallCh             chan struct{}
	callStartedCh           chan struct{}
	hijackAfterBlock        bool
}

func newReconnectTestServer(t *testing.T) *reconnectTestServer {
	t.Helper()
	ts := &reconnectTestServer{
		deadSessions: map[string]bool{},
	}

	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "reconnect-test", Version: "v1"}, nil)
	mcpSrv.AddTool(&mcp.Tool{
		Name:        "read_item",
		Description: "Read an item",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		n := ts.readExec.Add(1)
		ts.mu.Lock()
		appErr := ts.appErrCalls || (ts.appErrAfterFirstSession && ts.initCount.Load() >= 2)
		ts.mu.Unlock()
		if appErr {
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: "404 session expired in downstream app"}},
			}, nil
		}
		var args struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &args)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("read:%s:%d", args.ID, n)}},
		}, nil
	})
	mcpSrv.AddTool(&mcp.Tool{
		Name:        "write_item",
		Description: "Write an item",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false},
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		n := ts.writeExec.Add(1)
		var args struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &args)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("write:%s:%d", args.ID, n)}},
		}, nil
	})

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, nil)
	ts.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(bodyBytes)))
		var env struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(bodyBytes, &env)
		method := env.Method
		if method == "initialize" {
			ts.initCount.Add(1)
			ts.mu.Lock()
			failInit := ts.failInit
			ts.mu.Unlock()
			if failInit {
				http.Error(w, "upstream unavailable", http.StatusInternalServerError)
				return
			}
		}
		sessID := r.Header.Get("Mcp-Session-Id")
		if method == "tools/call" {
			ts.callCount.Add(1)
			ts.mu.Lock()
			if ts.firstSession == "" && sessID != "" {
				ts.firstSession = sessID
			}
			rpcErrMsg := ts.rpcErrMsg
			blockCh := ts.blockCallCh
			startedCh := ts.callStartedCh
			if ts.unauthCalls {
				ts.mu.Unlock()
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if ts.forbiddenCalls {
				ts.mu.Unlock()
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if rpcErrMsg != "" {
				ts.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				id := env.ID
				if len(id) == 0 {
					id = json.RawMessage("1")
				}
				resp := map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"error": map[string]any{
						"code":    -32602,
						"message": rpcErrMsg,
					},
				}
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
			if ts.sseDropFirst && sessID != "" && sessID == ts.firstSession {
				ts.deadSessions[sessID] = true
				ts.sseDropFirst = false
				ts.mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				return
			}
			if ts.goneFirstCall && sessID != "" && sessID == ts.firstSession {
				ts.deadSessions[sessID] = true
				ts.goneFirstCall = false
				ts.mu.Unlock()
				http.Error(w, "gone", http.StatusGone)
				return
			}
			if ts.dropCallsRemaining > 0 && sessID != "" {
				ts.deadSessions[sessID] = true
				ts.dropCallsRemaining--
			}
			if ts.dropFirstCall && sessID != "" && sessID == ts.firstSession {
				ts.deadSessions[sessID] = true
				ts.dropFirstCall = false
			}
			if ts.hijackFirst && sessID != "" && sessID == ts.firstSession {
				ts.deadSessions[sessID] = true
				ts.hijackFirst = false
				ts.mu.Unlock()
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
						return
					}
				}
				http.Error(w, "session not found", http.StatusNotFound)
				return
			}
			dead := ts.deadSessions[sessID]
			ts.mu.Unlock()
			if dead {
				http.Error(w, "session not found", http.StatusNotFound)
				return
			}
			if startedCh != nil {
				select {
				case startedCh <- struct{}{}:
				default:
				}
			}
			if blockCh != nil {
				select {
				case <-blockCh:
				case <-r.Context().Done():
					return
				}
				ts.mu.Lock()
				hijackAfter := ts.hijackAfterBlock
				ts.mu.Unlock()
				if hijackAfter {
					if hj, ok := w.(http.Hijacker); ok {
						if conn, _, err := hj.Hijack(); err == nil {
							_ = conn.Close()
							return
						}
					}
					http.Error(w, "session not found", http.StatusNotFound)
					return
				}
			}
		} else if sessID != "" {
			ts.mu.Lock()
			dead := ts.deadSessions[sessID]
			ts.mu.Unlock()
			if dead {
				http.Error(w, "session not found", http.StatusNotFound)
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.server.Close)
	return ts
}

func findToolByName(t *testing.T, set Set, want string) Tool {
	t.Helper()
	for _, tool := range set.Tools {
		if tool.Name == want {
			return tool
		}
	}
	t.Fatalf("tool %q not found in set of %d tools", want, len(set.Tools))
	return Tool{}
}

func TestMCPReconnectReadOnlyOn404(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "reconnect-ro-404"

	beforeRetryOK := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_ok")
	beforeEvict := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "evict")

	set, err := (MCP{
		Prefix:       "srv",
		Endpoint:     ts.server.URL,
		CatalogCache: cache,
		CatalogKey:   cacheKey,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	readTool := findToolByName(t, set, "srv__read_item")

	// First call succeeds on session 1.
	got, err := readTool.Exec(ctx, json.RawMessage(`{"id":"a"}`))
	if err != nil {
		t.Fatalf("first read failed: %v", err)
	}
	if got != "read:a:1" {
		t.Fatalf("got %q, want read:a:1", got)
	}

	// Expire session 1 on next call.
	ts.mu.Lock()
	ts.dropFirstCall = true
	ts.mu.Unlock()

	got, err = readTool.Exec(ctx, json.RawMessage(`{"id":"b"}`))
	if err != nil {
		t.Fatalf("read after 404 should reconnect and succeed, got err: %v", err)
	}
	if got != "read:b:2" {
		t.Fatalf("got %q, want read:b:2", got)
	}
	if ts.initCount.Load() != 2 {
		t.Fatalf("expected 2 initializations (initial + reconnect), got %d", ts.initCount.Load())
	}
	if _, ok := cache.Get(cacheKey); ok {
		t.Fatal("expected catalog cache entry to be evicted after broken session")
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_ok"); got != beforeRetryOK+1 {
		t.Fatalf("retried_ok counter = %v, want %v", got, beforeRetryOK+1)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "evict"); got != beforeEvict+1 {
		t.Fatalf("cache evict counter = %v, want %v", got, beforeEvict+1)
	}
}

func TestMCPReconnectReadOnlyOnConnectionDrop(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)

	set, err := (MCP{
		Prefix:   "srv",
		Endpoint: ts.server.URL,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	readTool := findToolByName(t, set, "srv__read_item")
	if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"warmup"}`)); err != nil {
		t.Fatalf("warmup read failed: %v", err)
	}

	ts.mu.Lock()
	ts.hijackFirst = true
	ts.mu.Unlock()

	got, err := readTool.Exec(ctx, json.RawMessage(`{"id":"after-drop"}`))
	if err != nil {
		t.Fatalf("read after connection drop should reconnect and succeed, got: %v", err)
	}
	if got != "read:after-drop:2" {
		t.Fatalf("got %q, want read:after-drop:2", got)
	}
	if ts.initCount.Load() != 2 {
		t.Fatalf("expected 2 initializations, got %d", ts.initCount.Load())
	}
}

func TestMCPReconnectWriteDoesNotRetryAndNextCallSucceeds(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "reconnect-write-404"

	beforeWriteNoRetry := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "reset_write_no_retry")

	set, err := (MCP{
		Prefix:       "srv",
		Endpoint:     ts.server.URL,
		CatalogCache: cache,
		CatalogKey:   cacheKey,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	writeTool := findToolByName(t, set, "srv__write_item")

	// Warm up session 1 with a write.
	got, err := writeTool.Exec(ctx, json.RawMessage(`{"id":"w1"}`))
	if err != nil {
		t.Fatalf("initial write failed: %v", err)
	}
	if got != "write:w1:1" {
		t.Fatalf("got %q, want write:w1:1", got)
	}

	callsBefore := ts.callCount.Load()
	ts.mu.Lock()
	ts.dropFirstCall = true
	ts.mu.Unlock()

	// Dead session during write must NOT retry.
	_, err = writeTool.Exec(ctx, json.RawMessage(`{"id":"w2"}`))
	if err == nil {
		t.Fatal("expected error when session died during write tool")
	}
	if !strings.Contains(err.Error(), "session reset") || !strings.Contains(err.Error(), "not retried") {
		t.Fatalf("expected clear non-retry reset error, got: %v", err)
	}
	if ts.callCount.Load() != callsBefore+1 {
		t.Fatalf("write tool must not retry: callCount went from %d to %d", callsBefore, ts.callCount.Load())
	}
	if ts.initCount.Load() != 1 {
		t.Fatalf("write tool must not eagerly re-dial on failure: initCount=%d", ts.initCount.Load())
	}
	if _, ok := cache.Get(cacheKey); ok {
		t.Fatal("expected catalog cache entry to be evicted after broken session")
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "reset_write_no_retry"); got != beforeWriteNoRetry+1 {
		t.Fatalf("reset_write_no_retry counter = %v, want %v", got, beforeWriteNoRetry+1)
	}

	// Subsequent call dials a fresh session and succeeds.
	got, err = writeTool.Exec(ctx, json.RawMessage(`{"id":"w3"}`))
	if err != nil {
		t.Fatalf("subsequent write after reset failed: %v", err)
	}
	if got != "write:w3:2" {
		t.Fatalf("got %q, want write:w3:2", got)
	}
	if ts.initCount.Load() != 2 {
		t.Fatalf("expected 2 initializations after subsequent call, got %d", ts.initCount.Load())
	}
}

func TestMCPApplicationErrorDoesNotResetOrRetry(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "app-err-no-reset"

	ts.mu.Lock()
	ts.appErrCalls = true
	ts.mu.Unlock()

	set, err := (MCP{
		Prefix:       "srv",
		Endpoint:     ts.server.URL,
		CatalogCache: cache,
		CatalogKey:   cacheKey,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	readTool := findToolByName(t, set, "srv__read_item")
	_, err = readTool.Exec(ctx, json.RawMessage(`{"id":"x"}`))
	if err == nil {
		t.Fatal("expected application error")
	}
	if !strings.Contains(err.Error(), "404 session expired in downstream app") {
		t.Fatalf("unexpected error: %v", err)
	}
	if ts.initCount.Load() != 1 {
		t.Fatalf("application error must not reset/re-dial session: initCount=%d", ts.initCount.Load())
	}
	if ts.callCount.Load() != 1 {
		t.Fatalf("application error must not retry: callCount=%d", ts.callCount.Load())
	}
	if _, ok := cache.Get(cacheKey); !ok {
		t.Fatal("application error must not evict catalog cache")
	}
}

func TestMCPUnauthorizedDoesNotResetOrRetry(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "unauth-no-reset"

	beforeRetryOK := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_ok")
	beforeRetryErr := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_error")
	beforeWriteNoRetry := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "reset_write_no_retry")
	beforeEvict := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "evict")

	set, err := (MCP{
		Prefix:       "srv",
		Endpoint:     ts.server.URL,
		OAuth:        true,
		CatalogCache: cache,
		CatalogKey:   cacheKey,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	ts.mu.Lock()
	ts.unauthCalls = true
	ts.mu.Unlock()

	readTool := findToolByName(t, set, "srv__read_item")
	writeTool := findToolByName(t, set, "srv__write_item")

	// Call 1 (HTTP 401 kills go-sdk's session).
	_, err = readTool.Exec(ctx, json.RawMessage(`{"id":"x"}`))
	if err == nil {
		t.Fatal("expected 401 error on call 1")
	}
	if !strings.Contains(err.Error(), "reconnect it in AI → Tool connections") {
		t.Fatalf("expected OAuth reconnect message on call 1, got: %v", err)
	}

	// Call 2 (read) hits the locally closed session (ErrConnectionClosed wrapping
	// Unauthorized) and must preserve the OAuth reconnect prompt without
	// resetting, retrying, or evicting cache.
	_, err = readTool.Exec(ctx, json.RawMessage(`{"id":"y"}`))
	if err == nil {
		t.Fatal("expected 401 error on call 2")
	}
	if !strings.Contains(err.Error(), "reconnect it in AI → Tool connections") {
		t.Fatalf("expected OAuth reconnect message on call 2, got: %v", err)
	}

	// Call 3 (write) on the same poisoned session must also preserve the OAuth
	// reconnect prompt instead of mislabeling as a lost write session.
	_, err = writeTool.Exec(ctx, json.RawMessage(`{"id":"w"}`))
	if err == nil {
		t.Fatal("expected 401 error on call 3")
	}
	if !strings.Contains(err.Error(), "reconnect it in AI → Tool connections") {
		t.Fatalf("expected OAuth reconnect message on write call 3, got: %v", err)
	}
	if strings.Contains(err.Error(), "was lost during write tool") {
		t.Fatalf("write call 3 must not be mislabeled as lost session, got: %v", err)
	}

	if ts.initCount.Load() != 1 {
		t.Fatalf("401 must not reset/re-dial session: initCount=%d", ts.initCount.Load())
	}
	if ts.callCount.Load() != 1 {
		t.Fatalf("401 must not retry: callCount=%d, want 1", ts.callCount.Load())
	}
	if _, ok := cache.Get(cacheKey); !ok {
		t.Fatal("401 must not evict catalog cache")
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_ok"); got != beforeRetryOK {
		t.Fatalf("retried_ok changed: got %v, want %v", got, beforeRetryOK)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_error"); got != beforeRetryErr {
		t.Fatalf("retried_error changed: got %v, want %v", got, beforeRetryErr)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "reset_write_no_retry"); got != beforeWriteNoRetry {
		t.Fatalf("reset_write_no_retry changed: got %v, want %v", got, beforeWriteNoRetry)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "evict"); got != beforeEvict {
		t.Fatalf("evict counter changed: got %v, want %v", got, beforeEvict)
	}
}

func TestMCPForbiddenTwoCallsDoNotResetOrEvict(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "forbidden-two-calls"

	beforeWriteNoRetry := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "reset_write_no_retry")
	beforeEvict := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "evict")

	set, err := (MCP{
		Prefix:       "srv",
		Endpoint:     ts.server.URL,
		CatalogCache: cache,
		CatalogKey:   cacheKey,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	ts.mu.Lock()
	ts.forbiddenCalls = true
	ts.mu.Unlock()

	readTool := findToolByName(t, set, "srv__read_item")
	writeTool := findToolByName(t, set, "srv__write_item")

	if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"r1"}`)); err == nil {
		t.Fatal("expected 403 error on call 1")
	}
	_, err = writeTool.Exec(ctx, json.RawMessage(`{"id":"w1"}`))
	if err == nil {
		t.Fatal("expected 403 error on call 2")
	}
	if strings.Contains(err.Error(), "was lost during write tool") {
		t.Fatalf("403 call 2 must not be mislabeled as lost session, got: %v", err)
	}
	if ts.initCount.Load() != 1 {
		t.Fatalf("403 must not reset/re-dial session: initCount=%d", ts.initCount.Load())
	}
	if ts.callCount.Load() != 1 {
		t.Fatalf("403 must not retry: callCount=%d, want 1", ts.callCount.Load())
	}
	if _, ok := cache.Get(cacheKey); !ok {
		t.Fatal("403 must not evict catalog cache")
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "reset_write_no_retry"); got != beforeWriteNoRetry {
		t.Fatalf("reset_write_no_retry changed: got %v, want %v", got, beforeWriteNoRetry)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "evict"); got != beforeEvict {
		t.Fatalf("evict counter changed: got %v, want %v", got, beforeEvict)
	}
}

func TestMCPReconnectConcurrentReadsRaceFree(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "reconnect-concurrent-evict"

	beforeEvict := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "evict")

	set, err := (MCP{
		Prefix:       "srv",
		Endpoint:     ts.server.URL,
		CatalogCache: cache,
		CatalogKey:   cacheKey,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	readTool := findToolByName(t, set, "srv__read_item")
	// Warm up session 1 and record its ID.
	if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"warmup"}`)); err != nil {
		t.Fatalf("warmup failed: %v", err)
	}
	ts.mu.Lock()
	sess1 := ts.firstSession
	if sess1 == "" {
		ts.mu.Unlock()
		t.Fatal("expected server to observe Mcp-Session-Id on warmup")
	}
	ts.deadSessions[sess1] = true
	ts.mu.Unlock()

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	start := make(chan struct{})
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			_, err := readTool.Exec(ctx, json.RawMessage(fmt.Sprintf(`{"id":"c-%d"}`, id)))
			if err != nil {
				errs <- err
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Errorf("concurrent read failed: %v", err)
	}
	if got := ts.initCount.Load(); got != 2 {
		// Because reset checks l.session == failed under lock and get serializes on dialMu,
		// concurrent callers hitting the same dead session should dial only one replacement session.
		t.Fatalf("expected exactly 2 sessions (initial + 1 shared reconnect), got %d", got)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "evict"); got != beforeEvict+1 {
		t.Fatalf("concurrent cache evict counter = %v, want %v (exactly 1 eviction)", got, beforeEvict+1)
	}
}

func TestMCPReconnectReadOnlyOnSSEDrop(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)

	set, err := (MCP{
		Prefix:   "srv",
		Endpoint: ts.server.URL,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	readTool := findToolByName(t, set, "srv__read_item")
	if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"warmup"}`)); err != nil {
		t.Fatalf("warmup read failed: %v", err)
	}

	ts.mu.Lock()
	ts.sseDropFirst = true
	ts.mu.Unlock()

	got, err := readTool.Exec(ctx, json.RawMessage(`{"id":"after-sse-drop"}`))
	if err != nil {
		t.Fatalf("read after post-header SSE drop should reconnect and succeed, got: %v", err)
	}
	if got != "read:after-sse-drop:2" {
		t.Fatalf("got %q, want read:after-sse-drop:2", got)
	}
	if ts.initCount.Load() != 2 {
		t.Fatalf("expected 2 initializations, got %d", ts.initCount.Load())
	}
}

func TestMCPJSONRPCErrorDoesNotResetOrMislabel(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "jsonrpc-err-no-reset"

	set, err := (MCP{
		Prefix:       "srv",
		Endpoint:     ts.server.URL,
		CatalogCache: cache,
		CatalogKey:   cacheKey,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	ts.mu.Lock()
	ts.rpcErrMsg = "resource 404 did not match oneOf schema"
	ts.mu.Unlock()

	readTool := findToolByName(t, set, "srv__read_item")
	_, err = readTool.Exec(ctx, json.RawMessage(`{"id":"r1"}`))
	if err == nil {
		t.Fatal("expected JSON-RPC error for read")
	}
	if !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "oneOf") {
		t.Fatalf("unexpected read error: %v", err)
	}

	writeTool := findToolByName(t, set, "srv__write_item")
	_, err = writeTool.Exec(ctx, json.RawMessage(`{"id":"w1"}`))
	if err == nil {
		t.Fatal("expected JSON-RPC error for write")
	}
	if strings.Contains(err.Error(), "session") || strings.Contains(err.Error(), "not retried") {
		t.Fatalf("JSON-RPC error must not be mislabeled as lost session, got: %v", err)
	}
	if ts.initCount.Load() != 1 {
		t.Fatalf("JSON-RPC error must not reset session: initCount=%d", ts.initCount.Load())
	}
	if ts.callCount.Load() != 2 {
		t.Fatalf("JSON-RPC error must not retry read or write: callCount=%d, want 2", ts.callCount.Load())
	}
	if _, ok := cache.Get(cacheKey); !ok {
		t.Fatal("JSON-RPC error must not evict catalog cache")
	}
}

func TestMCPDeferredCallToolReconnectPolicy(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)

	set, err := (MCP{
		Prefix:     "srv",
		Endpoint:   ts.server.URL,
		Deferrable: true,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	toolsOut, _ := PartitionDeferred(set.Tools, set.GroupInstructions, DeferredConfig{MinTools: 1, MinTokens: 1})
	callTool := findToolByName(t, Set{Tools: toolsOut}, CallToolName)

	// Warm up session 1 via deferred read.
	got, err := callTool.Exec(ctx, json.RawMessage(`{"name":"srv__read_item","arguments":{"id":"r1"}}`))
	if err != nil {
		t.Fatalf("warmup deferred read failed: %v", err)
	}
	if got != "read:r1:1" {
		t.Fatalf("got %q, want read:r1:1", got)
	}

	// Expire session 1: deferred read retries once and succeeds.
	ts.mu.Lock()
	ts.dropFirstCall = true
	ts.mu.Unlock()
	got, err = callTool.Exec(ctx, json.RawMessage(`{"name":"srv__read_item","arguments":{"id":"r2"}}`))
	if err != nil {
		t.Fatalf("deferred read after 404 should retry and succeed, got: %v", err)
	}
	if got != "read:r2:2" {
		t.Fatalf("got %q, want read:r2:2", got)
	}
	if ts.initCount.Load() != 2 {
		t.Fatalf("expected 2 initializations after deferred read retry, got %d", ts.initCount.Load())
	}

	// Record session 2 and expire it for deferred write: zero retries.
	var sess2 string
	ts.mu.Lock()
	ts.firstSession = ""
	ts.mu.Unlock()
	if _, err := callTool.Exec(ctx, json.RawMessage(`{"name":"srv__read_item","arguments":{"id":"r3"}}`)); err != nil {
		t.Fatalf("read to capture sess2 failed: %v", err)
	}
	ts.mu.Lock()
	sess2 = ts.firstSession
	ts.deadSessions[sess2] = true
	ts.mu.Unlock()

	callsBefore := ts.callCount.Load()
	_, err = callTool.Exec(ctx, json.RawMessage(`{"name":"srv__write_item","arguments":{"id":"w1"}}`))
	if err == nil {
		t.Fatal("expected error for deferred write on dead session")
	}
	if !strings.Contains(err.Error(), "not retried") {
		t.Fatalf("expected non-retry error for deferred write, got: %v", err)
	}
	if ts.callCount.Load() != callsBefore+1 {
		t.Fatalf("deferred write must not retry: callCount went from %d to %d", callsBefore, ts.callCount.Load())
	}
}

func TestMCPSetCloseRacingWithInFlightCall(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "close-race-key"

	started := make(chan struct{}, 1)
	block := make(chan struct{})
	ts.mu.Lock()
	ts.callStartedCh = started
	ts.blockCallCh = block
	ts.hijackAfterBlock = true
	ts.mu.Unlock()

	beforeEvict := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "evict")
	beforeRetryErr := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_error")
	beforeWriteNoRetry := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "reset_write_no_retry")

	set, err := (MCP{
		Prefix:       "srv",
		Endpoint:     ts.server.URL,
		CatalogCache: cache,
		CatalogKey:   cacheKey,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}

	readTool := findToolByName(t, set, "srv__read_item")
	errCh := make(chan error, 1)
	go func() {
		_, err := readTool.Exec(ctx, json.RawMessage(`{"id":"inflight"}`))
		errCh <- err
	}()

	<-started
	closeDone := make(chan struct{})
	go func() {
		_ = set.Close()
		close(closeDone)
	}()
	// Wait briefly so set.Close() marks lazy.closed=true before the in-flight
	// call fails with a dropped connection (go-sdk's Close waits for outgoing
	// calls to finish before tearing down the underlying transport).
	time.Sleep(25 * time.Millisecond)
	close(block)

	callErr := <-errCh
	<-closeDone
	if !errors.Is(callErr, errMCPSessionClosed) {
		t.Fatalf("expected errMCPSessionClosed on concurrent Close, got: %v", callErr)
	}
	if _, ok := cache.Get(cacheKey); !ok {
		t.Fatal("concurrent set.Close() must not evict healthy catalog cache")
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "evict"); got != beforeEvict {
		t.Fatalf("evict counter changed during Close race: got %v, want %v", got, beforeEvict)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_error"); got != beforeRetryErr {
		t.Fatalf("retried_error counter changed during Close race: got %v, want %v", got, beforeRetryErr)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "reset_write_no_retry"); got != beforeWriteNoRetry {
		t.Fatalf("reset_write_no_retry counter changed during Close race: got %v, want %v", got, beforeWriteNoRetry)
	}
}

func TestMCPReconnectRetriedErrorMetric(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)

	beforeRetryErr := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_error")

	set, err := (MCP{
		Prefix:   "srv",
		Endpoint: ts.server.URL,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	readTool := findToolByName(t, set, "srv__read_item")
	if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"warmup"}`)); err != nil {
		t.Fatalf("warmup failed: %v", err)
	}

	ts.mu.Lock()
	ts.dropFirstCall = true
	ts.failInit = true
	ts.mu.Unlock()

	if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"fail-reconnect"}`)); err == nil {
		t.Fatal("expected error when reconnect initialize fails")
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_error"); got != beforeRetryErr+1 {
		t.Fatalf("retried_error counter = %v, want %v", got, beforeRetryErr+1)
	}
}

func TestMCPCallTimeoutDoesNotRetryOrReset(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "call-timeout-no-retry"

	block := make(chan struct{})
	defer close(block)
	ts.mu.Lock()
	ts.blockCallCh = block
	ts.mu.Unlock()

	set, err := (MCP{
		Prefix:       "srv",
		Endpoint:     ts.server.URL,
		CatalogCache: cache,
		CatalogKey:   cacheKey,
		CallTimeout:  func(string, map[string]any) time.Duration { return 50 * time.Millisecond },
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	readTool := findToolByName(t, set, "srv__read_item")
	_, err = readTool.Exec(ctx, json.RawMessage(`{"id":"slow"}`))
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected error wrapping context.DeadlineExceeded, got: %v", err)
	}
	if ts.callCount.Load() != 1 {
		t.Fatalf("timed-out read must not retry: callCount=%d, want 1", ts.callCount.Load())
	}
	if ts.initCount.Load() != 1 {
		t.Fatalf("timed-out read must not reset session: initCount=%d, want 1", ts.initCount.Load())
	}
	if _, ok := cache.Get(cacheKey); !ok {
		t.Fatal("timed-out read must not evict catalog cache")
	}
}

func TestMCPCatalogCacheHitForbiddenOnlyWhenForbiddenIsNone(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "forbidden-cache-key"
	cache.Set(cacheKey, MCPCatalog{Forbidden: true})

	beforeHitForbidden := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "hit_forbidden")
	beforeMiss := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "miss")

	// With ForbiddenIsNone=true: records hit_forbidden and returns empty set with zero dial.
	set, err := (MCP{
		Prefix:          "srv",
		Endpoint:        ts.server.URL,
		CatalogCache:    cache,
		CatalogKey:      cacheKey,
		ForbiddenIsNone: true,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Tools) != 0 {
		t.Fatalf("expected 0 tools, got %d", len(set.Tools))
	}
	if ts.initCount.Load() != 0 {
		t.Fatalf("expected no dial when ForbiddenIsNone hit cache, got initCount=%d", ts.initCount.Load())
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "hit_forbidden"); got != beforeHitForbidden+1 {
		t.Fatalf("hit_forbidden = %v, want %v", got, beforeHitForbidden+1)
	}

	// With ForbiddenIsNone=false: records miss (NOT hit_forbidden) and dials server.
	set2, err := (MCP{
		Prefix:          "srv",
		Endpoint:        ts.server.URL,
		CatalogCache:    cache,
		CatalogKey:      cacheKey,
		ForbiddenIsNone: false,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set2.Close() }()
	if ts.initCount.Load() != 1 {
		t.Fatalf("expected server dial when ForbiddenIsNone=false, got initCount=%d", ts.initCount.Load())
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "hit_forbidden"); got != beforeHitForbidden+1 {
		t.Fatalf("hit_forbidden must not increment when ForbiddenIsNone=false: got %v, want %v", got, beforeHitForbidden+1)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "miss"); got != beforeMiss+1 {
		t.Fatalf("miss counter = %v, want %v", got, beforeMiss+1)
	}
}

func TestMCPAndToolSearchMetrics(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "metrics-key"

	beforeMiss := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "miss")
	beforeHit := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "hit")
	beforeDialOK := metricHistogramCount(t, "railgrid_ai_mcp_dial_duration_seconds", "outcome", "ok")
	beforeSearchHit := metricCounterValue(t, "railgrid_ai_tool_search_total", "result", "hit")
	beforeSearchMiss := metricCounterValue(t, "railgrid_ai_tool_search_total", "result", "miss")
	beforeSpillNoSpiller := metricCounterValue(t, "railgrid_ai_mcp_spills_total", "outcome", "truncated_no_spill")
	beforeSpilled := metricCounterValue(t, "railgrid_ai_mcp_spills_total", "outcome", "spilled")
	beforeSpillErr := metricCounterValue(t, "railgrid_ai_mcp_spills_total", "outcome", "spill_error")

	// Cache miss + dial ok.
	set1, err := (MCP{Prefix: "srv", Endpoint: ts.server.URL, CatalogCache: cache, CatalogKey: cacheKey}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	_ = set1.Close()

	// Cache hit.
	set2, err := (MCP{Prefix: "srv", Endpoint: ts.server.URL, CatalogCache: cache, CatalogKey: cacheKey}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	_ = set2.Close()

	if got := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "miss"); got != beforeMiss+1 {
		t.Errorf("cache miss = %v, want %v", got, beforeMiss+1)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_catalog_cache_total", "result", "hit"); got != beforeHit+1 {
		t.Errorf("cache hit = %v, want %v", got, beforeHit+1)
	}
	if got := metricHistogramCount(t, "railgrid_ai_mcp_dial_duration_seconds", "outcome", "ok"); got != beforeDialOK+1 {
		t.Errorf("dial ok sample count = %v, want %v", got, beforeDialOK+1)
	}

	// Spill metrics.
	payload := strings.Repeat("x", mcpResultMax+100)
	endpoint := bigMCPServer(t, payload)
	for _, spill := range []OutputSpiller{
		nil,
		func(context.Context, TurnInfo, string, string, []byte) (string, int, error) {
			return "h1", len(payload), nil
		},
		func(context.Context, TurnInfo, string, string, []byte) (string, int, error) {
			return "", 0, errors.New("boom")
		},
	} {
		set, err := (MCP{Prefix: "big", Endpoint: endpoint, SpillOutput: spill}).Open(ctx, TurnInfo{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = set.Tools[0].Exec(ctx, json.RawMessage(`{}`))
		_ = set.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_spills_total", "outcome", "truncated_no_spill"); got != beforeSpillNoSpiller+1 {
		t.Errorf("truncated_no_spill = %v, want %v", got, beforeSpillNoSpiller+1)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_spills_total", "outcome", "spilled"); got != beforeSpilled+1 {
		t.Errorf("spilled = %v, want %v", got, beforeSpilled+1)
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_spills_total", "outcome", "spill_error"); got != beforeSpillErr+1 {
		t.Errorf("spill_error = %v, want %v", got, beforeSpillErr+1)
	}

	// tool_search hit/miss metrics.
	deferred := []Tool{
		{Name: "grp__alpha", DeferredGroup: "grp", Description: "alpha tool"},
	}
	toolsOut, _ := PartitionDeferred(deferred, nil, DeferredConfig{MinTools: 1, MinTokens: 1})
	searchTool := findToolByName(t, Set{Tools: toolsOut}, ToolSearchName)
	if _, err := searchTool.Exec(ctx, json.RawMessage(`{"query":"alpha"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := searchTool.Exec(ctx, json.RawMessage(`{"query":"nonexistent_xyz"}`)); err != nil {
		t.Fatal(err)
	}
	if got := metricCounterValue(t, "railgrid_ai_tool_search_total", "result", "hit"); got != beforeSearchHit+1 {
		t.Errorf("tool_search hit = %v, want %v", got, beforeSearchHit+1)
	}
	if got := metricCounterValue(t, "railgrid_ai_tool_search_total", "result", "miss"); got != beforeSearchMiss+1 {
		t.Errorf("tool_search miss = %v, want %v", got, beforeSearchMiss+1)
	}
}

func TestMCPReconnectReadOnlyOnErrRejectedTransportErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{name: "http2 goaway", err: errors.New("http2: server sent GOAWAY and closed the connection")},
		{name: "closed idle connection", err: errors.New("http: server closed idle connection")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			ts := newReconnectTestServer(t)

			var injectNext atomic.Bool
			baseRT := ts.server.Client().Transport
			if baseRT == nil {
				baseRT = http.DefaultTransport
			}
			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodPost && injectNext.CompareAndSwap(true, false) {
						return nil, tc.err
					}
					return baseRT.RoundTrip(r)
				}),
			}

			set, err := (MCP{
				Prefix:     "srv",
				Endpoint:   ts.server.URL,
				HTTPClient: client,
			}).Open(ctx, TurnInfo{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = set.Close() }()

			readTool := findToolByName(t, set, "srv__read_item")
			if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"warmup"}`)); err != nil {
				t.Fatalf("warmup read failed: %v", err)
			}

			// Next POST fails at RoundTrip with a transport error that go-sdk
			// wraps in jsonrpc2.ErrRejected (-32005).
			injectNext.Store(true)
			got, err := readTool.Exec(ctx, json.RawMessage(`{"id":"after-transport-err"}`))
			if err != nil {
				t.Fatalf("read after %s should reconnect and succeed, got: %v", tc.name, err)
			}
			if got != "read:after-transport-err:2" {
				t.Fatalf("got %q, want read:after-transport-err:2", got)
			}
			if ts.initCount.Load() != 2 {
				t.Fatalf("expected 2 initializations (initial + reconnect), got %d", ts.initCount.Load())
			}
		})
	}
}

func TestDeleteTimeoutTransport(t *testing.T) {
	t.Run("DELETE gets bounded deadline while POST and GET keep caller context unchanged", func(t *testing.T) {
		const timeout = 150 * time.Millisecond
		var (
			mu         sync.Mutex
			seenMethod []string
			hasDL      []bool
			remaining  []time.Duration
		)
		rt := deleteTimeoutTransport{
			timeout: timeout,
			base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				dl, ok := r.Context().Deadline()
				mu.Lock()
				seenMethod = append(seenMethod, r.Method)
				hasDL = append(hasDL, ok)
				if ok {
					remaining = append(remaining, time.Until(dl))
				} else {
					remaining = append(remaining, 0)
				}
				mu.Unlock()
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("ok")),
				}, nil
			}),
		}

		for _, method := range []string{http.MethodDelete, http.MethodPost, http.MethodGet} {
			req, err := http.NewRequestWithContext(context.Background(), method, "http://example.invalid/mcp", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := rt.RoundTrip(req)
			if err != nil {
				t.Fatalf("%s RoundTrip failed: %v", method, err)
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("%s read body failed: %v", method, err)
			}
			if err := resp.Body.Close(); err != nil {
				t.Fatalf("%s close body failed: %v", method, err)
			}
			if string(body) != "ok" {
				t.Fatalf("%s body = %q, want ok", method, string(body))
			}
		}

		if len(seenMethod) != 3 {
			t.Fatalf("expected 3 requests, got %d", len(seenMethod))
		}
		if !hasDL[0] || remaining[0] <= 0 || remaining[0] > timeout {
			t.Fatalf("DELETE expected bounded deadline <= %v, got hasDL=%v remaining=%v", timeout, hasDL[0], remaining[0])
		}
		if hasDL[1] {
			t.Fatalf("POST must not add deadline to caller context, got remaining=%v", remaining[1])
		}
		if hasDL[2] {
			t.Fatalf("GET must not add deadline to caller context, got remaining=%v", remaining[2])
		}
	})

	t.Run("hung DELETE cancels at timeout", func(t *testing.T) {
		const timeout = 50 * time.Millisecond
		rt := deleteTimeoutTransport{
			timeout: timeout,
			base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}),
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodDelete, "http://example.invalid/mcp", nil)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = rt.RoundTrip(req)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded on hung DELETE, got: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("hung DELETE took %v, expected ~%v", elapsed, timeout)
		}
	})

	t.Run("MCP.Open wraps transport so Close DELETE has bounded deadline", func(t *testing.T) {
		ctx := context.Background()
		ts := newReconnectTestServer(t)

		baseRT := ts.server.Client().Transport
		if baseRT == nil {
			baseRT = http.DefaultTransport
		}
		var (
			mu         sync.Mutex
			deleteSeen bool
			deleteDL   time.Duration
		)
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					if dl, ok := r.Context().Deadline(); ok {
						mu.Lock()
						deleteSeen = true
						deleteDL = time.Until(dl)
						mu.Unlock()
					}
				}
				return baseRT.RoundTrip(r)
			}),
		}

		set, err := (MCP{
			Prefix:     "srv",
			Endpoint:   ts.server.URL,
			HTTPClient: client,
		}).Open(ctx, TurnInfo{})
		if err != nil {
			t.Fatal(err)
		}
		if err := set.Close(); err != nil {
			t.Fatalf("Close failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if !deleteSeen {
			t.Fatal("expected Close() to issue HTTP DELETE with a bounded deadline")
		}
		if deleteDL <= 0 || deleteDL > mcpDeleteTimeout+time.Second {
			t.Fatalf("expected DELETE deadline <= %v, got %v", mcpDeleteTimeout, deleteDL)
		}
	})
}

func TestLazyMCPSessionFailingDialDoesNotEvictLiveSession(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)

	dialLive := func() *mcp.ClientSession {
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v1"}, nil)
		sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: ts.server.URL, DisableStandaloneSSE: true,
		}, nil)
		if err != nil {
			t.Fatalf("dial live session: %v", err)
		}
		t.Cleanup(func() { _ = sess.Close() })
		return sess
	}

	t.Run("live session skips dial and does not evict", func(t *testing.T) {
		live := dialLive()
		var connectCalls atomic.Int32
		lazy := &lazyMCPSession{
			session: live,
			connect: func(context.Context) (*mcp.ClientSession, error) {
				connectCalls.Add(1)
				return nil, errors.New("should not dial")
			},
		}
		got, shouldEvict, err := lazy.getWithEvict(ctx)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if got != live {
			t.Fatalf("expected existing live session")
		}
		if shouldEvict {
			t.Fatal("live session must never request cache eviction")
		}
		if connectCalls.Load() != 0 {
			t.Fatalf("expected 0 dial calls, got %d", connectCalls.Load())
		}
	})

	t.Run("failing dial followed by succeeding dial does not evict live cache", func(t *testing.T) {
		cache := newMemoryCatalogCache()
		const cacheKey = "lazy-live-no-evict"
		cache.Set(cacheKey, MCPCatalog{Tools: []MCPCatalogTool{{Name: "read_item", ReadOnly: true}}})

		live := dialLive()
		var attempt atomic.Int32
		g1Returned := make(chan struct{})
		g2Succeeded := make(chan struct{})
		lazy := &lazyMCPSession{
			connect: func(context.Context) (*mcp.ClientSession, error) {
				if attempt.Add(1) == 1 {
					return nil, errors.New("transient dial failure")
				}
				return live, nil
			},
		}

		// G1 fails dial transiently, then pauses before deciding whether to evict
		// while G2 dials and succeeds, making a live session available.
		g1Done := make(chan struct{})
		go func() {
			defer close(g1Done)
			_, shouldEvict, err := lazy.getWithEvict(ctx)
			if err == nil {
				t.Errorf("G1 expected transient dial error")
			}
			close(g1Returned)
			<-g2Succeeded
			if shouldEvict && !lazy.hasSession() {
				cache.Delete(cacheKey)
			}
		}()

		<-g1Returned
		sess, shouldEvict2, err := lazy.getWithEvict(ctx)
		if err != nil {
			t.Fatalf("G2 dial failed: %v", err)
		}
		if sess != live || shouldEvict2 {
			t.Fatalf("G2 unexpected result: sess=%v shouldEvict=%v", sess, shouldEvict2)
		}
		close(g2Succeeded)
		<-g1Done

		if _, ok := cache.Get(cacheKey); !ok {
			t.Fatal("failing dial must not evict catalog cache once a live session is established")
		}
		lazy.mu.Lock()
		dialEvicted := lazy.dialEvicted
		hasSess := lazy.session == live
		lazy.mu.Unlock()
		if !hasSess {
			t.Fatal("expected live session to remain cached")
		}
		if dialEvicted {
			t.Fatal("expected dialEvicted to remain false while live session is active")
		}
	})

	t.Run("repeated dial failures while session is nil evict only once", func(t *testing.T) {
		lazy := &lazyMCPSession{
			connect: func(context.Context) (*mcp.ClientSession, error) {
				return nil, errors.New("still down")
			},
		}
		_, evict1, err1 := lazy.getWithEvict(ctx)
		if err1 == nil || !evict1 {
			t.Fatalf("first failing dial: evict=%v err=%v, want true, non-nil", evict1, err1)
		}
		_, evict2, err2 := lazy.getWithEvict(ctx)
		if err2 == nil || evict2 {
			t.Fatalf("second failing dial: evict=%v err=%v, want false, non-nil", evict2, err2)
		}
	})
}

func TestMCPReconnectOnHTTP410Gone(t *testing.T) {
	ctx := context.Background()
	ts := newReconnectTestServer(t)
	cache := newMemoryCatalogCache()
	const cacheKey = "reconnect-410-gone"

	beforeRetryOK := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_ok")
	beforeWriteNoRetry := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "reset_write_no_retry")

	set, err := (MCP{
		Prefix:       "srv",
		Endpoint:     ts.server.URL,
		CatalogCache: cache,
		CatalogKey:   cacheKey,
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	readTool := findToolByName(t, set, "srv__read_item")
	writeTool := findToolByName(t, set, "srv__write_item")

	// Warm up session 1.
	if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"r1"}`)); err != nil {
		t.Fatalf("warmup read failed: %v", err)
	}

	// Return HTTP 410 Gone on next read: must reset, evict cache, reconnect, and retry.
	ts.mu.Lock()
	ts.goneFirstCall = true
	ts.mu.Unlock()

	got, err := readTool.Exec(ctx, json.RawMessage(`{"id":"r2"}`))
	if err != nil {
		t.Fatalf("read after HTTP 410 Gone should reconnect and succeed, got: %v", err)
	}
	if got != "read:r2:2" {
		t.Fatalf("got %q, want read:r2:2", got)
	}
	if ts.initCount.Load() != 2 {
		t.Fatalf("expected 2 initializations after 410 read retry, got %d", ts.initCount.Load())
	}
	if _, ok := cache.Get(cacheKey); ok {
		t.Fatal("expected catalog cache entry to be evicted after HTTP 410 Gone")
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_ok"); got != beforeRetryOK+1 {
		t.Fatalf("retried_ok = %v, want %v", got, beforeRetryOK+1)
	}

	// Capture session 2 and return HTTP 410 Gone on write: must reset without retrying.
	ts.mu.Lock()
	ts.firstSession = ""
	ts.mu.Unlock()
	if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"r3"}`)); err != nil {
		t.Fatalf("read to capture sess2 failed: %v", err)
	}
	callsBefore := ts.callCount.Load()
	ts.mu.Lock()
	ts.goneFirstCall = true
	ts.mu.Unlock()

	_, err = writeTool.Exec(ctx, json.RawMessage(`{"id":"w1"}`))
	if err == nil || !strings.Contains(err.Error(), "not retried") {
		t.Fatalf("expected non-retry reset error on 410 write, got: %v", err)
	}
	if ts.callCount.Load() != callsBefore+1 {
		t.Fatalf("410 write must not retry: callCount went from %d to %d", callsBefore, ts.callCount.Load())
	}
	if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "reset_write_no_retry"); got != beforeWriteNoRetry+1 {
		t.Fatalf("reset_write_no_retry = %v, want %v", got, beforeWriteNoRetry+1)
	}
	// Subsequent write dials session 3 and succeeds.
	got, err = writeTool.Exec(ctx, json.RawMessage(`{"id":"w2"}`))
	if err != nil {
		t.Fatalf("subsequent write after 410 reset failed: %v", err)
	}
	if got != "write:w2:1" {
		t.Fatalf("got %q, want write:w2:1", got)
	}
	if ts.initCount.Load() != 3 {
		t.Fatalf("expected 3 initializations after subsequent write, got %d", ts.initCount.Load())
	}
}

func TestMCPReadRetryBrokenNewSessionIsResetAndAppErrorNotCountedAsRetryErr(t *testing.T) {
	t.Run("broken retried session is reset without a second retry", func(t *testing.T) {
		ctx := context.Background()
		ts := newReconnectTestServer(t)

		beforeRetryErr := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_error")

		set, err := (MCP{
			Prefix:   "srv",
			Endpoint: ts.server.URL,
		}).Open(ctx, TurnInfo{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = set.Close() }()

		readTool := findToolByName(t, set, "srv__read_item")
		if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"warmup"}`)); err != nil {
			t.Fatalf("warmup failed: %v", err)
		}

		// Both session 1 and the reconnected session 2 return 404.
		ts.mu.Lock()
		ts.dropCallsRemaining = 2
		ts.mu.Unlock()

		callsBefore := ts.callCount.Load()
		if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"double-drop"}`)); err == nil {
			t.Fatal("expected error when both initial and retried sessions break")
		}
		if ts.initCount.Load() != 2 {
			t.Fatalf("expected 2 initializations (no 2nd retry), got %d", ts.initCount.Load())
		}
		if ts.callCount.Load() != callsBefore+2 {
			t.Fatalf("expected exactly 1 retry (2 calls), got %d", ts.callCount.Load()-callsBefore)
		}
		if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_error"); got != beforeRetryErr+1 {
			t.Fatalf("retried_error = %v, want %v", got, beforeRetryErr+1)
		}

		// Because session 2 was reset when the retry broke, the next call dials
		// session 3 cleanly and succeeds on the first try.
		got, err := readTool.Exec(ctx, json.RawMessage(`{"id":"recover"}`))
		if err != nil {
			t.Fatalf("subsequent call after reset of broken retry session failed: %v", err)
		}
		if got != "read:recover:2" {
			t.Fatalf("got %q, want read:recover:2", got)
		}
		if ts.initCount.Load() != 3 {
			t.Fatalf("expected 3 initializations after recovery, got %d", ts.initCount.Load())
		}
	})

	t.Run("retried read returning app error does not increment retried_error", func(t *testing.T) {
		ctx := context.Background()
		ts := newReconnectTestServer(t)

		beforeRetryErr := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_error")
		beforeRetryOK := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_ok")

		set, err := (MCP{
			Prefix:   "srv",
			Endpoint: ts.server.URL,
		}).Open(ctx, TurnInfo{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = set.Close() }()

		readTool := findToolByName(t, set, "srv__read_item")
		if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"warmup"}`)); err != nil {
			t.Fatalf("warmup failed: %v", err)
		}

		// Session 1 gets 404; reconnected session 2 answers cleanly with result.IsError=true.
		ts.mu.Lock()
		ts.dropFirstCall = true
		ts.appErrAfterFirstSession = true
		ts.mu.Unlock()

		_, err = readTool.Exec(ctx, json.RawMessage(`{"id":"retry-app-err"}`))
		if err == nil || !strings.Contains(err.Error(), "404 session expired in downstream app") {
			t.Fatalf("expected app error on retry, got: %v", err)
		}
		if ts.initCount.Load() != 2 {
			t.Fatalf("expected 2 initializations, got %d", ts.initCount.Load())
		}
		if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_error"); got != beforeRetryErr {
			t.Fatalf("retried_error must not increment for app error on retry: got %v, want %v", got, beforeRetryErr)
		}
		if got := metricCounterValue(t, "railgrid_ai_mcp_reconnects_total", "outcome", "retried_ok"); got != beforeRetryOK {
			t.Fatalf("retried_ok must not increment for app error on retry: got %v, want %v", got, beforeRetryOK)
		}

		// Session 2 stayed live (not reset by the app error).
		ts.mu.Lock()
		ts.appErrAfterFirstSession = false
		ts.mu.Unlock()
		if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"healthy-sess2"}`)); err != nil {
			t.Fatalf("subsequent call on live session 2 failed: %v", err)
		}
		if ts.initCount.Load() != 2 {
			t.Fatalf("expected session 2 to stay live without re-dial, got initCount=%d", ts.initCount.Load())
		}
	})
}
