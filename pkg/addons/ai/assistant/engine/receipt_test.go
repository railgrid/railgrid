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
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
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
