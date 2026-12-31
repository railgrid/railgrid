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
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apiserver/pkg/authentication/user"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/hub/notifications"
	"github.com/railgrid/railgrid/pkg/hub/telemetry"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
	"github.com/railgrid/railgrid/pkg/util/ratelimit"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/tenancy/quota"
)

// WorkspaceOps is the slice of *kcp.Bootstrapper the resources need for what
// lives inside a workspace rather than in the tenancy objects. Pulled out as
// an interface so unit tests can use a fake without standing up kcp.
//
// Organizations, Workspaces and Memberships are not here: they are objects
// the handlers store, and the hub's controllers make them so in kcp.
//
// Implemented by *pkg/hub/kcp.Bootstrapper.
type WorkspaceOps interface {
	// A team workspace's Tokens: ServiceAccounts with a long-lived token,
	// bound to the workspace's tools role. CreateWorkspaceToken returns the
	// bearer, which is never readable again.
	CreateWorkspaceToken(ctx context.Context, orgUUID, wsUUID, name, description, createdBy string) (*kcp.WorkspaceToken, string, error)
	GetWorkspaceToken(ctx context.Context, orgUUID, wsUUID, name string) (*kcp.WorkspaceToken, error)
	ListWorkspaceTokens(ctx context.Context, orgUUID, wsUUID string) ([]kcp.WorkspaceToken, error)
	DeleteWorkspaceToken(ctx context.Context, orgUUID, wsUUID, name string) error

	// AuthorizeWorkspaceDirectory reports whether a verified ServiceAccount
	// caller may read the member directory of the team workspace (orgUUID,
	// wsUUID) backed by logical cluster clusterName.
	AuthorizeWorkspaceDirectory(ctx context.Context, orgUUID, wsUUID, clusterName string, caller user.Info) (bool, error)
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
	// freeOrgMembers caps how many distinct users (including pending email
	// invitations) may belong to a shared Organization on freePlan; 0 disables
	// the cap. Without plans there is no free cap.
	freeOrgMembers int32
	// billing serves the organizations' billing subresources, and portalURL
	// is the console's public base URL (used for billing returns and /join/<token>);
	// billing is nil where the platform has no metering client.
	billing   Billing
	portalURL string
	// inviteKey and notifier power /join/<token> minting and optional
	// member.invited notification webhooks.
	inviteKey        func(context.Context) ([]byte, error)
	notifier         *notifications.Dispatcher
	inviteOrgLimiter *ratelimit.IPRateLimiter
	resendMu         sync.Mutex
	resendLast       *ratelimit.BoundedKeys[time.Time]
	resendCooldown   time.Duration
	// orgCreate serializes an organization create's count-then-create per
	// user on this replica, so two concurrent creates at cap-1 cannot both
	// pass the quota. Across replicas the cap is soft.
	orgCreate keyedMutex
	// memberCreate serializes a membership create's count-then-create per
	// organization on this replica, so concurrent invites at cap-1 cannot
	// both pass the free-plan member limit. Across replicas the cap is soft.
	memberCreate keyedMutex
	// userSearch rate-limits user searches per caller.
	userSearch *ratelimit.IPRateLimiter
	// clusterIndex caches Ready Workspace lookups by kcp logical cluster name
	// for a short TTL so cluster-addressed directory calls (including bogus
	// cluster IDs) never trigger unbounded full-platform Workspaces().List calls.
	// The mutex is never held across kcp RPCs; clusterIndexGen guards against
	// an in-flight list racing with invalidateClusterIndex.
	clusterIndexMu     sync.Mutex
	clusterIndexGen    uint64
	clusterIndex       map[string]*tenancyv1alpha1.Workspace
	clusterIndexExpiry time.Time
	clusterIndexSF     singleflight.Group
	clusterCacheTTL    time.Duration
	// userSnapshot caches User CR metadata snapshots for a short TTL so
	// repeated directory reads never trigger unbounded full-platform
	// Users().List calls. The mutex is never held across kcp RPCs;
	// userIndexGen guards against an in-flight list racing with
	// invalidateUserIndex.
	userIndexMu  sync.Mutex
	userIndexGen uint64
	userSnapshot *userMetaSnapshot
	userIndexSF  singleflight.Group
	userCacheTTL time.Duration
	now          func() time.Time
	// kubeconfig is how this hub's workspaces are reached from outside.
	kubeconfig kubeconfig.Options
	// awaitBudget is how long a call waits for the controllers to make what
	// it stored so (AwaitBudget).
	awaitBudget time.Duration
	// telemetry records hub-confirmed outcomes; nil records nothing.
	telemetry telemetry.Recorder
}

// NewManager builds a Manager. client must target the workspace holding the
// User, Organization and UserMembershipIndex objects.
func NewManager(client tenancyclient.TenantsV1alpha1Interface, bootstrapper WorkspaceOps) *Manager {
	return &Manager{
		client:          client,
		bootstrapper:    bootstrapper,
		userSearch:      newUserSearchLimiter(),
		clusterCacheTTL: defaultClusterCacheTTL,
		userCacheTTL:    defaultUserCacheTTL,
		now:             time.Now,
		awaitBudget:     AwaitBudget,
	}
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

// WithFreeOrgMembers installs the cap on distinct users (including pending
// email invitations) in a shared Organization on the default metering plan.
// Setting perOrg to 0 disables the cap.
func (m *Manager) WithFreeOrgMembers(perOrg int32) *Manager {
	m.freeOrgMembers = perOrg
	return m
}

// WithKubeconfig installs what the kubeconfigs served for workspaces point at.
func (m *Manager) WithKubeconfig(o kubeconfig.Options) *Manager {
	m.kubeconfig = o
	return m
}

// WithTelemetry installs the recorder for hub-confirmed tenancy outcomes.
func (m *Manager) WithTelemetry(r telemetry.Recorder) *Manager {
	m.telemetry = r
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

// AwaitBudget is how long a handler waits for the controllers to make what it
// stored so.
const AwaitBudget = 90 * time.Second

// awaitIndex waits until the index of user satisfies done: until the access a
// handler just recorded is what the tenancy API authorizes by. It only reads;
// a User without an index has no rows. When the budget runs out the change is
// recorded but not yet in force, and the caller is told so: a 504 that says
// it is still being applied, never a success.
func (m *Manager) awaitIndex(ctx context.Context, user string, done func([]tenancyv1alpha1.MembershipIndexEntry) bool) error {
	err := wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, m.awaitBudget, true, func(ctx context.Context) (bool, error) {
		idx, err := m.client.UserMembershipIndices().Get(ctx, user, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			return done(nil), nil
		case err != nil:
			return false, nil
		}
		return done(idx.Spec.Entries), nil
	})
	if err != nil && ctx.Err() == nil && wait.Interrupted(err) {
		return apierrors.NewTimeoutError("the membership change is recorded and still being applied; look again shortly", 5)
	}
	return err
}

// hasRow reports whether rows hold the row for (org, ws), with role when role
// is not empty.
func hasRow(rows []tenancyv1alpha1.MembershipIndexEntry, org, ws, role string) bool {
	for _, e := range rows {
		if e.OrgUUID == org && e.WorkspaceUUID == ws {
			return role == "" || e.Role == role
		}
	}
	return false
}

// AwaitWorkspace waits up to budget until the stored Workspace name
// satisfies done, and returns it as last read. It only reads. The budget
// running out is not an error once the Workspace was read: it is returned as
// it stands. A context that ends is an error, and never a nil Workspace.
func AwaitWorkspace(ctx context.Context, client tenancyclient.WorkspacesGetter, name string, budget time.Duration, done func(*tenancyv1alpha1.Workspace) bool) (*tenancyv1alpha1.Workspace, error) {
	var last *tenancyv1alpha1.Workspace
	err := wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, budget, true, func(ctx context.Context) (bool, error) {
		ws, err := client.Workspaces().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		last = ws
		return done(ws), nil
	})
	switch {
	case ctx.Err() != nil:
		// The caller went away (or ran out of time) before anything was read.
		return nil, ctx.Err()
	case err != nil && !wait.Interrupted(err):
		return nil, err
	case last == nil:
		return nil, apierrors.NewTimeoutError("the workspace is recorded and still being provisioned; look again shortly", 5)
	}
	return last, nil
}

// resolveUser maps a caller-supplied member identifier to the
// canonical User CR. The identifier may be the User CR name
// (user-xxxxx), the user's email, their rbacIdentity, or their display
// name — the portal "Add member" field invites an email or a UUID.
//
// This resolution is load-bearing: the Membership and the
// UserMembershipIndex are both named after the User CR name (see
// tenancyv1alpha1.MembershipName). An email can't be a valid RFC1123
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
// userMetaSnapshot holds immutable maps from a Users().List call alongside a
// lock-protected lazy overlay for single-user misses (newly created users or
// genuine orphans) so new members appear immediately without full relists.
type userMetaSnapshot struct {
	fromCache bool
	active    map[string]userMeta
	deleting  map[string]bool
	expiry    time.Time

	extraMu       sync.RWMutex
	extraActive   map[string]userMeta
	extraDeleting map[string]bool
	extraMissing  map[string]bool
	extraSF       singleflight.Group
}

type userMeta struct {
	RBACIdentity string
	Email        string
	DisplayName  string
	Invited      bool
}

// memberRef is who a membership request names: an existing User, or the email
// address of someone invited, whose pending User the hub creates.
type memberRef struct {
	Name string
	// Invite is the invited address; empty for an existing User.
	Invite string
	Meta   userMeta
}

// resolveMember is resolveUser plus opt-in invitation: when the identifier
// matches no account, invite is set, and the identifier is an email, the
// member is the pending User InvitedUserName names. Nothing is created here:
// the Membership records the invitation, and the hub creates the User from
// it, so a request that fails leaves no account behind. The first OIDC sign-in
// whose email matches adopts the account (whether the identity provider
// verified that email is not checked); it carries the
// email-derived kcp identity, so access granted before then is live at once.
func (m *Manager) resolveMember(ctx context.Context, identifier string, invite bool) (memberRef, error) {
	user, err := m.resolveUser(ctx, identifier)
	if err == nil {
		return memberRef{Name: user.Name, Meta: metaOf(user)}, nil
	}
	if !invite || !apierrors.IsNotFound(err) {
		return memberRef{}, err
	}
	email := strings.ToLower(strings.TrimSpace(identifier))
	if !identity.IsEmail(email) {
		return memberRef{}, apierrors.NewBadRequest("inviting a new user requires their email address")
	}
	return memberRef{
		Name:   tenancyv1alpha1.InvitedUserName(email),
		Invite: email,
		Meta:   userMeta{RBACIdentity: "railgrid:" + email, Email: email, DisplayName: email[:strings.Index(email, "@")], Invited: true},
	}, nil
}
