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

// Package webhook reconciles Webhooks: the URL senders post to, the Triggers
// that route from it (status.routes, kept from a watch on Triggers so a
// fan-out reads its routes instead of listing every Trigger), the
// deliveries that arrived at it, the Validated condition, and, on delete,
// the purge of what arrived at it.
//
// A delivery is recorded pending by whoever took it (the public listener, a
// replay verb), as its one write; the store announces it and this
// reconciler, on the leader, fans it out (webhooks.Router.Settle): one Run
// per Trigger that fires, named from the delivery so a fan-out repeated
// after a crash creates none twice, then the delivery settled with its
// routes. status.lastReceived and lastDelivery are this reconciler's, read
// back from the newest settled delivery.
//
// The finalizer is what keeps deleted webhooks' deliveries from staying in
// the add-on's store for nobody; it purges pending ones too, so nothing a
// deleted webhook received is fanned out. A purge that keeps failing is
// retried with backoff for purgeGiveUp, then the webhook is let go and the
// rows left: a deliberate choice of availability (the Webhook can go) over
// tidiness (bounded rows of a dead UID, which nothing reads, since every
// read is keyed by the live Webhook's UID).
package webhook

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/shared"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/inboundtoken"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/agents/webhooks"
)

const (
	// purgeGiveUp is how long a deleted webhook waits for its deliveries to
	// be purged before it is let go.
	purgeGiveUp = 10 * time.Minute
	// settleBatch is how many pending deliveries are read at once.
	settleBatch = 50
	// lastDeliveryLookback is how many of the newest deliveries are read to
	// find the newest settled one.
	lastDeliveryLookback = 10
)

// Reconciler keeps every Webhook's status, fans its deliveries out, and
// purges a deleted one's deliveries.
type Reconciler struct {
	Manager mcmanager.Manager
	Store   store.Store
	// PublicURL is the add-on's public address; Key signs the URLs minted on
	// it. Either empty mints none.
	PublicURL string
	Key       []byte
	// Resync lists every Webhook, for when the store says it missed
	// announcements; nil leaves that to the informers' resync.
	Resync func(ctx context.Context) []mcreconcile.Request
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// SetupWithManager wires the reconciler: a Webhook is reconciled when it
// changes, when a Trigger naming it does, and when a delivery to it is
// recorded.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	if r.Store == nil {
		return errors.New("the webhook reconciler needs the agents store")
	}
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("agents-webhook").
		For(&agentsv1alpha1.Webhook{}).
		Watches(&agentsv1alpha1.Trigger{}, webhookOfTrigger).
		WatchesRawSource(webhooks.Notices(r.Store, recorded, r.Resync)).
		Complete(r)
}

// recorded wakes the webhook a delivery was recorded to. Its settling, which
// this reconciler does, wakes nothing here.
func recorded(_ context.Context, n store.WebhookDeliveryNotice) []mcreconcile.Request {
	if !n.Pending || n.Cluster == "" || n.WebhookName == "" {
		return nil
	}
	return []mcreconcile.Request{{ClusterName: multicluster.ClusterName(n.Cluster),
		Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: n.WebhookName}}}}
}

func webhookOfTrigger(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return shared.Enqueue(name, cl, func() *agentsv1alpha1.WebhookList { return &agentsv1alpha1.WebhookList{} },
		func(_ *agentsv1alpha1.WebhookList, obj client.Object) []string {
			trig, ok := obj.(*agentsv1alpha1.Trigger)
			if !ok || strings.TrimSpace(trig.Spec.WebhookRef) == "" {
				return nil
			}
			return []string{strings.TrimSpace(trig.Spec.WebhookRef)}
		})
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Reconcile handles one Webhook.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()
	cluster := req.ClusterName.String()

	var wh agentsv1alpha1.Webhook
	if err := c.Get(ctx, req.NamespacedName, &wh); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !wh.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, c, &wh, cluster)
	}
	if controllerutil.AddFinalizer(&wh, agentsv1alpha1.WebhookDeliveriesFinalizer) {
		if err := c.Update(ctx, &wh); err != nil && !apierrors.IsConflict(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	var triggers agentsv1alpha1.TriggerList
	if err := c.List(ctx, &triggers); err != nil {
		return ctrl.Result{}, err
	}
	var routes []agentsv1alpha1.WebhookRoute
	for i := range triggers.Items {
		t := &triggers.Items[i]
		if strings.TrimSpace(t.Spec.WebhookRef) == wh.Name && t.DeletionTimestamp.IsZero() {
			routes = append(routes, agentsv1alpha1.WebhookRoute{Name: t.Name})
		}
	}
	slices.SortFunc(routes, func(a, b agentsv1alpha1.WebhookRoute) int { return strings.Compare(a.Name, b.Name) })

	before := wh.Status.DeepCopy()
	// The fan-out reads the routes as they are now.
	wh.Status.Routes = routes

	// Pending deliveries, oldest first. One that cannot be settled yet stops
	// the batch, so they settle in the order they arrived; it is retried
	// with the workqueue's backoff.
	settleErr := r.settle(ctx, c, cluster, &wh)
	if err := r.lastDelivery(ctx, cluster, &wh); err != nil {
		settleErr = errors.Join(settleErr, err)
	}

	// A URL is minted once the add-on has a public address and a key; one
	// already minted stays when either goes, so a restart without them does
	// not break the URL pasted into a sender.
	if url := inboundtoken.URL(r.PublicURL, r.Key, inboundtoken.Webhook, cluster, wh.Name); url != "" {
		wh.Status.URL = url
	}
	shared.SetCondition(&wh.Status.Conditions, wh.Generation, agentsv1alpha1.ConditionValidated,
		agentsv1alpha1.ReasonValid, "", validMessage(&wh))
	if !equality.Semantic.DeepEqual(before, &wh.Status) {
		if err := c.Status().Update(ctx, &wh); err != nil && !apierrors.IsConflict(err) {
			return ctrl.Result{}, errors.Join(settleErr, err)
		}
	}
	if settleErr != nil {
		return ctrl.Result{}, settleErr
	}
	return ctrl.Result{}, nil
}

// settle fans out every pending delivery, a page at a time.
func (r *Reconciler) settle(ctx context.Context, c client.Client, cluster string, wh *agentsv1alpha1.Webhook) error {
	router := &webhooks.Router{Client: c, Store: r.Store, Cluster: cluster, Now: r.Now}
	var failed []error
	for {
		pending, err := r.Store.PendingWebhookDeliveries(ctx, cluster, string(wh.UID), settleBatch)
		if err != nil {
			return fmt.Errorf("reading the webhook's pending deliveries: %w", err)
		}
		// A delivery whose route failed for now stays pending and is tried
		// again with backoff; it does not hold up the ones behind it.
		settled := 0
		for _, d := range pending {
			if _, err := router.Settle(ctx, wh, d); err != nil && !errors.Is(err, store.ErrNotFound) { // not found: purged meanwhile
				failed = append(failed, fmt.Errorf("fanning out delivery %s of webhook %s: %w", d.ID, wh.Name, err))
				continue
			}
			settled++
		}
		// A page of nothing but deliveries that failed is the same page next
		// time: stop there.
		if len(pending) < settleBatch || settled == 0 {
			return errors.Join(failed...)
		}
	}
}

// lastDelivery sets lastReceived and lastDelivery from the newest settled
// delivery, coalesced: one with the outcome and reason of the stored one
// moves them at most once per webhooks.LastDeliveryCoalesce.
func (r *Reconciler) lastDelivery(ctx context.Context, cluster string, wh *agentsv1alpha1.Webhook) error {
	newest, err := r.Store.ListWebhookDeliveries(ctx, cluster, string(wh.UID), store.WebhookDeliveryQuery{Limit: lastDeliveryLookback})
	if err != nil {
		return fmt.Errorf("reading the webhook's deliveries: %w", err)
	}
	i := slices.IndexFunc(newest, func(d store.WebhookDelivery) bool { return !d.Pending })
	if i < 0 {
		return nil
	}
	d := newest[i]
	at := metav1.NewTime(d.ReceivedAt.UTC().Truncate(time.Second))
	if last := wh.Status.LastDelivery; last != nil {
		switch {
		case last.DeliveryID == d.ID, at.Before(&last.Time):
			return nil
		case last.Outcome == d.Outcome && last.Reason == d.Reason && at.Sub(last.Time.Time) < webhooks.LastDeliveryCoalesce:
			return nil
		}
	}
	fired := int32(0)
	for _, route := range d.Routes {
		if route.Outcome == agentsv1alpha1.TriggerDeliveryFired {
			fired++
		}
	}
	wh.Status.LastReceived = &at
	wh.Status.LastDelivery = &agentsv1alpha1.WebhookDeliverySummary{
		Time: at, Outcome: d.Outcome, Reason: d.Reason, DeliveryID: d.ID, Routed: int32(len(d.Routes)), Fired: fired,
	}
	return nil
}

// validMessage says what the webhook does. The schema bounds every field, so
// a Webhook the API took is usable as written.
func validMessage(wh *agentsv1alpha1.Webhook) string {
	if wh.Status.URL == "" {
		return "the webhook is usable; it has no URL until the add-on has a public address (AGENTS_PUBLIC_URL)"
	}
	return fmt.Sprintf("the webhook is usable and keeps up to %d deliveries", webhooks.Retention(wh))
}

// finalize purges a deleted webhook's deliveries, pending ones with them,
// and lets it go.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, wh *agentsv1alpha1.Webhook, cluster string) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(wh, agentsv1alpha1.WebhookDeliveriesFinalizer) {
		return ctrl.Result{}, nil
	}
	if err := r.Store.PurgeWebhookDeliveries(ctx, cluster, string(wh.UID)); err != nil {
		if r.now().Sub(wh.DeletionTimestamp.Time) < purgeGiveUp {
			// Backoff by the workqueue.
			return ctrl.Result{}, fmt.Errorf("purging the deliveries of webhook %s: %w", wh.Name, err)
		}
		klog.FromContext(ctx).Error(err, "giving up purging the webhook's deliveries; letting it go and leaving them", "webhook", wh.Name, "cluster", cluster)
	}
	controllerutil.RemoveFinalizer(wh, agentsv1alpha1.WebhookDeliveriesFinalizer)
	if err := c.Update(ctx, wh); err != nil && !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}
