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

// Package webhooks routes a delivery to a Webhook through its Triggers.
//
// A Webhook owns a URL and the record of what arrived at it; any number of
// Triggers route from it. A delivery is recorded first, whole and pending,
// as the one write of a POST to the URL (the public listener) or a replay
// (the run verbs): Record. The Webhook reconciler then fans every pending
// delivery out (Router.Settle): each routed Trigger judges it with its own
// pause switch, filter and task, what each made of it is one route, a fired
// route is a Run, and the delivery is settled with every route, capped per
// webhook, and read back with webhooks/{name}/deliveries.
//
// A fired route's Run has a name derived from the Trigger and the delivery:
// the sender's id for the event (X-GitHub-Delivery) when it gave one and
// the delivery is not a replay, so a sender redelivering an event finds the
// Run the first delivery started, else the delivery's own record id, so a
// fan-out repeated after a crash finds the Runs it already created.
package webhooks

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/triggerfilter"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
)

const (
	// BodyLimit is how much of a body is read, judged and kept.
	BodyLimit = 64 * 1024
	// DefaultRetention is how many deliveries a webhook keeps by default,
	// MaxRetention the most it may.
	DefaultRetention = 200
	MaxRetention     = 1000

	// GiveUp is how long a delivery whose routes keep failing to create
	// their Runs is retried before it is settled as failed.
	GiveUp = time.Hour

	// LastDeliveryCoalesce is how often a Webhook's or a Trigger's
	// lastReceived/lastDelivery move for a run of deliveries with one
	// outcome (and, for a Trigger, no fire): the record has every one.
	LastDeliveryCoalesce = time.Minute

	redactedHeaderValue = "[redacted]"
	unroutedReason      = "no trigger routes from this webhook"
)

var (
	droppedHeaderPrefixes = []string{"X-Remote-", "X-Railgrid-", "X-Forwarded-", "Proxy-", "Sec-"}
	droppedHeaders        = map[string]bool{
		"Authorization": true, "Cookie": true, "Set-Cookie": true, "Forwarded": true, "Via": true,
		"Connection": true, "Keep-Alive": true, "Transfer-Encoding": true, "Upgrade": true,
		"Content-Length": true, "Accept-Encoding": true, "X-Real-Ip": true, "X-Request-Start": true,
	}
	// redactedHeaderMarkers mark a header's value as a credential.
	redactedHeaderMarkers = []string{"signature", "secret", "token", "auth", "key", "password", "credential", "hmac"}
)

// Delivery is one event as it arrived, before it is recorded.
type Delivery struct {
	Headers   http.Header
	Body      []byte
	Truncated bool
	// SenderID is the sender's id for the event.
	SenderID string
	// ReplayOf is the recorded delivery this one feeds again.
	ReplayOf string
	// ReplayTrigger is the one Trigger a replay is fed to; empty is every
	// routed one.
	ReplayTrigger string
}

// Result is what became of a delivery, as the run verbs are told.
type Result struct {
	// ID is the delivery's record.
	ID string `json:"deliveryID,omitempty"`
	// Outcome is the rollup, or store.OutcomePending while it is not fanned
	// out yet.
	Outcome string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	// Routes is what each routed trigger made of it.
	Routes []store.WebhookRoute `json:"routes"`
}

// ResultOf is a recorded delivery as a Result.
func ResultOf(d store.WebhookDelivery) Result {
	routes := d.Routes
	if routes == nil {
		routes = []store.WebhookRoute{}
	}
	return Result{ID: d.ID, Outcome: d.Outcome, Reason: d.Reason, Routes: routes}
}

// Retention is how many deliveries the webhook keeps.
func Retention(wh *agentsv1alpha1.Webhook) int {
	n := DefaultRetention
	if wh.Spec.DeliveryRetention != nil {
		n = int(*wh.Spec.DeliveryRetention)
	}
	return min(max(n, 0), MaxRetention)
}

// Record keeps a delivery to wh, pending, and returns the record: the one
// write of a POST to the webhook's URL or a replay. The Webhook reconciler
// fans it out.
func Record(ctx context.Context, s store.Store, cluster string, wh *agentsv1alpha1.Webhook, in Delivery, now time.Time) (store.WebhookDelivery, error) {
	extracted := triggerfilter.Extract(in.Headers, in.Body)
	d := store.WebhookDelivery{
		ID: uuid.NewString(), WebhookName: wh.Name, WebhookUID: string(wh.UID),
		DeliveryID: strings.TrimSpace(in.SenderID), ReceivedAt: now.UTC(), Outcome: store.OutcomePending, Pending: true,
		EventType: extracted.EventType, Action: extracted.Action, Repository: extracted.Repository,
		ContentType: in.Headers.Get("Content-Type"), Headers: RecordedHeaders(in.Headers),
		Body: string(in.Body), BodyTruncated: in.Truncated, ReplayOf: in.ReplayOf, ReplayTrigger: in.ReplayTrigger,
	}
	if err := s.RecordWebhookDelivery(ctx, cluster, d); err != nil {
		return store.WebhookDelivery{}, err
	}
	return d, nil
}

// Await waits, up to timeout, for a recorded delivery to be settled, and
// returns it as it is then: settled, or still pending. It is woken by the
// store's announcements, not a poll. ok is false for a delivery that is
// gone (settled by a webhook that keeps none, or purged).
func Await(ctx context.Context, s store.Store, cluster, webhookUID, id string, timeout time.Duration) (d store.WebhookDelivery, ok bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	notices, stop, err := s.WatchWebhookDeliveries(ctx)
	if err != nil {
		return store.WebhookDelivery{}, false, err
	}
	defer stop()
	for {
		d, ok, err = s.GetWebhookDelivery(ctx, cluster, webhookUID, id)
		switch {
		case err != nil && ctx.Err() != nil:
			return d, true, nil
		case err != nil:
			return d, ok, err
		case !ok || !d.Pending:
			return d, ok, nil
		}
		if !awaitNotice(ctx, notices, cluster, id) {
			return d, true, nil
		}
	}
}

// awaitNotice waits for a notice about delivery id, or a resync; false when
// ctx ended or the subscription closed first.
func awaitNotice(ctx context.Context, notices <-chan store.WebhookDeliveryNotice, cluster, id string) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case n, open := <-notices:
			if !open {
				return false
			}
			if n.Resync || (n.Cluster == cluster && n.ID == id) {
				return true
			}
		}
	}
}

// Router fans the pending deliveries of the webhooks of one workspace out,
// as the add-on: what the Webhook reconciler runs.
type Router struct {
	// Client is the add-on's in the workspace.
	Client client.Client
	// Store keeps the record, and the input of a fired Run.
	Store store.Store
	// Cluster is the workspace.
	Cluster string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (r *Router) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

// Routed is the Triggers a delivery to wh is offered to: those its status
// lists, read by name and sorted. Routing from the reconciled list keeps a
// fan-out proportional to the webhook's own routes, not to the
// workspace's Triggers.
func (r *Router) Routed(ctx context.Context, wh *agentsv1alpha1.Webhook) ([]*agentsv1alpha1.Trigger, error) {
	var out []*agentsv1alpha1.Trigger
	for _, route := range wh.Status.Routes {
		trig, err := r.trigger(ctx, wh, route.Name)
		if err != nil {
			return nil, err
		}
		if trig != nil {
			out = append(out, trig)
		}
	}
	slices.SortFunc(out, func(a, b *agentsv1alpha1.Trigger) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// trigger reads one Trigger routing from wh; nil when it is not there, is
// going, or routes from another webhook.
func (r *Router) trigger(ctx context.Context, wh *agentsv1alpha1.Webhook, name string) (*agentsv1alpha1.Trigger, error) {
	trig := &agentsv1alpha1.Trigger{}
	err := r.Client.Get(ctx, types.NamespacedName{Name: name}, trig)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !trig.DeletionTimestamp.IsZero() || strings.TrimSpace(trig.Spec.WebhookRef) != wh.Name {
		return nil, nil
	}
	return trig, nil
}

// errTransient is a route that could not be judged or fired now: the
// delivery stays pending and the fan-out is retried.
var errTransient = errors.New("retry")

// Settle fans one pending delivery to wh out: to every routed Trigger, or
// to the one a replay names, then records every route on it. It returns the
// settled delivery. An error leaves it pending: a Run that could not be
// created for a reason that may clear (kcp answered badly) is retried, with
// backoff, until GiveUp after it arrived, when its route is settled failed.
// The Runs' names are derived from the delivery, so retrying creates none
// twice.
func (r *Router) Settle(ctx context.Context, wh *agentsv1alpha1.Webhook, d store.WebhookDelivery) (store.WebhookDelivery, error) {
	var triggers []*agentsv1alpha1.Trigger
	var err error
	if d.ReplayTrigger != "" {
		var trig *agentsv1alpha1.Trigger
		if trig, err = r.trigger(ctx, wh, d.ReplayTrigger); trig != nil {
			triggers = append(triggers, trig)
		}
	} else {
		triggers, err = r.Routed(ctx, wh)
	}
	if err != nil {
		return d, fmt.Errorf("reading the webhook's triggers: %w", err)
	}
	giveUp := r.now().Sub(d.ReceivedAt) >= GiveUp
	headers := HeadersFromRecorded(d.Headers)
	routes := make([]store.WebhookRoute, 0, len(triggers))
	var transient []error
	for _, trig := range triggers {
		route, err := r.route(ctx, trig, d, headers)
		if err != nil && !giveUp {
			transient = append(transient, err)
		}
		routes = append(routes, route)
	}
	if len(transient) > 0 {
		return d, errors.Join(transient...)
	}
	d.Routes, d.Pending = routes, false
	d.Outcome = store.WebhookDeliveryRollup(routes)
	d.Reason = rollupReason(d.Outcome, routes)
	if wh.Spec.RecordBodies != nil && !*wh.Spec.RecordBodies {
		d.Body = ""
	}
	if err := r.Store.SettleWebhookDelivery(ctx, r.Cluster, d, Retention(wh)); err != nil {
		return d, fmt.Errorf("settling delivery %s: %w", d.ID, err)
	}
	return d, nil
}

// RunKey is the idempotency key of the Run trig starts for d: the sender's
// id for an event it sent, so a redelivery finds the first one's Run, else
// the record's own id, so a repeated fan-out does.
func RunKey(trig *agentsv1alpha1.Trigger, d store.WebhookDelivery) string {
	if d.DeliveryID != "" && d.ReplayOf == "" {
		return "trigger/" + string(trig.UID) + "/" + d.DeliveryID
	}
	return "trigger/" + string(trig.UID) + "/delivery/" + d.ID
}

// route runs one delivery through one trigger. An error is transient; the
// route it comes with says failed, for when it is given up on.
func (r *Router) route(ctx context.Context, trig *agentsv1alpha1.Trigger, d store.WebhookDelivery, headers http.Header) (store.WebhookRoute, error) {
	route := store.WebhookRoute{Trigger: trig.Name, Outcome: agentsv1alpha1.TriggerDeliveryFired}
	if trig.Spec.Suspend {
		route.Outcome, route.Reason = agentsv1alpha1.TriggerDeliverySuspended, "trigger is paused"
		return route, nil
	}
	body := []byte(d.Body)
	if reason, ok := triggerfilter.Allows(trig.Spec.Filter, headers, body); !ok {
		route.Outcome, route.Reason = agentsv1alpha1.TriggerDeliveryFiltered, reason
		return route, nil
	}
	task := trig.Spec.Task
	if strings.TrimSpace(task) == "" {
		route.Outcome, route.Reason = agentsv1alpha1.TriggerDeliveryNoTask, "trigger has no task"
		return route, nil
	}
	if len(strings.TrimSpace(d.Body)) > 0 {
		// The payload is evidence for the task, never part of it.
		task += "\n\n" + Quarantine("webhook trigger "+trig.Name, map[string]string{
			"eventType":   triggerfilter.EventType(headers, body),
			"contentType": headers.Get("Content-Type"),
		}, d.Body)
	}
	agent := &agentsv1alpha1.Agent{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: trig.Spec.AgentRef}, agent); err != nil {
		route.Outcome, route.Reason = agentsv1alpha1.TriggerDeliveryFailed, fmt.Sprintf("agent %q: %v", trig.Spec.AgentRef, err)
		if apierrors.IsNotFound(err) {
			return route, nil
		}
		return route, fmt.Errorf("%w: trigger %s: %v", errTransient, trig.Name, err)
	}
	if err := runs.ValidateAutomationSession(trig.Spec.Session, agent); err != nil {
		route.Outcome, route.Reason = agentsv1alpha1.TriggerDeliveryFailed, err.Error()
		return route, nil
	}
	run, _, err := runs.Create(ctx, r.Client, r.Store, r.Cluster, runs.Request{
		Agent:          agent,
		Trigger:        agentsv1alpha1.RunTriggerEvent,
		Input:          task,
		Session:        trig.Spec.Session,
		IdempotencyKey: RunKey(trig, d),
		Delivery: &agentsv1alpha1.RunDelivery{
			Kind: agentsv1alpha1.DeliveryTrigger, SourceName: trig.Name, NotifyChannel: trig.Spec.ChannelRef,
		},
	})
	if err != nil {
		route.Outcome, route.Reason = agentsv1alpha1.TriggerDeliveryFailed, err.Error()
		if errors.Is(err, runs.ErrAgentMismatch) || apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
			return route, nil
		}
		return route, fmt.Errorf("%w: trigger %s: %v", errTransient, trig.Name, err)
	}
	route.RunName = run.Name
	return route, nil
}

func rollupReason(outcome string, routes []store.WebhookRoute) string {
	switch outcome {
	case agentsv1alpha1.TriggerDeliveryFailed:
		for _, r := range routes {
			if r.Outcome == agentsv1alpha1.TriggerDeliveryFailed {
				return r.Reason
			}
		}
	case store.Unrouted:
		return unroutedReason
	case agentsv1alpha1.TriggerDeliveryFiltered:
		if len(routes) == 1 {
			return routes[0].Reason
		}
		return fmt.Sprintf("none of %d triggers fired", len(routes))
	}
	return ""
}

// RecordedHeaders is what of a delivery's headers is kept: transport and
// platform headers dropped, credential-looking values redacted.
func RecordedHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for name, values := range h {
		canonical := http.CanonicalHeaderKey(name)
		if droppedHeaders[canonical] || slices.ContainsFunc(droppedHeaderPrefixes, func(p string) bool { return strings.HasPrefix(canonical, p) }) {
			continue
		}
		value := strings.Join(values, ", ")
		lower := strings.ToLower(canonical)
		if slices.ContainsFunc(redactedHeaderMarkers, func(m string) bool { return strings.Contains(lower, m) }) {
			value = redactedHeaderValue
		}
		out[canonical] = value
	}
	return out
}

// HeadersFromRecorded rebuilds headers from a recorded delivery, to judge it
// again.
func HeadersFromRecorded(m map[string]string) http.Header {
	h := http.Header{}
	for k, v := range m {
		h.Set(k, v)
	}
	return h
}

// StatusCode is how a run verb answers a delivery: 503 when a route failed,
// which running it again may recover, else 202 (pending, fired, or nothing
// fired and the routes say why).
func StatusCode(res Result) int {
	if res.Outcome == agentsv1alpha1.TriggerDeliveryFailed {
		return http.StatusServiceUnavailable
	}
	return http.StatusAccepted
}
