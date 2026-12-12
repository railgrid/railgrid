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

package title

import (
	"context"
	"errors"
	"strings"
	"testing"

	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

type stubChatModel struct {
	reply *schema.Message
	err   error
	got   []*schema.Message
}

func (m *stubChatModel) Generate(_ context.Context, input []*schema.Message, _ ...einomodel.Option) (*schema.Message, error) {
	m.got = input
	if m.err != nil {
		return nil, m.err
	}
	return m.reply, nil
}

func (m *stubChatModel) Stream(context.Context, []*schema.Message, ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("not implemented")
}

func (m *stubChatModel) WithTools([]*schema.ToolInfo) (einomodel.BaseChatModel, error) {
	return m, nil
}

func TestStripPageContextAndFirstLine(t *testing.T) {
	raw := "Summarize cluster health\nand node quotas" + PageContextMarker + `{"workspace":"default"}`
	if got := StripPageContext(raw); got != "Summarize cluster health\nand node quotas" {
		t.Fatalf("StripPageContext = %q", got)
	}
	if got := FirstLine(raw); got != "Summarize cluster health" {
		t.Fatalf("FirstLine = %q", got)
	}

	longLine := strings.Repeat("é", 85)
	gotLong := FirstLine(longLine)
	if !strings.HasSuffix(gotLong, "…") || len([]rune(gotLong)) != 81 {
		t.Fatalf("FirstLine long = %q (runes=%d)", gotLong, len([]rune(gotLong)))
	}

	spaceBoundary := strings.Repeat("a", 79) + " trail"
	if got := FirstLine(spaceBoundary); got != strings.Repeat("a", 79)+"…" {
		t.Fatalf("FirstLine space boundary = %q, want trailing space trimmed before ellipsis", got)
	}
}

func TestSanitize(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "strips fences and caps at 7 words", raw: "```A very long title that goes on and on and on```", want: "A very long title that goes on"},
		{name: "strips Title prefix and quotes/punctuation", raw: `Title: "Debug cluster rollout failures."`, want: "Debug cluster rollout failures"},
		{name: "rejects too few words", raw: "Hi", want: ""},
		{name: "normalizes newlines and control runes", raw: "Inspect\nfailing\tkcp\x00webhook", want: "Inspect failing kcp webhook"},
		{name: "shortens to fit MaxBytes", raw: strings.Repeat("abcd ", 2) + strings.Repeat("verylongword", 8) + " end", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Sanitize(tc.raw); got != tc.want {
				t.Fatalf("Sanitize(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestFirstUserMessageAndAsk(t *testing.T) {
	store := assistantmemory.New()
	scope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "helper", OwnerUID: "u1"}
	ctx := context.Background()
	sess, err := store.CreateSession(ctx, assistant.Session{
		Scope: scope, ID: "s1", CreatedBy: "alice", Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []assistant.Item{
		{Cluster: "c1", SessionID: sess.ID, ID: "i1", Type: assistant.ItemReasoning, Status: assistant.ItemCompleted, Content: "thinking"},
		{Cluster: "c1", SessionID: sess.ID, ID: "i2", Type: assistant.ItemUserMessage, Status: assistant.ItemCompleted, Content: "Check prod Redis latency" + PageContextMarker + "{}"},
	} {
		if _, err := store.AppendItem(ctx, item); err != nil {
			t.Fatal(err)
		}
	}

	gotMsg := FirstUserMessage(ctx, store, "c1", sess.ID)
	if gotMsg != "Check prod Redis latency" {
		t.Fatalf("FirstUserMessage = %q", gotMsg)
	}

	stub := &stubChatModel{reply: schema.AssistantMessage("Title: \"Investigate Prod Redis Latency.\"", nil)}
	gotTitle, err := Ask(ctx, func(context.Context, resolve.Settings) (einomodel.BaseChatModel, error) {
		return stub, nil
	}, resolve.Settings{ModelID: "gpt-6-luna"}, gotMsg)
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if gotTitle != "Investigate Prod Redis Latency" {
		t.Fatalf("Ask title = %q", gotTitle)
	}
	if len(stub.got) != 2 || stub.got[1].Content != "Check prod Redis latency" {
		t.Fatalf("unexpected model input: %+v", stub.got)
	}

	// Rejects non-title answers with ErrInvalidTitle.
	bad := &stubChatModel{reply: schema.AssistantMessage("Sure!", nil)}
	if _, err := Ask(ctx, func(context.Context, resolve.Settings) (einomodel.BaseChatModel, error) {
		return bad, nil
	}, resolve.Settings{ModelID: "gpt-6-luna"}, gotMsg); !errors.Is(err, ErrInvalidTitle) {
		t.Fatalf("expected ErrInvalidTitle for invalid 1-word answer, got %v", err)
	}
	nilReply := &stubChatModel{reply: nil}
	if _, err := Ask(ctx, func(context.Context, resolve.Settings) (einomodel.BaseChatModel, error) {
		return nilReply, nil
	}, resolve.Settings{ModelID: "gpt-6-luna"}, gotMsg); !errors.Is(err, ErrInvalidTitle) {
		t.Fatalf("expected ErrInvalidTitle for nil reply, got %v", err)
	}
}
