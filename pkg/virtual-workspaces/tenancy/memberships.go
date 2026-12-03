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
	"errors"
	"hash/crc32"
	"sort"
	"strconv"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/types"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

var membershipsResource = tenancyv1alpha1.Resource("memberships")

// memberships serves who belongs to an organization (/clusters/<org>) or to
// one of its workspaces (/clusters/<org>:<ws>). A Membership is named after
// the member's User.
//
//	list    the members (any member of that organization or workspace)
//	get     one of them
//	create  add a person. spec.user is their User name, email or kcp
//	        identity; with InviteAnnotation an email without an account is
//	        invited. Adding someone who is already a member returns their
//	        membership unchanged
//	update  change the role
//	delete  remove a member, or leave (delete your own)
//
// Changing and removing others takes an admin of that organization or
// workspace. Removing someone from an organization removes them from its
// workspaces too.
func (m *Manager) memberships() *storage {
	return m.newStorage(membershipsResource, "membership",
		func() runtime.Object { return &tenancyv1alpha1.Membership{} },
		func() runtime.Object { return &tenancyv1alpha1.MembershipList{} },
		[]column{
			{"Role", func(o runtime.Object) string { return o.(*tenancyv1alpha1.Membership).Spec.Role }},
			{"Email", func(o runtime.Object) string { return o.(*tenancyv1alpha1.Membership).Status.Email }},
			{"Identity", func(o runtime.Object) string { return o.(*tenancyv1alpha1.Membership).Status.RBACIdentity }},
		},
		operations{
			list:   m.listMemberships,
			get:    m.getMembership,
			create: m.createMembership,
			update: m.updateMembership,
			delete: m.deleteMembership,
		})
}

func (r *request) requireMembershipScope() error {
	if r.scope.org == "" {
		return apierrors.NewBadRequest("memberships belong to an organization or a workspace; use " + PathPrefix + "/clusters/<organization>[:<workspace>]/apis/...")
	}
	return nil
}

// roleInScope is the caller's role in the addressed organization or workspace.
func (r *request) roleInScope() string {
	if r.scope.workspace == "" {
		return r.orgRole(r.scope.org)
	}
	return r.workspaceRole(r.scope.org, r.scope.workspace)
}

func servedMembership(sc scope, userName, role string, meta userMeta) *tenancyv1alpha1.Membership {
	membershipScope := tenancyv1alpha1.MembershipScopeOrg
	if sc.workspace != "" {
		membershipScope = tenancyv1alpha1.MembershipScopeWorkspace
	}
	// A Membership served here is assembled, not stored, so it has no UID or
	// resourceVersion of its own. Both are derived: the API server treats an
	// object without a resourceVersion as one that does not exist yet, which
	// would turn every patch into a NotFound.
	identity := sc.org + "/" + sc.workspace + "/" + userName
	return &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{
			Name:            userName,
			UID:             types.UID(uuid.NewSHA1(uuid.NameSpaceOID, []byte("railgrid:membership:"+identity)).String()),
			ResourceVersion: strconv.FormatUint(uint64(crc32.ChecksumIEEE([]byte(identity+"/"+role))), 10),
		},
		Spec:   tenancyv1alpha1.MembershipSpec{User: userName, Scope: membershipScope, Role: role},
		Status: tenancyv1alpha1.MembershipStatus{Email: meta.Email, DisplayName: meta.DisplayName, RBACIdentity: meta.RBACIdentity},
	}
}

func metaOf(user *tenancyv1alpha1.User) userMeta {
	return userMeta{RBACIdentity: user.Spec.RBACIdentity, Email: user.Spec.Email, DisplayName: user.Spec.Name}
}

// memberRoles returns member User name → role for the addressed scope.
func (m *Manager) memberRoles(ctx context.Context, sc scope) (map[string]string, error) {
	if sc.workspace == "" {
		return m.bootstrapper.ListOrgMembershipRoles(ctx, sc.org)
	}
	// Workspace membership lives in the members' indexes.
	indices, err := m.client.UserMembershipIndices().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	roles := map[string]string{}
	for i := range indices.Items {
		for _, e := range indices.Items[i].Spec.Entries {
			if e.OrgUUID == sc.org && e.WorkspaceUUID == sc.workspace {
				roles[indices.Items[i].Name] = e.Role
				break
			}
		}
	}
	return roles, nil
}

func (m *Manager) listMemberships(ctx context.Context, req *request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if err := req.requireMembershipScope(); err != nil {
		return nil, err
	}
	// Any member of the organization may see who else is in it; a workspace's
	// members are for that workspace's members.
	if (req.scope.workspace == "" && !req.inOrg(req.scope.org)) || (req.scope.workspace != "" && req.roleInScope() == "") {
		return nil, forbidden(membershipsResource, "", "you are not a member here")
	}
	roles, err := m.memberRoles(ctx, req.scope)
	if err != nil {
		return nil, err
	}
	metaByUser := m.userMetaByName(ctx)
	names := make([]string, 0, len(roles))
	for name := range roles {
		names = append(names, name)
	}
	sort.Strings(names)
	out := &tenancyv1alpha1.MembershipList{Items: make([]tenancyv1alpha1.Membership, 0, len(names))}
	for _, name := range names {
		out.Items = append(out.Items, *servedMembership(req.scope, name, roles[name], metaByUser[name]))
	}
	return out, nil
}

func (m *Manager) getMembership(ctx context.Context, req *request, name string) (runtime.Object, error) {
	list, err := m.listMemberships(ctx, req, nil)
	if err != nil {
		return nil, err
	}
	for i := range list.(*tenancyv1alpha1.MembershipList).Items {
		if item := &list.(*tenancyv1alpha1.MembershipList).Items[i]; item.Name == name {
			return item, nil
		}
	}
	return nil, apierrors.NewNotFound(membershipsResource, name)
}

// requireInitialAccessHandoff refuses a membership change that would race the
// bootstrap controller. While an organization's first workspace is being set
// up the controller owns its creator's access; changing it before the
// controller has handed over would be undone, or would undo the controller.
func requireInitialAccessHandoff(org *tenancyv1alpha1.Organization, workspace, user string, creating bool) error {
	creator := org.Labels[tenancyv1alpha1.OrganizationCreatorLabel]
	if creator == "" && org.Spec.Personal {
		creator = org.Labels["tenants.railgrid.ai/personal-owner"]
	}
	bootstrap := org.Annotations[tenancyv1alpha1.OrganizationBootstrapAnnotation]
	managed := bootstrap == tenancyv1alpha1.OrganizationBootstrapVersion || org.Spec.Personal
	if !managed || (creating && creator != user) || (workspace != "" && workspace != org.Status.DefaultWorkspace) {
		return nil
	}
	if org.Spec.Personal && bootstrap == "" && apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionReady) {
		return nil
	}
	if apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionInitialWorkspaceAccessInitialized) ||
		apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized) {
		return nil
	}
	return apierrors.NewConflict(membershipsResource, user, errors.New("initial workspace access is still being prepared; retry shortly"))
}

func (m *Manager) createMembership(ctx context.Context, req *request, obj runtime.Object) (runtime.Object, error) {
	if err := req.requireMembershipScope(); err != nil {
		return nil, err
	}
	if req.roleInScope() != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, forbidden(membershipsResource, "", "only an admin may add members")
	}
	in := obj.(*tenancyv1alpha1.Membership)
	if err := validRole(in.Spec.Role); err != nil {
		return nil, err
	}
	target, err := m.resolveOrInviteUser(ctx, in.Spec.User, in.Annotations[tenancyv1alpha1.InviteAnnotation] == "true")
	if err != nil {
		return nil, err
	}
	org, err := m.client.Organizations().Get(ctx, req.scope.org, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if err := requireInitialAccessHandoff(org, req.scope.workspace, target.Name, true); err != nil {
		return nil, err
	}
	var role string
	if req.scope.workspace == "" {
		role, err = m.addOrganizationMember(ctx, org, target, in.Spec.Role)
	} else {
		role, err = m.addWorkspaceMember(ctx, org, req.scope.workspace, target, in.Spec.Role)
	}
	if err != nil {
		return nil, err
	}
	return servedMembership(req.scope, target.Name, role, metaOf(target)), nil
}

// addOrganizationMember makes target a member of org and returns the role
// they end up with: an existing member keeps theirs.
func (m *Manager) addOrganizationMember(ctx context.Context, org *tenancyv1alpha1.Organization, target *tenancyv1alpha1.User, role string) (string, error) {
	existing, err := m.bootstrapper.GetOrgMembershipRole(ctx, org.Name, target.Name)
	switch {
	case err == nil && existing != "":
		role = existing
	case err != nil && !apierrors.IsNotFound(err):
		return "", err
	default:
		if err := m.bootstrapper.EnsureOrgMembership(ctx, org.Name, target.Name, role); err != nil {
			return "", err
		}
	}
	if err := m.upsertUMIEntry(ctx, target.Name, tenancyv1alpha1.MembershipIndexEntry{
		OrgUUID:        org.Name,
		OrgDisplayName: org.Spec.DisplayName,
		OrgCreatedAt:   org.CreationTimestamp,
		Role:           role,
		Personal:       org.Spec.Personal,
	}); err != nil {
		return "", err
	}
	// An organization admin is an admin in every workspace of it.
	if role == tenancyv1alpha1.MembershipRoleAdmin {
		if err := m.grantOrgAdminWorkspaceRBAC(ctx, org.Name, target); err != nil {
			return "", err
		}
	}
	return role, nil
}

// addWorkspaceMember makes target a member of workspace ws of org and returns
// the role they end up with: an existing member keeps theirs. Someone new to
// the organization joins it as a member, so the workspace shows up for them.
func (m *Manager) addWorkspaceMember(ctx context.Context, org *tenancyv1alpha1.Organization, ws string, target *tenancyv1alpha1.User, role string) (string, error) {
	workspace, err := m.bootstrapper.GetChildWorkspace(ctx, org.Name, ws)
	if err != nil {
		return "", err
	}
	orgRole, err := m.bootstrapper.GetOrgMembershipRole(ctx, org.Name, target.Name)
	if apierrors.IsNotFound(err) {
		orgRole = tenancyv1alpha1.MembershipRoleMember
		if err := m.bootstrapper.EnsureOrgMembership(ctx, org.Name, target.Name, orgRole); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if err := m.upsertUMIEntry(ctx, target.Name, tenancyv1alpha1.MembershipIndexEntry{
		OrgUUID:        org.Name,
		OrgDisplayName: org.Spec.DisplayName,
		OrgCreatedAt:   org.CreationTimestamp,
		Role:           orgRole,
		Personal:       org.Spec.Personal,
	}); err != nil {
		return "", err
	}
	// kcp authorizes every request into the workspace with its own RBAC.
	if target.Spec.RBACIdentity != "" {
		if err := m.bootstrapper.EnsureChildWorkspaceAdmin(ctx, org.Name, ws, target.Spec.RBACIdentity); err != nil {
			return "", err
		}
	}
	if existing, ok := m.workspaceRoleOf(ctx, target.Name, org.Name, ws); ok {
		role = existing
	}
	if err := m.upsertUMIEntry(ctx, target.Name, tenancyv1alpha1.MembershipIndexEntry{
		OrgUUID:              org.Name,
		OrgDisplayName:       org.Spec.DisplayName,
		OrgCreatedAt:         org.CreationTimestamp,
		WorkspaceUUID:        ws,
		WorkspaceDisplayName: workspace.DisplayName,
		Role:                 role,
	}); err != nil {
		return "", err
	}
	return role, nil
}

func (m *Manager) updateMembership(ctx context.Context, req *request, name string, modify func(runtime.Object) (runtime.Object, error)) (runtime.Object, error) {
	if err := req.requireMembershipScope(); err != nil {
		return nil, err
	}
	if req.roleInScope() != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, forbidden(membershipsResource, name, "only an admin may change a member's role")
	}
	current, err := m.getMembership(ctx, req, name)
	if err != nil {
		return nil, err
	}
	modified, err := modify(current)
	if err != nil {
		return nil, err
	}
	role := modified.(*tenancyv1alpha1.Membership).Spec.Role
	if err := validRole(role); err != nil {
		return nil, err
	}
	org, err := m.client.Organizations().Get(ctx, req.scope.org, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if err := requireInitialAccessHandoff(org, req.scope.workspace, name, false); err != nil {
		return nil, err
	}
	if req.scope.workspace == "" {
		if err := m.bootstrapper.PatchOrgMembershipRole(ctx, org.Name, name, role); err != nil {
			return nil, err
		}
	}
	if err := m.mutateUMI(ctx, name, func(idx *tenancyv1alpha1.UserMembershipIndex) bool {
		for i := range idx.Spec.Entries {
			e := &idx.Spec.Entries[i]
			if e.OrgUUID == org.Name && e.WorkspaceUUID == req.scope.workspace && e.Role != role {
				e.Role = role
				return true
			}
		}
		return false
	}); err != nil {
		return nil, err
	}
	// An organization admin holds a role binding in every workspace of it; a
	// workspace role is the hub's own distinction and needs no RBAC change.
	if req.scope.workspace == "" {
		target, err := m.userForRBAC(ctx, name)
		if err != nil {
			return nil, err
		}
		if target != nil {
			if role == tenancyv1alpha1.MembershipRoleAdmin {
				err = m.grantOrgAdminWorkspaceRBAC(ctx, org.Name, target)
			} else {
				err = m.revokeOrgAdminWorkspaceRBAC(ctx, org.Name, target)
			}
			if err != nil {
				return nil, err
			}
		}
	}
	was := current.(*tenancyv1alpha1.Membership).Status
	return servedMembership(req.scope, name, role, userMeta{RBACIdentity: was.RBACIdentity, Email: was.Email, DisplayName: was.DisplayName}), nil
}

func (m *Manager) deleteMembership(ctx context.Context, req *request, name string) error {
	if err := req.requireMembershipScope(); err != nil {
		return err
	}
	// Anyone may leave; removing someone else takes an admin.
	leaving := name == req.user && req.roleInScope() != ""
	if !leaving && req.roleInScope() != tenancyv1alpha1.MembershipRoleAdmin {
		return forbidden(membershipsResource, name, "only an admin may remove other members")
	}
	org, err := m.client.Organizations().Get(ctx, req.scope.org, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if err := requireInitialAccessHandoff(org, req.scope.workspace, name, false); err != nil {
		return err
	}
	target, err := m.userForRBAC(ctx, name)
	if err != nil {
		return err
	}

	if ws := req.scope.workspace; ws != "" {
		if err := m.removeUMIEntry(ctx, name, org.Name, ws); err != nil {
			return err
		}
		if target == nil {
			return nil
		}
		return m.revokeWorkspaceRBAC(ctx, org.Name, ws, target)
	}

	// Leaving an organization means leaving its workspaces: every row for it
	// goes, and with them the role bindings in its workspaces.
	if err := m.bootstrapper.DeleteOrgMembership(ctx, org.Name, name); err != nil {
		return err
	}
	if err := m.mutateUMI(ctx, name, func(idx *tenancyv1alpha1.UserMembershipIndex) bool {
		kept := idx.Spec.Entries[:0]
		for _, e := range idx.Spec.Entries {
			if e.OrgUUID != org.Name {
				kept = append(kept, e)
			}
		}
		changed := len(kept) != len(idx.Spec.Entries)
		idx.Spec.Entries = kept
		return changed
	}); err != nil {
		return err
	}
	if target == nil {
		return nil
	}
	return m.revokeOrgAdminWorkspaceRBAC(ctx, org.Name, target)
}
