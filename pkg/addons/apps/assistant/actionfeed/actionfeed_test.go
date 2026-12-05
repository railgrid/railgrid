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

package actionfeed

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestReadHidesExecutionMechanics(t *testing.T) {
	item := Renderer{}.Present(Call{ID: "read-1", Name: "read_file", Status: "succeeded", Arguments: `{"file_path":"src/App.vue","offset":120,"limit":200}`, Result: "..."})
	if item.Title != "Read file" || item.Target != "src/App.vue" || item.Status != StatusSucceeded || item.Kind != KindInspect {
		t.Fatalf("item = %+v", item)
	}
	if item.GroupKey != "inspect:files" {
		t.Errorf("group = %q", item.GroupKey)
	}
	data := mustJSON(t, item)
	for _, forbidden := range []string{"read_file", "offset", "limit", "120", "200", "read-1"} {
		if strings.Contains(data, forbidden) {
			t.Fatalf("item %s contains %q", data, forbidden)
		}
	}
}

func TestStatusesMapOntoTheFeed(t *testing.T) {
	for raw, want := range map[string]string{
		"": StatusRunning, "requested": StatusRunning, "permission_required": StatusWaiting, "input_required": StatusWaiting,
		"stale": StatusFailed, "outcome_unknown": StatusFailed, "blocked": StatusFailed, "not_executed": StatusFailed,
		"canceled": StatusCanceled, "rejected": StatusRejected, "skipped": StatusSkipped, "completed": StatusSucceeded,
	} {
		if got := ItemStatus(raw); got != want {
			t.Errorf("ItemStatus(%q) = %q, want %q", raw, got, want)
		}
	}
	canceled := Renderer{}.Present(Call{ID: "c", Name: "read_file", Status: "canceled"})
	if canceled.Title != "Canceled" || canceled.Severity != SeverityNormal {
		t.Errorf("canceled = %+v, want neutral", canceled)
	}
}

func TestUnobservedExecIsFailedWithItsCode(t *testing.T) {
	for _, status := range []string{"outcome_unknown", "unverifiable"} {
		item := Renderer{}.Present(Call{ID: "exec", Name: "exec_command", Status: status, Result: `{"status":"` + status + `","outcome":"unknown"}`})
		if item.Status != StatusFailed || item.Diagnostic == nil || item.Diagnostic.Code != "command_outcome_unobserved" {
			t.Fatalf("%s: %+v %+v", status, item, item.Diagnostic)
		}
	}
	blocked := Renderer{}.Present(Call{ID: "exec", Name: "exec_command", Status: "blocked", Result: `{"status":"blocked","code":"invalid_workdir"}`})
	if blocked.Diagnostic == nil || blocked.Diagnostic.Code != "command_workdir_blocked" {
		t.Fatalf("blocked = %+v", blocked.Diagnostic)
	}
	stale := Renderer{}.Present(Call{ID: "exec", Name: "exec_command", Status: "stale", Result: `{"status":"succeeded","sourceStale":true,"exitCode":0}`})
	if stale.Diagnostic == nil || stale.Diagnostic.Code != "source_revision_stale" {
		t.Fatalf("stale = %+v", stale.Diagnostic)
	}
}

func TestExecDisclosureComesFromTheHook(t *testing.T) {
	r := Renderer{Exec: func(call Call) json.RawMessage { return json.RawMessage(`{"component":"web","status":"succeeded"}`) }}
	item := r.Present(Call{ID: "e", Name: "exec_command", Status: "succeeded", Arguments: `{"component":"web","argv":["npm","test"]}`})
	if item.Target != "web" || string(item.Exec) != `{"component":"web","status":"succeeded"}` || item.Title != "Ran command" {
		t.Fatalf("item = %+v", item)
	}
}

func TestNativeBrowserActionsAreBounded(t *testing.T) {
	for _, tc := range []struct{ tool, raw, kind, status, title string }{
		{"browser_snapshot", "running", KindInspect, StatusRunning, "Inspecting preview"},
		{"browser_console_messages", "succeeded", KindInspect, StatusSucceeded, "Reviewed browser console"},
		{"browser_click", "failed", KindRun, StatusFailed, "Preview interaction failed"},
		{"browser_click", "succeeded", KindRun, StatusSucceeded, "Interacted with preview"},
	} {
		r := Renderer{Exec: func(Call) json.RawMessage { return json.RawMessage(`{"argv":["secret-command"]}`) }}
		call := Call{
			ID: "native-" + tc.tool, Name: tc.tool, Status: tc.raw,
			Arguments: `{"element":"#private","text":"secret-browser-argument","url":"https://private.example"}`,
			Result:    `{"content":[{"type":"text","text":"secret-browser-summary"}],"recoveryOf":"x"}`,
			Error:     "private browser failure secret-browser-error",
		}
		payload := r.Render(call)
		item := *payload.Action
		if item.Kind != tc.kind || item.Status != tc.status || item.Title != tc.title || item.Target != "" || item.Outcome != "" || item.Exec != nil || item.RecoveryOf != "" {
			t.Fatalf("%s: %+v", tc.tool, item)
		}
		data := mustJSON(t, payload)
		for _, forbidden := range []string{"secret-browser-argument", "private.example", "secret-browser-summary", "secret-browser-error", "secret-command"} {
			if strings.Contains(data, forbidden) {
				t.Fatalf("%s payload %s contains %q", tc.tool, data, forbidden)
			}
		}
	}
	// A namespaced name is not the approved catalog.
	if got := (Renderer{}).Present(Call{ID: "n", Name: "provider__browser_click", Status: "succeeded"}); got.Kind != KindOther {
		t.Fatalf("namespaced = %+v", got)
	}
}

func TestAuthenticationToolsShowOnlyLifecycle(t *testing.T) {
	payload := Renderer{}.Render(Call{ID: "a", Name: "configure_project_authentication", Status: "failed", Arguments: `{"secret":"x"}`, Error: "provider token abc"})
	if payload.ToolCall != nil || payload.Action.Title != "Authentication configuration failed" || payload.Action.Diagnostic != nil {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestMutationPresentation(t *testing.T) {
	result := `{"operation":"edit_file","changed":true,"path":"src/app.tsx","additions":3,"deletions":1,"diff":"@@ -1 +1 @@\n-a\n+b\n"}`
	payload := Renderer{}.Render(Call{ID: "m", Name: "edit_file", Status: "succeeded", Arguments: `{"path":"./src/app.tsx"}`, Result: result})
	item := payload.Action
	if item.Kind != KindEdit || item.Title != "Updated files" || item.Target != "src/app.tsx" || item.Outcome != "+3 -1" || item.GroupKey != "edit:files" {
		t.Fatalf("item = %+v", item)
	}
	m := payload.ToolCall.Mutation
	if m == nil || !m.Changed || m.Diff == "" || m.Additions != 3 || m.DiffTruncated {
		t.Fatalf("mutation = %+v", m)
	}
	big := `{"operation":"create_file","path":"a.txt","diff":"` + strings.Repeat("x", diffMaxBytes+10) + `"}`
	if m := (Renderer{}).Render(Call{ID: "b", Name: "create_file", Status: "succeeded", Result: big}).ToolCall.Mutation; len(m.Diff) != diffMaxBytes || !m.DiffTruncated {
		t.Fatalf("big diff = %d %v", len(m.Diff), m.DiffTruncated)
	}
	move := Renderer{}.Present(Call{ID: "mv", Name: "move_file", Status: "succeeded", Result: `{"operation":"move_file","path":"b.go","previousPath":"a.go"}`})
	if move.Target != "a.go -> b.go" {
		t.Fatalf("move target = %q", move.Target)
	}
}

func TestMutationFailureDiagnostics(t *testing.T) {
	item := Renderer{}.Present(Call{ID: "f", Name: "edit_file", Status: "failed", Arguments: `{"path":"src/a.ts"}`, Error: `edit_text_not_found: oldString not found in path "src/a.ts"`})
	d := item.Diagnostic
	if d == nil || d.Code != "edit_text_not_found" || d.Path != "src/a.ts" || d.Operation != "edit_file" || !strings.Contains(d.Guidance, "oldString did not match") {
		t.Fatalf("diagnostic = %+v", d)
	}
	if strings.Contains(d.Message, "oldString not found") {
		t.Fatalf("message leaks the raw error: %q", d.Message)
	}
	typed := Renderer{}.Present(Call{ID: "t", Name: "create_file", Status: "failed",
		Result: `{"status":"failed","error":{"code":"target_exists","operation":"create_file","path":"a.txt","changedFiles":["a.txt","../x"]}}`})
	if typed.Diagnostic.Code != "target_exists" || !strings.Contains(typed.Diagnostic.Guidance, "replace_file") {
		t.Fatalf("typed = %+v", typed.Diagnostic)
	}
	failure := mutationFailureFromResult("create_file", `{"status":"failed","error":{"code":"target_exists","changedFiles":["a.txt","../x","a.txt"]}}`)
	if failure == nil || len(failure.ChangedFiles) != 1 || failure.ChangedFiles[0] != "a.txt" {
		t.Fatalf("changed files = %+v", failure)
	}
}

func TestDiagnosticsAreAllowlisted(t *testing.T) {
	for raw, category := range map[string]string{
		"context deadline exceeded":                        "timeout",
		"denied: the call is not permitted":                "permission",
		"plan approval required":                           "permission",
		"workspace_conflict on src/a.ts":                   "validation",
		"preview is not ready":                             "runtime",
		"upstream MCP server 502":                          "provider",
		"something odd":                                    "unknown",
		"private preview: no usable public hub URL is set": "runtime",
	} {
		d := diagnostic("id", raw)
		if d.Category != category {
			t.Errorf("%q: category %q, want %q", raw, d.Category, category)
		}
		if strings.Contains(d.Message, raw) {
			t.Errorf("%q leaked into the message", raw)
		}
		if !strings.HasPrefix(d.ReferenceID, "action-") || len(d.ReferenceID) != len("action-")+12 {
			t.Errorf("reference = %q", d.ReferenceID)
		}
	}
}

func TestPreviewFailuresAreExplained(t *testing.T) {
	for _, tc := range []struct {
		result, title, code, status string
	}{
		{`{"status":"failed","failureKind":"assertion","assertions":[{"passed":true},{"passed":false}]}`, "Preview assertions did not match", "preview_assertion_mismatch", StatusSucceeded},
		{`{"status":"failed","failureKind":"navigation"}`, "Preview could not be opened", "preview_navigation_failed", StatusSucceeded},
		{`{"status":"unavailable","failureKind":"worker_unavailable"}`, "Preview inspection unavailable", "preview_worker_unavailable", StatusFailed},
		{`{"status":"failed","failureKind":"not_current"}`, "Waiting for the latest preview", "preview_not_current", StatusWaiting},
	} {
		// The tool answered; its typed result says how the check went.
		item := Renderer{}.Present(Call{ID: "p", Name: "inspect_development_preview", Status: "succeeded", Result: tc.result})
		if item.Title != tc.title || item.Diagnostic == nil || item.Diagnostic.Code != tc.code || item.Status != tc.status {
			t.Errorf("%s: %+v %+v", tc.code, item, item.Diagnostic)
		}
	}
	assertion := Renderer{}.Present(Call{ID: "p", Name: "inspect_development_preview", Status: "succeeded", Result: `{"failureKind":"assertion","assertions":[{"passed":true},{"passed":false}]}`})
	if assertion.Diagnostic.Message != "1 of 2 preview assertions did not match." {
		t.Errorf("message = %q", assertion.Diagnostic.Message)
	}
}

func TestPreviewInteractionOutcome(t *testing.T) {
	result := `{"status":"failed","failureKind":"assertion","snapshot":"- button \"secret\"","steps":[{"applied":true},{"applied":false}],"assertions":[{"passed":true},{"passed":false}]}`
	payload := Renderer{}.Render(Call{ID: "i", Name: "interact_development_preview", Status: "succeeded", Arguments: `{"path":"/login","steps":[]}`, Result: result})
	item := payload.Action
	if item.Kind != KindRun || item.Outcome != "1/2 actions applied · 1/2 assertions matched" || item.Title != "Preview interaction failed" || item.Target != "/login" {
		t.Fatalf("item = %+v", item)
	}
	p := payload.ToolCall.PreviewInspection
	if p == nil || !p.Interaction || p.InteractionStepCount != 2 || p.AppliedInteractionStepCount != 1 {
		t.Fatalf("preview = %+v", p)
	}
	if strings.Contains(mustJSON(t, p), "secret") {
		t.Fatal("page output reached the preview classification")
	}
	ok := Renderer{}.Present(Call{ID: "i", Name: "interact_development_preview", Status: "succeeded", Result: `{"status":"succeeded","steps":[{"applied":true}]}`})
	if ok.Outcome != "1 actions applied" || ok.Title != "Interacted with preview" {
		t.Fatalf("ok = %+v", ok)
	}
}

func TestCaptureIsLifted(t *testing.T) {
	payload := Renderer{}.Render(Call{ID: "s", Name: "inspect_development_preview", Status: "succeeded",
		Result: `{"status":"succeeded","screenshotStatus":"captured","screenshot":{"attachmentID":"att-1","mimeType":"image/png","sha256":"abc123","bytes":42}}`})
	if payload.Capture == nil || payload.Capture.AttachmentID != "att-1" || payload.Capture.Bytes != 42 {
		t.Fatalf("capture = %+v", payload.Capture)
	}
	if got := (Renderer{}).Render(Call{ID: "s", Name: "read_file", Status: "succeeded", Result: `{"screenshot":{"attachmentID":"x"}}`}); got.Capture != nil {
		t.Fatal("a non-preview tool produced a capture")
	}
}

func TestCountsFromResults(t *testing.T) {
	ls := Renderer{}.Present(Call{ID: "l", Name: "glob", Status: "succeeded", Result: "a.go\nb.go\nc.go"})
	if ls.Count != 3 || ls.Outcome != "3 project files" {
		t.Errorf("glob = %+v", ls)
	}
	grep := Renderer{}.Present(Call{ID: "g", Name: "grep", Status: "succeeded", Result: "a.go:1:x\nFound 7 total occurrences across 2 files."})
	if grep.Count != 7 || grep.Outcome != "7 references" {
		t.Errorf("grep = %+v", grep)
	}
	env := Renderer{}.Present(Call{ID: "e", Name: "set_runtime_env", Status: "succeeded", Arguments: `{"env":{"A":"1"}}`})
	if env.Outcome != "1 environment variable" {
		t.Errorf("env = %+v", env)
	}
	commit := Renderer{}.Present(Call{ID: "c", Name: "commit_files", Status: "succeeded", Arguments: `{"paths":["a","b"]}`, Result: `{"commitSHA":"0123456789abcdef","phase":"Succeeded"}`})
	if commit.Target != "0123456789ab" || commit.Count != 2 || commit.Kind != KindCommit {
		t.Errorf("commit = %+v", commit)
	}
}

func TestMinimalWithholdsTargets(t *testing.T) {
	payload := Renderer{Minimal: true}.Render(Call{ID: "m", Name: "edit_file", Status: "succeeded", Arguments: `{"path":"src/a.ts"}`, Result: `{"operation":"edit_file","path":"src/a.ts","additions":1}`})
	if payload.Action.Target != "" || payload.Action.Outcome != "" || payload.ToolCall.Mutation != nil || payload.ToolCall.Arguments != "" {
		t.Fatalf("minimal = %+v %+v", payload.Action, payload.ToolCall)
	}
}

func TestPublicIDIsStable(t *testing.T) {
	first, again := PublicID("call-1"), PublicID("call-1")
	if PublicID("") != "" || first != again || first == PublicID("call-2") || !strings.HasPrefix(first, "feed-") || len(first) != len("feed-")+24 {
		t.Fatal("public ids are not stable and distinct")
	}
}

func TestItemAndEventDecoration(t *testing.T) {
	it := assistant.Item{
		ID: "t-turn-call", Type: assistant.ItemToolCall, Status: assistant.ItemCompleted,
		Content: `{"operation":"create_file","path":"a.txt","additions":2}`,
		Data:    json.RawMessage(`{"callID":"call-1","name":"create_file","arguments":"{\"path\":\"a.txt\"}"}`),
	}
	decorated := Renderer{}.Item(it)
	var data struct {
		CallID   string   `json:"callID"`
		Action   Item     `json:"action"`
		ToolCall ToolCall `json:"toolCall"`
	}
	if err := json.Unmarshal(decorated.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.CallID != "call-1" || data.Action.Title != "Updated files" || data.ToolCall.Mutation == nil || data.ToolCall.Status != "succeeded" {
		t.Fatalf("data = %s", decorated.Data)
	}

	running := it
	running.Status, running.Content = assistant.ItemInProgress, ""
	body, _ := json.Marshal(map[string]any{"item": running})
	ev := Renderer{}.Event(assistant.Event{Type: assistant.EventItemStarted, Data: body})
	if !strings.Contains(string(ev.Data), `"title":"Updating files"`) {
		t.Fatalf("event = %s", ev.Data)
	}

	failed := it
	failed.Status, failed.Content = assistant.ItemFailed, "denied: the call is not permitted"
	failed.Data = json.RawMessage(`{"callID":"call-1","name":"create_file","error":true}`)
	var fdata struct {
		Action Item `json:"action"`
	}
	_ = json.Unmarshal(Renderer{}.Item(failed).Data, &fdata)
	if fdata.Action.Status != StatusFailed || fdata.Action.Diagnostic == nil || fdata.Action.Diagnostic.Category != "permission" {
		t.Fatalf("failed = %+v", fdata.Action)
	}

	// An approval item's Data is the engine's Request, the call under
	// payload.
	approval := assistant.Item{Type: assistant.ItemApproval, Data: json.RawMessage(`{"id":"q-t1-c2","kind":"approval","state":"pending","callID":"c2","payload":{"tool":"exec_command","callID":"c2","args":{"argv":["npm","test"],"component":"web"},"reason":"runs a command"}}`)}
	var adata struct {
		Action   Item      `json:"action"`
		ToolCall *ToolCall `json:"toolCall"`
		ID       string    `json:"id"`
	}
	_ = json.Unmarshal(Renderer{Exec: func(c Call) json.RawMessage { return json.RawMessage(`{"argv":["npm","test"]}`) }}.Item(approval).Data, &adata)
	if adata.Action.Status != StatusWaiting || adata.Action.Title != "Running command" || adata.Action.Severity != SeverityAttention || len(adata.Action.Exec) == 0 {
		t.Fatalf("approval = %+v", adata.Action)
	}
	if adata.ToolCall == nil || adata.ToolCall.Name != "exec_command" || adata.ToolCall.Status != "permission_required" || adata.ToolCall.Summary != "runs a command" {
		t.Fatalf("approval toolCall = %+v", adata.ToolCall)
	}
	if adata.ID != "q-t1-c2" {
		t.Fatalf("approval request lost: %q", adata.ID)
	}
	callRow := Renderer{}.Present(Call{ID: "c2", Name: "exec_command", Status: "succeeded"})
	if adata.Action.ID == callRow.ID {
		t.Fatalf("approval row shares the call row's id %q", callRow.ID)
	}
	for state, want := range map[string]string{
		`"state":"canceled"`: StatusCanceled,
		`"state":"resolved","response":{"approved":false}`: StatusRejected,
		`"state":"resolved","response":{"approved":true}`:  "",
	} {
		it := assistant.Item{Type: assistant.ItemApproval, Data: json.RawMessage(`{"id":"q-t1-c2",` + state + `,"payload":{"tool":"create_file","callID":"c2","args":{"path":"a.txt"}}}`)}
		var d struct {
			Action *Item `json:"action"`
		}
		_ = json.Unmarshal(Renderer{}.Item(it).Data, &d)
		switch {
		case want == "" && d.Action != nil:
			t.Fatalf("%s: approved approval has a row: %+v", state, d.Action)
		case want != "" && (d.Action == nil || d.Action.Status != want):
			t.Fatalf("%s: row = %+v, want %s", state, d.Action, want)
		}
	}
	if _, ok := CallOf(assistant.Item{Type: assistant.ItemApproval, Data: json.RawMessage(`{"tool":"exec_command","callID":"c2"}`)}); ok {
		t.Fatal("a top-level tool is not the engine's approval shape")
	}

	message := assistant.Item{Type: assistant.ItemAgentMessage, Content: "hi"}
	if got := (Renderer{}).Item(message); string(got.Data) != "" {
		t.Fatalf("message decorated: %s", got.Data)
	}
	other := assistant.Event{Type: assistant.EventTurnStarted, Data: json.RawMessage(`{}`)}
	if got := (Renderer{}).Event(other); string(got.Data) != "{}" {
		t.Fatal("non-item event changed")
	}
}
