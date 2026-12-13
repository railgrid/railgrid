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

package antigravity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

type permissionRequestParams struct {
	SessionID string `json:"sessionId"`
	ToolCall  struct {
		ToolCallID string          `json:"toolCallId"`
		Title      string          `json:"title"`
		Kind       string          `json:"kind"`
		RawInput   json.RawMessage `json:"rawInput"`
	} `json:"toolCall"`
	Options []permissionOption `json:"options"`
}

type permissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

func (s *runState) handlePermissionRequest(msg wireMessage) error {
	if s.conn == nil {
		return errors.New("antigravity permission request has no ACP connection")
	}
	if !hasID(msg.ID) {
		return errors.New("antigravity permission request has no JSON-RPC id")
	}
	var params permissionRequestParams
	if err := json.Unmarshal(msg.Params, &params); err != nil {
		return s.conn.respondError(msg.ID, -32602, "malformed permission request")
	}
	if params.SessionID != "" && s.sessionID != "" && params.SessionID != s.sessionID {
		_ = s.conn.respond(msg.ID, cancelledPermissionOutcome())
		return fmt.Errorf("antigravity permission request referenced foreign session %q", params.SessionID)
	}

	allowOption := pickPermissionOption(params.Options, true)
	denyOption := pickPermissionOption(params.Options, false)

	if s.permissions == nil || allowOption == "" {
		return s.respondPermission(msg.ID, false, allowOption, denyOption)
	}

	tool := firstNonEmpty(params.ToolCall.Title, params.ToolCall.Kind, "Tool")
	input := boundedPermissionInput(params.ToolCall.RawInput)
	req := harness.PermissionRequest{
		ID:    stablePermissionID(s.attemptID, s.sessionID, params.ToolCall.ToolCallID, tool),
		Tool:  tool,
		Input: input,
	}

	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	verdict, err := s.permissions.AskPermission(ctx, req)
	if err != nil && ctx.Err() != nil {
		_ = s.conn.respond(msg.ID, cancelledPermissionOutcome())
		return ctx.Err()
	}
	allow := err == nil && verdict.Allow
	return s.respondPermission(msg.ID, allow, allowOption, denyOption)
}

func (s *runState) respondPermission(id json.RawMessage, allow bool, allowOption, denyOption string) error {
	optionID := denyOption
	if allow {
		optionID = allowOption
	}
	if optionID == "" {
		return s.conn.respond(id, cancelledPermissionOutcome())
	}
	return s.conn.respond(id, map[string]any{
		"outcome": map[string]any{
			"outcome":  "selected",
			"optionId": optionID,
		},
	})
}

func cancelledPermissionOutcome() map[string]any {
	return map[string]any{
		"outcome": map[string]any{
			"outcome": "cancelled",
		},
	}
}

func pickPermissionOption(options []permissionOption, wantAllow bool) string {
	for _, opt := range options {
		kind := strings.ToLower(strings.TrimSpace(opt.Kind))
		if wantAllow && (kind == "allow_once" || kind == "allow_always" || strings.HasPrefix(kind, "allow")) {
			return opt.OptionID
		}
		if !wantAllow && (kind == "reject_once" || kind == "reject_always" || strings.HasPrefix(kind, "reject") || strings.HasPrefix(kind, "deny")) {
			return opt.OptionID
		}
	}
	for _, opt := range options {
		name := strings.ToLower(strings.TrimSpace(opt.Name))
		if wantAllow && strings.Contains(name, "allow") {
			return opt.OptionID
		}
		if !wantAllow && (strings.Contains(name, "deny") || strings.Contains(name, "reject")) {
			return opt.OptionID
		}
	}
	return ""
}

func boundedPermissionInput(raw json.RawMessage) string {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return ""
	}
	if len(text) <= harness.MaxPermissionInputBytes {
		return text
	}
	cut := harness.MaxPermissionInputBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…[truncated]"
}

func stablePermissionID(attemptID, sessionID, toolCallID, tool string) string {
	digest := sha256.Sum256([]byte(attemptID + "\x00" + sessionID + "\x00" + toolCallID + "\x00" + tool))
	return "permission-" + hex.EncodeToString(digest[:])
}
