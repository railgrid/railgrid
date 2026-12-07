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

import (
	"context"
	"fmt"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/tenancy"
)

var requestsResource = extensionsv1alpha1.Resource("requests")

// requests serves an organization's add-on requests, addressed through
// /clusters/<organization>:
//
//	list    an organization admin sees all of them, anyone else the ones
//	        whose add-on workspace they belong to
//	get     one the caller has access to
//	create  ask for an add-on workspace; the caller becomes its admin. Open
//	        to organization admins and, unless the organization restricts
//	        workspace creation to them, to admins of its team workspaces.
//	        spec.server names a team workspace of the organization the
//	        caller administers, where the hub keeps the kubeconfig of the
//	        add-on's server
//	delete  the request, with the add-on workspace and everything in it
//	        (admin of that workspace). Refused while a workspace still binds
//	        the add-on
//
// A Request is the add-on workspace's stored Workspace (type Addon, see
// tenancyv1alpha1.Workspace) as the extensions API shows it: creating one
// stores that Workspace and deleting one deletes it; the hub's controllers
// provision the kcp workspace and the Addon in it. The create waits, reading
// only, until the request is Ready or Failed. A Failed one is not kept: the
// call says why, and the caller asks again. With RequestIDAnnotation a
// retried create finds the request the first attempt stored.
func (m *Manager) requests() *resource.Storage {
	return m.newStorage(requestsResource, "request",
		func() runtime.Object { return &extensionsv1alpha1.Request{} },
		func() runtime.Object { return &extensionsv1alpha1.RequestList{} },
		[]resource.Column{
			{Name: "Display Name", Value: func(o runtime.Object) string { return o.(*extensionsv1alpha1.Request).Spec.DisplayName }},
			{Name: "Phase", Value: func(o runtime.Object) string { return o.(*extensionsv1alpha1.Request).Status.Phase }},
			{Name: "Cluster", Value: func(o runtime.Object) string { return o.(*extensionsv1alpha1.Request).Status.ClusterName }},
			{Name: "Role", Value: func(o runtime.Object) string {
				return o.(*extensionsv1alpha1.Request).Annotations[tenancyv1alpha1.CallerRoleAnnotation]
			}},
		},
		resource.Operations{
			List:   m.listRequests,
			Get:    m.getRequest,
			Create: m.createRequest,
			Delete: m.deleteRequest,
		})
}

// servedRequest is an add-on workspace's Workspace as its Request, with the
// caller's role in it.
func servedRequest(ws *tenancyv1alpha1.Workspace, role string) *extensionsv1alpha1.Request {
	out := &extensionsv1alpha1.Request{
		ObjectMeta: metav1.ObjectMeta{
			Name:              ws.Name,
			UID:               ws.UID,
			ResourceVersion:   ws.ResourceVersion,
			CreationTimestamp: ws.CreationTimestamp,
			Annotations:       map[string]string{tenancyv1alpha1.CallerRoleAnnotation: role},
		},
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: ws.Spec.DisplayName},
		Status: extensionsv1alpha1.RequestStatus{
			Phase:   extensionsv1alpha1.RequestPhaseProvisioning,
			Message: ws.Status.Message,
		},
	}
	switch ws.Status.Phase {
	case tenancyv1alpha1.WorkspacePhaseReady:
		out.Status.Phase = extensionsv1alpha1.RequestPhaseReady
		out.Status.ClusterName = ws.Status.ClusterName
	case tenancyv1alpha1.WorkspacePhaseFailed:
		out.Status.Phase = extensionsv1alpha1.RequestPhaseFailed
	}
	if server := ws.Spec.AddonServer; server != nil {
		out.Spec.Server = &extensionsv1alpha1.RequestServer{Workspace: server.Workspace}
		// The hub records the copy of the server's kubeconfig as a condition
		// of the add-on workspace: the Secret's name, or why there is none.
		if c := apimeta.FindStatusCondition(ws.Status.Conditions, tenancyv1alpha1.WorkspaceConditionAddonServerKubeconfig); c != nil {
			out.Status.Server = &extensionsv1alpha1.RequestServerStatus{Message: c.Message}
			if c.Status == metav1.ConditionTrue {
				out.Status.Server = &extensionsv1alpha1.RequestServerStatus{SecretName: c.Message}
			}
		}
	}
	return out
}

// isRequest reports whether a stored Workspace is an add-on workspace of org.
func isRequest(ws *tenancyv1alpha1.Workspace, org string) bool {
	return ws.Spec.Organization == org && ws.DeletionTimestamp == nil && kcp.IsAddonWorkspace(ws.Name)
}

// storedRequest reads the add-on workspace name of org.
func (m *Manager) storedRequest(ctx context.Context, org, name string) (*tenancyv1alpha1.Workspace, error) {
	ws, err := m.client.Workspaces().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, apierrors.NewNotFound(requestsResource, name)
		}
		return nil, err
	}
	if !isRequest(ws, org) {
		return nil, apierrors.NewNotFound(requestsResource, name)
	}
	return ws, nil
}

func (m *Manager) listRequests(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if err := req.RequireOrgScope(requestsResource); err != nil {
		return nil, err
	}
	org := req.Scope.Org
	if !req.InOrg(org) {
		return nil, resource.Forbidden(requestsResource, "", "you are not a member of this organization")
	}
	list, err := m.client.Workspaces().List(ctx, metav1.ListOptions{LabelSelector: tenancyv1alpha1.MembershipOrganizationLabel + "=" + org})
	if err != nil {
		return nil, err
	}
	sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].Name < list.Items[j].Name })
	out := &extensionsv1alpha1.RequestList{Items: []extensionsv1alpha1.Request{}}
	for i := range list.Items {
		if !isRequest(&list.Items[i], org) {
			continue
		}
		if role := req.WorkspaceRole(org, list.Items[i].Name); role != "" {
			out.Items = append(out.Items, *servedRequest(&list.Items[i], role))
		}
	}
	return out, nil
}

func (m *Manager) getRequest(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
	if err := req.RequireOrgScope(requestsResource); err != nil {
		return nil, err
	}
	role := req.WorkspaceRole(req.Scope.Org, name)
	if role == "" {
		return nil, resource.Forbidden(requestsResource, name, "you are not a member of this add-on's workspace")
	}
	ws, err := m.storedRequest(ctx, req.Scope.Org, name)
	if err != nil {
		return nil, err
	}
	return servedRequest(ws, role), nil
}

// mayRequest reports whether the caller may ask for an add-on in org.
func mayRequest(req *resource.Request, org *tenancyv1alpha1.Organization) bool {
	if req.OrgRole(org.Name) == tenancyv1alpha1.MembershipRoleAdmin {
		return true
	}
	if org.Spec.WorkspaceCreation == tenancyv1alpha1.WorkspaceCreationAdmin {
		return false
	}
	for _, e := range req.Rows {
		if e.OrgUUID == org.Name && e.WorkspaceUUID != "" && !kcp.IsAddonWorkspace(e.WorkspaceUUID) && e.Role == tenancyv1alpha1.MembershipRoleAdmin {
			return true
		}
	}
	return false
}

// createRequest stores the add-on workspace's Workspace with the caller as
// its creator, and waits until the hub has provisioned it, and the Addon in
// it, or failed to. The name is the hub's to choose.
func (m *Manager) createRequest(ctx context.Context, req *resource.Request, obj runtime.Object) (runtime.Object, error) {
	if err := req.RequireOrgScope(requestsResource); err != nil {
		return nil, err
	}
	in := obj.(*extensionsv1alpha1.Request)
	if in.Spec.DisplayName == "" {
		return nil, apierrors.NewBadRequest("spec.displayName is required")
	}
	if !req.InOrg(req.Scope.Org) {
		return nil, resource.Forbidden(requestsResource, "", "you are not a member of this organization")
	}
	org, err := m.client.Organizations().Get(ctx, req.Scope.Org, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if org.DeletionTimestamp != nil {
		return nil, apierrors.NewNotFound(tenancyv1alpha1.Resource("organizations"), org.Name)
	}
	if !mayRequest(req, org) {
		return nil, resource.Forbidden(requestsResource, "", "asking for an add-on takes an admin of this organization or of one of its workspaces")
	}
	var server *tenancyv1alpha1.WorkspaceAddonServer
	if in.Spec.Server != nil {
		if err := m.checkServerWorkspace(ctx, req, in.Spec.Server.Workspace); err != nil {
			return nil, err
		}
		server = &tenancyv1alpha1.WorkspaceAddonServer{Workspace: in.Spec.Server.Workspace}
	}

	name, err := tenancy.StoreWorkspace(ctx, m.client, org, req.User, in.Spec.DisplayName, tenancyv1alpha1.WorkspaceTypeAddon,
		kcp.AddonWorkspacePrefix, in.Annotations[tenancyv1alpha1.RequestIDAnnotation], func(spec *tenancyv1alpha1.WorkspaceSpec) {
			spec.AddonServer = server
		})
	if err != nil {
		return nil, err
	}
	// The creator of an add-on is an admin of a team workspace or of the
	// organization, never of the new workspace yet: wait for their row.
	ws, err := tenancy.AwaitWorkspace(ctx, m.client, name, m.awaitBudget, func(ws *tenancyv1alpha1.Workspace) bool {
		return m.settled(ctx, ws)
	})
	if err != nil {
		return nil, err
	}
	if err := tenancy.Refused(ctx, m.client, ws); err != nil {
		return nil, err
	}
	return servedRequest(ws, tenancyv1alpha1.MembershipRoleAdmin), nil
}

// checkServerWorkspace refuses a server workspace that is not a team
// workspace of the request's organization the caller administers. The hub
// copies the kubeconfig of the add-on's server there, which is the add-on
// authors' reach: it is for the caller's own workspace only. The workspace
// controller asks again on every pass, about the request's creator.
func (m *Manager) checkServerWorkspace(ctx context.Context, req *resource.Request, ws string) error {
	org := req.Scope.Org
	if problems := validation.IsDNS1123Label(ws); len(problems) > 0 {
		return apierrors.NewBadRequest(fmt.Sprintf("spec.server.workspace %q: %s", ws, strings.Join(problems, "; ")))
	}
	if kcp.IsAddonWorkspace(ws) {
		return apierrors.NewBadRequest(fmt.Sprintf("spec.server.workspace %q is an add-on's workspace; the server runs in a team workspace", ws))
	}
	if req.WorkspaceRole(org, ws) != tenancyv1alpha1.MembershipRoleAdmin {
		return resource.Forbidden(requestsResource, "", fmt.Sprintf("spec.server.workspace: you do not administer the workspace %s of this organization", ws))
	}
	if _, err := m.ops.GetChildWorkspace(ctx, org, ws); err != nil {
		if apierrors.IsNotFound(err) {
			return apierrors.NewBadRequest(fmt.Sprintf("spec.server.workspace: this organization has no workspace %s", ws))
		}
		return err
	}
	return nil
}

// settled reports whether the hub is done with an add-on workspace it was
// asked for: Ready with its creator's row in their index, or Failed.
func (m *Manager) settled(ctx context.Context, ws *tenancyv1alpha1.Workspace) bool {
	switch ws.Status.Phase {
	case tenancyv1alpha1.WorkspacePhaseFailed:
		return true
	case tenancyv1alpha1.WorkspacePhaseReady:
		idx, err := m.client.UserMembershipIndices().Get(ctx, ws.Spec.Creator, metav1.GetOptions{})
		if err != nil {
			return false
		}
		for _, e := range idx.Spec.Entries {
			if e.OrgUUID == ws.Spec.Organization && e.WorkspaceUUID == ws.Name {
				return true
			}
		}
	}
	return false
}

// deleteRequest deletes a Request: the add-on workspace is gone for its
// members at once, and the hub removes it and everything in it.
func (m *Manager) deleteRequest(ctx context.Context, req *resource.Request, name string) error {
	if err := req.RequireOrgScope(requestsResource); err != nil {
		return err
	}
	org := req.Scope.Org
	if req.WorkspaceRole(org, name) != tenancyv1alpha1.MembershipRoleAdmin {
		return resource.Forbidden(requestsResource, name, "only an admin of the add-on's workspace may delete it")
	}
	ws, err := m.storedRequest(ctx, org, name)
	if err != nil {
		return err
	}
	// Deleting the workspace deletes the APIExport, and with it the add-on's
	// API in every workspace that bound it. That is theirs to decide first.
	teams, err := m.teamWorkspaces(ctx, org)
	if err != nil {
		return err
	}
	bound := 0
	for _, team := range teams {
		if _, err := m.ops.GetAddonBinding(ctx, org, team, name); err == nil {
			bound++
		} else if !apierrors.IsNotFound(err) {
			return err
		}
	}
	if bound > 0 {
		return apierrors.NewConflict(requestsResource, name, fmt.Errorf("the add-on is still bound in %d workspace(s); unbind it there first", bound))
	}
	uid := ws.UID
	if err := m.client.Workspaces().Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}
