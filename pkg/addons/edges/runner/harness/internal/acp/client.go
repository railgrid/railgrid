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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// Capabilities summarizes the ACP v1 server capabilities reported on initialize.
type Capabilities struct {
	LoadSession             bool
	ResumeSession           bool
	CloseSession            bool
	SessionOptions          bool
	AuthStatus              bool
	MCPHTTP                 bool
	Steering                bool
	SystemPrompt            bool
	AntigravitySystemPrompt bool
}

// SupportsSystemPrompt reports whether the server advertised a native
// systemPrompt channel (standard sessionCapabilities.systemPrompt or
// Antigravity's _meta.antigravity.systemPrompt.append).
func (c Capabilities) SupportsSystemPrompt() bool {
	return c.SystemPrompt || c.AntigravitySystemPrompt
}

// BuildSystemAndUserPrompts splits Railgrid's system prompt and clarification
// protocol between the native ACP systemPrompt channel (when advertised) and
// a legacy user-prompt fallback (for older ACP servers).
func BuildSystemAndUserPrompts(caps Capabilities, systemPrompt, userInstructions string) (sysPrompt, userPrompt string) {
	var sysParts []string
	if s := strings.TrimSpace(systemPrompt); s != "" {
		sysParts = append(sysParts, s)
	}
	if p := strings.TrimSpace(ClarificationPreamble); p != "" {
		sysParts = append(sysParts, p)
	}
	if caps.SupportsSystemPrompt() {
		return strings.Join(sysParts, "\n\n"), userInstructions
	}
	if len(sysParts) == 0 {
		return "", userInstructions
	}
	var fallback []string
	if s := strings.TrimSpace(systemPrompt); s != "" {
		fallback = append(fallback, "[standing instructions]\n"+s)
	}
	if p := strings.TrimSpace(ClarificationPreamble); p != "" {
		fallback = append(fallback, p)
	}
	fallback = append(fallback, userInstructions)
	return "", strings.Join(fallback, "\n\n")
}

func hasCapability(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte("false"))
}

// ParseCapabilities extracts agentCapabilities from an ACP initialize result.
func ParseCapabilities(raw json.RawMessage) Capabilities {
	if len(raw) == 0 {
		return Capabilities{}
	}
	var resp struct {
		AgentCapabilities struct {
			LoadSession         bool `json:"loadSession"`
			SessionCapabilities struct {
				Resume       json.RawMessage `json:"resume"`
				Close        json.RawMessage `json:"close"`
				Options      json.RawMessage `json:"options"`
				SystemPrompt json.RawMessage `json:"systemPrompt"`
			} `json:"sessionCapabilities"`
			Auth struct {
				Status json.RawMessage `json:"status"`
			} `json:"auth"`
			MCPCapabilities struct {
				HTTP bool `json:"http"`
			} `json:"mcpCapabilities"`
			Meta struct {
				Steering struct {
					Supported bool `json:"supported"`
				} `json:"steering"`
				Antigravity struct {
					SystemPrompt struct {
						Append bool `json:"append"`
					} `json:"systemPrompt"`
				} `json:"antigravity"`
			} `json:"_meta"`
		} `json:"agentCapabilities"`
		Meta struct {
			Steering struct {
				Supported bool `json:"supported"`
			} `json:"steering"`
		} `json:"_meta"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return Capabilities{}
	}
	ac := resp.AgentCapabilities
	return Capabilities{
		LoadSession:             ac.LoadSession,
		ResumeSession:           hasCapability(ac.SessionCapabilities.Resume),
		CloseSession:            hasCapability(ac.SessionCapabilities.Close),
		SessionOptions:          hasCapability(ac.SessionCapabilities.Options),
		AuthStatus:              hasCapability(ac.Auth.Status),
		MCPHTTP:                 ac.MCPCapabilities.HTTP,
		Steering:                resp.Meta.Steering.Supported || ac.Meta.Steering.Supported,
		SystemPrompt:            hasCapability(ac.SessionCapabilities.SystemPrompt),
		AntigravitySystemPrompt: ac.Meta.Antigravity.SystemPrompt.Append,
	}
}

// InitializeParams builds an ACP v1 initialize request payload.
func InitializeParams(clientCapabilities map[string]any) map[string]any {
	if clientCapabilities == nil {
		clientCapabilities = map[string]any{}
	}
	return map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": clientCapabilities,
		"clientInfo": map[string]string{
			"name":    "railgrid-runner",
			"version": "0.1.0",
		},
	}
}

// OpenSessionParams configures session/new, session/resume, or session/load.
type OpenSessionParams struct {
	SessionID    string
	Cwd          string
	MCPServers   []map[string]any
	Meta         map[string]any
	SystemPrompt string
}

// OpenSession creates a new session or resumes/loads an existing one.
// When resuming:
//   - Prefers session/resume when caps.ResumeSession is true (or when neither
//     resume nor load is advertised, matching older ACP servers like agy).
//   - Falls back to session/load when only caps.LoadSession is advertised,
//     suppressing session/update replay notifications until session/load returns
//     so historical messages are not duplicated into the runner journal.
func OpenSession(
	ctx context.Context,
	conn *Conn,
	caps Capabilities,
	params OpenSessionParams,
	handle func(WireMessage) error,
) (WireMessage, error) {
	mcpServers := params.MCPServers
	if mcpServers == nil {
		mcpServers = []map[string]any{}
	}
	wire := map[string]any{
		"cwd":        params.Cwd,
		"mcpServers": mcpServers,
	}
	var meta map[string]any
	if len(params.Meta) > 0 {
		meta = make(map[string]any, len(params.Meta)+1)
		for k, v := range params.Meta {
			meta[k] = v
		}
	}
	if sysPrompt := strings.TrimSpace(params.SystemPrompt); sysPrompt != "" {
		if caps.SystemPrompt {
			wire["systemPrompt"] = map[string]any{
				"mode":    "append",
				"content": []map[string]any{{"type": "text", "text": sysPrompt}},
			}
		} else if caps.AntigravitySystemPrompt {
			if meta == nil {
				meta = map[string]any{}
			}
			agyCopy := map[string]any{}
			if existing, ok := meta["antigravity"].(map[string]any); ok {
				for k, v := range existing {
					agyCopy[k] = v
				}
			}
			agyCopy["systemPrompt"] = map[string]any{"append": sysPrompt}
			meta["antigravity"] = agyCopy
		}
	}
	if len(meta) > 0 {
		wire["_meta"] = meta
	}
	if params.SessionID == "" {
		return conn.Call(ctx, "session/new", wire, handle)
	}
	wire["sessionId"] = params.SessionID
	if !caps.ResumeSession && caps.LoadSession {
		// Suppress history replay emitted during session/load, except matching session_info_update.
		suppressReplay := func(msg WireMessage) error {
			if msg.Method == "session/update" && !isSessionInfoUpdateFor(msg.Params, params.SessionID) {
				return nil
			}
			if handle != nil {
				return handle(msg)
			}
			if HasID(msg.ID) {
				return conn.RespondError(msg.ID, -32601, "method not supported during session/load")
			}
			return nil
		}
		return conn.Call(ctx, "session/load", wire, suppressReplay)
	}
	return conn.Call(ctx, "session/resume", wire, handle)
}

func isSessionInfoUpdateFor(raw json.RawMessage, sessionID string) bool {
	var params struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string `json:"sessionUpdate"`
			Type          string `json:"type"`
		} `json:"update"`
	}
	if json.Unmarshal(raw, &params) != nil {
		return false
	}
	if FirstNonEmpty(params.Update.SessionUpdate, params.Update.Type) != "session_info_update" {
		return false
	}
	return params.SessionID == "" || sessionID == "" || params.SessionID == sessionID
}

// SetConfigOption calls session/set_config_option for one configId/value pair.
func SetConfigOption(
	ctx context.Context,
	conn *Conn,
	sessionID, configID, value string,
	handle func(WireMessage) error,
) (WireMessage, error) {
	return conn.Call(ctx, "session/set_config_option", map[string]any{
		"sessionId": sessionID,
		"configId":  configID,
		"value":     value,
	}, handle)
}

// ExtractSessionID reads sessionId from a session/new or session/resume response.
func ExtractSessionID(raw json.RawMessage) string {
	var resp struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return ""
	}
	return strings.TrimSpace(resp.SessionID)
}

// ConfigOptionEntry aliases harness.ConfigOptionEntry.
type ConfigOptionEntry = harness.ConfigOptionEntry

// ConfigOption aliases harness.ConfigOption.
type ConfigOption = harness.ConfigOption

// IsModelOrEffortConfigOption reports whether opt is a model or reasoning/effort selector
// handled separately from generic composer config options.
func IsModelOrEffortConfigOption(id, category string) bool {
	normID := strings.ToLower(strings.TrimSpace(id))
	normCat := strings.ToLower(strings.TrimSpace(category))
	if normCat == "model" || normCat == "thought_level" {
		return true
	}
	switch normID {
	case "model", "effort", "reasoning_effort", "thinking_level":
		return true
	default:
		return false
	}
}

// NonModelConfigOptions returns a deep copy of opts excluding model and
// reasoning/effort selectors.
func NonModelConfigOptions(opts []ConfigOption) []ConfigOption {
	if len(opts) == 0 {
		return nil
	}
	out := make([]ConfigOption, 0, len(opts))
	for _, opt := range opts {
		if IsModelOrEffortConfigOption(opt.ID, opt.Category) {
			continue
		}
		cp := opt
		if len(opt.Options) > 0 {
			cp.Options = append([]ConfigOptionEntry(nil), opt.Options...)
		}
		out = append(out, cp)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// HasConfigOptionKey reports whether desired contains a non-empty entry whose
// trimmed key matches target case-insensitively.
func HasConfigOptionKey(desired map[string]string, target string) bool {
	for k, v := range desired {
		if strings.EqualFold(strings.TrimSpace(k), target) && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// ValueExceedsPermissionCeiling reports whether a config option value, label,
// or description represents a bypass / full-access privilege exceeding ceiling.
func ValueExceedsPermissionCeiling(value, name, description, ceiling string) bool {
	if ceiling == harness.PermissionModeBypass {
		return false
	}
	fields := []string{
		normalizeOptionFilterText(value),
		normalizeOptionFilterText(name),
		normalizeOptionFilterText(description),
	}
	return valueExceedsPermissionCeiling(fields, ceiling)
}

// FilterConfigOptions returns a deep copy of opts with any selectable values
// exceeding ceiling removed (when ceiling != bypassPermissions).
func FilterConfigOptions(opts []ConfigOption, ceiling string) []ConfigOption {
	if len(opts) == 0 {
		return nil
	}
	out := make([]ConfigOption, 0, len(opts))
	for _, opt := range opts {
		cp := opt
		if len(opt.Options) > 0 {
			filtered := make([]ConfigOptionEntry, 0, len(opt.Options))
			for _, entry := range opt.Options {
				if ValueExceedsPermissionCeiling(entry.Value, entry.Name, entry.Description, ceiling) {
					continue
				}
				filtered = append(filtered, entry)
			}
			cp.Options = filtered
			if cp.CurrentValue != "" && !slices.ContainsFunc(filtered, func(e ConfigOptionEntry) bool {
				return e.Value == cp.CurrentValue
			}) {
				if ValueExceedsPermissionCeiling(cp.CurrentValue, "", "", ceiling) {
					cp.CurrentValue = ""
				}
			}
		} else if cp.CurrentValue != "" && ValueExceedsPermissionCeiling(cp.CurrentValue, "", "", ceiling) {
			cp.CurrentValue = ""
		}
		out = append(out, cp)
	}
	return out
}

// ValidateConfigOptionValue validates that setting configID to value does not
// exceed ceiling and, when configID is present in opts with enumerated choices,
// matches one of the allowed choices after ceiling filtering.
func ValidateConfigOptionValue(opts []ConfigOption, configID, value, ceiling string) error {
	id := strings.TrimSpace(configID)
	val := strings.TrimSpace(value)
	if id == "" || val == "" {
		return errors.New("configId and value are required")
	}
	if opt, ok := FindConfigOption(opts, id, ""); ok {
		if IsModelOrEffortConfigOption(opt.ID, opt.Category) {
			return nil
		}
		for _, entry := range opt.Options {
			if entry.Value == val {
				if ValueExceedsPermissionCeiling(entry.Value, entry.Name, entry.Description, ceiling) {
					return fmt.Errorf("%w: %q exceeds edge ceiling %q", harness.ErrPermissionCeilingExceeded, val, ceiling)
				}
				return nil
			}
		}
		if ValueExceedsPermissionCeiling(val, "", "", ceiling) {
			return fmt.Errorf("%w: %q exceeds edge ceiling %q", harness.ErrPermissionCeilingExceeded, val, ceiling)
		}
		if len(opt.Options) > 0 {
			return fmt.Errorf("value %q is not advertised for config option %q", val, id)
		}
		return nil
	}
	if IsModelOrEffortConfigOption(id, "") {
		return nil
	}
	if ValueExceedsPermissionCeiling(val, "", "", ceiling) {
		return fmt.Errorf("%w: %q exceeds edge ceiling %q", harness.ErrPermissionCeilingExceeded, val, ceiling)
	}
	return nil
}

// ExtractConfigOptions parses configOptions from session/new, session/resume,
// session/load, or session/options responses, tolerating non-string currentValue
// (e.g. boolean options) and flattening grouped select options.
func ExtractConfigOptions(raw json.RawMessage) []ConfigOption {
	if len(raw) == 0 {
		return nil
	}
	var resp struct {
		ConfigOptions []json.RawMessage `json:"configOptions"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return nil
	}
	out := make([]ConfigOption, 0, len(resp.ConfigOptions))
	for _, elem := range resp.ConfigOptions {
		var opt struct {
			ID           string            `json:"id"`
			Name         string            `json:"name"`
			Category     string            `json:"category,omitempty"`
			Type         string            `json:"type,omitempty"`
			CurrentValue json.RawMessage   `json:"currentValue,omitempty"`
			Options      []json.RawMessage `json:"options,omitempty"`
		}
		if json.Unmarshal(elem, &opt) != nil || opt.ID == "" {
			continue
		}
		co := ConfigOption{
			ID:       opt.ID,
			Name:     opt.Name,
			Category: opt.Category,
			Type:     opt.Type,
		}
		if cv := bytes.TrimSpace(opt.CurrentValue); len(cv) > 0 && !bytes.Equal(cv, []byte("null")) {
			var asStr string
			if json.Unmarshal(cv, &asStr) == nil {
				co.CurrentValue = asStr
			} else {
				co.CurrentValue = string(cv)
			}
		}
		for _, rawEntry := range opt.Options {
			var flat ConfigOptionEntry
			if json.Unmarshal(rawEntry, &flat) == nil && flat.Value != "" {
				co.Options = append(co.Options, flat)
				continue
			}
			var grp struct {
				Options []ConfigOptionEntry `json:"options"`
			}
			if json.Unmarshal(rawEntry, &grp) == nil && len(grp.Options) > 0 {
				for _, ge := range grp.Options {
					if ge.Value != "" {
						co.Options = append(co.Options, ge)
					}
				}
			}
		}
		out = append(out, co)
	}
	return out
}

// AvailableCommand represents one slash command advertised by an ACP server.
type AvailableCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	InputHint   string `json:"inputHint,omitempty"`
}

// ExtractAvailableCommands parses availableCommands from session/new,
// session/resume, session/load, or available_commands_update payloads.
func ExtractAvailableCommands(raw json.RawMessage) []AvailableCommand {
	cmds, _ := ExtractAvailableCommandsPresent(raw)
	if len(cmds) == 0 {
		return nil
	}
	return cmds
}

// ExtractAvailableCommandsPresent behaves like ExtractAvailableCommands but also
// reports whether the payload explicitly contained an availableCommands array
// (distinguishing an explicit empty [] from a missing or malformed field).
func ExtractAvailableCommandsPresent(raw json.RawMessage) ([]AvailableCommand, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var resp struct {
		AvailableCommands *[]struct {
			Name        string `json:"name"`
			Description string `json:"description,omitempty"`
			Input       *struct {
				Hint string `json:"hint,omitempty"`
			} `json:"input,omitempty"`
		} `json:"availableCommands"`
	}
	if json.Unmarshal(raw, &resp) != nil || resp.AvailableCommands == nil {
		return nil, false
	}
	out := make([]AvailableCommand, 0, len(*resp.AvailableCommands))
	for _, cmd := range *resp.AvailableCommands {
		name := strings.TrimSpace(cmd.Name)
		if name == "" {
			continue
		}
		entry := AvailableCommand{
			Name:        name,
			Description: strings.TrimSpace(cmd.Description),
		}
		if cmd.Input != nil {
			entry.InputHint = strings.TrimSpace(cmd.Input.Hint)
		}
		out = append(out, entry)
	}
	return out, true
}

// FindConfigOption looks up a ConfigOption by exact id or category.
func FindConfigOption(options []ConfigOption, id, category string) (ConfigOption, bool) {
	for _, opt := range options {
		if id != "" && opt.ID == id {
			return opt, true
		}
	}
	if category != "" {
		for _, opt := range options {
			if opt.Category == category {
				return opt, true
			}
		}
	}
	return ConfigOption{}, false
}

// AuthState values returned by ProbeAuthStatus.
const (
	AuthStateAuthenticated   = "authenticated"
	AuthStateUnauthenticated = "unauthenticated"
	AuthStateUnknown         = "unknown"
)

// authStatusUnknownBackoffs paces retries when an ACP server initially answers
// {"state":"unknown"} while its async account read settles (e.g. codex-acp's
// 100ms AUTH_STATUS_QUERY_TIMEOUT_MS).
var authStatusUnknownBackoffs = []time.Duration{
	150 * time.Millisecond,
	250 * time.Millisecond,
	350 * time.Millisecond,
	500 * time.Millisecond,
	750 * time.Millisecond,
	time.Second,
}

// ProbeAuthStatus queries the ACP auth/status RPC and returns a normalized state.
// definitive is false when the server does not implement auth/status or the
// probe encountered a transient error.
func ProbeAuthStatus(ctx context.Context, conn *Conn) (state string, definitive bool, err error) {
	for attempt := 0; ; attempt++ {
		resp, callErr := conn.Call(ctx, "auth/status", map[string]any{}, nil)
		if callErr != nil {
			if IsRPCMethodNotFound(callErr) {
				return AuthStateUnknown, false, callErr
			}
			if IsAuthRPCError(callErr) {
				return AuthStateUnauthenticated, true, nil
			}
			return AuthStateUnknown, false, callErr
		}
		var parsed struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(resp.Result, &parsed); err != nil {
			return AuthStateUnknown, false, err
		}
		stateNorm := strings.ToLower(strings.TrimSpace(parsed.State))
		switch stateNorm {
		case AuthStateAuthenticated:
			return AuthStateAuthenticated, true, nil
		case AuthStateUnauthenticated:
			return AuthStateUnauthenticated, true, nil
		case "", AuthStateUnknown:
		default:
			return AuthStateUnknown, false, nil
		}
		if attempt >= len(authStatusUnknownBackoffs) {
			return AuthStateUnknown, false, nil
		}
		timer := time.NewTimer(authStatusUnknownBackoffs[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return AuthStateUnknown, false, ctx.Err()
		case <-timer.C:
		}
	}
}

// ProbeSessionOptions calls ACP session/options to inspect models, efforts, and
// modes without creating a persisted session.
func ProbeSessionOptions(ctx context.Context, conn *Conn, cwd string, meta map[string]any) (json.RawMessage, error) {
	params := map[string]any{"cwd": cwd}
	if len(meta) > 0 {
		params["_meta"] = meta
	}
	resp, err := conn.Call(ctx, "session/options", params, nil)
	if err != nil {
		return nil, err
	}
	return resp.Result, nil
}

// ProbeSessionOptionsWithFallback calls ACP session/options when advertised, and
// if unavailable while sessionCapabilities.close is advertised, falls back to a
// short-lived session/new + session/close handshake to read advertised
// configOptions before turn 1.
func ProbeSessionOptionsWithFallback(ctx context.Context, conn *Conn, caps Capabilities, cwd string, meta map[string]any) (json.RawMessage, error) {
	if !caps.SessionOptions && !caps.CloseSession {
		return nil, errors.New("server does not advertise session/options or session/close")
	}
	var raw json.RawMessage
	var err error
	if caps.SessionOptions {
		raw, err = ProbeSessionOptions(ctx, conn, cwd, meta)
		if err == nil || !IsRPCMethodNotFound(err) || !caps.CloseSession {
			return raw, err
		}
	}
	probeCtx, cancelProbe := context.WithTimeout(ctx, 5*time.Second)
	defer cancelProbe()
	params := map[string]any{
		"cwd":        cwd,
		"mcpServers": []map[string]any{},
	}
	if len(meta) > 0 {
		params["_meta"] = meta
	}
	resp, newErr := conn.Call(probeCtx, "session/new", params, nil)
	if newErr != nil {
		return nil, newErr
	}
	if sid := ExtractSessionID(resp.Result); sid != "" {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_, _ = conn.Call(closeCtx, "session/close", map[string]any{"sessionId": sid}, nil)
		cancel()
	}
	return resp.Result, nil
}

// IsAuthRPCError reports whether err indicates missing or invalid authentication.
func IsAuthRPCError(err error) bool {
	var target *RPCError
	if !errors.As(err, &target) {
		return false
	}
	if target.Code == -32000 || target.Code == 401 || target.Code == 403 {
		return true
	}
	msg := strings.ToLower(target.Message)
	return strings.Contains(msg, "auth") || strings.Contains(msg, "login") || strings.Contains(msg, "unauthorized")
}

// IsAuthOutput reports whether CLI output indicates missing or expired authentication.
func IsAuthOutput(out []byte) bool {
	msg := strings.ToLower(string(out))
	for _, phrase := range []string{
		"not logged in",
		"unauthenticated",
		"unauthorized",
		"authentication required",
		"authentication failed",
		"login required",
		"sign in",
		"expired token",
		"invalid api key",
	} {
		if strings.Contains(msg, phrase) {
			return true
		}
	}
	return false
}

// IsMissingSessionError reports whether err indicates the requested session does not exist.
func IsMissingSessionError(err error) bool {
	var target *RPCError
	if !errors.As(err, &target) {
		return false
	}
	if target.Code == -32002 {
		return true
	}
	msg := strings.ToLower(target.Message)
	return strings.Contains(msg, "session") && (strings.Contains(msg, "not found") || strings.Contains(msg, "unknown") || strings.Contains(msg, "missing"))
}
