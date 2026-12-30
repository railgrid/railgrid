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

// Package store is the durable state of the shared assistant: one interface,
// an in-memory implementation for tests and single-process development, and a
// Postgres one for everything else. storetest holds the conformance suite
// both pass, and the suite is the specification where this file is terse.
//
// Every read and write is scoped by the logical cluster first. Calls that
// take a Scope additionally match the owning object's kind, name and UID, so
// a recreated object never reaches the sessions of the one it replaced. Calls
// below the session (turns, items, events, tool calls) take the cluster and
// the session or turn id: the caller reached the session through a scoped
// call first.
//
// Sweeps — ListExpiredLeases and DeleteExpiredAttachments — are the only
// calls that cross clusters. They serve the platform's own recovery and
// garbage collection, never a tenant request.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

var (
	// ErrInvalid wraps every argument the store refuses before touching
	// storage.
	ErrInvalid = errors.New("invalid assistant store request")
	// ErrNotFound is a missing object, or one the caller may not see.
	ErrNotFound = errors.New("not found")
	// ErrExists is a create whose id is already taken.
	ErrExists = errors.New("already exists")
	// ErrConflict is a compare-and-swap whose revision is stale.
	ErrConflict = errors.New("revision conflict")
	// ErrTurnActive is a second active turn in a session that already has
	// one queued, running or waiting.
	ErrTurnActive = errors.New("session already has an active turn")
	// ErrTurnNotActive is a lease asked of a turn that has finished.
	ErrTurnNotActive = errors.New("turn is not active")
	// ErrLeaseHeld is a lease another owner holds and has not let expire.
	ErrLeaseHeld = errors.New("turn lease is held by another owner")
	// ErrLeaseLost is a renewal by an owner that no longer holds the lease.
	ErrLeaseLost = errors.New("turn lease was lost")
	// ErrToolCallConflict is a call id reused for a different tool or
	// different arguments.
	ErrToolCallConflict = errors.New("tool call id conflicts with the recorded call")
	// ErrToolCallIncomplete is a non-read call that was started and never
	// settled: it may already have taken effect, so it is never run again.
	ErrToolCallIncomplete = errors.New("tool call was started and never settled")
	// ErrAlreadyResolved is a second resolution of a request.
	ErrAlreadyResolved = errors.New("request is already resolved")
)

// Store is the assistant's durable state.
type Store interface {
	// Sessions.

	// CreateSession stores a new session. An empty ID is generated; the
	// store sets the sequences and timestamps.
	CreateSession(ctx context.Context, session assistant.Session) (assistant.Session, error)
	// GetSession returns a session the viewer can see, or ErrNotFound.
	GetSession(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string) (assistant.Session, error)
	// GetSessionByID returns a session by cluster and ID across all scopes,
	// or ErrNotFound. It bypasses scope and viewer filtering and is intended
	// only for internal lookups that authenticate the caller separately (such
	// as verifying a turn token HMAC against the session owner UID).
	GetSessionByID(ctx context.Context, cluster, id string) (assistant.Session, error)
	// ListSessions pages the sessions the viewer can see, most recently
	// updated first.
	ListSessions(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, opts ListSessionsOptions) (SessionPage, error)
	// UpdateSession applies the non-nil fields of update.
	UpdateSession(ctx context.Context, scope assistant.Scope, id string, update SessionUpdate) (assistant.Session, error)
	// DeleteSession deletes a session with its turns, transcript, journal,
	// tool calls and requests. Its attachments are left for
	// DeleteExpiredAttachments, so their blobs can be collected too.
	DeleteSession(ctx context.Context, scope assistant.Scope, id string) error

	// Turns.

	// CreateTurn stores a new turn. A turn with the same ClientRequestID in
	// the session is returned instead, with created false. A session that
	// already has another active turn fails with ErrTurnActive.
	CreateTurn(ctx context.Context, turn assistant.Turn) (saved assistant.Turn, created bool, err error)
	GetTurn(ctx context.Context, cluster, id string) (assistant.Turn, error)
	// ActiveTurn returns the session's queued, running or waiting turn, or
	// ErrNotFound.
	ActiveTurn(ctx context.Context, cluster, sessionID string) (assistant.Turn, error)
	// UpdateTurn writes status, mode, checkpoint, usage, result, error,
	// timestamps and worked time if turn.Revision is current, else
	// ErrConflict. A turn that finishes releases its lease.
	UpdateTurn(ctx context.Context, turn assistant.Turn) (assistant.Turn, error)
	// AcquireLease gives owner the turn for ttl if nobody else holds an
	// unexpired lease, and advances the revision so a previous owner's
	// writes fail.
	AcquireLease(ctx context.Context, cluster, turnID, owner string, ttl time.Duration) (assistant.Turn, error)
	// RenewLease extends owner's lease by ttl, or fails with ErrLeaseLost.
	// It leaves the revision alone.
	RenewLease(ctx context.Context, cluster, turnID, owner string, ttl time.Duration) (assistant.Turn, error)
	// ReleaseLease gives up owner's lease on an active turn, so another worker
	// may acquire it at once: what a turn that parks on a person does. It
	// leaves the revision alone, and fails with ErrLeaseLost when owner does
	// not hold the lease.
	ReleaseLease(ctx context.Context, cluster, turnID, owner string) (assistant.Turn, error)
	// ListExpiredLeases returns active turns, oldest first, whose lease has
	// expired or was never taken: the work a recovering worker may claim.
	ListExpiredLeases(ctx context.Context, limit int) ([]assistant.Turn, error)
	// RequestCancel sets the turn's durable cancel flag. It leaves the
	// revision alone and is a no-op on a finished turn.
	RequestCancel(ctx context.Context, cluster, turnID string) (assistant.Turn, error)
	// WatchTurns returns a channel that receives a TurnChange whenever a
	// turn is created or its status changes, written by any process that
	// shares the store: what a reconciler that mirrors turns into objects
	// is woken by. A change with Resync set says changes may have been
	// missed (the store lost its notifications for a while, or the reader
	// fell behind): the reader re-reads everything it mirrors. cancel
	// releases the subscription and closes the channel; it may be called
	// more than once.
	WatchTurns(ctx context.Context) (changes <-chan TurnChange, cancel func(), err error)

	// Items: the transcript the model sees.

	// AppendItem allocates the next item sequence. An item whose ID the
	// session already has is returned as stored, so a resumed turn can
	// re-append safely. An empty ID is generated.
	AppendItem(ctx context.Context, item assistant.Item) (assistant.Item, error)
	// UpdateItem rewrites an item's status, content and data, by ID, and its
	// phase when one is given: a streamed message learns whether it is
	// commentary or the answer only when it completes.
	UpdateItem(ctx context.Context, item assistant.Item) (assistant.Item, error)
	// ListItems pages the transcript in sequence order.
	ListItems(ctx context.Context, cluster, sessionID string, opts ListOptions) ([]assistant.Item, error)
	// SessionSnapshot reads the session, one page of items (with any unpruned
	// item.delta events folded onto in_progress items), the turns for those
	// items plus any active turn, pending requests for the session, and any
	// active-turn extension events (type starting with "x.") at a single
	// consistent EventSeq. When both opts.After and opts.Before are zero, it
	// returns the newest Limit items in ascending sequence order; otherwise
	// opts.After or opts.Before pages as in ListItems.
	SessionSnapshot(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string, opts ListOptions) (assistant.SessionSnapshot, error)
	// Transcript is what the model is sent: the latest compaction item
	// followed by every item after the sequence it summarizes through, or the
	// whole transcript when nothing was compacted.
	Transcript(ctx context.Context, cluster, sessionID string) ([]assistant.Item, error)

	// Events: the journal clients replay.

	// AppendEvent allocates the next event sequence and wakes the session's
	// watchers. An item.updated event supersedes any prior item.updated event
	// for the same item, and an item.completed event prunes the item's
	// item.delta and item.updated events in the same write.
	AppendEvent(ctx context.Context, event assistant.Event) (assistant.Event, error)
	// ListEvents returns up to limit events after the sequence.
	ListEvents(ctx context.Context, cluster, sessionID string, after int64, limit int) ([]assistant.Event, error)
	// Watch returns a channel that receives when the session's journal may
	// have grown. It carries no data and coalesces: a receiver re-reads from
	// its own cursor, so a duplicate or merged signal costs one read and
	// never an event. cancel releases the subscription and may be called
	// more than once.
	Watch(ctx context.Context, cluster, sessionID string) (wake <-chan struct{}, cancel func(), err error)
	// PublishEphemeral broadcasts a live-only event (Seq 0) to current
	// subscribers of the session without writing to durable storage or
	// advancing EventSeq. Delivery is best-effort.
	PublishEphemeral(ctx context.Context, event assistant.Event) error
	// WatchEphemeral subscribes to live-only events for one session. cancel
	// releases the subscription and may be called more than once.
	WatchEphemeral(ctx context.Context, cluster, sessionID string) (events <-chan assistant.Event, cancel func(), err error)

	// Tool calls: the dispatch ledger.

	// BeginToolCall records a call before it runs. dispatch is false when
	// the call has already settled, and the settled call carries the result
	// to replay. A started-but-unsettled read is retried with its attempt
	// count advanced; any other unsettled call fails with
	// ErrToolCallIncomplete. A different tool or argument digest under the
	// same call id fails with ErrToolCallConflict.
	BeginToolCall(ctx context.Context, call assistant.ToolCall) (saved assistant.ToolCall, dispatch bool, err error)
	// FinishToolCall settles a call with State, Result, Error and
	// DurationMS. The first settlement wins: a later one returns it
	// unchanged. ArgsDigest must match the begun call.
	FinishToolCall(ctx context.Context, call assistant.ToolCall) (assistant.ToolCall, error)
	GetToolCall(ctx context.Context, cluster, turnID, callID string) (assistant.ToolCall, error)

	// Requests: approvals and questions awaiting a person.

	// CreateRequest stores a pending request. An empty ID is generated.
	CreateRequest(ctx context.Context, request assistant.Request) (assistant.Request, error)
	GetRequest(ctx context.Context, scope assistant.Scope, id string) (assistant.Request, error)
	// ResolveRequest moves a pending request to resolution.State exactly
	// once; a second call fails with ErrAlreadyResolved.
	ResolveRequest(ctx context.Context, scope assistant.Scope, id string, resolution Resolution) (assistant.Request, error)
	// ListRequests returns the scope's requests, oldest first.
	ListRequests(ctx context.Context, scope assistant.Scope, filter RequestFilter) ([]assistant.Request, error)

	// Attachments.

	// PutAttachment stores a receipt. An empty ID is generated.
	PutAttachment(ctx context.Context, attachment assistant.Attachment) (assistant.Attachment, error)
	GetAttachment(ctx context.Context, scope assistant.Scope, id string) (assistant.Attachment, error)
	// BindAttachment ties an attachment to a session and turn of the same
	// scope and clears its expiry. Binding it again to the same session is a
	// no-op; to another one is ErrConflict.
	BindAttachment(ctx context.Context, scope assistant.Scope, id, sessionID, turnID string) (assistant.Attachment, error)
	// ListAttachments returns the scope's attachments the filter matches,
	// oldest first.
	ListAttachments(ctx context.Context, scope assistant.Scope, filter AttachmentFilter) ([]assistant.Attachment, error)
	// DeleteAttachment deletes a draft and returns it, so the caller can
	// delete its blob. A bound attachment is ErrConflict: it goes with its
	// session.
	DeleteAttachment(ctx context.Context, scope assistant.Scope, id string) (assistant.Attachment, error)
	// DeleteExpiredAttachments deletes up to limit attachments that expired
	// or whose session is gone, and returns them so the caller can delete
	// the blobs.
	DeleteExpiredAttachments(ctx context.Context, limit int) ([]assistant.Attachment, error)

	// Close releases the store's connections and watchers.
	Close() error
}

// TurnChange says a turn was created or changed status. It carries the
// coordinates a reader maps the turn to its own object by, not the turn:
// the reader reads the turn when it handles the change.
type TurnChange struct {
	Cluster         string
	TurnID          string
	SessionID       string
	ClientRequestID string
	Status          assistant.TurnStatus
	// Resync replaces a change: some were missed, re-read everything.
	Resync bool
}

// ListSessionsOptions pages ListSessions. Archived lists the archived
// sessions instead of the live ones; empty Visibility and SettingsMatch leave
// those dimensions unfiltered. IncludeHidden includes sessions marked with
// settings.hidden == true (omitted by default). A non-empty Query filters to
// sessions whose title or searchable transcript items (user_message,
// agent_message) match Query and populates SessionPage.Matches.
type ListSessionsOptions struct {
	Archived   bool
	Visibility assistant.Visibility
	// SettingsMatch requires every key to exist as a top-level string property
	// with the given value in the session's Settings JSON object.
	SettingsMatch map[string]string
	// IncludeHidden includes sessions whose settings JSON has hidden: true.
	IncludeHidden bool
	// Query filters sessions by title and searchable transcript content.
	Query string
	Limit int
	// Continue is SessionPage.Continue from the previous page.
	Continue string
}

// SessionMatch describes why a session matched ListSessionsOptions.Query.
type SessionMatch struct {
	MatchedIn string             `json:"matchedIn"`          // "title", "content", or "both"
	Snippet   string             `json:"snippet,omitempty"`  // plain-text excerpt around matched item content
	ItemSeq   int64              `json:"itemSeq,omitempty"`  // seq of matched item (0 if title-only)
	ItemType  assistant.ItemType `json:"itemType,omitempty"` // "user_message" or "agent_message"
}

// SessionPage is one page of sessions. Continue is empty on the last page.
// Matches is populated only when ListSessionsOptions.Query is non-empty after
// trimming, keyed by session ID.
type SessionPage struct {
	Sessions []assistant.Session     `json:"sessions"`
	Continue string                  `json:"continue,omitempty"`
	Matches  map[string]SessionMatch `json:"matches,omitempty"`
}

// SessionUpdate is a partial session update; nil fields are left alone.
// When ExpectedTitle is non-nil, UpdateSession fails with ErrConflict unless
// the stored session's current Title equals *ExpectedTitle.
// SettingsPatch must be a JSON object and is mutually exclusive with Settings;
// its top-level keys are atomically merged into Session.Settings (initializing
// from {} when empty or JSON null, leaving non-object JSON unchanged).
type SessionUpdate struct {
	Title         *string
	ExpectedTitle *string
	Visibility    *assistant.Visibility
	Model         *string
	Settings      json.RawMessage
	SettingsPatch json.RawMessage
	RuntimeState  json.RawMessage
	Archived      *bool
}

// ListOptions pages a sequence. With Before set, the result is the Limit
// entries immediately before it; otherwise the Limit entries after After.
// Either way the result is in ascending order.
type ListOptions struct {
	After  int64
	Before int64
	Limit  int
}

// Resolution is how a request was answered.
type Resolution struct {
	// State is RequestResolved or RequestCanceled.
	State      assistant.RequestState
	Response   json.RawMessage
	ResolvedBy string
}

// RequestFilter narrows ListRequests; zero fields match everything.
type RequestFilter struct {
	SessionID string
	State     assistant.RequestState
}

// AttachmentFilter narrows ListAttachments; zero fields match everything.
type AttachmentFilter struct {
	// CreatedBy is the uploader.
	CreatedBy string
	// SessionID matches the attachments bound to the session, and with
	// Drafts the unbound ones too.
	SessionID string
	// Drafts matches the attachments bound to no session; alone, only those.
	Drafts bool
}

// DefaultLimit and MaxLimit bound every page.
const (
	DefaultLimit = 100
	MaxLimit     = 1000
)

// ClampLimit applies DefaultLimit and MaxLimit.
func ClampLimit(limit int) int {
	if limit <= 0 {
		return DefaultLimit
	}
	return min(limit, MaxLimit)
}
