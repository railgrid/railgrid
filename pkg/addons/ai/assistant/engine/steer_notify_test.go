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
	if err := r.Subagent(h.ctx(), runtime.Subagent{ID: "sub-1", Role: "Helper", Status: "running"}); err != nil {
		t.Fatalf("Subagent: %v", err)
	}
	r.Reasoning("thought-3")
	close(h.gate)
	h.wait(turn, assistant.TurnCompleted)

	items, err := h.store.ListItems(h.ctx(), h.scope.Cluster, s.ID, store.ListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("ListItems: %v", err)
	}
	var got []string
	for _, it := range items {
		if it.Type == assistant.ItemReasoning {
			got = append(got, it.Content)
		}
		if it.Type == assistant.ItemAgentMessage && it.Phase == assistant.PhaseCommentary && it.Content == "answer-1" {
			t.Fatalf("unexpected unilateral PhaseCommentary split for answer-1: %+v", it)
		}
	}
	if len(got) != 3 || got[0] != "thought-1" || got[1] != "thought-2" || got[2] != "thought-3" {
		t.Fatalf("reasoning items = %+v, want [thought-1 thought-2 thought-3]", got)
	}
	if len(commentary) != 1 || answer1Idx < 0 || thought2Idx < 0 || answer2Idx < 0 {
		t.Fatalf("expected separate answer-1 (commentary), thought-2, answer-2; indices=%d/%d/%d commentary=%+v", answer1Idx, thought2Idx, answer2Idx, commentary)
	}
	if answer1Idx >= thought2Idx || thought2Idx >= answer2Idx {
		t.Fatalf("expected chronological order answer-1 < thought-2 < answer-2, got %d, %d, %d", answer1Idx, thought2Idx, answer2Idx)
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
	r.Reasoning("thinking before park")
	r.finish(h.ctx(), runtime.Outcome{
		Status: runtime.StatusParked,
		Parked: &runtime.Parked{CallID: "p1", Kind: assistant.RequestInput, Prompt: "Pick one"},
	}, nil)
	items, err := h.store.ListItems(h.ctx(), h.scope.Cluster, s.ID, store.ListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("ListItems: %v", err)
	}
	var found bool
	for _, it := range items {
		if it.Type == assistant.ItemReasoning && it.Content == "thinking before park" {
			found = true
			if it.Status != assistant.ItemCompleted {
				t.Fatalf("parked reasoning status = %q, want %q", it.Status, assistant.ItemCompleted)
			}
		}
	}
	if !found {
		t.Fatalf("expected completed reasoning item on park, got %+v", items)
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
