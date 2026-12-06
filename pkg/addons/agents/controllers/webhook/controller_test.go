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

package webhook

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/agents/webhooks"
)

var now = time.Unix(1_800_000_000, 0).UTC()

func request(name string) mcreconcile.Request {
	return mcreconcile.Request{ClusterName: multicluster.ClusterName(fakes.Cluster), Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}}
}

func objects() []client.Object {
	return []client.Object{
		&agentsv1alpha1.Webhook{ObjectMeta: metav1.ObjectMeta{Name: "github", UID: "wh-uid", Finalizers: []string{agentsv1alpha1.WebhookDeliveriesFinalizer}}},
		&agentsv1alpha1.Trigger{ObjectMeta: metav1.ObjectMeta{Name: "reviews", UID: "t-uid"},
			Spec: agentsv1alpha1.TriggerSpec{AgentRef: "helper", WebhookRef: "github", Task: "review it"}},
		&agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "a-uid"}},
	}
}

func deliver(t *testing.T, s store.Store, c client.Client, sender string) store.WebhookDelivery {
	t.Helper()
	var wh agentsv1alpha1.Webhook
	if err := c.Get(context.Background(), types.NamespacedName{Name: "github"}, &wh); err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set("X-GitHub-Event", "pull_request")
	d, err := webhooks.Record(context.Background(), s, fakes.Cluster, &wh, webhooks.Delivery{Headers: h, Body: []byte(`{"action":"opened"}`), SenderID: sender}, now)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func runCount(t *testing.T, c client.Client) int {
	t.Helper()
	var list agentsv1alpha1.RunList
	if err := c.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	return len(list.Items)
}

// TestFanOut: a recorded delivery is fanned out to a Run of each trigger it
// fires, settled with its routes, summarised on the Webhook, and a second
// reconcile does nothing again.
func TestFanOut(t *testing.T) {
	ctx := context.Background()
	c := fakes.Client(objects()...)
	s := memory.New()
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Now: func() time.Time { return now }}
	d := deliver(t, s, c, "gh-1")

	if _, err := r.Reconcile(ctx, request("github")); err != nil {
		t.Fatal(err)
	}
	if n := runCount(t, c); n != 1 {
		t.Fatalf("%d runs, want 1", n)
	}
	stored, ok, _ := s.GetWebhookDelivery(ctx, fakes.Cluster, "wh-uid", d.ID)
	if !ok || stored.Pending || stored.Outcome != agentsv1alpha1.TriggerDeliveryFired || len(stored.Routes) != 1 || stored.Routes[0].RunName == "" {
		t.Fatalf("stored = %+v", stored)
	}
	var wh agentsv1alpha1.Webhook
	_ = c.Get(ctx, types.NamespacedName{Name: "github"}, &wh)
	if last := wh.Status.LastDelivery; last == nil || last.DeliveryID != d.ID || last.Fired != 1 || last.Routed != 1 || wh.Status.LastReceived == nil {
		t.Errorf("lastDelivery = %+v", wh.Status.LastDelivery)
	}
	if len(wh.Status.Routes) != 1 || wh.Status.Routes[0].Name != "reviews" {
		t.Errorf("routes = %+v", wh.Status.Routes)
	}

	if _, err := r.Reconcile(ctx, request("github")); err != nil {
		t.Fatal(err)
	}
	// The sender sending the same event again starts nothing new.
	deliver(t, s, c, "gh-1")
	if _, err := r.Reconcile(ctx, request("github")); err != nil {
		t.Fatal(err)
	}
	if n := runCount(t, c); n != 1 {
		t.Errorf("%d runs after a second reconcile and a redelivery, want 1", n)
	}
}

// TestDeletedWebhookFansOutNothing: a webhook being deleted purges what is
// pending instead of fanning it out.
func TestDeletedWebhookFansOutNothing(t *testing.T) {
	ctx := context.Background()
	c := fakes.Client(objects()...)
	s := memory.New()
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Now: func() time.Time { return now }}
	deliver(t, s, c, "gh-1")
	var wh agentsv1alpha1.Webhook
	_ = c.Get(ctx, types.NamespacedName{Name: "github"}, &wh)
	if err := c.Delete(ctx, &wh); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, request("github")); err != nil {
		t.Fatal(err)
	}
	if n := runCount(t, c); n != 0 {
		t.Errorf("%d runs from a deleted webhook", n)
	}
	if pending, _ := s.PendingWebhookDeliveries(ctx, fakes.Cluster, "wh-uid", 0); len(pending) != 0 {
		t.Errorf("%d deliveries left pending", len(pending))
	}
	if err := c.Get(ctx, types.NamespacedName{Name: "github"}, &wh); err == nil {
		t.Errorf("the webhook is still there with finalizers %v", wh.Finalizers)
	}
}

// TestRecordedWakesTheWebhook: a recorded delivery wakes its webhook; its
// settling does not.
func TestRecordedWakesTheWebhook(t *testing.T) {
	if got := recorded(context.Background(), store.WebhookDeliveryNotice{Cluster: fakes.Cluster, WebhookName: "github", Pending: true}); len(got) != 1 || got[0] != request("github") {
		t.Errorf("recorded = %v", got)
	}
	if got := recorded(context.Background(), store.WebhookDeliveryNotice{Cluster: fakes.Cluster, WebhookName: "github"}); len(got) != 0 {
		t.Errorf("a settled delivery woke %v", got)
	}
}

// A delivery whose Run could not be created now stays pending and is tried
// again, without holding up the deliveries behind it; one whose Run of the
// name is being deleted is such a delivery, not a fired one.
func TestAFailingDeliveryDoesNotBlockTheNext(t *testing.T) {
	ctx := context.Background()
	failing := ""
	c := interceptor.NewClient(fakes.Client(objects()...), interceptor.Funcs{
		Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if run, ok := obj.(*agentsv1alpha1.Run); ok && failing == "" {
				failing = run.Name
			}
			if obj.GetName() == failing {
				return errors.New("kcp is away")
			}
			return cl.Create(ctx, obj, opts...)
		},
	})
	s := memory.New()
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Now: func() time.Time { return now }}
	first := deliver(t, s, c, "gh-1")
	second := deliver(t, s, c, "gh-2")
	if _, err := r.Reconcile(ctx, request("github")); err == nil {
		t.Fatal("a delivery that failed reconciled without an error to back off on")
	}
	if d, _, _ := s.GetWebhookDelivery(ctx, fakes.Cluster, "wh-uid", first.ID); !d.Pending {
		t.Errorf("the failed delivery was settled: %+v", d)
	}
	if d, _, _ := s.GetWebhookDelivery(ctx, fakes.Cluster, "wh-uid", second.ID); d.Pending || d.Outcome != agentsv1alpha1.TriggerDeliveryFired {
		t.Errorf("the delivery behind it = %+v", d)
	}
}

// A Run of the delivery's name that is being deleted fires nothing: the
// delivery stays pending.
func TestATerminatingRunIsNotAFire(t *testing.T) {
	ctx := context.Background()
	c := fakes.Client(objects()...)
	s := memory.New()
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Now: func() time.Time { return now }}
	d := deliver(t, s, c, "gh-1")
	var trig agentsv1alpha1.Trigger
	_ = c.Get(ctx, types.NamespacedName{Name: "reviews"}, &trig)
	name := runs.Name("helper", webhooks.RunKey(&trig, d))
	dying := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: name, Finalizers: []string{agentsv1alpha1.RunFinalizer}}, Spec: agentsv1alpha1.RunSpec{AgentRef: "helper"}}
	if err := c.Create(ctx, dying); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, dying); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, request("github")); err == nil {
		t.Fatal("a terminating run counted as fired")
	}
	if got, _, _ := s.GetWebhookDelivery(ctx, fakes.Cluster, "wh-uid", d.ID); !got.Pending {
		t.Errorf("delivery = %+v, want it pending", got)
	}
}
