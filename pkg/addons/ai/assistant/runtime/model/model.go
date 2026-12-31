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

// Package model is the in-process runtime: a tool-call loop over a model
// client. It asks the model, runs the calls it makes, feeds the results back
// and asks again, until the model answers without calling anything.
//
// Its state is a checkpoint of the conversation and the calls not yet
// answered, offered to the sink at every point where no call is half done:
// before each model request, and after each response, before its calls run.
// Resuming from the second re-runs the calls, which the tools' ledger turns
// into replays of the ones that had settled, so a crash costs neither a
// repeated side effect nor a second model call.
package model

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// Name is the runtime's name, as a session or PrepareTurn names it.
const Name = "model"

// Client is the model client the loop asks: *model.Client, or a fake.
type Client interface {
	Stream(ctx context.Context, req llm.Request, on func(llm.Delta)) (llm.Response, error)
	ContextWindow() int64
}

// Options tunes the runtime. Zero is the default.
type Options struct {
	// NewClient builds the client of a turn's models; nil is model.New.
	NewClient func(models []resolve.Settings) (Client, error)
	// Client is passed to model.New by the default NewClient.
	Client llm.Options
	// MaxToolRounds is the default of Limits.MaxToolRounds: 32.
	MaxToolRounds int
	// ContextWindow is assumed for a model that does not state one: 128000.
	ContextWindow int64
}

// Runtime is the in-process model loop. It is safe for concurrent turns.
type Runtime struct {
	opts Options

	mu      sync.Mutex
	running map[string]context.CancelFunc
}

var _ runtime.Runtime = (*Runtime)(nil)

// New is a Runtime.
func New(opts Options) *Runtime {
	if opts.NewClient == nil {
		clientOpts := opts.Client
		opts.NewClient = func(models []resolve.Settings) (Client, error) { return llm.New(models, clientOpts) }
	}
	if opts.MaxToolRounds <= 0 {
		opts.MaxToolRounds = 32
	}
	if opts.ContextWindow <= 0 {
		opts.ContextWindow = 128000
	}
	return &Runtime{opts: opts, running: map[string]context.CancelFunc{}}
}

// state is the checkpoint. The system prompt is not in it: a resume is
// given the prompt the turn's authority allows now.
type state struct {
	Messages []runtime.Message  `json:"messages"`
	Pending  []runtime.ToolCall `json:"pending,omitempty"`
	// Parked is the call the turn waits on, the first of Pending.
	Parked *parked `json:"parked,omitempty"`
	Rounds int     `json:"rounds"`
	// NoProgressCompactions counts consecutive compactions in this turn
	// without forward progress (a succeeding write or novel read tool call).
	NoProgressCompactions int `json:"noProgressCompactions,omitempty"`
	// ProgressSinceCompact reports whether a succeeding write or novel read
	// tool call occurred since the previous compaction.
	ProgressSinceCompact bool `json:"progressSinceCompact,omitempty"`
	// SeenReads records hashed signatures of succeeding read tool calls since
	// turn start or the last write so repeated reads across compactions do not
	// count as forward progress.
	SeenReads map[string]bool `json:"seenReads,omitempty"`
	// OutputContinuations counts consecutive max_tokens text auto-continuations.
	OutputContinuations int `json:"outputContinuations,omitempty"`
	// ConsecutiveToolErrors counts consecutive failing tool calls without a
	// succeeding tool call.
	ConsecutiveToolErrors int `json:"consecutiveToolErrors,omitempty"`
	// RepeatedToolErrors counts identical (tool, canonicalArgs, normalizedError)
	// failures so repeated broken calls are steered and stopped cleanly.
	RepeatedToolErrors map[string]int `json:"repeatedToolErrors,omitempty"`
	// ToolErrorSteered reports whether recovery steering was already injected
	// for the current consecutive tool-error streak.
	ToolErrorSteered bool `json:"toolErrorSteered,omitempty"`
	// SeenWrites records (tool, canonicalArgs, resultDigest) signatures of
	// succeeding write calls so repeating an identical write call with identical
	// output does not falsely reset NoProgressCompactions or wipe SeenReads.
	SeenWrites map[string]bool `json:"seenWrites,omitempty"`
	// RecentToolLoops is a bounded sliding window of recent succeeding call
	// signatures used to detect no-op polling and A<->B oscillation loops.
	RecentToolLoops []string `json:"recentToolLoops,omitempty"`
	// PendingToolErrorSteer holds a loop-guard steering reminder until it is
	// delivered to the model, surviving park/resume and immediate compaction.
	PendingToolErrorSteer string          `json:"pendingToolErrorSteer,omitempty"`
	Usage                 assistant.Usage `json:"usage"`
}

type parked struct {
	CallID string                `json:"callID"`
	Kind   assistant.RequestKind `json:"kind"`
}

func (r *Runtime) Start(ctx context.Context, turn runtime.Turn, in runtime.Input, sink runtime.Sink) (runtime.Outcome, error) {
	if len(in.Messages) == 0 {
		return runtime.Outcome{Status: runtime.StatusFailed}, errors.New("model runtime: no messages")
	}
	st := &state{Messages: append([]runtime.Message(nil), in.Messages...)}
	return r.run(ctx, turn, in, st, nil, sink)
}

func (r *Runtime) Resume(ctx context.Context, turn runtime.Turn, res runtime.Resumption, sink runtime.Sink) (runtime.Outcome, error) {
	st := &state{}
	if err := json.Unmarshal(res.State, st); err != nil {
		return runtime.Outcome{Status: runtime.StatusFailed}, fmt.Errorf("model runtime: reading the turn's state: %w", err)
	}
	if len(st.Messages) == 0 {
		return runtime.Outcome{Status: runtime.StatusFailed}, errors.New("model runtime: the turn's state has no messages")
	}
	return r.run(ctx, turn, res.Input, st, res.Decision, sink)
}

func (r *Runtime) Stop(_ context.Context, turn runtime.Turn) error {
	r.mu.Lock()
	cancel := r.running[turn.TurnID]
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (r *Runtime) run(ctx context.Context, turn runtime.Turn, in runtime.Input, st *state, decision *runtime.Decision, sink runtime.Sink) (runtime.Outcome, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.mu.Lock()
	r.running[turn.TurnID] = cancel
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.running, turn.TurnID)
		r.mu.Unlock()
	}()

	client, err := r.opts.NewClient(in.Models)
	if err != nil {
		return runtime.Outcome{Status: runtime.StatusFailed, Usage: st.Usage}, err
	}
	l := &loop{r: r, in: in, st: st, sink: sink, client: client, tools: map[string]tools.Tool{}, disabled: map[string]bool{}}
	for _, t := range in.Tools {
		l.tools[t.Name] = t
		l.specs = append(l.specs, llm.ToolSpec{Name: t.Name, Description: t.Description, Schema: t.SchemaOrEmpty()})
	}
	l.maxRounds = in.Limits.MaxToolRounds
	if l.maxRounds <= 0 {
		l.maxRounds = r.opts.MaxToolRounds
	}
	out, err := l.run(ctx, decision)
	out.Usage = st.Usage
	if err != nil && (ctx.Err() != nil || errors.Is(err, context.Canceled)) && out.Status == runtime.StatusFailed {
		out.Status = runtime.StatusCanceled
	}
	return out, err
}

type loop struct {
	r         *Runtime
	in        runtime.Input
	st        *state
	sink      runtime.Sink
	client    Client
	tools     map[string]tools.Tool
	disabled  map[string]bool
	specs     []llm.ToolSpec
	maxRounds int
	// hydrated is what Input.Hydrate read, by a message's attachments.
	hydrated map[string]runtime.Hydrated
	// lastInputTokens and lastMsgCount calibrate estimate() against the last
	// provider-reported prompt token count for the prefix already sent.
	lastInputTokens int64
	lastMsgCount    int
}

// toolLimitNotice is the answer of a turn that ran out of rounds.
const toolLimitNotice = "Stopped after reaching the tool-call limit for one turn. Send a message to continue."

const (
	// maxOutputContinuations caps automatic continuations after a max_tokens
	// text response before completing with outputTruncatedNotice.
	maxOutputContinuations = 2

	outputContinuationPrompt = "Your previous response was cut off because it reached the output token limit. Continue directly from where you stopped without repeating earlier text."

	outputTruncatedNotice = "\n\n[Response truncated: output token limit reached. Send a message to continue.]"

	truncatedToolArgsNotice = "error: tool call arguments were truncated because the model response hit the output token limit; the tool was not executed. Retry with smaller or split arguments."

	toolErrorLoopSkippedNotice = "error: skipped because turn stopped due to tool error loop"

	refusalNotice = "The model refused to complete this request."
)

func (l *loop) run(ctx context.Context, decision *runtime.Decision) (runtime.Outcome, error) {
	failed := runtime.Outcome{Status: runtime.StatusFailed}
	for {
		if len(l.st.Pending) == 0 {
			if err := l.sink.Aborted(ctx); err != nil {
				return runtime.Outcome{Status: runtime.StatusCanceled}, err
			}
			steering, err := l.sink.DrainSteering(ctx)
			if err != nil {
				return failed, err
			}
			l.st.Messages = append(l.st.Messages, steering...)
			if l.st.NoProgressCompactions >= compactionStopThreshold {
				if err := l.checkpoint(ctx); err != nil {
					return failed, err
				}
				return l.stopCompactionLoop(ctx)
			}
			if notice, stop := l.toolErrorLoopStop(); stop {
				if err := l.checkpoint(ctx); err != nil {
					return failed, err
				}
				return l.stopToolErrorLoop(ctx, notice)
			}
			if l.st.Rounds >= l.maxRounds {
				if err := l.checkpoint(ctx); err != nil {
					return failed, err
				}
				if err := l.sink.AssistantMessage(ctx, runtime.AssistantMessage{
					Content: toolLimitNotice, Phase: assistant.PhaseFinal, StopReason: runtime.StopReasonToolLimit,
				}); err != nil {
					return failed, err
				}
				recordLoopStopMetric(runtime.StopReasonToolLimit)
				return runtime.Outcome{Status: runtime.StatusCompleted, Final: toolLimitNotice}, nil
			}
			if l.estimate() > l.budget() {
				l.pruneToolResults(l.minPruneSavings())
				if l.estimate() > l.budget() {
					if err := l.compact(ctx, true); err != nil {
						return failed, err
					}
				}
			}
			if l.st.NoProgressCompactions >= compactionStopThreshold {
				if err := l.checkpoint(ctx); err != nil {
					return failed, err
				}
				return l.stopCompactionLoop(ctx)
			}
			l.ensurePendingToolErrorSteer()
			if err := l.checkpoint(ctx); err != nil {
				return failed, err
			}
			resp, err := l.ask(ctx)
			if errors.Is(err, errCompactionLoop) {
				return l.stopCompactionLoop(ctx)
			}
			if err != nil {
				return failed, err
			}
			l.st.PendingToolErrorSteer = ""
			calls := l.uniqueCalls(resp.ToolCalls)
			if resp.StopReason != llm.StopReasonMaxTokens {
				l.st.OutputContinuations = 0
			}
			switch {
			case resp.StopReason == llm.StopReasonMaxTokens && len(calls) > 0:
				if err := l.sink.AssistantMessage(ctx, runtime.AssistantMessage{
					Content: resp.Content, Phase: assistant.PhaseCommentary, ToolCalls: calls, Model: resp.Model, StopReason: runtime.StopReasonMaxTokens,
				}); err != nil {
					return failed, err
				}
				l.st.Messages = append(l.st.Messages, runtime.Message{
					Role: runtime.RoleAssistant, Content: resp.Content, ToolCalls: calls, Continuation: resp.Continuation,
				})
				for _, call := range calls {
					if err := l.sink.ToolStart(ctx, call); err != nil {
						return failed, err
					}
					if err := l.sink.ToolEnd(ctx, runtime.ToolResult{Call: call, Result: truncatedToolArgsNotice, Error: true}); err != nil {
						return failed, err
					}
					l.st.Messages = append(l.st.Messages, runtime.Message{
						Role: runtime.RoleTool, ToolCallID: call.ID, Name: call.Name, Content: truncatedToolArgsNotice,
					})
					recordToolCallCountMetric(l.toolEffectLabel(call), "truncated_args")
					snap := l.snapshotLoopGuard()
					l.recordToolError(call, truncatedToolArgsNotice)
					l.updatePendingToolErrorSteer(snap)
				}
				l.st.Rounds++
				if notice, stop := l.toolErrorLoopStop(); stop {
					if err := l.checkpoint(ctx); err != nil {
						return failed, err
					}
					return l.stopToolErrorLoop(ctx, notice)
				}
				if err := l.checkpoint(ctx); err != nil {
					return failed, err
				}
				continue

			case resp.StopReason == llm.StopReasonMaxTokens && len(calls) == 0:
				if l.st.OutputContinuations < maxOutputContinuations && strings.TrimSpace(resp.Content) != "" {
					if err := l.sink.AssistantMessage(ctx, runtime.AssistantMessage{
						Content: resp.Content, Phase: assistant.PhaseCommentary, Model: resp.Model, StopReason: runtime.StopReasonMaxTokens,
					}); err != nil {
						return failed, err
					}
					l.st.Messages = append(l.st.Messages,
						runtime.Message{Role: runtime.RoleAssistant, Content: resp.Content, Continuation: resp.Continuation},
						runtime.Message{Role: runtime.RoleUser, Content: outputContinuationPrompt},
					)
					l.st.OutputContinuations++
					recordOutputContinuationMetric()
					if err := l.checkpoint(ctx); err != nil {
						return failed, err
					}
					continue
				}
				trimmed := strings.TrimSpace(resp.Content)
				final := strings.TrimLeft(outputTruncatedNotice, "\n")
				if trimmed != "" {
					final = trimmed + outputTruncatedNotice
				}
				if err := l.sink.AssistantMessage(ctx, runtime.AssistantMessage{
					Content: final, Phase: assistant.PhaseFinal, Model: resp.Model, StopReason: runtime.StopReasonMaxTokens,
				}); err != nil {
					return failed, err
				}
				l.st.Messages = append(l.st.Messages, runtime.Message{
					Role: runtime.RoleAssistant, Content: final, Continuation: resp.Continuation,
				})
				recordLoopStopMetric(runtime.StopReasonMaxTokens)
				return runtime.Outcome{Status: runtime.StatusCompleted, Final: final}, nil

			case resp.StopReason == llm.StopReasonRefusal:
				final := resp.Content
				if strings.TrimSpace(final) == "" {
					final = refusalNotice
				}
				if err := l.sink.AssistantMessage(ctx, runtime.AssistantMessage{
					Content: final, Phase: assistant.PhaseFinal, Model: resp.Model, StopReason: runtime.StopReasonRefusal,
				}); err != nil {
					return failed, err
				}
				l.st.Messages = append(l.st.Messages, runtime.Message{
					Role: runtime.RoleAssistant, Content: final, Continuation: resp.Continuation,
				})
				recordLoopStopMetric(runtime.StopReasonRefusal)
				return runtime.Outcome{Status: runtime.StatusCompleted, Final: final}, nil
			}
			phase := assistant.PhaseFinal
			if len(calls) > 0 {
				phase = assistant.PhaseCommentary
			}
			if err := l.sink.AssistantMessage(ctx, runtime.AssistantMessage{
				Content: resp.Content, Phase: phase, ToolCalls: calls, Model: resp.Model,
			}); err != nil {
				return failed, err
			}
			l.st.Messages = append(l.st.Messages, runtime.Message{
				Role: runtime.RoleAssistant, Content: resp.Content, ToolCalls: calls, Continuation: resp.Continuation,
			})
			if len(calls) == 0 {
				return runtime.Outcome{Status: runtime.StatusCompleted, Final: resp.Content}, nil
			}
			l.st.Pending, l.st.Rounds = calls, l.st.Rounds+1
			if err := l.checkpoint(ctx); err != nil {
				return failed, err
			}
		}
		out, err := l.runCalls(ctx, decision)
		decision = nil
		if err != nil || out != nil {
			if out == nil {
				out = &failed
			}
			return *out, err
		}
		if notice, stop := l.toolErrorLoopStop(); stop {
			if err := l.checkpoint(ctx); err != nil {
				return failed, err
			}
			return l.stopToolErrorLoop(ctx, notice)
		}
	}
}

// uniqueCalls gives a call without an id, or with one the turn already
// used, an id of its own: the ledger keys calls by id, and a gateway that
// numbers every response's calls from zero would otherwise replay one
// round's result as the next's.
func (l *loop) uniqueCalls(calls []runtime.ToolCall) []runtime.ToolCall {
	seen := map[string]bool{}
	for _, m := range l.st.Messages {
		for _, c := range m.ToolCalls {
			seen[c.ID] = true
		}
	}
	out := make([]runtime.ToolCall, 0, len(calls))
	for i, c := range calls {
		if c.ID == "" || seen[c.ID] {
			c.ID = fmt.Sprintf("call_r%d_%d", l.st.Rounds+1, i)
		}
		seen[c.ID] = true
		out = append(out, c)
	}
	return out
}

func (l *loop) checkpoint(ctx context.Context) error {
	data, err := json.Marshal(l.st)
	if err != nil {
		return err
	}
	return l.sink.Checkpoint(ctx, data)
}

// ask sends the conversation and streams the answer. An overflow compacts
// the conversation and asks again, twice at most. A tool-schema rejection
// drops the offending tool declarations and asks again so healthy tools and
// the conversation can continue.
func (l *loop) ask(ctx context.Context) (llm.Response, error) {
	const maxSchemaRetries = 5
	overflowAttempt, schemaAttempt := 0, 0
	prunedOnOverflow := false
	for {
		messages, err := l.hydrate(ctx, l.st.Messages)
		if err != nil {
			return llm.Response{}, err
		}
		resp, err := l.client.Stream(ctx, l.request(messages, l.specs), l.forward)
		if err == nil {
			l.st.Usage = addUsage(l.st.Usage, resp.Usage)
			if resp.Usage.InputTokens > 0 {
				l.lastInputTokens = resp.Usage.InputTokens
				l.lastMsgCount = len(l.st.Messages)
			}
			return resp, nil
		}
		if llm.IsContextOverflow(err) {
			if overflowAttempt >= 2 {
				return llm.Response{}, err
			}
			if !prunedOnOverflow && l.pruneToolResults(l.minPruneSavings()) > 0 {
				prunedOnOverflow = true
				if err := l.checkpoint(ctx); err != nil {
					return llm.Response{}, err
				}
				continue
			}
			overflowAttempt++
			if err := l.compact(ctx, false); err != nil {
				return llm.Response{}, err
			}
			if err := l.checkpoint(ctx); err != nil {
				return llm.Response{}, err
			}
			if l.st.NoProgressCompactions >= compactionStopThreshold {
				return llm.Response{}, errCompactionLoop
			}
			continue
		}
		if ctx.Err() != nil {
			return llm.Response{}, ctx.Err()
		}
		if len(l.specs) > 0 && schemaAttempt < maxSchemaRetries {
			dropped, noticeErr := l.dropRejectedTools(ctx, err)
			if noticeErr != nil {
				return llm.Response{}, noticeErr
			}
			if dropped {
				schemaAttempt++
				continue
			}
		}
		return llm.Response{}, err
	}
}

func (l *loop) dropRejectedTools(ctx context.Context, err error) (bool, error) {
	refs := make([]tools.SchemaRef, len(l.specs))
	for i, s := range l.specs {
		refs[i] = tools.SchemaRef{Name: s.Name, Schema: s.Schema}
	}
	apiErr, matched, isSchemaErr := findRejectedTools(err, refs)
	if !isSchemaErr {
		return false, nil
	}
	drop := matched
	if len(drop) == 0 {
		drop = tools.SelectFallbackDrop(refs)
	}
	if len(drop) == 0 {
		return false, nil
	}
	dropSet := make(map[int]bool, len(drop))
	for _, idx := range drop {
		dropSet[idx] = true
	}
	remaining := make([]llm.ToolSpec, 0, len(l.specs)-len(dropSet))
	droppedNames := make([]string, 0, len(dropSet))
	for i, spec := range l.specs {
		if dropSet[i] {
			if l.disabled == nil {
				l.disabled = map[string]bool{}
			}
			l.disabled[spec.Name] = true
			droppedNames = append(droppedNames, spec.Name)
			continue
		}
		remaining = append(remaining, spec)
	}
	l.specs = remaining
	if ns, ok := l.sink.(runtime.NoticeSink); ok {
		if nerr := ns.Notice(ctx, tools.FormatDisabledToolsNotice(droppedNames, apiErr.Message)); nerr != nil {
			return false, nerr
		}
	}
	return true, nil
}

func findRejectedTools(err error, refs []tools.SchemaRef) (*llm.APIError, []int, bool) {
	if err == nil {
		return nil, nil, false
	}
	if apiErr, ok := err.(*llm.APIError); ok && apiErr != nil {
		if isSchemaErr, matched := tools.MatchSchemaRejection(apiErr.Status, apiErr.Message, refs); isSchemaErr {
			return apiErr, matched, true
		}
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			if apiErr, matched, ok := findRejectedTools(child, refs); ok {
				return apiErr, matched, true
			}
		}
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return findRejectedTools(wrapped.Unwrap(), refs)
	}
	return nil, nil, false
}

func (l *loop) forward(d llm.Delta) {
	if d.Reasoning != "" {
		l.sink.Reasoning(d.Reasoning)
	}
	if d.Text != "" {
		l.sink.Delta(d.Text)
	}
}

func (l *loop) request(messages []runtime.Message, specs []llm.ToolSpec) llm.Request {
	return llm.Request{
		System:          l.in.System,
		DynamicSystem:   l.in.TurnSystem,
		CacheKey:        l.in.CacheKey,
		Messages:        messages,
		Tools:           specs,
		MaxOutputTokens: l.in.Limits.MaxOutputTokens,
	}
}

// hydrate is messages as the model is sent them: a user message's
// attachments read through Input.Hydrate, onto a copy, so the conversation
// the turn checkpoints keeps their ids only. What was read is kept for the
// rest of the run, so a tool round does not read it again.
func (l *loop) hydrate(ctx context.Context, messages []runtime.Message) ([]runtime.Message, error) {
	if l.in.Hydrate == nil {
		return messages, nil
	}
	var out []runtime.Message
	for i, m := range messages {
		if len(m.Attachments) == 0 {
			continue
		}
		if out == nil {
			out = append([]runtime.Message(nil), messages...)
		}
		key := strings.Join(m.Attachments, "\x00")
		h, ok := l.hydrated[key]
		if !ok {
			var err error
			if h, err = l.in.Hydrate(ctx, m.Attachments); err != nil {
				return nil, fmt.Errorf("reading the attachments of a message: %w", err)
			}
			if l.hydrated == nil {
				l.hydrated = map[string]runtime.Hydrated{}
			}
			l.hydrated[key] = h
		}
		if h.Text != "" {
			out[i].Content = strings.TrimSpace(m.Content + "\n" + h.Text)
		}
		out[i].Images = h.Images
	}
	if out == nil {
		return messages, nil
	}
	return out, nil
}

// runCalls answers the pending calls, in order. Consecutive reads run in
// parallel. It returns an outcome when the turn stops: it parked, or failed.
func (l *loop) runCalls(ctx context.Context, decision *runtime.Decision) (*runtime.Outcome, error) {
	for len(l.st.Pending) > 0 {
		first := l.st.Pending[0]
		if decision != nil && l.st.Parked != nil && l.st.Parked.CallID == first.ID && decision.CallID == first.ID {
			d := decision
			decision = nil
			l.st.Parked = nil
			switch {
			case d.Kind == assistant.RequestInput:
				if err := l.answer(ctx, first, d.Answer, false, true); err != nil {
					return nil, err
				}
				continue
			case !d.Approved:
				denial := "the user denied this tool call"
				if d.Note != "" {
					denial += ": " + d.Note
				}
				if err := l.answer(ctx, first, denial, true, false); err != nil {
					return nil, err
				}
				continue
			}
			ctx := tools.WithApproved(ctx, first.ID)
			if out, err := l.runBatch(ctx, l.st.Pending[:1]); out != nil || err != nil {
				return out, err
			}
			continue
		}
		if notice, stop := l.toolErrorLoopStop(); stop {
			if err := l.checkpoint(ctx); err != nil {
				return nil, err
			}
			out, err := l.stopToolErrorLoop(ctx, notice)
			return &out, err
		}
		l.st.Parked = nil
		batch := l.st.Pending[:1]
		if l.isRead(first) {
			n := 1
			for n < len(l.st.Pending) && l.isRead(l.st.Pending[n]) {
				n++
			}
			batch = l.st.Pending[:n]
		}
		if out, err := l.runBatch(ctx, batch); out != nil || err != nil {
			return out, err
		}
	}
	if err := l.sink.Aborted(ctx); err != nil {
		return &runtime.Outcome{Status: runtime.StatusCanceled}, err
	}
	return nil, nil
}

func (l *loop) effectOf(call runtime.ToolCall) (assistant.ToolEffect, bool) {
	t, ok := l.tools[call.Name]
	if !ok {
		return "", false
	}
	if t.EffectForArgs != nil {
		if eff := t.EffectForArgs(call.Arguments); eff != "" {
			return eff, true
		}
	}
	return t.Effect, true
}

func (l *loop) isRead(call runtime.ToolCall) bool {
	eff, ok := l.effectOf(call)
	return ok && eff == assistant.ToolRead
}

func (l *loop) isWrite(call runtime.ToolCall) bool {
	eff, ok := l.effectOf(call)
	return ok && eff == assistant.ToolWrite
}

func (l *loop) toolEffectLabel(call runtime.ToolCall) string {
	eff, ok := l.effectOf(call)
	if !ok {
		return "unknown"
	}
	switch eff {
	case assistant.ToolRead:
		return "read"
	case assistant.ToolWrite:
		return "write"
	default:
		return "unknown"
	}
}

func (l *loop) hasWriteTools() bool {
	for name, t := range l.tools {
		if !l.disabled[name] && t.Effect == assistant.ToolWrite {
			return true
		}
	}
	return false
}

func readCallSignature(name, rawArgs string) string {
	trimmed := strings.TrimSpace(rawArgs)
	if _, digest, err := assistant.ArgsDigest(name, json.RawMessage(trimmed)); err == nil {
		return digest
	}
	sum := sha256.Sum256([]byte(name + "\x00" + trimmed))
	return "raw:" + hex.EncodeToString(sum[:])
}

func (l *loop) stopCompactionLoop(ctx context.Context) (runtime.Outcome, error) {
	if err := l.sink.AssistantMessage(ctx, runtime.AssistantMessage{
		Content: compactionLoopNotice, Phase: assistant.PhaseFinal, StopReason: runtime.StopReasonCompactionLoop,
	}); err != nil {
		return runtime.Outcome{Status: runtime.StatusFailed}, err
	}
	recordLoopStopMetric(runtime.StopReasonCompactionLoop)
	return runtime.Outcome{Status: runtime.StatusCompleted, Final: compactionLoopNotice}, nil
}

type callResult struct {
	text     string
	err      error
	duration time.Duration
	// images are what the call showed the model (tools.Show).
	images []runtime.Image
}

// runBatch runs calls, in parallel when there are several, and answers them
// in order up to the first that parks.
func (l *loop) runBatch(ctx context.Context, batch []runtime.ToolCall) (*runtime.Outcome, error) {
	if err := l.sink.Aborted(ctx); err != nil {
		return &runtime.Outcome{Status: runtime.StatusCanceled}, err
	}
	for _, call := range batch {
		if err := l.sink.ToolStart(ctx, call); err != nil {
			return nil, err
		}
	}
	results := make([]callResult, len(batch))
	var wg sync.WaitGroup
	for i, call := range batch {
		wg.Go(func() { results[i] = l.exec(ctx, call) })
	}
	wg.Wait()
	for i, call := range batch {
		res := results[i]
		if park := tools.AsPark(res.err); park != nil {
			if notice, stop := l.toolErrorLoopStop(); stop {
				for _, c := range batch[i:] {
					if err := l.sink.ToolEnd(ctx, runtime.ToolResult{Call: c, Result: toolErrorLoopSkippedNotice, Error: true}); err != nil {
						return nil, err
					}
					l.st.Messages = append(l.st.Messages, runtime.Message{Role: runtime.RoleTool, ToolCallID: c.ID, Name: c.Name, Content: toolErrorLoopSkippedNotice})
					l.st.Pending = l.st.Pending[1:]
				}
				if err := l.checkpoint(ctx); err != nil {
					return nil, err
				}
				out, err := l.stopToolErrorLoop(ctx, notice)
				return &out, err
			}
			recordToolCallMetric(l.toolEffectLabel(call), "parked", res.duration)
			// Earlier calls in the batch have already been popped from Pending;
			// this call is now Pending[0]. Calls after it have settled in the
			// ledger and are replayed when the turn resumes.
			l.st.Parked = &parked{CallID: call.ID, Kind: park.Kind}
			data, err := json.Marshal(l.st)
			if err != nil {
				return nil, err
			}
			return &runtime.Outcome{Status: runtime.StatusParked, Parked: &runtime.Parked{
				Kind: park.Kind, CallID: call.ID, Prompt: park.Prompt, Payload: park.Payload, State: data,
			}}, nil
		}
		if ctx.Err() != nil {
			return &runtime.Outcome{Status: runtime.StatusCanceled}, ctx.Err()
		}
		text, failed := res.text, res.err != nil
		if failed {
			text = "error: " + res.err.Error()
		}
		if err := l.sink.ToolEnd(ctx, runtime.ToolResult{Call: call, Result: text, Error: failed, Duration: res.duration}); err != nil {
			return nil, err
		}
		snap := l.snapshotLoopGuard()
		if failed {
			recordToolCallMetric(l.toolEffectLabel(call), "error", res.duration)
			l.recordToolError(call, text)
		} else {
			recordToolCallMetric(l.toolEffectLabel(call), "ok", res.duration)
			l.recordToolSuccess(call, text)
		}
		l.updatePendingToolErrorSteer(snap)
		l.st.Messages = append(l.st.Messages, runtime.Message{Role: runtime.RoleTool, ToolCallID: call.ID, Name: call.Name, Content: text, Images: res.images})
		l.st.Pending = l.st.Pending[1:]
	}
	return nil, nil
}

func (l *loop) exec(ctx context.Context, call runtime.ToolCall) callResult {
	started := time.Now()
	if l.disabled[call.Name] {
		return callResult{err: fmt.Errorf("tool %q is disabled for this turn", call.Name)}
	}
	tool, ok := l.tools[call.Name]
	if !ok {
		return callResult{err: fmt.Errorf("unknown tool %q", call.Name)}
	}
	args := json.RawMessage(strings.TrimSpace(call.Arguments))
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	ctx = tools.WithCall(ctx, tools.Call{ID: call.ID, Name: call.Name, Args: args})
	// What the call shows the model beside its text. A call that failed
	// shows nothing: its error is the whole of its answer.
	ctx, shown := tools.WithShown(ctx)
	text, err := tool.Exec(ctx, args)
	res := callResult{text: text, err: err, duration: time.Since(started)}
	if err == nil {
		res.images = shown.Take()
	}
	return res
}

// answer settles the parked call with what the person said, without running
// it.
func (l *loop) answer(ctx context.Context, call runtime.ToolCall, text string, failed, isInput bool) error {
	if err := l.sink.ToolStart(ctx, call); err != nil {
		return err
	}
	if err := l.sink.ToolEnd(ctx, runtime.ToolResult{Call: call, Result: text, Error: failed}); err != nil {
		return err
	}
	outcome := "ok"
	if failed {
		outcome = "error"
	}
	recordToolCallCountMetric(l.toolEffectLabel(call), outcome)
	if isInput {
		l.st.ConsecutiveToolErrors = 0
		l.st.ToolErrorSteered = false
		l.st.RecentToolLoops = nil
		l.pruneStalePendingToolErrorSteer()
	}
	l.st.Messages = append(l.st.Messages, runtime.Message{Role: runtime.RoleTool, ToolCallID: call.ID, Name: call.Name, Content: text})
	l.st.Pending = l.st.Pending[1:]
	return nil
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
