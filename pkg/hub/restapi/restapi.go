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

// Package restapi implements roadmap step 10: the hub-mediated REST
// surface for Org / Workspace / Membership / User CRUD per
// docs/organizations.md decision O-10 ("Org workspaces are
// hub-mediated only"), plus the undelete actions wired to PR #212's
// soft-delete reconciler, the self-leave / role PATCH from O-12, and
// the ?cascade=true shortcut from O-9.
//
// Endpoints mount at /api/* and run behind two middlewares from
// pkg/hub/tenant:
//
//   - tenant.UserOnlyMiddleware on /api/users + /api/orgs (the
//     org-list / org-create surface, plus any User self-service
//     endpoint that doesn't claim an active Org). The handler only
//     needs the caller's User identity.
//   - tenant.Middleware on /api/orgs/{org}* and
//     /api/orgs/{org}/workspaces/{ws}*. The header-bound TenantContext
//     carries (User, OrgUUID, WorkspaceUUID, Role); the handler
//     additionally enforces path/header consistency and any role
//     requirement.
package restapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	railgridclient "github.com/railgrid/railgrid/pkg/client"
	"github.com/railgrid/railgrid/pkg/hub/controllers/softdelete"
	"github.com/railgrid/railgrid/pkg/hub/hubaccess"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/hub/providerinstall"
	"github.com/railgrid/railgrid/pkg/hub/providers"
	"github.com/railgrid/railgrid/pkg/hub/quota"
	"github.com/railgrid/railgrid/pkg/hub/telemetry"
	"github.com/railgrid/railgrid/pkg/hub/tenant"
	"github.com/railgrid/railgrid/pkg/server/proxy"
)

// WorkspaceOps is the slice of *kcp.Bootstrapper the REST handlers
// need to materialise / inspect / mutate workspaces, memberships, and
// soft-delete state. Pulled out as an interface so unit tests can use
// a fake without standing up embedded kcp.
//
// Implemented by *pkg/hub/kcp.Bootstrapper.
type WorkspaceOps interface {
	// Org workspace lifecycle
	EnsureOrgWorkspace(ctx context.Context, orgUUID string) error

	// Org Membership CRUD (CRs in the Org workspace)
	EnsureOrgMembership(ctx context.Context, orgUUID, userName, role string) error
	ListOrgMemberships(ctx context.Context, orgUUID string) ([]string, error)
	GetOrgMembershipRole(ctx context.Context, orgUUID, userName string) (string, error)
	PatchOrgMembershipRole(ctx context.Context, orgUUID, userName, role string) error
	DeleteOrgMembership(ctx context.Context, orgUUID, userName string) error

	// Child Workspace lifecycle + projections
	EnsureChildWorkspace(ctx context.Context, orgUUID, wsUUID string) error
	EnsureChildWorkspaceRailgridBinding(ctx context.Context, orgUUID, wsUUID string) error
	EnsureChildWorkspaceDefaultMCPServer(ctx context.Context, orgUUID, wsUUID string) error
	// EnsureChildWorkspaceAdmin grants the bounded tenant-admin role in the child team
	// Workspace to the given rbacIdentity. Idempotent. Used at workspace
	// create time and when adding a member, since the kcp-side CRB is
	// otherwise only seeded by the org bootstrap controller for the
	// user's default workspace — every other workspace would 403 from
	// the kcp proxy without this call.
	EnsureChildWorkspaceAdmin(ctx context.Context, orgUUID, wsUUID, rbacIdentity string) error
	// RevokeChildWorkspaceAdmin removes the rbacIdentity's cluster-admin
	// binding from the child team Workspace. Grants are per user, so this
	// never touches another member's access. Idempotent on NotFound.
	RevokeChildWorkspaceAdmin(ctx context.Context, orgUUID, wsUUID, rbacIdentity string) error
	// ListOrgMembershipRoles returns user name → role for every org-scope
	// Membership CR. Used to bind the Org's admins into a new child
	// workspace (O-15).
	ListOrgMembershipRoles(ctx context.Context, orgUUID string) (map[string]string, error)
	// ListChildTeamWorkspaces lists the Org's team workspaces, excluding
	// infrastructure children such as the `providers` container for org-owned
	// providers. Tenant-facing views must use this rather than the unfiltered
	// list: the container has no Memberships, so it would render as a workspace
	// row that 403s the moment a user selects it.
	ListChildTeamWorkspaces(ctx context.Context, orgUUID string) ([]string, error)
	GetWorkspaceDisplayName(ctx context.Context, orgUUID, wsUUID string) (string, error)
	SetWorkspaceDisplayName(ctx context.Context, orgUUID, wsUUID, displayName string) error
	GetWorkspaceDeletionRequestedAt(ctx context.Context, orgUUID, wsUUID string) (*time.Time, bool, error)
	SetWorkspaceDeletionAnnotation(ctx context.Context, orgUUID, wsUUID string, at time.Time) error
	ClearWorkspaceDeletionAnnotation(ctx context.Context, orgUUID, wsUUID string) error
	// GetWorkspaceDeletionForced reports whether a soft-deleted workspace
	// was marked for deletion without the recovery window;
	// SetWorkspaceDeletionForced stamps that marker (and the deletion
	// timestamp when the workspace was not soft-deleted yet) in one update.
	GetWorkspaceDeletionForced(ctx context.Context, orgUUID, wsUUID string) (bool, error)
	SetWorkspaceDeletionForced(ctx context.Context, orgUUID, wsUUID string, at time.Time) error

	// GetChildWorkspaceClusterName returns the kcp logical-cluster name
	// (the /clusters/<name> hash) for a child workspace. Used to build
	// per-workspace kubeconfigs for the download endpoint.
	GetChildWorkspaceClusterName(ctx context.Context, orgUUID, wsUUID string) (string, error)

	// MCPServer CRUD in the tenant workspace. The in-core reconciler provisions
	// each server's identity; GetMCPServerToken follows status.tokenSecretRef
	// (empty string = not provisioned yet).
	ListMCPServers(ctx context.Context, clusterName string) ([]kcp.MCPServerInfo, error)
	CreateMCPServer(ctx context.Context, clusterName, name, displayName, instructions string, readOnly bool) error
	UpdateMCPServer(ctx context.Context, clusterName, name, displayName, instructions string, readOnly bool) error
	DeleteMCPServer(ctx context.Context, clusterName, name, expectedUID string) error
	GetMCPServerToken(ctx context.Context, clusterName, name string) (string, error)

	// EnsureProviderAPIBinding creates an APIBinding in the target
	// child workspace, owned by the hub's kcp-admin identity. Used by
	// the POST .../providers/{name}/enable handler — see
	// pkg/hub/kcp/bootstrap.go for the rationale (proxy's
	// defaultCluster pre-check would 403 any user attempt against a
	// non-default workspace, even with valid RBAC).
	EnsureProviderAPIBinding(ctx context.Context, orgUUID, wsUUID, bindingName, exportPath, exportName string, claims []kcp.ProviderClaim) error

	ProviderSetupPending(ctx context.Context, orgUUID, wsUUID, bindingName string) (bool, error)

	// SetupProviderAPIBinding reserves the binding before calling prepare.
	// An existing binding outside setup is left untouched.
	SetupProviderAPIBinding(ctx context.Context, orgUUID, wsUUID, bindingName, exportPath, exportName string, prepare func() ([]kcp.ProviderClaim, error)) (bool, error)

	// ListProviderAPIBindings returns the set of provider APIBindings
	// (those referencing root:railgrid:providers:*) in the target
	// workspace, keyed by provider name. Used by the
	// GET .../providers/enabled handler so the portal can refresh the
	// "enabled providers" sidebar set on every workspace switch
	// without 403'ing through the kcp user-proxy.
	ListProviderAPIBindings(ctx context.Context, orgUUID, wsUUID string) (map[string]kcp.ProviderBinding, error)

	// DeleteProviderAPIBinding removes a provider APIBinding from the
	// target workspace. Used by the POST .../providers/{name}/disable
	// handler. NotFound is a no-op.
	DeleteProviderAPIBinding(ctx context.Context, orgUUID, wsUUID, bindingName string) error

	// ListProviderAPIBindingsForExport walks the whole tenant fleet and
	// returns every APIBinding of one APIExport, wherever it lives, and
	// ReacceptProviderAPIBindingClaims rewrites one such binding's claim set
	// to what the provider declares today. Together they are the claims
	// migration AGENTS.md §5.1 requires: `init` updates the provider-side
	// APIExport, and nothing else ever revisits the per-tenant bindings that
	// decide what the provider may actually touch. See
	// admin_provider_claims.go.
	ListProviderAPIBindingsForExport(ctx context.Context, exportPath, exportName string) ([]kcp.ProviderBindingRef, error)
	ReacceptProviderAPIBindingClaims(ctx context.Context, ref kcp.ProviderBindingRef, exportPath, exportName string, claims []kcp.ProviderClaim) (bool, error)

	// ListAppAccessGrants / RemoveAppAccessGrant surface the published-app
	// invitations (labeled ClusterRoleBindings, plain workspace RBAC) so
	// tenant settings can show and revoke them. See app_access.go.
	ListAppAccessGrants(ctx context.Context, orgUUID, wsUUID string) ([]kcp.AppAccessGrant, error)
	RemoveAppAccessGrant(ctx context.Context, orgUUID, wsUUID, bindingName string) error
}

// KubeconfigConfig configures the workspace-scoped kubeconfig download
// endpoint. When OIDCIssuerURL is set, the generator emits an exec
// credential plugin entry that runs `railgrid get-token` against the issuer
// — the same shape the OIDC login flow produces. When unset, the handler
// embeds the caller's bearer token directly (static-token mode).
//
// HubExternalURL is required either way; the kubeconfig server URL is
// HubExternalURL + /clusters/<clusterName>. DevMode toggles
// insecure-skip-tls-verify so the file works against self-signed dev
// hubs without extra flags.
type KubeconfigConfig struct {
	HubExternalURL string
	DevMode        bool
	OIDCIssuerURL  string
	OIDCClientID   string
}

// ProviderLookup is the slice of pkg/hub/providers.Registry the
// enableProvider handler needs. Pulled out as an interface so tests can swap in
// a fake without depending on the in-memory registry package.
//
// Tenant-scoped handlers must use GetForOrg, never Get: Get resolves only
// platform-global providers, so an Org's own provider would be invisible to
// Enable. Get remains for the surfaces with no tenant context.
type ProviderLookup interface {
	BoundCopy(org, name, exportPath, exportName, exportCluster string) (providers.Provider, bool)
	Get(name string) (providers.Provider, bool)
	GetForOrg(orgUUID, name string) (providers.Provider, bool)
	ListForOrg(orgUUID string) []providers.Provider
}

// Manager holds the dependencies every handler needs: the railgrid
// typed client (for Org / User / UMI CR access in root:railgrid:users)
// and the WorkspaceOps (kcp Bootstrapper in production; fake in tests).
type Manager struct {
	client       *railgridclient.Client
	bootstrapper WorkspaceOps
	kubeconfig   KubeconfigConfig
	providers    ProviderLookup // optional; nil = enableProvider returns 501
	// orgProviders / providerCreds back the org-owned ("bring your own")
	// provider surface. Both optional and wired together — the endpoints return
	// 501 unless both are set. See org_providers.go.
	orgProviders            OrgProviderOps
	providerCreds           ProviderCredentialMinter
	providerInstaller       OrgProviderInstaller
	orgProviderAvailability func(context.Context) error
	// hubAccess records the hub capabilities a tenant accepts for a
	// provider on Enable (optional; nil skips recording). platformDefault
	// mirrors the gate's --provider-hub-access-platform-default so the
	// enabled listing reports what the gate will actually allow.
	hubAccess                *hubaccess.Store
	hubAccessPlatformDefault bool
	// softDeleteGracePeriod mirrors the hub's --soft-delete-grace-period:
	// how long after DELETE an undelete is still accepted. Zero means
	// softdelete.DefaultGracePeriod. It must agree with the reconciler's
	// window, or a restore would be accepted for a workspace whose
	// cascade has already started.
	softDeleteGracePeriod time.Duration
	// orgCaps are the per-user organization caps createOrg applies (O-5),
	// before User.spec.quota overrides; nil means the binary defaults.
	// freePlan names the metering plan an Organization without spec.plan is
	// on, and meteringInstalled says whether metering is there at all; the
	// free-organizations cap applies only with both, because without
	// metering there are no allowances for a second free organization to
	// multiply.
	orgCaps           *quota.Caps
	freePlan          string
	meteringInstalled func() bool
	// planSource answers which plan an organization is on from its metering
	// Entitlement (ok false when metering has nothing to say); nil reads
	// Organization.spec.plan alone.
	planSource func(ctx context.Context, org string) (plan string, ok bool, err error)
	// billing is the metering seam behind the organization billing routes;
	// nil answers them with "not installed". hubExternalURL is where the
	// hosted flows return to.
	billing        BillingOps
	hubExternalURL string
	// workspaceObserver, when set, is told the organization whose child
	// workspace createWorkspace just created, so a derived view of an
	// organization's workspaces (the metering membership report) follows the
	// hub's own write at once instead of on its periodic re-list.
	workspaceObserver func(ctx context.Context, orgUUID string)
}

// WithWorkspaceObserver installs fn, called with the organization UUID once
// createWorkspace has a Ready child workspace. fn runs synchronously in the
// request with its context; it must be quick and must not fail the request.
func (m *Manager) WithWorkspaceObserver(fn func(ctx context.Context, orgUUID string)) *Manager {
	m.workspaceObserver = fn
	return m
}

func (m *Manager) workspaceChanged(ctx context.Context, orgUUID string) {
	if m.workspaceObserver != nil {
		m.workspaceObserver(ctx, orgUUID)
	}
}

// WithOrgPlanSource installs the plan lookup the free-organizations cap
// prefers over Organization.spec.plan: the Entitlement's plan, which a
// subscription can set without the organization knowing.
func (m *Manager) WithOrgPlanSource(fn func(ctx context.Context, org string) (string, bool, error)) *Manager {
	m.planSource = fn
	return m
}

// WithBilling installs the billing seam and the hub URL its hosted flows
// return to.
func (m *Manager) WithBilling(ops BillingOps, hubExternalURL string) *Manager {
	m.billing = ops
	m.hubExternalURL = hubExternalURL
	return m
}

// WithOrgCaps installs the organization caps createOrg applies.
func (m *Manager) WithOrgCaps(caps quota.Caps) *Manager {
	m.orgCaps = &caps
	return m
}

// WithFreePlan switches the free-organizations cap on: plan is the metering
// plan an Organization without spec.plan is on (the hub's
// --metering-default-plan), and installed reports whether a metering
// deployment is discovered right now (nil means always). The cap waits for
// metering: a hub with the workspace configured but nothing installed there
// caps nothing, and neither does one whose metering went away.
func (m *Manager) WithFreePlan(plan string, installed func() bool) *Manager {
	m.freePlan = plan
	m.meteringInstalled = installed
	return m
}

// OrgCaps returns the installed caps, or the binary defaults.
func (m *Manager) OrgCaps() quota.Caps {
	if m.orgCaps == nil {
		return quota.Defaults()
	}
	return *m.orgCaps
}

// NewManager builds a Manager from the userClient (typed railgrid client
// against root:railgrid:users) and the WorkspaceOps. Production callers
// pass a kcp.Bootstrapper; tests pass a fake.
func NewManager(client *railgridclient.Client, bootstrapper WorkspaceOps) *Manager {
	return &Manager{client: client, bootstrapper: bootstrapper}
}

// WithSoftDeleteGracePeriod sets the recovery window the undelete handlers
// enforce. Wire it to the same value the softdelete reconciler runs with.
// Non-positive keeps softdelete.DefaultGracePeriod.
func (m *Manager) WithSoftDeleteGracePeriod(d time.Duration) *Manager {
	m.softDeleteGracePeriod = d
	return m
}

// SoftDeleteGracePeriod returns the configured recovery window, falling
// back to softdelete.DefaultGracePeriod.
func (m *Manager) SoftDeleteGracePeriod() time.Duration {
	if m.softDeleteGracePeriod <= 0 {
		return softdelete.DefaultGracePeriod
	}
	return m.softDeleteGracePeriod
}

// WithKubeconfig sets the kubeconfig-download configuration. Optional —
// when unset (the zero value) the download endpoint returns 503 so the
// route registration stays independent of OIDC wiring.
func (m *Manager) WithKubeconfig(cfg KubeconfigConfig) *Manager {
	m.kubeconfig = cfg
	return m
}

// WithProviderRegistry installs the lookup used by the
// enableProvider handler. Wired from the hub's in-memory
// providers.Registry. When unset, POST .../providers/{name}/enable
// returns 501 — keeping the route registration independent of
// provider wiring for tests / minimal hubs.
func (m *Manager) WithProviderRegistry(p ProviderLookup) *Manager {
	m.providers = p
	return m
}

// WithHubAccessGrants installs the grant store the Enable flow records hub
// access in, and whether undecided platform providers get their declared
// capabilities (the gate's platform default).
func (m *Manager) WithHubAccessGrants(store *hubaccess.Store, platformDefault bool) *Manager {
	m.hubAccess = store
	m.hubAccessPlatformDefault = platformDefault
	return m
}

// WithOrgProviders installs the org-owned provider dependencies: the workspace
// lifecycle (the kcp Bootstrapper) and the credential minter (the providers
// Provisioner). Both are required together — without them the
// /api/orgs/{org}/providers endpoints return 501, keeping route registration
// independent of provider wiring for tests and minimal hubs.
func (m *Manager) WithOrgProviders(ops OrgProviderOps, creds ProviderCredentialMinter) *Manager {
	m.orgProviders = ops
	m.providerCreds = creds
	return m
}

// WithOrgProviderAvailability verifies the transport prerequisites before issuing
// new customer credentials. Read/list/delete remain available for recovery.
func (m *Manager) WithOrgProviderAvailability(check func(context.Context) error) *Manager {
	m.orgProviderAvailability = check
	return m
}

type OrgProviderInstaller interface {
	Authorize(context.Context, string, string, string, string) error
	Target(context.Context, string, string) (*kcp.EdgeRoute, error)
	Start(context.Context, string, string, *providerinstall.Plan, []byte, bool) (*providerinstall.Status, error)
	Status(context.Context, string, string, bool) (*providerinstall.Status, error)
	PrepareDeleteWithUID(context.Context, string, string, string) (string, error)
}

func (m *Manager) WithProviderInstaller(installer OrgProviderInstaller) *Manager {
	m.providerInstaller = installer
	return m
}

// Handler is the HTTP surface. One handler instance registers all
// /api/* endpoints across the two middlewares.
type Handler struct {
	mgr *Manager
	// providerUIGrants issues workspace-scoped asset URLs for org-owned
	// provider icons in bound-provider presentations. Installed before routes
	// start serving, alongside the public catalog projection.
	providerUIGrants *providers.UIGrantHandler
	// userSearch rate-limits GET /api/users/search per caller.
	userSearch *proxy.IPRateLimiter
	// orgCreate serializes createOrg's count-then-create per user on this
	// replica, so two concurrent creates at cap-1 cannot both pass the
	// quota. Across replicas the caps are soft: two hubs can each admit one
	// create at cap-1, which a limit that exists to stop casual
	// multiplication of free allowances can live with.
	orgCreate keyedMutex
	// telemetry records the outcomes this API confirms. Nil-safe: with
	// product telemetry off it is a nil relay that records nothing.
	telemetry telemetry.Recorder
}

// NewHandler constructs a Handler.
func NewHandler(mgr *Manager) *Handler {
	return &Handler{mgr: mgr, userSearch: newUserSearchLimiter()}
}

// SetTelemetry installs the opt-in product telemetry recorder
// (docs/telemetry.md). Not calling it leaves outcomes unrecorded.
func (h *Handler) SetTelemetry(recorder telemetry.Recorder) {
	h.telemetry = recorder
}

// track records a confirmed outcome under the caller's browser session.
// props are fixed labels chosen here; never a name, an ID or an error.
func (h *Handler) track(r *http.Request, name string, props map[string]string) {
	if h.telemetry != nil {
		h.telemetry.Record(r, name, props)
	}
}

// SetProviderUIGrantHandler installs the existing scoped asset-grant issuer
// used when projecting an enabled org-owned provider's icon.
func (h *Handler) SetProviderUIGrantHandler(grants *providers.UIGrantHandler) {
	h.providerUIGrants = grants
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

// RegisterUserOnly attaches the routes that only need the caller's
// User identity (no active Org / Workspace yet). r is the subrouter
// wrapped in tenant.UserOnlyMiddleware.
//
// Effective routes:
//
//	GET    /api/billing/plans              the sellable plan catalog (any signed-in user)
//	GET    /api/orgs                       list orgs the caller is in
//	POST   /api/orgs                       create a new Org
//	GET    /api/users/me                   the caller's own identity
//	GET    /api/users/search?q=            suggest users by email/name/member ID prefix (rate-limited)
//	DELETE /api/users/me                   soft-delete self (O-8)
//	POST   /api/users/me/undelete          undelete self (O-8)
func (h *Handler) RegisterUserOnly(r *mux.Router) {
	r.HandleFunc("/billing/plans", h.getBillingPlans).Methods(http.MethodGet)
	r.HandleFunc("/orgs", h.listOrgs).Methods(http.MethodGet)
	r.HandleFunc("/orgs", h.createOrg).Methods(http.MethodPost)
	r.HandleFunc("/users/me", h.getSelfUser).Methods(http.MethodGet)
	r.HandleFunc("/users/search", h.searchUsers).Methods(http.MethodGet)
	r.HandleFunc("/users/me", h.deleteSelfUser).Methods(http.MethodDelete)
	r.HandleFunc("/users/me/undelete", h.undeleteSelfUser).Methods(http.MethodPost)
}

// RegisterTenantScoped attaches the routes that require an active Org
// (and optionally Workspace) context. r is the subrouter wrapped in
// tenant.Middleware.
//
// Effective routes:
//
//	GET    /api/orgs/{org}                                                  get one Org
//	PATCH  /api/orgs/{org}                                                  patch Org metadata
//	DELETE /api/orgs/{org}                                                  soft-delete Org
//	POST   /api/orgs/{org}/undelete                                         undelete Org
//
//	GET    /api/orgs/{org}/memberships                                      list org-scope members
//	POST   /api/orgs/{org}/memberships                                      add an org-scope member
//	DELETE /api/orgs/{org}/memberships/me                                   self-leave (O-12)
//	PATCH  /api/orgs/{org}/memberships/{user}                               role patch (O-12)
//	DELETE /api/orgs/{org}/memberships/{user}                               remove an org-scope member
//
//	GET    /api/orgs/{org}/workspaces                                       list workspaces in this Org
//	POST   /api/orgs/{org}/workspaces                                       create a workspace
//	GET    /api/orgs/{org}/workspaces/{ws}                                  get one Workspace
//	PATCH  /api/orgs/{org}/workspaces/{ws}                                  patch Workspace metadata
//	DELETE /api/orgs/{org}/workspaces/{ws}[?force=true]                     soft-delete Workspace (force: no grace period, not restorable)
//	POST   /api/orgs/{org}/workspaces/{ws}/undelete                         undelete Workspace
//
//	GET    /api/orgs/{org}/workspaces/{ws}/memberships                      list workspace-scope members
//	POST   /api/orgs/{org}/workspaces/{ws}/memberships                      add workspace-scope member
//	DELETE /api/orgs/{org}/workspaces/{ws}/memberships/me                   self-leave Workspace
//	PATCH  /api/orgs/{org}/workspaces/{ws}/memberships/{user}               role patch
//	DELETE /api/orgs/{org}/workspaces/{ws}/memberships/{user}               remove a member
//
//	GET    /api/orgs/{org}/workspaces/{ws}/kubeconfig                       download a workspace-scoped kubeconfig
func (h *Handler) RegisterTenantScoped(r *mux.Router) {
	// Org-scoped (no /workspaces in path)
	r.HandleFunc("/{org}", h.getOrg).Methods(http.MethodGet)
	r.HandleFunc("/{org}", h.patchOrg).Methods(http.MethodPatch)
	r.HandleFunc("/{org}", h.deleteOrg).Methods(http.MethodDelete)
	r.HandleFunc("/{org}/undelete", h.undeleteOrg).Methods(http.MethodPost)

	// Org-owned ("bring your own") providers: the Org registers a provider it
	// runs itself and gets back a workspace-scoped install credential. Gated on
	// Organization.spec.catalogEntryCreation (O-7). See org_providers.go.
	//
	// Registered before /{org}/memberships etc. is irrelevant to matching (the
	// paths are distinct), but note these are org-scoped, NOT workspace-scoped:
	// a provider belongs to the Org, while Enable belongs to one Workspace.
	// Billing: what the organization's plan buys and how to change it.
	r.HandleFunc("/{org}/billing", h.getOrgBilling).Methods(http.MethodGet)
	r.HandleFunc("/{org}/billing/checkout", h.orgBillingCheckout).Methods(http.MethodPost)
	r.HandleFunc("/{org}/billing/portal", h.orgBillingPortal).Methods(http.MethodPost)
	r.HandleFunc("/{org}/providers", h.listOrgProviders).Methods(http.MethodGet)
	// Registered ahead of the {name} routes: "install-targets" is a literal
	// sibling of a provider name, and this keeps it that way if a GET
	// /{org}/providers/{name} is ever added.
	r.HandleFunc("/{org}/providers/install-targets", h.listOrgProviderInstallTargets).Methods(http.MethodGet)
	r.HandleFunc("/{org}/providers", h.registerOrgProvider).Methods(http.MethodPost)
	r.HandleFunc("/{org}/providers/{name}", h.deleteOrgProvider).Methods(http.MethodDelete)
	r.HandleFunc("/{org}/providers/{name}/kubeconfig", h.getOrgProviderKubeconfig).Methods(http.MethodGet)
	r.HandleFunc("/{org}/providers/{name}/installation", h.startOrgProviderInstallation).Methods(http.MethodPost)
	r.HandleFunc("/{org}/providers/{name}/installation", h.getOrgProviderInstallation).Methods(http.MethodGet)
	// Rotation is its own POST rather than a variant of the kubeconfig GET:
	// that endpoint deliberately returns the same credential every time, so
	// asking for a different one has to be explicit. Org admin only.
	r.HandleFunc("/{org}/providers/{name}/credentials/rotate", h.rotateOrgProviderCredential).Methods(http.MethodPost)

	r.HandleFunc("/{org}/memberships", h.listOrgMemberships).Methods(http.MethodGet)
	r.HandleFunc("/{org}/memberships", h.addOrgMembership).Methods(http.MethodPost)
	r.HandleFunc("/{org}/memberships/me", h.selfLeaveOrg).Methods(http.MethodDelete)
	r.HandleFunc("/{org}/memberships/{user}", h.patchOrgMembership).Methods(http.MethodPatch)
	r.HandleFunc("/{org}/memberships/{user}", h.deleteOrgMembership).Methods(http.MethodDelete)

	// Workspace-scoped
	r.HandleFunc("/{org}/workspaces", h.listWorkspaces).Methods(http.MethodGet)
	r.HandleFunc("/{org}/workspaces", h.createWorkspace).Methods(http.MethodPost)
	r.HandleFunc("/{org}/workspaces/{ws}", h.getWorkspace).Methods(http.MethodGet)
	r.HandleFunc("/{org}/workspaces/{ws}", h.patchWorkspace).Methods(http.MethodPatch)
	r.HandleFunc("/{org}/workspaces/{ws}", h.deleteWorkspace).Methods(http.MethodDelete)
	r.HandleFunc("/{org}/workspaces/{ws}/undelete", h.undeleteWorkspace).Methods(http.MethodPost)

	r.HandleFunc("/{org}/workspaces/{ws}/memberships", h.listWorkspaceMemberships).Methods(http.MethodGet)
	r.HandleFunc("/{org}/workspaces/{ws}/memberships", h.addWorkspaceMembership).Methods(http.MethodPost)
	r.HandleFunc("/{org}/workspaces/{ws}/memberships/me", h.selfLeaveWorkspace).Methods(http.MethodDelete)
	r.HandleFunc("/{org}/workspaces/{ws}/memberships/{user}", h.patchWorkspaceMembership).Methods(http.MethodPatch)
	r.HandleFunc("/{org}/workspaces/{ws}/memberships/{user}", h.deleteWorkspaceMembership).Methods(http.MethodDelete)

	r.HandleFunc("/{org}/workspaces/{ws}/kubeconfig", h.downloadKubeconfig).Methods(http.MethodGet)

	// Dashboard layout persistence for the portal. Stored on the caller's
	// per-user UserPreferences CR, keyed by workspace. See preferences.go.
	r.HandleFunc("/{org}/workspaces/{ws}/dashboard/layout", h.getDashboardLayout).Methods(http.MethodGet)
	r.HandleFunc("/{org}/workspaces/{ws}/dashboard/layout", h.putDashboardLayout).Methods(http.MethodPut)

	// MCPServer CRUD + per-server connect info for the portal's MCP page.
	// See mcp.go.
	r.HandleFunc("/{org}/workspaces/{ws}/mcpservers", h.listMCPServers).Methods(http.MethodGet)
	r.HandleFunc("/{org}/workspaces/{ws}/mcpservers", h.createMCPServer).Methods(http.MethodPost)
	r.HandleFunc("/{org}/workspaces/{ws}/mcpservers/{name}", h.updateMCPServer).Methods(http.MethodPatch)
	r.HandleFunc("/{org}/workspaces/{ws}/mcpservers/{name}", h.deleteMCPServer).Methods(http.MethodDelete)
	r.HandleFunc("/{org}/workspaces/{ws}/mcpservers/{name}/connect", h.connectMCPServer).Methods(http.MethodGet)

	// Server-side provider enable (creates APIBinding in target ws
	// via kcp-admin so the kcp user-proxy's defaultCluster pre-check
	// doesn't block sibling-workspace operations). See providers_enable.go.
	r.HandleFunc("/{org}/workspaces/{ws}/providers/{name}/enable", h.enableProvider).Methods(http.MethodPost)
	r.HandleFunc("/{org}/workspaces/{ws}/providers/{name}/setup", h.setupProvider).Methods(http.MethodPost)
	r.HandleFunc("/{org}/workspaces/{ws}/providers/{name}/disable", h.disableProvider).Methods(http.MethodPost)

	// Read-side counterpart: list the provider APIBindings in this
	// workspace. Same proxy-avoidance rationale. Portal calls this
	// on every workspace switch to refresh the sidebar's enabled-set.
	r.HandleFunc("/{org}/workspaces/{ws}/providers/enabled", h.listEnabledProviders).Methods(http.MethodGet)

	// Published-app access grants (labeled ClusterRoleBindings — plain
	// workspace RBAC). Tenant settings lists them so App Studio's share
	// invitations are visible and revocable in the railgrid UI. See
	// app_access.go and docs/app-studio-publishing.md.
	r.HandleFunc("/{org}/workspaces/{ws}/app-access", h.listAppAccessGrants).Methods(http.MethodGet)
	r.HandleFunc("/{org}/workspaces/{ws}/app-access/{binding}", h.revokeAppAccessGrant).Methods(http.MethodDelete)
}

// RegisterAdmin attaches the platform-admin routes this package owns. r is the
// /api/admin subrouter, already gated by pkg/hub/admin's Middleware, so
// reaching a handler here already proves the caller is a platform admin —
// there is no per-tenant context and no role check to make.
//
// Effective routes:
//
//	POST /api/admin/providers/{name}/claims/reaccept   re-accept the provider's
//	                                                   claims on every existing
//	                                                   tenant APIBinding
//
// It lives here rather than in pkg/hub/admin because the work is the fleet-wide
// twin of the per-workspace Enable flow next door in providers_enable.go: same
// registry lookup, same kcp.ProviderClaim list, same Bootstrapper.
func (h *Handler) RegisterAdmin(r *mux.Router) {
	r.HandleFunc("/providers/{name}/claims/reaccept", h.reacceptProviderClaims).Methods(http.MethodPost)
}

// ===== shared helpers =====

// requireUser pulls the User-only TenantContext for the user-only
// middleware. 401 on missing.
func (h *Handler) requireUser(w http.ResponseWriter, r *http.Request) (string, bool) {
	tc, ok := tenant.FromContext(r.Context())
	if !ok || tc.User == "" {
		writeStatus(w, http.StatusUnauthorized, "Unauthorized", "Unauthorized")
		return "", false
	}
	return tc.User, true
}

// requireOrgAdmin returns (TenantContext, true) if the caller is
// authenticated and has Org admin role. Workspace-scoped requests
// pass requireWorkspace=true so a missing X-Railgrid-Workspace yields
// 400. requireAdmin gates on Role.
func (h *Handler) requireTenantContext(w http.ResponseWriter, r *http.Request, requireWorkspace, requireAdmin bool) (tenant.TenantContext, bool) {
	tc, ok := tenant.FromContext(r.Context())
	if !ok {
		writeStatus(w, http.StatusUnauthorized, "Unauthorized", "tenant context missing — middleware not wired?")
		return tenant.TenantContext{}, false
	}
	vars := mux.Vars(r)
	if pathOrg := vars["org"]; pathOrg != "" && pathOrg != tc.OrgUUID {
		writeStatus(w, http.StatusBadRequest, "BadRequest",
			fmt.Sprintf("path org %s must match header X-Railgrid-Org %s", pathOrg, tc.OrgUUID))
		return tenant.TenantContext{}, false
	}
	if requireWorkspace {
		if tc.WorkspaceUUID == "" {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "X-Railgrid-Workspace header is required for this endpoint")
			return tenant.TenantContext{}, false
		}
		if pathWS := vars["ws"]; pathWS != "" && pathWS != tc.WorkspaceUUID {
			writeStatus(w, http.StatusBadRequest, "BadRequest",
				fmt.Sprintf("path ws %s must match header X-Railgrid-Workspace %s", pathWS, tc.WorkspaceUUID))
			return tenant.TenantContext{}, false
		}
	}
	if !requireWorkspace {
		// Org-scope route: the caller's role is their ORG role. tc.Role is
		// the role of whichever (org, workspace) pair the headers name, so a
		// workspace admin sending X-Railgrid-Workspace would otherwise pass every
		// org-admin gate — add or promote org members, rename or delete the
		// org, list every workspace. Handlers read the returned tc.Role, so
		// rewrite it here once for all of them.
		tc.Role = tc.OrgRole
	}
	if requireAdmin && tc.Role != tenancyv1alpha1.MembershipRoleAdmin {
		writeStatus(w, http.StatusForbidden, "Forbidden", "this endpoint requires admin role")
		return tenant.TenantContext{}, false
	}
	return tc, true
}

// requireOrgMember is requireTenantContext for an organization-scope route
// any member may call. tenant.Middleware admits a user who holds only a
// workspace-scope row when they send both tenant headers, with an empty
// organization role; requireTenantContext checks the role for admin routes
// only, so without this a workspace-only member could read organization-wide
// data such as billing.
func (h *Handler) requireOrgMember(w http.ResponseWriter, r *http.Request) (tenant.TenantContext, bool) {
	tc, ok := h.requireTenantContext(w, r, false, false)
	if !ok {
		return tenant.TenantContext{}, false
	}
	if tc.Role == "" {
		writeStatus(w, http.StatusForbidden, "Forbidden", "this endpoint requires organization membership")
		return tenant.TenantContext{}, false
	}
	return tc, true
}

// decodeJSON unmarshals r.Body into out. 400 + writes status on error.
func decodeJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// writeError turns a kube/client error into a sensible HTTP code.
func writeError(w http.ResponseWriter, err error) {
	switch {
	case apierrors.IsNotFound(err):
		writeStatus(w, http.StatusNotFound, "NotFound", err.Error())
	case apierrors.IsAlreadyExists(err):
		writeStatus(w, http.StatusConflict, "Conflict", err.Error())
	case apierrors.IsConflict(err):
		writeStatus(w, http.StatusConflict, "Conflict", err.Error())
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
	case apierrors.IsForbidden(err):
		writeStatus(w, http.StatusForbidden, "Forbidden", err.Error())
	default:
		var validationErr *ValidationError
		if errors.As(err, &validationErr) {
			writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
			return
		}
		writeStatus(w, http.StatusInternalServerError, "InternalError", err.Error())
	}
}

// ValidationError is the sentinel for handler-side input validation
// failures. writeError translates it into 400. Use newValidationError
// to construct.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

func newValidationError(msg string) error { return &ValidationError{Msg: msg} }

// writeStatus emits a kubernetes-style Status envelope so kubectl-like
// clients render it nicely. Identical shape to the SA handler's
// writeStatus, kept local so packages stay independent.
func writeStatus(w http.ResponseWriter, code int, reason, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	body := map[string]any{
		"kind":       "Status",
		"apiVersion": "v1",
		"metadata":   map[string]any{},
		"status":     "Failure",
		"message":    message,
		"reason":     reason,
		"code":       code,
	}
	_ = json.NewEncoder(w).Encode(body)
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

// ===== UMI helpers (used across multiple handlers) =====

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
				if e.Role != want.Role && want.WorkspaceUUID == "" {
					// Org-scope role changes alter implicit access to every
					// child Workspace. Direct workspace role changes retain
					// their own membership generation.
					e.AccessGeneration = tenant.NewMembershipAccessGeneration()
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
		if want.AccessGeneration == "" {
			want.AccessGeneration = tenant.NewMembershipAccessGeneration()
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
		if e.OrgUUID == orgUUID && e.WorkspaceUUID == wsUUID && e.SoftDeletedAt == nil && e.Role != "" {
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
		return nil, newValidationError("user is required")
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
	AccountUID   string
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
			AccountUID:   string(user.UID),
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
// carries the email-derived RBAC identity, so workspace RBAC and app-access
// grants written against it are live the moment the person first signs in.
func (m *Manager) resolveOrInviteUser(ctx context.Context, identifier string, invite bool) (*tenancyv1alpha1.User, error) {
	user, err := m.resolveUser(ctx, identifier)
	if err == nil || !invite || !apierrors.IsNotFound(err) {
		return user, err
	}
	email := strings.ToLower(strings.TrimSpace(identifier))
	if !inviteEmailRE.MatchString(email) {
		return nil, newValidationError("inviting a new user requires their email address")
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
	pending.APIVersion = "tenants.railgrid.ai/v1alpha1"
	pending.Kind = "User"
	created, createErr := m.client.Users().Create(ctx, pending, metav1.CreateOptions{})
	if createErr != nil {
		return nil, fmt.Errorf("creating invited user: %w", createErr)
	}
	return created, nil
}

// ===== shared response types =====

// OrgView is the REST projection of an Organization.
type OrgView struct {
	// InitialWorkspacePending distinguishes initial provisioning from an empty org.
	InitialWorkspacePending bool       `json:"initialWorkspacePending,omitempty"`
	UUID                    string     `json:"uuid"`
	DisplayName             string     `json:"displayName"`
	Personal                bool       `json:"personal"`
	WorkspaceCreation       string     `json:"workspaceCreation"`
	CatalogEntryCreation    string     `json:"catalogEntryCreation"`
	CreatedAt               time.Time  `json:"createdAt"`
	DeletionRequestedAt     *time.Time `json:"deletionRequestedAt,omitempty"`
	// Role is the CALLER's org-scope role ("admin" | "member") — what the
	// tenant middleware will resolve for org-scope requests. The portal
	// uses it to hide admin-only controls (member management, rename,
	// delete) instead of rendering buttons that can only 403.
	Role string `json:"role,omitempty"`
}

func projectOrg(o *tenancyv1alpha1.Organization) OrgView {
	managed := o.Spec.Personal || o.Annotations[tenancyv1alpha1.OrganizationBootstrapAnnotation] == tenancyv1alpha1.OrganizationBootstrapVersion
	legacyReady := o.Spec.Personal && o.Annotations[tenancyv1alpha1.OrganizationBootstrapAnnotation] == "" && apimeta.IsStatusConditionTrue(o.Status.Conditions, tenancyv1alpha1.OrganizationConditionReady)
	pending := managed && !legacyReady && o.Status.DeletionRequestedAt == nil && o.DeletionTimestamp.IsZero() && !apimeta.IsStatusConditionTrue(o.Status.Conditions, tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized)
	out := OrgView{
		InitialWorkspacePending: pending,
		UUID:                    o.Name,
		DisplayName:             o.Spec.DisplayName,
		Personal:                o.Spec.Personal,
		WorkspaceCreation:       o.Spec.WorkspaceCreation,
		CatalogEntryCreation:    o.Spec.CatalogEntryCreation,
		CreatedAt:               o.CreationTimestamp.Time,
	}
	if o.Status.DeletionRequestedAt != nil {
		t := o.Status.DeletionRequestedAt.Time
		out.DeletionRequestedAt = &t
	}
	return out
}

// WorkspaceView is the REST projection of a child Workspace.
//
// ClusterName is the kcp logical-cluster short hash backing this
// workspace (Workspace.spec.cluster). The portal uses it to address
// the kcp proxy at `/clusters/{clusterName}` for the active
// workspace; without it, a workspace switch in the UI cannot retarget
// per-workspace queries (MCP, edges, …) to the new cluster. May be
// empty when the workspace has not yet reached Ready and kcp has not
// assigned a cluster hash — callers should treat it as "not switchable
// yet" rather than an error.
type WorkspaceView struct {
	UUID                string     `json:"uuid"`
	OrgUUID             string     `json:"orgUUID"`
	DisplayName         string     `json:"displayName,omitempty"`
	ClusterName         string     `json:"clusterName,omitempty"`
	DeletionRequestedAt *time.Time `json:"deletionRequestedAt,omitempty"`
	// RecoveryDeadline is omitted when recovery is unavailable or cannot be verified.
	RecoveryDeadline *time.Time `json:"recoveryDeadline,omitempty"`
	// DeletionForced is set when the deletion was requested without the
	// recovery window (DELETE ?force=true): the cascade runs on the
	// reconciler's next sweep and undelete is refused.
	DeletionForced bool `json:"deletionForced,omitempty"`
	// Role is the CALLER's workspace-scope role ("admin" | "member"), or
	// empty when they hold no workspace-scope row here (possible for org
	// admins, who can list every workspace but manage only those they are
	// workspace-admin in — the middleware matches exact (org, ws) rows).
	// The portal gates workspace-admin controls on it.
	Role string `json:"role,omitempty"`
}

// MembershipView is the REST projection of a single org-or-workspace
// scope membership.
type MembershipView struct {
	User string `json:"user"`
	// AccountUID pins the member as selected in this workspace's people picker.
	AccountUID string `json:"accountUID,omitempty"`
	// MembershipGeneration identifies this admission to the workspace. Page
	// delegation binds it alongside AccountUID and verifies it again at use.
	MembershipGeneration string `json:"membershipGeneration,omitempty"`
	// RBACIdentity is the member's kcp username (User.Spec.RBACIdentity,
	// "railgrid:<email>") — the subject string every tenant-workspace RBAC
	// binding uses. Consumers writing RBAC (e.g. App Studio's app-access
	// grants) must bind this, never the User CR name.
	RBACIdentity string `json:"rbacIdentity,omitempty"`
	// Email / UserDisplayName label the member as a person — `user` is the
	// CR name (e.g. "static-user-47b9dce0e91570a1", "user-x2f9…"), which is
	// meaningless in a member list. Best-effort: pending invites may have
	// only an email; some accounts may have neither.
	Email                string `json:"email,omitempty"`
	UserDisplayName      string `json:"userDisplayName,omitempty"`
	Role                 string `json:"role"`
	OrgUUID              string `json:"orgUUID"`
	WorkspaceUUID        string `json:"workspaceUUID,omitempty"`
	OrgDisplayName       string `json:"orgDisplayName,omitempty"`
	WorkspaceDisplayName string `json:"workspaceDisplayName,omitempty"`
}

// ListResponse wraps a list payload so we can add pagination metadata
// later without breaking clients.
type ListResponse[T any] struct {
	Items []T `json:"items"`
}
