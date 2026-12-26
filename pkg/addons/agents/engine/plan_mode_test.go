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
	"sync/atomic"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func TestSessionMode(t *testing.T) {
	if got := sessionMode(nil); got != "" {
		t.Fatalf("nil settings mode = %q, want empty", got)
	}
	if got := sessionMode(json.RawMessage(`{"mode":"plan"}`)); got != SessionModePlan {
		t.Fatalf("plan settings mode = %q, want %q", got, SessionModePlan)
	}
	if got := sessionMode(json.RawMessage(`{"mode":"default"}`)); got != "" {
		t.Fatalf("default settings mode = %q, want empty", got)
	}
}

func TestPlanModeApprover(t *testing.T) {
	var exited atomic.Bool
	approver := PlanModeApprover(Approver("ask", nil), &exited)
	cases := []struct {
		name string
		want tools.Verdict
	}{
		{tools.AskUserName, tools.Allow},
		{PresentPlanToolName, tools.Allow},
		{ExitPlanModeToolName, tools.Allow},
		{"web_search", tools.Allow},
		{"web_fetch", tools.Allow},
		{"platform__list_apps", tools.Allow},
		{"platform__get_app", tools.Allow},
		{"github__search_issues", tools.Allow},
		{"platform__delete_app", tools.Ask},
		{"github__create_pull_request", tools.Ask},
		{"bash", tools.Ask},
	}
	for _, tc := range cases {
		verdict, _ := approver.Approve(context.Background(), tools.Call{Name: tc.name}, tools.Tool{Name: tc.name})
		if verdict != tc.want {
			t.Errorf("PlanModeApprover(%q) = %v, want %v", tc.name, verdict, tc.want)
		}
	}

	// Once exit_plan_mode flips planExited, mutating tools unlock immediately.
	exited.Store(true)
	if verdict, _ := approver.Approve(context.Background(), tools.Call{Name: "bash"}, tools.Tool{Name: "bash"}); verdict != tools.Allow {
		t.Fatalf("PlanModeApprover(bash) after exit = %v, want Allow", verdict)
	}
}

func TestPlanModeTools(t *testing.T) {
	var a Adapter
	var exited atomic.Bool
	src := a.planModeTools(assistantengine.TurnContext{}, &exited)
	set, err := src.Open(context.Background(), tools.TurnInfo{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(set.Tools) != 2 {
		t.Fatalf("got %d tools, want 2", len(set.Tools))
	}

	byName := map[string]tools.Tool{}
	for _, tool := range set.Tools {
		byName[tool.Name] = tool
	}

	raw, err := byName[PresentPlanToolName].Exec(context.Background(), json.RawMessage(`{"summary":"  Add /healthz endpoint and tests.  ","steps":["Add handler","Add tests"]}`))
	if err != nil {
		t.Fatalf("present_plan: %v", err)
	}
	var got struct {
		Type    string   `json:"type"`
		Title   string   `json:"title"`
		Summary string   `json:"summary"`
		Steps   []string `json:"steps"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("unmarshal present_plan result: %v", err)
	}
	if got.Type != "railgrid.plan_review" || got.Title != "Implementation Plan" || len(got.Steps) != 2 {
		t.Fatalf("unexpected present_plan payload: %+v", got)
	}

	if _, err := byName[ExitPlanModeToolName].Exec(context.Background(), json.RawMessage(`{}`)); err != nil {
		t.Fatalf("exit_plan_mode: %v", err)
	}
	if !exited.Load() {
		t.Fatal("expected exit_plan_mode to set planExited = true")
	}

	// Markdown stripping on title/summary/steps.
	mdRaw, err := byName[PresentPlanToolName].Exec(context.Background(), json.RawMessage(`{"title":"## **Plan** `+"`v1`"+`","summary":"Update [api](https://x) with **auth**.","steps":["1. Edit `+"`a.go`"+`"]}`))
	if err != nil {
		t.Fatalf("present_plan markdown: %v", err)
	}
	if err := json.Unmarshal([]byte(mdRaw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Title != "Plan v1" || got.Summary != "Update api with auth." || got.Steps[0] != "Edit a.go" {
		t.Fatalf("markdown not stripped: %+v", got)
	}

	// Preserve snake_case and backticked __dunder__ identifiers while stripping real emphasis.
	idRaw, err := byName[PresentPlanToolName].Exec(context.Background(), json.RawMessage(`{"title":"Update exit_plan_mode","summary":"Keep foo_bar_baz, platform__present_plan, `+"`__init__`"+`, and `+"`plan_mode.go`"+` intact; strip _italic_, __bold__, and ***nested***."}`))
	if err != nil {
		t.Fatalf("present_plan identifiers: %v", err)
	}
	if err := json.Unmarshal([]byte(idRaw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Title != "Update exit_plan_mode" || got.Summary != "Keep foo_bar_baz, platform__present_plan, __init__, and plan_mode.go intact; strip italic, bold, and nested." {
		t.Fatalf("unexpected identifier handling: %+v", got)
	}
}

func TestPlanModeApproverRecheck(t *testing.T) {
	var exited atomic.Bool
	calls := 0
	approver := PlanModeApprover(Approver("ask", nil), &exited, func(context.Context) (bool, error) {
		calls++
		return false, nil
	})
	verdict, _ := approver.Approve(context.Background(), tools.Call{Name: "bash"}, tools.Tool{Name: "bash"})
	if verdict != tools.Allow || !exited.Load() || calls != 1 {
		t.Fatalf("expected recheck to unlock bash once: verdict=%v exited=%v calls=%d", verdict, exited.Load(), calls)
	}
	// Subsequent call skips recheck because planExited is now true.
	verdict, _ = approver.Approve(context.Background(), tools.Call{Name: "bash"}, tools.Tool{Name: "bash"})
	if verdict != tools.Allow || calls != 1 {
		t.Fatalf("expected cached exited state to skip recheck: verdict=%v calls=%d", verdict, calls)
	}
}

func TestPlanModeReadOnlyToolEffect(t *testing.T) {
	if isPlanModeReadOnlyTool(tools.Tool{Name: "get_and_delete"}) {
		t.Error("expected get_and_delete to be non-read-only")
	}
	if isPlanModeReadOnlyTool(tools.Tool{Name: "list_items", Effect: "write"}) {
		t.Error("expected ToolWrite to override list_ prefix")
	}
	if !isPlanModeReadOnlyTool(tools.Tool{Name: "custom_lookup", Effect: "read"}) {
		t.Error("expected ToolRead to be allowed")
	}
}

func TestClearSessionPlanModeCanceledContext(t *testing.T) {
	a := Adapter{engine: &assistantengine.Engine{}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.clearSessionPlanMode(ctx, assistant.Scope{}, "ses-1"); err == nil {
		t.Fatal("expected error on canceled context")
	}
}

func TestSessionConfigOptions(t *testing.T) {
	if got := sessionConfigOptions(nil); got != nil {
		t.Fatalf("nil settings = %v, want nil", got)
	}
	got := sessionConfigOptions(json.RawMessage(`{"mode":"plan","configOptions":{"mode":"plan","collaboration_mode":"plan","model":"ignored","effort":"high","empty":"  "}}`))
	if len(got) != 2 || got["mode"] != "plan" || got["collaboration_mode"] != "plan" {
		t.Fatalf("unexpected sessionConfigOptions: %+v", got)
	}
	// Legacy settings.mode="plan" without configOptions is preserved.
	legacy := sessionConfigOptions(json.RawMessage(`{"mode":"plan"}`))
	if len(legacy) != 1 || legacy["mode"] != "plan" {
		t.Fatalf("legacy plan settings = %+v, want map[mode:plan]", legacy)
	}
	// Explicit configOptions.mode takes precedence over legacy settings.mode.
	explicit := sessionConfigOptions(json.RawMessage(`{"mode":"plan","configOptions":{"mode":"default"}}`))
	if len(explicit) != 1 || explicit["mode"] != "default" {
		t.Fatalf("explicit configOptions should override legacy mode, got %+v", explicit)
	}
	// Autonomy clamping drops accept-edits / bypass under default (AutonomySuggest).
	suggestClamped := clampConfigOptionsForPermissionMode(map[string]string{
		"mode":               "accept-edits",
		"collaboration_mode": "plan",
		"other":              "bypassPermissions",
	}, harnessPermissionMode("suggest"))
	if len(suggestClamped) != 1 || suggestClamped["collaboration_mode"] != "plan" {
		t.Fatalf("suggestClamped = %+v, want map[collaboration_mode:plan]", suggestClamped)
	}
	// AutonomyAsk (acceptEdits) preserves accept-edits but drops bypassPermissions.
	askClamped := clampConfigOptionsForPermissionMode(map[string]string{
		"mode":  "accept-edits",
		"other": "bypassPermissions",
	}, harnessPermissionMode("ask"))
	if len(askClamped) != 1 || askClamped["mode"] != "accept-edits" {
		t.Fatalf("askClamped = %+v, want map[mode:accept-edits]", askClamped)
	}
}
