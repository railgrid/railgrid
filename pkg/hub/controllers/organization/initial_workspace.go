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

package organization

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

// organizationReconciler owns an Organization's kcp workspace for its whole
// life, and the one-time bootstrap of a new one: its creator's admin
// Membership and its first Workspace. Access in that Workspace, and the
// index rows that make the Organization visible, follow from those like they
// do for any other Membership and Workspace.
type organizationReconciler struct{ *Reconciler }

func creatorName(org *tenancyv1alpha1.Organization) string {
	if org.Spec.Personal && org.Labels[tenancyv1alpha1.OrganizationPersonalOwnerLabel] != "" {
		return org.Labels[tenancyv1alpha1.OrganizationPersonalOwnerLabel]
	}
	return org.Labels[tenancyv1alpha1.OrganizationCreatorLabel]
}

func organizationCreator(obj client.Object) []string {
	name := creatorName(obj.(*tenancyv1alpha1.Organization))
	if name == "" {
		return nil
	}
	return []string{name}
}

func (r *organizationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var org tenancyv1alpha1.Organization
	// Never use cached bootstrap state to decide whether to write.
	if err := r.reader().Get(ctx, req.NamespacedName, &org); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if org.DeletionTimestamp != nil {
		return r.finalize(ctx, &org)
	}
	// Before the kcp workspace exists.
	if controllerutil.AddFinalizer(&org, tenancyv1alpha1.OrganizationFinalizer) {
		if err := r.client.Update(ctx, &org); err != nil {
			return ctrl.Result{}, err
		}
	}

	if !needsOrganizationBootstrap(&org) {
		// The kcp workspace is kept whatever the bootstrap did.
		ready, err := r.provisioner.EnsureOrgWorkspace(ctx, org.Name)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("ensuring the Organization workspace: %w", err)
		}
		if !ready {
			return ctrl.Result{RequeueAfter: provisionPoll}, nil
		}
		return ctrl.Result{}, nil
	}
	var user tenancyv1alpha1.User
	accessInitialized := apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionInitialWorkspaceAccessInitialized)
	// Once a shared org's access has been handed off, the remaining work
	// belongs to the organization. Its creator may have left and deleted
	// their account; no later step needs that user.
	if org.Spec.Personal || !accessInitialized {
		if err := r.reader().Get(ctx, types.NamespacedName{Name: creatorName(&org)}, &user); err != nil {
			if apierrors.IsNotFound(err) {
				return ctrl.Result{}, nil
			} // User watch resumes pending orgs.
			return ctrl.Result{}, err
		}
		if user.DeletionTimestamp != nil {
			// Its User is going, and the personal Organization with it.
			return ctrl.Result{}, nil
		}
	}
	if org.Status.DefaultWorkspace == "" {
		// Persisted before anything is made under it: a failed or
		// conflicting write cannot make a workspace under a second name.
		org.Status.DefaultWorkspace = uuid.NewString()
		if err := r.client.Status().Update(ctx, &org); err != nil {
			return ctrl.Result{}, fmt.Errorf("persisting organization bootstrap identity: %w", err)
		}
	}
	return r.reconcileBootstrap(ctx, &user, &org)
}

// finalize removes the Organization's kcp workspace, and with it the team and
// add-on workspaces inside, then lets the Organization go. Its Memberships and
// Workspaces are owned by it and collected after; until then they are
// skipped as belonging to an Organization that is going.
func (r *organizationReconciler) finalize(ctx context.Context, org *tenancyv1alpha1.Organization) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(org, tenancyv1alpha1.OrganizationFinalizer) {
		return ctrl.Result{}, nil
	}
	gone, err := r.provisioner.DeleteOrgWorkspace(ctx, org.Name)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("deleting the Organization workspace: %w", err)
	}
	if !gone {
		return ctrl.Result{RequeueAfter: deletePoll}, nil
	}
	controllerutil.RemoveFinalizer(org, tenancyv1alpha1.OrganizationFinalizer)
	if err := r.client.Update(ctx, org); err != nil {
		return ctrl.Result{}, err
	}
	klog.FromContext(ctx).Info("Removed the deleted Organization's workspace", "organization", org.Name)
	return ctrl.Result{}, nil
}

func needsOrganizationBootstrap(org *tenancyv1alpha1.Organization) bool {
	return creatorName(org) != "" && !apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized)
}

// reconcileBootstrap runs the one-time bootstrap shared by personal and
// shared organizations, recording each step as a condition:
//
//	WorkspaceReady          the Organization's kcp workspace
//	MembershipReady         the creator's admin Membership
//	IndexSynced             the creator's index shows the Organization
//	DefaultWorkspaceReady   the first Workspace is Ready, its creator's
//	                        access in it included (DefaultWorkspaceAdminReady)
//
// The Membership and the Workspace are written once: after the access
// handoff (InitialWorkspaceAccessInitialized) a creator removed from either
// stays removed.
func (r *organizationReconciler) reconcileBootstrap(ctx context.Context, user *tenancyv1alpha1.User, org *tenancyv1alpha1.Organization) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("organization", org.Name)
	accessInitialized := apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionInitialWorkspaceAccessInitialized)
	desiredPath := orgWorkspaceParent + ":" + org.Name
	changed := false
	if org.Status.WorkspacePath != desiredPath {
		org.Status.WorkspacePath = desiredPath
		changed = true
	}
	set := func(c metav1.Condition) {
		if setCondition(&org.Status.Conditions, c, org.Generation) {
			changed = true
		}
	}
	var stepErr error

	// The creator's admin Membership. It needs no kcp workspace, so it comes
	// first: the Organization is the creator's as soon as it can be.
	membershipOK := accessInitialized
	if !accessInitialized {
		if err := ensureMembership(ctx, r.client, org, org.Name, "", user.Name, tenancyv1alpha1.MembershipRoleAdmin); err != nil {
			logger.Error(err, "Writing admin Membership failed; will retry")
			set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionMembershipReady, Status: metav1.ConditionFalse, Reason: reasonMembershipFailed, Message: err.Error()})
			stepErr = err
		} else {
			membershipOK = true
		}
	}
	if membershipOK {
		set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionMembershipReady, Status: metav1.ConditionTrue, Reason: reasonMembershipReady, Message: "Admin Membership for " + creatorName(org) + " written."})
	}

	// The creator's index, which the membership projection writes.
	indexOK := accessInitialized
	if !indexOK && membershipOK {
		var index tenancyv1alpha1.UserMembershipIndex
		err := r.reader().Get(ctx, types.NamespacedName{Name: user.Name}, &index)
		if err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		indexOK = err == nil && indexOfEntry(index.Spec.Entries, org.Name, "") >= 0
	}
	if indexOK {
		set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionIndexSynced, Status: metav1.ConditionTrue, Reason: reasonIndexSynced, Message: "The creator's membership index shows the organization."})
	} else {
		set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionIndexSynced, Status: metav1.ConditionFalse, Reason: reasonAwaitingMembership, Message: "Waiting for the creator's membership index to show the organization."})
	}

	// Publish the creator's access before the slow kcp steps: the create
	// endpoint waits for exactly this.
	if changed {
		if err := r.client.Status().Update(ctx, org); err != nil {
			return ctrl.Result{}, fmt.Errorf("publishing initial organization access: %w", err)
		}
		changed = false
	}

	// The kcp workspace. kcp makes it in another logical cluster, so it is
	// looked at again rather than waited for.
	var result ctrl.Result
	workspaceOK, err := r.provisioner.EnsureOrgWorkspace(ctx, org.Name)
	switch {
	case err != nil:
		logger.Error(err, "Provisioning Organization workspace failed; will retry")
		set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionWorkspaceReady, Status: metav1.ConditionFalse, Reason: reasonWorkspaceProvisioningFailed, Message: err.Error()})
		stepErr = err
	case !workspaceOK:
		set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionWorkspaceReady, Status: metav1.ConditionFalse, Reason: reasonAwaitingWorkspace, Message: "Waiting for kcp to make " + desiredPath + " Ready."})
		result.RequeueAfter = provisionPoll
	default:
		set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionWorkspaceReady, Status: metav1.ConditionTrue, Reason: reasonWorkspaceProvisioned, Message: "kcp Workspace " + desiredPath + " is Ready."})
	}

	// The first Workspace.
	defaultWorkspaceOK := false
	switch {
	case !workspaceOK:
		set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionDefaultWorkspaceReady, Status: metav1.ConditionFalse, Reason: reasonAwaitingWorkspace, Message: "Default Workspace deferred until the Org workspace is Ready."})
	default:
		ws, err := r.ensureDefaultWorkspace(ctx, org, user.Name, accessInitialized)
		switch {
		case err != nil:
			logger.Error(err, "Requesting the default Workspace failed; will retry")
			set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionDefaultWorkspaceReady, Status: metav1.ConditionFalse, Reason: reasonDefaultWorkspaceProvisioningFailed, Message: err.Error()})
			stepErr = err
		case ws == nil:
			// Removed after the handoff: the bootstrap is over without it.
			defaultWorkspaceOK = true
			set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionDefaultWorkspaceReady, Status: metav1.ConditionTrue, Reason: reasonDefaultWorkspaceProvisioned, Message: "The default Workspace was provisioned and has since been removed."})
		case ws.Status.Phase == tenancyv1alpha1.WorkspacePhaseReady:
			defaultWorkspaceOK = true
			set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionDefaultWorkspaceReady, Status: metav1.ConditionTrue, Reason: reasonDefaultWorkspaceProvisioned, Message: "Workspace " + ws.Name + " is Ready."})
		case ws.Status.Phase == tenancyv1alpha1.WorkspacePhaseFailed:
			set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionDefaultWorkspaceReady, Status: metav1.ConditionFalse, Reason: reasonDefaultWorkspaceProvisioningFailed, Message: ws.Status.Message})
		default:
			set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionDefaultWorkspaceReady, Status: metav1.ConditionFalse, Reason: reasonAwaitingDefaultWorkspace, Message: "Waiting for Workspace " + ws.Name + " to be Ready."})
		}
	}
	// The Workspace is Ready only once its members are bound in kcp.
	if defaultWorkspaceOK {
		set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionDefaultWorkspaceAdminReady, Status: metav1.ConditionTrue, Reason: reasonWorkspaceAdminReady, Message: "The organization's administrators are bound in the default Workspace."})
	} else {
		set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionDefaultWorkspaceAdminReady, Status: metav1.ConditionFalse, Reason: reasonAwaitingDefaultWorkspace, Message: "Waiting for the default Workspace."})
	}

	if membershipOK && indexOK && defaultWorkspaceOK {
		set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionInitialWorkspaceAccessInitialized, Status: metav1.ConditionTrue, Reason: reasonAllStepsReady, Message: "Initial access setup completed."})
	}
	ready := aggregateReady(workspaceOK, membershipOK, defaultWorkspaceOK, defaultWorkspaceOK, indexOK)
	set(ready)
	if ready.Status == metav1.ConditionTrue {
		set(metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized, Status: metav1.ConditionTrue, Reason: reasonAllStepsReady, Message: "Initial workspace bootstrap completed."})
	}
	if changed {
		if err := r.client.Status().Update(ctx, org); err != nil {
			return ctrl.Result{}, fmt.Errorf("updating Organization status: %w", err)
		}
	}
	return result, stepErr
}

// ensureDefaultWorkspace returns the Organization's first Workspace, asking
// for it first if the bootstrap has not handed off yet. nil means it was
// removed after the handoff, and stays removed.
func (r *organizationReconciler) ensureDefaultWorkspace(ctx context.Context, org *tenancyv1alpha1.Organization, creator string, accessInitialized bool) (*tenancyv1alpha1.Workspace, error) {
	name := org.Status.DefaultWorkspace
	if name == "" {
		return nil, fmt.Errorf("organization %s has no default workspace name yet", org.Name)
	}
	var ws tenancyv1alpha1.Workspace
	err := r.reader().Get(ctx, types.NamespacedName{Name: name}, &ws)
	switch {
	case err == nil:
		if ws.Spec.Organization != org.Name || !ownedBy(&ws, org) {
			// Left behind by an earlier Organization of this name; collected
			// with it.
			return nil, fmt.Errorf("workspace %s belongs to an earlier organization and is still being removed", name)
		}
		if ws.DeletionTimestamp != nil {
			return nil, nil
		}
		return &ws, nil
	case !apierrors.IsNotFound(err):
		return nil, err
	case accessInitialized:
		return nil, nil
	}
	ws = tenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{tenancyv1alpha1.MembershipOrganizationLabel: org.Name},
		},
		Spec: tenancyv1alpha1.WorkspaceSpec{
			DisplayName:  defaultWorkspaceDisplayName,
			Type:         tenancyv1alpha1.WorkspaceTypeTeam,
			Organization: org.Name,
			Creator:      creator,
		},
	}
	if err := controllerutil.SetOwnerReference(org, &ws, r.client.Scheme()); err != nil {
		return nil, err
	}
	if err := r.client.Create(ctx, &ws); err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("creating the default Workspace: %w", err)
	}
	return &ws, nil
}

// ensureMembership creates the Membership of user in org (workspace "") or
// in its Workspace workspace, owned by owner, with role. An existing one keeps
// its role. One left behind by an earlier owner of the same name is an error
// until the garbage collector has removed it.
func ensureMembership(ctx context.Context, c client.Client, owner client.Object, org, workspace, user, role string) error {
	scope := tenancyv1alpha1.MembershipScopeOrg
	if workspace != "" {
		scope = tenancyv1alpha1.MembershipScopeWorkspace
	}
	m := &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{
			Name:   tenancyv1alpha1.MembershipName(org, workspace, user),
			Labels: tenancyv1alpha1.MembershipLabels(org, workspace, user),
		},
		Spec: tenancyv1alpha1.MembershipSpec{User: user, Scope: scope, Role: role, Organization: org, Workspace: workspace},
	}
	if err := controllerutil.SetOwnerReference(owner, m, c.Scheme()); err != nil {
		return err
	}
	err := c.Create(ctx, m)
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	var existing tenancyv1alpha1.Membership
	if err := c.Get(ctx, client.ObjectKeyFromObject(m), &existing); err != nil {
		return err
	}
	if !ownedBy(&existing, owner) {
		return fmt.Errorf("membership %s belongs to an earlier %s and is still being removed", m.Name, scope)
	}
	return nil
}

const (
	reasonWorkspaceProvisioned               = "WorkspaceProvisioned"
	reasonWorkspaceProvisioningFailed        = "WorkspaceProvisioningFailed"
	reasonAwaitingWorkspace                  = "AwaitingWorkspace"
	reasonMembershipReady                    = "MembershipWritten"
	reasonMembershipFailed                   = "MembershipWriteFailed"
	reasonAwaitingMembership                 = "AwaitingMembership"
	reasonIndexSynced                        = "IndexEntryWritten"
	reasonAllStepsReady                      = "OrganizationReady"
	reasonAllStepsNotReady                   = "BootstrapInProgress"
	reasonDefaultWorkspaceProvisioned        = "DefaultWorkspaceProvisioned"
	reasonDefaultWorkspaceProvisioningFailed = "DefaultWorkspaceProvisioningFailed"
	reasonAwaitingDefaultWorkspace           = "AwaitingDefaultWorkspace"
	reasonWorkspaceAdminReady                = "WorkspaceAdminGranted"
)

// defaultWorkspaceDisplayName is the display name of an Organization's first
// Workspace until someone renames it.
const defaultWorkspaceDisplayName = "default"

// aggregateReady combines the step outcomes into the overall Ready condition.
func aggregateReady(workspaceOK, membershipOK, defaultWorkspaceOK, workspaceAdminOK, indexOK bool) metav1.Condition {
	if workspaceOK && membershipOK && defaultWorkspaceOK && workspaceAdminOK && indexOK {
		return metav1.Condition{
			Type:    tenancyv1alpha1.OrganizationConditionReady,
			Status:  metav1.ConditionTrue,
			Reason:  reasonAllStepsReady,
			Message: "Organization is ready for use.",
		}
	}
	return metav1.Condition{
		Type:    tenancyv1alpha1.OrganizationConditionReady,
		Status:  metav1.ConditionFalse,
		Reason:  reasonAllStepsNotReady,
		Message: "One or more bootstrap steps have not completed; see the granular conditions.",
	}
}

// indexOfEntry returns the index of an existing MembershipIndexEntry matching
// the given Org+Workspace pair, or -1 if none is present.
func indexOfEntry(entries []tenancyv1alpha1.MembershipIndexEntry, orgUUID, workspaceUUID string) int {
	for i, e := range entries {
		if e.OrgUUID == orgUUID && e.WorkspaceUUID == workspaceUUID {
			return i
		}
	}
	return -1
}

// mapUserToOrganizations maps a User, or its UserMembershipIndex (same name),
// to the Organizations it created that are still bootstrapping.
func (r *Reconciler) mapUserToOrganizations(ctx context.Context, obj client.Object) []reconcile.Request {
	var orgs tenancyv1alpha1.OrganizationList
	if err := r.client.List(ctx, &orgs, client.MatchingFields{organizationCreatorIndex: obj.GetName()}); err != nil {
		klog.FromContext(ctx).Error(err, "Listing pending organizations for creator", "user", obj.GetName())
		return nil
	}
	var requests []reconcile.Request
	for i := range orgs.Items {
		if needsOrganizationBootstrap(&orgs.Items[i]) {
			requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: orgs.Items[i].Name}})
		}
	}
	return requests
}

// mapWorkspaceToOrganization maps a Workspace to its Organization while that
// is bootstrapping: the bootstrap waits for its first one.
func (r *Reconciler) mapWorkspaceToOrganization(ctx context.Context, obj client.Object) []reconcile.Request {
	ws, ok := obj.(*tenancyv1alpha1.Workspace)
	if !ok || ws.Spec.Organization == "" {
		return nil
	}
	var org tenancyv1alpha1.Organization
	if err := r.client.Get(ctx, types.NamespacedName{Name: ws.Spec.Organization}, &org); err != nil || !needsOrganizationBootstrap(&org) {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: org.Name}}}
}
