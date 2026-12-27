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

package management

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

var (
	organizationsResource = tenancyv1alpha1.Resource("organizations")
	workspacesResource    = tenancyv1alpha1.Resource("workspaces")
	usersResource         = tenancyv1alpha1.Resource("users")
	addonsResource        = extensionsv1alpha1.Resource("addons")
)

// addonReadConcurrency bounds how many organizations the add-on list reads at
// once. There is no platform-wide index of add-ons: each organization's
// add-on workspaces are listed, and the Addon in each read, from kcp.
const addonReadConcurrency = 8

// invitedUserLabel marks a pending User created for an email invitation before
// the person signs in for the first time (cleared on adoption in oidc.go).
const invitedUserLabel = "tenants.railgrid.ai/invited"

func (h *Handler) newStorage(gr schema.GroupResource, singular string, newObj, newList func() runtime.Object, columns []resource.Column, ops resource.Operations) *resource.Storage {
	return resource.NewStorage(h.begin, gr, singular, newObj, newList, columns, ops)
}

// organizations serves every Organization, personal ones included, as
// stored. Addressed without a scope; get and list.
func (h *Handler) organizations() *resource.Storage {
	return h.newStorage(organizationsResource, "organization",
		func() runtime.Object { return &tenancyv1alpha1.Organization{} },
		func() runtime.Object { return &tenancyv1alpha1.OrganizationList{} },
		[]resource.Column{
			{Name: "Display Name", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Organization).Spec.DisplayName }},
			{Name: "Personal", Value: func(o runtime.Object) string {
				return strconv.FormatBool(o.(*tenancyv1alpha1.Organization).Spec.Personal)
			}},
			{Name: "Creator", Value: func(o runtime.Object) string {
				return o.(*tenancyv1alpha1.Organization).Labels[tenancyv1alpha1.OrganizationCreatorLabel]
			}},
		},
		resource.Operations{
			List: func(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
				if err := requireNoScope(req, organizationsResource); err != nil {
					return nil, err
				}
				list, err := h.client.Organizations().List(ctx, metav1.ListOptions{})
				if err != nil {
					return nil, err
				}
				out := &tenancyv1alpha1.OrganizationList{ListMeta: metav1.ListMeta{ResourceVersion: list.ResourceVersion}, Items: make([]tenancyv1alpha1.Organization, 0, len(list.Items))}
				for i := range list.Items {
					out.Items = append(out.Items, *servedOrganization(&list.Items[i]))
				}
				return out, nil
			},
			Get: func(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
				if err := requireNoScope(req, organizationsResource); err != nil {
					return nil, err
				}
				org, err := h.client.Organizations().Get(ctx, name, metav1.GetOptions{})
				if err != nil {
					return nil, err
				}
				return servedOrganization(org), nil
			},
		})
}

func servedOrganization(org *tenancyv1alpha1.Organization) *tenancyv1alpha1.Organization {
	out := org.DeepCopy()
	out.ManagedFields = nil
	return out
}

// workspaceList serves every workspace of one organization, addressed
// through /clusters/<organization>, exactly as the tenancy virtual workspace
// serves them but without a caller's role. List only.
func (h *Handler) workspaceList() *resource.Storage {
	return h.newStorage(workspacesResource, "workspace",
		func() runtime.Object { return &tenancyv1alpha1.Workspace{} },
		func() runtime.Object { return &tenancyv1alpha1.WorkspaceList{} },
		[]resource.Column{
			{Name: "Display Name", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Spec.DisplayName }},
			{Name: "Type", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Spec.Type }},
			{Name: "Phase", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Status.Phase }},
			{Name: "Cluster", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Status.ClusterName }},
		},
		resource.Operations{
			List: func(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
				if err := requireOrgScope(req, workspacesResource); err != nil {
					return nil, err
				}
				return h.workspaces.OrganizationWorkspaces(ctx, req.Scope.Org)
			},
		})
}

// users serves every User, addressed without a scope; get, list and delete.
// What is served is a projection: never the identity-provider links, which
// hold the User's tokens.
func (h *Handler) users() *resource.Storage {
	return h.newStorage(usersResource, "user",
		func() runtime.Object { return &tenancyv1alpha1.User{} },
		func() runtime.Object { return &tenancyv1alpha1.UserList{} },
		[]resource.Column{
			{Name: "Email", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.User).Spec.Email }},
			{Name: "Display Name", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.User).Spec.Name }},
			{Name: "Identity", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.User).Spec.RBACIdentity }},
			{Name: "Active", Value: func(o runtime.Object) string { return strconv.FormatBool(o.(*tenancyv1alpha1.User).Status.Active) }},
			{Name: "Personal Org", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.User).Status.PersonalOrg }},
		},
		resource.Operations{
			List: func(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
				if err := requireNoScope(req, usersResource); err != nil {
					return nil, err
				}
				list, err := h.client.Users().List(ctx, metav1.ListOptions{})
				if err != nil {
					return nil, err
				}
				out := &tenancyv1alpha1.UserList{ListMeta: metav1.ListMeta{ResourceVersion: list.ResourceVersion}, Items: make([]tenancyv1alpha1.User, 0, len(list.Items))}
				for i := range list.Items {
					out.Items = append(out.Items, *h.servedUser(&list.Items[i]))
				}
				return out, nil
			},
			Get: func(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
				if err := requireNoScope(req, usersResource); err != nil {
					return nil, err
				}
				u, err := h.client.Users().Get(ctx, name, metav1.GetOptions{})
				if err != nil {
					return nil, err
				}
				return h.servedUser(u), nil
			},
			Delete: h.deleteUser,
		})
}

// servedUser is the User as a manager sees it. Fields are copied one by one,
// so a field added to the User later is not served until it is named here.
func (h *Handler) servedUser(u *tenancyv1alpha1.User) *tenancyv1alpha1.User {
	out := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: u.Name, CreationTimestamp: u.CreationTimestamp},
		Spec: tenancyv1alpha1.UserSpec{
			Email:        u.Spec.Email,
			Name:         u.Spec.Name,
			RBACIdentity: u.Spec.RBACIdentity,
		},
		Status: tenancyv1alpha1.UserStatus{
			Active:      u.Status.Active,
			PersonalOrg: u.Status.PersonalOrg,
		},
	}
	if u.DeletionTimestamp != nil {
		out.DeletionTimestamp = u.DeletionTimestamp.DeepCopy()
	}
	if h.isManagerUser(u) {
		out.Annotations = map[string]string{ManagerAnnotation: "true"}
	}
	if u.Spec.Quota != nil {
		out.Spec.Quota = u.Spec.Quota.DeepCopy()
	}
	if u.Status.LastLogin != nil {
		out.Status.LastLogin = u.Status.LastLogin.DeepCopy()
	}
	return out
}

// deleteUser initiates asynchronous deletion of a User after verifying that it
// is not a platform manager, not the sole live admin of any live shared
// organization, and does not have an active personal-org subscription.
func (h *Handler) deleteUser(ctx context.Context, req *resource.Request, name string) error {
	if err := requireNoScope(req, usersResource); err != nil {
		return err
	}
	target, err := h.client.Users().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if target.DeletionTimestamp != nil {
		return nil
	}

	if target.Name == req.User || h.isManagerUser(target) {
		return apierrors.NewForbidden(usersResource, target.Name, errors.New("platform manager accounts cannot be deleted here"))
	}

	if err := h.checkSoleAdminSharedOrgs(ctx, target); err != nil {
		return err
	}
	if err := h.checkPersonalOrgSubscription(ctx, target); err != nil {
		return err
	}

	uid := target.UID
	if err := h.client.Users().Delete(ctx, target.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}

	klog.FromContext(ctx).Info("Manager deleted user",
		"manager", req.User,
		"user", target.Name,
		"email", target.Spec.Email,
		"personalOrg", target.Status.PersonalOrg,
	)
	return nil
}

func (h *Handler) checkSoleAdminSharedOrgs(ctx context.Context, target *tenancyv1alpha1.User) error {
	memberships, err := h.client.Memberships().List(ctx, metav1.ListOptions{
		LabelSelector: tenancyv1alpha1.MembershipUserLabel + "=" + target.Name,
	})
	if err != nil {
		return err
	}

	seen := map[string]struct{}{}
	var blocking []string
	for i := range memberships.Items {
		m := &memberships.Items[i]
		if m.DeletionTimestamp != nil ||
			m.Spec.Scope != tenancyv1alpha1.MembershipScopeOrg ||
			m.Spec.Workspace != "" ||
			m.Spec.Role != tenancyv1alpha1.MembershipRoleAdmin {
			continue
		}
		orgName := m.Spec.Organization
		if orgName == "" {
			continue
		}
		if _, dup := seen[orgName]; dup {
			continue
		}
		seen[orgName] = struct{}{}

		org, err := h.client.Organizations().Get(ctx, orgName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if org.DeletionTimestamp != nil || org.Spec.Personal {
			continue
		}

		hasCoAdmin, err := h.orgHasOtherLiveAdmin(ctx, org.Name, target.Name)
		if err != nil {
			return err
		}
		if !hasCoAdmin {
			label := strings.TrimSpace(org.Spec.DisplayName)
			if label == "" {
				label = org.Name
			}
			blocking = append(blocking, label)
		}
	}

	if len(blocking) == 0 {
		return nil
	}
	sort.Strings(blocking)
	if len(blocking) == 1 {
		return apierrors.NewConflict(usersResource, target.Name, fmt.Errorf("user is the sole admin of organization %q; add another admin or delete the organization first", blocking[0]))
	}
	quoted := make([]string, len(blocking))
	for i, name := range blocking {
		quoted[i] = strconv.Quote(name)
	}
	return apierrors.NewConflict(usersResource, target.Name, fmt.Errorf("user is the sole admin of organizations %s; add another admin or delete the organizations first", strings.Join(quoted, ", ")))
}

func (h *Handler) orgHasOtherLiveAdmin(ctx context.Context, orgName, excludeUser string) (bool, error) {
	orgMemberships, err := h.client.Memberships().List(ctx, metav1.ListOptions{
		LabelSelector: tenancyv1alpha1.MembershipOrganizationLabel + "=" + orgName,
	})
	if err != nil {
		return false, err
	}
	for i := range orgMemberships.Items {
		m := &orgMemberships.Items[i]
		if m.DeletionTimestamp != nil ||
			m.Spec.User == "" ||
			m.Spec.User == excludeUser ||
			m.Spec.Scope != tenancyv1alpha1.MembershipScopeOrg ||
			m.Spec.Workspace != "" ||
			m.Spec.Role != tenancyv1alpha1.MembershipRoleAdmin {
			continue
		}
		coAdmin, err := h.client.Users().Get(ctx, m.Spec.User, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		if coAdmin.DeletionTimestamp == nil && coAdmin.Labels[invitedUserLabel] == "" {
			return true, nil
		}
	}
	return false, nil
}

func (h *Handler) checkPersonalOrgSubscription(ctx context.Context, target *tenancyv1alpha1.User) error {
	if h.billing == nil || target.Status.PersonalOrg == "" {
		return nil
	}
	status, err := h.billing.SubscriptionStatus(ctx, target.Status.PersonalOrg)
	if err != nil {
		return apierrors.NewInternalError(fmt.Errorf("checking billing for personal organization %s: %w", target.Status.PersonalOrg, err))
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "canceled", "incomplete_expired":
		return nil
	default:
		return apierrors.NewConflict(usersResource, target.Name, fmt.Errorf("user's personal organization has an active subscription (status %q); cancel the subscription before deleting the user", status))
	}
}

// addons serves every Addon on the platform: the core add-ons, then each
// organization's own, drafts included. Addressed without a scope; list only.
// Names repeat across organizations, so each item says where it lives in
// OrganizationAnnotation and WorkspaceAnnotation.
func (h *Handler) addons() *resource.Storage {
	return h.newStorage(addonsResource, "addon",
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
			{Name: "Release", Value: func(o runtime.Object) string { return o.(*extensionsv1alpha1.Addon).Spec.Release }},
			{Name: "Organization", Value: func(o runtime.Object) string {
				return o.(*extensionsv1alpha1.Addon).Annotations[OrganizationAnnotation]
			}},
		},
		resource.Operations{List: h.listAddons})
}

func (h *Handler) listAddons(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if err := requireNoScope(req, addonsResource); err != nil {
		return nil, err
	}
	orgs, err := h.client.Organizations().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	out := &extensionsv1alpha1.AddonList{Items: []extensionsv1alpha1.Addon{}}
	for _, name := range h.ops.CoreAddons() {
		addon, ok, err := h.readAddon(ctx, "", name)
		if err != nil {
			return nil, err
		}
		if ok {
			out.Items = append(out.Items, *addon)
		}
	}

	// One slot per organization keeps the order of the organization list
	// whatever order the reads finish in.
	perOrg := make([][]extensionsv1alpha1.Addon, len(orgs.Items))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(addonReadConcurrency)
	for i := range orgs.Items {
		org := orgs.Items[i].Name
		group.Go(func() error {
			addons, err := h.organizationAddons(groupCtx, org)
			perOrg[i] = addons
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	for _, addons := range perOrg {
		out.Items = append(out.Items, addons...)
	}
	return out, nil
}

// organizationAddons reads the Addon of every add-on workspace of org.
func (h *Handler) organizationAddons(ctx context.Context, org string) ([]extensionsv1alpha1.Addon, error) {
	workspaces, err := h.ops.ListChildWorkspaces(ctx, org)
	if err != nil {
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			// The organization is going away.
			return nil, nil
		}
		return nil, err
	}
	var out []extensionsv1alpha1.Addon
	for _, ws := range workspaces {
		if !kcp.IsAddonWorkspace(ws) {
			continue
		}
		addon, ok, err := h.readAddon(ctx, org, ws)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, *addon)
		}
	}
	return out, nil
}

// readAddon reads the Addon of one add-on workspace, org "" for a core one,
// and marks where it lives. It reports false when there is none to read: the
// workspace is new, or going, or its authors deleted the Addon.
func (h *Handler) readAddon(ctx context.Context, org, name string) (*extensionsv1alpha1.Addon, bool, error) {
	addon, err := h.ops.GetAddon(ctx, org, name)
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	out := addon.DeepCopy()
	out.ManagedFields = nil
	// The Addon is written by the add-on's authors: where it lives is the
	// platform's to say, never theirs.
	for key := range out.Annotations {
		if strings.HasPrefix(key, annotationPrefix) {
			delete(out.Annotations, key)
		}
	}
	if org != "" {
		if out.Annotations == nil {
			out.Annotations = map[string]string{}
		}
		out.Annotations[OrganizationAnnotation] = org
		out.Annotations[WorkspaceAnnotation] = name
	}
	return out, true, nil
}
