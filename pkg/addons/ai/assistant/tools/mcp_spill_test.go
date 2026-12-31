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
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func bigMCPServer(t *testing.T, payload string) string {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "big-fake", Version: "v1"}, nil)
	server.AddTool(&mcp.Tool{
		Name:        "dump",
		Description: "returns a big text payload",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: payload}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestMCPOversizedResultSpillsAndTruncates(t *testing.T) {
	ctx := context.Background()
	var lines []string
	for i := range 2000 {
		lines = append(lines, "line-"+strings.Repeat("x", 40)+"-"+string(rune('A'+(i%26))))
	}
	payload := "HEADER-MARKER\n" + strings.Join(lines, "\n") + "\nFOOTER-MARKER"
	if len(payload) <= mcpResultMax {
		t.Fatalf("test payload must exceed %d bytes, got %d", mcpResultMax, len(payload))
	}

	var spilledData []byte
	var spilledPrefix, spilledTool string
	set, err := (MCP{
		Prefix:   "apps",
		Endpoint: bigMCPServer(t, payload),
		SpillOutput: func(_ context.Context, _ TurnInfo, prefix, toolName string, data []byte) (string, int, error) {
			spilledPrefix, spilledTool = prefix, toolName
			spilledData = append([]byte(nil), data...)
			return "toolout-abc123", len(data), nil
		},
	}).Open(ctx, TurnInfo{SessionID: "s1", TurnID: "t1", Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	got, err := set.Tools[0].Exec(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("oversized result should not fail: %v", err)
	}
	if spilledPrefix != "apps" || spilledTool != "dump" || string(spilledData) != payload {
		t.Fatalf("unexpected spill call: prefix=%q tool=%q len=%d want=%d", spilledPrefix, spilledTool, len(spilledData), len(payload))
	}
	for _, want := range []string{
		"HEADER-MARKER",
		"FOOTER-MARKER",
		"output truncated: omitted",
		"toolout-abc123",
		"read_chat_attachment",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("truncated output missing %q", want)
		}
	}
	if !utf8.ValidString(got) {
		t.Error("truncated output contains invalid UTF-8")
	}
	if len(got) >= len(payload) {
		t.Errorf("expected truncated output smaller than payload: %d >= %d", len(got), len(payload))
	}
}

func TestMCPOversizedResultWithoutSpillOrOnSpillError(t *testing.T) {
	ctx := context.Background()
	payload := "START\n" + strings.Repeat("ééééé\n", 12000) + "END"
	if len(payload) <= mcpResultMax {
		t.Fatalf("test payload must exceed %d bytes, got %d", mcpResultMax, len(payload))
	}
	endpoint := bigMCPServer(t, payload)

	for _, tc := range []struct {
		name  string
		spill OutputSpiller
	}{
		{name: "nil spiller", spill: nil},
		{name: "failing spiller", spill: func(context.Context, TurnInfo, string, string, []byte) (string, int, error) {
			return "", 0, errors.New("disk full")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, err := (MCP{Prefix: "apps", Endpoint: endpoint, SpillOutput: tc.spill}).Open(ctx, TurnInfo{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = set.Close() }()

			got, err := set.Tools[0].Exec(ctx, json.RawMessage(`{}`))
			if err != nil {
				t.Fatalf("expected preview without error, got %v", err)
			}
			if !strings.HasPrefix(got, "START\n") || !strings.HasSuffix(got, "END") {
				t.Fatalf("expected head and tail preserved")
			}
			if !strings.Contains(got, "narrow the query or command") {
				t.Errorf("expected fallback hint, got %q", got[len(got)/2-80:len(got)/2+80])
			}
			if !utf8.ValidString(got) {
				t.Error("multi-byte UTF-8 boundary was corrupted")
			}
		})
	}
}

func TestMCPSmallResultDoesNotSpill(t *testing.T) {
	ctx := context.Background()
	payload := "small payload"
	called := false
	set, err := (MCP{
		Prefix:   "apps",
		Endpoint: bigMCPServer(t, payload),
		SpillOutput: func(context.Context, TurnInfo, string, string, []byte) (string, int, error) {
			called = true
			return "toolout-never", len(payload), nil
		},
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	got, err := set.Tools[0].Exec(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("SpillOutput must not be called for small results")
	}
	if got != payload {
		t.Fatalf("got %q, want %q", got, payload)
	}
}

func TestMCPOversizedResultInvalidUTF8OffsetSynced(t *testing.T) {
	ctx := context.Background()
	rawHead := append([]byte("HEAD "), 0xff, ' ', 0xfe, ' ', 0xfd)
	rawHead = append(rawHead, []byte(" line\n")...)
	payload := string(rawHead) + strings.Repeat("body-line-"+strings.Repeat("a", 30)+"\n", 2000) + "TAIL"
	if len(payload) <= mcpResultMax {
		t.Fatalf("test payload must exceed %d bytes, got %d", mcpResultMax, len(payload))
	}

	var spilledData []byte
	set, err := (MCP{
		Prefix:   "apps",
		Endpoint: bigMCPServer(t, payload),
		SpillOutput: func(_ context.Context, _ TurnInfo, _, _ string, data []byte) (string, int, error) {
			spilledData = append([]byte(nil), data...)
			return "toolout-utf8", len(data), nil
		},
	}).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()

	got, err := set.Tools[0].Exec(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncated output contains invalid UTF-8")
	}
	wantSpilled := strings.ToValidUTF8(payload, "\uFFFD")
	if string(spilledData) != wantSpilled {
		t.Fatalf("spilled data mismatch: got %d bytes, want %d sanitized bytes", len(spilledData), len(wantSpilled))
	}
	re := regexp.MustCompile(`offset=(\d+)`)
	match := re.FindStringSubmatch(got)
	if len(match) != 2 {
		t.Fatalf("missing offset hint in truncated output")
	}
	offset, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatal(err)
	}
	if offset <= 0 || offset >= len(spilledData) || !utf8.RuneStart(spilledData[offset]) {
		t.Fatalf("offset %d is not on a valid UTF-8 rune boundary of spilled output (len=%d)", offset, len(spilledData))
	}
	if !strings.HasPrefix(got, string(spilledData[:offset])) {
		t.Fatal("inline preview head does not match spilled bytes through hinted offset")
	}
}
