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

package runs_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
)

func helper() *agentsv1alpha1.Agent {
	return &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"}}
}

// A Run is created with its finalizer and the note that its input is
// stored, before the input and options are: a crash between the writes
// leaves nothing its deletion does not clean up. A delegated one is its
// parent Run's too.
func TestCreateGuardsWhatItStores(t *testing.T) {
	ctx := context.Background()
	c := fakes.Client(helper())
	s := memory.New()
	parent := &agentsv1alpha1.RunParentRef{Name: "boss-1", TurnID: "t1", AgentRef: "boss"}
	run, created, err := runs.Create(ctx, c, s, fakes.Cluster, runs.Request{
		Agent: helper(), Name: "r1", Trigger: agentsv1alpha1.RunTriggerDelegation, Input: "look it up",
		Options:      store.RunOptions{Callback: &store.RunCallback{URL: "https://example.com", Secret: "s"}},
		ParentRunRef: parent, ParentRunUID: "boss-1-uid",
	})
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	got := &agentsv1alpha1.Run{}
	if err := c.Get(ctx, client.ObjectKey{Name: run.Name}, got); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got.Finalizers, agentsv1alpha1.RunFinalizer) || got.Annotations[agentsv1alpha1.RunInputAnnotation] != agentsv1alpha1.RunInputStored {
		t.Errorf("metadata = %+v", got.ObjectMeta)
	}
	owners := map[string]string{}
	for _, ref := range got.OwnerReferences {
		owners[ref.Kind+"/"+ref.Name] = string(ref.UID)
	}
	if owners["Agent/helper"] != "agent-uid" || owners["Run/boss-1"] != "boss-1-uid" {
		t.Errorf("owners = %v", owners)
	}
	if input, ok, _ := s.GetRunInput(ctx, fakes.Cluster, "r1"); !ok || input != "look it up" {
		t.Errorf("input = %q, %v", input, ok)
	}
	if opts, ok, _ := s.GetRunOptions(ctx, fakes.Cluster, "r1"); !ok || opts.Callback == nil {
		t.Errorf("options = %+v, %v", opts, ok)
	}

	if got.Annotations[agentsv1alpha1.RunInputAnnotation] != agentsv1alpha1.RunInputStored {
		t.Errorf("the input is not marked stored: %v", got.Annotations)
	}
}

// A Run whose creator died between creating it and writing its rows is
// completed by the retry of the same key, which writes what is missing,
// never over what is there, and marks it stored.
func TestARetryCompletesAPendingRun(t *testing.T) {
	ctx := context.Background()
	pending := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: "r1", Finalizers: []string{agentsv1alpha1.RunFinalizer},
		Annotations: map[string]string{agentsv1alpha1.RunInputAnnotation: agentsv1alpha1.RunInputPending}},
		Spec: agentsv1alpha1.RunSpec{AgentRef: "helper"}}
	c := fakes.Client(helper(), pending)
	s := memory.New()
	if _, created, err := runs.Create(ctx, c, s, fakes.Cluster, runs.Request{Agent: helper(), Name: "r1", Input: "look it up"}); err != nil || created {
		t.Fatalf("again: %v %v", created, err)
	}
	if input, ok, _ := s.GetRunInput(ctx, fakes.Cluster, "r1"); !ok || input != "look it up" {
		t.Errorf("input after the retry = %q, %v", input, ok)
	}
	got := &agentsv1alpha1.Run{}
	_ = c.Get(ctx, client.ObjectKey{Name: "r1"}, got)
	if got.Annotations[agentsv1alpha1.RunInputAnnotation] != agentsv1alpha1.RunInputStored {
		t.Errorf("annotations = %v", got.Annotations)
	}
	if _, _, err := runs.Create(ctx, c, s, fakes.Cluster, runs.Request{Agent: helper(), Name: "r1", Input: "something else"}); err != nil {
		t.Fatal(err)
	}
	if input, _, _ := s.GetRunInput(ctx, fakes.Cluster, "r1"); input != "look it up" {
		t.Errorf("a second ask replaced the first's input: %q", input)
	}
}

// A Run of the name that is being deleted is no success: the caller gets
// ErrTerminating and asks again once it is gone.
func TestCreateRefusesATerminatingRun(t *testing.T) {
	ctx := context.Background()
	dying := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: "r1", Finalizers: []string{agentsv1alpha1.RunFinalizer}},
		Spec: agentsv1alpha1.RunSpec{AgentRef: "helper"}}
	c := fakes.Client(helper(), dying)
	if err := c.Delete(ctx, dying); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runs.Create(ctx, c, memory.New(), fakes.Cluster, runs.Request{Agent: helper(), Name: "r1", Input: "x"}); !errors.Is(err, runs.ErrTerminating) {
		t.Errorf("create over a terminating run: %v", err)
	}
}

// Cancelling is one write, the annotation, and a second ask changes
// nothing.
func TestRequestCancelIsTheIntent(t *testing.T) {
	ctx := context.Background()
	run := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: "r1"}, Spec: agentsv1alpha1.RunSpec{AgentRef: "helper"}}
	c := fakes.Client(run)
	if err := runs.RequestCancel(ctx, c, run, "by alice", []byte("k")); err != nil {
		t.Fatal(err)
	}
	if err := runs.RequestCancel(ctx, c, run, "by bob", []byte("k")); err != nil {
		t.Fatal(err)
	}
	got := &agentsv1alpha1.Run{}
	_ = c.Get(ctx, client.ObjectKey{Name: "r1"}, got)
	if got.Annotations[agentsv1alpha1.RunCancelAnnotation] != "by alice" || got.Status.Phase != "" {
		t.Errorf("annotations %v, phase %q", got.Annotations, got.Status.Phase)
	}
	if by := runs.CancelledBy(got, []byte("k")); by != "cancelled by alice" {
		t.Errorf("a signed cancel says %q", by)
	}
	// Somebody who may patch Runs writes the annotation themselves, naming
	// someone else: it stops the run, unattributed.
	got.Annotations[agentsv1alpha1.RunCancelAnnotation] = "by the admin"
	if by := runs.CancelledBy(got, []byte("k")); by == "cancelled by the admin" {
		t.Errorf("a forged cancel is attributed: %q", by)
	}
}

// Wait checks when it starts, whenever its changes signal, and at its
// timeout; it never polls.
func TestWaitIsWokenNotPolling(t *testing.T) {
	ctx := context.Background()
	events := &fakes.RunEvents{}
	cl, err := fakes.Manager{Runs: events}.GetCluster(ctx, fakes.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	changes := runs.InformerChanges(cl.GetCache())
	checks := 0
	var done atomic.Bool
	go func() {
		time.Sleep(50 * time.Millisecond)
		done.Store(true)
		events.Changed()
	}()
	start := time.Now()
	ok, err := runs.Wait(ctx, changes, time.Minute, func(context.Context) (bool, error) {
		checks++
		return done.Load(), nil
	})
	if !ok || err != nil || time.Since(start) > 10*time.Second || checks > 3 {
		t.Errorf("wait = %v %v after %s and %d checks", ok, err, time.Since(start), checks)
	}
	ok, err = runs.Wait(ctx, nil, 10*time.Millisecond, func(context.Context) (bool, error) { checks++; return false, nil })
	if ok || err != nil {
		t.Errorf("a wait that timed out = %v %v", ok, err)
	}
	failed := errors.New("kcp is away")
	if _, err := runs.Wait(ctx, nil, time.Minute, func(context.Context) (bool, error) { return false, failed }); !errors.Is(err, failed) {
		t.Errorf("a failed read = %v", err)
	}
}
