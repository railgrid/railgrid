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
	"time"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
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

func TestEnrichAuthenticatedUserCachesLookupsAndAvoidsDuplicateBeginRPCs(t *testing.T) {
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
	authn := enrichAuthenticatedUserWithTTL(base, cs.TenantsV1alpha1(), 50*time.Millisecond)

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

	// First workspace-scoped call populates User cache and fetches live UserMembershipIndex (2 RPCs).
	resp1, ctx1 := call("/services/tenancy/clusters/o1:w1/apis/tenants.railgrid.ai/v1alpha1/memberships")
	if got := len(cs.Actions()); got != 2 {
		t.Fatalf("first call actions = %d, want 2 (Users list + index get): %+v", got, cs.Actions())
	}
	if virtualworkspace.ExtraValue(resp1.User, virtualworkspace.ExtraWorkspaceRole) != "member" {
		t.Fatalf("first call role = %q, want member", virtualworkspace.ExtraValue(resp1.User, virtualworkspace.ExtraWorkspaceRole))
	}

	// Passing the hub-authenticated user directly into resource.Begin performs 0 extra RPCs.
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

	// Subsequent calls within TTL reuse cached User metadata, while reading
	// UserMembershipIndex live (1 additional RPC per workspace-scoped call).
	resp2, _ := call("/services/tenancy/clusters/o1:w2/apis/tenants.railgrid.ai/v1alpha1/memberships")
	if virtualworkspace.ExtraValue(resp2.User, virtualworkspace.ExtraWorkspaceRole) != "admin" {
		t.Fatalf("o1:w2 role = %q, want admin", virtualworkspace.ExtraValue(resp2.User, virtualworkspace.ExtraWorkspaceRole))
	}
	if got := len(cs.Actions()); got != 3 {
		t.Fatalf("warm second call actions = %d, want 3 (cached User + live index get): %+v", got, cs.Actions())
	}

	// Membership grants and revocations take effect immediately even while User cache is warm.
	updatedIdx := aliceIdx.DeepCopy()
	updatedIdx.Spec.Entries = []tenancyv1alpha1.MembershipIndexEntry{
		{OrgUUID: "o1", WorkspaceUUID: "w1", Role: tenancyv1alpha1.MembershipRoleAdmin},
	}
	if _, err := cs.TenantsV1alpha1().UserMembershipIndices().Update(context.Background(), updatedIdx, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	cs.ClearActions()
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
	if got := len(cs.Actions()); got != 2 {
		t.Fatalf("warm membership mutation calls actions = %d, want 2 (live index gets only): %+v", got, cs.Actions())
	}

	// After TTL expires, User cache refreshes as well.
	time.Sleep(70 * time.Millisecond)
	_, _ = call("/services/tenancy/clusters/o1:w1/apis/tenants.railgrid.ai/v1alpha1/memberships")
	if got := len(cs.Actions()); got != 4 {
		t.Fatalf("post-TTL call actions = %d, want 4 (Users list + live index get): %+v", got, cs.Actions())
	}
}
