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

package memory

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

func TestSnapshotReplaysPlanAndPlanRemovedForCompletedTurns(t *testing.T) {
	ctx := context.Background()
	s := New()
	scope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "codex", OwnerUID: "u1"}
	viewer := assistant.Viewer{User: "alice"}
	sess, err := s.CreateSession(ctx, assistant.Session{
		Scope:     scope,
		ID:        "ses-plan",
		CreatedBy: "alice",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, _, err := s.CreateTurn(ctx, assistant.Turn{
		Cluster:   scope.Cluster,
		SessionID: sess.ID,
		ID:        "t1",
		Actor:     "alice",
		Status:    assistant.TurnCompleted,
	}); err != nil {
		t.Fatalf("CreateTurn: %v", err)
	}
	if _, err := s.AppendItem(ctx, assistant.Item{
		Cluster:   scope.Cluster,
		SessionID: sess.ID,
		TurnID:    "t1",
		ID:        "a1",
		Type:      assistant.ItemAgentMessage,
		Role:      "assistant",
		Status:    assistant.ItemCompleted,
		Content:   "Done",
	}); err != nil {
		t.Fatalf("AppendItem: %v", err)
	}
	if _, err := s.AppendEvent(ctx, assistant.Event{
		Cluster:   scope.Cluster,
		SessionID: sess.ID,
		TurnID:    "t1",
		Type:      "x.agents.plan",
		Data:      json.RawMessage(`{"planId":"p1","planType":"markdown","title":"Plan A","content":"# Hello"}`),
	}); err != nil {
		t.Fatalf("AppendEvent plan p1: %v", err)
	}
	if _, err := s.AppendEvent(ctx, assistant.Event{
		Cluster:   scope.Cluster,
		SessionID: sess.ID,
		TurnID:    "t1",
		Type:      "x.agents.plan",
		Data:      json.RawMessage(`{"planId":"p2","planType":"markdown","title":"Plan B","content":"# Keep"}`),
	}); err != nil {
		t.Fatalf("AppendEvent plan p2: %v", err)
	}
	if _, err := s.AppendEvent(ctx, assistant.Event{
		Cluster:   scope.Cluster,
		SessionID: sess.ID,
		TurnID:    "t1",
		Type:      "x.agents.plan_removed",
		Data:      json.RawMessage(`{"planId":"p1"}`),
	}); err != nil {
		t.Fatalf("AppendEvent plan_removed p1: %v", err)
	}

	snap, err := s.SessionSnapshot(ctx, scope, viewer, sess.ID, store.ListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap.Events) != 3 {
		t.Fatalf("got %d snapshot events, want 3 (p1, p2, plan_removed p1): %+v", len(snap.Events), snap.Events)
	}
	if snap.Events[2].Type != "x.agents.plan_removed" {
		t.Fatalf("last event = %q, want x.agents.plan_removed", snap.Events[2].Type)
	}
}
