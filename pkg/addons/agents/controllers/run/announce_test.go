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
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
)

// countingStore counts the calls a finished Run costs.
type countingStore struct {
	store.Store
	calls atomic.Int32
}

func (s *countingStore) GetRunOptions(ctx context.Context, cluster, run string) (store.RunOptions, bool, error) {
	s.calls.Add(1)
	return s.Store.GetRunOptions(ctx, cluster, run)
}
func (s *countingStore) DeleteRunOptions(ctx context.Context, cluster, run string) error {
	s.calls.Add(1)
	return s.Store.DeleteRunOptions(ctx, cluster, run)
}
func (s *countingStore) DeleteRunInput(ctx context.Context, cluster, run string) error {
	s.calls.Add(1)
	return s.Store.DeleteRunInput(ctx, cluster, run)
}

// finished is a Run that ended, whose answer goes to a channel the agent
// names and that is not there: an attempt to post it fails.
func finished(t *testing.T, status agentsv1alpha1.RunStatus) (*Reconciler, client.Client, *countingStore) {
	t.Helper()
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{Channels: []agentsv1alpha1.AgentChannel{{Name: "main", ChannelRef: agentsv1alpha1.LocalObjectReference{Name: "gone"}, Primary: true}}}}
	at := metav1.NewTime(time.Now().Add(-time.Minute))
	status.Phase, status.FinishedAt = agentsv1alpha1.RunPhaseSucceeded, &at
	status.Turn = &agentsv1alpha1.RunTurnRef{SessionID: "s", TurnID: "t"}
	status.Output = "the answer"
	run := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: "old", Finalizers: []string{agentsv1alpha1.RunFinalizer}},
		Spec:   agentsv1alpha1.RunSpec{AgentRef: "helper", Delivery: &agentsv1alpha1.RunDelivery{Kind: agentsv1alpha1.DeliverySchedule, SourceName: "daily"}},
		Status: status}
	c := fakes.Client(agent, run)
	s := &countingStore{Store: memory.New()}
	return &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Engine: &fakeEngine{}}, c, s
}

// A Run an earlier version delivered (status.delivered, no Delivered
// condition) is not posted again on upgrade; it is announced once and then
// costs no store call on any later reconcile.
func TestAnAlreadyDeliveredRunIsNotPostedAgain(t *testing.T) {
	r, c, s := finished(t, agentsv1alpha1.RunStatus{Delivered: true})
	run := reconcileRun(t, r, c, "old")
	if cond := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionDelivered); cond != nil {
		t.Errorf("a delivered run was posted again: %+v", cond)
	}
	if !apimeta.IsStatusConditionTrue(run.Status.Conditions, agentsv1alpha1.ConditionAnnounced) {
		t.Fatalf("not announced: %+v", run.Status.Conditions)
	}
	before := s.calls.Load()
	for range 3 {
		reconcileRun(t, r, c, "old")
	}
	if n := s.calls.Load() - before; n != 0 {
		t.Errorf("an announced run cost %d store calls", n)
	}
}

// A claim found unsettled is an attempt that may have been sent: it is given
// up on, not sent again.
func TestAnUnsettledClaimIsNotSentAgain(t *testing.T) {
	r, c, _ := finished(t, agentsv1alpha1.RunStatus{Conditions: []metav1.Condition{{
		Type: agentsv1alpha1.ConditionDelivered, Status: metav1.ConditionFalse, Reason: agentsv1alpha1.ReasonDelivering, LastTransitionTime: metav1.Now()}}})
	run := reconcileRun(t, r, c, "old")
	cond := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionDelivered)
	if cond == nil || cond.Reason != agentsv1alpha1.ReasonDeliveryFailed || run.Status.Delivered {
		t.Errorf("Delivered = %+v", cond)
	}
}

// An attempt is claimed against the version read: a stale read conflicts
// and sends nothing.
func TestAStaleReadSendsNothing(t *testing.T) {
	r, c, _ := finished(t, agentsv1alpha1.RunStatus{})
	stale := &agentsv1alpha1.Run{}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "old"}, stale)
	fresh := stale.DeepCopy()
	fresh.Labels = map[string]string{"touched": "yes"}
	if err := c.Update(context.Background(), fresh); err != nil {
		t.Fatal(err)
	}
	p := &engine.Projector{Own: r.Store}
	if _, err := p.Announce(context.Background(), c, fakes.Cluster, stale); !apierrors.IsConflict(err) {
		t.Fatalf("announcing from a stale read: %v, want a conflict", err)
	}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "old"}, fresh)
	if cond := apimeta.FindStatusCondition(fresh.Status.Conditions, agentsv1alpha1.ConditionDelivered); cond != nil {
		t.Errorf("a stale read sent: %+v", cond)
	}
}
