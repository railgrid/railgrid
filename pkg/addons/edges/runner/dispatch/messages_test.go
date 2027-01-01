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

func TestTurnSteeredFilteredAndCancelledToolStatusFails(t *testing.T) {
	rec := &recorder{}
	s := newStream(rec, 0)
	s.observe(event(1, runner.EventProgress, "turn steered", ""))
	if len(rec.text) != 0 || s.text.Len() != 0 {
		t.Fatalf("expected 'turn steered' lifecycle message filtered, got live=%q saved=%q", strings.Join(rec.text, ""), s.text.String())
	}

	for i, status := range []string{"cancelled", "canceled", "stopped"} {
		callID := "tc-" + status
		s.observe(event(uint64(10+i*2), runner.EventProgress, "", `{"item":{"id":"`+callID+`","type":"commandExecution","command":"bash","status":"inProgress"}}`))
		s.observe(event(uint64(11+i*2), runner.EventProgress, "", `{"item":{"id":"`+callID+`","type":"commandExecution","command":"bash","status":"`+status+`","output":"aborted"}}`))
		var found *ToolResult
		for idx := range rec.toolEnds {
			if rec.toolEnds[idx].ID == callID {
				found = &rec.toolEnds[idx]
			}
		}
		if found == nil || !found.Failed {
			t.Fatalf("status %q expected recorded ToolResult with Failed=true, got %+v", status, found)
		}
	}
}

type metaPlanModeRecorder struct {
	recorder
	metaStarts []struct {
		id, name, args string
		meta           ToolMeta
	}
	plans [][]PlanEntry
	modes []string
}

func (r *metaPlanModeRecorder) ToolStartWithMeta(id, name, args string, meta ToolMeta) {
	r.metaStarts = append(r.metaStarts, struct {
		id, name, args string
		meta           ToolMeta
	}{id, name, args, meta})
}

func (r *metaPlanModeRecorder) Plan(entries []PlanEntry) {
	r.plans = append(r.plans, entries)
}

func (r *metaPlanModeRecorder) Mode(mode string) {
	r.modes = append(r.modes, mode)
}

func TestPlanModeAndToolMetaRouteWithoutLeakingProse(t *testing.T) {
	rec := &metaPlanModeRecorder{}
	s := newStream(rec, 0)
	s.observe(event(1, runner.EventProgress, "ignored plan", `{"type":"railgrid.plan","entries":[{"content":"Inspect files","status":"in_progress","priority":"high"}]}`))
	s.observe(event(2, runner.EventProgress, "ignored mode", `{"type":"railgrid.mode","mode":"accept-edits"}`))
	s.observe(event(3, runner.EventProgress, "", `{"item":{"id":"tc-1","type":"tool_call","name":"go test","title":"Run tests","kind":"execute","status":"in_progress","locations":[{"path":"pkg/a.go","line":4}],"diffs":[{"path":"pkg/a.go","additions":1,"deletions":0}]}}`))
	s.observe(event(4, runner.EventProgress, "", `{"item":{"id":"tc-1","type":"tool_call","name":"go test","command":"go test ./...","status":"completed","exitCode":1,"diffs":[{"path":"pkg/a.go","additions":3,"deletions":1},{"path":"pkg/b.go","additions":2,"deletions":0}]}}`))

	if s.text.Len() != 0 || len(rec.text) != 0 {
		t.Fatalf("plan/mode leaked into prose: saved=%q live=%v", s.text.String(), rec.text)
	}
	if len(rec.plans) != 1 || len(rec.plans[0]) != 1 || rec.plans[0][0].Content != "Inspect files" {
		t.Fatalf("unexpected plans: %+v", rec.plans)
	}
	if len(rec.modes) != 1 || rec.modes[0] != "accept-edits" {
		t.Fatalf("unexpected modes: %+v", rec.modes)
	}
	if len(rec.metaStarts) != 1 || rec.metaStarts[0].meta.Title != "Run tests" || rec.metaStarts[0].meta.Kind != "execute" {
		t.Fatalf("unexpected metaStarts: %+v", rec.metaStarts)
	}
	if len(rec.toolEnds) != 1 {
		t.Fatalf("expected 1 toolEnd, got %d", len(rec.toolEnds))
	}
	end := rec.toolEnds[0]
	if end.Args != "go test ./..." {
		t.Fatalf("expected late-arriving args preserved, got %q", end.Args)
	}
	if !end.Failed || end.ExitCode == nil || *end.ExitCode != 1 {
		t.Fatalf("expected failed exitCode=1, got %+v", end)
	}
	if end.Meta.Title != "Run tests" || len(end.Meta.Locations) != 1 || len(end.Meta.Diffs) != 2 {
		t.Fatalf("expected merged meta on toolEnd, got %+v", end.Meta)
	}
	if end.Meta.Diffs[0].Path != "pkg/a.go" || end.Meta.Diffs[0].Additions != 3 || end.Meta.Diffs[1].Path != "pkg/b.go" {
		t.Fatalf("expected diffs merged by path, got %+v", end.Meta.Diffs)
	}

	plain := &recorder{}
	s2 := newStream(plain, 0)
	s2.observe(event(1, runner.EventProgress, "should not leak", `{"type":"railgrid.plan","entries":[{"content":"Hidden","status":"pending"}]}`))
	s2.observe(event(2, runner.EventProgress, "should not leak", `{"type":"railgrid.mode","mode":"plan"}`))
	if s2.text.Len() != 0 || len(plain.text) != 0 {
		t.Fatalf("plain observer received plan/mode prose: saved=%q live=%v", s2.text.String(), plain.text)
	}

	// Empty plan update must still invoke PlanObserver to clear the previous plan.
	s.observe(event(5, runner.EventProgress, "ignored clear", `{"type":"railgrid.plan","entries":[]}`))
	if len(rec.plans) != 2 || len(rec.plans[1]) != 0 {
		t.Fatalf("expected empty plan clear forwarded, got %+v", rec.plans)
	}
	if s.text.Len() != 0 || len(rec.text) != 0 {
		t.Fatalf("empty plan leaked into prose: saved=%q live=%v", s.text.String(), rec.text)
	}
}

type sessionTitleRecorder struct {
	recorder
	titles []string
}

func (r *sessionTitleRecorder) SessionTitle(title string) {
	r.titles = append(r.titles, title)
}

func TestSessionTitleRoutesWithoutLeakingProse(t *testing.T) {
	rec := &sessionTitleRecorder{}
	s := newStream(rec, 0)
	s.observe(event(1, runner.EventProgress, "ignored title", `{"type":"railgrid.session_title","title":"Concise Thread Title"}`))
	s.observe(event(2, runner.EventProgress, "ignored blank", `{"type":"railgrid.session_title","title":"   "}`))
	if s.text.Len() != 0 || len(rec.text) != 0 {
		t.Fatalf("session title leaked into prose: saved=%q live=%v", s.text.String(), rec.text)
	}
	if len(rec.titles) != 1 || rec.titles[0] != "Concise Thread Title" {
		t.Fatalf("titles = %v, want [Concise Thread Title]", rec.titles)
	}

	plain := &recorder{}
	s2 := newStream(plain, 0)
	s2.observe(event(1, runner.EventProgress, "should not leak", `{"type":"railgrid.session_title","title":"Hidden Title"}`))
	if s2.text.Len() != 0 || len(plain.text) != 0 {
		t.Fatalf("plain observer received session title prose: saved=%q live=%v", s2.text.String(), plain.text)
	}
}

type focusUsageUpdateRecorder struct {
	recorder
	focuses []string
	usages  []ContextUsage
	updates []struct {
		id, name, args, output string
		meta                   ToolMeta
	}
}

func (r *focusUsageUpdateRecorder) Focus(focus string) {
	r.focuses = append(r.focuses, focus)
}

func (r *focusUsageUpdateRecorder) ContextUsage(u ContextUsage) {
	r.usages = append(r.usages, u)
}

func (r *focusUsageUpdateRecorder) ToolUpdate(id, name, args string, meta ToolMeta, output string) {
	r.updates = append(r.updates, struct {
		id, name, args, output string
		meta                   ToolMeta
	}{id, name, args, output, meta})
}

func TestFocusContextUsageAndToolUpdatePreserveOutput(t *testing.T) {
	rec := &focusUsageUpdateRecorder{}
	s := newStream(rec, 0)
	s.observe(event(1, runner.EventProgress, "", `{"type":"railgrid.focus","focus":"Running tests"}`))
	s.observe(event(2, runner.EventProgress, "", `{"type":"railgrid.context_usage","used":42000,"size":200000,"inputTokens":40000,"outputTokens":2000}`))
	s.observe(event(3, runner.EventProgress, "", `{"item":{"id":"tc-u","type":"tool_call","name":"bash","title":"Run go test","kind":"execute","status":"in_progress"}}`))
	s.observe(event(4, runner.EventProgress, "", `{"item":{"id":"tc-u","type":"tool_call","name":"bash","status":"in_progress","output":"line 1\n"}}`))
	s.observe(event(5, runner.EventProgress, "", `{"item":{"id":"tc-u","type":"tool_call","name":"bash","title":"Run dispatch tests","status":"in_progress"}}`))

	if s.text.Len() != 0 || len(rec.text) != 0 {
		t.Fatalf("focus/usage leaked into prose: saved=%q live=%v", s.text.String(), rec.text)
	}
	if len(rec.focuses) != 1 || rec.focuses[0] != "Running tests" {
		t.Fatalf("unexpected focuses: %+v", rec.focuses)
	}
	if len(rec.usages) != 1 || rec.usages[0].Used != 42000 || rec.usages[0].Size != 200000 {
		t.Fatalf("unexpected usages: %+v", rec.usages)
	}
	if len(rec.updates) != 2 {
		t.Fatalf("expected 2 tool updates, got %d: %+v", len(rec.updates), rec.updates)
	}
	if rec.updates[0].output != "line 1\n" {
		t.Fatalf("update[0].output = %q, want %q", rec.updates[0].output, "line 1\n")
	}
	if rec.updates[1].meta.Title != "Run dispatch tests" || rec.updates[1].output != "line 1\n" {
		t.Fatalf("update[1] did not preserve output on meta update: %+v", rec.updates[1])
	}

	s.observe(event(6, runner.EventProgress, "", `{"item":{"id":"tc-init","type":"tool_call","name":"bash","status":"in_progress","output":"booting\n"}}`))
	s.observe(event(7, runner.EventProgress, "", `{"item":{"id":"tc-init","type":"tool_call","name":"bash","status":"completed"}}`))
	if len(rec.updates) != 3 || rec.updates[2].id != "tc-init" || rec.updates[2].output != "booting\n" {
		t.Fatalf("expected initial live output update for tc-init, got %+v", rec.updates)
	}
	if len(rec.toolEnds) != 1 || rec.toolEnds[0].ID != "tc-init" || rec.toolEnds[0].Result != "booting\n" {
		t.Fatalf("expected ToolEnd to preserve streamed output, got %+v", rec.toolEnds)
	}
}

func TestFocusClearForwardedOnlyWhenExplicit(t *testing.T) {
	rec := &focusUsageUpdateRecorder{}
	s := newStream(rec, 0)
	s.observe(event(1, runner.EventProgress, "", `{"type":"railgrid.focus","focus":"Waiting on Portal Engineer"}`))
	s.observe(event(2, runner.EventProgress, "", `{"type":"railgrid.focus","focus":""}`))
	s.observe(event(3, runner.EventProgress, "", `{"type":"railgrid.focus","focus":"","clear":true}`))

	if len(rec.focuses) != 2 || rec.focuses[0] != "Waiting on Portal Engineer" || rec.focuses[1] != "" {
		t.Fatalf("focuses = %#v, want [\"Waiting on Portal Engineer\", \"\"]", rec.focuses)
	}
}
