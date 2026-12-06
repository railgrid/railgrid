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
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/tenancy/quota"
)

var organizationsResource = tenancyv1alpha1.Resource("organizations")

// organizations serves the Organizations the caller belongs to. They are
// addressed without a scope:
//
//	list    the organizations the caller is a member of
//	get     one of them
//	create  a new shared organization; the caller becomes its admin
//	update  display name and workspace-creation policy (organization admin)
//	delete  the organization and everything in it (organization admin)
func (m *Manager) organizations() *resource.Storage {
	return m.newStorage(organizationsResource, "organization",
		func() runtime.Object { return &tenancyv1alpha1.Organization{} },
		func() runtime.Object { return &tenancyv1alpha1.OrganizationList{} },
		[]resource.Column{
			{Name: "Display Name", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Organization).Spec.DisplayName }},
			{Name: "Personal", Value: func(o runtime.Object) string {
				return strconv.FormatBool(o.(*tenancyv1alpha1.Organization).Spec.Personal)
			}},
			{Name: "Role", Value: func(o runtime.Object) string {
				return o.(*tenancyv1alpha1.Organization).Annotations[tenancyv1alpha1.CallerRoleAnnotation]
			}},
		},
		resource.Operations{
			List:   m.listOrganizations,
			Get:    m.getOrganization,
			Create: m.createOrganization,
			Update: m.updateOrganization,
			Delete: m.deleteOrganization,
		})
}

// servedOrganization is the Organization as one caller sees it: the stored
// object plus that caller's role and whether its first workspace is still
// being prepared.
func servedOrganization(org *tenancyv1alpha1.Organization, role string) *tenancyv1alpha1.Organization {
	out := org.DeepCopy()
	out.ManagedFields = nil
	if out.Annotations == nil {
		out.Annotations = map[string]string{}
	}
	// Where the object is stored is the platform's business.
	delete(out.Annotations, "kcp.io/cluster")
	delete(out.Annotations, tenancyv1alpha1.RequestIDAnnotation)
	out.Annotations[tenancyv1alpha1.CallerRoleAnnotation] = role
	if initialWorkspacePending(org) {
		out.Annotations[tenancyv1alpha1.InitialWorkspacePendingAnnotation] = "true"
	}
	return out
}

// initialWorkspacePending distinguishes an organization whose first workspace
// is still being provisioned from one that simply has none.
func initialWorkspacePending(org *tenancyv1alpha1.Organization) bool {
	bootstrap := org.Annotations[tenancyv1alpha1.OrganizationBootstrapAnnotation]
	managed := org.Spec.Personal || bootstrap == tenancyv1alpha1.OrganizationBootstrapVersion
	legacyReady := org.Spec.Personal && bootstrap == "" && apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionReady)
	return managed && !legacyReady &&
		!apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized)
}

func (m *Manager) listOrganizations(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if err := req.RequireNoScope(organizationsResource); err != nil {
		return nil, err
	}
	out := &tenancyv1alpha1.OrganizationList{Items: []tenancyv1alpha1.Organization{}}
	for _, e := range req.Rows {
		if e.WorkspaceUUID != "" {
			continue
		}
		org, err := m.client.Organizations().Get(ctx, e.OrgUUID, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			// Deleted, with this row still on its way out.
			continue
		}
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, *servedOrganization(org, e.Role))
	}
	return out, nil
}

func (m *Manager) getOrganization(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
	if err := req.RequireNoScope(organizationsResource); err != nil {
		return nil, err
	}
	if !req.InOrg(name) {
		return nil, resource.Forbidden(organizationsResource, name, "you are not a member of this organization")
	}
	org, err := m.client.Organizations().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return servedOrganization(org, req.OrgRole(name)), nil
}

func validWorkspaceCreation(policy string) error {
	if policy != tenancyv1alpha1.WorkspaceCreationMembers && policy != tenancyv1alpha1.WorkspaceCreationAdmin {
		return apierrors.NewBadRequest("spec.workspaceCreation must be members or admin")
	}
	return nil
}

// createOrganization creates a shared Organization. The bootstrap controller
// provisions its workspace and makes the caller its admin; the create returns
// once that access exists, so the caller can use what they just made.
//
// The name is the hub's to choose. A client that wants a retry-safe create
// sets RequestIDAnnotation: the same caller repeating the same request gets
// the organization the first attempt made.
func (m *Manager) createOrganization(ctx context.Context, req *resource.Request, obj runtime.Object) (runtime.Object, error) {
	if err := req.RequireNoScope(organizationsResource); err != nil {
		return nil, err
	}
	in := obj.(*tenancyv1alpha1.Organization)
	if in.Spec.DisplayName == "" {
		return nil, apierrors.NewBadRequest("spec.displayName is required")
	}
	if in.Spec.Personal {
		return nil, apierrors.NewBadRequest("a personal organization is created with its account")
	}
	policy := in.Spec.WorkspaceCreation
	if policy == "" {
		policy = tenancyv1alpha1.WorkspaceCreationMembers
	}
	if err := validWorkspaceCreation(policy); err != nil {
		return nil, err
	}

	name := uuid.NewString()
	requestID := in.Annotations[tenancyv1alpha1.RequestIDAnnotation]
	if requestID != "" {
		id, err := uuid.Parse(requestID)
		if err != nil || id.Version() != 7 || id.String() != requestID {
			return nil, apierrors.NewBadRequest(tenancyv1alpha1.RequestIDAnnotation + " must be a version 7 UUID")
		}
		// The key resolves to a deterministic organization name, so it is
		// only good for a short while: a replay long after the organization
		// was deleted must not recreate it under the same name.
		if !requestIDFresh(id, time.Now()) {
			return nil, apierrors.NewBadRequest(tenancyv1alpha1.RequestIDAnnotation + " has expired; start a new request")
		}
		// Scoped to the caller, so one person's key never resolves to
		// another's organization.
		name = organizationNameForRequest(req.User, id)
	}

	// Hold the caller's create lock through the quota check and the create.
	unlock := m.orgCreate.Lock(req.User)
	if requestID != "" {
		existing, err := m.client.Organizations().Get(ctx, name, metav1.GetOptions{})
		if !apierrors.IsNotFound(err) {
			unlock()
			if err != nil {
				return nil, err
			}
			if existing.Spec.Personal || existing.Labels[tenancyv1alpha1.OrganizationCreatorLabel] != req.User ||
				existing.Spec.DisplayName != in.Spec.DisplayName || existing.Spec.WorkspaceCreation != policy {
				return nil, apierrors.NewConflict(organizationsResource, name, errors.New("this request ID was already used for a different organization"))
			}
			return m.awaitCreatedOrganization(ctx, existing.Name, req.User, true)
		}
	}
	if err := m.checkOrganizationQuota(ctx, req.User); err != nil {
		unlock()
		var exceeded *quota.QuotaExceededError
		if errors.As(err, &exceeded) {
			return nil, &apierrors.StatusError{ErrStatus: metav1.Status{
				Status: metav1.StatusFailure, Code: http.StatusConflict, Reason: "QuotaExceeded", Message: quotaMessage(exceeded),
			}}
		}
		return nil, err
	}
	created, err := m.client.Organizations().Create(ctx, &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Labels:      map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: req.User},
			Annotations: map[string]string{tenancyv1alpha1.OrganizationBootstrapAnnotation: tenancyv1alpha1.OrganizationBootstrapVersion},
		},
		Spec: tenancyv1alpha1.OrganizationSpec{DisplayName: in.Spec.DisplayName, WorkspaceCreation: policy},
	}, metav1.CreateOptions{})
	unlock()
	if err != nil {
		return nil, err
	}
	return m.awaitCreatedOrganization(ctx, created.Name, req.User, false)
}

// organizationNameForRequest is the organization a caller's request ID
// resolves to.
func organizationNameForRequest(user string, id uuid.UUID) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("railgrid:org-create:"+user+":"+id.String())).String()
}

// requestIDWindow is how long a request ID may be replayed, and how far ahead
// of the hub a client's clock may run when it mints one. It only has to cover
// a client retrying a create that timed out.
const requestIDWindow = 15 * time.Minute

// requestIDFresh reports whether a version 7 request ID may still be replayed.
func requestIDFresh(id uuid.UUID, now time.Time) bool {
	sec, nsec := id.Time().UnixTime()
	minted := time.Unix(sec, nsec)
	return minted.After(now.Add(-requestIDWindow)) && !minted.After(now.Add(requestIDWindow))
}

// awaitCreatedOrganization waits until the bootstrap controller has given the
// creator access, then returns the organization. It only reads: the
// controller owns the initial grants. On a replay the caller must still be an
// admin, because the creator label records who made the organization, not
// who runs it today.
func (m *Manager) awaitCreatedOrganization(ctx context.Context, name, user string, replay bool) (runtime.Object, error) {
	var ready *tenancyv1alpha1.Organization
	if err := wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		latest, err := m.client.Organizations().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if !apimeta.IsStatusConditionTrue(latest.Status.Conditions, tenancyv1alpha1.OrganizationConditionMembershipReady) ||
			!apimeta.IsStatusConditionTrue(latest.Status.Conditions, tenancyv1alpha1.OrganizationConditionIndexSynced) {
			return false, nil
		}
		ready = latest
		return true, nil
	}); err != nil {
		if wait.Interrupted(err) {
			return nil, apierrors.NewTimeoutError("the organization was created but is still being set up; list organizations again shortly", 5)
		}
		return nil, err
	}
	if replay {
		role, err := m.bootstrapper.GetOrgMembershipRole(ctx, name, user)
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, apierrors.NewInternalError(fmt.Errorf("resolving organization membership: %w", err))
		}
		if role != tenancyv1alpha1.MembershipRoleAdmin {
			return nil, resource.Forbidden(organizationsResource, name, "you are no longer an admin of the organization this request created")
		}
	}
	return servedOrganization(ready, tenancyv1alpha1.MembershipRoleAdmin), nil
}

// checkOrganizationQuota applies both organization caps for user: how many
// they may create, and, where metering is installed, how many of those they
// administer may be on the free plan.
func (m *Manager) checkOrganizationQuota(ctx context.Context, user string) error {
	limit, freeLimit := m.OrgsPerUser(), m.freeOrgsPerUser
	if u, err := m.client.Users().Get(ctx, user, metav1.GetOptions{}); err == nil {
		limit, freeLimit = quota.OrgsForUser(limit, u), quota.FreeOrgsForUser(freeLimit, u)
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("resolving organization quota for %q: %w", user, err)
	}
	// Read before the index, see countFreeOrganizations.
	created, err := m.client.Organizations().List(ctx, metav1.ListOptions{
		LabelSelector: tenancyv1alpha1.OrganizationCreatorLabel + "=" + user,
	})
	if err != nil {
		return fmt.Errorf("quota: counting organizations: %w", err)
	}
	if err := quota.CheckOrgQuota(ctx, user, limit, quota.CounterFunc(func(context.Context) (int32, error) {
		var n int32
		for i := range created.Items {
			if !created.Items[i].Spec.Personal {
				n++
			}
		}
		return n, nil
	})); err != nil {
		return err
	}
	if m.plans == nil {
		return nil
	}
	// A failure to reach metering denies the create: an organization made
	// while the count is unknown would get a free allowance nobody checked.
	installed, err := m.plans.Installed(ctx)
	if err != nil {
		return fmt.Errorf("quota: looking for metering: %w", err)
	}
	if !installed {
		// No metering, no allowances to multiply.
		return nil
	}
	return quota.CheckFreeOrgQuota(ctx, user, freeLimit, quota.CounterFunc(func(ctx context.Context) (int32, error) {
		return m.countFreeOrganizations(ctx, user, created.Items)
	}))
}

// countFreeOrganizations is the number of non-personal Organizations on the
// free plan in which user holds the organization admin role, read from their
// membership index. The free allowance follows who runs an organization today
// rather than who created it: handing an organization over frees the slot,
// and a creator who left is not charged for it.
//
// created, the organizations user created, must have been listed before this
// reads the index. The bootstrap controller writes the creator's admin row
// and then marks the organization IndexSynced; read in that order, an
// organization that finishes bootstrapping between the two reads is in the
// index, and one that finishes later is still unsynced in the list, so it is
// counted either way.
func (m *Manager) countFreeOrganizations(ctx context.Context, user string, created []tenancyv1alpha1.Organization) (int32, error) {
	var rows []tenancyv1alpha1.MembershipIndexEntry
	if idx, err := m.client.UserMembershipIndices().Get(ctx, user, metav1.GetOptions{}); err == nil {
		rows = idx.Spec.Entries
	} else if !apierrors.IsNotFound(err) {
		return 0, err
	}
	seen := map[string]bool{}
	var n int32
	count := func(org *tenancyv1alpha1.Organization) error {
		seen[org.Name] = true
		if org.Spec.Personal {
			return nil
		}
		plan, err := m.plans.OrganizationPlan(ctx, org.Name)
		if err != nil {
			return err
		}
		// One metering has not been told about yet starts on the free plan.
		if plan == "" || plan == m.freePlan {
			n++
		}
		return nil
	}
	for _, e := range rows {
		if e.WorkspaceUUID != "" || e.Role != tenancyv1alpha1.MembershipRoleAdmin || seen[e.OrgUUID] {
			continue
		}
		org, err := m.client.Organizations().Get(ctx, e.OrgUUID, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if err := count(org); err != nil {
			return 0, err
		}
	}
	// An organization the user just created is theirs to administer before
	// their index says so: it counts from the moment it exists, or two
	// creates in a row would both see an index without the first. Once
	// IndexSynced the index is the authority.
	for i := range created {
		o := &created[i]
		if seen[o.Name] || apimeta.IsStatusConditionTrue(o.Status.Conditions, tenancyv1alpha1.OrganizationConditionIndexSynced) {
			continue
		}
		if err := count(o); err != nil {
			return 0, err
		}
	}
	return n, nil
}

func quotaMessage(exceeded *quota.QuotaExceededError) string {
	switch {
	case exceeded.Kind == quota.KindFreeOrganizations && exceeded.Cap == 0:
		return "your account does not allow organizations on the free plan; ask a platform admin to raise your limit"
	case exceeded.Kind == quota.KindFreeOrganizations:
		return fmt.Sprintf("you already run %d of %d organizations on the free plan; upgrade or delete one of them, or ask a platform admin to raise your limit", exceeded.Count, exceeded.Cap)
	case exceeded.Cap == 0:
		return "your account does not allow creating organizations; ask a platform admin to raise your limit"
	default:
		return fmt.Sprintf("you already have %d of %d organizations; delete one, or ask a platform admin to raise your limit", exceeded.Count, exceeded.Cap)
	}
}

func (m *Manager) updateOrganization(ctx context.Context, req *resource.Request, name string, modify func(runtime.Object) (runtime.Object, error)) (runtime.Object, error) {
	if err := req.RequireNoScope(organizationsResource); err != nil {
		return nil, err
	}
	if req.OrgRole(name) != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, resource.Forbidden(organizationsResource, name, "only an organization admin may change it")
	}
	org, err := m.client.Organizations().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	modified, err := modify(servedOrganization(org, tenancyv1alpha1.MembershipRoleAdmin))
	if err != nil {
		return nil, err
	}
	// Only these two fields are the caller's to set; everything else on the
	// object is the platform's.
	desired := modified.(*tenancyv1alpha1.Organization).Spec
	if desired.DisplayName == "" {
		return nil, apierrors.NewBadRequest("spec.displayName is required")
	}
	if desired.WorkspaceCreation == "" {
		desired.WorkspaceCreation = org.Spec.WorkspaceCreation
	}
	if err := validWorkspaceCreation(desired.WorkspaceCreation); err != nil {
		return nil, err
	}
	org.Spec.DisplayName = desired.DisplayName
	org.Spec.WorkspaceCreation = desired.WorkspaceCreation
	updated, err := m.client.Organizations().Update(ctx, org, metav1.UpdateOptions{})
	if err != nil {
		return nil, err
	}
	return servedOrganization(updated, tenancyv1alpha1.MembershipRoleAdmin), nil
}

// deleteOrganization deletes an Organization. It is final and immediate: the
// Organization, its workspaces and memberships, and every member's index rows
// for it are removed in this request. A personal Organization is deleted with
// its account, not on its own.
func (m *Manager) deleteOrganization(ctx context.Context, req *resource.Request, name string) error {
	if err := req.RequireNoScope(organizationsResource); err != nil {
		return err
	}
	if req.OrgRole(name) != tenancyv1alpha1.MembershipRoleAdmin {
		return resource.Forbidden(organizationsResource, name, "only an organization admin may delete it")
	}
	// A delete that died halfway is repeated by the same caller, who then
	// finds the Organization already gone and the rest still to do.
	org, err := m.client.Organizations().Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if err == nil && org.Spec.Personal {
		return apierrors.NewBadRequest("a personal organization is deleted with its account")
	}
	return m.removeOrganization(ctx, name, req.User)
}

// removeOrganization removes an Organization and everything that hangs off
// it. Every step is repeatable, and the index of user last keeps its rows
// until the end: they are what lets that user ask again if a step fails.
//
//   - the Organization goes first, so the bootstrap controller cannot bring
//     back what is removed after it;
//   - its kcp Workspace, which takes the team workspaces and the Memberships
//     inside with it;
//   - the rows naming it in members' indexes, the one thing that lives
//     outside that workspace.
func (m *Manager) removeOrganization(ctx context.Context, name, last string) error {
	if err := m.client.Organizations().Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if err := m.bootstrapper.DeleteOrgWorkspace(ctx, name); err != nil {
		return err
	}
	indices, err := m.client.UserMembershipIndices().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for i := range indices.Items {
		if user := indices.Items[i].Name; user != last {
			if err := m.removeUMIOrganization(ctx, user, name); err != nil {
				return err
			}
		}
	}
	return m.removeUMIOrganization(ctx, last, name)
}
