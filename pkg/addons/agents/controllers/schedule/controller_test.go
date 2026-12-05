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

package schedule

import (
	"context"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
)

var now = time.Date(2026, 12, 5, 9, 0, 30, 0, time.UTC)

func agent() *agentsv1alpha1.Agent {
	return &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"}}
}

func reconcileOnce(t *testing.T, r *Reconciler, name string) reconcile.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), mcreconcile.Request{ClusterName: fakes.Cluster,
		Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestCronArmsThenFiresARun(t *testing.T) {
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "daily", UID: "sched-uid", Generation: 1},
		Spec:       agentsv1alpha1.ScheduleSpec{AgentRef: "helper", Type: agentsv1alpha1.ScheduleTypeCron, Schedule: "* * * * *", Task: "summarize the news", ChannelRef: "news"},
	}
	c := fakes.Client(agent(), sched)
	s := memory.New()
	clock := now
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Now: func() time.Time { return clock }}

	// First sight arms the next fire and waits for it.
	if res := reconcileOnce(t, r, "daily"); res.RequeueAfter != 30*time.Second {
		t.Errorf("armed schedule requeues after %v, want 30s", res.RequeueAfter)
	}
	got := &agentsv1alpha1.Schedule{}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "daily"}, got)
	if got.Status.NextRun == nil || !got.Status.NextRun.Time.Equal(now.Truncate(time.Minute).Add(time.Minute)) {
		t.Fatalf("nextRun = %v", got.Status.NextRun)
	}
	// The channelRef names no channel of the agent: valid enough to run, and
	// said.
	if v := apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionValidated); v == nil || v.Status != metav1.ConditionFalse {
		t.Errorf("Validated = %+v, want False for the unknown channelRef", v)
	}

	// Past the fire time it fires: a Run owned by the agent, its input kept.
	clock = now.Add(time.Minute)
	reconcileOnce(t, r, "daily")
	_ = c.Get(context.Background(), client.ObjectKey{Name: "daily"}, got)
	if got.Status.LastRunName == "" {
		t.Fatal("no fire recorded")
	}
	run := &agentsv1alpha1.Run{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: got.Status.LastRunName}, run); err != nil {
		t.Fatalf("the fire's Run: %v", err)
	}
	if run.Spec.AgentRef != "helper" || run.Spec.Trigger != agentsv1alpha1.RunTriggerSchedule || run.Spec.SessionID != "schedule-sched-uid" {
		t.Errorf("run spec = %+v", run.Spec)
	}
	if d := run.Spec.Delivery; d == nil || d.Kind != agentsv1alpha1.DeliverySchedule || d.NotifyChannel != "news" {
		t.Errorf("run delivery = %+v", d)
	}
	if len(run.OwnerReferences) != 1 || run.OwnerReferences[0].UID != "agent-uid" {
		t.Errorf("run owners = %+v", run.OwnerReferences)
	}
	if input, ok, _ := s.GetRunInput(context.Background(), fakes.Cluster, run.Name); !ok || input != "summarize the news" {
		t.Errorf("run input = %q, %v", input, ok)
	}

	// The same instant again changes nothing: the fire is claimed.
	reconcileOnce(t, r, "daily")
	var list agentsv1alpha1.RunList
	_ = c.List(context.Background(), &list)
	if len(list.Items) != 1 {
		t.Errorf("%d runs after reconciling the claimed fire again", len(list.Items))
	}
}

func TestWakeupFiresOnce(t *testing.T) {
	at := metav1.NewTime(now.Add(-time.Second))
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "later", Generation: 1},
		Spec:       agentsv1alpha1.ScheduleSpec{AgentRef: "helper", Type: agentsv1alpha1.ScheduleTypeWakeup, RunAt: &at, Task: "check again"},
	}
	c := fakes.Client(agent(), sched)
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: memory.New(), Now: func() time.Time { return now }}
	if res := reconcileOnce(t, r, "later"); res.RequeueAfter != 0 {
		t.Errorf("a fired wakeup requeues after %v", res.RequeueAfter)
	}
	reconcileOnce(t, r, "later")
	var list agentsv1alpha1.RunList
	_ = c.List(context.Background(), &list)
	if len(list.Items) != 1 || list.Items[0].Spec.Trigger != agentsv1alpha1.RunTriggerWakeup {
		t.Errorf("runs = %+v, want one wakeup", list.Items)
	}
}

func TestInvalidScheduleSaysWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		spec   agentsv1alpha1.ScheduleSpec
		reason string
	}{
		"no agent":     {agentsv1alpha1.ScheduleSpec{AgentRef: "gone", Type: "cron", Schedule: "* * * * *", Task: "x"}, agentsv1alpha1.ReasonUnknownAgentRef},
		"no task":      {agentsv1alpha1.ScheduleSpec{AgentRef: "helper", Type: "cron", Schedule: "* * * * *"}, agentsv1alpha1.ReasonInvalidSpec},
		"bad cron":     {agentsv1alpha1.ScheduleSpec{AgentRef: "helper", Type: "cron", Schedule: "every day", Task: "x"}, agentsv1alpha1.ReasonInvalidSpec},
		"heartbeat":    {agentsv1alpha1.ScheduleSpec{AgentRef: "helper", Type: "heartbeat", Schedule: "* * * * *"}, agentsv1alpha1.ReasonInvalidSpec},
		"wakeup no at": {agentsv1alpha1.ScheduleSpec{AgentRef: "helper", Type: "wakeup", Task: "x"}, agentsv1alpha1.ReasonInvalidSpec},
	} {
		t.Run(name, func(t *testing.T) {
			sched := &agentsv1alpha1.Schedule{ObjectMeta: metav1.ObjectMeta{Name: "s", Generation: 1}, Spec: tc.spec}
			c := fakes.Client(agent(), sched)
			r := &Reconciler{Manager: fakes.Manager{C: c}, Store: memory.New(), Now: func() time.Time { return now }}
			reconcileOnce(t, r, "s")
			got := &agentsv1alpha1.Schedule{}
			_ = c.Get(context.Background(), client.ObjectKey{Name: "s"}, got)
			v := apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionValidated)
			if v == nil || v.Status != metav1.ConditionFalse || v.Reason != tc.reason {
				t.Errorf("Validated = %+v, want False %s", v, tc.reason)
			}
			var list agentsv1alpha1.RunList
			_ = c.List(context.Background(), &list)
			if len(list.Items) != 0 {
				t.Errorf("an invalid schedule fired %d runs", len(list.Items))
			}
		})
	}
}
