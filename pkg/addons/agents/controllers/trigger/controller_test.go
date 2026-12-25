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

package trigger

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
)

var at = time.Unix(1_800_000_000, 0).UTC()

func request(name string) mcreconcile.Request {
	return mcreconcile.Request{ClusterName: multicluster.ClusterName(fakes.Cluster), Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}}
}

// settle records and settles one delivery with the routes given.
func settle(t *testing.T, s store.Store, id string, received time.Time, routes ...store.WebhookRoute) {
	t.Helper()
	ctx := context.Background()
	if err := s.RecordWebhookDelivery(ctx, fakes.Cluster, store.WebhookDelivery{ID: id, WebhookName: "github", WebhookUID: "wh-uid", ReceivedAt: received}); err != nil {
		t.Fatal(err)
	}
	if err := s.SettleWebhookDelivery(ctx, fakes.Cluster, store.WebhookDelivery{ID: id, WebhookUID: "wh-uid",
		Outcome: store.WebhookDeliveryRollup(routes), Routes: routes}, 100); err != nil {
		t.Fatal(err)
	}
}

// TestStatusFromTheRecord: the trigger's last delivery and last fire are
// read from the webhook's record; a later delivery that did not fire moves
// the one and keeps the other.
func TestStatusFromTheRecord(t *testing.T) {
	ctx := context.Background()
	c := fakes.Client(
		&agentsv1alpha1.Webhook{ObjectMeta: metav1.ObjectMeta{Name: "github", UID: "wh-uid"}},
		&agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper"}},
		&agentsv1alpha1.Trigger{ObjectMeta: metav1.ObjectMeta{Name: "reviews"},
			Spec: agentsv1alpha1.TriggerSpec{AgentRef: "helper", WebhookRef: "github", Task: "review it"}},
		&agentsv1alpha1.Trigger{ObjectMeta: metav1.ObjectMeta{Name: "elsewhere"},
			Spec: agentsv1alpha1.TriggerSpec{AgentRef: "helper", WebhookRef: "gitlab", Task: "x"}},
	)
	s := memory.New()
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s}
	status := func() agentsv1alpha1.TriggerStatus {
		if _, err := r.Reconcile(ctx, request("reviews")); err != nil {
			t.Fatal(err)
		}
		var trig agentsv1alpha1.Trigger
		_ = c.Get(ctx, types.NamespacedName{Name: "reviews"}, &trig)
		return trig.Status
	}

	settle(t, s, "d1", at, store.WebhookRoute{Trigger: "reviews", Outcome: agentsv1alpha1.TriggerDeliveryFired, RunName: "run-1"})
	st := status()
	if st.LastRunName != "run-1" || st.LastFired == nil || st.LastDelivery == nil || st.LastDelivery.DeliveryID != "d1" || st.LastDelivery.Outcome != agentsv1alpha1.TriggerDeliveryFired {
		t.Fatalf("after a fire: %+v", st)
	}

	settle(t, s, "d2", at.Add(2*time.Minute), store.WebhookRoute{Trigger: "reviews", Outcome: agentsv1alpha1.TriggerDeliveryFiltered, Reason: "no match"})
	st = status()
	if st.LastRunName != "run-1" || st.LastDelivery.DeliveryID != "d2" || st.LastDelivery.Reason != "no match" || !st.LastReceived.Time.Equal(at.Add(2*time.Minute)) {
		t.Fatalf("after a filtered one: %+v", st)
	}

	// The same outcome again within a minute is coalesced.
	settle(t, s, "d3", at.Add(2*time.Minute+10*time.Second), store.WebhookRoute{Trigger: "reviews", Outcome: agentsv1alpha1.TriggerDeliveryFiltered, Reason: "no match"})
	if st = status(); st.LastDelivery.DeliveryID != "d2" {
		t.Errorf("a burst moved lastDelivery to %s", st.LastDelivery.DeliveryID)
	}
}

// TestSettledWakesTheWebhooksTriggers maps a settled delivery to the
// Triggers routing from its webhook.
func TestSettledWakesTheWebhooksTriggers(t *testing.T) {
	c := fakes.Client(
		&agentsv1alpha1.Trigger{ObjectMeta: metav1.ObjectMeta{Name: "reviews"}, Spec: agentsv1alpha1.TriggerSpec{WebhookRef: "github"}},
		&agentsv1alpha1.Trigger{ObjectMeta: metav1.ObjectMeta{Name: "other"}, Spec: agentsv1alpha1.TriggerSpec{WebhookRef: "gitlab"}},
	)
	r := &Reconciler{Manager: fakes.Manager{C: c}}
	got := r.settled(context.Background(), store.WebhookDeliveryNotice{Cluster: fakes.Cluster, WebhookName: "github"})
	if len(got) != 1 || got[0] != request("reviews") {
		t.Errorf("settled = %v", got)
	}
	if got := r.settled(context.Background(), store.WebhookDeliveryNotice{Cluster: fakes.Cluster, WebhookName: "github", Pending: true}); len(got) != 0 {
		t.Errorf("a pending delivery woke %v", got)
	}
}

func TestTriggerRejectsConflictingSessionSettings(t *testing.T) {
	c := fakes.Client(
		&agentsv1alpha1.Webhook{ObjectMeta: metav1.ObjectMeta{Name: "github", UID: "wh-uid"}},
		&agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper"}},
		&agentsv1alpha1.Trigger{
			ObjectMeta: metav1.ObjectMeta{Name: "bad-session", Generation: 1},
			Spec: agentsv1alpha1.TriggerSpec{
				AgentRef:   "helper",
				WebhookRef: "github",
				Task:       "review PR",
				Session:    &agentsv1alpha1.RunSessionSettings{Folder: "Reviews", Project: "app-1"},
			},
		},
	)
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: memory.New()}
	if _, err := r.Reconcile(context.Background(), request("bad-session")); err != nil {
		t.Fatal(err)
	}
	var got agentsv1alpha1.Trigger
	_ = c.Get(context.Background(), types.NamespacedName{Name: "bad-session"}, &got)
	if len(got.Status.Conditions) == 0 || got.Status.Conditions[0].Reason != agentsv1alpha1.ReasonInvalidSpec {
		t.Errorf("conditions = %+v, want InvalidSpec", got.Status.Conditions)
	}
}

func TestTriggerRejectsEdgeWorkspaceOnNonHarnessAgent(t *testing.T) {
	c := fakes.Client(
		&agentsv1alpha1.Webhook{ObjectMeta: metav1.ObjectMeta{Name: "github", UID: "wh-uid"}},
		&agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper"}},
		&agentsv1alpha1.Trigger{
			ObjectMeta: metav1.ObjectMeta{Name: "ew-non-harness", Generation: 1},
			Spec: agentsv1alpha1.TriggerSpec{
				AgentRef:   "helper",
				WebhookRef: "github",
				Task:       "review PR",
				Session: &agentsv1alpha1.RunSessionSettings{
					EdgeWorkspace: &agentsv1alpha1.RunEdgeWorkspaceSettings{PrimaryFolderID: "railgrid"},
				},
			},
		},
	)
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: memory.New()}
	if _, err := r.Reconcile(context.Background(), request("ew-non-harness")); err != nil {
		t.Fatal(err)
	}
	var got agentsv1alpha1.Trigger
	_ = c.Get(context.Background(), types.NamespacedName{Name: "ew-non-harness"}, &got)
	if len(got.Status.Conditions) == 0 || got.Status.Conditions[0].Reason != agentsv1alpha1.ReasonInvalidSpec {
		t.Errorf("conditions = %+v, want InvalidSpec", got.Status.Conditions)
	}
}
