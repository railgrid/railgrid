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
// Triggers route from it. Every authenticated delivery is offered to each of
// them, and each judges it with its own pause switch, filter and task: what
// each made of it is one route. The delivery is recorded once, with every
// route, capped per webhook, and read back with webhooks/{name}/deliveries.
//
// Deliver is the one path for a POST to the URL (the public listener), a
// replay of a recorded delivery and a sample spelled out (the run verbs), so
// the record never says something the URL would not have done.
//
// A fired route is a Run. Its name is derived from the Trigger and the
// sender's id for the event (X-GitHub-Delivery), so a sender redelivering an
// event one trigger already fired for (because another failed and the sender
// got a 503) finds that Run instead of starting a second one.
package webhooks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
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

	// lastDeliveryCoalesce is how often lastReceived/lastDelivery are written
	// for a run of deliveries with one outcome: the record has every one.
	lastDeliveryCoalesce = time.Minute
	// stampTimeout bounds the status stamps of one delivery.
	stampTimeout = 5 * time.Second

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

// Delivery is one event on its way through a webhook.
type Delivery struct {
	Headers   http.Header
	Body      []byte
	Truncated bool
	// SenderID is the sender's id for the event.
	SenderID string
	// ReplayOf is the recorded delivery this one feeds again.
	ReplayOf string
}

// Result is what became of a delivery, as the sender and the run verbs are
// told.
type Result struct {
	// ID is the delivery's record; empty when the webhook keeps none.
	ID      string `json:"deliveryID,omitempty"`
	Outcome string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	// Routes is what each routed trigger made of it.
	Routes []store.WebhookRoute `json:"routes"`
}

// Router delivers to the webhooks of one workspace, as the add-on.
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

// Retention is how many deliveries the webhook keeps.
func Retention(wh *agentsv1alpha1.Webhook) int {
	n := DefaultRetention
	if wh.Spec.DeliveryRetention != nil {
		n = int(*wh.Spec.DeliveryRetention)
	}
	return min(max(n, 0), MaxRetention)
}

// Routed is the Triggers a delivery to wh is offered to: those its status
// lists, read by name and sorted. Routing from the reconciled list keeps an
// inbound POST proportional to the webhook's own fan-out, not to the
// workspace's Triggers.
func (r *Router) Routed(ctx context.Context, wh *agentsv1alpha1.Webhook) ([]*agentsv1alpha1.Trigger, error) {
	var out []*agentsv1alpha1.Trigger
	for _, route := range wh.Status.Routes {
		trig := &agentsv1alpha1.Trigger{}
		err := r.Client.Get(ctx, types.NamespacedName{Name: route.Name}, trig)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if trig.DeletionTimestamp.IsZero() && strings.TrimSpace(trig.Spec.WebhookRef) == wh.Name {
			out = append(out, trig)
		}
	}
	slices.SortFunc(out, func(a, b *agentsv1alpha1.Trigger) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Deliver offers in to every trigger, records it once with every route and
// stamps the webhook's and each trigger's status.
func (r *Router) Deliver(ctx context.Context, wh *agentsv1alpha1.Webhook, triggers []*agentsv1alpha1.Trigger, in Delivery) Result {
	routes := make([]store.WebhookRoute, 0, len(triggers))
	for _, trig := range triggers {
		routes = append(routes, r.route(ctx, trig, in))
	}
	res := Result{Outcome: store.WebhookDeliveryRollup(routes), Routes: routes}
	res.Reason = rollupReason(res.Outcome, routes)
	now := r.now()
	res.ID = r.record(ctx, wh, now, res, in)

	fired := int32(0)
	for _, route := range routes {
		if route.Outcome == agentsv1alpha1.TriggerDeliveryFired {
			fired++
		}
	}
	stampCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stampTimeout)
	defer cancel()
	r.stamp(stampCtx, &agentsv1alpha1.Webhook{}, wh.Name, now, res.Outcome, res.Reason, res.ID,
		map[string]any{"routed": int64(len(routes)), "fired": int64(fired)})
	for i, trig := range triggers {
		extra := map[string]any{}
		if routes[i].Outcome == agentsv1alpha1.TriggerDeliveryFired {
			extra["lastFired"] = now.Format(time.RFC3339)
			extra["lastRunName"] = routes[i].RunName
		}
		r.stamp(stampCtx, &agentsv1alpha1.Trigger{}, trig.Name, now, routes[i].Outcome, routes[i].Reason, res.ID, extra)
	}
	return res
}

// route runs one delivery through one trigger.
func (r *Router) route(ctx context.Context, trig *agentsv1alpha1.Trigger, in Delivery) store.WebhookRoute {
	route := store.WebhookRoute{Trigger: trig.Name, Outcome: agentsv1alpha1.TriggerDeliveryFired}
	if trig.Spec.Suspend {
		route.Outcome, route.Reason = agentsv1alpha1.TriggerDeliverySuspended, "trigger is paused"
		return route
	}
	if reason, ok := triggerfilter.Allows(trig.Spec.Filter, in.Headers, in.Body); !ok {
		route.Outcome, route.Reason = agentsv1alpha1.TriggerDeliveryFiltered, reason
		return route
	}
	task := trig.Spec.Task
	if strings.TrimSpace(task) == "" {
		route.Outcome, route.Reason = agentsv1alpha1.TriggerDeliveryNoTask, "trigger has no task"
		return route
	}
	if len(strings.TrimSpace(string(in.Body))) > 0 {
		// The payload is evidence for the task, never part of it.
		task += "\n\n" + Quarantine("webhook trigger "+trig.Name, map[string]string{
			"eventType":   triggerfilter.EventType(in.Headers, in.Body),
			"contentType": in.Headers.Get("Content-Type"),
		}, string(in.Body))
	}
	agent := &agentsv1alpha1.Agent{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: trig.Spec.AgentRef}, agent); err != nil {
		route.Outcome, route.Reason = agentsv1alpha1.TriggerDeliveryFailed, fmt.Sprintf("agent %q: %v", trig.Spec.AgentRef, err)
		return route
	}
	// A sender's redelivery names the run the first delivery started; a
	// replay is "run it again" and gets a run of its own.
	key := ""
	if in.SenderID != "" && in.ReplayOf == "" {
		key = "trigger/" + string(trig.UID) + "/" + in.SenderID
	}
	run, _, err := runs.Create(ctx, r.Client, r.Store, r.Cluster, runs.Request{
		Agent:          agent,
		Trigger:        agentsv1alpha1.RunTriggerEvent,
		Input:          task,
		IdempotencyKey: key,
		Delivery: &agentsv1alpha1.RunDelivery{
			Kind: agentsv1alpha1.DeliveryTrigger, SourceName: trig.Name, NotifyChannel: trig.Spec.ChannelRef,
		},
	})
	if err != nil {
		route.Outcome, route.Reason = agentsv1alpha1.TriggerDeliveryFailed, err.Error()
		return route
	}
	route.RunName = run.Name
	return route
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

// record keeps the delivery and returns its id; "" when the webhook keeps
// nothing or the write failed. The record is an aid: a delivery that fired is
// not un-fired because its record failed.
func (r *Router) record(ctx context.Context, wh *agentsv1alpha1.Webhook, now time.Time, res Result, in Delivery) string {
	retain := Retention(wh)
	if retain <= 0 {
		return ""
	}
	extracted := triggerfilter.Extract(in.Headers, in.Body)
	body := string(in.Body)
	if wh.Spec.RecordBodies != nil && !*wh.Spec.RecordBodies {
		body = ""
	}
	d := store.WebhookDelivery{
		ID: uuid.NewString(), WebhookName: wh.Name, WebhookUID: string(wh.UID),
		DeliveryID: strings.TrimSpace(in.SenderID), ReceivedAt: now, Outcome: res.Outcome, Reason: res.Reason,
		EventType: extracted.EventType, Action: extracted.Action, Repository: extracted.Repository,
		ContentType: in.Headers.Get("Content-Type"), Headers: RecordedHeaders(in.Headers),
		Body: body, BodyTruncated: in.Truncated, ReplayOf: in.ReplayOf, Routes: res.Routes,
	}
	if err := r.Store.RecordWebhookDelivery(ctx, r.Cluster, d, retain); err != nil {
		klog.FromContext(ctx).Error(err, "recording a webhook delivery", "webhook", wh.Name, "cluster", r.Cluster)
		return ""
	}
	return d.ID
}

// stamp merge-patches lastReceived and lastDelivery onto a Webhook's or a
// Trigger's status, coalesced: a delivery with the outcome and reason of the
// stored one refreshes it at most once per lastDeliveryCoalesce. A merge
// patch touches only these keys, which the reconcilers do not write.
func (r *Router) stamp(ctx context.Context, obj client.Object, name string, now time.Time, outcome, reason, id string, extra map[string]any) {
	logger := klog.FromContext(ctx).WithValues("name", name, "cluster", r.Cluster)
	if err := r.Client.Get(ctx, types.NamespacedName{Name: name}, obj); err != nil {
		logger.Error(err, "stamping the last delivery")
		return
	}
	var last *time.Time
	var lastOutcome, lastReason string
	switch o := obj.(type) {
	case *agentsv1alpha1.Webhook:
		if o.Status.LastReceived != nil && o.Status.LastDelivery != nil {
			last, lastOutcome, lastReason = &o.Status.LastReceived.Time, o.Status.LastDelivery.Outcome, o.Status.LastDelivery.Reason
		}
	case *agentsv1alpha1.Trigger:
		if o.Status.LastReceived != nil && o.Status.LastDelivery != nil {
			last, lastOutcome, lastReason = &o.Status.LastReceived.Time, o.Status.LastDelivery.Outcome, o.Status.LastDelivery.Reason
		}
	}
	_, fired := extra["lastFired"]
	if !fired && last != nil && lastOutcome == outcome && lastReason == reason && now.Sub(*last) < lastDeliveryCoalesce {
		return
	}
	stamp := now.Format(time.RFC3339)
	// Every key spelled, absent ones null: a merge patch would keep a
	// previous reason otherwise.
	summary := map[string]any{"time": stamp, "outcome": outcome, "reason": nil, "deliveryID": nil}
	if reason != "" {
		summary["reason"] = reason
	}
	if id != "" {
		summary["deliveryID"] = id
	}
	status := map[string]any{"lastReceived": stamp, "lastDelivery": summary}
	for k, v := range extra {
		if k == "lastFired" || k == "lastRunName" {
			status[k] = v
		} else {
			summary[k] = v
		}
	}
	patch, _ := json.Marshal(map[string]any{"status": status})
	if err := r.Client.Status().Patch(ctx, obj, client.RawPatch(types.MergePatchType, patch)); err != nil {
		logger.Error(err, "stamping the last delivery")
	}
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

// StatusCode is how a delivery is answered: 202 for anything the sender must
// not send again, 503 when a route failed, which a redelivery recovers.
func StatusCode(res Result) int {
	if res.Outcome == agentsv1alpha1.TriggerDeliveryFailed {
		return http.StatusServiceUnavailable
	}
	return http.StatusAccepted
}
