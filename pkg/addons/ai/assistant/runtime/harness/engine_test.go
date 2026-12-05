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
	e, err := engine.New(engine.Config{
		Store: s, Worker: "w", LeaseTTL: 300 * time.Millisecond, CoalesceInterval: 10 * time.Millisecond,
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
	return e, s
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
