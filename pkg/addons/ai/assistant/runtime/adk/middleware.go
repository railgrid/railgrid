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
	"io"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	einomodel "github.com/cloudwego/eino/components/model"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// lifecycle is the runtime's own middleware, registered last so it sees the
// conversation exactly as the model will and the response exactly as the
// tools will. Before each model request it stops an aborted turn, takes the
// steering sent since the last one, puts the current system prompt first
// and checkpoints; after each response it reports it and, when it calls
// tools, checkpoints it before they run.
type lifecycle struct {
	*adk.BaseChatModelAgentMiddleware
	turn *turnState
}

// BeforeAgent learns the instruction as the other middleware left it: the
// system prompt with what the filesystem middleware, say, appended.
func (m *lifecycle) BeforeAgent(ctx context.Context, rc *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	if rc != nil {
		m.turn.mu.Lock()
		m.turn.instruction = rc.Instruction
		m.turn.mu.Unlock()
	}
	return ctx, rc, nil
}

func (m *lifecycle) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	t := m.turn
	if err := t.sink.Aborted(ctx); err != nil {
		return ctx, nil, &abortError{err}
	}
	t.mu.Lock()
	replaying := t.replay != nil
	instruction := t.instruction
	t.ordinal++
	t.mu.Unlock()
	if !replaying && !t.takeSteeringDeferral() {
		steering, err := t.sink.DrainSteering(ctx)
		if err != nil {
			return ctx, nil, err
		}
		for _, s := range steering {
			if strings.TrimSpace(s.Content) != "" {
				state.Messages = append(state.Messages, schema.UserMessage(s.Content))
			}
		}
	}
	// The prompt a checkpoint resumed with is the one the turn may use now:
	// whatever an earlier start, or a compaction, left first is replaced.
	messages := withoutSystem(state.Messages)
	if strings.TrimSpace(instruction) != "" {
		messages = append([]*schema.Message{schema.SystemMessage(instruction)}, messages...)
	}
	state.Messages = messages
	if replaying {
		// The checkpoint the recovery started from still names the
		// response being replayed; keep it until its calls are answered.
		return ctx, state, nil
	}
	return ctx, state, t.checkpoint(ctx, state.Messages, nil)
}

func (m *lifecycle) AfterModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	t := m.turn
	response := state.Messages[len(state.Messages)-1]
	history := state.Messages[:len(state.Messages)-1]
	t.mu.Lock()
	replayed := t.replaying
	t.replaying = false
	model := t.model
	t.mu.Unlock()
	calls := toolCalls(response)
	content := text(response)
	if len(calls) > 0 {
		if !replayed {
			if err := t.sink.AssistantMessage(ctx, runtime.AssistantMessage{Content: content, Phase: assistant.PhaseCommentary, ToolCalls: calls, Model: model}); err != nil {
				return ctx, nil, err
			}
		}
		return ctx, state, t.checkpoint(ctx, history, response)
	}
	// An answer ends the agent's run. Steering sent while it was written
	// carries the turn on, so the answer was commentary after all.
	steering, err := t.sink.DrainSteering(ctx)
	if err != nil {
		return ctx, nil, err
	}
	phase := assistant.PhaseFinal
	if len(steering) > 0 {
		phase = assistant.PhaseCommentary
	}
	if err := t.sink.AssistantMessage(ctx, runtime.AssistantMessage{Content: content, Phase: phase, Model: model}); err != nil {
		return ctx, nil, err
	}
	t.mu.Lock()
	t.final = content
	t.conversation = withoutSystem(state.Messages)
	for _, s := range steering {
		t.steer = append(t.steer, schema.UserMessage(s.Content))
	}
	t.mu.Unlock()
	return ctx, state, nil
}

// WrapModel streams the response's text to the sink as it arrives, and in
// a recovery hands the agent the response it checkpointed instead of
// asking the model again.
func (m *lifecycle) WrapModel(_ context.Context, inner einomodel.BaseChatModel, _ *adk.ModelContext) (einomodel.BaseChatModel, error) {
	t := m.turn
	t.mu.Lock()
	replay := t.replay
	if replay != nil {
		t.replay, t.replaying = nil, true
	}
	t.mu.Unlock()
	if replay != nil {
		return replayModel{replay}, nil
	}
	return &streamingModel{BaseChatModel: inner, sink: t.sink}, nil
}

// abortError is a turn stopped because its sink said so.
type abortError struct{ err error }

func (e *abortError) Error() string { return e.err.Error() }
func (e *abortError) Unwrap() error { return e.err }

type replayModel struct{ message *schema.Message }

func (m replayModel) Generate(context.Context, []*schema.Message, ...einomodel.Option) (*schema.Message, error) {
	return m.message, nil
}

func (m replayModel) Stream(context.Context, []*schema.Message, ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	return schema.StreamReaderFromArray([]*schema.Message{m.message}), nil
}

// streamingModel forwards answer and reasoning text as it streams. The text
// is provisional: a retried attempt streams again, and the complete
// response the lifecycle reports is what the transcript keeps.
type streamingModel struct {
	einomodel.BaseChatModel
	sink runtime.Sink
}

func (m *streamingModel) Stream(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	stream, err := m.BaseChatModel.Stream(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderWithConvert(stream, func(chunk *schema.Message) (*schema.Message, error) {
		if chunk != nil {
			if chunk.ReasoningContent != "" {
				m.sink.Reasoning(chunk.ReasoningContent)
			}
			if t := text(chunk); t != "" {
				m.sink.Delta(t)
			}
		}
		return chunk, nil
	}), nil
}

// observer reports the calls of tools the bridge does not carry, eino's own
// (the filesystem middleware's, write_todos), so every call reaches the
// transcript; and it turns an accepted write_todos into a plan event.
type observer struct {
	*adk.BaseChatModelAgentMiddleware
	turn *turnState
}

func (m *observer) WrapInvokableToolCall(_ context.Context, endpoint adk.InvokableToolCallEndpoint, tc *adk.ToolContext) (adk.InvokableToolCallEndpoint, error) {
	if tc == nil || m.turn.bridged[tc.Name] {
		return endpoint, nil
	}
	name := tc.Name
	return func(ctx context.Context, args string, opts ...einotool.Option) (string, error) {
		call := runtime.ToolCall{ID: compose.GetToolCallID(ctx), Name: name, Arguments: args}
		if err := m.turn.sink.Aborted(ctx); err != nil {
			return "", &abortError{err}
		}
		if err := m.turn.sink.ToolStart(ctx, call); err != nil {
			return "", err
		}
		started := time.Now()
		result, err := endpoint(ctx, args, opts...)
		if _, interrupted := compose.IsInterruptRerunError(err); interrupted || ctx.Err() != nil {
			return result, err
		}
		failed := err != nil
		if failed {
			// An eino tool's failure is shown to the model, as a bridged
			// tool's is, instead of ending the turn.
			result = safeFailure(err)
		}
		if !failed && name == writeTodosTool {
			if perr := m.turn.plan(ctx, args); perr != nil {
				return "", perr
			}
		}
		return result, m.turn.sink.ToolEnd(ctx, runtime.ToolResult{Call: call, Result: result, Error: failed, Duration: time.Since(started)})
	}, nil
}

// meter is one model of the turn, in order: it applies the turn's output
// cap, names the model that answered, and prices what it reports.
type meter struct {
	einomodel.BaseChatModel
	settings  resolve.Settings
	maxTokens int
	turn      *turnState
}

func (m *meter) options(opts []einomodel.Option) []einomodel.Option {
	if m.maxTokens <= 0 {
		return opts
	}
	// First, so a caller's own cap (a summary's) wins.
	return append([]einomodel.Option{maxTokensOption(m.settings, m.maxTokens)}, opts...)
}

func (m *meter) Generate(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.Message, error) {
	out, err := m.BaseChatModel.Generate(ctx, input, m.options(opts)...)
	if err != nil {
		return nil, err
	}
	m.turn.setModel(m.settings.Model)
	var usage *schema.TokenUsage
	if out != nil && out.ResponseMeta != nil {
		usage = out.ResponseMeta.Usage
	}
	m.turn.addUsage(usageOf(usage, m.settings))
	return out, nil
}

func (m *meter) Stream(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	stream, err := m.BaseChatModel.Stream(ctx, input, m.options(opts)...)
	if err != nil {
		return nil, err
	}
	m.turn.setModel(m.settings.Model)
	var usage *schema.TokenUsage
	return schema.StreamReaderWithConvert(stream, func(chunk *schema.Message) (*schema.Message, error) {
		if chunk != nil && chunk.ResponseMeta != nil && chunk.ResponseMeta.Usage != nil {
			usage = chunk.ResponseMeta.Usage
		}
		return chunk, nil
	}, schema.WithOnEOF(func() (any, error) {
		m.turn.addUsage(usageOf(usage, m.settings))
		return nil, io.EOF
	})), nil
}
