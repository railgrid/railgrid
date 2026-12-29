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

package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	tenancyfake "github.com/railgrid/railgrid/pkg/client/clientset/versioned/fake"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

func TestEnrichAuthenticatedUser(t *testing.T) {
	oidcUser := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice"},
		Spec: tenancyv1alpha1.UserSpec{
			Email:        "alice@example.com",
			Name:         "Alice Example",
			RBACIdentity: "railgrid:alice@example.com",
		},
	}
	identity.SetRBACIdentityLabel(oidcUser)

	staticID := identity.NewStaticToken("secret-static-token")
	staticUser := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: staticID.UserName},
		Spec: tenancyv1alpha1.UserSpec{
			Name:         staticID.RBACIdentity,
			RBACIdentity: staticID.RBACIdentity,
		},
	}
	identity.SetRBACIdentityLabel(staticUser)

	aliceIdx := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice"},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{
			Entries: []tenancyv1alpha1.MembershipIndexEntry{
				{OrgUUID: "o1", Role: tenancyv1alpha1.MembershipRoleAdmin},
				{OrgUUID: "o1", WorkspaceUUID: "w1", Role: tenancyv1alpha1.MembershipRoleMember},
			},
		},
	}

	fakeTenants := tenancyfake.NewSimpleClientset(oidcUser, staticUser).TenantsV1alpha1()
	if _, err := fakeTenants.UserMembershipIndices().Create(context.Background(), aliceIdx, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	run := func(verified user.Info, reqPath string) user.Info {
		t.Helper()
		base := authenticator.RequestFunc(func(*http.Request) (*authenticator.Response, bool, error) {
			return &authenticator.Response{User: verified}, true, nil
		})
		authn := enrichAuthenticatedUser(base, fakeTenants)
		r := httptest.NewRequest(http.MethodGet, reqPath, nil)
		// Forged client headers must NEVER influence the resulting extras.
		r.Header.Set("X-Remote-User", "evil")
		r.Header.Set("X-Remote-Extra-railgrid.ai%2femail", "evil@attacker.com")
		r.Header.Set("X-Remote-Extra-railgrid.ai%2fworkspace-role", "admin")
		_, _, ctx := resource.Resolver("/services/tenancy")(context.Background(), framework.NewPathMatch(reqPath, "", nil))
		r = r.WithContext(ctx)

		resp, ok, err := authn.AuthenticateRequest(r)
		if err != nil || !ok || resp == nil {
			t.Fatalf("AuthenticateRequest = (%v, %v, %v)", resp, ok, err)
		}
		return resp.User
	}

	t.Run("oidc user on workspace-scoped path gets all four canonical extras", func(t *testing.T) {
		who := run(&user.DefaultInfo{Name: "railgrid:alice@example.com", Groups: []string{"system:authenticated"}},
			"/services/tenancy/clusters/o1:w1/apis/tenants.railgrid.ai/v1alpha1/memberships")
		id := virtualworkspace.CallerIdentityFrom(who)
		if id.UserID != "user-alice" || id.Email != "alice@example.com" || id.DisplayName != "Alice Example" || id.WorkspaceRole != "member" {
			t.Fatalf("unexpected identity: %+v", id)
		}
	})

	t.Run("org admin gets implied admin role in workspace without explicit row", func(t *testing.T) {
		who := run(&user.DefaultInfo{Name: "railgrid:alice@example.com"},
			"/services/tenancy/clusters/o1:w2/apis/tenants.railgrid.ai/v1alpha1/memberships")
		if got := virtualworkspace.ExtraValue(who, virtualworkspace.ExtraWorkspaceRole); got != "admin" {
			t.Fatalf("workspace role = %q, want admin", got)
		}
	})

	t.Run("non-member workspace path gets no workspace role", func(t *testing.T) {
		who := run(&user.DefaultInfo{Name: "railgrid:alice@example.com"},
			"/services/tenancy/clusters/o2:w9/apis/tenants.railgrid.ai/v1alpha1/memberships")
		if got := virtualworkspace.ExtraValue(who, virtualworkspace.ExtraWorkspaceRole); got != "" {
			t.Fatalf("workspace role = %q, want empty", got)
		}
	})

	t.Run("static token user gets userId and displayName without email", func(t *testing.T) {
		who := run(&user.DefaultInfo{Name: staticID.RBACIdentity, UID: staticID.UID},
			"/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/users/me")
		id := virtualworkspace.CallerIdentityFrom(who)
		if id.UserID != staticID.UserName || id.DisplayName != staticID.RBACIdentity || id.Email != "" || id.IsServiceAccount {
			t.Fatalf("unexpected static-token identity: %+v", id)
		}
	})

	t.Run("service account gets no fabricated human extras", func(t *testing.T) {
		sa := &user.DefaultInfo{
			Name:  "system:serviceaccount:default:agents",
			Extra: map[string][]string{"authentication.kcp.io/cluster-name": {"agentscluster"}},
		}
		who := run(sa, "/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/cluster-w1/directory")
		id := virtualworkspace.CallerIdentityFrom(who)
		if !id.IsServiceAccount || id.UserID != "" || id.Email != "" || id.DisplayName != "" || id.WorkspaceRole != "" {
			t.Fatalf("unexpected SA identity: %+v", id)
		}
		if got := who.GetExtra()["authentication.kcp.io/cluster-name"]; len(got) != 1 || got[0] != "agentscluster" {
			t.Fatalf("cluster extra lost: %+v", who.GetExtra())
		}
	})
}

func TestEnrichAuthenticatedUserLiveLookupsAndAvoidsDuplicateBeginRPCs(t *testing.T) {
	oidcUser := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice"},
		Spec: tenancyv1alpha1.UserSpec{
			Email:        "alice@example.com",
			Name:         "Alice Example",
			RBACIdentity: "railgrid:alice@example.com",
		},
	}
	identity.SetRBACIdentityLabel(oidcUser)
	aliceIdx := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice"},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{
			Entries: []tenancyv1alpha1.MembershipIndexEntry{
				{OrgUUID: "o1", Role: tenancyv1alpha1.MembershipRoleAdmin},
				{OrgUUID: "o1", WorkspaceUUID: "w1", Role: tenancyv1alpha1.MembershipRoleMember},
			},
		},
	}

	cs := tenancyfake.NewSimpleClientset(oidcUser)
	if _, err := cs.TenantsV1alpha1().UserMembershipIndices().Create(context.Background(), aliceIdx, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	cs.ClearActions()

	base := authenticator.RequestFunc(func(*http.Request) (*authenticator.Response, bool, error) {
		return &authenticator.Response{User: &user.DefaultInfo{Name: "railgrid:alice@example.com"}}, true, nil
	})
	authn := enrichAuthenticatedUser(base, cs.TenantsV1alpha1())

	call := func(path string) (*authenticator.Response, context.Context) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		_, _, ctx := resource.Resolver("/services/tenancy")(context.Background(), framework.NewPathMatch(path, "", nil))
		resp, ok, err := authn.AuthenticateRequest(r.WithContext(ctx))
		if err != nil || !ok || resp == nil {
			t.Fatalf("AuthenticateRequest(%s) = (%v, %v, %v)", path, resp, ok, err)
		}
		return resp, genericapirequest.WithUser(ctx, resp.User)
	}

	// Workspace-scoped call reads User and UserMembershipIndex live (2 RPCs);
	// passing the wrapped user into resource.Begin performs 0 extra RPCs.
	resp1, ctx1 := call("/services/tenancy/clusters/o1:w1/apis/tenants.railgrid.ai/v1alpha1/memberships")
	if got := len(cs.Actions()); got != 2 {
		t.Fatalf("workspace-scoped call actions = %d, want 2 (Users list + index get): %+v", got, cs.Actions())
	}
	if virtualworkspace.ExtraValue(resp1.User, virtualworkspace.ExtraWorkspaceRole) != "member" {
		t.Fatalf("first call role = %q, want member", virtualworkspace.ExtraValue(resp1.User, virtualworkspace.ExtraWorkspaceRole))
	}
	req, err := resource.Begin(ctx1, cs.TenantsV1alpha1())
	if err != nil {
		t.Fatal(err)
	}
	if req.User != "user-alice" || req.WorkspaceRole("o1", "w1") != "member" {
		t.Fatalf("Begin returned unexpected req: %+v", req)
	}
	if got := len(cs.Actions()); got != 2 {
		t.Fatalf("Begin issued duplicate RPCs (total actions = %d, want 2): %+v", got, cs.Actions())
	}

	// Non-workspace-scoped call reads User live in auth and index once in Begin (2 RPCs total).
	cs.ClearActions()
	respOrg, ctxOrg := call("/services/tenancy/clusters/o1/apis/tenants.railgrid.ai/v1alpha1/workspaces")
	if got := len(cs.Actions()); got != 1 || cs.Actions()[0].GetResource().Resource != "users" {
		t.Fatalf("non-workspace auth actions = %+v, want single users list", cs.Actions())
	}
	if virtualworkspace.ExtraValue(respOrg.User, virtualworkspace.ExtraUserID) != "user-alice" {
		t.Fatalf("non-workspace call userId = %q, want user-alice", virtualworkspace.ExtraValue(respOrg.User, virtualworkspace.ExtraUserID))
	}
	reqOrg, err := resource.Begin(ctxOrg, cs.TenantsV1alpha1())
	if err != nil {
		t.Fatal(err)
	}
	if reqOrg.User != "user-alice" || reqOrg.OrgRole("o1") != tenancyv1alpha1.MembershipRoleAdmin {
		t.Fatalf("Begin org request = %+v, want user-alice admin in o1", reqOrg)
	}
	if got := len(cs.Actions()); got != 2 || cs.Actions()[1].GetResource().Resource != "usermembershipindices" {
		t.Fatalf("non-workspace auth+Begin actions = %+v, want users list + single index get", cs.Actions())
	}

	// Membership grants and revocations take effect immediately.
	updatedIdx := aliceIdx.DeepCopy()
	updatedIdx.Spec.Entries = []tenancyv1alpha1.MembershipIndexEntry{
		{OrgUUID: "o1", WorkspaceUUID: "w1", Role: tenancyv1alpha1.MembershipRoleAdmin},
	}
	if _, err := cs.TenantsV1alpha1().UserMembershipIndices().Update(context.Background(), updatedIdx, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	resp3, ctx3 := call("/services/tenancy/clusters/o1:w1/apis/tenants.railgrid.ai/v1alpha1/memberships")
	if virtualworkspace.ExtraValue(resp3.User, virtualworkspace.ExtraWorkspaceRole) != "admin" {
		t.Fatalf("promoted o1:w1 role = %q, want admin immediately", virtualworkspace.ExtraValue(resp3.User, virtualworkspace.ExtraWorkspaceRole))
	}
	req3, err := resource.Begin(ctx3, cs.TenantsV1alpha1())
	if err != nil || req3.WorkspaceRole("o1", "w1") != "admin" {
		t.Fatalf("Begin promoted role = (%+v, %v), want admin", req3, err)
	}
	resp4, ctx4 := call("/services/tenancy/clusters/o1:w2/apis/tenants.railgrid.ai/v1alpha1/memberships")
	if virtualworkspace.ExtraValue(resp4.User, virtualworkspace.ExtraWorkspaceRole) != "" {
		t.Fatalf("revoked o1:w2 role = %q, want empty immediately", virtualworkspace.ExtraValue(resp4.User, virtualworkspace.ExtraWorkspaceRole))
	}
	req4, err := resource.Begin(ctx4, cs.TenantsV1alpha1())
	if err != nil || req4.WorkspaceRole("o1", "w2") != "" {
		t.Fatalf("Begin revoked role = (%+v, %v), want empty", req4, err)
	}

	// Setting DeletionTimestamp immediately stops enrichment and causes Begin to return 401.
	now := metav1.Now()
	deleting := oidcUser.DeepCopy()
	deleting.DeletionTimestamp = &now
	if _, err := cs.TenantsV1alpha1().Users().Update(context.Background(), deleting, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	respDel, ctxDel := call("/services/tenancy/clusters/o1:w1/apis/tenants.railgrid.ai/v1alpha1/memberships")
	if got := virtualworkspace.ExtraValue(respDel.User, virtualworkspace.ExtraUserID); got != "" {
		t.Fatalf("deleting user should not receive UserID extra, got %q", got)
	}
	if _, err := resource.Begin(ctxDel, cs.TenantsV1alpha1()); !apierrors.IsUnauthorized(err) {
		t.Fatalf("Begin for deleting user err = %v, want Unauthorized", err)
	}

	// Re-creating a new User for the same RBAC identity resolves immediately to the new account.
	if err := cs.TenantsV1alpha1().Users().Delete(context.Background(), "user-alice", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	newUser := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice-2"},
		Spec: tenancyv1alpha1.UserSpec{
			Email:        "alice@example.com",
			Name:         "Alice Rejoined",
			RBACIdentity: "railgrid:alice@example.com",
		},
	}
	identity.SetRBACIdentityLabel(newUser)
	if _, err := cs.TenantsV1alpha1().Users().Create(context.Background(), newUser, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	newIdx := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice-2"},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{
			Entries: []tenancyv1alpha1.MembershipIndexEntry{
				{OrgUUID: "o1", WorkspaceUUID: "w1", Role: tenancyv1alpha1.MembershipRoleAdmin},
			},
		},
	}
	if _, err := cs.TenantsV1alpha1().UserMembershipIndices().Create(context.Background(), newIdx, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	respNew, ctxNew := call("/services/tenancy/clusters/o1:w1/apis/tenants.railgrid.ai/v1alpha1/memberships")
	if got := virtualworkspace.ExtraValue(respNew.User, virtualworkspace.ExtraUserID); got != "user-alice-2" {
		t.Fatalf("recreated user UserID = %q, want user-alice-2", got)
	}
	if got := virtualworkspace.ExtraValue(respNew.User, virtualworkspace.ExtraWorkspaceRole); got != "admin" {
		t.Fatalf("recreated user WorkspaceRole = %q, want admin", got)
	}
	reqNew, err := resource.Begin(ctxNew, cs.TenantsV1alpha1())
	if err != nil || reqNew.User != "user-alice-2" || reqNew.WorkspaceRole("o1", "w1") != "admin" {
		t.Fatalf("Begin for recreated user = (%+v, %v), want user-alice-2 admin in o1:w1", reqNew, err)
	}
}
