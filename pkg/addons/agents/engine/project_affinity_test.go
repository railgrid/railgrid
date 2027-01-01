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
	"errors"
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
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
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
			name: "select_project_template is mutating",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"ok":true}`,
				Data:    json.RawMessage(`{"name":"apps__select_project_template","arguments":"{\"project\":\"chicago-weather\",\"template\":\"simple-webapp\"}"}`),
			},
			want: toolProjectSignal{project: "chicago-weather", mutated: true},
			ok:   true,
		},
		{
			name: "list_files is read-only and ignored",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"files":[]}`,
				Data:    json.RawMessage(`{"name":"apps__list_files","arguments":"{\"project\":\"chicago-weather\"}"}`),
			},
			ok: false,
		},
		{
			name: "get_project is read-only and ignored",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"name":"chicago-weather"}`,
				Data:    json.RawMessage(`{"name":"apps__get_project","arguments":"{\"project\":\"chicago-weather\"}"}`),
			},
			ok: false,
		},
		{
			name: "read_file is read-only and ignored",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"content":"hello"}`,
				Data:    json.RawMessage(`{"name":"apps__read_file","arguments":"{\"project\":\"chicago-weather\",\"path\":\"SPEC.md\"}"}`),
			},
			ok: false,
		},
		{
			name: "errored completed tool item with bool error is ignored",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: `{"error":"invalid project name"}`,
				Data:    json.RawMessage(`{"name":"apps__create_project","arguments":"{\"name\":\"bad-app\"}","error":true}`),
			},
			ok: false,
		},
		{
			name: "errored completed tool item with string error is ignored",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: ``,
				Data:    json.RawMessage(`{"name":"apps__write_file","arguments":"{\"project\":\"bad-app\"}","error":"conflict"}`),
			},
			ok: false,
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
	t.Run("unscoped thread auto-homes on create_project and records touchedProjects", func(t *testing.T) {
		encoded, changed := mergeSessionProjectSettings(json.RawMessage(`{}`), []toolProjectSignal{
			{project: "app-1", mutated: true, created: true},
		})
		if !changed {
			t.Fatal("expected settings change")
		}
		var got map[string]any
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatal(err)
		}
		if got["project"] != "app-1" {
			t.Fatalf("project = %v, want app-1", got["project"])
		}
		if !reflect.DeepEqual(got["touchedProjects"], []any{"app-1"}) {
			t.Fatalf("touchedProjects = %v, want [app-1]", got["touchedProjects"])
		}
		if _, exists := got["projects"]; exists {
			t.Fatalf("must not write legacy projects key: %v", got)
		}
	})

	t.Run("unscoped thread stays unhomed on existing-project mutation and records touchedProjects", func(t *testing.T) {
		encoded, changed := mergeSessionProjectSettings(json.RawMessage(`{}`), []toolProjectSignal{
			{project: "app-1", mutated: true},
		})
		if !changed {
			t.Fatal("expected settings change")
		}
		var got map[string]any
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatal(err)
		}
		if _, exists := got["project"]; exists {
			t.Fatalf("expected project unset on mutation, got %v", got)
		}
		if !reflect.DeepEqual(got["touchedProjects"], []any{"app-1"}) {
			t.Fatalf("touchedProjects = %v, want [app-1]", got["touchedProjects"])
		}
	})

	t.Run("already-homed thread keeps its home project and appends to touchedProjects", func(t *testing.T) {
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
		if got["project"] != "chicago-weather" {
			t.Fatalf("project = %v, want chicago-weather", got["project"])
		}
		if !reflect.DeepEqual(got["touchedProjects"], []any{"chicago-weather-hub"}) {
			t.Fatalf("touchedProjects = %v, want [chicago-weather-hub]", got["touchedProjects"])
		}
		if _, exists := got["projects"]; exists {
			t.Fatalf("must not write legacy projects key: %v", got)
		}
		effort, _ := got["reasoningEffortByModel"].(map[string]any)
		if effort["m1"] != "high" {
			t.Fatalf("lost reasoningEffortByModel: %v", got["reasoningEffortByModel"])
		}
	})

	t.Run("custom folder thread stays in folder and records touchedProjects", func(t *testing.T) {
		raw := json.RawMessage(`{"folder":"Work"}`)
		encoded, changed := mergeSessionProjectSettings(raw, []toolProjectSignal{
			{project: "foo", mutated: true, created: true},
		})
		if !changed {
			t.Fatal("expected settings change")
		}
		var got map[string]any
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatal(err)
		}
		if got["folder"] != "Work" {
			t.Fatalf("folder = %v, want Work", got["folder"])
		}
		if _, exists := got["project"]; exists {
			t.Fatalf("foldered thread must not be auto-homed: %v", got)
		}
		if !reflect.DeepEqual(got["touchedProjects"], []any{"foo"}) {
			t.Fatalf("touchedProjects = %v, want [foo]", got["touchedProjects"])
		}
	})

	t.Run("explicitly unlinked thread stays unlinked on create and write while recording touchedProjects", func(t *testing.T) {
		raw := json.RawMessage(`{"projectUnlinked":true}`)
		if _, changed := mergeSessionProjectSettings(raw, []toolProjectSignal{{project: "chicago-weather"}}); changed {
			t.Fatal("expected read-only signal to be ignored")
		}
		encoded, changed := mergeSessionProjectSettings(raw, []toolProjectSignal{
			{project: "chicago-weather-hub", mutated: true, created: true},
		})
		if !changed {
			t.Fatal("expected touchedProjects change")
		}
		var got map[string]any
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatal(err)
		}
		if unlinked, _ := got["projectUnlinked"].(bool); !unlinked {
			t.Fatalf("expected projectUnlinked preserved as true, got %v", got)
		}
		if _, exists := got["project"]; exists {
			t.Fatalf("unlinked thread must not be re-homed: %v", got)
		}
		if !reflect.DeepEqual(got["touchedProjects"], []any{"chicago-weather-hub"}) {
			t.Fatalf("touchedProjects = %v, want [chicago-weather-hub]", got["touchedProjects"])
		}
	})

	t.Run("legacy projects array is not copied into touchedProjects", func(t *testing.T) {
		raw := json.RawMessage(`{"project":"a","projects":["a","b","c"]}`)
		encoded, changed := mergeSessionProjectSettings(raw, []toolProjectSignal{
			{project: "d", mutated: true},
		})
		if !changed {
			t.Fatal("expected touchedProjects change")
		}
		var got map[string]any
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatal(err)
		}
		if got["project"] != "a" {
			t.Fatalf("project = %v, want a", got["project"])
		}
		if !reflect.DeepEqual(got["touchedProjects"], []any{"d"}) {
			t.Fatalf("touchedProjects = %v, want [d]", got["touchedProjects"])
		}
	})

	t.Run("buildProjectAffinityPatch emits only changed keys", func(t *testing.T) {
		raw := json.RawMessage(`{"folder":"Work","reasoningEffortByModel":{"m1":"high"}}`)
		merged, changed := mergeSessionProjectSettings(raw, []toolProjectSignal{
			{project: "foo", mutated: true, created: true},
		})
		if !changed {
			t.Fatal("expected change")
		}
		patch, ok := buildProjectAffinityPatch(raw, merged)
		if !ok {
			t.Fatal("expected patch")
		}
		var got map[string]any
		if err := json.Unmarshal(patch, &got); err != nil {
			t.Fatal(err)
		}
		if _, hasProject := got["project"]; hasProject {
			t.Fatalf("did not expect project in patch: %v", got)
		}
		if _, hasFolder := got["folder"]; hasFolder {
			t.Fatalf("did not expect folder in patch: %v", got)
		}
		if !reflect.DeepEqual(got["touchedProjects"], []any{"foo"}) {
			t.Fatalf("touchedProjects patch = %v, want [foo]", got["touchedProjects"])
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
	if got["project"] != "chicago-weather" {
		t.Fatalf("project = %v, want chicago-weather", got["project"])
	}
	if !reflect.DeepEqual(got["touchedProjects"], []any{"chicago-weather-hub"}) {
		t.Fatalf("touchedProjects = %v, want [chicago-weather-hub]", got["touchedProjects"])
	}
	if _, exists := got["projects"]; exists {
		t.Fatalf("must not write legacy projects key: %v", got)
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
			name: "antigravity get_project is read-only and ignored",
			item: assistant.Item{
				Type:    assistant.ItemToolCall,
				Status:  assistant.ItemCompleted,
				Content: "",
				Data:    json.RawMessage(`{"name":"MCP Tool apps__get_project","arguments":"{\"Arguments\":{\"project\":\"unit-converter\"},\"ServerName\":\"platform\",\"ToolName\":\"apps__get_project\"}"}`),
			},
			ok: false,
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
	if got["project"] != "unit-converter" || !reflect.DeepEqual(got["touchedProjects"], []any{"unit-converter"}) {
		t.Fatalf("after create_project, settings = %v", got)
	}
	if _, exists := got["projects"]; exists {
		t.Fatalf("must not write legacy projects key: %v", got)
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

	// Unlinked session ignores read-only calls and stays unlinked on mutations while recording touchedProjects.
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
	adapter.RecordHarnessProjectToolCall(ctx, scope, turn, "apps__write_file", json.RawMessage(`{"project":"touched-app","path":"index.html"}`), `{}`)
	afterWrite, _ := adapter.Engine().Session(ctx, scope, viewer, sess.ID)
	var afterWriteMap map[string]any
	if err := json.Unmarshal(afterWrite.Settings, &afterWriteMap); err != nil {
		t.Fatal(err)
	}
	if unlinked, _ := afterWriteMap["projectUnlinked"].(bool); !unlinked {
		t.Fatalf("unlinked session must remain unlinked on mutation: %s", afterWrite.Settings)
	}
	if _, exists := afterWriteMap["project"]; exists {
		t.Fatalf("unlinked session must not gain project on mutation: %s", afterWrite.Settings)
	}
	if !reflect.DeepEqual(afterWriteMap["touchedProjects"], []any{"touched-app"}) {
		t.Fatalf("expected touchedProjects=[touched-app], got %s", afterWrite.Settings)
	}

	// Unscoped session stays unhomed on write_file while preserving concurrent touchedProjects updates.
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
	var concMap map[string]any
	if err := json.Unmarshal(concAfter.Settings, &concMap); err != nil {
		t.Fatal(err)
	}
	if _, exists := concMap["project"]; exists {
		t.Fatalf("unscoped write_file must not auto-home: %s", concAfter.Settings)
	}
	if !strings.Contains(string(concAfter.Settings), "proj-a") || !strings.Contains(string(concAfter.Settings), "proj-b") {
		t.Fatalf("concurrent updates lost a project: %s", concAfter.Settings)
	}
}

func TestProjectToolMiddleware(t *testing.T) {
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

	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: "workspace-assistant", OwnerUID: "u1"}
	viewer := assistant.Viewer{User: "alice", System: true}
	sess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
		ID:         "s-mw",
		Visibility: assistant.VisibilityPrivate,
	})
	if err != nil {
		t.Fatal(err)
	}
	turn := assistant.Turn{ID: "t1", Cluster: "c1", SessionID: sess.ID, Trigger: "chat"}
	mw := adapter.projectToolMiddleware(scope, turn)

	readTool := mw(tools.Tool{
		Name: "apps__get_project",
		Exec: func(context.Context, json.RawMessage) (string, error) {
			return `{"name":"readonly-proj"}`, nil
		},
	})
	if _, err := readTool.Exec(ctx, json.RawMessage(`{"project":"readonly-proj"}`)); err != nil {
		t.Fatal(err)
	}
	afterRead, _ := adapter.Engine().Session(ctx, scope, viewer, sess.ID)
	if strings.Contains(string(afterRead.Settings), "readonly-proj") {
		t.Fatalf("read tool should not update settings: %s", afterRead.Settings)
	}

	eventsBefore, _ := store.ListEvents(ctx, "c1", sess.ID, 0, 50)
	for _, ev := range eventsBefore {
		if ev.Type == assistant.EventSessionUpdated {
			t.Fatalf("did not expect EventSessionUpdated after read tool, got %+v", eventsBefore)
		}
	}

	createTool := mw(tools.Tool{
		Name: "apps__create_project",
		Exec: func(context.Context, json.RawMessage) (string, error) {
			return `{"name":"created-proj"}`, nil
		},
	})
	if _, err := createTool.Exec(ctx, json.RawMessage(`{"name":"created-proj"}`)); err != nil {
		t.Fatal(err)
	}
	afterCreate, _ := adapter.Engine().Session(ctx, scope, viewer, sess.ID)
	var got map[string]any
	if err := json.Unmarshal(afterCreate.Settings, &got); err != nil {
		t.Fatal(err)
	}
	if got["project"] != "created-proj" || !reflect.DeepEqual(got["touchedProjects"], []any{"created-proj"}) {
		t.Fatalf("after create_project via middleware, settings = %v", got)
	}
	eventsAfter, _ := store.ListEvents(ctx, "c1", sess.ID, 0, 50)
	var sawUpdated bool
	for _, ev := range eventsAfter {
		if ev.Type == assistant.EventSessionUpdated {
			sawUpdated = true
		}
	}
	if !sawUpdated {
		t.Fatalf("expected EventSessionUpdated after create_project via middleware, got %+v", eventsAfter)
	}

	// Failed create_project (err != nil) via middleware must not mutate settings or emit EventSessionUpdated.
	failSess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
		ID:         "s-mw-fail",
		Visibility: assistant.VisibilityPrivate,
	})
	if err != nil {
		t.Fatal(err)
	}
	failMW := adapter.projectToolMiddleware(scope, assistant.Turn{ID: "t2", Cluster: "c1", SessionID: failSess.ID, Trigger: "chat"})
	failTool := failMW(tools.Tool{
		Name: "apps__create_project",
		Exec: func(context.Context, json.RawMessage) (string, error) {
			return `{"name":"should-not-bind"}`, errors.New("boom")
		},
	})
	if _, err := failTool.Exec(ctx, json.RawMessage(`{"name":"should-not-bind"}`)); err == nil {
		t.Fatal("expected error from failing tool")
	}
	afterFail, _ := adapter.Engine().Session(ctx, scope, viewer, failSess.ID)
	if strings.Contains(string(afterFail.Settings), "should-not-bind") {
		t.Fatalf("failed create_project must not update settings: %s", afterFail.Settings)
	}
	failEvents, _ := store.ListEvents(ctx, "c1", failSess.ID, 0, 50)
	for _, ev := range failEvents {
		if ev.Type == assistant.EventSessionUpdated {
			t.Fatalf("did not expect EventSessionUpdated after failed create_project, got %+v", failEvents)
		}
	}
}

func TestMonorepoSiblingProjectAffinityAndRedirectError(t *testing.T) {
	// Editing sibling Project B via Project B's tools keeps Project A as home and records B in touchedProjects.
	sig, ok := extractProjectSignal("apps__write_file", `{"project":"proj-b","path":"apps/b/main.ts"}`, `{"ok":true}`)
	if !ok || sig != (toolProjectSignal{project: "proj-b", mutated: true}) {
		t.Fatalf("unexpected signal for sibling write: (%+v, %v)", sig, ok)
	}
	merged, changed := mergeSessionProjectSettings(json.RawMessage(`{"project":"proj-a","touchedProjects":["proj-a"]}`), []toolProjectSignal{sig})
	if !changed {
		t.Fatal("expected touchedProjects update for sibling project")
	}
	var got map[string]any
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatal(err)
	}
	if got["project"] != "proj-a" {
		t.Fatalf("home project changed: got %v, want proj-a", got["project"])
	}
	if !reflect.DeepEqual(got["touchedProjects"], []any{"proj-a", "proj-b"}) {
		t.Fatalf("touchedProjects = %v, want [proj-a proj-b]", got["touchedProjects"])
	}

	// A write rejected with OwnedBySiblingProject in the JSON payload must not record a mutation.
	if sigErr, okErr := extractProjectSignal(
		"apps__write_file",
		`{"project":"proj-a","path":"apps/b/main.ts"}`,
		`{"error":{"code":"OwnedBySiblingProject","message":"use proj-b"},"conflict":{"code":"OwnedBySiblingProject","path":"apps/b/main.ts","ownerProject":"proj-b"}}`,
	); okErr {
		t.Fatalf("expected OwnedBySiblingProject error to be ignored, got %+v", sigErr)
	}
	if sigConflict, okConflict := extractProjectSignal(
		"apps__edit_file",
		`{"project":"proj-a","path":"apps/b/main.ts"}`,
		`{"conflict":{"code":"OwnedBySiblingProject","ownerProject":"proj-b"}}`,
	); okConflict {
		t.Fatalf("expected OwnedBySiblingProject conflict to be ignored, got %+v", sigConflict)
	}

	// Real verbs.WriteError envelope nests conflict under error.details.conflict.
	if sigNested, okNested := extractProjectSignal(
		"apps__write_file",
		`{"project":"proj-a","path":"apps/b/main.ts"}`,
		`{"error":{"code":"Conflict","message":"owned by sibling","details":{"conflict":{"code":"OwnedBySiblingProject","path":"apps/b/main.ts","ownerProject":"proj-b"}}}}`,
	); okNested {
		t.Fatalf("expected nested details.conflict OwnedBySiblingProject to be ignored, got %+v", sigNested)
	}
	if sigDetailsOnly, okDetailsOnly := extractProjectSignal(
		"apps__edit_file",
		`{"project":"proj-a","path":"docs/notes.md"}`,
		`{"details":{"conflict":{"code":"OutsideProjectClosure","path":"docs/notes.md"}}}`,
	); okDetailsOnly {
		t.Fatalf("expected details.conflict OutsideProjectClosure to be ignored, got %+v", sigDetailsOnly)
	}

	// Failed create_project calls must never bind affinity via args.name.
	if sigCreateJSON, okCreateJSON := extractProjectSignal(
		"apps__create_project",
		`{"name":"failed-json-app"}`,
		`{"error":{"code":"Conflict","message":"already exists"}}`,
	); okCreateJSON {
		t.Fatalf("expected failed JSON create_project to be ignored, got %+v", sigCreateJSON)
	}
	if sigCreateText, okCreateText := extractProjectSignal(
		"apps__create_project",
		`{"name":"failed-text-app"}`,
		`HTTP 409 AlreadyExists: project failed-text-app already exists`,
	); okCreateText {
		t.Fatalf("expected plain-text HTTP 409 create_project to be ignored, got %+v", sigCreateText)
	}

	// Plain-text MCP errors for mutating tools must be ignored (including wrapped content arrays).
	for _, tc := range []struct {
		name   string
		tool   string
		result string
	}{
		{
			name:   "plain text OwnedBySiblingProject",
			tool:   "apps__write_file",
			result: "HTTP 409 OwnedBySiblingProject: file belongs to proj-b",
		},
		{
			name:   "plain text OutsideProjectClosure",
			tool:   "apps__delete_file",
			result: "HTTP 409 OutsideProjectClosure: path outside project closure",
		},
		{
			name:   "plain text HTTP 500",
			tool:   "apps__edit_file",
			result: "HTTP 500 InternalServerError: backend unavailable",
		},
		{
			name:   "MCP content array wrapping HTTP 409",
			tool:   "apps__write_file",
			result: `[{"type":"text","text":"HTTP 409 OwnedBySiblingProject: use proj-b"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if sigErr, okErr := extractProjectSignal(tc.tool, `{"project":"proj-a","path":"x.ts"}`, tc.result); okErr {
				t.Fatalf("expected error result to be ignored, got %+v", sigErr)
			}
		})
	}

	// Successful JSON result mentioning "HTTP 404" inside a field must not be misclassified as an error.
	if sigOK, okOK := extractProjectSignal(
		"apps__write_file",
		`{"project":"proj-a","path":"docs/http-404.md"}`,
		`{"ok":true,"note":"documented HTTP 404 response"}`,
	); !okOK || sigOK != (toolProjectSignal{project: "proj-a", mutated: true}) {
		t.Fatalf("expected successful JSON write_file to succeed, got (%+v, %v)", sigOK, okOK)
	}

	// JSON isError: false still succeeds; isError: true is always treated as an error.
	if sigOK, okOK := extractProjectSignal(
		"apps__write_file",
		`{"project":"proj-a","path":"a.ts"}`,
		`{"isError":false,"ok":true}`,
	); !okOK || sigOK != (toolProjectSignal{project: "proj-a", mutated: true}) {
		t.Fatalf("expected isError:false JSON write_file to succeed, got (%+v, %v)", sigOK, okOK)
	}
	for _, tc := range []struct {
		name   string
		tool   string
		result string
	}{
		{
			name:   "JSON isError true",
			tool:   "apps__write_file",
			result: `{"isError":true,"content":[{"type":"text","text":"denied"}]}`,
		},
		{
			name:   "MCP array wrapping JSON isError true",
			tool:   "apps__create_project",
			result: `[{"type":"text","text":"{\"isError\":true,\"message\":\"failed\"}"}]`,
		},
		{
			name:   "plain text approval denial",
			tool:   "apps__write_file",
			result: "Tool call denied by approval posture",
		},
		{
			name:   "plain text oldString not found",
			tool:   "apps__edit_file",
			result: "oldString not found in src/main.ts",
		},
		{
			name:   "plain text file not found",
			tool:   "apps__delete_file",
			result: "file src/missing.ts not found",
		},
		{
			name:   "plain text transport error",
			tool:   "apps__sync_development",
			result: "EOF",
		},
		{
			name:   "MCP array wrapping plain text oldString not found",
			tool:   "apps__edit_file",
			result: `[{"type":"text","text":"oldString not found"}]`,
		},
		{
			name:   "malformed non-JSON result",
			tool:   "apps__create_project",
			result: `{broken json`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if sigErr, okErr := extractProjectSignal(tc.tool, `{"project":"proj-a","name":"proj-a"}`, tc.result); okErr {
				t.Fatalf("expected error result to be ignored, got %+v", sigErr)
			}
		})
	}

	// Empty and whitespace-only results remain accepted for harness transcripts without captured output.
	for _, empty := range []string{"", "   ", `[]`, `[{"type":"text","text":"  "}]`} {
		if sigOK, okOK := extractProjectSignal("apps__write_file", `{"project":"proj-a","path":"a.ts"}`, empty); !okOK || sigOK != (toolProjectSignal{project: "proj-a", mutated: true}) {
			t.Fatalf("expected empty result %q to succeed, got (%+v, %v)", empty, sigOK, okOK)
		}
	}
}
