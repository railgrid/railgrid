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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
)

func fixture() (client.Client, *agentsv1alpha1.Webhook) {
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

func TestDeliverRoutesRecordsAndStamps(t *testing.T) {
	ctx := context.Background()
	c, wh := fixture()
	s := memory.New()
	r := &Router{Client: c, Store: s, Cluster: fakes.Cluster, Now: func() time.Time { return time.Unix(1_800_000_000, 0) }}
	triggers, err := r.Routed(ctx, wh)
	if err != nil || len(triggers) != 2 {
		t.Fatalf("Routed = %d, %v", len(triggers), err)
	}

	res := r.Deliver(ctx, wh, triggers, delivery("pull_request", "d-1"))
	if res.Outcome != agentsv1alpha1.TriggerDeliveryFired || StatusCode(res) != http.StatusAccepted || res.ID == "" {
		t.Fatalf("result = %+v", res)
	}
	byTrigger := map[string]store.WebhookRoute{}
	for _, route := range res.Routes {
		byTrigger[route.Trigger] = route
	}
	if byTrigger["releases"].Outcome != agentsv1alpha1.TriggerDeliveryFiltered || byTrigger["reviews"].RunName == "" {
		t.Fatalf("routes = %+v", res.Routes)
	}

	run := &agentsv1alpha1.Run{}
	if err := c.Get(ctx, client.ObjectKey{Name: byTrigger["reviews"].RunName}, run); err != nil {
		t.Fatal(err)
	}
	input, _, _ := s.GetRunInput(ctx, fakes.Cluster, run.Name)
	if !strings.HasPrefix(input, "look at reviews") || !strings.Contains(input, "UNTRUSTED PAYLOAD") || !strings.Contains(input, "railgrid/railgrid") {
		t.Errorf("the run's input does not quarantine the payload after the task:\n%s", input)
	}

	recorded, ok, _ := s.GetWebhookDelivery(ctx, fakes.Cluster, "wh-uid", res.ID)
	if !ok || recorded.EventType != "pull_request" || recorded.Headers["X-Hub-Signature-256"] != "[redacted]" || len(recorded.Routes) != 2 {
		t.Errorf("recorded = %+v", recorded)
	}

	got := &agentsv1alpha1.Webhook{}
	_ = c.Get(ctx, client.ObjectKey{Name: "github"}, got)
	if got.Status.LastDelivery == nil || got.Status.LastDelivery.Fired != 1 || got.Status.LastDelivery.Routed != 2 {
		t.Errorf("webhook lastDelivery = %+v", got.Status.LastDelivery)
	}
	trig := &agentsv1alpha1.Trigger{}
	_ = c.Get(ctx, client.ObjectKey{Name: "reviews"}, trig)
	if trig.Status.LastRunName != run.Name || trig.Status.LastFired == nil {
		t.Errorf("trigger status = %+v", trig.Status)
	}

	// The sender delivering the same event again finds the same run.
	again := r.Deliver(ctx, wh, triggers, delivery("pull_request", "d-1"))
	for _, route := range again.Routes {
		if route.Trigger == "reviews" && route.RunName != run.Name {
			t.Errorf("a redelivery started run %s, the first was %s", route.RunName, run.Name)
		}
	}
	var list agentsv1alpha1.RunList
	_ = c.List(ctx, &list)
	if len(list.Items) != 1 {
		t.Errorf("%d runs after a redelivery, want 1", len(list.Items))
	}

	// A replay is run again.
	replay := delivery("pull_request", "d-1")
	replay.ReplayOf = res.ID
	r.Deliver(ctx, wh, triggers, replay)
	_ = c.List(ctx, &list)
	if len(list.Items) != 2 {
		t.Errorf("%d runs after a replay, want 2", len(list.Items))
	}
}

func TestUnroutedAndSuspended(t *testing.T) {
	ctx := context.Background()
	c, wh := fixture()
	r := &Router{Client: c, Store: memory.New(), Cluster: fakes.Cluster}
	if res := r.Deliver(ctx, wh, nil, delivery("push", "")); res.Outcome != store.Unrouted || res.Reason == "" {
		t.Errorf("no triggers: %+v", res)
	}
	trig := &agentsv1alpha1.Trigger{ObjectMeta: metav1.ObjectMeta{Name: "reviews"},
		Spec: agentsv1alpha1.TriggerSpec{AgentRef: "helper", WebhookRef: "github", Task: "x", Suspend: true}}
	if res := r.Deliver(ctx, wh, []*agentsv1alpha1.Trigger{trig}, delivery("push", "")); res.Routes[0].Outcome != agentsv1alpha1.TriggerDeliverySuspended {
		t.Errorf("suspended: %+v", res)
	}
}
