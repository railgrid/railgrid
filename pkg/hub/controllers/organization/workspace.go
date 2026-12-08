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
	"encoding/json"
	"fmt"
	"sort"
	"time"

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
	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

// workspaceReconciler keeps the kcp workspace of every Workspace, and who is
// bound in it:
//
//   - the kcp Workspace, its display name and, for an add-on workspace, its
//     Addon;
//   - once, an admin Membership for the Workspace's creator;
//   - the per-user role bindings, projected from the Memberships: every
//     member of the Workspace and every admin of its Organization is bound,
//     and any other binding the hub made there is removed;
//   - for an add-on workspace, its server's identity and kubeconfig, and the
//     copy of that in the team workspace its server runs in (addonserver.go);
//   - status: phase and logical cluster.
//
// A deleted Workspace keeps its finalizer until kcp has removed its
// workspace. Its Memberships are owned by it and collected after.
type workspaceReconciler struct{ *Reconciler }

func (r *workspaceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("workspace", req.Name)
	var ws tenancyv1alpha1.Workspace
	if err := r.reader().Get(ctx, req.NamespacedName, &ws); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	orgName := ws.Spec.Organization
	var org tenancyv1alpha1.Organization
	orgErr := r.reader().Get(ctx, types.NamespacedName{Name: orgName}, &org)
	if orgErr != nil && !apierrors.IsNotFound(orgErr) {
		return ctrl.Result{}, orgErr
	}
	// The Organization's own finalizer removes its whole kcp tree, this
	// workspace included.
	orgGoing := apierrors.IsNotFound(orgErr) || org.DeletionTimestamp != nil || orgName == ""

	if ws.DeletionTimestamp != nil {
		if !controllerutil.ContainsFinalizer(&ws, tenancyv1alpha1.WorkspaceFinalizer) {
			return ctrl.Result{}, nil
		}
		if !orgGoing {
			// The copy of an add-on server's kubeconfig lives in another
			// workspace, which outlives this one.
			if err := r.removeAddonServerCopy(ctx, &ws); err != nil {
				return ctrl.Result{}, err
			}
			gone, err := r.provisioner.DeleteChildWorkspace(ctx, orgName, ws.Name)
			if err != nil {
				return ctrl.Result{}, fmt.Errorf("deleting the kcp workspace: %w", err)
			}
			if !gone {
				return ctrl.Result{RequeueAfter: deletePoll}, nil
			}
			r.noteWorkspacesChanged(ctx, orgName)
		}
		controllerutil.RemoveFinalizer(&ws, tenancyv1alpha1.WorkspaceFinalizer)
		if err := r.client.Update(ctx, &ws); err != nil {
			return ctrl.Result{}, err
		}
		logger.Info("Removed the deleted Workspace's kcp workspace")
		return ctrl.Result{}, nil
	}
	if orgGoing {
		// Collected with the Organization; nothing to make in the meantime.
		return ctrl.Result{}, nil
	}

	// Before the kcp workspace exists, and owned by its Organization.
	changed := controllerutil.AddFinalizer(&ws, tenancyv1alpha1.WorkspaceFinalizer)
	if !ownedBy(&ws, &org) {
		if err := controllerutil.SetOwnerReference(&org, &ws, r.client.Scheme()); err != nil {
			return ctrl.Result{}, err
		}
		changed = true
	}
	if ws.Labels[tenancyv1alpha1.MembershipOrganizationLabel] != orgName {
		if ws.Labels == nil {
			ws.Labels = map[string]string{}
		}
		ws.Labels[tenancyv1alpha1.MembershipOrganizationLabel] = orgName
		changed = true
	}
	if changed {
		if err := r.client.Update(ctx, &ws); err != nil {
			return ctrl.Result{}, err
		}
	}
	if ws.Status.Phase == tenancyv1alpha1.WorkspacePhaseFailed {
		// kcp refused it; it is deleted and asked for again.
		return ctrl.Result{}, nil
	}

	// Once a workspace has a cluster it stays Ready: its members keep their
	// way in while a later pass fails, and the failure is in the message.
	first := ws.Status.ClusterName == ""
	phase := tenancyv1alpha1.WorkspacePhaseReady
	if first {
		phase = tenancyv1alpha1.WorkspacePhaseProvisioning
	}
	cluster, ready, err := r.provision(ctx, &ws, first)
	if err != nil {
		if _, _, limited := kcp.PlanLimitDenial(err.Error()); limited && first {
			logger.Info("The organization's plan refuses the workspace", "reason", err.Error())
			return ctrl.Result{}, r.setStatus(ctx, &ws, tenancyv1alpha1.WorkspacePhaseFailed, err.Error(), "")
		}
		if statusErr := r.setStatus(ctx, &ws, phase, err.Error(), ws.Status.ClusterName); statusErr != nil {
			logger.Error(statusErr, "Recording the provisioning error failed")
		}
		return ctrl.Result{}, err
	}
	if !ready {
		// kcp makes the workspace in another logical cluster, where nothing
		// here watches: it is looked at again rather than waited for.
		return ctrl.Result{RequeueAfter: provisionPoll}, r.setStatus(ctx, &ws, phase, "Waiting for kcp to make the workspace Ready.", ws.Status.ClusterName)
	}
	if first {
		r.noteWorkspacesChanged(ctx, orgName)
	}
	return ctrl.Result{}, r.setStatus(ctx, &ws, tenancyv1alpha1.WorkspacePhaseReady, "", cluster)
}

// provision makes the kcp side of ws match it, its role bindings included,
// and returns its logical cluster once kcp has it Ready. A workspace kcp
// already has Ready is not made again.
func (r *workspaceReconciler) provision(ctx context.Context, ws *tenancyv1alpha1.Workspace, first bool) (cluster string, ready bool, err error) {
	org := ws.Spec.Organization
	existing, err := r.provisioner.GetChildWorkspace(ctx, org, ws.Name)
	if err != nil && !apierrors.IsNotFound(err) {
		return "", false, err
	}
	if first || err != nil || !existing.Ready || existing.Terminating || existing.ClusterName == "" {
		made, err := r.provisioner.EnsureChildWorkspace(ctx, org, ws.Name)
		if err != nil || !made {
			return "", false, err
		}
		if existing, err = r.provisioner.GetChildWorkspace(ctx, org, ws.Name); err != nil {
			return "", false, err
		}
		if !existing.Ready || existing.ClusterName == "" {
			return "", false, nil
		}
	}
	// The hub's own binding, through which it keeps the workspace's roles,
	// seeds and Tokens: in place before the workspace is called Ready.
	if err := r.provisioner.EnsureHubBinding(ctx, org, ws.Name); err != nil {
		return "", false, err
	}
	if err := r.provisioner.SetWorkspaceDisplayName(ctx, org, ws.Name, ws.Spec.DisplayName); err != nil {
		return "", false, err
	}
	if kcp.IsAddonWorkspace(ws.Name) {
		if err := r.provisioner.EnsureAddon(ctx, org, ws.Name, ws.Spec.DisplayName); err != nil {
			return "", false, err
		}
	}
	if err := r.admitCreator(ctx, ws); err != nil {
		return "", false, err
	}
	if err := r.syncAccess(ctx, ws); err != nil {
		return "", false, err
	}
	// After the creator is admitted: a request with a server is Ready once
	// the server's kubeconfig is where it asked for it.
	if err := r.syncAddonServer(ctx, ws, existing.ClusterName); err != nil {
		return "", false, err
	}
	return existing.ClusterName, true, nil
}

// syncAccess projects the Memberships into the workspace's role bindings.
func (r *Reconciler) syncAccess(ctx context.Context, ws *tenancyv1alpha1.Workspace) error {
	identities, err := r.boundIdentities(ctx, ws)
	if err != nil {
		return err
	}
	if err := r.provisioner.SyncChildWorkspaceAdmins(ctx, ws.Spec.Organization, ws.Name, identities); err != nil {
		return err
	}
	if kcp.IsAddonWorkspace(ws.Name) {
		return nil
	}
	admins, err := r.adminIdentities(ctx, ws)
	if err != nil {
		return err
	}
	return r.provisioner.SyncChildWorkspaceOwners(ctx, ws.Spec.Organization, ws.Name, admins)
}

// accessReconciler keeps the role bindings of Ready workspaces in step with
// the Memberships and Users. It is apart from the workspace reconciler so a
// membership change never queues behind a workspace being provisioned; the
// workspace reconciler does the same projection before it calls a workspace
// Ready, so Ready means bound.
type accessReconciler struct{ *Reconciler }

func (r *accessReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var ws tenancyv1alpha1.Workspace
	if err := r.reader().Get(ctx, req.NamespacedName, &ws); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if ws.DeletionTimestamp != nil || ws.Status.ClusterName == "" || ws.Spec.Organization == "" {
		return ctrl.Result{}, nil
	}
	var org tenancyv1alpha1.Organization
	if err := r.reader().Get(ctx, types.NamespacedName{Name: ws.Spec.Organization}, &org); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if org.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	if err := r.syncAccess(ctx, &ws); err != nil {
		return ctrl.Result{}, err
	}
	// Whether an add-on's server keeps its kubeconfig in a team workspace
	// follows who administers that workspace.
	return ctrl.Result{}, r.syncAddonServer(ctx, &ws, ws.Status.ClusterName)
}

// admitCreator makes the Workspace's creator its admin, once.
func (r *workspaceReconciler) admitCreator(ctx context.Context, ws *tenancyv1alpha1.Workspace) error {
	if ws.Spec.Creator == "" || apimeta.IsStatusConditionTrue(ws.Status.Conditions, tenancyv1alpha1.WorkspaceConditionCreatorAdmitted) {
		return nil
	}
	if err := ensureMembership(ctx, r.client, ws, ws.Spec.Organization, ws.Name, ws.Spec.Creator, tenancyv1alpha1.MembershipRoleAdmin); err != nil {
		return fmt.Errorf("making the creator an admin: %w", err)
	}
	apimeta.SetStatusCondition(&ws.Status.Conditions, metav1.Condition{
		Type: tenancyv1alpha1.WorkspaceConditionCreatorAdmitted, Status: metav1.ConditionTrue,
		Reason: "MembershipWritten", Message: ws.Spec.Creator + " was made an admin of the workspace.",
		ObservedGeneration: ws.Generation,
	})
	return r.client.Status().Update(ctx, ws)
}

// boundIdentities is who the Memberships say may enter ws: its members, and
// the admins of its Organization. A User that is gone, being deleted or has
// not signed in yet has nobody to bind.
func (r *Reconciler) boundIdentities(ctx context.Context, ws *tenancyv1alpha1.Workspace) ([]string, error) {
	var members, orgMembers tenancyv1alpha1.MembershipList
	if err := r.reader().List(ctx, &members, client.MatchingLabels{
		tenancyv1alpha1.MembershipOrganizationLabel: ws.Spec.Organization,
		tenancyv1alpha1.MembershipWorkspaceLabel:    ws.Name,
	}); err != nil {
		return nil, fmt.Errorf("listing the workspace's members: %w", err)
	}
	if err := r.reader().List(ctx, &orgMembers, client.MatchingLabels{tenancyv1alpha1.MembershipOrganizationLabel: ws.Spec.Organization}); err != nil {
		return nil, fmt.Errorf("listing the organization's members: %w", err)
	}
	users := map[string]bool{}
	for _, m := range members.Items {
		if m.DeletionTimestamp == nil && m.Spec.Workspace == ws.Name {
			users[m.Spec.User] = true
		}
	}
	for _, m := range orgMembers.Items {
		if m.DeletionTimestamp == nil && m.Spec.Workspace == "" && m.Spec.Role == tenancyv1alpha1.MembershipRoleAdmin {
			users[m.Spec.User] = true
		}
	}
	identities := make([]string, 0, len(users))
	seen := map[string]bool{}
	for name := range users {
		var user tenancyv1alpha1.User
		if err := r.reader().Get(ctx, types.NamespacedName{Name: name}, &user); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		if id := user.Spec.RBACIdentity; id != "" && user.DeletionTimestamp == nil && !seen[id] {
			seen[id] = true
			identities = append(identities, id)
		}
	}
	sort.Strings(identities)
	return identities, nil
}

func (r *workspaceReconciler) setStatus(ctx context.Context, ws *tenancyv1alpha1.Workspace, phase, message, cluster string) error {
	if ws.Status.Phase == phase && ws.Status.Message == message && ws.Status.ClusterName == cluster {
		return nil
	}
	ws.Status.Phase, ws.Status.Message, ws.Status.ClusterName = phase, message, cluster
	return r.client.Status().Update(ctx, ws)
}

// noteWorkspacesChanged stamps the Organization with the time one of its
// workspaces was created or deleted (WorkspacesChangedAnnotation), for what
// follows an Organization's workspaces. That also re-reads them on its own,
// so a failure is logged and left.
func (r *workspaceReconciler) noteWorkspacesChanged(ctx context.Context, orgName string) {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{
		tenancyv1alpha1.WorkspacesChangedAnnotation: time.Now().UTC().Format(time.RFC3339Nano),
	}}})
	if err != nil {
		return
	}
	org := &tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: orgName}}
	if err := r.client.Patch(ctx, org, client.RawPatch(types.MergePatchType, patch)); client.IgnoreNotFound(err) != nil {
		klog.FromContext(ctx).Error(err, "Recording a workspace change on the organization failed", "organization", orgName)
	}
}

// mapMembershipToWorkspaces maps a Membership to the Workspaces whose
// bindings it decides: its own, or for an organization admin's every
// Workspace of the Organization. A demotion is an update to a member, so
// every org-scope Membership maps to the whole Organization.
func (r *Reconciler) mapMembershipToWorkspaces(ctx context.Context, obj client.Object) []reconcile.Request {
	m, ok := obj.(*tenancyv1alpha1.Membership)
	if !ok {
		return nil
	}
	if m.Spec.Workspace != "" {
		return append([]reconcile.Request{{NamespacedName: types.NamespacedName{Name: m.Spec.Workspace}}},
			r.addonServersIn(ctx, m.Spec.Organization, m.Spec.Workspace)...)
	}
	return r.organizationWorkspaces(ctx, m.Spec.Organization)
}

// mapUserToWorkspaces maps a User (a new identity, a deletion) to every
// Workspace its Memberships reach.
func (r *Reconciler) mapUserToWorkspaces(ctx context.Context, obj client.Object) []reconcile.Request {
	var memberships tenancyv1alpha1.MembershipList
	if err := r.client.List(ctx, &memberships, client.MatchingLabels{tenancyv1alpha1.MembershipUserLabel: obj.GetName()}); err != nil {
		klog.FromContext(ctx).Error(err, "Listing a user's memberships", "user", obj.GetName())
		return nil
	}
	var out []reconcile.Request
	for i := range memberships.Items {
		out = append(out, r.mapMembershipToWorkspaces(ctx, &memberships.Items[i])...)
	}
	return out
}

func (r *Reconciler) organizationWorkspaces(ctx context.Context, org string) []reconcile.Request {
	if org == "" {
		return nil
	}
	var list tenancyv1alpha1.WorkspaceList
	if err := r.client.List(ctx, &list, client.MatchingLabels{tenancyv1alpha1.MembershipOrganizationLabel: org}); err != nil {
		klog.FromContext(ctx).Error(err, "Listing an organization's workspaces", "organization", org)
		return nil
	}
	out := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: list.Items[i].Name}})
	}
	return out
}
