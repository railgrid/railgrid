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
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// statusEngine is one Engine whose plan carries timeout, and which records
// what OnTurnStatus is told.
func statusEngine(t *testing.T, s *script, timeout time.Duration) (*Engine, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var told []string
	deploy := tools.Tool{Name: "deploy", Effect: assistant.ToolWrite, Approval: tools.ApprovalAlways,
		Exec: func(context.Context, json.RawMessage) (string, error) { return "deployed", nil }}
	rt := modelruntime.New(modelruntime.Options{NewClient: func([]resolve.Settings) (modelruntime.Client, error) { return s, nil }})
	e, err := New(Config{
		Store: memory.New(), Runtimes: map[string]runtime.Runtime{modelruntime.Name: rt},
		Hooks: Hooks{
			PrepareTurn: func(context.Context, TurnContext) (Plan, error) {
				return Plan{
					Model: "m", Resolve: func(context.Context, string) (resolve.Settings, error) { return resolve.Settings{Model: "m"}, nil },
					Sources: []tools.Source{tools.Static(deploy)}, Timeout: timeout,
				}, nil
			},
			OnTurnStatus: func(_ context.Context, _ assistant.Session, turn assistant.Turn, waitingOn *assistant.Request) {
				entry := string(turn.Status)
				if waitingOn != nil {
					entry += " on " + waitingOn.CallID
				}
				mu.Lock()
				told = append(told, entry)
				mu.Unlock()
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), told...)
	}
}

var statusScope = assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "helper", OwnerUID: "uid-1"}

// OnTurnStatus hears a turn run, park on its request, and run again once it
// is answered.
func TestOnTurnStatus(t *testing.T) {
	s := &script{}
	s.add(call("d1", "deploy", `{}`), say("done"))
	e, told := statusEngine(t, s, 0)
	ctx := context.Background()
	session, err := e.CreateSession(ctx, statusScope, alice, SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := e.StartTurn(ctx, statusScope, alice, session.ID, TurnRequest{Content: "deploy"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.Wait(ctx, statusScope.Cluster, turn.ID); err != nil || got.Status != assistant.TurnWaiting {
		t.Fatalf("turn %+v, %v", got, err)
	}
	waitFor(t, func() bool { return len(told()) == 2 })
	pending, _ := e.Requests(ctx, statusScope, alice, session.ID, assistant.RequestPending)
	if len(pending) != 1 {
		t.Fatalf("pending %+v", pending)
	}
	if _, err := e.Respond(ctx, statusScope, alice, session.ID, pending[0].ID, Response{Approved: true}); err != nil {
		t.Fatal(err)
	}
	if got, err := e.Wait(ctx, statusScope.Cluster, turn.ID); err != nil || got.Status != assistant.TurnCompleted {
		t.Fatalf("turn %+v, %v", got, err)
	}
	if got := strings.Join(told(), ", "); got != "running, waiting on d1, running" {
		t.Errorf("OnTurnStatus was told %s", got)
	}
}

// A plan's Timeout fails a turn that runs past it, saying so.
func TestTimeoutFailsTheTurn(t *testing.T) {
	s := &script{}
	s.add(block(make(chan struct{}), say("never")))
	e, _ := statusEngine(t, s, 50*time.Millisecond)
	ctx := context.Background()
	session, err := e.CreateSession(ctx, statusScope, alice, SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := e.StartTurn(ctx, statusScope, alice, session.ID, TurnRequest{Content: "go"})
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	got, err := e.Wait(waitCtx, statusScope.Cluster, turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != assistant.TurnFailed || !strings.Contains(string(got.Error), "limit of 50ms") {
		t.Errorf("turn is %s: %s", got.Status, got.Error)
	}
}
