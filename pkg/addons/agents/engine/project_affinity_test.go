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
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

func TestExtractProjectSignalFromItem(t *testing.T) {
	tests := []struct {
		name string
		item assistant.Item
		want toolProjectSignal
		ok   bool
	}{
		{
			name: "create_project reads name from result",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"name":"chicago-weather-hub","displayName":"Chicago Weather Hub"}`,
				Data:    json.RawMessage(`{"name":"apps__create_project","arguments":"{}"}`),
			},
			want: toolProjectSignal{project: "chicago-weather-hub", mutated: true, created: true},
			ok:   true,
		},
		{
			name: "write_file reads project from arguments",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"ok":true}`,
				Data:    json.RawMessage(`{"name":"apps__write_file","arguments":"{\"project\":\"chicago-weather\",\"path\":\"index.html\"}"}`),
			},
			want: toolProjectSignal{project: "chicago-weather", mutated: true},
			ok:   true,
		},
		{
			name: "list_files is read-only",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"files":[]}`,
				Data:    json.RawMessage(`{"name":"apps__list_files","arguments":"{\"project\":\"chicago-weather\"}"}`),
			},
			want: toolProjectSignal{project: "chicago-weather"},
			ok:   true,
		},
		{
			name: "in_progress item ignored",
			item: assistant.Item{
				Type:   assistant.ItemToolCall,
				Status: assistant.ItemInProgress,
				Data:   json.RawMessage(`{"name":"apps__create_project","arguments":"{\"name\":\"chicago-weather\"}"}`),
			},
			ok: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := extractProjectSignalFromItem(tc.item)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("got (%+v, %v), want (%+v, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestMergeSessionProjectSettings(t *testing.T) {
	t.Run("prepends second created project and preserves existing settings", func(t *testing.T) {
		raw := json.RawMessage(`{"project":"chicago-weather","reasoningEffortByModel":{"m1":"high"}}`)
		encoded, changed := mergeSessionProjectSettings(raw, []toolProjectSignal{
			{project: "chicago-weather-hub", mutated: true, created: true},
		})
		if !changed {
			t.Fatal("expected settings change")
		}
		var got map[string]any
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatal(err)
		}
		if got["project"] != "chicago-weather-hub" {
			t.Fatalf("project = %v, want chicago-weather-hub", got["project"])
		}
		if !reflect.DeepEqual(got["projects"], []any{"chicago-weather-hub", "chicago-weather"}) {
			t.Fatalf("projects = %v", got["projects"])
		}
		effort, _ := got["reasoningEffortByModel"].(map[string]any)
		if effort["m1"] != "high" {
			t.Fatalf("lost reasoningEffortByModel: %v", got["reasoningEffortByModel"])
		}
	})

	t.Run("respects projectUnlinked for read-only calls but rebinds on create", func(t *testing.T) {
		raw := json.RawMessage(`{"projectUnlinked":true}`)
		if _, changed := mergeSessionProjectSettings(raw, []toolProjectSignal{{project: "chicago-weather"}}); changed {
			t.Fatal("expected read-only signal not to relink unlinked session")
		}
		encoded, changed := mergeSessionProjectSettings(raw, []toolProjectSignal{
			{project: "chicago-weather-hub", mutated: true, created: true},
		})
		if !changed {
			t.Fatal("expected create signal to relink session")
		}
		var got map[string]any
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatal(err)
		}
		if _, exists := got["projectUnlinked"]; exists {
			t.Fatalf("expected projectUnlinked cleared, got %v", got)
		}
		if got["project"] != "chicago-weather-hub" {
			t.Fatalf("project = %v, want chicago-weather-hub", got["project"])
		}
	})
}

func TestAdapterSyncsMultiProjectAffinityOnTurnEnd(t *testing.T) {
	ctx := context.Background()
	store := assistantmemory.New()
	adapter, err := New(Options{
		Hooks: &Hooks{},
		Store: store,
		Runtimes: map[string]runtime.Runtime{
			modelruntime.Name: modelruntime.New(modelruntime.Options{}),
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer adapter.Close()

	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: "workspace-assistant", OwnerUID: "u1"}
	viewer := assistant.Viewer{User: "alice", System: true}
	sess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
		Title:    "Weather",
		Settings: json.RawMessage(`{"project":"chicago-weather","reasoningEffortByModel":{"m1":"high"}}`),
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Add >200 historical items from an earlier turn so tail-scanning pagination is exercised.
	for i := 0; i < 205; i++ {
		if _, err := store.AppendItem(ctx, assistant.Item{
			Cluster:   "c1",
			SessionID: sess.ID,
			TurnID:    "turn-old",
			ID:        fmt.Sprintf("old-%d", i),
			Type:      assistant.ItemNotice,
			Status:    assistant.ItemCompleted,
		}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := store.AppendItem(ctx, assistant.Item{
		Cluster:   "c1",
		SessionID: sess.ID,
		TurnID:    "turn-new",
		ID:        "create-hub",
		Type:      assistant.ItemToolCall,
		Status:    assistant.ItemCompleted,
		Content:   `{"name":"chicago-weather-hub"}`,
		Data:      json.RawMessage(`{"name":"apps__create_project","arguments":"{}"}`),
	}); err != nil {
		t.Fatal(err)
	}

	// Pass an already-canceled context (simulating an interrupted turn after tool creation).
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()

	adapter.onTurnEnd(canceledCtx, sess, assistant.Turn{ID: "turn-new", Status: assistant.TurnInterrupted})

	updated, err := adapter.Engine().Session(ctx, scope, viewer, sess.ID)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(updated.Settings, &got); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if got["project"] != "chicago-weather-hub" {
		t.Fatalf("project = %v, want chicago-weather-hub", got["project"])
	}
	if !reflect.DeepEqual(got["projects"], []any{"chicago-weather-hub", "chicago-weather"}) {
		t.Fatalf("projects = %v, want [chicago-weather-hub chicago-weather]", got["projects"])
	}
	effort, _ := got["reasoningEffortByModel"].(map[string]any)
	if effort["m1"] != "high" {
		t.Fatalf("lost reasoningEffortByModel: %v", got["reasoningEffortByModel"])
	}
}

func TestExtractProjectSignalFromHarnessToolFormats(t *testing.T) {
	cases := []struct {
		name string
		item assistant.Item
		want toolProjectSignal
		ok   bool
	}{
		{
			name: "claude create_project with empty args",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"displayName":"Pomodoro Timer","name":"pomodoro-timer"}`,
				Data:    json.RawMessage(`{"name":"platform: apps__create_project","arguments":"{}"}`),
			},
			want: toolProjectSignal{project: "pomodoro-timer", mutated: true, created: true},
			ok:   true,
		},
		{
			name: "codex create_project nested arguments",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: "",
				Data:    json.RawMessage(`{"name":"platform: apps__create_project","arguments":"{\"server\":\"platform\",\"tool\":\"apps__create_project\",\"arguments\":{\"name\":\"tip-calculator\",\"displayName\":\"Tip Calculator\"}}"}`),
			},
			want: toolProjectSignal{project: "tip-calculator", mutated: true, created: true},
			ok:   true,
		},
		{
			name: "codex write_file nested arguments",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: "",
				Data:    json.RawMessage(`{"name":"platform: apps__write_file","arguments":"{\"server\":\"platform\",\"tool\":\"apps__write_file\",\"arguments\":{\"project\":\"tip-calculator\",\"path\":\"src/main.js\"}}"}`),
			},
			want: toolProjectSignal{project: "tip-calculator", mutated: true},
			ok:   true,
		},
		{
			name: "antigravity create_project with MCP Tool prefix and Arguments wrapper",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"displayName":"Unit Converter","name":"unit-converter"}`,
				Data:    json.RawMessage(`{"name":"MCP Tool apps__create_project","arguments":"{\"Arguments\":{\"name\":\"unit-converter\"},\"ServerName\":\"platform\",\"ToolName\":\"apps__create_project\"}"}`),
			},
			want: toolProjectSignal{project: "unit-converter", mutated: true, created: true},
			ok:   true,
		},
		{
			name: "antigravity get_project with MCP Tool prefix and Arguments wrapper",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: "",
				Data:    json.RawMessage(`{"name":"MCP Tool apps__get_project","arguments":"{\"Arguments\":{\"project\":\"unit-converter\"},\"ServerName\":\"platform\",\"ToolName\":\"apps__get_project\"}"}`),
			},
			want: toolProjectSignal{project: "unit-converter"},
			ok:   true,
		},
		{
			name: "mcp__platform__apps__ prefix",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"name":"notes-app"}`,
				Data:    json.RawMessage(`{"name":"mcp__platform__apps__create_project","arguments":"{}"}`),
			},
			want: toolProjectSignal{project: "notes-app", mutated: true, created: true},
			ok:   true,
		},
		{
			name: "wrapper with outer name prefers nested arguments",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: "",
				Data:    json.RawMessage(`{"name":"platform: apps__write_file","arguments":"{\"name\":\"apps__write_file\",\"arguments\":{\"project\":\"real-proj\",\"path\":\"index.html\"}}"}`),
			},
			want: toolProjectSignal{project: "real-proj", mutated: true},
			ok:   true,
		},
		{
			name: "rejects antigravity schema file read",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"name":"apps__create_project"}`,
				Data:    json.RawMessage(`{"name":"File ../../../../antigravity-home/.gemini/antigravity-cli/mcp/platform/apps__create_project.json","arguments":"{\"Path\":\"/tmp/apps__create_project.json\"}"}`),
			},
			ok: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := extractProjectSignalFromItem(tc.item)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v (got %+v)", ok, tc.ok, got)
			}
			if ok && got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRecordHarnessProjectToolCall(t *testing.T) {
	ctx := context.Background()
	store := assistantmemory.New()
	adapter, err := New(Options{
		Hooks:    &Hooks{},
		Store:    store,
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)

	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: "coder", OwnerUID: "u1"}
	viewer := assistant.Viewer{User: "alice", System: true}
	sess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
		ID:         "s-harness-bind",
		Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	turn := assistant.Turn{ID: "t1", Cluster: "c1", SessionID: sess.ID, Trigger: "chat"}

	// Mid-turn create_project immediately persists settings and emits EventSessionUpdated.
	adapter.RecordHarnessProjectToolCall(ctx, scope, turn, "apps__create_project", json.RawMessage(`{"name":"unit-converter"}`), `{"name":"unit-converter"}`)
	updated, err := adapter.Engine().Session(ctx, scope, viewer, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(updated.Settings, &got); err != nil {
		t.Fatal(err)
	}
	if got["project"] != "unit-converter" || !reflect.DeepEqual(got["projects"], []any{"unit-converter"}) {
		t.Fatalf("after create_project, settings = %v", got)
	}
	events, err := store.ListEvents(ctx, "c1", sess.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var sawUpdated bool
	for _, ev := range events {
		if ev.Type == assistant.EventSessionUpdated {
			sawUpdated = true
		}
	}
	if !sawUpdated {
		t.Fatalf("expected EventSessionUpdated, got %+v", events)
	}

	// Unlinked session ignores read-only calls, re-links on mutating calls.
	if _, err := adapter.Engine().EditSession(ctx, scope, viewer, sess.ID, assistantstore.SessionUpdate{
		Settings: json.RawMessage(`{"projectUnlinked":true}`),
	}); err != nil {
		t.Fatal(err)
	}
	adapter.RecordHarnessProjectToolCall(ctx, scope, turn, "apps__get_project", json.RawMessage(`{"project":"other-app"}`), `{}`)
	afterRead, _ := adapter.Engine().Session(ctx, scope, viewer, sess.ID)
	if strings.Contains(string(afterRead.Settings), "other-app") {
		t.Fatalf("unlinked session should ignore read-only tool call: %s", afterRead.Settings)
	}
	adapter.RecordHarnessProjectToolCall(ctx, scope, turn, "apps__write_file", json.RawMessage(`{"project":"relinked-app","path":"index.html"}`), `{}`)
	afterWrite, _ := adapter.Engine().Session(ctx, scope, viewer, sess.ID)
	if !strings.Contains(string(afterWrite.Settings), `"project":"relinked-app"`) {
		t.Fatalf("unlinked session should re-link on mutation: %s", afterWrite.Settings)
	}

	// Side-question session is skipped.
	sq, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
		ID:         "s-sq",
		Visibility: assistant.VisibilityShared,
		Settings:   json.RawMessage(`{"kind":"side-question","parentSessionId":"s-harness-bind"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	adapter.RecordHarnessProjectToolCall(ctx, scope, assistant.Turn{ID: "t2", Cluster: "c1", SessionID: sq.ID, Trigger: "chat"}, "apps__create_project", json.RawMessage(`{"name":"sq-app"}`), `{"name":"sq-app"}`)
	sqAfter, _ := adapter.Engine().Session(ctx, scope, viewer, sq.ID)
	if strings.Contains(string(sqAfter.Settings), "sq-app") {
		t.Fatalf("side-question session should not bind project: %s", sqAfter.Settings)
	}

	// Local-folder (edgeWorkspace) session is skipped.
	local, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
		ID:         "s-local",
		Visibility: assistant.VisibilityShared,
		Settings:   json.RawMessage(`{"edgeWorkspace":{"primaryFolderId":"repo-1","mode":"worktree"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	adapter.RecordHarnessProjectToolCall(ctx, scope, assistant.Turn{ID: "t3", Cluster: "c1", SessionID: local.ID, Trigger: "chat"}, "apps__create_project", json.RawMessage(`{"name":"local-should-skip"}`), `{"name":"local-should-skip"}`)
	localAfter, _ := adapter.Engine().Session(ctx, scope, viewer, local.ID)
	if strings.Contains(string(localAfter.Settings), "local-should-skip") {
		t.Fatalf("edgeWorkspace session should not bind cloud project: %s", localAfter.Settings)
	}

	// Concurrent RecordHarnessProjectToolCall calls on the same session must not lose updates.
	conc, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
		ID:         "s-concurrent",
		Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, proj := range []string{"proj-a", "proj-b"} {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			adapter.RecordHarnessProjectToolCall(ctx, scope, assistant.Turn{ID: "t-" + p, Cluster: "c1", SessionID: conc.ID, Trigger: "chat"}, "apps__write_file", json.RawMessage(`{"project":"`+p+`","path":"index.html"}`), `{}`)
		}(proj)
	}
	wg.Wait()
	concAfter, err := adapter.Engine().Session(ctx, scope, viewer, conc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(concAfter.Settings), "proj-a") || !strings.Contains(string(concAfter.Settings), "proj-b") {
		t.Fatalf("concurrent updates lost a project: %s", concAfter.Settings)
	}
}
