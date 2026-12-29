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

// Package store is the agents add-on's own durable state: what neither kcp
// nor the assistant store holds. That is an agent's memory notes, what
// arrived at a webhook, the input and options of a run until it ends, and which
// session a chat on a channel continues. Sessions, turns, transcripts and
// approvals are the assistant store's (pkg/addons/ai/assistant/store).
//
// One interface, an in-memory implementation for tests and a single
// process, and a Postgres one (postgres/) on the same database and driver as
// the assistant store. storetest is the conformance suite both pass.
//
// Every key starts with the kcp logical cluster, which is the tenant. Rows of
// an object are keyed by its UID where a recreated object must not see its
// predecessor's (memories, deliveries), and by its name where the name is the
// identity a sender uses (a run, a channel's chats).
package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	// ErrInvalid wraps every argument the store refuses before touching
	// storage.
	ErrInvalid = errors.New("invalid agents store request")
	// ErrNotFound is a missing row.
	ErrNotFound = errors.New("not found")
)

// DelegationGrantTTL is how long a delegation grant lasts from its last
// PutDelegationGrant. An add-on holds it while the parent's turns keep
// reaching it (each resolve-turn refreshes); one the parent stopped
// talking to loses it. The grant also goes with its session
// (DeleteDelegationGrantsBySession) and its Agent (DeleteDelegationGrantsByAgent);
// what the grantee may call at all is kcp RBAC, which follows the add-on's
// binding (pkg/hub/kcp addonuses.go).
const DelegationGrantTTL = 24 * time.Hour

// Store is the add-on's durable state.
type Store interface {
	// PutMemory creates a note, or replaces the one with its ID when the
	// stored OwnerUser matches m.OwnerUser. An empty ID is generated; the
	// store sets the timestamps. Replacing a note of another OwnerUser fails
	// with ErrNotFound.
	PutMemory(ctx context.Context, cluster, agentUID string, m Memory) (Memory, error)
	// ListMemories returns up to q.Limit notes matching q, most recently
	// updated first.
	ListMemories(ctx context.Context, cluster, agentUID string, q MemoryQuery) ([]Memory, error)
	// DeleteMemory deletes a note matching ownerUser and id; ErrNotFound if
	// there is none.
	DeleteMemory(ctx context.Context, cluster, agentUID, ownerUser, id string) error

	// DeleteMemories deletes every note of an agent: its finalizer's purge.
	DeleteMemories(ctx context.Context, cluster, agentUID string) error

	// RecordWebhookDelivery appends a delivery as it arrived, Pending, and
	// announces it (WatchWebhookDeliveries): the one write of a POST to a
	// webhook's URL, which the webhook's reconciler fans out to Runs. It is
	// kept whatever the webhook's retention until it is settled.
	RecordWebhookDelivery(ctx context.Context, cluster string, d WebhookDelivery) error
	// PendingWebhookDeliveries returns up to limit of the webhook's pending
	// deliveries, whole, oldest first.
	PendingWebhookDeliveries(ctx context.Context, cluster, webhookUID string, limit int) ([]WebhookDelivery, error)
	// SettleWebhookDelivery writes what the routes made of a pending
	// delivery (Outcome, Reason, Routes) and its Body as it is to be kept
	// (empty for a webhook that keeps no bodies), clears Pending, announces it, and
	// prunes the webhook's settled deliveries to its newest retain.
	// ErrNotFound if it is gone.
	SettleWebhookDelivery(ctx context.Context, cluster string, d WebhookDelivery, retain int) error
	// WatchWebhookDeliveries returns a channel that receives a notice
	// whenever a delivery is recorded or settled, by any process sharing the
	// store. A notice with Resync set says some were missed. cancel releases
	// the subscription and closes the channel.
	WatchWebhookDeliveries(ctx context.Context) (notices <-chan WebhookDeliveryNotice, cancel func(), err error)
	// ListWebhookDeliveries returns the webhook's deliveries, newest first,
	// each body cut to WebhookDeliveryPreviewBytes.
	ListWebhookDeliveries(ctx context.Context, cluster, webhookUID string, q WebhookDeliveryQuery) ([]WebhookDelivery, error)
	// GetWebhookDelivery returns one delivery whole; ok is false when there is
	// none.
	GetWebhookDelivery(ctx context.Context, cluster, webhookUID, id string) (d WebhookDelivery, ok bool, err error)
	// PurgeWebhookDeliveries deletes every delivery of a webhook.
	PurgeWebhookDeliveries(ctx context.Context, cluster, webhookUID string) error

	// PutRunInput keeps a run's whole input until the run ends: a retry
	// starts its next attempt from it.
	// Writing it again replaces it.
	PutRunInput(ctx context.Context, cluster, run, input string) error
	// GetRunInput returns it; ok is false when there is none.
	GetRunInput(ctx context.Context, cluster, run string) (input string, ok bool, err error)
	// DeleteRunInput forgets it. Deleting one that is gone is not an error.
	DeleteRunInput(ctx context.Context, cluster, run string) error

	// PutRunOptions keeps what a `run` call asked of a run beyond its input
	// until the run ends. Writing them again replaces them.
	PutRunOptions(ctx context.Context, cluster, run string, opts RunOptions) error
	// GetRunOptions returns them; ok is false when there are none.
	GetRunOptions(ctx context.Context, cluster, run string) (opts RunOptions, ok bool, err error)
	// DeleteRunOptions forgets them. Deleting ones that are gone is not an
	// error.
	DeleteRunOptions(ctx context.Context, cluster, run string) error

	// ChannelSession is the assistant session a chat on a channel continues;
	// ok is false for a chat that has none yet.
	ChannelSession(ctx context.Context, cluster, channel, chat string) (sessionID string, ok bool, err error)
	// SetChannelSession records it.
	SetChannelSession(ctx context.Context, cluster, channel, chat, sessionID string) error
	// DeleteChannelSessions forgets every chat of a channel: its finalizer's
	// purge, so a channel created again under the name starts afresh.
	DeleteChannelSessions(ctx context.Context, cluster, channel string) error
	// CommandHandled reports whether a channel incarnation (its UID) already
	// acted on the chat command message id: chat services redeliver, and a
	// command acted on twice (/approve 1) would act on another target the
	// second time. A message that becomes a Run needs no mark: its Run's name
	// is derived from it.
	CommandHandled(ctx context.Context, cluster, channelUID, id string) (bool, error)
	// MarkCommandHandled records that it did, once it acted, and forgets the
	// cluster's marks older than CommandRetention.
	MarkCommandHandled(ctx context.Context, cluster, channelUID, id string) error
	// DeleteCommandMarks forgets a channel's marks: its finalizer's purge.
	DeleteCommandMarks(ctx context.Context, cluster, channelUID string) error

	// PutDelegationGrant records that grantee may act on delegated subagents
	// and wakes linked to (parentAgent, parentSessionID) on behalf of owner,
	// for DelegationGrantTTL from now. A grant that exists is refreshed: its
	// expiry moves to now + DelegationGrantTTL. Expired grants of the cluster
	// are swept on the way.
	PutDelegationGrant(ctx context.Context, cluster, grantee, parentAgent, parentSessionID, owner string) error
	// HasDelegationGrant reports whether an unexpired delegation grant exists
	// for (cluster, grantee, parentAgent, parentSessionID, owner).
	HasDelegationGrant(ctx context.Context, cluster, grantee, parentAgent, parentSessionID, owner string) (bool, error)
	// DeleteDelegationGrantsByAgent removes every delegation grant on the
	// sessions of parentAgent: the Agent's purge.
	DeleteDelegationGrantsByAgent(ctx context.Context, cluster, parentAgent string) error
	// DeleteDelegationGrantsBySession removes every delegation grant on one
	// session of parentAgent: the session's deletion.
	DeleteDelegationGrantsBySession(ctx context.Context, cluster, parentAgent, parentSessionID string) error

	// UpsertSessionPullRequests atomically merges tracked pull requests for a
	// session without un-dismissing tombstoned rows, pruning active entries to
	// MaxTrackedPullRequests. It returns changed=true if any row was inserted,
	// semantically updated, or pruned.
	UpsertSessionPullRequests(ctx context.Context, cluster, agentName, sessionID string, prs []SessionPullRequest) (changed bool, err error)
	// ListSessionPullRequests returns pull requests tracked for a session,
	// newest first. Dismissed tombstones are included only when
	// includeDismissed is true.
	ListSessionPullRequests(ctx context.Context, cluster, agentName, sessionID string, includeDismissed bool) ([]SessionPullRequest, error)
	// DismissSessionPullRequest records a dismissed tombstone for a pull
	// request on a session so later turns and live enrichment do not
	// resurrect it, pruning older tombstones to MaxDismissedPullRequests.
	DismissSessionPullRequest(ctx context.Context, cluster, agentName, sessionID string, pr SessionPullRequest) error
	// DeleteSessionPullRequestsBySession removes every pull request record
	// (including tombstones) for one session.
	DeleteSessionPullRequestsBySession(ctx context.Context, cluster, agentName, sessionID string) error
	// DeleteSessionPullRequestsByAgent removes every pull request record
	// (including tombstones) for all sessions of an agent.
	DeleteSessionPullRequestsByAgent(ctx context.Context, cluster, agentName string) error

	// Close releases the store's connections.
	Close() error
}

const (
	// MaxTrackedPullRequests caps active (non-dismissed) pull requests stored
	// per session.
	MaxTrackedPullRequests = 50
	// MaxDismissedPullRequests caps dismissed pull request tombstones stored
	// per session so repeated DELETE calls cannot grow storage unboundedly.
	MaxDismissedPullRequests = 200
	// MaxPullRequestKeyLength bounds canonical pull request keys.
	MaxPullRequestKeyLength = 512
)

// SessionPullRequest is a pull request or merge request associated with an
// agent session.
type SessionPullRequest struct {
	Key           string    `json:"key"`
	URL           string    `json:"url"`
	Provider      string    `json:"provider"`
	Host          string    `json:"host"`
	Owner         string    `json:"owner"`
	Repo          string    `json:"repo"`
	Number        int       `json:"number"`
	Title         string    `json:"title,omitempty"`
	TitlePriority int       `json:"-"`
	State         string    `json:"state,omitempty"`
	Source        string    `json:"source,omitempty"`
	LastSeenSeq   int64     `json:"lastSeenSeq,omitempty"`
	Dismissed     bool      `json:"-"`
	UpdatedAt     time.Time `json:"updatedAt,omitempty"`
}

// CommandRetention is how long a command's mark is kept: longer than any
// chat service redelivers.
const CommandRetention = 7 * 24 * time.Hour

// RunOptions are what a `run` call asked of a run beyond its task: the JSON
// Schema its answer must meet, and where to report its end. They carry a
// callback's signing secret, so they live here and not on the Run.
type RunOptions struct {
	ResultSchema json.RawMessage `json:"resultSchema,omitempty"`
	Callback     *RunCallback    `json:"callback,omitempty"`
}

// RunCallback is a URL the run's outcome is POSTed to when it ends, signed
// with Secret when there is one.
type RunCallback struct {
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
}

// Memory is a note an agent wrote to recall later. Empty OwnerUser is shared
// workspace memory; non-empty OwnerUser is private to that user.
type Memory struct {
	ID        string    `json:"id"`
	OwnerUser string    `json:"ownerUser,omitempty"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// MemoryQuery narrows ListMemories. An empty OwnerUser lists shared notes only;
// a non-empty OwnerUser lists that user's private notes, and when IncludeShared
// is true also includes shared notes.
type MemoryQuery struct {
	OwnerUser     string
	IncludeShared bool
	Limit         int
}

// WebhookDeliveryPreviewBytes is how much of a body a listed delivery
// carries. The whole body is read one delivery at a time.
const WebhookDeliveryPreviewBytes = 512

// WebhookDelivery is one authenticated POST to a Webhook's URL, or a replay,
// and what each Trigger routing from the webhook made of it.
//
// Every delivery is kept, not only those that fired: a webhook whose filters
// drop everything looks, from status alone, like one nobody calls.
type WebhookDelivery struct {
	ID          string `json:"id"`
	WebhookName string `json:"webhookName"`
	WebhookUID  string `json:"webhookUID"`
	// DeliveryID is the sender's id for the event (X-GitHub-Delivery).
	DeliveryID string    `json:"deliveryID,omitempty"`
	ReceivedAt time.Time `json:"receivedAt"`
	// Outcome is the rollup over Routes (WebhookDeliveryRollup).
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
	// EventType, Action and Repository are what the filter read off it.
	EventType   string `json:"eventType,omitempty"`
	Action      string `json:"action,omitempty"`
	Repository  string `json:"repository,omitempty"`
	ContentType string `json:"contentType,omitempty"`
	// Headers are the request's, with transport headers dropped and
	// credential-looking values redacted.
	Headers map[string]string `json:"headers,omitempty"`
	// Body is the payload, up to the read limit; a listing carries the first
	// WebhookDeliveryPreviewBytes, and BodySize the stored length.
	Body          string `json:"body,omitempty"`
	BodySize      int    `json:"bodySize"`
	BodyTruncated bool   `json:"bodyTruncated,omitempty"`
	// ReplayOf is the delivery this one fed again.
	ReplayOf string `json:"replayOf,omitempty"`
	// ReplayTrigger is the one Trigger a replay is fed to (triggers/{name}/run
	// with a deliveryID); empty is every Trigger routing from the webhook.
	ReplayTrigger string `json:"replayTrigger,omitempty"`
	// Pending is a delivery recorded and not fanned out yet: Outcome is
	// OutcomePending and Routes is empty until it is settled.
	Pending bool `json:"pending,omitempty"`
	// Routes is what each routed Trigger made of it.
	Routes []WebhookRoute `json:"routes"`
}

// WebhookRoute is one Trigger's verdict on one delivery.
type WebhookRoute struct {
	Trigger string `json:"trigger"`
	// Outcome is fired, filtered, suspended, noTask or failed.
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
	// RunName is the Run a fired route created.
	RunName string `json:"runName,omitempty"`
}

// Unrouted is the rollup of a delivery no Trigger routes from.
const Unrouted = "unrouted"

// OutcomePending is the outcome of a delivery not fanned out yet.
const OutcomePending = "pending"

// WebhookDeliveryNotice says a webhook's delivery was recorded or settled.
type WebhookDeliveryNotice struct {
	Cluster     string
	WebhookName string
	WebhookUID  string
	ID          string
	// Pending is a recorded delivery, false a settled one.
	Pending bool
	// Resync replaces a notice: some were missed, re-read everything.
	Resync bool
}

// WebhookDeliveryRollup folds routes into the delivery's one outcome: fired
// wins, then failed (the only outcome worth a redelivery), then no routes at
// all, else filtered.
func WebhookDeliveryRollup(routes []WebhookRoute) string {
	failed := false
	for _, r := range routes {
		switch r.Outcome {
		case "fired":
			return "fired"
		case "failed":
			failed = true
		}
	}
	switch {
	case failed:
		return "failed"
	case len(routes) == 0:
		return Unrouted
	default:
		return "filtered"
	}
}

// WebhookDeliveryQuery narrows a listing; zero fields match everything.
type WebhookDeliveryQuery struct {
	// Outcome keeps the deliveries with this rollup.
	Outcome string
	// Trigger keeps the deliveries routed to this Trigger.
	Trigger string
	// DeliveryID keeps the deliveries the sender tagged with this id.
	DeliveryID string
	// Limit caps the result; zero is DefaultLimit.
	Limit int
}

// DefaultLimit and MaxLimit bound a listing.
const (
	DefaultLimit = 50
	MaxLimit     = 1000
)

// ClampLimit applies DefaultLimit and MaxLimit.
func ClampLimit(limit int) int {
	if limit <= 0 {
		return DefaultLimit
	}
	return min(limit, MaxLimit)
}

// Preview cuts a listed delivery's body.
func Preview(d WebhookDelivery) WebhookDelivery {
	d.BodySize = len(d.Body)
	if len(d.Body) > WebhookDeliveryPreviewBytes {
		d.Body = d.Body[:WebhookDeliveryPreviewBytes]
	}
	return d
}
