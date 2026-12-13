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

// Package model reconciles Models against their providers. It calls nothing
// outside kcp: a Model is Ready when its ModelProvider is there and Ready and
// lists the model id, which is what the provider's own reconciler found out.
// A provider nobody can list (codex) takes any id.
//
// It also settles the workspace's default: of the Models marked default, the
// one resolve.DefaultOf honours gets Default=True and the others
// Default=False naming it. A change to any Model can move that, so every
// Model event wakes the ones marked default.
package model

import (
	"context"
	"fmt"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// Reconciler keeps every Model's status true.
type Reconciler struct {
	Manager mcmanager.Manager
}

// SetupWithManager wires the reconciler into the multicluster manager: a
// Model is reconciled when its spec changes, when its provider changes
// (status included: that is where Ready and the models are), and when any
// Model's spec changes or a Model comes or goes, for the default.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("ai-model").
		For(&aiv1alpha1.Model{}, mcbuilder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&aiv1alpha1.ModelProvider{}, modelsOfProvider).
		Watches(&aiv1alpha1.Model{}, defaultModels, mcbuilder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

func enqueue(name multicluster.ClusterName, cl cluster.Cluster, pick func(obj client.Object, m *aiv1alpha1.Model) bool) mchandler.EventHandler {
	return mchandler.ForCluster(handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		var models aiv1alpha1.ModelList
		if err := cl.GetClient().List(ctx, &models); err != nil {
			klog.FromContext(ctx).Error(err, "listing models")
			return nil
		}
		var requests []reconcile.Request
		for i := range models.Items {
			if pick(obj, &models.Items[i]) {
				requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: models.Items[i].Name}})
			}
		}
		return requests
	}), name)
}

// modelsOfProvider enqueues the Models that name the provider.
func modelsOfProvider(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return enqueue(name, cl, func(obj client.Object, m *aiv1alpha1.Model) bool {
		return m.Spec.ProviderRef.Name == obj.GetName()
	})
}

// defaultModels enqueues the Models marked default.
func defaultModels(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return enqueue(name, cl, func(_ client.Object, m *aiv1alpha1.Model) bool { return m.Spec.Default })
}

// Reconcile validates one Model.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()
	var model aiv1alpha1.Model
	if err := c.Get(ctx, req.NamespacedName, &model); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if model.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}

	status := model.Status.DeepCopy()
	status.ObservedGeneration = model.Generation
	reason, message := r.verdict(ctx, c, &model)
	set(status, &model, aiv1alpha1.ConditionReady, reason, message)

	if model.Spec.Default {
		var models aiv1alpha1.ModelList
		if err := c.List(ctx, &models); err != nil {
			return ctrl.Result{}, err
		}
		if honoured := resolve.DefaultOf(models.Items); honoured == nil || honoured.Name == model.Name {
			set(status, &model, aiv1alpha1.ConditionDefault, "", "this is the workspace's default model")
		} else {
			set(status, &model, aiv1alpha1.ConditionDefault, aiv1alpha1.ReasonDefaultOverridden,
				fmt.Sprintf("model %q is the workspace's default: it was marked default first", honoured.Name))
		}
	} else {
		apimeta.RemoveStatusCondition(&status.Conditions, aiv1alpha1.ConditionDefault)
	}

	if equalStatus(&model.Status, status) {
		return ctrl.Result{}, nil
	}
	model.Status = *status
	if err := c.Status().Update(ctx, &model); err != nil {
		if apierrors.IsConflict(err) {
			// The cached object was older than the stored one, and a newer
			// one whose status alone changed does not come back through the
			// watch (the predicate drops it): try again.
			return ctrl.Result{RequeueAfter: conflictRetry}, nil
		}
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// conflictRetry is how soon a status write that lost to a newer object is
// tried again.
const conflictRetry = time.Second

// verdict is why the Model cannot be used, or an empty reason and a message
// saying it can.
func (r *Reconciler) verdict(ctx context.Context, c client.Client, model *aiv1alpha1.Model) (reason, message string) {
	var provider aiv1alpha1.ModelProvider
	err := c.Get(ctx, types.NamespacedName{Name: model.Spec.ProviderRef.Name}, &provider)
	switch {
	case apierrors.IsNotFound(err):
		return aiv1alpha1.ReasonProviderNotFound, fmt.Sprintf("model provider %q is not there", model.Spec.ProviderRef.Name)
	case err != nil:
		return aiv1alpha1.ReasonProviderNotFound, fmt.Sprintf("model provider %q could not be read: %v", model.Spec.ProviderRef.Name, err)
	}
	ready := apimeta.FindStatusCondition(provider.Status.Conditions, aiv1alpha1.ConditionReady)
	if ready == nil || ready.Status != metav1.ConditionTrue || provider.Status.ObservedGeneration != provider.Generation {
		why := "it has not been checked yet"
		if ready != nil && ready.Status == metav1.ConditionFalse {
			why = ready.Message
		}
		return aiv1alpha1.ReasonProviderNotReady, fmt.Sprintf("model provider %q is not ready: %s", provider.Name, why)
	}
	if provider.Spec.Type == aiv1alpha1.ModelProviderCodex || provider.Spec.Type == aiv1alpha1.ModelProviderAntigravity {
		return "", fmt.Sprintf("model provider %q is ready; a %s credential takes any model id", provider.Name, provider.Spec.Type)
	}
	if !slices.Contains(provider.Status.Models, model.Spec.Model) {
		return aiv1alpha1.ReasonModelNotServed, fmt.Sprintf("model provider %q does not list %q among the %d model(s) it serves", provider.Name, model.Spec.Model, len(provider.Status.Models))
	}
	return "", fmt.Sprintf("model provider %q is ready and serves %q", provider.Name, model.Spec.Model)
}

// set records a condition: True with message when reason is empty, else
// False.
func set(status *aiv1alpha1.ModelStatus, model *aiv1alpha1.Model, conditionType, reason, message string) {
	trueReason := aiv1alpha1.ReasonReady
	if conditionType == aiv1alpha1.ConditionDefault {
		trueReason = "Honoured"
	}
	condition := metav1.Condition{Type: conditionType, Status: metav1.ConditionTrue, Reason: trueReason, Message: message, ObservedGeneration: model.Generation}
	if reason != "" {
		condition.Status, condition.Reason = metav1.ConditionFalse, reason
	}
	apimeta.SetStatusCondition(&status.Conditions, condition)
}

// equalStatus reports whether writing b over a would change anything.
func equalStatus(a, b *aiv1alpha1.ModelStatus) bool {
	if a.ObservedGeneration != b.ObservedGeneration || len(a.Conditions) != len(b.Conditions) {
		return false
	}
	for i := range a.Conditions {
		x, y := a.Conditions[i], b.Conditions[i]
		if x.Type != y.Type || x.Status != y.Status || x.Reason != y.Reason || x.Message != y.Message || x.ObservedGeneration != y.ObservedGeneration {
			return false
		}
	}
	return true
}
