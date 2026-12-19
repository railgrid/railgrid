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
	"slices"
	"strings"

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
//	create  bind a published add-on, a core one or the organization's own
//	        (workspace admin), once every add-on it requires is bound.
//	        Binding one that is already bound returns the binding unchanged
//	delete  unbind (workspace admin), unless another bound add-on requires
//	        it: the add-on's API leaves the workspace, and so does every
//	        object of it there
//	update  approve, or withdraw the approval of, the build of an
//	        organization add-on's micro-frontend the hub serves now
//	        (workspace admin; spec.ui, addonbindingui.go). A get answers
//	        with what the caller's console may load of it (status.ui)
//
// An AddonBinding is never stored: it is the kcp APIBinding in the workspace,
// which tenants can read but not write. The hub writes it so that using an
// add-on never takes access to the add-on's own workspace. Binding accepts
// the APIExport's permission claims as declared: that is what the add-on may
// reach in the workspace beyond the objects of its own API.
//
// Create and delete write the APIBinding and nothing else. The members' and
// the Tokens' grants on the add-on's API, the add-on server's impersonation
// grant and the claims the binding accepts later are derived from the
// workspace's bindings by the hub's reconcile of the workspace
// (pkg/hub/controllers/addonroles), which kcp's change to the binding
// starts: a member may see the API a moment before they may use it, and an
// unbound add-on keeps nothing however the unbind ended.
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
			Update: m.updateAddonBinding,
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
	if binding.UIApprovedDigest != "" {
		out.Spec.UI = &extensionsv1alpha1.AddonBindingUI{ApprovedDigest: binding.UIApprovedDigest, ApprovedBy: binding.UIApprovedBy}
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
	out := servedAddonBinding(binding)
	if out.Status.UI, err = m.addonUIStatus(ctx, req, out); err != nil {
		return nil, err
	}
	return out, nil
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
	// Only what the catalog offers can be bound.
	addon, published, err := m.publishedAddon(ctx, org, name)
	if err != nil {
		return nil, err
	}
	if !published {
		return nil, apierrors.NewNotFound(addonsResource, name)
	}
	if err := m.requirementsBound(ctx, org, ws, addon); err != nil {
		return nil, err
	}
	created, err := m.ops.EnsureAddonBinding(ctx, org, ws, name, addon.Spec.Export.Name)
	if err != nil {
		return nil, err
	}
	if created && m.telemetry != nil {
		addonLabel := name
		if strings.HasPrefix(name, "addon-") {
			addonLabel = "org-addon"
		}
		m.telemetry.Record(ctx, "addon_bound", map[string]string{"addon": addonLabel})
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
	if err := m.notRequired(ctx, req.Scope.Org, req.Scope.Workspace, name); err != nil {
		return err
	}
	return m.ops.DeleteAddonBinding(ctx, req.Scope.Org, req.Scope.Workspace, name)
}

// requirementsBound refuses to bind addon in the workspace while an add-on
// it requires is not bound there. Binding never binds those too: what a
// workspace binds is its admins' choice, one add-on at a time.
func (m *Manager) requirementsBound(ctx context.Context, orgUUID, wsUUID string, addon *extensionsv1alpha1.Addon) error {
	if len(addon.Spec.Requires) == 0 {
		return nil
	}
	bindings, err := m.ops.ListAddonBindings(ctx, orgUUID, wsUUID)
	if err != nil {
		return err
	}
	var missing []string
	for _, requirement := range addon.Spec.Requires {
		if requirement.Optional {
			continue
		}
		if !slices.ContainsFunc(bindings, func(b kcp.AddonBinding) bool { return b.Addon == requirement.Name }) {
			missing = append(missing, m.addonDisplayName(ctx, orgUUID, requirement.Name))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return apierrors.NewConflict(addonBindingsResource, addon.Name,
		fmt.Errorf("%s requires %s; bind that first", addon.Spec.DisplayName, strings.Join(missing, " and ")))
}

// notRequired refuses to unbind the add-on name from the workspace while
// another add-on bound there requires it.
func (m *Manager) notRequired(ctx context.Context, orgUUID, wsUUID, name string) error {
	bindings, err := m.ops.ListAddonBindings(ctx, orgUUID, wsUUID)
	if err != nil {
		return err
	}
	var dependents []string
	for _, binding := range bindings {
		if binding.Addon == name {
			continue
		}
		addon, err := m.ops.GetAddon(ctx, orgUUID, binding.Addon)
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			continue
		}
		if err != nil {
			return err
		}
		if slices.ContainsFunc(addon.Spec.Requires, func(r extensionsv1alpha1.AddonRequirement) bool { return !r.Optional && r.Name == name }) {
			dependents = append(dependents, addon.Spec.DisplayName)
		}
	}
	if len(dependents) == 0 {
		return nil
	}
	return apierrors.NewConflict(addonBindingsResource, name,
		fmt.Errorf("%s requires it; unbind that first", strings.Join(dependents, " and ")))
}

// addonDisplayName is how the catalog names the add-on name, or the name
// itself for one it does not offer.
func (m *Manager) addonDisplayName(ctx context.Context, orgUUID, name string) string {
	addon, ok, err := m.publishedAddon(ctx, orgUUID, name)
	if err != nil || !ok {
		return name
	}
	return addon.Spec.DisplayName
}
