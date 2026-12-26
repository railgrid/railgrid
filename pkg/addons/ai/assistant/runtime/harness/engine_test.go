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

package harness

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

// newEngine runs the harness runtime under the engine, the way an add-on
// plans it: the runtime by name, the credential's Model, and a Config.
func newEngine(t *testing.T, f *fakeRunner) (*engine.Engine, store.Store) {
	t.Helper()
	s := memory.New()
	return newEngineWithStore(t, s, f, "w"), s
}

func newEngineWithStore(t *testing.T, s store.Store, f *fakeRunner, worker string) *engine.Engine {
	t.Helper()
	e, err := engine.New(engine.Config{
		Store: s, Worker: worker, LeaseTTL: 300 * time.Millisecond, CoalesceInterval: 10 * time.Millisecond,
		Runtimes: map[string]runtime.Runtime{Name: newRuntime(f)},
		Hooks: engine.Hooks{PrepareTurn: func(context.Context, engine.TurnContext) (engine.Plan, error) {
			return engine.Plan{
				Runtime: Name, Model: "claude", System: []string{"you are scout"},
				Resolve:       func(context.Context, string) (resolve.Settings, error) { return claude(), nil },
				RuntimeConfig: config(),
			}, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e
}

func wait(t *testing.T, e *engine.Engine, turn assistant.Turn) assistant.Turn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := e.Wait(ctx, turn.Cluster, turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestUnderTheEngineParkRespondComplete(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
			Permission: &runner.PermissionRequest{ID: "permission-1", Tool: "Bash", Input: `{"command":"make"}`}},
		phases:        []runner.Phase{runner.PhaseNeedsInput, runner.PhaseNeedsInput, runner.PhaseCompleted},
		resumeReceipt: &runner.Receipt{AttemptEpoch: 1, Phase: runner.PhaseRunning, SessionID: "sess-1"},
		events: []runner.Event{
			event(1, runner.EventProgress, "building", ""),
			event(2, runner.EventNeedsInput, "permission", ""),
		},
		resumeEvents: []runner.Event{
			event(3, runner.EventProgress, "", `{"type":"result","result":"built","usage":{"input_tokens":10,"output_tokens":2}}`),
			event(4, runner.EventCompleted, "", ""),
		},
	}
	e, s := newEngine(t, f)
	ctx := context.Background()
	alice := assistant.Viewer{User: "alice"}
	sess, err := e.CreateSession(ctx, scope, alice, engine.SessionSpec{Runtime: Name})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := e.StartTurn(ctx, scope, alice, sess.ID, engine.TurnRequest{Content: "build it"})
	if err != nil {
		t.Fatal(err)
	}
	if got := wait(t, e, turn); got.Status != assistant.TurnWaiting {
		t.Fatalf("turn is %s: %s", got.Status, got.Error)
	}
	requests, err := e.Requests(ctx, scope, alice, sess.ID, assistant.RequestPending)
	if err != nil || len(requests) != 1 || requests[0].Kind != assistant.RequestApproval || requests[0].CallID != "permission-1" {
		t.Fatalf("requests %+v: %v", requests, err)
	}
	if _, err := e.Respond(ctx, scope, alice, sess.ID, requests[0].ID, engine.Response{Approved: true}); err != nil {
		t.Fatal(err)
	}
	got := wait(t, e, turn)
	if got.Status != assistant.TurnCompleted || !strings.Contains(string(got.Result), "built") || got.Usage.InputTokens != 10 {
		t.Fatalf("turn %+v", got)
	}
	if len(f.resumes) != 1 || f.resumes[0].PermissionDecision != runner.PermissionAllow {
		t.Fatalf("resumes %+v", f.resumes)
	}
	after, err := s.GetSession(ctx, scope, assistant.Viewer{System: true}, sess.ID)
	if err != nil || readOwn(t, after.RuntimeState).SessionID != "sess-1" || readOwn(t, after.RuntimeState).Epoch != 1 {
		t.Fatalf("session state %s: %v", after.RuntimeState, err)
	}
	noSecret(t, "the session state", after.RuntimeState)
}

func TestUnderTheEngineInterruptReachesTheRunner(t *testing.T) {
	f := &fakeRunner{receipt: runner.Receipt{AttemptEpoch: 1, Phase: runner.PhaseRunning}}
	e, _ := newEngine(t, f)
	ctx := context.Background()
	alice := assistant.Viewer{User: "alice"}
	sess, err := e.CreateSession(ctx, scope, alice, engine.SessionSpec{Runtime: Name})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := e.StartTurn(ctx, scope, alice, sess.ID, engine.TurnRequest{Content: "long job"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		started := len(f.starts) > 0
		f.mu.Unlock()
		if started {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the turn was never dispatched")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := e.Interrupt(ctx, scope, alice, sess.ID, turn.ID); err != nil {
		t.Fatal(err)
	}
	if got := wait(t, e, turn); got.Status != assistant.TurnInterrupted {
		t.Fatalf("turn is %s: %s", got.Status, got.Error)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cancels) != 1 {
		t.Fatalf("cancels %+v", f.cancels)
	}
}

func TestUnderTheEngineInterruptParkedReachesTheRunner(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
			Permission: &runner.PermissionRequest{ID: "permission-1", Tool: "Bash", Input: `{"command":"pwd"}`}},
		events: []runner.Event{
			event(1, runner.EventProgress, "checking", ""),
			event(2, runner.EventNeedsInput, "permission", ""),
		},
	}
	s := memory.New()
	e1 := newEngineWithStore(t, s, f, "w1")
	ctx := context.Background()
	alice := assistant.Viewer{User: "alice"}
	sess, err := e1.CreateSession(ctx, scope, alice, engine.SessionSpec{Runtime: Name})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := e1.StartTurn(ctx, scope, alice, sess.ID, engine.TurnRequest{Content: "run pwd"})
	if err != nil {
		t.Fatal(err)
	}
	if got := wait(t, e1, turn); got.Status != assistant.TurnWaiting {
		t.Fatalf("turn is %s: %s", got.Status, got.Error)
	}
	e1.Close()

	e2 := newEngineWithStore(t, s, f, "w2")
	interrupted, err := e2.Interrupt(ctx, scope, alice, sess.ID, turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if interrupted.Status != assistant.TurnRunning && interrupted.Status != assistant.TurnInterrupted {
		t.Fatalf("unexpected status right after Interrupt: %s", interrupted.Status)
	}
	requests, err := e2.Requests(ctx, scope, alice, sess.ID, assistant.RequestPending)
	if err != nil || len(requests) != 0 {
		t.Fatalf("expected pending request canceled on interrupt, got %+v: %v", requests, err)
	}
	if got := wait(t, e2, turn); got.Status != assistant.TurnInterrupted {
		t.Fatalf("turn is %s: %s", got.Status, got.Error)
	}
	f.mu.Lock()
	cancels := len(f.cancels)
	resumes := len(f.resumes)
	f.mu.Unlock()
	if cancels != 1 || resumes != 0 {
		t.Fatalf("cancels %d resumes %d", cancels, resumes)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		events, err := s.ListEvents(ctx, scope.Cluster, sess.ID, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) > 0 && events[len(events)-1].Type == assistant.EventTurnInterrupted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("journal tail never reached turn.interrupted: %+v", events)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestUnderTheEngineRecoverCancelsParkedTurn(t *testing.T) {
	f := &fakeRunner{
		receipt: runner.Receipt{AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
			Permission: &runner.PermissionRequest{ID: "permission-1", Tool: "Bash", Input: `{"command":"pwd"}`}},
		events: []runner.Event{
			event(1, runner.EventNeedsInput, "permission", ""),
		},
	}
	s := memory.New()
	e1 := newEngineWithStore(t, s, f, "w1")
	ctx := context.Background()
	alice := assistant.Viewer{User: "alice"}
	sess, err := e1.CreateSession(ctx, scope, alice, engine.SessionSpec{Runtime: Name})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := e1.StartTurn(ctx, scope, alice, sess.ID, engine.TurnRequest{Content: "run pwd"})
	if err != nil {
		t.Fatal(err)
	}
	if got := wait(t, e1, turn); got.Status != assistant.TurnWaiting {
		t.Fatalf("turn is %s: %s", got.Status, got.Error)
	}
	e1.Close()

	if _, err := s.RequestCancel(ctx, scope.Cluster, turn.ID); err != nil {
		t.Fatal(err)
	}
	e2 := newEngineWithStore(t, s, f, "w2")
	n, err := e2.Recover(ctx, 10)
	if err != nil || n != 1 {
		t.Fatalf("recover resumed %d turns: %v", n, err)
	}
	if got := wait(t, e2, turn); got.Status != assistant.TurnInterrupted {
		t.Fatalf("turn is %s: %s", got.Status, got.Error)
	}
	requests, err := e2.Requests(ctx, scope, alice, sess.ID, assistant.RequestPending)
	if err != nil || len(requests) != 0 {
		t.Fatalf("expected pending request canceled on recover, got %+v: %v", requests, err)
	}
	f.mu.Lock()
	cancels := len(f.cancels)
	f.mu.Unlock()
	if cancels != 1 {
		t.Fatalf("cancels %d", cancels)
	}
}

func TestUnderTheEngineInterruptParkedFinishesCanceledWhenPrepareFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hooks func(f *fakeRunner) engine.Hooks
	}{
		{
			name: "prepare_turn_error",
			hooks: func(*fakeRunner) engine.Hooks {
				return engine.Hooks{PrepareTurn: func(context.Context, engine.TurnContext) (engine.Plan, error) {
					return engine.Plan{}, errors.New("agent deleted")
				}}
			},
		},
		{
			name: "resolve_error",
			hooks: func(*fakeRunner) engine.Hooks {
				return engine.Hooks{PrepareTurn: func(context.Context, engine.TurnContext) (engine.Plan, error) {
					return engine.Plan{
						Runtime: Name, Model: "claude", System: []string{"you are scout"},
						Resolve: func(context.Context, string) (resolve.Settings, error) {
							return resolve.Settings{}, errors.New("credential revoked")
						},
						RuntimeConfig: config(),
					}, nil
				}}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRunner{
				receipt: runner.Receipt{AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
					Permission: &runner.PermissionRequest{ID: "permission-1", Tool: "Bash", Input: `{"command":"pwd"}`}},
				events: []runner.Event{
					event(1, runner.EventNeedsInput, "permission", ""),
				},
			}
			s := memory.New()
			e1 := newEngineWithStore(t, s, f, "w1")
			ctx := context.Background()
			alice := assistant.Viewer{User: "alice"}
			sess, err := e1.CreateSession(ctx, scope, alice, engine.SessionSpec{Runtime: Name})
			if err != nil {
				t.Fatal(err)
			}
			turn, err := e1.StartTurn(ctx, scope, alice, sess.ID, engine.TurnRequest{Content: "run pwd"})
			if err != nil {
				t.Fatal(err)
			}
			if got := wait(t, e1, turn); got.Status != assistant.TurnWaiting {
				t.Fatalf("turn is %s: %s", got.Status, got.Error)
			}
			e1.Close()

			e2, err := engine.New(engine.Config{
				Store: s, Worker: "w2", LeaseTTL: 300 * time.Millisecond, CoalesceInterval: 10 * time.Millisecond,
				Runtimes: map[string]runtime.Runtime{Name: newRuntime(f)},
				Hooks:    tc.hooks(f),
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e2.Close)

			if _, err := e2.Interrupt(ctx, scope, alice, sess.ID, turn.ID); err != nil {
				t.Fatal(err)
			}
			got := wait(t, e2, turn)
			if got.Status != assistant.TurnInterrupted {
				t.Fatalf("turn is %s: %s", got.Status, got.Error)
			}
			if len(got.Error) != 0 {
				t.Fatalf("expected empty Error on interrupted turn, got %s", got.Error)
			}
			requests, err := e2.Requests(ctx, scope, alice, sess.ID, assistant.RequestPending)
			if err != nil || len(requests) != 0 {
				t.Fatalf("expected pending request canceled on interrupt, got %+v: %v", requests, err)
			}
		})
	}
}

func TestUnderTheEnginePlainTextNoDuplicationOnCompleteAndPark(t *testing.T) {
	ctx := context.Background()
	alice := assistant.Viewer{User: "alice"}

	t.Run("plain-text complete after tool", func(t *testing.T) {
		f := &fakeRunner{
			receipt: runner.Receipt{AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
			events: []runner.Event{
				event(1, runner.EventProgress, "Looking at the repo.", ""),
				event(2, runner.EventProgress, "", `{"item":{"id":"c1","type":"command_execution","command":"ls","status":"in_progress"}}`),
				event(3, runner.EventProgress, "", `{"item":{"id":"c1","type":"command_execution","command":"ls","status":"completed","output":"README.md"}}`),
				event(4, runner.EventProgress, "Done: one file.", ""),
				event(5, runner.EventCompleted, "", ""),
			},
		}
		e, st := newEngine(t, f)
		sess, err := e.CreateSession(ctx, scope, alice, engine.SessionSpec{Runtime: Name})
		if err != nil {
			t.Fatal(err)
		}
		turn, err := e.StartTurn(ctx, scope, alice, sess.ID, engine.TurnRequest{Content: "inspect"})
		if err != nil {
			t.Fatal(err)
		}
		got := wait(t, e, turn)
		if got.Status != assistant.TurnCompleted {
			t.Fatalf("turn is %s: %s", got.Status, got.Error)
		}
		if strings.Contains(string(got.Result), "Looking at the repo.") {
			t.Fatalf("turn.Result duplicated commentary: %s", got.Result)
		}
		items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 4 {
			t.Fatalf("items = %d (%+v), want 4", len(items), items)
		}
		if items[0].Type != assistant.ItemUserMessage ||
			items[1].Type != assistant.ItemAgentMessage || items[1].Phase != assistant.PhaseCommentary || items[1].Content != "Looking at the repo." ||
			items[2].Type != assistant.ItemToolCall ||
			items[3].Type != assistant.ItemAgentMessage || items[3].Phase != assistant.PhaseFinal || items[3].Content != "Done: one file." {
			t.Fatalf("unexpected items: %+v", items)
		}
	})

	t.Run("permission park after tool then approve and complete", func(t *testing.T) {
		f := &fakeRunner{
			receipt: runner.Receipt{
				AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
				Permission: &runner.PermissionRequest{ID: "permission-1", Tool: "Bash", Input: `{"command":"ls"}`},
			},
			phases:        []runner.Phase{runner.PhaseNeedsInput, runner.PhaseNeedsInput, runner.PhaseCompleted},
			resumeReceipt: &runner.Receipt{AttemptEpoch: 1, Phase: runner.PhaseRunning, SessionID: "sess-1"},
			events: []runner.Event{
				event(1, runner.EventProgress, "Let me check.", ""),
				event(2, runner.EventProgress, "", `{"item":{"id":"c1","type":"command_execution","command":"ls","status":"in_progress"}}`),
				event(3, runner.EventNeedsInput, "permission", ""),
			},
			resumeEvents: []runner.Event{
				event(4, runner.EventProgress, "", `{"item":{"id":"c1","type":"command_execution","command":"ls","status":"completed","output":"README.md"}}`),
				event(5, runner.EventProgress, "All done.", ""),
				event(6, runner.EventCompleted, "", ""),
			},
		}
		e, st := newEngine(t, f)
		sess, err := e.CreateSession(ctx, scope, alice, engine.SessionSpec{Runtime: Name})
		if err != nil {
			t.Fatal(err)
		}
		turn, err := e.StartTurn(ctx, scope, alice, sess.ID, engine.TurnRequest{Content: "check"})
		if err != nil {
			t.Fatal(err)
		}
		if got := wait(t, e, turn); got.Status != assistant.TurnWaiting {
			t.Fatalf("turn is %s: %s", got.Status, got.Error)
		}
		items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		var agentMsgs []assistant.Item
		toolIdx, msgIdx := -1, -1
		for i, it := range items {
			if it.Type == assistant.ItemToolCall && toolIdx == -1 {
				toolIdx = i
			}
			if it.Type == assistant.ItemAgentMessage {
				agentMsgs = append(agentMsgs, it)
				msgIdx = i
			}
		}
		if len(agentMsgs) != 1 || agentMsgs[0].Phase != assistant.PhaseCommentary || agentMsgs[0].Content != "Let me check." {
			t.Fatalf("parked agent messages = %+v, want exactly one 'Let me check.' commentary (all items: %+v)", agentMsgs, items)
		}
		if toolIdx == -1 || msgIdx > toolIdx {
			t.Fatalf("expected commentary before tool call: items=%+v", items)
		}

		requests, err := e.Requests(ctx, scope, alice, sess.ID, assistant.RequestPending)
		if err != nil || len(requests) != 1 {
			t.Fatalf("requests = %+v, %v", requests, err)
		}
		if _, err := e.Respond(ctx, scope, alice, sess.ID, requests[0].ID, engine.Response{Approved: true}); err != nil {
			t.Fatal(err)
		}
		if got := wait(t, e, turn); got.Status != assistant.TurnCompleted {
			t.Fatalf("turn is %s: %s", got.Status, got.Error)
		}
		items, err = st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		agentMsgs = nil
		for _, it := range items {
			if it.Type == assistant.ItemAgentMessage {
				agentMsgs = append(agentMsgs, it)
			}
		}
		if len(agentMsgs) != 2 ||
			agentMsgs[0].Phase != assistant.PhaseCommentary || agentMsgs[0].Content != "Let me check." ||
			agentMsgs[1].Phase != assistant.PhaseFinal || agentMsgs[1].Content != "All done." {
			t.Fatalf("final agent messages = %+v, want [commentary 'Let me check.', final 'All done.']", agentMsgs)
		}
	})

	t.Run("park after new subagent", func(t *testing.T) {
		f := &fakeRunner{
			receipt: runner.Receipt{
				AttemptEpoch: 1, Phase: runner.PhaseNeedsInput, SessionID: "sess-1",
				Clarification: &runner.Clarification{ID: "q-1", Text: "Continue?"},
			},
			events: []runner.Event{
				event(1, runner.EventProgress, "Spawning helper.", ""),
				event(2, runner.EventProgress, "", `{"type":"railgrid.subagent","action":"started","subagentID":"sub-1","role":"Explorer"}`),
				event(3, runner.EventNeedsInput, "question", ""),
			},
		}
		e, st := newEngine(t, f)
		sess, err := e.CreateSession(ctx, scope, alice, engine.SessionSpec{Runtime: Name})
		if err != nil {
			t.Fatal(err)
		}
		turn, err := e.StartTurn(ctx, scope, alice, sess.ID, engine.TurnRequest{Content: "explore"})
		if err != nil {
			t.Fatal(err)
		}
		if got := wait(t, e, turn); got.Status != assistant.TurnWaiting {
			t.Fatalf("turn is %s: %s", got.Status, got.Error)
		}
		items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		var agentMsgs []assistant.Item
		subIdx, msgIdx := -1, -1
		for i, it := range items {
			if it.Type == assistant.ItemSubagent && subIdx == -1 {
				subIdx = i
			}
			if it.Type == assistant.ItemAgentMessage {
				agentMsgs = append(agentMsgs, it)
				msgIdx = i
			}
		}
		if len(agentMsgs) != 1 || agentMsgs[0].Phase != assistant.PhaseCommentary || agentMsgs[0].Content != "Spawning helper." {
			t.Fatalf("parked agent messages = %+v, want exactly one 'Spawning helper.' commentary (all items: %+v)", agentMsgs, items)
		}
		if subIdx == -1 || msgIdx > subIdx {
			t.Fatalf("expected commentary before subagent: items=%+v", items)
		}
	})
}
