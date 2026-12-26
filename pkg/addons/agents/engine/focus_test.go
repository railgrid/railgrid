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
	"context"
	"encoding/json"
	"strings"
	"testing"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	harnessruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func TestUpdateFocusToolAppendsEventAndValidatesInput(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: "coder", OwnerUID: "u1"}
	session, err := st.CreateSession(ctx, assistant.Session{Scope: scope, ID: "s1", CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	turn := assistant.Turn{ID: "t1", Cluster: scope.Cluster, SessionID: session.ID, Trigger: "chat", Status: assistant.TurnRunning, Actor: "alice"}

	adapter := &Adapter{store: st}
	src := adapter.focusTools(assistantengine.TurnContext{Session: session, Turn: turn})
	set, err := src.Open(ctx, tools.TurnInfo{Scope: scope, SessionID: session.ID, TurnID: turn.ID, Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Tools) != 1 || set.Tools[0].Name != UpdateFocusToolName {
		t.Fatalf("tools = %+v, want single %s tool", set.Tools, UpdateFocusToolName)
	}
	tool := set.Tools[0]
	if v, _ := Approver(agentsv1alpha1.AutonomySuggest, []string{"*"}).Approve(ctx, tools.Call{}, tool); v != tools.Allow {
		t.Fatalf("update_focus under suggest = %s, want Allow", v)
	}
	if _, err := tool.Exec(ctx, json.RawMessage(`{"focus":"   "}`)); err == nil {
		t.Fatalf("expected error for blank focus")
	}

	longFocus := strings.Repeat("word ", 60)
	args, _ := json.Marshal(map[string]string{"focus": longFocus})
	out, err := tool.Exec(ctx, args)
	if err != nil || out != "OK" {
		t.Fatalf("Exec = (%q, %v), want (OK, nil)", out, err)
	}
	// Consecutive duplicate focus updates in the same turn are deduplicated.
	out, err = tool.Exec(ctx, args)
	if err != nil || out != "OK" {
		t.Fatalf("duplicate Exec = (%q, %v), want (OK, nil)", out, err)
	}

	events, err := st.ListEvents(ctx, scope.Cluster, session.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var focusEvents []assistant.Event
	for _, ev := range events {
		if ev.Type == harnessruntime.FocusEvent {
			focusEvents = append(focusEvents, ev)
		}
	}
	if len(focusEvents) != 1 {
		t.Fatalf("got %d focus events, want 1", len(focusEvents))
	}
	var payload struct {
		Focus string `json:"focus"`
	}
	if err := json.Unmarshal(focusEvents[0].Data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Focus == "" || len([]rune(payload.Focus)) > maxFocusChars {
		t.Fatalf("unexpected focus payload: %q (len=%d)", payload.Focus, len([]rune(payload.Focus)))
	}
	if strings.Contains(payload.Focus, "  ") {
		t.Fatalf("expected normalized whitespace in focus payload: %q", payload.Focus)
	}

	if strings.Contains(harnessWorkspacePrompt(false, false), UpdateFocusToolName) {
		t.Fatalf("harnessWorkspacePrompt(false, false) should omit %s", UpdateFocusToolName)
	}
	if !strings.Contains(harnessWorkspacePrompt(true, false), UpdateFocusToolName) {
		t.Fatalf("harnessWorkspacePrompt(true, false) should mention %s", UpdateFocusToolName)
	}
}
