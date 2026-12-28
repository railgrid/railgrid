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

func TestValidateAndNormalizeSessionExtensions(t *testing.T) {
	harnessAgent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "dev-agy"},
		Spec: agentsv1alpha1.AgentSpec{
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeHarness,
				Harness: &agentsv1alpha1.AgentHarnessRuntime{
					Harness: agentsv1alpha1.HarnessAntigravity,
				},
			},
		},
	}
	modelAgent := helper()

	valid := &agentsv1alpha1.RunSessionSettings{
		Kind:            "subagent",
		ParentSessionID: "s-parent",
		Owner:           "alice",
		Model:           "  claude-sonnet-4-6  ",
		ReasoningEffort: "  high  ",
		ConfigOptions:   map[string]string{" mode ": " plan "},
		EdgeWorkspace: &agentsv1alpha1.RunEdgeWorkspaceSettings{
			PrimaryFolderID:   "providers",
			ReuseWorkspaceKey: "  ws-impl-1  ",
		},
		Subagent: &agentsv1alpha1.RunSubagentSettings{
			GroupID:     "g-1",
			KindLabel:   "Delegated",
			Addon:       "sample",
			Role:        "Reviewer",
			RoleKind:    "reviewer",
			ContextMode: "artifacts-only",
			Summary:     "  Review auth diff  ",
			Model:       "  claude-sonnet-4-6  ",
		},
	}
	norm := runs.NormalizeSession(valid)
	if norm.Model != "claude-sonnet-4-6" || norm.ReasoningEffort != "high" {
		t.Fatalf("expected trimmed model/effort, got %+v", norm)
	}
	if norm.ConfigOptions["mode"] != "plan" {
		t.Fatalf("expected trimmed configOptions, got %+v", norm.ConfigOptions)
	}
	if norm.EdgeWorkspace.ReuseWorkspaceKey != "ws-impl-1" {
		t.Fatalf("expected trimmed reuseWorkspaceKey, got %q", norm.EdgeWorkspace.ReuseWorkspaceKey)
	}
	if norm.Subagent.Summary != "Review auth diff" || norm.Subagent.Model != "claude-sonnet-4-6" {
		t.Fatalf("expected trimmed subagent summary/model, got %+v", norm.Subagent)
	}
	if err := runs.ValidateSession(valid, harnessAgent, false); err != nil {
		t.Fatalf("expected valid harness subagent session, got %v", err)
	}

	// Non-harness agents reject session.model
	if err := runs.ValidateSession(&agentsv1alpha1.RunSessionSettings{Model: "gpt-5"}, modelAgent, false); err == nil {
		t.Fatal("expected session.model to be rejected for non-harness agent")
	}
	// Invalid reasoningEffort
	if err := runs.ValidateSession(&agentsv1alpha1.RunSessionSettings{ReasoningEffort: "HIGH!"}, harnessAgent, false); err == nil {
		t.Fatal("expected invalid reasoningEffort to be rejected")
	}
	// configOptions rejects model/effort keys
	for _, k := range []string{"model", "reasoning_effort", "thought_level"} {
		if err := runs.ValidateSession(&agentsv1alpha1.RunSessionSettings{ConfigOptions: map[string]string{k: "x"}}, harnessAgent, false); err == nil {
			t.Fatalf("expected configOptions key %q to be rejected", k)
		}
	}
	// Invalid reuseWorkspaceKey
	if err := runs.ValidateSession(&agentsv1alpha1.RunSessionSettings{
		EdgeWorkspace: &agentsv1alpha1.RunEdgeWorkspaceSettings{PrimaryFolderID: "repo", ReuseWorkspaceKey: "../escape"},
	}, harnessAgent, false); err == nil {
		t.Fatal("expected invalid reuseWorkspaceKey to be rejected")
	}
	// Summary > 120 runes rejected
	tooLongSummary := valid.DeepCopy()
	tooLongSummary.Subagent.Summary = string(make([]rune, 121))
	if err := runs.ValidateSession(tooLongSummary, harnessAgent, false); err == nil {
		t.Fatal("expected summary > 120 runes to be rejected")
	}
	// Subagent.Model > 128 chars rejected
	tooLongModel := valid.DeepCopy()
	buf := make([]byte, 129)
	for i := range buf {
		buf[i] = 'a'
	}
	tooLongModel.Subagent.Model = string(buf)
	if err := runs.ValidateSession(tooLongModel, harnessAgent, false); err == nil {
		t.Fatal("expected subagent.model > 128 chars to be rejected")
	}
	// A subagent without owner is rejected, private or shared: the
	// delegation grant that admits it names the owner.
	for _, vis := range []string{"private", "shared", ""} {
		noOwner := valid.DeepCopy()
		noOwner.Visibility = vis
		noOwner.Owner = ""
		if err := runs.ValidateSession(noOwner, harnessAgent, false); err == nil {
			t.Fatalf("expected %q subagent without owner to be rejected", vis)
		}
	}
	// javascript: badge href rejected
	badHref := valid.DeepCopy()
	badHref.Subagent.GroupStatus = &agentsv1alpha1.RunSubagentGroupStatus{
		Label:  "PR",
		Badges: []agentsv1alpha1.RunSubagentBadge{{Label: "Click", Href: "javascript:alert(1)"}},
	}
	if err := runs.ValidateSession(badHref, harnessAgent, false); err == nil {
		t.Fatal("expected javascript: badge href to be rejected")
	}
	// Automation forbids subagent and private sessions
	if err := runs.ValidateAutomationSession(valid, harnessAgent); err == nil {
		t.Fatal("expected ValidateAutomationSession to reject subagent session")
	}
	if err := runs.ValidateAutomationSession(&agentsv1alpha1.RunSessionSettings{Visibility: "private"}, harnessAgent); err == nil {
		t.Fatal("expected ValidateAutomationSession to reject private session")
	}
	// SubagentGroupLabel avoids invalid k8s chars and >63-char prefix collisions
	if got := runs.SubagentGroupLabel("org/repo:123"); len(got) > 63 || got == "org/repo:123" {
		t.Fatalf("unexpected SubagentGroupLabel for invalid chars: %q", got)
	}
	longA := string(make([]byte, 70)) + "A"
	longB := string(make([]byte, 70)) + "B"
	if runs.SubagentGroupLabel(longA) == runs.SubagentGroupLabel(longB) {
		t.Fatalf("expected distinct SubagentGroupLabel values for >63-char IDs sharing prefix")
	}
}
