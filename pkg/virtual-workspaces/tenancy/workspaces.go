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
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

var workspacesResource = tenancyv1alpha1.Resource("workspaces")

// workspaces serves the workspaces of one organization, addressed through
// /clusters/<organization>:
//
//	list    an organization admin sees all of them, a member the ones they
//	        belong to
//	get     one the caller has access to
//	create  a new team workspace; the caller becomes its admin. Subject to
//	        the organization's workspace-creation policy. With
//	        RequestIDAnnotation a retried create returns the workspace the
//	        first attempt asked for
//	update  the display name (workspace admin)
//	delete  the workspace and everything in it (workspace admin)
//
// A Workspace is stored next to its Organization (see
// tenancyv1alpha1.Workspace); the hub's controllers make its kcp workspace and
// the access to it. An add-on workspace is listed here like any other, but it
// is asked for, named and deleted through its Request in the extensions API.
func (m *Manager) workspaces() *resource.Storage {
	return m.newStorage(workspacesResource, "workspace",
		func() runtime.Object { return &tenancyv1alpha1.Workspace{} },
		func() runtime.Object { return &tenancyv1alpha1.WorkspaceList{} },
		[]resource.Column{
			{Name: "Display Name", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Spec.DisplayName }},
			{Name: "Type", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Spec.Type }},
			{Name: "Phase", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Status.Phase }},
			{Name: "Cluster", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Workspace).Status.ClusterName }},
			{Name: "Role", Value: func(o runtime.Object) string {
				return o.(*tenancyv1alpha1.Workspace).Annotations[tenancyv1alpha1.CallerRoleAnnotation]
			}},
		},
		resource.Operations{
			List:   m.listWorkspaces,
			Get:    m.getWorkspace,
			Create: m.createWorkspace,
			Update: m.updateWorkspace,
			Delete: m.deleteWorkspace,
		})
}

// servedWorkspace is the stored Workspace as a tenant sees it: what it is
// and how far it got, with the caller's role. Its cluster is withheld until
// it is Ready, so a client shows it but does not enter.
func servedWorkspace(ws *tenancyv1alpha1.Workspace, role string) *tenancyv1alpha1.Workspace {
	out := &tenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{
			Name:              ws.Name,
			UID:               ws.UID,
			ResourceVersion:   ws.ResourceVersion,
			CreationTimestamp: ws.CreationTimestamp,
			Annotations:       map[string]string{tenancyv1alpha1.CallerRoleAnnotation: role},
		},
		Spec: tenancyv1alpha1.WorkspaceSpec{
			DisplayName: ws.Spec.DisplayName,
			Type:        ws.Spec.Type,
			Navigation:  ws.Spec.Navigation.DeepCopy(),
		},
		Status: tenancyv1alpha1.WorkspaceStatus{Phase: ws.Status.Phase, Message: ws.Status.Message},
	}
	if out.Spec.Type == "" {
		out.Spec.Type = tenancyv1alpha1.WorkspaceTypeTeam
		if kcp.IsAddonWorkspace(ws.Name) {
			out.Spec.Type = tenancyv1alpha1.WorkspaceTypeAddon
		}
	}
	if out.Status.Phase == "" {
		out.Status.Phase = tenancyv1alpha1.WorkspacePhaseProvisioning
	}
	if out.Status.Phase == tenancyv1alpha1.WorkspacePhaseReady {
		out.Status.ClusterName = ws.Status.ClusterName
	}
	return out
}

// storedWorkspace reads the Workspace name of organization org. One of
// another organization, or being deleted, is not there.
func (m *Manager) storedWorkspace(ctx context.Context, org, name string) (*tenancyv1alpha1.Workspace, error) {
	ws, err := m.client.Workspaces().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if ws.Spec.Organization != org || ws.DeletionTimestamp != nil {
		return nil, apierrors.NewNotFound(workspacesResource, name)
	}
	return ws, nil
}

// storedWorkspaces lists the live Workspaces of organization org.
func (m *Manager) storedWorkspaces(ctx context.Context, org string) ([]tenancyv1alpha1.Workspace, error) {
	list, err := m.client.Workspaces().List(ctx, metav1.ListOptions{LabelSelector: tenancyv1alpha1.MembershipOrganizationLabel + "=" + org})
	if err != nil {
		return nil, err
	}
	out := list.Items[:0]
	for _, ws := range list.Items {
		if ws.Spec.Organization == org && ws.DeletionTimestamp == nil {
			out = append(out, ws)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *Manager) listWorkspaces(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if err := req.RequireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	orgName := req.Scope.Org
	if !req.InOrg(orgName) {
		return nil, resource.Forbidden(workspacesResource, "", "you are not a member of this organization")
	}
	stored, err := m.storedWorkspaces(ctx, orgName)
	if err != nil {
		return nil, err
	}
	// An organization admin sees every workspace; a member the ones they
	// hold a role in.
	out := &tenancyv1alpha1.WorkspaceList{Items: []tenancyv1alpha1.Workspace{}}
	for i := range stored {
		if role := req.WorkspaceRole(orgName, stored[i].Name); role != "" {
			out.Items = append(out.Items, *servedWorkspace(&stored[i], role))
		}
	}
	return out, nil
}

// OrganizationWorkspaces returns every workspace of the organization orgName
// as this virtual workspace serves it, without a caller's role: the platform's
// view, for the management virtual workspace.
func (m *Manager) OrganizationWorkspaces(ctx context.Context, orgName string) (*tenancyv1alpha1.WorkspaceList, error) {
	if _, err := m.client.Organizations().Get(ctx, orgName, metav1.GetOptions{}); err != nil {
		return nil, err
	}
	stored, err := m.storedWorkspaces(ctx, orgName)
	if err != nil {
		return nil, err
	}
	out := &tenancyv1alpha1.WorkspaceList{Items: []tenancyv1alpha1.Workspace{}}
	for i := range stored {
		ws := servedWorkspace(&stored[i], "")
		delete(ws.Annotations, tenancyv1alpha1.CallerRoleAnnotation)
		out.Items = append(out.Items, *ws)
	}
	return out, nil
}

func (m *Manager) getWorkspace(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
	if err := req.RequireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	role := req.WorkspaceRole(req.Scope.Org, name)
	if role == "" {
		return nil, resource.Forbidden(workspacesResource, name, "you are not a member of this workspace")
	}
	ws, err := m.storedWorkspace(ctx, req.Scope.Org, name)
	if err != nil {
		return nil, err
	}
	return servedWorkspace(ws, role), nil
}

// workspaceNameForRequest is the workspace a caller's request ID resolves to
// in an organization.
func workspaceNameForRequest(user, org string, id uuid.UUID) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("railgrid:workspace-create:"+user+":"+org+":"+id.String())).String()
}

// parseRequestID validates a client's RequestIDAnnotation: a version 7 UUID
// minted recently. "" means none was given.
func parseRequestID(value string) (uuid.UUID, bool, error) {
	if value == "" {
		return uuid.UUID{}, false, nil
	}
	id, err := uuid.Parse(value)
	if err != nil || id.Version() != 7 || id.String() != value {
		return uuid.UUID{}, false, apierrors.NewBadRequest(tenancyv1alpha1.RequestIDAnnotation + " must be a version 7 UUID")
	}
	// The key resolves to a deterministic name, so it is only good for a
	// short while: a replay long after the object was deleted must not
	// recreate it under the same name.
	if !requestIDFresh(id, time.Now()) {
		return uuid.UUID{}, false, apierrors.NewBadRequest(tenancyv1alpha1.RequestIDAnnotation + " has expired; start a new request")
	}
	return id, true, nil
}

// NewWorkspace is the stored Workspace name of org that creator asks for.
func NewWorkspace(org *tenancyv1alpha1.Organization, name, creator, displayName, workspaceType string) *tenancyv1alpha1.Workspace {
	return &tenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Labels:          map[string]string{tenancyv1alpha1.MembershipOrganizationLabel: org.Name},
			OwnerReferences: []metav1.OwnerReference{ownerReference(org, "Organization")},
		},
		Spec: tenancyv1alpha1.WorkspaceSpec{
			DisplayName:  displayName,
			Type:         workspaceType,
			Organization: org.Name,
			Creator:      creator,
		},
	}
}

// StoreWorkspace stores the Workspace of org that creator asks for, of
// workspaceType (an add-on workspace's name takes prefix), and returns its
// name. The name is the hub's to choose. With a request ID (the value of
// RequestIDAnnotation on what the caller sent) it is derived from the ID, the
// caller and the organization, so a retried create finds the workspace the
// first attempt stored instead of storing a second one; the same ID used for
// something else is a Conflict. mutate completes the Workspace's spec, for
// what only one kind of workspace has.
func StoreWorkspace(ctx context.Context, client tenancyclient.WorkspacesGetter, org *tenancyv1alpha1.Organization, creator, displayName, workspaceType, prefix, requestID string, mutate ...func(*tenancyv1alpha1.WorkspaceSpec)) (string, error) {
	name, _, err := storeWorkspace(ctx, client, org, creator, displayName, workspaceType, prefix, requestID, mutate...)
	return name, err
}

func storeWorkspace(ctx context.Context, client tenancyclient.WorkspacesGetter, org *tenancyv1alpha1.Organization, creator, displayName, workspaceType, prefix, requestID string, mutate ...func(*tenancyv1alpha1.WorkspaceSpec)) (string, bool, error) {
	id, replayable, err := parseRequestID(requestID)
	if err != nil {
		return "", false, err
	}
	name := prefix + uuid.NewString()
	if replayable {
		name = prefix + workspaceNameForRequest(creator, org.Name, id)
	}
	desired := NewWorkspace(org, name, creator, displayName, workspaceType)
	for _, m := range mutate {
		m(&desired.Spec)
	}
	_, err = client.Workspaces().Create(ctx, desired, metav1.CreateOptions{})
	if err == nil {
		return name, true, nil
	}
	if !apierrors.IsAlreadyExists(err) || !replayable {
		return "", false, err
	}
	existing, err := client.Workspaces().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", false, err
	}
	if !equality.Semantic.DeepEqual(existing.Spec, desired.Spec) || existing.DeletionTimestamp != nil {
		return "", false, apierrors.NewConflict(workspacesResource, name, errors.New("this request ID was already used for a different workspace"))
	}
	return name, false, nil
}

// Refused returns, for a stored Workspace kcp refused, the error its creator
// is told, and deletes it: a refused workspace is not kept, since its creator
// is no member of it yet and could neither see nor delete it. It returns nil
// for a Workspace that is not Failed.
func Refused(ctx context.Context, client tenancyclient.WorkspacesGetter, ws *tenancyv1alpha1.Workspace) error {
	if ws.Status.Phase != tenancyv1alpha1.WorkspacePhaseFailed {
		return nil
	}
	uid := ws.UID
	if err := client.Workspaces().Delete(ctx, ws.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
		klog.FromContext(ctx).Error(err, "Removing a refused workspace", "organization", ws.Spec.Organization, "workspace", ws.Name)
	}
	if limited := PlanLimitReached(ws.Status.Message); limited != nil {
		return limited
	}
	return apierrors.NewInternalError(fmt.Errorf("the workspace was refused: %s", ws.Status.Message))
}

// WorkspaceSettled reports whether the hub is done with a Workspace it was
// asked for: Ready, with its creator's access in the index, or Failed.
func (m *Manager) WorkspaceSettled(ctx context.Context, ws *tenancyv1alpha1.Workspace, creatorIsOrgAdmin bool) bool {
	switch ws.Status.Phase {
	case tenancyv1alpha1.WorkspacePhaseFailed:
		return true
	case tenancyv1alpha1.WorkspacePhaseReady:
		if creatorIsOrgAdmin {
			return true
		}
		idx, err := m.client.UserMembershipIndices().Get(ctx, ws.Spec.Creator, metav1.GetOptions{})
		return err == nil && hasRow(idx.Spec.Entries, ws.Spec.Organization, ws.Name, "")
	}
	return false
}

// createWorkspace stores a team workspace with the caller as its creator and
// waits, reading only, until the hub has provisioned it and made the caller
// its admin. A workspace the organization's plan refuses is removed again and
// the refusal returned. The name is the hub's to choose.
func (m *Manager) createWorkspace(ctx context.Context, req *resource.Request, obj runtime.Object) (runtime.Object, error) {
	if err := req.RequireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	orgName := req.Scope.Org
	orgRole := req.OrgRole(orgName)
	if orgRole == "" {
		return nil, resource.Forbidden(workspacesResource, "", "you are not a member of this organization")
	}
	in := obj.(*tenancyv1alpha1.Workspace)
	if in.Spec.DisplayName == "" {
		return nil, apierrors.NewBadRequest("spec.displayName is required")
	}
	if in.Spec.Type != "" && in.Spec.Type != tenancyv1alpha1.WorkspaceTypeTeam {
		return nil, apierrors.NewBadRequest("only Team workspaces are created here; an add-on workspace comes from an add-on request")
	}
	org, err := m.liveOrganization(ctx, orgName)
	if err != nil {
		return nil, err
	}
	if org.Spec.WorkspaceCreation == tenancyv1alpha1.WorkspaceCreationAdmin && orgRole != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, resource.Forbidden(workspacesResource, "", "this organization restricts workspace creation to admins")
	}
	name, created, err := storeWorkspace(ctx, m.client, org, req.User, in.Spec.DisplayName, tenancyv1alpha1.WorkspaceTypeTeam, "", in.Annotations[tenancyv1alpha1.RequestIDAnnotation])
	if err != nil {
		return nil, err
	}
	isAdmin := orgRole == tenancyv1alpha1.MembershipRoleAdmin
	ws, err := AwaitWorkspace(ctx, m.client, name, m.awaitBudget, func(ws *tenancyv1alpha1.Workspace) bool {
		return m.WorkspaceSettled(ctx, ws, isAdmin)
	})
	if err != nil {
		return nil, err
	}
	if err := Refused(ctx, m.client, ws); err != nil {
		return nil, err
	}
	if created && m.telemetry != nil {
		m.telemetry.Record(ctx, "workspace_created", nil)
	}
	m.invalidateClusterIndex()
	return servedWorkspace(ws, tenancyv1alpha1.MembershipRoleAdmin), nil
}

const (
	maxNavSections        = 24
	maxNavItems           = 64
	maxNavSectionIDLen    = 64
	maxNavSectionLabelLen = 40
	maxNavItemIDLen       = 128
)

var (
	navSectionIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	navItemIDPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9:-]*$`)
	reservedNavItemIDs  = map[string]bool{
		"home":           true,
		"agents:threads": true,
		"catalog":        true,
	}
)

func validateWorkspaceNavigation(nav *tenancyv1alpha1.WorkspaceNavigation) (*tenancyv1alpha1.WorkspaceNavigation, error) {
	if nav == nil {
		return nil, nil
	}
	if len(nav.Sections) > maxNavSections {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("spec.navigation.sections may contain at most %d sections", maxNavSections))
	}
	if len(nav.Overflow) > maxNavItems {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("spec.navigation.overflow may contain at most %d items", maxNavItems))
	}

	seenSections := make(map[string]bool, len(nav.Sections))
	seenItems := make(map[string]bool)

	validateItem := func(raw, location string) (string, error) {
		item := strings.TrimSpace(raw)
		if item == "" {
			return "", apierrors.NewBadRequest(fmt.Sprintf("%s contains an empty item id", location))
		}
		if len(item) > maxNavItemIDLen {
			return "", apierrors.NewBadRequest(fmt.Sprintf("%s item id %q exceeds %d characters", location, item, maxNavItemIDLen))
		}
		if !navItemIDPattern.MatchString(item) {
			return "", apierrors.NewBadRequest(fmt.Sprintf("%s item id %q is invalid", location, item))
		}
		if reservedNavItemIDs[item] {
			return "", apierrors.NewBadRequest(fmt.Sprintf("%s item id %q is anchored and cannot be moved", location, item))
		}
		if seenItems[item] {
			return "", apierrors.NewBadRequest(fmt.Sprintf("spec.navigation contains duplicate item id %q", item))
		}
		seenItems[item] = true
		return item, nil
	}

	var sections []tenancyv1alpha1.WorkspaceNavSection
	for i, sec := range nav.Sections {
		id := strings.TrimSpace(sec.ID)
		if id == "" {
			return nil, apierrors.NewBadRequest(fmt.Sprintf("spec.navigation.sections[%d].id is required", i))
		}
		if len(id) > maxNavSectionIDLen || !navSectionIDPattern.MatchString(id) {
			return nil, apierrors.NewBadRequest(fmt.Sprintf("spec.navigation.sections[%d].id %q is invalid", i, id))
		}
		if seenSections[id] {
			return nil, apierrors.NewBadRequest(fmt.Sprintf("spec.navigation.sections contains duplicate id %q", id))
		}
		seenSections[id] = true

		label := strings.TrimSpace(sec.Label)
		if label == "" {
			return nil, apierrors.NewBadRequest(fmt.Sprintf("spec.navigation.sections[%d].label is required", i))
		}
		if utf8.RuneCountInString(label) > maxNavSectionLabelLen {
			return nil, apierrors.NewBadRequest(fmt.Sprintf("spec.navigation.sections[%d].label exceeds %d characters", i, maxNavSectionLabelLen))
		}
		if len(sec.Items) > maxNavItems {
			return nil, apierrors.NewBadRequest(fmt.Sprintf("spec.navigation.sections[%d].items may contain at most %d items", i, maxNavItems))
		}

		var items []string
		for _, rawItem := range sec.Items {
			item, err := validateItem(rawItem, fmt.Sprintf("spec.navigation.sections[%d].items", i))
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		sections = append(sections, tenancyv1alpha1.WorkspaceNavSection{
			ID:    id,
			Label: label,
			Items: items,
		})
	}

	var overflow []string
	for _, rawItem := range nav.Overflow {
		item, err := validateItem(rawItem, "spec.navigation.overflow")
		if err != nil {
			return nil, err
		}
		overflow = append(overflow, item)
	}

	return &tenancyv1alpha1.WorkspaceNavigation{
		Sections: sections,
		Overflow: overflow,
	}, nil
}

func (m *Manager) updateWorkspace(ctx context.Context, req *resource.Request, name string, modify func(runtime.Object) (runtime.Object, error)) (runtime.Object, error) {
	if err := req.RequireOrgScope(workspacesResource); err != nil {
		return nil, err
	}
	orgName := req.Scope.Org
	if req.WorkspaceRole(orgName, name) != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, resource.Forbidden(workspacesResource, name, "only a workspace admin may change it")
	}
	if kcp.IsAddonWorkspace(name) {
		return nil, apierrors.NewBadRequest("an add-on workspace is named by its add-on request")
	}
	var updated *tenancyv1alpha1.Workspace
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		ws, err := m.storedWorkspace(ctx, orgName, name)
		if err != nil {
			return err
		}
		modified, err := modify(servedWorkspace(ws, tenancyv1alpha1.MembershipRoleAdmin))
		if err != nil {
			return err
		}
		modifiedSpec := modified.(*tenancyv1alpha1.Workspace).Spec
		displayName := modifiedSpec.DisplayName
		if displayName == "" {
			return apierrors.NewBadRequest("spec.displayName is required")
		}
		navigation, err := validateWorkspaceNavigation(modifiedSpec.Navigation)
		if err != nil {
			return err
		}
		if ws.Spec.DisplayName == displayName && equality.Semantic.DeepEqual(ws.Spec.Navigation, navigation) {
			updated = ws
			return nil
		}
		ws.Spec.DisplayName = displayName
		ws.Spec.Navigation = navigation.DeepCopy()
		updated, err = m.client.Workspaces().Update(ctx, ws, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return nil, err
	}
	return servedWorkspace(updated, tenancyv1alpha1.MembershipRoleAdmin), nil
}

// deleteWorkspace deletes a team workspace. It is gone for its members at
// once; the hub removes the kcp workspace and everything in it.
func (m *Manager) deleteWorkspace(ctx context.Context, req *resource.Request, name string) error {
	if err := req.RequireOrgScope(workspacesResource); err != nil {
		return err
	}
	orgName := req.Scope.Org
	if req.WorkspaceRole(orgName, name) != tenancyv1alpha1.MembershipRoleAdmin {
		return resource.Forbidden(workspacesResource, name, "only a workspace admin may delete it")
	}
	if kcp.IsAddonWorkspace(name) {
		return apierrors.NewBadRequest("an add-on workspace is deleted by deleting its add-on request")
	}
	ws, err := m.storedWorkspace(ctx, orgName, name)
	if err != nil {
		return err
	}
	uid := ws.UID
	if err := m.client.Workspaces().Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	m.invalidateClusterIndex()
	return nil
}
