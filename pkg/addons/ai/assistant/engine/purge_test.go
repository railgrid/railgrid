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
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// PurgeOwner deletes every session of the scope, archived or not; a turn
// waiting on a person is finished on the spot and its session goes too; a
// purge that runs again finds nothing to do; another owner's sessions stay.
func TestPurgeOwnerDeletesEverySession(t *testing.T) {
	s := &script{}
	s.add(call("d1", "deploy", `{}`))
	e, _ := statusEngine(t, s, 0)
	ctx := context.Background()
	waiting, err := e.CreateSession(ctx, statusScope, alice, SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := e.StartTurn(ctx, statusScope, alice, waiting.ID, TurnRequest{Content: "deploy"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.Wait(ctx, statusScope.Cluster, turn.ID); err != nil || got.Status != assistant.TurnWaiting {
		t.Fatalf("turn %+v, %v", got, err)
	}
	archived, err := e.CreateSession(ctx, statusScope, alice, SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := e.EditSession(ctx, statusScope, alice, archived.ID, store.SessionUpdate{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	hidden, err := e.CreateSession(ctx, statusScope, alice, SessionSpec{Settings: json.RawMessage(`{"hidden":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	other := statusScope
	other.OwnerUID = "uid-2"
	kept, err := e.CreateSession(ctx, other, alice, SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := e.PurgeOwner(ctx, statusScope); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{waiting.ID, archived.ID, hidden.ID} {
		if _, err := e.Session(ctx, statusScope, assistant.Viewer{System: true}, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("session %s after the purge: %v", id, err)
		}
	}
	if _, err := e.Session(ctx, other, assistant.Viewer{System: true}, kept.ID); err != nil {
		t.Errorf("another incarnation's session: %v", err)
	}
}

// A turn another engine runs is asked to stop, and the purge says to try
// again (ErrTurnStopping) until it has; the session stays meanwhile.
func TestPurgeSessionWaitsForATurnRunningElsewhere(t *testing.T) {
	s := &script{}
	e, _ := statusEngine(t, s, 0)
	ctx := context.Background()
	session, err := e.CreateSession(ctx, statusScope, alice, SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	// A turn whose lease another worker holds.
	turn, _, err := e.cfg.Store.CreateTurn(ctx, assistant.Turn{Cluster: statusScope.Cluster, SessionID: session.ID, Actor: "alice", Status: assistant.TurnRunning})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.cfg.Store.AcquireLease(ctx, statusScope.Cluster, turn.ID, "another-worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := e.PurgeSession(ctx, statusScope, session.ID); !errors.Is(err, ErrTurnStopping) {
		t.Fatalf("purge = %v, want ErrTurnStopping", err)
	}
	got, err := e.cfg.Store.GetTurn(ctx, statusScope.Cluster, turn.ID)
	if err != nil || !got.CancelRequested {
		t.Fatalf("the running turn was not asked to stop: %+v %v", got, err)
	}
	// The other worker stops it.
	got.Status, got.FinishedAt = assistant.TurnInterrupted, time.Now()
	if _, err := e.cfg.Store.UpdateTurn(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := e.PurgeSession(ctx, statusScope, session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Session(ctx, statusScope, assistant.Viewer{System: true}, session.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the session after the purge: %v", err)
	}
}
