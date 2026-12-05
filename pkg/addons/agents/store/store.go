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

// Store is the add-on's durable state.
type Store interface {
	// PutMemory creates a note, or replaces the one with its ID. An empty ID
	// is generated; the store sets the timestamps.
	PutMemory(ctx context.Context, cluster, agentUID string, m Memory) (Memory, error)
	// ListMemories returns up to limit notes, most recently updated first.
	ListMemories(ctx context.Context, cluster, agentUID string, limit int) ([]Memory, error)
	// DeleteMemory deletes a note; ErrNotFound if there is none.
	DeleteMemory(ctx context.Context, cluster, agentUID, id string) error

	// RecordWebhookDelivery appends a delivery and prunes the webhook's to
	// its newest retain.
	RecordWebhookDelivery(ctx context.Context, cluster string, d WebhookDelivery, retain int) error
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
	// FirstInbound records that a channel received message id, and reports
	// whether this is the first time: chat services redeliver.
	FirstInbound(ctx context.Context, cluster, channel, id string) (bool, error)

	// Close releases the store's connections.
	Close() error
}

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

// Memory is a note an agent wrote to recall later.
type Memory struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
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
