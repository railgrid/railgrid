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

package run

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

func request(name string) mcreconcile.Request {
	return mcreconcile.Request{ClusterName: fakes.Cluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}}
}

// A turn change in the store is the Run of the turn, by its client request
// id; a parent turn that was interrupted or failed is its children too; a
// Resync is everything the reconciler is told to resync.
func TestATurnChangeWakesItsRunAndItsChildren(t *testing.T) {
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	child := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: "child", Labels: runs.ParentLabels(&agentsv1alpha1.RunParentRef{TurnID: "t-parent"})},
		Spec:       agentsv1alpha1.RunSpec{AgentRef: "helper", ParentRunRef: &agentsv1alpha1.RunParentRef{TurnID: "t-parent", AgentRef: "boss"}},
	}
	if err := c.Create(context.Background(), child); err != nil {
		t.Fatal(err)
	}
	names := func(reqs []mcreconcile.Request) []string {
		var out []string
		for _, req := range reqs {
			if req.ClusterName != fakes.Cluster {
				t.Errorf("request for workspace %q", req.ClusterName)
			}
			out = append(out, req.Name)
		}
		slices.Sort(out)
		return out
	}
	ctx := context.Background()
	running := assistantstore.TurnChange{Cluster: fakes.Cluster, TurnID: "t-parent", ClientRequestID: engine.RunAttemptRequestID("boss-1", 2), Status: assistant.TurnRunning}
	if got := names(r.requestsFor(ctx, running)); !slices.Equal(got, []string{"boss-1"}) {
		t.Errorf("a running turn wakes %v, want its run", got)
	}
	failedTurn := running
	failedTurn.Status = assistant.TurnFailed
	if got := names(r.requestsFor(ctx, failedTurn)); !slices.Equal(got, []string{"boss-1", "child"}) {
		t.Errorf("a failed turn wakes %v, want its run and what it handed over", got)
	}
	chat := assistantstore.TurnChange{Cluster: fakes.Cluster, TurnID: "t-chat", Status: assistant.TurnCompleted}
	if got := r.requestsFor(ctx, chat); len(got) != 0 {
		t.Errorf("a chat turn wakes %v", got)
	}
	r.Resync = func(context.Context) []mcreconcile.Request { return []mcreconcile.Request{request("a"), request("b")} }
	if got := names(r.requestsFor(ctx, assistantstore.TurnChange{Resync: true})); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("a resync wakes %v", got)
	}
}

// The source subscribes to the store's turn feed: a turn the engine updates
// in the store reaches the queue as its Run.
func TestTheTurnFeedIsASource(t *testing.T) {
	turns := assistantmemory.New()
	r := &Reconciler{Turns: turns, Manager: fakes.Manager{C: fakes.Client()}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := newQueue()
	if err := r.turnChanges().Start(ctx, q); err != nil {
		t.Fatal(err)
	}
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "u"}
	session, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "x", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := turns.CreateTurn(ctx, assistant.Turn{Cluster: fakes.Cluster, SessionID: session.ID, Actor: "x", ClientRequestID: engine.RunRequestID("helper-9")}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-q.added:
		if got.Name != "helper-9" || got.ClusterName != fakes.Cluster {
			t.Errorf("enqueued %+v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the turn's creation enqueued nothing")
	}
}

// A deleted Run is let go only once its turn has stopped: the reconcile
// asks the turn to stop and keeps the finalizer while it runs; once it has
// ended, the Runs it handed over are deleted and its input and options
// forgotten.
func TestADeletedRunStopsItsTurnAndForgetsItsRows(t *testing.T) {
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	ctx := context.Background()
	run := reconcileRun(t, r, c, "helper-1")
	if !slices.Contains(run.Finalizers, agentsv1alpha1.RunFinalizer) || run.Status.Turn == nil {
		t.Fatalf("a started run: finalizers %v, turn %v", run.Finalizers, run.Status.Turn)
	}
	if err := r.Store.PutRunInput(ctx, fakes.Cluster, "helper-1", "kept"); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.PutRunOptions(ctx, fakes.Cluster, "helper-1", store.RunOptions{Callback: &store.RunCallback{URL: "https://example.com"}}); err != nil {
		t.Fatal(err)
	}
	child := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: "child", Labels: map[string]string{agentsv1alpha1.RunParentRunLabel: runs.Label("helper-1")}},
		Spec:       agentsv1alpha1.RunSpec{AgentRef: "helper", ParentRunRef: &agentsv1alpha1.RunParentRef{Name: "helper-1", TurnID: run.Status.Turn.TurnID}},
	}
	if err := c.Create(ctx, child); err != nil {
		t.Fatal(err)
	}
	turn, _ := eng.turns.GetTurn(ctx, fakes.Cluster, run.Status.Turn.TurnID)
	turn.Status = assistant.TurnRunning
	if _, err := eng.turns.UpdateTurn(ctx, turn); err != nil {
		t.Fatal(err)
	}

	if err := c.Delete(ctx, run); err != nil {
		t.Fatal(err)
	}
	run = reconcileRun(t, r, c, "helper-1")
	turn, _ = eng.turns.GetTurn(ctx, fakes.Cluster, turn.ID)
	if !turn.CancelRequested || !slices.Contains(run.Finalizers, agentsv1alpha1.RunFinalizer) {
		t.Fatalf("while the turn runs: cancel %v, finalizers %v", turn.CancelRequested, run.Finalizers)
	}

	// The engine stops it; the turn's end wakes the reconcile.
	turn.Status, turn.FinishedAt = assistant.TurnInterrupted, time.Now()
	if _, err := eng.turns.UpdateTurn(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, request("helper-1")); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKey{Name: "helper-1"}, &agentsv1alpha1.Run{}); !apierrors.IsNotFound(err) {
		t.Errorf("the run is still there: %v", err)
	}
	if err := c.Get(ctx, client.ObjectKey{Name: "child"}, &agentsv1alpha1.Run{}); !apierrors.IsNotFound(err) {
		t.Errorf("the run it handed over is still there: %v", err)
	}
	if _, ok, _ := r.Store.GetRunInput(ctx, fakes.Cluster, "helper-1"); ok {
		t.Error("the input outlived the run")
	}
	if _, ok, _ := r.Store.GetRunOptions(ctx, fakes.Cluster, "helper-1"); ok {
		t.Error("the options (the callback's secret) outlived the run")
	}
}

// Cancelling is the annotation; the reconciler ends the run. A run with no
// turn ends Aborted at once; one with a turn has it interrupted, and its end
// is the run's, saying who asked.
func TestCancellingIsAnIntentTheReconcilerEnds(t *testing.T) {
	ctx := context.Background()

	t.Run("before it started", func(t *testing.T) {
		r, c, run := setup(t, &fakeEngine{turns: assistantmemory.New()})
		if err := runs.RequestCancel(ctx, c, run, "by alice", r.Key); err != nil {
			t.Fatal(err)
		}
		r.Engine.(*fakeEngine).requests = nil
		got := reconcileRun(t, r, c, "helper-1")
		if got.Status.Phase != agentsv1alpha1.RunPhaseAborted || got.Status.Message != "cancelled by alice" || got.Status.Turn != nil {
			t.Errorf("status = %+v", got.Status)
		}
		if n := len(r.Engine.(*fakeEngine).requests); n != 0 {
			t.Errorf("a cancelled run started %d turns", n)
		}
	})

	t.Run("while it runs", func(t *testing.T) {
		eng := &fakeEngine{turns: assistantmemory.New()}
		r, c, _ := setup(t, eng)
		run := reconcileRun(t, r, c, "helper-1")
		if err := runs.RequestCancel(ctx, c, run, "by alice", r.Key); err != nil {
			t.Fatal(err)
		}
		run = reconcileRun(t, r, c, "helper-1")
		turn, _ := eng.turns.GetTurn(ctx, fakes.Cluster, run.Status.Turn.TurnID)
		if !turn.CancelRequested || agentsv1alpha1.RunFinished(run.Status.Phase) ||
			!apimeta.IsStatusConditionTrue(run.Status.Conditions, agentsv1alpha1.ConditionCancelRequested) {
			t.Fatalf("asked to stop: cancel %v, status %+v", turn.CancelRequested, run.Status)
		}
		run = endTurn(t, r, c, eng, func(turn *assistant.Turn) { turn.Status = assistant.TurnInterrupted })
		if run.Status.Phase != agentsv1alpha1.RunPhaseAborted || run.Status.Message != "cancelled by alice" {
			t.Errorf("status = %+v", run.Status)
		}
	})
}

// A delegated run whose parent turn failed is asked to stop by the
// reconciler, through the same intent.
func TestARunWhoseParentEndedIsCancelled(t *testing.T) {
	ctx := context.Background()
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "boss", OwnerUID: "boss-uid"}
	session, _ := eng.turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "x", Visibility: assistant.VisibilityShared})
	parent, _, _ := eng.turns.CreateTurn(ctx, assistant.Turn{Cluster: fakes.Cluster, SessionID: session.ID, Actor: "x", Status: assistant.TurnFailed})
	agent := &agentsv1alpha1.Agent{}
	_ = c.Get(ctx, client.ObjectKey{Name: "helper"}, agent)
	if _, _, err := runs.Create(ctx, c, r.Store, fakes.Cluster, runs.Request{
		Agent: agent, Name: "child", Trigger: agentsv1alpha1.RunTriggerDelegation, Input: "look",
		ParentRunRef: &agentsv1alpha1.RunParentRef{TurnID: parent.ID, AgentRef: "boss"},
	}); err != nil {
		t.Fatal(err)
	}
	run := reconcileRun(t, r, c, "child")
	if why := run.Annotations[agentsv1alpha1.RunCancelAnnotation]; !strings.Contains(why, "ended failed") {
		t.Fatalf("cancel = %q", why)
	}
	run = reconcileRun(t, r, c, "child")
	if run.Status.Phase != agentsv1alpha1.RunPhaseAborted {
		t.Errorf("status = %+v", run.Status)
	}
}

// A callback that fails is said on the Run and tried again after a pause the
// reconcile returns, never with a sleep in the worker; the options (the
// secret) are kept until it is given up on.
func TestAFailingCallbackIsRetriedThenGivenUp(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	ctx := context.Background()
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	if err := r.Store.PutRunOptions(ctx, fakes.Cluster, "helper-1", store.RunOptions{Callback: &store.RunCallback{URL: srv.URL}}); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, r, c, "helper-1")
	endTurn(t, r, c, eng, func(turn *assistant.Turn) {
		turn.Status = assistant.TurnCompleted
		turn.FinishedAt = time.Now()
		turn.Result, _ = json.Marshal("done")
	})

	start := time.Now()
	res, err := r.Reconcile(ctx, request("helper-1"))
	if err != nil || res.RequeueAfter <= 0 || calls != 1 || time.Since(start) > 5*time.Second {
		t.Fatalf("a failed callback: %+v %v, %d calls in %s", res, err, calls, time.Since(start))
	}
	// Reconciled again at once (its own status write is an event): it waits
	// for its pause, it does not call again.
	if res, err := r.Reconcile(ctx, request("helper-1")); err != nil || res.RequeueAfter <= 0 || calls != 1 {
		t.Fatalf("within the pause: %+v %v, %d calls", res, err, calls)
	}
	run := &agentsv1alpha1.Run{}
	_ = c.Get(ctx, client.ObjectKey{Name: "helper-1"}, run)
	cond := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionCallbackDelivered)
	if cond == nil || cond.Reason != agentsv1alpha1.ReasonDeliveryRetrying {
		t.Errorf("CallbackDelivered = %+v", cond)
	}
	if _, ok, _ := r.Store.GetRunOptions(ctx, fakes.Cluster, "helper-1"); !ok {
		t.Error("the options are gone while the callback is retried")
	}

	clock := &fakeClock{now: time.Now().Add(time.Hour)}
	r.Now = clock.Now
	if _, err := r.Reconcile(ctx, request("helper-1")); err != nil {
		t.Fatalf("past the give-up: %v", err)
	}
	_ = c.Get(ctx, client.ObjectKey{Name: "helper-1"}, run)
	cond = apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionCallbackDelivered)
	if cond == nil || cond.Reason != agentsv1alpha1.ReasonDeliveryFailed || calls != 2 {
		t.Errorf("CallbackDelivered = %+v after %d calls", cond, calls)
	}
	if _, ok, _ := r.Store.GetRunOptions(ctx, fakes.Cluster, "helper-1"); ok {
		t.Error("the options outlived the given-up callback")
	}
	if _, err := r.Reconcile(ctx, request("helper-1")); err != nil || calls != 2 {
		t.Errorf("a given-up callback is tried again: %v, %d calls", err, calls)
	}
}

// A channel that does not take the answer leaves Delivered unset and the
// Delivered condition retrying.
func TestAFailedChannelPostIsNotDelivered(t *testing.T) {
	ctx := context.Background()
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	agent := &agentsv1alpha1.Agent{}
	_ = c.Get(ctx, client.ObjectKey{Name: "helper"}, agent)
	agent.Spec.Channels = []agentsv1alpha1.AgentChannel{{Name: "main", ChannelRef: agentsv1alpha1.LocalObjectReference{Name: "gone"}, Primary: true}}
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, r, c, "helper-1")
	endTurn(t, r, c, eng, func(turn *assistant.Turn) {
		turn.Status = assistant.TurnCompleted
		turn.FinishedAt = time.Now()
		turn.Result, _ = json.Marshal("the answer")
	})
	if res, err := r.Reconcile(ctx, request("helper-1")); err != nil || res.RequeueAfter <= 0 {
		t.Fatalf("a failed post: %+v %v", res, err)
	}
	run := &agentsv1alpha1.Run{}
	_ = c.Get(ctx, client.ObjectKey{Name: "helper-1"}, run)
	cond := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionDelivered)
	if run.Status.Delivered || cond == nil || cond.Reason != agentsv1alpha1.ReasonDeliveryRetrying {
		t.Errorf("delivered %v, Delivered %+v", run.Status.Delivered, cond)
	}
}

// A Run runs.Create made is pending until its rows are written, and the
// write that marks it stored is what starts it, not a timer; one whose
// creator died between the writes fails at the end of the grace period, and
// one whose input is gone fails at once.
func TestAStoredInputIsWaitedFor(t *testing.T) {
	ctx := context.Background()
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	agent := &agentsv1alpha1.Agent{}
	_ = c.Get(ctx, client.ObjectKey{Name: "helper"}, agent)
	pending := func(name string) *agentsv1alpha1.Run {
		run := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: name, Finalizers: []string{agentsv1alpha1.RunFinalizer},
			Annotations:     map[string]string{agentsv1alpha1.RunInputAnnotation: agentsv1alpha1.RunInputPending},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Agent", Name: "helper", UID: agent.UID}}},
			Spec: agentsv1alpha1.RunSpec{AgentRef: "helper", InputPreview: "x"}}
		if err := c.Create(ctx, run); err != nil {
			t.Fatal(err)
		}
		_ = c.Get(ctx, client.ObjectKey{Name: name}, run)
		return run
	}

	// The create event arrives before the rows: it waits, without a start.
	racing := pending("racing")
	r.Now = func() time.Time { return racing.CreationTimestamp.Add(time.Second) }
	res, err := r.Reconcile(ctx, request("racing"))
	if err != nil || res.RequeueAfter <= 0 || len(eng.requests) != 0 {
		t.Fatalf("pending: %+v %v, %d starts", res, err, len(eng.requests))
	}
	// The rows land and the mark is written; its event starts the Run at
	// once, a second after it was created.
	long := strings.Repeat("x", 3000)
	if err := r.Store.PutRunInput(ctx, fakes.Cluster, "racing", long); err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(racing.DeepCopy())
	racing.Annotations[agentsv1alpha1.RunInputAnnotation] = agentsv1alpha1.RunInputStored
	if err := c.Patch(ctx, racing, patch); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, r, c, "racing")
	if len(eng.requests) != 1 || eng.requests[0].Input != long {
		t.Fatalf("after the mark: %d starts", len(eng.requests))
	}

	// Its creator died between the writes and nobody asked again.
	lost := pending("lost")
	r.Now = func() time.Time { return lost.CreationTimestamp.Add(time.Hour) }
	if got := reconcileRun(t, r, c, "lost"); got.Status.Phase != agentsv1alpha1.RunPhaseFailed || len(eng.requests) != 1 {
		t.Errorf("an input never stored: %+v", got.Status)
	}

	// runs.Create does both writes, and the Run starts on the first reconcile.
	if _, _, err := runs.Create(ctx, c, r.Store, fakes.Cluster, runs.Request{Agent: agent, Name: "made", Trigger: agentsv1alpha1.RunTriggerAPI, Input: long}); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, r, c, "made")
	if len(eng.requests) != 2 || eng.requests[1].Input != long {
		t.Errorf("runs.Create's run: %d starts", len(eng.requests))
	}
}

// A Run whose Agent is being deleted does not start: a turn started now
// would leave a session behind the Agent's purge.
func TestARunOfADeletingAgentDoesNotStart(t *testing.T) {
	ctx := context.Background()
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	agent := &agentsv1alpha1.Agent{}
	_ = c.Get(ctx, client.ObjectKey{Name: "helper"}, agent)
	agent.Finalizers = []string{agentsv1alpha1.AgentFinalizer}
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, agent); err != nil {
		t.Fatal(err)
	}
	if got := reconcileRun(t, r, c, "helper-1"); got.Status.Turn != nil || len(eng.requests) != 0 {
		t.Errorf("started: %+v, %d starts", got.Status, len(eng.requests))
	}
}

// A Run deleted after its turn started and before the start was recorded
// still has the turn stopped: the finalizer finds it in the run's session.
func TestTheFinalizerFindsAnUnrecordedTurn(t *testing.T) {
	ctx := context.Background()
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, run := setup(t, eng)
	turn, err := eng.Start(ctx, engine.StartRequest{Scope: assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"},
		SessionID: engine.RunSessionID(run), ClientRequestID: engine.RunRequestID(run.Name), Input: "do the thing", Actor: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, run); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, request(run.Name)); err != nil {
		t.Fatal(err)
	}
	got, _ := eng.turns.GetTurn(ctx, fakes.Cluster, turn.ID)
	if !got.CancelRequested {
		t.Error("the unrecorded turn was not asked to stop")
	}
	if err := c.Get(ctx, client.ObjectKey{Name: run.Name}, &agentsv1alpha1.Run{}); err != nil {
		t.Errorf("the run was let go while its turn runs: %v", err)
	}
}

// A run waiting on a person tells its channel once per request.
func TestAWaitingRunIsNotifiedOncePerRequest(t *testing.T) {
	ctx := context.Background()
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	run := reconcileRun(t, r, c, "helper-1")
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}
	request, err := eng.turns.CreateRequest(ctx, assistant.Request{Scope: scope, SessionID: run.Status.Turn.SessionID, TurnID: run.Status.Turn.TurnID,
		Kind: assistant.RequestApproval, Prompt: "may I?", CallID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	run = endTurn(t, r, c, eng, func(turn *assistant.Turn) {
		turn.Status = assistant.TurnWaiting
		turn.FinishedAt = time.Time{}
	})
	cond := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionApprovalNotified)
	if run.Status.Phase != agentsv1alpha1.RunPhasePendingApproval || cond == nil || cond.Message != "request "+request.ID {
		t.Errorf("status %+v, ApprovalNotified %+v", run.Status.Phase, cond)
	}
}

// queue is a workqueue that records what is added.
type queue struct {
	workqueue.TypedRateLimitingInterface[mcreconcile.Request]
	added chan mcreconcile.Request
}

func newQueue() *queue { return &queue{added: make(chan mcreconcile.Request, 16)} }

func (q *queue) Add(item mcreconcile.Request) { q.added <- item }
