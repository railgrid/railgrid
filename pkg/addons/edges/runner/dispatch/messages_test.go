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
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

type messageRecorder struct {
	recorder
	messages []Message
	order    []string
}

func (r *messageRecorder) Message(message Message) {
	r.messages = append(r.messages, message)
	r.order = append(r.order, message.Phase)
}

func (r *messageRecorder) ToolStart(id, name, args string) {
	r.recorder.ToolStart(id, name, args)
	r.order = append(r.order, "tool")
}

func TestMessageBoundariesPreserveParagraphsAndToolOrdering(t *testing.T) {
	rec := &messageRecorder{}
	s := newStream(rec, 0)
	for _, e := range []runner.Event{
		event(1, runner.EventProgress, "", `{"_railgridEvent":"item/started","item":{"id":"a","type":"agentMessage","phase":"commentary","text":"provisional"}}`),
		event(2, runner.EventProgress, "First paragraph.", `{"itemId":"a","delta":"First paragraph."}`),
		event(3, runner.EventProgress, "\n\nSecond paragraph.", `{"itemId":"a","delta":"\n\nSecond paragraph."}`),
		event(4, runner.EventProgress, "", `{"_railgridEvent":"item/completed","item":{"id":"a","type":"agentMessage","phase":"commentary","text":"First paragraph.\n\nSecond paragraph."}}`),
		event(5, runner.EventProgress, "", `{"item":{"id":"command","type":"commandExecution","command":"go test","status":"inProgress"}}`),
		event(6, runner.EventProgress, "Tests passed.", `{"itemId":"b","delta":"Tests passed."}`),
		event(7, runner.EventProgress, "", `{"item":{"id":"b","type":"agentMessage","phase":"commentary","text":"Tests passed."}}`),
		event(8, runner.EventProgress, "Fixed.", `{"itemId":"c","delta":"Fixed."}`),
		event(9, runner.EventProgress, "", `{"item":{"id":"c","type":"agentMessage","phase":"final_answer","text":"Fixed."}}`),
		event(10, runner.EventProgress, "", `{"item":{"id":"c","type":"agentMessage","phase":"final_answer","text":"Fixed."}}`),
	} {
		s.observe(e)
	}
	if len(rec.messages) != 3 || rec.messages[0].Content != "First paragraph.\n\nSecond paragraph." || rec.messages[2].Phase != "final" {
		t.Fatalf("message boundaries = %+v", rec.messages)
	}
	if got := strings.Join(rec.order, ","); got != "commentary,tool,commentary,final" {
		t.Fatalf("event order = %s", got)
	}
	if s.final != "Fixed." {
		t.Fatalf("final answer = %q", s.final)
	}
	if got := s.text.String(); got != "First paragraph.\n\nSecond paragraph.\n\nTests passed.\n\nFixed." {
		t.Fatalf("saved prose = %q", got)
	}
}

func TestMessageDeduplicationSurvivesCheckpointRestore(t *testing.T) {
	s := newStream(&messageRecorder{}, 0)
	s.observe(event(1, runner.EventProgress, "", `{"item":{"id":"a","type":"agentMessage","phase":"commentary","text":"Before restart."}}`))
	rec := &messageRecorder{}
	restored, err := restoreStream(rec, s.snapshot(Position{}))
	if err != nil {
		t.Fatal(err)
	}
	restored.observe(event(2, runner.EventProgress, "", `{"item":{"id":"a","type":"agentMessage","phase":"commentary","text":"Before restart."}}`))
	restored.observe(event(3, runner.EventProgress, "", `{"item":{"id":"b","type":"agentMessage","phase":"commentary","text":"After restart."}}`))
	if len(rec.messages) != 1 || rec.messages[0].Content != "After restart." {
		t.Fatalf("replayed commentary: %+v", rec.messages)
	}
}

func TestClaudeBlocksAreSeparatedAndToolNamesAreNotProse(t *testing.T) {
	rec := &messageRecorder{}
	s := newStream(rec, 0)
	message := `{"type":"railgrid.assistant_message","id":"a","phase":"commentary","text":"Inspecting.\n\nChecking tests."}`
	s.observe(event(1, runner.EventProgress, "Inspecting.\n\nChecking tests.", message))
	s.observe(event(2, runner.EventProgress, "Inspecting.\n\nChecking tests.", message))
	s.observe(event(3, runner.EventProgress, "Bash", `{"type":"railgrid.tool_use","name":"Bash"}`))
	if got := strings.Join(rec.text, ""); got != "Inspecting.\n\nChecking tests.\n" {
		t.Fatalf("live text = %q", got)
	}
	if s.text.String() != strings.Join(rec.text, "") || len(rec.messages) != 1 {
		t.Fatalf("saved/live blocks diverged: %+v", rec.messages)
	}
}

func TestLegacyLiveProgressKeepsSavedLineBreaks(t *testing.T) {
	rec := &recorder{}
	s := newStream(rec, 0)
	s.observe(event(1, runner.EventProgress, "One paragraph.\n\nAnother paragraph.", ""))
	s.observe(event(2, runner.EventProgress, "Next message.", ""))
	if got := strings.Join(rec.text, ""); got != "One paragraph.\n\nAnother paragraph.\nNext message.\n" || got != s.text.String() {
		t.Fatalf("live/saved text = %q / %q", got, s.text.String())
	}
}

func TestUnclassifiedNativeMessagesKeepParagraphSeparators(t *testing.T) {
	rec := &messageRecorder{}
	s := newStream(rec, 0)
	// A runner may expose item IDs without completed-message phases. Merely
	// supporting MessageObserver must not remove the text fallback separators.
	s.observe(event(1, runner.EventProgress, "First.", `{"itemId":"a","delta":"First."}`))
	s.observe(event(2, runner.EventProgress, "Second.", `{"itemId":"b","delta":"Second."}`))
	if got := strings.Join(rec.text, ""); got != "First.\n\nSecond." {
		t.Fatalf("unclassified live text = %q", got)
	}
}

type reasoningRecorder struct {
	recorder
	reasoning []string
}

func (r *reasoningRecorder) Reasoning(delta string) {
	r.reasoning = append(r.reasoning, delta)
}

func TestReasoningEventsRouteSeparatelyFromProse(t *testing.T) {
	rec := &reasoningRecorder{}
	s := newStream(rec, 0)
	s.observe(event(1, runner.EventProgress, "", `{"type":"railgrid.reasoning","delta":"First thought. ","itemId":"agy-thought-1"}`))
	s.observe(event(2, runner.EventProgress, "ignored fallback", `{"type":"railgrid.reasoning","delta":"Second thought.","itemId":"agy-thought-1"}`))
	s.observe(event(3, runner.EventProgress, "", `{"type":"railgrid.reasoning","delta":"","itemId":"agy-thought-1"}`))
	s.observe(event(4, runner.EventProgress, "Answer.", `{"itemId":"agy-msg-1","delta":"Answer."}`))
	s.observe(event(5, runner.EventProgress, "Answer.", `{"type":"result","result":"Answer."}`))

	if got := strings.Join(rec.reasoning, ""); got != "First thought. Second thought." {
		t.Fatalf("reasoning = %q, want %q", got, "First thought. Second thought.")
	}
	if got := strings.Join(rec.text, ""); got != "Answer." {
		t.Fatalf("live text = %q, want %q", got, "Answer.")
	}
	if s.text.String() != "Answer." || s.final != "Answer." {
		t.Fatalf("summary text/final = %q / %q, want Answer.", s.text.String(), s.final)
	}

	plain := &recorder{}
	s2 := newStream(plain, 0)
	s2.observe(event(1, runner.EventProgress, "should not leak", `{"type":"railgrid.reasoning","delta":"secret thought","itemId":"agy-thought-1"}`))
	if len(plain.text) != 0 || s2.text.String() != "" || s2.final != "" {
		t.Fatalf("plain observer received reasoning: text=%v saved=%q final=%q", plain.text, s2.text.String(), s2.final)
	}
}

type planRecorder struct {
	recorder
	plans [][]PlanStep
}

func (r *planRecorder) Plan(steps []PlanStep) {
	r.plans = append(r.plans, steps)
}

func TestPlanEventsRouteSeparatelyFromProse(t *testing.T) {
	rec := &planRecorder{}
	s := newStream(rec, 0)
	s.observe(event(1, runner.EventProgress, "ignored fallback", `{"type":"railgrid.plan","steps":[{"content":"Inspect repo","status":"completed"},{"content":"Apply fix","activeForm":"Applying fix","status":"in_progress"}]}`))
	s.observe(event(2, runner.EventProgress, "", `{"type":"railgrid.plan","steps":[]}`))
	s.observe(event(3, runner.EventProgress, "Done.", `{"itemId":"agy-msg-1","delta":"Done."}`))

	if len(rec.plans) != 1 || len(rec.plans[0]) != 2 {
		t.Fatalf("plans = %+v, want 1 snapshot with 2 steps", rec.plans)
	}
	if rec.plans[0][0].Content != "Inspect repo" || rec.plans[0][0].Status != "completed" || rec.plans[0][1].ActiveForm != "Applying fix" {
		t.Fatalf("unexpected plan steps: %+v", rec.plans[0])
	}
	if s.text.String() != "Done." || len(rec.text) != 1 {
		t.Fatalf("plan event leaked into prose: live=%v saved=%q", rec.text, s.text.String())
	}

	plain := &recorder{}
	s2 := newStream(plain, 0)
	s2.observe(event(1, runner.EventProgress, "should not leak", `{"type":"railgrid.plan","steps":[{"content":"Step","status":"pending"}]}`))
	if len(plain.text) != 0 || s2.text.String() != "" {
		t.Fatalf("plain observer received plan: text=%v saved=%q", plain.text, s2.text.String())
	}
}

type toolUpdateRecorder struct {
	recorder
	updates []ToolUpdate
	ended   []ToolResult
}

func (r *toolUpdateRecorder) ToolUpdate(u ToolUpdate) {
	r.updates = append(r.updates, u)
}

func (r *toolUpdateRecorder) ToolEnd(res ToolResult) {
	r.ended = append(r.ended, res)
}

func TestToolUpdatesPreserveKindLocationsAndStreamAcrossCheckpoint(t *testing.T) {
	rec := &toolUpdateRecorder{}
	s := newStream(rec, 0)
	s.observe(event(1, runner.EventProgress, "", `{"item":{"id":"tc-1","type":"tool_call","name":"run_command","kind":"execute","command":"echo hi","locations":[{"path":"/repo/a.go","line":12}],"status":"in_progress"}}`))
	s.observe(event(2, runner.EventProgress, "", `{"item":{"id":"tc-1","type":"tool_call","status":"in_progress","output":"partial line"}}`))

	if len(rec.updates) != 2 {
		t.Fatalf("updates = %d (%+v), want 2", len(rec.updates), rec.updates)
	}
	if rec.updates[0].Kind != "execute" || len(rec.updates[0].Locations) != 1 || *rec.updates[0].Locations[0].Line != 12 {
		t.Fatalf("update[0] = %+v", rec.updates[0])
	}
	if rec.updates[1].Result != "partial line" || rec.updates[1].Kind != "execute" {
		t.Fatalf("update[1] = %+v", rec.updates[1])
	}

	// Restore checkpoint and verify ToolEnd still carries kind/locations.
	rec2 := &toolUpdateRecorder{}
	restored, err := restoreStream(rec2, s.snapshot(Position{Cursor: 2}))
	if err != nil {
		t.Fatal(err)
	}
	restored.observe(event(3, runner.EventProgress, "", `{"item":{"id":"tc-1","type":"tool_call","status":"completed","output":"final output"}}`))
	if len(rec2.ended) != 1 {
		t.Fatalf("ended = %d, want 1", len(rec2.ended))
	}
	if rec2.ended[0].Kind != "execute" || len(rec2.ended[0].Locations) != 1 || rec2.ended[0].Locations[0].Path != "/repo/a.go" || rec2.ended[0].Result != "final output" {
		t.Fatalf("ended[0] = %+v", rec2.ended[0])
	}

	// Restore checkpoint and verify empty-output completion retains lastResult.
	rec3 := &toolUpdateRecorder{}
	restored2, err := restoreStream(rec3, s.snapshot(Position{Cursor: 2}))
	if err != nil {
		t.Fatal(err)
	}
	restored2.observe(event(3, runner.EventProgress, "", `{"item":{"id":"tc-1","type":"tool_call","status":"completed"}}`))
	if len(rec3.ended) != 1 || rec3.ended[0].Result != "partial line" {
		t.Fatalf("expected restored ToolEnd to preserve lastResult, got %+v", rec3.ended)
	}
}

func TestToolUpdateFallbackTypeDoesNotOverwriteExplicitName(t *testing.T) {
	rec := &toolUpdateRecorder{}
	s := newStream(rec, 0)
	s.observe(event(1, runner.EventProgress, "", `{"item":{"id":"m1","type":"mcpToolCall","tool":"search_issues","status":"inProgress"}}`))
	s.observe(event(2, runner.EventProgress, "", `{"item":{"id":"m1","type":"mcpToolCall","status":"completed","output":"ok"}}`))
	if len(rec.ended) != 1 || rec.ended[0].Name != "search_issues" {
		t.Fatalf("ended = %+v, want Name=search_issues", rec.ended)
	}
}

func TestToolCancelledStatusEndsToolAsFailed(t *testing.T) {
	rec := &toolUpdateRecorder{}
	s := newStream(rec, 0)
	s.observe(event(1, runner.EventProgress, "", `{"item":{"id":"c1","type":"tool_call","name":"run_command","status":"in_progress"}}`))
	s.observe(event(2, runner.EventProgress, "", `{"item":{"id":"c1","type":"tool_call","status":"cancelled"}}`))
	if len(rec.ended) != 1 || !rec.ended[0].Failed {
		t.Fatalf("expected cancelled tool to end as Failed=true, got %+v", rec.ended)
	}
}
