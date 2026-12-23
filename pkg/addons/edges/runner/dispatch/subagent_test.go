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
	"fmt"
	"strings"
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

func TestObserveSubagentHardening(t *testing.T) {
	obs := &recordingSubagentObserver{}
	s := newStream(obs, 0)

	// Start with named role and start tool, then complete without closing tool step.
	s.observe(mustSubagentEvent(1, harness.SubagentEvent{
		Action:     harness.SubagentActionStarted,
		SubagentID: "sub-1",
		Role:       "Architect",
	}))
	// Default "Subagent" must not clobber real role.
	s.observe(mustSubagentEvent(2, harness.SubagentEvent{
		Action:     harness.SubagentActionUpdated,
		SubagentID: "sub-1",
		Role:       "Subagent",
	}))
	s.observe(mustSubagentEvent(3, harness.SubagentEvent{
		Action:     harness.SubagentActionTool,
		SubagentID: "sub-1",
		Tool:       &harness.SubagentToolEvent{ID: "tc-1", Name: "bash", Status: "pending"},
	}))
	if s.subagents["sub-1"].Steps[0].Status != "in_progress" {
		t.Fatalf("pending tool step was not normalized to in_progress: %+v", s.subagents["sub-1"].Steps[0])
	}
	s.observe(mustSubagentEvent(4, harness.SubagentEvent{
		Action:     harness.SubagentActionCompleted,
		SubagentID: "sub-1",
		Text:       "Turn 1 ok",
	}))
	// Identical duplicate completion must be suppressed.
	countAfterComplete := len(obs.updates)
	s.observe(mustSubagentEvent(5, harness.SubagentEvent{
		Action:     harness.SubagentActionCompleted,
		SubagentID: "sub-1",
		Text:       "Turn 1 ok",
	}))
	if len(obs.updates) != countAfterComplete {
		t.Fatalf("duplicate completion triggered %d extra observer calls", len(obs.updates)-countAfterComplete)
	}
	st := s.subagents["sub-1"]
	if st.Role != "Architect" || st.Steps[0].Status != "completed" {
		t.Fatalf("role/step = %+v", st)
	}

	// Default "tool" name on completion update must not clobber "bash", and Started reopens.
	s.observe(mustSubagentEvent(6, harness.SubagentEvent{
		Action:     harness.SubagentActionStarted,
		SubagentID: "sub-1",
		Prompt:     "Turn 2",
	}))
	if st.Status != SubagentRunning || st.Prompt != "Turn 2" {
		t.Fatalf("reopen failed = %+v", st)
	}
	s.observe(mustSubagentEvent(7, harness.SubagentEvent{
		Action:     harness.SubagentActionTool,
		SubagentID: "sub-1",
		Tool:       &harness.SubagentToolEvent{ID: "tc-1", Name: "tool", Status: "completed"},
	}))
	if st.Steps[0].Name != "bash" {
		t.Fatalf("default tool clobbered step name: %+v", st.Steps[0])
	}
	s.observe(mustSubagentEvent(8, harness.SubagentEvent{
		Action:     harness.SubagentActionFailed,
		SubagentID: "sub-1",
		Text:       "Boom",
	}))
	if st.Status != SubagentFailed || st.Error != "Boom" {
		t.Fatalf("turn 2 failed transition dropped: %+v", st)
	}

	// Legacy Codex fallback requires absent "type" and non-empty "params".
	beforeLegacy := len(obs.updates)
	s.observe(runner.Event{Cursor: 9, Type: runner.EventProgress, Data: json.RawMessage(`{"type":"other","method":"thread/started","threadId":"x","params":{}}`)})
	s.observe(runner.Event{Cursor: 10, Type: runner.EventProgress, Data: json.RawMessage(`{"method":"turn/completed","threadId":"x"}`)})
	if len(obs.updates) != beforeLegacy {
		t.Fatalf("strict legacy fallback unexpectedly matched")
	}

	// Snapshot bounds huge subagent payloads <= 256 KiB.
	for i := range 80 {
		s.subagents[fmt.Sprintf("bulk-%d", i)] = &SubagentState{
			ID:     fmt.Sprintf("bulk-%d", i),
			Role:   "Worker",
			Status: SubagentCompleted,
			Final:  strings.Repeat("x", 4000),
			Steps:  []SubagentStep{{ID: "s1", Kind: "tool", Name: "bash", Result: strings.Repeat("y", 4000)}},
		}
	}
	snap := s.snapshot(Position{Cursor: 10})
	if len(snap.State) > maxSubagentSnapshotBytes+4096 {
		t.Fatalf("snapshot state exceeded budget: %d bytes", len(snap.State))
	}

	// Pass 4/5: 256 subagents with 8 KiB Role/AgentType/Model still stay <= 256 KiB total.
	s2 := newStream(&recordingSubagentObserver{}, 0)
	bigMeta := strings.Repeat("M", maxSubagentFieldBytes)
	for i := range maxTrackedSubagents {
		s2.subagents[fmt.Sprintf("heavy-%d", i)] = &SubagentState{
			ID:        fmt.Sprintf("heavy-%d", i),
			Role:      bigMeta,
			AgentType: bigMeta,
			Model:     bigMeta,
			Status:    SubagentCompleted,
		}
	}
	bounded := boundedSubagentsSnapshot(s2.subagents)
	raw, err := json.Marshal(bounded)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxSubagentSnapshotBytes {
		t.Fatalf("boundedSubagentsSnapshot exceeded budget with 256 heavy metadata items: %d > %d", len(raw), maxSubagentSnapshotBytes)
	}
}

type recordingReasoningObserver struct {
	recordingSubagentObserver
	reasonings []string
}

func (o *recordingReasoningObserver) Reasoning(delta string) {
	o.reasonings = append(o.reasonings, delta)
}

func TestReasoningDeltaAndSubagentReasoningStep(t *testing.T) {
	obs := &recordingReasoningObserver{}
	s := newStream(obs, 0)
	s.observe(runner.Event{
		Cursor: 1,
		Type:   runner.EventProgress,
		Data:   json.RawMessage(`{"type":"railgrid.reasoning_delta","itemId":"r1","delta":"Step by step"}`),
	})
	if len(obs.reasonings) != 1 || obs.reasonings[0] != "Step by step" {
		t.Fatalf("reasonings = %+v, want [Step by step]", obs.reasonings)
	}
	if s.text.Len() != 0 {
		t.Fatalf("reasoning leaked into answer text: %q", s.text.String())
	}

	s.observe(mustSubagentEvent(2, harness.SubagentEvent{
		Action:     harness.SubagentActionStarted,
		SubagentID: "sub-r",
		Role:       "Thinker",
	}))
	s.observe(mustSubagentEvent(3, harness.SubagentEvent{
		Action:     harness.SubagentActionReasoning,
		SubagentID: "sub-r",
		MessageID:  "sub-r-r1",
		Text:       "Analyzing",
	}))
	s.observe(mustSubagentEvent(4, harness.SubagentEvent{
		Action:     harness.SubagentActionReasoning,
		SubagentID: "sub-r",
		MessageID:  "sub-r-r1",
		Text:       "Analyzing deeply",
	}))
	s.observe(mustSubagentEvent(5, harness.SubagentEvent{
		Action:     harness.SubagentActionCompleted,
		SubagentID: "sub-r",
	}))
	st := s.subagents["sub-r"]
	if st == nil || len(st.Steps) != 1 || st.Steps[0].Kind != "reasoning" || st.Steps[0].Text != "Analyzing deeply" {
		t.Fatalf("subagent reasoning step = %+v", st)
	}
	if st.Final != "" {
		t.Fatalf("reasoning leaked into subagent Final: %q", st.Final)
	}
}

func TestBoundedSubagentsSnapshotStripsReasoningSteps(t *testing.T) {
	src := map[string]*SubagentState{
		"sub-1": {
			ID:     "sub-1",
			Role:   "Scout",
			Status: SubagentRunning,
			Steps: []SubagentStep{
				{ID: "r1", Kind: "reasoning", Text: "verbose internal thought"},
				{ID: "t1", Kind: "tool", Name: "read_file", Status: "completed"},
				{ID: "m1", Kind: "message", Text: "summary"},
			},
		},
	}
	snap := boundedSubagentsSnapshot(src)
	got := snap["sub-1"]
	if got == nil || len(got.Steps) != 2 || got.Steps[0].Kind != "tool" || got.Steps[1].Kind != "message" {
		t.Fatalf("snapshot steps = %+v, want [tool, message]", got)
	}
	// Live source map remains untouched.
	if len(src["sub-1"].Steps) != 3 {
		t.Fatalf("live subagent steps mutated: %+v", src["sub-1"].Steps)
	}
}
