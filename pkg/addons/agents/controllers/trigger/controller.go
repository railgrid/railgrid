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

// Package trigger reconciles Triggers' Validated condition: the agent and
// webhook named are there, every filter key is one the matcher reads (an
// unknown key is ignored on delivery, so a typo is a filter that lets
// everything through), there is a task to run, and the channelRef is a
// channel of the agent. A Trigger is fired by the webhook it routes from
// (pkg/addons/agents/webhooks), not here.
package trigger

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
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
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/triggerfilter"
)

// Reconciler keeps every Trigger's Validated condition.
type Reconciler struct {
	Manager mcmanager.Manager
}

// SetupWithManager wires the reconciler: a Trigger is reconciled when it
// changes and when the Agent or Webhook it names comes or goes.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("agents-trigger").
		For(&agentsv1alpha1.Trigger{}).
		Watches(&agentsv1alpha1.Agent{}, triggersNaming(func(t *agentsv1alpha1.Trigger) string { return t.Spec.AgentRef })).
		Watches(&agentsv1alpha1.Webhook{}, triggersNaming(func(t *agentsv1alpha1.Trigger) string { return t.Spec.WebhookRef })).
		Complete(r)
}

func triggersNaming(ref func(*agentsv1alpha1.Trigger) string) func(multicluster.ClusterName, cluster.Cluster) mchandler.EventHandler {
	return func(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
		return shared.Enqueue(name, cl, func() *agentsv1alpha1.TriggerList { return &agentsv1alpha1.TriggerList{} },
			func(list *agentsv1alpha1.TriggerList, obj client.Object) []string {
				var out []string
				for i := range list.Items {
					if strings.TrimSpace(ref(&list.Items[i])) == obj.GetName() {
						out = append(out, list.Items[i].Name)
					}
				}
				return out
			})
	}
}

// Reconcile handles one Trigger.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()
	var trig agentsv1alpha1.Trigger
	if err := c.Get(ctx, req.NamespacedName, &trig); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !trig.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	verdict, err := validate(ctx, c, &trig)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !shared.SetCondition(&trig.Status.Conditions, trig.Generation, agentsv1alpha1.ConditionValidated,
		agentsv1alpha1.ReasonValid, verdict.Reason, verdict.Message) {
		return ctrl.Result{}, nil
	}
	if err := c.Status().Update(ctx, &trig); err != nil && !apierrors.IsConflict(err) {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// validate is the first problem with the trigger. An error is a failed read.
func validate(ctx context.Context, c client.Client, trig *agentsv1alpha1.Trigger) (shared.Verdict, error) {
	if unknown := triggerfilter.UnknownKeys(trig.Spec.Filter); len(unknown) > 0 {
		return shared.Fail(agentsv1alpha1.ReasonUnknownFilterKey, fmt.Sprintf(
			"spec.filter key(s) %s are not filter keys and are ignored on delivery; use %s",
			strings.Join(unknown, ", "), strings.Join(triggerfilter.KnownKeys, ", "))), nil
	}
	if strings.TrimSpace(trig.Spec.Task) == "" {
		return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.task is empty: a delivery that passes the filter has nothing to run"), nil
	}
	var wh agentsv1alpha1.Webhook
	switch err := c.Get(ctx, types.NamespacedName{Name: strings.TrimSpace(trig.Spec.WebhookRef)}, &wh); {
	case apierrors.IsNotFound(err):
		return shared.Fail(agentsv1alpha1.ReasonUnknownWebhookRef, fmt.Sprintf("spec.webhookRef names webhook %q, which is not there", trig.Spec.WebhookRef)), nil
	case err != nil:
		return shared.Verdict{}, err
	}
	var agent agentsv1alpha1.Agent
	switch err := c.Get(ctx, types.NamespacedName{Name: strings.TrimSpace(trig.Spec.AgentRef)}, &agent); {
	case apierrors.IsNotFound(err):
		return shared.Fail(agentsv1alpha1.ReasonUnknownAgentRef, fmt.Sprintf("spec.agentRef names agent %q, which is not there", trig.Spec.AgentRef)), nil
	case err != nil:
		return shared.Verdict{}, err
	}
	if role := strings.TrimSpace(trig.Spec.ChannelRef); role != "" {
		found := false
		for _, ch := range agent.Spec.Channels {
			found = found || ch.Name == role
		}
		if !found {
			return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, fmt.Sprintf(
				"spec.channelRef %q is not a channel of agent %q; output goes to its primary channel", role, agent.Name)), nil
		}
	}
	return shared.OK("the trigger is usable"), nil
}
