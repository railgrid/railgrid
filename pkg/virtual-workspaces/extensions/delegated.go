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

package extensions

// What the hub's AddonRequest reconciler (pkg/hub/controllers/addonrequest)
// asks of this API. An AddonRequest is made in a team workspace and kcp
// authorized it there; its author is who kcp admitted it from. The hub then
// asks for the add-on on the author's behalf under the very rules a Request
// and an AddonBinding are served under here (mayRequest,
// checkServerWorkspace, publishedAddon, requirementsBound, notRequired), with
// the author's memberships as the hub has them, read again on every pass.

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/tenancy"
)

// UserOf is the platform User kcp authenticates as username, or "" when
// there is none (or it is being deleted).
func (m *Manager) UserOf(ctx context.Context, username string) (string, error) {
	user, err := identity.FindUserByRBACIdentity(ctx, m.client, username)
	if err != nil || user == nil || user.DeletionTimestamp != nil {
		return "", err
	}
	return user.Name, nil
}

// delegate is user, in org, as a request of theirs to this API would be.
func (m *Manager) delegate(ctx context.Context, user, org string) (*resource.Request, error) {
	req := &resource.Request{User: user, Scope: resource.Scope{Org: org}}
	index, err := m.client.UserMembershipIndices().Get(ctx, user, metav1.GetOptions{})
	switch {
	case err == nil:
		req.Rows = index.Spec.Entries
	case !apierrors.IsNotFound(err):
		return nil, err
	}
	return req, nil
}

// refusal turns an error a caller of this API would be refused with into
// what it says; any other error is returned.
func refusal(err error) (string, error) {
	if apierrors.IsForbidden(err) || apierrors.IsBadRequest(err) || apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return err.Error(), nil
	}
	return "", err
}

// AdmitAddonRequest says why user may not ask for an add-on of org whose
// server runs in the team workspace team: empty when they may. It is what
// creating a Request with spec.server naming team asks.
func (m *Manager) AdmitAddonRequest(ctx context.Context, user, org, team string) (string, error) {
	req, err := m.delegate(ctx, user, org)
	if err != nil {
		return "", err
	}
	if !req.InOrg(org) {
		return "you are not a member of this organization", nil
	}
	o, err := m.client.Organizations().Get(ctx, org, metav1.GetOptions{})
	if err != nil {
		return refusal(err)
	}
	if o.DeletionTimestamp != nil {
		return "the organization is being deleted", nil
	}
	if !mayRequest(req, o) {
		return "asking for an add-on takes an admin of this organization or of one of its workspaces", nil
	}
	if err := m.checkServerWorkspace(ctx, req, team); err != nil {
		return refusal(err)
	}
	return "", nil
}

// StoreAddonWorkspace stores the Workspace of the add-on workspace name of
// org, created by user, with its server in the team workspace team, as
// creating a Request does; meta marks it. It returns the Workspace stored
// under name, which is someone else's when the create found one there.
func (m *Manager) StoreAddonWorkspace(ctx context.Context, user, org, name, displayName, team string, meta func(*metav1.ObjectMeta)) (*tenancyv1alpha1.Workspace, error) {
	if !kcp.IsAddonWorkspace(name) {
		return nil, fmt.Errorf("%q is no add-on workspace's name", name)
	}
	o, err := m.client.Organizations().Get(ctx, org, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	ws := tenancy.NewWorkspace(o, name, user, displayName, tenancyv1alpha1.WorkspaceTypeAddon)
	ws.Spec.AddonServer = &tenancyv1alpha1.WorkspaceAddonServer{Workspace: team}
	if meta != nil {
		meta(&ws.ObjectMeta)
	}
	created, err := m.client.Workspaces().Create(ctx, ws, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return m.client.Workspaces().Get(ctx, name, metav1.GetOptions{})
	}
	return created, err
}

// StoredAddonWorkspace reads the stored Workspace name; a missing one is
// NotFound.
func (m *Manager) StoredAddonWorkspace(ctx context.Context, name string) (*tenancyv1alpha1.Workspace, error) {
	return m.client.Workspaces().Get(ctx, name, metav1.GetOptions{})
}

// DeleteAddonWorkspace deletes the stored Workspace of the add-on name of
// org, the one of uid, as deleting a Request does: refused with a Conflict
// while a team workspace binds the add-on.
func (m *Manager) DeleteAddonWorkspace(ctx context.Context, org, name string, uid types.UID) error {
	teams, err := m.teamWorkspaces(ctx, org)
	if err != nil {
		return err
	}
	var bound []string
	for _, team := range teams {
		if _, err := m.ops.GetAddonBinding(ctx, org, team, name); err == nil {
			bound = append(bound, team)
		} else if !apierrors.IsNotFound(err) {
			return err
		}
	}
	if len(bound) > 0 {
		return apierrors.NewConflict(requestsResource, name, fmt.Errorf("the add-on is still bound in %d workspace(s) (%v); unbind it there first", len(bound), bound))
	}
	err = m.client.Workspaces().Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// BindAddon binds the add-on addon of org in the team workspace team for
// user, as creating an AddonBinding does: published says whether there is
// anything to bind yet, and a refusal why user may not.
func (m *Manager) BindAddon(ctx context.Context, user, org, team, addon string) (published bool, refused string, err error) {
	req, err := m.delegate(ctx, user, org)
	if err != nil {
		return false, "", err
	}
	if req.WorkspaceRole(org, team) != tenancyv1alpha1.MembershipRoleAdmin {
		return false, "only a workspace admin may bind an add-on", nil
	}
	a, ok, err := m.publishedAddon(ctx, org, addon)
	if err != nil || !ok {
		return false, "", err
	}
	if err := m.requirementsBound(ctx, org, team, a); err != nil {
		why, err := refusal(err)
		return true, why, err
	}
	_, err = m.ops.EnsureAddonBinding(ctx, org, team, addon, a.Spec.Export.Name)
	return true, "", err
}

// AddonBinding reports whether the team workspace team binds addon, and
// whether kcp serves its API there yet.
func (m *Manager) AddonBinding(ctx context.Context, org, team, addon string) (exists, bound bool, err error) {
	b, err := m.ops.GetAddonBinding(ctx, org, team, addon)
	if apierrors.IsNotFound(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, b.Bound, nil
}

// UnbindAddon unbinds addon from the team workspace team, as deleting an
// AddonBinding does: refused with a Conflict while another add-on bound
// there requires it. Unbinding one that is not bound does nothing.
func (m *Manager) UnbindAddon(ctx context.Context, org, team, addon string) error {
	if exists, _, err := m.AddonBinding(ctx, org, team, addon); err != nil || !exists {
		return err
	}
	if err := m.notRequired(ctx, org, team, addon); err != nil {
		return err
	}
	return m.ops.DeleteAddonBinding(ctx, org, team, addon)
}
