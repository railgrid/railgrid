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

package claude

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// Claude's documented assistant stream distinguishes subagent output with
// parent_tool_use_id, rather than Codex's child thread lifecycle notifications.
// See https://code.claude.com/docs/en/agent-sdk/subagents#detect-subagent-invocation.
func TestSubagentMessagesCannotSupplyRootAnswerOrClarification(t *testing.T) {
	for _, rootText := range []string{"parent answer", ""} {
		t.Run("root="+rootText, func(t *testing.T) {
			var events []harness.Event
			s := runState{emit: func(e harness.Event) error { events = append(events, e); return nil }}
			stream := fmt.Sprintf(`
{"type":"system","subtype":"init","session_id":"root"}
{"type":"assistant","session_id":"root","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":%q}]}}
{"type":"assistant","session_id":"root","parent_tool_use_id":"agent-call","message":{"role":"assistant","content":[{"type":"text","text":%q},{"type":"tool_use","name":"Bash","id":"child-tool"}]}}
{"type":"assistant","session_id":"root","parent_tool_use_id":"nested-agent-call","message":{"role":"assistant","content":[{"type":"text","text":"nested answer"}]}}
{"type":"result","subtype":"success","session_id":"root","result":""}
`, rootText, clarificationOpen+"\nChild question?\n"+clarificationClose)
			if err := s.consume(strings.NewReader(stream)); err != nil {
				t.Fatal(err)
			}
			if s.result == nil || s.result.Phase != "completed" || s.result.SessionID != "root" || s.result.Clarification != nil || s.lastText != rootText {
				t.Fatalf("child changed root outcome: %+v", s)
			}
			for _, e := range events {
				if e.SessionID != "root" || (e.Type == "message" && e.Message != rootText) || e.Type == "tool_use" || e.Type == "needs_input" {
					t.Fatalf("child escaped as root event: %+v", e)
				}
			}
			last := events[len(events)-1]
			if last.Type != "result" || last.Message != rootText {
				t.Fatalf("root final=%+v", last)
			}
		})
	}
}

func TestSubagentAttributionDoesNotAuthorizeForeignClaudeSession(t *testing.T) {
	s := runState{sessionID: "root"}
	err := s.consume(strings.NewReader(`{"type":"assistant","session_id":"foreign","parent_tool_use_id":"agent-call","message":{"content":[{"type":"text","text":"foreign answer"}]}}`))
	if err == nil || !strings.Contains(err.Error(), "foreign session") {
		t.Fatalf("foreign session accepted: %v", err)
	}
	if s.sessionID != "root" || s.result != nil || s.lastText != "" {
		t.Fatalf("foreign session changed state: %+v", s)
	}
}

func TestSubagentLifecycleChildToolsAndRedaction(t *testing.T) {
	var events []harness.Event
	cred := credential{env: "ANTHROPIC_API_KEY", value: "sk-secret-claude-123"}
	s := runState{
		emit:       func(e harness.Event) error { events = append(events, e); return nil },
		credential: cred,
	}
	stream := `
{"type":"system","subtype":"init","session_id":"root"}
{"type":"assistant","session_id":"root","parent_tool_use_id":null,"message":{"id":"m0","role":"assistant","content":[{"type":"tool_use","id":"sub-1","name":"Agent","input":{"description":"Inspect repo","subagent_type":"Explore","model":"sonnet","prompt":"Check README with sk-secret-claude-123"}},{"type":"tool_use","id":"root-bash","name":"Bash","input":{"command":"pwd"}}]}}
{"type":"assistant","session_id":"root","parent_tool_use_id":"sub-1","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"Reading README"},{"type":"tool_use","id":"child-read","name":"Read","input":{"file_path":"README.md","token":"sk-secret-claude-123"}}]}}
{"type":"user","session_id":"root","parent_tool_use_id":"sub-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"child-read","content":[{"type":"text","text":"line 1 sk-secret-claude-123"}]}]}}
{"type":"assistant","session_id":"root","parent_tool_use_id":"sub-1","message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","id":"grand-1","name":"Task","input":{"description":"Nested check","subagent_type":"general-purpose","prompt":"Verify"}}]}}
{"type":"user","session_id":"root","parent_tool_use_id":"sub-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"grand-1","content":"nested done"}]}}
{"type":"user","session_id":"root","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"sub-1","content":"Final child report"}]}}
{"type":"assistant","session_id":"root","parent_tool_use_id":null,"message":{"id":"m3","role":"assistant","content":[{"type":"text","text":"Parent done."}]}}
{"type":"result","subtype":"success","session_id":"root","result":"Parent done."}
`
	if err := s.consume(strings.NewReader(stream)); err != nil {
		t.Fatal(err)
	}
	var subs []harness.SubagentEvent
	var rootTools []string
	for _, e := range events {
		if strings.Contains(e.Message, "sk-secret-claude-123") || strings.Contains(string(e.Data), "sk-secret-claude-123") {
			t.Fatalf("secret leaked in event: %+v", e)
		}
		if e.Type == "tool_use" {
			rootTools = append(rootTools, e.Message)
		}
		if e.Type == "subagent_progress" {
			var sub harness.SubagentEvent
			if err := json.Unmarshal(e.Data, &sub); err != nil {
				t.Fatalf("unmarshal subagent event: %v", err)
			}
			subs = append(subs, sub)
		}
	}
	if strings.Join(rootTools, ",") != "Bash" {
		t.Fatalf("rootTools = %v, want only [Bash]", rootTools)
	}
	if len(subs) != 7 {
		t.Fatalf("subs len = %d (%+v), want 7", len(subs), subs)
	}
	if subs[0].Action != harness.SubagentActionStarted || subs[0].SubagentID != "sub-1" || subs[0].Role != "Inspect repo" || subs[0].AgentType != "Explore" || !strings.Contains(subs[0].Prompt, "[redacted]") {
		t.Fatalf("started = %+v", subs[0])
	}
	if subs[1].Action != harness.SubagentActionMessage || subs[1].Text != "Reading README" {
		t.Fatalf("child msg = %+v", subs[1])
	}
	if subs[2].Action != harness.SubagentActionTool || subs[2].Tool == nil || subs[2].Tool.Name != "Read" || subs[2].Tool.Status != "in_progress" || !strings.Contains(subs[2].Tool.Args, "[redacted]") {
		t.Fatalf("child tool start = %+v", subs[2])
	}
	if subs[3].Action != harness.SubagentActionTool || subs[3].Tool == nil || subs[3].Tool.Status != "completed" || !strings.Contains(subs[3].Tool.Result, "[redacted]") {
		t.Fatalf("child tool end = %+v", subs[3])
	}
	if subs[4].Action != harness.SubagentActionStarted || subs[4].SubagentID != "grand-1" || subs[4].ParentSubagentID != "sub-1" {
		t.Fatalf("grandchild start = %+v", subs[4])
	}
	if subs[5].Action != harness.SubagentActionCompleted || subs[5].SubagentID != "grand-1" || subs[5].Text != "nested done" {
		t.Fatalf("grandchild end = %+v", subs[5])
	}
	if subs[6].Action != harness.SubagentActionCompleted || subs[6].SubagentID != "sub-1" || subs[6].Text != "Final child report" {
		t.Fatalf("child end = %+v", subs[6])
	}
}

func TestSubagentHandBackUnwrapAndSendMessageContinuation(t *testing.T) {
	t.Run("handback unwrap", func(t *testing.T) {
		var events []harness.Event
		s := runState{emit: func(e harness.Event) error { events = append(events, e); return nil }}
		rawResult := "<tools-used-before-summary>Bash</tools-used-before-summary>\n  \n[Subagent hand-back] The text below is the final report of a subagent this session delegated to. The report follows:\n  I'm a subagent, and `date -u` printed: Wed Dec 16 02:13:14 UTC 2026.\n  Line two.\nagentId: a9a2e3eb862e76305 (use SendMessage with to: 'a9a2e3eb862e76305', summary: '<5-10 word recap>' to continue this agent)\n<usage>subagent_tokens: 10907\ntool_uses: 1\nduration_ms: 2183</usage>"
		stream := fmt.Sprintf(`
{"type":"system","subtype":"init","session_id":"root"}
{"type":"assistant","session_id":"root","parent_tool_use_id":null,"message":{"id":"m0","role":"assistant","content":[{"type":"tool_use","id":"sub-1","name":"Agent","input":{"description":"Prove subagent spawning","subagent_type":"general-purpose","prompt":"Run date"}}]}}
{"type":"user","session_id":"root","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"sub-1","content":[{"type":"text","text":%q}]}]}}
{"type":"result","subtype":"success","session_id":"root","result":"Done"}
`, rawResult)
		if err := s.consume(strings.NewReader(stream)); err != nil {
			t.Fatal(err)
		}
		var completed *harness.SubagentEvent
		for _, e := range events {
			if e.Type != "subagent_progress" {
				continue
			}
			var ev harness.SubagentEvent
			if err := json.Unmarshal(e.Data, &ev); err != nil {
				t.Fatal(err)
			}
			if ev.Action == harness.SubagentActionCompleted {
				completed = &ev
			}
		}
		if completed == nil {
			t.Fatal("missing completed subagent event")
		}
		want := "I'm a subagent, and `date -u` printed: Wed Dec 16 02:13:14 UTC 2026.\nLine two."
		if completed.Text != want {
			t.Fatalf("Text = %q, want %q", completed.Text, want)
		}
		if completed.ConversationID != "a9a2e3eb862e76305" {
			t.Fatalf("ConversationID = %q, want a9a2e3eb862e76305", completed.ConversationID)
		}
		if completed.DurationMS != 2183 {
			t.Fatalf("DurationMS = %d, want 2183", completed.DurationMS)
		}
	})

	t.Run("sendmessage continuation and task-notification", func(t *testing.T) {
		var events []harness.Event
		s := runState{emit: func(e harness.Event) error { events = append(events, e); return nil }}
		notif := "<task-notification>\n<task-id>a9a2e3eb862e76305</task-id>\n<tool-use-id>send-1</tool-use-id>\n<status>completed</status>\n<summary>Agent \"Prove subagent spawning\" finished</summary>\n<result>Repo summary report.</result>\n</task-notification>"
		stream := fmt.Sprintf(`
{"type":"system","subtype":"init","session_id":"root"}
{"type":"assistant","session_id":"root","parent_tool_use_id":null,"message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","id":"send-1","name":"SendMessage","input":{"to":"a9a2e3eb862e76305","summary":"Inspect repo","message":"Inspect this repo and explain what it does."}}]}}
{"type":"user","session_id":"root","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"send-1","content":"{\"success\":true}"}]}}
{"type":"assistant","session_id":"root","parent_tool_use_id":"sub-1","message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","id":"bash-1","name":"Bash","input":{"command":"ls"}}]}}
{"type":"user","session_id":"root","parent_tool_use_id":"sub-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"bash-1","content":"README.md"}]}}
{"type":"user","session_id":"root","parent_tool_use_id":null,"message":{"role":"user","content":%q}}
{"type":"result","subtype":"success","session_id":"root","result":"Done"}
`, notif)
		if err := s.consume(strings.NewReader(stream)); err != nil {
			t.Fatal(err)
		}
		var subs []harness.SubagentEvent
		for _, e := range events {
			if e.Type != "subagent_progress" {
				continue
			}
			var ev harness.SubagentEvent
			if err := json.Unmarshal(e.Data, &ev); err != nil {
				t.Fatal(err)
			}
			subs = append(subs, ev)
		}
		if len(subs) != 4 {
			t.Fatalf("subs len = %d (%+v), want 4", len(subs), subs)
		}
		if subs[0].Action != harness.SubagentActionStarted || subs[0].SubagentID != "sub-1" || subs[0].ConversationID != "a9a2e3eb862e76305" || subs[0].Prompt != "Inspect this repo and explain what it does." {
			t.Fatalf("started = %+v", subs[0])
		}
		if subs[3].Action != harness.SubagentActionCompleted || subs[3].Role != "Prove subagent spawning" || subs[3].Text != "Repo summary report." {
			t.Fatalf("completed = %+v", subs[3])
		}
	})

	t.Run("background agent async launch, array task-notification, closed grandchild safety, and needs_input", func(t *testing.T) {
		var events []harness.Event
		s := runState{emit: func(e harness.Event) error { events = append(events, e); return nil }}
		notif := "<task-notification>\n<task-id>bg-agent-1</task-id>\n<tool-use-id>bg-call-1</tool-use-id>\n<status>completed</status>\n<result>Async report ready.</result>\n</task-notification>"
		stream := fmt.Sprintf(`
{"type":"system","subtype":"init","session_id":"root"}
{"type":"assistant","session_id":"root","parent_tool_use_id":null,"message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","id":"bg-call-1","name":"Agent","input":{"description":"Async BG","prompt":"Run async","run_in_background":true}},{"type":"tool_use","id":"sync-1","name":"Agent","input":{"description":"Sync Agent","prompt":"Run sync"}}]}}
{"type":"user","session_id":"root","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"sync-1","content":"Sync done.\nagentId: sync-conv-1"}]}}
{"type":"user","session_id":"root","parent_tool_use_id":"parent-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"sync-1","content":"duplicate stale result"}]}}
{"type":"user","session_id":"root","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"bg-call-1","content":"Async agent launched.\nagentId: bg-agent-1"}]}}
{"type":"user","session_id":"root","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"text","text":%q}]}}
{"type":"assistant","session_id":"root","parent_tool_use_id":null,"message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","id":"send-same-turn","name":"SendMessage","input":{"to":"sync-conv-1","message":"Continue working"}}]}}
{"type":"result","subtype":"error_max_turns","session_id":"root","result":"Turn limit hit"}
`, notif)
		if err := s.consume(strings.NewReader(stream)); err != nil {
			t.Fatal(err)
		}
		var subs []harness.SubagentEvent
		for _, e := range events {
			if e.Type != "subagent_progress" {
				continue
			}
			var ev harness.SubagentEvent
			if err := json.Unmarshal(e.Data, &ev); err != nil {
				t.Fatal(err)
			}
			subs = append(subs, ev)
		}
		var sawBGCompleted, sawReopened bool
		for _, ev := range subs {
			if ev.Action == harness.SubagentActionTool && ev.Tool != nil && ev.Tool.ID == "sync-1" {
				t.Fatalf("closed subagent result leaked bogus child tool step: %+v", ev)
			}
			if ev.SubagentID == "bg-call-1" && ev.Action == harness.SubagentActionCompleted && ev.Text == "Async report ready." {
				sawBGCompleted = true
			}
			if ev.SubagentID == "sync-1" && ev.Action == harness.SubagentActionStarted && ev.Prompt == "Continue working" {
				sawReopened = true
			}
			if ev.SubagentID == "sync-1" && ev.Action == harness.SubagentActionCompleted && ev.Inferred {
				t.Fatalf("needs_input (error_max_turns) must not mark reopened subagent inferred completed: %+v", ev)
			}
		}
		if !sawBGCompleted || !sawReopened {
			t.Fatalf("missing expected events: bgCompleted=%v reopened=%v (subs=%+v)", sawBGCompleted, sawReopened, subs)
		}
	})

	t.Run("late task-notification for closed subagent does not hijack unrelated open subagent", func(t *testing.T) {
		var events []harness.Event
		s := runState{emit: func(e harness.Event) error { events = append(events, e); return nil }}
		lateNotif := "<task-notification>\n<task-id>closed-conv-1</task-id>\n<tool-use-id>closed-1</tool-use-id>\n<status>failed</status>\n<result>Late duplicate</result>\n</task-notification>"
		stream := fmt.Sprintf(`
{"type":"system","subtype":"init","session_id":"root"}
{"type":"assistant","session_id":"root","parent_tool_use_id":null,"message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","id":"closed-1","name":"Agent","input":{"description":"First"}},{"type":"tool_use","id":"open-2","name":"Agent","input":{"description":"Unrelated Open"}}]}}
{"type":"user","session_id":"root","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"closed-1","content":"Done.\nagentId: closed-conv-1"}]}}
{"type":"user","session_id":"root","parent_tool_use_id":null,"message":{"role":"user","content":%q}}
{"type":"result","subtype":"error_max_turns","session_id":"root","result":"Wait"}
`, lateNotif)
		if err := s.consume(strings.NewReader(stream)); err != nil {
			t.Fatal(err)
		}
		if s.subagents["open-2"] == nil || s.subagents["open-2"].closed {
			t.Fatalf("unrelated open-2 was wrongly closed by late notification: %+v", s.subagents["open-2"])
		}
		for _, e := range events {
			if e.Type == "subagent_progress" && strings.Contains(string(e.Data), `"subagentID":"open-2"`) && strings.Contains(string(e.Data), `"failed"`) {
				t.Fatalf("unrelated open-2 received hijacked failure event: %s", e.Data)
			}
		}
	})

	t.Run("unmatched task-notification with explicit tool-use-id does not hijack open subagent", func(t *testing.T) {
		var events []harness.Event
		s := runState{emit: func(e harness.Event) error { events = append(events, e); return nil }}
		bashNotif := "<task-notification>\n<task-id>bash-bg-1</task-id>\n<tool-use-id>bash-tool-99</tool-use-id>\n<status>completed</status>\n<result>sleep done</result>\n</task-notification>"
		stream := fmt.Sprintf(`
{"type":"system","subtype":"init","session_id":"root"}
{"type":"assistant","session_id":"root","parent_tool_use_id":null,"message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","id":"open-sub-1","name":"Agent","input":{"description":"Real Agent","run_in_background":true}},{"type":"tool_use","id":"bash-tool-99","name":"Bash","input":{"command":"sleep 1","run_in_background":true}}]}}
{"type":"user","session_id":"root","parent_tool_use_id":null,"message":{"role":"user","content":%q}}
{"type":"result","subtype":"error_max_turns","session_id":"root","result":"Wait"}
`, bashNotif)
		if err := s.consume(strings.NewReader(stream)); err != nil {
			t.Fatal(err)
		}
		if s.subagents["open-sub-1"] == nil || s.subagents["open-sub-1"].closed || s.subagents["open-sub-1"].conversationID != "" {
			t.Fatalf("open-sub-1 was hijacked by bash task-notification: %+v", s.subagents["open-sub-1"])
		}
		for _, e := range events {
			if e.Type == "subagent_progress" && strings.Contains(string(e.Data), `"action":"completed"`) {
				t.Fatalf("unexpected completed event: %s", e.Data)
			}
		}
	})
}
