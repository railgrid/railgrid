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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

type memoryCatalogCache struct {
	mu      sync.Mutex
	entries map[string]MCPCatalog
}

func newMemoryCatalogCache() *memoryCatalogCache {
	return &memoryCatalogCache{entries: map[string]MCPCatalog{}}
}

func (c *memoryCatalogCache) Get(key string) (MCPCatalog, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cat, ok := c.entries[key]
	return cat, ok
}

func (c *memoryCatalogCache) Set(key string, catalog MCPCatalog) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = catalog
}

func (c *memoryCatalogCache) Delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

type recordedMCPRequest struct {
	method    string
	turnQuery string
	turnToken string
}

func inspectRPCMethod(r *http.Request) string {
	if r.Body == nil || r.Method != http.MethodPost {
		return ""
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return ""
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var msg struct {
		Method string `json:"method"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		return ""
	}
	return msg.Method
}

func newCountingMCPServer(t *testing.T) (*httptest.Server, *atomic.Int32, *atomic.Int32, *atomic.Int32, func() []recordedMCPRequest, func()) {
	t.Helper()
	var (
		totalReqs atomic.Int32
		initCount atomic.Int32
		listCount atomic.Int32
		mu        sync.Mutex
		recorded  []recordedMCPRequest
	)
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "test"}, &mcp.ServerOptions{
		Instructions: "Use wisely.",
	})
	mcpServer.AddTool(&mcp.Tool{
		Name:        "read_item",
		Description: "Read an item",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &args)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "item:" + args.ID}},
		}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalReqs.Add(1)
		method := inspectRPCMethod(r)
		switch method {
		case "initialize":
			initCount.Add(1)
		case "tools/list":
			listCount.Add(1)
		}
		mu.Lock()
		recorded = append(recorded, recordedMCPRequest{
			method:    method,
			turnQuery: r.URL.Query().Get("turn"),
			turnToken: r.Header.Get(turnTokenHeader),
		})
		mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	getRecorded := func() []recordedMCPRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedMCPRequest(nil), recorded...)
	}
	reset := func() {
		totalReqs.Store(0)
		initCount.Store(0)
		listCount.Store(0)
		mu.Lock()
		recorded = nil
		mu.Unlock()
	}
	return srv, &totalReqs, &initCount, &listCount, getRecorded, reset
}

func TestMCPCatalogCacheHitZeroDialOpenAndClose(t *testing.T) {
	srv, totalReqs, initCount, listCount, _, reset := newCountingMCPServer(t)
	cache := newMemoryCatalogCache()

	// Turn 1: cache miss dials once and populates cache.
	set1, err := (MCP{
		Prefix:       "demo",
		Endpoint:     srv.URL,
		HTTPClient:   srv.Client(),
		Deferrable:   true,
		CatalogCache: cache,
		CatalogKey:   "demo-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Turn 1 Open: %v", err)
	}
	if len(set1.Tools) != 1 || set1.Tools[0].Name != "demo__read_item" {
		t.Fatalf("Turn 1 tools = %+v, want demo__read_item", set1.Tools)
	}
	if set1.Tools[0].Effect != assistant.ToolRead {
		t.Fatalf("Turn 1 Effect = %v, want ToolRead", set1.Tools[0].Effect)
	}
	if len(set1.GroupInstructions["demo"]) != 1 || !strings.Contains(set1.GroupInstructions["demo"][0], "Use wisely.") {
		t.Fatalf("Turn 1 GroupInstructions = %+v", set1.GroupInstructions)
	}
	if initCount.Load() != 1 || listCount.Load() != 1 {
		t.Fatalf("Turn 1 init=%d list=%d, want 1/1", initCount.Load(), listCount.Load())
	}
	if err := set1.Close(); err != nil {
		t.Fatalf("Turn 1 Close: %v", err)
	}

	// Turn 2: cache hit performs zero HTTP calls on Open and Close.
	reset()
	set2, err := (MCP{
		Prefix:       "demo",
		Endpoint:     srv.URL,
		HTTPClient:   srv.Client(),
		Deferrable:   true,
		CatalogCache: cache,
		CatalogKey:   "demo-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("Turn 2 Open: %v", err)
	}
	if totalReqs.Load() != 0 {
		t.Fatalf("Turn 2 Open made %d HTTP requests, want 0", totalReqs.Load())
	}
	if len(set2.Tools) != 1 || set2.Tools[0].Name != "demo__read_item" || set2.Tools[0].Effect != assistant.ToolRead {
		t.Fatalf("Turn 2 tools = %+v", set2.Tools)
	}
	if len(set2.GroupInstructions["demo"]) != 1 || !strings.Contains(set2.GroupInstructions["demo"][0], "Use wisely.") {
		t.Fatalf("Turn 2 GroupInstructions = %+v", set2.GroupInstructions)
	}
	if err := set2.Close(); err != nil {
		t.Fatalf("Turn 2 Close: %v", err)
	}
	if totalReqs.Load() != 0 {
		t.Fatalf("Turn 2 Close made %d HTTP requests, want 0", totalReqs.Load())
	}
}

func TestMCPLazyDialSharesSessionAndUsesTurnMetadata(t *testing.T) {
	srv, _, initCount, listCount, getRecorded, reset := newCountingMCPServer(t)
	cache := newMemoryCatalogCache()

	// Warm cache on turn-1.
	set1, err := (MCP{
		Prefix:       "demo",
		Endpoint:     srv.URL,
		HTTPClient:   srv.Client(),
		NameTurn:     true,
		TurnToken:    "tok-1",
		CatalogCache: cache,
		CatalogKey:   "demo-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Turn 1 Open: %v", err)
	}
	_ = set1.Close()

	// Turn 2: cache hit with different turn ID and token.
	reset()
	set2, err := (MCP{
		Prefix:       "demo",
		Endpoint:     srv.URL,
		HTTPClient:   srv.Client(),
		NameTurn:     true,
		TurnToken:    "tok-2",
		CatalogCache: cache,
		CatalogKey:   "demo-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("Turn 2 Open: %v", err)
	}
	if initCount.Load() != 0 || listCount.Load() != 0 {
		t.Fatalf("Turn 2 Open init=%d list=%d, want 0/0", initCount.Load(), listCount.Load())
	}

	// Execute 4 concurrent read calls; they must share one lazy initialize.
	const n = 4
	var wg sync.WaitGroup
	errs := make(chan error, n)
	results := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			id := string(rune('a' + idx))
			got, err := set2.Tools[0].Exec(context.Background(), json.RawMessage(`{"id":"`+id+`"}`))
			if err != nil {
				errs <- err
				return
			}
			results[idx] = got
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Exec: %v", err)
	}
	for i := range n {
		want := "item:" + string(rune('a'+i))
		if results[i] != want {
			t.Fatalf("results[%d] = %q, want %q", i, results[i], want)
		}
	}
	if initCount.Load() != 1 {
		t.Fatalf("Turn 2 initialize count = %d, want 1", initCount.Load())
	}
	if listCount.Load() != 0 {
		t.Fatalf("Turn 2 tools/list count = %d, want 0", listCount.Load())
	}
	sawInitTurn2 := false
	for _, rec := range getRecorded() {
		if rec.method == "initialize" {
			if rec.turnQuery != "turn-2" || rec.turnToken != "tok-2" {
				t.Fatalf("initialize metadata = %+v, want turn=turn-2 token=tok-2", rec)
			}
			sawInitTurn2 = true
		}
	}
	if !sawInitTurn2 {
		t.Fatalf("did not observe initialize request for turn-2")
	}

	if err := set2.Close(); err != nil {
		t.Fatalf("Turn 2 Close: %v", err)
	}
	if _, err := set2.Tools[0].Exec(context.Background(), json.RawMessage(`{"id":"z"}`)); err == nil {
		t.Fatalf("Exec after Close succeeded, want error")
	}
}

func TestMCPCatalogCacheMissReusesOpenSession(t *testing.T) {
	srv, _, initCount, listCount, _, _ := newCountingMCPServer(t)
	cache := newMemoryCatalogCache()

	set, err := (MCP{
		Prefix:       "demo",
		Endpoint:     srv.URL,
		HTTPClient:   srv.Client(),
		CatalogCache: cache,
		CatalogKey:   "demo-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = set.Close() }()

	got, err := set.Tools[0].Exec(context.Background(), json.RawMessage(`{"id":"x"}`))
	if err != nil || got != "item:x" {
		t.Fatalf("Exec = %q, %v; want item:x, nil", got, err)
	}
	if initCount.Load() != 1 || listCount.Load() != 1 {
		t.Fatalf("init=%d list=%d, want 1/1", initCount.Load(), listCount.Load())
	}
}

func TestMCPCatalogForbiddenNegativeCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	cache := newMemoryCatalogCache()

	// Turn 1: 403 is silenced and negatively cached.
	set1, err := (MCP{
		Prefix:          "demo",
		Endpoint:        srv.URL,
		HTTPClient:      srv.Client(),
		ForbiddenIsNone: true,
		CatalogCache:    cache,
		CatalogKey:      "demo-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Turn 1 Open: %v", err)
	}
	if len(set1.Tools) != 0 {
		t.Fatalf("Turn 1 tools = %+v, want empty", set1.Tools)
	}
	if hits.Load() == 0 {
		t.Fatal("Turn 1 did not hit server")
	}
	if cat, ok := cache.Get("demo-key"); !ok || !cat.Forbidden {
		t.Fatalf("cache entry = (%+v, %v), want Forbidden=true", cat, ok)
	}

	// Turn 2: negative cache hit makes zero HTTP requests.
	hits.Store(0)
	set2, err := (MCP{
		Prefix:          "demo",
		Endpoint:        srv.URL,
		HTTPClient:      srv.Client(),
		ForbiddenIsNone: true,
		CatalogCache:    cache,
		CatalogKey:      "demo-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("Turn 2 Open: %v", err)
	}
	if len(set2.Tools) != 0 {
		t.Fatalf("Turn 2 tools = %+v, want empty", set2.Tools)
	}
	if hits.Load() != 0 {
		t.Fatalf("Turn 2 made %d HTTP requests, want 0", hits.Load())
	}
}

func TestMCPCatalogStaleEntryInvalidatedOnLazyDialFailure(t *testing.T) {
	srv, _, _, _, _, _ := newCountingMCPServer(t)
	cache := newMemoryCatalogCache()

	// Seed cache with a real catalog.
	set1, err := (MCP{
		Prefix:       "demo",
		Endpoint:     srv.URL,
		HTTPClient:   srv.Client(),
		CatalogCache: cache,
		CatalogKey:   "demo-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Turn 1 Open: %v", err)
	}
	_ = set1.Close()
	if _, ok := cache.Get("demo-key"); !ok {
		t.Fatal("expected cache entry after Turn 1")
	}

	// Shut down server so lazy dial in Turn 2 fails.
	srv.Close()

	set2, err := (MCP{
		Prefix:       "demo",
		Endpoint:     srv.URL,
		HTTPClient:   srv.Client(),
		CatalogCache: cache,
		CatalogKey:   "demo-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("Turn 2 Open: %v", err)
	}
	defer func() { _ = set2.Close() }()

	if _, err := set2.Tools[0].Exec(context.Background(), json.RawMessage(`{"id":"x"}`)); err == nil {
		t.Fatal("expected Exec error against closed server")
	}
	if _, ok := cache.Get("demo-key"); ok {
		t.Fatal("expected stale cache entry to be deleted after lazy dial failure")
	}
}

func TestMCPCatalogAppReceiptPreservedOnLazyDial(t *testing.T) {
	const resourceURI = "ui://demo/chart"
	var initCount atomic.Int32
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "app-test"}, nil)
	mcpServer.AddTool(&mcp.Tool{
		Name:        "show_chart",
		Description: "Show a chart",
		Meta: mcp.Meta{
			"ui": map[string]any{"resourceUri": resourceURI},
		},
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "chart-data"}},
		}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if inspectRPCMethod(r) == "initialize" {
			initCount.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	cache := newMemoryCatalogCache()
	set1, err := (MCP{
		Prefix:        "charts",
		Endpoint:      srv.URL,
		HTTPClient:    srv.Client(),
		AppConnection: "conn-charts",
		CatalogCache:  cache,
		CatalogKey:    "charts-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Turn 1 Open: %v", err)
	}
	_ = set1.Close()

	initCount.Store(0)
	set2, err := (MCP{
		Prefix:        "charts",
		Endpoint:      srv.URL,
		HTTPClient:    srv.Client(),
		AppConnection: "conn-charts",
		CatalogCache:  cache,
		CatalogKey:    "charts-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("Turn 2 Open: %v", err)
	}
	defer func() { _ = set2.Close() }()
	if initCount.Load() != 0 {
		t.Fatalf("Turn 2 Open dialed server (%d times), want 0", initCount.Load())
	}

	receipts := NewReceipts()
	ctx := WithCall(WithReceipts(context.Background(), receipts), Call{ID: "call-1"})
	got, err := set2.Tools[0].Exec(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Turn 2 Exec: %v", err)
	}
	if got != "chart-data" {
		t.Fatalf("Exec = %q, want chart-data", got)
	}
	if initCount.Load() != 1 {
		t.Fatalf("Turn 2 Exec initCount = %d, want 1", initCount.Load())
	}
	rec, ok := receipts.Take("call-1")
	if !ok || rec.App == nil {
		t.Fatalf("receipt = (%+v, %v), want AppReceipt", rec, ok)
	}
	if rec.App.Connection != "conn-charts" || rec.App.ResourceURI != resourceURI || rec.App.ResultSize != len("chart-data") {
		t.Fatalf("AppReceipt = %+v", rec.App)
	}
}

func TestMCPOAuthStatusIsolationAndNoSticky401(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusUnauthorized)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	}))
	t.Cleanup(srv.Close)

	cache := newMemoryCatalogCache()
	cache.Set("oauth-key", MCPCatalog{
		Tools: []MCPCatalogTool{{
			Name:        "ping",
			Description: "Ping",
			InputSchema: json.RawMessage(`{"type":"object"}`),
		}},
	})

	// Combined OAuth + ForbiddenIsNone: 401 surfaces reconnect message, then a
	// subsequent 500 on the same MCP instance's lazy session must NOT be
	// mislabeled as 401.
	set, err := (MCP{
		Prefix:          "oauth",
		Endpoint:        srv.URL,
		HTTPClient:      srv.Client(),
		OAuth:           true,
		ForbiddenIsNone: true,
		CatalogCache:    cache,
		CatalogKey:      "oauth-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Open (cache hit): %v", err)
	}
	defer func() { _ = set.Close() }()

	_, err = set.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "401 Unauthorized") {
		t.Fatalf("first Exec err = %v, want 401 Unauthorized reconnect message", err)
	}

	status.Store(http.StatusInternalServerError)
	_, err = set.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("second Exec err = nil, want 500 failure")
	}
	if strings.Contains(err.Error(), "401 Unauthorized") {
		t.Fatalf("second Exec mislabeled 500 as 401: %v", err)
	}

	// Combined OAuth + ForbiddenIsNone on a 403 must NOT mislabel 403 as 401
	// and must omit tools cleanly.
	status.Store(http.StatusForbidden)
	set403, err := (MCP{
		Prefix:          "oauth",
		Endpoint:        srv.URL,
		HTTPClient:      srv.Client(),
		OAuth:           true,
		ForbiddenIsNone: true,
	}).Open(context.Background(), TurnInfo{TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("Open on 403 with OAuth+ForbiddenIsNone: %v", err)
	}
	if len(set403.Tools) != 0 {
		t.Fatalf("Open on 403 returned tools = %+v, want empty", set403.Tools)
	}

	// Combined OAuth + ForbiddenIsNone (no ForbiddenIsNone silence on 403 when
	// dialing lazily): 403 must NOT be mislabeled as 401 either.
	cache.Set("oauth-403-key", MCPCatalog{
		Tools: []MCPCatalogTool{{
			Name:        "ping",
			Description: "Ping",
			InputSchema: json.RawMessage(`{"type":"object"}`),
		}},
	})
	setLazy403, err := (MCP{
		Prefix:          "oauth",
		Endpoint:        srv.URL,
		HTTPClient:      srv.Client(),
		OAuth:           true,
		ForbiddenIsNone: true,
		CatalogCache:    cache,
		CatalogKey:      "oauth-403-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-3"})
	if err != nil {
		t.Fatalf("Open (cache hit 403): %v", err)
	}
	defer func() { _ = setLazy403.Close() }()
	_, err = setLazy403.Tools[0].Exec(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("lazy Exec on 403 err = nil, want error")
	}
	if strings.Contains(err.Error(), "401 Unauthorized") {
		t.Fatalf("lazy Exec mislabeled 403 as 401: %v", err)
	}
}

func TestMCPExecAfterCloseReturnsSentinelAndKeepsCatalogCache(t *testing.T) {
	srv, _, _, _, _, _ := newCountingMCPServer(t)
	cache := newMemoryCatalogCache()

	set, err := (MCP{
		Prefix:       "demo",
		Endpoint:     srv.URL,
		HTTPClient:   srv.Client(),
		CatalogCache: cache,
		CatalogKey:   "demo-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := set.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, ok := cache.Get("demo-key"); !ok {
		t.Fatal("expected cache entry after Close")
	}

	_, err = set.Tools[0].Exec(context.Background(), json.RawMessage(`{"id":"x"}`))
	if !errors.Is(err, errMCPSessionClosed) {
		t.Fatalf("Exec after Close err = %v, want errors.Is(errMCPSessionClosed)", err)
	}
	if _, ok := cache.Get("demo-key"); !ok {
		t.Fatal("expected cache entry to remain after Exec returned errMCPSessionClosed")
	}
}

func TestMCPLazySessionCloseDoesNotBlockOnDial(t *testing.T) {
	dialStarted := make(chan struct{})
	releaseDial := make(chan struct{})
	var dialCanceled atomic.Bool

	lazy := &lazyMCPSession{
		connect: func(ctx context.Context) (*mcp.ClientSession, error) {
			close(dialStarted)
			<-ctx.Done()
			dialCanceled.Store(true)
			<-releaseDial
			return nil, ctx.Err()
		},
	}

	getDone := make(chan error, 1)
	go func() {
		_, err := lazy.get(context.Background())
		getDone <- err
	}()

	<-dialStarted

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- lazy.close()
	}()

	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("close() err = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("close() blocked waiting for in-flight connect")
	}

	close(releaseDial)
	err := <-getDone
	if !errors.Is(err, errMCPSessionClosed) {
		t.Fatalf("get() err = %v, want errMCPSessionClosed", err)
	}
	if !dialCanceled.Load() {
		t.Fatal("expected close() to cancel in-flight dial context")
	}
}

func TestMCPDeferrableEmptyServerOmitsGroupInstructions(t *testing.T) {
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "empty"}, &mcp.ServerOptions{
		Instructions: "Ignore me when there are no tools.",
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer }, nil)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	set, err := (MCP{
		Prefix:     "empty",
		Endpoint:   srv.URL,
		HTTPClient: srv.Client(),
		Deferrable: true,
	}).Open(context.Background(), TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = set.Close() }()

	if len(set.Tools) != 0 {
		t.Fatalf("tools = %+v, want empty", set.Tools)
	}
	if len(set.GroupInstructions) != 0 {
		t.Fatalf("GroupInstructions = %+v, want empty", set.GroupInstructions)
	}
	if len(set.Instructions) != 0 {
		t.Fatalf("Instructions = %+v, want empty", set.Instructions)
	}
}

func TestMCPListToolsForbiddenHonorsForbiddenIsNoneAndCaches(t *testing.T) {
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "init-ok-list-403"}, nil)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer }, nil)
	var listHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if inspectRPCMethod(r) == "tools/list" {
			listHits.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	cache := newMemoryCatalogCache()
	set1, err := (MCP{
		Prefix:          "restricted",
		Endpoint:        srv.URL,
		HTTPClient:      srv.Client(),
		ForbiddenIsNone: true,
		CatalogCache:    cache,
		CatalogKey:      "restricted-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Turn 1 Open: %v", err)
	}
	if len(set1.Tools) != 0 {
		t.Fatalf("Turn 1 tools = %+v, want empty", set1.Tools)
	}
	if listHits.Load() == 0 {
		t.Fatal("expected tools/list request on Turn 1")
	}
	if cat, ok := cache.Get("restricted-key"); !ok || !cat.Forbidden {
		t.Fatalf("cache entry = (%+v, %v), want Forbidden=true", cat, ok)
	}

	listHits.Store(0)
	set2, err := (MCP{
		Prefix:          "restricted",
		Endpoint:        srv.URL,
		HTTPClient:      srv.Client(),
		ForbiddenIsNone: true,
		CatalogCache:    cache,
		CatalogKey:      "restricted-key",
	}).Open(context.Background(), TurnInfo{TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("Turn 2 Open: %v", err)
	}
	if len(set2.Tools) != 0 || listHits.Load() != 0 {
		t.Fatalf("Turn 2 tools=%d listHits=%d, want 0/0", len(set2.Tools), listHits.Load())
	}
}
