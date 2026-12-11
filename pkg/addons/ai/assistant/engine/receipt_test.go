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

package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
)

// lookedAt is the object the harness's "look" tool says it read.
var lookedAt = mcpsources.Get(mcpsources.Object{
	Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances", Name: "checkout",
	UID: "b4facd47-351a-4736-ae36-d19ed124540c",
})

func toolItems(t *testing.T, h *harness, s assistant.Session) map[string]toolData {
	t.Helper()
	items, err := h.a.Items(h.ctx(), h.scope, alice, s.ID, store.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]toolData{}
	for _, it := range items {
		if it.Type != assistant.ItemToolCall {
			continue
		}
		var d toolData
		if err := json.Unmarshal(it.Data, &d); err != nil {
			t.Fatal(err)
		}
		out[d.CallID] = d
	}
	return out
}

func TestToolItemCarriesItsReceipt(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("1", "look", `{}`), call("2", "deploy", `{}`), say("done"))
	s := h.session(h.a, alice)
	turn := h.wait(h.start(h.a, s, "look then deploy", ""), assistant.TurnWaiting)

	items := toolItems(t, h, s)
	if got := items["1"].Sources; len(got) != 1 || got[0].Object.UID != lookedAt.Object.UID || got[0].Access[0].Verb != "get" {
		t.Fatalf("look's item sources = %+v", got)
	}
	raw, _ := json.Marshal(items["1"])
	var wire map[string]any
	_ = json.Unmarshal(raw, &wire)
	if _, ok := wire["sources"]; !ok {
		t.Fatalf("sources are not a top-level field of the item data: %s", raw)
	}

	// Approving resumes the turn on the other engine; the look item keeps
	// what it recorded and deploy, which recorded nothing, has none.
	pending, err := h.b.Requests(h.ctx(), h.scope, alice, s.ID, assistant.RequestPending)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending %+v: %v", pending, err)
	}
	if _, err := h.b.Respond(h.ctx(), h.scope, alice, s.ID, pending[0].ID, Response{Approved: true}); err != nil {
		t.Fatal(err)
	}
	h.wait(turn, assistant.TurnCompleted)
	items = toolItems(t, h, s)
	if len(items["1"].Sources) != 1 || len(items["2"].Sources) != 0 {
		t.Fatalf("after resume: look %+v, deploy %+v", items["1"].Sources, items["2"].Sources)
	}
}

func TestProjectRedactsRenderUIArguments(t *testing.T) {
	items := []assistant.Item{
		{
			ID:     "msg-1",
			TurnID: "turn-1",
			Type:   assistant.ItemAgentMessage,
			Status: assistant.ItemCompleted,
			Data: mustJSON(messageData{
				ToolCalls: []runtime.ToolCall{
					{
						ID:        "c1",
						Name:      tools.RenderUIName,
						Arguments: `{"id":"checkout","title":"Checkout","placement":"workbench","html":"<html><body>SECRET_RAW_HTML</body></html>"}`,
					},
				},
			}),
		},
		{
			ID:      "tool-1",
			TurnID:  "turn-1",
			Type:    assistant.ItemToolCall,
			Status:  assistant.ItemCompleted,
			Content: "Rendered interactive UI",
			Data:    mustJSON(toolData{CallID: "c1", Name: tools.RenderUIName}),
		},
	}
	msgs := project(items)
	if len(msgs) != 2 || len(msgs[0].ToolCalls) != 1 {
		t.Fatalf("unexpected projected messages: %+v", msgs)
	}
	args := msgs[0].ToolCalls[0].Arguments
	if strings.Contains(args, "SECRET_RAW_HTML") {
		t.Fatalf("expected raw HTML redacted in replayed tool call arguments: %s", args)
	}
	if !strings.Contains(args, `"id":"checkout"`) || !strings.Contains(args, `"title":"Checkout"`) {
		t.Fatalf("expected metadata preserved in redacted arguments: %s", args)
	}
}

func TestRunnerRedactsFailedRenderUIArguments(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	hugeArgs := `{"id":"big","title":"Too Big","placement":"workbench","html":"FAILED_RAW_HTML_SECRET"}`
	h.script.add(call("1", tools.RenderUIName, hugeArgs), say("done"))
	s := h.session(h.a, alice)
	turn := h.wait(h.start(h.a, s, "try big ui", ""), assistant.TurnCompleted)
	_ = turn

	items := toolItems(t, h, s)
	td, ok := items["1"]
	if !ok {
		t.Fatalf("missing tool item for failed render_ui: %+v", items)
	}
	if !td.Error {
		t.Fatalf("expected failed render_ui call when tool is unmounted/errored, got %+v", td)
	}
	if strings.Contains(td.Arguments, "FAILED_RAW_HTML_SECRET") {
		t.Fatalf("failed render_ui tool item persisted unredacted HTML arguments: %s", td.Arguments)
	}
	if !strings.Contains(td.Arguments, `"id":"big"`) {
		t.Fatalf("expected metadata preserved on failed render_ui redaction: %s", td.Arguments)
	}

	rawItems, err := h.a.Items(h.ctx(), h.scope, alice, s.ID, store.ListOptions{})
	if err != nil {
		t.Fatalf("list items: %v", err)
	}
	for _, it := range rawItems {
		if it.Type != assistant.ItemAgentMessage {
			continue
		}
		if strings.Contains(string(it.Data), "FAILED_RAW_HTML_SECRET") {
			t.Fatalf("agent_message item persisted unredacted HTML in toolCalls: %s", it.Data)
		}
		var md messageData
		if err := json.Unmarshal(it.Data, &md); err == nil && len(md.ToolCalls) > 0 && md.ToolCalls[0].Name == tools.RenderUIName {
			if !strings.Contains(md.ToolCalls[0].Arguments, `"id":"big"`) {
				t.Fatalf("expected metadata preserved in agent_message toolCalls: %s", md.ToolCalls[0].Arguments)
			}
		}
	}
}
