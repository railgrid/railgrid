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
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

func TestSteerNotifiesSteeringReadyChannel(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("s", "slow", `{}`), func(_ context.Context, _ llm.Request, _ func(llm.Delta)) (llm.Response, error) {
		return llm.Response{Content: "done"}, nil
	})
	s := h.session(h.a, alice)
	turn := h.start(h.a, s, "start", "")
	waitFor(t, func() bool { return h.runs["slow"].Load() == 1 })

	r := h.a.runnerOf(h.scope.Cluster, turn.ID)
	if r == nil {
		t.Fatal("expected active runner on engine a")
	}
	ready := r.SteeringReady()
	if _, err := h.a.Steer(h.ctx(), h.scope, alice, s.ID, SteerRequest{Content: "wake up"}); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("SteeringReady() was not signaled by Engine.Steer")
	}
	close(h.gate)
	h.wait(turn, assistant.TurnCompleted)
}

func TestReasoningClosedOnDeltaAndSubagent(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("s", "slow", `{}`), func(_ context.Context, _ llm.Request, _ func(llm.Delta)) (llm.Response, error) {
		return llm.Response{Content: "done"}, nil
	})
	s := h.session(h.a, alice)
	turn := h.start(h.a, s, "start", "")
	waitFor(t, func() bool { return h.runs["slow"].Load() == 1 })
	r := h.a.runnerOf(h.scope.Cluster, turn.ID)
	if r == nil {
		t.Fatal("expected active runner")
	}

	eph, rel, err := h.store.WatchEphemeral(h.ctx(), h.scope.Cluster, s.ID)
	if err != nil {
		t.Fatalf("WatchEphemeral: %v", err)
	}
	defer rel()

	r.Reasoning("thought-1")
	r.Delta("answer-1")
	r.Reasoning("thought-2")
	r.Delta("answer-2")
	// Verify runner.streamText did not unilaterally split the open message on ItemReasoning.
	r.mu.Lock()
	if r.message == nil || r.message.text.String() != "answer-1answer-2" {
		gotMsg := ""
		if r.message != nil {
			gotMsg = r.message.text.String()
		}
		r.mu.Unlock()
		t.Fatalf("expected open message to keep answer-1answer-2 without splitting on reasoning, got %q", gotMsg)
	}
	r.mu.Unlock()
	if err := r.Subagent(h.ctx(), runtime.Subagent{
		ID:     "sub-1",
		Role:   "Helper",
		Status: "running",
		Steps: []runtime.SubagentStep{
			{ID: "st-r", Kind: "reasoning", Text: "secret subagent thought"},
			{ID: "st-t", Kind: "tool", Name: "read_file", Status: "completed"},
			{ID: "st-m", Kind: "message", Text: "done reading"},
		},
	}); err != nil {
		t.Fatalf("Subagent: %v", err)
	}
	// Reasoning-only follow-up update must emit only the appended delta ephemerally
	// without persisting reasoning to the database.
	if err := r.Subagent(h.ctx(), runtime.Subagent{
		ID:     "sub-1",
		Role:   "Helper",
		Status: "running",
		Steps: []runtime.SubagentStep{
			{ID: "st-r", Kind: "reasoning", Text: "secret subagent thought more"},
			{ID: "st-t", Kind: "tool", Name: "read_file", Status: "completed"},
			{ID: "st-m", Kind: "message", Text: "done reading"},
		},
	}); err != nil {
		t.Fatalf("Subagent update: %v", err)
	}
	r.Reasoning("thought-3")
	close(h.gate)
	h.wait(turn, assistant.TurnCompleted)

	items, err := h.store.ListItems(h.ctx(), h.scope.Cluster, s.ID, store.ListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("ListItems: %v", err)
	}
	var sawSubagent bool
	for _, it := range items {
		if it.Type == assistant.ItemReasoning {
			t.Fatalf("unexpected durable reasoning item: %+v", it)
		}
		if it.Type == assistant.ItemAgentMessage && it.Phase == assistant.PhaseCommentary && it.Content == "answer-1" {
			t.Fatalf("unexpected unilateral PhaseCommentary split for answer-1: %+v", it)
		}
		if it.Type == assistant.ItemSubagent {
			sawSubagent = true
			var sub runtime.Subagent
			if err := json.Unmarshal(it.Data, &sub); err != nil {
				t.Fatalf("unmarshal subagent: %v", err)
			}
			if len(sub.Steps) != 2 || sub.Steps[0].Kind != "tool" || sub.Steps[1].Kind != "message" {
				t.Fatalf("subagent steps = %+v, want reasoning stripped leaving [tool, message]", sub.Steps)
			}
		}
	}
	if !sawSubagent {
		t.Fatal("expected persisted subagent item")
	}

	var got []string
	var subDeltas []subagentReasoningDeltaPayload
	var subItemIDs []string
	var completed int
	for {
		select {
		case ev := <-eph:
			switch ev.Type {
			case assistant.EventItemDelta:
				var kind struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(ev.Data, &kind); err != nil {
					t.Fatalf("unmarshal delta type: %v", err)
				}
				if kind.Type == subagentReasoningDeltaType {
					var sp subagentReasoningDeltaPayload
					if err := json.Unmarshal(ev.Data, &sp); err != nil {
						t.Fatalf("unmarshal subagent reasoning delta: %v", err)
					}
					subDeltas = append(subDeltas, sp)
					subItemIDs = append(subItemIDs, ev.ItemID)
					continue
				}
				var p reasoningDeltaPayload
				if err := json.Unmarshal(ev.Data, &p); err != nil {
					t.Fatalf("unmarshal delta: %v", err)
				}
				got = append(got, p.Delta)
			case assistant.EventItemCompleted:
				completed++
			}
		default:
			goto drained
		}
	}
drained:
	if len(got) != 3 || got[0] != "thought-1" || got[1] != "thought-2" || got[2] != "thought-3" {
		t.Fatalf("ephemeral reasoning deltas = %+v, want [thought-1 thought-2 thought-3]", got)
	}
	if completed != 3 {
		t.Fatalf("ephemeral item.completed count = %d, want 3", completed)
	}
	wantSubItemID := subagentItemID(turn.ID, "sub-1")
	if len(subDeltas) != 2 || subItemIDs[0] != wantSubItemID || subItemIDs[1] != wantSubItemID {
		t.Fatalf("subagent ephemeral deltas = %+v (itemIDs=%+v), want 2 for %s", subDeltas, subItemIDs, wantSubItemID)
	}
	if subDeltas[0].StepID != "st-r" || subDeltas[0].AfterStepID != "" || subDeltas[0].Delta != "secret subagent thought" || subDeltas[0].Replace {
		t.Fatalf("subDeltas[0] = %+v", subDeltas[0])
	}
	if subDeltas[1].StepID != "st-r" || subDeltas[1].AfterStepID != "" || subDeltas[1].Delta != " more" || subDeltas[1].Replace {
		t.Fatalf("subDeltas[1] = %+v", subDeltas[1])
	}
}

func TestFinishClosesOpenReasoningWhenParked(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("s", "slow", `{}`), func(_ context.Context, _ llm.Request, _ func(llm.Delta)) (llm.Response, error) {
		return llm.Response{Content: "done"}, nil
	})
	s := h.session(h.a, alice)
	turn := h.start(h.a, s, "start", "")
	waitFor(t, func() bool { return h.runs["slow"].Load() == 1 })
	r := h.a.runnerOf(h.scope.Cluster, turn.ID)
	if r == nil {
		t.Fatal("expected active runner")
	}
	eph, rel, err := h.store.WatchEphemeral(h.ctx(), h.scope.Cluster, s.ID)
	if err != nil {
		t.Fatalf("WatchEphemeral: %v", err)
	}
	defer rel()
	r.Reasoning("thinking before park")
	r.finish(h.ctx(), runtime.Outcome{
		Status: runtime.StatusParked,
		Parked: &runtime.Parked{CallID: "p1", Kind: assistant.RequestInput, Prompt: "Pick one"},
	}, nil)
	items, err := h.store.ListItems(h.ctx(), h.scope.Cluster, s.ID, store.ListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("ListItems: %v", err)
	}
	for _, it := range items {
		if it.Type == assistant.ItemReasoning {
			t.Fatalf("unexpected durable reasoning item on park: %+v", it)
		}
	}
	var sawDelta, sawCompleted bool
	for {
		select {
		case ev := <-eph:
			switch ev.Type {
			case assistant.EventItemDelta:
				var p reasoningDeltaPayload
				_ = json.Unmarshal(ev.Data, &p)
				if p.Delta == "thinking before park" {
					sawDelta = true
				}
			case assistant.EventItemCompleted:
				var p struct {
					Item assistant.Item `json:"item"`
				}
				_ = json.Unmarshal(ev.Data, &p)
				if p.Item.Status == assistant.ItemCompleted {
					sawCompleted = true
				}
			}
		default:
			goto done
		}
	}
done:
	if !sawDelta || !sawCompleted {
		t.Fatalf("expected ephemeral reasoning delta (%v) and completed (%v) on park", sawDelta, sawCompleted)
	}
	close(h.gate)
}

func TestRedactToolCallArgumentsMatchesAntigravityMCPTitle(t *testing.T) {
	raw := `{"ServerName":"platform","ToolName":"render_ui","Arguments":{"id":"a","html":"<div>secret</div>"}}`
	got := redactToolCallArguments(runtime.ToolCall{Name: "MCP Tool render_ui", Arguments: raw})
	if strings.Contains(got, "<div>secret</div>") {
		t.Fatalf("expected raw HTML redacted for MCP Tool render_ui, got %s", got)
	}
	if !strings.Contains(got, `"ServerName":"platform"`) || !strings.Contains(got, `"ToolName":"render_ui"`) || !strings.Contains(got, `"id":"a"`) {
		t.Fatalf("expected envelope metadata preserved, got %s", got)
	}
}
