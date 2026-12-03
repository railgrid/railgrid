// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package engine runs the agent chat loop on Eino: a streaming tool-call turn
// (system prompt + history + user message, tools, checkpoints, approval
// interrupts) over a chat model.
//
// It is ONE implementation of the backend seam, not the vocabulary itself. The
// conversation, tool, progress and gate types below are declared as aliases of
// the ones in provider-agents/backend, so a toolset the provider assembles and
// the progress it records reach this loop without being copied — and so nothing
// Eino-shaped can reach the provider by accident. What remains the engine's own
// is the loop's internal state: its Checkpoint, Interrupt, Result and Callbacks.
package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"

	"github.com/railgrid/provider-agents/backend"
	"github.com/railgrid/provider-agents/resulttypes"
)

// Role constants for engine messages (aligned with Eino's schema roles).
const (
	RoleSystem    = backend.RoleSystem
	RoleUser      = backend.RoleUser
	RoleAssistant = backend.RoleAssistant
	RoleTool      = backend.RoleTool
)

// The turn vocabulary the engine speaks is the seam's. See the package comment:
// these are aliases, not conversions, so nothing is translated at the boundary.
type (
	// Message is a role-tagged turn in the conversation the engine runs over.
	Message = backend.Message
	// Param describes one tool parameter.
	Param = backend.Param
	// Tool is one callable function exposed to the model.
	Tool = backend.Tool
	// ToolImage is binary image output from a tool (e.g. a UniFi Protect camera
	// snapshot), carried back to the model as vision input. The engine
	// base64-encodes the bytes for the model.
	ToolImage = backend.Image
	// Observation is a rich tool result: a text observation plus any images.
	Observation = backend.Observation
	// ToolEvent reports a completed tool invocation to the caller (for SSE/UI +
	// audit). ID is the model's tool-call id, correlating with OnToolStart.
	ToolEvent = backend.ToolEvent
	// AssistantMessage is one model response attempt in a tool-call turn. The
	// callback is deliberately emitted only after a successful streamed response
	// has been concatenated, because only then is HasToolCalls authoritative. A
	// failed stream still emits an attempt with Complete=false so callers can
	// account for the model time without classifying partial deltas as a final
	// answer. Duration is the active model time for this response; callers that
	// need a whole-turn duration can accumulate it with ToolEvent.Duration.
	AssistantMessage = backend.AssistantMessage
	// Usage reports token consumption for a completed turn, when the provider
	// returns it.
	Usage = backend.Tokens
)

// UsageEvidence records model response attempts and how many returned token
// usage. It is checkpointed so a resumed run cannot reset accounting or a hard
// output-token allowance.
type UsageEvidence struct {
	Responses         int `json:"responses,omitempty"`
	ReportedResponses int `json:"reportedResponses,omitempty"`
}

// maxTurnImages caps how many tool-returned images are fed back to the model in
// a single turn, so a fan-out of snapshot calls can't blow the token budget.
const maxTurnImages = 8

var ErrOutputTokenUsageUnavailable = errors.New("engine: output-token limit cannot continue because model usage was not reported")

// OutputTokenLimitError reports that a provider exceeded the hard output limit.
type OutputTokenLimitError struct{ Limit int64 }

func (e *OutputTokenLimitError) Error() string {
	return fmt.Sprintf("engine: model usage exceeded the hard output-token limit of %d", e.Limit)
}

// ContextCompactionFunc replaces an over-budget model history. The estimate
// includes the bound tool schemas as well as all messages. The returned history
// must fit within estimate.BudgetTokens and retain the latest user message.
type ContextCompactionFunc func(ctx context.Context, history []Message, estimate ContextEstimate) ([]Message, error)

// Callbacks stream run progress to the caller. All fields are optional.
type Callbacks struct {
	// HydrateUserInput reopens uploaded user content on invocation-only copies.
	HydrateUserInput backend.UserInputHydrator
	// PrepareFreshHistory projects prior-turn messages before the first model
	// request in a new turn. It is not run when resuming a checkpoint: active
	// tool continuations must retain their original model-bound metadata.
	PrepareFreshHistory func([]Message) []Message
	// HydrateToolCalls restores provider-specific metadata carried on a
	// concatenated assistant message. Eino's message concatenator can retain
	// this metadata on Message.Extra while dropping later ToolCall.Extra chunks.
	// The adapter callback runs before calls are emitted, executed, or
	// checkpointed; it must return a copy and must not expose opaque metadata as
	// assistant text.
	HydrateToolCalls func(*schema.Message) []schema.ToolCall
	// OnDelta receives assistant content deltas as they stream.
	OnDelta func(string)
	// OnAssistantMessage fires once a streamed model response attempt finishes.
	// Complete is false when streaming failed, in which case Content may be
	// incomplete and must not be treated as a final answer. Successful callbacks
	// run before the response's tool calls are executed, when any, and before the
	// loop asks the model for its next response.
	OnAssistantMessage func(AssistantMessage)
	// OnToolStart fires when a tool call begins executing.
	OnToolStart func(id, name, args string)
	// OnTool fires when a tool call completes (or fails).
	OnTool func(ToolEvent)
	// OnCheckpoint offers a resumable snapshot of the loop, every
	// TurnConfig.CheckpointEvery iterations, at a point where no tool call is
	// half-executed. The caller persists it so a crash or restart mid-run can
	// continue from here instead of losing the work. Pending is always empty in
	// these snapshots: resuming re-asks the model rather than re-running tools,
	// which costs one model call and keeps resume free of any assumption that
	// tools are safe to repeat.
	OnCheckpoint func(Checkpoint)
	// CheckAbort is consulted before every model round and before every tool
	// call — the two points where no call is half-executed. A non-nil error
	// ends the turn with that error, which is how a cancellation that did not
	// arrive through ctx (a durable cancel flag written by another replica)
	// stops a run cleanly instead of after the whole loop.
	CheckAbort func(ctx context.Context) error
}

func (c Callbacks) abort(ctx context.Context) error {
	if c.CheckAbort == nil {
		return nil
	}
	return c.CheckAbort(ctx)
}

func (c Callbacks) assistantMessage(message AssistantMessage) {
	if c.OnAssistantMessage != nil {
		c.OnAssistantMessage(message)
	}
}

func (c Callbacks) toolStart(id, name, args string) {
	if c.OnToolStart != nil {
		c.OnToolStart(id, name, args)
	}
}

func (c Callbacks) tool(ev ToolEvent) {
	if c.OnTool != nil {
		c.OnTool(ev)
	}
}

func (c Callbacks) checkpoint(ck Checkpoint) {
	if c.OnCheckpoint != nil {
		c.OnCheckpoint(ck)
	}
}

// TurnConfig bounds one turn. Zero values mean "provider default", so a caller
// can pass just the fields it cares about.
type TurnConfig struct {
	// MaxIters caps tool-call rounds. <=0 becomes 1.
	MaxIters int
	// ContextBudgetTokens caps the estimated size of the wire conversation,
	// including bound tool schemas. 0 disables budget enforcement. When the
	// estimate exceeds this budget, ContextCompactor must return a fitting
	// structured replacement history or the turn fails with ContextBudgetError.
	ContextBudgetTokens int
	// ContextCompactor is called before each model request when the estimated
	// input exceeds ContextBudgetTokens. Without it, over-budget requests fail
	// instead of silently deleting tool-result prefixes.
	ContextCompactor ContextCompactionFunc
	// CheckpointEvery is how many iterations pass between OnCheckpoint offers.
	// 0 disables periodic checkpointing.
	CheckpointEvery int
	// MaxOutputTokens is a hard aggregate completion-token ceiling. It requires
	// usage metadata for every completed response before another request starts.
	MaxOutputTokens int64
}

// Result is the outcome of a streaming turn. When Interrupt is non-nil the
// turn did not complete: a gated tool call paused the run, and Interrupt
// carries the checkpoint to resume from once the user decides.
type Result struct {
	// Content retains the historical concatenated turn result, including model
	// commentary and the tool-limit notice when a turn is truncated.
	Content string
	// FinalContent is the presentation answer for the latest model boundary. It
	// is the latest model response on success, or the standalone tool-limit
	// notice when the loop exhausts its allowance without a final response.
	// Interrupts and errors leave it empty.
	FinalContent  string
	Usage         Usage
	UsageEvidence UsageEvidence
	Interrupt     *Interrupt
}

// Engine runs turns against a chat model. It holds no per-request state, so a
// single Engine is safe for concurrent use.
type Engine struct{}

// New returns an Engine.
func New() *Engine { return &Engine{} }

// StreamTurn runs one assistant turn (no tools) and streams content deltas.
func (e *Engine) StreamTurn(ctx context.Context, model einomodel.BaseChatModel, msgs []Message, onDelta func(string)) (Result, error) {
	return e.StreamTurnWithTools(ctx, model, msgs, nil, TurnConfig{MaxIters: 1}, Callbacks{OnDelta: onDelta})
}

// StreamTurnWithTools runs an assistant turn with a tool-call loop: the model
// may call tools, observations are fed back, and the loop continues until the
// model answers without tool calls or maxIters is reached. A tool returning an
// *InterruptError pauses the loop and yields a Result with an Interrupt
// checkpoint instead of finishing the turn.
func (e *Engine) StreamTurnWithTools(
	ctx context.Context,
	model einomodel.BaseChatModel,
	msgs []Message,
	tools []Tool,
	cfg TurnConfig,
	cb Callbacks,
) (Result, error) {
	active, byName, err := e.bindTools(model, tools)
	if err != nil {
		return Result{}, err
	}
	schemaTokens, err := estimateToolSchemaTokens(tools)
	if err != nil {
		return Result{}, fmt.Errorf("engine: estimating tool schemas: %w", err)
	}
	in, identities := toEinoWithIdentities(msgs)
	if len(in) == 0 {
		return Result{}, errors.New("engine: no messages to send")
	}
	if err := rehydrateReferenceOnly(ctx, in, identities, byName, nil); err != nil {
		return Result{}, err
	}
	if cb.PrepareFreshHistory != nil {
		prepared := cb.PrepareFreshHistory(messagesFromEino(in, identities))
		if len(prepared) == 0 {
			return Result{}, errors.New("engine: fresh-history preparation removed every message")
		}
		in, identities = toEinoWithIdentities(prepared)
	}
	task := latestUserMessage(msgs)
	var content strings.Builder
	var usage Usage
	var evidence UsageEvidence
	return e.loop(ctx, active, byName, in, identities, schemaTokens, task, cfg.normalized(), 0, &content, &usage, &evidence, nil, nil, cb)
}

// normalized applies the defaults so the loop can read cfg without guarding.
func (c TurnConfig) normalized() TurnConfig {
	if c.MaxIters <= 0 {
		c.MaxIters = 1
	}
	return c
}

// ResumeTurnWithTools continues a checkpointed turn after the user decided on
// the gated tool call. approve=true executes the pending call (the caller's
// wrapper must grant it — the engine just re-runs it); approve=false injects a
// denial observation so the model can react, then the loop continues normally.
func (e *Engine) ResumeTurnWithTools(
	ctx context.Context,
	model einomodel.BaseChatModel,
	ck Checkpoint,
	tools []Tool,
	cfg TurnConfig,
	approve bool,
	denyNote string,
	cb Callbacks,
) (Result, error) {
	active, byName, err := e.bindTools(model, tools)
	if err != nil {
		return Result{}, err
	}
	schemaTokens, err := estimateToolSchemaTokens(tools)
	if err != nil {
		return Result{}, fmt.Errorf("engine: estimating tool schemas: %w", err)
	}
	if err := validateCheckpointContinuations(ck.Messages); err != nil {
		return Result{}, err
	}
	in, identities := restoreMessagesWithIdentities(ck.Messages)
	if len(in) == 0 {
		return Result{}, errors.New("engine: checkpoint has no messages")
	}
	if err := rehydrateReferenceOnly(ctx, in, identities, byName, ck.Pending); err != nil {
		return Result{Usage: ck.Usage}, err
	}
	// Reauthorize input before an approved pending call can produce a side effect.
	if len(ck.Pending) > 0 {
		if _, err := hydrateUserInputs(ctx, in, identities, cb.HydrateUserInput); err != nil {
			return Result{Usage: ck.Usage}, err
		}
	}

	checkpointHistory := make([]Message, 0, len(ck.Messages))
	for _, message := range ck.Messages {
		checkpointHistory = append(checkpointHistory, Message{
			Role: message.Role, Content: message.Content, ToolCallID: message.ToolCallID,
			Name: checkpointMessageName(message), ToolCalls: checkpointToolCalls(message.ToolCalls),
			Continuation: message.Continuation.Clone(),
			ID:           message.ID, Sequence: message.Sequence, Ephemeral: message.Ephemeral,
			InputAttachments: append([]backend.AttachmentReceipt(nil), message.InputAttachments...), InputAttachmentOwner: message.InputAttachmentOwner, InputAttachmentBindingID: message.InputAttachmentBindingID,
		})
	}
	task := latestUserMessage(checkpointHistory)
	cfg = cfg.normalized()
	if ck.MaxOutputTokens > 0 {
		if cfg.MaxOutputTokens > 0 && cfg.MaxOutputTokens != ck.MaxOutputTokens {
			return Result{Usage: ck.Usage}, errors.New("engine: resumed output-token limit differs from its checkpoint")
		}
		cfg.MaxOutputTokens = ck.MaxOutputTokens
	}
	// A resume must be able to take at least one more step, even when the
	// checkpoint already sits at the configured limit.
	if cfg.MaxIters <= ck.Iter {
		cfg.MaxIters = ck.Iter + 1
	}
	var content strings.Builder
	content.WriteString(ck.Content)
	usage := ck.Usage
	evidence := ck.UsageEvidence
	if cfg.MaxOutputTokens > 0 && evidence.Responses == 0 && ck.Iter > 0 {
		return Result{Usage: usage}, ErrOutputTokenUsageUnavailable
	}
	pending := ck.Pending
	// A verdict answers the FIRST PENDING CALL of the checkpoint. A recovery
	// snapshot has none (see Callbacks.OnCheckpoint), so there is nothing to
	// decide and the loop simply re-asks the model — without a verdict nobody
	// gave being applied to whatever it calls next.
	var dec *decision
	if len(pending) > 0 {
		dec = &decision{approve: approve, note: denyNote, question: ck.AwaitingReply}
	}
	return e.loop(ctx, active, byName, in, identities, schemaTokens, task, cfg, ck.Iter, &content, &usage, &evidence, pending, dec, cb)
}

// decision is the user's verdict on the FIRST pending call of a resumed turn.
type decision struct {
	question bool
	approve  bool
	note     string
	used     bool
}

// bindTools prepares the (optionally tool-bound) model and the tool index.
func (e *Engine) bindTools(model einomodel.BaseChatModel, tools []Tool) (einomodel.BaseChatModel, map[string]Tool, error) {
	if model == nil {
		return nil, nil, errors.New("engine: nil chat model")
	}
	byName := map[string]Tool{}
	for _, tool := range tools {
		switch tool.ResultPolicy {
		case "", backend.ToolResultRetain:
		case backend.ToolResultReferenceOnly:
			if tool.ExecRich == nil || tool.RehydrateResult == nil {
				return nil, nil, fmt.Errorf("engine: reference-only tool %q needs rich execution and a fresh reader", tool.Name)
			}
		default:
			return nil, nil, fmt.Errorf("engine: tool %q has unsupported result policy %q", tool.Name, tool.ResultPolicy)
		}
	}
	if len(tools) == 0 {
		return model, byName, nil
	}
	tcm, ok := model.(einomodel.ToolCallingChatModel)
	if !ok {
		return nil, nil, errors.New("engine: model does not support tool calling")
	}
	infos, err := toToolInfos(tools)
	if err != nil {
		return nil, nil, fmt.Errorf("engine: building tool schemas: %w", err)
	}
	bound, err := tcm.WithTools(infos)
	if err != nil {
		return nil, nil, fmt.Errorf("engine: binding tools: %w", err)
	}
	for _, t := range tools {
		byName[t.Name] = t
	}
	return bound, byName, nil
}

// loop is the shared tool-call loop for fresh and resumed turns. When pending
// is non-empty the first pass skips the model stream and executes the pending
// calls (a resume); dec applies to the first of them.
func (e *Engine) loop(
	ctx context.Context,
	active einomodel.BaseChatModel,
	byName map[string]Tool,
	in []*schema.Message,
	identities map[*schema.Message]historyIdentity,
	toolSchemaTokens int,
	task *Message,
	cfg TurnConfig,
	startIter int,
	content *strings.Builder,
	usage *Usage,
	evidence *UsageEvidence,
	pending []PendingCall,
	dec *decision,
	cb Callbacks,
) (Result, error) {
	for iter := startIter; iter < cfg.MaxIters; iter++ {
		if cfg.MaxOutputTokens > 0 && evidence.Responses > evidence.ReportedResponses {
			return Result{Usage: *usage, UsageEvidence: *evidence}, ErrOutputTokenUsageUnavailable
		}
		if len(pending) == 0 {
			if err := cb.abort(ctx); err != nil {
				return Result{}, err
			}
			var compacted bool
			var compactErr error
			in, identities, compacted, compactErr = compactBeforeRequest(ctx, in, identities, toolSchemaTokens, task, cfg)
			if compactErr != nil {
				return Result{}, compactErr
			}
			if compacted {
				if err := rehydrateReferenceOnly(ctx, in, identities, byName, nil); err != nil {
					return Result{Usage: *usage, UsageEvidence: *evidence}, err
				}
				if cfg.ContextBudgetTokens > 0 {
					estimate := requestContextEstimate(in, toolSchemaTokens, cfg.ContextBudgetTokens)
					if estimate.TotalTokens > estimate.BudgetTokens {
						return Result{Usage: *usage, UsageEvidence: *evidence}, &ContextBudgetError{
							Estimate: estimate,
							Reason:   "reopened reference-only tool results leave too little room for the current turn",
						}
					}
				}
			}
			// Offer a resumable snapshot: no tool call is in flight here, so the
			// checkpoint is coherent and resuming just re-asks the model. A compacted
			// replacement is checkpointed immediately even when the periodic cadence
			// would not otherwise fire, so recovery never restores stale history.
			if cb.OnCheckpoint != nil && (compacted || (cfg.CheckpointEvery > 0 && iter > startIter && (iter-startIter)%cfg.CheckpointEvery == 0)) {
				cb.checkpoint(Checkpoint{
					Messages:        checkpointMessagesWithIdentities(in, identities),
					Content:         content.String(),
					Usage:           *usage,
					UsageEvidence:   *evidence,
					MaxOutputTokens: cfg.MaxOutputTokens,
					Iter:            iter,
				})
			}
			modelInput, hydrateErr := hydrateUserInputs(ctx, in, identities, cb.HydrateUserInput)
			if hydrateErr != nil {
				return Result{Usage: *usage, UsageEvidence: *evidence}, hydrateErr
			}
			if cfg.ContextBudgetTokens > 0 {
				estimate := requestContextEstimate(modelInput, toolSchemaTokens, cfg.ContextBudgetTokens)
				if estimate.TotalTokens > estimate.BudgetTokens {
					return Result{Usage: *usage, UsageEvidence: *evidence}, &ContextBudgetError{Estimate: estimate, Reason: "uploaded user input leaves too little room for this turn"}
				}
			}
			started := time.Now()
			if cfg.MaxOutputTokens > 0 {
				if usage.OutputTokens >= cfg.MaxOutputTokens {
					return Result{Usage: *usage, UsageEvidence: *evidence}, &OutputTokenLimitError{Limit: cfg.MaxOutputTokens}
				}
			}
			callTokens := int(cfg.MaxOutputTokens - usage.OutputTokens)
			var opts []einomodel.Option
			if cfg.MaxOutputTokens > 0 {
				opts = append(opts, einomodel.WithMaxTokens(callTokens))
			}
			full, err := e.streamOnce(ctx, active, modelInput, content, usage, evidence, cb.OnDelta, opts...)
			if err != nil {
				cb.assistantMessage(AssistantMessage{Duration: time.Since(started)})
				return Result{Usage: *usage, UsageEvidence: *evidence}, err
			}
			if cfg.MaxOutputTokens > 0 && usage.OutputTokens > cfg.MaxOutputTokens {
				return Result{Usage: *usage, UsageEvidence: *evidence}, &OutputTokenLimitError{Limit: cfg.MaxOutputTokens}
			}
			if cfg.MaxOutputTokens > 0 && len(full.ToolCalls) > 0 && evidence.Responses > evidence.ReportedResponses {
				return Result{Usage: *usage, UsageEvidence: *evidence}, ErrOutputTokenUsageUnavailable
			}
			if cb.HydrateToolCalls != nil && len(full.ToolCalls) > 0 {
				full.ToolCalls = cloneToolCalls(cb.HydrateToolCalls(full))
			}
			continuation, err := backend.ContinuationMetadataFromExtra(full.Extra)
			if err != nil {
				cb.assistantMessage(AssistantMessage{Duration: time.Since(started)})
				return Result{}, fmt.Errorf("engine: invalid model continuation metadata: %w", err)
			}
			cb.assistantMessage(AssistantMessage{
				Content: full.Content, HasToolCalls: len(full.ToolCalls) > 0, ToolCalls: cloneToolCalls(full.ToolCalls),
				Continuation: continuation.Clone(),
				Complete:     true, Duration: time.Since(started),
			})
			if len(full.ToolCalls) == 0 {
				return Result{Content: content.String(), FinalContent: full.Content, Usage: *usage, UsageEvidence: *evidence}, nil
			}
			// Feed the assistant's tool-call message back, then execute each
			// call and append its observation.
			in = append(in, full)
			pending = pendingFromToolCalls(full.ToolCalls)
		}

		// Images returned by tools are collected and appended once, after all
		// tool messages: the OpenAI wire format requires each tool_call to be
		// answered by a contiguous tool message, and image content must ride on
		// a user message, so the images become a single follow-up user turn.
		var turnImages []ToolImage
		for len(pending) > 0 {
			pc := pending[0]

			// Resolve the original ask call with the user's reply. Executing it
			// again would open a second question instead of continuing this turn.
			if dec != nil && !dec.used && dec.question && dec.approve {
				dec.used = true
				cb.tool(ToolEvent{ID: pc.ID, Name: pc.Name, Args: pc.Args, Result: dec.note})
				in = append(in, schema.ToolMessage(dec.note, pc.ID, schema.WithToolName(pc.Name)))
				pending = pending[1:]
				continue
			}

			// A resumed denial: answer the gated call with a denial observation
			// instead of executing it.
			if dec != nil && !dec.used && !dec.approve {
				dec.used = true
				result := "the user denied this tool call"
				if dec.note != "" {
					result += ": " + dec.note
				}
				cb.tool(ToolEvent{ID: pc.ID, Name: pc.Name, Args: pc.Args, Result: result, Err: false})
				in = append(in, schema.ToolMessage(result, pc.ID, schema.WithToolName(pc.Name)))
				pending = pending[1:]
				continue
			}
			if dec != nil && !dec.used {
				dec.used = true // approved: execute normally (the wrapper grants it)
			}

			if err := cb.abort(ctx); err != nil {
				return Result{}, err
			}
			started := time.Now()
			cb.toolStart(pc.ID, pc.Name, pc.Args)
			observation, execErr := execute(ctx, byName, pc)
			if ie := asInterrupt(execErr); ie != nil {
				// Pause: checkpoint the conversation with the un-executed calls
				// (this one first) so the run resumes exactly here.
				return Result{
					Content: content.String(), Usage: *usage, UsageEvidence: *evidence,
					Interrupt: &Interrupt{
						Tool: ie.Tool, Args: ie.Args, RequestID: ie.RequestID,
						Question: ie.Question, Questions: ie.Questions,
						Checkpoint: Checkpoint{
							AwaitingReply:   ie.Question != "",
							Messages:        checkpointMessagesWithIdentities(in, identities),
							Pending:         pending,
							Content:         content.String(),
							Usage:           *usage,
							UsageEvidence:   *evidence,
							MaxOutputTokens: cfg.MaxOutputTokens,
							Iter:            iter,
						},
					},
				}, nil
			}
			tool := byName[pc.Name]
			referenceOnly := tool.ResultPolicy == backend.ToolResultReferenceOnly
			failed := execErr != nil
			result := observation.Text
			images := observation.Images
			sources := validatedSources(observation.Sources)
			var presentation *resulttypes.ProviderPresentation
			var resultReference *backend.ToolResultReference
			unavailable := false
			if referenceOnly {
				images = nil
				sources = nil
				presentation = nil
				if execErr != nil {
					result = backend.ToolResultUnavailablePlaceholder
					unavailable = true
				} else {
					if len(observation.Images) != 0 || strings.TrimSpace(observation.Text) == "" {
						return Result{Usage: *usage, UsageEvidence: *evidence}, ErrToolResultReferenceUnavailable
					}
					ref, err := BindToolResultReference(pc.Name, pc.ID, pc.Args, observation.ResultReference, observation.Receipt)
					if err != nil {
						return Result{Usage: *usage, UsageEvidence: *evidence}, ErrToolResultReferenceUnavailable
					}
					resultReference = &ref
				}
			} else {
				if len(observation.ResultReference) != 0 || len(observation.Receipt) != 0 {
					return Result{Usage: *usage, UsageEvidence: *evidence}, ErrToolResultReferenceUnavailable
				}
				if execErr != nil {
					result = "error: " + execErr.Error()
					images, sources = nil, nil
				} else if result == "" && len(images) > 0 {
					result = fmt.Sprintf("[returned %d image(s); shown below]", len(images))
				}
				if execErr == nil && observation.Presentation != nil && observation.Presentation.Validate() == nil {
					presentation = observation.Presentation.Clone()
					if presentation.MCPApp != nil && len(sources) == 0 {
						presentation.MCPApp = nil
					}
				}
			}
			turnImages = append(turnImages, images...)
			eventResult := result
			if referenceOnly && resultReference != nil {
				eventResult = backend.ToolResultReferencePlaceholder
			}
			modelResult := result
			if len(sources) > 0 {
				modelResult += "\n\nSource references are attached to this successful tool receipt. If you use this evidence, cite it as [[tool:" + compactToolCitationReference(pc.ID) + "]]. Do not invent a URL or source reference."
				objects := make([]resulttypes.SourceObject, len(sources))
				for i, source := range sources {
					objects[i] = source.Object
				}
				if guidance := resulttypes.CitationGuidance("Railgrid objects this call read:", objects); guidance != "" {
					modelResult += "\n\n" + guidance
				}
			}
			cb.tool(ToolEvent{
				ID: pc.ID, Name: pc.Name, Args: pc.Args, Result: eventResult, Err: failed, Duration: time.Since(started),
				Sources: cloneSourceReferences(sources), Presentation: presentation.Clone(),
			})
			toolMessage := schema.ToolMessage(modelResult, pc.ID, schema.WithToolName(pc.Name))
			in = append(in, toolMessage)
			if referenceOnly {
				identity := historyIdentity{resultUnavailable: unavailable}
				if resultReference != nil {
					ref := resultReference.Clone()
					identity.resultReference = &ref
				}
				identities[toolMessage] = identity
			}
			pending = pending[1:]
		}
		// A durable result write may have failed in OnTool, including on the
		// final allowed tool round. Check before reporting a successful limit
		// stop or issuing another model request.
		if err := cb.abort(ctx); err != nil {
			return Result{Usage: *usage, UsageEvidence: *evidence}, err
		}
		if msg := imageUserMessage(turnImages); msg != nil {
			in = append(in, msg)
			identities[msg] = historyIdentity{ephemeral: true}
		}
	}

	// Ran out of iterations mid-loop: surface what we have plus a marker so
	// the transcript is honest about the truncation.
	const toolCallLimitNotice = "[stopped: reached the tool-call limit for one turn]"
	content.WriteString("\n\n" + toolCallLimitNotice)
	return Result{Content: content.String(), FinalContent: toolCallLimitNotice, Usage: *usage, UsageEvidence: *evidence}, nil
}

// execute runs one tool call, preferring the rich executor. The returned error
// may be an *InterruptError (approval gate) — callers check before treating it
// as a failure observation.
func execute(ctx context.Context, byName map[string]Tool, pc PendingCall) (Observation, error) {
	tool, ok := byName[pc.Name]
	if !ok {
		return Observation{}, fmt.Errorf("unknown tool %q", pc.Name)
	}
	ctx = backend.WithToolCallID(ctx, pc.ID)
	switch {
	case tool.ExecRich != nil:
		return tool.ExecRich(ctx, pc.Args)
	case tool.Exec != nil:
		out, err := tool.Exec(ctx, pc.Args)
		return Observation{Text: out}, err
	default:
		return Observation{}, fmt.Errorf("tool %q has no executor", pc.Name)
	}
}

// streamOnce streams a single model response, forwarding content deltas and
// accumulating usage, and returns the concatenated full message (which may
// carry tool calls).
func (e *Engine) streamOnce(ctx context.Context, model einomodel.BaseChatModel, in []*schema.Message, content *strings.Builder, usage *Usage, evidence *UsageEvidence, onDelta func(string), opts ...einomodel.Option) (*schema.Message, error) {
	evidence.Responses++
	stream, err := model.Stream(ctx, in, opts...)
	if err != nil {
		return nil, fmt.Errorf("engine: start stream: %w", err)
	}
	defer stream.Close()

	var chunks []*schema.Message
	var reported bool
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("engine: stream recv: %w", err)
		}
		if chunk == nil {
			continue
		}
		chunks = append(chunks, chunk)
		if chunk.Content != "" {
			content.WriteString(chunk.Content)
			if onDelta != nil {
				onDelta(chunk.Content)
			}
		}
		if u := chunk.ResponseMeta; u != nil && u.Usage != nil {
			// Providers report cumulative usage on the final chunk of each
			// response; add per response, not per chunk.
			usage.InputTokens += int64(u.Usage.PromptTokens)
			usage.OutputTokens += int64(u.Usage.CompletionTokens)
			reported = true
		}
	}
	if reported {
		evidence.ReportedResponses++
	}
	if len(chunks) == 0 {
		return nil, errors.New("engine: model returned an empty stream")
	}
	full, err := schema.ConcatMessages(chunks)
	if err != nil {
		return nil, fmt.Errorf("engine: concatenating stream: %w", err)
	}
	return full, nil
}

// toToolInfos converts engine tools to Eino tool schemas. Built-in families
// use the lightweight ParameterInfo map; pass-through tools (MCP) carry a raw
// JSON schema document.
func toToolInfos(tools []Tool) ([]*schema.ToolInfo, error) {
	out := make([]*schema.ToolInfo, 0, len(tools))
	for _, t := range tools {
		info := &schema.ToolInfo{Name: t.Name, Desc: t.Desc}
		switch {
		case t.JSONSchema != nil:
			raw, err := json.Marshal(t.JSONSchema)
			if err != nil {
				return nil, fmt.Errorf("tool %s: marshal schema: %w", t.Name, err)
			}
			js := &jsonschema.Schema{}
			if err := json.Unmarshal(raw, js); err != nil {
				return nil, fmt.Errorf("tool %s: parse schema: %w", t.Name, err)
			}
			info.ParamsOneOf = schema.NewParamsOneOfByJSONSchema(js)
		default:
			params := map[string]*schema.ParameterInfo{}
			for name, p := range t.Params {
				params[name] = &schema.ParameterInfo{
					Type:     einoDataType(p.Type),
					Desc:     p.Desc,
					Required: p.Required,
					Enum:     p.Enum,
				}
			}
			info.ParamsOneOf = schema.NewParamsOneOfByParams(params)
		}
		out = append(out, info)
	}
	return out, nil
}

func einoDataType(t string) schema.DataType {
	switch t {
	case "integer":
		return schema.Integer
	case "number":
		return schema.Number
	case "boolean":
		return schema.Boolean
	case "array":
		return schema.Array
	case "object":
		return schema.Object
	default:
		return schema.String
	}
}

// imageUserMessage builds a synthetic user turn carrying tool-returned images
// as vision input, or nil when there are none. Images beyond maxTurnImages are
// dropped with a note so the truncation is honest rather than silent.
func imageUserMessage(imgs []ToolImage) *schema.Message {
	if len(imgs) == 0 {
		return nil
	}
	note := "Images returned by the preceding tool call(s):"
	if len(imgs) > maxTurnImages {
		note += fmt.Sprintf(" (showing the first %d of %d)", maxTurnImages, len(imgs))
		imgs = imgs[:maxTurnImages]
	}
	parts := []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeText, Text: note}}
	for _, img := range imgs {
		if len(img.Data) == 0 {
			continue
		}
		b64 := base64.StdEncoding.EncodeToString(img.Data)
		mime := img.MIMEType
		if mime == "" {
			mime = "image/jpeg"
		}
		parts = append(parts, schema.MessageInputPart{
			Type: schema.ChatMessagePartTypeImageURL,
			Image: &schema.MessageInputImage{
				MessagePartCommon: schema.MessagePartCommon{Base64Data: &b64, MIMEType: mime},
				Detail:            schema.ImageURLDetailAuto,
			},
		})
	}
	if len(parts) == 1 { // text note only: every image was empty
		return nil
	}
	return &schema.Message{Role: schema.User, UserInputMultiContent: parts}
}

func toEinoWithIdentities(msgs []Message) ([]*schema.Message, map[*schema.Message]historyIdentity) {
	out := make([]*schema.Message, 0, len(msgs))
	for _, m := range msgs {
		role := schema.RoleType(m.Role)
		switch m.Role {
		case RoleSystem, RoleUser, RoleAssistant, RoleTool:
		default:
			// Unknown roles are treated as user content so nothing is dropped
			// silently.
			role = schema.User
		}
		message := &schema.Message{
			Role: role, Content: m.Content, Name: m.Name,
			ToolCalls: cloneToolCalls(m.ToolCalls), ToolCallID: m.ToolCallID,
		}
		if role == schema.Assistant {
			message.Extra = m.Continuation.EinoExtra()
		}
		if role == schema.Tool {
			message.ToolName = m.Name
		}
		out = append(out, message)
	}
	return out, identitiesFromMessages(msgs, out)
}
