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

package tenancy

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

var workspacesResource = tenancyv1alpha1.Resource("workspaces")

// workspaces serves the workspaces of one organization, addressed through
// /clusters/<organization>:
//
//	list    an organization admin sees all of them, a member the ones they
//	        belong to
//	get     one the caller has access to
//	create  a new team workspace; the caller becomes its admin. Subject to
//	        the organization's workspace-creation policy
//	update  the display name (workspace admin)
//	delete  the workspace and everything in it (workspace admin)
//
// A Workspace is never stored: it is the kcp Workspace underneath, shown
// without kcp's own schema. An add-on workspace is listed here like any
// other, but it exists through its Request in the extensions API: it is
// created, named and deleted there.
func (m *Manager) workspaces() *resource.Storage {
	return m.newStorage(workspacesResource, "workspace",
		func() runtime.Object { return &tenancyv1alpha1.Workspace{} },
		func() runtime.Object { return &tenancyv1alpha1.WorkspaceList{} },
		[]resource.Column{
			{Name: "Display Name", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Spec.DisplayName }},
			{Name: "Type", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Spec.Type }},
			{Name: "Phase", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Status.Phase }},
			{Name: "Cluster", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Status.ClusterName }},
			{Name: "Role", Value: func(o runtime.Object) string {
				return o.(*tenancyv1alpha1.Workspace).Annotations[tenancyv1alpha1.CallerRoleAnnotation]
			}},
		},
		resource.Operations{
			List:   m.listWorkspaces,
			Get:    m.getWorkspace,
			Create: m.createWorkspace,
			Update: m.updateWorkspace,
			Delete: m.deleteWorkspace,
		})
}

// servedWorkspace turns the kcp Workspace into the tenant-facing one. A
// workspace that kcp is still removing is already gone as far as tenants are
// concerned, so it reports false.
func (m *Manager) servedWorkspace(ctx context.Context, org *tenancyv1alpha1.Organization, name, role string) (*tenancyv1alpha1.Workspace, bool, error) {
	ws, err := m.bootstrapper.GetChildWorkspace(ctx, org.Name, name)
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if ws.Terminating {
		return nil, false, nil
	}
	return workspaceFrom(org, ws, role), true, nil
}

func workspaceFrom(org *tenancyv1alpha1.Organization, ws *kcp.ChildWorkspace, role string) *tenancyv1alpha1.Workspace {
	out := &tenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{
			Name:              ws.Name,
			UID:               ws.UID,
			ResourceVersion:   ws.ResourceVersion,
			CreationTimestamp: ws.CreatedAt,
			Annotations:       map[string]string{tenancyv1alpha1.CallerRoleAnnotation: role},
		},
		Spec:   tenancyv1alpha1.WorkspaceSpec{DisplayName: ws.DisplayName, Type: tenancyv1alpha1.WorkspaceTypeTeam},
		Status: tenancyv1alpha1.WorkspaceStatus{Phase: tenancyv1alpha1.WorkspacePhaseProvisioning},
	}
	if kcp.IsAddonWorkspace(ws.Name) {
		out.Spec.Type = tenancyv1alpha1.WorkspaceTypeAddon
	}
	// The organization's first workspace is not usable until the bootstrap
	// controller has granted access to it. Until then it stays Provisioning
	// and its cluster is withheld, so a client shows it but does not enter.
	bootstrapped := org.Status.DefaultWorkspace != ws.Name ||
		apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized)
	if ws.Ready && ws.ClusterName != "" && bootstrapped {
		out.Status.Phase = tenancyv1alpha1.WorkspacePhaseReady
		out.Status.ClusterName = ws.ClusterName
	}
	return out
}

func (m *Manager) listWorkspaces(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if err := req.RequireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	orgName := req.Scope.Org
	if !req.InOrg(orgName) {
		return nil, resource.Forbidden(workspacesResource, "", "you are not a member of this organization")
	}
	org, err := m.client.Organizations().Get(ctx, orgName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	// An organization admin sees every workspace; a member the ones they hold
	// a row for.
	var names []string
	if req.OrgRole(orgName) == tenancyv1alpha1.MembershipRoleAdmin {
		if names, err = m.bootstrapper.ListChildWorkspaces(ctx, orgName); err != nil {
			return nil, err
		}
	} else {
		for _, e := range req.Rows {
			if e.OrgUUID == orgName && e.WorkspaceUUID != "" {
				names = append(names, e.WorkspaceUUID)
			}
		}
	}
	out := &tenancyv1alpha1.WorkspaceList{Items: []tenancyv1alpha1.Workspace{}}
	for _, name := range names {
		ws, ok, err := m.servedWorkspace(ctx, org, name, req.WorkspaceRole(orgName, name))
		if err != nil {
			return nil, err
		}
		if ok {
			out.Items = append(out.Items, *ws)
		}
	}
	return out, nil
}

// OrganizationWorkspaces returns every workspace of the organization orgName
// as this virtual workspace serves it, without a caller's role: the platform's
// view, for the management virtual workspace.
func (m *Manager) OrganizationWorkspaces(ctx context.Context, orgName string) (*tenancyv1alpha1.WorkspaceList, error) {
	org, err := m.client.Organizations().Get(ctx, orgName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	names, err := m.bootstrapper.ListChildWorkspaces(ctx, orgName)
	if err != nil {
		return nil, err
	}
	out := &tenancyv1alpha1.WorkspaceList{Items: []tenancyv1alpha1.Workspace{}}
	for _, name := range names {
		ws, ok, err := m.servedWorkspace(ctx, org, name, "")
		if err != nil {
			return nil, err
		}
		if ok {
			delete(ws.Annotations, tenancyv1alpha1.CallerRoleAnnotation)
			out.Items = append(out.Items, *ws)
		}
	}
	return out, nil
}

func (m *Manager) getWorkspace(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
	if err := req.RequireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	role := req.WorkspaceRole(req.Scope.Org, name)
	if role == "" {
		return nil, resource.Forbidden(workspacesResource, name, "you are not a member of this workspace")
	}
	org, err := m.client.Organizations().Get(ctx, req.Scope.Org, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	ws, ok, err := m.servedWorkspace(ctx, org, name, role)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, apierrors.NewNotFound(workspacesResource, name)
	}
	return ws, nil
}

// createWorkspace creates a team workspace with the caller as its admin. The
// name is the hub's to choose.
func (m *Manager) createWorkspace(ctx context.Context, req *resource.Request, obj runtime.Object) (runtime.Object, error) {
	if err := req.RequireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	orgName := req.Scope.Org
	orgRole := req.OrgRole(orgName)
	if orgRole == "" {
		return nil, resource.Forbidden(workspacesResource, "", "you are not a member of this organization")
	}
	in := obj.(*tenancyv1alpha1.Workspace)
	if in.Spec.DisplayName == "" {
		return nil, apierrors.NewBadRequest("spec.displayName is required")
	}
	if in.Spec.Type != "" && in.Spec.Type != tenancyv1alpha1.WorkspaceTypeTeam {
		return nil, apierrors.NewBadRequest("only Team workspaces are created here; an add-on workspace comes from an add-on request")
	}
	org, err := m.client.Organizations().Get(ctx, orgName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if org.Spec.WorkspaceCreation == tenancyv1alpha1.WorkspaceCreationAdmin && orgRole != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, resource.Forbidden(workspacesResource, "", "this organization restricts workspace creation to admins")
	}

	name := uuid.NewString()
	if err := m.ProvisionWorkspace(ctx, org, req.User, name, in.Spec.DisplayName); err != nil {
		if limited := planLimitReached(err); limited != nil {
			return nil, limited
		}
		return nil, err
	}
	ws, ok, err := m.servedWorkspace(ctx, org, name, tenancyv1alpha1.MembershipRoleAdmin)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, apierrors.NewNotFound(workspacesResource, name)
	}
	return ws, nil
}

// ProvisionWorkspace creates the kcp Workspace name in org (an add-on
// workspace when the name is one, see kcp.IsAddonWorkspace), makes the User
// creator and every organization admin an admin of it, and records creator's
// membership. Every step is idempotent.
func (m *Manager) ProvisionWorkspace(ctx context.Context, org *tenancyv1alpha1.Organization, creator, name, displayName string) error {
	if err := m.bootstrapper.EnsureChildWorkspace(ctx, org.Name, name); err != nil {
		return err
	}
	m.noteWorkspacesChanged(ctx, org.Name)
	if err := m.bootstrapper.SetWorkspaceDisplayName(ctx, org.Name, name, displayName); err != nil {
		return err
	}
	// Without a role binding the workspace is unreachable: kcp authorizes
	// every request into it with its own RBAC.
	caller, err := m.client.Users().Get(ctx, creator, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if caller.Spec.RBACIdentity != "" {
		if err := m.bootstrapper.EnsureChildWorkspaceAdmin(ctx, org.Name, name, caller.Spec.RBACIdentity); err != nil {
			return err
		}
	}
	// Every organization admin is an admin here too.
	if err := m.grantOrgAdminsWorkspaceRBAC(ctx, org.Name, name); err != nil {
		return err
	}
	return m.upsertUMIEntry(ctx, creator, tenancyv1alpha1.MembershipIndexEntry{
		OrgUUID:              org.Name,
		WorkspaceUUID:        name,
		OrgDisplayName:       org.Spec.DisplayName,
		WorkspaceDisplayName: displayName,
		OrgCreatedAt:         org.CreationTimestamp,
		Role:                 tenancyv1alpha1.MembershipRoleAdmin,
	})
}

func (m *Manager) updateWorkspace(ctx context.Context, req *resource.Request, name string, modify func(runtime.Object) (runtime.Object, error)) (runtime.Object, error) {
	if err := req.RequireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	orgName := req.Scope.Org
	if req.WorkspaceRole(orgName, name) != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, resource.Forbidden(workspacesResource, name, "only a workspace admin may change it")
	}
	if kcp.IsAddonWorkspace(name) {
		return nil, apierrors.NewBadRequest("an add-on workspace is named by its add-on request")
	}
	current, err := m.getWorkspace(ctx, req, name)
	if err != nil {
		return nil, err
	}
	modified, err := modify(current)
	if err != nil {
		return nil, err
	}
	displayName := modified.(*tenancyv1alpha1.Workspace).Spec.DisplayName
	if displayName == "" {
		return nil, apierrors.NewBadRequest("spec.displayName is required")
	}
	if err := m.bootstrapper.SetWorkspaceDisplayName(ctx, orgName, name, displayName); err != nil {
		return nil, err
	}
	return m.getWorkspace(ctx, req, name)
}

// deleteWorkspace deletes a team workspace. It is final and immediate: the
// kcp Workspace and everything in it are removed, and so is every member's
// index row for it.
func (m *Manager) deleteWorkspace(ctx context.Context, req *resource.Request, name string) error {
	if err := req.RequireOrgScope(workspacesResource); err != nil {
		return err
	}
	orgName := req.Scope.Org
	if req.WorkspaceRole(orgName, name) != tenancyv1alpha1.MembershipRoleAdmin {
		return resource.Forbidden(workspacesResource, name, "only a workspace admin may delete it")
	}
	if kcp.IsAddonWorkspace(name) {
		return apierrors.NewBadRequest("an add-on workspace is deleted by deleting its add-on request")
	}
	return m.RemoveWorkspace(ctx, orgName, name)
}

// RemoveWorkspace removes every member's index row for the workspace name of
// organization orgName, then the kcp Workspace with everything in it.
// Repeatable.
func (m *Manager) RemoveWorkspace(ctx context.Context, orgName, name string) error {
	// Index rows go first. If the request dies halfway the workspace is
	// still there and the delete can be repeated; the other order could
	// leave members pointing at a workspace that no longer exists.
	indices, err := m.client.UserMembershipIndices().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for i := range indices.Items {
		if err := m.removeUMIEntry(ctx, indices.Items[i].Name, orgName, name); err != nil {
			return err
		}
	}
	if _, err := m.bootstrapper.DeleteChildWorkspace(ctx, orgName, name); err != nil {
		return err
	}
	m.noteWorkspacesChanged(ctx, orgName)
	return nil
}

// noteWorkspacesChanged stamps the Organization with the time one of its
// workspaces was created or deleted (WorkspacesChangedAnnotation). Nothing
// the caller did depends on it: what follows the Organization's workspaces
// also re-reads them on its own, so a failure is logged and left.
func (m *Manager) noteWorkspacesChanged(ctx context.Context, orgName string) {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{
		tenancyv1alpha1.WorkspacesChangedAnnotation: time.Now().UTC().Format(time.RFC3339Nano),
	}}})
	if err != nil {
		return
	}
	if _, err := m.client.Organizations().Patch(ctx, orgName, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil && !apierrors.IsNotFound(err) {
		klog.FromContext(ctx).Error(err, "Recording a workspace change on the organization failed", "organization", orgName)
	}
}
