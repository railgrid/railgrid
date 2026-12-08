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

// Package controllers holds the guestbook add-on's reconcilers. They run
// over every workspace that bound the add-on, as the add-on.
package controllers

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	guestbookv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart-database/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/quickstart-database/entries"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
)

// Finalizer holds a Guestbook until its entries are deleted from the
// database. kcp deletes every Guestbook of a workspace that unbinds the
// add-on, or is itself deleted, and waits for it: a book's rows never
// outlive it.
const Finalizer = "guestbook.railgrid.ai/entries"

// GuestbookReconciler keeps a Guestbook's status and holds it until its
// entries are gone.
type GuestbookReconciler struct {
	manager mcmanager.Manager
	db      *database.DB
}

// SetupGuestbooks registers the Guestbook reconciler on mgr.
func SetupGuestbooks(db *database.DB) func(mcmanager.Manager) error {
	return func(mgr mcmanager.Manager) error {
		return mcbuilder.ControllerManagedBy(mgr).
			Named("guestbook").
			For(&guestbookv1alpha1.Guestbook{}).
			Complete(&GuestbookReconciler{manager: mgr, db: db})
	}
}

// Reconcile brings one Guestbook's status to its spec, and deletes its
// entries once it is deleted. The request names the workspace the Guestbook
// is in: its client, and its rows of the database.
func (r *GuestbookReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	workspace, err := r.manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	client := workspace.GetClient()

	var book guestbookv1alpha1.Guestbook
	if err := client.Get(ctx, req.NamespacedName, &book); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !book.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(&book, Finalizer) {
			return ctrl.Result{}, nil
		}
		// An error leaves the finalizer, and the request is retried with
		// backoff: the book goes once its rows have.
		if err := entries.Delete(ctx, r.db.Workspace(string(req.ClusterName)), string(book.UID)); err != nil {
			return ctrl.Result{}, err
		}
		controllerutil.RemoveFinalizer(&book, Finalizer)
		return ctrl.Result{}, client.Update(ctx, &book)
	}
	if controllerutil.AddFinalizer(&book, Finalizer) {
		// The update is a new event: the status is written on that one.
		return ctrl.Result{}, client.Update(ctx, &book)
	}

	condition := metav1.Condition{
		Type:               guestbookv1alpha1.ConditionReady,
		Status:             metav1.ConditionTrue,
		Reason:             "Open",
		Message:            "The guestbook takes signatures.",
		ObservedGeneration: book.Generation,
	}
	if book.Spec.Closed {
		condition.Status, condition.Reason, condition.Message = metav1.ConditionFalse, "Closed", "The guestbook is closed: its entries stay, and it takes no more."
	}
	current := meta.FindStatusCondition(book.Status.Conditions, condition.Type)
	if book.Status.ObservedGeneration == book.Generation && current != nil &&
		current.Status == condition.Status && current.Reason == condition.Reason && current.ObservedGeneration == book.Generation {
		return ctrl.Result{}, nil
	}
	book.Status.ObservedGeneration = book.Generation
	meta.SetStatusCondition(&book.Status.Conditions, condition)
	return ctrl.Result{}, client.Status().Update(ctx, &book)
}
