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

// Package deletion cleans up after a deleted User or Organization. Deleting
// either object is final: there is no recovery window. Both carry
// tenancyv1alpha1.CleanupFinalizer, so the object stays (Terminating) until
// this controller has removed what hangs off it, and is gone once it has.
//
//   - Organization: its child kcp Workspaces, its Memberships, its own kcp
//     Workspace, and the rows naming it in every member's UserMembershipIndex.
//   - User: their personal Organization (through the branch above) and their
//     UserMembershipIndex.
//
// A team workspace is not handled here: it has no object of its own, so the
// tenancy virtual workspace deletes the kcp Workspace and the index rows in
// the request that asks for it.
package deletion

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/leaderelection"
)

// personalOrgPoll is how often a terminating User checks whether its personal
// Organization has finished terminating. The User controller does not watch
// Organizations, and the wait is short.
const personalOrgPoll = 2 * time.Second

// Provisioner is the slice of the kcp Bootstrapper the cleanup needs. Every
// method treats an already-missing workspace as done.
type Provisioner interface {
	ListChildWorkspaces(ctx context.Context, orgUUID string) ([]string, error)
	DeleteChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (deleted bool, err error)
	ListOrgMemberships(ctx context.Context, orgUUID string) ([]string, error)
	DeleteOrgMemberships(ctx context.Context, orgUUID string) error
	DeleteOrgWorkspace(ctx context.Context, orgUUID string) error
}

// Reconciler runs the cleanup for Users and Organizations.
type Reconciler struct {
	client      client.Client
	provisioner Provisioner
}

// SetupWithManager registers the User and Organization cleanup controllers.
func SetupWithManager(mgr manager.Manager, provisioner Provisioner) error {
	r := &Reconciler{client: mgr.GetClient(), provisioner: provisioner}
	if err := builder.ControllerManagedBy(mgr).
		Named("user-deletion").
		For(&tenancyv1alpha1.User{}).
		Complete(reconcile.Func(r.reconcileUser)); err != nil {
		return fmt.Errorf("setting up user deletion controller: %w", err)
	}
	if err := builder.ControllerManagedBy(mgr).
		Named("organization-deletion").
		For(&tenancyv1alpha1.Organization{}).
		Complete(reconcile.Func(r.reconcileOrganization)); err != nil {
		return fmt.Errorf("setting up organization deletion controller: %w", err)
	}
	return nil
}

// NewManager constructs a controller-runtime manager on the workspace that
// holds User and Organization objects. Its own manager, so a crash here does
// not take the bootstrap workqueue down.
func NewManager(cfg *rest.Config, scheme *runtime.Scheme) (manager.Manager, error) {
	return manager.New(cfg, manager.Options{
		Controller:             leaderelection.ControllerOptions(),
		Scheme:                 scheme,
		Metrics:                server.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
	})
}

// ensureFinalizer adds the cleanup finalizer to a live object. Objects are
// created with it; this covers any that were not.
func (r *Reconciler) ensureFinalizer(ctx context.Context, obj client.Object) error {
	if !controllerutil.AddFinalizer(obj, tenancyv1alpha1.CleanupFinalizer) {
		return nil
	}
	return r.client.Update(ctx, obj)
}

// release removes the cleanup finalizer, which lets the object go.
func (r *Reconciler) release(ctx context.Context, obj client.Object) error {
	if !controllerutil.RemoveFinalizer(obj, tenancyv1alpha1.CleanupFinalizer) {
		return nil
	}
	if err := r.client.Update(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func (r *Reconciler) reconcileOrganization(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("organization", req.Name)
	var org tenancyv1alpha1.Organization
	if err := r.client.Get(ctx, req.NamespacedName, &org); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if org.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.ensureFinalizer(ctx, &org)
	}
	if !controllerutil.ContainsFinalizer(&org, tenancyv1alpha1.CleanupFinalizer) {
		return ctrl.Result{}, nil
	}

	// Members are read before anything is removed, and their index rows are
	// stripped first: if a later step fails, the retry still finds the
	// Memberships that say whose rows to strip.
	members, err := r.provisioner.ListOrgMemberships(ctx, org.Name)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("listing memberships of organization %s: %w", org.Name, err)
	}
	for _, member := range members {
		if err := r.removeIndexRows(ctx, member, org.Name); err != nil {
			return ctrl.Result{}, err
		}
	}
	children, err := r.provisioner.ListChildWorkspaces(ctx, org.Name)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("listing workspaces of organization %s: %w", org.Name, err)
	}
	for _, ws := range children {
		if _, err := r.provisioner.DeleteChildWorkspace(ctx, org.Name, ws); err != nil {
			return ctrl.Result{}, fmt.Errorf("deleting workspace %s of organization %s: %w", ws, org.Name, err)
		}
	}
	if err := r.provisioner.DeleteOrgMemberships(ctx, org.Name); err != nil {
		return ctrl.Result{}, fmt.Errorf("deleting memberships of organization %s: %w", org.Name, err)
	}
	if err := r.provisioner.DeleteOrgWorkspace(ctx, org.Name); err != nil {
		return ctrl.Result{}, fmt.Errorf("deleting the workspace of organization %s: %w", org.Name, err)
	}
	if err := r.release(ctx, &org); err != nil {
		return ctrl.Result{}, fmt.Errorf("releasing organization %s: %w", org.Name, err)
	}
	logger.Info("Organization cleaned up", "members", len(members), "workspaces", len(children))
	return ctrl.Result{}, nil
}

func (r *Reconciler) reconcileUser(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("user", req.Name)
	var user tenancyv1alpha1.User
	if err := r.client.Get(ctx, req.NamespacedName, &user); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if user.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.ensureFinalizer(ctx, &user)
	}
	if !controllerutil.ContainsFinalizer(&user, tenancyv1alpha1.CleanupFinalizer) {
		return ctrl.Result{}, nil
	}

	// The personal Organization goes with its user. Its own cleanup runs in
	// the Organization branch; wait here until it is gone.
	if user.Status.PersonalOrg != "" {
		var org tenancyv1alpha1.Organization
		err := r.client.Get(ctx, types.NamespacedName{Name: user.Status.PersonalOrg}, &org)
		switch {
		case err == nil:
			if org.DeletionTimestamp.IsZero() {
				if err := r.client.Delete(ctx, &org); err != nil && !apierrors.IsNotFound(err) {
					return ctrl.Result{}, fmt.Errorf("deleting personal organization %s: %w", org.Name, err)
				}
			}
			return ctrl.Result{RequeueAfter: personalOrgPoll}, nil
		case !apierrors.IsNotFound(err):
			return ctrl.Result{}, fmt.Errorf("getting personal organization %s: %w", user.Status.PersonalOrg, err)
		}
	}

	index := &tenancyv1alpha1.UserMembershipIndex{ObjectMeta: metav1.ObjectMeta{Name: user.Name}}
	if err := r.client.Delete(ctx, index); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, fmt.Errorf("deleting the membership index of user %s: %w", user.Name, err)
	}
	if err := r.release(ctx, &user); err != nil {
		return ctrl.Result{}, fmt.Errorf("releasing user %s: %w", user.Name, err)
	}
	logger.Info("User cleaned up")
	return ctrl.Result{}, nil
}

// removeIndexRows drops every row naming orgUUID (the organization itself and
// its workspaces) from userName's UserMembershipIndex.
func (r *Reconciler) removeIndexRows(ctx context.Context, userName, orgUUID string) error {
	var index tenancyv1alpha1.UserMembershipIndex
	if err := r.client.Get(ctx, types.NamespacedName{Name: userName}, &index); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("getting the membership index of user %s: %w", userName, err)
	}
	kept := index.Spec.Entries[:0]
	for _, entry := range index.Spec.Entries {
		if entry.OrgUUID != orgUUID {
			kept = append(kept, entry)
		}
	}
	if len(kept) == len(index.Spec.Entries) {
		return nil
	}
	index.Spec.Entries = kept
	// A conflict is returned, so the reconcile is retried rather than the
	// row left behind.
	if err := r.client.Update(ctx, &index); err != nil {
		return fmt.Errorf("removing organization %s from the membership index of user %s: %w", orgUUID, userName, err)
	}
	return nil
}
