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

package acp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestPlanOperationsUpdateAndRemoved(t *testing.T) {
	var events []harness.Event
	state := &RunState{
		ShortName: "codex",
		SessionID: "ses-1",
		AttemptID: "att-1",
		Emit: func(ev harness.Event) error {
			events = append(events, ev)
			return nil
		},
	}

	// Markdown plan_update
	if err := state.handlePlanOperationUpdate(json.RawMessage(`{
		"planId": "impl-1",
		"title": "Refactor plan mode",
		"type": "markdown",
		"content": "# Plan\n\nStep 1",
		"path": "/repo/plan.md"
	}`)); err != nil {
		t.Fatalf("markdown plan_update: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	var gotMD map[string]any
	if err := json.Unmarshal(events[0].Data, &gotMD); err != nil {
		t.Fatalf("unmarshal markdown event: %v", err)
	}
	if gotMD["type"] != "railgrid.plan" || gotMD["planType"] != "markdown" || gotMD["planId"] != "impl-1" || gotMD["title"] != "Refactor plan mode" || gotMD["path"] != "/repo/plan.md" {
		t.Fatalf("unexpected markdown plan event: %+v", gotMD)
	}

	// Oversized markdown plan stays valid JSON within MaxEventData
	big := strings.Repeat("x", MaxEventData+4096)
	rawBig, _ := json.Marshal(map[string]any{"planId": "big", "type": "markdown", "content": big})
	if err := state.handlePlanOperationUpdate(rawBig); err != nil {
		t.Fatalf("oversized markdown plan_update: %v", err)
	}
	if len(events[1].Data) > MaxEventData {
		t.Fatalf("oversized plan event len = %d > MaxEventData %d", len(events[1].Data), MaxEventData)
	}
	var parsedBig map[string]any
	if err := json.Unmarshal(events[1].Data, &parsedBig); err != nil || parsedBig["planType"] != "markdown" {
		t.Fatalf("oversized plan event was corrupted: err=%v data=%s", err, string(events[1].Data[:min(120, len(events[1].Data))]))
	}

	// Items plan_update
	if err := state.handlePlanOperationUpdate(json.RawMessage(`{
		"planId": "todo-1",
		"type": "items",
		"entries": [{"content":"Write tests","status":"in_progress","priority":"high"}]
	}`)); err != nil {
		t.Fatalf("items plan_update: %v", err)
	}
	// Should emit railgrid.plan plus implicit focus fallback.
	var gotItems map[string]any
	if err := json.Unmarshal(events[2].Data, &gotItems); err != nil {
		t.Fatalf("unmarshal items event: %v", err)
	}
	if gotItems["type"] != "railgrid.plan" || gotItems["planType"] != "items" || gotItems["planId"] != "todo-1" {
		t.Fatalf("unexpected items plan event: %+v", gotItems)
	}

	// plan_removed
	if err := state.handlePlanRemoved(json.RawMessage(`{"planId":"impl-1"}`)); err != nil {
		t.Fatalf("plan_removed: %v", err)
	}
	var gotRemoved map[string]any
	if err := json.Unmarshal(events[len(events)-1].Data, &gotRemoved); err != nil {
		t.Fatalf("unmarshal removed event: %v", err)
	}
	if gotRemoved["type"] != "railgrid.plan_removed" || gotRemoved["planId"] != "impl-1" {
		t.Fatalf("unexpected plan_removed event: %+v", gotRemoved)
	}
}

func TestConfigOptionsCeilingAndInPrompt(t *testing.T) {
	opts := []ConfigOption{
		{ID: "model", Category: "model", CurrentValue: "m1", Options: []ConfigOptionEntry{{Value: "m1", Name: "M1"}}},
		{
			ID:           "mode",
			Category:     "mode",
			CurrentValue: "bypassPermissions",
			Options: []ConfigOptionEntry{
				{Value: "default", Name: "Default"},
				{Value: "plan", Name: "Plan"},
				{Value: "bypassPermissions", Name: "Bypass permissions"},
				{Value: "agent-full-access", Name: "Full access"},
			},
		},
	}

	filtered := FilterConfigOptions(opts, harness.PermissionModeAcceptEdits)
	modeOpt, _ := FindConfigOption(filtered, "mode", "mode")
	if len(modeOpt.Options) != 2 || modeOpt.CurrentValue != "" {
		t.Fatalf("expected bypass options filtered and currentValue cleared, got %+v", modeOpt)
	}
	if nonModel := NonModelConfigOptions(filtered); len(nonModel) != 1 || nonModel[0].ID != "mode" {
		t.Fatalf("unexpected NonModelConfigOptions: %+v", nonModel)
	}
	if err := ValidateConfigOptionValue(opts, "mode", "bypassPermissions", harness.PermissionModeAcceptEdits); !errors.Is(err, harness.ErrPermissionCeilingExceeded) {
		t.Fatalf("expected ErrPermissionCeilingExceeded, got %v", err)
	}
	if err := ValidateConfigOptionValue(opts, "mode", "plan", harness.PermissionModeAcceptEdits); err != nil {
		t.Fatalf("expected plan allowed under acceptEdits ceiling, got %v", err)
	}

	var emitted []harness.Event
	state := &RunState{
		SessionID:         "ses-1",
		AttemptID:         "att-1",
		PermissionCeiling: harness.PermissionModeAcceptEdits,
		PromptActive:      true,
		Emit: func(ev harness.Event) error {
			emitted = append(emitted, ev)
			return nil
		},
	}
	if err := state.EmitConfigOptions(opts); err != nil {
		t.Fatalf("EmitConfigOptions: %v", err)
	}
	var payload struct {
		Type     string         `json:"type"`
		InPrompt bool           `json:"inPrompt"`
		Options  []ConfigOption `json:"options"`
	}
	if err := json.Unmarshal(emitted[0].Data, &payload); err != nil {
		t.Fatalf("unmarshal config_options: %v", err)
	}
	if payload.Type != "railgrid.config_options" || !payload.InPrompt {
		t.Fatalf("expected inPrompt=true railgrid.config_options, got %+v", payload)
	}
	emittedMode, _ := FindConfigOption(payload.Options, "mode", "mode")
	if len(emittedMode.Options) != 2 {
		t.Fatalf("expected bypass options filtered in emitted event, got %+v", emittedMode)
	}
}

func TestStableClarificationIDDistinctAcrossRounds(t *testing.T) {
	q1 := harness.Question{ID: "q1", Prompt: "Pick option", Options: []harness.QuestionOption{{Label: "A"}, {Label: "B"}}}
	q2 := harness.Question{ID: "q1", Prompt: "Pick option", Options: []harness.QuestionOption{{Label: "C"}, {Label: "D"}}}
	id1 := StableClarificationID("ses-1", "att-1", "Please answer", q1)
	id2 := StableClarificationID("ses-1", "att-1", "Please answer", q2)
	id1Again := StableClarificationID("ses-1", "att-1", "Please answer", q1)
	if id1 == id2 {
		t.Fatalf("expected distinct IDs for different rounds, both %q", id1)
	}
	if id1 != id1Again {
		t.Fatalf("expected deterministic ID, got %q vs %q", id1, id1Again)
	}
}

func TestProbeSessionOptionsWithFallback(t *testing.T) {
	srv := newFakeSteerServer(t)
	go func() {
		// 1. session/options -> -32601
		m1 := srv.readMsg(t)
		if m1["method"] != "session/options" {
			t.Errorf("first method = %v, want session/options", m1["method"])
		}
		srv.writeMsg(t, map[string]any{"jsonrpc": "2.0", "id": m1["id"], "error": map[string]any{"code": -32601, "message": "Method not found"}})
		// 2. session/new -> returns configOptions
		m2 := srv.readMsg(t)
		if m2["method"] != "session/new" {
			t.Errorf("second method = %v, want session/new", m2["method"])
		}
		srv.writeMsg(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      m2["id"],
			"result": map[string]any{
				"sessionId": "probe-1",
				"configOptions": []map[string]any{
					{"id": "mode", "category": "mode", "currentValue": "default", "options": []map[string]any{{"value": "default"}, {"value": "plan"}}},
				},
			},
		})
		// 3. session/close
		m3 := srv.readMsg(t)
		if m3["method"] != "session/close" {
			t.Errorf("third method = %v, want session/close", m3["method"])
		}
		srv.writeMsg(t, map[string]any{"jsonrpc": "2.0", "id": m3["id"], "result": map[string]any{}})
	}()
	caps := ParseCapabilities(json.RawMessage(`{"agentCapabilities":{"sessionCapabilities":{"options":{},"close":{}}}}`))
	if !caps.CloseSession || !caps.SessionOptions {
		t.Fatal("expected CloseSession and SessionOptions capabilities to be parsed")
	}
	raw, err := ProbeSessionOptionsWithFallback(context.Background(), srv.conn, caps, "/tmp", nil)
	if err != nil {
		t.Fatalf("ProbeSessionOptionsWithFallback: %v", err)
	}
	opts := ExtractConfigOptions(raw)
	if len(opts) != 1 || opts[0].ID != "mode" {
		t.Fatalf("unexpected fallback options: %+v", opts)
	}
}

func TestApplyDesiredConfigOptions(t *testing.T) {
	srv := newFakeSteerServer(t)
	var calls []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 2 {
			msg := srv.readMsg(t)
			params, _ := msg["params"].(map[string]any)
			calls = append(calls, params["configId"].(string)+"="+params["value"].(string))
			srv.writeMsg(t, map[string]any{"jsonrpc": "2.0", "id": msg["id"], "result": map[string]any{}})
		}
	}()
	h := &SessionHandle{
		SessionID: "ses-1",
		Conn:      srv.conn,
	}
	h.UpdateConfigOptions([]ConfigOption{
		{ID: "mode", Category: "mode", CurrentValue: "default", Options: []ConfigOptionEntry{{Value: "default"}, {Value: "plan"}, {Value: "bypassPermissions"}}},
		{ID: "collaboration_mode", CurrentValue: "default", Options: []ConfigOptionEntry{{Value: "default"}, {Value: "plan"}}},
	})
	// Exceeding ceiling is rejected.
	if err := h.ApplyDesiredConfigOptions(context.Background(), map[string]string{"mode": "bypassPermissions"}, harness.PermissionModeAcceptEdits, nil); !errors.Is(err, harness.ErrPermissionCeilingExceeded) {
		t.Fatalf("expected ErrPermissionCeilingExceeded, got %v", err)
	}
	// Unknown option is skipped cleanly; valid options apply in deterministic order.
	if err := h.ApplyDesiredConfigOptions(context.Background(), map[string]string{
		"mode":               "plan",
		"collaboration_mode": "plan",
		"nonexistent":        "foo",
		"model":              "ignored-model",
	}, harness.PermissionModeAcceptEdits, nil); err != nil {
		t.Fatalf("ApplyDesiredConfigOptions: %v", err)
	}
	<-done
	if strings.Join(calls, ",") != "collaboration_mode=plan,mode=plan" {
		t.Fatalf("calls = %v, want [collaboration_mode=plan mode=plan]", calls)
	}
}

func TestDefaultCeilingRejectsAcceptEditsAndLegacyPlanFallbacks(t *testing.T) {
	opts := []ConfigOption{
		{
			ID:           "mode",
			Category:     "mode",
			CurrentValue: "default",
			Options: []ConfigOptionEntry{
				{Value: "default", Name: "Default"},
				{Value: "accept-edits", Name: "Accept edits"},
				{Value: "plan", Name: "Plan"},
				{Value: "bypassPermissions", Name: "Bypass permissions"},
			},
		},
	}
	if !ValueExceedsPermissionCeiling("accept-edits", "Accept edits", "", harness.PermissionModeDefault) {
		t.Fatal("expected accept-edits to exceed default ceiling")
	}
	if ValueExceedsPermissionCeiling("accept-edits", "Accept edits", "", harness.PermissionModeAcceptEdits) {
		t.Fatal("expected accept-edits allowed under acceptEdits ceiling")
	}
	if ValueExceedsPermissionCeiling("plan", "Plan", "", harness.PermissionModeDefault) {
		t.Fatal("expected plan allowed under default ceiling")
	}
	filtered := FilterConfigOptions(opts, harness.PermissionModeDefault)
	if len(filtered[0].Options) != 2 {
		t.Fatalf("expected only [default, plan] under default ceiling, got %+v", filtered[0].Options)
	}

	// Legacy mode=plan routes to collaboration_mode=plan when mode lacks "plan".
	srv1 := newFakeSteerServer(t)
	var calls1 []string
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		msg := srv1.readMsg(t)
		params, _ := msg["params"].(map[string]any)
		calls1 = append(calls1, params["configId"].(string)+"="+params["value"].(string))
		srv1.writeMsg(t, map[string]any{"jsonrpc": "2.0", "id": msg["id"], "result": map[string]any{}})
	}()
	h1 := &SessionHandle{SessionID: "ses-codex", Conn: srv1.conn}
	h1.UpdateConfigOptions([]ConfigOption{
		{ID: "mode", Category: "mode", CurrentValue: "default", Options: []ConfigOptionEntry{{Value: "read-only"}, {Value: "default"}}},
		{ID: "collaboration_mode", CurrentValue: "default", Options: []ConfigOptionEntry{{Value: "default"}, {Value: "plan"}}},
	})
	if err := h1.ApplyDesiredConfigOptions(context.Background(), map[string]string{"mode": "plan"}, harness.PermissionModeDefault, nil); err != nil {
		t.Fatalf("ApplyDesiredConfigOptions codex fallback: %v", err)
	}
	<-done1
	if strings.Join(calls1, ",") != "collaboration_mode=plan" {
		t.Fatalf("codex legacy fallback calls = %v, want [collaboration_mode=plan]", calls1)
	}

	// Legacy mode=plan falls back to mode=read-only when no option advertises "plan".
	srv2 := newFakeSteerServer(t)
	var calls2 []string
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		msg := srv2.readMsg(t)
		params, _ := msg["params"].(map[string]any)
		calls2 = append(calls2, params["configId"].(string)+"="+params["value"].(string))
		srv2.writeMsg(t, map[string]any{"jsonrpc": "2.0", "id": msg["id"], "result": map[string]any{}})
	}()
	h2 := &SessionHandle{SessionID: "ses-ro", Conn: srv2.conn}
	h2.UpdateConfigOptions([]ConfigOption{
		{ID: "mode", Category: "mode", CurrentValue: "default", Options: []ConfigOptionEntry{{Value: "read-only"}, {Value: "default"}}},
	})
	if err := h2.ApplyDesiredConfigOptions(context.Background(), map[string]string{"mode": "plan"}, harness.PermissionModeDefault, nil); err != nil {
		t.Fatalf("ApplyDesiredConfigOptions read-only fallback: %v", err)
	}
	<-done2
	if strings.Join(calls2, ",") != "mode=read-only" {
		t.Fatalf("read-only fallback calls = %v, want [mode=read-only]", calls2)
	}
}
