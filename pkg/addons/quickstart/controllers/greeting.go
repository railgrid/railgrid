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

// Package controllers holds the quickstart add-on's reconcilers. They run
// over every workspace that bound the add-on, as the add-on.
package controllers

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	quickstartv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart/apis/v1alpha1"
)

// Message is the greeting of a Greeting.
func Message(greeting *quickstartv1alpha1.Greeting) string {
	return "Hello, " + greeting.Spec.Name + "!"
}

// GreetingReconciler writes a Greeting's message into its status.
type GreetingReconciler struct {
	manager mcmanager.Manager
}

// SetupGreetings registers the Greeting reconciler on mgr.
func SetupGreetings(mgr mcmanager.Manager) error {
	return mcbuilder.ControllerManagedBy(mgr).
		Named("quickstart-greeting").
		For(&quickstartv1alpha1.Greeting{}).
		Complete(&GreetingReconciler{manager: mgr})
}

// Reconcile brings one Greeting's status to its spec. The request names the
// workspace the Greeting is in; its client is that workspace's.
func (r *GreetingReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	workspace, err := r.manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	client := workspace.GetClient()

	var greeting quickstartv1alpha1.Greeting
	if err := client.Get(ctx, req.NamespacedName, &greeting); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	message := Message(&greeting)
	if greeting.Status.Message == message && greeting.Status.ObservedGeneration == greeting.Generation {
		return ctrl.Result{}, nil
	}
	greeting.Status.Message = message
	greeting.Status.ObservedGeneration = greeting.Generation
	meta.SetStatusCondition(&greeting.Status.Conditions, metav1.Condition{
		Type:               quickstartv1alpha1.ConditionReady,
		Status:             metav1.ConditionTrue,
		Reason:             "Greeted",
		Message:            message,
		ObservedGeneration: greeting.Generation,
	})
	return ctrl.Result{}, client.Status().Update(ctx, &greeting)
}
