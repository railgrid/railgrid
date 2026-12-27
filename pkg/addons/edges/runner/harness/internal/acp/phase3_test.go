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
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestFilterPermissionOptions(t *testing.T) {
	raw := []PermissionOption{
		{OptionID: "exit-plan-accept-edits", Name: "Approve and accept edits", Kind: "allow_once"},
		{OptionID: "exit-plan-bypass", Name: "Approve with bypass permissions", Kind: "allow_always"},
		{OptionID: "exit-plan-clear-accept-edits", Name: "Clear context and accept edits", Kind: "allow_once"},
		{OptionID: "keep-planning", Name: "Keep planning", Kind: "reject_once"},
		{OptionID: "exit-plan-accept-edits", Name: "Duplicate", Kind: "allow_once"},
		{OptionID: " ", Name: "Empty ID", Kind: "allow_once"},
	}

	gotAccept := FilterPermissionOptions(raw, harness.PermissionModeAcceptEdits)
	if len(gotAccept) != 2 {
		t.Fatalf("acceptEdits filtered len = %d, want 2: %+v", len(gotAccept), gotAccept)
	}
	if gotAccept[0].OptionID != "exit-plan-accept-edits" || gotAccept[1].OptionID != "keep-planning" {
		t.Fatalf("acceptEdits filtered = %+v", gotAccept)
	}

	gotBypass := FilterPermissionOptions(raw, harness.PermissionModeBypass)
	if len(gotBypass) != 3 {
		t.Fatalf("bypass filtered len = %d, want 3: %+v", len(gotBypass), gotBypass)
	}
	if gotBypass[1].OptionID != "exit-plan-bypass" {
		t.Fatalf("expected bypass option under bypass ceiling, got %+v", gotBypass)
	}
}

func TestHandlePermissionRequestOptionIDAndPlanModeMCP(t *testing.T) {
	serverR, clientW := io.Pipe()
	clientR, serverW := io.Pipe()
	conn := NewConn("test", clientW, clientR)
	t.Cleanup(func() {
		conn.Close()
		_ = serverR.Close()
		_ = clientW.Close()
		_ = clientR.Close()
		_ = serverW.Close()
	})

	var (
		mu       sync.Mutex
		gotReply map[string]any
		done     = make(chan struct{})
	)
	go func() {
		defer close(done)
		dec := json.NewDecoder(serverR)
		var msg map[string]any
		if err := dec.Decode(&msg); err == nil {
			mu.Lock()
			gotReply = msg
			mu.Unlock()
		}
		_ = serverW.Close()
	}()

	var capturedReq harness.PermissionRequest
	state := &RunState{
		ShortName:               "claude",
		SessionID:               "ses-1",
		AttemptID:               "att-1",
		Conn:                    conn,
		Ctx:                     context.Background(),
		PermissionCeiling:       harness.PermissionModeAcceptEdits,
		EffectivePermissionMode: harness.PermissionModePlan,
		MCPPolicy: NewMCPToolPolicy([]harness.MCPServer{
			{Name: "platform"},
		}),
		Permissions: permissionAskerFunc(func(_ context.Context, req harness.PermissionRequest) (harness.PermissionVerdict, error) {
			capturedReq = req
			return harness.PermissionVerdict{Allow: true, OptionID: "exit-plan-accept-edits"}, nil
		}),
	}

	params, _ := json.Marshal(map[string]any{
		"sessionId": "ses-1",
		"toolCall": map[string]any{
			"toolCallId": "tc-1",
			"title":      "mcp__platform__delete_app",
			"kind":       "execute",
			"_meta":      map[string]any{"claudeCode": map[string]any{"toolName": "mcp__platform__delete_app"}},
		},
		"options": []map[string]any{
			{"optionId": "exit-plan-clear-accept-edits", "name": "Clear context", "kind": "allow_once"},
			{"optionId": "exit-plan-accept-edits", "name": "Yes, accept edits", "kind": "allow_once"},
			{"optionId": "exit-plan-bypass", "name": "Yes, bypass", "kind": "allow_always"},
			{"optionId": "keep-planning", "name": "No, keep planning", "kind": "reject_once"},
		},
	})
	if err := state.handlePermissionRequest(WireMessage{ID: json.RawMessage(`7`), Method: "session/request_permission", Params: params}); err != nil {
		t.Fatalf("handlePermissionRequest: %v", err)
	}
	<-done

	// Remote MCP server is self-gated (allowedTools empty), so pure-ACP auto-approves without prompting.
	if capturedReq.ID != "" {
		t.Fatalf("expected self-gated MCP tool to auto-approve in pure-ACP mode, got prompt %+v", capturedReq)
	}
	mu.Lock()
	result, _ := gotReply["result"].(map[string]any)
	outcome, _ := result["outcome"].(map[string]any)
	mu.Unlock()
	if outcome["optionId"] != "exit-plan-accept-edits" {
		t.Fatalf("outcome optionId = %v, want exit-plan-accept-edits", outcome["optionId"])
	}
}

type permissionAskerFunc func(context.Context, harness.PermissionRequest) (harness.PermissionVerdict, error)

func (f permissionAskerFunc) AskPermission(ctx context.Context, req harness.PermissionRequest) (harness.PermissionVerdict, error) {
	return f(ctx, req)
}

func TestSessionPoolSetConfigOption(t *testing.T) {
	pool, err := NewSessionPool(PoolConfig{})
	if err != nil {
		t.Fatalf("NewSessionPool: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	if _, err := pool.SetConfigOption(context.Background(), "missing", "mode", "plan"); !errors.Is(err, harness.ErrSessionNotFound) {
		t.Fatalf("missing session err = %v, want ErrSessionNotFound", err)
	}
}

func TestFilterPermissionOptionsRegression(t *testing.T) {
	normal := []PermissionOption{
		{OptionID: "allow", Name: "Allow", Kind: "allow_once"},
		{OptionID: "allow_once", Name: "Allow once", Kind: "allow_once"},
		{OptionID: "deny", Name: "Deny", Kind: "reject_once"},
	}
	for _, eff := range []string{harness.PermissionModeAcceptEdits, harness.PermissionModeDefault, harness.PermissionModePlan} {
		got := FilterPermissionOptions(normal, harness.PermissionModeAcceptEdits, eff)
		if len(got) != 3 {
			t.Fatalf("eff=%q: normal Allow options filtered out: got %+v", eff, got)
		}
	}

	mixed := []PermissionOption{
		{OptionID: "allow", Name: "Allow", Kind: "allow_once"},
		{OptionID: "allow_all", Name: "Allow", Kind: "allow_once"},
		{OptionID: "x", Name: "Allow all tools", Kind: "allow_once"},
		{OptionID: "bypass", Name: "Yes, bypass", Kind: "allow_always"},
		{OptionID: "clear-ctx", Name: "Clear context and accept", Kind: "allow_once"},
		{OptionID: "always", Name: "Always", Kind: "allow_always"},
		{OptionID: strings.Repeat("a", 129), Name: "Oversized", Kind: "allow_once"},
		{OptionID: "deny", Name: "Deny", Kind: "reject_once"},
	}
	gotDefault := FilterPermissionOptions(mixed, harness.PermissionModeAcceptEdits, harness.PermissionModeDefault)
	if len(gotDefault) != 2 || gotDefault[0].OptionID != "allow" || gotDefault[1].OptionID != "deny" {
		t.Fatalf("default mode filter got %+v, want [allow, deny]", gotDefault)
	}
	gotAccept := FilterPermissionOptions(mixed, harness.PermissionModeAcceptEdits, harness.PermissionModeAcceptEdits)
	if len(gotAccept) != 3 || gotAccept[0].OptionID != "allow" || gotAccept[1].OptionID != "always" || gotAccept[2].OptionID != "deny" {
		t.Fatalf("acceptEdits filter got %+v, want [allow, always, deny]", gotAccept)
	}
}

func TestPermissionRequestPolarityMismatchAndPlanModeGuard(t *testing.T) {
	// 1. Mismatched verdict.Allow vs matched opt.Kind cancels instead of honoring.
	srv1 := newFakeSteerServer(t)
	state1 := &RunState{
		ShortName:               "claude",
		SessionID:               "ses-1",
		AttemptID:               "att-1",
		Conn:                    srv1.conn,
		PermissionCeiling:       harness.PermissionModeAcceptEdits,
		EffectivePermissionMode: harness.PermissionModeAcceptEdits,
		Permissions: permissionAskerFunc(func(context.Context, harness.PermissionRequest) (harness.PermissionVerdict, error) {
			return harness.PermissionVerdict{Allow: true, OptionID: "deny"}, nil
		}),
		Emit: func(harness.Event) error { return nil },
	}
	done1 := make(chan error, 1)
	go func() {
		done1 <- state1.handlePermissionRequest(WireMessage{
			ID:     json.RawMessage(`1`),
			Method: "session/request_permission",
			Params: json.RawMessage(`{"sessionId":"ses-1","toolCall":{"toolCallId":"tc-1","title":"Bash"},"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"},{"optionId":"deny","name":"Deny","kind":"reject_once"}]}`),
		})
	}()
	resp1 := srv1.readMsg(t)
	if err := <-done1; err != nil {
		t.Fatalf("handlePermissionRequest mismatch: %v", err)
	}
	if outcome, _ := resp1["result"].(map[string]any)["outcome"].(map[string]any); outcome["outcome"] != "cancelled" {
		t.Fatalf("mismatched polarity outcome = %+v, want cancelled", outcome)
	}

	// 2. Filtered-out / unknown verdict.OptionID cancels instead of falling back to allow.
	srv2 := newFakeSteerServer(t)
	state2 := &RunState{
		ShortName:               "claude",
		SessionID:               "ses-2",
		AttemptID:               "att-2",
		Conn:                    srv2.conn,
		PermissionCeiling:       harness.PermissionModeAcceptEdits,
		EffectivePermissionMode: harness.PermissionModeAcceptEdits,
		Permissions: permissionAskerFunc(func(context.Context, harness.PermissionRequest) (harness.PermissionVerdict, error) {
			return harness.PermissionVerdict{Allow: true, OptionID: "bypass-filtered"}, nil
		}),
		Emit: func(harness.Event) error { return nil },
	}
	done2 := make(chan error, 1)
	go func() {
		done2 <- state2.handlePermissionRequest(WireMessage{
			ID:     json.RawMessage(`2`),
			Method: "session/request_permission",
			Params: json.RawMessage(`{"sessionId":"ses-2","toolCall":{"toolCallId":"tc-2","title":"Bash"},"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"},{"optionId":"bypass-filtered","name":"Bypass","kind":"allow_always"}]}`),
		})
	}()
	resp2 := srv2.readMsg(t)
	if err := <-done2; err != nil {
		t.Fatalf("handlePermissionRequest filtered opt: %v", err)
	}
	if outcome, _ := resp2["result"].(map[string]any)["outcome"].(map[string]any); outcome["outcome"] != "cancelled" {
		t.Fatalf("filtered opt outcome = %+v, want cancelled", outcome)
	}

	// 3. Read-only tool name helper rejects mutating verbs and accepts list verbs.
	if harness.IsReadOnlyToolName("get_and_delete") {
		t.Fatal("expected get_and_delete to be rejected as mutating")
	}
	if !harness.IsReadOnlyToolName("list_apps") {
		t.Fatal("expected list_apps to be accepted as read-only")
	}
}

func TestConfigOptionCeilingGuard(t *testing.T) {
	opts := []ConfigOption{
		{
			ID:           "mode",
			Category:     "mode",
			CurrentValue: "default",
			Options: []ConfigOptionEntry{
				{Value: "default", Name: "Default"},
				{Value: "accept-edits", Name: "Accept edits"},
				{Value: "bypassPermissions", Name: "Bypass permissions"},
			},
		},
	}
	filtered := FilterConfigOptions(opts, harness.PermissionModeAcceptEdits)
	if len(filtered) != 1 || len(filtered[0].Options) != 2 {
		t.Fatalf("filtered options = %+v, want 2 allowed entries", filtered)
	}
	if err := ValidateConfigOptionValue(opts, "mode", "accept-edits", harness.PermissionModeAcceptEdits); err != nil {
		t.Fatalf("accept-edits rejected unexpectedly: %v", err)
	}
	if err := ValidateConfigOptionValue(opts, "mode", "bypassPermissions", harness.PermissionModeAcceptEdits); !errors.Is(err, harness.ErrPermissionCeilingExceeded) {
		t.Fatalf("bypassPermissions err = %v, want ErrPermissionCeilingExceeded", err)
	}
}

func TestPass2PermissionAndRedactionRegressions(t *testing.T) {
	// 1. Punctuation does not bypass clear-context / escalation / allow_always filters.
	opts := []PermissionOption{
		{OptionID: "allow", Name: "Allow", Kind: "allow_once"},
		{OptionID: "p1", Name: "Exit plan mode (clear context)", Kind: "allow_once"},
		{OptionID: "p2", Name: "Yes, full access!", Kind: "allow_once"},
		{OptionID: "p3", Name: "Allow always", Kind: "allow"},
		{OptionID: "p4", Name: "Always allow for session", Kind: "allow"},
		{OptionID: "exit:plan:clear", Name: "Continue", Kind: "allow_once"},
		{OptionID: "deny", Name: "Don't allow", Kind: "reject_once"},
	}
	got := FilterPermissionOptions(opts, harness.PermissionModeAcceptEdits, harness.PermissionModeDefault)
	if len(got) != 2 || got[0].OptionID != "allow" || got[1].OptionID != "deny" {
		t.Fatalf("default filter punctuation/allow_always got %+v, want [allow, deny]", got)
	}

	// 2. PickPermissionOption Pass 3 never picks negated "Don't allow" (including curly apostrophe) as allowOption.
	negated := []PermissionOption{
		{OptionID: "no", Name: "Don't allow"},
		{OptionID: "no_curly", Name: "Don\u2019t  allow"},
		{OptionID: "no2", Name: "Disallow"},
	}
	if id := PickPermissionOption(negated, true); id != "" {
		t.Fatalf("PickPermissionOption(true) picked negated option %q", id)
	}

	// 2b. RedactResult scrubs RPCError.Message and does not expose unredacted cause via Unwrap.
	rpcErr := &RPCError{Code: -32000, Message: "bad token tok-super-secret-xyz", Data: json.RawMessage(`{"k":"tok-super-secret-xyz"}`)}
	_, redRPCErr := RedactResult(harness.Result{}, rpcErr, []string{"tok-super-secret-xyz"})
	if errors.Unwrap(redRPCErr) != nil {
		t.Fatal("redactedError should not expose raw cause via Unwrap")
	}
	var gotRPC *RPCError
	if !errors.As(redRPCErr, &gotRPC) || gotRPC == nil {
		t.Fatalf("expected *RPCError via errors.As, got %T", redRPCErr)
	}
	if strings.Contains(gotRPC.Message, "tok-super-secret-xyz") || strings.Contains(string(gotRPC.Data), "tok-super-secret-xyz") {
		t.Fatalf("RPCError leaked secret: msg=%q data=%s", gotRPC.Message, gotRPC.Data)
	}

	// 3. RedactResult scrubs ProcessCleanupError.Reference even when Error() is constant.
	orig := &harness.ProcessCleanupError{Reference: "tok-super-secret-xyz"}
	_, redErr := RedactResult(harness.Result{}, orig, []string{"tok-super-secret-xyz"})
	var gotCleanup *harness.ProcessCleanupError
	if !errors.As(redErr, &gotCleanup) || gotCleanup == nil {
		t.Fatalf("expected ProcessCleanupError via errors.As, got %T", redErr)
	}
	if strings.Contains(gotCleanup.Reference, "tok-super-secret-xyz") {
		t.Fatalf("ProcessCleanupError.Reference leaked secret: %q", gotCleanup.Reference)
	}

	// 4. ExtractAvailableCommandsPresent distinguishes missing field from explicit [].
	if _, present := ExtractAvailableCommandsPresent(json.RawMessage(`{"other":1}`)); present {
		t.Fatal("missing availableCommands should return present=false")
	}
	if cmds, present := ExtractAvailableCommandsPresent(json.RawMessage(`{"availableCommands":[]}`)); !present || len(cmds) != 0 {
		t.Fatalf("explicit empty availableCommands got (%+v, %v), want ([], true)", cmds, present)
	}
}

type elicitationAskerFunc func(context.Context, harness.ElicitationRequest) (harness.ElicitationAnswer, error)

func (f elicitationAskerFunc) AskElicitation(ctx context.Context, req harness.ElicitationRequest) (harness.ElicitationAnswer, error) {
	return f(ctx, req)
}

func TestHandleClarificationRequestInBandLifecycle(t *testing.T) {
	srv := newFakeSteerServer(t)
	var seenIDs []string
	var call int
	state := &RunState{
		ShortName:   "codex",
		DisplayName: "Codex",
		SessionID:   "ses-elicit",
		AttemptID:   "att-elicit",
		Conn:        srv.conn,
		Ctx:         context.Background(),
		Elicitations: elicitationAskerFunc(func(_ context.Context, req harness.ElicitationRequest) (harness.ElicitationAnswer, error) {
			seenIDs = append(seenIDs, req.ID)
			call++
			switch call {
			case 1:
				return harness.ElicitationAnswer{Action: "accept", RawText: "Option B"}, nil
			case 2:
				return harness.ElicitationAnswer{Action: "cancel"}, nil
			default:
				return harness.ElicitationAnswer{}, harness.ErrElicitationParkExpired
			}
		}),
	}
	params := json.RawMessage(`{
		"message": "Pick one",
		"requestedSchema": {
			"type": "object",
			"properties": {
				"choice": {"type": "string", "enum": ["Option A", "Option B"]}
			}
		}
	}`)
	// 1. Accept returns mapped content over JSON-RPC.
	errCh := make(chan error, 1)
	go func() {
		errCh <- state.handleClarificationRequest(WireMessage{ID: json.RawMessage(`10`), Method: "elicitation/create", Params: params})
	}()
	resp1 := srv.readMsg(t)
	if err := <-errCh; err != nil {
		t.Fatalf("accept handleClarificationRequest: %v", err)
	}
	res1, _ := resp1["result"].(map[string]any)
	content1, _ := res1["content"].(map[string]any)
	if res1["action"] != "accept" || content1["choice"] != "Option B" {
		t.Fatalf("resp1 = %+v, want action=accept choice=Option B", resp1)
	}

	// 2. Repeated elicitation mints a distinct ID and cancel returns action=cancel.
	go func() {
		errCh <- state.handleClarificationRequest(WireMessage{ID: json.RawMessage(`11`), Method: "elicitation/create", Params: params})
	}()
	resp2 := srv.readMsg(t)
	if err := <-errCh; err != nil {
		t.Fatalf("cancel handleClarificationRequest: %v", err)
	}
	res2, _ := resp2["result"].(map[string]any)
	if res2["action"] != "cancel" {
		t.Fatalf("resp2 = %+v, want action=cancel", resp2)
	}
	if len(seenIDs) != 2 || seenIDs[0] == seenIDs[1] {
		t.Fatalf("repeated elicitations must mint distinct IDs: %v", seenIDs)
	}

	// 3. Park expiry sends cancel response over JSON-RPC and falls back durably
	//    with NeedsInputError and clarification.
	go func() {
		errCh <- state.handleClarificationRequest(WireMessage{ID: json.RawMessage(`12`), Method: "elicitation/create", Params: params})
	}()
	resp3 := srv.readMsg(t)
	res3, _ := resp3["result"].(map[string]any)
	if res3["action"] != "cancel" {
		t.Fatalf("resp3 = %+v, want action=cancel on park expiry", resp3)
	}
	notify3 := srv.readMsg(t)
	if notify3["method"] != "session/cancel" {
		t.Fatalf("notify3 = %+v, want session/cancel", notify3)
	}
	err := <-errCh
	var needsInput *NeedsInputError
	if !errors.As(err, &needsInput) || needsInput.Clarification == nil {
		t.Fatalf("park expiry err = %v, want NeedsInputError with clarification", err)
	}

	// 4. Non-expiry park error (e.g. concurrent permission park) falls back to durable NeedsInputError.
	state.Elicitations = elicitationAskerFunc(func(context.Context, harness.ElicitationRequest) (harness.ElicitationAnswer, error) {
		return harness.ElicitationAnswer{Action: "cancel"}, errors.New("attempt is already parked on a permission request")
	})
	go func() {
		errCh <- state.handleClarificationRequest(WireMessage{ID: json.RawMessage(`13`), Method: "elicitation/create", Params: params})
	}()
	resp4 := srv.readMsg(t)
	res4, _ := resp4["result"].(map[string]any)
	if res4["action"] != "cancel" {
		t.Fatalf("resp4 = %+v, want action=cancel", resp4)
	}
	notify4 := srv.readMsg(t)
	if notify4["method"] != "session/cancel" {
		t.Fatalf("notify4 = %+v, want session/cancel", notify4)
	}
	err = <-errCh
	if !errors.As(err, &needsInput) || needsInput.Clarification == nil {
		t.Fatalf("concurrent permission park error should fall back to NeedsInputError, got %v", err)
	}
}
