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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/webhooks"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	sdkagents "github.com/railgrid/railgrid/pkg/addons/sdk/agents"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

func parseAgentsVerbPath(p string) (virtualworkspace.Request, bool) {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	if len(parts) < 6 || parts[0] != "apis" {
		return virtualworkspace.Request{}, false
	}
	return virtualworkspace.Request{
		Cluster:  fakes.Cluster,
		Group:    parts[1],
		Version:  parts[2],
		Resource: parts[3],
		Name:     parts[4],
		Verb:     parts[5],
		Tail:     strings.Join(parts[6:], "/"),
	}, true
}

func TestSDKAgentsWireContract(t *testing.T) {
	wh := &agentsv1alpha1.Webhook{
		ObjectMeta: metav1.ObjectMeta{Name: "github", UID: "wh-uid"},
		Spec:       agentsv1alpha1.WebhookSpec{Source: "github"},
		Status:     agentsv1alpha1.WebhookStatus{Routes: []agentsv1alpha1.WebhookRoute{{Name: "reviews"}}},
	}
	trig := &agentsv1alpha1.Trigger{
		ObjectMeta: metav1.ObjectMeta{Name: "reviews", UID: "trig-uid"},
		Spec:       agentsv1alpha1.TriggerSpec{AgentRef: "helper", WebhookRef: "github", Task: "review it"},
	}
	f := newFixture(agent(), wh, trig)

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

	// Trigger one delivery via webhook/run so deliveries list is non-empty.
	if w := f.call(t, http.MethodPost, "webhooks", "github", "run", "", `{"headers":{"X-GitHub-Event":"pull_request"},"body":{"action":"opened"}}`); w.Code != http.StatusAccepted {
		t.Fatalf("webhooks/run: %d %s", w.Code, w.Body)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rctx := genericapirequest.WithUser(r.Context(), &user.DefaultInfo{Name: "alice"})
		if route, ok := parseAgentsVerbPath(r.URL.Path); ok {
			rctx = virtualworkspace.WithRequest(rctx, route)
		}
		f.server.ServeHTTP(w, r.WithContext(rctx))
	}))
	t.Cleanup(srv.Close)

	agentObj := agent()
	agentMap, err := runtime.DefaultUnstructuredConverter.ToUnstructured(agentObj)
	if err != nil {
		t.Fatal(err)
	}
	agentUnstr := &unstructured.Unstructured{Object: agentMap}
	agentUnstr.SetGroupVersionKind(agentsv1alpha1.SchemeGroupVersion.WithKind("Agent"))
	whMap, err := runtime.DefaultUnstructuredConverter.ToUnstructured(wh)
	if err != nil {
		t.Fatal(err)
	}
	whUnstr := &unstructured.Unstructured{Object: whMap}
	whUnstr.SetGroupVersionKind(agentsv1alpha1.SchemeGroupVersion.WithKind("Webhook"))
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), agentUnstr, whUnstr)

	client, err := sdkagents.NewWithDynamic(&rest.Config{Host: srv.URL}, dyn)
	if err != nil {
		t.Fatalf("NewWithDynamic failed: %v", err)
	}

	gotAgent, err := client.GetAgent(ctx, "helper")
	if err != nil || gotAgent.Name != "helper" || gotAgent.UID != string(agentObj.UID) {
		t.Fatalf("GetAgent = %+v, err=%v", gotAgent, err)
	}
	gotWH, err := client.GetWebhook(ctx, "github")
	if err != nil || gotWH.Name != "github" || gotWH.Source != "github" {
		t.Fatalf("GetWebhook = %+v, err=%v", gotWH, err)
	}

	// StartRun.
	started, err := client.StartRun(ctx, "helper", sdkagents.StartRunRequest{
		Task:           "run contract check",
		IdempotencyKey: "contract-key-1",
	})
	if err != nil {
		t.Fatalf("StartRun failed: %v", err)
	}
	if started.RunID == "" || started.SessionID == "" {
		t.Fatalf("StartRun returned empty IDs: %+v", started)
	}

	// Seed a turn, item, and event on the run's session and link it on
	// Run.Status.Turn so GetTrace exercises TraceTurn, TraceItem, and TraceEvent decoding.
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}
	_, _ = f.turns.CreateSession(ctx, assistant.Session{ID: started.SessionID, Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	turn, _, err := f.turns.CreateTurn(ctx, assistant.Turn{
		Cluster:         fakes.Cluster,
		SessionID:       started.SessionID,
		Actor:           "alice",
		ClientRequestID: engine.RunRequestID(started.RunID),
		Status:          assistant.TurnRunning,
	})
	if err != nil {
		t.Fatalf("CreateTurn: %v", err)
	}
	if _, err := f.turns.AppendItem(ctx, assistant.Item{
		Cluster:   fakes.Cluster,
		SessionID: started.SessionID,
		ID:        "item-1",
		TurnID:    turn.ID,
		Type:      assistant.ItemAgentMessage,
		Status:    assistant.ItemCompleted,
		Content:   "contract answer",
	}); err != nil {
		t.Fatalf("AppendItem: %v", err)
	}
	if _, err := f.turns.AppendEvent(ctx, assistant.Event{
		Cluster:   fakes.Cluster,
		SessionID: started.SessionID,
		TurnID:    turn.ID,
		ItemID:    "item-1",
		Type:      assistant.EventTurnCompleted,
		Data:      json.RawMessage(`{"ok":true}`),
	}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	var runObj agentsv1alpha1.Run
	if err := f.client.Get(ctx, types.NamespacedName{Name: started.RunID}, &runObj); err != nil {
		t.Fatalf("get Run: %v", err)
	}
	runObj.Status.Turn = &agentsv1alpha1.RunTurnRef{
		SessionID: started.SessionID,
		TurnID:    turn.ID,
	}
	if err := f.client.Status().Update(ctx, &runObj); err != nil {
		t.Fatalf("update Run status.turn: %v", err)
	}
	runMap, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&runObj)
	if err != nil {
		t.Fatal(err)
	}
	runUnstr := &unstructured.Unstructured{Object: runMap}
	runUnstr.SetGroupVersionKind(agentsv1alpha1.SchemeGroupVersion.WithKind("Run"))
	if _, err := dyn.Resource(sdkagents.Runs).Create(ctx, runUnstr, metav1.CreateOptions{}); err != nil {
		t.Fatalf("seed fake dynamic Run: %v", err)
	}
	gotRun, err := client.GetRun(ctx, started.RunID)
	if err != nil || gotRun.Name != started.RunID || gotRun.TurnID != turn.ID {
		t.Fatalf("GetRun = %+v, err=%v", gotRun, err)
	}

	// GetTrace.
	trace, err := client.GetTrace(ctx, started.RunID, sdkagents.TraceOptions{Limit: 10})
	if err != nil {
		t.Fatalf("GetTrace failed: %v", err)
	}
	if trace.RunID != started.RunID || trace.Turn == nil || trace.Turn.ID != turn.ID {
		t.Fatalf("GetTrace = %+v, want runID=%s turnID=%s", trace, started.RunID, turn.ID)
	}
	if len(trace.Items) != 1 || trace.Items[0].ID != "item-1" || trace.Items[0].Content != "contract answer" {
		t.Fatalf("GetTrace items = %+v, want item-1", trace.Items)
	}
	if len(trace.Events) != 1 || trace.Events[0].ItemID != "item-1" || trace.Events[0].Type != string(assistant.EventTurnCompleted) {
		t.Fatalf("GetTrace events = %+v, want %s", trace.Events, assistant.EventTurnCompleted)
	}

	// CancelRun.
	cancelled, err := client.CancelRun(ctx, started.RunID)
	if err != nil {
		t.Fatalf("CancelRun failed: %v", err)
	}
	if !cancelled.CancelRequested {
		t.Fatalf("CancelRun = %+v, want CancelRequested=true", cancelled)
	}

	// ListWebhookDeliveries.
	deliv, err := client.ListWebhookDeliveries(ctx, "github", sdkagents.DeliveriesOptions{Outcome: "fired", Limit: 20})
	if err != nil {
		t.Fatalf("ListWebhookDeliveries failed: %v", err)
	}
	if len(deliv.Items) != 1 || deliv.Items[0].Outcome != "fired" || deliv.Retention != 200 {
		t.Fatalf("ListWebhookDeliveries = %+v", deliv)
	}
}
