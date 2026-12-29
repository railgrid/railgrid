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

package agents

// The verbs on what starts runs unattended:
//
//	POST schedules/{name}/run         fire it now
//	POST schedules/{name}/enable      {"enabled": bool}: resume or pause it
//	POST triggers/{name}/run          fire it now, or {"deliveryID": ...}
//	                                  replay a recorded delivery through it
//	POST triggers/{name}/enable       {"enabled": bool}
//	POST triggers/{name}/evaluate     judge a filter against a delivery
//	GET  webhooks/{name}/deliveries   what arrived (?outcome=&trigger=&limit=)
//	GET  webhooks/{name}/deliveries/{id}  one delivery, whole
//	POST webhooks/{name}/run          feed a recorded or sample delivery to
//	                                  every routed trigger

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/schedule"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/schedulepolicy"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/triggerfilter"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/agents/webhooks"
)

func clientKey(name string) types.NamespacedName { return types.NamespacedName{Name: name} }

// fired is what a verb that started a run answers.
type fired struct {
	RunID string `json:"runId"`
}

// agentOf reads the Agent named, answering itself when it is not there.
func agentOf(w http.ResponseWriter, r *http.Request, c *call, name string) (*agentsv1alpha1.Agent, bool) {
	var agent agentsv1alpha1.Agent
	if err := c.client.Get(r.Context(), clientKey(name), &agent); err != nil {
		writeError(w, err)
		return nil, false
	}
	return &agent, true
}

// runSchedule fires a schedule now, whatever its clock says. The fire is a
// Run like any other and leaves the clock alone.
func (s *Server) runSchedule(w http.ResponseWriter, r *http.Request, c *call) {
	var sched agentsv1alpha1.Schedule
	if !read(r.Context(), w, c, &sched) {
		return
	}
	if sched.Spec.AddonVerb != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "schedules targeting spec.addonVerb cannot be triggered via schedules/run; invoke the target add-on verb directly")
		return
	}
	if strings.TrimSpace(sched.Spec.AgentRef) == "" {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "the schedule has no agentRef")
		return
	}
	trigger, task, what := agentsv1alpha1.RunTriggerSchedule, sched.Spec.Task, sched.Spec.Task
	if sched.Spec.Type == agentsv1alpha1.ScheduleTypeHeartbeat {
		trigger, task, what = agentsv1alpha1.RunTriggerHeartbeat, schedulepolicy.HeartbeatPrompt(sched.Spec.Checklist), sched.Spec.Checklist
	}
	if strings.TrimSpace(what) == "" {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "the schedule has nothing to run")
		return
	}
	agent, ok := agentOf(w, r, c, sched.Spec.AgentRef)
	if !ok {
		return
	}
	if err := runs.ValidateAutomationSession(sched.Spec.Session, agent); err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
		return
	}
	run, _, err := runs.Create(r.Context(), c.client, s.opts.Store, c.Cluster, runs.Request{
		Agent: agent, Trigger: trigger, Input: task, SessionID: schedule.SessionID(&sched), Session: sched.Spec.Session,
		Delivery: &agentsv1alpha1.RunDelivery{Kind: agentsv1alpha1.DeliverySchedule, SourceName: sched.Name, NotifyChannel: sched.Spec.ChannelRef},
	})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, fired{RunID: run.Name})
}

// enableRequest is the body of the enable verbs.
type enableRequest struct {
	Enabled bool `json:"enabled"`
}

// enableResponse is what they answer.
type enableResponse struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

func (s *Server) enableSchedule(w http.ResponseWriter, r *http.Request, c *call) {
	s.enable(w, r, c, &agentsv1alpha1.Schedule{})
}

func (s *Server) enableTrigger(w http.ResponseWriter, r *http.Request, c *call) {
	s.enable(w, r, c, &agentsv1alpha1.Trigger{})
}

// enable sets spec.suspend, as the add-on: the verb is the grant, so a
// caller who may use it need not be able to update the object.
func (s *Server) enable(w http.ResponseWriter, r *http.Request, c *call, obj client.Object) {
	var in enableRequest
	if !decode(w, r, &in) {
		return
	}
	if !read(r.Context(), w, c, obj) {
		return
	}
	patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"suspend": !in.Enabled}})
	if err := c.client.Patch(r.Context(), obj, client.RawPatch(types.MergePatchType, patch)); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, enableResponse{Name: obj.GetName(), Enabled: in.Enabled})
}

// triggerRunRequest is the body of triggers/{name}/run.
type triggerRunRequest struct {
	// DeliveryID replays a recorded delivery of the trigger's webhook through
	// this trigger alone; empty fires the trigger with no payload.
	DeliveryID string `json:"deliveryID,omitempty"`
}

// triggerRunResult is what one trigger made of a delivery replayed through
// it.
type triggerRunResult struct {
	ID      string `json:"deliveryID,omitempty"`
	Outcome string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	RunID   string `json:"runID,omitempty"`
}

func (s *Server) runTrigger(w http.ResponseWriter, r *http.Request, c *call) {
	var in triggerRunRequest
	if !decode(w, r, &in) {
		return
	}
	var trig agentsv1alpha1.Trigger
	if !read(r.Context(), w, c, &trig) {
		return
	}
	if strings.TrimSpace(in.DeliveryID) == "" {
		if strings.TrimSpace(trig.Spec.Task) == "" {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "the trigger has no task")
			return
		}
		agent, ok := agentOf(w, r, c, trig.Spec.AgentRef)
		if !ok {
			return
		}
		if err := runs.ValidateAutomationSession(trig.Spec.Session, agent); err != nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
			return
		}
		run, _, err := runs.Create(r.Context(), c.client, s.opts.Store, c.Cluster, runs.Request{
			Agent: agent, Trigger: agentsv1alpha1.RunTriggerEvent, Input: trig.Spec.Task, Session: trig.Spec.Session,
			Delivery: &agentsv1alpha1.RunDelivery{Kind: agentsv1alpha1.DeliveryTrigger, SourceName: trig.Name, NotifyChannel: trig.Spec.ChannelRef},
		})
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, fired{RunID: run.Name})
		return
	}
	wh, d, ok := s.triggerDelivery(w, r, c, &trig, strings.TrimSpace(in.DeliveryID))
	if !ok {
		return
	}
	res, ok := s.feed(w, r, c, wh, webhooks.Delivery{
		Headers: webhooks.HeadersFromRecorded(d.Headers), Body: []byte(d.Body), Truncated: d.BodyTruncated,
		SenderID: d.DeliveryID, ReplayOf: d.ID, ReplayTrigger: trig.Name,
	})
	if !ok {
		return
	}
	out := triggerRunResult{ID: res.ID, Outcome: res.Outcome, Reason: res.Reason}
	for _, route := range res.Routes {
		if route.Trigger == trig.Name {
			out.Outcome, out.Reason, out.RunID = route.Outcome, route.Reason, route.RunName
		}
	}
	switch out.Outcome {
	case agentsv1alpha1.TriggerDeliveryFired, store.OutcomePending:
		writeJSON(w, http.StatusAccepted, out)
	case agentsv1alpha1.TriggerDeliveryFailed:
		writeJSON(w, http.StatusServiceUnavailable, out)
	default:
		// Not an error: the trigger would not fire on it, and says why.
		writeJSON(w, http.StatusOK, out)
	}
}

// feedWait is how long a run verb waits for the delivery it recorded to be
// fanned out, so its answer can say what fired; past it the answer says
// pending and the deliveries verb shows the rest.
var feedWait = 10 * time.Second

// feed records a delivery to wh, the verb's one write, and waits up to
// feedWait for the Webhook reconciler to fan it out, answering itself when
// it cannot.
func (s *Server) feed(w http.ResponseWriter, r *http.Request, c *call, wh *agentsv1alpha1.Webhook, in webhooks.Delivery) (webhooks.Result, bool) {
	if !wh.DeletionTimestamp.IsZero() {
		writeStatus(w, http.StatusGone, "Gone", "the webhook is being deleted")
		return webhooks.Result{}, false
	}
	d, err := webhooks.Record(r.Context(), s.opts.Store, c.Cluster, wh, in, s.now())
	if err != nil {
		writeError(w, err)
		return webhooks.Result{}, false
	}
	settled, found, err := webhooks.Await(r.Context(), s.opts.Store, c.Cluster, string(wh.UID), d.ID, feedWait)
	if err != nil {
		writeError(w, err)
		return webhooks.Result{}, false
	}
	if !found {
		// Settled by a webhook that keeps no deliveries: what fired is on the
		// Runs and the Triggers' status.
		return webhooks.Result{ID: d.ID, Outcome: "settled", Routes: []store.WebhookRoute{}}, true
	}
	return webhooks.ResultOf(settled), true
}

// triggerDelivery reads a recorded delivery of the trigger's webhook.
func (s *Server) triggerDelivery(w http.ResponseWriter, r *http.Request, c *call, trig *agentsv1alpha1.Trigger, id string) (*agentsv1alpha1.Webhook, store.WebhookDelivery, bool) {
	var wh agentsv1alpha1.Webhook
	if err := c.client.Get(r.Context(), clientKey(strings.TrimSpace(trig.Spec.WebhookRef)), &wh); err != nil {
		writeError(w, err)
		return nil, store.WebhookDelivery{}, false
	}
	d, found, err := s.opts.Store.GetWebhookDelivery(r.Context(), c.Cluster, string(wh.UID), id)
	if err != nil {
		writeError(w, err)
		return nil, d, false
	}
	if !found {
		writeStatus(w, http.StatusNotFound, "NotFound", "no such delivery")
		return nil, d, false
	}
	return &wh, d, true
}

// evaluateRequest is the body of triggers/{name}/evaluate: a candidate
// filter (nil is the trigger's own) and the delivery to judge it against, a
// recorded one or one spelled out.
type evaluateRequest struct {
	Filter     *map[string]string `json:"filter,omitempty"`
	DeliveryID string             `json:"deliveryID,omitempty"`
	Request    *struct {
		Headers map[string]string `json:"headers,omitempty"`
		Body    string            `json:"body,omitempty"`
	} `json:"request,omitempty"`
}

// evaluateResponse is the verdict, per key.
type evaluateResponse struct {
	triggerfilter.Verdict
	DeliveryID string            `json:"deliveryID,omitempty"`
	Filter     map[string]string `json:"filter"`
}

// evaluateTrigger runs the webhook's matcher on a filter and a delivery and
// changes nothing: what the portal's filter editor paints green or red.
func (s *Server) evaluateTrigger(w http.ResponseWriter, r *http.Request, c *call) {
	var in evaluateRequest
	if !decode(w, r, &in) {
		return
	}
	var trig agentsv1alpha1.Trigger
	if !read(r.Context(), w, c, &trig) {
		return
	}
	filter := trig.Spec.Filter
	if in.Filter != nil {
		filter = *in.Filter
	}
	if filter == nil {
		filter = map[string]string{}
	}
	id := strings.TrimSpace(in.DeliveryID)
	var headers http.Header
	var body []byte
	switch {
	case id != "" && in.Request != nil:
		writeStatus(w, http.StatusBadRequest, "BadRequest", "give deliveryID or request, not both")
		return
	case id != "":
		_, d, ok := s.triggerDelivery(w, r, c, &trig, id)
		if !ok {
			return
		}
		headers, body = webhooks.HeadersFromRecorded(d.Headers), []byte(d.Body)
	case in.Request != nil:
		headers, body = webhooks.HeadersFromRecorded(in.Request.Headers), []byte(in.Request.Body)
	default:
		writeStatus(w, http.StatusBadRequest, "BadRequest", "name a recorded delivery (deliveryID) or spell one out (request)")
		return
	}
	writeJSON(w, http.StatusOK, evaluateResponse{Verdict: triggerfilter.Evaluate(filter, headers, body), DeliveryID: id, Filter: filter})
}

// maxDeliveriesPage caps one listing.
const maxDeliveriesPage = 200

// deliveries lists what arrived at a webhook, newest first, bodies cut to a
// preview; with a tail it reads that one delivery whole. The webhook's UID
// keys them, so a recreated webhook starts with none.
func (s *Server) deliveries(w http.ResponseWriter, r *http.Request, c *call) {
	var wh agentsv1alpha1.Webhook
	if !read(r.Context(), w, c, &wh) {
		return
	}
	if c.Tail != "" {
		if strings.Contains(c.Tail, "/") {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "deliveries takes one delivery id")
			return
		}
		d, found, err := s.opts.Store.GetWebhookDelivery(r.Context(), c.Cluster, string(wh.UID), c.Tail)
		if err != nil {
			writeError(w, err)
			return
		}
		if !found {
			writeStatus(w, http.StatusNotFound, "NotFound", "no such delivery")
			return
		}
		writeJSON(w, http.StatusOK, d)
		return
	}
	q := store.WebhookDeliveryQuery{
		Outcome: strings.TrimSpace(r.URL.Query().Get("outcome")),
		Trigger: strings.TrimSpace(r.URL.Query().Get("trigger")),
		Limit:   50,
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "limit must be a positive integer")
			return
		}
		q.Limit = min(n, maxDeliveriesPage)
	}
	items, err := s.opts.Store.ListWebhookDeliveries(r.Context(), c.Cluster, string(wh.UID), q)
	if err != nil {
		writeError(w, err)
		return
	}
	writeList(w, items, map[string]any{"retention": webhooks.Retention(&wh)})
}

// webhookRunRequest is the body of webhooks/{name}/run: a recorded delivery
// to replay, or a sample spelled out.
type webhookRunRequest struct {
	DeliveryID string            `json:"deliveryID,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	// Body is the sample: a JSON string is the raw body, any other JSON
	// value its own encoding.
	Body json.RawMessage `json:"body,omitempty"`
}

// runWebhook feeds one delivery to every trigger routing from the webhook,
// as a POST to its URL would be: recorded, then fanned out by the Webhook
// reconciler. It answers what the routes made of it once that is done
// (202, or 503 when a route failed), or 202 pending if it takes longer than
// feedWait.
func (s *Server) runWebhook(w http.ResponseWriter, r *http.Request, c *call) {
	var in webhookRunRequest
	if !decode(w, r, &in) {
		return
	}
	var wh agentsv1alpha1.Webhook
	if !read(r.Context(), w, c, &wh) {
		return
	}
	id := strings.TrimSpace(in.DeliveryID)
	sample := len(in.Headers) > 0 || len(in.Body) > 0
	var delivery webhooks.Delivery
	switch {
	case id != "" && sample:
		writeStatus(w, http.StatusBadRequest, "BadRequest", "give deliveryID or headers/body, not both")
		return
	case id != "":
		d, found, err := s.opts.Store.GetWebhookDelivery(r.Context(), c.Cluster, string(wh.UID), id)
		if err != nil {
			writeError(w, err)
			return
		}
		if !found {
			writeStatus(w, http.StatusNotFound, "NotFound", "no such delivery")
			return
		}
		delivery = webhooks.Delivery{Headers: webhooks.HeadersFromRecorded(d.Headers), Body: []byte(d.Body),
			Truncated: d.BodyTruncated, SenderID: d.DeliveryID, ReplayOf: d.ID}
	case sample:
		body := []byte(in.Body)
		var text string
		if json.Unmarshal(in.Body, &text) == nil {
			body = []byte(text)
		}
		truncated := len(body) > webhooks.BodyLimit
		if truncated {
			body = body[:webhooks.BodyLimit]
		}
		headers := webhooks.HeadersFromRecorded(in.Headers)
		delivery = webhooks.Delivery{Headers: headers, Body: body, Truncated: truncated, SenderID: headers.Get("X-GitHub-Delivery")}
	default:
		writeStatus(w, http.StatusBadRequest, "BadRequest", "name a recorded delivery (deliveryID) or spell one out (headers, body)")
		return
	}
	res, ok := s.feed(w, r, c, &wh, delivery)
	if !ok {
		return
	}
	writeJSON(w, webhooks.StatusCode(res), res)
}
