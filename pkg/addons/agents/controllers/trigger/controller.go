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

// Package trigger reconciles Triggers' status: the Validated condition (the
// agent and webhook named are there, every filter key is one the matcher
// reads (an unknown key is ignored on delivery, so a typo is a filter that
// lets everything through), there is a task to run, and the channelRef is a
// channel of the agent), and what the newest deliveries routed to it made
// of it (lastReceived, lastDelivery, lastFired, lastRunName), read from the
// webhook's record in the add-on's store. A Trigger is fired by the Webhook
// reconciler's fan-out (pkg/addons/agents/webhooks), not here; this is the
// one writer of its status, woken by the store's announcement of each
// settled delivery.
package trigger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/shared"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/triggerfilter"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/agents/webhooks"
)

const (
	// lookback is how many of the newest deliveries routed to the trigger
	// are read for its last one and its last fire. A fire further back
	// keeps the lastFired already in status.
	lookback = 50
)

// Reconciler keeps every Trigger's status.
type Reconciler struct {
	Manager mcmanager.Manager
	// Store is the webhooks' record of their deliveries.
	Store store.Store
	// Resync lists every Trigger, for when the store says it missed
	// announcements; nil leaves that to the informers' resync.
	Resync func(ctx context.Context) []mcreconcile.Request
}

// SetupWithManager wires the reconciler: a Trigger is reconciled when it
// changes, when the Agent or Webhook it names comes or goes, and when a
// delivery to its Webhook is settled.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	if r.Store == nil {
		return errors.New("the trigger reconciler needs the agents store")
	}
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("agents-trigger").
		For(&agentsv1alpha1.Trigger{}).
		Watches(&agentsv1alpha1.Agent{}, triggersNaming(func(t *agentsv1alpha1.Trigger) string { return t.Spec.AgentRef })).
		Watches(&agentsv1alpha1.Webhook{}, triggersNaming(func(t *agentsv1alpha1.Trigger) string { return t.Spec.WebhookRef })).
		WatchesRawSource(webhooks.Notices(r.Store, r.settled, r.Resync)).
		Complete(r)
}

// settled wakes the Triggers routing from the webhook a delivery was settled
// for, read from the workspace's cache.
func (r *Reconciler) settled(ctx context.Context, n store.WebhookDeliveryNotice) []mcreconcile.Request {
	if n.Pending || n.Cluster == "" || n.WebhookName == "" {
		return nil
	}
	name := multicluster.ClusterName(n.Cluster)
	cl, err := r.Manager.GetCluster(ctx, name)
	if err != nil {
		return nil // a workspace not engaged here
	}
	var list agentsv1alpha1.TriggerList
	if err := cl.GetClient().List(ctx, &list); err != nil {
		klog.FromContext(ctx).Error(err, "listing triggers for a settled delivery", "webhook", n.WebhookName, "cluster", n.Cluster)
		return nil
	}
	var out []mcreconcile.Request
	for i := range list.Items {
		if strings.TrimSpace(list.Items[i].Spec.WebhookRef) == n.WebhookName {
			out = append(out, mcreconcile.Request{ClusterName: name,
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: list.Items[i].Name}}})
		}
	}
	return out
}

func triggersNaming(ref func(*agentsv1alpha1.Trigger) string) func(multicluster.ClusterName, cluster.Cluster) mchandler.EventHandler {
	return func(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
		return shared.Enqueue(name, cl, func() *agentsv1alpha1.TriggerList { return &agentsv1alpha1.TriggerList{} },
			func(list *agentsv1alpha1.TriggerList, obj client.Object) []string {
				var out []string
				for i := range list.Items {
					if strings.TrimSpace(ref(&list.Items[i])) == obj.GetName() {
						out = append(out, list.Items[i].Name)
					}
				}
				return out
			})
	}
}

// Reconcile handles one Trigger.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()
	var trig agentsv1alpha1.Trigger
	if err := c.Get(ctx, req.NamespacedName, &trig); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !trig.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	before := trig.Status.DeepCopy()
	verdict, err := validate(ctx, c, &trig)
	if err != nil {
		return ctrl.Result{}, err
	}
	shared.SetCondition(&trig.Status.Conditions, trig.Generation, agentsv1alpha1.ConditionValidated,
		agentsv1alpha1.ReasonValid, verdict.Reason, verdict.Message)
	if err := r.deliveries(ctx, c, req.ClusterName.String(), &trig); err != nil {
		return ctrl.Result{}, err
	}
	if equality.Semantic.DeepEqual(before, &trig.Status) {
		return ctrl.Result{}, nil
	}
	if err := c.Status().Update(ctx, &trig); err != nil && !apierrors.IsConflict(err) {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// deliveries sets lastReceived/lastDelivery from the newest settled delivery
// routed to the trigger (coalesced: one with the outcome and reason of the
// stored one, and no fire, moves them at most once per
// webhooks.LastDeliveryCoalesce), and lastFired/lastRunName from the newest that
// fired it.
func (r *Reconciler) deliveries(ctx context.Context, c client.Client, cluster string, trig *agentsv1alpha1.Trigger) error {
	var wh agentsv1alpha1.Webhook
	switch err := c.Get(ctx, types.NamespacedName{Name: strings.TrimSpace(trig.Spec.WebhookRef)}, &wh); {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	newest, err := r.Store.ListWebhookDeliveries(ctx, cluster, string(wh.UID), store.WebhookDeliveryQuery{Trigger: trig.Name, Limit: lookback})
	if err != nil {
		return fmt.Errorf("reading the deliveries routed to trigger %s: %w", trig.Name, err)
	}
	var latest, fire *store.WebhookDelivery
	var latestRoute, fireRoute store.WebhookRoute
	for i := range newest {
		route, ok := routeOf(newest[i], trig.Name)
		if !ok || newest[i].Pending {
			continue
		}
		if latest == nil {
			latest, latestRoute = &newest[i], route
		}
		if fire == nil && route.Outcome == agentsv1alpha1.TriggerDeliveryFired {
			fire, fireRoute = &newest[i], route
		}
		if fire != nil {
			break
		}
	}
	st := &trig.Status
	if fire != nil {
		at := stamp(fire.ReceivedAt)
		if st.LastFired == nil || !at.Before(st.LastFired) {
			st.LastFired, st.LastRunName = &at, fireRoute.RunName
		}
	}
	if latest != nil {
		at, last := stamp(latest.ReceivedAt), st.LastDelivery
		switch {
		case last != nil && (last.DeliveryID == latest.ID || at.Before(&last.Time)):
		case last != nil && latestRoute.Outcome != agentsv1alpha1.TriggerDeliveryFired && last.Outcome == latestRoute.Outcome &&
			last.Reason == latestRoute.Reason && at.Sub(last.Time.Time) < webhooks.LastDeliveryCoalesce:
		default:
			st.LastReceived = &at
			st.LastDelivery = &agentsv1alpha1.TriggerDeliverySummary{Time: at, Outcome: latestRoute.Outcome, Reason: latestRoute.Reason, DeliveryID: latest.ID}
		}
	}
	return nil
}

func stamp(t time.Time) metav1.Time { return metav1.NewTime(t.UTC().Truncate(time.Second)) }

func routeOf(d store.WebhookDelivery, trigger string) (store.WebhookRoute, bool) {
	for _, r := range d.Routes {
		if r.Trigger == trigger {
			return r, true
		}
	}
	return store.WebhookRoute{}, false
}

// validate is the first problem with the trigger. An error is a failed read.
func validate(ctx context.Context, c client.Client, trig *agentsv1alpha1.Trigger) (shared.Verdict, error) {
	if unknown := triggerfilter.UnknownKeys(trig.Spec.Filter); len(unknown) > 0 {
		return shared.Fail(agentsv1alpha1.ReasonUnknownFilterKey, fmt.Sprintf(
			"spec.filter key(s) %s are not filter keys and are ignored on delivery; use %s",
			strings.Join(unknown, ", "), strings.Join(triggerfilter.KnownKeys, ", "))), nil
	}
	if strings.TrimSpace(trig.Spec.Task) == "" {
		return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.task is empty: a delivery that passes the filter has nothing to run"), nil
	}
	if s := trig.Spec.Session; s != nil && strings.TrimSpace(s.Folder) != "" && strings.TrimSpace(s.Project) != "" {
		return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.session.folder and spec.session.project are mutually exclusive"), nil
	}
	var wh agentsv1alpha1.Webhook
	switch err := c.Get(ctx, types.NamespacedName{Name: strings.TrimSpace(trig.Spec.WebhookRef)}, &wh); {
	case apierrors.IsNotFound(err):
		return shared.Fail(agentsv1alpha1.ReasonUnknownWebhookRef, fmt.Sprintf("spec.webhookRef names webhook %q, which is not there", trig.Spec.WebhookRef)), nil
	case err != nil:
		return shared.Verdict{}, err
	}
	var agent agentsv1alpha1.Agent
	switch err := c.Get(ctx, types.NamespacedName{Name: strings.TrimSpace(trig.Spec.AgentRef)}, &agent); {
	case apierrors.IsNotFound(err):
		return shared.Fail(agentsv1alpha1.ReasonUnknownAgentRef, fmt.Sprintf("spec.agentRef names agent %q, which is not there", trig.Spec.AgentRef)), nil
	case err != nil:
		return shared.Verdict{}, err
	}
	if err := runs.ValidateSession(trig.Spec.Session, &agent, false); err != nil {
		return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, err.Error()), nil
	}
	if role := strings.TrimSpace(trig.Spec.ChannelRef); role != "" {
		found := false
		for _, ch := range agent.Spec.Channels {
			found = found || ch.Name == role
		}
		if !found {
			return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, fmt.Sprintf(
				"spec.channelRef %q is not a channel of agent %q; output goes to its primary channel", role, agent.Name)), nil
		}
	}
	return shared.OK("the trigger is usable"), nil
}
