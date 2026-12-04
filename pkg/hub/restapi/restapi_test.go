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

package restapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gorilla/mux"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	ktesting "k8s.io/client-go/testing"

	providersv1alpha1 "github.com/railgrid/railgrid/apis/providers/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	railgridclient "github.com/railgrid/railgrid/pkg/client"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	hubproviders "github.com/railgrid/railgrid/pkg/hub/providers"
	"github.com/railgrid/railgrid/pkg/hub/quota"
	"github.com/railgrid/railgrid/pkg/hub/tenant"
	"github.com/railgrid/railgrid/pkg/kcppaths"
)

// ===== fakes =====

type fakeOps struct {
	mu             sync.Mutex
	mcpDeleteUID   string
	mcpDeleteCalls int
	mcpDeleteErr   error

	// Storage
	orgWorkspaces          map[string]bool              // orgUUID set
	orgMemberships         map[string]map[string]string // orgUUID → user → role
	childWorkspaces        map[string]map[string]bool   // orgUUID → wsUUID set
	wsDisplayNames         map[wsKey]string             // (org,ws) → display
	wsDeletionAnnos        map[wsKey]time.Time          // (org,ws) → timestamp
	wsDeletionForced       map[wsKey]bool               // (org,ws) → deletion-forced marker
	setForcedCalls         map[wsKey]int                // (org,ws) → count
	mcpServerCalls         map[wsKey]int                // (org,ws) → count
	railgridBindingCalls   map[wsKey]int                // (org,ws) → count
	workspaceAdmins        map[wsKey]map[string]bool    // (org,ws) → rbacIdentity set
	providerSetupPending   bool
	providerBindings       map[wsKey]map[string]string // (org,ws) → provider → binding name
	providerBindCalls      map[wsKey]int               // (org,ws) → count
	setDeletionCalls       map[wsKey]int               // (org,ws) → count
	setDeletionConflicts   map[wsKey]int               // conflicts to inject before a successful write
	clearDeletionCalls     map[wsKey]int               // (org,ws) → count
	clearDeletionConflicts map[wsKey]int               // conflicts to inject before a successful clear
	clearDeletionRaceStamp map[wsKey]time.Time         // marker written by an injected clear race

	// Admin claims migration (admin_provider_claims.go). bindingClaims is the
	// claim set each binding currently holds, keyed "group/resource", so a
	// re-accept can report "already correct" the way the real one does.
	bindingClaims map[wsKey][]string
	// enableClaims is what EnsureProviderAPIBinding was last asked to write
	// per (org,ws): "group/resource" → accepted.
	enableClaims     map[wsKey]map[string]bool
	reacceptCalls    map[wsKey]int
	reacceptErr      map[wsKey]error
	listForExportErr error
}

type wsKey struct{ Org, WS string }

func newFakeOps() *fakeOps {
	return &fakeOps{
		orgWorkspaces:          map[string]bool{},
		orgMemberships:         map[string]map[string]string{},
		childWorkspaces:        map[string]map[string]bool{},
		wsDisplayNames:         map[wsKey]string{},
		wsDeletionAnnos:        map[wsKey]time.Time{},
		wsDeletionForced:       map[wsKey]bool{},
		setForcedCalls:         map[wsKey]int{},
		mcpServerCalls:         map[wsKey]int{},
		railgridBindingCalls:   map[wsKey]int{},
		workspaceAdmins:        map[wsKey]map[string]bool{},
		providerBindings:       map[wsKey]map[string]string{},
		providerBindCalls:      map[wsKey]int{},
		setDeletionCalls:       map[wsKey]int{},
		setDeletionConflicts:   map[wsKey]int{},
		clearDeletionCalls:     map[wsKey]int{},
		clearDeletionConflicts: map[wsKey]int{},
		clearDeletionRaceStamp: map[wsKey]time.Time{},
		bindingClaims:          map[wsKey][]string{},
		reacceptCalls:          map[wsKey]int{},
		reacceptErr:            map[wsKey]error{},
	}
}

func (f *fakeOps) EnsureOrgWorkspace(_ context.Context, orgUUID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.orgWorkspaces[orgUUID] = true
	return nil
}

func (f *fakeOps) EnsureOrgMembership(_ context.Context, orgUUID, userName, role string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.orgMemberships[orgUUID] == nil {
		f.orgMemberships[orgUUID] = map[string]string{}
	}
	f.orgMemberships[orgUUID][userName] = role
	return nil
}

func (f *fakeOps) ListOrgMemberships(_ context.Context, orgUUID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.orgMemberships[orgUUID]))
	for u := range f.orgMemberships[orgUUID] {
		out = append(out, u)
	}
	return out, nil
}

func (f *fakeOps) GetOrgMembershipRole(_ context.Context, orgUUID, userName string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m, ok := f.orgMemberships[orgUUID]; ok {
		if role, ok := m[userName]; ok {
			return role, nil
		}
	}
	// Typed NotFound, matching the real Bootstrapper (whose Get surfaces the
	// dynamic client's error). addWorkspaceMembership branches on
	// apierrors.IsNotFound to decide whether to cascade an org membership.
	return "", apierrors.NewNotFound(schema.GroupResource{Group: "tenants.railgrid.ai", Resource: "memberships"}, userName)
}

func (f *fakeOps) PatchOrgMembershipRole(_ context.Context, orgUUID, userName, role string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.orgMemberships[orgUUID]; !ok {
		return fmt.Errorf("org %s not found", orgUUID)
	}
	f.orgMemberships[orgUUID][userName] = role
	return nil
}

func (f *fakeOps) DeleteOrgMembership(_ context.Context, orgUUID, userName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m, ok := f.orgMemberships[orgUUID]; ok {
		delete(m, userName)
	}
	return nil
}

func (f *fakeOps) EnsureChildWorkspace(_ context.Context, orgUUID, wsUUID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.childWorkspaces[orgUUID] == nil {
		f.childWorkspaces[orgUUID] = map[string]bool{}
	}
	f.childWorkspaces[orgUUID][wsUUID] = true
	return nil
}

func (f *fakeOps) EnsureChildWorkspaceRailgridBinding(_ context.Context, orgUUID, wsUUID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.railgridBindingCalls[wsKey{orgUUID, wsUUID}]++
	return nil
}

func (f *fakeOps) EnsureChildWorkspaceDefaultMCPServer(_ context.Context, orgUUID, wsUUID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mcpServerCalls[wsKey{orgUUID, wsUUID}]++
	return nil
}

// EnsureProviderAPIBinding is the test stub for the server-side
// provider-enable handler. The handler is exercised via its own
// dedicated tests; for the existing org/workspace flows it just needs
// to not error.
func (f *fakeOps) EnsureProviderAPIBinding(_ context.Context, orgUUID, wsUUID, bindingName, _, _ string, claims []kcp.ProviderClaim) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := wsKey{orgUUID, wsUUID}
	if f.enableClaims == nil {
		f.enableClaims = map[wsKey]map[string]bool{}
	}
	f.enableClaims[key] = map[string]bool{}
	for _, c := range claims {
		f.enableClaims[key][c.Group+"/"+c.Resource] = c.Accepted
	}
	if f.providerBindings[key] == nil {
		f.providerBindings[key] = map[string]string{}
	}
	f.providerBindings[key][bindingName] = bindingName
	f.providerBindCalls[key]++
	return nil
}

func (f *fakeOps) ProviderSetupPending(_ context.Context, _, _, _ string) (bool, error) {
	return f.providerSetupPending, nil
}

func (f *fakeOps) SetupProviderAPIBinding(ctx context.Context, orgUUID, wsUUID, bindingName, exportPath, exportName string, prepare func() ([]kcp.ProviderClaim, error)) (bool, error) {
	f.mu.Lock()
	_, exists := f.providerBindings[wsKey{orgUUID, wsUUID}][bindingName]
	f.mu.Unlock()
	if exists {
		return false, nil
	}
	claims, err := prepare()
	if err != nil {
		return false, err
	}
	err = f.EnsureProviderAPIBinding(ctx, orgUUID, wsUUID, bindingName, exportPath, exportName, claims)
	return err == nil, err
}

// ListProviderAPIBindings is the test stub for the read-side provider-enable
// handler. It returns a copy so handlers cannot mutate fake state by accident.
func (f *fakeOps) ListProviderAPIBindings(_ context.Context, orgUUID, wsUUID string) (map[string]kcp.ProviderBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := wsKey{orgUUID, wsUUID}
	out := make(map[string]kcp.ProviderBinding, len(f.providerBindings[key]))
	for providerName, bindingName := range f.providerBindings[key] {
		// The fake records platform bindings; tests that need the self-hosted
		// shape assert on the real bootstrapper instead.
		out[providerName] = kcp.ProviderBinding{
			Name:       bindingName,
			ExportPath: kcppaths.ProviderPath(providerName),
		}
	}
	return out, nil
}

// ListProviderAPIBindingsForExport / ReacceptProviderAPIBindingClaims back the
// admin claims migration (admin_provider_claims.go). The fake models the fleet
// as the bindings recorded per workspace plus, per binding, the claim set the
// tenant currently holds — enough to tell "rewritten" from "already correct"
// and to make one workspace fail without touching the others.
func (f *fakeOps) ListProviderAPIBindingsForExport(_ context.Context, exportPath, exportName string) ([]kcp.ProviderBindingRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listForExportErr != nil {
		return nil, f.listForExportErr
	}
	var out []kcp.ProviderBindingRef
	for key, bindings := range f.providerBindings {
		for providerName, bindingName := range bindings {
			if kcppaths.ProviderPath(providerName) != exportPath || providerName != exportName {
				continue
			}
			out = append(out, kcp.ProviderBindingRef{
				OrgUUID:       key.Org,
				WorkspaceUUID: key.WS,
				BindingName:   bindingName,
			})
		}
	}
	// Deterministic order: the handler's counts do not depend on it, but a
	// test asserting on failed[] does.
	sort.Slice(out, func(i, j int) bool {
		if out[i].OrgUUID != out[j].OrgUUID {
			return out[i].OrgUUID < out[j].OrgUUID
		}
		return out[i].WorkspaceUUID < out[j].WorkspaceUUID
	})
	return out, nil
}

func (f *fakeOps) ReacceptProviderAPIBindingClaims(_ context.Context, ref kcp.ProviderBindingRef, _, _ string, claims []kcp.ProviderClaim) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := wsKey{ref.OrgUUID, ref.WorkspaceUUID}
	if err := f.reacceptErr[key]; err != nil {
		return false, err
	}
	f.reacceptCalls[key]++
	want := make([]string, 0, len(claims))
	for _, c := range claims {
		want = append(want, c.Group+"/"+c.Resource)
	}
	if reflect.DeepEqual(f.bindingClaims[key], want) {
		return false, nil
	}
	if f.bindingClaims == nil {
		f.bindingClaims = map[wsKey][]string{}
	}
	f.bindingClaims[key] = want
	return true, nil
}

func (f *fakeOps) DeleteProviderAPIBinding(_ context.Context, orgUUID, wsUUID, providerName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.providerBindings[wsKey{orgUUID, wsUUID}], providerName)
	return nil
}

func (f *fakeOps) ListAppAccessGrants(_ context.Context, _, _ string) ([]kcp.AppAccessGrant, error) {
	return nil, nil
}

func (f *fakeOps) RemoveAppAccessGrant(_ context.Context, _, _, _ string) error {
	return nil
}

func (f *fakeOps) ListChildTeamWorkspaces(_ context.Context, orgUUID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.childWorkspaces[orgUUID]))
	for ws := range f.childWorkspaces[orgUUID] {
		// Mirror the real implementation: the org-providers container is not a
		// team workspace and must never surface in a tenant-facing list.
		if ws == kcppaths.OrgProvidersWorkspaceName {
			continue
		}
		out = append(out, ws)
	}
	return out, nil
}

func (f *fakeOps) GetWorkspaceDisplayName(_ context.Context, orgUUID, wsUUID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.childWorkspaces[orgUUID][wsUUID]; !ok {
		return "", fmt.Errorf("workspace not found")
	}
	return f.wsDisplayNames[wsKey{orgUUID, wsUUID}], nil
}

func (f *fakeOps) SetWorkspaceDisplayName(_ context.Context, orgUUID, wsUUID, displayName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wsDisplayNames[wsKey{orgUUID, wsUUID}] = displayName
	return nil
}

func (f *fakeOps) GetWorkspaceDeletionRequestedAt(_ context.Context, orgUUID, wsUUID string) (*time.Time, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.wsDeletionAnnos[wsKey{orgUUID, wsUUID}]
	if !ok {
		return nil, false, nil
	}
	tt := t
	return &tt, true, nil
}

func (f *fakeOps) SetWorkspaceDeletionAnnotation(_ context.Context, orgUUID, wsUUID string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := wsKey{orgUUID, wsUUID}
	f.setDeletionCalls[key]++
	if f.setDeletionConflicts[key] > 0 {
		f.setDeletionConflicts[key]--
		return apierrors.NewConflict(schema.GroupResource{Group: "tenancy.kcp.io", Resource: "workspaces"}, wsUUID, fmt.Errorf("injected update conflict"))
	}
	if _, exists := f.wsDeletionAnnos[key]; exists {
		return nil
	}
	f.wsDeletionAnnos[key] = at
	return nil
}

func (f *fakeOps) GetWorkspaceDeletionForced(_ context.Context, orgUUID, wsUUID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wsDeletionForced[wsKey{orgUUID, wsUUID}], nil
}

func (f *fakeOps) SetWorkspaceDeletionForced(_ context.Context, orgUUID, wsUUID string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := wsKey{orgUUID, wsUUID}
	f.setForcedCalls[key]++
	if _, ok := f.childWorkspaces[orgUUID][wsUUID]; !ok {
		return apierrors.NewNotFound(schema.GroupResource{Group: "tenancy.kcp.io", Resource: "workspaces"}, wsUUID)
	}
	// Mirror the bootstrapper: one write that keeps an earlier timestamp
	// and only adds the forced marker.
	if _, exists := f.wsDeletionAnnos[key]; !exists {
		f.wsDeletionAnnos[key] = at
	}
	f.wsDeletionForced[key] = true
	return nil
}

func (f *fakeOps) ClearWorkspaceDeletionAnnotation(_ context.Context, orgUUID, wsUUID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := wsKey{orgUUID, wsUUID}
	f.clearDeletionCalls[key]++
	if f.wsDeletionForced[key] {
		return kcp.ErrWorkspaceDeletionForced
	}
	if f.clearDeletionConflicts[key] > 0 {
		f.clearDeletionConflicts[key]--
		if stamp, ok := f.clearDeletionRaceStamp[key]; ok {
			f.wsDeletionAnnos[key] = stamp
		}
		return apierrors.NewConflict(schema.GroupResource{Group: "tenancy.kcp.io", Resource: "workspaces"}, wsUUID, fmt.Errorf("injected update conflict"))
	}
	delete(f.wsDeletionAnnos, key)
	return nil
}

func (f *fakeOps) GetChildWorkspaceClusterName(_ context.Context, orgUUID, wsUUID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.childWorkspaces[orgUUID][wsUUID]; !ok {
		return "", fmt.Errorf("workspace not found")
	}
	// Deterministic fake cluster name; the kubeconfig handler only needs a
	// non-empty value to build a valid /clusters/<name> URL in tests.
	return "fake-" + wsUUID, nil
}

func (f *fakeOps) ListMCPServers(_ context.Context, _ string) ([]kcp.MCPServerInfo, error) {
	return []kcp.MCPServerInfo{{Name: "default", Phase: "Ready"}}, nil
}

func (f *fakeOps) CreateMCPServer(_ context.Context, _, _, _, _ string, _ bool) error { return nil }

func (f *fakeOps) UpdateMCPServer(_ context.Context, _, _, _, _ string, _ bool) error { return nil }

func (f *fakeOps) DeleteMCPServer(_ context.Context, _, _, expectedUID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mcpDeleteUID = expectedUID
	f.mcpDeleteCalls++
	return f.mcpDeleteErr
}

func (f *fakeOps) GetMCPServerToken(_ context.Context, clusterName, name string) (string, error) {
	if clusterName == "" || name == "" {
		return "", nil
	}
	return "fake-mcp-token", nil
}

func (f *fakeOps) EnsureChildWorkspaceAdmin(_ context.Context, orgUUID, wsUUID, rbacIdentity string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.childWorkspaces[orgUUID][wsUUID]; !ok {
		return fmt.Errorf("workspace not found")
	}
	if f.workspaceAdmins == nil {
		f.workspaceAdmins = map[wsKey]map[string]bool{}
	}
	key := wsKey{orgUUID, wsUUID}
	if f.workspaceAdmins[key] == nil {
		f.workspaceAdmins[key] = map[string]bool{}
	}
	f.workspaceAdmins[key][rbacIdentity] = true
	return nil
}

func (f *fakeOps) RevokeChildWorkspaceAdmin(_ context.Context, orgUUID, wsUUID, rbacIdentity string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.workspaceAdmins[wsKey{orgUUID, wsUUID}], rbacIdentity)
	return nil
}

func (f *fakeOps) ListOrgMembershipRoles(_ context.Context, orgUUID string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for u, r := range f.orgMemberships[orgUUID] {
		out[u] = r
	}
	return out, nil
}

// ===== test fixtures =====

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := tenancyv1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("scheme: %v", err)
	}
	return s
}

func newTestManager(t *testing.T, objects ...runtime.Object) (*Manager, *fakeOps, dynamic.Interface) {
	t.Helper()
	scheme := newTestScheme(t)
	gvrToListKind := map[schema.GroupVersionResource]string{
		railgridclient.OrganizationGVR:        "OrganizationList",
		railgridclient.UserGVR:                "UserList",
		railgridclient.UserMembershipIndexGVR: "UserMembershipIndexList",
		railgridclient.GrantGVR:               "GrantList",
	}
	// Use the customListKinds variant with no seed objects, then seed
	// via the dynamic client so the GVR/Kind mapping is exercised
	// the same way our handlers exercise it (via Create on the
	// underlying client). Lets us seed UMI objects whose default
	// pluralization (usermembershipindexs) wouldn't match the
	// canonical GVR (usermembershipindices).
	// Users are seeded as typed objects at construction so the fake's
	// typed List reactor can convert them back — resolveUser relies on
	// List for email/rbacIdentity lookups. Objects seeded post-hoc via
	// the dynamic client's Create (below) are stored unstructured, which
	// the fake's typed List can't convert. Org/UMI don't need List, and
	// UMI in particular must be seeded via Create to dodge the fake's
	// default (wrong) pluralization — see the comment above.
	var typedSeed []runtime.Object
	var createSeed []runtime.Object
	for _, obj := range objects {
		switch obj.(type) {
		case *tenancyv1alpha1.User, *tenancyv1alpha1.Organization:
			// Organizations are typed too: the createOrg quota counter
			// Lists them by label, which the fake can only serve for typed
			// seeds.
			typedSeed = append(typedSeed, obj)
		default:
			createSeed = append(createSeed, obj)
		}
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrToListKind, typedSeed...)
	client := railgridclient.NewFromDynamic(dyn)
	for _, obj := range createSeed {
		seedObject(t, client, obj)
	}
	ops := newFakeOps()
	mgr := NewManager(client, ops)
	return mgr, ops, dyn
}

// seedObject writes a fixture into the fake via the typed client
// surface so the GVR mapping is identical to what handlers use.
func seedObject(t *testing.T, client *railgridclient.Client, obj runtime.Object) {
	t.Helper()
	ctx := context.Background()
	switch o := obj.(type) {
	case *tenancyv1alpha1.Organization:
		if _, err := client.Organizations().Create(ctx, o, metav1.CreateOptions{}); err != nil {
			t.Fatalf("seeding Organization: %v", err)
		}
	case *tenancyv1alpha1.User:
		if _, err := client.Users().Create(ctx, o, metav1.CreateOptions{}); err != nil {
			t.Fatalf("seeding User: %v", err)
		}
	case *tenancyv1alpha1.UserMembershipIndex:
		if _, err := client.UserMembershipIndices().Create(ctx, o, metav1.CreateOptions{}); err != nil {
			t.Fatalf("seeding UMI: %v", err)
		}
	default:
		t.Fatalf("seedObject: unsupported type %T", obj)
	}
}

func newTestServer(t *testing.T, mgr *Manager, tc tenant.TenantContext, providerUIGrants ...*hubproviders.UIGrantHandler) *httptest.Server {
	t.Helper()
	h := NewHandler(mgr)
	if len(providerUIGrants) > 0 {
		h.SetProviderUIGrantHandler(providerUIGrants[0])
	}
	r := mux.NewRouter()

	userOnly := r.PathPrefix("/api").Subrouter()
	userOnly.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(tenant.WithContext(req.Context(), tenant.TenantContext{User: tc.User})))
		})
	})
	h.RegisterUserOnly(userOnly)

	tenantSub := r.PathPrefix("/api/orgs").Subrouter()
	tenantSub.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(tenant.WithContext(req.Context(), tc)))
		})
	})
	h.RegisterTenantScoped(tenantSub)
	return httptest.NewServer(r)
}

// adminTC and memberTC model what tenant.Middleware attaches. For an
// org-scope context (ws == "") the org role is the role itself; for a
// workspace-scope one it is the caller's separate org-scope role, which these
// helpers take to be the same as the workspace role. Use tcWithOrgRole to
// model a workspace admin who is not an org admin.
func adminTC(user, org, ws string) tenant.TenantContext {
	return tcWithOrgRole(user, org, ws, tenancyv1alpha1.MembershipRoleAdmin, tenancyv1alpha1.MembershipRoleAdmin)
}

func memberTC(user, org, ws string) tenant.TenantContext {
	return tcWithOrgRole(user, org, ws, tenancyv1alpha1.MembershipRoleMember, tenancyv1alpha1.MembershipRoleMember)
}

func tcWithOrgRole(user, org, ws, role, orgRole string) tenant.TenantContext {
	return tenant.TenantContext{User: user, OrgUUID: org, WorkspaceUUID: ws, Role: role, OrgRole: orgRole}
}

func TestListOrgs_SuppressesSoftDeleted(t *testing.T) {
	now := metav1.NewTime(time.Now())
	umi := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "alice"},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{
			Entries: []tenancyv1alpha1.MembershipIndexEntry{
				{OrgUUID: "org-a", OrgDisplayName: "A", Role: "admin"},
				{OrgUUID: "org-b", OrgDisplayName: "B", Role: "member", SoftDeletedAt: &now},
			},
		},
	}
	mgr, _, _ := newTestManager(t, umi)
	srv := newTestServer(t, mgr, adminTC("alice", "", ""))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/orgs")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: got %d", resp.StatusCode)
	}
	var list ListResponse[OrgView]
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].UUID != "org-a" {
		t.Errorf("Items: %#v", list.Items)
	}
}

func TestListWorkspaces_PreservesSoftDeletedWorkspaceAdminRole(t *testing.T) {
	requestedAt := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	softDeletedAt := metav1.NewTime(requestedAt)
	umi := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "alice"},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{
			Entries: []tenancyv1alpha1.MembershipIndexEntry{{
				OrgUUID:              "org-a",
				WorkspaceUUID:        "ws-1",
				Role:                 tenancyv1alpha1.MembershipRoleAdmin,
				SoftDeletedAt:        &softDeletedAt,
				WorkspaceDisplayName: "Platform",
			}},
		},
	}
	mgr, ops, _ := newTestManager(t, umi)
	if err := ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1"); err != nil {
		t.Fatalf("seed child workspace: %v", err)
	}
	ops.wsDisplayNames[wsKey{"org-a", "ws-1"}] = "Platform"
	ops.wsDeletionAnnos[wsKey{"org-a", "ws-1"}] = requestedAt

	for name, tc := range map[string]tenant.TenantContext{
		"org admin":       adminTC("alice", "org-a", ""),
		"workspace admin": memberTC("alice", "org-a", ""),
	} {
		t.Run(name, func(t *testing.T) {
			srv := newTestServer(t, mgr, tc)
			defer srv.Close()

			resp, err := http.Get(srv.URL + "/api/orgs/org-a/workspaces")
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status: got %d, want 200", resp.StatusCode)
			}
			var list ListResponse[WorkspaceView]
			if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if len(list.Items) != 1 {
				t.Fatalf("items: got %#v, want one soft-deleted workspace", list.Items)
			}
			got := list.Items[0]
			if got.UUID != "ws-1" || got.Role != tenancyv1alpha1.MembershipRoleAdmin {
				t.Errorf("workspace projection: got %#v, want ws-1/admin", got)
			}
			if got.DeletionRequestedAt == nil || !got.DeletionRequestedAt.Equal(requestedAt) {
				t.Errorf("deletion timestamp: got %v, want %v", got.DeletionRequestedAt, requestedAt)
			}
		})
	}
}

func TestCreateOrg_ValidatesAndPersists(t *testing.T) {
	mgr, ops, dyn := newTestManager(t)
	// Simulate the asynchronous controller publishing access readiness after
	// a pending read. The request handler must only observe this handoff.
	reads := 0
	dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("get", "organizations", func(action ktesting.Action) (bool, runtime.Object, error) {
		reads++
		if reads == 1 {
			return false, nil, nil
		}
		name := action.(ktesting.GetAction).GetName()
		obj, err := dyn.(*dynamicfake.FakeDynamicClient).Tracker().Get(railgridclient.OrganizationGVR, "", name)
		if err != nil {
			return true, nil, err
		}
		org := obj.(*unstructured.Unstructured).DeepCopy()
		_ = unstructured.SetNestedSlice(org.Object, []interface{}{
			map[string]interface{}{"type": tenancyv1alpha1.OrganizationConditionMembershipReady, "status": "True"},
			map[string]interface{}{"type": tenancyv1alpha1.OrganizationConditionIndexSynced, "status": "True"},
		}, "status", "conditions")
		return true, org, nil
	})
	srv := newTestServer(t, mgr, adminTC("alice", "", ""))
	defer srv.Close()

	// missing displayName → 400
	body, _ := json.Marshal(CreateOrgRequest{})
	resp, _ := http.Post(srv.URL+"/api/orgs", "application/json", jsonBody(body))
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("missing displayName: got %d, want 400", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// A retried onboarding request returns the same organization.
	requestID := uuid.Must(uuid.NewV7()).String()
	stale, _ := json.Marshal(CreateOrgRequest{DisplayName: "acme", RequestID: "df093ac1-ea4b-4386-a7ce-9417b184855b"})
	resp, _ = http.Post(srv.URL+"/api/orgs", "application/json", jsonBody(stale))
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("version 4 request ID: got %d, want 400", resp.StatusCode)
	}
	_ = resp.Body.Close()
	body, _ = json.Marshal(CreateOrgRequest{DisplayName: "acme", RequestID: requestID})
	resp, _ = http.Post(srv.URL+"/api/orgs", "application/json", jsonBody(body))
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("happy: got %d, want 201", resp.StatusCode)
	}
	var view OrgView
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatalf("decode: %v", err)
	}
	_ = resp.Body.Close()
	if view.DisplayName != "acme" || view.UUID == "" || view.UUID == requestID {
		t.Errorf("view: %#v", view)
	}
	forbidden, err := http.Post(srv.URL+"/api/orgs", "application/json", jsonBody(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = forbidden.Body.Close()
	if forbidden.StatusCode != http.StatusForbidden {
		t.Fatalf("replay without current admin membership: got %d", forbidden.StatusCode)
	}
	ops.mu.Lock()
	ops.orgMemberships[view.UUID] = map[string]string{"alice": tenancyv1alpha1.MembershipRoleAdmin}
	ops.mu.Unlock()
	replay, err := http.Post(srv.URL+"/api/orgs", "application/json", jsonBody(body))
	if err != nil {
		t.Fatal(err)
	}
	var replayed OrgView
	if err := json.NewDecoder(replay.Body).Decode(&replayed); err != nil {
		t.Fatalf("decode replay: %v", err)
	}
	_ = replay.Body.Close()
	if replay.StatusCode != http.StatusCreated || replayed.UUID != view.UUID {
		t.Fatalf("create replay: status %d, organization %#v", replay.StatusCode, replayed)
	}
	// The same key asking for different policies did not get them.
	changed, _ := json.Marshal(CreateOrgRequest{DisplayName: "acme", RequestID: requestID, CatalogEntryCreation: tenancyv1alpha1.CatalogEntryCreationMembers})
	conflict, err := http.Post(srv.URL+"/api/orgs", "application/json", jsonBody(changed))
	if err != nil {
		t.Fatal(err)
	}
	_ = conflict.Body.Close()
	if conflict.StatusCode != http.StatusConflict {
		t.Fatalf("replay with different policies: got %d, want 409", conflict.StatusCode)
	}
	created, err := mgr.client.Organizations().Get(context.Background(), view.UUID, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if created.Labels[tenancyv1alpha1.OrganizationCreatorLabel] != "alice" || created.Annotations[tenancyv1alpha1.OrganizationBootstrapAnnotation] != tenancyv1alpha1.OrganizationBootstrapVersion {
		t.Fatalf("missing common bootstrap metadata: %#v", created.ObjectMeta)
	}
	if created.Status.DefaultWorkspace != "" {
		t.Fatal("REST must leave workspace allocation to the controller")
	}
	if reads < 2 {
		t.Fatal("creation returned before controller access readiness")
	}
	if len(ops.orgWorkspaces) != 0 || len(ops.orgMemberships) != 1 || len(ops.orgMemberships[view.UUID]) != 1 {
		t.Fatal("REST creation must not write access concurrently with the controller")
	}
}

// O-5: a user at their organizations cap gets a 409 before anything is
// written. The cap is the Manager's; personal organizations do not count,
// organizations inside their soft-delete window still do.
func TestCreateOrg_RefusesAtTheOrganizationsCap(t *testing.T) {
	stamp := metav1.NewTime(time.Now().UTC())
	owned := func(name string, personal bool, deleting bool) *tenancyv1alpha1.Organization {
		o := &tenancyv1alpha1.Organization{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: "alice"}},
			Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: name, Personal: personal},
		}
		if deleting {
			o.Status.DeletionRequestedAt = &stamp
		}
		return o
	}
	mgr, _, _ := newTestManager(t,
		owned("personal", true, false),
		owned("org-a", false, false),
		owned("org-b", false, false),
		owned("org-gone", false, true),
		&tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: "someone-elses", Labels: map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: "bob"}}, Spec: tenancyv1alpha1.OrganizationSpec{DisplayName: "x"}},
	)
	// alice has org-a, org-b and org-gone (in its grace window): three.
	mgr.WithOrgCaps(quota.Caps{Organizations: 3, FreeOrganizations: 99})
	srv := newTestServer(t, mgr, adminTC("alice", "", ""))
	defer srv.Close()

	body, _ := json.Marshal(CreateOrgRequest{DisplayName: "third"})
	resp, err := http.Post(srv.URL+"/api/orgs", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("status: got %d, want 409", resp.StatusCode)
	}
	var status map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&status)
	if status["reason"] != "QuotaExceeded" || !strings.Contains(status["message"].(string), "3 of 3") {
		t.Fatalf("status body = %v", status)
	}
	list, err := mgr.client.Organizations().List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list organizations: %v", err)
	}
	if len(list.Items) != 5 {
		t.Fatalf("an organization was created despite the cap: %d items", len(list.Items))
	}

	// One more allowed raises the cap: the live count (3) is now under it.
	mgr.WithOrgCaps(quota.Caps{Organizations: 4, FreeOrganizations: 99})
	// The create handler waits for controller conditions; the fake never sets
	// them, so a short request timeout stands in for "got past the quota".
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/orgs", jsonBody(body))
	req.Header.Set("Content-Type", "application/json")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	resp2, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err == nil {
		_ = resp2.Body.Close()
		t.Fatalf("expected the create to be waiting on the controller, got %d", resp2.StatusCode)
	}
	// (The fake cannot list a tracker that mixes typed seeds with the
	// unstructured object the handler just created, so the created object is
	// not counted here; the timeout above is the evidence the cap passed.)
}

// Two concurrent creates at cap-1 must not both pass: the per-user lock
// serializes the count and the Create, so exactly one organization is
// written and the other request gets the 409. Run under -race.
func TestCreateOrg_ConcurrentCreatesAtCapMinusOne(t *testing.T) {
	mgr, _, dyn := newTestManager(t)
	mgr.WithOrgCaps(quota.Caps{Organizations: 1, FreeOrganizations: 99})
	// The handler's quota count Lists Organizations through the typed client.
	// Once a create has stored an unstructured object, neither the fake's
	// List nor its tracker can convert the mixed contents, so record every
	// created object here and serve the list from that record (the fake
	// still applies the label selector afterwards). The test starts with no
	// organizations, so the record is the whole population.
	var mu sync.Mutex
	var created []tenancyv1alpha1.Organization
	fake := dyn.(*dynamicfake.FakeDynamicClient)
	fake.PrependReactor("create", "organizations", func(action ktesting.Action) (bool, runtime.Object, error) {
		u, ok := action.(ktesting.CreateAction).GetObject().(*unstructured.Unstructured)
		if !ok {
			return true, nil, fmt.Errorf("unexpected create object %T", action.(ktesting.CreateAction).GetObject())
		}
		var o tenancyv1alpha1.Organization
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &o); err != nil {
			return true, nil, err
		}
		mu.Lock()
		created = append(created, o)
		mu.Unlock()
		return false, nil, nil
	})
	fake.PrependReactor("list", "organizations", func(ktesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		out := &tenancyv1alpha1.OrganizationList{Items: append([]tenancyv1alpha1.Organization(nil), created...)}
		return true, out, nil
	})
	creates := func() int32 {
		mu.Lock()
		defer mu.Unlock()
		return int32(len(created))
	}
	srv := newTestServer(t, mgr, adminTC("alice", "", ""))
	defer srv.Close()

	const n = 4
	var wg sync.WaitGroup
	var conflicts atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, _ := json.Marshal(CreateOrgRequest{DisplayName: "race"})
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/orgs", jsonBody(body))
			req.Header.Set("Content-Type", "application/json")
			// The one request that passes the quota waits on controller
			// conditions the fake never sets; cut it short.
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			resp, err := http.DefaultClient.Do(req.WithContext(ctx))
			if err != nil {
				return
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode == http.StatusConflict {
				conflicts.Add(1)
			} else {
				b, _ := io.ReadAll(resp.Body)
				t.Logf("unexpected response %d: %s", resp.StatusCode, b)
			}
		}()
	}
	wg.Wait()
	if got := creates(); got != 1 {
		t.Fatalf("organizations created = %d, want exactly 1", got)
	}
	if got := conflicts.Load(); got != n-1 {
		t.Fatalf("409 responses = %d, want %d", got, n-1)
	}
}

// A cap of 0 organizations denies the first create with its own message,
// instead of silently falling back to the hub default.
func TestCreateOrg_ZeroCapDenies(t *testing.T) {
	mgr, _, _ := newTestManager(t)
	mgr.WithOrgCaps(quota.Caps{Organizations: 0, FreeOrganizations: 1})
	srv := newTestServer(t, mgr, adminTC("alice", "", ""))
	defer srv.Close()
	body, _ := json.Marshal(CreateOrgRequest{DisplayName: "first"})
	resp, err := http.Post(srv.URL+"/api/orgs", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("status: got %d, want 409", resp.StatusCode)
	}
	var status map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&status)
	if status["reason"] != "QuotaExceeded" || !strings.Contains(status["message"].(string), "does not allow") {
		t.Fatalf("status body = %v", status)
	}
}

// freeCapFixture seeds the organizations alice touches for the
// free-organizations cap: she administers org-free (bob's, on the free plan)
// and org-paid (on a plan), is only a member of org-member (with a workspace
// admin role that must not count), and her index still names org-vanished,
// whose Organization is gone. Her personal organization never counts.
func freeCapFixture(t *testing.T, users ...runtime.Object) *Manager {
	t.Helper()
	orgOn := func(name, plan string, personal bool) *tenancyv1alpha1.Organization {
		return &tenancyv1alpha1.Organization{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: "bob"}},
			Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: name, Personal: personal, Plan: plan},
		}
	}
	admin, member := tenancyv1alpha1.MembershipRoleAdmin, tenancyv1alpha1.MembershipRoleMember
	umi := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "alice"},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{
			{OrgUUID: "personal", Role: admin, Personal: true},
			{OrgUUID: "org-free", Role: admin},
			{OrgUUID: "org-free", WorkspaceUUID: "ws-1", Role: admin},
			{OrgUUID: "org-paid", Role: admin},
			{OrgUUID: "org-member", Role: member},
			{OrgUUID: "org-member", WorkspaceUUID: "ws-2", Role: admin},
			{OrgUUID: "org-vanished", Role: admin},
		}},
	}
	objs := append([]runtime.Object{
		orgOn("personal", "", true),
		orgOn("org-free", "", false),
		orgOn("org-paid", "team", false),
		orgOn("org-member", "", false),
		umi,
	}, users...)
	mgr, _, _ := newTestManager(t, objs...)
	return mgr
}

// expectQuotaExceeded posts a create and checks the 409 carries fragments
// of the hub's sentence.
func expectQuotaExceeded(t *testing.T, url string, body []byte, fragments ...string) {
	t.Helper()
	resp, err := http.Post(url+"/api/orgs", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusConflict {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status: got %d, want 409: %s", resp.StatusCode, b)
	}
	var status map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&status)
	msg, _ := status["message"].(string)
	if status["reason"] != "QuotaExceeded" {
		t.Fatalf("status body = %v", status)
	}
	for _, f := range fragments {
		if !strings.Contains(msg, f) {
			t.Fatalf("message %q lacks %q", msg, f)
		}
	}
}

// expectPassedQuota posts a create and takes the handler waiting on controller
// conditions the fake never sets as the evidence that the quota check passed;
// a 409 would have come back at once. The fake cannot list a tracker that
// mixes typed seeds with the object this creates, so it is a test's last
// request.
func expectPassedQuota(t *testing.T, url string, body []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url+"/api/orgs", jsonBody(body))
	req.Header.Set("Content-Type", "application/json")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err == nil {
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected the create to be waiting on the controller, got %d: %s", resp.StatusCode, b)
	}
}

// O-5: the free-organizations cap counts the non-personal organizations on
// the free plan the user administers today, from their membership index, not
// the ones they created: an admin who was invited is charged for it, a
// creator who handed the organization over is not.
func TestCreateOrg_RefusesAtTheFreeOrganizationsCap(t *testing.T) {
	mgr := freeCapFixture(t)
	mgr.WithOrgCaps(quota.Caps{Organizations: 10, FreeOrganizations: 1}).WithFreePlan("free", nil)
	srv := newTestServer(t, mgr, adminTC("alice", "", ""))
	defer srv.Close()

	body, _ := json.Marshal(CreateOrgRequest{DisplayName: "second free"})
	expectQuotaExceeded(t, srv.URL, body, "1 of 1", "free plan")

	// One more allowed: alice is under the cap again.
	mgr.WithOrgCaps(quota.Caps{Organizations: 10, FreeOrganizations: 2})
	expectPassedQuota(t, srv.URL, body)
}

// Without metering there are no allowances to multiply, and the
// free-organizations cap does not apply: neither on a hub with no metering
// workspace configured, nor on one whose workspace has no deployment in it
// (the e2e hubs, and a hub where metering went away).
func TestCreateOrg_FreeOrganizationsCapWaitsForMetering(t *testing.T) {
	t.Run("not configured", func(t *testing.T) {
		mgr := freeCapFixture(t)
		mgr.WithOrgCaps(quota.Caps{Organizations: 10, FreeOrganizations: 1})
		srv := newTestServer(t, mgr, adminTC("alice", "", ""))
		defer srv.Close()
		body, _ := json.Marshal(CreateOrgRequest{DisplayName: "second free"})
		expectPassedQuota(t, srv.URL, body)
	})
	t.Run("not installed", func(t *testing.T) {
		mgr := freeCapFixture(t)
		mgr.WithOrgCaps(quota.Caps{Organizations: 10, FreeOrganizations: 1}).WithFreePlan("free", func() bool { return false })
		srv := newTestServer(t, mgr, adminTC("alice", "", ""))
		defer srv.Close()
		body, _ := json.Marshal(CreateOrgRequest{DisplayName: "second free"})
		expectPassedQuota(t, srv.URL, body)
	})
}

// An organization the user created a moment ago counts against the free cap
// before the bootstrap controller has indexed their admin membership: the
// create lock is released after the Create, so a second request would
// otherwise read an index without the first organization and pass too.
// Once the index is synced, the index decides: a creator who handed the
// organization over is not charged for it.
func TestCreateOrg_FreeCapCountsACreatedOrganizationNotYetIndexed(t *testing.T) {
	body, _ := json.Marshal(CreateOrgRequest{DisplayName: "another free"})
	umi := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "alice"},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{
			{OrgUUID: "personal", Role: tenancyv1alpha1.MembershipRoleAdmin, Personal: true},
		}},
	}
	justCreated := func(synced bool) *tenancyv1alpha1.Organization {
		o := &tenancyv1alpha1.Organization{
			ObjectMeta: metav1.ObjectMeta{Name: "org-new", Labels: map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: "alice"}},
			Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "new"},
		}
		if synced {
			o.Status.Conditions = []metav1.Condition{{Type: tenancyv1alpha1.OrganizationConditionIndexSynced, Status: metav1.ConditionTrue, Reason: "Synced"}}
		}
		return o
	}

	t.Run("bootstrap pending counts", func(t *testing.T) {
		mgr, _, _ := newTestManager(t, umi, justCreated(false))
		mgr.WithOrgCaps(quota.Caps{Organizations: 10, FreeOrganizations: 1}).WithFreePlan("free", nil)
		srv := newTestServer(t, mgr, adminTC("alice", "", ""))
		defer srv.Close()
		expectQuotaExceeded(t, srv.URL, body, "1 of 1", "free plan")
	})
	t.Run("indexed and handed over does not", func(t *testing.T) {
		mgr, _, _ := newTestManager(t, umi, justCreated(true))
		mgr.WithOrgCaps(quota.Caps{Organizations: 10, FreeOrganizations: 1}).WithFreePlan("free", nil)
		srv := newTestServer(t, mgr, adminTC("alice", "", ""))
		defer srv.Close()
		expectPassedQuota(t, srv.URL, body)
	})
}

// The free cap reads the plan an organization's Entitlement is on when
// metering can say: a plan set there directly, or by a subscription, never
// reaches Organization.spec.plan.
func TestCreateOrg_FreeCapReadsTheEntitlementPlan(t *testing.T) {
	body, _ := json.Marshal(CreateOrgRequest{DisplayName: "another free"})
	mgr := freeCapFixture(t)
	mgr.WithOrgCaps(quota.Caps{Organizations: 10, FreeOrganizations: 1}).WithFreePlan("free", nil).
		WithOrgPlanSource(func(_ context.Context, org string) (string, bool, error) {
			if org == "org-free" {
				return "team", true, nil // upgraded on the Entitlement, spec.plan still empty
			}
			return "", false, nil
		})
	srv := newTestServer(t, mgr, adminTC("alice", "", ""))
	defer srv.Close()
	expectPassedQuota(t, srv.URL, body)
}

// A user whose membership index does not exist yet still has the
// organizations they created counted: two creates in a row from a new user
// must not both pass because neither sees an index.
func TestCreateOrg_FreeCapCountsACreatedOrganizationWithoutAnIndex(t *testing.T) {
	body, _ := json.Marshal(CreateOrgRequest{DisplayName: "another free"})
	justCreated := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-new", Labels: map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: "alice"}},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "new"},
	}
	mgr, _, _ := newTestManager(t, justCreated) // no UserMembershipIndex for alice
	mgr.WithOrgCaps(quota.Caps{Organizations: 10, FreeOrganizations: 1}).WithFreePlan("free", nil)
	srv := newTestServer(t, mgr, adminTC("alice", "", ""))
	defer srv.Close()
	expectQuotaExceeded(t, srv.URL, body, "1 of 1", "free plan")
}

// Bootstrap can finish between the two reads the free cap makes. The cap
// reads the organizations the user created before their index, so an
// organization whose admin entry lands and whose IndexSynced turns true
// while the cap is reading is still charged, exactly once.
func TestCreateOrg_FreeCapCountsAnOrganizationSyncedBetweenItsReads(t *testing.T) {
	body, _ := json.Marshal(CreateOrgRequest{DisplayName: "another free"})
	umi := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "alice"},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{
			{OrgUUID: "personal", Role: tenancyv1alpha1.MembershipRoleAdmin, Personal: true},
		}},
	}
	justCreated := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-new", Labels: map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: "alice"}},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "new"},
	}
	mgr, _, dyn := newTestManager(t, umi, justCreated)
	mgr.WithOrgCaps(quota.Caps{Organizations: 10, FreeOrganizations: 1}).WithFreePlan("free", nil)

	// The free cap's list of created organizations is the second such list
	// of the request (the organizations cap makes the first). Bootstrap
	// completes right then: the admin entry lands in the index, and the
	// organization the list hands back already reports IndexSynced. Read
	// the other way round (index first), the organization was in neither.
	lists := 0
	fake := dyn.(*dynamicfake.FakeDynamicClient)
	fake.PrependReactor("list", "organizations", func(ktesting.Action) (bool, runtime.Object, error) {
		lists++
		if lists != 2 {
			return false, nil, nil
		}
		// Through the tracker, not the client: the fake holds its lock while a
		// reactor runs, so a client call from here would deadlock.
		tracker := fake.Tracker()
		obj, err := tracker.Get(railgridclient.UserMembershipIndexGVR, "", "alice")
		if err != nil {
			return true, nil, err
		}
		idx := obj.(*unstructured.Unstructured)
		entries, _, _ := unstructured.NestedSlice(idx.Object, "spec", "entries")
		entries = append(entries, map[string]any{"orgUUID": "org-new", "role": tenancyv1alpha1.MembershipRoleAdmin})
		if err := unstructured.SetNestedSlice(idx.Object, entries, "spec", "entries"); err != nil {
			return true, nil, err
		}
		if err := tracker.Update(railgridclient.UserMembershipIndexGVR, idx, ""); err != nil {
			return true, nil, err
		}
		synced := justCreated.DeepCopy()
		synced.Status.Conditions = []metav1.Condition{{Type: tenancyv1alpha1.OrganizationConditionIndexSynced, Status: metav1.ConditionTrue, Reason: "Synced"}}
		return true, &tenancyv1alpha1.OrganizationList{Items: []tenancyv1alpha1.Organization{*synced}}, nil
	})
	srv := newTestServer(t, mgr, adminTC("alice", "", ""))
	defer srv.Close()
	expectQuotaExceeded(t, srv.URL, body, "1 of 1", "free plan")
	if lists < 2 {
		t.Fatalf("the request listed organizations %d time(s); the interleaving was not exercised", lists)
	}
}

// User.spec.quota overrides the hub caps per user, a set 0 included.
func TestCreateOrg_UserQuotaOverridesTheHubCaps(t *testing.T) {
	body, _ := json.Marshal(CreateOrgRequest{DisplayName: "another"})
	one, zero := int32(1), int32(0)

	t.Run("organizations", func(t *testing.T) {
		alice := &tenancyv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "alice"}}
		alice.Spec.Quota = &tenancyv1alpha1.UserQuota{Organizations: &one}
		created := &tenancyv1alpha1.Organization{
			ObjectMeta: metav1.ObjectMeta{Name: "org-a", Labels: map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: "alice"}},
			Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A"},
		}
		mgr, _, _ := newTestManager(t, alice, created)
		mgr.WithOrgCaps(quota.Caps{Organizations: 10, FreeOrganizations: 99})
		srv := newTestServer(t, mgr, adminTC("alice", "", ""))
		defer srv.Close()
		expectQuotaExceeded(t, srv.URL, body, "1 of 1 organizations (")
	})

	t.Run("free organizations", func(t *testing.T) {
		alice := &tenancyv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "alice"}}
		alice.Spec.Quota = &tenancyv1alpha1.UserQuota{FreeOrganizations: &zero}
		mgr := freeCapFixture(t, alice)
		mgr.WithOrgCaps(quota.Caps{Organizations: 10, FreeOrganizations: 5}).WithFreePlan("free", nil)
		srv := newTestServer(t, mgr, adminTC("alice", "", ""))
		defer srv.Close()
		expectQuotaExceeded(t, srv.URL, body, "does not allow organizations on the free plan")
	})
}

func TestDeleteAndUndeleteOrg(t *testing.T) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A"},
	}
	mgr, _, _ := newTestManager(t, org)
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", ""))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/orgs/org-a", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("DELETE: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("DELETE status: got %d, want 200", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Confirm DeletionRequestedAt set.
	got, _ := mgr.client.Organizations().Get(context.Background(), "org-a", metav1.GetOptions{})
	if got.Status.DeletionRequestedAt == nil {
		t.Error("expected DeletionRequestedAt set")
	}

	// Undelete
	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/api/orgs/org-a/undelete", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("undelete: %v", err)
	}
	_ = resp.Body.Close()
	got, _ = mgr.client.Organizations().Get(context.Background(), "org-a", metav1.GetOptions{})
	if got.Status.DeletionRequestedAt != nil {
		t.Error("expected DeletionRequestedAt cleared")
	}
}

// Past the window the softdelete reconciler is cascading the Org; the
// tenant undelete must refuse rather than clear the stamp under it. The
// window is the Manager's, so a hub configured with a shorter one refuses
// sooner than the 30-day default.
func TestUndeleteOrg_RejectsExpiredGraceWindow(t *testing.T) {
	stamp := metav1.NewTime(time.Now().UTC().Add(-48 * time.Hour))
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A"},
		Status:     tenancyv1alpha1.OrganizationStatus{DeletionRequestedAt: &stamp},
	}
	mgr, _, _ := newTestManager(t, org)
	mgr.WithSoftDeleteGracePeriod(24 * time.Hour)
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", ""))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/orgs/org-a/undelete", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("undelete: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("status: got %d, want 409", resp.StatusCode)
	}
	got, _ := mgr.client.Organizations().Get(context.Background(), "org-a", metav1.GetOptions{})
	if got.Status.DeletionRequestedAt == nil {
		t.Error("DeletionRequestedAt was cleared despite the expired window")
	}

	// The same stamp is inside the default 30-day window.
	mgr.WithSoftDeleteGracePeriod(0)
	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/api/orgs/org-a/undelete", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("undelete (default window): %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status (default window): got %d, want 200", resp.StatusCode)
	}
	got, _ = mgr.client.Organizations().Get(context.Background(), "org-a", metav1.GetOptions{})
	if got.Status.DeletionRequestedAt != nil {
		t.Error("expected DeletionRequestedAt cleared inside the default window")
	}
}

func TestDeleteOrg_RequiresAdmin(t *testing.T) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A"},
	}
	mgr, _, _ := newTestManager(t, org)
	srv := newTestServer(t, mgr, memberTC("alice", "org-a", ""))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/orgs/org-a", nil)
	resp, _ := http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status: got %d, want 403", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

// ===== Workspace tests =====

func TestCreateWorkspace_RestrictedToAdmin(t *testing.T) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec: tenancyv1alpha1.OrganizationSpec{
			DisplayName: "A", WorkspaceCreation: tenancyv1alpha1.WorkspaceCreationAdmin,
		},
	}
	mgr, _, _ := newTestManager(t, org)
	srv := newTestServer(t, mgr, memberTC("bob", "org-a", ""))
	defer srv.Close()

	body, _ := json.Marshal(CreateWorkspaceRequest{DisplayName: "ws"})
	resp, _ := http.Post(srv.URL+"/api/orgs/org-a/workspaces", "application/json", jsonBody(body))
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status: got %d, want 403", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

func TestCreateWorkspace_HappyPath(t *testing.T) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec: tenancyv1alpha1.OrganizationSpec{
			DisplayName:       "A",
			WorkspaceCreation: tenancyv1alpha1.WorkspaceCreationMembers,
		},
	}
	alice := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "alice"},
		Spec:       tenancyv1alpha1.UserSpec{Email: "alice@example.com", RBACIdentity: "railgrid:alice@example.com"},
	}
	mgr, ops, _ := newTestManager(t, org, alice)
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", ""))
	defer srv.Close()

	body, _ := json.Marshal(CreateWorkspaceRequest{DisplayName: "platform"})
	resp, err := http.Post(srv.URL+"/api/orgs/org-a/workspaces", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status: got %d, want 201", resp.StatusCode)
	}
	var view WorkspaceView
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if view.DisplayName != "platform" || view.UUID == "" {
		t.Errorf("view: %#v", view)
	}
	if !ops.childWorkspaces["org-a"][view.UUID] {
		t.Error("EnsureChildWorkspace not called")
	}
	if ops.railgridBindingCalls[wsKey{"org-a", view.UUID}] != 1 {
		t.Errorf("railgrid binding call count: got %d", ops.railgridBindingCalls[wsKey{"org-a", view.UUID}])
	}
	if ops.wsDisplayNames[wsKey{"org-a", view.UUID}] != "platform" {
		t.Errorf("display name not set: %v", ops.wsDisplayNames)
	}
	// Regression guard for the v0.0.63 workspace-switch 403: createWorkspace
	// must seed the caller's cluster-admin CRB; without it the freshly-
	// minted workspace 403s from the kcp proxy the moment the user
	// switches into it.
	if !ops.workspaceAdmins[wsKey{"org-a", view.UUID}]["railgrid:alice@example.com"] {
		t.Errorf("EnsureChildWorkspaceAdmin not called for caller; admins=%v",
			ops.workspaceAdmins[wsKey{"org-a", view.UUID}])
	}
}

func TestDeleteWorkspace_SetsAnnotation(t *testing.T) {
	mgr, ops, _ := newTestManager(t)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/orgs/org-a/workspaces/ws-1", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("DELETE: %v", err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close DELETE response body: %v", err)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status: got %d, want 204", resp.StatusCode)
	}
	if _, ok := ops.wsDeletionAnnos[wsKey{"org-a", "ws-1"}]; !ok {
		t.Error("deletion annotation not set")
	}
}

func TestDeleteWorkspace_IsIdempotentAndPreservesOriginalTimestamp(t *testing.T) {
	original := time.Date(2026, 6, 1, 12, 34, 56, 0, time.UTC)
	mgr, ops, _ := newTestManager(t)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	ops.wsDeletionAnnos[wsKey{"org-a", "ws-1"}] = original
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/orgs/org-a/workspaces/ws-1", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("DELETE #%d: %v", i+1, err)
		}
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("DELETE #%d status: got %d, want 204", i+1, resp.StatusCode)
		}
		_ = resp.Body.Close()
	}

	if got := ops.wsDeletionAnnos[wsKey{"org-a", "ws-1"}]; !got.Equal(original) {
		t.Errorf("deletion timestamp: got %s, want original %s", got.Format(time.RFC3339), original.Format(time.RFC3339))
	}
	if got := ops.setDeletionCalls[wsKey{"org-a", "ws-1"}]; got != 0 {
		t.Errorf("SetWorkspaceDeletionAnnotation calls: got %d, want 0 for an already-requested deletion", got)
	}
}

func TestDeleteWorkspace_RetriesUpdateConflictWithoutResettingTimestamp(t *testing.T) {
	mgr, ops, _ := newTestManager(t)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	key := wsKey{"org-a", "ws-1"}
	ops.setDeletionConflicts[key] = 1
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/orgs/org-a/workspaces/ws-1", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("DELETE: %v", err)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status: got %d, want 204", resp.StatusCode)
	}
	_ = resp.Body.Close()

	if got := ops.setDeletionCalls[key]; got != 2 {
		t.Errorf("SetWorkspaceDeletionAnnotation calls: got %d, want 2 after one conflict", got)
	}
	if got := ops.wsDeletionAnnos[key]; got.IsZero() {
		t.Error("deletion timestamp was not persisted after the retry")
	}
}

func TestDeleteWorkspace_ForceMarksForcedAndStampsTimestamp(t *testing.T) {
	mgr, ops, _ := newTestManager(t)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/orgs/org-a/workspaces/ws-1?force=true", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("DELETE: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status: got %d, want 204", resp.StatusCode)
	}
	key := wsKey{"org-a", "ws-1"}
	if _, ok := ops.wsDeletionAnnos[key]; !ok {
		t.Error("deletion timestamp not stamped by the forced delete")
	}
	if !ops.wsDeletionForced[key] {
		t.Error("forced marker not set")
	}
	if got := ops.setDeletionCalls[key]; got != 0 {
		t.Errorf("SetWorkspaceDeletionAnnotation calls: got %d, want 0 (the forced write stamps both keys at once)", got)
	}

	// The projection tells the portal the row is not restorable.
	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/api/orgs/org-a/workspaces/ws-1", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	var view WorkspaceView
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatalf("decode: %v", err)
	}
	_ = resp.Body.Close()
	if view.DeletionRequestedAt == nil || !view.DeletionForced {
		t.Errorf("view: got deletionRequestedAt=%v deletionForced=%v, want both set", view.DeletionRequestedAt, view.DeletionForced)
	}
	if view.RecoveryDeadline != nil {
		t.Error("forced deletion must not have a recovery deadline")
	}
}

func TestWorkspaceRecoveryDeadlineUsesConfiguredGrace(t *testing.T) {
	org := &tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: "org-a"}}
	mgr, ops, _ := newTestManager(t, org)
	mgr.WithSoftDeleteGracePeriod(48 * time.Hour)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	requested := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	ops.wsDeletionAnnos[wsKey{"org-a", "ws-1"}] = requested
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/orgs/org-a/workspaces/ws-1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var view WorkspaceView
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	want := requested.Add(48 * time.Hour)
	if view.RecoveryDeadline == nil || !view.RecoveryDeadline.Equal(want) {
		t.Fatalf("recovery deadline = %v, want %v", view.RecoveryDeadline, want)
	}
}

func TestWorkspaceRecoveryDeadlineOmittedWhenOrganizationDeleting(t *testing.T) {
	requested := metav1.NewTime(time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	org := &tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: "org-a"}}
	org.Status.DeletionRequestedAt = &requested
	mgr, ops, _ := newTestManager(t, org)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	ops.wsDeletionAnnos[wsKey{"org-a", "ws-1"}] = requested.Time
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/orgs/org-a/workspaces/ws-1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var view WorkspaceView
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	if view.RecoveryDeadline != nil {
		t.Fatalf("deadline must be omitted while parent deletion can cascade: %v", view.RecoveryDeadline)
	}
}

func TestDeleteWorkspace_ForceKeepsEarlierTimestampAndIsIdempotent(t *testing.T) {
	original := time.Date(2026, 6, 1, 12, 34, 56, 0, time.UTC)
	mgr, ops, _ := newTestManager(t)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	key := wsKey{"org-a", "ws-1"}
	ops.wsDeletionAnnos[key] = original
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/orgs/org-a/workspaces/ws-1?force=true", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("DELETE #%d: %v", i+1, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("DELETE #%d status: got %d, want 204", i+1, resp.StatusCode)
		}
	}
	if got := ops.wsDeletionAnnos[key]; !got.Equal(original) {
		t.Errorf("deletion timestamp: got %s, want the original %s", got.Format(time.RFC3339), original.Format(time.RFC3339))
	}
	if !ops.wsDeletionForced[key] {
		t.Error("forced marker not set on an already soft-deleted workspace")
	}
}

// "yes" is not a boolean, "force=" or a bare "force" name the parameter
// without a value (what a client with an unset variable sends), and "%ZZ" or
// a stray semicolon make a query URL.Query would drop the pair from. None of
// them may silently become the recoverable delete the caller did not ask for.
func TestDeleteWorkspace_RejectsMalformedForce(t *testing.T) {
	for _, query := range []string{"?force=yes", "?force=", "?force", "?force=%ZZ", "?force=true;unused=x"} {
		t.Run(query, func(t *testing.T) {
			mgr, ops, _ := newTestManager(t)
			_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
			srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
			defer srv.Close()

			req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/orgs/org-a/workspaces/ws-1"+query, nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("DELETE: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("status: got %d, want 400", resp.StatusCode)
			}
			key := wsKey{"org-a", "ws-1"}
			if _, ok := ops.wsDeletionAnnos[key]; ok {
				t.Error("a malformed force must not fall back to a recoverable delete")
			}
			if ops.wsDeletionForced[key] {
				t.Error("a malformed force must not mark the workspace forced")
			}
		})
	}
}

func TestUndeleteWorkspace_RefusesForcedDeletion(t *testing.T) {
	mgr, ops, _ := newTestManager(t)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	key := wsKey{"org-a", "ws-1"}
	ops.wsDeletionAnnos[key] = time.Now().UTC().Add(-time.Hour)
	ops.wsDeletionForced[key] = true
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/orgs/org-a/workspaces/ws-1/undelete", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("undelete: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("status: got %d, want 409", resp.StatusCode)
	}
	if _, ok := ops.wsDeletionAnnos[key]; !ok || !ops.wsDeletionForced[key] {
		t.Error("undelete cleared a forced deletion")
	}
}

func TestUndeleteWorkspace_RejectsExpiredGraceWindow(t *testing.T) {
	mgr, ops, _ := newTestManager(t)
	requestedAt := time.Now().UTC().Add(-mgr.SoftDeleteGracePeriod() - time.Hour)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	key := wsKey{"org-a", "ws-1"}
	ops.wsDeletionAnnos[key] = requestedAt
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/orgs/org-a/workspaces/ws-1/undelete", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("undelete: %v", err)
	}
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("status: got %d, want 409", resp.StatusCode)
	}
	_ = resp.Body.Close()
	if got := ops.wsDeletionAnnos[key]; !got.Equal(requestedAt) {
		t.Errorf("expired deletion timestamp changed: got %s, want %s", got.Format(time.RFC3339), requestedAt.Format(time.RFC3339))
	}
}

func TestUndeleteWorkspace_ClearsWithinGraceWindow(t *testing.T) {
	requestedAt := time.Now().UTC().Add(-time.Hour)
	mgr, ops, _ := newTestManager(t)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	key := wsKey{"org-a", "ws-1"}
	ops.wsDeletionAnnos[key] = requestedAt
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/orgs/org-a/workspaces/ws-1/undelete", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("undelete: %v", err)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status: got %d, want 204", resp.StatusCode)
	}
	_ = resp.Body.Close()
	if _, found := ops.wsDeletionAnnos[key]; found {
		t.Errorf("deletion annotation still present after successful restore: %v", ops.wsDeletionAnnos[key])
	}
}

func TestUndeleteWorkspace_RetriesSameMarkerAfterConflict(t *testing.T) {
	requestedAt := time.Now().UTC().Add(-time.Hour)
	mgr, ops, _ := newTestManager(t)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	key := wsKey{"org-a", "ws-1"}
	ops.wsDeletionAnnos[key] = requestedAt
	ops.clearDeletionConflicts[key] = 1
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/orgs/org-a/workspaces/ws-1/undelete", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("undelete: %v", err)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status: got %d, want 204", resp.StatusCode)
	}
	_ = resp.Body.Close()
	if got := ops.clearDeletionCalls[key]; got != 2 {
		t.Errorf("ClearWorkspaceDeletionAnnotation calls: got %d, want 2 after one conflict", got)
	}
	if _, found := ops.wsDeletionAnnos[key]; found {
		t.Error("deletion annotation still present after conflict retry")
	}
}

func TestUndeleteWorkspace_DoesNotClearNewerDeletionAfterConflict(t *testing.T) {
	requestedAt := time.Now().UTC().Add(-time.Hour)
	newer := time.Now().UTC().Add(-2 * time.Minute)
	mgr, ops, _ := newTestManager(t)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	key := wsKey{"org-a", "ws-1"}
	ops.wsDeletionAnnos[key] = requestedAt
	ops.clearDeletionConflicts[key] = 1
	ops.clearDeletionRaceStamp[key] = newer
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/orgs/org-a/workspaces/ws-1/undelete", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("undelete: %v", err)
	}
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("status: got %d, want 409", resp.StatusCode)
	}
	_ = resp.Body.Close()
	if got := ops.wsDeletionAnnos[key]; !got.Equal(newer) {
		t.Errorf("newer deletion marker was not preserved: got %s, want %s", got.Format(time.RFC3339), newer.Format(time.RFC3339))
	}
}

func TestAddOrgMembership_UpdatesCRAndUMI(t *testing.T) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A"},
	}
	bob := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "bob"},
		Spec:       tenancyv1alpha1.UserSpec{Email: "bob@example.com"},
	}
	mgr, ops, _ := newTestManager(t, org, bob)
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", ""))
	defer srv.Close()

	body, _ := json.Marshal(MembershipAddRequest{User: "bob", Role: "member"})
	resp, err := http.Post(srv.URL+"/api/orgs/org-a/memberships", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("status: got %d, want 201", resp.StatusCode)
	}
	if ops.orgMemberships["org-a"]["bob"] != "member" {
		t.Errorf("membership: %v", ops.orgMemberships)
	}
	idx, _ := mgr.client.UserMembershipIndices().Get(context.Background(), "bob", metav1.GetOptions{})
	if len(idx.Spec.Entries) != 1 || idx.Spec.Entries[0].Role != "member" {
		t.Errorf("UMI: %#v", idx)
	}
}

// TestOrgRoutesAuthorizeOnOrgRole is the regression test for the org-admin
// escalation: a workspace admin who is only an org member (or holds no
// org-scope row at all) sends X-Railgrid-Workspace with an org-scope request.
// Every org-admin route must refuse, and nothing may be written.
func TestOrgRoutesAuthorizeOnOrgRole(t *testing.T) {
	for name, orgRole := range map[string]string{"org member": tenancyv1alpha1.MembershipRoleMember, "workspace-only": ""} {
		t.Run(name, func(t *testing.T) {
			org := &tenancyv1alpha1.Organization{
				ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
				Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A"},
			}
			mallory := &tenancyv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "mallory"}}
			bob := &tenancyv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "bob"}}
			mgr, ops, _ := newTestManager(t, org, mallory, bob)
			ops.orgMemberships["org-a"] = map[string]string{"mallory": tenancyv1alpha1.MembershipRoleMember, "bob": tenancyv1alpha1.MembershipRoleMember}
			srv := newTestServer(t, mgr, tcWithOrgRole("mallory", "org-a", "ws-1", tenancyv1alpha1.MembershipRoleAdmin, orgRole))
			defer srv.Close()

			do := func(method, path string, body any) int {
				t.Helper()
				b, _ := json.Marshal(body)
				req, _ := http.NewRequest(method, srv.URL+path, jsonBody(b))
				req.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatalf("%s %s: %v", method, path, err)
				}
				_ = resp.Body.Close()
				return resp.StatusCode
			}
			if got := do(http.MethodPost, "/api/orgs/org-a/memberships", MembershipAddRequest{User: "mallory", Role: "admin"}); got != http.StatusForbidden {
				t.Errorf("self-promotion via POST: got %d, want 403", got)
			}
			if got := do(http.MethodPost, "/api/orgs/org-a/memberships", MembershipAddRequest{User: "carol@example.com", Role: "admin", Invite: true}); got != http.StatusForbidden {
				t.Errorf("invite as org admin: got %d, want 403", got)
			}
			if got := do(http.MethodPatch, "/api/orgs/org-a/memberships/mallory", MembershipPatchRequest{Role: "admin"}); got != http.StatusForbidden {
				t.Errorf("PATCH own role: got %d, want 403", got)
			}
			if got := do(http.MethodDelete, "/api/orgs/org-a/memberships/bob", nil); got != http.StatusForbidden {
				t.Errorf("remove member: got %d, want 403", got)
			}
			if ops.orgMemberships["org-a"]["mallory"] != tenancyv1alpha1.MembershipRoleMember || ops.orgMemberships["org-a"]["bob"] != tenancyv1alpha1.MembershipRoleMember {
				t.Errorf("memberships changed: %v", ops.orgMemberships["org-a"])
			}
			if _, err := mgr.client.UserMembershipIndices().Get(context.Background(), "mallory", metav1.GetOptions{}); err == nil {
				t.Errorf("a UMI row was written for mallory")
			}
		})
	}
}

// TestAddOrgMembership_ExistingMemberKeepsRole: POST never changes the role of
// someone who is already a member (PATCH does). It answers 200 with the
// member's actual role and heals the UMI row to match the Membership.
func TestAddOrgMembership_ExistingMemberKeepsRole(t *testing.T) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A"},
	}
	bob := &tenancyv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "bob"}}
	mgr, ops, _ := newTestManager(t, org, bob)
	ops.orgMemberships["org-a"] = map[string]string{"bob": tenancyv1alpha1.MembershipRoleMember}
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", ""))
	defer srv.Close()

	body, _ := json.Marshal(MembershipAddRequest{User: "bob", Role: "admin"})
	resp, err := http.Post(srv.URL+"/api/orgs/org-a/memberships", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status: got %d, want 200", resp.StatusCode)
	}
	var view MembershipView
	_ = json.NewDecoder(resp.Body).Decode(&view)
	if view.Role != tenancyv1alpha1.MembershipRoleMember {
		t.Errorf("response role = %q, want member", view.Role)
	}
	if ops.orgMemberships["org-a"]["bob"] != tenancyv1alpha1.MembershipRoleMember {
		t.Errorf("membership role changed: %v", ops.orgMemberships)
	}
	idx, err := mgr.client.UserMembershipIndices().Get(context.Background(), "bob", metav1.GetOptions{})
	if err != nil || len(idx.Spec.Entries) != 1 || idx.Spec.Entries[0].Role != tenancyv1alpha1.MembershipRoleMember {
		t.Errorf("UMI after re-add: %#v, %v", idx, err)
	}
}

// TestAddOrgMembership_ResolvesEmail covers the prod bug where an admin
// typed an email into "Add member": the email must resolve to the User
// CR name so the Membership CR / UMI are named with a valid RFC1123
// name instead of tripping a kcp Invalid error (opaque 400).
func TestAddOrgMembership_ResolvesEmail(t *testing.T) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A"},
	}
	bob := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "user-bob"},
		Spec:       tenancyv1alpha1.UserSpec{Email: "Bob@Example.com", RBACIdentity: "railgrid:bob@example.com"},
	}
	mgr, ops, _ := newTestManager(t, org, bob)
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", ""))
	defer srv.Close()

	// Mixed-case email exercises the case-insensitive match.
	body, _ := json.Marshal(MembershipAddRequest{User: "bob@example.com", Role: "admin"})
	resp, err := http.Post(srv.URL+"/api/orgs/org-a/memberships", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("status: got %d, want 201", resp.StatusCode)
	}
	// Everything must be keyed on the User CR name, not the email.
	if ops.orgMemberships["org-a"]["user-bob"] != "admin" {
		t.Errorf("membership not keyed by User name: %v", ops.orgMemberships)
	}
	idx, err := mgr.client.UserMembershipIndices().Get(context.Background(), "user-bob", metav1.GetOptions{})
	if err != nil || len(idx.Spec.Entries) != 1 {
		t.Errorf("UMI not named after User CR: %#v (err %v)", idx, err)
	}
}

// TestAddOrgMembership_UnknownUser404 asserts an unresolvable identifier
// gets a clean 404 rather than a leaked kcp error.
func TestAddOrgMembership_UnknownUser404(t *testing.T) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A"},
	}
	mgr, _, _ := newTestManager(t, org)
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", ""))
	defer srv.Close()

	body, _ := json.Marshal(MembershipAddRequest{User: "nobody@example.com", Role: "member"})
	resp, err := http.Post(srv.URL+"/api/orgs/org-a/memberships", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status: got %d, want 404", resp.StatusCode)
	}
}

// TestWorkspaceMembership_AddGrantsAccess covers granting a user access
// to an existing workspace: the add path resolves the email, writes a
// workspace-scope UMI row (keyed by the User CR name), and grants the
// matching kcp RBAC so the kcp proxy lets them in.
//
// The list projection (listWorkspaceMemberships across all UMIs) can't
// be exercised here: dynamicfake's typed List can't convert objects
// created at runtime via the dynamic client (they're stored
// unstructured — Get works, typed List doesn't). Against real kcp the
// dynamic client returns an UnstructuredList that round-trips fine.
func TestWorkspaceMembership_AddGrantsAccess(t *testing.T) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A"},
	}
	bob := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "user-bob"},
		Spec:       tenancyv1alpha1.UserSpec{Email: "bob@example.com", RBACIdentity: "railgrid:bob@example.com"},
	}
	mgr, ops, _ := newTestManager(t, org, bob)
	// The workspace must exist for the RBAC grant + display-name lookup.
	if err := ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1"); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	// Add by email — must resolve to the User CR name.
	body, _ := json.Marshal(MembershipAddRequest{User: "bob@example.com", Role: "member"})
	resp, err := http.Post(srv.URL+"/api/orgs/org-a/workspaces/ws-1/memberships", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("add status: got %d, want 201", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// kcp RBAC granted under the resolved rbacIdentity.
	if !ops.workspaceAdmins[wsKey{"org-a", "ws-1"}]["railgrid:bob@example.com"] {
		t.Errorf("workspace RBAC not granted: %v", ops.workspaceAdmins)
	}
	// The workspace add cascades an org-scope membership: without it the
	// portal's org switcher (built from org-scope UMI rows only) never
	// shows the org, so the workspace bob was just granted is unreachable.
	if ops.orgMemberships["org-a"]["user-bob"] != "member" {
		t.Errorf("org membership not cascaded: %v", ops.orgMemberships)
	}
	// UMI carries BOTH rows keyed by User CR name: the org-scope row
	// (WorkspaceUUID=="") that makes the org visible, and the ws-scope row
	// that makes the workspace visible.
	idx, err := mgr.client.UserMembershipIndices().Get(context.Background(), "user-bob", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("UMI missing: %v", err)
	}
	var hasOrgRow, hasWsRow bool
	for _, e := range idx.Spec.Entries {
		if e.OrgUUID != "org-a" {
			continue
		}
		switch e.WorkspaceUUID {
		case "":
			hasOrgRow = e.Role == "member"
		case "ws-1":
			hasWsRow = true
		}
	}
	if !hasOrgRow || !hasWsRow {
		t.Errorf("UMI rows: org=%v ws=%v entries=%#v", hasOrgRow, hasWsRow, idx.Spec.Entries)
	}
}

// TestWorkspaceMembership_AddKeepsExistingOrgRole covers the non-escalation
// guard on the cascade: when the target is already an org admin, granting
// them a workspace must not rewrite their org-scope role to member.
func TestWorkspaceMembership_AddKeepsExistingOrgRole(t *testing.T) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A"},
	}
	bob := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "user-bob"},
		Spec:       tenancyv1alpha1.UserSpec{Email: "bob@example.com", RBACIdentity: "railgrid:bob@example.com"},
	}
	mgr, ops, _ := newTestManager(t, org, bob)
	if err := ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1"); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if err := ops.EnsureOrgMembership(context.Background(), "org-a", "user-bob", "admin"); err != nil {
		t.Fatalf("seed org membership: %v", err)
	}
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	body, _ := json.Marshal(MembershipAddRequest{User: "bob@example.com", Role: "member"})
	resp, err := http.Post(srv.URL+"/api/orgs/org-a/workspaces/ws-1/memberships", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("add status: got %d, want 201", resp.StatusCode)
	}

	if got := ops.orgMemberships["org-a"]["user-bob"]; got != "admin" {
		t.Errorf("org role downgraded to %q, want admin preserved", got)
	}
	idx, err := mgr.client.UserMembershipIndices().Get(context.Background(), "user-bob", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("UMI missing: %v", err)
	}
	for _, e := range idx.Spec.Entries {
		if e.OrgUUID == "org-a" && e.WorkspaceUUID == "" && e.Role != "admin" {
			t.Errorf("org-scope UMI row role = %q, want admin", e.Role)
		}
	}
}

func TestDeleteOrgMembership_RemovesFromBootstrapper(t *testing.T) {
	mgr, ops, _ := newTestManager(t, &tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: "org-a"}})
	_ = ops.EnsureOrgMembership(context.Background(), "org-a", "bob", "member")
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", ""))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/orgs/org-a/memberships/bob", nil)
	resp, _ := http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status: got %d, want 204", resp.StatusCode)
	}
	if _, ok := ops.orgMemberships["org-a"]["bob"]; ok {
		t.Error("Membership CR not deleted")
	}
}

func TestDeleteOrgMembership_CascadeFlagReadsQueryParam(t *testing.T) {
	mgr, ops, _ := newTestManager(t, &tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: "org-a"}})
	_ = ops.EnsureOrgMembership(context.Background(), "org-a", "bob", "member")
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", ""))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/orgs/org-a/memberships/bob?cascade=true", nil)
	resp, _ := http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	// 204 even when there's no UMI to scrub; the handler walks the
	// cascade branch and short-circuits cleanly.
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status: got %d, want 204", resp.StatusCode)
	}
}

func TestPatchOrgMembershipRole(t *testing.T) {
	mgr, ops, _ := newTestManager(t, &tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: "org-a"}})
	_ = ops.EnsureOrgMembership(context.Background(), "org-a", "bob", "member")
	seedObject(t, mgr.client, &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "bob"},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{{
			OrgUUID: "org-a", Role: "member", AccessGeneration: "before-promotion",
		}}},
	})
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", ""))
	defer srv.Close()

	body, _ := json.Marshal(MembershipPatchRequest{Role: "admin"})
	req, _ := http.NewRequest(http.MethodPatch, srv.URL+"/api/orgs/org-a/memberships/bob", jsonBody(body))
	req.Header.Set("Content-Type", "application/json")
	resp, _ := http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status: got %d, want 200", resp.StatusCode)
	}
	if ops.orgMemberships["org-a"]["bob"] != "admin" {
		t.Errorf("CR not patched: %v", ops.orgMemberships)
	}
	idx, err := mgr.client.UserMembershipIndices().Get(context.Background(), "bob", metav1.GetOptions{})
	if err != nil || len(idx.Spec.Entries) != 1 || idx.Spec.Entries[0].AccessGeneration == "" || idx.Spec.Entries[0].AccessGeneration == "before-promotion" {
		t.Errorf("org role transition did not rotate access generation: %#v, %v", idx, err)
	}
}

func TestUMIAccessGenerationMetadataChangesRoleChangesAndRejoin(t *testing.T) {
	mgr, _, _ := newTestManager(t)
	ctx := context.Background()
	getGeneration := func(org, workspace string) string {
		t.Helper()
		idx, err := mgr.client.UserMembershipIndices().Get(ctx, "alice", metav1.GetOptions{})
		if err != nil {
			t.Fatalf("get UMI: %v", err)
		}
		for _, entry := range idx.Spec.Entries {
			if entry.OrgUUID == org && entry.WorkspaceUUID == workspace {
				return entry.AccessGeneration
			}
		}
		t.Fatalf("UMI row %s/%s missing: %#v", org, workspace, idx.Spec.Entries)
		return ""
	}
	assertUUID := func(generation string) {
		t.Helper()
		if generation == "" {
			t.Fatal("access generation is empty")
		}
		if _, err := uuid.Parse(generation); err != nil {
			t.Fatalf("access generation %q is not a UUID: %v", generation, err)
		}
	}

	if err := mgr.upsertUMIEntry(ctx, "alice", tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "org-a", Role: "member", OrgDisplayName: "A"}); err != nil {
		t.Fatalf("insert org row: %v", err)
	}
	orgGeneration := getGeneration("org-a", "")
	assertUUID(orgGeneration)
	if err := mgr.upsertUMIEntry(ctx, "alice", tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "org-a", Role: "member", OrgDisplayName: "Renamed"}); err != nil {
		t.Fatalf("update org metadata: %v", err)
	}
	if got := getGeneration("org-a", ""); got != orgGeneration {
		t.Fatalf("metadata update changed org generation: %q → %q", orgGeneration, got)
	}
	if err := mgr.upsertUMIEntry(ctx, "alice", tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "org-a", Role: "admin", OrgDisplayName: "Renamed"}); err != nil {
		t.Fatalf("promote org row: %v", err)
	}
	orgPromoted := getGeneration("org-a", "")
	assertUUID(orgPromoted)
	if orgPromoted == orgGeneration {
		t.Fatal("org role promotion preserved the previous generation")
	}

	if err := mgr.upsertUMIEntry(ctx, "alice", tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "org-a", WorkspaceUUID: "ws-a", Role: "member"}); err != nil {
		t.Fatalf("insert workspace row: %v", err)
	}
	workspaceGeneration := getGeneration("org-a", "ws-a")
	assertUUID(workspaceGeneration)
	if err := mgr.upsertUMIEntry(ctx, "alice", tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "org-a", WorkspaceUUID: "ws-a", Role: "admin"}); err != nil {
		t.Fatalf("change workspace role: %v", err)
	}
	if got := getGeneration("org-a", "ws-a"); got != workspaceGeneration {
		t.Fatalf("direct workspace role change changed generation: %q → %q", workspaceGeneration, got)
	}
	if err := mgr.removeUMIEntry(ctx, "alice", "org-a", "ws-a"); err != nil {
		t.Fatalf("remove workspace row: %v", err)
	}
	if err := mgr.upsertUMIEntry(ctx, "alice", tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "org-a", WorkspaceUUID: "ws-a", Role: "member"}); err != nil {
		t.Fatalf("rejoin workspace: %v", err)
	}
	workspaceRejoined := getGeneration("org-a", "ws-a")
	assertUUID(workspaceRejoined)
	if workspaceRejoined == workspaceGeneration {
		t.Fatal("rejoined workspace row reused its previous generation")
	}
}

func TestSelfLeaveOrg(t *testing.T) {
	mgr, ops, _ := newTestManager(t, &tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: "org-a"}})
	_ = ops.EnsureOrgMembership(context.Background(), "org-a", "bob", "member")
	srv := newTestServer(t, mgr, memberTC("bob", "org-a", ""))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/orgs/org-a/memberships/me", nil)
	resp, _ := http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status: got %d, want 204", resp.StatusCode)
	}
	if _, ok := ops.orgMemberships["org-a"]["bob"]; ok {
		t.Error("Membership CR not deleted")
	}
}

// ===== Provider enable tests =====

func TestEnableProvider_BlocksMissingDependencies(t *testing.T) {
	mgr, ops, _ := newTestManager(t)
	reg := hubproviders.NewRegistry()
	reg.Upsert(hubproviders.Provider{
		Name:          "app-studio",
		APIExportPath: "root:providers:app-studio",
		APIExportName: "app-studio",
		Requires: []providersv1alpha1.ProviderRequirement{{
			Provider: "code",
			Group:    "code.railgrid.ai",
			Resources: []providersv1alpha1.ProviderRequiredResource{{
				Name: "repositories", Verbs: []providersv1alpha1.ProviderRequiredVerb{"get"},
			}},
		}},
	})
	mgr.WithProviderRegistry(reg)
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	body, _ := json.Marshal(EnableProviderRequest{})
	resp, err := http.Post(srv.URL+"/api/orgs/org-a/workspaces/ws-1/providers/app-studio/enable", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("status: got %d, want 409", resp.StatusCode)
	}
	payload, _ := io.ReadAll(resp.Body)
	if !bytes.Contains(payload, []byte("code")) {
		t.Fatalf("response %q does not mention missing dependency code", payload)
	}
	if ops.providerBindCalls[wsKey{"org-a", "ws-1"}] != 0 {
		t.Fatalf("EnsureProviderAPIBinding called despite missing dependency")
	}
}

func TestEnableProvider_AllowsSatisfiedDependencies(t *testing.T) {
	mgr, ops, _ := newTestManager(t)
	key := wsKey{"org-a", "ws-1"}
	ops.providerBindings[key] = map[string]string{"code": "code"}
	reg := hubproviders.NewRegistry()
	reg.Upsert(hubproviders.Provider{
		Name:          "app-studio",
		APIExportPath: "root:providers:app-studio",
		APIExportName: "app-studio",
		Requires: []providersv1alpha1.ProviderRequirement{{
			Provider: "code",
			Group:    "code.railgrid.ai",
			Resources: []providersv1alpha1.ProviderRequiredResource{{
				Name: "repositories", Verbs: []providersv1alpha1.ProviderRequiredVerb{"get"},
			}},
		}},
	})
	mgr.WithProviderRegistry(reg)
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	body, _ := json.Marshal(EnableProviderRequest{})
	resp, err := http.Post(srv.URL+"/api/orgs/org-a/workspaces/ws-1/providers/app-studio/enable", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(resp.Body)
		t.Fatalf("status: got %d, want 200; body=%s", resp.StatusCode, payload)
	}
	if ops.providerBindCalls[key] != 1 {
		t.Fatalf("EnsureProviderAPIBinding calls = %d, want 1", ops.providerBindCalls[key])
	}
	if got := ops.providerBindings[key]["app-studio"]; got != "app-studio" {
		t.Fatalf("provider binding = %q, want app-studio", got)
	}
}

// ===== User self =====

func TestGetSelfUser(t *testing.T) {
	// A static-token user: no email, RBAC identity as display name. The
	// endpoint is how they learn what to tell an admin who wants to add them.
	u := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "static-user-47b9dce0e91570a1"},
		Spec: tenancyv1alpha1.UserSpec{
			Name:         "railgrid:static:47b9dce0e91570a1",
			RBACIdentity: "railgrid:static:47b9dce0e91570a1",
		},
	}
	mgr, _, _ := newTestManager(t, u)
	srv := newTestServer(t, mgr, adminTC(u.Name, "", ""))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/users/me")
	if err != nil {
		t.Fatalf("GET /api/users/me: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: got %d, want 200", resp.StatusCode)
	}
	var got SelfView
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	want := SelfView{User: u.Name, DisplayName: u.Spec.Name, RBACIdentity: u.Spec.RBACIdentity}
	if got != want {
		t.Errorf("GET /api/users/me = %+v, want %+v", got, want)
	}
}

// ===== User self-delete =====

func TestDeleteSelfUser_StampsTimestamp(t *testing.T) {
	u := &tenancyv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "alice"}}
	mgr, _, _ := newTestManager(t, u)
	srv := newTestServer(t, mgr, adminTC("alice", "", ""))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/users/me", nil)
	resp, _ := http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status: got %d, want 204", resp.StatusCode)
	}
	got, _ := mgr.client.Users().Get(context.Background(), "alice", metav1.GetOptions{})
	if got.Status.DeletionRequestedAt == nil {
		t.Error("DeletionRequestedAt not set")
	}
}

func TestUndeleteSelfUser_ClearsWithinWindowRejectsPastIt(t *testing.T) {
	stamp := metav1.NewTime(time.Now().UTC().Add(-48 * time.Hour))
	u := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "alice"},
		Status:     tenancyv1alpha1.UserStatus{DeletionRequestedAt: &stamp},
	}
	mgr, _, _ := newTestManager(t, u)
	mgr.WithSoftDeleteGracePeriod(24 * time.Hour)
	srv := newTestServer(t, mgr, adminTC("alice", "", ""))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/users/me/undelete", nil)
	resp, _ := http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("expired: status got %d, want 409", resp.StatusCode)
	}
	got, _ := mgr.client.Users().Get(context.Background(), "alice", metav1.GetOptions{})
	if got.Status.DeletionRequestedAt == nil {
		t.Error("DeletionRequestedAt was cleared despite the expired window")
	}

	mgr.WithSoftDeleteGracePeriod(0) // default 30 days: 48h ago is inside
	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/api/users/me/undelete", nil)
	resp, _ = http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("within window: status got %d, want 204", resp.StatusCode)
	}
	got, _ = mgr.client.Users().Get(context.Background(), "alice", metav1.GetOptions{})
	if got.Status.DeletionRequestedAt != nil {
		t.Error("expected DeletionRequestedAt cleared inside the window")
	}
}

// ===== Kubeconfig download tests =====

func TestDownloadKubeconfig_InstallVariant(t *testing.T) {
	mgr, ops, _ := newTestManager(t)
	_ = ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1")
	mgr.WithKubeconfig(KubeconfigConfig{
		HubExternalURL: "https://hub.test",
		OIDCIssuerURL:  "https://issuer.test",
		OIDCClientID:   "test-client",
	})
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()

	cases := []struct {
		name        string
		query       string
		wantStatus  int
		wantCommand string // empty if status != 200
	}{
		{"default", "", http.StatusOK, "railgrid"},
		{"explicit railgrid", "?install=railgrid", http.StatusOK, "railgrid"},
		{"krew alias", "?install=krew", http.StatusOK, "kubectl-railgrid"},
		{"explicit kubectl-railgrid", "?install=kubectl-railgrid", http.StatusOK, "kubectl-railgrid"},
		{"unknown", "?install=bogus", http.StatusBadRequest, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := http.Get(srv.URL + "/api/orgs/org-a/workspaces/ws-1/kubeconfig" + tc.query)
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status: got %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			if tc.wantStatus != http.StatusOK {
				return
			}
			body, _ := io.ReadAll(resp.Body)
			// We only assert on the substring; a YAML parse here would drag in
			// clientcmd just to re-check what the handler already produces.
			want := "command: " + tc.wantCommand
			if !bytes.Contains(body, []byte(want)) {
				t.Errorf("response missing %q\nbody:\n%s", want, body)
			}
			if !bytes.Contains(body, []byte("--oidc-account=alice")) {
				t.Error("downloaded kubeconfig is missing the account-scoped credential argument")
			}
		})
	}
}

// ===== helpers =====

// jsonBody wraps a []byte as a Reader for http.Post.
func jsonBody(b []byte) io.Reader { return bytes.NewReader(b) }

func TestInitialWorkspace_OperatingTargetWaitsForBootstrap(t *testing.T) {
	for _, test := range []struct {
		name        string
		initial     string
		initialized bool
		personal    bool
		wantReady   bool
	}{
		{name: "allocated but not initialized", initial: "ws-1"},
		{name: "initialized", initial: "ws-1", initialized: true, wantReady: true},
		{name: "legacy organization", wantReady: true},
		{name: "pending personal organization", initial: "ws-1", personal: true},
		{name: "initialized personal organization", initial: "ws-1", personal: true, initialized: true, wantReady: true},
		{name: "another workspace", initial: "ws-other", wantReady: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			org := &tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: "org-a"}, Spec: tenancyv1alpha1.OrganizationSpec{Personal: test.personal}}
			if test.initial != "" {
				org.Status.DefaultWorkspace = test.initial
			}
			if test.initialized {
				org.Status.Conditions = []metav1.Condition{{Type: tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized, Status: metav1.ConditionTrue}}
			}
			mgr, ops, _ := newTestManager(t, org)
			if err := ops.EnsureChildWorkspace(context.Background(), "org-a", "ws-1"); err != nil {
				t.Fatal(err)
			}
			for _, endpoint := range []string{"/api/orgs/org-a/workspaces", "/api/orgs/org-a/workspaces/ws-1"} {
				tc := adminTC("alice", "org-a", "")
				if strings.HasSuffix(endpoint, "/ws-1") {
					tc.WorkspaceUUID = "ws-1"
				}
				srv := newTestServer(t, mgr, tc)
				resp, err := http.Get(srv.URL + endpoint)
				if err != nil {
					srv.Close()
					t.Fatal(err)
				}
				var view WorkspaceView
				if strings.HasSuffix(endpoint, "/ws-1") {
					err = json.NewDecoder(resp.Body).Decode(&view)
				} else {
					var list ListResponse[WorkspaceView]
					err = json.NewDecoder(resp.Body).Decode(&list)
					if err == nil && len(list.Items) != 1 {
						t.Fatalf("expected one workspace: %#v", list)
					}
					if err == nil {
						view = list.Items[0]
					}
				}
				_ = resp.Body.Close()
				srv.Close()
				if err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s status: %d", endpoint, resp.StatusCode)
				}
				if got := view.ClusterName != ""; got != test.wantReady {
					t.Fatalf("%s ready=%v, want %v: %#v", endpoint, got, test.wantReady, view)
				}
			}
		})
	}
}

func TestProjectOrg_InitialWorkspacePending(t *testing.T) {
	for _, tc := range []struct {
		name                                                  string
		personal, managed, ready, initialized, deleting, want bool
	}{
		{name: "legacy shared"},
		{name: "new shared", managed: true, want: true},
		{name: "new personal", personal: true, managed: true, want: true},
		{name: "pending legacy personal", personal: true, want: true},
		{name: "ready legacy personal", personal: true, ready: true},
		{name: "ready without handoff", managed: true, ready: true, want: true},
		{name: "completed shared", managed: true, initialized: true},
		{name: "completed personal", personal: true, managed: true, initialized: true},
		{name: "deleting", managed: true, deleting: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			org := &tenancyv1alpha1.Organization{Spec: tenancyv1alpha1.OrganizationSpec{Personal: tc.personal}}
			if tc.managed {
				org.Annotations = map[string]string{tenancyv1alpha1.OrganizationBootstrapAnnotation: tenancyv1alpha1.OrganizationBootstrapVersion}
			}
			if tc.ready {
				org.Status.Conditions = append(org.Status.Conditions, metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionReady, Status: metav1.ConditionTrue})
			}
			if tc.initialized {
				org.Status.Conditions = append(org.Status.Conditions, metav1.Condition{Type: tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized, Status: metav1.ConditionTrue})
			}
			if tc.deleting {
				now := metav1.Now()
				org.Status.DeletionRequestedAt = &now
			}
			if got := projectOrg(org).InitialWorkspacePending; got != tc.want {
				t.Fatalf("pending=%v, want %v", got, tc.want)
			}
		})
	}
}

// With metering configured, createWorkspace tells the workspace observer
// about the organization once the workspace is Ready; that is how the
// metering membership report follows the create at once.
func TestCreateWorkspace_TellsTheWorkspaceObserver(t *testing.T) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "A", WorkspaceCreation: tenancyv1alpha1.WorkspaceCreationMembers},
	}
	alice := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "alice"},
		Spec:       tenancyv1alpha1.UserSpec{Email: "alice@example.com", RBACIdentity: "railgrid:alice@example.com"},
	}
	mgr, _, _ := newTestManager(t, org, alice)
	var told []string
	mgr.WithWorkspaceObserver(func(_ context.Context, orgUUID string) { told = append(told, orgUUID) })
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", ""))
	defer srv.Close()

	body, _ := json.Marshal(CreateWorkspaceRequest{DisplayName: "platform"})
	resp, err := http.Post(srv.URL+"/api/orgs/org-a/workspaces", "application/json", jsonBody(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status: got %d, want 201", resp.StatusCode)
	}
	if len(told) != 1 || told[0] != "org-a" {
		t.Fatalf("observer told %v, want [org-a]", told)
	}
}
