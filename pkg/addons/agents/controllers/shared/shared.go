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

// Package shared holds what the agents add-on's reconcilers have in common:
// writing a condition, and enqueueing the objects of a workspace another
// object's change concerns.
package shared

import (
	"context"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
)

// SetCondition records a condition for generation: True with message when
// reason is empty, else False with reason. It reports whether anything
// changed.
func SetCondition(conditions *[]metav1.Condition, generation int64, conditionType, trueReason, reason, message string) bool {
	c := metav1.Condition{Type: conditionType, Status: metav1.ConditionTrue, Reason: trueReason, Message: message, ObservedGeneration: generation}
	if reason != "" {
		c.Status, c.Reason = metav1.ConditionFalse, reason
	}
	return apimeta.SetStatusCondition(conditions, c)
}

// Verdict is one condition's outcome: an empty Reason is True.
type Verdict struct {
	Reason  string
	Message string
}

// OK is a True verdict saying message.
func OK(message string) Verdict { return Verdict{Message: message} }

// Fail is a False verdict.
func Fail(reason, message string) Verdict { return Verdict{Reason: reason, Message: message} }

// Enqueue maps an event in a workspace to the objects of list pick names,
// by name.
func Enqueue[L client.ObjectList](name multicluster.ClusterName, cl cluster.Cluster, newList func() L, names func(list L, obj client.Object) []string) mchandler.EventHandler {
	return mchandler.ForCluster(handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		list := newList()
		if err := cl.GetClient().List(ctx, list); err != nil {
			klog.FromContext(ctx).Error(err, "listing to enqueue", "for", obj.GetName())
			return nil
		}
		var requests []reconcile.Request
		for _, n := range names(list, obj) {
			requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: n}})
		}
		return requests
	}), name)
}

// AgentsNaming enqueues the Agents for which refs, applied to one Agent,
// contains the event's object.
func AgentsNaming(refs func(spec *agentsv1alpha1.AgentSpec) []string) func(multicluster.ClusterName, cluster.Cluster) mchandler.EventHandler {
	return func(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
		return Enqueue(name, cl, func() *agentsv1alpha1.AgentList { return &agentsv1alpha1.AgentList{} },
			func(list *agentsv1alpha1.AgentList, obj client.Object) []string {
				var out []string
				for i := range list.Items {
					for _, ref := range refs(&list.Items[i].Spec) {
						if ref == obj.GetName() {
							out = append(out, list.Items[i].Name)
							break
						}
					}
				}
				return out
			})
	}
}

// ChannelOwner is the Agent that talks on the Channel name, of all the
// Agents that name it: the oldest, then the first by name. Every other one
// has a ChannelConflict.
func ChannelOwner(agents []agentsv1alpha1.Agent, name string) *agentsv1alpha1.Agent {
	var owner *agentsv1alpha1.Agent
	for i := range agents {
		a := &agents[i]
		if !a.DeletionTimestamp.IsZero() || !a.Spec.HasChannel(name) {
			continue
		}
		if owner == nil || a.CreationTimestamp.Before(&owner.CreationTimestamp) ||
			(a.CreationTimestamp.Equal(&owner.CreationTimestamp) && a.Name < owner.Name) {
			owner = a
		}
	}
	return owner
}
