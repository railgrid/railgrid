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
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
	runnerharness "github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	// SessionModePlan is the Session.Settings.mode value enabling built-in /plan mode.
	SessionModePlan = "plan"
	// PresentPlanToolName displays an inline Implementation Plan review card with a Proceed button.
	PresentPlanToolName = "present_plan"
	// ExitPlanModeToolName exits Plan Mode and unlocks execution tools for the session.
	ExitPlanModeToolName = "exit_plan_mode"

	maxPlanReviewTitleChars   = 80
	maxPlanReviewSummaryChars = 600
	maxPlanReviewSteps        = 16
	maxPlanReviewStepChars    = 200
)

var (
	mdFencedCodeRe   = regexp.MustCompile("(?s)```.*?```")
	mdLinkRe         = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	mdHeadingQuoteRe = regexp.MustCompile(`(?m)^\s{0,3}(?:#{1,6}|>)\s+`)
	mdListMarkerRe   = regexp.MustCompile(`(?m)^\s*(?:[-*+]|\d+\.)\s+`)
	mdInlineCodeRe   = regexp.MustCompile("`([^`]+)`")
	mdBoldItalicRe   = regexp.MustCompile(`\*\*\*([^*]+)\*\*\*`)
	mdBoldStarRe     = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	mdItalicStarRe   = regexp.MustCompile(`\*([^*]+)\*`)
)

func isWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

// stripUnderscoreEmphasis removes Markdown _italic_ and __bold__ delimiters
// only when bounded by non-word runes (so snake_case and __dunder__ stay intact).
func stripUnderscoreEmphasis(s, marker string) string {
	mlen := len(marker)
	var out strings.Builder
	out.Grow(len(s))
	i := 0
	for i < len(s) {
		if strings.HasPrefix(s[i:], marker) && !strings.HasPrefix(s[i:], marker+"_") {
			prevWord := false
			if i > 0 {
				var prev rune
				for _, r := range s[:i] {
					prev = r
				}
				prevWord = isWordRune(prev)
			}
			if !prevWord {
				start := i + mlen
				if start < len(s) && s[start] != ' ' && s[start] != '\t' && s[start] != '\n' && s[start] != '_' {
					end := -1
					for j := start; j+mlen <= len(s); j++ {
						if strings.HasPrefix(s[j:], marker) && !strings.HasPrefix(s[j:], marker+"_") && j > start {
							prevInner := s[j-1]
							if prevInner == ' ' || prevInner == '\t' || prevInner == '\n' {
								continue
							}
							afterWord := false
							if j+mlen < len(s) {
								for _, r := range s[j+mlen:] {
									afterWord = isWordRune(r)
									break
								}
							}
							if !afterWord {
								end = j
								break
							}
						}
					}
					if end > start {
						out.WriteString(s[start:end])
						i = end + mlen
						continue
					}
				}
			}
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func stripPlanMarkdown(raw string) string {
	s := mdFencedCodeRe.ReplaceAllString(raw, " ")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = mdHeadingQuoteRe.ReplaceAllString(s, "")
	s = mdListMarkerRe.ReplaceAllString(s, "")
	// Protect inline code spans across emphasis stripping so identifiers stay intact.
	var spans []string
	s = mdInlineCodeRe.ReplaceAllStringFunc(s, func(m string) string {
		idx := len(spans)
		spans = append(spans, m[1:len(m)-1])
		return fmt.Sprintf("\x00CODE%d\x00", idx)
	})
	// Loop star emphasis stripping so nested **bold *italic*** resolves cleanly.
	for range 3 {
		next := mdBoldItalicRe.ReplaceAllString(s, "$1")
		next = mdBoldStarRe.ReplaceAllString(next, "$1")
		next = mdItalicStarRe.ReplaceAllString(next, "$1")
		if next == s {
			break
		}
		s = next
	}
	s = stripUnderscoreEmphasis(s, "__")
	s = stripUnderscoreEmphasis(s, "_")
	for i, code := range spans {
		s = strings.ReplaceAll(s, fmt.Sprintf("\x00CODE%d\x00", i), code)
	}
	return strings.Join(strings.Fields(s), " ")
}

func sessionMode(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var parsed struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ""
	}
	if strings.TrimSpace(parsed.Mode) == SessionModePlan {
		return SessionModePlan
	}
	return ""
}

func planModeSystemPrompt() string {
	return strings.TrimSpace(`You are in Plan Mode.
- Inspect files, code, and workspace state freely using read-only tools to understand the task.
- Ask clarifying questions via ask_user when important requirements or trade-offs are ambiguous.
- Once your plan is ready, write the detailed plan clearly in your response AND call present_plan with a concise 1-3 sentence plain-text summary (no markdown or backticks) and optional steps so the user gets an interactive Implementation Plan approval card with a Proceed button.
- If the user asks a follow-up question in Plan Mode (for example "are you still in plan mode?"), answer directly while staying in Plan Mode. Do NOT call present_plan on a Q&A reply unless the user asks you to show the approval card again.
- If the user approves execution conversationally in chat (for example "go ahead", "looks good", "approved", "execute the plan", or "proceed, and also include X") or pivots directly to an implementation task, call exit_plan_mode FIRST and then carry out the approved work immediately.
- Do NOT edit files, create/delete resources, or run mutating commands while still in Plan Mode.`)
}

// clearSessionPlanMode removes "mode": "plan" from Session.Settings while
// preserving all other keys (e.g. reasoningEffortByModel, edgeWorkspace, project).
// Returns an error if ctx is already cancelled or the session read/update fails.
func (a *Adapter) clearSessionPlanMode(ctx context.Context, scope assistant.Scope, sessionID string) error {
	if a == nil || a.engine == nil || sessionID == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	syncCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	unlock := a.lockSessionProject(scope.Cluster, sessionID)
	defer unlock()
	current, err := a.engine.Session(syncCtx, scope, system("system"), sessionID)
	if err != nil {
		return fmt.Errorf("reading session %s to clear plan mode: %w", sessionID, err)
	}
	if sessionMode(current.Settings) != SessionModePlan {
		return nil
	}
	settings := map[string]any{}
	if len(current.Settings) > 0 {
		if err := json.Unmarshal(current.Settings, &settings); err != nil {
			return fmt.Errorf("parsing session %s settings: %w", sessionID, err)
		}
	}
	delete(settings, "mode")
	nextRaw, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("encoding session %s settings: %w", sessionID, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := a.engine.EditSession(syncCtx, scope, system("system"), sessionID, assistantstore.SessionUpdate{
		Settings: nextRaw,
	}); err != nil {
		return fmt.Errorf("updating session %s to clear plan mode: %w", sessionID, err)
	}
	return nil
}

func sessionConfigOptions(raw json.RawMessage) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	var parsed struct {
		Mode          string            `json:"mode"`
		ConfigOptions map[string]string `json:"configOptions"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil
	}
	out := make(map[string]string, len(parsed.ConfigOptions)+1)
	hasPlanValue := false
	for k, v := range parsed.ConfigOptions {
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if key == "" || val == "" || runnerharness.IsModelOrEffortConfigOption(key, "") {
			continue
		}
		out[key] = val
		if strings.EqualFold(val, SessionModePlan) {
			hasPlanValue = true
		}
	}
	// Preserve legacy settings.mode="plan" sessions on harness agents until
	// the session's configOptions are explicitly synced or changed.
	if strings.EqualFold(strings.TrimSpace(parsed.Mode), SessionModePlan) &&
		!runnerharness.HasConfigOptionKey(out, "mode") &&
		!hasPlanValue {
		out["mode"] = SessionModePlan
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// clampConfigOptionsForPermissionMode drops persisted non-model config option
// overrides whose values exceed maxPermissionMode so a stored mode (for
// example accept-edits written after exiting Plan Mode) can never escalate past
// the agent's configured autonomy posture.
func clampConfigOptionsForPermissionMode(opts map[string]string, maxPermissionMode string) map[string]string {
	if len(opts) == 0 {
		return nil
	}
	out := make(map[string]string, len(opts))
	for k, v := range opts {
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if key == "" || val == "" || runnerharness.IsModelOrEffortConfigOption(key, "") {
			continue
		}
		if runnerharness.ValueExceedsPermissionCeiling(val, "", "", maxPermissionMode) {
			continue
		}
		out[key] = val
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// syncSessionConfigOptions persists non-model ACP config option currentValues
// into Session.Settings.configOptions and cleans up any legacy settings.mode.
// Values that exceed maxPermissionMode are removed from Session.Settings so
// subsequent turns fall back cleanly to the agent's autonomy mode.
func (a *Adapter) syncSessionConfigOptions(ctx context.Context, scope assistant.Scope, sessionID string, opts []dispatch.ConfigOption, maxPermissionMode string) error {
	if a == nil || a.engine == nil || sessionID == "" || len(opts) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	desired := map[string]string{}
	disallowed := map[string]bool{}
	for _, opt := range opts {
		id := strings.TrimSpace(opt.ID)
		val := strings.TrimSpace(opt.CurrentValue)
		if id == "" || val == "" || runnerharness.IsModelOrEffortConfigOption(id, opt.Category) {
			continue
		}
		if runnerharness.ValueExceedsPermissionCeiling(val, "", "", maxPermissionMode) {
			disallowed[id] = true
			continue
		}
		desired[id] = val
	}
	if len(desired) == 0 && len(disallowed) == 0 {
		return nil
	}
	syncCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	unlock := a.lockSessionProject(scope.Cluster, sessionID)
	defer unlock()
	current, err := a.engine.Session(syncCtx, scope, system("system"), sessionID)
	if err != nil {
		return fmt.Errorf("reading session %s to sync configOptions: %w", sessionID, err)
	}
	settings := map[string]any{}
	if len(current.Settings) > 0 {
		if err := json.Unmarshal(current.Settings, &settings); err != nil {
			return fmt.Errorf("parsing session %s settings: %w", sessionID, err)
		}
	}
	existing := sessionConfigOptions(current.Settings)
	changed := false
	if _, hasLegacyMode := settings["mode"]; hasLegacyMode {
		delete(settings, "mode")
		changed = true
	}
	merged := map[string]string{}
	for k, v := range existing {
		if disallowed[k] {
			changed = true
			continue
		}
		merged[k] = v
	}
	for k, v := range desired {
		if merged[k] != v {
			merged[k] = v
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if len(merged) == 0 {
		delete(settings, "configOptions")
	} else {
		settings["configOptions"] = merged
	}
	nextRaw, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("encoding session %s settings: %w", sessionID, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := a.engine.EditSession(syncCtx, scope, system("system"), sessionID, assistantstore.SessionUpdate{
		Settings: nextRaw,
	}); err != nil {
		return fmt.Errorf("updating session %s configOptions: %w", sessionID, err)
	}
	return nil
}

// syncSessionModeConfigOption persists a current_mode_update value into
// Session.Settings.configOptions["mode"] (clamped to maxPermissionMode) and
// cleans up any legacy settings.mode.
func (a *Adapter) syncSessionModeConfigOption(ctx context.Context, scope assistant.Scope, sessionID, mode, maxPermissionMode string) error {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return nil
	}
	return a.syncSessionConfigOptions(ctx, scope, sessionID, []dispatch.ConfigOption{
		{ID: "mode", Category: "mode", CurrentValue: mode},
	}, maxPermissionMode)
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return strings.TrimSpace(string(runes[:max-1])) + "…"
}

func (a *Adapter) planModeTools(tc assistantengine.TurnContext, planExited *atomic.Bool) tools.Source {
	return tools.SourceFunc(func(context.Context, tools.TurnInfo) (tools.Set, error) {
		return tools.Set{
			Tools: []tools.Tool{
				{
					Name:        PresentPlanToolName,
					Description: "Present an inline Implementation Plan review card with a Proceed button so the user can review and approve your plan. Call once when your plan is ready, or again if the user explicitly asks to see the approval card again. Do not call on ordinary follow-up questions.",
					Schema: json.RawMessage(`{
						"type": "object",
						"required": ["summary"],
						"properties": {
							"title": { "type": "string", "description": "Optional short plain-text title (no markdown or backticks); defaults to 'Implementation Plan'." },
							"summary": { "type": "string", "description": "Concise 1-3 sentence plain-text summary (no markdown or backticks) of the proposed plan." },
							"steps": { "type": "array", "items": { "type": "string" }, "description": "Optional ordered list of brief plain-text step titles (no markdown or backticks)." }
						}
					}`),
					Effect:   assistant.ToolRead,
					Approval: tools.ApprovalNever,
					Exec: func(_ context.Context, raw json.RawMessage) (string, error) {
						var args struct {
							Title   string   `json:"title"`
							Summary string   `json:"summary"`
							Steps   []string `json:"steps"`
						}
						if err := json.Unmarshal(raw, &args); err != nil {
							return "", err
						}
						summary := truncateRunes(stripPlanMarkdown(args.Summary), maxPlanReviewSummaryChars)
						if summary == "" {
							return "", errors.New("present_plan requires a non-empty summary")
						}
						title := truncateRunes(stripPlanMarkdown(args.Title), maxPlanReviewTitleChars)
						if title == "" {
							title = "Implementation Plan"
						}
						var steps []string
						for _, st := range args.Steps {
							if len(steps) >= maxPlanReviewSteps {
								break
							}
							if clean := truncateRunes(stripPlanMarkdown(st), maxPlanReviewStepChars); clean != "" {
								steps = append(steps, clean)
							}
						}
						payload := map[string]any{
							"type":    "railgrid.plan_review",
							"title":   title,
							"summary": summary,
						}
						if len(steps) > 0 {
							payload["steps"] = steps
						}
						data, err := json.Marshal(payload)
						if err != nil {
							return "", err
						}
						return string(data), nil
					},
				},
				{
					Name:        ExitPlanModeToolName,
					Description: "Exit Plan Mode and unlock execution tools. Call this when the user approves your plan in chat (e.g. 'go ahead', 'looks good', 'approved') or explicitly asks to exit Plan Mode / proceed with execution.",
					Schema: json.RawMessage(`{
						"type": "object",
						"properties": {
							"reason": { "type": "string", "description": "Optional brief note on why Plan Mode is ending." }
						}
					}`),
					Effect:   assistant.ToolWrite,
					Approval: tools.ApprovalNever,
					Exec: func(ctx context.Context, _ json.RawMessage) (string, error) {
						if err := a.clearSessionPlanMode(ctx, tc.Session.Scope, tc.Session.ID); err != nil {
							return "", fmt.Errorf("failed to exit plan mode: %w", err)
						}
						if planExited != nil {
							planExited.Store(true)
						}
						return "Exited Plan Mode. Execution tools are now unlocked — proceed with implementing the approved plan.", nil
					},
				},
			},
		}, nil
	})
}

func isPlanModeReadOnlyTool(tool tools.Tool) bool {
	if tool.Effect == assistant.ToolRead {
		return true
	}
	if tool.Effect == assistant.ToolWrite {
		return false
	}
	n := strings.ToLower(strings.TrimSpace(tool.Name))
	if n == "" {
		return false
	}
	if n == "web_search" || n == "web_fetch" {
		return true
	}
	return runnerharness.IsReadOnlyToolName(n)
}

// PlanModeApprover wraps a native model-runtime or workspace-MCP approver so
// read-only and exempt tools remain available while every potentially mutating
// tool asks for approval. Once planExited is set to true (via exit_plan_mode)
// or optional recheck confirms the session has exited Plan Mode in the store
// (covering multi-replica MCP gateways and native ACP OnModeChanged updates),
// it delegates straight to base.
func PlanModeApprover(base tools.Approver, planExited *atomic.Bool, recheck ...func(context.Context) (bool, error)) tools.Approver {
	var recheckFn func(context.Context) (bool, error)
	if len(recheck) > 0 {
		recheckFn = recheck[0]
	}
	return tools.ApproverFunc(func(ctx context.Context, call tools.Call, tool tools.Tool) (tools.Verdict, string) {
		if planExited != nil && planExited.Load() {
			if base != nil {
				return base.Approve(ctx, call, tool)
			}
			return tools.Allow, ""
		}
		if exempt[tool.Name] || isPlanModeReadOnlyTool(tool) {
			if base != nil {
				return base.Approve(ctx, call, tool)
			}
			return tools.Allow, ""
		}
		if recheckFn != nil {
			if stillInPlan, err := recheckFn(ctx); err == nil && !stillInPlan {
				if planExited != nil {
					planExited.Store(true)
				}
				if base != nil {
					return base.Approve(ctx, call, tool)
				}
				return tools.Allow, ""
			}
		}
		return tools.Ask, "Plan mode is active; approve this action to run it before exiting plan mode."
	})
}
