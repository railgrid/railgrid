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
// engine, and a started one's status is caught up with its turn. It is the
// one writer of a Run's status.
//
// Starting is idempotent: the turn is asked for with the Run's name (and
// attempt) as its client request id, so a reconcile repeated after a crash
// between asking and recording gets the same turn back. The turn then runs
// on whichever replica holds its lease; every creation and status change of
// a turn is announced by the assistant store (store.WatchTurns, LISTEN/NOTIFY
// across replicas), and that feed wakes this reconciler for the turn's Run
// (and, when a turn is interrupted or fails, for the Runs it handed over).
// The reconciler reads the turn and projects it: a projection that failed is
// retried with the workqueue's backoff, and a feed that lost notifications
// says so (Resync) and every Run is caught up.
//
// A Run carries RunFinalizer from before its turn starts: deleting it stops
// the turn, deletes the Runs it handed over and forgets its input and
// options. Asking a Run to stop is RunCancelAnnotation, which only this
// reconciler turns into the end of the run. When a run has ended, its answer
// goes to its channel and its callback is told (engine.Projector.Announce),
// each retried with backoff and said on the Run.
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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/shared"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// deadlineSlack lets the engine's own timer, which fires at the limit, go
// first: the reconciler acts only on a turn the engine did not stop.
const deadlineSlack = 30 * time.Second

// resyncInterval is how often every Run that has not ended is caught up
// with the assistant store regardless of notifications (turnChanges).
const resyncInterval = 10 * time.Minute

// inputGrace is how long a Run whose input is in the store waits for it:
// runs.Create writes it right after the Run. A Run still without it then
// lost it to a crash between the two writes, and fails saying so.
const inputGrace = 2 * time.Minute

// Reconciler starts and projects Runs.
type Reconciler struct {
	Manager mcmanager.Manager
	// Store holds a Run's input and options until it ends.
	Store store.Store
	// Turns is the assistant store, which the engine writes the turns to,
	// and whose turn feed wakes the reconciler.
	Turns assistantstore.Store
	// Engine starts and interrupts turns. Required.
	Engine engine.Engine
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Repositories settles repository runs, and deletes what a deleted
	// Run kept; nil fails a repository run's result.
	Repositories Repositories
	// Resync lists the Runs to catch up when the turn feed says it missed
	// changes: every Run that has not ended, or is being deleted, in every
	// workspace. Nil catches up on nothing then (the informers' resync
	// does, eventually).
	Resync func(ctx context.Context) []mcreconcile.Request
	// Client posts callbacks; nil is a guarded client.
	Client *http.Client
	// Key checks who asked a run to stop (runs.CancelledBy), and signs a
	// cancel this reconciler asks for (a parent turn that ended).
	Key []byte
}

// Repositories is what a repository run needs of the reconciler: its result
// settled, and its artifacts forgotten with it
// (pkg/addons/agents/repository.Results).
type Repositories interface {
	engine.Repositories
	Forget(ctx context.Context, cluster string, run *agentsv1alpha1.Run) error
}

// SetupWithManager wires the reconciler: a Run is reconciled when it
// changes, and when the assistant store says its turn did.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	if r.Engine == nil {
		return errors.New("the run reconciler needs the turn engine")
	}
	r.Manager = mgr
	b := mcbuilder.ControllerManagedBy(mgr).
		Named("agents-run").
		For(&agentsv1alpha1.Run{})
	if r.Turns != nil {
		b = b.WatchesRawSource(r.turnChanges())
	}
	return b.Complete(r)
}

// turnChanges is the assistant store's turn feed as a source: a turn's Run,
// by its client request id, and when the turn was interrupted or failed,
// the Runs it handed over, which go with it.
func (r *Reconciler) turnChanges() source.TypedSource[mcreconcile.Request] {
	return source.TypedFunc[mcreconcile.Request](func(ctx context.Context, q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) error {
		changes, cancel, err := r.Turns.WatchTurns(ctx)
		if err != nil {
			return err
		}
		go func() {
			defer cancel()
			// The safety net under the feed: a notification can be lost
			// without the connection dropping (a pooler between the add-on
			// and Postgres), and Postgres offers no watch to resume. So every
			// resyncInterval the Runs that have not ended are caught up: this
			// paces a system outside kcp, it is not a loop over kcp objects
			// standing in for a watch.
			tick := time.NewTicker(resyncInterval)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					for _, req := range r.requestsFor(ctx, assistantstore.TurnChange{Resync: true}) {
						q.Add(req)
					}
				case change, ok := <-changes:
					if !ok {
						klog.FromContext(ctx).Info("The assistant store's turn feed closed")
						return
					}
					for _, req := range r.requestsFor(ctx, change) {
						q.Add(req)
					}
				}
			}
		}()
		return nil
	})
}

// requestsFor maps a turn change to the Runs to reconcile.
func (r *Reconciler) requestsFor(ctx context.Context, change assistantstore.TurnChange) []mcreconcile.Request {
	if change.Resync {
		if r.Resync == nil {
			return nil
		}
		return r.Resync(ctx)
	}
	cluster := multicluster.ClusterName(change.Cluster)
	request := func(name string) mcreconcile.Request {
		return mcreconcile.Request{ClusterName: cluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}}
	}
	var out []mcreconcile.Request
	if name, ok := engine.RunOf(assistant.Turn{ClientRequestID: change.ClientRequestID}); ok {
		out = append(out, request(name))
	}
	if engine.ParentEnded(change.Status) {
		cl, err := r.Manager.GetCluster(ctx, cluster)
		if err != nil {
			return out // a workspace that is not the add-on's
		}
		children, err := engine.ChildrenOf(ctx, cl.GetClient(), change.TurnID)
		if err != nil {
			klog.FromContext(ctx).Error(err, "listing the runs a turn handed over", "cluster", change.Cluster, "turn", change.TurnID)
			return out
		}
		for _, child := range children {
			out = append(out, request(child.Name))
		}
	}
	return out
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reconciler) projector() *engine.Projector {
	p := &engine.Projector{Own: r.Store, Turns: r.Turns, Client: r.Client, Now: r.Now}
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
		return r.finalize(ctx, c, cluster, &run)
	}
	if agentsv1alpha1.RunFinished(run.Status.Phase) {
		// Its end is told once: the channel post and the callback, each
		// retried with the workqueue's backoff until it gives up.
		wait, err := r.projector().Announce(ctx, c, cluster, &run)
		return ctrl.Result{RequeueAfter: wait}, err
	}

	var agent agentsv1alpha1.Agent
	err = c.Get(ctx, types.NamespacedName{Name: run.Spec.AgentRef}, &agent)
	if apierrors.IsNotFound(err) || (err == nil && !owned(&run, &agent)) {
		if run.Status.Turn != nil && !engine.RetryScheduled(&run) {
			// The engine's turn ends with its agent; the projection says so.
			return ctrl.Result{}, r.catchUp(ctx, c, cluster, &run, nil)
		}
		return ctrl.Result{}, r.finish(ctx, c, &run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonUnknownAgentRef,
			fmt.Sprintf("agent %q is not there", run.Spec.AgentRef))
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	if !controllerutil.ContainsFinalizer(&run, agentsv1alpha1.RunFinalizer) || !hasOwner(&run) {
		// Before anything outside kcp exists for it: the finalizer that
		// stops and forgets it, and (for a Run somebody created by hand) its
		// agent as its owner.
		controllerutil.AddFinalizer(&run, agentsv1alpha1.RunFinalizer)
		if !hasOwner(&run) {
			run.OwnerReferences = append(run.OwnerReferences, metav1.OwnerReference{
				APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Agent", Name: agent.Name, UID: agent.UID,
			})
		}
		if err := c.Update(ctx, &run); err != nil && !apierrors.IsConflict(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	if _, ok := run.Annotations[agentsv1alpha1.RunCancelAnnotation]; ok {
		return ctrl.Result{}, r.stop(ctx, c, cluster, &run, runs.CancelledBy(&run, r.Key))
	}
	// A delegated run whose parent turn was interrupted or failed goes with
	// it: the parent turn's end wakes this reconcile (requestsFor).
	if stopped, err := r.parentEnded(ctx, c, cluster, &run); stopped || err != nil {
		return ctrl.Result{}, err
	}

	switch {
	case engine.RetryScheduled(&run):
		return r.retry(ctx, c, cluster, &run, &agent)
	case run.Status.Turn != nil:
		if err := r.catchUp(ctx, c, cluster, &run, &agent); err != nil {
			return ctrl.Result{}, err
		}
		return r.holdDeadline(ctx, c, cluster, req.NamespacedName, &agent)
	}
	return r.start(ctx, c, cluster, &run, &agent, 1, run.Spec.SessionID)
}

// input is the whole input of a Run that has not started: the store's once
// the Run says it is there (RunInputAnnotation stored), its preview for a
// Run made by hand. wait is how long to wait for a Run whose input is
// pending: marking it stored is a write to the Run, which wakes this
// reconcile, so the wait is only the grace period's end. failed says why a
// Run cannot start at all.
func (r *Reconciler) input(ctx context.Context, cluster string, run *agentsv1alpha1.Run) (input string, wait time.Duration, failed string, err error) {
	switch run.Annotations[agentsv1alpha1.RunInputAnnotation] {
	case "":
		if run.Spec.InputPreview == "" {
			return "", 0, "the run has no input", nil
		}
		return run.Spec.InputPreview, 0, "", nil
	case agentsv1alpha1.RunInputPending:
		if wait := run.CreationTimestamp.Add(inputGrace).Sub(r.now()); wait > 0 {
			return "", wait, "", nil
		}
		return "", 0, "the run's input was never stored: ask again", nil
	}
	input, ok, err := r.Store.GetRunInput(ctx, cluster, run.Name)
	switch {
	case err != nil:
		return "", 0, "", err
	case !ok || input == "":
		return "", 0, "the run's input is gone from the add-on's store", nil
	}
	return input, 0, "", nil
}

// start starts attempt n of the run's turn, in session (empty: one of the
// run's own), and records it on the Run.
func (r *Reconciler) start(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run, agent *agentsv1alpha1.Agent, n int, session string) (ctrl.Result, error) {
	if !agent.DeletionTimestamp.IsZero() {
		// Its finalizer is purging its sessions: a turn started now would
		// leave one behind. The Run goes with its agent.
		return ctrl.Result{}, nil
	}
	input, wait, failed, err := r.input(ctx, cluster, run)
	switch {
	case err != nil:
		return ctrl.Result{}, err
	case wait > 0:
		return ctrl.Result{RequeueAfter: wait}, nil
	case failed != "":
		return ctrl.Result{}, r.finish(ctx, c, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonInvalidSpec, failed)
	}
	if run.Spec.Trigger == agentsv1alpha1.RunTriggerAddonEvent {
		// A wake turn is started by agents/{name}/wake on a session, never
		// by a Run: a Run claiming the trigger would run unattended with a
		// chat turn's tools and without a background turn's gates.
		return ctrl.Result{}, r.finish(ctx, c, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonInvalidSpec, "trigger AddonEvent is a wake turn's (agents/wake), not a Run's")
	}
	ns := runs.NormalizeSession(run.Spec.Session)
	isScheduleDelivery := run.Spec.Delivery != nil && run.Spec.Delivery.Kind == agentsv1alpha1.DeliverySchedule
	if run.Spec.SessionID != "" && ns != nil {
		if ns.Kind == "subagent" || ns.Visibility == "private" || !isScheduleDelivery {
			return ctrl.Result{}, r.finish(ctx, c, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonInvalidSpec, "session settings cannot be combined with sessionId")
		}
	}
	if err := runs.ValidateSession(run.Spec.Session, agent, run.Spec.Repository != nil); err != nil {
		return ctrl.Result{}, r.finish(ctx, c, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonInvalidSpec, err.Error())
	}
	var subagentAuthorized bool
	var subagentAuthSig string
	inputStored := run.Annotations[agentsv1alpha1.RunInputAnnotation] == agentsv1alpha1.RunInputStored
	if ns != nil && (ns.Kind == "subagent" || ns.Visibility == "private") {
		if !inputStored {
			return ctrl.Result{}, r.finish(ctx, c, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonInvalidSpec, "delegated subagent runs require stored input")
		}
		parentAgent := ns.ParentAgentRef
		if parentAgent == "" {
			parentAgent = agent.Name
		}
		var groupID, contextMode string
		if ns.Subagent != nil {
			groupID = ns.Subagent.GroupID
			contextMode = ns.Subagent.ContextMode
		}
		sig := strings.TrimSpace(run.Annotations[engine.RunSubagentAuthAnnotation])
		if !engine.VerifySubagentAuthSignature(r.Engine.SigningKey(), engine.SubagentAuthTuple{
			Cluster:         cluster,
			AgentUID:        string(agent.UID),
			RunName:         run.Name,
			RunUID:          string(run.UID),
			ParentAgent:     parentAgent,
			ParentSessionID: ns.ParentSessionID,
			Owner:           ns.Owner,
			Visibility:      ns.Visibility,
			GroupID:         groupID,
			ContextMode:     contextMode,
			EdgeWorkspace:   ns.EdgeWorkspace,
		}, sig) {
			return ctrl.Result{}, r.finish(ctx, c, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonInvalidSpec, "delegated subagent runs must be created via agents/run with a valid delegation grant")
		}
		subagentAuthorized = true
		subagentAuthSig = sig
	} else if run.Spec.SessionID != "" {
		sig := strings.TrimSpace(run.Annotations[engine.RunSubagentAuthAnnotation])
		if sig != "" && !inputStored {
			return ctrl.Result{}, r.finish(ctx, c, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonInvalidSpec, "delegated subagent continuation runs require stored input")
		}
		subagentAuthSig = sig
	}
	actor := "run/" + run.Name
	if d := run.Spec.Delivery; d != nil && d.SourceName != "" {
		actor = d.Kind + "/" + d.SourceName
	}
	sessionTitle, sessionSettings, sessionVis, sessionOwner, sessionModel := runSession(run)
	var reqModel, reqEffort string
	if hs := run.Spec.HarnessSettings; hs != nil {
		reqModel = strings.TrimSpace(hs.Model)
		reqEffort = strings.TrimSpace(hs.ReasoningEffort)
	}
	if reqModel == "" {
		reqModel = sessionModel
	}
	if run.Spec.SessionID != "" {
		sessionOwner = ""
	}
	turn, err := r.Engine.Start(ctx, engine.StartRequest{
		Scope:                 assistant.Scope{Cluster: cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)},
		SessionID:             session,
		Title:                 sessionTitle,
		Settings:              sessionSettings,
		Model:                 reqModel,
		ReasoningEffort:       reqEffort,
		Visibility:            sessionVis,
		Owner:                 sessionOwner,
		SubagentAuthorized:    subagentAuthorized,
		SubagentAuthSignature: subagentAuthSig,
		RunName:               run.Name,
		RunUID:                string(run.UID),
		Actor:                 actor,
		Trigger:               run.Spec.Trigger,
		ClientRequestID:       engine.RunAttemptRequestID(run.Name, n),
		Input:                 input,
	})
	if err != nil {
		if errors.Is(err, assistantengine.ErrInvalid) {
			return ctrl.Result{}, r.finish(ctx, c, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonInvalidSpec, err.Error())
		}
		if perr := r.pending(ctx, c, run, agentsv1alpha1.ReasonStartFailed, err.Error()); perr != nil {
			return ctrl.Result{}, perr
		}
		return ctrl.Result{}, fmt.Errorf("starting the turn of run %s: %w", run.Name, err) // backoff
	}

	if d := run.Spec.Delivery; d != nil && d.Kind == agentsv1alpha1.DeliveryChannel && d.ReplyTarget != "" {
		if err := r.Store.SetChannelSession(ctx, cluster, d.SourceName, d.ReplyTarget, turn.SessionID); err != nil {
			klog.FromContext(ctx).Error(err, "recording a chat's session", "run", run.Name)
		}
	}
	// The turn may have moved on already: write over what is there now,
	// with the turn as the store has it now, so a Run that went on to wait
	// for a person is not set back to running.
	message := fmt.Sprintf("turn %s of session %s", turn.ID, turn.SessionID)
	if n > 1 {
		message = fmt.Sprintf("attempt %d: %s", n, message)
	}
	return ctrl.Result{}, retry.RetryOnConflict(retry.DefaultRetry, func() error {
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
		return ctrl.Result{}, r.finish(ctx, c, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonStartFailed, "the run's last attempt is gone from the assistant store")
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	at, next := engine.RetryAt(failed)
	if wait := at.Sub(r.now()); wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, nil
	}
	return r.start(ctx, c, cluster, run, agent, next, failed.SessionID)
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
	// A running turn stops at its next safe point; its end is a turn
	// change, which wakes this reconcile.
	return ctrl.Result{}, nil
}

// catchUp projects the Run's turn as the assistant store has it, and tells
// the run's channel when it went on to wait on a person.
func (r *Reconciler) catchUp(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run, agent *agentsv1alpha1.Agent) error {
	if r.Turns == nil {
		return nil
	}
	turn, err := r.Turns.GetTurn(ctx, cluster, run.Status.Turn.TurnID)
	if errors.Is(err, assistantstore.ErrNotFound) {
		return r.finish(ctx, c, run, agentsv1alpha1.RunPhaseFailed, agentsv1alpha1.ReasonStartFailed, "the run's turn is gone from the assistant store")
	}
	if err != nil {
		return err
	}
	if err := r.projector().ProjectRun(ctx, c, run.Name, turn); err != nil {
		return err
	}
	if turn.Status != assistant.TurnWaiting || agent == nil {
		return nil
	}
	return r.notifyWaiting(ctx, c, cluster, run.Name, agent, turn)
}

// notifyWaiting tells the run's channel about the request its turn waits
// on, once per request (ConditionApprovalNotified names it). A channel that
// does not take it is said on the Run and not retried: the agent's inbox
// lists the request either way.
func (r *Reconciler) notifyWaiting(ctx context.Context, c client.Client, cluster, name string, agent *agentsv1alpha1.Agent, turn assistant.Turn) error {
	scope := assistant.Scope{Cluster: cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	pending, err := r.Turns.ListRequests(ctx, scope, assistantstore.RequestFilter{SessionID: turn.SessionID, State: assistant.RequestPending})
	if err != nil {
		return err
	}
	var request *assistant.Request
	for i := range pending {
		if pending[i].TurnID == turn.ID {
			request = &pending[i]
		}
	}
	if request == nil {
		return nil
	}
	var run agentsv1alpha1.Run
	if err := c.Get(ctx, types.NamespacedName{Name: name}, &run); err != nil {
		return client.IgnoreNotFound(err)
	}
	said := "request " + request.ID
	if cond := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionApprovalNotified); cond != nil &&
		(cond.Message == said || strings.HasPrefix(cond.Message, said+":")) {
		return nil
	}
	cond := metav1.Condition{Type: agentsv1alpha1.ConditionApprovalNotified, Status: metav1.ConditionTrue, Reason: agentsv1alpha1.ReasonDelivered, Message: said, ObservedGeneration: run.Generation}
	if err := engine.NotifyWaiting(ctx, c, &run, *request); err != nil {
		klog.FromContext(ctx).Error(err, "telling a run's channel it waits on a person", "run", name)
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, agentsv1alpha1.ReasonDeliveryFailed, said+": "+err.Error()
		if len(cond.Message) > 1024 {
			cond.Message = cond.Message[:1024]
		}
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := c.Get(ctx, types.NamespacedName{Name: name}, &run); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !apimeta.SetStatusCondition(&run.Status.Conditions, cond) {
			return nil
		}
		return c.Status().Update(ctx, &run)
	})
}

// stop ends a Run somebody asked to stop (RunCancelAnnotation; why is who
// and why): its turn is interrupted, as the system, and the turn's end
// (at once, or at its next safe point, which is a turn change) projected; a
// Run with no turn running ends Aborted here.
func (r *Reconciler) stop(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run, message string) error {
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := c.Get(ctx, types.NamespacedName{Name: run.Name}, run); err != nil {
			return err
		}
		if !shared.SetCondition(&run.Status.Conditions, run.Generation, agentsv1alpha1.ConditionCancelRequested, agentsv1alpha1.ReasonCancelled, "", clip(message, 1024)) {
			return nil
		}
		return c.Status().Update(ctx, run)
	}); err != nil {
		return client.IgnoreNotFound(err)
	}
	if run.Status.Turn != nil && !engine.RetryScheduled(run) {
		turn, err := r.Engine.Interrupt(ctx, scopeOf(cluster, run), run.Status.Turn.SessionID, run.Status.Turn.TurnID)
		switch {
		case errors.Is(err, assistantstore.ErrNotFound):
		case err != nil:
			return fmt.Errorf("stopping run %s: %w", run.Name, err)
		case turn.Status.Active():
			return nil // its end is a turn change, which wakes this reconcile
		default:
			return r.projector().ProjectRun(ctx, c, run.Name, turn)
		}
	}
	return r.finish(ctx, c, run, agentsv1alpha1.RunPhaseAborted, agentsv1alpha1.ReasonCancelled, message)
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

// finish ends a Run without a turn to project: it never got one, the one it
// had is gone, or it was cancelled before one ran. Its input and options
// are forgotten once it is announced (engine.Projector.Announce).
func (r *Reconciler) finish(ctx context.Context, c client.Client, run *agentsv1alpha1.Run, phase, reason, message string) error {
	run.Status.Phase = phase
	run.Status.Message = clip(message, 2048)
	run.Status.FinishedAt = &metav1.Time{Time: r.now().UTC().Truncate(time.Second)}
	shared.SetCondition(&run.Status.Conditions, run.Generation, agentsv1alpha1.ConditionTurnStarted, agentsv1alpha1.ReasonValid, reason, clip(message, 1024))
	apimeta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
		Type: agentsv1alpha1.ConditionWorking, Status: metav1.ConditionFalse, Reason: phase, ObservedGeneration: run.Generation,
	})
	if err := c.Status().Update(ctx, run); err != nil && !apierrors.IsConflict(err) {
		return err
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

// scopeOf is the assistant scope of the Run's turn: its agent, the
// incarnation that owns it.
func scopeOf(cluster string, run *agentsv1alpha1.Run) assistant.Scope {
	scope := assistant.Scope{Cluster: cluster, OwnerKind: engine.OwnerKind, Owner: run.Spec.AgentRef}
	for _, ref := range run.OwnerReferences {
		if ref.Kind == engine.OwnerKind && ref.Name == run.Spec.AgentRef {
			scope.OwnerUID = string(ref.UID)
		}
	}
	return scope
}

// finalize lets a deleted Run go once what it started is stopped and
// forgotten (RunFinalizer): its turn, the Runs it handed over, its input
// and options; and the artifacts a repository run kept
// (RunArtifactsFinalizer).
func (r *Reconciler) finalize(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run) (ctrl.Result, error) {
	if controllerutil.ContainsFinalizer(run, agentsv1alpha1.RunFinalizer) {
		stopped, err := r.stopTurn(ctx, cluster, run)
		if err != nil || !stopped {
			// A turn that stops at its next safe point: its end is a turn
			// change, which wakes this reconcile.
			return ctrl.Result{}, err
		}
		if err := r.deleteChildren(ctx, c, run); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Store.DeleteRunInput(ctx, cluster, run.Name); err != nil {
			return ctrl.Result{}, fmt.Errorf("forgetting run %s's input: %w", run.Name, err)
		}
		if err := r.Store.DeleteRunOptions(ctx, cluster, run.Name); err != nil {
			return ctrl.Result{}, fmt.Errorf("forgetting run %s's options: %w", run.Name, err)
		}
	}
	if controllerutil.ContainsFinalizer(run, agentsv1alpha1.RunArtifactsFinalizer) && r.Repositories != nil {
		if err := r.Repositories.Forget(ctx, cluster, run); err != nil {
			return ctrl.Result{}, err
		}
	}
	removed := controllerutil.RemoveFinalizer(run, agentsv1alpha1.RunFinalizer)
	removed = controllerutil.RemoveFinalizer(run, agentsv1alpha1.RunArtifactsFinalizer) || removed
	if !removed {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, client.IgnoreNotFound(c.Update(ctx, run))
}

// stopTurn interrupts the Run's turn if it is active, and reports whether it
// has stopped. A turn that is gone (its agent's sessions were purged) has.
func (r *Reconciler) stopTurn(ctx context.Context, cluster string, run *agentsv1alpha1.Run) (bool, error) {
	if r.Turns == nil {
		return true, nil
	}
	// The turn status names, and any turn of the run active in the sessions
	// it may have started one in without saying so yet: deleted between the
	// engine's start and the status write, or between two attempts.
	sessions := []string{engine.RunSessionID(run)}
	if t := run.Status.Turn; t != nil && t.SessionID != sessions[0] {
		sessions = append(sessions, t.SessionID)
	}
	stopped := true
	for _, session := range sessions {
		turn, err := r.Turns.ActiveTurn(ctx, cluster, session)
		if errors.Is(err, assistantstore.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		if name, ok := engine.RunOf(turn); !ok || name != run.Name {
			continue // a chat's turn in a session the run continues
		}
		turn, err = r.Engine.Interrupt(ctx, scopeOf(cluster, run), session, turn.ID)
		if errors.Is(err, assistantstore.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("stopping the turn of deleted run %s: %w", run.Name, err)
		}
		stopped = stopped && !turn.Status.Active()
	}
	return stopped, nil
}

// deleteChildren deletes the Runs a deleted Run handed over: their own
// finalizers stop their turns.
func (r *Reconciler) deleteChildren(ctx context.Context, c client.Client, run *agentsv1alpha1.Run) error {
	var list agentsv1alpha1.RunList
	if err := c.List(ctx, &list, client.MatchingLabels{agentsv1alpha1.RunParentRunLabel: runs.Label(run.Name)}); err != nil {
		return fmt.Errorf("listing the runs run %s handed over: %w", run.Name, err)
	}
	for i := range list.Items {
		child := &list.Items[i]
		if p := child.Spec.ParentRunRef; p == nil || p.Name != run.Name || !child.DeletionTimestamp.IsZero() {
			continue
		}
		if err := c.Delete(ctx, child, client.Preconditions{UID: &child.UID}); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("deleting run %s, which run %s handed over: %w", child.Name, run.Name, err)
		}
	}
	return nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func runSessionHidden(run *agentsv1alpha1.Run, s *agentsv1alpha1.RunSessionSettings) bool {
	if s != nil && s.Hidden != nil {
		return *s.Hidden
	}
	if s != nil && (s.Folder != "" || s.Project != "" || (s.EdgeWorkspace != nil && s.EdgeWorkspace.PrimaryFolderID != "")) {
		return false
	}
	return run.Spec.Trigger == agentsv1alpha1.RunTriggerAPI || run.Spec.Trigger == agentsv1alpha1.RunTriggerDelegation
}

func runSession(run *agentsv1alpha1.Run) (string, json.RawMessage, assistant.Visibility, string, string) {
	sessionTitle := engine.SessionTitle(run.Spec.InputPreview, 120)
	var settingsMap map[string]any
	var vis assistant.Visibility
	var owner string
	var model string
	s := runs.NormalizeSession(run.Spec.Session)
	if s != nil {
		if explicit := engine.SessionTitle(s.Title, engine.MaxSessionTitleRunes); explicit != "" {
			sessionTitle = explicit
		}
		if s.Folder != "" {
			settingsMap = map[string]any{"folder": s.Folder}
		} else if s.Project != "" {
			settingsMap = map[string]any{"project": s.Project, "projects": []string{s.Project}}
		}
		if s.Model != "" {
			model = s.Model
		}
		if s.ReasoningEffort != "" {
			if settingsMap == nil {
				settingsMap = map[string]any{}
			}
			settingsMap["reasoningEffort"] = s.ReasoningEffort
			if model != "" {
				settingsMap["reasoningEffortByModel"] = map[string]string{model: s.ReasoningEffort}
			}
		}
		if len(s.ConfigOptions) > 0 {
			if settingsMap == nil {
				settingsMap = map[string]any{}
			}
			settingsMap["configOptions"] = s.ConfigOptions
		}
		if ew := s.EdgeWorkspace; ew != nil && ew.PrimaryFolderID != "" {
			if settingsMap == nil {
				settingsMap = map[string]any{}
			}
			settingsMap[engine.EdgeWorkspaceSettingKey] = engine.EdgeWorkspaceSetting{
				PrimaryFolderID:   ew.PrimaryFolderID,
				Mode:              ew.Mode,
				BaseRef:           ew.BaseRef,
				ReuseWorkspaceKey: ew.ReuseWorkspaceKey,
			}
		}
		if s.Kind == "subagent" && s.Subagent != nil {
			if settingsMap == nil {
				settingsMap = map[string]any{}
			}
			subCopy := s.Subagent.DeepCopy()
			if model != "" && subCopy.Model == "" {
				subCopy.Model = model
			}
			settingsMap["kind"] = "subagent"
			settingsMap["parentSessionId"] = s.ParentSessionID
			if s.ParentAgentRef != "" {
				settingsMap["parentAgentRef"] = s.ParentAgentRef
			}
			if s.ParentItemSeq > 0 {
				settingsMap["parentItemSeq"] = s.ParentItemSeq
			}
			if s.Owner != "" {
				settingsMap["owner"] = s.Owner
				owner = s.Owner
			}
			settingsMap["subagent"] = subCopy
			if s.Visibility == "private" {
				vis = assistant.VisibilityPrivate
			} else if s.Visibility == "shared" {
				vis = assistant.VisibilityShared
			}
		}
	}
	if runSessionHidden(run, s) {
		if settingsMap == nil {
			settingsMap = map[string]any{}
		}
		settingsMap["hidden"] = true
	}
	if len(settingsMap) == 0 {
		return sessionTitle, nil, vis, owner, model
	}
	raw, err := json.Marshal(settingsMap)
	if err != nil {
		return sessionTitle, nil, vis, owner, model
	}
	return sessionTitle, raw, vis, owner, model
}
