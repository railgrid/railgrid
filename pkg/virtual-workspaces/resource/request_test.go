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

package resource

import (
	"context"
	"testing"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	tenancyfake "github.com/railgrid/railgrid/pkg/client/clientset/versioned/fake"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

const (
	admin  = tenancyv1alpha1.MembershipRoleAdmin
	member = tenancyv1alpha1.MembershipRoleMember
)

func TestResolveRootPath(t *testing.T) {
	for _, tc := range []struct {
		path     string
		accepted bool
		strip    string
		scope    Scope
	}{
		{path: "/services/tenancy", accepted: true, strip: "/services/tenancy"},
		{path: "/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/organizations", accepted: true, strip: "/services/tenancy"},
		{path: "/services/tenancy/clusters/o1/apis/x", accepted: true, strip: "/services/tenancy/clusters/o1", scope: Scope{Org: "o1"}},
		{path: "/services/tenancy/clusters/o1:w1/apis/x", accepted: true, strip: "/services/tenancy/clusters/o1:w1", scope: Scope{Org: "o1", Workspace: "w1"}},
		{path: "/services/tenancy/clusters/o1:w1:deeper/apis/x"},
		{path: "/services/tenancy/clusters//apis/x"},
		{path: "/services/tenancy/clusters/:w1/apis/x"},
		{path: "/services/tenancyother/apis"},
		{path: "/services/portal/"},
		{path: "/clusters/o1/apis/x"},
	} {
		accepted, strip, ctx := Resolver("/services/tenancy")(context.Background(), framework.NewPathMatch(tc.path, "", nil))
		if accepted != tc.accepted || strip != tc.strip || ScopeFrom(ctx) != tc.scope {
			t.Errorf("%s: got (%v, %q, %+v), want (%v, %q, %+v)", tc.path, accepted, strip, ScopeFrom(ctx), tc.accepted, tc.strip, tc.scope)
		}
	}
}

func TestRoles(t *testing.T) {
	r := &Request{Rows: []tenancyv1alpha1.MembershipIndexEntry{
		{OrgUUID: "o1", Role: admin},
		{OrgUUID: "o1", WorkspaceUUID: "w1", Role: member},
		{OrgUUID: "o2", Role: member},
		{OrgUUID: "o2", WorkspaceUUID: "w2", Role: admin},
		{OrgUUID: "o3", WorkspaceUUID: "w3", Role: member},
	}}
	for _, tc := range []struct{ org, ws, want string }{
		{"o1", "", admin},
		{"o1", "w1", member},   // an explicit workspace row wins
		{"o1", "other", admin}, // an organization admin is admin everywhere in it
		{"o2", "", member},
		{"o2", "w2", admin},
		{"o2", "other", ""},
		{"o3", "", ""},
		{"o3", "w3", member},
		{"o4", "", ""},
	} {
		got := r.OrgRole(tc.org)
		if tc.ws != "" {
			got = r.WorkspaceRole(tc.org, tc.ws)
		}
		if got != tc.want {
			t.Errorf("%s/%s: got %q, want %q", tc.org, tc.ws, got, tc.want)
		}
	}
	if !r.InOrg("o3") || r.InOrg("o4") {
		t.Errorf("inOrg: o3=%v o4=%v, want true false", r.InOrg("o3"), r.InOrg("o4"))
	}
}

func TestBeginPropagatesCanonicalIdentityExtras(t *testing.T) {
	u := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice"},
		Spec: tenancyv1alpha1.UserSpec{
			Email:        "alice@example.com",
			Name:         "Alice",
			RBACIdentity: "railgrid:alice@example.com",
		},
	}
	identity.SetRBACIdentityLabel(u)
	idx := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice"},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{
			Entries: []tenancyv1alpha1.MembershipIndexEntry{
				{OrgUUID: "o1", Role: admin},
				{OrgUUID: "o1", WorkspaceUUID: "w1", Role: member},
			},
		},
	}
	client := tenancyfake.NewSimpleClientset(u).TenantsV1alpha1()
	if _, err := client.UserMembershipIndices().Create(context.Background(), idx, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	orig := &user.DefaultInfo{Name: "railgrid:alice@example.com", UID: "uid-1", Groups: []string{"system:authenticated"}}
	_, _, ctx := Resolver("/services/tenancy")(
		genericapirequest.WithUser(context.Background(), orig),
		framework.NewPathMatch("/services/tenancy/clusters/o1:w1/apis/tenants.railgrid.ai/v1alpha1/memberships", "", nil),
	)
	req, err := Begin(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	if req.User != "user-alice" || req.Email != "alice@example.com" || req.DisplayName != "Alice" {
		t.Fatalf("unexpected request fields: %+v", req)
	}
	id := virtualworkspace.CallerIdentityFrom(req.Caller)
	if id.UserID != "user-alice" || id.Email != "alice@example.com" || id.DisplayName != "Alice" || id.WorkspaceRole != member {
		t.Fatalf("req.Caller identity = %+v, want member in o1:w1", id)
	}
	// Original user.Info must not be mutated.
	if orig.Extra != nil {
		t.Fatalf("original user.Info mutated: %+v", orig.Extra)
	}
	// WithRequestCaller places enriched user.Info into context.
	ctxUser, ok := genericapirequest.UserFrom(WithRequestCaller(ctx, req))
	if !ok || virtualworkspace.ExtraValue(ctxUser, virtualworkspace.ExtraWorkspaceRole) != member {
		t.Fatalf("WithRequestCaller user = %v, ok=%v", ctxUser, ok)
	}

	// Org admin gets implied admin role in workspace without explicit row.
	_, _, w2Ctx := Resolver("/services/tenancy")(
		genericapirequest.WithUser(context.Background(), orig),
		framework.NewPathMatch("/services/tenancy/clusters/o1:w2/apis/tenants.railgrid.ai/v1alpha1/memberships", "", nil),
	)
	req2, err := Begin(w2Ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	if got := virtualworkspace.ExtraValue(req2.Caller, virtualworkspace.ExtraWorkspaceRole); got != admin {
		t.Fatalf("o1:w2 workspace role = %q, want admin", got)
	}

	// Switching to an unscoped/non-member request clears any prior stale WorkspaceRole.
	stale := virtualworkspace.WithIdentityExtras(orig, virtualworkspace.IdentityExtras{WorkspaceRole: admin})
	_, _, nonMemberCtx := Resolver("/services/tenancy")(
		genericapirequest.WithUser(context.Background(), stale),
		framework.NewPathMatch("/services/tenancy/clusters/o2:w9/apis/tenants.railgrid.ai/v1alpha1/memberships", "", nil),
	)
	req3, err := Begin(nonMemberCtx, client)
	if err != nil {
		t.Fatal(err)
	}
	if got := virtualworkspace.ExtraValue(req3.Caller, virtualworkspace.ExtraWorkspaceRole); got != "" {
		t.Fatalf("non-member workspace role = %q, want empty (stale role leaked)", got)
	}
}

func TestBeginReusesHubAuthenticatedUserWithoutDuplicateRPCs(t *testing.T) {
	u := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice"},
		Spec: tenancyv1alpha1.UserSpec{
			Email:        "alice@example.com",
			Name:         "Alice",
			RBACIdentity: "railgrid:alice@example.com",
		},
	}
	identity.SetRBACIdentityLabel(u)
	idx := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice"},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{
			Entries: []tenancyv1alpha1.MembershipIndexEntry{
				{OrgUUID: "o1", Role: admin},
				{OrgUUID: "o1", WorkspaceUUID: "w1", Role: member},
			},
		},
	}
	cs := tenancyfake.NewSimpleClientset(u)
	if _, err := cs.TenantsV1alpha1().UserMembershipIndices().Create(context.Background(), idx, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	client := cs.TenantsV1alpha1()

	// 1. AuthenticatedUser with rows already fetched -> 0 kcp RPCs in Begin.
	cs.ClearActions()
	base := &user.DefaultInfo{Name: "railgrid:alice@example.com", Groups: []string{"system:authenticated"}}
	hubUser := NewAuthenticatedUser(base, u, idx.Spec.Entries, true)
	_, _, ctx := Resolver("/services/tenancy")(
		genericapirequest.WithUser(context.Background(), hubUser),
		framework.NewPathMatch("/services/tenancy/clusters/o1:w1/apis/tenants.railgrid.ai/v1alpha1/memberships", "", nil),
	)
	req, err := Begin(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	if actions := cs.Actions(); len(actions) != 0 {
		t.Fatalf("expected 0 duplicate kcp RPCs when AuthenticatedUser has rows, got %d: %+v", len(actions), actions)
	}
	if req.User != "user-alice" || req.Email != "alice@example.com" || virtualworkspace.ExtraValue(req.Caller, virtualworkspace.ExtraWorkspaceRole) != member {
		t.Fatalf("unexpected req from AuthenticatedUser: %+v", req)
	}

	// 2. AuthenticatedUser without rows (e.g. non-workspace path) -> skips Users().List, reads index once.
	cs.ClearActions()
	hubUserNoRows := NewAuthenticatedUser(base, u, nil, false)
	_, _, orgCtx := Resolver("/services/tenancy")(
		genericapirequest.WithUser(context.Background(), hubUserNoRows),
		framework.NewPathMatch("/services/tenancy/clusters/o1/apis/tenants.railgrid.ai/v1alpha1/workspaces", "", nil),
	)
	reqOrg, err := Begin(orgCtx, client)
	if err != nil {
		t.Fatal(err)
	}
	if actions := cs.Actions(); len(actions) != 1 || actions[0].GetResource().Resource != "usermembershipindices" {
		t.Fatalf("expected exactly 1 index get (no Users list), got %+v", actions)
	}
	if reqOrg.OrgRole("o1") != admin {
		t.Fatalf("expected org admin role, got %q", reqOrg.OrgRole("o1"))
	}

	// 3. Plain user.Info carrying ExtraUserID cannot bypass live User lookup.
	cs.ClearActions()
	spoofed := &user.DefaultInfo{
		Name:  "railgrid:ghost@example.com",
		Extra: map[string][]string{virtualworkspace.ExtraUserID: {"user-alice"}},
	}
	_, _, spoofCtx := Resolver("/services/tenancy")(
		genericapirequest.WithUser(context.Background(), spoofed),
		framework.NewPathMatch("/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/users/me", "", nil),
	)
	if _, err := Begin(spoofCtx, client); err == nil {
		t.Fatal("expected Unauthorized for spoofed plain user.Info with ExtraUserID")
	}
}
