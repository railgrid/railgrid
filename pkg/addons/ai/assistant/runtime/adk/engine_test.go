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

package adk

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// The tests below run the runtime under the shared engine, two Engines on
// one store, the way the apps add-on will.

type engines struct {
	store  store.Store
	model  *scripted
	a, b   *engine.Engine
	scope  assistant.Scope
	runs   map[string]*atomic.Int32
	gate   chan struct{}
	inSlow chan struct{}
}

var alice = assistant.Viewer{User: "alice"}

func newEngines(t *testing.T) *engines {
	t.Helper()
	h := &engines{
		store: memory.New(), model: &scripted{},
		scope:  assistant.Scope{Cluster: "c1", OwnerKind: "Project", Owner: "shop", OwnerUID: "uid-1"},
		runs:   map[string]*atomic.Int32{"deploy": {}, "write": {}},
		gate:   make(chan struct{}),
		inSlow: make(chan struct{}, 4),
	}
	exec := func(name string) func(context.Context, json.RawMessage) (string, error) {
		return func(_ context.Context, args json.RawMessage) (string, error) {
			h.runs[name].Add(1)
			return name + " did " + string(args), nil
		}
	}
	toolset := []tools.Tool{
		{Name: "deploy", Effect: assistant.ToolWrite, Approval: tools.ApprovalOnRequest, Exec: exec("deploy")},
		{Name: "write", Effect: assistant.ToolWrite, Approval: tools.ApprovalNever, Exec: exec("write")},
	}
	newEngine := func(worker string) *engine.Engine {
		rt := New(Options{Backoff: time.Millisecond, NewModel: func(context.Context, resolve.Settings) (einomodel.BaseChatModel, error) { return h.model, nil }})
		e, err := engine.New(engine.Config{
			Store: h.store, Worker: worker, LeaseTTL: 300 * time.Millisecond, CoalesceInterval: 10 * time.Millisecond,
			Runtimes: map[string]runtime.Runtime{Name: rt},
			Hooks: engine.Hooks{
				PrepareTurn: func(context.Context, engine.TurnContext) (engine.Plan, error) {
					return engine.Plan{
						Runtime: Name,
						Model:   "m0",
						Resolve: func(_ context.Context, name string) (resolve.Settings, error) {
							return resolve.Settings{Model: name, ModelID: "model-0"}, nil
						},
						System:        []string{"you build shop"},
						Sources:       []tools.Source{tools.Static(toolset...)},
						RuntimeConfig: &TurnOptions{WriteTodos: true},
					}, nil
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.Close)
		return e
	}
	h.a, h.b = newEngine("a"), newEngine("b")
	return h
}

func (h *engines) ctx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func (h *engines) wait(t *testing.T, turn assistant.Turn, want assistant.TurnStatus) assistant.Turn {
	t.Helper()
	got, err := h.a.Wait(h.ctx(t), h.scope.Cluster, turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != want {
		t.Fatalf("turn is %s (error %s), want %s", got.Status, got.Error, want)
	}
	return got
}

func (h *engines) journal(t *testing.T, session string) string {
	t.Helper()
	events, err := h.store.ListEvents(h.ctx(t), h.scope.Cluster, session, 0, store.MaxLimit)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		out = append(out, string(e.Type))
	}
	return strings.Join(out, " ")
}

func TestUnderTheEngineParkRespondComplete(t *testing.T) {
	h := newEngines(t)
	h.model.steps = []step{
		call(runtime.ToolCall{ID: "p", Name: writeTodosTool, Arguments: `{"todos":[{"content":"Deploy","activeForm":"Deploying","status":"in_progress"}]}`}),
		call(runtime.ToolCall{ID: "d1", Name: "deploy", Arguments: `{"env":"prod"}`}),
		echo("result: "),
	}
	ctx := h.ctx(t)
	s, err := h.a.CreateSession(ctx, h.scope, alice, engine.SessionSpec{Title: "t", Runtime: Name})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := h.a.StartTurn(ctx, h.scope, alice, s.ID, engine.TurnRequest{Content: "deploy it"})
	if err != nil {
		t.Fatal(err)
	}
	turn = h.wait(t, turn, assistant.TurnWaiting)
	pending, err := h.b.Requests(ctx, h.scope, alice, s.ID, assistant.RequestPending)
	if err != nil || len(pending) != 1 || pending[0].Kind != assistant.RequestApproval || pending[0].CallID != "d1" || h.runs["deploy"].Load() != 0 {
		t.Fatalf("pending %+v after %d deploys: %v", pending, h.runs["deploy"].Load(), err)
	}
	// Whichever Engine is answered resumes the turn from the state the
	// other parked it with.
	if _, err := h.b.Respond(ctx, h.scope, alice, s.ID, pending[0].ID, engine.Response{Approved: true}); err != nil {
		t.Fatal(err)
	}
	done := h.wait(t, turn, assistant.TurnCompleted)
	var result struct{ Text string }
	_ = json.Unmarshal(done.Result, &result)
	if result.Text != `result: deploy did {"env":"prod"}` || h.runs["deploy"].Load() != 1 {
		t.Fatalf("turn %+v after %d deploys", done, h.runs["deploy"].Load())
	}
	// The journal says so just after the turn does.
	var journal string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if journal = h.journal(t, s.ID); strings.HasSuffix(journal, "turn.completed") {
			break
		}
	}
	for _, want := range []string{string(PlanEvent), "approval.requested", "turn.waiting", "approval.resolved", "turn.completed"} {
		if !strings.Contains(journal, want) {
			t.Fatalf("journal %s lacks %s", journal, want)
		}
	}
	items, err := h.store.ListItems(ctx, h.scope.Cluster, s.ID, store.ListOptions{Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.Status == assistant.ItemInProgress {
			t.Fatalf("item %s (%s) was left in progress", it.ID, it.Type)
		}
	}
}

// TestUnderTheEngineRecoverAfterWorkerDies closes the Engine while the
// model writes its second response; the other recovers the turn once the
// lease lapses, from the checkpoint taken before that request, and the
// write the first response made is not made twice.
func TestUnderTheEngineRecoverAfterWorkerDies(t *testing.T) {
	h := newEngines(t)
	h.model.steps = []step{
		call(runtime.ToolCall{ID: "w", Name: "write", Arguments: `{}`}),
		func([]*schema.Message, []einomodel.Option) (*schema.Message, error) {
			h.inSlow <- struct{}{}
			<-h.gate
			return schema.AssistantMessage("too late", nil), nil
		},
		echo("after: "),
	}
	ctx := h.ctx(t)
	s, err := h.a.CreateSession(ctx, h.scope, alice, engine.SessionSpec{Title: "t", Runtime: Name})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := h.a.StartTurn(ctx, h.scope, alice, s.ID, engine.TurnRequest{Content: "go"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.inSlow:
	case <-ctx.Done():
		t.Fatal("the second request never started")
	}
	h.a.Close()
	close(h.gate)
	deadline := time.Now().Add(10 * time.Second)
	for {
		n, err := h.b.Recover(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	got, err := h.b.Wait(ctx, h.scope.Cluster, turn.ID)
	if err != nil || got.Status != assistant.TurnCompleted {
		t.Fatalf("turn %+v: %v", got, err)
	}
	var result struct{ Text string }
	_ = json.Unmarshal(got.Result, &result)
	if result.Text != "after: write did {}" || h.runs["write"].Load() != 1 || len(h.model.requests()) != 3 {
		t.Fatalf("result %q: write ran %d times, %d model requests", result.Text, h.runs["write"].Load(), len(h.model.requests()))
	}
}
