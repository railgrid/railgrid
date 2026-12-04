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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

var addonBindingsResource = extensionsv1alpha1.Resource("addonbindings")

// addonBindings serves the add-ons a team workspace uses, addressed through
// /clusters/<organization>:<workspace>. An AddonBinding is named after its
// Addon.
//
//	list    the workspace's bindings (any member of it)
//	get     one of them
//	create  bind a published add-on of the organization (workspace admin).
//	        Binding one that is already bound returns the binding unchanged
//	delete  unbind (workspace admin): the add-on's API leaves the workspace,
//	        and so does every object of it there
//
// An AddonBinding is never stored: it is the kcp APIBinding in the workspace,
// which tenants can read but not write. The hub writes it so that using an
// add-on never takes access to the add-on's own workspace. None of the
// APIExport's permission claims are accepted, so an add-on reaches only the
// objects of its own API in the workspaces that bind it.
func (m *Manager) addonBindings() *resource.Storage {
	return m.newStorage(addonBindingsResource, "addonbinding",
		func() runtime.Object { return &extensionsv1alpha1.AddonBinding{} },
		func() runtime.Object { return &extensionsv1alpha1.AddonBindingList{} },
		[]resource.Column{
			{Name: "Export", Value: func(o runtime.Object) string { return o.(*extensionsv1alpha1.AddonBinding).Status.Export }},
			{Name: "Phase", Value: func(o runtime.Object) string { return o.(*extensionsv1alpha1.AddonBinding).Status.Phase }},
		},
		resource.Operations{
			List:   m.listAddonBindings,
			Get:    m.getAddonBinding,
			Create: m.createAddonBinding,
			Delete: m.deleteAddonBinding,
		})
}

func servedAddonBinding(binding *kcp.AddonBinding) *extensionsv1alpha1.AddonBinding {
	out := &extensionsv1alpha1.AddonBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:              binding.Addon,
			UID:               binding.UID,
			ResourceVersion:   binding.ResourceVersion,
			CreationTimestamp: binding.CreatedAt,
		},
		Status: extensionsv1alpha1.AddonBindingStatus{Phase: extensionsv1alpha1.AddonBindingPhaseBinding, Export: binding.Export},
	}
	if binding.Bound {
		out.Status.Phase = extensionsv1alpha1.AddonBindingPhaseBound
	}
	return out
}

func (m *Manager) listAddonBindings(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if _, err := requireTeamWorkspace(req, addonBindingsResource); err != nil {
		return nil, err
	}
	bindings, err := m.ops.ListAddonBindings(ctx, req.Scope.Org, req.Scope.Workspace)
	if err != nil {
		return nil, err
	}
	out := &extensionsv1alpha1.AddonBindingList{Items: []extensionsv1alpha1.AddonBinding{}}
	for i := range bindings {
		out.Items = append(out.Items, *servedAddonBinding(&bindings[i]))
	}
	return out, nil
}

func (m *Manager) getAddonBinding(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
	if _, err := requireTeamWorkspace(req, addonBindingsResource); err != nil {
		return nil, err
	}
	binding, err := m.ops.GetAddonBinding(ctx, req.Scope.Org, req.Scope.Workspace, name)
	if apierrors.IsNotFound(err) {
		return nil, apierrors.NewNotFound(addonBindingsResource, name)
	}
	if err != nil {
		return nil, err
	}
	return servedAddonBinding(binding), nil
}

func (m *Manager) createAddonBinding(ctx context.Context, req *resource.Request, obj runtime.Object) (runtime.Object, error) {
	role, err := requireTeamWorkspace(req, addonBindingsResource)
	if err != nil {
		return nil, err
	}
	if role != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, resource.Forbidden(addonBindingsResource, "", "only a workspace admin may bind an add-on")
	}
	name := obj.(*extensionsv1alpha1.AddonBinding).Name
	if name == "" {
		return nil, apierrors.NewBadRequest("metadata.name is required: the name of the add-on to bind")
	}
	org, ws := req.Scope.Org, req.Scope.Workspace
	// Only what the catalog offers can be bound: an add-on of this
	// organization that is published.
	var addon *extensionsv1alpha1.Addon
	published := false
	if kcp.IsAddonWorkspace(name) {
		if addon, published, err = m.publishedAddon(ctx, org, name); err != nil {
			return nil, err
		}
	}
	if !published {
		return nil, apierrors.NewNotFound(addonsResource, name)
	}
	if err := m.ops.EnsureAddonBinding(ctx, org, ws, name, addon.Spec.Export.Name); err != nil {
		return nil, err
	}
	return m.getAddonBinding(ctx, req, name)
}

func (m *Manager) deleteAddonBinding(ctx context.Context, req *resource.Request, name string) error {
	role, err := requireTeamWorkspace(req, addonBindingsResource)
	if err != nil {
		return err
	}
	if role != tenancyv1alpha1.MembershipRoleAdmin {
		return resource.Forbidden(addonBindingsResource, name, "only a workspace admin may unbind an add-on")
	}
	if _, err := m.getAddonBinding(ctx, req, name); err != nil {
		return err
	}
	return m.ops.DeleteAddonBinding(ctx, req.Scope.Org, req.Scope.Workspace, name)
}
