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

// Package assistant holds the vocabulary of the shared LLM assistant: the
// sessions, turns, transcript items, journal events, tool calls, requests and
// attachments that the agents and apps add-ons both build on. The types carry
// no behaviour beyond validation; storage lives in the store package, and the
// turn engine, model client and verbs are built on top of it.
//
// Everything is keyed by the kcp logical cluster the owning object lives in.
// There is no organization or workspace identifier anywhere: the cluster is
// the tenant.
package assistant

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// Scope is the object an assistant session belongs to: an Agent or a Project
// in one logical cluster. OwnerUID is the object's incarnation, so a
// recreated object with the same name never sees the sessions of the one it
// replaced.
type Scope struct {
	Cluster   string `json:"cluster"`
	OwnerKind string `json:"ownerKind"`
	Owner     string `json:"owner"`
	OwnerUID  string `json:"ownerUID"`
}

// Validate reports a scope with any part missing.
func (s Scope) Validate() error {
	var missing []string
	if strings.TrimSpace(s.Cluster) == "" {
		missing = append(missing, "cluster")
	}
	if strings.TrimSpace(s.OwnerKind) == "" {
		missing = append(missing, "owner kind")
	}
	if strings.TrimSpace(s.Owner) == "" {
		missing = append(missing, "owner")
	}
	if strings.TrimSpace(s.OwnerUID) == "" {
		missing = append(missing, "owner uid")
	}
	if len(missing) > 0 {
		return fmt.Errorf("assistant scope: %s required", strings.Join(missing, ", "))
	}
	return nil
}

// Visibility says who besides its creator may read a session.
type Visibility string

const (
	// VisibilityPrivate sessions are visible to their creator only.
	VisibilityPrivate Visibility = "private"
	// VisibilityShared sessions are visible to anyone the add-on let through
	// to the owning object.
	VisibilityShared Visibility = "shared"
)

// Viewer is who is reading. System is set for the platform's own callers —
// schedules, triggers, channels, the turn engine — which see every session of
// the scope they were given.
type Viewer struct {
	User   string
	Groups []string
	System bool
}

// CanSee reports whether v may read s.
func (v Viewer) CanSee(s Session) bool {
	if v.System || s.Visibility == VisibilityShared {
		return true
	}
	return v.User != "" && v.User == s.CreatedBy
}

// Session is one conversation with an assistant. The transcript, the journal
// and the turns all hang off it, and deleting it deletes them.
type Session struct {
	Scope      Scope      `json:"scope"`
	ID         string     `json:"id"`
	CreatedBy  string     `json:"createdBy"`
	Visibility Visibility `json:"visibility"`
	Title      string     `json:"title,omitempty"`
	// Runtime names the turn engine that drives the session.
	Runtime string `json:"runtime,omitempty"`
	Model   string `json:"model,omitempty"`
	// Settings are the session's user-chosen options; RuntimeState is what
	// the runtime keeps between turns. Both are opaque to the store.
	Settings     json.RawMessage `json:"settings,omitempty"`
	RuntimeState json.RawMessage `json:"runtimeState,omitempty"`
	Archived     bool            `json:"archived,omitempty"`
	// ActiveTurnID and ActiveTurnStatus name the turn currently in flight
	// (queued, running, or waiting), empty when the session is idle.
	ActiveTurnID     string     `json:"activeTurnID,omitempty"`
	ActiveTurnStatus TurnStatus `json:"activeTurnStatus,omitempty"`
	// ActiveRequestKind names the pending request the active waiting turn is
	// blocked on ("input" for a question, "approval" for an approval), empty
	// when the turn is not waiting on a pending request.
	ActiveRequestKind RequestKind `json:"activeRequestKind,omitempty"`
	// EventSeq and ItemSeq are the last sequence numbers allocated in the
	// journal and the transcript. The store owns them.
	EventSeq  int64     `json:"eventSeq"`
	ItemSeq   int64     `json:"itemSeq"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SessionSnapshot is an atomic read of a session's transcript, its turns,
// pending requests, active-turn extension events (e.g. x.apps.plan), and the
// journal sequence EventSeq they are consistent through. A client applies the
// snapshot and opens events?afterSequence=EventSeq to follow only live changes
// with zero historical replay.
type SessionSnapshot struct {
	Session  Session   `json:"session"`
	Items    []Item    `json:"items"`
	Turns    []Turn    `json:"turns"`
	Requests []Request `json:"requests"`
	Events   []Event   `json:"events,omitempty"`
	EventSeq int64     `json:"eventSeq"`
}

// TurnStatus is where a turn is in its life.
type TurnStatus string

const (
	TurnQueued      TurnStatus = "queued"
	TurnRunning     TurnStatus = "running"
	TurnWaiting     TurnStatus = "waiting"
	TurnCompleted   TurnStatus = "completed"
	TurnFailed      TurnStatus = "failed"
	TurnInterrupted TurnStatus = "interrupted"
)

// Active reports a status that still holds the session's single turn slot.
func (s TurnStatus) Active() bool {
	return s == TurnQueued || s == TurnRunning || s == TurnWaiting
}

// Valid reports a known status.
func (s TurnStatus) Valid() bool {
	return s.Active() || s == TurnCompleted || s == TurnFailed || s == TurnInterrupted
}

// Turn is one unit of work in a session: a user message and everything the
// assistant did about it, or a scheduled or triggered run. A session has at
// most one active turn at a time.
type Turn struct {
	Cluster   string `json:"cluster"`
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	// Actor is the user the turn runs for; ActorGroups are that user's
	// authenticated groups when the turn was started by a non-system caller.
	// Trigger is what started it (a person, a schedule, a trigger, a channel).
	Actor       string   `json:"actor"`
	ActorGroups []string `json:"-"`
	Trigger     string   `json:"trigger,omitempty"`
	// ClientRequestID makes creation idempotent: a retried create with the
	// same id returns the turn the first one made.
	ClientRequestID string     `json:"clientRequestID,omitempty"`
	Mode            string     `json:"mode,omitempty"`
	Status          TurnStatus `json:"status"`
	// ParentTurnID is retained for historical sessions created by the removed continue verb.
	ParentTurnID string `json:"parentTurnID,omitempty"`
	// Checkpoint is the runtime's resumable state, opaque to the store.
	Checkpoint json.RawMessage `json:"checkpoint,omitempty"`
	// Revision is the compare-and-swap token. Every update and every lease
	// acquisition advances it, so a worker that lost its lease can no longer
	// write the turn.
	Revision        int64           `json:"revision"`
	LeaseOwner      string          `json:"leaseOwner,omitempty"`
	LeaseUntil      time.Time       `json:"leaseUntil,omitzero"`
	CancelRequested bool            `json:"cancelRequested,omitempty"`
	Usage           Usage           `json:"usage"`
	Result          json.RawMessage `json:"result,omitempty"`
	Error           json.RawMessage `json:"error,omitempty"`
	CreatedAt       time.Time       `json:"createdAt"`
	StartedAt       time.Time       `json:"startedAt,omitzero"`
	// RunningSince is when the current uninterrupted work span not yet folded
	// into WorkedMS began; set while Status == TurnRunning and cleared otherwise.
	RunningSince time.Time `json:"runningSince,omitzero"`
	FinishedAt   time.Time `json:"finishedAt,omitzero"`
	// WorkedMS is model and tool time, which excludes the pauses spent
	// waiting on a person.
	WorkedMS int64 `json:"workedMS,omitempty"`
}

// UsageCompleteness says how fully a runtime observed usage.
type UsageCompleteness string

const (
	UsageComplete    UsageCompleteness = "complete"
	UsagePartial     UsageCompleteness = "partial"
	UsageUnavailable UsageCompleteness = "unavailable"
)

// CostBasis says where USDMicros came from.
type CostBasis string

const (
	CostProviderReported CostBasis = "provider_reported"
	CostCatalogEstimate  CostBasis = "catalog_estimate"
	CostUnavailable      CostBasis = "unavailable"
)

// Usage is what a turn consumed. USDMicros is millionths of a USD: integer
// because money is not a float, micros because a cheap turn costs less than a
// cent.
type Usage struct {
	InputTokens      int64             `json:"inputTokens"`
	OutputTokens     int64             `json:"outputTokens"`
	CacheReadTokens  int64             `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64             `json:"cacheWriteTokens,omitempty"`
	USDMicros        int64             `json:"usdMicros"`
	Completeness     UsageCompleteness `json:"completeness,omitempty"`
	CostBasis        CostBasis         `json:"costBasis,omitempty"`
}

// ItemType is the kind of a transcript item.
type ItemType string

const (
	ItemUserMessage  ItemType = "user_message"
	ItemAgentMessage ItemType = "agent_message"
	ItemReasoning    ItemType = "reasoning"
	ItemToolCall     ItemType = "tool_call"
	ItemApproval     ItemType = "approval"
	ItemInput        ItemType = "input"
	ItemCompaction   ItemType = "compaction"
	ItemNotice       ItemType = "notice"
	ItemSubagent     ItemType = "subagent"
)

var itemTypes = []ItemType{
	ItemUserMessage, ItemAgentMessage, ItemReasoning, ItemToolCall,
	ItemApproval, ItemInput, ItemCompaction, ItemNotice, ItemSubagent,
}

// Valid reports a known item type.
func (t ItemType) Valid() bool { return slices.Contains(itemTypes, t) }

// ItemStatus is where an item is in its life. Items stream: they start
// in progress and settle once.
type ItemStatus string

const (
	ItemInProgress ItemStatus = "in_progress"
	ItemCompleted  ItemStatus = "completed"
	ItemFailed     ItemStatus = "failed"
)

// Phase distinguishes an agent message the model wrote on the way to an
// answer from the answer itself.
type Phase string

const (
	PhaseCommentary Phase = "commentary"
	PhaseFinal      Phase = "final"
)

// Item is one entry of the model-visible transcript. Seq is allocated by the
// store and orders the transcript; ID is the caller's stable name for the
// item, unique within the session, so a resumed turn can re-append without
// duplicating.
type Item struct {
	Cluster   string          `json:"cluster"`
	SessionID string          `json:"sessionID"`
	Seq       int64           `json:"seq"`
	ID        string          `json:"id"`
	TurnID    string          `json:"turnID,omitempty"`
	Type      ItemType        `json:"type"`
	Role      string          `json:"role,omitempty"`
	Status    ItemStatus      `json:"status"`
	Phase     Phase           `json:"phase,omitempty"`
	Content   string          `json:"content,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	// Through is set on a compaction item only: the last sequence it
	// summarizes. Items after Through stay in the model's transcript.
	Through   int64     `json:"through,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// EventType names a journal event. Add-on events are namespaced
// x.<addon>.<name>.
type EventType string

const (
	EventSessionCreated EventType = "session.created"
	EventSessionUpdated EventType = "session.updated"
	EventTurnStarted    EventType = "turn.started"
	EventTurnRunning    EventType = "turn.running"
	EventTurnSteered    EventType = "turn.steered"
	// EventTurnContinued is retained for historical sessions created by the removed continue verb.
	EventTurnContinued     EventType = "turn.continued"
	EventTurnWaiting       EventType = "turn.waiting"
	EventTurnCompleted     EventType = "turn.completed"
	EventTurnFailed        EventType = "turn.failed"
	EventTurnInterrupted   EventType = "turn.interrupted"
	EventItemStarted       EventType = "item.started"
	EventItemDelta         EventType = "item.delta"
	EventItemUpdated       EventType = "item.updated"
	EventItemCompleted     EventType = "item.completed"
	EventApprovalRequested EventType = "approval.requested"
	EventApprovalResolved  EventType = "approval.resolved"
	EventInputRequested    EventType = "input.requested"
	EventInputResolved     EventType = "input.resolved"
	EventUsage             EventType = "usage"
)

var eventTypes = []EventType{
	EventSessionCreated, EventSessionUpdated,
	EventTurnStarted, EventTurnRunning, EventTurnSteered, EventTurnContinued, EventTurnWaiting,
	EventTurnCompleted, EventTurnFailed, EventTurnInterrupted,
	EventItemStarted, EventItemDelta, EventItemUpdated, EventItemCompleted,
	EventApprovalRequested, EventApprovalResolved,
	EventInputRequested, EventInputResolved,
	EventUsage,
}

// Valid reports a known event type or a well-formed x.<addon>.<name>.
func (t EventType) Valid() bool {
	if slices.Contains(eventTypes, t) {
		return true
	}
	parts := strings.SplitN(string(t), ".", 3)
	return len(parts) == 3 && parts[0] == "x" && parts[1] != "" && parts[2] != ""
}

// Event is one entry of the public journal clients replay. Seq is allocated
// by the store. Sequences are increasing but not contiguous: item.delta
// events are pruned once their item completes.
type Event struct {
	Cluster   string          `json:"cluster"`
	SessionID string          `json:"sessionID"`
	Seq       int64           `json:"seq"`
	TurnID    string          `json:"turnID,omitempty"`
	ItemID    string          `json:"itemID,omitempty"`
	Type      EventType       `json:"type"`
	Data      json.RawMessage `json:"data,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
}

// ToolEffect classifies a tool for replay. A read may be retried after a
// crash; anything else may already have happened and fails closed.
type ToolEffect string

const (
	ToolRead  ToolEffect = "read"
	ToolWrite ToolEffect = "write"
)

// ToolCallState is where a ledger entry is.
type ToolCallState string

const (
	ToolCallStarted   ToolCallState = "started"
	ToolCallSucceeded ToolCallState = "succeeded"
	ToolCallFailed    ToolCallState = "failed"
)

// Settled reports a state that carries the call's final result.
func (s ToolCallState) Settled() bool { return s == ToolCallSucceeded || s == ToolCallFailed }

// ToolCall is the ledger entry that makes tool dispatch idempotent across a
// resumed turn: it is written before the tool runs and settled with the exact
// result the model saw.
type ToolCall struct {
	Cluster    string          `json:"cluster"`
	TurnID     string          `json:"turnID"`
	CallID     string          `json:"callID"`
	Tool       string          `json:"tool"`
	Effect     ToolEffect      `json:"effect"`
	Args       json.RawMessage `json:"args,omitempty"`
	ArgsDigest string          `json:"argsDigest"`
	State      ToolCallState   `json:"state"`
	Attempts   int             `json:"attempts"`
	// Result and Error are kept byte for byte: they are what the model saw,
	// and a replay must show it the same thing.
	Result     string    `json:"result,omitempty"`
	Error      string    `json:"error,omitempty"`
	DurationMS int64     `json:"durationMS,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	SettledAt  time.Time `json:"settledAt,omitzero"`
}

// RequestKind is what a request asks of a person.
type RequestKind string

const (
	RequestApproval RequestKind = "approval"
	RequestInput    RequestKind = "input"
)

// RequestState is where a request is. A request leaves pending exactly once.
type RequestState string

const (
	RequestPending  RequestState = "pending"
	RequestResolved RequestState = "resolved"
	// RequestCanceled is a request whose turn ended before anyone answered.
	RequestCanceled RequestState = "canceled"
)

// Request is an approval or a question a turn is waiting on.
type Request struct {
	Scope      Scope           `json:"scope"`
	ID         string          `json:"id"`
	SessionID  string          `json:"sessionID"`
	TurnID     string          `json:"turnID"`
	Kind       RequestKind     `json:"kind"`
	CallID     string          `json:"callID,omitempty"`
	Prompt     string          `json:"prompt,omitempty"`
	Payload    json.RawMessage `json:"payload,omitempty"`
	State      RequestState    `json:"state"`
	Response   json.RawMessage `json:"response,omitempty"`
	ResolvedBy string          `json:"resolvedBy,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
	ResolvedAt time.Time       `json:"resolvedAt,omitzero"`
}

// Attachment is the receipt of an uploaded file. The bytes live elsewhere;
// BlobRef is the opaque pointer to them. An attachment is a draft that
// expires until it is bound to a session, and is collected with that session
// afterwards.
type Attachment struct {
	Scope     Scope  `json:"scope"`
	ID        string `json:"id"`
	CreatedBy string `json:"createdBy"`
	// Filename is the name the file was uploaded under, a label only.
	Filename  string    `json:"filename,omitempty"`
	MediaType string    `json:"mediaType"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	BlobRef   string    `json:"blobRef"`
	SessionID string    `json:"sessionID,omitempty"`
	TurnID    string    `json:"turnID,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	CreatedAt time.Time `json:"createdAt"`
}

// ArgsDigest is the ledger's identity for a tool call's input: a SHA-256
// over the tool name and the canonical JSON of its arguments, so key order
// and whitespace do not make the same call look different.
func ArgsDigest(tool string, args json.RawMessage) (canonical json.RawMessage, digest string, err error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, "", fmt.Errorf("tool %s arguments: %w", tool, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, "", fmt.Errorf("tool %s arguments: trailing data after the JSON value", tool)
	}
	canonical, err = json.Marshal(value)
	if err != nil {
		return nil, "", fmt.Errorf("tool %s arguments: %w", tool, err)
	}
	sum := sha256.Sum256(append(append([]byte(tool), 0), canonical...))
	return canonical, "sha256:" + hex.EncodeToString(sum[:]), nil
}
