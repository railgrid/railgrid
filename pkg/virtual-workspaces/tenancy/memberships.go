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
	"fmt"
	"hash/crc32"
	"strconv"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/types"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/retry"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/tenancy/quota"
)

var membershipsResource = tenancyv1alpha1.Resource("memberships")

// memberships serves who belongs to an organization (/clusters/<org>) or to
// one of its workspaces (/clusters/<org>:<ws>). A Membership is served under
// the name of the member's User; it is stored next to the Users, see
// tenancyv1alpha1.Membership.
//
//	list    the members (any member of that organization or workspace). A
//	        member of one of its workspaces is a member of the organization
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
// workspaces too. A personal organization belongs to a single user, so
// creating, changing, or removing memberships in one is rejected with
// BadRequest (reading still works for its owner).
//
// Each operation writes the one Membership (removing someone from an
// organization, all of theirs in it at once); the hub's controllers project
// it into the member's index and their kcp role bindings. A call returns once
// the member's index shows it, or 504 when that takes longer than the hub
// waits: the change is recorded and still being applied.
func (m *Manager) memberships() *resource.Storage {
	return m.newStorage(membershipsResource, "membership",
		func() runtime.Object { return &tenancyv1alpha1.Membership{} },
		func() runtime.Object { return &tenancyv1alpha1.MembershipList{} },
		[]resource.Column{
			{Name: "Role", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Membership).Spec.Role }},
			{Name: "Email", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Membership).Status.Email }},
			{Name: "Identity", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Membership).Status.RBACIdentity }},
		},
		resource.Operations{
			List:   m.listMemberships,
			Get:    m.getMembership,
			Create: m.createMembership,
			Update: m.updateMembership,
			Delete: m.deleteMembership,
		})
}

func requireMembershipScope(r *resource.Request) error {
	if r.Scope.Org == "" {
		return apierrors.NewBadRequest("memberships belong to an organization or a workspace; use " + PathPrefix + "/clusters/<organization>[:<workspace>]/apis/...")
	}
	return nil
}

// roleInScope is the caller's role in the addressed organization or workspace.
func roleInScope(r *resource.Request) string {
	if r.Scope.Workspace == "" {
		return r.OrgRole(r.Scope.Org)
	}
	return r.WorkspaceRole(r.Scope.Org, r.Scope.Workspace)
}

func servedMembership(sc resource.Scope, userName, role string, meta userMeta) *tenancyv1alpha1.Membership {
	membershipScope := tenancyv1alpha1.MembershipScopeOrg
	if sc.Workspace != "" {
		membershipScope = tenancyv1alpha1.MembershipScopeWorkspace
	}
	// A Membership served here is named after its User, and its UID and
	// resourceVersion are derived from what it says: the API server treats an
	// object without a resourceVersion as one that does not exist yet, which
	// would turn every patch into a NotFound, and an implied membership has
	// no stored object at all.
	identity := sc.Org + "/" + sc.Workspace + "/" + userName
	var labels map[string]string
	if meta.Invited {
		labels = map[string]string{tenancyv1alpha1.InvitedUserLabel: "true"}
	}
	return &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{
			Name:            userName,
			Labels:          labels,
			UID:             types.UID(uuid.NewSHA1(uuid.NameSpaceOID, []byte("railgrid:membership:"+identity)).String()),
			ResourceVersion: strconv.FormatUint(uint64(crc32.ChecksumIEEE([]byte(identity+"/"+role))), 10),
		},
		Spec:   tenancyv1alpha1.MembershipSpec{User: userName, Scope: membershipScope, Role: role},
		Status: tenancyv1alpha1.MembershipStatus{Email: meta.Email, DisplayName: meta.DisplayName, RBACIdentity: meta.RBACIdentity},
	}
}

func metaOf(user *tenancyv1alpha1.User) userMeta {
	return userMeta{
		RBACIdentity: user.Spec.RBACIdentity,
		Email:        user.Spec.Email,
		DisplayName:  user.Spec.Name,
		Invited:      user.Labels[tenancyv1alpha1.InvitedUserLabel] == "true",
	}
}

// storedMemberships lists the live Memberships in org, those of all its
// workspaces included, or with ws only those of that workspace.
func (m *Manager) storedMemberships(ctx context.Context, org, ws string) ([]tenancyv1alpha1.Membership, error) {
	selector := tenancyv1alpha1.MembershipOrganizationLabel + "=" + org
	if ws != "" {
		selector += "," + tenancyv1alpha1.MembershipWorkspaceLabel + "=" + ws
	}
	list, err := m.client.Memberships().List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	out := list.Items[:0]
	for _, item := range list.Items {
		if item.DeletionTimestamp != nil || item.Spec.Organization != org || (ws != "" && item.Spec.Workspace != ws) {
			continue
		}
		out = append(out, item)
	}
	return out, nil
}

// memberRoles returns member User name → role for the addressed scope, and
// the invited addresses of members without an account yet.
func (m *Manager) memberRoles(ctx context.Context, sc resource.Scope) (map[string]string, map[string]string, error) {
	stored, err := m.storedMemberships(ctx, sc.Org, sc.Workspace)
	if err != nil {
		return nil, nil, err
	}
	roles, invites := map[string]string{}, map[string]string{}
	for _, item := range stored {
		if email := item.Annotations[tenancyv1alpha1.InviteEmailAnnotation]; email != "" {
			invites[item.Spec.User] = email
		}
		if item.Spec.Workspace == sc.Workspace {
			roles[item.Spec.User] = item.Spec.Role
		}
	}
	if sc.Workspace == "" {
		// Someone in one of the organization's workspaces is in the
		// organization.
		for _, item := range stored {
			if _, ok := roles[item.Spec.User]; !ok && item.Spec.Workspace != "" {
				roles[item.Spec.User] = tenancyv1alpha1.MembershipRoleMember
			}
		}
	}
	return roles, invites, nil
}

func (m *Manager) listMemberships(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if err := requireMembershipScope(req); err != nil {
		return nil, err
	}
	// Any member of the organization may see who else is in it; a workspace's
	// members are for that workspace's members.
	if (req.Scope.Workspace == "" && !req.InOrg(req.Scope.Org)) || (req.Scope.Workspace != "" && roleInScope(req) == "") {
		return nil, resource.Forbidden(membershipsResource, "", "you are not a member here")
	}
	roles, invites, err := m.memberRoles(ctx, req.Scope)
	if err != nil {
		return nil, err
	}
	entries, err := m.buildMemberEntries(ctx, roles, invites, memberEntryOptions{
		omitOrphans:  false,
		useCache:     false,
		requireUsers: false,
	})
	if err != nil {
		return nil, err
	}
	out := &tenancyv1alpha1.MembershipList{Items: make([]tenancyv1alpha1.Membership, 0, len(entries))}
	for _, entry := range entries {
		meta := userMeta{Email: entry.Email, DisplayName: entry.DisplayName, RBACIdentity: entry.RBACIdentity, Invited: entry.Invited}
		out.Items = append(out.Items, *servedMembership(req.Scope, entry.UserID, entry.Role, meta))
	}
	return out, nil
}

func (m *Manager) getMembership(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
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

// liveOrganization reads the organization a request addresses. One being
// deleted is gone.
func (m *Manager) liveOrganization(ctx context.Context, name string) (*tenancyv1alpha1.Organization, error) {
	org, err := m.client.Organizations().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if org.DeletionTimestamp != nil {
		return nil, apierrors.NewNotFound(organizationsResource, name)
	}
	return org, nil
}

// storedMembership is the stored Membership of user in the addressed scope,
// owned by the organization or the workspace it belongs to.
func storedMembership(sc resource.Scope, owner metav1.Object, ownerKind, user, role, invite string) *tenancyv1alpha1.Membership {
	scope := tenancyv1alpha1.MembershipScopeOrg
	if sc.Workspace != "" {
		scope = tenancyv1alpha1.MembershipScopeWorkspace
	}
	out := &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{
			Name:            tenancyv1alpha1.MembershipName(sc.Org, sc.Workspace, user),
			Labels:          tenancyv1alpha1.MembershipLabels(sc.Org, sc.Workspace, user),
			OwnerReferences: []metav1.OwnerReference{ownerReference(owner, ownerKind)},
		},
		Spec: tenancyv1alpha1.MembershipSpec{User: user, Scope: scope, Role: role, Organization: sc.Org, Workspace: sc.Workspace},
	}
	if invite != "" {
		out.Annotations = map[string]string{tenancyv1alpha1.InviteEmailAnnotation: invite}
	}
	return out
}

// ownerReference names owner, a tenancy object of kind, as an owner.
func ownerReference(owner metav1.Object, kind string) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: tenancyv1alpha1.SchemeGroupVersion.String(),
		Kind:       kind,
		Name:       owner.GetName(),
		UID:        owner.GetUID(),
	}
}

// scopeOwnerForOrg is what a Membership in the addressed scope is owned by:
// the organization, or its workspace.
func (m *Manager) scopeOwnerForOrg(ctx context.Context, org *tenancyv1alpha1.Organization, sc resource.Scope) (metav1.Object, string, error) {
	if sc.Workspace == "" {
		return org, "Organization", nil
	}
	ws, err := m.storedWorkspace(ctx, sc.Org, sc.Workspace)
	if err != nil {
		return nil, "", err
	}
	return ws, "Workspace", nil
}

// checkFreeOrgMemberQuota enforces the per-organization distinct-user cap
// (including pending email invitations) on shared Organizations on the free
// metering plan. Already-counted members being added to another workspace or
// re-added idempotently do not consume another seat.
func (m *Manager) checkFreeOrgMemberQuota(ctx context.Context, org *tenancyv1alpha1.Organization, targetUser string) error {
	if m.plans == nil || m.freeOrgMembers <= 0 || org.Spec.Personal {
		return nil
	}
	installed, err := m.plans.Installed(ctx)
	if err != nil {
		return fmt.Errorf("quota: looking for metering: %w", err)
	}
	if !installed {
		return nil
	}
	plan, err := m.plans.OrganizationPlan(ctx, org.Name)
	if err != nil {
		return err
	}
	if plan != "" && plan != m.freePlan {
		return nil
	}
	roles, _, err := m.memberRoles(ctx, resource.Scope{Org: org.Name})
	if err != nil {
		return err
	}
	if _, exists := roles[targetUser]; exists {
		return nil
	}
	err = quota.CheckFreeOrgMemberQuota(ctx, org.Name, m.freeOrgMembers, quota.CounterFunc(func(context.Context) (int32, error) {
		return int32(len(roles)), nil
	}))
	return quotaStatusError(err)
}

func (m *Manager) createMembership(ctx context.Context, req *resource.Request, obj runtime.Object) (runtime.Object, error) {
	if err := requireMembershipScope(req); err != nil {
		return nil, err
	}
	if roleInScope(req) != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, resource.Forbidden(membershipsResource, "", "only an admin may add members")
	}
	in := obj.(*tenancyv1alpha1.Membership)
	if err := validRole(in.Spec.Role); err != nil {
		return nil, err
	}
	org, err := m.liveOrganization(ctx, req.Scope.Org)
	if err != nil {
		return nil, err
	}
	if org.Spec.Personal {
		return nil, apierrors.NewBadRequest("a personal organization is for one user and cannot have other members; create or use a shared organization instead")
	}
	target, err := m.resolveMember(ctx, in.Spec.User, in.Annotations[tenancyv1alpha1.InviteAnnotation] == "true")
	if err != nil {
		return nil, err
	}
	owner, kind, err := m.scopeOwnerForOrg(ctx, org, req.Scope)
	if err != nil {
		return nil, err
	}
	role := in.Spec.Role
	// Hold the organization's create lock across the count and write only;
	// never across awaitIndex.
	unlock := m.memberCreate.Lock(req.Scope.Org)
	if err := m.checkFreeOrgMemberQuota(ctx, org, target.Name); err != nil {
		unlock()
		return nil, err
	}
	created, err := m.client.Memberships().Create(ctx, storedMembership(req.Scope, owner, kind, target.Name, role, target.Invite), metav1.CreateOptions{})
	unlock()
	switch {
	case err == nil:
		role = created.Spec.Role
		if target.Invite != "" && m.telemetry != nil {
			scope := "org"
			if req.Scope.Workspace != "" {
				scope = "workspace"
			}
			m.telemetry.Record(ctx, "member_invited", map[string]string{"scope": scope})
		}
		if target.Meta.Invited && in.Annotations[tenancyv1alpha1.NotifyAnnotation] != "false" {
			ws, _ := owner.(*tenancyv1alpha1.Workspace)
			m.maybeEmitCreatedInvite(ctx, org, ws, target.Name, target.Meta.Email, role, actorFromRequest(req))
		}
	case apierrors.IsAlreadyExists(err):
		// An existing member keeps their role.
		existing, getErr := m.client.Memberships().Get(ctx, tenancyv1alpha1.MembershipName(req.Scope.Org, req.Scope.Workspace, target.Name), metav1.GetOptions{})
		if getErr != nil {
			return nil, getErr
		}
		role = existing.Spec.Role
	default:
		return nil, err
	}
	// An invited person's account is made by the hub, and may turn out to be
	// one they already had: there is no index of the name to wait for.
	if target.Invite == "" {
		if err := m.awaitIndex(ctx, target.Name, func(rows []tenancyv1alpha1.MembershipIndexEntry) bool {
			return hasRow(rows, req.Scope.Org, req.Scope.Workspace, role)
		}); err != nil {
			return nil, err
		}
	}
	return servedMembership(req.Scope, target.Name, role, target.Meta), nil
}

func (m *Manager) updateMembership(ctx context.Context, req *resource.Request, name string, modify func(runtime.Object) (runtime.Object, error)) (runtime.Object, error) {
	if err := requireMembershipScope(req); err != nil {
		return nil, err
	}
	if roleInScope(req) != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, resource.Forbidden(membershipsResource, name, "only an admin may change a member's role")
	}
	org, err := m.liveOrganization(ctx, req.Scope.Org)
	if err != nil {
		return nil, err
	}
	if org.Spec.Personal {
		return nil, apierrors.NewBadRequest("memberships in a personal organization cannot be changed")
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
	was := current.(*tenancyv1alpha1.Membership)
	var inviteEmail string
	if was.Labels[tenancyv1alpha1.InvitedUserLabel] == "true" {
		inviteEmail = was.Status.Email
	}
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		stored, err := m.client.Memberships().Get(ctx, tenancyv1alpha1.MembershipName(req.Scope.Org, req.Scope.Workspace, name), metav1.GetOptions{})
		if apierrors.IsNotFound(err) && req.Scope.Workspace == "" {
			// A member through a workspace only: the role makes them one of
			// the organization in their own right.
			owner, kind, err := m.scopeOwnerForOrg(ctx, org, req.Scope)
			if err != nil {
				return err
			}
			_, err = m.client.Memberships().Create(ctx, storedMembership(req.Scope, owner, kind, name, role, inviteEmail), metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(membershipsResource, name, err)
			}
			return err
		}
		if err != nil {
			return err
		}
		if stored.Spec.Role == role {
			return nil
		}
		stored.Spec.Role = role
		_, err = m.client.Memberships().Update(ctx, stored, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := m.awaitIndex(ctx, name, func(rows []tenancyv1alpha1.MembershipIndexEntry) bool {
		return hasRow(rows, req.Scope.Org, req.Scope.Workspace, role)
	}); err != nil {
		return nil, err
	}
	return servedMembership(req.Scope, name, role, userMeta{
		RBACIdentity: was.Status.RBACIdentity,
		Email:        was.Status.Email,
		DisplayName:  was.Status.DisplayName,
		Invited:      was.Labels[tenancyv1alpha1.InvitedUserLabel] == "true",
	}), nil
}

func (m *Manager) deleteMembership(ctx context.Context, req *resource.Request, name string) error {
	if err := requireMembershipScope(req); err != nil {
		return err
	}
	// Anyone may leave; removing someone else takes an admin.
	leaving := name == req.User && roleInScope(req) != ""
	if !leaving && roleInScope(req) != tenancyv1alpha1.MembershipRoleAdmin {
		return resource.Forbidden(membershipsResource, name, "only an admin may remove other members")
	}
	org, err := m.liveOrganization(ctx, req.Scope.Org)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if org.Spec.Personal {
		return apierrors.NewBadRequest("memberships in a personal organization cannot be removed")
	}
	if ws := req.Scope.Workspace; ws != "" {
		err := m.client.Memberships().Delete(ctx, tenancyv1alpha1.MembershipName(req.Scope.Org, ws, name), metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		return m.awaitIndex(ctx, name, func(rows []tenancyv1alpha1.MembershipIndexEntry) bool {
			return !hasRow(rows, req.Scope.Org, ws, "")
		})
	}
	// Leaving an organization means leaving its workspaces: every Membership
	// of the member in it goes at once.
	if err := m.client.Memberships().DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{
		LabelSelector: tenancyv1alpha1.MembershipOrganizationLabel + "=" + req.Scope.Org + "," + tenancyv1alpha1.MembershipUserLabel + "=" + name,
	}); err != nil {
		return err
	}
	return m.awaitIndex(ctx, name, func(rows []tenancyv1alpha1.MembershipIndexEntry) bool {
		for _, e := range rows {
			if e.OrgUUID == req.Scope.Org {
				return false
			}
		}
		return true
	})
}
