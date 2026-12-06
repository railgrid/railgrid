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
	"fmt"
	"regexp"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
	"github.com/railgrid/railgrid/pkg/util/ratelimit"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/tenancy/quota"
)

// WorkspaceOps is the slice of *kcp.Bootstrapper the resources
// need to materialise / inspect / mutate workspaces and memberships.
// Pulled out as an interface so unit tests can use
// a fake without standing up embedded kcp.
//
// Implemented by *pkg/hub/kcp.Bootstrapper.
type WorkspaceOps interface {
	// Organization memberships: Membership objects in the organization's
	// workspace, named after the member's User.
	EnsureOrgMembership(ctx context.Context, orgUUID, userName, role string) error
	GetOrgMembershipRole(ctx context.Context, orgUUID, userName string) (string, error)
	PatchOrgMembershipRole(ctx context.Context, orgUUID, userName, role string) error
	DeleteOrgMembership(ctx context.Context, orgUUID, userName string) error
	// ListOrgMembershipRoles returns User name → role for the organization.
	ListOrgMembershipRoles(ctx context.Context, orgUUID string) (map[string]string, error)

	// The kcp Workspaces under an organization.
	EnsureChildWorkspace(ctx context.Context, orgUUID, wsUUID string) error
	ListChildWorkspaces(ctx context.Context, orgUUID string) ([]string, error)
	GetChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (*kcp.ChildWorkspace, error)
	SetWorkspaceDisplayName(ctx context.Context, orgUUID, wsUUID, displayName string) error
	DeleteChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (bool, error)
	// DeleteOrgWorkspace deletes the organization's own kcp Workspace and,
	// with it, everything inside. An already-missing workspace is done.
	DeleteOrgWorkspace(ctx context.Context, orgUUID string) error

	// EnsureChildWorkspaceAdmin gives rbacIdentity the tenant-admin role in
	// the workspace; without it kcp refuses that identity there. Idempotent.
	EnsureChildWorkspaceAdmin(ctx context.Context, orgUUID, wsUUID, rbacIdentity string) error
	// RevokeChildWorkspaceAdmin takes it away again. Grants are per identity,
	// so nobody else's access is touched. Idempotent.
	RevokeChildWorkspaceAdmin(ctx context.Context, orgUUID, wsUUID, rbacIdentity string) error

	// A team workspace's Tokens: ServiceAccounts with a long-lived token,
	// bound to the workspace's tools role. CreateWorkspaceToken returns the
	// bearer, which is never readable again.
	CreateWorkspaceToken(ctx context.Context, orgUUID, wsUUID, name, description, createdBy string) (*kcp.WorkspaceToken, string, error)
	GetWorkspaceToken(ctx context.Context, orgUUID, wsUUID, name string) (*kcp.WorkspaceToken, error)
	ListWorkspaceTokens(ctx context.Context, orgUUID, wsUUID string) ([]kcp.WorkspaceToken, error)
	DeleteWorkspaceToken(ctx context.Context, orgUUID, wsUUID, name string) error
}

// Manager holds what every resource needs: the client for the User,
// Organization and UserMembershipIndex objects, and the WorkspaceOps (the kcp
// Bootstrapper in production, a fake in tests).
type Manager struct {
	client       tenancyclient.TenantsV1alpha1Interface
	bootstrapper WorkspaceOps
	// orgsPerUser is the hub-wide cap on the Organizations one User may
	// create, before User.spec.quota overrides; nil means the binary default.
	orgsPerUser *int32
	// plans tells which metering Plan an Organization is on, freePlan names
	// the free one and freeOrgsPerUser caps how many Organizations on it one
	// User may administer, before User.spec.quota overrides. Without plans
	// there is no free cap.
	plans           Plans
	freePlan        string
	freeOrgsPerUser int32
	// billing serves the organizations' billing subresources, and portalURL
	// is where the payment provider sends the browser back; nil where the
	// platform has no metering client.
	billing   Billing
	portalURL string
	// orgCreate serializes an organization create's count-then-create per
	// user on this replica, so two concurrent creates at cap-1 cannot both
	// pass the quota. Across replicas the cap is soft.
	orgCreate keyedMutex
	// userSearch rate-limits user searches per caller.
	userSearch *ratelimit.IPRateLimiter
	// kubeconfig is how this hub's workspaces are reached from outside.
	kubeconfig kubeconfig.Options
}

// NewManager builds a Manager. client must target the workspace holding the
// User, Organization and UserMembershipIndex objects.
func NewManager(client tenancyclient.TenantsV1alpha1Interface, bootstrapper WorkspaceOps) *Manager {
	return &Manager{client: client, bootstrapper: bootstrapper, userSearch: newUserSearchLimiter()}
}

// begin resolves the caller of a request.
func (m *Manager) begin(ctx context.Context) (*resource.Request, error) {
	return resource.Begin(ctx, m.client)
}

func (m *Manager) newStorage(gr schema.GroupResource, singular string, newObj, newList func() runtime.Object, columns []resource.Column, ops resource.Operations) *resource.Storage {
	return resource.NewStorage(m.begin, gr, singular, newObj, newList, columns, ops)
}

// WithOrgsPerUser installs the organizations-per-user cap.
func (m *Manager) WithOrgsPerUser(n int32) *Manager {
	m.orgsPerUser = &n
	return m
}

// Plans tells which metering Plan an Organization is on.
type Plans interface {
	// Installed reports whether metering is installed. Without it nothing is
	// limited per plan, and the free cap does not apply.
	Installed(ctx context.Context) (bool, error)
	// OrganizationPlan returns the Plan the organization is on, or "" when
	// metering has not been told about the organization yet.
	OrganizationPlan(ctx context.Context, org string) (string, error)
}

// WithFreeOrganizations installs the cap on the Organizations on freePlan one
// User may administer at once, with plans saying which plan each is on.
func (m *Manager) WithFreeOrganizations(perUser int32, freePlan string, plans Plans) *Manager {
	m.freeOrgsPerUser, m.freePlan, m.plans = perUser, freePlan, plans
	return m
}

// WithKubeconfig installs what the kubeconfigs served for workspaces point at.
func (m *Manager) WithKubeconfig(o kubeconfig.Options) *Manager {
	m.kubeconfig = o
	return m
}

// OrgsPerUser returns the installed cap, or the binary default.
func (m *Manager) OrgsPerUser() int32 {
	if m.orgsPerUser == nil {
		return quota.DefaultOrgsPerUser
	}
	return *m.orgsPerUser
}

// keyedMutex hands out one mutex per key. Entries are never evicted; keys
// are user names, bounded by the user population.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// Lock locks key's mutex and returns its unlock.
func (k *keyedMutex) Lock(key string) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]*sync.Mutex{}
	}
	m, ok := k.locks[key]
	if !ok {
		m = &sync.Mutex{}
		k.locks[key] = m
	}
	k.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// mutateUMI fetches the UMI for the user, applies mutator, writes
// back. NotFound is treated as create-on-write (the User has no UMI
// yet). Returns nil if mutator reports no change. Retries on
// conflict — the bootstrap controller writes UMIs too, so a
// get-modify-update race is expected.
func (m *Manager) mutateUMI(ctx context.Context, userName string, mutator func(*tenancyv1alpha1.UserMembershipIndex) bool) error {
	const maxAttempts = 5
	for attempt := 0; attempt < maxAttempts; attempt++ {
		idx, err := m.client.UserMembershipIndices().Get(ctx, userName, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("getting UMI %q: %w", userName, err)
		}
		// Create-vs-update is decided by the Get's NotFound, not by
		// ResourceVersion emptiness: a real server always stamps RVs but the
		// dynamicfake used in tests doesn't, and keying on RV there turns
		// every update into a Create → AlreadyExists → retry loop that
		// exhausts maxAttempts.
		notFound := apierrors.IsNotFound(err)
		if notFound {
			idx = &tenancyv1alpha1.UserMembershipIndex{ObjectMeta: metav1.ObjectMeta{Name: userName}}
		}
		if !mutator(idx) {
			return nil
		}
		if notFound {
			if _, err := m.client.UserMembershipIndices().Create(ctx, idx, metav1.CreateOptions{}); err != nil {
				if apierrors.IsAlreadyExists(err) {
					continue
				}
				return fmt.Errorf("creating UMI %q: %w", userName, err)
			}
			return nil
		}
		if _, err := m.client.UserMembershipIndices().Update(ctx, idx, metav1.UpdateOptions{}); err != nil {
			if apierrors.IsConflict(err) {
				continue
			}
			return fmt.Errorf("updating UMI %q: %w", userName, err)
		}
		return nil
	}
	return fmt.Errorf("updating UMI %q: gave up after %d conflicts", userName, maxAttempts)
}

// upsertUMIEntry adds or updates a (orgUUID, wsUUID) row in the user's
// UMI. wsUUID="" means org-scope. The fields argument carries the
// metadata the row should reflect.
func (m *Manager) upsertUMIEntry(ctx context.Context, userName string, want tenancyv1alpha1.MembershipIndexEntry) error {
	return m.mutateUMI(ctx, userName, func(idx *tenancyv1alpha1.UserMembershipIndex) bool {
		for i := range idx.Spec.Entries {
			e := &idx.Spec.Entries[i]
			if e.OrgUUID == want.OrgUUID && e.WorkspaceUUID == want.WorkspaceUUID {
				if e.Role == want.Role && e.OrgDisplayName == want.OrgDisplayName && e.WorkspaceDisplayName == want.WorkspaceDisplayName {
					return false
				}
				e.Role = want.Role
				if want.OrgDisplayName != "" {
					e.OrgDisplayName = want.OrgDisplayName
				}
				if want.WorkspaceDisplayName != "" {
					e.WorkspaceDisplayName = want.WorkspaceDisplayName
				}
				return true
			}
		}
		idx.Spec.Entries = append(idx.Spec.Entries, want)
		return true
	})
}

// workspaceRoleOf returns the user's live workspace-scope role in (org, ws)
// from their UMI, and whether they hold one.
func (m *Manager) workspaceRoleOf(ctx context.Context, userName, orgUUID, wsUUID string) (string, bool) {
	idx, err := m.client.UserMembershipIndices().Get(ctx, userName, metav1.GetOptions{})
	if err != nil {
		return "", false
	}
	for _, e := range idx.Spec.Entries {
		if e.OrgUUID == orgUUID && e.WorkspaceUUID == wsUUID && e.Role != "" {
			return e.Role, true
		}
	}
	return "", false
}

// removeUMIEntry drops the (orgUUID, wsUUID) row from the user's UMI.
// wsUUID="" matches the org-scope row.
func (m *Manager) removeUMIEntry(ctx context.Context, userName, orgUUID, wsUUID string) error {
	return m.mutateUMI(ctx, userName, func(idx *tenancyv1alpha1.UserMembershipIndex) bool {
		next := idx.Spec.Entries[:0]
		dropped := false
		for _, e := range idx.Spec.Entries {
			if e.OrgUUID == orgUUID && e.WorkspaceUUID == wsUUID {
				dropped = true
				continue
			}
			next = append(next, e)
		}
		if !dropped {
			return false
		}
		idx.Spec.Entries = next
		return true
	})
}

// removeUMIOrganization drops every row naming orgUUID, the organization's
// own and its workspaces', from the user's UMI.
func (m *Manager) removeUMIOrganization(ctx context.Context, userName, orgUUID string) error {
	return m.mutateUMI(ctx, userName, func(idx *tenancyv1alpha1.UserMembershipIndex) bool {
		kept := idx.Spec.Entries[:0]
		for _, e := range idx.Spec.Entries {
			if e.OrgUUID != orgUUID {
				kept = append(kept, e)
			}
		}
		changed := len(kept) != len(idx.Spec.Entries)
		idx.Spec.Entries = kept
		return changed
	})
}

// resolveUser maps a caller-supplied member identifier to the
// canonical User CR. The identifier may be the User CR name
// (user-xxxxx), the user's email, their rbacIdentity, or their display
// name — the portal "Add member" field invites an email or a UUID.
//
// This resolution is load-bearing: the Membership CR and the
// UserMembershipIndex are both named after the User CR name (see
// EnsureOrgMembership and mutateUMI). An email can't be a valid RFC1123
// object name, so writing it verbatim makes kcp reject the Create with
// an Invalid error that surfaces to the portal as an opaque 400. By
// resolving to user.Name first we always write a valid name, and a
// caller who typed something that matches no User gets a clean 404.
func (m *Manager) resolveUser(ctx context.Context, identifier string) (*tenancyv1alpha1.User, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return nil, apierrors.NewBadRequest("spec.user is required")
	}
	// Fast path: the identifier is already a User CR name. Tolerate
	// Invalid/BadRequest here too — an email routed through Get can trip
	// name validation rather than a clean NotFound — and fall through to
	// the scan in that case.
	if u, err := m.client.Users().Get(ctx, identifier, metav1.GetOptions{}); err == nil {
		return u, nil
	} else if !apierrors.IsNotFound(err) && !apierrors.IsInvalid(err) && !apierrors.IsBadRequest(err) {
		return nil, err
	}
	// Scan by email / rbacIdentity / display name (all case-insensitive).
	list, err := m.client.Users().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	want := strings.ToLower(identifier)
	for i := range list.Items {
		u := &list.Items[i]
		if strings.ToLower(u.Spec.Email) == want ||
			strings.ToLower(u.Spec.RBACIdentity) == want ||
			strings.ToLower(u.Spec.Name) == want {
			return u, nil
		}
	}
	return nil, apierrors.NewNotFound(
		schema.GroupResource{Group: "tenants.railgrid.ai", Resource: "users"}, identifier)
}

// userMeta is the human-facing slice of a User CR that membership views
// carry alongside the CR name: the kcp RBAC subject, plus email and display
// name so member lists can label `static-user-47b9dce0…` as an actual person.
type userMeta struct {
	RBACIdentity string
	Email        string
	DisplayName  string
}

// userMetaByName maps User CR names to their projection metadata in one
// list call. Best-effort: an empty map on error just omits the optional
// fields from the views.
func (m *Manager) userMetaByName(ctx context.Context) map[string]userMeta {
	out := map[string]userMeta{}
	list, err := m.client.Users().List(ctx, metav1.ListOptions{})
	if err != nil {
		return out
	}
	for i := range list.Items {
		user := &list.Items[i]
		out[user.Name] = userMeta{
			RBACIdentity: user.Spec.RBACIdentity,
			Email:        user.Spec.Email,
			DisplayName:  user.Spec.Name,
		}
	}
	return out
}

// inviteEmailRE is deliberately conservative: one "@", no whitespace, a dot
// in the domain. The IdP remains the authority on the address at sign-in.
var inviteEmailRE = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// resolveOrInviteUser is resolveUser plus opt-in invitation: when the
// identifier matches no account, invite is set, and the identifier is an
// email, it pre-provisions a pending User for that email. Pending means: no
// issuer/sub label yet — the first OIDC sign-in whose verified email matches
// adopts the account (see auth.Handler seedUser). The pending User already
// carries the email-derived RBAC identity, so workspace RBAC written against
// it is live the moment the person first signs in.
func (m *Manager) resolveOrInviteUser(ctx context.Context, identifier string, invite bool) (*tenancyv1alpha1.User, error) {
	user, err := m.resolveUser(ctx, identifier)
	if err == nil || !invite || !apierrors.IsNotFound(err) {
		return user, err
	}
	email := strings.ToLower(strings.TrimSpace(identifier))
	if !inviteEmailRE.MatchString(email) {
		return nil, apierrors.NewBadRequest("inviting a new user requires their email address")
	}
	displayName := email[:strings.Index(email, "@")]
	pending := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "user-",
			Labels: map[string]string{
				// Marks the account as awaiting first sign-in. Deliberately
				// NOT the tenants.railgrid.ai/sub label: only the IdP
				// callback may bind an issuer/subject to this account.
				"tenants.railgrid.ai/invited": "true",
			},
		},
		Spec: tenancyv1alpha1.UserSpec{
			Email:        email,
			Name:         displayName,
			RBACIdentity: fmt.Sprintf("railgrid:%s", email),
		},
	}
	identity.SetRBACIdentityLabel(pending)
	created, createErr := m.client.Users().Create(ctx, pending, metav1.CreateOptions{})
	if createErr != nil {
		return nil, fmt.Errorf("creating invited user: %w", createErr)
	}
	return created, nil
}
