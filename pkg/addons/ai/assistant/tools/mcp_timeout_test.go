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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// slowMCP serves one tool, "slow", that answers after its "ms" argument.
func slowMCP(t *testing.T) string {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "slow"}, nil)
	server.AddTool(&mcp.Tool{Name: "slow", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args struct {
				MS int `json:"ms"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &args)
			select {
			case <-time.After(time.Duration(args.MS) * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, nil
		})
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(srv.Close)
	return srv.URL
}

// A client's timeout covers reading the answer, so it used to cut every
// call that took longer; a call is bounded by its own deadline instead.
func TestMCPCallOutlivesTheClientTimeout(t *testing.T) {
	endpoint := slowMCP(t)
	set, err := MCP{Prefix: "s", Endpoint: endpoint, HTTPClient: &http.Client{Timeout: 100 * time.Millisecond}}.
		Open(context.Background(), TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()
	text, err := set.Tools[0].Exec(context.Background(), json.RawMessage(`{"ms":400}`))
	if err != nil || text != "done" {
		t.Fatalf("a call longer than the client's timeout: %q, %v", text, err)
	}
}

func TestMCPCallDeadline(t *testing.T) {
	endpoint := slowMCP(t)
	asked := map[string]any{}
	set, err := MCP{Prefix: "s", Endpoint: endpoint, CallTimeout: func(tool string, args map[string]any) time.Duration {
		asked = args
		return 100 * time.Millisecond
	}}.Open(context.Background(), TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	start := time.Now()
	_, err = set.Tools[0].Exec(context.Background(), json.RawMessage(`{"ms":5000}`))
	if err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("a call past its deadline: %v", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the call's deadline did not end it: %s", took)
	}
	if _, ok := asked["ms"]; !ok {
		t.Fatalf("CallTimeout was not given the call's arguments: %v", asked)
	}

	// The turn's deadline, which the call's context carries, ends it sooner.
	turn, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	long, err := MCP{Prefix: "s", Endpoint: endpoint}.Open(context.Background(), TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = long.Close() }()
	if _, err := long.Tools[0].Exec(turn, json.RawMessage(`{"ms":5000}`)); err == nil {
		t.Fatal("a call outlived the turn's deadline")
	}
}

func TestMCPCallTimeoutIsCapped(t *testing.T) {
	m := MCP{CallTimeout: func(string, map[string]any) time.Duration { return 24 * time.Hour }}
	if got := m.callTimeout("t", nil); got != MaxMCPCallTimeout {
		t.Fatalf("an asked-for day is %s, want the cap %s", got, MaxMCPCallTimeout)
	}
	if got := (MCP{}).callTimeout("t", nil); got != DefaultMCPCallTimeout {
		t.Fatalf("no CallTimeout is %s, want %s", got, DefaultMCPCallTimeout)
	}
	m.CallTimeout = func(string, map[string]any) time.Duration { return 0 }
	if got := m.callTimeout("t", nil); got != DefaultMCPCallTimeout {
		t.Fatalf("a zero answer is %s, want %s", got, DefaultMCPCallTimeout)
	}
}

// An add-on's server may show the model images with a result; a server a
// person connected may not, and its result is the text it always was.
func TestMCPImages(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "pictures"}, nil)
	server.AddTool(&mcp.Tool{Name: "draw", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			content := []mcp.Content{&mcp.TextContent{Text: "six slides"}}
			for range MaxShownImages + 2 {
				content = append(content, &mcp.ImageContent{MIMEType: "image/png", Data: []byte("PNG")})
			}
			return &mcp.CallToolResult{Content: content}, nil
		})
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(srv.Close)

	call := func(groups []string, ctx context.Context) string {
		t.Helper()
		set, err := MCP{Prefix: "s", Endpoint: srv.URL, AllowedSourceGroups: groups}.Open(context.Background(), TurnInfo{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = set.Close() }()
		text, err := set.Tools[0].Exec(ctx, json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return text
	}

	ctx, shown := WithShown(context.Background())
	text := call([]string{"worksuite.railgrid.ai"}, ctx)
	if got := shown.Take(); len(got) != MaxShownImages || got[0].MediaType != "image/png" || string(got[0].Data) != "PNG" {
		t.Fatalf("an add-on's images: %d", len(got))
	}
	if !strings.HasPrefix(text, "six slides") || !strings.Contains(text, "6 image(s)") || !strings.Contains(text, "4 shown") {
		t.Fatalf("the text does not say what was shown: %q", text)
	}

	// Where nothing can show an image, the text says so.
	if text := call([]string{"worksuite.railgrid.ai"}, context.Background()); !strings.Contains(text, "cannot be shown images") {
		t.Fatalf("with nowhere to show: %q", text)
	}

	// Not an add-on's server: text only, and unremarked.
	ctx, shown = WithShown(context.Background())
	if text := call(nil, ctx); text != "six slides" || len(shown.Take()) != 0 {
		t.Fatalf("a connected server's images were passed on: %q", text)
	}
}
