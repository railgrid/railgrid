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
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

var addonsResource = extensionsv1alpha1.Resource("addons")

// addons serves the catalog: the add-ons a team workspace may bind,
// addressed through /clusters/<organization>:<workspace>. Read-only, for any
// member of that workspace:
//
//	list    the published add-ons: the core ones, the same for every
//	        organization, and the workspace's organization's own
//	get     one of them
//
// An add-on is published once its Addon names an APIExport that exists next
// to it. The Addon is read from its add-on workspace on every call, so the
// catalog is what the authors last wrote. BoundAnnotation says whether the
// addressed workspace has bound it.
func (m *Manager) addons() *resource.Storage {
	return m.newStorage(addonsResource, "addon",
		func() runtime.Object { return &extensionsv1alpha1.Addon{} },
		func() runtime.Object { return &extensionsv1alpha1.AddonList{} },
		[]resource.Column{
			{Name: "Display Name", Value: func(o runtime.Object) string { return o.(*extensionsv1alpha1.Addon).Spec.DisplayName }},
			{Name: "Export", Value: func(o runtime.Object) string {
				if export := o.(*extensionsv1alpha1.Addon).Spec.Export; export != nil {
					return export.Name
				}
				return ""
			}},
			{Name: "Bound", Value: func(o runtime.Object) string {
				return o.(*extensionsv1alpha1.Addon).Annotations[extensionsv1alpha1.BoundAnnotation]
			}},
		},
		resource.Operations{
			List: m.listAddons,
			Get:  m.getAddon,
		})
}

// requireTeamWorkspace refuses a request that does not address a team
// workspace the caller belongs to, and returns the caller's role in it.
func requireTeamWorkspace(req *resource.Request, gr schema.GroupResource) (string, error) {
	if err := req.RequireWorkspaceScope(gr); err != nil {
		return "", err
	}
	if kcp.IsAddonWorkspace(req.Scope.Workspace) {
		return "", apierrors.NewBadRequest(gr.Resource + " belong to a team workspace, not to an add-on's own workspace")
	}
	role := req.WorkspaceRole(req.Scope.Org, req.Scope.Workspace)
	if role == "" {
		return "", resource.Forbidden(gr, "", "you are not a member of this workspace")
	}
	return role, nil
}

// publishedAddon reads the Addon of the add-on the organization knows as
// name. It reports false for one that is not offered: a name that is no
// add-on's, a draft, one whose APIExport is missing, or one whose workspace
// is gone or going. Any UI resourceRoutes that do not name a resource exported
// by this add-on's APIExport are stripped so an add-on cannot claim routes
// for another add-on's API group.
func (m *Manager) publishedAddon(ctx context.Context, orgUUID, name string) (*extensionsv1alpha1.Addon, bool, error) {
	if !m.isAddonName(name) {
		return nil, false, nil
	}
	addon, err := m.ops.GetAddon(ctx, orgUUID, name)
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if addon.Spec.Export == nil {
		return nil, false, nil
	}
	exported, exists, err := m.ops.AddonExportResources(ctx, orgUUID, name, addon.Spec.Export.Name)
	if apierrors.IsForbidden(err) {
		return nil, false, nil
	}
	if err != nil || !exists {
		return nil, false, err
	}
	if addon.Spec.UI != nil && len(addon.Spec.UI.ResourceRoutes) > 0 {
		addon = filterExportedResourceRoutes(addon, exported)
	}
	return addon, true, nil
}

func filterExportedResourceRoutes(addon *extensionsv1alpha1.Addon, exported []schema.GroupResource) *extensionsv1alpha1.Addon {
	allowed := make(map[schema.GroupResource]bool, len(exported))
	for _, gr := range exported {
		if gr.Resource == "" || gr.Resource == "mcp" || gr.Resource == "ui" || strings.Contains(gr.Resource, "/") {
			continue
		}
		allowed[gr] = true
	}
	filtered := make([]extensionsv1alpha1.AddonResourceRoute, 0, len(addon.Spec.UI.ResourceRoutes))
	for _, route := range addon.Spec.UI.ResourceRoutes {
		group := route.Group
		if group == "" {
			group = addon.Spec.UI.Group
		}
		if allowed[schema.GroupResource{Group: group, Resource: route.Resource}] {
			filtered = append(filtered, route)
		}
	}
	out := addon.DeepCopy()
	if len(filtered) == 0 {
		out.Spec.UI.ResourceRoutes = nil
	} else {
		out.Spec.UI.ResourceRoutes = filtered
	}
	return out
}

func servedAddon(addon *extensionsv1alpha1.Addon, bound bool) *extensionsv1alpha1.Addon {
	out := &extensionsv1alpha1.Addon{
		ObjectMeta: metav1.ObjectMeta{
			Name:              addon.Name,
			UID:               addon.UID,
			ResourceVersion:   addon.ResourceVersion,
			CreationTimestamp: addon.CreationTimestamp,
		},
		Spec: addon.Spec,
	}
	if bound {
		out.Annotations = map[string]string{extensionsv1alpha1.BoundAnnotation: "true"}
	}
	return out
}

func (m *Manager) listAddons(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if _, err := requireTeamWorkspace(req, addonsResource); err != nil {
		return nil, err
	}
	org, ws := req.Scope.Org, req.Scope.Workspace
	names, err := m.addonNames(ctx, org)
	if err != nil {
		return nil, err
	}
	bindings, err := m.ops.ListAddonBindings(ctx, org, ws)
	if err != nil {
		return nil, err
	}
	bound := map[string]bool{}
	for _, b := range bindings {
		bound[b.Addon] = true
	}
	out := &extensionsv1alpha1.AddonList{Items: []extensionsv1alpha1.Addon{}}
	for _, name := range names {
		addon, ok, err := m.publishedAddon(ctx, org, name)
		if err != nil {
			return nil, err
		}
		if ok {
			out.Items = append(out.Items, *servedAddon(addon, bound[name]))
		}
	}
	return out, nil
}

func (m *Manager) getAddon(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
	if _, err := requireTeamWorkspace(req, addonsResource); err != nil {
		return nil, err
	}
	org, ws := req.Scope.Org, req.Scope.Workspace
	addon, ok, err := m.publishedAddon(ctx, org, name)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, apierrors.NewNotFound(addonsResource, name)
	}
	_, err = m.ops.GetAddonBinding(ctx, org, ws, name)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	return servedAddon(addon, err == nil), nil
}
