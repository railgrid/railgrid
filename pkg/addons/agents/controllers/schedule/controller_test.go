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
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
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

// A fire whose Run could not be created is claimed all the same, and its
// Run is created again from status.lastRunName by the next reconcile, with
// backoff (an error), until it is; RunCreated says which fire's Run exists.
func TestAMissedFiresRunIsCreatedAgain(t *testing.T) {
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "daily", UID: "sched-uid", Generation: 1},
		Spec:       agentsv1alpha1.ScheduleSpec{AgentRef: "helper", Type: agentsv1alpha1.ScheduleTypeCron, Schedule: "* * * * *", Task: "summarize the news"},
	}
	refuse := true
	c := interceptRuns(fakes.Client(agent(), sched), &refuse)
	clock := now
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: memory.New(), Now: func() time.Time { return clock }}
	req := mcreconcile.Request{ClusterName: fakes.Cluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "daily"}}}
	reconcileOnce(t, r, "daily")
	clock = now.Add(time.Minute)
	if _, err := r.Reconcile(context.Background(), req); err == nil {
		t.Fatal("a fire whose Run was refused reconciled without an error to back off on")
	}
	got := &agentsv1alpha1.Schedule{}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "daily"}, got)
	cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionRunCreated)
	if got.Status.LastRunName == "" || cond == nil || cond.Status != metav1.ConditionFalse {
		t.Fatalf("after a refused create: lastRunName %q, RunCreated %+v", got.Status.LastRunName, cond)
	}

	refuse = false
	clock = clock.Add(5 * time.Second)
	reconcileOnce(t, r, "daily")
	_ = c.Get(context.Background(), client.ObjectKey{Name: "daily"}, got)
	cond = apimeta.FindStatusCondition(got.Status.Conditions, ConditionRunCreated)
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Message != got.Status.LastRunName {
		t.Errorf("RunCreated = %+v", cond)
	}
	if err := c.Get(context.Background(), client.ObjectKey{Name: got.Status.LastRunName}, &agentsv1alpha1.Run{}); err != nil {
		t.Errorf("the missed fire's Run: %v", err)
	}
}

// interceptRuns refuses to create Runs while *refuse is set.
func interceptRuns(c client.WithWatch, refuse *bool) client.WithWatch {
	return interceptor.NewClient(c, interceptor.Funcs{
		Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*agentsv1alpha1.Run); ok && *refuse {
				return errors.New("kcp is away")
			}
			return cl.Create(ctx, obj, opts...)
		},
	})
}

// A fire whose Run of the name is being deleted is not created: RunCreated
// says so and the reconcile backs off, so the fire is created once the old
// Run is gone.
func TestAFireOnATerminatingRunIsNotCreated(t *testing.T) {
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "daily", UID: "sched-uid", Generation: 1},
		Spec:       agentsv1alpha1.ScheduleSpec{AgentRef: "helper", Type: agentsv1alpha1.ScheduleTypeCron, Schedule: "* * * * *", Task: "summarize the news"},
	}
	c := fakes.Client(agent(), sched)
	clock := now
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: memory.New(), Now: func() time.Time { return clock }}
	reconcileOnce(t, r, "daily")
	clock = now.Add(time.Minute)
	dying := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: RunName("daily", clock), Finalizers: []string{agentsv1alpha1.RunFinalizer}},
		Spec: agentsv1alpha1.RunSpec{AgentRef: "helper"}}
	ctx := context.Background()
	if err := c.Create(ctx, dying); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, dying); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, mcreconcile.Request{ClusterName: fakes.Cluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "daily"}}}); err == nil {
		t.Fatal("a fire on a terminating run reconciled as created")
	}
	got := &agentsv1alpha1.Schedule{}
	_ = c.Get(ctx, client.ObjectKey{Name: "daily"}, got)
	if cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionRunCreated); cond == nil || cond.Status != metav1.ConditionFalse {
		t.Errorf("RunCreated = %+v", cond)
	}
}

func TestScheduleForwardsAndValidatesSessionSettings(t *testing.T) {
	ctx := context.Background()
	bad := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "bad-session", UID: "bad-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AgentRef: "helper", Type: agentsv1alpha1.ScheduleTypeCron, Schedule: "* * * * *", Task: "x",
			Session: &agentsv1alpha1.RunSessionSettings{Folder: "Ops", Project: "app-1"},
		},
	}
	c := fakes.Client(agent(), bad)
	clock := now
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: memory.New(), Now: func() time.Time { return clock }}
	reconcileOnce(t, r, "bad-session")
	_ = c.Get(ctx, client.ObjectKey{Name: "bad-session"}, bad)
	if v := apimeta.FindStatusCondition(bad.Status.Conditions, agentsv1alpha1.ConditionValidated); v == nil || v.Status != metav1.ConditionFalse || v.Reason != agentsv1alpha1.ReasonInvalidSpec {
		t.Errorf("mutual exclusion Validated = %+v, want False InvalidSpec", v)
	}

	good := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "good-session", UID: "good-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AgentRef: "helper", Type: agentsv1alpha1.ScheduleTypeCron, Schedule: "* * * * *", Task: "digest",
			Session: &agentsv1alpha1.RunSessionSettings{Title: "Morning Digest", Folder: "Ops"},
		},
	}
	_ = c.Create(ctx, good)
	reconcileOnce(t, r, "good-session")
	clock = clock.Add(time.Minute)
	reconcileOnce(t, r, "good-session")
	_ = c.Get(ctx, client.ObjectKey{Name: "good-session"}, good)
	run := &agentsv1alpha1.Run{}
	if err := c.Get(ctx, client.ObjectKey{Name: good.Status.LastRunName}, run); err != nil {
		t.Fatal(err)
	}
	if run.Spec.Session == nil || run.Spec.Session.Title != "Morning Digest" || run.Spec.Session.Folder != "Ops" {
		t.Errorf("forwarded run.Spec.Session = %+v", run.Spec.Session)
	}
}

func TestScheduleValidatesEdgeWorkspaceRuntime(t *testing.T) {
	ctx := context.Background()
	nonHarness := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "ew-non-harness", UID: "ew-nh-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AgentRef: "helper", Type: agentsv1alpha1.ScheduleTypeCron, Schedule: "* * * * *", Task: "x",
			Session: &agentsv1alpha1.RunSessionSettings{
				EdgeWorkspace: &agentsv1alpha1.RunEdgeWorkspaceSettings{PrimaryFolderID: "railgrid"},
			},
		},
	}
	harnessAgent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "coder", UID: "coder-uid"},
		Spec:       agentsv1alpha1.AgentSpec{Runtime: agentsv1alpha1.AgentRuntime{Harness: &agentsv1alpha1.AgentHarnessRuntime{}}},
	}
	harnessSched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "ew-harness", UID: "ew-h-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AgentRef: "coder", Type: agentsv1alpha1.ScheduleTypeCron, Schedule: "* * * * *", Task: "x",
			Session: &agentsv1alpha1.RunSessionSettings{
				EdgeWorkspace: &agentsv1alpha1.RunEdgeWorkspaceSettings{PrimaryFolderID: "railgrid"},
			},
		},
	}
	c := fakes.Client(agent(), harnessAgent, nonHarness, harnessSched)
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: memory.New(), Now: func() time.Time { return now }}
	reconcileOnce(t, r, "ew-non-harness")
	_ = c.Get(ctx, client.ObjectKey{Name: "ew-non-harness"}, nonHarness)
	if v := apimeta.FindStatusCondition(nonHarness.Status.Conditions, agentsv1alpha1.ConditionValidated); v == nil || v.Status != metav1.ConditionFalse || v.Reason != agentsv1alpha1.ReasonInvalidSpec {
		t.Errorf("non-harness edgeWorkspace Validated = %+v, want False InvalidSpec", v)
	}
	reconcileOnce(t, r, "ew-harness")
	_ = c.Get(ctx, client.ObjectKey{Name: "ew-harness"}, harnessSched)
	if v := apimeta.FindStatusCondition(harnessSched.Status.Conditions, agentsv1alpha1.ConditionValidated); v == nil || v.Status != metav1.ConditionTrue {
		t.Errorf("harness edgeWorkspace Validated = %+v, want True", v)
	}
}

type recordedVerbInvoker struct {
	mu      sync.Mutex
	calls   []VerbInvokeRequest
	handler func(req VerbInvokeRequest) (VerbInvokeResult, error)
}

func (f *recordedVerbInvoker) Invoke(_ context.Context, req VerbInvokeRequest) (VerbInvokeResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		return h(req)
	}
	return VerbInvokeResult{StatusCode: http.StatusOK, Message: "HTTP 200"}, nil
}

func (f *recordedVerbInvoker) Calls() []VerbInvokeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]VerbInvokeRequest(nil), f.calls...)
}

func addonVerbTarget() *agentsv1alpha1.ScheduleAddonVerbTarget {
	return &agentsv1alpha1.ScheduleAddonVerbTarget{
		Group:    "crm.acme.io",
		Resource: "syncjobs",
		Name:     "nightly",
		Verb:     "sync",
		Input:    &apiextensionsv1.JSON{Raw: []byte(`{"batchSize":100}`)},
	}
}

func TestAddonVerbCronArmsThenFires(t *testing.T) {
	ctx := context.Background()
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "crm-sync", UID: "sched-verb-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AddonVerb: addonVerbTarget(),
			Type:      agentsv1alpha1.ScheduleTypeCron,
			Schedule:  "* * * * *",
		},
	}
	c := fakes.Client(sched)
	invoker := &recordedVerbInvoker{}
	clock := now
	r := &Reconciler{Manager: fakes.Manager{C: c}, VerbInvoker: invoker, Now: func() time.Time { return clock }}

	// First reconcile creates the schedule's dedicated ServiceAccount, arms NextRun, and does not fire.
	res := reconcileOnce(t, r, "crm-sync")
	if res.RequeueAfter != 30*time.Second {
		t.Fatalf("armed schedule requeues after %v, want 30s", res.RequeueAfter)
	}
	if len(invoker.Calls()) != 0 {
		t.Fatalf("armed schedule should not invoke verb yet, got %d calls", len(invoker.Calls()))
	}

	got := &agentsv1alpha1.Schedule{}
	if err := c.Get(ctx, client.ObjectKey{Name: "crm-sync"}, got); err != nil {
		t.Fatal(err)
	}
	wantSA := ServiceAccountName(sched)
	if got.Status.ServiceAccount == nil || got.Status.ServiceAccount.Namespace != workloadidentity.Namespace || got.Status.ServiceAccount.Name != wantSA {
		t.Fatalf("status.serviceAccount = %+v, want %s/%s", got.Status.ServiceAccount, workloadidentity.Namespace, wantSA)
	}
	var sa corev1.ServiceAccount
	if err := c.Get(ctx, client.ObjectKey{Namespace: workloadidentity.Namespace, Name: wantSA}, &sa); err != nil {
		t.Fatalf("dedicated ServiceAccount not created: %v", err)
	}
	if sa.Labels[workloadidentity.OwnerLabel] != agentsv1alpha1.Owner {
		t.Errorf("ServiceAccount labels = %v, want %s=%s", sa.Labels, workloadidentity.OwnerLabel, agentsv1alpha1.Owner)
	}
	if len(sa.OwnerReferences) != 1 || sa.OwnerReferences[0].UID != sched.UID {
		t.Errorf("ServiceAccount ownerReferences = %+v, want Schedule UID %s", sa.OwnerReferences, sched.UID)
	}

	// Past NextRun: claims and invokes the add-on verb once with fireID as Idempotency-Key.
	clock = now.Add(time.Minute)
	res = reconcileOnce(t, r, "crm-sync")
	if res.RequeueAfter != 30*time.Second {
		t.Errorf("after fire requeues after %v, want 30s", res.RequeueAfter)
	}
	calls := invoker.Calls()
	if len(calls) != 1 {
		t.Fatalf("expected 1 verb call, got %d", len(calls))
	}
	if err := c.Get(ctx, client.ObjectKey{Name: "crm-sync"}, got); err != nil {
		t.Fatal(err)
	}
	if calls[0].Cluster != fakes.Cluster || calls[0].FireID != got.Status.LastRunName {
		t.Errorf("call cluster/fireID = %q/%q, want %q/%q", calls[0].Cluster, calls[0].FireID, fakes.Cluster, got.Status.LastRunName)
	}
	if calls[0].ServiceAccount.Name != wantSA || calls[0].ServiceAccount.Namespace != workloadidentity.Namespace {
		t.Errorf("call serviceAccount = %+v, want %s/%s", calls[0].ServiceAccount, workloadidentity.Namespace, wantSA)
	}
	if calls[0].Target.Group != "crm.acme.io" || calls[0].Target.Resource != "syncjobs" || calls[0].Target.Name != "nightly" || calls[0].Target.Verb != "sync" {
		t.Errorf("call target = %+v", calls[0].Target)
	}
	if string(calls[0].Target.Input.Raw) != `{"batchSize":100}` {
		t.Errorf("call input = %s", string(calls[0].Target.Input.Raw))
	}
	if got.Status.LastVerbStatus == nil || got.Status.LastVerbStatus.Outcome != agentsv1alpha1.ScheduleVerbOutcomeSucceeded ||
		got.Status.LastVerbStatus.FireID != got.Status.LastRunName || got.Status.LastVerbStatus.StatusCode != http.StatusOK ||
		got.Status.LastVerbStatus.Attempts != 1 {
		t.Errorf("lastVerbStatus = %+v", got.Status.LastVerbStatus)
	}
	cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionVerbInvoked)
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Reason != agentsv1alpha1.ReasonInvoked {
		t.Errorf("VerbInvoked = %+v, want True Invoked", cond)
	}

	// No Run objects were created.
	var runs agentsv1alpha1.RunList
	_ = c.List(ctx, &runs)
	if len(runs.Items) != 0 {
		t.Errorf("addonVerb schedule created %d Runs, want 0", len(runs.Items))
	}

	// Reconciling the same instant again changes nothing (fire already claimed & settled).
	reconcileOnce(t, r, "crm-sync")
	if len(invoker.Calls()) != 1 {
		t.Errorf("got %d calls after repeat reconcile, want 1", len(invoker.Calls()))
	}
}

func TestAddonVerbWakeupFiresOnce(t *testing.T) {
	ctx := context.Background()
	at := metav1.NewTime(now.Add(-time.Second))
	target := addonVerbTarget()
	target.ServiceAccountRef = "crm-worker"
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: workloadidentity.Namespace,
			Name:      "crm-worker",
			Labels:    map[string]string{workloadidentity.OwnerLabel: agentsv1alpha1.Owner},
		},
	}
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "one-shot-sync", UID: "wakeup-verb-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AddonVerb: target,
			Type:      agentsv1alpha1.ScheduleTypeWakeup,
			RunAt:     &at,
		},
	}
	c := fakes.Client(sa, sched)
	invoker := &recordedVerbInvoker{}
	r := &Reconciler{Manager: fakes.Manager{C: c}, VerbInvoker: invoker, Now: func() time.Time { return now }}

	if res := reconcileOnce(t, r, "one-shot-sync"); res.RequeueAfter != 0 {
		t.Errorf("fired wakeup requeues after %v, want 0", res.RequeueAfter)
	}
	if len(invoker.Calls()) != 1 {
		t.Fatalf("expected 1 call, got %d", len(invoker.Calls()))
	}
	if invoker.Calls()[0].ServiceAccount.Name != "crm-worker" {
		t.Errorf("serviceAccount = %+v, want crm-worker", invoker.Calls()[0].ServiceAccount)
	}

	// Reconciling again must not re-fire.
	reconcileOnce(t, r, "one-shot-sync")
	if len(invoker.Calls()) != 1 {
		t.Errorf("wakeup fired %d times, want 1", len(invoker.Calls()))
	}
	got := &agentsv1alpha1.Schedule{}
	_ = c.Get(ctx, client.ObjectKey{Name: "one-shot-sync"}, got)
	if got.Status.NextRun != nil {
		t.Errorf("wakeup nextRun = %v, want nil", got.Status.NextRun)
	}
}

func TestAddonVerbSuspendedDoesNotFire(t *testing.T) {
	at := metav1.NewTime(now.Add(-time.Minute))
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "paused-verb", UID: "paused-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AddonVerb: addonVerbTarget(),
			Type:      agentsv1alpha1.ScheduleTypeWakeup,
			RunAt:     &at,
			Suspend:   true,
		},
	}
	c := fakes.Client(sched)
	invoker := &recordedVerbInvoker{}
	r := &Reconciler{Manager: fakes.Manager{C: c}, VerbInvoker: invoker, Now: func() time.Time { return now }}

	res := reconcileOnce(t, r, "paused-verb")
	if res.RequeueAfter != 0 {
		t.Errorf("suspended schedule requeues after %v, want 0", res.RequeueAfter)
	}
	if len(invoker.Calls()) != 0 {
		t.Fatalf("suspended schedule invoked verb %d times, want 0", len(invoker.Calls()))
	}
	got := &agentsv1alpha1.Schedule{}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "paused-verb"}, got)
	if got.Status.ServiceAccount == nil || got.Status.ServiceAccount.Name == "" {
		t.Errorf("suspended addonVerb schedule should still record status.serviceAccount for RBAC setup, got %+v", got.Status.ServiceAccount)
	}
}

func TestAddonVerbLeaderFailoverConflictNeverDoubleFires(t *testing.T) {
	ctx := context.Background()
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "ha-sync", UID: "ha-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AddonVerb: addonVerbTarget(),
			Type:      agentsv1alpha1.ScheduleTypeCron,
			Schedule:  "* * * * *",
		},
	}
	base := fakes.Client(sched)
	conflictClaim := false
	c := interceptor.NewClient(base, interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, cl client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if sub == "status" && conflictClaim {
				return apierrors.NewConflict(schema.GroupResource{Group: agentsv1alpha1.GroupName, Resource: "schedules"}, obj.GetName(), errors.New("stale resourceVersion"))
			}
			return cl.SubResource(sub).Update(ctx, obj, opts...)
		},
	})
	invoker := &recordedVerbInvoker{}
	clock := now
	r := &Reconciler{Manager: fakes.Manager{C: c}, VerbInvoker: invoker, Now: func() time.Time { return clock }}

	// Arm NextRun.
	reconcileOnce(t, r, "ha-sync")

	// Simulate losing the optimistic-concurrency claim to another leader.
	conflictClaim = true
	clock = now.Add(time.Minute)
	res, err := r.Reconcile(ctx, mcreconcile.Request{
		ClusterName: fakes.Cluster,
		Request:     reconcile.Request{NamespacedName: types.NamespacedName{Name: "ha-sync"}},
	})
	if err != nil {
		t.Fatalf("conflict on claim should return nil error, got %v", err)
	}
	if res.RequeueAfter != 0 {
		t.Errorf("conflict on claim requeued after %v, want 0", res.RequeueAfter)
	}
	if len(invoker.Calls()) != 0 {
		t.Fatalf("lost claim must never invoke verb, got %d calls", len(invoker.Calls()))
	}

	// Simulate a leader that won the claim and crashed before invoking/recording LastVerbStatus:
	// the next leader invokes with the claimed LastRunName as Idempotency-Key.
	conflictClaim = false
	got := &agentsv1alpha1.Schedule{}
	_ = base.Get(ctx, client.ObjectKey{Name: "ha-sync"}, got)
	claimedID := RunName("ha-sync", clock)
	got.Status.LastRun = &metav1.Time{Time: clock}
	got.Status.LastRunName = claimedID
	got.Status.ObservedGeneration = got.Generation
	got.Status.NextRun = &metav1.Time{Time: clock.Truncate(time.Minute).Add(time.Minute)}
	if err := base.Status().Update(ctx, got); err != nil {
		t.Fatal(err)
	}

	clock = clock.Add(5 * time.Second)
	reconcileOnce(t, r, "ha-sync")
	calls := invoker.Calls()
	if len(calls) != 1 || calls[0].FireID != claimedID {
		t.Fatalf("failover recovery calls = %+v, want 1 call with FireID %q", calls, claimedID)
	}
}

func TestAddonVerbTransient5xxRetriesWithSameIdempotencyKey(t *testing.T) {
	ctx := context.Background()
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "retry-sync", UID: "retry-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AddonVerb: addonVerbTarget(),
			Type:      agentsv1alpha1.ScheduleTypeCron,
			Schedule:  "*/5 * * * *",
		},
	}
	c := fakes.Client(sched)
	attempt := 0
	invoker := &recordedVerbInvoker{
		handler: func(req VerbInvokeRequest) (VerbInvokeResult, error) {
			attempt++
			switch attempt {
			case 1:
				return VerbInvokeResult{StatusCode: http.StatusServiceUnavailable, ErrorCode: "unavailable", Message: "sync: HTTP 503: backend busy", Retryable: true}, errors.New("backend busy")
			case 2:
				return VerbInvokeResult{StatusCode: http.StatusConflict, ErrorCode: "locked", Message: "sync: HTTP 409 (locked): retry later", Retryable: true}, errors.New("locked")
			default:
				return VerbInvokeResult{StatusCode: http.StatusOK, Message: "HTTP 200"}, nil
			}
		},
	}
	clock := now
	r := &Reconciler{Manager: fakes.Manager{C: c}, VerbInvoker: invoker, Now: func() time.Time { return clock }}
	req := mcreconcile.Request{ClusterName: fakes.Cluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "retry-sync"}}}

	// Arm NextRun (09:05:00).
	reconcileOnce(t, r, "retry-sync")

	// Attempt 1 fails with 503 (transient).
	clock = now.Truncate(time.Minute).Add(5 * time.Minute)
	if _, err := r.Reconcile(ctx, req); err == nil {
		t.Fatal("expected error to trigger backoff retry on 503")
	}
	got := &agentsv1alpha1.Schedule{}
	_ = c.Get(ctx, client.ObjectKey{Name: "retry-sync"}, got)
	firstFireID := got.Status.LastRunName
	if got.Status.LastVerbStatus == nil || got.Status.LastVerbStatus.Outcome != agentsv1alpha1.ScheduleVerbOutcomeRetrying ||
		got.Status.LastVerbStatus.Attempts != 1 || got.Status.LastVerbStatus.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("after 503 lastVerbStatus = %+v", got.Status.LastVerbStatus)
	}
	cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionVerbInvoked)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != agentsv1alpha1.ReasonRetrying {
		t.Fatalf("after 503 VerbInvoked = %+v, want False Retrying", cond)
	}

	// Attempt 2 fails with 409 retryable:true -> still retrying with same Idempotency-Key.
	clock = clock.Add(10 * time.Second)
	if _, err := r.Reconcile(ctx, req); err == nil {
		t.Fatal("expected error to trigger backoff retry on retryable:true")
	}

	// Attempt 3 succeeds -> same Idempotency-Key, Attempts=3, ConditionVerbInvoked=True.
	clock = clock.Add(20 * time.Second)
	res, err := r.Reconcile(ctx, req)
	if err != nil {
		t.Fatalf("retry success returned error: %v", err)
	}
	if res.RequeueAfter == 0 {
		t.Errorf("expected RequeueAfter for next cron fire after retry succeeded")
	}
	calls := invoker.Calls()
	if len(calls) != 3 {
		t.Fatalf("expected 3 attempts, got %d", len(calls))
	}
	for i, call := range calls {
		if call.FireID != firstFireID {
			t.Errorf("attempt %d FireID = %q, want %q (Idempotency-Key must be reused)", i+1, call.FireID, firstFireID)
		}
	}
	_ = c.Get(ctx, client.ObjectKey{Name: "retry-sync"}, got)
	if got.Status.LastVerbStatus.Outcome != agentsv1alpha1.ScheduleVerbOutcomeSucceeded || got.Status.LastVerbStatus.Attempts != 3 {
		t.Errorf("final lastVerbStatus = %+v, want Succeeded with 3 attempts", got.Status.LastVerbStatus)
	}
	cond = apimeta.FindStatusCondition(got.Status.Conditions, ConditionVerbInvoked)
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Reason != agentsv1alpha1.ReasonInvoked {
		t.Errorf("final VerbInvoked = %+v, want True Invoked", cond)
	}

	// Reconciling again before next fire does not invoke again.
	reconcileOnce(t, r, "retry-sync")
	if len(invoker.Calls()) != 3 {
		t.Errorf("unexpected extra calls after success: got %d", len(invoker.Calls()))
	}
}

func TestAddonVerbRetryWindowExpiryMovesOn(t *testing.T) {
	ctx := context.Background()
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "expire-sync", UID: "expire-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AddonVerb: addonVerbTarget(),
			Type:      agentsv1alpha1.ScheduleTypeCron,
			Schedule:  "0 */2 * * *",
		},
	}
	c := fakes.Client(sched)
	invoker := &recordedVerbInvoker{
		handler: func(VerbInvokeRequest) (VerbInvokeResult, error) {
			return VerbInvokeResult{StatusCode: http.StatusBadGateway, Message: "sync: HTTP 502", Retryable: true}, errors.New("bad gateway")
		},
	}
	clock := now
	r := &Reconciler{Manager: fakes.Manager{C: c}, VerbInvoker: invoker, Now: func() time.Time { return clock }}
	req := mcreconcile.Request{ClusterName: fakes.Cluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "expire-sync"}}}

	// Arm NextRun (10:00:00).
	reconcileOnce(t, r, "expire-sync")

	// Fire at 10:00:00 -> fails with 502 (Retrying).
	clock = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if _, err := r.Reconcile(ctx, req); err == nil {
		t.Fatal("expected retryable error on 502")
	}

	// Past fireRetryWindow (11:05:00), before NextRun (12:00:00): stops retrying old fire,
	// transitions Retrying -> Failed (ReasonInvocationFailed), and waits for NextRun.
	clock = clock.Add(fireRetryWindow + 5*time.Minute)
	res, err := r.Reconcile(ctx, req)
	if err != nil {
		t.Fatalf("after fireRetryWindow expected nil error, got %v", err)
	}
	if res.RequeueAfter == 0 {
		t.Errorf("expected RequeueAfter toward 12:00:00")
	}
	if len(invoker.Calls()) != 1 {
		t.Fatalf("stale fire past fireRetryWindow should not retry: got %d calls, want 1", len(invoker.Calls()))
	}
	got := &agentsv1alpha1.Schedule{}
	_ = c.Get(ctx, client.ObjectKey{Name: "expire-sync"}, got)
	if got.Status.LastVerbStatus == nil || got.Status.LastVerbStatus.Outcome != agentsv1alpha1.ScheduleVerbOutcomeFailed ||
		!strings.Contains(got.Status.LastVerbStatus.Message, "retry window expired") {
		t.Fatalf("expired lastVerbStatus = %+v, want Failed with retry window expired", got.Status.LastVerbStatus)
	}
	cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionVerbInvoked)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != agentsv1alpha1.ReasonInvocationFailed ||
		!strings.Contains(cond.Message, "retry window expired") {
		t.Fatalf("expired VerbInvoked = %+v, want False InvocationFailed (retry window expired)", cond)
	}
}

func TestAddonVerbWakeupRetryWindowExpiryTransitionsToFailed(t *testing.T) {
	ctx := context.Background()
	at := metav1.NewTime(now.Add(-time.Second))
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "expire-wakeup", UID: "expire-wakeup-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AddonVerb: addonVerbTarget(),
			Type:      agentsv1alpha1.ScheduleTypeWakeup,
			RunAt:     &at,
		},
	}
	c := fakes.Client(sched)
	invoker := &recordedVerbInvoker{
		handler: func(VerbInvokeRequest) (VerbInvokeResult, error) {
			return VerbInvokeResult{StatusCode: http.StatusServiceUnavailable, Message: "sync: HTTP 503", Retryable: true}, errors.New("unavailable")
		},
	}
	clock := now
	r := &Reconciler{Manager: fakes.Manager{C: c}, VerbInvoker: invoker, Now: func() time.Time { return clock }}
	req := mcreconcile.Request{ClusterName: fakes.Cluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "expire-wakeup"}}}

	if _, err := r.Reconcile(ctx, req); err == nil {
		t.Fatal("expected retryable error on 503")
	}

	// Past fireRetryWindow: wakeup must transition Retrying -> Failed instead of staying stuck.
	clock = clock.Add(fireRetryWindow + time.Minute)
	res, err := r.Reconcile(ctx, req)
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("after wakeup expiry: res=%+v err=%v, want zero requeue and nil err", res, err)
	}
	if len(invoker.Calls()) != 1 {
		t.Fatalf("expected 1 call, got %d", len(invoker.Calls()))
	}
	got := &agentsv1alpha1.Schedule{}
	_ = c.Get(ctx, client.ObjectKey{Name: "expire-wakeup"}, got)
	if got.Status.LastVerbStatus == nil || got.Status.LastVerbStatus.Outcome != agentsv1alpha1.ScheduleVerbOutcomeFailed ||
		!strings.Contains(got.Status.LastVerbStatus.Message, "retry window expired") {
		t.Fatalf("expired wakeup lastVerbStatus = %+v, want Failed with retry window expired", got.Status.LastVerbStatus)
	}
	cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionVerbInvoked)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != agentsv1alpha1.ReasonInvocationFailed {
		t.Fatalf("expired wakeup VerbInvoked = %+v, want False InvocationFailed", cond)
	}
}

func TestAddonVerbPermanent403And400DoNotRetry(t *testing.T) {
	cases := map[string]struct {
		result     VerbInvokeResult
		wantReason string
	}{
		"403 RBAC denial": {
			result: VerbInvokeResult{
				StatusCode: http.StatusForbidden,
				ErrorCode:  "Forbidden",
				Message:    `sync: HTTP 403 (Forbidden): syncjobs/sync is forbidden for system:serviceaccount:default:schedule-denied`,
				Retryable:  false,
			},
			wantReason: agentsv1alpha1.ReasonForbidden,
		},
		"400 bad request": {
			result: VerbInvokeResult{
				StatusCode: http.StatusBadRequest,
				ErrorCode:  "invalid_input",
				Message:    `sync: HTTP 400 (invalid_input): cursor is required`,
				Retryable:  false,
			},
			wantReason: agentsv1alpha1.ReasonBadRequest,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			sched := &agentsv1alpha1.Schedule{
				ObjectMeta: metav1.ObjectMeta{Name: "perm-fail", UID: "perm-uid", Generation: 1},
				Spec: agentsv1alpha1.ScheduleSpec{
					AddonVerb: addonVerbTarget(),
					Type:      agentsv1alpha1.ScheduleTypeCron,
					Schedule:  "0 * * * *",
				},
			}
			c := fakes.Client(sched)
			invoker := &recordedVerbInvoker{
				handler: func(VerbInvokeRequest) (VerbInvokeResult, error) {
					return tc.result, errors.New(tc.result.Message)
				},
			}
			clock := now
			r := &Reconciler{Manager: fakes.Manager{C: c}, VerbInvoker: invoker, Now: func() time.Time { return clock }}

			// Arm NextRun (10:00:00).
			reconcileOnce(t, r, "perm-fail")

			// Fire at 10:00:00 -> fails permanently without returning a reconcile error.
			clock = now.Truncate(time.Hour).Add(time.Hour)
			res := reconcileOnce(t, r, "perm-fail")
			if res.RequeueAfter == 0 {
				t.Errorf("cron schedule should still schedule next occurrence, got RequeueAfter=0")
			}

			got := &agentsv1alpha1.Schedule{}
			_ = c.Get(ctx, client.ObjectKey{Name: "perm-fail"}, got)
			cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionVerbInvoked)
			if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != tc.wantReason {
				t.Fatalf("VerbInvoked = %+v, want False %s", cond, tc.wantReason)
			}
			if !strings.Contains(cond.Message, got.Status.LastRunName) || !strings.Contains(cond.Message, tc.result.Message) {
				t.Errorf("VerbInvoked message = %q, want fireID and error detail", cond.Message)
			}
			if got.Status.LastVerbStatus == nil || got.Status.LastVerbStatus.Outcome != agentsv1alpha1.ScheduleVerbOutcomeFailed ||
				got.Status.LastVerbStatus.StatusCode != tc.result.StatusCode || got.Status.LastVerbStatus.Attempts != 1 {
				t.Errorf("lastVerbStatus = %+v", got.Status.LastVerbStatus)
			}

			// Reconciling again within fireRetryWindow must NOT retry the denied fire.
			clock = clock.Add(30 * time.Second)
			reconcileOnce(t, r, "perm-fail")
			if len(invoker.Calls()) != 1 {
				t.Fatalf("permanent failure retried: got %d calls, want 1", len(invoker.Calls()))
			}
		})
	}
}

func TestInvalidAddonVerbSpecsRejected(t *testing.T) {
	cases := map[string]struct {
		spec       agentsv1alpha1.ScheduleSpec
		wantReason string
	}{
		"neither agentRef nor addonVerb": {
			spec:       agentsv1alpha1.ScheduleSpec{Type: "cron", Schedule: "* * * * *", Task: "x"},
			wantReason: agentsv1alpha1.ReasonInvalidSpec,
		},
		"both agentRef and addonVerb": {
			spec:       agentsv1alpha1.ScheduleSpec{AgentRef: "helper", AddonVerb: addonVerbTarget(), Type: "cron", Schedule: "* * * * *", Task: "x"},
			wantReason: agentsv1alpha1.ReasonInvalidSpec,
		},
		"addonVerb heartbeat disallowed": {
			spec:       agentsv1alpha1.ScheduleSpec{AddonVerb: addonVerbTarget(), Type: "heartbeat", Schedule: "* * * * *", Checklist: "- x"},
			wantReason: agentsv1alpha1.ReasonInvalidSpec,
		},
		"addonVerb path traversal in name": {
			spec: agentsv1alpha1.ScheduleSpec{
				AddonVerb: &agentsv1alpha1.ScheduleAddonVerbTarget{
					Group: "crm.acme.io", Resource: "syncjobs", Name: "../other", Verb: "sync",
				},
				Type: "cron", Schedule: "* * * * *",
			},
			wantReason: agentsv1alpha1.ReasonInvalidSpec,
		},
		"addonVerb slash in verb": {
			spec: agentsv1alpha1.ScheduleSpec{
				AddonVerb: &agentsv1alpha1.ScheduleAddonVerbTarget{
					Group: "crm.acme.io", Resource: "syncjobs", Name: "nightly", Verb: "sync/all",
				},
				Type: "cron", Schedule: "* * * * *",
			},
			wantReason: agentsv1alpha1.ReasonInvalidSpec,
		},
		"addonVerb whitespace in group": {
			spec: agentsv1alpha1.ScheduleSpec{
				AddonVerb: &agentsv1alpha1.ScheduleAddonVerbTarget{
					Group: "crm.acme.io ", Resource: "syncjobs", Name: "nightly", Verb: "sync",
				},
				Type: "cron", Schedule: "* * * * *",
			},
			wantReason: agentsv1alpha1.ReasonInvalidSpec,
		},
		"addonVerb missing serviceAccountRef": {
			spec: agentsv1alpha1.ScheduleSpec{
				AddonVerb: &agentsv1alpha1.ScheduleAddonVerbTarget{
					Group: "crm.acme.io", Resource: "syncjobs", Name: "nightly", Verb: "sync", ServiceAccountRef: "missing-sa",
				},
				Type: "cron", Schedule: "* * * * *",
			},
			wantReason: agentsv1alpha1.ReasonNotFound,
		},
		"addonVerb bad cron": {
			spec: agentsv1alpha1.ScheduleSpec{
				AddonVerb: addonVerbTarget(),
				Type:      "cron",
				Schedule:  "every day",
			},
			wantReason: agentsv1alpha1.ReasonInvalidSpec,
		},
		"addonVerb bad timeZone": {
			spec: agentsv1alpha1.ScheduleSpec{
				AddonVerb: addonVerbTarget(),
				Type:      "cron",
				Schedule:  "0 * * * *",
				TimeZone:  "Mars/Olympus",
			},
			wantReason: agentsv1alpha1.ReasonInvalidSpec,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			sched := &agentsv1alpha1.Schedule{ObjectMeta: metav1.ObjectMeta{Name: "bad-verb", UID: "bad-uid", Generation: 1}, Spec: tc.spec}
			c := fakes.Client(agent(), sched)
			invoker := &recordedVerbInvoker{}
			r := &Reconciler{Manager: fakes.Manager{C: c}, Store: memory.New(), VerbInvoker: invoker, Now: func() time.Time { return now }}
			reconcileOnce(t, r, "bad-verb")

			got := &agentsv1alpha1.Schedule{}
			_ = c.Get(context.Background(), client.ObjectKey{Name: "bad-verb"}, got)
			v := apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionValidated)
			if v == nil || v.Status != metav1.ConditionFalse || v.Reason != tc.wantReason {
				t.Fatalf("Validated = %+v, want False %s", v, tc.wantReason)
			}
			if len(invoker.Calls()) != 0 {
				t.Errorf("invalid schedule invoked verb %d times, want 0", len(invoker.Calls()))
			}
			var runs agentsv1alpha1.RunList
			_ = c.List(context.Background(), &runs)
			if len(runs.Items) != 0 {
				t.Errorf("invalid schedule created %d runs, want 0", len(runs.Items))
			}
			// Invalid spec must not create a dedicated ServiceAccount.
			var sas corev1.ServiceAccountList
			_ = c.List(context.Background(), &sas)
			if len(sas.Items) != 0 {
				t.Errorf("invalid schedule created %d ServiceAccounts, want 0", len(sas.Items))
			}
		})
	}
}

func TestAgentRefScheduleKeepsVerbStatusUnset(t *testing.T) {
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "agent-only", UID: "agent-sched-uid", Generation: 1},
		Spec:       agentsv1alpha1.ScheduleSpec{AgentRef: "helper", Type: agentsv1alpha1.ScheduleTypeCron, Schedule: "* * * * *", Task: "check status"},
	}
	c := fakes.Client(agent(), sched)
	clock := now
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: memory.New(), Now: func() time.Time { return clock }}

	reconcileOnce(t, r, "agent-only")
	clock = now.Add(time.Minute)
	reconcileOnce(t, r, "agent-only")

	got := &agentsv1alpha1.Schedule{}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "agent-only"}, got)
	if got.Status.ServiceAccount != nil || got.Status.LastVerbStatus != nil {
		t.Errorf("agentRef schedule populated verb-only status fields: sa=%+v lastVerb=%+v", got.Status.ServiceAccount, got.Status.LastVerbStatus)
	}
	if cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionVerbInvoked); cond != nil {
		t.Errorf("agentRef schedule set VerbInvoked condition: %+v", cond)
	}
	if cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionRunCreated); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Errorf("agentRef schedule RunCreated = %+v, want True", cond)
	}
	var raw map[string]any
	b, _ := json.Marshal(got.Status)
	_ = json.Unmarshal(b, &raw)
	if _, ok := raw["lastVerbStatus"]; ok {
		t.Errorf("lastVerbStatus should be omitted in JSON for agentRef schedule")
	}
}

func TestAddonVerbServiceAccountRefRejectsHijackingAndUnlabelled(t *testing.T) {
	ctx := context.Background()
	at := metav1.NewTime(now.Add(-time.Second))

	cases := map[string]struct {
		sa        *corev1.ServiceAccount
		wantValid bool
	}{
		"standalone labelled SA allowed": {
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: workloadidentity.Namespace,
					Name:      "crm-worker",
					Labels:    map[string]string{workloadidentity.OwnerLabel: agentsv1alpha1.Owner},
				},
			},
			wantValid: true,
		},
		"own Schedule SA allowed": {
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: workloadidentity.Namespace,
					Name:      "schedule-own-sa",
					Labels:    map[string]string{workloadidentity.OwnerLabel: agentsv1alpha1.Owner},
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: agentsv1alpha1.SchemeGroupVersion.String(),
						Kind:       "Schedule",
						Name:       "sa-check",
						UID:        "this-sched-uid",
						Controller: ptr.To(true),
					}},
				},
			},
			wantValid: true,
		},
		"Agent-owned SA rejected": {
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: workloadidentity.Namespace,
					Name:      "agent-helper-abc123",
					Labels:    map[string]string{workloadidentity.OwnerLabel: agentsv1alpha1.Owner},
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: agentsv1alpha1.SchemeGroupVersion.String(),
						Kind:       "Agent",
						Name:       "helper",
						UID:        "agent-uid",
						Controller: ptr.To(true),
					}},
				},
			},
			wantValid: false,
		},
		"Project-owned SA rejected": {
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: workloadidentity.Namespace,
					Name:      "project-portal-def456",
					Labels:    map[string]string{workloadidentity.OwnerLabel: agentsv1alpha1.Owner},
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: "apps.ai.railgrid.ai/v1alpha1",
						Kind:       "Project",
						Name:       "portal",
						UID:        "project-uid",
						Controller: ptr.To(true),
					}},
				},
			},
			wantValid: false,
		},
		"other Schedule-owned SA rejected": {
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: workloadidentity.Namespace,
					Name:      "schedule-other-789abc",
					Labels:    map[string]string{workloadidentity.OwnerLabel: agentsv1alpha1.Owner},
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: agentsv1alpha1.SchemeGroupVersion.String(),
						Kind:       "Schedule",
						Name:       "other-sched",
						UID:        "other-sched-uid",
						Controller: ptr.To(true),
					}},
				},
			},
			wantValid: false,
		},
		"unlabelled SA rejected": {
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: workloadidentity.Namespace,
					Name:      "unlabelled-sa",
				},
			},
			wantValid: false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			target := addonVerbTarget()
			target.ServiceAccountRef = tc.sa.Name
			sched := &agentsv1alpha1.Schedule{
				ObjectMeta: metav1.ObjectMeta{Name: "sa-check", UID: "this-sched-uid", Generation: 1},
				Spec: agentsv1alpha1.ScheduleSpec{
					AddonVerb: target,
					Type:      agentsv1alpha1.ScheduleTypeWakeup,
					RunAt:     &at,
				},
			}
			c := fakes.Client(tc.sa, sched)
			invoker := &recordedVerbInvoker{}
			r := &Reconciler{Manager: fakes.Manager{C: c}, VerbInvoker: invoker, Now: func() time.Time { return now }}

			reconcileOnce(t, r, "sa-check")
			got := &agentsv1alpha1.Schedule{}
			_ = c.Get(ctx, client.ObjectKey{Name: "sa-check"}, got)
			v := apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionValidated)
			if tc.wantValid {
				if v == nil || v.Status != metav1.ConditionTrue {
					t.Fatalf("Validated = %+v, want True", v)
				}
				if len(invoker.Calls()) != 1 {
					t.Fatalf("expected 1 verb call, got %d", len(invoker.Calls()))
				}
			} else {
				if v == nil || v.Status != metav1.ConditionFalse || v.Reason != agentsv1alpha1.ReasonInvalidSpec {
					t.Fatalf("Validated = %+v, want False InvalidSpec", v)
				}
				if len(invoker.Calls()) != 0 {
					t.Fatalf("rejected SA must never invoke verb, got %d calls", len(invoker.Calls()))
				}
			}
		})
	}
}

func TestAddonVerbServiceAccountRefForbiddenSetsValidatedFalse(t *testing.T) {
	ctx := context.Background()
	target := addonVerbTarget()
	target.ServiceAccountRef = "restricted-sa"
	sched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "forbid-sa", UID: "forbid-sa-uid", Generation: 1},
		Spec: agentsv1alpha1.ScheduleSpec{
			AddonVerb: target,
			Type:      agentsv1alpha1.ScheduleTypeCron,
			Schedule:  "0 * * * *",
		},
	}
	base := fakes.Client(sched)
	c := interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.ServiceAccount); ok && key.Name == "restricted-sa" {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "serviceaccounts"}, key.Name, errors.New("selector does not match"))
			}
			return cl.Get(ctx, key, obj, opts...)
		},
	})
	invoker := &recordedVerbInvoker{}
	r := &Reconciler{Manager: fakes.Manager{C: c}, VerbInvoker: invoker, Now: func() time.Time { return now }}

	// Must settle Validated=False (Forbidden) with nil reconcile error (no endless requeue).
	res := reconcileOnce(t, r, "forbid-sa")
	if res.RequeueAfter != 0 {
		t.Errorf("forbidden SA requeued after %v, want 0", res.RequeueAfter)
	}
	got := &agentsv1alpha1.Schedule{}
	_ = base.Get(ctx, client.ObjectKey{Name: "forbid-sa"}, got)
	v := apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionValidated)
	if v == nil || v.Status != metav1.ConditionFalse || v.Reason != agentsv1alpha1.ReasonForbidden {
		t.Fatalf("Validated = %+v, want False Forbidden", v)
	}
	if len(invoker.Calls()) != 0 {
		t.Fatalf("forbidden SA invoked verb %d times, want 0", len(invoker.Calls()))
	}
}

func TestSwitchingAddonVerbToAgentRefDoesNotSpuriouslyFireRun(t *testing.T) {
	for _, bumpGeneration := range []bool{true, false} {
		name := "same-generation"
		if bumpGeneration {
			name = "bumped-generation"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			sched := &agentsv1alpha1.Schedule{
				ObjectMeta: metav1.ObjectMeta{Name: "switched", UID: "switch-uid", Generation: 1},
				Spec: agentsv1alpha1.ScheduleSpec{
					AddonVerb: addonVerbTarget(),
					Type:      agentsv1alpha1.ScheduleTypeCron,
					Schedule:  "* * * * *",
				},
			}
			c := fakes.Client(agent(), sched)
			invoker := &recordedVerbInvoker{}
			clock := now
			r := &Reconciler{Manager: fakes.Manager{C: c}, Store: memory.New(), VerbInvoker: invoker, Now: func() time.Time { return clock }}

			// Arm and fire addonVerb once at 09:01:00.
			reconcileOnce(t, r, "switched")
			clock = now.Add(time.Minute)
			reconcileOnce(t, r, "switched")
			if len(invoker.Calls()) != 1 {
				t.Fatalf("expected 1 verb call, got %d", len(invoker.Calls()))
			}

			// Edit the schedule 5 minutes later (within fireRetryWindow) from addonVerb to
			// agentRef with a future schedule ("0 12 * * *"). Must NOT fire a spurious Run.
			got := &agentsv1alpha1.Schedule{}
			if err := c.Get(ctx, client.ObjectKey{Name: "switched"}, got); err != nil {
				t.Fatal(err)
			}
			if bumpGeneration {
				got.Generation++
			}
			got.Spec.AddonVerb = nil
			got.Spec.AgentRef = "helper"
			got.Spec.Schedule = "0 12 * * *"
			got.Spec.Task = "noon summary"
			if err := c.Update(ctx, got); err != nil {
				t.Fatal(err)
			}

			if bumpGeneration {
				// Past old NextRun (09:02:00) within fireRetryWindow: generation bump
				// guards missed() and re-arms NextRun to 12:00:00 without firing.
				clock = clock.Add(5 * time.Minute)
			} else {
				// Before NextRun (09:02:00) within fireRetryWindow: even with same
				// generation, LastVerbStatus/ConditionVerbInvoked guards missed()
				// from treating the prior addonVerb LastRunName as a missed Run.
				clock = clock.Add(10 * time.Second)
			}
			reconcileOnce(t, r, "switched")

			var runs agentsv1alpha1.RunList
			if err := c.List(ctx, &runs); err != nil {
				t.Fatal(err)
			}
			if len(runs.Items) != 0 {
				t.Fatalf("switching addonVerb -> agentRef spuriously created %d Runs: %+v", len(runs.Items), runs.Items)
			}
		})
	}
}
