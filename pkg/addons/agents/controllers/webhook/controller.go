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
// delivery reads its fan-out instead of listing every Trigger), the
// Validated condition, and, on delete, the purge of what arrived at it.
//
// The finalizer is what keeps deleted webhooks' deliveries from staying in
// the add-on's store for nobody. A purge that keeps failing is retried with
// backoff for purgeGiveUp, then the webhook is let go and the rows left.
package webhook

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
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

// purgeGiveUp is how long a deleted webhook waits for its deliveries to be
// purged before it is let go.
const purgeGiveUp = 10 * time.Minute

// Reconciler keeps every Webhook's status and purges a deleted one's
// deliveries.
type Reconciler struct {
	Manager mcmanager.Manager
	Store   store.Store
	// PublicURL is the add-on's public address; Key signs the URLs minted on
	// it. Either empty mints none.
	PublicURL string
	Key       []byte
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// SetupWithManager wires the reconciler: a Webhook is reconciled when it
// changes and when a Trigger naming it does.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("agents-webhook").
		For(&agentsv1alpha1.Webhook{}).
		Watches(&agentsv1alpha1.Trigger{}, webhookOfTrigger).
		Complete(r)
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

	changed := false
	if !slices.Equal(routes, wh.Status.Routes) {
		wh.Status.Routes, changed = routes, true
	}
	// A URL is minted once the add-on has a public address and a key; one
	// already minted stays when either goes, so a restart without them does
	// not break the URL pasted into a sender.
	if url := inboundtoken.URL(r.PublicURL, r.Key, inboundtoken.Webhook, cluster, wh.Name); url != "" && url != wh.Status.URL {
		wh.Status.URL, changed = url, true
	}
	if shared.SetCondition(&wh.Status.Conditions, wh.Generation, agentsv1alpha1.ConditionValidated,
		agentsv1alpha1.ReasonValid, "", validMessage(&wh)) {
		changed = true
	}
	if !changed {
		return ctrl.Result{}, nil
	}
	if err := c.Status().Update(ctx, &wh); err != nil && !apierrors.IsConflict(err) {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// validMessage says what the webhook does. The schema bounds every field, so
// a Webhook the API took is usable as written.
func validMessage(wh *agentsv1alpha1.Webhook) string {
	if wh.Status.URL == "" {
		return "the webhook is usable; it has no URL until the add-on has a public address (AGENTS_PUBLIC_URL)"
	}
	return fmt.Sprintf("the webhook is usable and keeps up to %d deliveries", webhooks.Retention(wh))
}

// finalize purges a deleted webhook's deliveries and lets it go.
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
