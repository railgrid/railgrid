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

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/klog/v2"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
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
//	        workspace creation to them, to admins of its team workspaces
//	delete  the request, with the add-on workspace and everything in it
//	        (admin of that workspace). Refused while a workspace still binds
//	        the add-on
//
// A Request is done when the call that created it returns: Ready, or Failed
// with the reason. A Failed one is deleted and asked for again.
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

// servedRequest is the stored Request with the caller's role in its add-on
// workspace. A stored Request without a phase is one whose creating call has
// not finished.
func servedRequest(request *extensionsv1alpha1.Request, role string) *extensionsv1alpha1.Request {
	out := &extensionsv1alpha1.Request{
		ObjectMeta: metav1.ObjectMeta{
			Name:              request.Name,
			UID:               request.UID,
			ResourceVersion:   request.ResourceVersion,
			CreationTimestamp: request.CreationTimestamp,
			Annotations:       map[string]string{tenancyv1alpha1.CallerRoleAnnotation: role},
		},
		Spec:   request.Spec,
		Status: request.Status,
	}
	if out.Status.Phase == "" {
		out.Status.Phase = extensionsv1alpha1.RequestPhaseProvisioning
	}
	return out
}

func (m *Manager) listRequests(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if err := req.RequireOrgScope(requestsResource); err != nil {
		return nil, err
	}
	org := req.Scope.Org
	if !req.InOrg(org) {
		return nil, resource.Forbidden(requestsResource, "", "you are not a member of this organization")
	}
	requests, err := m.ops.ListAddonRequests(ctx, org)
	if err != nil {
		return nil, err
	}
	out := &extensionsv1alpha1.RequestList{Items: []extensionsv1alpha1.Request{}}
	for i := range requests {
		if role := req.WorkspaceRole(org, requests[i].Name); role != "" {
			out.Items = append(out.Items, *servedRequest(&requests[i], role))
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
	request, err := m.ops.GetAddonRequest(ctx, req.Scope.Org, name)
	if err != nil {
		return nil, err
	}
	return servedRequest(request, role), nil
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

// createRequest stores the Request and provisions what it asks for: the
// add-on workspace with the caller as its admin, and the Addon in it. The
// name is the hub's to choose.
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
	if !mayRequest(req, org) {
		return nil, resource.Forbidden(requestsResource, "", "asking for an add-on takes an admin of this organization or of one of its workspaces")
	}

	name := kcp.AddonWorkspacePrefix + uuid.NewString()
	if _, err := m.ops.CreateAddonRequest(ctx, org.Name, &extensionsv1alpha1.Request{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       extensionsv1alpha1.RequestSpec{DisplayName: in.Spec.DisplayName},
	}); err != nil {
		return nil, err
	}
	status := extensionsv1alpha1.RequestStatus{Phase: extensionsv1alpha1.RequestPhaseReady}
	status.ClusterName, err = m.provision(ctx, org, req.User, name, in.Spec.DisplayName)
	if err != nil {
		// The Request stays, saying what went wrong, for its owner to delete.
		failed := extensionsv1alpha1.RequestStatus{Phase: extensionsv1alpha1.RequestPhaseFailed, Message: err.Error()}
		if _, statusErr := m.ops.SetAddonRequestStatus(context.WithoutCancel(ctx), org.Name, name, failed); statusErr != nil {
			klog.FromContext(ctx).Error(statusErr, "Recording a failed add-on request", "organization", org.Name, "request", name)
		}
		return nil, err
	}
	stored, err := m.ops.SetAddonRequestStatus(ctx, org.Name, name, status)
	if err != nil {
		return nil, err
	}
	return servedRequest(stored, tenancyv1alpha1.MembershipRoleAdmin), nil
}

// provision creates the add-on workspace name and its Addon, and returns the
// workspace's logical cluster.
func (m *Manager) provision(ctx context.Context, org *tenancyv1alpha1.Organization, creator, name, displayName string) (string, error) {
	if err := m.workspaces.ProvisionWorkspace(ctx, org, creator, name, displayName); err != nil {
		return "", err
	}
	if err := m.ops.EnsureAddon(ctx, org.Name, name, displayName); err != nil {
		return "", err
	}
	ws, err := m.ops.GetChildWorkspace(ctx, org.Name, name)
	if err != nil {
		return "", err
	}
	if ws.ClusterName == "" {
		return "", fmt.Errorf("add-on workspace %s has no logical cluster yet", name)
	}
	return ws.ClusterName, nil
}

// deleteRequest deletes a Request and its add-on workspace. It is final and
// immediate. The Request goes last, so a delete that died halfway is finished
// by asking again.
func (m *Manager) deleteRequest(ctx context.Context, req *resource.Request, name string) error {
	if err := req.RequireOrgScope(requestsResource); err != nil {
		return err
	}
	org := req.Scope.Org
	if req.WorkspaceRole(org, name) != tenancyv1alpha1.MembershipRoleAdmin {
		return resource.Forbidden(requestsResource, name, "only an admin of the add-on's workspace may delete it")
	}
	if _, err := m.ops.GetAddonRequest(ctx, org, name); err != nil {
		return err
	}
	// Deleting the workspace deletes the APIExport, and with it the add-on's
	// API in every workspace that bound it. That is theirs to decide first.
	teams, err := m.teamWorkspaces(ctx, org)
	if err != nil {
		return err
	}
	bound := 0
	for _, ws := range teams {
		if _, err := m.ops.GetAddonBinding(ctx, org, ws, name); err == nil {
			bound++
		} else if !apierrors.IsNotFound(err) {
			return err
		}
	}
	if bound > 0 {
		return apierrors.NewConflict(requestsResource, name, fmt.Errorf("the add-on is still bound in %d workspace(s); unbind it there first", bound))
	}
	if err := m.workspaces.RemoveWorkspace(ctx, org, name); err != nil {
		return err
	}
	return m.ops.DeleteAddonRequest(ctx, org, name)
}
