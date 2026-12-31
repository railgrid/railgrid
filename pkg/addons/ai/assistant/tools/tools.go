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

// Package tools is what an assistant may call during a turn: the Tool, the
// Sources that yield tools for one turn, the Approver that decides whether a
// call needs a person, the Middleware an add-on wraps around calls, and the
// ledger that makes a resumed turn replay a settled call instead of running it
// again.
//
// A runtime calls the tools it is given and interprets nothing: by the time a
// Tool reaches it, Assemble has wrapped approval, the add-on's middleware and
// the ledger around its Exec.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

// Approval says when a call of a tool needs a person's yes.
type Approval string

const (
	// ApprovalNever runs the tool without asking.
	ApprovalNever Approval = "never"
	// ApprovalOnRequest leaves it to the Approver; DefaultApprover asks for
	// a write and lets a read through.
	ApprovalOnRequest Approval = "on_request"
	// ApprovalAlways asks every time.
	ApprovalAlways Approval = "always"
)

// Tool is one callable a turn may use.
type Tool struct {
	// Name is what the model calls it by: letters, digits, _ and -, at most
	// 64, which is what every model API accepts.
	Name        string
	Description string
	// Schema is the JSON schema of the arguments, an object; nil takes none.
	Schema json.RawMessage
	// Effect says whether a call may be retried after a crash: a read may,
	// anything else may already have happened and is never run twice.
	Effect   assistant.ToolEffect
	Approval Approval
	// DeferredGroup optionally labels the tool's server/group so
	// PartitionDeferred can keep it out of the top-level tool schema array
	// behind tool_search and call_tool. Empty keeps the tool always eager.
	DeferredGroup string
	// EffectForArgs optionally resolves the effective read/write effect of a
	// single call from its raw JSON arguments (used by meta-tools such as
	// call_tool so read-only targets parallelize and write targets serialize).
	EffectForArgs func(rawArgs string) assistant.ToolEffect
	// Exec runs the call with the model's JSON arguments and returns what
	// the model is shown. An error is shown to the model too, as a failed
	// call, except a *Park, which stops the turn until a person answers.
	Exec func(ctx context.Context, args json.RawMessage) (string, error)
}

var namePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Validate reports a tool a model could not be given.
func (t Tool) Validate() error {
	if !namePattern.MatchString(t.Name) {
		return fmt.Errorf("tool name %q: want 1-64 of [A-Za-z0-9_-]", t.Name)
	}
	if t.Exec == nil {
		return fmt.Errorf("tool %s has no Exec", t.Name)
	}
	if t.Effect != assistant.ToolRead && t.Effect != assistant.ToolWrite {
		return fmt.Errorf("tool %s: unknown effect %q", t.Name, t.Effect)
	}
	switch t.Approval {
	case ApprovalNever, ApprovalOnRequest, ApprovalAlways:
	default:
		return fmt.Errorf("tool %s: unknown approval %q", t.Name, t.Approval)
	}
	if len(t.Schema) > 0 && !json.Valid(t.Schema) {
		return fmt.Errorf("tool %s: schema is not JSON", t.Name)
	}
	return nil
}

// SchemaOrEmpty is the tool's schema, or the schema of no arguments.
func (t Tool) SchemaOrEmpty() json.RawMessage {
	if len(t.Schema) == 0 {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return t.Schema
}

// Call is one call of a tool, as the model asked for it.
type Call struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type callKey struct{}

// WithCall tells the tool's wrappers which call they run. A runtime sets it
// on every Exec.
func WithCall(ctx context.Context, call Call) context.Context {
	return context.WithValue(ctx, callKey{}, call)
}

// CallFrom is the call WithCall set.
func CallFrom(ctx context.Context) (Call, bool) {
	call, ok := ctx.Value(callKey{}).(Call)
	return call, ok
}

type approvedKey struct{}

// WithApproved marks the call id a person approved: the runtime resuming a
// turn on a yes runs that call with it, and the approval wrapper lets
// exactly that call through.
func WithApproved(ctx context.Context, callID string) context.Context {
	return context.WithValue(ctx, approvedKey{}, callID)
}

func approved(ctx context.Context, callID string) bool {
	id, _ := ctx.Value(approvedKey{}).(string)
	return id != "" && id == callID
}

// Park is the error a tool returns to stop the turn until a person answers:
// an approval of the call, or the answer to a question. The runtime turns it
// into runtime.Parked, the engine into a Request.
type Park struct {
	Kind    assistant.RequestKind
	Prompt  string
	Payload json.RawMessage
}

func (p *Park) Error() string {
	if p.Kind == assistant.RequestInput {
		return "the turn is waiting for an answer"
	}
	return "the call is waiting for approval"
}

// AsPark is err's *Park, or nil.
func AsPark(err error) *Park {
	var park *Park
	if errors.As(err, &park) {
		return park
	}
	return nil
}

// TurnInfo is the turn a Source opens its tools for.
type TurnInfo struct {
	Scope     assistant.Scope
	SessionID string
	TurnID    string
	Actor     string
}

// Source yields tools for one turn. A source that cannot open (an MCP server
// that is down) returns an error; the caller decides whether that fails the
// turn or only leaves those tools out.
type Source interface {
	Open(ctx context.Context, turn TurnInfo) (Set, error)
}

// SourceFunc adapts a function to Source.
type SourceFunc func(ctx context.Context, turn TurnInfo) (Set, error)

func (f SourceFunc) Open(ctx context.Context, turn TurnInfo) (Set, error) { return f(ctx, turn) }

// Set is what a Source opened: its tools, any instructions it adds to the
// system prompt, any turn-scoped instructions (when opened partitioned), and
// what to release when the turn ends.
type Set struct {
	Tools             []Tool
	Instructions      []string
	TurnInstructions  []string
	GroupInstructions map[string][]string
	Close             func() error
}

// Static is a Source of fixed tools.
func Static(tools ...Tool) Source {
	return SourceFunc(func(context.Context, TurnInfo) (Set, error) { return Set{Tools: tools}, nil })
}

// Middleware wraps a tool: auditing, rate limits, redaction. It runs inside
// approval and the ledger, so it sees only calls that were let through and
// are not a replay.
type Middleware func(Tool) Tool
