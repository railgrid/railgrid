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

package assistant

// Who decides about a call, ported from v1 (assistant_permission.go,
// assistant_approval_mode.go). Two things are kept apart, as there: the
// approval mode decides whether a call waits for the person, and
// read-before-write decides whether a whole-file mutation may run at all.
//
// The approval mode is the person's, per session, in the session's
// settings ({"approvalMode": ...}): on_request (the default), always_ask or
// never. It is read again on every stretch of a turn.
//
// Read-before-write is a tools.Middleware, inside approval and the ledger:
// replace_file needs a complete text read of the file, delete_file and
// move_file a complete read of either kind, made by read_file in this turn
// and returned in an earlier model response than the mutation; edit_file
// takes the latest complete read when there is one and the current file
// otherwise. The evidence is the turn's transcript, so it holds across a
// park on approval and a recovery on another replica. The version the
// mutation presents is the one that read returned, never the model's.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// ApprovalMode is when a session's effectful calls wait for its person.
type ApprovalMode string

const (
	// ApprovalOnRequest runs working-copy changes and other effects, and
	// asks only for what a tool says always needs a person.
	ApprovalOnRequest ApprovalMode = "on_request"
	// ApprovalAlwaysAsk asks for every effect.
	ApprovalAlwaysAsk ApprovalMode = "always_ask"
	// ApprovalNever refuses every effect.
	ApprovalNever ApprovalMode = "never"
)

// sessionSettings are what the assistant keeps in a session's settings.
type sessionSettings struct {
	ApprovalMode ApprovalMode `json:"approvalMode,omitempty"`
}

// approvalModeOf is a session's approval mode; unset is on_request.
func approvalModeOf(settings json.RawMessage) ApprovalMode {
	var s sessionSettings
	if len(settings) > 0 && json.Unmarshal(settings, &s) == nil {
		if mode, err := parseApprovalMode(string(s.ApprovalMode)); err == nil {
			return mode
		}
	}
	return ApprovalOnRequest
}

// parseApprovalMode reads a mode a person chose.
func parseApprovalMode(raw string) (ApprovalMode, error) {
	switch mode := ApprovalMode(strings.TrimSpace(raw)); mode {
	case ApprovalOnRequest, ApprovalAlwaysAsk, ApprovalNever:
		return mode, nil
	}
	return "", errors.New("mode must be on_request, always_ask, or never")
}

// withApprovalMode is settings with the mode set, keeping what else is
// there.
func withApprovalMode(settings json.RawMessage, mode ApprovalMode) (json.RawMessage, error) {
	values := map[string]any{}
	if len(settings) > 0 {
		if err := json.Unmarshal(settings, &values); err != nil {
			return nil, err
		}
	}
	values["approvalMode"] = mode
	return json.Marshal(values)
}

// alwaysAsk are the effects that wait for the person under on_request too:
// provisioning infrastructure creates something outside the project's
// sandbox, which the model asking is no control over.
var alwaysAsk = map[string]bool{"infrastructure__provision": true}

// approver is a session's approval mode over its turn's tools: a read runs;
// under never an effect is refused; under always_ask it waits; under
// on_request it runs unless the tool always asks.
func approver(mode ApprovalMode) tools.Approver {
	return tools.ApproverFunc(func(_ context.Context, _ tools.Call, tool tools.Tool) (tools.Verdict, string) {
		switch {
		case tool.Effect == assistant.ToolRead:
			return tools.Allow, ""
		case mode == ApprovalNever:
			return tools.Deny, "the session's approval mode is never: no tool with an effect runs"
		case mode == ApprovalAlwaysAsk, tool.Approval == tools.ApprovalAlways, alwaysAsk[tool.Name]:
			return tools.Ask, ""
		}
		return tools.Allow, ""
	})
}

type versionKey struct{}

// authoritativeVersion is the version read-before-write found for the
// call's file, or fallback when it found none (a file that does not exist
// yet).
func authoritativeVersion(ctx context.Context, fallback string) string {
	if v, ok := ctx.Value(versionKey{}).(string); ok {
		return v
	}
	return strings.TrimSpace(fallback)
}

// gate is what read-before-write asks of one mutation.
type gate struct {
	// pathArg names the argument with the file the mutation needs a read of.
	pathArg string
	// requireRead refuses the mutation of an existing file without one.
	requireRead bool
	// allowBinary accepts a binary read.
	allowBinary bool
}

var gates = map[string]gate{
	toolReplace:    {pathArg: "path", requireRead: true},
	toolDeleteFile: {pathArg: "path", requireRead: true, allowBinary: true},
	toolMoveFile:   {pathArg: "sourcePath", requireRead: true, allowBinary: true},
	toolEditFile:   {pathArg: "path"},
}

// readBeforeWrite is the middleware of one turn.
type readBeforeWrite struct {
	store   assistantstore.Store
	cluster string
	session string
	turn    string
	files   *workspace.FileStore
	scope   workspace.Scope
}

func (rb *readBeforeWrite) middleware() tools.Middleware {
	return func(tool tools.Tool) tools.Tool {
		g, ok := gates[tool.Name]
		if !ok {
			return tool
		}
		exec := tool.Exec
		tool.Exec = func(ctx context.Context, raw json.RawMessage) (string, error) {
			version, found, err := rb.authorize(ctx, tool.Name, g, raw)
			if err != nil {
				return "", err
			}
			if found {
				ctx = context.WithValue(ctx, versionKey{}, version)
			}
			return exec(ctx, raw)
		}
		return tool
	}
}

// authorize is v1's projectAssistantResolveMutationVersionWithOptions.
func (rb *readBeforeWrite) authorize(ctx context.Context, name string, g gate, raw json.RawMessage) (string, bool, error) {
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", false, fmt.Errorf("arguments: %w", err)
	}
	rawPath, _ := args[g.pathArg].(string)
	path, err := workspace.CleanProjectPath(rawPath)
	if err != nil {
		return "", false, fmt.Errorf("mutation path is invalid: %w", err)
	}
	exists, err := rb.files.FileExists(ctx, rb.scope, path)
	if err != nil {
		return "", false, err
	}
	if !exists {
		// A mutation of a path that is not there needs no read; the
		// workspace refuses what cannot be done to nothing.
		return "", false, nil
	}
	call, _ := tools.CallFrom(ctx)
	evidence, err := rb.reads(ctx, call.ID, path)
	if err != nil {
		return "", false, err
	}
	switch {
	case !g.requireRead && evidence.latest != nil:
		return evidence.latest.Version, true, nil
	case !g.requireRead:
		return "", true, nil
	case evidence.earlier == nil && evidence.latest != nil:
		if g.allowBinary {
			return "", false, fmt.Errorf("mutation of existing file %q requires read_file to finish in an earlier model response; call the mutation after the read result has returned", path)
		}
		return "", false, fmt.Errorf("%s for %q requires read_file to finish in an earlier model response; call %s after the read result has returned, or use edit_file with an exact oldString/newString match for a targeted change", name, path, name)
	case evidence.earlier == nil:
		return "", false, completeReadRequired(path, !g.allowBinary)
	case evidence.earlier.Binary && !g.allowBinary:
		return "", false, fmt.Errorf("replace_file requires a complete UTF-8 text read; %q is binary and has no visible source text", path)
	}
	return evidence.earlier.Version, true, nil
}

func completeReadRequired(path string, suggestEdit bool) error {
	if suggestEdit {
		return fmt.Errorf("mutation of existing file %q requires a complete same-turn read first: call read_file at offset 1 covering the whole file (a partial or ranged read does not authorize the mutation); for targeted changes to a large text file, use edit_file with an exact oldString/newString match", path)
	}
	return fmt.Errorf("mutation of existing file %q requires a complete same-turn read first: call read_file at offset 1 covering the whole file (a partial or ranged read does not authorize the mutation)", path)
}

// readEvidence is this turn's complete reads of one file: the latest, and
// the latest returned in a model response before the mutation's.
type readEvidence struct {
	latest, earlier *readResult
}

// reads finds the turn's complete reads of path in its transcript. A read
// counts as earlier when the model response that asked for it came before
// the one that asks for the mutation callID.
func (rb *readBeforeWrite) reads(ctx context.Context, callID, path string) (readEvidence, error) {
	// responseOf is the sequence of the first model response that asked for
	// each call: a recovery reports a replayed response again, later.
	responseOf := map[string]int64{}
	type read struct {
		seq    int64
		callID string
		result readResult
	}
	var completed []read
	for after := int64(0); ; {
		page, err := rb.store.ListItems(ctx, rb.cluster, rb.session, assistantstore.ListOptions{After: after, Limit: assistantstore.MaxLimit})
		if err != nil {
			return readEvidence{}, err
		}
		for _, it := range page {
			after = it.Seq
			if it.TurnID != rb.turn {
				continue
			}
			switch it.Type {
			case assistant.ItemAgentMessage:
				var data struct {
					ToolCalls []assistantruntime.ToolCall `json:"toolCalls"`
				}
				_ = json.Unmarshal(it.Data, &data)
				for _, c := range data.ToolCalls {
					if _, seen := responseOf[c.ID]; !seen {
						responseOf[c.ID] = it.Seq
					}
				}
			case assistant.ItemToolCall:
				var data struct {
					CallID string `json:"callID"`
					Name   string `json:"name"`
					Error  bool   `json:"error"`
				}
				if json.Unmarshal(it.Data, &data) != nil || data.Name != toolReadFile || data.Error || it.Status != assistant.ItemCompleted {
					continue
				}
				var result readResult
				if json.Unmarshal([]byte(it.Content), &result) != nil || !result.Complete || result.Version == "" || result.Path != path {
					continue
				}
				completed = append(completed, read{seq: it.Seq, callID: data.CallID, result: result})
			}
		}
		if len(page) < assistantstore.MaxLimit {
			break
		}
	}
	mine, asked := responseOf[callID]
	var out readEvidence
	for i := range completed {
		r := &completed[i]
		out.latest = &r.result
		if at, ok := responseOf[r.callID]; ok && asked && at < mine {
			out.earlier = &r.result
		}
	}
	return out, nil
}
