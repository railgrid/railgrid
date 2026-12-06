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

// Package run reconciles Runs: a new one's turn is handed to the assistant
// engine, and a started one's status is caught up with its turn.
//
// Starting is idempotent: the turn is asked for with the Run's name (and
// attempt) as its client request id, so a reconcile repeated after a crash
// between asking and recording gets the same turn back. Everything after the
// start is the engine's: the turn runs on whichever replica holds its lease,
// and its changes reach the Run through engine.Hooks. This reconciler
// projects again from the assistant store whenever a Run event arrives,
// which after a restart is every Run, so an end nobody heard is caught up
// without a timer.
//
// Two things wake it on the clock, each at an instant the Run itself says
// (the computed-deadline requeue, not a poll):
//
//   - A retry. An unattended run whose turn failed before anything ran is
//     put back to Pending by the projection (engine.Projector); its next
//     attempt, a new turn of the same Run in the same session, starts here
//     once the backoff since that turn ended has passed.
//   - A deadline. The engine stops a turn that runs longer than its agent's
//     limits.timeoutSeconds itself; a turn whose worker died and was
//     recovered elsewhere starts that clock again. So the Run's stretch
//     (its Working condition) is held to the limit from here too: past it,
//     the turn is interrupted and the Run fails, saying why. Time spent
//     waiting on a person does not count.
package run

import (
	"context"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/shared"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// deadlineSlack lets the engine's own timer, which fires at the limit, go
// first: the reconciler acts only on a turn the engine did not stop.
const deadlineSlack = 30 * time.Second

// Reconciler starts and projects Runs.
type Reconciler struct {
	Manager mcmanager.Manager
	// Store holds a Run's input and options until it ends.
	Store store.Store
	// Turns is the assistant store, which the engine writes the turns to.
	Turns assistantstore.Store
	// Engine starts and interrupts turns. Required.
	Engine engine.Engine
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Repositories settles repository runs, and deletes what a deleted
	// Run kept; nil fails a repository run's result.
	Repositories Repositories
}

// Repositories is what a repository run needs of the reconciler: its result
// settled, and its artifacts forgotten with it
// (pkg/addons/agents/repository.Results).
type Repositories interface {
	engine.Repositories
	Forget(ctx context.Context, cluster string, run *agentsv1alpha1.Run) error
}

// SetupWithManager wires the reconciler.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	if r.Engine == nil {
		return errors.New("the run reconciler needs the turn engine")
	}
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("agents-run").
		For(&agentsv1alpha1.Run{}).
		Complete(r)
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reconciler) projector() *engine.Projector {
	p := &engine.Projector{Own: r.Store, Turns: r.Turns}
	if r.Repositories != nil {
		p.Repositories = r.Repositories
	}
	return p
}

// Reconcile handles one Run.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()
	cluster := req.ClusterName.String()
	var run agentsv1alpha1.Run
	if err := c.Get(ctx, req.NamespacedName, &run); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !run.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.forget(ctx, c, cluster, &run)
	}
	if agentsv1alpha1.RunFinished(run.Status.Phase) {
		if run.Status.Turn != nil && !run.Status.Delivered && run.Spec.Delivery != nil && run.Spec.Delivery.Kind != "" {
			return ctrl.Result{}, r.catchUp(ctx, c, cluster, &run)
		}
		return ctrl.Result{}, nil
	}

	var agent agentsv1alpha1.Agent
	err = c.Get(ctx, types.NamespacedName{Name: run.Spec.AgentRef}, &agent)
	if apierrors.IsNotFound(err) || (err == nil && !owned(&run, &agent)) {
		if run.Status.Turn != nil && !engine.RetryScheduled(&run) {
			// The engine's turn ends with its agent; the projection says so.
			return ctrl.Result{}, r.catchUp(ctx, c, cluster, &run)
		}
		return ctrl.Result{}, r.finish(ctx, c, cluster, &run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonUnknownAgentRef,
			fmt.Sprintf("agent %q is not there", run.Spec.AgentRef))
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	// A delegated run whose parent turn was interrupted or failed goes with
	// it: the engine's end of that turn cancels it, and this catches up on
	// one nobody heard (a restart).
	if stopped, err := r.parentEnded(ctx, c, cluster, &run); stopped || err != nil {
		return ctrl.Result{}, err
	}

	switch {
	case engine.RetryScheduled(&run):
		return r.retry(ctx, c, cluster, &run, &agent)
	case run.Status.Turn != nil:
		if err := r.catchUp(ctx, c, cluster, &run); err != nil {
			return ctrl.Result{}, err
		}
		return r.holdDeadline(ctx, c, cluster, req.NamespacedName, &agent)
	}

	if !hasOwner(&run) {
		// A Run somebody created by hand belongs to its agent too.
		run.OwnerReferences = append(run.OwnerReferences, metav1.OwnerReference{
			APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Agent", Name: agent.Name, UID: agent.UID,
		})
		if err := c.Update(ctx, &run); err != nil && !apierrors.IsConflict(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, r.start(ctx, c, cluster, &run, &agent, 1, run.Spec.SessionID)
}

// start starts attempt n of the run's turn, in session (empty: one of the
// run's own), and records it on the Run.
func (r *Reconciler) start(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run, agent *agentsv1alpha1.Agent, n int, session string) error {
	input, ok, err := r.Store.GetRunInput(ctx, cluster, run.Name)
	if err != nil {
		return err
	}
	if !ok {
		input = run.Spec.InputPreview // a Run created by hand says it all there
	}
	if input == "" {
		return r.finish(ctx, c, cluster, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonInvalidSpec, "the run has no input")
	}
	actor := "run/" + run.Name
	if d := run.Spec.Delivery; d != nil && d.SourceName != "" {
		actor = d.Kind + "/" + d.SourceName
	}
	turn, err := r.Engine.Start(ctx, engine.StartRequest{
		Scope:           assistant.Scope{Cluster: cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)},
		SessionID:       session,
		Title:           run.Spec.InputPreview,
		Actor:           actor,
		Trigger:         run.Spec.Trigger,
		ClientRequestID: engine.RunAttemptRequestID(run.Name, n),
		Input:           input,
	})
	if err != nil {
		if perr := r.pending(ctx, c, run, agentsv1alpha1.ReasonStartFailed, err.Error()); perr != nil {
			return perr
		}
		return fmt.Errorf("starting the turn of run %s: %w", run.Name, err) // backoff
	}

	if d := run.Spec.Delivery; d != nil && d.Kind == agentsv1alpha1.DeliveryChannel && d.ReplyTarget != "" {
		if err := r.Store.SetChannelSession(ctx, cluster, d.SourceName, d.ReplyTarget, turn.SessionID); err != nil {
			klog.FromContext(ctx).Error(err, "recording a chat's session", "run", run.Name)
		}
	}
	// The engine's hooks may have projected the turn already: write over
	// what is there now, with the turn as the store has it now, so a Run
	// that went on to wait for a person is not set back to running.
	message := fmt.Sprintf("turn %s of session %s", turn.ID, turn.SessionID)
	if n > 1 {
		message = fmt.Sprintf("attempt %d: %s", n, message)
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := c.Get(ctx, types.NamespacedName{Name: run.Name}, run); err != nil {
			return err
		}
		if r.Turns != nil {
			if now, err := r.Turns.GetTurn(ctx, cluster, turn.ID); err == nil {
				turn = now
			}
		}
		run.Status.Turn = &agentsv1alpha1.RunTurnRef{SessionID: turn.SessionID, TurnID: turn.ID}
		engine.Project(run, turn)
		shared.SetCondition(&run.Status.Conditions, run.Generation, agentsv1alpha1.ConditionTurnStarted, agentsv1alpha1.ReasonValid, "", message)
		return c.Status().Update(ctx, run)
	})
}

// retry starts the next attempt of a run whose last one did nothing, once
// its backoff has passed.
func (r *Reconciler) retry(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run, agent *agentsv1alpha1.Agent) (ctrl.Result, error) {
	if r.Turns == nil {
		return ctrl.Result{}, nil
	}
	failed, err := r.Turns.GetTurn(ctx, cluster, run.Status.Turn.TurnID)
	if errors.Is(err, assistantstore.ErrNotFound) {
		return ctrl.Result{}, r.finish(ctx, c, cluster, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonStartFailed, "the run's last attempt is gone from the assistant store")
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	at, next := engine.RetryAt(failed)
	if wait := at.Sub(r.now()); wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, nil
	}
	return ctrl.Result{}, r.start(ctx, c, cluster, run, agent, next, failed.SessionID)
}

// holdDeadline stops a run whose stretch ran past its agent's limit, or
// wakes when it would.
func (r *Reconciler) holdDeadline(ctx context.Context, c client.Client, cluster string, key types.NamespacedName, agent *agentsv1alpha1.Agent) (ctrl.Result, error) {
	var run agentsv1alpha1.Run
	if err := c.Get(ctx, key, &run); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	deadline, ok := engine.Deadline(&run, time.Duration(agent.Spec.Limits.TimeoutSeconds)*time.Second)
	if !ok || run.Status.Turn == nil {
		return ctrl.Result{}, nil
	}
	if wait := deadline.Add(deadlineSlack).Sub(r.now()); wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, nil
	}
	// Said on the Run before the turn is stopped, so the projection of the
	// interrupted turn fails the run rather than calling it cancelled.
	if apimeta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
		Type: agentsv1alpha1.ConditionDeadlineExceeded, Status: metav1.ConditionTrue, Reason: agentsv1alpha1.ReasonDeadlineExceeded,
		Message:            fmt.Sprintf("the run's stretch began %s and its limit is %ds", deadline.Add(-time.Duration(agent.Spec.Limits.TimeoutSeconds)*time.Second).UTC().Format(time.RFC3339), agent.Spec.Limits.TimeoutSeconds),
		ObservedGeneration: run.Generation,
	}) {
		if err := c.Status().Update(ctx, &run); err != nil {
			return ctrl.Result{}, err
		}
	}
	scope := assistant.Scope{Cluster: cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	turn, err := r.Engine.Interrupt(ctx, scope, run.Status.Turn.SessionID, run.Status.Turn.TurnID)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("stopping run %s at its deadline: %w", run.Name, err)
	}
	if !turn.Status.Active() {
		return ctrl.Result{}, r.projector().ProjectRun(ctx, c, run.Name, turn)
	}
	// A running turn stops at its next safe point, and its end is projected
	// by the engine's hooks.
	return ctrl.Result{}, nil
}

// catchUp projects the Run's turn as the assistant store has it.
func (r *Reconciler) catchUp(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run) error {
	if r.Turns == nil {
		return nil
	}
	turn, err := r.Turns.GetTurn(ctx, cluster, run.Status.Turn.TurnID)
	if errors.Is(err, assistantstore.ErrNotFound) {
		return r.finish(ctx, c, cluster, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonStartFailed, "the run's turn is gone from the assistant store")
	}
	if err != nil {
		return err
	}
	return r.projector().ProjectRun(ctx, c, run.Name, turn)
}

// pending keeps a Run Pending and says why it did not start.
func (r *Reconciler) pending(ctx context.Context, c client.Client, run *agentsv1alpha1.Run, reason, message string) error {
	changed := run.Status.Phase != agentsv1alpha1.RunPhasePending
	run.Status.Phase = agentsv1alpha1.RunPhasePending
	if shared.SetCondition(&run.Status.Conditions, run.Generation, agentsv1alpha1.ConditionTurnStarted, agentsv1alpha1.ReasonValid, reason, message) {
		changed = true
	}
	if !changed {
		return nil
	}
	if err := c.Status().Update(ctx, run); err != nil && !apierrors.IsConflict(err) {
		return err
	}
	return nil
}

// finish ends a Run without a turn to project: it never got one, or the one
// it had is gone.
func (r *Reconciler) finish(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run, phase, reason, message string) error {
	run.Status.Phase = phase
	run.Status.Message = message
	run.Status.FinishedAt = &metav1.Time{Time: metav1.Now().Rfc3339Copy().Time}
	shared.SetCondition(&run.Status.Conditions, run.Generation, agentsv1alpha1.ConditionTurnStarted, agentsv1alpha1.ReasonValid, reason, message)
	if err := c.Status().Update(ctx, run); err != nil && !apierrors.IsConflict(err) {
		return err
	}
	if err := r.Store.DeleteRunInput(ctx, cluster, run.Name); err != nil {
		klog.FromContext(ctx).Error(err, "forgetting an ended run's input", "run", run.Name)
	}
	if err := r.Store.DeleteRunOptions(ctx, cluster, run.Name); err != nil {
		klog.FromContext(ctx).Error(err, "forgetting an ended run's options", "run", run.Name)
	}
	return nil
}

// owned reports whether the Run's owner reference, if any, is this
// incarnation of the agent.
func owned(run *agentsv1alpha1.Run, agent *agentsv1alpha1.Agent) bool {
	for _, ref := range run.OwnerReferences {
		if ref.Kind == "Agent" && ref.Name == agent.Name {
			return ref.UID == agent.UID
		}
	}
	return true
}

func hasOwner(run *agentsv1alpha1.Run) bool {
	for _, ref := range run.OwnerReferences {
		if ref.Kind == "Agent" {
			return true
		}
	}
	return false
}

// forget deletes the artifacts a deleted Run kept, then lets it go.
func (r *Reconciler) forget(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run) error {
	if !controllerutil.ContainsFinalizer(run, agentsv1alpha1.RunArtifactsFinalizer) {
		return nil
	}
	if r.Repositories != nil {
		if err := r.Repositories.Forget(ctx, cluster, run); err != nil {
			return err
		}
	}
	controllerutil.RemoveFinalizer(run, agentsv1alpha1.RunArtifactsFinalizer)
	return client.IgnoreNotFound(c.Update(ctx, run))
}
