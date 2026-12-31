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
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/middlewares/filesystem"
	"github.com/cloudwego/eino/adk/middlewares/patchtoolcalls"
	"github.com/cloudwego/eino/adk/prebuilt/deep"
	einomodel "github.com/cloudwego/eino/components/model"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// Name is the runtime's name, as a session or PrepareTurn names it.
const Name = "adk"

// Options tunes the runtime. Zero is the default.
type Options struct {
	// NewModel builds the chat model of one resolved Model; nil is
	// NewChatModel.
	NewModel func(ctx context.Context, s resolve.Settings) (einomodel.BaseChatModel, error)
	// MaxRetries is how often one model call is retried; default 5,
	// negative none.
	MaxRetries int
	// Backoff is the first retry's delay, doubled each time up to 10s;
	// default 200ms.
	Backoff time.Duration
	// StreamTimeout fails a model call with no first response, or whose
	// stream is idle, for this long; default 300s.
	StreamTimeout time.Duration
	// MaxIterations caps the model calls of one turn; default 200.
	MaxIterations int
	// ContextWindow is assumed for a model that does not state one: 128000.
	ContextWindow int64
}

// TurnOptions are what one turn of this runtime runs with beyond the shared
// plan. An add-on hands them over as engine.Plan.RuntimeConfig, a
// TurnOptions or a *TurnOptions; nil is the default.
type TurnOptions struct {
	// MaxIterations caps the turn's model calls, over Limits.MaxToolRounds
	// and Options.MaxIterations.
	MaxIterations int
	// WriteTodos gives the model the deep agent's write_todos checklist;
	// each update it makes is journaled as a PlanEvent.
	WriteTodos bool
	// Filesystem, when set, adds eino's filesystem middleware with the
	// add-on's backend: ls, read_file, glob and grep, and write_file and
	// edit_file unless the config disables them. Their calls reach the
	// transcript but pass neither the approver nor the ledger, so a backend
	// that writes must be safe to repeat; App Studio's is read-only and
	// mutates through its own tools.
	Filesystem *filesystem.MiddlewareConfig
	// Reduction tunes the clearing of old tool results; NoReduction turns
	// it off, NoSummarization the summarizing of a conversation that
	// outgrew the window.
	Reduction       Reduction
	NoReduction     bool
	NoSummarization bool
	// Handlers are the add-on's own eino middleware. They run after the
	// runtime's reduction, summarization and filesystem middleware and
	// before its tool-batch admission and lifecycle, so the add-on sees
	// the conversation compacted and its rewrites are what the model and
	// the checkpoint see.
	Handlers []adk.ChatModelAgentMiddleware
}

// Runtime runs a turn with eino's ADK deep agent, the loop App Studio's
// assistant ran in v1. It is safe for concurrent turns.
type Runtime struct {
	opts Options

	mu      sync.Mutex
	running map[string]context.CancelFunc
}

var _ runtime.Runtime = (*Runtime)(nil)

// New is a Runtime.
func New(opts Options) *Runtime {
	if opts.NewModel == nil {
		opts.NewModel = NewChatModel
	}
	switch {
	case opts.MaxRetries == 0:
		opts.MaxRetries = 5
	case opts.MaxRetries < 0:
		opts.MaxRetries = 0
	}
	if opts.Backoff <= 0 {
		opts.Backoff = 200 * time.Millisecond
	}
	if opts.StreamTimeout <= 0 {
		opts.StreamTimeout = 300 * time.Second
	}
	if opts.MaxIterations <= 0 {
		opts.MaxIterations = 200
	}
	if opts.ContextWindow <= 0 {
		opts.ContextWindow = 128000
	}
	return &Runtime{opts: opts, running: map[string]context.CancelFunc{}}
}

func (r *Runtime) Start(ctx context.Context, turn runtime.Turn, in runtime.Input, sink runtime.Sink) (runtime.Outcome, error) {
	if len(in.Messages) == 0 {
		return runtime.Outcome{Status: runtime.StatusFailed}, errors.New("adk runtime: no messages")
	}
	messages, err := toSchema(in.Messages)
	if err != nil {
		return runtime.Outcome{Status: runtime.StatusFailed}, err
	}
	return r.run(ctx, turn, in, &state{Version: stateVersion, Messages: messages}, nil, sink)
}

func (r *Runtime) Resume(ctx context.Context, turn runtime.Turn, res runtime.Resumption, sink runtime.Sink) (runtime.Outcome, error) {
	st, err := readState(res.State)
	if err != nil {
		return runtime.Outcome{Status: runtime.StatusFailed}, err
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

func turnOptions(config any) (TurnOptions, error) {
	switch o := config.(type) {
	case nil:
		return TurnOptions{}, nil
	case TurnOptions:
		return o, nil
	case *TurnOptions:
		if o == nil {
			return TurnOptions{}, nil
		}
		return *o, nil
	}
	return TurnOptions{}, fmt.Errorf("adk runtime: the plan's runtime config is a %T, not adk.TurnOptions", config)
}

// item is what the turn loop runs a turn of eino's agent for: the turn's
// start, a resume, or steering that arrived with the answer.
type item struct {
	Kind string
}

const (
	itemStart = "start"
	itemSteer = "steer"
)

// loopCheckpointID is the one checkpoint a turn's loop keeps: the store
// holds one turn's.
const loopCheckpointID = "turn"

func (r *Runtime) run(ctx context.Context, turn runtime.Turn, in runtime.Input, st *state, d *runtime.Decision, sink runtime.Sink) (runtime.Outcome, error) {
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

	failed := func(err error) (runtime.Outcome, error) {
		return runtime.Outcome{Status: runtime.StatusFailed, Usage: st.Usage}, err
	}
	opts, err := turnOptions(in.Config)
	if err != nil {
		return failed(err)
	}
	if len(in.Models) == 0 {
		return failed(errors.New("adk runtime: no model"))
	}
	t := &turnState{sink: sink, st: *st, reads: map[string]bool{}, bridged: map[string]bool{}}
	t.events, _ = sink.(runtime.EventSink)
	if len(st.Eino) == 0 {
		// A recovery hands the agent the response whose calls it was
		// running instead of asking for a new one.
		t.replay = st.Pending
	}
	a := &agent{r: r, in: in, opts: opts, turn: t}
	if err := a.prepare(ctx); err != nil {
		return failed(err)
	}

	loopStore := &checkpointStore{turn: t}
	if len(st.Eino) > 0 {
		loopStore.data = st.Eino
	}
	loop := adk.NewTurnLoop(adk.TurnLoopConfig[item, *schema.Message]{
		GenInput: func(loopCtx context.Context, _ *adk.TurnLoop[item, *schema.Message], items []item) (*adk.GenInputResult[item, *schema.Message], error) {
			messages := st.Messages
			if items[0].Kind == itemSteer {
				t.mu.Lock()
				messages = append(append([]*schema.Message(nil), t.conversation...), t.steer...)
				t.steer = nil
				t.mu.Unlock()
			}
			return &adk.GenInputResult[item, *schema.Message]{
				RunCtx:    loopCtx,
				Input:     &adk.AgentInput{Messages: messages, EnableStreaming: true},
				Consumed:  items[:1],
				Remaining: items[1:],
			}, nil
		},
		GenResume: func(loopCtx context.Context, _ *adk.TurnLoop[item, *schema.Message], interruptedItems, unhandled, newItems []item) (*adk.GenResumeResult[item, *schema.Message], error) {
			out := &adk.GenResumeResult[item, *schema.Message]{
				RunCtx:    loopCtx,
				Consumed:  interruptedItems,
				Remaining: append(append([]item(nil), unhandled...), newItems...),
			}
			// Without a decision for the parked call (a recovery, or a
			// request that went unanswered) every parked call parks again.
			if d != nil && st.Interrupt != nil && d.CallID == st.Interrupt.CallID {
				out.ResumeParams = &adk.ResumeParams{Targets: map[string]any{
					st.Interrupt.ID: &decision{Kind: d.Kind, Approved: d.Approved, Answer: d.Answer, Note: d.Note},
				}}
			}
			return out, nil
		},
		PrepareAgent: func(agentCtx context.Context, _ *adk.TurnLoop[item, *schema.Message], _ []item) (adk.TypedAgent[*schema.Message], error) {
			return a.build(agentCtx)
		},
		OnAgentEvents: func(eventCtx context.Context, tc *adk.TurnContext[item, *schema.Message], events *adk.AsyncIterator[*adk.AgentEvent]) error {
			canceled := false
			for {
				event, ok := events.Next()
				if !ok {
					break
				}
				if event == nil {
					continue
				}
				if event.Output != nil && event.Output.MessageOutput != nil && event.Output.MessageOutput.MessageStream != nil {
					// The lifecycle reports the response; this copy of
					// its stream is not needed.
					event.Output.MessageOutput.MessageStream.Close()
				}
				if event.Err != nil {
					// A cancel is the loop's to report, not this callback's.
					var cancelErr *adk.CancelError
					if errors.As(event.Err, &cancelErr) {
						canceled = true
						continue
					}
					if willRetry(event.Err) {
						continue
					}
					return event.Err
				}
				if event.Action != nil && event.Action.Interrupted != nil {
					t.mu.Lock()
					t.interrupted = event.Action.Interrupted
					t.mu.Unlock()
					return nil
				}
			}
			if canceled || eventCtx.Err() != nil {
				return nil
			}
			// The agent answered. Steering that came with the answer, or
			// after it, runs the agent again on the conversation so far.
			steering, err := sink.DrainSteering(eventCtx)
			if err != nil {
				return err
			}
			t.mu.Lock()
			for _, s := range steering {
				t.steer = append(t.steer, schema.UserMessage(s.Content))
			}
			more := len(t.steer) > 0
			t.mu.Unlock()
			if more {
				tc.Loop.Push(item{Kind: itemSteer})
				return nil
			}
			tc.Loop.Stop()
			return nil
		},
		Store:        loopStore,
		CheckpointID: loopCheckpointID,
	})
	if len(st.Eino) == 0 {
		// A parked turn resumes from the loop's checkpoint instead.
		loop.Push(item{Kind: itemStart})
	}
	loop.Run(ctx)
	stopped := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			// The turn is stopped, not parked: the engine resumes a stopped
			// turn from the runtime's own last checkpoint, never eino's.
			loop.Stop(adk.WithGracefulTimeout(time.Second), adk.WithSkipCheckpoint(), adk.WithStopCause("stop"))
		case <-stopped:
		}
	}()
	exit := loop.Wait()
	close(stopped)

	t.mu.Lock()
	interrupted := t.interrupted
	t.mu.Unlock()
	out := runtime.Outcome{Usage: t.usage()}
	switch {
	case exit.CheckpointErr != nil:
		out.Status = runtime.StatusFailed
		return out, exit.CheckpointErr
	case interrupted != nil:
		return t.park(interrupted, loopStore.bytes())
	}
	return t.outcome(ctx, exit.ExitReason)
}

// parkOf is the first call an interrupt parked on, and eino's address of it.
func parkOf(in *adk.InterruptInfo) (*park, string) {
	if in == nil {
		return nil, ""
	}
	for _, c := range in.InterruptContexts {
		if c == nil {
			continue
		}
		if info, ok := c.Info.(*park); ok && info != nil {
			return info, c.ID
		}
	}
	return nil, ""
}

// park is the outcome of a turn that stopped on a person: the first parked
// call of the interrupt, and the state to resume it with.
func (t *turnState) park(in *adk.InterruptInfo, eino []byte) (runtime.Outcome, error) {
	out := runtime.Outcome{Status: runtime.StatusFailed, Usage: t.usage()}
	p, id := parkOf(in)
	if p == nil {
		return out, errors.New("adk runtime: the agent was interrupted by something other than a parked call")
	}
	if len(eino) == 0 {
		return out, errors.New("adk runtime: the agent parked without a checkpoint")
	}
	data, err := t.parked(eino, &interrupt{ID: id, CallID: p.CallID, Kind: p.Kind})
	if err != nil {
		return out, err
	}
	out.Status = runtime.StatusParked
	out.Parked = &runtime.Parked{Kind: p.Kind, CallID: p.CallID, Prompt: p.Prompt, Payload: p.Payload, State: data}
	return out, nil
}

// toolLimitNotice is the answer of a turn that ran out of model calls.
const toolLimitNotice = "Stopped after reaching the tool-call limit for one turn. Send a message to continue."

// errNoOutput is a turn the model ended without an answer.
var errNoOutput = errors.New("adk runtime: the model produced no answer")

// outcome classifies how the agent's run ended.
func (t *turnState) outcome(ctx context.Context, reason error) (runtime.Outcome, error) {
	out := runtime.Outcome{Usage: t.usage()}
	var (
		aborted  *abortError
		canceled *adk.CancelError
	)
	t.mu.Lock()
	final := t.final
	t.mu.Unlock()
	switch {
	case reason == nil && strings.TrimSpace(final) == "":
		out.Status = runtime.StatusFailed
		return out, errNoOutput
	case reason == nil:
		out.Status, out.Final = runtime.StatusCompleted, final
		return out, nil
	case errors.As(reason, &aborted):
		out.Status = runtime.StatusCanceled
		return out, aborted.err
	case errors.Is(reason, adk.ErrExceedMaxIterations):
		if ctx.Err() != nil {
			out.Status = runtime.StatusCanceled
			return out, ctx.Err()
		}
		if t.sink != nil {
			if err := t.sink.AssistantMessage(ctx, runtime.AssistantMessage{
				Content: toolLimitNotice, Phase: assistant.PhaseFinal, StopReason: runtime.StopReasonToolLimit,
			}); err != nil {
				if ctx.Err() != nil || errors.Is(err, context.Canceled) {
					out.Status = runtime.StatusCanceled
					return out, err
				}
				out.Status = runtime.StatusFailed
				return out, err
			}
		}
		out.Status, out.Final = runtime.StatusCompleted, toolLimitNotice
		return out, nil
	case errors.As(reason, &canceled) || ctx.Err() != nil || errors.Is(reason, context.Canceled):
		out.Status = runtime.StatusCanceled
		if err := ctx.Err(); err != nil {
			return out, err
		}
		return out, reason
	}
	out.Status = runtime.StatusFailed
	// What the provider answered is the turn's error, not eino's wrapping of
	// how its SDK failed to read it.
	var (
		provider *ProviderHTTPError
		overflow *OverflowError
	)
	if errors.As(reason, &provider) && !errors.As(reason, &overflow) {
		return out, provider
	}
	return out, reason
}

// checkpointStore is the turn loop's checkpoint store. It holds the one
// checkpoint of the turn, taken when a call parks, and hands it to the sink
// inside the turn's state, so the parked turn resumes from it wherever the
// answer arrives.
type checkpointStore struct {
	turn *turnState
	mu   sync.Mutex
	data []byte
}

func (s *checkpointStore) Get(_ context.Context, _ string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.data...), len(s.data) > 0, nil
}

func (s *checkpointStore) Set(ctx context.Context, _ string, data []byte) error {
	s.mu.Lock()
	s.data = append([]byte(nil), data...)
	s.mu.Unlock()
	t := s.turn
	t.mu.Lock()
	p, id := parkOf(t.interrupted)
	t.mu.Unlock()
	if p == nil {
		// Only a parked turn's checkpoint is resumed from; the loop skips
		// the one of a stopped turn.
		return nil
	}
	state, err := t.parked(data, &interrupt{ID: id, CallID: p.CallID, Kind: p.Kind})
	if err != nil {
		return err
	}
	return t.sink.Checkpoint(context.WithoutCancel(ctx), state)
}

// Delete is how a turn loop that ended clean drops a checkpoint it resumed
// from.
func (s *checkpointStore) Delete(context.Context, string) error {
	s.mu.Lock()
	s.data = nil
	s.mu.Unlock()
	return nil
}

func (s *checkpointStore) bytes() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.data...)
}

// agent builds the turn's eino agent.
type agent struct {
	r    *Runtime
	in   runtime.Input
	opts TurnOptions
	turn *turnState

	tools    []einotool.BaseTool
	models   []einomodel.BaseChatModel
	handlers []adk.ChatModelAgentMiddleware
}

// prepare builds what does not change between the loop's agent runs: the
// bridged tools, the models and the middleware.
func (a *agent) prepare(ctx context.Context) error {
	t := a.turn
	var skipped []string
	for _, tool := range a.in.Tools {
		b, err := newBridge(tool, t)
		if err != nil {
			label := tool.Name
			if label == "" {
				label = "<unnamed>"
			}
			skipped = append(skipped, fmt.Sprintf("%s (%v)", label, err))
			continue
		}
		a.tools = append(a.tools, b)
		t.bridged[tool.Name] = true
		t.reads[tool.Name] = tool.Effect == assistant.ToolRead
	}
	if len(skipped) > 0 && t.sink != nil {
		if ns, ok := t.sink.(runtime.NoticeSink); ok {
			if err := ns.Notice(ctx, tools.FormatSkippedToolsNotice(skipped)); err != nil {
				return err
			}
		}
	}
	if a.opts.WriteTodos {
		t.reads[writeTodosTool] = true
	}
	if a.opts.Filesystem != nil {
		for _, name := range []string{"ls", "read_file", "glob", "grep"} {
			t.reads[name] = true
		}
	}

	maxTokens := a.in.Limits.MaxOutputTokens
	var summarize adk.ChatModelAgentMiddleware
	for i, s := range a.in.Models {
		base, err := a.r.opts.NewModel(ctx, s)
		if err != nil {
			return fmt.Errorf("model %q: %w", s.Model, err)
		}
		if a.in.Hydrate != nil {
			base = &hydratingModel{BaseChatModel: base, hydrate: a.in.Hydrate}
		}
		limit := maxTokens
		if s.MaxOutputTokens > 0 && (limit <= 0 || limit > s.MaxOutputTokens) {
			limit = s.MaxOutputTokens
		}
		metered := &meter{BaseChatModel: &boundedModel{BaseChatModel: base, timeout: a.r.opts.StreamTimeout}, settings: s, maxTokens: int(limit), turn: t}
		if i == 0 && !a.opts.NoSummarization {
			window := a.in.Models[0].ContextWindow
			if window <= 0 {
				window = a.r.opts.ContextWindow
			}
			// The summary is asked of the primary model, under the same
			// timeouts, without the agent's overflow trimming: the summary
			// request trims itself and keeps its prompt.
			summarize, err = newSummarization(ctx, metered, []einomodel.Option{maxTokensOption(s, 4096)},
				compactionRetry(a.r.opts.MaxRetries, a.r.opts.Backoff), &compaction{turn: t, window: int(window)})
			if err != nil {
				return fmt.Errorf("adk runtime: summarization: %w", err)
			}
		}
		a.models = append(a.models, &overflowModel{BaseChatModel: &toolSchemaModel{BaseChatModel: metered, turn: t}})
	}

	// Eino calls the handlers' model hooks in this order and makes the first
	// registered tool wrapper outermost.
	patch, err := patchtoolcalls.New(ctx, &patchtoolcalls.Config{
		PatchedContentGenerator: func(context.Context, string, string) (string, error) {
			return tools.ErrUnsettled.Error(), nil
		},
	})
	if err != nil {
		return fmt.Errorf("adk runtime: patchtoolcalls: %w", err)
	}
	handlers := []adk.ChatModelAgentMiddleware{patch}
	if !a.opts.NoReduction {
		reduce, err := newReduction(ctx, a.opts.Reduction)
		if err != nil {
			return fmt.Errorf("adk runtime: reduction: %w", err)
		}
		handlers = append(handlers, reduce)
	}
	if summarize != nil {
		handlers = append(handlers, summarize)
	}
	a.handlers = handlers
	return nil
}

// build is one run's agent; the loop builds one for every run.
func (a *agent) build(ctx context.Context) (adk.TypedAgent[*schema.Message], error) {
	t := a.turn
	handlers := append([]adk.ChatModelAgentMiddleware(nil), a.handlers...)
	if a.opts.Filesystem != nil {
		fs, err := filesystem.New(ctx, a.opts.Filesystem)
		if err != nil {
			return nil, fmt.Errorf("adk runtime: filesystem: %w", err)
		}
		handlers = append(handlers, fs)
	}
	handlers = append(handlers, a.opts.Handlers...)
	handlers = append(handlers,
		&admission{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, turn: t},
		&observer{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, turn: t},
		&lifecycle{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, turn: t},
	)
	iterations := a.r.opts.MaxIterations
	if n := a.in.Limits.MaxToolRounds; n > 0 {
		iterations = n + 1
	}
	if a.opts.MaxIterations > 0 {
		iterations = a.opts.MaxIterations
	}
	parts := append(append([]string(nil), a.in.System...), a.in.TurnSystem...)
	instruction := strings.TrimSpace(strings.Join(nonEmpty(parts), "\n\n"))
	t.mu.Lock()
	t.instruction = instruction
	t.mu.Unlock()
	if instruction == "" {
		// Deep falls back to its own prompt for an empty instruction; the
		// lifecycle drops a blank one.
		instruction = " "
	}
	cfg := &deep.Config{
		Name:        "assistant",
		Description: "Runs assistant turns.",
		ChatModel:   a.models[0],
		Instruction: instruction,
		ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{
			Tools:               a.tools,
			UnknownToolsHandler: t.unknownTool,
			// Eino runs a response's calls at once and joins their results
			// in the model's order; the admission gate serializes writes.
			ExecuteSequentially: false,
		}},
		MaxIteration:           iterations,
		WithoutWriteTodos:      !a.opts.WriteTodos,
		WithoutGeneralSubAgent: true,
		Handlers:               handlers,
		ModelRetryConfig:       retryConfig(a.r.opts.MaxRetries, a.r.opts.Backoff),
	}
	if len(a.models) > 1 {
		fallbacks := a.models[1:]
		cfg.ModelFailoverConfig = &adk.ModelFailoverConfig[*schema.Message]{
			MaxRetries: uint(len(fallbacks)),
			ShouldFailover: func(ctx context.Context, _ *schema.Message, err error) bool {
				return err != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) && !IsContextOverflow(err)
			},
			GetFailoverModel: func(_ context.Context, fc *adk.FailoverContext[*schema.Message]) (einomodel.BaseChatModel, []*schema.Message, error) {
				i := int(fc.FailoverAttempt) - 1
				if i < 0 || i >= len(fallbacks) {
					return nil, nil, fmt.Errorf("no fallback model %d", fc.FailoverAttempt)
				}
				return fallbacks[i], nil, nil
			},
		}
	}
	return deep.New(ctx, cfg)
}

func nonEmpty(parts []string) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
