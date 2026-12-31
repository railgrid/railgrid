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
	"math/big"
	"strings"
	"sync"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// stateVersion is the version of the state a turn checkpoints.
const stateVersion = 1

// state is what a turn checkpoints. It is taken where no call is half done:
// before each model request, after each response that calls tools (before
// they run), and, from eino's own checkpoint, where a call parked.
//
// The system prompt is never in it: a resume is given the prompt the turn's
// authority allows now.
type state struct {
	Version int `json:"version"`
	// Messages is the conversation as the agent held it.
	Messages []*schema.Message `json:"messages"`
	// Pending is a response whose calls had not all been answered. A
	// recovery replays it to the agent in place of asking the model again,
	// so the calls run under the same ids and the ledger answers the ones
	// that settled.
	Pending *schema.Message `json:"pending,omitempty"`
	// Eino is the turn loop's checkpoint of a parked turn, and Interrupt the
	// interrupt it parked on.
	Eino      []byte          `json:"eino,omitempty"`
	Interrupt *interrupt      `json:"interrupt,omitempty"`
	Usage     assistant.Usage `json:"usage"`
}

type interrupt struct {
	// ID is eino's address of the interrupt point, the key its resume
	// targets.
	ID     string                `json:"id"`
	CallID string                `json:"callID"`
	Kind   assistant.RequestKind `json:"kind"`
}

func readState(raw json.RawMessage) (*state, error) {
	st := &state{}
	if err := json.Unmarshal(raw, st); err != nil {
		return nil, fmt.Errorf("adk runtime: reading the turn's state: %w", err)
	}
	if st.Version != stateVersion {
		return nil, fmt.Errorf("adk runtime: the turn's state has version %d, want %d", st.Version, stateVersion)
	}
	if len(st.Messages) == 0 && len(st.Eino) == 0 {
		return nil, fmt.Errorf("adk runtime: the turn's state has no messages")
	}
	return st, nil
}

// turnState is one turn in flight: what the middleware and the tools share,
// and what is checkpointed of it.
type turnState struct {
	sink   runtime.Sink
	events runtime.EventSink
	// reads are the tools whose calls may share the batch gate; bridged
	// are the tools the bridge reports itself.
	reads, bridged map[string]bool

	mu          sync.Mutex
	st          state
	instruction string
	ordinal     int
	toolTokenN  int
	deferSteer  bool
	// replay is the response a recovery hands the agent instead of asking.
	replay *schema.Message
	// replaying is set while the replayed response passes the hooks.
	replaying bool
	// final is the last answer; conversation the messages after it, for a
	// loop turn that carries steering on.
	final        string
	conversation []*schema.Message
	steer        []*schema.Message
	model        string
	steps        []planStep
	// interrupted is the interrupt the agent's run stopped on.
	interrupted *adk.InterruptInfo
	disabled    map[string]bool
}

func (t *turnState) modelCalls() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ordinal
}

func (t *turnState) setToolTokens(n int) {
	t.mu.Lock()
	t.toolTokenN = n
	t.mu.Unlock()
}

func (t *turnState) toolTokens() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.toolTokenN
}

func (t *turnState) deferSteeringOnce() {
	t.mu.Lock()
	t.deferSteer = true
	t.mu.Unlock()
}

func (t *turnState) takeSteeringDeferral() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	d := t.deferSteer
	t.deferSteer = false
	return d
}

func (t *turnState) isRead(name string) bool { return t.reads[name] }

func (t *turnState) disableTools(names []string) {
	if len(names) == 0 {
		return
	}
	t.mu.Lock()
	if t.disabled == nil {
		t.disabled = map[string]bool{}
	}
	for _, name := range names {
		if name != "" {
			t.disabled[name] = true
		}
	}
	t.mu.Unlock()
}

func (t *turnState) isDisabled(name string) bool {
	if t == nil || name == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.disabled[name]
}

// checkpoint stores the conversation, the system prompt left out, and the
// response whose calls are about to run, if any.
func (t *turnState) checkpoint(ctx context.Context, messages []*schema.Message, pending *schema.Message) error {
	t.mu.Lock()
	t.st.Messages, t.st.Pending = withoutSystem(messages), pending
	t.st.Eino, t.st.Interrupt = nil, nil
	data, err := json.Marshal(t.st)
	t.mu.Unlock()
	if err != nil {
		return err
	}
	return t.sink.Checkpoint(ctx, data)
}

// parked is the state of a turn that stopped on a person.
func (t *turnState) parked(eino []byte, in *interrupt) (json.RawMessage, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.st.Pending, t.st.Eino, t.st.Interrupt = nil, eino, in
	return json.Marshal(t.st)
}

func (t *turnState) addUsage(u assistant.Usage) {
	t.mu.Lock()
	t.st.Usage = addUsage(t.st.Usage, u)
	t.mu.Unlock()
}

func (t *turnState) usage() assistant.Usage {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.st.Usage
}

func (t *turnState) setModel(name string) {
	t.mu.Lock()
	t.model = name
	t.mu.Unlock()
}

func withoutSystem(messages []*schema.Message) []*schema.Message {
	out := make([]*schema.Message, 0, len(messages))
	for _, m := range messages {
		if m != nil && m.Role != schema.System {
			out = append(out, m)
		}
	}
	return out
}

// toSchema is the conversation as eino holds it.
func toSchema(messages []runtime.Message) ([]*schema.Message, error) {
	out := make([]*schema.Message, 0, len(messages))
	for _, m := range messages {
		switch m.Role {
		case runtime.RoleUser:
			// Its attachments ride as ids; hydratingModel reads them.
			out = append(out, withAttachments(schema.UserMessage(m.Content), m.Attachments))
		case runtime.RoleAssistant:
			calls := make([]schema.ToolCall, 0, len(m.ToolCalls))
			for i, c := range m.ToolCalls {
				index := i
				calls = append(calls, schema.ToolCall{Index: &index, ID: c.ID, Type: "function", Function: schema.FunctionCall{Name: c.Name, Arguments: c.Arguments}})
			}
			out = append(out, schema.AssistantMessage(m.Content, calls))
		case runtime.RoleTool:
			out = append(out, schema.ToolMessage(m.Content, m.ToolCallID, schema.WithToolName(m.Name)))
		case runtime.RoleSystem:
			// The system prompt is the turn's Input.System, never history.
		default:
			return nil, fmt.Errorf("adk runtime: message role %q", m.Role)
		}
	}
	return out, nil
}

func toolCalls(m *schema.Message) []runtime.ToolCall {
	out := make([]runtime.ToolCall, 0, len(m.ToolCalls))
	for _, c := range m.ToolCalls {
		out = append(out, runtime.ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: c.Function.Arguments})
	}
	return out
}

// text is a response's text: its content, or its text parts.
func text(m *schema.Message) string {
	if m == nil {
		return ""
	}
	if len(m.AssistantGenMultiContent) == 0 {
		return m.Content
	}
	var b strings.Builder
	for _, part := range m.AssistantGenMultiContent {
		if part.Type == schema.ChatMessagePartTypeText {
			b.WriteString(part.Text)
		}
	}
	return b.String()
}

// addUsage sums usage. Completeness is complete only while every response
// reported its tokens.
func addUsage(total, u assistant.Usage) assistant.Usage {
	switch {
	case total.Completeness == "":
		total.Completeness = u.Completeness
	case total.Completeness != u.Completeness:
		total.Completeness = assistant.UsagePartial
	}
	switch {
	case total.CostBasis == "":
		total.CostBasis = u.CostBasis
	case total.CostBasis != u.CostBasis:
		total.CostBasis = assistant.CostUnavailable
	}
	total.InputTokens += u.InputTokens
	total.OutputTokens += u.OutputTokens
	total.CacheReadTokens += u.CacheReadTokens
	total.CacheWriteTokens += u.CacheWriteTokens
	total.USDMicros += u.USDMicros
	return total
}

// usageOf is a response's reported tokens priced at the model's price.
// Tokens times dollars per million tokens is exactly micro-dollars,
// computed in rationals so a price never passes through a float.
func usageOf(u *schema.TokenUsage, s resolve.Settings) assistant.Usage {
	if u == nil {
		return assistant.Usage{Completeness: assistant.UsageUnavailable, CostBasis: assistant.CostUnavailable}
	}
	out := assistant.Usage{InputTokens: int64(u.PromptTokens), OutputTokens: int64(u.CompletionTokens), Completeness: assistant.UsageComplete}
	in, inOK := new(big.Rat).SetString(strings.TrimSpace(s.InputPerMillion))
	price, outOK := new(big.Rat).SetString(strings.TrimSpace(s.OutputPerMillion))
	if !inOK || !outOK {
		out.CostBasis = assistant.CostUnavailable
		return out
	}
	total := new(big.Rat).Mul(in, new(big.Rat).SetInt64(out.InputTokens))
	total.Add(total, new(big.Rat).Mul(price, new(big.Rat).SetInt64(out.OutputTokens)))
	out.USDMicros, out.CostBasis = new(big.Int).Quo(total.Num(), total.Denom()).Int64(), assistant.CostCatalogEstimate
	return out
}
