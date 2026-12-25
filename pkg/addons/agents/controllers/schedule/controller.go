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

// Package schedule fires Schedules: each fire is a Run.
//
// Fire times are on the Schedule's status (nextRun, lastRun), so a restart,
// a new leader or a missed requeue derive the same answer from the same
// state: a fire that was due while nobody watched fires on the first
// reconcile after, and a fire that was claimed is never claimed twice. A fire
// is claimed by writing lastRun and the next nextRun against the version
// read; a conflict means another reconcile claimed it. The Run's name is the
// Schedule's and the fire time's, so creating it again changes nothing: a
// fire whose Run was not created (the create failed, or the process died
// between the claim and the create) is created again from status.lastRunName
// by the next reconcile, with backoff, for fireRetryWindow after the fire;
// RunCreated says which fire's Run exists.
//
// The clock is the one thing a Schedule waits on that is not a kcp object:
// the reconcile requeues itself for the next fire, which is the only
// RequeueAfter here.
//
// The reconciler also reports, as Validated, why a schedule would never run:
// no agent, nothing to run, a cron expression that does not parse.
package schedule

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/shared"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/schedulepolicy"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
)

// Requeue bounds. A fire further out than MaxRequeue is looked at again at
// MaxRequeue anyway: a long workqueue timer is fragile across leadership
// changes and clock jumps, and deriving again is free.
const (
	MinRequeue = time.Second
	MaxRequeue = time.Hour
)

// fireRetryWindow is how long after a fire its Run is created again when
// creating it failed: past it, the schedule's next fire is what runs.
const fireRetryWindow = time.Hour

// ConditionRunCreated says whether the Run of the schedule's last fire
// (status.lastRunName, named in the message) was created.
const ConditionRunCreated = "RunCreated"

// Reasons of ConditionRunCreated.
const (
	reasonCreated    = "Created"
	reasonNotCreated = "NotCreated"
)

// Reconciler fires due schedules.
type Reconciler struct {
	Manager mcmanager.Manager
	// Store keeps a fire's input for its Run.
	Store store.Store
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// SetupWithManager wires the reconciler. Agents are watched so that creating
// the missing Agent clears UnknownAgentRef.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("agents-schedule").
		For(&agentsv1alpha1.Schedule{}).
		Watches(&agentsv1alpha1.Agent{}, schedulesOfAgent).
		Complete(r)
}

func schedulesOfAgent(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return shared.Enqueue(name, cl, func() *agentsv1alpha1.ScheduleList { return &agentsv1alpha1.ScheduleList{} },
		func(list *agentsv1alpha1.ScheduleList, obj client.Object) []string {
			var out []string
			for i := range list.Items {
				if strings.TrimSpace(list.Items[i].Spec.AgentRef) == obj.GetName() {
					out = append(out, list.Items[i].Name)
				}
			}
			return out
		})
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

// Reconcile handles one Schedule.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("schedule", req.Name, "cluster", req.ClusterName)
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()

	var sched agentsv1alpha1.Schedule
	if err := c.Get(ctx, req.NamespacedName, &sched); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !sched.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	agent, verdict, err := r.validate(ctx, c, &sched)
	if err != nil {
		return ctrl.Result{}, err
	}
	validatedChanged := setValidated(&sched, verdict)

	if sched.Spec.Suspend || sched.Status.DisabledReason != "" || agent == nil {
		if validatedChanged {
			return ctrl.Result{}, r.updateStatus(ctx, c, &sched)
		}
		return ctrl.Result{}, nil
	}
	now := r.now()

	// The last fire's Run, when creating it did not happen.
	if missed(&sched, now) {
		if validatedChanged {
			if err := r.updateStatus(ctx, c, &sched); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, r.createRun(ctx, c, req.ClusterName.String(), &sched, agent, sched.Status.LastRunName)
	}

	// An edited schedule's nextRun was derived from the old spec: derive it
	// again from this one.
	genChanged := sched.Generation != sched.Status.ObservedGeneration
	if genChanged {
		sched.Status.NextRun = nil
	}

	fire, next, permErr := schedulepolicy.Due(&sched, now)
	if permErr != nil {
		sched.Status.DisabledReason = permErr.Error()
		sched.Status.ObservedGeneration = sched.Generation
		setValidated(&sched, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, permErr.Error()))
		return ctrl.Result{}, r.updateStatus(ctx, c, &sched)
	}

	if !fire {
		changed := validatedChanged
		if genChanged {
			sched.Status.ObservedGeneration = sched.Generation
			changed = true
		}
		if sched.Status.NextRun == nil && !next.IsZero() {
			sched.Status.NextRun = &metav1.Time{Time: next}
			changed = true
		}
		if changed {
			if err := r.updateStatus(ctx, c, &sched); err != nil {
				return ctrl.Result{}, err
			}
		}
		planned := next
		if planned.IsZero() && sched.Status.NextRun != nil {
			planned = sched.Status.NextRun.Time
		}
		if planned.IsZero() {
			return ctrl.Result{}, nil // a wakeup that fired: nothing to wait for
		}
		return ctrl.Result{RequeueAfter: requeueIn(planned, now)}, nil
	}

	// Claim the fire against the version read.
	runName := RunName(sched.Name, now)
	sched.Status.LastRun = &metav1.Time{Time: now}
	sched.Status.LastRunName = runName
	sched.Status.ObservedGeneration = sched.Generation
	if next.IsZero() {
		sched.Status.NextRun = nil // a one-shot has no next fire
	} else {
		sched.Status.NextRun = &metav1.Time{Time: next}
	}
	if err := c.Status().Update(ctx, &sched); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("claiming the fire: %w", err)
	}
	if err := r.createRun(ctx, c, req.ClusterName.String(), &sched, agent, runName); err != nil {
		// Created again from lastRunName by the next reconcile, with backoff.
		return ctrl.Result{}, err
	}
	logger.Info("schedule fired", "run", runName, "next", next)
	if next.IsZero() {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{RequeueAfter: requeueIn(next, now)}, nil
}

// missed reports a last fire whose Run is not known to be created, still
// within fireRetryWindow of the fire.
func missed(sched *agentsv1alpha1.Schedule, now time.Time) bool {
	if sched.Status.LastRunName == "" || sched.Status.LastRun == nil || now.Sub(sched.Status.LastRun.Time) > fireRetryWindow {
		return false
	}
	c := apimeta.FindStatusCondition(sched.Status.Conditions, ConditionRunCreated)
	return c == nil || c.Status != metav1.ConditionTrue || c.Message != sched.Status.LastRunName
}

// createRun creates the Run of the fire runName (idempotent: the name is the
// fire's) and says on the schedule whether it did.
func (r *Reconciler) createRun(ctx context.Context, c client.Client, cluster string, sched *agentsv1alpha1.Schedule, agent *agentsv1alpha1.Agent, runName string) error {
	trigger, task := agentsv1alpha1.RunTriggerSchedule, sched.Spec.Task
	switch sched.Spec.Type {
	case agentsv1alpha1.ScheduleTypeHeartbeat:
		trigger, task = agentsv1alpha1.RunTriggerHeartbeat, schedulepolicy.HeartbeatPrompt(sched.Spec.Checklist)
	case agentsv1alpha1.ScheduleTypeWakeup:
		trigger = agentsv1alpha1.RunTriggerWakeup
	}
	_, _, createErr := runs.Create(ctx, c, r.Store, cluster, runs.Request{
		Agent:   agent,
		Name:    runName,
		Trigger: trigger,
		Input:   task,
		// A schedule continues one session of its own, across fires.
		SessionID: SessionID(sched),
		Session:   sched.Spec.Session,
		Delivery: &agentsv1alpha1.RunDelivery{
			Kind: agentsv1alpha1.DeliverySchedule, SourceName: sched.Name, NotifyChannel: sched.Spec.ChannelRef,
		},
	})
	cond := metav1.Condition{Type: ConditionRunCreated, Status: metav1.ConditionTrue, Reason: reasonCreated, Message: runName, ObservedGeneration: sched.Generation}
	if createErr != nil {
		cond.Status, cond.Reason = metav1.ConditionFalse, reasonNotCreated
		cond.Message = runName + ": " + createErr.Error()
		if len(cond.Message) > 1024 {
			cond.Message = cond.Message[:1024]
		}
	}
	if old := apimeta.FindStatusCondition(sched.Status.Conditions, ConditionRunCreated); old == nil || old.Status != cond.Status || old.Reason != cond.Reason || (createErr == nil && old.Message != runName) {
		apimeta.SetStatusCondition(&sched.Status.Conditions, cond)
		if err := c.Status().Update(ctx, sched); err != nil && !apierrors.IsConflict(err) {
			return errors.Join(createErr, err)
		}
	}
	if createErr != nil {
		return fmt.Errorf("creating run %s of the schedule's fire: %w", runName, createErr)
	}
	return nil
}

// RunName is the Run of a schedule's fire at.
func RunName(schedule string, at time.Time) string {
	suffix := fmt.Sprintf("%d", at.Unix())
	return runs.Prefix(schedule, len(suffix)) + "-" + suffix
}

// SessionID is the session a schedule's runs continue: one per Schedule
// incarnation.
func SessionID(sched *agentsv1alpha1.Schedule) string {
	return "schedule-" + string(sched.UID)
}

// updateStatus writes status; a conflict means the object moved on, and the
// watch brings the newer one.
func (r *Reconciler) updateStatus(ctx context.Context, c client.Client, sched *agentsv1alpha1.Schedule) error {
	if err := c.Status().Update(ctx, sched); err != nil && !apierrors.IsConflict(err) {
		return err
	}
	return nil
}

// requeueIn is how long until planned, within [MinRequeue, MaxRequeue].
func requeueIn(planned, now time.Time) time.Duration {
	return min(max(planned.Sub(now), MinRequeue), MaxRequeue)
}

func setValidated(sched *agentsv1alpha1.Schedule, v shared.Verdict) bool {
	return shared.SetCondition(&sched.Status.Conditions, sched.Generation, agentsv1alpha1.ConditionValidated,
		agentsv1alpha1.ReasonValid, v.Reason, v.Message)
}

// validate is the first problem with the schedule and, when there is none,
// its Agent. An error is a failed read, not a verdict.
func (r *Reconciler) validate(ctx context.Context, c client.Client, sched *agentsv1alpha1.Schedule) (*agentsv1alpha1.Agent, shared.Verdict, error) {
	if d := strings.TrimSpace(sched.Status.DisabledReason); d != "" && sched.Generation == sched.Status.ObservedGeneration {
		return nil, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, d), nil
	}
	// An edited spec is judged afresh.
	sched.Status.DisabledReason = ""
	switch sched.Spec.Type {
	case agentsv1alpha1.ScheduleTypeCron, agentsv1alpha1.ScheduleTypeHeartbeat:
		if strings.TrimSpace(sched.Spec.Schedule) == "" {
			return nil, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.schedule (a cron expression) is required for "+sched.Spec.Type+" schedules"), nil
		}
	case agentsv1alpha1.ScheduleTypeWakeup:
		if sched.Spec.RunAt == nil {
			return nil, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.runAt is required for wakeup schedules"), nil
		}
	default:
		return nil, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, fmt.Sprintf("spec.type %q must be cron, wakeup or heartbeat", sched.Spec.Type)), nil
	}
	if sched.Spec.Type == agentsv1alpha1.ScheduleTypeHeartbeat {
		if strings.TrimSpace(sched.Spec.Checklist) == "" {
			return nil, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.checklist is required for heartbeat schedules"), nil
		}
	} else if strings.TrimSpace(sched.Spec.Task) == "" {
		return nil, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.task is required for "+sched.Spec.Type+" schedules"), nil
	}
	if s := sched.Spec.Session; s != nil && strings.TrimSpace(s.Folder) != "" && strings.TrimSpace(s.Project) != "" {
		return nil, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.session.folder and spec.session.project are mutually exclusive"), nil
	}
	agentRef := strings.TrimSpace(sched.Spec.AgentRef)
	var agent agentsv1alpha1.Agent
	switch err := c.Get(ctx, types.NamespacedName{Name: agentRef}, &agent); {
	case apierrors.IsNotFound(err):
		return nil, shared.Fail(agentsv1alpha1.ReasonUnknownAgentRef, fmt.Sprintf("spec.agentRef names agent %q, which is not there", agentRef)), nil
	case err != nil:
		return nil, shared.Verdict{}, err
	}
	if err := runs.ValidateSession(sched.Spec.Session, &agent, false); err != nil {
		return nil, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, err.Error()), nil
	}
	// A channelRef naming nothing delivers to the primary channel: the
	// schedule runs, and says where its output goes instead.
	if role := strings.TrimSpace(sched.Spec.ChannelRef); role != "" && !hasRole(&agent.Spec, role) {
		return &agent, shared.Fail(agentsv1alpha1.ReasonInvalidSpec,
			fmt.Sprintf("spec.channelRef %q is not a channel of agent %q; output goes to its primary channel", role, agentRef)), nil
	}
	return &agent, shared.OK("the schedule is usable"), nil
}

func hasRole(spec *agentsv1alpha1.AgentSpec, role string) bool {
	for _, ch := range spec.Channels {
		if ch.Name == role {
			return true
		}
	}
	return false
}
