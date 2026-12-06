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

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/agents/webhooks"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type fixture struct {
	server *Server
	client client.Client
	turns  *assistantmemory.Store
}

func newFixture(objects ...client.Object) fixture {
	c := fakes.Client(objects...)
	turns := assistantmemory.New()
	return fixture{
		server: New(Options{Clusters: fakes.Manager{C: c}, Store: memory.New(), Turns: turns}),
		client: c, turns: turns,
	}
}

// call serves one verb as kcp would forward it, after the framework decided
// alice may.
func (f fixture) call(t *testing.T, method, resource, name, verb, tail, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "/", strings.NewReader(body))
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
		Resource: resource, Name: name, Verb: verb, Tail: tail,
	})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})
	w := httptest.NewRecorder()
	f.server.ServeHTTP(w, r.WithContext(ctx))
	return w
}

func agent() *agentsv1alpha1.Agent {
	return &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"}}
}

func TestRunStartsARunOnceForAKey(t *testing.T) {
	f := newFixture(agent())
	w := f.call(t, http.MethodPost, "agents", "helper", "run", "", `{"task":"tidy up","idempotencyKey":"k1"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("run: %d %s", w.Code, w.Body)
	}
	var first runResponse
	_ = json.Unmarshal(w.Body.Bytes(), &first)
	run := &agentsv1alpha1.Run{}
	if err := f.client.Get(context.Background(), client.ObjectKey{Name: first.RunID}, run); err != nil {
		t.Fatal(err)
	}
	if run.Spec.Trigger != agentsv1alpha1.RunTriggerAPI || run.Spec.InputPreview != "tidy up" || run.Spec.Delivery.SourceName != "alice" {
		t.Errorf("run spec = %+v", run.Spec)
	}
	w = f.call(t, http.MethodPost, "agents", "helper", "run", "", `{"task":"tidy up","idempotencyKey":"k1"}`)
	var second runResponse
	_ = json.Unmarshal(w.Body.Bytes(), &second)
	if w.Code != http.StatusOK || !second.Reused || second.RunID != first.RunID {
		t.Errorf("a retry: %d %+v", w.Code, second)
	}
	for _, bad := range []string{`{}`, `{"task":"x","unknown":1}`, `{"task":"x","model":"sonnet"}`} {
		if w := f.call(t, http.MethodPost, "agents", "helper", "run", "", bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, w.Code)
		}
	}
	if w := f.call(t, http.MethodGet, "agents", "helper", "run", "", ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET run: %d", w.Code)
	}
	if w := f.call(t, http.MethodPost, "agents", "nobody", "run", "", `{"task":"x"}`); w.Code != http.StatusNotFound {
		t.Errorf("run of a missing agent: %d", w.Code)
	}
	if w := f.call(t, http.MethodPost, "agents", "helper", "nope", "", ``); w.Code != http.StatusNotFound {
		t.Errorf("an unserved verb: %d", w.Code)
	}
}

func TestInboxListsTheAgentsPendingRequests(t *testing.T) {
	f := newFixture(agent())
	ctx := context.Background()
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}
	session, err := f.turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := f.turns.CreateTurn(ctx, assistant.Turn{Cluster: fakes.Cluster, SessionID: session.ID, Actor: "schedule/daily",
		ClientRequestID: engine.RunRequestID("helper-1"), Status: assistant.TurnWaiting})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.turns.CreateRequest(ctx, assistant.Request{Scope: scope, SessionID: session.ID, TurnID: turn.ID,
		Kind: assistant.RequestApproval, Prompt: "merge PR #42?", State: assistant.RequestPending}); err != nil {
		t.Fatal(err)
	}
	w := f.call(t, http.MethodGet, "agents", "helper", "inbox", "", "")
	var out struct {
		Items []inboxItem `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
		t.Fatalf("inbox: %d %s", w.Code, w.Body)
	}
	if len(out.Items) != 1 || out.Items[0].RunID != "helper-1" || out.Items[0].Kind != "approval" || out.Items[0].Prompt != "merge PR #42?" {
		t.Errorf("inbox = %+v", out.Items)
	}
}

// Cancelling a run writes the intent only: the Run reconciler stops it and
// ends it. The verb writes no status.
func TestCancelARunWritesTheIntent(t *testing.T) {
	run := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: "r1"}, Spec: agentsv1alpha1.RunSpec{AgentRef: "helper", Trigger: "api"}}
	f := newFixture(agent(), run)
	w := f.call(t, http.MethodPost, "runs", "r1", "cancel", "", "")
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"cancelRequested":true`) {
		t.Fatalf("cancel: %d %s", w.Code, w.Body)
	}
	got := &agentsv1alpha1.Run{}
	_ = f.client.Get(context.Background(), client.ObjectKey{Name: "r1"}, got)
	if why, ok := got.Annotations[agentsv1alpha1.RunCancelAnnotation]; !ok || !strings.HasPrefix(why, "by ") || got.Status.Phase != "" {
		t.Errorf("annotations %v, phase %q; want the intent and no status", got.Annotations, got.Status.Phase)
	}
	// A run that ended is answered as it is.
	got.Status.Phase = agentsv1alpha1.RunPhaseSucceeded
	if err := f.client.Status().Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	if w := f.call(t, http.MethodPost, "runs", "r1", "cancel", "", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Succeeded") {
		t.Errorf("cancel of an ended run: %d %s", w.Code, w.Body)
	}
}

func TestEnableAndEvaluate(t *testing.T) {
	trig := &agentsv1alpha1.Trigger{ObjectMeta: metav1.ObjectMeta{Name: "reviews"},
		Spec: agentsv1alpha1.TriggerSpec{AgentRef: "helper", WebhookRef: "github", Task: "x", Filter: map[string]string{"eventType": "pull_request"}}}
	f := newFixture(agent(), trig)
	if w := f.call(t, http.MethodPost, "triggers", "reviews", "enable", "", `{"enabled":false}`); w.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", w.Code, w.Body)
	}
	got := &agentsv1alpha1.Trigger{}
	_ = f.client.Get(context.Background(), client.ObjectKey{Name: "reviews"}, got)
	if !got.Spec.Suspend {
		t.Error("enabled:false did not pause the trigger")
	}
	w := f.call(t, http.MethodPost, "triggers", "reviews", "evaluate", "",
		`{"request":{"headers":{"X-GitHub-Event":"push"},"body":"{}"}}`)
	var verdict evaluateResponse
	_ = json.Unmarshal(w.Body.Bytes(), &verdict)
	if w.Code != http.StatusOK || verdict.Matched || verdict.Extracted.EventType != "push" {
		t.Errorf("evaluate: %d %+v", w.Code, verdict)
	}
}

func TestWebhookRunAndDeliveries(t *testing.T) {
	wh := &agentsv1alpha1.Webhook{ObjectMeta: metav1.ObjectMeta{Name: "github", UID: "wh-uid"},
		Spec:   agentsv1alpha1.WebhookSpec{Source: "github"},
		Status: agentsv1alpha1.WebhookStatus{Routes: []agentsv1alpha1.WebhookRoute{{Name: "reviews"}}}}
	trig := &agentsv1alpha1.Trigger{ObjectMeta: metav1.ObjectMeta{Name: "reviews"},
		Spec: agentsv1alpha1.TriggerSpec{AgentRef: "helper", WebhookRef: "github", Task: "review it"}}
	f := newFixture(agent(), wh, trig)
	// The verb records the delivery and waits for the Webhook reconciler to
	// fan it out: stood in for here by the Router, on the store's notice.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	notices, stop, _ := f.server.opts.Store.WatchWebhookDeliveries(ctx)
	defer stop()
	go func() {
		for n := range notices {
			pending, _ := f.server.opts.Store.PendingWebhookDeliveries(ctx, n.Cluster, n.WebhookUID, 0)
			for _, d := range pending {
				_, _ = (&webhooks.Router{Client: f.client, Store: f.server.opts.Store, Cluster: fakes.Cluster}).Settle(ctx, wh, d)
			}
		}
	}()
	w := f.call(t, http.MethodPost, "webhooks", "github", "run", "", `{"headers":{"X-GitHub-Event":"pull_request"},"body":{"action":"opened"}}`)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"status":"fired"`) || !strings.Contains(w.Body.String(), `"runName"`) {
		t.Fatalf("webhooks/run: %d %s", w.Code, w.Body)
	}
	w = f.call(t, http.MethodGet, "webhooks", "github", "deliveries", "", "")
	var list struct {
		Items []struct {
			ID      string `json:"id"`
			Outcome string `json:"outcome"`
		} `json:"items"`
		Retention int `json:"retention"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Items) != 1 || list.Items[0].Outcome != "fired" || list.Retention != 200 {
		t.Fatalf("deliveries: %d %s", w.Code, w.Body)
	}
	if w := f.call(t, http.MethodGet, "webhooks", "github", "deliveries", list.Items[0].ID, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "opened") {
		t.Errorf("one delivery: %d %s", w.Code, w.Body)
	}
	if w := f.call(t, http.MethodPost, "webhooks", "github", "run", "deliveries", `{}`); w.Code != http.StatusNotFound {
		t.Errorf("a tail on a verb that takes none: %d", w.Code)
	}
}
