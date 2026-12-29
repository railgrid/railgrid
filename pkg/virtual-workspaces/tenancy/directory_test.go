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
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/directory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

func asServiceAccount(sa user.Info, at ...string) context.Context {
	ctx := genericapirequest.WithUser(context.Background(), sa)
	path := PathPrefix + "/apis"
	if len(at) > 0 && at[0] != "" {
		path = PathPrefix + "/clusters/" + at[0] + "/apis"
	}
	_, _, ctx = resource.Resolver(PathPrefix)(ctx, framework.NewPathMatch(path, "", nil))
	return ctx
}

func TestWorkspaceDirectoryReadOnlyAndEffectiveMembers(t *testing.T) {
	e := newEnv(t)
	e.user("alice", func(u *tenancyv1alpha1.User) {
		u.Spec.Name = "Alice Admin"
		u.Spec.DefaultCluster = "secret-default-cluster"
		u.Spec.OIDCProviders = []tenancyv1alpha1.OIDCProvider{{
			Name:         "dex",
			ProviderID:   "sub-alice",
			Email:        "alice@example.com",
			AccessToken:  "super-secret-access-token",
			RefreshToken: "super-secret-refresh-token",
		}}
		limit := int32(99)
		u.Spec.Quota = &tenancyv1alpha1.UserQuota{Organizations: &limit}
		u.Status.PersonalOrg = "secret-personal-org"
	})
	e.user("bob", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Bob Builder" })
	e.user("carol", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Carol Outside" })
	e.user("dave", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Dave OrgOnly" })
	e.user("leaving", func(u *tenancyv1alpha1.User) {
		now := metav1.Now()
		u.DeletionTimestamp = &now
	})
	e.org("o1")
	e.org("o2")
	e.workspace("o1", "w1")
	e.workspace("o1", "w2")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	e.join("dave", "o1", "", member)
	e.join("leaving", "o1", "w1", member)
	e.join("carol", "o2", "", admin)
	// Seed a workspace token to verify no token secrets leak.
	_, secretBearer, err := e.ops.CreateWorkspaceToken(context.Background(), "o1", "w1", "ci-bot", "CI", "alice")
	if err != nil {
		t.Fatal(err)
	}

	sub := &workspaceDirectory{mgr: e.mgr}
	if methods := sub.ConnectMethods(); len(methods) != 1 || methods[0] != http.MethodGet {
		t.Fatalf("ConnectMethods = %v, want [GET]", methods)
	}

	getDir := func(ctx context.Context, name, rawQuery string) (WorkspaceDirectory, string, error) {
		t.Helper()
		r := &responder{}
		handler, err := sub.Connect(ctx, name, nil, r)
		if err != nil {
			return WorkspaceDirectory{}, "", err
		}
		target := "/"
		if rawQuery != "" {
			target += "?" + rawQuery
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if r.err != nil {
			return WorkspaceDirectory{}, rec.Body.String(), r.err
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
		}
		var out WorkspaceDirectory
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decoding directory response: %v (body=%s)", err, rec.Body.String())
		}
		return out, rec.Body.String(), nil
	}

	// Workspace member bob reads w1 by cluster ID and sees org-admin alice + member bob
	// (NOT dave who is org-only member, NOT carol in o2, NOT deleting user leaving).
	dir, raw, err := getDir(as("bob"), "cluster-w1", "")
	wantCode(t, err, 0)
	if dir.Workspace != "w1" || dir.Organization != "o1" || dir.Cluster != "cluster-w1" {
		t.Fatalf("unexpected header fields: %+v", dir)
	}
	if len(dir.Members) != 2 ||
		dir.Members[0] != (DirectoryMember{UserID: "alice", Email: "alice@example.com", DisplayName: "Alice Admin", Role: admin, RBACIdentity: identityOf("alice")}) ||
		dir.Members[1] != (DirectoryMember{UserID: "bob", Email: "bob@example.com", DisplayName: "Bob Builder", Role: member, RBACIdentity: identityOf("bob")}) {
		t.Fatalf("unexpected members: %+v", dir.Members)
	}
	// Verify zero leakage of OIDC credentials, tokens, quota, or internal User fields.
	for _, forbidden := range []string{"super-secret-access-token", "super-secret-refresh-token", secretBearer, "secret-default-cluster", "secret-personal-org", "oidcProviders", "quota"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("directory response leaked sensitive string %q: %s", forbidden, raw)
		}
	}

	// Org-scoped addressing works too: GET /clusters/o1/.../workspaces/w1/directory.
	orgScoped, _, err := getDir(as("bob", "o1"), "w1", "")
	wantCode(t, err, 0)
	if len(orgScoped.Members) != 2 {
		t.Fatalf("org-scoped members = %+v", orgScoped.Members)
	}

	// Org admin alice reads w2 (no explicit workspace rows) and sees herself as admin.
	w2Dir, _, err := getDir(as("alice"), "cluster-w2", "")
	wantCode(t, err, 0)
	if len(w2Dir.Members) != 1 || w2Dir.Members[0].UserID != "alice" || w2Dir.Members[0].Role != admin {
		t.Fatalf("w2 members = %+v", w2Dir.Members)
	}

	// Explicit workspace role overrides implied org-admin role (matching WorkspaceRole).
	e.join("alice", "o1", "w2", member)
	w2Override, _, err := getDir(as("alice"), "cluster-w2", "")
	wantCode(t, err, 0)
	if len(w2Override.Members) != 1 || w2Override.Members[0].Role != member {
		t.Fatalf("w2 explicit override = %+v, want alice=member", w2Override.Members)
	}

	// Filters: userId, email (case-insensitive), rbacIdentity (case-insensitive).
	byUID, _, err := getDir(as("bob"), "cluster-w1", "userId=alice")
	wantCode(t, err, 0)
	if len(byUID.Members) != 1 || byUID.Members[0].UserID != "alice" {
		t.Fatalf("userId filter = %+v", byUID.Members)
	}
	byEmail, _, err := getDir(as("bob"), "cluster-w1", "email=BOB@EXAMPLE.COM")
	wantCode(t, err, 0)
	if len(byEmail.Members) != 1 || byEmail.Members[0].UserID != "bob" {
		t.Fatalf("email filter = %+v", byEmail.Members)
	}
	byRBAC, _, err := getDir(as("bob"), "cluster-w1", "rbacIdentity=RAILGRID:ALICE@EXAMPLE.COM")
	wantCode(t, err, 0)
	if len(byRBAC.Members) != 1 || byRBAC.Members[0].UserID != "alice" {
		t.Fatalf("rbacIdentity filter = %+v", byRBAC.Members)
	}

	// Invalid query parameters and non-GET requests are refused.
	_, _, err = getDir(as("bob"), "cluster-w1", "unknown=1")
	wantCode(t, err, http.StatusBadRequest)
	_, _, err = getDir(as("bob"), "cluster-w1", "userId=a&userId=b")
	wantCode(t, err, http.StatusBadRequest)

	handler, err := sub.Connect(as("bob"), "cluster-w1", nil, nil)
	wantCode(t, err, 0)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, "/", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status = %d, want 405", method, rec.Code)
		}
	}
}

func TestWorkspaceDirectoryStrictScopingAndRBAC(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"alice", "bob", "carol"} {
		e.user(u)
	}
	e.org("o1")
	e.org("o2")
	e.workspace("o1", "w1")
	e.workspace("o1", "w2")
	e.workspace("o1", "addon-abc")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	e.join("carol", "o2", "", admin)

	sub := &workspaceDirectory{mgr: e.mgr}

	// Unauthenticated / anonymous / no-User callers get 401.
	for name, ctx := range map[string]context.Context{
		"no user":    context.Background(),
		"anonymous":  genericapirequest.WithUser(context.Background(), &user.DefaultInfo{Name: user.Anonymous}),
		"no account": as("stranger"),
	} {
		_, err := sub.Connect(ctx, "cluster-w1", nil, nil)
		t.Run(name, func(t *testing.T) { wantCode(t, err, http.StatusUnauthorized) })
	}

	// Invalid scopes / cluster IDs get 400.
	_, err := sub.Connect(as("bob", "o1:w1"), "w1", nil, nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = sub.Connect(as("bob"), "root:org:ws", nil, nil)
	wantCode(t, err, http.StatusBadRequest)

	// Non-members & cross-workspace human requests get 403 (never 404 on unknown cluster IDs).
	_, err = sub.Connect(as("bob"), "cluster-w2", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(as("bob", "o1"), "w2", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(as("carol"), "cluster-w1", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(as("carol", "o1"), "w1", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(as("carol"), "nonexistentcluster", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	// Org admin on org-scoped missing workspace gets 404.
	_, err = sub.Connect(as("alice", "o1"), "missing", nil, nil)
	wantCode(t, err, http.StatusNotFound)

	// ServiceAccount callers: strictly authorized per workspace via AuthorizeWorkspaceDirectory.
	boundAddonSA := &user.DefaultInfo{
		Name:  "system:serviceaccount:default:agents",
		Extra: map[string][]string{"authentication.kcp.io/cluster-name": {"agentscluster"}},
	}
	unboundAddonSA := &user.DefaultInfo{
		Name:  "system:serviceaccount:default:other",
		Extra: map[string][]string{"authentication.kcp.io/cluster-name": {"othercluster"}},
	}
	wsLocalSA := &user.DefaultInfo{
		Name:  "system:serviceaccount:default:ci-token",
		Extra: map[string][]string{"authentication.kcp.io/cluster-name": {"cluster-w1"}},
	}

	e.ops.directoryAuth = func(_ context.Context, orgUUID, wsUUID, clusterName string, caller user.Info) (bool, error) {
		if orgUUID == "o1" && wsUUID == "w1" && clusterName == "cluster-w1" {
			return caller.GetName() == boundAddonSA.Name || caller.GetName() == wsLocalSA.Name, nil
		}
		return false, nil
	}

	// Bound add-on and workspace-local SA succeed for w1.
	for _, sa := range []user.Info{boundAddonSA, wsLocalSA} {
		h, err := sub.Connect(asServiceAccount(sa), "cluster-w1", nil, nil)
		wantCode(t, err, 0)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s on w1: status = %d", sa.GetName(), rec.Code)
		}
	}

	// Bound add-on for w1 is DENIED on w2; unbound add-on is DENIED on w1; addon workspace is DENIED.
	_, err = sub.Connect(asServiceAccount(boundAddonSA), "cluster-w2", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(asServiceAccount(wsLocalSA), "cluster-w2", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(asServiceAccount(unboundAddonSA), "cluster-w1", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(asServiceAccount(boundAddonSA), "cluster-addon-abc", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(asServiceAccount(boundAddonSA, "o1"), "missing", nil, nil)
	wantCode(t, err, http.StatusForbidden)

	// Authorizer error fails closed with 503 and does not leak internal details.
	e.ops.directoryAuth = func(context.Context, string, string, string, user.Info) (bool, error) {
		return false, errors.New("internal kcp dial 10.0.0.9 failed")
	}
	_, err = sub.Connect(asServiceAccount(boundAddonSA), "cluster-w1", nil, nil)
	wantCode(t, err, http.StatusServiceUnavailable)
	if strings.Contains(err.Error(), "10.0.0.9") {
		t.Fatalf("503 error leaked internal details: %v", err)
	}
}

// End-to-end integration test: pkg/addons/sdk/directory.Client talking directly
// to tenancy's workspaceDirectory handler over HTTP.
func TestDirectorySDKClientWithTenancyHandler(t *testing.T) {
	e := newEnv(t)
	e.user("alice", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Alice" })
	e.user("bob", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Bob" })
	e.org("o1")
	e.workspace("o1", "w1")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "w1", member)

	sub := &workspaceDirectory{mgr: e.mgr}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		_, _, ctx = resource.Resolver(PathPrefix)(ctx, framework.NewPathMatch(r.URL.Path, "", nil))
		switch r.Header.Get("Authorization") {
		case "Bearer bob":
			ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: identityOf("bob")})
		case "Bearer stranger":
			ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: identityOf("stranger")})
		}
		// Extract workspaces/<name>/directory segment.
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 2 || parts[len(parts)-1] != DirectorySubresource {
			http.NotFound(w, r)
			return
		}
		name := parts[len(parts)-2]
		handler, err := sub.Connect(ctx, name, nil, nil)
		if err != nil {
			status := metav1.Status{Code: http.StatusInternalServerError, Message: err.Error()}
			if se, ok := err.(interface{ Status() metav1.Status }); ok {
				status = se.Status()
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(int(status.Code))
			_ = json.NewEncoder(w).Encode(status)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	client, err := directory.New(&rest.Config{Host: srv.URL + "/clusters/cluster-w1", BearerToken: "bob"}, "")
	if err != nil {
		t.Fatal(err)
	}
	members, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 || members[0].UserID != "alice" || members[1].UserID != "bob" {
		t.Fatalf("List = %+v", members)
	}
	alice, err := client.LookupByEmail(context.Background(), "alice@example.com")
	if err != nil || alice.DisplayName != "Alice" || alice.Role != admin {
		t.Fatalf("LookupByEmail = (%+v, %v)", alice, err)
	}
	if _, err := client.Get(context.Background(), "nobody"); !errors.Is(err, directory.ErrNotFound) {
		t.Fatalf("Get(nobody) err = %v, want ErrNotFound", err)
	}

	// Verify callerWithWorkspaceRole attaches canonical extras cleanly.
	req, err := resource.Begin(as("bob", "o1:w1"), e.client.TenantsV1alpha1())
	if err != nil {
		t.Fatal(err)
	}
	enriched := callerWithWorkspaceRole(req, "o1", "w1")
	id := virtualworkspace.CallerIdentityFrom(enriched)
	if id.UserID != "bob" || id.Email != "bob@example.com" || id.DisplayName != "Bob" || id.WorkspaceRole != member {
		t.Fatalf("callerWithWorkspaceRole = %+v", id)
	}

	// Unauthenticated client gets ErrUnauthorized.
	anonClient, _ := directory.New(&rest.Config{Host: srv.URL}, "cluster-w1")
	if _, err := anonClient.List(context.Background()); !errors.Is(err, directory.ErrUnauthorized) {
		t.Fatalf("anon err = %v, want ErrUnauthorized", err)
	}
}
