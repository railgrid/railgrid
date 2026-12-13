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

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// Verdict is an Approver's answer.
type Verdict string

const (
	Allow Verdict = "allow"
	Deny  Verdict = "deny"
	// Ask parks the turn on an approval request.
	Ask Verdict = "ask"
)

// Approver decides whether a call runs, is refused, or waits for a person.
// The reason goes to the person with Ask and to the model with Deny.
type Approver interface {
	Approve(ctx context.Context, call Call, tool Tool) (verdict Verdict, reason string)
}

// ApproverFunc adapts a function to Approver.
type ApproverFunc func(ctx context.Context, call Call, tool Tool) (Verdict, string)

func (f ApproverFunc) Approve(ctx context.Context, call Call, tool Tool) (Verdict, string) {
	return f(ctx, call, tool)
}

// DefaultApprover follows each tool's Approval: never runs, always asks, and
// on_request asks for a write and runs a read.
var DefaultApprover Approver = ApproverFunc(func(_ context.Context, _ Call, tool Tool) (Verdict, string) {
	switch {
	case tool.Approval == ApprovalAlways:
		return Ask, ""
	case tool.Approval == ApprovalOnRequest && tool.Effect != assistant.ToolRead:
		return Ask, ""
	}
	return Allow, ""
})

// ApprovalPayload is the Payload of an approval Park: the call exactly as
// the model asked for it, which is what a yes authorizes.
type ApprovalPayload struct {
	Tool   string          `json:"tool"`
	CallID string          `json:"callID"`
	Args   json.RawMessage `json:"args,omitempty"`
	Reason string          `json:"reason,omitempty"`
}

// Assembly is how Assemble wraps a turn's tools.
type Assembly struct {
	// Approver decides about every call; nil is DefaultApprover.
	Approver Approver
	// Middleware wraps each tool, the first outermost.
	Middleware []Middleware
	// Ledger, when set, records every call before it runs and replays a
	// settled one.
	Ledger *Ledger
}

// Assemble opens nothing: it validates tools and wraps each, from the
// outside in, with approval, the middleware and the ledger. Approval is
// outermost so a call that parks is never begun in the ledger, and a yes
// runs it fresh; the ledger is innermost so a replay skips the middleware
// too. Two tools of one name are an error.
func Assemble(tools []Tool, a Assembly) ([]Tool, error) {
	approver := a.Approver
	if approver == nil {
		approver = DefaultApprover
	}
	seen := map[string]bool{}
	out := make([]Tool, 0, len(tools))
	for _, tool := range tools {
		if err := tool.Validate(); err != nil {
			return nil, err
		}
		if seen[tool.Name] {
			return nil, fmt.Errorf("two tools are named %s", tool.Name)
		}
		seen[tool.Name] = true
		out = append(out, wrapTool(tool, approver, a))
	}
	return out, nil
}

// AssembleUsable validates tools, normalizes/repairs schemas with PrepareSchema,
// skips invalid, duplicate, or unrepairable tools (returning a bounded reason
// string per skipped tool), and wraps the usable tools with approval,
// middleware, and ledger.
func AssembleUsable(tools []Tool, a Assembly) (assembled []Tool, skipped []string) {
	approver := a.Approver
	if approver == nil {
		approver = DefaultApprover
	}
	seen := make(map[string]bool, len(tools))
	assembled = make([]Tool, 0, len(tools))
	for _, tool := range tools {
		label := tool.Name
		if label == "" {
			label = "<unnamed>"
		}
		if err := tool.Validate(); err != nil {
			skipped = append(skipped, fmt.Sprintf("%s (%v)", label, err))
			continue
		}
		if seen[tool.Name] {
			skipped = append(skipped, fmt.Sprintf("%s (duplicate tool name)", tool.Name))
			continue
		}
		normalized, err := PrepareSchema(tool.SchemaOrEmpty())
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s (%v)", tool.Name, err))
			continue
		}
		tool.Schema = normalized
		seen[tool.Name] = true
		assembled = append(assembled, wrapTool(tool, approver, a))
	}
	return assembled, skipped
}

func wrapTool(tool Tool, approver Approver, a Assembly) Tool {
	wrapped := tool
	if a.Ledger != nil {
		wrapped = a.Ledger.Wrap(wrapped)
	}
	for i := len(a.Middleware) - 1; i >= 0; i-- {
		wrapped = a.Middleware[i](wrapped)
	}
	return withApproval(wrapped, tool, approver, a.Ledger)
}

// withApproval asks approver about every call of tool, unless the call is
// the one a person already approved, or one the ledger already settled: a
// replay shows the model what the call did, and asks nobody twice.
func withApproval(wrapped, tool Tool, approver Approver, ledger *Ledger) Tool {
	exec := wrapped.Exec
	wrapped.Exec = func(ctx context.Context, args json.RawMessage) (string, error) {
		call, _ := CallFrom(ctx)
		if call.ID != "" && approved(ctx, call.ID) {
			return exec(ctx, args)
		}
		if ledger != nil && call.ID != "" {
			entry, err := ledger.Store.GetToolCall(ctx, ledger.Cluster, ledger.TurnID, call.ID)
			if err == nil && entry.State.Settled() {
				return exec(ctx, args)
			}
		}
		verdict, reason := approver.Approve(ctx, call, tool)
		switch verdict {
		case Allow:
			return exec(ctx, args)
		case Ask:
			payload, err := json.Marshal(ApprovalPayload{Tool: tool.Name, CallID: call.ID, Args: args, Reason: reason})
			if err != nil {
				return "", err
			}
			prompt := "Allow " + tool.Name + "?"
			if reason != "" {
				prompt += " " + reason
			}
			return "", &Park{Kind: assistant.RequestApproval, Prompt: prompt, Payload: payload}
		default:
			if reason == "" {
				reason = "the call is not permitted"
			}
			return "", fmt.Errorf("denied: %s", reason)
		}
	}
	return wrapped
}

// Ledger records a turn's calls in the store, so a turn resumed after a
// crash or a park shows the model the result it already got instead of
// running the call again. It needs the call on the context (WithCall).
type Ledger struct {
	Store   store.Store
	Cluster string
	TurnID  string
}

// ErrUnsettled is the observation of a write call that began and never
// settled: it may already have taken effect, so it is not run again.
var ErrUnsettled = errors.New("the call was interrupted before it finished and may already have taken effect; it was not run again")

// Wrap records every call of tool.
func (l *Ledger) Wrap(tool Tool) Tool {
	exec := tool.Exec
	tool.Exec = func(ctx context.Context, args json.RawMessage) (string, error) {
		call, ok := CallFrom(ctx)
		if !ok || call.ID == "" {
			return "", fmt.Errorf("tool %s called without a call id", tool.Name)
		}
		canonical, digest, err := assistant.ArgsDigest(tool.Name, args)
		if err != nil {
			return "", err
		}
		entry := assistant.ToolCall{
			Cluster: l.Cluster, TurnID: l.TurnID, CallID: call.ID,
			Tool: tool.Name, Effect: tool.Effect, Args: canonical, ArgsDigest: digest,
		}
		saved, dispatch, err := l.Store.BeginToolCall(ctx, entry)
		switch {
		case errors.Is(err, store.ErrToolCallIncomplete):
			entry.State, entry.Error = assistant.ToolCallFailed, ErrUnsettled.Error()
			if _, err := l.Store.FinishToolCall(ctx, entry); err != nil {
				return "", err
			}
			return "", ErrUnsettled
		case err != nil:
			return "", err
		case !dispatch:
			return replay(saved)
		}
		started := time.Now()
		result, execErr := exec(ctx, args)
		if AsPark(execErr) != nil {
			// A tool that parks has not acted; its entry stays begun, and a
			// read is begun again on resume.
			return "", execErr
		}
		entry.DurationMS = time.Since(started).Milliseconds()
		entry.State, entry.Result = assistant.ToolCallSucceeded, result
		if execErr != nil {
			entry.State, entry.Result, entry.Error = assistant.ToolCallFailed, "", execErr.Error()
		}
		// The settlement is written with a context of its own: a turn
		// canceled while its call ran still records what the call did.
		settled, err := l.Store.FinishToolCall(context.WithoutCancel(ctx), entry)
		if err != nil {
			return "", err
		}
		return replay(settled)
	}
	return tool
}

// replay is a settled call as the model saw it.
func replay(call assistant.ToolCall) (string, error) {
	if call.State == assistant.ToolCallFailed {
		return "", errors.New(call.Error)
	}
	return call.Result, nil
}
