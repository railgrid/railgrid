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

package harness

import (
	"context"
	"fmt"
	"strings"
)

// The permission round-trip: how a harness that wants to run something its
// permission mode does not pre-approve ASKS a human, instead of being denied
// because nobody was listening.
//
// It is deliberately a different thing from a Clarification, and the two must
// not be collapsed. A clarification is the model asking a PRODUCT question, and
// what answers it is free text that becomes part of the next turn's
// instructions. A permission request is the harness asking whether ONE named
// tool call, with the input it is holding right now, may proceed — and what
// answers it is a verdict, delivered back into the call that is still waiting.
// A verdict resumes the same turn; an answer starts the next one.
//
// The request carries a tool name and a bounded rendering of that tool's input.
// It carries nothing else on purpose: no credential, no session token, no
// caller identity. A human deciding "may this run `rm -rf /`" needs the call,
// and everything beyond the call is something that should not be travelling to
// wherever the question is rendered.

// MaxPermissionInputBytes bounds the rendering of a tool input that travels to
// a human. Tool inputs routinely carry whole files; an approval card is not
// where a file belongs, and an unbounded field is a way to push arbitrary bytes
// through every layer between here and a portal.
const MaxPermissionInputBytes = 4 << 10

// PermissionRequest is one harness permission prompt waiting on a human.
type PermissionRequest struct {
	// ID is stable for one session and one tool call, and a resume must echo
	// it. It is the same fencing a Clarification has, for the same reason: a
	// verdict that arrives for a request the harness is no longer waiting on
	// must be refused rather than applied to whatever is waiting now.
	ID string `json:"id"`
	// Tool is the harness tool name the call is for, e.g. "Bash" or "WebFetch".
	Tool string `json:"tool"`
	// Input is a bounded JSON rendering of the tool's input, exactly as the
	// harness proposed it. It is what the human is shown and what the verdict
	// authorizes — that call, those arguments.
	Input string `json:"input,omitempty"`
	// Options carries ceiling-filtered ACP permission choices when the prompt
	// offers more than binary Allow/Deny (for example ExitPlanMode options).
	Options []PermissionOption `json:"options,omitempty"`
}

// PermissionOption is one choice presented in ACP session/request_permission.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// PermissionVerdict is a human's answer to a PermissionRequest.
//
// A denial is a real answer, not a failure: it goes back to the harness, which
// continues the turn and can explain itself or take another route. Message is
// what the harness is told, and it is the only place the human's words reach
// the model.
type PermissionVerdict struct {
	Allow    bool   `json:"allow"`
	OptionID string `json:"optionId,omitempty"`
	Message  string `json:"message,omitempty"`
}

// PermissionAsker is how an adapter reaches a human mid-turn. The runner
// implements it; an adapter calls it and BLOCKS, because the tool call it is
// answering is blocked too.
//
// AskPermission returns only when there is a verdict or when ctx is done. A
// ctx-done return must be treated as a denial by the adapter rather than as an
// error that fails the turn: the turn is being cancelled, and a permission call
// left hanging would keep the harness child alive after everything else has
// been torn down.
type PermissionAsker interface {
	AskPermission(ctx context.Context, request PermissionRequest) (PermissionVerdict, error)
}

// Ordered per-launch permission modes. An edge configures the machine's ceiling
// (acceptEdits or bypassPermissions); a caller may request a lower mode for a
// single launch, never escalate past the ceiling.
const (
	// PermissionModePlan runs in read-only planning mode, gating mutating tool
	// calls until the user approves execution.
	PermissionModePlan = "plan"
	// PermissionModeDefault prompts on edits and commands/tools.
	PermissionModeDefault = "default"
	// PermissionModeAcceptEdits auto-approves edits inside the workdir and
	// prompts on commands/tools.
	PermissionModeAcceptEdits = "acceptEdits"
	// PermissionModeBypass auto-approves every tool call without prompting.
	PermissionModeBypass = "bypassPermissions"
)

// ValidPermissionMode reports whether mode is empty (use the edge ceiling) or
// one of the supported per-launch permission modes.
func ValidPermissionMode(mode string) bool {
	switch mode {
	case "", PermissionModePlan, PermissionModeDefault, PermissionModeAcceptEdits, PermissionModeBypass:
		return true
	default:
		return false
	}
}

func permissionModeRank(mode string) int {
	switch mode {
	case PermissionModeBypass:
		return 2
	case PermissionModeAcceptEdits:
		return 1
	case PermissionModePlan:
		return -1
	default:
		// default and any unknown value fail closed to the strictest non-plan rank.
		return 0
	}
}

// StricterPermissionMode returns the stricter (lower-privilege) of two
// permission modes, treating any unknown non-empty mode as PermissionModeDefault
// (fail closed). Empty means unspecified; if both are empty, returns "".
func StricterPermissionMode(a, b string) string {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" && b == "" {
		return ""
	}
	if a == "" {
		if !ValidPermissionMode(b) {
			return PermissionModeDefault
		}
		return b
	}
	if b == "" {
		if !ValidPermissionMode(a) {
			return PermissionModeDefault
		}
		return a
	}
	if !ValidPermissionMode(a) || !ValidPermissionMode(b) {
		return PermissionModeDefault
	}
	if permissionModeRank(a) <= permissionModeRank(b) {
		return a
	}
	return b
}

// ResolvePermissionMode validates the edge ceiling (empty, acceptEdits, or
// bypassPermissions) and the per-launch requested mode (empty, plan, default,
// acceptEdits, or bypassPermissions), then caps requested at the ceiling.
func ResolvePermissionMode(harnessName, ceiling, requested string) (string, error) {
	switch ceiling {
	case "", PermissionModeAcceptEdits:
		ceiling = PermissionModeAcceptEdits
	case PermissionModeBypass:
	default:
		return "", fmt.Errorf("unsupported %s permission mode %q (use %s or %s)", harnessName, ceiling, PermissionModeAcceptEdits, PermissionModeBypass)
	}
	if !ValidPermissionMode(requested) {
		return "", fmt.Errorf("unsupported %s launch permission mode %q (use %s, %s, %s, or %s)", harnessName, requested, PermissionModePlan, PermissionModeDefault, PermissionModeAcceptEdits, PermissionModeBypass)
	}
	return EffectivePermissionMode(ceiling, requested), nil
}

// ErrPermissionCeilingExceeded indicates a live mode update tried to exceed
// the edge's configured permission ceiling.
var ErrPermissionCeilingExceeded = fmt.Errorf("permission mode exceeds edge ceiling")

// ClassifyPermissionOptionKind classifies an ACP permission option kind as
// allow (true, true), reject/deny (false, true), or unknown (false, false).
func ClassifyPermissionOptionKind(kind string) (allow bool, known bool) {
	k := strings.ToLower(strings.TrimSpace(kind))
	switch {
	case strings.HasPrefix(k, "allow") || strings.HasPrefix(k, "approve"):
		return true, true
	case strings.HasPrefix(k, "reject") || strings.HasPrefix(k, "deny"):
		return false, true
	default:
		return false, false
	}
}

// EffectivePermissionMode returns the permission mode a launch should run with,
// capped by the edge's configured ceiling. An empty requested mode keeps the
// ceiling; anything stricter than the ceiling lowers the launch to it.
func EffectivePermissionMode(ceiling, requested string) string {
	maxMode := PermissionModeAcceptEdits
	if ceiling == PermissionModeBypass {
		maxMode = PermissionModeBypass
	}
	if requested == "" {
		return maxMode
	}
	if permissionModeRank(requested) < permissionModeRank(maxMode) {
		switch requested {
		case PermissionModeAcceptEdits:
			return PermissionModeAcceptEdits
		case PermissionModePlan:
			return PermissionModePlan
		default:
			return PermissionModeDefault
		}
	}
	return maxMode
}

// IsReadOnlyToolName reports whether a tool name (optionally prefixed with an
// MCP server namespace such as "server__") looks read-only and contains no
// mutating verb tokens.
func IsReadOnlyToolName(name string) bool {
	t := strings.ToLower(strings.TrimSpace(name))
	if t == "" {
		return false
	}
	if idx := strings.LastIndex(t, "__"); idx >= 0 && idx+2 < len(t) {
		t = t[idx+2:]
	}
	tokens := strings.FieldsFunc(t, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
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
