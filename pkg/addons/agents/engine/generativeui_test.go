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
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func planToolNames(ctx context.Context, sources []tools.Source) map[string]bool {
	names := map[string]bool{}
	for _, src := range sources {
		set, err := src.Open(ctx, tools.TurnInfo{})
		if err != nil {
			continue
		}
		for _, t := range set.Tools {
			names[t.Name] = true
		}
	}
	return names
}

func TestGenerativeUIToolsWiringAndLookup(t *testing.T) {
	ctx := context.Background()
	scope := assistant.Scope{Cluster: "root:ws", OwnerKind: OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}

	t.Run("exposes render_ui and read_ui on chat turns and omits them on unattended triggers", func(t *testing.T) {
		adapter, _ := testSideQuestionAdapter(t)
		chatPlan, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "chat-1", Scope: scope, CreatedBy: "alice"},
			Turn:    assistant.Turn{ID: "t1", Actor: "alice", Trigger: ""},
		})
		if err != nil {
			t.Fatalf("prepare chat: %v", err)
		}
		chatTools := planToolNames(ctx, chatPlan.Sources)
		if !chatTools[tools.RenderUIName] || !chatTools[tools.ReadUIName] {
			t.Fatalf("expected both %s and %s on chat turn (render=%v read=%v)", tools.RenderUIName, tools.ReadUIName, chatTools[tools.RenderUIName], chatTools[tools.ReadUIName])
		}

		bgPlan, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "sched-1", Scope: scope, CreatedBy: "alice"},
			Turn:    assistant.Turn{ID: "t2", Actor: "alice", Trigger: "schedule"},
		})
		if err != nil {
			t.Fatalf("prepare schedule: %v", err)
		}
		bgTools := planToolNames(ctx, bgPlan.Sources)
		if bgTools[tools.RenderUIName] || bgTools[tools.ReadUIName] {
			t.Fatalf("background schedule trigger should not expose interactive generative UI tools")
		}
	})

	t.Run("read_ui resolves latest updated UIReceipt for matching id and respects private RBAC", func(t *testing.T) {
		adapter, st := testSideQuestionAdapter(t)
		sess, err := st.CreateSession(ctx, assistant.Session{
			ID: "sess-ui", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Title: "Mockups",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		v1Data, _ := json.Marshal(map[string]any{
			"callID": "c1",
			"name":   tools.RenderUIName,
			"ui": map[string]any{
				"id":        "checkout",
				"title":     "Checkout v1",
				"placement": "workbench",
				"html":      "<div>V1_HTML</div>",
			},
		})
		v2Data, _ := json.Marshal(map[string]any{
			"callID": "c2",
			"name":   tools.RenderUIName,
			"ui": map[string]any{
				"id":        "checkout",
				"title":     "Checkout v2",
				"placement": "workbench",
				"html":      "<div>V2_HTML</div>",
			},
		})
		if _, err := st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: sess.ID, ID: "i1", Type: assistant.ItemToolCall, Status: assistant.ItemCompleted,
			Content: "Rendered v1", Data: v1Data,
		}); err != nil {
			t.Fatalf("AppendItem v1: %v", err)
		}
		if _, err := st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: sess.ID, ID: "i2", Type: assistant.ItemToolCall, Status: assistant.ItemCompleted,
			Content: "Rendered v2", Data: v2Data,
		}); err != nil {
			t.Fatalf("AppendItem v2: %v", err)
		}

		src := adapter.generativeUITools(assistantengine.TurnContext{
			Session: sess,
			Turn:    assistant.Turn{ID: "t1", Actor: "alice"},
		})
		set, err := src.Open(ctx, tools.TurnInfo{})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		var readTool tools.Tool
		for _, tl := range set.Tools {
			if tl.Name == tools.ReadUIName {
				readTool = tl
			}
		}
		res, err := readTool.Exec(ctx, json.RawMessage(`{"id":"checkout"}`))
		if err != nil {
			t.Fatalf("read_ui alice: %v", err)
		}
		if !strings.Contains(res, "V2_HTML") || strings.Contains(res, "V1_HTML") {
			t.Fatalf("expected latest version V2_HTML, got %s", res)
		}

		// A different actor cannot read a private session's mock via read_ui.
		bobSrc := adapter.generativeUITools(assistantengine.TurnContext{
			Session: sess,
			Turn:    assistant.Turn{ID: "t2", Actor: "bob"},
		})
		bobSet, _ := bobSrc.Open(ctx, tools.TurnInfo{})
		if _, err := bobSet.Tools[1].Exec(ctx, json.RawMessage(`{"id":"checkout"}`)); err == nil {
			t.Fatal("expected RBAC error when bob tries to read alice's private UI mock")
		}

		// Missing Turn.Actor must fail closed rather than impersonating Session.CreatedBy.
		emptyActorSrc := adapter.generativeUITools(assistantengine.TurnContext{
			Session: sess,
			Turn:    assistant.Turn{ID: "t3", Actor: ""},
		})
		emptyActorSet, _ := emptyActorSrc.Open(ctx, tools.TurnInfo{})
		if _, err := emptyActorSet.Tools[1].Exec(ctx, json.RawMessage(`{"id":"checkout"}`)); err == nil {
			t.Fatal("expected empty Turn.Actor to fail closed instead of reading alice's private UI mock")
		}
	})

	t.Run("read_ui paginates backwards across sessions exceeding 200 items", func(t *testing.T) {
		adapter, st := testSideQuestionAdapter(t)
		sess, err := st.CreateSession(ctx, assistant.Session{
			ID: "sess-long", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Title: "Long UI session",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		earlyData, _ := json.Marshal(map[string]any{
			"callID": "c-early",
			"name":   tools.RenderUIName,
			"ui": map[string]any{
				"id":        "early-only",
				"title":     "Early Mock",
				"placement": "workbench",
				"html":      "<div>EARLY_HTML</div>",
			},
		})
		v1Data, _ := json.Marshal(map[string]any{
			"callID": "c-v1",
			"name":   tools.RenderUIName,
			"ui": map[string]any{
				"id":        "checkout",
				"title":     "Checkout v1",
				"placement": "workbench",
				"html":      "<div>V1_OLD</div>",
			},
		})
		if _, err := st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: sess.ID, ID: "i-early", Type: assistant.ItemToolCall, Status: assistant.ItemCompleted,
			Content: "Rendered early", Data: earlyData,
		}); err != nil {
			t.Fatalf("AppendItem early: %v", err)
		}
		if _, err := st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: sess.ID, ID: "i-v1", Type: assistant.ItemToolCall, Status: assistant.ItemCompleted,
			Content: "Rendered v1", Data: v1Data,
		}); err != nil {
			t.Fatalf("AppendItem v1: %v", err)
		}
		for i := range 210 {
			if _, err := st.AppendItem(ctx, assistant.Item{
				Cluster: scope.Cluster, SessionID: sess.ID, ID: fmt.Sprintf("filler-%d", i),
				Type: assistant.ItemAgentMessage, Status: assistant.ItemCompleted, Content: "filler",
			}); err != nil {
				t.Fatalf("AppendItem filler: %v", err)
			}
		}
		v2Data, _ := json.Marshal(map[string]any{
			"callID": "c-v2",
			"name":   tools.RenderUIName,
			"ui": map[string]any{
				"id":        "checkout",
				"title":     "Checkout v2",
				"placement": "workbench",
				"html":      "<div>V2_LATEST</div>",
			},
		})
		if _, err := st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: sess.ID, ID: "i-v2", Type: assistant.ItemToolCall, Status: assistant.ItemCompleted,
			Content: "Rendered v2", Data: v2Data,
		}); err != nil {
			t.Fatalf("AppendItem v2: %v", err)
		}

		src := adapter.generativeUITools(assistantengine.TurnContext{
			Session: sess,
			Turn:    assistant.Turn{ID: "t1", Actor: "alice"},
		})
		set, err := src.Open(ctx, tools.TurnInfo{})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		var readTool tools.Tool
		for _, tl := range set.Tools {
			if tl.Name == tools.ReadUIName {
				readTool = tl
			}
		}

		resLatest, err := readTool.Exec(ctx, json.RawMessage(`{"id":"checkout"}`))
		if err != nil {
			t.Fatalf("read_ui checkout: %v", err)
		}
		if !strings.Contains(resLatest, "V2_LATEST") || strings.Contains(resLatest, "V1_OLD") {
			t.Fatalf("expected latest checkout V2_LATEST past item 200, got %s", resLatest)
		}

		resEarly, err := readTool.Exec(ctx, json.RawMessage(`{"id":"early-only"}`))
		if err != nil {
			t.Fatalf("read_ui early-only: %v", err)
		}
		if !strings.Contains(resEarly, "EARLY_HTML") {
			t.Fatalf("expected early mock across page boundary, got %s", resEarly)
		}
	})
}
