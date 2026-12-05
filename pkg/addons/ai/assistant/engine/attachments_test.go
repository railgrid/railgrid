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
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

func TestATurnCarriesItsAttachments(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityShared))
	h.script.add(say("a cat"))
	s := h.session(h.a, alice)
	put := func(by string) assistant.Attachment {
		a, err := h.store.PutAttachment(h.ctx(), assistant.Attachment{Scope: h.scope, CreatedBy: by, Filename: "cat.png", MediaType: "image/png",
			Size: 3, SHA256: "abc", BlobRef: "b/" + by, ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	mine, bobs := put("alice"), put("bob")

	// Another's upload, too many, data that is not an object: refused.
	for name, req := range map[string]TurnRequest{
		"bob's":    {Content: "look", Attachments: []string{bobs.ID}},
		"repeated": {Content: "look", Attachments: []string{mine.ID, mine.ID}},
		"data":     {Content: "look", Attachments: []string{mine.ID}, Data: json.RawMessage(`[1]`)},
		"missing":  {Content: "look", Attachments: []string{"nope"}},
	} {
		if _, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, req); err == nil {
			t.Errorf("%s: a turn started", name)
		}
	}

	turn, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "look", Attachments: []string{mine.ID}, Data: json.RawMessage(`{"skills":["x"]}`)})
	if err != nil {
		t.Fatal(err)
	}
	h.wait(turn, assistant.TurnCompleted)
	bound, err := h.store.GetAttachment(h.ctx(), h.scope, mine.ID)
	if err != nil || bound.SessionID != s.ID || bound.TurnID != turn.ID || !bound.ExpiresAt.IsZero() {
		t.Errorf("attachment after the turn: %+v, %v", bound, err)
	}
	items, err := h.a.Items(h.ctx(), h.scope, alice, s.ID, store.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]json.RawMessage
	_ = json.Unmarshal(items[0].Data, &data)
	if string(data["attachments"]) != `["`+mine.ID+`"]` || string(data["skills"]) != `["x"]` {
		t.Errorf("the message's data: %s", items[0].Data)
	}
	reqs := h.script.requests()
	if len(reqs) == 0 || !slices.Equal(reqs[0].Messages[0].Attachments, []string{mine.ID}) {
		t.Errorf("the model was not sent the message's attachments: %+v", reqs)
	}

	// A second session may not take it.
	other := h.session(h.a, alice)
	if _, err := h.a.StartTurn(h.ctx(), h.scope, alice, other.ID, TurnRequest{Content: "again", Attachments: []string{mine.ID}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("another session took the attachment: %v", err)
	}
}
