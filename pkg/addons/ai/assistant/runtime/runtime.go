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

// Package runtime is the seam between the turn the engine owns and the loop
// that executes it.
//
// The engine owns the TURN: admission, the lease, the transcript and the
// journal, requests to a person, cancellation and recovery. A Runtime owns
// what happens inside one: asking a model, running the tools it calls, and
// reporting what came of it. Three speak this seam: the in-process model
// loop (runtime/model), an ADK loop, and a coding harness on an edge
// machine. Nothing here says how a turn is executed; the state a runtime
// keeps to resume one, a checkpoint or a session, is opaque JSON to
// everything above it.
package runtime

import (
	"context"
	"encoding/json"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// Role is who a Message is from.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Message is one entry of the conversation a turn runs over. An assistant
// message may carry ToolCalls; each is answered by a tool message naming its
// ID in ToolCallID, before anything else follows.
type Message struct {
	// ID, when populated (e.g. by DrainSteering), identifies the durable item
	// this message came from so runtimes can derive deterministic request IDs.
	ID         string     `json:"id,omitempty"`
	Role       Role       `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"toolCalls,omitempty"`
	ToolCallID string     `json:"toolCallID,omitempty"`
	// Name is the tool a tool message answers.
	Name string `json:"name,omitempty"`
	// Continuation is what the wire that produced an assistant message needs
	// to be sent it back, opaque to everything else: Anthropic's signed
	// thinking blocks, which a tool round must return to the model that
	// wrote them. It lives in a turn's checkpoint and is not kept in the
	// transcript, so the next turn starts without it.
	Continuation json.RawMessage `json:"continuation,omitempty"`
	// Attachments are the uploads a user message carries, by id: pointers
	// only. Input.Hydrate supplies what they are each time the message is
	// sent to a model, so neither a checkpoint nor the transcript ever holds
	// their bytes.
	Attachments []string `json:"attachments,omitempty"`
	// Images are what the model is shown with the message: on a user
	// message, what Hydrate made of Attachments, on the copy sent to the
	// model only; on a tool message, what the call showed (tools.Show), for
	// as long as the turn that made the call runs. Never stored: a turn
	// that is resumed, and every later turn, has the tool's text alone.
	Images []Image `json:"-"`
}

// Image is an image a message shows the model: one a person attached, or one
// a tool's call returned.
type Image = tools.Image

// Hydrated is what a message's attachments are at model time: text the
// model reads after the message's own (a small text file inline, a note on
// a file it cannot see) and images it looks at.
type Hydrated struct {
	Text   string
	Images []Image
}

// Plan is a turn's checklist or markdown plan as carried by x.*.plan journal events.
type Plan struct {
	PlanID   string     `json:"planId,omitempty"`
	PlanType string     `json:"planType,omitempty"`
	Title    string     `json:"title,omitempty"`
	Steps    []PlanStep `json:"steps,omitempty"`
	Content  string     `json:"content,omitempty"`
	Path     string     `json:"path,omitempty"`
}

// PlanStep is one item of a turn's plan checklist.
type PlanStep struct {
	Content    string `json:"content"`
	ActiveForm string `json:"activeForm,omitempty"`
	Status     string `json:"status"`
	Priority   string `json:"priority,omitempty"`
}

// ToolLocation represents a file path and optional line referenced by a tool call.
type ToolLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

// ToolDiff summarizes a file diff emitted by a tool call.
type ToolDiff struct {
	Path      string `json:"path"`
	Additions int    `json:"additions,omitempty"`
	Deletions int    `json:"deletions,omitempty"`
}

// ToolMeta carries optional ACP presentation metadata (locations, diffs) on a
// tool call without making runtime.ToolCall non-comparable.
type ToolMeta struct {
	Locations []ToolLocation `json:"locations,omitempty"`
	Diffs     []ToolDiff     `json:"diffs,omitempty"`
}

// ToolCall is a call a model asked for. Arguments is the model's JSON text.
type ToolCall struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	Arguments        string    `json:"arguments"`
	ThoughtSignature string    `json:"thoughtSignature,omitempty"`
	Title            string    `json:"title,omitempty"`
	Kind             string    `json:"kind,omitempty"`
	Meta             *ToolMeta `json:"-"`
}

// Turn names the turn a runtime works on.
type Turn struct {
	Scope     assistant.Scope
	SessionID string
	TurnID    string
	Actor     string
}

// Limits bound one turn. Zero is the runtime's default.
type Limits struct {
	// MaxToolRounds caps model responses that call tools.
	MaxToolRounds int
	// MaxOutputTokens caps the tokens of one model response.
	MaxOutputTokens int64
}

// Input is a turn's material.
type Input struct {
	// System is the system prompt, in parts. It is rebuilt for every start
	// and every resume and never checkpointed, so it always speaks with the
	// authority the turn has now.
	System []string
	// TurnSystem holds volatile per-turn system instructions (e.g. timestamp,
	// page annotations, turn-selected skills) kept separate from the
	// session-invariant System prefix so prompt caches hit across turns.
	TurnSystem []string
	// CacheKey is an opaque session-scoped key derived by the engine for
	// sticky prompt-cache routing.
	CacheKey string
	// Messages is the conversation, the turn's own user message last. A
	// resume takes the conversation from its state instead.
	Messages []Message
	// Tools are the turn's tools, already assembled (tools.Assemble).
	Tools []tools.Tool
	// Models are the model and its fallbacks, in order. A harness reads the
	// credential of the first.
	Models []resolve.Settings
	Limits Limits
	// SessionState is what the runtime last stored for the session through
	// Sink.SessionState: a harness's session id, say.
	SessionState json.RawMessage
	// Config is the runtime's own configuration, from Plan.RuntimeConfig,
	// of a type the runtime that reads it defines (harness.Config, say).
	// Like System it is rebuilt for every start and resume and never
	// checkpointed, so it may carry a credential.
	Config any
	// Hydrate reads the attachments of a user message (Message.Attachments)
	// for a model request: from Plan.Hydrate, rebuilt for every start and
	// resume and never checkpointed. Nil sends the messages without them. A
	// runtime that cannot show a model images may ignore it.
	Hydrate func(ctx context.Context, attachments []string) (Hydrated, error)
}

// Decision is a person's answer to a parked turn.
type Decision struct {
	Kind assistant.RequestKind
	// CallID is the parked call the decision answers; a runtime applies it
	// to that call only.
	CallID string
	// Approved is the verdict on an approval.
	Approved bool
	// OptionID optionally selects one advertised permission option (e.g. ExitPlanMode choices).
	OptionID string
	// Answer is the reply to a question.
	Answer string
	// Note is a person's reason, shown to the model with a denial.
	Note string
}

// Resumption continues a turn: one that parked, with the person's Decision,
// or one whose worker died, from its last checkpoint with no Decision.
type Resumption struct {
	// State is the Parked.State or the last Sink.Checkpoint, verbatim.
	State json.RawMessage
	// Decision is nil for a recovery.
	Decision *Decision
	// Input is rebuilt for the resume, its Messages empty: a connection may
	// have moved, a model been replaced, a limit raised since the turn
	// stopped.
	Input Input
}

// Status is how a turn ended.
type Status string

const (
	StatusCompleted Status = "completed"
	// StatusParked: the turn needs a person; Outcome.Parked says what for.
	StatusParked Status = "parked"
	// StatusFailed: the error is returned with the Outcome.
	StatusFailed Status = "failed"
	// StatusCanceled: the turn was stopped, by a person or the engine.
	StatusCanceled Status = "canceled"
)

// Parked is a turn stopped on a person: approving a call, or answering a
// question.
type Parked struct {
	Kind assistant.RequestKind
	// CallID is the call the request is about.
	CallID string
	Prompt string
	// Payload is what the person is shown, from the tool's Park.
	Payload json.RawMessage
	// State is what Resume takes back.
	State json.RawMessage
}

// Outcome is what a turn came to.
type Outcome struct {
	Status Status
	// Final is the answer: the last model response, or a notice when the
	// turn ran out of rounds. Empty unless completed.
	Final string
	// Usage is the turn's whole consumption, resumes included.
	Usage  assistant.Usage
	Parked *Parked
	// Result is a structured result a runtime reports beside Final, such as
	// a harness's repository result. Opaque here.
	Result json.RawMessage
}

// StopReasonToolLimit is AssistantMessage.StopReason when a turn stopped
// because it hit its tool-call round cap.
const StopReasonToolLimit = "tool_limit"

// StopReasonCompactionLoop is AssistantMessage.StopReason when a turn stopped
// because repeated context compactions occurred without forward progress.
const StopReasonCompactionLoop = "compaction_loop"

// StopReasonMaxTokens is AssistantMessage.StopReason when a turn stopped
// because the model response hit its output token cap.
const StopReasonMaxTokens = "max_tokens"

// StopReasonRefusal is AssistantMessage.StopReason when a turn stopped
// because the model refused the request.
const StopReasonRefusal = "refusal"

// StopReasonToolErrorLoop is AssistantMessage.StopReason when a turn stopped
// because tool calls failed or looped repeatedly without recovery.
const StopReasonToolErrorLoop = "tool_error_loop"

// AssistantMessage is one complete model response, reported before its
// calls run. A response without calls is the final one.
type AssistantMessage struct {
	Content   string
	Phase     assistant.Phase
	ToolCalls []ToolCall
	// Model is the model that answered, after any fallback.
	Model      string
	Duration   time.Duration
	StopReason string
}

// ToolResult is a call that finished.
type ToolResult struct {
	Call           ToolCall
	Result         string
	Error          bool
	ExitCode       *int64
	OutcomeUnknown bool
	Duration       time.Duration
}

// Sink is the engine's half of a turn in flight: progress out, and the
// questions a runtime asks at the points where nothing is half done.
type Sink interface {
	// Delta is answer text as it streams, and Reasoning reasoning text.
	Delta(text string)
	Reasoning(text string)
	// AssistantMessage is a complete model response.
	AssistantMessage(ctx context.Context, message AssistantMessage) error
	// Compacted reports that the conversation was replaced by Retained
	// (the user messages kept verbatim) and Summary, so the next turn starts
	// from the same place.
	Compacted(ctx context.Context, summary string, retained []string) error
	// ToolStart and ToolEnd bracket a call.
	ToolStart(ctx context.Context, call ToolCall) error
	ToolEnd(ctx context.Context, result ToolResult) error
	// Checkpoint stores resume state taken where no call is half done.
	Checkpoint(ctx context.Context, state json.RawMessage) error
	// SessionState stores what the runtime keeps between turns.
	SessionState(ctx context.Context, state json.RawMessage) error
	// DrainSteering is the user messages sent while the turn ran, each once;
	// a runtime takes them before every model request.
	DrainSteering(ctx context.Context) ([]Message, error)
	// Aborted is non-nil once the turn is to stop: asked before every model
	// request and every call.
	Aborted(ctx context.Context) error
}

// EventSink is a Sink that also journals an add-on's own events, of type
// x.<addon>.<name>: a plan's progress, say. A runtime asks for it with a
// type assertion; a Sink without it is not told.
type EventSink interface {
	Event(ctx context.Context, typ assistant.EventType, data json.RawMessage) error
}

// NoticeSink is a Sink that records a turn notice in the transcript. A
// runtime asks for it with a type assertion; a Sink without it is not told.
type NoticeSink interface {
	Notice(ctx context.Context, text string) error
}

// ToolUpdateSink is a Sink that accepts mid-flight metadata and live output
// updates for an already-started tool call. A runtime asks for it with a type
// assertion; a Sink without it simply waits for ToolEnd.
type ToolUpdateSink interface {
	ToolUpdate(ctx context.Context, call ToolCall, output string) error
}

// SteeringNotifier is an optional interface a Sink may implement so a runtime
// waiting on a remote stream can wake immediately when a steer arrives.
type SteeringNotifier interface {
	SteeringReady() <-chan struct{}
}

// SubagentStep is one recorded message or tool call inside a harness subagent.
type SubagentStep struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // "message" | "tool"
	Phase      string `json:"phase,omitempty"`
	Text       string `json:"text,omitempty"`
	Name       string `json:"name,omitempty"`
	Args       string `json:"args,omitempty"`
	Status     string `json:"status,omitempty"`
	Result     string `json:"result,omitempty"`
	Failed     bool   `json:"failed,omitempty"`
	ExitCode   *int64 `json:"exitCode,omitempty"`
	DurationMS int64  `json:"durationMs,omitempty"`
}

// Subagent is a harness-spawned subagent's live & replayable state recorded
// on the parent turn's session.
type Subagent struct {
	ID               string         `json:"id"`
	ParentSubagentID string         `json:"parentSubagentID,omitempty"`
	CallID           string         `json:"callID,omitempty"`
	ConversationID   string         `json:"conversationID,omitempty"`
	Role             string         `json:"role"`
	AgentType        string         `json:"agentType,omitempty"`
	Model            string         `json:"model,omitempty"`
	Prompt           string         `json:"prompt,omitempty"`
	Status           string         `json:"status"` // "running" | "completed" | "failed" | "cancelled"
	Steps            []SubagentStep `json:"steps,omitempty"`
	Final            string         `json:"final,omitempty"`
	Error            string         `json:"error,omitempty"`
	DurationMS       int64          `json:"durationMs,omitempty"`
	Inferred         bool           `json:"inferred,omitempty"`
}

// SubagentSink is a Sink that records durable subagent progress items in the
// session transcript. A runtime asks for it with a type assertion.
type SubagentSink interface {
	Subagent(ctx context.Context, sub Subagent) error
}

// Runtime executes turns.
type Runtime interface {
	// Start runs a fresh turn.
	Start(ctx context.Context, turn Turn, in Input, sink Sink) (Outcome, error)
	// Resume continues a parked or interrupted one.
	Resume(ctx context.Context, turn Turn, r Resumption, sink Sink) (Outcome, error)
	// Stop stops a turn in flight and returns promptly. In process, canceling
	// the turn's context is the whole mechanism; a runtime that left a turn
	// running elsewhere goes and stops it.
	Stop(ctx context.Context, turn Turn) error
}

// RemoteCanceler is a Runtime whose turns may keep work running outside this
// process while parked or after a worker dies (a coding harness on an edge
// machine, say). When such a turn is interrupted with no local runner holding
// it, the engine resumes it so the runtime can cancel the remote work before
// the turn finishes.
type RemoteCanceler interface {
	NeedsRemoteCancel() bool
}

// ParkedCanceler is an optional interface implemented by a RemoteCanceler
// runtime that can synchronously cancel a parked remote attempt (such as a
// harness attempt in PhaseNeedsInput) before a superseding turn takes over.
type ParkedCanceler interface {
	CancelParked(ctx context.Context, turn Turn, state json.RawMessage, in Input) error
}
