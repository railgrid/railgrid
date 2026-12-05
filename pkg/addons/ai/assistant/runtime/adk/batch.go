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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/cloudwego/eino/adk"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
)

// ErrInvalidToolBatch is a model response whose calls cannot be dispatched.
var ErrInvalidToolBatch = errors.New("invalid assistant tool batch")

// InvalidToolBatchError says which call of a response is invalid, and how.
type InvalidToolBatchError struct {
	Code   string
	Reason string
}

func (e *InvalidToolBatchError) Error() string {
	return fmt.Sprintf("%s (%s): %s", ErrInvalidToolBatch, e.Code, e.Reason)
}

func (e *InvalidToolBatchError) Unwrap() error { return ErrInvalidToolBatch }

// admission is the last boundary before eino hands a response's calls to
// its tools node, and the gate they run through.
//
// After the model answers, it rejects a structurally invalid batch,
// canonicalizes each call's arguments to one JSON object, and gives a call
// without an id, or with one the conversation already used, an id of its
// own: the ledger keys calls by id, and a gateway that numbers every
// response's calls from zero would otherwise replay one round's result as
// the next's. It keeps the model's order and count.
//
// While the calls run, reads share the gate and anything else holds it
// alone: eino runs a batch's calls at once and joins their results in the
// model's order.
type admission struct {
	*adk.BaseChatModelAgentMiddleware
	turn *turnState
	gate sync.RWMutex
}

func (m *admission) AfterModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	if state == nil || len(state.Messages) == 0 {
		return ctx, state, nil
	}
	response := state.Messages[len(state.Messages)-1]
	if response == nil || response.Role != schema.Assistant || len(response.ToolCalls) == 0 {
		return ctx, state, nil
	}
	seen := map[string]bool{}
	for _, m := range state.Messages[:len(state.Messages)-1] {
		if m == nil {
			continue
		}
		for _, c := range m.ToolCalls {
			seen[c.ID] = true
		}
	}
	normalized, err := normalizeBatch(response.ToolCalls, m.turn.modelCalls(), seen)
	if err != nil {
		return ctx, nil, err
	}
	// The response is the turn's own copy: eino appended it to the state.
	response.ToolCalls = normalized
	return ctx, state, nil
}

func normalizeBatch(calls []schema.ToolCall, ordinal int, seen map[string]bool) ([]schema.ToolCall, error) {
	out := make([]schema.ToolCall, 0, len(calls))
	signatures := map[string]string{}
	for i, raw := range calls {
		call, signature, err := canonicalCall(raw, i)
		if err != nil {
			return nil, err
		}
		if call.ID != "" {
			if previous, ok := signatures[call.ID]; ok && previous != signature {
				return nil, &InvalidToolBatchError{Code: "conflicting_tool_call_id", Reason: fmt.Sprintf("call %d reuses an existing call ID for a different operation", i+1)}
			}
			signatures[call.ID] = signature
		}
		if call.ID == "" || seen[call.ID] {
			call.ID = syntheticCallID(ordinal, i, call, seen)
		}
		seen[call.ID] = true
		index := i
		call.Index = &index
		out = append(out, call)
	}
	return out, nil
}

func canonicalCall(raw schema.ToolCall, i int) (schema.ToolCall, string, error) {
	call := raw
	call.ID = strings.TrimSpace(call.ID)
	call.Type = strings.TrimSpace(call.Type)
	if call.Type == "" {
		call.Type = "function"
	}
	if call.Type != "function" {
		return call, "", &InvalidToolBatchError{Code: "unsupported_tool_call_type", Reason: fmt.Sprintf("call %d is not a function call", i+1)}
	}
	call.Function.Name = strings.TrimSpace(call.Function.Name)
	if call.Function.Name == "" {
		return call, "", &InvalidToolBatchError{Code: "missing_tool_name", Reason: fmt.Sprintf("call %d has no tool name", i+1)}
	}
	args, err := canonicalArguments(call.Function.Arguments)
	if err != nil {
		return call, "", &InvalidToolBatchError{Code: "invalid_tool_arguments", Reason: fmt.Sprintf("call %d does not contain one JSON object for its arguments", i+1)}
	}
	call.Function.Arguments = args
	sum := sha256.Sum256([]byte(call.Function.Name + "\x00" + args))
	return call, hex.EncodeToString(sum[:]), nil
}

func canonicalArguments(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "{}"
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var args map[string]any
	if err := decoder.Decode(&args); err != nil || args == nil {
		return "", errors.New("tool arguments must be a JSON object")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return "", errors.New("tool arguments contain trailing JSON")
	}
	canonical, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	return string(canonical), nil
}

// syntheticCallID derives an id from the call and its place in the turn, so
// a response replayed after a crash names its calls the same way.
func syntheticCallID(ordinal, index int, call schema.ToolCall, seen map[string]bool) string {
	for n := 0; ; n++ {
		sum := sha256.Sum256(fmt.Appendf(nil, "%d\x00%d\x00%d\x00%s\x00%s", ordinal, index, n, call.Function.Name, call.Function.Arguments))
		if id := "call_adk_" + hex.EncodeToString(sum[:12]); !seen[id] {
			return id
		}
	}
}

func (m *admission) WrapInvokableToolCall(_ context.Context, endpoint adk.InvokableToolCallEndpoint, tc *adk.ToolContext) (adk.InvokableToolCallEndpoint, error) {
	if tc == nil {
		return endpoint, nil
	}
	read := m.turn.isRead(tc.Name)
	return func(ctx context.Context, args string, opts ...einotool.Option) (string, error) {
		if read {
			m.gate.RLock()
			defer m.gate.RUnlock()
		} else {
			m.gate.Lock()
			defer m.gate.Unlock()
		}
		return endpoint(ctx, args, opts...)
	}, nil
}

func (m *admission) WrapEnhancedInvokableToolCall(_ context.Context, endpoint adk.EnhancedInvokableToolCallEndpoint, tc *adk.ToolContext) (adk.EnhancedInvokableToolCallEndpoint, error) {
	if tc == nil {
		return endpoint, nil
	}
	read := m.turn.isRead(tc.Name)
	return func(ctx context.Context, arg *schema.ToolArgument, opts ...einotool.Option) (*schema.ToolResult, error) {
		if read {
			m.gate.RLock()
			defer m.gate.RUnlock()
		} else {
			m.gate.Lock()
			defer m.gate.Unlock()
		}
		return endpoint(ctx, arg, opts...)
	}, nil
}
