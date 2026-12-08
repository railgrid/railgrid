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

// Package controllers holds the oncall add-on's reconcilers. They run over
// every workspace that bound the add-on, as the add-on.
package controllers

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	oncallv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart-backend/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/quickstart-backend/shifts"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
)

// Finalizer holds a Rota until its shifts are deleted from the database.
// kcp deletes every Rota of a workspace that unbinds the add-on, or is
// itself deleted, and waits for it: a Rota's rows never outlive it.
const Finalizer = "oncall.railgrid.ai/shifts"

// RotaReconciler plans a Rota's shifts into the database whenever its spec
// changes, and says so in its status.
type RotaReconciler struct {
	manager mcmanager.Manager
	db      *database.DB
}

// SetupRotas registers the Rota reconciler on mgr.
func SetupRotas(db *database.DB) func(mcmanager.Manager) error {
	return func(mgr mcmanager.Manager) error {
		return mcbuilder.ControllerManagedBy(mgr).
			Named("rota").
			For(&oncallv1alpha1.Rota{}).
			Complete(&RotaReconciler{manager: mgr, db: db})
	}
}

// Reconcile brings one Rota's shifts and status to its spec. The request
// names the workspace the Rota is in: its client, and its rows of the
// database.
//
// The shifts are written before the status that says they are: a status
// that is not written (a conflict, a restart) leaves the generation
// unobserved, and the next reconcile plans the same shifts again. Nothing is
// on a clock: the plan depends on the spec alone.
func (r *RotaReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	workspace, err := r.manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	kube := workspace.GetClient()
	rows := r.db.Workspace(string(req.ClusterName))

	var rota oncallv1alpha1.Rota
	if err := kube.Get(ctx, req.NamespacedName, &rota); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !rota.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(&rota, Finalizer) {
			return ctrl.Result{}, nil
		}
		if err := shifts.Delete(ctx, rows, string(rota.UID)); err != nil {
			return ctrl.Result{}, err
		}
		controllerutil.RemoveFinalizer(&rota, Finalizer)
		return ctrl.Result{}, kube.Update(ctx, &rota)
	}
	if controllerutil.AddFinalizer(&rota, Finalizer) {
		// The update is a new event: the shifts are planned on that one.
		return ctrl.Result{}, kube.Update(ctx, &rota)
	}

	ready := meta.FindStatusCondition(rota.Status.Conditions, oncallv1alpha1.ConditionReady)
	if rota.Status.ObservedGeneration == rota.Generation && ready != nil && ready.Status == metav1.ConditionTrue {
		return ctrl.Result{}, nil
	}
	planned := shifts.Plan(&rota)
	if err := shifts.Replace(ctx, rows, string(rota.UID), planned); err != nil {
		// Backed off and retried; the status says why meanwhile.
		_ = setStatus(ctx, kube, &rota, nil, metav1.ConditionFalse, "DatabaseUnavailable", "The shifts could not be written to the database; retrying.")
		return ctrl.Result{}, err
	}
	message := fmt.Sprintf("%d shifts planned for %d members.", len(planned), len(rota.Spec.Members))
	return ctrl.Result{}, setStatus(ctx, kube, &rota, planned, metav1.ConditionTrue, "Planned", message)
}

// setStatus writes what was planned into the Rota's status.
func setStatus(ctx context.Context, kube client.Client, rota *oncallv1alpha1.Rota, planned []shifts.Shift, status metav1.ConditionStatus, reason, message string) error {
	if status == metav1.ConditionTrue {
		rota.Status.ObservedGeneration = rota.Generation
		rota.Status.Members = int32(len(rota.Spec.Members))
		rota.Status.Shifts = int32(len(planned))
		rota.Status.Until = nil
		if len(planned) > 0 {
			until := metav1.NewTime(planned[len(planned)-1].End)
			rota.Status.Until = &until
		}
	}
	meta.SetStatusCondition(&rota.Status.Conditions, metav1.Condition{
		Type:               oncallv1alpha1.ConditionReady,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: rota.Generation,
	})
	return kube.Status().Update(ctx, rota)
}
