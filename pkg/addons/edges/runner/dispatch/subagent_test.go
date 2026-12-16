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

package dispatch

import (
	"encoding/json"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

type recordingSubagentObserver struct {
	Noop
	updates []SubagentState
}

func (o *recordingSubagentObserver) Subagent(st SubagentState) {
	o.updates = append(o.updates, st)
}

func mustSubagentEvent(cursor uint64, ev harness.SubagentEvent) runner.Event {
	ev.Type = harness.SubagentEventType
	raw, _ := json.Marshal(ev)
	return runner.Event{Cursor: cursor, Type: runner.EventProgress, Data: raw}
}

func TestObserveSubagentLifecycleCheckpointAndSettlement(t *testing.T) {
	obs := &recordingSubagentObserver{}
	s := newStream(obs, 0)

	s.observe(mustSubagentEvent(1, harness.SubagentEvent{
		Action:     harness.SubagentActionStarted,
		SubagentID: "sub-1",
		Role:       "Verification Researcher",
		AgentType:  "research",
		Prompt:     "Read README.md",
	}))
	s.observe(mustSubagentEvent(2, harness.SubagentEvent{
		Action:     harness.SubagentActionTool,
		SubagentID: "sub-1",
		Tool: &harness.SubagentToolEvent{
			ID:     "tc-1",
			Name:   "read_file",
			Args:   `{"Path":"README.md"}`,
			Status: "in_progress",
		},
	}))
	s.observe(mustSubagentEvent(3, harness.SubagentEvent{
		Action:     harness.SubagentActionTool,
		SubagentID: "sub-1",
		Tool: &harness.SubagentToolEvent{
			ID:     "tc-1",
			Status: "completed",
			Result: "Railgrid",
		},
	}))
	s.observe(mustSubagentEvent(4, harness.SubagentEvent{
		Action:     harness.SubagentActionMessage,
		SubagentID: "sub-1",
		MessageID:  "m-1",
		Phase:      "final",
		Text:       "Done reading.",
	}))
	// Async subagent started without explicit completion.
	s.observe(mustSubagentEvent(5, harness.SubagentEvent{
		Action:           harness.SubagentActionStarted,
		SubagentID:       "sub-2",
		ParentSubagentID: "sub-1",
		Role:             "Async Helper",
		ConversationID:   "conv-2",
	}))

	// Snapshot + restore preserves subagents across worker restarts.
	snap := s.snapshot(Position{Cursor: 5})
	obs2 := &recordingSubagentObserver{}
	restored, err := restoreStream(obs2, snap)
	if err != nil {
		t.Fatalf("restoreStream: %v", err)
	}
	if restored.subagents["sub-1"] == nil || len(restored.subagents["sub-1"].Steps) != 2 {
		t.Fatalf("restored sub-1 = %+v", restored.subagents["sub-1"])
	}
	if restored.subagents["sub-1"].Steps[0].Name != "read_file" || restored.subagents["sub-1"].Steps[0].Result != "Railgrid" {
		t.Fatalf("restored tool step = %+v", restored.subagents["sub-1"].Steps[0])
	}

	// Settle open subagents when parent attempt completes.
	_, err = outcomeFor(runner.Receipt{Phase: runner.PhaseCompleted}, Position{Cursor: 5}, restored)
	if err != nil {
		t.Fatalf("outcomeFor: %v", err)
	}
	if len(obs2.updates) != 2 {
		t.Fatalf("settlement updates = %d, want 2", len(obs2.updates))
	}
	if restored.subagents["sub-1"].Status != SubagentCompleted || restored.subagents["sub-1"].Final != "Done reading." || !restored.subagents["sub-1"].Inferred {
		t.Fatalf("settled sub-1 = %+v", restored.subagents["sub-1"])
	}
	if restored.subagents["sub-2"].Status != SubagentCompleted || restored.subagents["sub-2"].ParentSubagentID != "sub-1" || !restored.subagents["sub-2"].Inferred {
		t.Fatalf("settled sub-2 = %+v", restored.subagents["sub-2"])
	}
}

func TestObserveLegacyCodexSubagentFallback(t *testing.T) {
	obs := &recordingSubagentObserver{}
	s := newStream(obs, 0)
	s.observe(runner.Event{
		Cursor: 1,
		Type:   runner.EventProgress,
		Data:   json.RawMessage(`{"method":"thread/started","threadId":"child-1","params":{"thread":{"id":"child-1","parentThreadId":"root","name":"Helper"}}}`),
	})
	s.observe(runner.Event{
		Cursor: 2,
		Type:   runner.EventProgress,
		Data:   json.RawMessage(`{"method":"turn/completed","threadId":"child-1","params":{"threadId":"child-1","turn":{"id":"t1","status":"completed","durationMs":50}}}`),
	})
	if len(obs.updates) != 2 {
		t.Fatalf("updates = %d, want 2", len(obs.updates))
	}
	last := obs.updates[1]
	if last.ID != "child-1" || last.Role != "Helper" || last.Status != SubagentCompleted || last.DurationMS != 50 {
		t.Fatalf("legacy codex subagent = %+v", last)
	}
}
