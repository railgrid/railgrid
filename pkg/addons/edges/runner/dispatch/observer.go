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

package dispatch

import (
	"context"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// Observer receives what an attempt's stream says, as it says it.
//
// Every method is optional in the sense that Noop satisfies all of them: a
// caller that only wants the Outcome passes Noop and gets exactly that. A
// caller with a transcript to keep, or a cancel flag of its own to honour,
// implements the methods it needs and embeds Noop for the rest.
//
// Nothing here is a verdict. The stream is reported, not interpreted: whether
// a tool call should have been allowed, or whether a question is one the
// caller's users may answer, is the caller's business after Follow returns.
type Observer interface {
	// Text receives prose the harness produced, in order. A caller showing a
	// person the turn streams it; one that only records it concatenates it.
	// Summary.Text is the same prose, accumulated, so a caller need not.
	Text(delta string)
	// ToolStart announces a tool call the harness began. ID correlates it
	// with its ToolEnd. A call the harness reported in one piece produces
	// both at once.
	ToolStart(id, name, args string)
	// ToolEnd reports a tool call finishing. An attempt that ended with a call
	// still open produces a ToolEnd for it with OutcomeUnknown set and Result saying
	// so, so a transcript never holds a call open forever.
	ToolEnd(ToolResult)
	// Checkpoint offers a point the attempt can be re-joined at — nothing is
	// half-consumed when it fires. A caller that survives its own restart
	// persists it; one that does not ignores it.
	Checkpoint(Snapshot)
	// Aborted is consulted at every point the follow could stop cleanly: before
	// each reconnect and between quiet streams. A non-nil error stops the
	// follow with that error and Outcome.Receipt as last read. This is how a
	// caller's own durable cancel flag — one that outlives the context it
	// handed in — reaches the loop.
	Aborted(ctx context.Context) error
}

// ToolLocation aliases the shared harness file location type.
type ToolLocation = harness.ToolLocation

// ToolDiff aliases the shared harness file diff summary type.
type ToolDiff = harness.ToolDiff

// ToolMeta carries optional standard ACP presentation metadata for a tool call.
type ToolMeta struct {
	Title     string         `json:"title,omitempty"`
	Kind      string         `json:"kind,omitempty"`
	Locations []ToolLocation `json:"locations,omitempty"`
	Diffs     []ToolDiff     `json:"diffs,omitempty"`
}

// PlanEntry aliases the shared harness plan entry type.
type PlanEntry = harness.PlanEntry

// PlanUpdate aliases the shared harness plan update payload (items or markdown).
type PlanUpdate = harness.PlanUpdate

// ToolResult is one finished tool call.
type ToolResult struct {
	ID     string
	Name   string
	Args   string
	Result string
	Failed bool
	// ExitCode is the process exit receipt, including an explicitly reported zero.
	ExitCode       *int64
	OutcomeUnknown bool
	// Duration is the elapsed time reported by the harness, when available.
	Duration time.Duration
	// Meta carries optional structured ACP presentation metadata.
	Meta ToolMeta
}

// AssistantResult is the completed assistant response and its active model
// time. It is an optional observer extension for consumers that bill or render
// model timing separately from tool timing.
type AssistantResult struct {
	Content  string
	Complete bool
	Duration time.Duration
}

// AssistantObserver is an optional Observer extension. It is called only when
// the receipt confirms successful completion; incomplete assistant output is
// already available through Text.
type AssistantObserver interface {
	Assistant(AssistantResult)
}

// ReasoningObserver is an optional Observer extension receiving model reasoning
// deltas separately from assistant prose. Reasoning is never accumulated into
// Summary.Text or Summary.Final.
type ReasoningObserver interface {
	Reasoning(delta string)
}

// ToolMetaObserver is an optional Observer extension receiving structured ACP
// tool metadata on tool start. It is deliberately not implemented on Noop so
// observers that embed Noop and override ToolStart continue to receive calls.
type ToolMetaObserver interface {
	ToolStartWithMeta(id, name, args string, meta ToolMeta)
}

// PlanObserver is an optional Observer extension receiving ACP session plan
// updates separately from assistant prose.
type PlanObserver interface {
	Plan(entries []PlanEntry)
}

// PlanUpdateObserver is an optional Observer extension receiving ACP Plan
// Operations updates (both items checklists and markdown plans) and removals.
type PlanUpdateObserver interface {
	PlanUpdate(plan PlanUpdate)
	PlanRemoved(planID string)
}

// ModeObserver is an optional Observer extension receiving ACP session mode
// changes separately from assistant prose.
type ModeObserver interface {
	Mode(mode string)
}

// ModeTransitionObserver is an optional Observer extension receiving ACP mode
// updates along with whether the update occurred while a prompt was in flight.
type ModeTransitionObserver interface {
	ModeChanged(mode string, inPrompt bool)
}

// ConfigOptionValue aliases harness.ConfigOptionEntry.
type ConfigOptionValue = harness.ConfigOptionEntry

// ConfigOption aliases harness.ConfigOption.
type ConfigOption = harness.ConfigOption

// AvailableCommand describes one slash command advertised by an ACP session.
type AvailableCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SessionMetaObserver is an optional Observer extension receiving live ACP
// config options and advertised slash commands.
type SessionMetaObserver interface {
	ConfigOptions(options []ConfigOption)
	AvailableCommands(commands []AvailableCommand)
}

// ConfigOptionsTransitionObserver is an optional Observer extension receiving
// live ACP config options along with whether the update occurred while a prompt
// was actively executing.
type ConfigOptionsTransitionObserver interface {
	ConfigOptionsChanged(options []ConfigOption, inPrompt bool)
}

// SessionTitleObserver is an optional Observer extension receiving live ACP
// session title updates separately from assistant prose.
type SessionTitleObserver interface {
	SessionTitle(title string)
}

// ContextUsage holds live ACP context window and token usage reported mid-turn.
type ContextUsage struct {
	Used         int64 `json:"used,omitempty"`
	Size         int64 `json:"size,omitempty"`
	InputTokens  int64 `json:"inputTokens,omitempty"`
	OutputTokens int64 `json:"outputTokens,omitempty"`
}

// FocusObserver is an optional Observer extension receiving high-level focus
// sentences describing what the agent is currently working on.
type FocusObserver interface {
	Focus(focus string)
}

// ContextUsageObserver is an optional Observer extension receiving live ACP
// context window fill and token usage updates.
type ContextUsageObserver interface {
	ContextUsage(usage ContextUsage)
}

// ToolUpdateObserver is an optional Observer extension receiving mid-flight
// refinements and live streamed output for an in-progress tool call.
type ToolUpdateObserver interface {
	ToolUpdate(id, name, args string, meta ToolMeta, output string)
}

// SubagentStatus names where a harness-spawned subagent stands.
type SubagentStatus string

const (
	SubagentRunning   SubagentStatus = "running"
	SubagentCompleted SubagentStatus = "completed"
	SubagentFailed    SubagentStatus = "failed"
	SubagentCancelled SubagentStatus = "cancelled"
)

// SubagentStep is one recorded message or tool call inside a subagent.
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

// SubagentState is the normalized live & replayable view of one harness subagent.
type SubagentState struct {
	ID               string         `json:"id"`
	ParentSubagentID string         `json:"parentSubagentID,omitempty"`
	CallID           string         `json:"callID,omitempty"`
	ConversationID   string         `json:"conversationID,omitempty"`
	Role             string         `json:"role"`
	AgentType        string         `json:"agentType,omitempty"`
	Model            string         `json:"model,omitempty"`
	Prompt           string         `json:"prompt,omitempty"`
	Status           SubagentStatus `json:"status"`
	Steps            []SubagentStep `json:"steps,omitempty"`
	Final            string         `json:"final,omitempty"`
	Error            string         `json:"error,omitempty"`
	DurationMS       int64          `json:"durationMs,omitempty"`
	Inferred         bool           `json:"inferred,omitempty"`
}

// SubagentObserver is an optional Observer extension receiving subagent updates.
type SubagentObserver interface {
	Subagent(SubagentState)
}

// Noop satisfies Observer and does nothing. Embed it to implement a subset.
type Noop struct{}

func (Noop) Text(string)                      {}
func (Noop) Reasoning(string)                 {}
func (Noop) Plan([]PlanEntry)                 {}
func (Noop) Mode(string)                      {}
func (Noop) ToolStart(string, string, string) {}
func (Noop) ToolEnd(ToolResult)               {}
func (Noop) Checkpoint(Snapshot)              {}
func (Noop) Aborted(context.Context) error    { return nil }
func (Noop) Assistant(AssistantResult)        {}
func (Noop) Subagent(SubagentState)           {}

var _ Observer = Noop{}
