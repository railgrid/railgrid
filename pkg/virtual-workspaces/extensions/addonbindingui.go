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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/klog/v2"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

// Who runs an organization's add-on's micro-frontend.
//
// The console runs an add-on's micro-frontend in its own document, as the
// signed-in person: the code can do whatever they can. A core add-on is the
// platform's, and runs for everyone. An organization's own add-on is code
// its authors wrote, so the decision is who it runs for, made here, per
// caller, and handed to the console as an address that serves exactly one
// build (AddonBinding status.ui.script):
//
//   - nobody, unless the platform allows organizations' add-on pages at all
//     (the hub's --organization-addon-ui; Manager.WithAddonUI);
//   - its authors, always: they wrote it. An author is an admin of the
//     add-on's workspace by a membership row of their own; an organization
//     admin, who is admin of every workspace without one, is not an author
//     of every add-on, and approves like anyone else;
//   - a development add-on (asked for for an App Studio sandbox,
//     AddonRequestStageLabel) runs for its authors alone, and cannot be
//     approved: it is rebuilt all the time;
//   - anyone else who may see the workspace's binding, once an admin of the
//     workspace approved the build the hub serves now: the digest of main.js
//     is stored on the binding (AddonBinding spec.ui), and a new build has
//     another digest and needs another approval.
//
// A member of two organizations runs one organization's approved add-on
// with access that reaches the other too: the console holds one session.
// That is known and accepted while the platform switch is off by default.

// addonUIStatus is the caller's access to the micro-frontend of the add-on
// the workspace has bound. nil for a core add-on, which the console always
// loads, and for an add-on without a micro-frontend.
func (m *Manager) addonUIStatus(ctx context.Context, req *resource.Request, binding *extensionsv1alpha1.AddonBinding) (*extensionsv1alpha1.AddonBindingUIStatus, error) {
	org, ws, name := req.Scope.Org, req.Scope.Workspace, binding.Name
	if !kcp.IsAddonWorkspace(name) {
		return nil, nil
	}
	addon, published, err := m.publishedAddon(ctx, org, name)
	if err != nil {
		return nil, err
	}
	if !published || addon.Spec.UI == nil {
		return nil, nil
	}
	status := &extensionsv1alpha1.AddonBindingUIStatus{Author: isAddonAuthor(req, org, name)}
	if m.ui == nil {
		status.Access = extensionsv1alpha1.AddonUIAccessDisabled
		status.Message = "This platform does not open the pages of organizations' own add-ons."
		return status, nil
	}
	logger := klog.FromContext(ctx).WithValues("organization", org, "addon", name)
	dev, err := m.ops.IsDevelopmentAddon(ctx, org, name)
	if err != nil {
		logger.Error(err, "Reading whether an add-on is a development add-on")
		status.Access = extensionsv1alpha1.AddonUIAccessUnavailable
		status.Message = "The hub could not read how this add-on was asked for. Try again in a moment."
		return status, nil
	}
	status.Development = dev
	if dev && !status.Author {
		status.Access = extensionsv1alpha1.AddonUIAccessAuthorsOnly
		status.Message = "This add-on is in development: its pages open only for its authors."
		return status, nil
	}
	bundle, err := m.ui.Bundle(ctx, org, name)
	if err != nil || bundle == nil {
		if err != nil {
			logger.Error(err, "Reading an add-on's micro-frontend")
		}
		status.Access = extensionsv1alpha1.AddonUIAccessUnavailable
		if dev {
			status.Message = "This development add-on's server is currently unavailable — it may be rebuilding or restarting."
		} else {
			status.Message = "The hub could not read this add-on's pages from its server. Is the add-on running?"
		}
		return status, nil
	}
	status.Digest = bundle.Digest
	approved := ""
	if binding.Spec.UI != nil {
		approved = binding.Spec.UI.ApprovedDigest
	}
	status.CanApprove = !dev && approved != bundle.Digest && req.WorkspaceRole(org, ws) == tenancyv1alpha1.MembershipRoleAdmin
	switch {
	case status.Author || (!dev && approved == bundle.Digest):
		script, err := m.ui.ScriptPath(ctx, org, name, bundle.Digest)
		if err != nil {
			logger.Error(err, "Issuing an add-on script address")
			status.Access = extensionsv1alpha1.AddonUIAccessUnavailable
			status.Message = "The hub could not open this add-on's pages. Try again in a moment."
			return status, nil
		}
		status.Access, status.Script = extensionsv1alpha1.AddonUIAccessAllowed, script
	case approved != "":
		status.Access = extensionsv1alpha1.AddonUIAccessApprovalRequired
		status.Message = "This add-on has changed since a workspace admin approved its pages. An admin has to approve the new version."
	default:
		status.Access = extensionsv1alpha1.AddonUIAccessApprovalRequired
		status.Message = "A workspace admin has to approve this add-on's pages before they open here."
	}
	return status, nil
}

// isAddonAuthor reports whether the caller is an author of the add-on name
// of org: an admin of its workspace by a membership of their own.
func isAddonAuthor(req *resource.Request, org, name string) bool {
	for _, e := range req.Rows {
		if e.OrgUUID == org && e.WorkspaceUUID == name && e.Role == tenancyv1alpha1.MembershipRoleAdmin {
			return true
		}
	}
	return false
}

// updateAddonBinding changes the one thing of an AddonBinding that is the
// workspace's to decide: the approval of the add-on's micro-frontend
// (spec.ui.approvedDigest). Everything else in the update is ignored. Only a
// workspace admin approves, only the build the hub serves now, and never a
// core add-on's (it needs none) or a development add-on's (it runs for its
// authors alone). An empty digest withdraws the approval.
func (m *Manager) updateAddonBinding(ctx context.Context, req *resource.Request, name string, modify func(runtime.Object) (runtime.Object, error)) (runtime.Object, error) {
	role, err := requireTeamWorkspace(req, addonBindingsResource)
	if err != nil {
		return nil, err
	}
	current, err := m.getAddonBinding(ctx, req, name)
	if err != nil {
		return nil, err
	}
	modified, err := modify(current.DeepCopyObject())
	if err != nil {
		return nil, err
	}
	digest, approved := "", ""
	if ui := modified.(*extensionsv1alpha1.AddonBinding).Spec.UI; ui != nil {
		digest = ui.ApprovedDigest
	}
	if ui := current.(*extensionsv1alpha1.AddonBinding).Spec.UI; ui != nil {
		approved = ui.ApprovedDigest
	}
	if digest == approved {
		return current, nil
	}
	if role != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, resource.Forbidden(addonBindingsResource, name, "only a workspace admin may approve an add-on's pages")
	}
	org, ws := req.Scope.Org, req.Scope.Workspace
	if !kcp.IsAddonWorkspace(name) {
		return nil, apierrors.NewBadRequest("a core add-on's pages need no approval")
	}
	if digest != "" {
		if m.ui == nil {
			return nil, apierrors.NewBadRequest("this platform does not open the pages of organizations' own add-ons")
		}
		dev, err := m.ops.IsDevelopmentAddon(ctx, org, name)
		if err != nil {
			return nil, err
		}
		if dev {
			return nil, apierrors.NewBadRequest("this is a development add-on: its pages open only for its authors, and cannot be approved for a workspace")
		}
		bundle, err := m.ui.Bundle(ctx, org, name)
		if err != nil {
			return nil, apierrors.NewServiceUnavailable(fmt.Sprintf("the hub could not read the add-on's pages: %v", err))
		}
		if bundle == nil {
			return nil, apierrors.NewBadRequest("the add-on has no pages to approve")
		}
		if bundle.Digest != digest {
			return nil, apierrors.NewConflict(addonBindingsResource, name,
				fmt.Errorf("the add-on's pages changed since %s was shown; review the new version (%s)", digest, bundle.Digest))
		}
	}
	if err := m.ops.SetAddonUIApproval(ctx, org, ws, name, digest, req.User); err != nil {
		return nil, err
	}
	return m.getAddonBinding(ctx, req, name)
}
