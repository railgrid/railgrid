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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

// endTurn ends the run's current turn the way the engine would, and
// reconciles the Run, as the store's turn feed makes the controller do.
func endTurn(t *testing.T, r *Reconciler, c client.Client, eng *fakeEngine, mutate func(*assistant.Turn)) *agentsv1alpha1.Run {
	t.Helper()
	ctx := context.Background()
	run := &agentsv1alpha1.Run{}
	if err := c.Get(ctx, client.ObjectKey{Name: "helper-1"}, run); err != nil {
		t.Fatal(err)
	}
	turn, err := eng.turns.GetTurn(ctx, fakes.Cluster, run.Status.Turn.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	turn.StartedAt = time.Now().Add(-time.Hour)
	turn.FinishedAt = turn.StartedAt.Add(time.Second)
	mutate(&turn)
	if _, err := eng.turns.UpdateTurn(ctx, turn); err != nil {
		t.Fatal(err)
	}
	return reconcileRun(t, r, c, "helper-1")
}

func failed(turn *assistant.Turn) {
	turn.Status = assistant.TurnFailed
	turn.Error, _ = json.Marshal(map[string]string{"message": "the model provider is down"})
}

func TestARunWhoseAttemptDidNothingIsRetried(t *testing.T) {
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	reconcileRun(t, r, c, "helper-1")

	run := endTurn(t, r, c, eng, failed)
	if !engine.RetryScheduled(run) || run.Status.Phase != agentsv1alpha1.RunPhasePending || run.Status.Delivered {
		t.Fatalf("after a failed attempt that did nothing: %+v", run.Status)
	}
	firstSession := run.Status.Turn.SessionID

	// The backoff has passed (the turn ended an hour ago): attempt 2 is a
	// new turn of the same Run, in the same session.
	if _, err := r.Reconcile(context.Background(), mcreconcile.Request{ClusterName: fakes.Cluster,
		Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "helper-1"}}}); err != nil {
		t.Fatal(err)
	}
	if len(eng.requests) != 2 {
		t.Fatalf("%d starts, want 2", len(eng.requests))
	}
	second := eng.requests[1]
	if second.ClientRequestID != engine.RunAttemptRequestID("helper-1", 2) || second.SessionID != firstSession || second.Input != "do the thing" {
		t.Errorf("retry request = %+v", second)
	}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "helper-1"}, run)
	if engine.RetryScheduled(run) || run.Status.Turn.TurnID == "" {
		t.Fatalf("after the retry started: %+v", run.Status)
	}

	// Attempt 2 ran (the model answered) and failed: that is final.
	run = endTurn(t, r, c, eng, func(turn *assistant.Turn) {
		failed(turn)
		turn.Usage = assistant.Usage{InputTokens: 100}
	})
	if run.Status.Phase != agentsv1alpha1.RunPhaseFailed {
		t.Errorf("an attempt that did something was retried: %+v", run.Status)
	}
}

func TestARunWaitingForAnAttemptWaitsForItsBackoff(t *testing.T) {
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	reconcileRun(t, r, c, "helper-1")
	endTurn(t, r, c, eng, func(turn *assistant.Turn) {
		failed(turn)
		turn.FinishedAt = time.Now()
	})
	result, err := r.Reconcile(context.Background(), mcreconcile.Request{ClusterName: fakes.Cluster,
		Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "helper-1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(eng.requests) != 1 || result.RequeueAfter <= 0 || result.RequeueAfter > engine.RetryBackoff(1) {
		t.Errorf("%d starts, requeue %s", len(eng.requests), result.RequeueAfter)
	}
}

func TestARunPastItsAttemptsFails(t *testing.T) {
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	reconcileRun(t, r, c, "helper-1")
	// A projector that allows one attempt: the first is the last.
	run := &agentsv1alpha1.Run{}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "helper-1"}, run)
	turn, _ := eng.turns.GetTurn(context.Background(), fakes.Cluster, run.Status.Turn.TurnID)
	turn.Status = assistant.TurnFailed
	turn.FinishedAt = time.Now()
	if _, err := eng.turns.UpdateTurn(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	turn, _ = eng.turns.GetTurn(context.Background(), fakes.Cluster, turn.ID)
	last := &engine.Projector{Own: r.Store, Turns: r.Turns, MaxAttempts: 1}
	if err := last.ProjectRun(context.Background(), c, "helper-1", turn); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "helper-1"}, run)
	cond := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionTurnStarted)
	if run.Status.Phase != agentsv1alpha1.RunPhaseFailed || cond == nil || cond.Reason != agentsv1alpha1.ReasonRetriesExhausted {
		t.Errorf("status = %+v", run.Status)
	}
}

func TestAStructuredAnswerIsJudged(t *testing.T) {
	for _, tc := range []struct {
		answer, phase, reason string
	}{
		{`{"ok":true}`, agentsv1alpha1.RunPhaseSucceeded, agentsv1alpha1.ReasonResultValid},
		{`sure, here it is`, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonResultInvalid},
		{``, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonResultMissing},
	} {
		eng := &fakeEngine{turns: assistantmemory.New()}
		r, c, _ := setup(t, eng)
		if err := r.Store.PutRunOptions(context.Background(), fakes.Cluster, "helper-1", store.RunOptions{
			ResultSchema: json.RawMessage(`{"type":"object","required":["ok"]}`),
		}); err != nil {
			t.Fatal(err)
		}
		reconcileRun(t, r, c, "helper-1")
		run := endTurn(t, r, c, eng, func(turn *assistant.Turn) {
			turn.Status = assistant.TurnCompleted
			turn.Result, _ = json.Marshal(map[string]string{"text": tc.answer})
		})
		cond := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionStructuredResult)
		if run.Status.Phase != tc.phase || cond == nil || cond.Reason != tc.reason {
			t.Errorf("answer %q: phase %s, condition %+v", tc.answer, run.Status.Phase, cond)
		}
		reconcileRun(t, r, c, "helper-1") // the end is announced, and what was kept forgotten
		if _, ok, _ := r.Store.GetRunOptions(context.Background(), fakes.Cluster, "helper-1"); ok {
			t.Errorf("answer %q: the options outlived the run", tc.answer)
		}
	}
}

func TestACallbackIsToldOnce(t *testing.T) {
	var calls []*http.Request
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		calls, bodies = append(calls, req), append(bodies, body)
	}))
	defer srv.Close()

	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	if err := r.Store.PutRunOptions(context.Background(), fakes.Cluster, "helper-1", store.RunOptions{
		Callback: &store.RunCallback{URL: srv.URL, Secret: "s3cret"},
	}); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, r, c, "helper-1")
	endTurn(t, r, c, eng, func(turn *assistant.Turn) {
		turn.Status = assistant.TurnCompleted
		turn.Result, _ = json.Marshal("all done")
	})
	if len(calls) != 0 {
		t.Fatalf("%d callbacks before the run is announced", len(calls))
	}
	run := reconcileRun(t, r, c, "helper-1")
	if len(calls) != 1 {
		t.Fatalf("%d callbacks", len(calls))
	}
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write(bodies[0])
	if got := calls[0].Header.Get(engine.CallbackSignatureHeader); got != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Errorf("signature %q", got)
	}
	var payload map[string]any
	_ = json.Unmarshal(bodies[0], &payload)
	if payload["runId"] != "helper-1" || payload["phase"] != agentsv1alpha1.RunPhaseSucceeded || payload["output"] != "all done" {
		t.Errorf("payload %s", bodies[0])
	}
	if !apimeta.IsStatusConditionTrue(run.Status.Conditions, agentsv1alpha1.ConditionCallbackDelivered) {
		t.Errorf("conditions %+v", run.Status.Conditions)
	}
	// Caught up again after a restart: not told twice.
	reconcileRun(t, r, c, "helper-1")
	if len(calls) != 1 {
		t.Errorf("%d callbacks after a catch-up", len(calls))
	}
}

type fakeClock struct{ now time.Time }

func (f *fakeClock) Now() time.Time { return f.now }

func TestARunPastItsDeadlineIsStoppedAndFails(t *testing.T) {
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	agent := &agentsv1alpha1.Agent{}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "helper"}, agent)
	agent.Spec.Limits.TimeoutSeconds = 60
	if err := c.Update(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, r, c, "helper-1")

	// The turn runs.
	run := &agentsv1alpha1.Run{}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "helper-1"}, run)
	turn, _ := eng.turns.GetTurn(context.Background(), fakes.Cluster, run.Status.Turn.TurnID)
	turn.Status, turn.StartedAt = assistant.TurnRunning, time.Now()
	turn, _ = eng.turns.UpdateTurn(context.Background(), turn)
	if err := r.projector().ProjectRun(context.Background(), c, "helper-1", turn); err != nil {
		t.Fatal(err)
	}

	clock := &fakeClock{now: time.Now()}
	r.Now = clock.Now
	result, err := r.Reconcile(context.Background(), mcreconcile.Request{ClusterName: fakes.Cluster,
		Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "helper-1"}}})
	if err != nil || result.RequeueAfter <= 0 {
		t.Fatalf("before the deadline: %+v, %v", result, err)
	}

	clock.now = clock.now.Add(2 * time.Minute)
	if _, err := r.Reconcile(context.Background(), mcreconcile.Request{ClusterName: fakes.Cluster,
		Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "helper-1"}}}); err != nil {
		t.Fatal(err)
	}
	turn, _ = eng.turns.GetTurn(context.Background(), fakes.Cluster, turn.ID)
	if !turn.CancelRequested {
		t.Fatal("the turn was not asked to stop")
	}
	// The engine stops it; its end is projected.
	run = endTurn(t, r, c, eng, func(turn *assistant.Turn) { turn.Status = assistant.TurnInterrupted })
	if run.Status.Phase != agentsv1alpha1.RunPhaseFailed || !apimeta.IsStatusConditionTrue(run.Status.Conditions, agentsv1alpha1.ConditionDeadlineExceeded) {
		t.Errorf("status = %+v", run.Status)
	}
}
