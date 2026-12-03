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

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

var workspacesResource = tenancyv1alpha1.Resource("workspaces")

// workspaces serves the team workspaces of one organization, addressed
// through /clusters/<organization>:
//
//	list    an organization admin sees all of them, a member the ones they
//	        belong to
//	get     one the caller has access to
//	create  a new workspace; the caller becomes its admin. Subject to the
//	        organization's workspace-creation policy
//	update  the display name (workspace admin)
//	delete  the workspace and everything in it (workspace admin)
//
// A Workspace is never stored: it is the kcp Workspace underneath, shown
// without kcp's own schema.
func (m *Manager) workspaces() *storage {
	return m.newStorage(workspacesResource, "workspace",
		func() runtime.Object { return &tenancyv1alpha1.Workspace{} },
		func() runtime.Object { return &tenancyv1alpha1.WorkspaceList{} },
		[]column{
			{"Display Name", func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Spec.DisplayName }},
			{"Phase", func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Status.Phase }},
			{"Cluster", func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Status.ClusterName }},
			{"Role", func(o runtime.Object) string {
				return o.(*tenancyv1alpha1.Workspace).Annotations[tenancyv1alpha1.CallerRoleAnnotation]
			}},
		},
		operations{
			list:   m.listWorkspaces,
			get:    m.getWorkspace,
			create: m.createWorkspace,
			update: m.updateWorkspace,
			delete: m.deleteWorkspace,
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
		Spec:   tenancyv1alpha1.WorkspaceSpec{DisplayName: ws.DisplayName},
		Status: tenancyv1alpha1.WorkspaceStatus{Phase: tenancyv1alpha1.WorkspacePhaseProvisioning},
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

func (m *Manager) listWorkspaces(ctx context.Context, req *request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if err := req.requireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	orgName := req.scope.org
	if !req.inOrg(orgName) {
		return nil, forbidden(workspacesResource, "", "you are not a member of this organization")
	}
	org, err := m.client.Organizations().Get(ctx, orgName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	// An organization admin sees every workspace; a member the ones they hold
	// a row for.
	var names []string
	if req.orgRole(orgName) == tenancyv1alpha1.MembershipRoleAdmin {
		if names, err = m.bootstrapper.ListChildWorkspaces(ctx, orgName); err != nil {
			return nil, err
		}
	} else {
		for _, e := range req.rows {
			if e.OrgUUID == orgName && e.WorkspaceUUID != "" {
				names = append(names, e.WorkspaceUUID)
			}
		}
	}
	out := &tenancyv1alpha1.WorkspaceList{Items: []tenancyv1alpha1.Workspace{}}
	for _, name := range names {
		ws, ok, err := m.servedWorkspace(ctx, org, name, req.workspaceRole(orgName, name))
		if err != nil {
			return nil, err
		}
		if ok {
			out.Items = append(out.Items, *ws)
		}
	}
	return out, nil
}

func (m *Manager) getWorkspace(ctx context.Context, req *request, name string) (runtime.Object, error) {
	if err := req.requireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	role := req.workspaceRole(req.scope.org, name)
	if role == "" {
		return nil, forbidden(workspacesResource, name, "you are not a member of this workspace")
	}
	org, err := m.client.Organizations().Get(ctx, req.scope.org, metav1.GetOptions{})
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

// createWorkspace creates the kcp Workspace, makes the caller and every
// organization admin an admin of it, and records the caller's membership.
// The name is the hub's to choose.
func (m *Manager) createWorkspace(ctx context.Context, req *request, obj runtime.Object) (runtime.Object, error) {
	if err := req.requireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	orgName := req.scope.org
	orgRole := req.orgRole(orgName)
	if orgRole == "" {
		return nil, forbidden(workspacesResource, "", "you are not a member of this organization")
	}
	in := obj.(*tenancyv1alpha1.Workspace)
	if in.Spec.DisplayName == "" {
		return nil, apierrors.NewBadRequest("spec.displayName is required")
	}
	org, err := m.client.Organizations().Get(ctx, orgName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if org.Spec.WorkspaceCreation == tenancyv1alpha1.WorkspaceCreationAdmin && orgRole != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, forbidden(workspacesResource, "", "this organization restricts workspace creation to admins")
	}

	name := uuid.NewString()
	if err := m.bootstrapper.EnsureChildWorkspace(ctx, orgName, name); err != nil {
		return nil, err
	}
	if err := m.bootstrapper.SetWorkspaceDisplayName(ctx, orgName, name, in.Spec.DisplayName); err != nil {
		return nil, err
	}
	// Without a role binding the workspace is unreachable: kcp authorizes
	// every request into it with its own RBAC.
	caller, err := m.client.Users().Get(ctx, req.user, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if caller.Spec.RBACIdentity != "" {
		if err := m.bootstrapper.EnsureChildWorkspaceAdmin(ctx, orgName, name, caller.Spec.RBACIdentity); err != nil {
			return nil, err
		}
	}
	// Every organization admin is an admin here too.
	if err := m.grantOrgAdminsWorkspaceRBAC(ctx, orgName, name); err != nil {
		return nil, err
	}
	if err := m.upsertUMIEntry(ctx, req.user, tenancyv1alpha1.MembershipIndexEntry{
		OrgUUID:              orgName,
		WorkspaceUUID:        name,
		OrgDisplayName:       org.Spec.DisplayName,
		WorkspaceDisplayName: in.Spec.DisplayName,
		OrgCreatedAt:         org.CreationTimestamp,
		Role:                 tenancyv1alpha1.MembershipRoleAdmin,
	}); err != nil {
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

func (m *Manager) updateWorkspace(ctx context.Context, req *request, name string, modify func(runtime.Object) (runtime.Object, error)) (runtime.Object, error) {
	if err := req.requireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	orgName := req.scope.org
	if req.workspaceRole(orgName, name) != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, forbidden(workspacesResource, name, "only a workspace admin may change it")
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

// deleteWorkspace deletes a workspace. It is final and immediate: the kcp
// Workspace and everything in it are removed, and so is every member's index
// row for it.
func (m *Manager) deleteWorkspace(ctx context.Context, req *request, name string) error {
	if err := req.requireOrgScope(workspacesResource); err != nil {
		return err
	}
	orgName := req.scope.org
	if req.workspaceRole(orgName, name) != tenancyv1alpha1.MembershipRoleAdmin {
		return forbidden(workspacesResource, name, "only a workspace admin may delete it")
	}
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
	_, err = m.bootstrapper.DeleteChildWorkspace(ctx, orgName, name)
	return err
}
