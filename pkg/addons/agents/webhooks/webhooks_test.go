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

package webhooks

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
)

// failingCreates is c refusing every create as kcp would when it answers
// badly: a failure that may clear.
func failingCreates(c client.WithWatch) client.Client {
	return interceptor.NewClient(c, interceptor.Funcs{
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
			return apierrors.NewServiceUnavailable("kcp is busy")
		},
	})
}

func fixture() (client.WithWatch, *agentsv1alpha1.Webhook) {
	wh := &agentsv1alpha1.Webhook{
		ObjectMeta: metav1.ObjectMeta{Name: "github", UID: "wh-uid"},
		Spec:       agentsv1alpha1.WebhookSpec{Source: agentsv1alpha1.WebhookSourceGitHub},
		Status:     agentsv1alpha1.WebhookStatus{Routes: []agentsv1alpha1.WebhookRoute{{Name: "releases"}, {Name: "reviews"}}},
	}
	trigger := func(name, event string) *agentsv1alpha1.Trigger {
		return &agentsv1alpha1.Trigger{
			ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)},
			Spec: agentsv1alpha1.TriggerSpec{AgentRef: "helper", WebhookRef: "github", Task: "look at " + name,
				Filter: map[string]string{"eventType": event}},
		}
	}
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"}}
	return fakes.Client(wh, agent, trigger("reviews", "pull_request"), trigger("releases", "release")), wh
}

func delivery(event, sender string) Delivery {
	h := http.Header{}
	h.Set("X-GitHub-Event", event)
	h.Set("X-Hub-Signature-256", "sha256=secret")
	h.Set("Content-Type", "application/json")
	return Delivery{Headers: h, Body: []byte(`{"action":"opened","repository":{"full_name":"railgrid/railgrid"}}`), SenderID: sender}
}

var at = time.Unix(1_800_000_000, 0).UTC()

// record records d to wh, as the listener does, and returns it pending.
func record(t *testing.T, s store.Store, wh *agentsv1alpha1.Webhook, d Delivery) store.WebhookDelivery {
	t.Helper()
	rec, err := Record(context.Background(), s, fakes.Cluster, wh, d, at)
	if err != nil || !rec.Pending || rec.Outcome != store.OutcomePending {
		t.Fatalf("Record = %+v, %v", rec, err)
	}
	return rec
}

func runsIn(t *testing.T, c client.Client) []agentsv1alpha1.Run {
	t.Helper()
	var list agentsv1alpha1.RunList
	if err := c.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	return list.Items
}

func TestSettleFansOutOnceAndRecordsTheRoutes(t *testing.T) {
	ctx := context.Background()
	c, wh := fixture()
	s := memory.New()
	r := &Router{Client: c, Store: s, Cluster: fakes.Cluster, Now: func() time.Time { return at }}

	rec := record(t, s, wh, delivery("pull_request", "d-1"))
	if got := runsIn(t, c); len(got) != 0 {
		t.Fatalf("recording started %d runs; the fan-out is the reconciler's", len(got))
	}
	settled, err := r.Settle(ctx, wh, rec)
	if err != nil || settled.Pending || settled.Outcome != agentsv1alpha1.TriggerDeliveryFired {
		t.Fatalf("Settle = %+v, %v", settled, err)
	}
	byTrigger := map[string]store.WebhookRoute{}
	for _, route := range settled.Routes {
		byTrigger[route.Trigger] = route
	}
	if byTrigger["releases"].Outcome != agentsv1alpha1.TriggerDeliveryFiltered || byTrigger["reviews"].RunName == "" {
		t.Fatalf("routes = %+v", settled.Routes)
	}
	run := &agentsv1alpha1.Run{}
	if err := c.Get(ctx, client.ObjectKey{Name: byTrigger["reviews"].RunName}, run); err != nil {
		t.Fatal(err)
	}
	input, _, _ := s.GetRunInput(ctx, fakes.Cluster, run.Name)
	if !strings.HasPrefix(input, "look at reviews") || !strings.Contains(input, "UNTRUSTED PAYLOAD") || !strings.Contains(input, "railgrid/railgrid") {
		t.Errorf("the run's input does not quarantine the payload after the task:\n%s", input)
	}
	stored, ok, _ := s.GetWebhookDelivery(ctx, fakes.Cluster, "wh-uid", rec.ID)
	if !ok || stored.Pending || stored.EventType != "pull_request" || stored.Headers["X-Hub-Signature-256"] != "[redacted]" || len(stored.Routes) != 2 {
		t.Errorf("stored = %+v", stored)
	}

	// The fan-out repeated (a crash before the settle was written) finds the
	// Run it created.
	if again, err := r.Settle(ctx, wh, rec); err != nil || again.Routes[1].RunName != run.Name {
		t.Fatalf("a repeated fan-out = %+v, %v", again.Routes, err)
	}
	// The sender delivering the same event again finds it too.
	redelivered, err := r.Settle(ctx, wh, record(t, s, wh, delivery("pull_request", "d-1")))
	if err != nil || redelivered.Routes[1].RunName != run.Name {
		t.Errorf("a redelivery = %+v, %v; want run %s", redelivered.Routes, err, run.Name)
	}
	if got := runsIn(t, c); len(got) != 1 {
		t.Errorf("%d runs after a repeated fan-out and a redelivery, want 1", len(got))
	}

	// A sender with no id of its own gets one Run per delivery, each named
	// after the delivery's record.
	anon := record(t, s, wh, delivery("pull_request", ""))
	first, _ := r.Settle(ctx, wh, anon)
	second, _ := r.Settle(ctx, wh, anon)
	if first.Routes[1].RunName == "" || first.Routes[1].RunName != second.Routes[1].RunName {
		t.Errorf("an anonymous delivery fanned out twice: %s then %s", first.Routes[1].RunName, second.Routes[1].RunName)
	}

	// A replay is run again, through the one trigger it names.
	replay := delivery("pull_request", "d-1")
	replay.ReplayOf, replay.ReplayTrigger = rec.ID, "reviews"
	replayed, err := r.Settle(ctx, wh, record(t, s, wh, replay))
	if err != nil || len(replayed.Routes) != 1 || replayed.Routes[0].RunName == run.Name || replayed.Routes[0].RunName == "" {
		t.Errorf("a replay = %+v, %v; want one new run of reviews", replayed.Routes, err)
	}
	if got := runsIn(t, c); len(got) != 3 {
		t.Errorf("%d runs, want 3", len(got))
	}
}

func TestSettleKeepsAPendingDeliveryWhenARunCannotBeCreated(t *testing.T) {
	ctx := context.Background()
	c, wh := fixture()
	s := memory.New()
	now := at
	r := &Router{Client: failingCreates(c), Store: s, Cluster: fakes.Cluster, Now: func() time.Time { return now }}
	rec := record(t, s, wh, delivery("pull_request", "d-1"))
	if _, err := r.Settle(ctx, wh, rec); err == nil {
		t.Fatal("a run kcp would not create settled the delivery")
	}
	if stored, _, _ := s.GetWebhookDelivery(ctx, fakes.Cluster, "wh-uid", rec.ID); !stored.Pending {
		t.Errorf("stored = %+v; want it still pending, for the retry", stored)
	}
	now = at.Add(GiveUp)
	settled, err := r.Settle(ctx, wh, rec)
	if err != nil || settled.Outcome != agentsv1alpha1.TriggerDeliveryFailed {
		t.Errorf("past GiveUp = %+v, %v; want it settled failed", settled, err)
	}
}

func TestUnroutedSuspendedAndUnrecordedBodies(t *testing.T) {
	ctx := context.Background()
	c, wh := fixture()
	s := memory.New()
	r := &Router{Client: c, Store: s, Cluster: fakes.Cluster}
	bare := wh.DeepCopy()
	bare.Status.Routes = nil
	if res, _ := r.Settle(ctx, bare, record(t, s, bare, delivery("push", ""))); res.Outcome != store.Unrouted || res.Reason == "" {
		t.Errorf("no triggers: %+v", res)
	}
	trig := &agentsv1alpha1.Trigger{}
	_ = c.Get(ctx, client.ObjectKey{Name: "reviews"}, trig)
	trig.Spec.Suspend = true
	if err := c.Update(ctx, trig); err != nil {
		t.Fatal(err)
	}
	keepNone := false
	wh.Spec.RecordBodies = &keepNone
	res, _ := r.Settle(ctx, wh, record(t, s, wh, delivery("pull_request", "")))
	if len(res.Routes) != 2 || res.Routes[1].Outcome != agentsv1alpha1.TriggerDeliverySuspended {
		t.Errorf("suspended: %+v", res)
	}
	if stored, _, _ := s.GetWebhookDelivery(ctx, fakes.Cluster, "wh-uid", res.ID); stored.Body != "" {
		t.Errorf("a webhook that keeps no bodies kept %q", stored.Body)
	}
}

func TestAwaitReturnsTheSettledDelivery(t *testing.T) {
	ctx := context.Background()
	c, wh := fixture()
	s := memory.New()
	rec := record(t, s, wh, delivery("pull_request", "d-1"))
	if d, ok, err := Await(ctx, s, fakes.Cluster, "wh-uid", rec.ID, 10*time.Millisecond); err != nil || !ok || !d.Pending {
		t.Fatalf("Await before the fan-out = %+v, %v, %v; want it pending", d, ok, err)
	}
	go func() {
		time.Sleep(10 * time.Millisecond)
		_, _ = (&Router{Client: c, Store: s, Cluster: fakes.Cluster}).Settle(ctx, wh, rec)
	}()
	d, ok, err := Await(ctx, s, fakes.Cluster, "wh-uid", rec.ID, 5*time.Second)
	if err != nil || !ok || d.Pending || ResultOf(d).Outcome != agentsv1alpha1.TriggerDeliveryFired {
		t.Errorf("Await = %+v, %v, %v; want it settled", d, ok, err)
	}
}

func TestTriggerForwardsSessionSettingsToRun(t *testing.T) {
	ctx := context.Background()
	c, wh := fixture()
	trig := &agentsv1alpha1.Trigger{}
	if err := c.Get(ctx, client.ObjectKey{Name: "reviews"}, trig); err != nil {
		t.Fatal(err)
	}
	trig.Spec.Session = &agentsv1alpha1.RunSessionSettings{Title: "PR Review", Folder: "GitHub Reviews"}
	if err := c.Update(ctx, trig); err != nil {
		t.Fatal(err)
	}
	s := memory.New()
	r := &Router{Client: c, Store: s, Cluster: fakes.Cluster, Now: func() time.Time { return at }}
	settled, err := r.Settle(ctx, wh, record(t, s, wh, delivery("pull_request", "d-session")))
	if err != nil || settled.Outcome != agentsv1alpha1.TriggerDeliveryFired {
		t.Fatalf("Settle = %+v, %v", settled, err)
	}
	var runName string
	for _, route := range settled.Routes {
		if route.Trigger == "reviews" {
			runName = route.RunName
		}
	}
	run := &agentsv1alpha1.Run{}
	if err := c.Get(ctx, client.ObjectKey{Name: runName}, run); err != nil {
		t.Fatal(err)
	}
	if run.Spec.Session == nil || run.Spec.Session.Title != "PR Review" || run.Spec.Session.Folder != "GitHub Reviews" {
		t.Errorf("trigger run.Spec.Session = %+v", run.Spec.Session)
	}
}
