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

// callAs serves one verb as kcp would forward it for userName.
func (f fixture) callAs(t *testing.T, userName, method, resource, name, verb, tail, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "/", strings.NewReader(body))
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
		Resource: resource, Name: name, Verb: verb, Tail: tail,
	})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: userName})
	w := httptest.NewRecorder()
	f.server.ServeHTTP(w, r.WithContext(ctx))
	return w
}

// call serves one verb as kcp would forward it, after the framework decided
// alice may.
func (f fixture) call(t *testing.T, method, resource, name, verb, tail, body string) *httptest.ResponseRecorder {
	t.Helper()
	return f.callAs(t, "alice", method, resource, name, verb, tail, body)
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

func TestRunRejectsPrivateSessionID(t *testing.T) {
	f := newFixture(agent())
	ctx := context.Background()
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}
	priv, err := f.turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"bob", "alice"} {
		w := f.callAs(t, who, http.MethodPost, "agents", "helper", "run", "", `{"task":"check","sessionId":"`+priv.ID+`"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s run targeting private session = %d %s, want 400", who, w.Code, w.Body)
		}
	}
	var list agentsv1alpha1.RunList
	if err := f.client.List(ctx, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 0 {
		t.Fatalf("runs created for rejected private session = %+v", list.Items)
	}
}

func TestRunSessionHiddenValidation(t *testing.T) {
	f := newFixture(agent())
	ctx := context.Background()
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}
	shared, err := f.turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}

	// Accepted when starting a new session with session.hidden=false.
	w := f.call(t, http.MethodPost, "agents", "helper", "run", "", `{"task":"visible run","session":{"hidden":false}}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("run with session.hidden=false: %d %s, want 202", w.Code, w.Body)
	}
	var resp runResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	run := &agentsv1alpha1.Run{}
	if err := f.client.Get(ctx, client.ObjectKey{Name: resp.RunID}, run); err != nil {
		t.Fatal(err)
	}
	if run.Spec.Session == nil || run.Spec.Session.Hidden == nil || *run.Spec.Session.Hidden {
		t.Fatalf("run.Spec.Session = %+v, want Hidden=false", run.Spec.Session)
	}

	// Rejected when combining sessionId with session settings.
	bad := f.call(t, http.MethodPost, "agents", "helper", "run", "", `{"task":"continue","sessionId":"`+shared.ID+`","session":{"hidden":false}}`)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("run with sessionId + session.hidden=false: %d %s, want 400", bad.Code, bad.Body)
	}
	if !strings.Contains(bad.Body.String(), "session settings only apply when starting a new session") {
		t.Fatalf("unexpected error body: %s", bad.Body)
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
	w := f.call(t, http.MethodGet, "agents", "helper", "inbox-item-list", "", "")
	var out struct {
		Items []inboxItem `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
		t.Fatalf("inbox: %d %s", w.Code, w.Body)
	}
	if len(out.Items) != 1 || out.Items[0].RunID != "helper-1" || out.Items[0].Kind != "approval" || out.Items[0].Prompt != "merge PR #42?" || out.Items[0].Visibility != string(assistant.VisibilityShared) {
		t.Errorf("inbox = %+v", out.Items)
	}

	// Alice's private session request appears in Alice's inbox with visibility=private,
	// but is hidden from Bob's inbox.
	privSess, err := f.turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	privTurn, _, err := f.turns.CreateTurn(ctx, assistant.Turn{Cluster: fakes.Cluster, SessionID: privSess.ID, Actor: "alice", Status: assistant.TurnWaiting})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.turns.CreateRequest(ctx, assistant.Request{Scope: scope, SessionID: privSess.ID, TurnID: privTurn.ID,
		Kind: assistant.RequestInput, Prompt: "alice private question?", State: assistant.RequestPending}); err != nil {
		t.Fatal(err)
	}

	wAlice := f.callAs(t, "alice", http.MethodGet, "agents", "helper", "inbox-item-list", "", "")
	var outAlice struct {
		Items []inboxItem `json:"items"`
	}
	if err := json.Unmarshal(wAlice.Body.Bytes(), &outAlice); err != nil || wAlice.Code != http.StatusOK {
		t.Fatalf("alice inbox: %d %s", wAlice.Code, wAlice.Body)
	}
	if len(outAlice.Items) != 2 {
		t.Fatalf("alice inbox count = %d, want 2: %+v", len(outAlice.Items), outAlice.Items)
	}
	var sawPrivate bool
	for _, it := range outAlice.Items {
		if it.SessionID == privSess.ID && it.Visibility == string(assistant.VisibilityPrivate) {
			sawPrivate = true
		}
	}
	if !sawPrivate {
		t.Fatalf("alice inbox missing private item with visibility=private: %+v", outAlice.Items)
	}

	wBob := f.callAs(t, "bob", http.MethodGet, "agents", "helper", "inbox-item-list", "", "")
	var outBob struct {
		Items []inboxItem `json:"items"`
	}
	if err := json.Unmarshal(wBob.Body.Bytes(), &outBob); err != nil || wBob.Code != http.StatusOK {
		t.Fatalf("bob inbox: %d %s", wBob.Code, wBob.Body)
	}
	if len(outBob.Items) != 1 || outBob.Items[0].SessionID != session.ID {
		t.Fatalf("bob inbox leaked private item: %+v", outBob.Items)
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

func TestRunSessionRouting(t *testing.T) {
	f := newFixture(agent())
	ctx := context.Background()

	w := f.call(t, http.MethodPost, "agents", "helper", "run", "",
		`{"task":"implement change","session":{"title":"  Implement: Add dark mode  ","folder":"  Factory / Web  "}}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("folder run: %d %s", w.Code, w.Body)
	}
	var res runResponse
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	run := &agentsv1alpha1.Run{}
	if err := f.client.Get(ctx, client.ObjectKey{Name: res.RunID}, run); err != nil {
		t.Fatal(err)
	}
	if run.Spec.Session == nil || run.Spec.Session.Title != "Implement: Add dark mode" || run.Spec.Session.Folder != "Factory / Web" || run.Spec.Session.Project != "" {
		t.Fatalf("run.Spec.Session = %+v", run.Spec.Session)
	}

	w = f.call(t, http.MethodPost, "agents", "helper", "run", "",
		`{"task":"review app","session":{"project":"todo-app"}}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("project run: %d %s", w.Code, w.Body)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if err := f.client.Get(ctx, client.ObjectKey{Name: res.RunID}, run); err != nil {
		t.Fatal(err)
	}
	if run.Spec.Session == nil || run.Spec.Session.Project != "todo-app" || run.Spec.Session.Folder != "" {
		t.Fatalf("project run.Spec.Session = %+v", run.Spec.Session)
	}

	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}
	shared, err := f.turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"task":"x","session":{"folder":"Factory","project":"todo-app"}}`,
		`{"task":"x","sessionId":"` + shared.ID + `","session":{"folder":"Factory"}}`,
		`{"task":"x","session":{"title":"` + strings.Repeat("a", 201) + `"}}`,
		`{"task":"x","session":{"folder":"` + strings.Repeat("f", 129) + `"}}`,
		`{"task":"x","session":{"project":"` + strings.Repeat("p", 254) + `"}}`,
	} {
		if w := f.call(t, http.MethodPost, "agents", "helper", "run", "", bad); w.Code != http.StatusBadRequest {
			t.Errorf("bad session body %q: got %d (%s), want 400", bad, w.Code, w.Body)
		}
	}
}

func TestRunSessionEdgeWorkspace(t *testing.T) {
	harnessAgent := agent()
	harnessAgent.Spec.Runtime = agentsv1alpha1.AgentRuntime{
		Type: agentsv1alpha1.RuntimeHarness,
		Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef: agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "deathstar"},
			Harness: "antigravity",
		},
	}
	f := newFixture(harnessAgent)
	ctx := context.Background()

	w := f.call(t, http.MethodPost, "agents", "helper", "run", "",
		`{"task":"implement cta","session":{"title":"Add CTA","folder":"Factory / railgrid","edgeWorkspace":{"primaryFolderId":"  railgrid  ","baseRef":"  main  "}}}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("edgeWorkspace run: %d %s", w.Code, w.Body)
	}
	var res runResponse
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.SessionID == "" || res.SessionID != "run-"+res.RunID {
		t.Fatalf("runResponse.SessionID = %q, want run-%s", res.SessionID, res.RunID)
	}
	run := &agentsv1alpha1.Run{}
	if err := f.client.Get(ctx, client.ObjectKey{Name: res.RunID}, run); err != nil {
		t.Fatal(err)
	}
	ew := run.Spec.Session.EdgeWorkspace
	if ew == nil || ew.PrimaryFolderID != "railgrid" || ew.Mode != "worktree" || ew.BaseRef != "main" {
		t.Fatalf("run.Spec.Session.EdgeWorkspace = %+v", ew)
	}

	// Rejects invalid folderId, mode, baseRef, sessionId+edgeWorkspace, repository+edgeWorkspace.
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}
	shared, err := f.turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"task":"x","session":{"edgeWorkspace":{"primaryFolderId":""}}}`,
		`{"task":"x","session":{"edgeWorkspace":{"primaryFolderId":"   ","mode":"invalid"}}}`,
		`{"task":"x","session":{"edgeWorkspace":{"primaryFolderId":"bad/id"}}}`,
		`{"task":"x","session":{"edgeWorkspace":{"primaryFolderId":"railgrid","mode":"invalid"}}}`,
		`{"task":"x","session":{"edgeWorkspace":{"primaryFolderId":"railgrid","baseRef":"` + strings.Repeat("b", 256) + `"}}}`,
		`{"task":"x","sessionId":"` + shared.ID + `","session":{"edgeWorkspace":{"primaryFolderId":"railgrid"}}}`,
		`{"task":"x","session":{"edgeWorkspace":{"primaryFolderId":"railgrid"}},"repository":{"repositoryRef":"railgrid","baseCommit":"` + strings.Repeat("a", 40) + `"}}`,
	} {
		if w := f.call(t, http.MethodPost, "agents", "helper", "run", "", bad); w.Code != http.StatusBadRequest {
			t.Errorf("bad edgeWorkspace body %q: got %d (%s), want 400", bad, w.Code, w.Body)
		}
	}

	// Rejects edgeWorkspace on a non-Harness agent.
	modelFixture := newFixture(agent())
	if w := modelFixture.call(t, http.MethodPost, "agents", "helper", "run", "",
		`{"task":"x","session":{"edgeWorkspace":{"primaryFolderId":"railgrid"}}}`); w.Code != http.StatusBadRequest {
		t.Errorf("model agent edgeWorkspace: got %d (%s), want 400", w.Code, w.Body)
	}
}
