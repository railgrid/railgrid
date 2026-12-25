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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

type permissionRequestParams struct {
	SessionID string `json:"sessionId"`
	ToolCall  struct {
		ToolCallID string          `json:"toolCallId"`
		Title      string          `json:"title"`
		Kind       string          `json:"kind"`
		RawInput   json.RawMessage `json:"rawInput"`
		Meta       map[string]any  `json:"_meta"`
	} `json:"toolCall"`
	Options []PermissionOption `json:"options"`
}

// PermissionOption is one choice presented in ACP session/request_permission.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// MCPToolPolicy governs auto-approval of remote MCP tool calls when an ACP
// adapter forwards them through session/request_permission.
type MCPToolPolicy struct {
	// SelfGatedServers are server names whose AllowedTools list is empty;
	// every tool on them is pre-approved.
	SelfGatedServers map[string]struct{}
	// AllowedTools maps a server name to the exact tool names pre-approved on it.
	AllowedTools map[string][]string
}

// NewMCPToolPolicy builds a policy from the launch's remote MCP servers.
func NewMCPToolPolicy(servers []harness.MCPServer) *MCPToolPolicy {
	if len(servers) == 0 {
		return nil
	}
	p := &MCPToolPolicy{
		SelfGatedServers: map[string]struct{}{},
		AllowedTools:     map[string][]string{},
	}
	for _, s := range servers {
		if len(s.AllowedTools) == 0 {
			p.SelfGatedServers[s.Name] = struct{}{}
			continue
		}
		allowed := make([]string, 0, len(s.AllowedTools))
		for _, tool := range s.AllowedTools {
			if trimmed := strings.TrimSpace(tool); trimmed != "" {
				allowed = append(allowed, trimmed)
			}
		}
		p.AllowedTools[s.Name] = allowed
	}
	return p
}

var (
	mcpServerIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	mcpToolIDPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

const maxPermissionToolBytes = 128

func normalizePermissionToolName(raw string) string {
	name := normalizeToolName(raw)
	if len(name) <= maxPermissionToolBytes {
		return name
	}
	const ellipsis = "…"
	return strings.TrimSpace(harness.TruncateUTF8(name, maxPermissionToolBytes-len(ellipsis), "")) + ellipsis
}

// Allows reports whether authoritative tool metadata (_meta.claudeCode.toolName
// or _meta.toolName), or Antigravity's strict call_mcp_tool / "MCP Tool <tool>"
// rawInput envelope, matches a pre-approved remote MCP tool. Free-form
// toolCall.title alone is model-controlled and is never trusted for auto-approval.
// Recognizes "mcp__<server>__<tool>" (Claude) and "mcp:<server>:<tool>",
// and parsed server/tool names must be strict identifiers.
func (p *MCPToolPolicy) Allows(kind, title string, meta map[string]any, rawInput json.RawMessage) bool {
	if p == nil {
		return false
	}
	server, tool, ok := extractMCPToolIdentity(kind, title, meta, rawInput)
	if !ok {
		return false
	}
	if _, selfGated := p.SelfGatedServers[server]; selfGated {
		return true
	}
	if allowed, exists := p.AllowedTools[server]; exists {
		return slices.Contains(allowed, tool)
	}
	return false
}

func extractAntigravityMCPIdentity(title, metaName string, rawInput json.RawMessage) (server, tool string, ok bool) {
	if len(rawInput) == 0 {
		return "", "", false
	}
	var obj map[string]any
	if err := json.Unmarshal(rawInput, &obj); err != nil || obj == nil {
		return "", "", false
	}
	for k := range obj {
		if k != "ServerName" && k != "ToolName" && k != "Arguments" {
			return "", "", false
		}
	}
	rawServer, hasServer := obj["ServerName"].(string)
	rawTool, hasTool := obj["ToolName"].(string)
	if !hasServer || !hasTool {
		return "", "", false
	}
	s := strings.TrimSpace(rawServer)
	t := strings.TrimSpace(rawTool)
	if !mcpServerIDPattern.MatchString(s) || !mcpToolIDPattern.MatchString(t) {
		return "", "", false
	}
	if metaName == "" && strings.TrimSpace(title) != "MCP Tool "+t {
		return "", "", false
	}
	return s, t, true
}

func extractCodexMCPIdentity(title string, rawInput json.RawMessage) (server, tool string, ok bool) {
	if len(rawInput) == 0 {
		return "", "", false
	}
	var obj map[string]any
	if err := json.Unmarshal(rawInput, &obj); err != nil || obj == nil {
		return "", "", false
	}
	for k := range obj {
		if k != "server" && k != "tool" && k != "arguments" {
			return "", "", false
		}
	}
	rawServer, hasServer := obj["server"].(string)
	rawTool, hasTool := obj["tool"].(string)
	if !hasServer || !hasTool {
		return "", "", false
	}
	s := strings.TrimSpace(rawServer)
	t := strings.TrimSpace(rawTool)
	if !mcpServerIDPattern.MatchString(s) || !mcpToolIDPattern.MatchString(t) {
		return "", "", false
	}
	if strings.TrimSpace(title) != s+": "+t {
		return "", "", false
	}
	return s, t, true
}

func extractMCPToolIdentity(kind, title string, meta map[string]any, rawInput json.RawMessage) (server, tool string, ok bool) {
	// If authoritative metadata names the tool, inspect only that name and
	// never fall back to model-controlled title.
	var metaName string
	if meta != nil {
		if cc, isMap := meta["claudeCode"].(map[string]any); isMap {
			if rawName, exists := cc["toolName"]; exists {
				name, isStr := rawName.(string)
				if !isStr || strings.TrimSpace(name) == "" {
					return "", "", false
				}
				metaName = strings.TrimSpace(name)
			}
		}
		if metaName == "" {
			if rawName, exists := meta["toolName"]; exists {
				name, isStr := rawName.(string)
				if !isStr || strings.TrimSpace(name) == "" {
					return "", "", false
				}
				metaName = strings.TrimSpace(name)
			}
		}
	}
	if metaName == "call_mcp_tool" {
		return extractAntigravityMCPIdentity(title, metaName, rawInput)
	}
	candidate := metaName
	if candidate == "" {
		normKind := strings.ToLower(strings.TrimSpace(kind))
		titleTrimmed := strings.TrimSpace(title)
		// Antigravity emits remote MCP calls as kind="execute", title="MCP Tool <tool>",
		// meta={}, and rawInput strictly containing {"ServerName","ToolName","Arguments"}.
		if (normKind == "" || normKind == "other" || normKind == "execute") && strings.HasPrefix(titleTrimmed, "MCP Tool ") {
			return extractAntigravityMCPIdentity(titleTrimmed, "", rawInput)
		}
		// Codex emits remote MCP calls as kind="execute", title="<server>: <tool>",
		// meta={}, and rawInput strictly containing {"server","tool","arguments"}.
		if (normKind == "" || normKind == "other" || normKind == "execute") && strings.Contains(titleTrimmed, ": ") {
			return extractCodexMCPIdentity(titleTrimmed, rawInput)
		}
		return "", "", false
	}
	var s, t string
	if rest, found := strings.CutPrefix(candidate, "mcp__"); found {
		var split bool
		s, t, split = strings.Cut(rest, "__")
		if !split {
			return "", "", false
		}
	} else if rest, found := strings.CutPrefix(candidate, "mcp:"); found {
		var split bool
		s, t, split = strings.Cut(rest, ":")
		if !split {
			return "", "", false
		}
	} else {
		return "", "", false
	}
	if !mcpServerIDPattern.MatchString(s) || !mcpToolIDPattern.MatchString(t) {
		return "", "", false
	}
	return s, t, true
}

func (s *RunState) handlePermissionRequest(msg WireMessage) error {
	if s.Conn == nil {
		return fmt.Errorf("%s permission request has no ACP connection", s.shortName())
	}
	if !HasID(msg.ID) {
		return fmt.Errorf("%s permission request has no JSON-RPC id", s.shortName())
	}
	var params permissionRequestParams
	if err := json.Unmarshal(msg.Params, &params); err != nil {
		return s.Conn.RespondError(msg.ID, -32602, "malformed permission request")
	}
	if params.SessionID != "" && s.SessionID != "" && params.SessionID != s.SessionID && !s.IsKnownChildSession(params.SessionID) {
		_ = s.Conn.Respond(msg.ID, CancelledPermissionOutcome())
		return fmt.Errorf("%s permission request referenced foreign session %q", s.shortName(), params.SessionID)
	}

	filtered := FilterPermissionOptions(params.Options, s.PermissionCeiling, s.EffectivePermissionMode)
	allowOption := PickPermissionOption(filtered, true)
	denyOption := PickPermissionOption(filtered, false)
	if denyOption == "" {
		denyOption = PickPermissionOption(params.Options, false)
	}

	kind := params.ToolCall.Kind
	title := params.ToolCall.Title
	meta := params.ToolCall.Meta
	rawInput := params.ToolCall.RawInput
	isParentSession := params.SessionID == "" || s.SessionID == "" || params.SessionID == s.SessionID
	if id := strings.TrimSpace(params.ToolCall.ToolCallID); isParentSession && id != "" && s.toolCalls != nil {
		if snap, ok := s.toolCalls[id]; ok {
			if strings.TrimSpace(kind) == "" {
				kind = snap.Kind
			}
			if strings.TrimSpace(title) == "" {
				title = snap.Title
			}
			if len(meta) == 0 && len(snap.Meta) > 0 {
				meta = snap.Meta
			}
			if isJSONEmptyOrNull(rawInput) && !isJSONEmptyOrNull(snap.RawInput) {
				rawInput = snap.RawInput
			}
		}
	}

	// Pre-approved remote MCP tools run without asking a human, except when
	// Plan Mode is active where only explicitly safe read/plan-control tools auto-approve.
	if allowOption != "" && s.MCPPolicy.Allows(kind, title, meta, rawInput) {
		if !s.isPlanMode() || isPlanModeReadOnlyMCPTool(kind, title, meta, rawInput) {
			return s.respondPermission(msg.ID, true, allowOption, denyOption)
		}
	}

	if s.Permissions == nil || allowOption == "" {
		return s.respondPermission(msg.ID, false, allowOption, denyOption)
	}

	var reqOptions []harness.PermissionOption
	if len(filtered) > 0 {
		reqOptions = make([]harness.PermissionOption, len(filtered))
		for i, opt := range filtered {
			reqOptions[i] = harness.PermissionOption{
				OptionID: s.redactText(opt.OptionID),
				Name:     s.redactText(opt.Name),
				Kind:     s.redactText(opt.Kind),
			}
		}
	}

	tool := normalizePermissionToolName(s.redactText(FirstNonEmpty(title, kind, "Tool")))
	input := BoundedPermissionInput(json.RawMessage(s.redactText(string(rawInput))))
	permSessionID := FirstNonEmpty(params.SessionID, s.SessionID)
	req := harness.PermissionRequest{
		ID:      StablePermissionID(s.AttemptID, permSessionID, params.ToolCall.ToolCallID, tool),
		Tool:    tool,
		Input:   input,
		Options: reqOptions,
	}

	ctx := s.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	permCtx, cancelPerm := context.WithCancel(ctx)
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	if s.Conn != nil {
		connDone := s.Conn.Done()
		go func() {
			select {
			case <-connDone:
				cancelPerm()
			case <-stopWatch:
			}
		}()
	}
	verdict, err := s.Permissions.AskPermission(permCtx, req)
	permErr := permCtx.Err()
	cancelPerm()
	if permErr != nil {
		_ = s.Conn.Respond(msg.ID, CancelledPermissionOutcome())
		return permErr
	}
	if err == nil && verdict.OptionID != "" {
		for _, opt := range filtered {
			if opt.OptionID == verdict.OptionID {
				optAllow, optKnown := harness.ClassifyPermissionOptionKind(opt.Kind)
				if !optKnown || optAllow != verdict.Allow {
					return s.Conn.Respond(msg.ID, CancelledPermissionOutcome())
				}
				return s.Conn.Respond(msg.ID, map[string]any{
					"outcome": map[string]any{
						"outcome":  "selected",
						"optionId": opt.OptionID,
					},
				})
			}
		}
		// Never silently fall back to a different allow option when the caller
		// requested a specific optionID that is unavailable or filtered out.
		return s.Conn.Respond(msg.ID, CancelledPermissionOutcome())
	}
	allow := err == nil && verdict.Allow
	return s.respondPermission(msg.ID, allow, allowOption, denyOption)
}

func (s *RunState) isPlanMode() bool {
	return strings.EqualFold(strings.TrimSpace(s.EffectivePermissionMode), harness.PermissionModePlan)
}

func isPlanModeReadOnlyMCPTool(kind, title string, meta map[string]any, rawInput json.RawMessage) bool {
	server, tool, ok := extractMCPToolIdentity(kind, title, meta, rawInput)
	if !ok {
		return false
	}
	t := strings.ToLower(strings.TrimSpace(tool))
	if server == "platform" && (t == "present_plan" || t == "exit_plan_mode" || t == "ask_user") {
		return true
	}
	return isReadOnlyToolName(t)
}

func isReadOnlyToolName(name string) bool {
	t := strings.ToLower(strings.TrimSpace(name))
	if t == "" {
		return false
	}
	tokens := strings.FieldsFunc(t, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
	if len(tokens) == 0 {
		return false
	}
	for _, tok := range tokens {
		switch tok {
		case "create", "update", "delete", "remove", "purge", "drop", "truncate",
			"write", "edit", "replace", "patch", "modify", "mutate", "put", "post",
			"exec", "execute", "run", "apply", "merge", "deploy", "sync", "reset",
			"rebuild", "clear", "revoke", "send", "trigger", "set", "approve", "grant",
			"insert", "upsert", "add", "append", "rename", "move", "copy", "close",
			"cancel", "kill", "stop", "start", "restart", "publish", "push", "commit":
			return false
		}
	}
	switch tokens[0] {
	case "get", "list", "read", "search", "find", "inspect", "describe", "show", "view", "lookup":
		return true
	}
	return false
}

const (
	maxPermissionOptions         = 8
	maxPermissionOptionIDBytes   = 128
	maxPermissionOptionNameBytes = 160
	maxPermissionOptionKindBytes = 32
)

func normalizeOptionFilterText(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	replacer := strings.NewReplacer(
		"\u2019", "'",
		"\u2018", "'",
	)
	s = replacer.Replace(s)
	tokens := strings.FieldsFunc(s, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '\'')
	})
	return strings.Join(tokens, " ")
}

func hasAnySubstring(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func hasWordPhrase(field, phrase string) bool {
	if field == "" {
		return false
	}
	return strings.Contains(" "+field+" ", " "+phrase+" ")
}

func anyFieldHasWordPhrase(fields []string, phrases ...string) bool {
	for _, f := range fields {
		for _, p := range phrases {
			if hasWordPhrase(f, p) {
				return true
			}
		}
	}
	return false
}

func anyFieldHasSubstring(fields []string, needles ...string) bool {
	for _, f := range fields {
		if hasAnySubstring(f, needles...) {
			return true
		}
	}
	return false
}

// FilterPermissionOptions removes ACP permission choices that clear conversation
// context (breaking session/resume continuity) or escalate past the configured
// ceiling (and effective mode when tighter than bypassPermissions).
func FilterPermissionOptions(options []PermissionOption, ceiling string, effectiveMode ...string) []PermissionOption {
	if len(options) == 0 {
		return nil
	}
	var eff string
	if len(effectiveMode) > 0 {
		eff = strings.TrimSpace(effectiveMode[0])
	}
	seen := make(map[string]struct{}, len(options))
	out := make([]PermissionOption, 0, min(len(options), maxPermissionOptions))
	for _, opt := range options {
		if len(out) >= maxPermissionOptions {
			break
		}
		rawID := strings.TrimSpace(opt.OptionID)
		if rawID == "" || len(rawID) > maxPermissionOptionIDBytes {
			// Reject oversized option IDs instead of truncating and corrupting them.
			continue
		}
		if _, dup := seen[rawID]; dup {
			continue
		}
		rawName := strings.TrimSpace(opt.Name)
		rawKind := strings.TrimSpace(opt.Kind)

		normID := normalizeOptionFilterText(rawID)
		normName := normalizeOptionFilterText(rawName)
		normKind := normalizeOptionFilterText(rawKind)
		fields := []string{normID, normName, normKind}

		// Clear-context plan-exit options break ACP session/load & session/resume.
		if anyFieldHasWordPhrase(fields, "exit plan clear", "clear context") {
			continue
		}
		if ceiling != harness.PermissionModeBypass {
			if anyFieldHasSubstring(fields,
				"bypass",
				"dontask",
				"fullaccess",
				"yolo",
				"unrestricted",
				"autoapprove",
				"dangerously",
				"skip permissions",
			) || anyFieldHasWordPhrase(fields,
				"dont ask",
				"don't ask",
				"full access",
				"auto approve",
				"allow all",
				"skip permission",
				"trust all",
			) {
				continue
			}
		}
		if eff == harness.PermissionModePlan || eff == harness.PermissionModeDefault {
			if normKind == "allow always" || normKind == "always allow" ||
				anyFieldHasWordPhrase([]string{normID, normName}, "allow always", "always allow") ||
				anyFieldHasSubstring(fields, "allowalways", "alwaysallow") {
				continue
			}
		}
		seen[rawID] = struct{}{}
		out = append(out, PermissionOption{
			OptionID: rawID,
			Name:     strings.TrimSpace(harness.TruncateUTF8(rawName, maxPermissionOptionNameBytes, "")),
			Kind:     strings.TrimSpace(harness.TruncateUTF8(rawKind, maxPermissionOptionKindBytes, "")),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *RunState) respondPermission(id json.RawMessage, allow bool, allowOption, denyOption string) error {
	optionID := denyOption
	if allow {
		optionID = allowOption
	}
	if optionID == "" {
		return s.Conn.Respond(id, CancelledPermissionOutcome())
	}
	return s.Conn.Respond(id, map[string]any{
		"outcome": map[string]any{
			"outcome":  "selected",
			"optionId": optionID,
		},
	})
}

// CancelledPermissionOutcome encodes the ACP cancelled permission outcome.
func CancelledPermissionOutcome() map[string]any {
	return map[string]any{
		"outcome": map[string]any{
			"outcome": "cancelled",
		},
	}
}

// PickPermissionOption picks the best allow or deny option from ACP options,
// preferring single-use (_once) options over persistent (_always) options.
func PickPermissionOption(options []PermissionOption, wantAllow bool) string {
	// Pass 1: prefer one-time options.
	for _, opt := range options {
		kind := strings.ToLower(strings.TrimSpace(opt.Kind))
		if wantAllow && kind == "allow_once" {
			return opt.OptionID
		}
		if !wantAllow && (kind == "reject_once" || kind == "deny_once") {
			return opt.OptionID
		}
	}
	// Pass 2: fall back to any matching kind.
	for _, opt := range options {
		kind := strings.ToLower(strings.TrimSpace(opt.Kind))
		if wantAllow && (kind == "allow_always" || strings.HasPrefix(kind, "allow")) {
			return opt.OptionID
		}
		if !wantAllow && (kind == "reject_always" || strings.HasPrefix(kind, "reject") || strings.HasPrefix(kind, "deny")) {
			return opt.OptionID
		}
	}
	// Pass 3: fall back to option display name.
	for _, opt := range options {
		name := normalizeOptionFilterText(opt.Name)
		if wantAllow && hasWordPhrase(name, "allow") &&
			!hasWordPhrase(name, "don't allow") &&
			!hasWordPhrase(name, "dont allow") &&
			!hasWordPhrase(name, "do not allow") &&
			!hasWordPhrase(name, "never allow") &&
			!hasWordPhrase(name, "cannot allow") &&
			!hasWordPhrase(name, "can't allow") &&
			!hasWordPhrase(name, "cant allow") &&
			!hasWordPhrase(name, "won't allow") &&
			!hasWordPhrase(name, "wont allow") &&
			!hasWordPhrase(name, "not allow") &&
			!hasWordPhrase(name, "disallow") {
			return opt.OptionID
		}
		if !wantAllow && (hasWordPhrase(name, "deny") || hasWordPhrase(name, "reject")) {
			return opt.OptionID
		}
	}
	return ""
}

// BoundedPermissionInput trims tool rawInput to harness.MaxPermissionInputBytes on a rune boundary.
func BoundedPermissionInput(raw json.RawMessage) string {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return ""
	}
	return harness.TruncateUTF8(text, harness.MaxPermissionInputBytes, "…[truncated]")
}

// StablePermissionID returns a deterministic permission request ID for one tool call.
func StablePermissionID(attemptID, sessionID, toolCallID, tool string) string {
	digest := sha256.Sum256([]byte(attemptID + "\x00" + sessionID + "\x00" + toolCallID + "\x00" + tool))
	return "permission-" + hex.EncodeToString(digest[:])
}
