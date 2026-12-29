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

// Package schedule fires Schedules: each agentRef fire is a Run, and each
// addonVerb fire invokes a workspace add-on custom verb with a short-lived
// ServiceAccount token and Idempotency-Key.
//
// Fire times are on the Schedule's status (nextRun, lastRun), so a restart,
// a new leader or a missed requeue derive the same answer from the same
// state: a fire that was due while nobody watched fires on the first
// reconcile after, and a fire that was claimed is never claimed twice. A fire
// is claimed by writing lastRun and the next nextRun against the version
// read; a conflict means another reconcile claimed it. The fire ID
// (status.lastRunName) is derived from the Schedule's name and fire time, so
// retrying a missed fire is idempotent: Run creation reuses the Run name, and
// addonVerb invocation reuses the Idempotency-Key header for transient errors
// within fireRetryWindow (permanent 4xx/403 errors are recorded and not
// retried).
//
// The clock is the one thing a Schedule waits on that is not a kcp object:
// the reconcile requeues itself for the next fire, which is the only
// RequeueAfter here.
//
// The reconciler also reports, as Validated, why a schedule would never run:
// no agent, invalid target, nothing to run, a cron expression that does not
// parse.
package schedule

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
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
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// Requeue bounds. A fire further out than MaxRequeue is looked at again at
// MaxRequeue anyway: a long workqueue timer is fragile across leadership
// changes and clock jumps, and deriving again is free.
const (
	MinRequeue = time.Second
	MaxRequeue = time.Hour
)

// fireRetryWindow is how long after a fire its Run is created again (or its
// addonVerb retried on transient failures): past it, the schedule's next fire
// is what runs.
const fireRetryWindow = time.Hour

// scheduleIdentityPrefix starts the name of a Schedule's dedicated
// ServiceAccount when spec.addonVerb.serviceAccountRef is omitted.
const scheduleIdentityPrefix = "schedule"

// ConditionRunCreated says whether the Run of the schedule's last fire
// (status.lastRunName, named in the message) was created.
const ConditionRunCreated = "RunCreated"

// ConditionVerbInvoked reports whether the add-on verb of the schedule's last
// fire (status.lastRunName / Idempotency-Key) succeeded.
const ConditionVerbInvoked = agentsv1alpha1.ConditionVerbInvoked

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
	// VerbInvoker executes addonVerb fires on behalf of the schedule's scoped
	// ServiceAccount.
	VerbInvoker VerbInvoker
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// SetupWithManager wires the reconciler. Agents and ServiceAccounts are
// watched so that creating a missing Agent or ServiceAccount clears validation
// failures promptly.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("agents-schedule").
		For(&agentsv1alpha1.Schedule{}).
		Watches(&agentsv1alpha1.Agent{}, schedulesOfAgent).
		Watches(&corev1.ServiceAccount{}, schedulesOfServiceAccount).
		Complete(r)
}

func schedulesOfAgent(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return shared.Enqueue(name, cl, func() *agentsv1alpha1.ScheduleList { return &agentsv1alpha1.ScheduleList{} },
		func(list *agentsv1alpha1.ScheduleList, obj client.Object) []string {
			var out []string
			for i := range list.Items {
				agentRef := strings.TrimSpace(list.Items[i].Spec.AgentRef)
				if agentRef != "" && agentRef == obj.GetName() {
					out = append(out, list.Items[i].Name)
				}
			}
			return out
		})
}

func schedulesOfServiceAccount(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return shared.Enqueue(name, cl, func() *agentsv1alpha1.ScheduleList { return &agentsv1alpha1.ScheduleList{} },
		func(list *agentsv1alpha1.ScheduleList, obj client.Object) []string {
			if obj.GetNamespace() != workloadidentity.Namespace {
				return nil
			}
			var out []string
			for i := range list.Items {
				s := &list.Items[i]
				if s.Spec.AddonVerb == nil {
					continue
				}
				if s.Spec.AddonVerb.ServiceAccountRef != "" && s.Spec.AddonVerb.ServiceAccountRef == obj.GetName() {
					out = append(out, s.Name)
					continue
				}
				if s.Status.ServiceAccount != nil && s.Status.ServiceAccount.Name == obj.GetName() {
					out = append(out, s.Name)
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

type resolvedTarget struct {
	ready          bool
	agent          *agentsv1alpha1.Agent
	serviceAccount *agentsv1alpha1.ServiceAccountReference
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

	target, verdict, err := r.validate(ctx, c, &sched)
	if err != nil {
		return ctrl.Result{}, err
	}
	validatedChanged := setValidated(&sched, verdict)
	saChanged := syncServiceAccountStatus(&sched, target.serviceAccount)
	statusChanged := validatedChanged || saChanged

	if sched.Spec.Suspend || sched.Status.DisabledReason != "" || !target.ready {
		if statusChanged {
			return ctrl.Result{}, r.updateStatus(ctx, c, &sched)
		}
		return ctrl.Result{}, nil
	}
	now := r.now()

	// The last fire's Run or addonVerb call, when it has not settled yet.
	if target.agent != nil {
		if missed(&sched, now) {
			if statusChanged {
				if err := r.updateStatus(ctx, c, &sched); err != nil {
					return ctrl.Result{}, err
				}
			}
			return ctrl.Result{}, r.createRun(ctx, c, req.ClusterName.String(), &sched, target.agent, sched.Status.LastRunName)
		}
	} else if missedVerb(&sched, now) {
		if statusChanged {
			if err := r.updateStatus(ctx, c, &sched); err != nil {
				return ctrl.Result{}, err
			}
		}
		if err := r.invokeVerb(ctx, c, req.ClusterName.String(), &sched, *target.serviceAccount, sched.Status.LastRunName); err != nil {
			return ctrl.Result{}, err
		}
		if sched.Status.NextRun == nil {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{RequeueAfter: requeueIn(sched.Status.NextRun.Time, now)}, nil
	} else if expireVerbRetry(&sched, now) {
		statusChanged = true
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
		changed := statusChanged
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
	fireID := RunName(sched.Name, now)
	sched.Status.LastRun = &metav1.Time{Time: now}
	sched.Status.LastRunName = fireID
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

	if target.agent != nil {
		if err := r.createRun(ctx, c, req.ClusterName.String(), &sched, target.agent, fireID); err != nil {
			// Created again from lastRunName by the next reconcile, with backoff.
			return ctrl.Result{}, err
		}
		logger.Info("schedule fired", "run", fireID, "next", next)
	} else {
		if err := r.invokeVerb(ctx, c, req.ClusterName.String(), &sched, *target.serviceAccount, fireID); err != nil {
			// Transient error: retried from lastRunName reusing the same
			// Idempotency-Key until it settles or fireRetryWindow elapses.
			return ctrl.Result{}, err
		}
		logger.Info("schedule fired addon verb", "fireID", fireID,
			"group", sched.Spec.AddonVerb.Group, "resource", sched.Spec.AddonVerb.Resource,
			"name", sched.Spec.AddonVerb.Name, "verb", sched.Spec.AddonVerb.Verb, "next", next)
	}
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
	if sched.Generation != sched.Status.ObservedGeneration {
		return false
	}
	if st := sched.Status.LastVerbStatus; st != nil && st.FireID == sched.Status.LastRunName {
		return false
	}
	if verbCond := apimeta.FindStatusCondition(sched.Status.Conditions, ConditionVerbInvoked); verbCond != nil &&
		strings.HasPrefix(verbCond.Message, sched.Status.LastRunName+":") {
		return false
	}
	c := apimeta.FindStatusCondition(sched.Status.Conditions, ConditionRunCreated)
	return c == nil || c.Status != metav1.ConditionTrue || c.Message != sched.Status.LastRunName
}

// missedVerb reports a claimed addonVerb fire that has not settled (either
// crashed between claim and invocation, or failed transiently and is retrying)
// within fireRetryWindow. Permanently failed fires (403/4xx) are not retried.
func missedVerb(sched *agentsv1alpha1.Schedule, now time.Time) bool {
	if sched.Status.LastRunName == "" || sched.Status.LastRun == nil || now.Sub(sched.Status.LastRun.Time) > fireRetryWindow {
		return false
	}
	if sched.Generation != sched.Status.ObservedGeneration {
		return false
	}
	if runCond := apimeta.FindStatusCondition(sched.Status.Conditions, ConditionRunCreated); runCond != nil &&
		runCond.Status == metav1.ConditionTrue && runCond.Message == sched.Status.LastRunName {
		return false
	}
	if st := sched.Status.LastVerbStatus; st != nil && st.FireID == sched.Status.LastRunName {
		switch st.Outcome {
		case agentsv1alpha1.ScheduleVerbOutcomeSucceeded, agentsv1alpha1.ScheduleVerbOutcomeFailed:
			return false
		case agentsv1alpha1.ScheduleVerbOutcomeRetrying:
			return true
		}
	}
	return true
}

// expireVerbRetry transitions an unsettled addonVerb fire whose retry window
// has elapsed from Retrying (or claimed-without-status) to Failed /
// ReasonInvocationFailed so status does not stay permanently stuck in Retrying.
func expireVerbRetry(sched *agentsv1alpha1.Schedule, now time.Time) bool {
	if sched.Status.LastRunName == "" || sched.Status.LastRun == nil || now.Sub(sched.Status.LastRun.Time) <= fireRetryWindow {
		return false
	}
	fireID := sched.Status.LastRunName
	if st := sched.Status.LastVerbStatus; st != nil && st.FireID == fireID {
		if st.Outcome != agentsv1alpha1.ScheduleVerbOutcomeRetrying {
			return false
		}
		prev := strings.TrimSpace(st.Message)
		msg := "retry window expired"
		if prev != "" {
			msg = clipMessage("retry window expired: "+prev, 1024)
		}
		st.Outcome = agentsv1alpha1.ScheduleVerbOutcomeFailed
		st.Message = msg
		if st.ErrorCode == "" {
			st.ErrorCode = agentsv1alpha1.ReasonInvocationFailed
		}
		apimeta.SetStatusCondition(&sched.Status.Conditions, metav1.Condition{
			Type:               ConditionVerbInvoked,
			Status:             metav1.ConditionFalse,
			Reason:             agentsv1alpha1.ReasonInvocationFailed,
			Message:            clipMessage(fireID+": "+msg, 1024),
			ObservedGeneration: sched.Generation,
		})
		return true
	}
	if sched.Generation != sched.Status.ObservedGeneration {
		return false
	}
	if runCond := apimeta.FindStatusCondition(sched.Status.Conditions, ConditionRunCreated); runCond != nil &&
		runCond.Status == metav1.ConditionTrue && runCond.Message == fireID {
		return false
	}
	msg := "retry window expired"
	sched.Status.LastVerbStatus = &agentsv1alpha1.ScheduleVerbStatus{
		FireID:    fireID,
		Outcome:   agentsv1alpha1.ScheduleVerbOutcomeFailed,
		ErrorCode: agentsv1alpha1.ReasonInvocationFailed,
		Message:   msg,
	}
	apimeta.SetStatusCondition(&sched.Status.Conditions, metav1.Condition{
		Type:               ConditionVerbInvoked,
		Status:             metav1.ConditionFalse,
		Reason:             agentsv1alpha1.ReasonInvocationFailed,
		Message:            clipMessage(fireID+": "+msg, 1024),
		ObservedGeneration: sched.Generation,
	})
	return true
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
		cond.Message = clipMessage(runName+": "+createErr.Error(), 1024)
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

// invokeVerb executes one addonVerb fire using fireID as Idempotency-Key and
// records the result in status.lastVerbStatus and ConditionVerbInvoked. It
// returns a non-nil error only when the failure is retryable (or status
// persistence failed), so permanent 4xx/403 denials do not retry.
func (r *Reconciler) invokeVerb(ctx context.Context, c client.Client, cluster string, sched *agentsv1alpha1.Schedule, sa agentsv1alpha1.ServiceAccountReference, fireID string) error {
	target := *sched.Spec.AddonVerb.DeepCopy()
	var res VerbInvokeResult
	var invokeErr error
	if r.VerbInvoker == nil {
		invokeErr = errors.New("schedule controller has no verb invoker configured")
		res = VerbInvokeResult{
			ErrorCode: agentsv1alpha1.ReasonInvocationFailed,
			Message:   invokeErr.Error(),
			Retryable: false,
		}
	} else {
		res, invokeErr = r.VerbInvoker.Invoke(ctx, VerbInvokeRequest{
			Cluster:        cluster,
			FireID:         fireID,
			ServiceAccount: sa,
			Target:         target,
		})
	}

	attemptAt := metav1.NewTime(r.now())
	var outcome, condReason, condMsg string
	var condStatus metav1.ConditionStatus
	switch {
	case invokeErr == nil:
		outcome = agentsv1alpha1.ScheduleVerbOutcomeSucceeded
		condStatus = metav1.ConditionTrue
		condReason = agentsv1alpha1.ReasonInvoked
		msg := strings.TrimSpace(res.Message)
		if msg == "" {
			if res.StatusCode > 0 {
				msg = fmt.Sprintf("HTTP %d", res.StatusCode)
			} else {
				msg = "invoked"
			}
		}
		res.Message = clipMessage(msg, 1024)
		condMsg = clipMessage(fireID+": "+res.Message, 1024)
	case res.Retryable:
		outcome = agentsv1alpha1.ScheduleVerbOutcomeRetrying
		condStatus = metav1.ConditionFalse
		condReason = agentsv1alpha1.ReasonRetrying
		msg := strings.TrimSpace(res.Message)
		if msg == "" {
			msg = invokeErr.Error()
		}
		res.Message = clipMessage(msg, 1024)
		condMsg = clipMessage(fireID+": "+res.Message, 1024)
	default:
		outcome = agentsv1alpha1.ScheduleVerbOutcomeFailed
		condStatus = metav1.ConditionFalse
		condReason = permanentVerbReason(res)
		msg := strings.TrimSpace(res.Message)
		if msg == "" {
			msg = invokeErr.Error()
		}
		res.Message = clipMessage(msg, 1024)
		condMsg = clipMessage(fireID+": "+res.Message, 1024)
	}

	statusErr := recordVerbOutcome(ctx, c, sched, fireID, outcome, res, condStatus, condReason, condMsg, attemptAt)
	if invokeErr != nil && res.Retryable {
		return errors.Join(fmt.Errorf("invoking addon verb for fire %s: %w", fireID, invokeErr), statusErr)
	}
	return statusErr
}

func recordVerbOutcome(
	ctx context.Context,
	c client.Client,
	sched *agentsv1alpha1.Schedule,
	fireID, outcome string,
	res VerbInvokeResult,
	condStatus metav1.ConditionStatus,
	condReason, condMsg string,
	attemptAt metav1.Time,
) error {
	apply := func(target *agentsv1alpha1.Schedule) {
		attempts := int32(1)
		if target.Status.LastVerbStatus != nil && target.Status.LastVerbStatus.FireID == fireID {
			attempts = target.Status.LastVerbStatus.Attempts + 1
		}
		target.Status.LastVerbStatus = &agentsv1alpha1.ScheduleVerbStatus{
			FireID:        fireID,
			StatusCode:    res.StatusCode,
			Outcome:       outcome,
			ErrorCode:     clipMessage(res.ErrorCode, 128),
			Message:       res.Message,
			Attempts:      attempts,
			LastAttemptAt: &attemptAt,
		}
		apimeta.SetStatusCondition(&target.Status.Conditions, metav1.Condition{
			Type:               ConditionVerbInvoked,
			Status:             condStatus,
			Reason:             condReason,
			Message:            condMsg,
			ObservedGeneration: target.Generation,
		})
	}

	apply(sched)
	err := c.Status().Update(ctx, sched)
	if err == nil || apierrors.IsNotFound(err) {
		return nil
	}
	if !apierrors.IsConflict(err) {
		return err
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var fresh agentsv1alpha1.Schedule
		if err := c.Get(ctx, types.NamespacedName{Name: sched.Name}, &fresh); err != nil {
			return client.IgnoreNotFound(err)
		}
		if fresh.Status.LastRunName != fireID {
			return nil
		}
		apply(&fresh)
		if err := c.Status().Update(ctx, &fresh); err != nil {
			return err
		}
		*sched = fresh
		return nil
	})
}

func permanentVerbReason(res VerbInvokeResult) string {
	switch res.StatusCode {
	case http.StatusForbidden:
		return agentsv1alpha1.ReasonForbidden
	case http.StatusUnauthorized:
		return agentsv1alpha1.ReasonUnauthorized
	case http.StatusBadRequest:
		return agentsv1alpha1.ReasonBadRequest
	case http.StatusNotFound:
		return agentsv1alpha1.ReasonNotFound
	}
	switch res.ErrorCode {
	case agentsv1alpha1.ReasonForbidden:
		return agentsv1alpha1.ReasonForbidden
	case agentsv1alpha1.ReasonUnauthorized:
		return agentsv1alpha1.ReasonUnauthorized
	case agentsv1alpha1.ReasonBadRequest:
		return agentsv1alpha1.ReasonBadRequest
	case agentsv1alpha1.ReasonNotFound:
		return agentsv1alpha1.ReasonNotFound
	}
	return agentsv1alpha1.ReasonInvocationFailed
}

func clipMessage(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

// ServiceAccountName is the default workspace ServiceAccount created for an
// addonVerb Schedule when spec.addonVerb.serviceAccountRef is omitted.
func ServiceAccountName(sched *agentsv1alpha1.Schedule) string {
	return workloadidentity.Name(scheduleIdentityPrefix, sched.Name, sched.UID)
}

func ensureScheduleServiceAccount(ctx context.Context, c client.Client, sched *agentsv1alpha1.Schedule) (string, error) {
	name := ServiceAccountName(sched)
	var owned []metav1.OwnerReference
	if sched.UID != "" {
		owned = []metav1.OwnerReference{{
			APIVersion: agentsv1alpha1.SchemeGroupVersion.String(),
			Kind:       "Schedule",
			Name:       sched.Name,
			UID:        sched.UID,
			Controller: ptr.To(true),
		}}
	}

	account := &corev1.ServiceAccount{}
	err := c.Get(ctx, client.ObjectKey{Namespace: workloadidentity.Namespace, Name: name}, account)
	if apierrors.IsNotFound(err) {
		account = &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       workloadidentity.Namespace,
				Name:            name,
				Labels:          map[string]string{workloadidentity.OwnerLabel: agentsv1alpha1.Owner},
				OwnerReferences: owned,
			},
		}
		err = c.Create(ctx, account)
		if apierrors.IsAlreadyExists(err) {
			return "", fmt.Errorf("ServiceAccount %s/%s exists without %s=%s, outside the add-on's reach",
				workloadidentity.Namespace, name, workloadidentity.OwnerLabel, agentsv1alpha1.Owner)
		}
		if err != nil {
			return "", fmt.Errorf("creating ServiceAccount %s/%s: %w", workloadidentity.Namespace, name, err)
		}
		return name, nil
	}
	if err != nil {
		return "", fmt.Errorf("reading ServiceAccount %s/%s: %w", workloadidentity.Namespace, name, err)
	}

	for _, ref := range account.OwnerReferences {
		if ref.Kind != "Schedule" || ref.APIVersion != agentsv1alpha1.SchemeGroupVersion.String() || sched.UID == "" || ref.UID != sched.UID {
			return "", fmt.Errorf("ServiceAccount %s/%s is owned by %s %q, not Schedule %q",
				workloadidentity.Namespace, name, ref.Kind, ref.Name, sched.Name)
		}
	}
	ownerMatch := len(owned) == 0 || equality.Semantic.DeepEqual(account.OwnerReferences, owned)
	if account.Labels[workloadidentity.OwnerLabel] == agentsv1alpha1.Owner && ownerMatch {
		return name, nil
	}
	labels := maps.Clone(account.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[workloadidentity.OwnerLabel] = agentsv1alpha1.Owner
	account.Labels = labels
	if len(owned) > 0 {
		account.OwnerReferences = owned
	}
	if err := c.Update(ctx, account); err != nil {
		return "", fmt.Errorf("repairing ServiceAccount %s/%s: %w", workloadidentity.Namespace, name, err)
	}
	return name, nil
}

func syncServiceAccountStatus(sched *agentsv1alpha1.Schedule, sa *agentsv1alpha1.ServiceAccountReference) bool {
	if sa == nil {
		if sched.Spec.AddonVerb == nil && sched.Status.ServiceAccount != nil {
			sched.Status.ServiceAccount = nil
			return true
		}
		return false
	}
	if sched.Status.ServiceAccount != nil &&
		sched.Status.ServiceAccount.Namespace == sa.Namespace &&
		sched.Status.ServiceAccount.Name == sa.Name {
		return false
	}
	sched.Status.ServiceAccount = sa.DeepCopy()
	return true
}

// RunName is the Run (or addonVerb fire ID) of a schedule's fire at.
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

// validate checks the schedule spec and resolves its target (Agent for
// agentRef schedules, or scoped ServiceAccount for addonVerb schedules). An
// error is a failed read/write, not a validation verdict.
func (r *Reconciler) validate(ctx context.Context, c client.Client, sched *agentsv1alpha1.Schedule) (resolvedTarget, shared.Verdict, error) {
	if d := strings.TrimSpace(sched.Status.DisabledReason); d != "" && sched.Generation == sched.Status.ObservedGeneration {
		return resolvedTarget{}, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, d), nil
	}
	// An edited spec is judged afresh.
	sched.Status.DisabledReason = ""

	if err := schedulepolicy.ValidateSpec(&sched.Spec); err != nil {
		return resolvedTarget{}, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, err.Error()), nil
	}

	if sched.Spec.AddonVerb != nil {
		if saRef := sched.Spec.AddonVerb.ServiceAccountRef; saRef != "" {
			var sa corev1.ServiceAccount
			switch err := c.Get(ctx, client.ObjectKey{Namespace: workloadidentity.Namespace, Name: saRef}, &sa); {
			case apierrors.IsNotFound(err):
				return resolvedTarget{}, shared.Fail(agentsv1alpha1.ReasonNotFound,
					fmt.Sprintf("spec.addonVerb.serviceAccountRef names ServiceAccount %s/%s, which is not there (or missing label %s=%s)",
						workloadidentity.Namespace, saRef, workloadidentity.OwnerLabel, agentsv1alpha1.Owner)), nil
			case apierrors.IsForbidden(err):
				return resolvedTarget{}, shared.Fail(agentsv1alpha1.ReasonForbidden,
					fmt.Sprintf("spec.addonVerb.serviceAccountRef names ServiceAccount %s/%s, which is forbidden (must carry label %s=%s)",
						workloadidentity.Namespace, saRef, workloadidentity.OwnerLabel, agentsv1alpha1.Owner)), nil
			case err != nil:
				return resolvedTarget{}, shared.Verdict{}, err
			}
			if sa.Labels[workloadidentity.OwnerLabel] != agentsv1alpha1.Owner {
				return resolvedTarget{}, shared.Fail(agentsv1alpha1.ReasonInvalidSpec,
					fmt.Sprintf("spec.addonVerb.serviceAccountRef names ServiceAccount %s/%s without required label %s=%s",
						workloadidentity.Namespace, saRef, workloadidentity.OwnerLabel, agentsv1alpha1.Owner)), nil
			}
			if ref := foreignOwner(&sa, sched); ref != nil {
				return resolvedTarget{}, shared.Fail(agentsv1alpha1.ReasonInvalidSpec,
					fmt.Sprintf("spec.addonVerb.serviceAccountRef %q is owned by %s %q and cannot be used by another schedule",
						saRef, ref.Kind, ref.Name)), nil
			}
			return resolvedTarget{
				ready: true,
				serviceAccount: &agentsv1alpha1.ServiceAccountReference{
					Namespace: workloadidentity.Namespace,
					Name:      saRef,
				},
			}, shared.OK("the schedule is usable"), nil
		}
		saName, err := ensureScheduleServiceAccount(ctx, c, sched)
		if err != nil {
			return resolvedTarget{}, shared.Verdict{}, err
		}
		return resolvedTarget{
			ready: true,
			serviceAccount: &agentsv1alpha1.ServiceAccountReference{
				Namespace: workloadidentity.Namespace,
				Name:      saName,
			},
		}, shared.OK("the schedule is usable"), nil
	}

	if err := runs.ValidateAutomationSession(sched.Spec.Session, nil); err != nil {
		return resolvedTarget{}, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, err.Error()), nil
	}
	agentRef := strings.TrimSpace(sched.Spec.AgentRef)
	var agent agentsv1alpha1.Agent
	switch err := c.Get(ctx, types.NamespacedName{Name: agentRef}, &agent); {
	case apierrors.IsNotFound(err):
		return resolvedTarget{}, shared.Fail(agentsv1alpha1.ReasonUnknownAgentRef, fmt.Sprintf("spec.agentRef names agent %q, which is not there", agentRef)), nil
	case err != nil:
		return resolvedTarget{}, shared.Verdict{}, err
	}
	if err := runs.ValidateAutomationSession(sched.Spec.Session, &agent); err != nil {
		return resolvedTarget{}, shared.Fail(agentsv1alpha1.ReasonInvalidSpec, err.Error()), nil
	}
	// A channelRef naming nothing delivers to the primary channel: the
	// schedule runs, and says where its output goes instead.
	if role := strings.TrimSpace(sched.Spec.ChannelRef); role != "" && !hasRole(&agent.Spec, role) {
		return resolvedTarget{ready: true, agent: &agent}, shared.Fail(agentsv1alpha1.ReasonInvalidSpec,
			fmt.Sprintf("spec.channelRef %q is not a channel of agent %q; output goes to its primary channel", role, agentRef)), nil
	}
	return resolvedTarget{ready: true, agent: &agent}, shared.OK("the schedule is usable"), nil
}

func foreignOwner(sa *corev1.ServiceAccount, sched *agentsv1alpha1.Schedule) *metav1.OwnerReference {
	for i := range sa.OwnerReferences {
		ref := &sa.OwnerReferences[i]
		if ref.Kind != "Schedule" || ref.APIVersion != agentsv1alpha1.SchemeGroupVersion.String() || sched.UID == "" || ref.UID != sched.UID {
			return ref
		}
	}
	return nil
}

func hasRole(spec *agentsv1alpha1.AgentSpec, role string) bool {
	for _, ch := range spec.Channels {
		if ch.Name == role {
			return true
		}
	}
	return false
}
