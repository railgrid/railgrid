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

package adk

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

// park is what a call that stopped on a person leaves in eino's checkpoint:
// it is both the interrupt's info, which the runtime reads to file the
// request, and the tool's state, which the call reads back on resume.
type park struct {
	CallID  string                `json:"callID"`
	Tool    string                `json:"tool"`
	Kind    assistant.RequestKind `json:"kind"`
	Prompt  string                `json:"prompt,omitempty"`
	Payload json.RawMessage       `json:"payload,omitempty"`
}

// decision is a person's answer, handed to the parked call as resume data.
type decision struct {
	Kind     assistant.RequestKind `json:"kind"`
	Approved bool                  `json:"approved,omitempty"`
	Answer   string                `json:"answer,omitempty"`
	Note     string                `json:"note,omitempty"`
}

func init() {
	// Eino gob-encodes interrupt info, tool state and resume data into its
	// checkpoints by registered name.
	schema.RegisterName[*park]("railgrid_assistant_adk_park")
	schema.RegisterName[*decision]("railgrid_assistant_adk_decision")
}

// bridge is a tools.Tool as eino calls it. The tool is already assembled:
// approval, the add-on's middleware and the ledger wrap its Exec, so a call
// here is approved, audited and recorded exactly as in the model runtime.
// The bridge adds what the turn reports around it and turns a *tools.Park
// into an eino interrupt.
type bridge struct {
	tool tools.Tool
	info *schema.ToolInfo
	turn *turnState
}

var _ einotool.InvokableTool = (*bridge)(nil)

func newBridge(t tools.Tool, turn *turnState) (*bridge, error) {
	var s jsonschema.Schema
	if err := json.Unmarshal(t.SchemaOrEmpty(), &s); err != nil {
		return nil, fmt.Errorf("tool %s: schema: %w", t.Name, err)
	}
	return &bridge{tool: t, turn: turn, info: &schema.ToolInfo{
		Name: t.Name, Desc: t.Description, ParamsOneOf: schema.NewParamsOneOfByJSONSchema(&s),
	}}, nil
}

func (b *bridge) Info(context.Context) (*schema.ToolInfo, error) { return b.info, nil }

func (b *bridge) InvokableRun(ctx context.Context, args string, _ ...einotool.Option) (string, error) {
	call := runtime.ToolCall{ID: compose.GetToolCallID(ctx), Name: b.tool.Name, Arguments: args}
	if was, has, parked := einotool.GetInterruptState[*park](ctx); was && has && parked != nil {
		return b.resume(ctx, call, parked)
	}
	if err := b.turn.sink.Aborted(ctx); err != nil {
		return "", &abortError{err}
	}
	if b.turn.isDisabled(b.tool.Name) {
		if err := b.turn.sink.ToolStart(ctx, call); err != nil {
			return "", err
		}
		text := fmt.Sprintf("error: tool %q is disabled for this turn", b.tool.Name)
		return text, b.settle(ctx, call, text, true, 0)
	}
	if err := b.turn.sink.ToolStart(ctx, call); err != nil {
		return "", err
	}
	return b.run(ctx, ctx, call)
}

// run executes the call and settles it. A call that parks is not settled:
// its item stays in progress until the person answers.
func (b *bridge) run(ctx, execCtx context.Context, call runtime.ToolCall) (string, error) {
	started := time.Now()
	raw := json.RawMessage(strings.TrimSpace(call.Arguments))
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	execCtx = tools.WithCall(execCtx, tools.Call{ID: call.ID, Name: call.Name, Args: raw})
	text, err := b.tool.Exec(execCtx, raw)
	if p := tools.AsPark(err); p != nil {
		return "", einotool.StatefulInterrupt(ctx, b.parked(call, p), b.parked(call, p))
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	failed := err != nil
	if failed {
		text = safeFailure(err)
	}
	return text, b.settle(ctx, call, text, failed, time.Since(started))
}

func (b *bridge) parked(call runtime.ToolCall, p *tools.Park) *park {
	return &park{CallID: call.ID, Tool: call.Name, Kind: p.Kind, Prompt: p.Prompt, Payload: p.Payload}
}

// resume continues a parked call: with the person's answer when the resume
// is for it, or by parking again when another call's answer resumed the
// turn.
func (b *bridge) resume(ctx context.Context, call runtime.ToolCall, parked *park) (string, error) {
	if call.ID == "" {
		call.ID = parked.CallID
	}
	target, has, d := einotool.GetResumeContext[*decision](ctx)
	if !target || !has || d == nil {
		return "", einotool.StatefulInterrupt(ctx, parked, parked)
	}
	switch {
	case d.Kind == assistant.RequestInput:
		return d.Answer, b.settle(ctx, call, d.Answer, false, 0)
	case !d.Approved:
		denial := "the user denied this tool call"
		if d.Note != "" {
			denial += ": " + d.Note
		}
		return denial, b.settle(ctx, call, denial, true, 0)
	}
	// The yes authorizes exactly this call: the approval wrapper lets it
	// through and asks about nothing else.
	return b.run(ctx, tools.WithApproved(ctx, call.ID), call)
}

func (b *bridge) settle(ctx context.Context, call runtime.ToolCall, text string, failed bool, d time.Duration) error {
	return b.turn.sink.ToolEnd(ctx, runtime.ToolResult{Call: call, Result: text, Error: failed, Duration: d})
}

// unknownTool answers a call of a tool the turn does not have, the way the
// model runtime does: a failed call the model can read and recover from.
func (t *turnState) unknownTool(ctx context.Context, name, args string) (string, error) {
	call := runtime.ToolCall{ID: compose.GetToolCallID(ctx), Name: name, Arguments: args}
	if err := t.sink.ToolStart(ctx, call); err != nil {
		return "", err
	}
	text := fmt.Sprintf("error: unknown tool %q", name)
	return text, t.sink.ToolEnd(ctx, runtime.ToolResult{Call: call, Result: text, Error: true})
}
