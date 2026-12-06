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

package management

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyfake "github.com/railgrid/railgrid/pkg/client/clientset/versioned/fake"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

// The platform's people: alice signed in through the identity provider, the
// static user with the dev token, and bob is nobody's manager in any test.
var (
	static = identity.NewStaticToken("dev-token")

	aliceIdentity = "railgrid:alice@example.com"
	bobIdentity   = "railgrid:bob@example.com"
)

func platformUser(name, email, rbacIdentity string) *tenancyv1alpha1.User {
	u := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       tenancyv1alpha1.UserSpec{Email: email, Name: name, RBACIdentity: rbacIdentity},
	}
	identity.SetRBACIdentityLabel(u)
	return u
}

func newHandler(managers ...string) *Handler {
	clientset := tenancyfake.NewSimpleClientset(
		platformUser("user-alice", "alice@example.com", aliceIdentity),
		platformUser("user-bob", "bob@example.com", bobIdentity),
		platformUser(static.UserName, "", static.RBACIdentity),
	)
	return New(Options{Users: managers}, clientset.TenantsV1alpha1(), &fakeOps{}, &fakeWorkspaces{})
}

func authenticated(name string) user.Info {
	return &user.DefaultInfo{Name: name, Groups: []string{user.AllAuthenticated}}
}

var anonymous user.Info = &user.DefaultInfo{Name: user.Anonymous, Groups: []string{user.AllUnauthenticated}}

// call makes one request the way the root API server does: the authorizer
// first, and the handler only for a caller it admitted. A refused caller is
// answered 403 by the server, never by the handler.
func call(t *testing.T, h *Handler, caller user.Info, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := genericapirequest.WithUser(context.Background(), caller)
	decision, _, err := h.Authorize(ctx, authorizer.AttributesRecord{User: caller, Verb: "get", Path: path})
	if err != nil {
		t.Fatalf("authorizing %s as %s: %v", path, caller.GetName(), err)
	}
	rec := httptest.NewRecorder()
	if decision != authorizer.DecisionAllow {
		rec.WriteHeader(http.StatusForbidden)
		return rec
	}
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, method, path, nil))
	return rec
}

func TestAccess(t *testing.T) {
	for _, tc := range []struct {
		name     string
		managers []string
		caller   user.Info
		wantCode int
		wantUser string
	}{
		{name: "manager by User name", managers: []string{"user-alice"}, caller: authenticated(aliceIdentity), wantCode: http.StatusOK, wantUser: "user-alice"},
		{name: "manager by email", managers: []string{"alice@example.com"}, caller: authenticated(aliceIdentity), wantCode: http.StatusOK, wantUser: "user-alice"},
		{name: "manager by kcp identity", managers: []string{aliceIdentity}, caller: authenticated(aliceIdentity), wantCode: http.StatusOK, wantUser: "user-alice"},
		{name: "entries are trimmed and case-insensitive", managers: []string{" Alice@Example.com "}, caller: authenticated(aliceIdentity), wantCode: http.StatusOK, wantUser: "user-alice"},
		{name: "the identity kcp reports may differ in case", managers: []string{"alice@example.com"}, caller: authenticated("railgrid:Alice@Example.com"), wantCode: http.StatusOK, wantUser: "user-alice"},
		{name: "one of several", managers: []string{"carol@example.com", "user-alice"}, caller: authenticated(aliceIdentity), wantCode: http.StatusOK, wantUser: "user-alice"},
		{name: "static token by User name", managers: []string{static.UserName}, caller: authenticated(static.RBACIdentity), wantCode: http.StatusOK, wantUser: static.UserName},
		{name: "static token by kcp identity", managers: []string{static.RBACIdentity}, caller: authenticated(static.RBACIdentity), wantCode: http.StatusOK, wantUser: static.UserName},

		{name: "someone else", managers: []string{"alice@example.com"}, caller: authenticated(bobIdentity), wantCode: http.StatusForbidden},
		{name: "nobody is listed", caller: authenticated(aliceIdentity), wantCode: http.StatusForbidden},
		{name: "blank entries list nobody", managers: []string{"", "  "}, caller: authenticated(static.RBACIdentity), wantCode: http.StatusForbidden},
		{name: "a display name is not an identity", managers: []string{"Alice"}, caller: authenticated(aliceIdentity), wantCode: http.StatusForbidden},
		{name: "an entry is not a prefix", managers: []string{"alice@example.co", "railgrid:static:"}, caller: authenticated(aliceIdentity), wantCode: http.StatusForbidden},
		{name: "a listed identity without a User", managers: []string{"railgrid:ghost@example.com", "ghost@example.com"}, caller: authenticated("railgrid:ghost@example.com"), wantCode: http.StatusForbidden},
		{name: "anonymous", managers: []string{user.Anonymous, "alice@example.com"}, caller: anonymous, wantCode: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := call(t, newHandler(tc.managers...), tc.caller, http.MethodGet, PathAccess)
			if rec.Code != tc.wantCode {
				t.Fatalf("GET %s = %d, want %d: %s", PathAccess, rec.Code, tc.wantCode, rec.Body)
			}
			if tc.wantCode != http.StatusOK {
				return
			}
			var raw map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatalf("decoding %q: %v", rec.Body, err)
			}
			if len(raw) != 1 || raw["user"] != tc.wantUser {
				t.Fatalf("body = %s, want {\"user\":%q}", rec.Body, tc.wantUser)
			}
		})
	}
}

// Access is the one path its virtual workspace accepts, and the platform
// services' workspaces the paths under theirs; both are registered before
// the resources, whose resolver accepts everything else under the prefix.
// The authorizer closes all of it to everyone but a manager.
func TestAccessIsItsOwnVirtualWorkspace(t *testing.T) {
	h := newHandler("alice@example.com")
	vws := NamedVirtualWorkspaces(h)
	if len(vws) != 3 || vws[0].Name != AccessName || vws[1].Name != ServicesName || vws[2].Name != Name {
		t.Fatalf("virtual workspaces = %v, want %s, %s, then %s", vws, AccessName, ServicesName, Name)
	}
	ctx := context.Background()
	for path, want := range map[string]string{
		PathAccess:                               AccessName,
		PathAccess + "/":                         Name,
		PathAccess + "/more":                     Name,
		PathPrefix:                               Name,
		PathPrefix + "/":                         Name,
		PathPrefix + "/apis":                     Name,
		PathPrefix + "/accessed":                 Name,
		PathServices:                             Name,
		PathServices + "/switchboard/kubeconfig": ServicesName,
		PathServices + "/switchboard/proxy/api/v1/secrets":                       ServicesName,
		PathPrefix + "/servicesx/switchboard/kubeconfig":                         Name,
		PathPrefix + "/apis/tenants.railgrid.ai/v1alpha1/users":                  Name,
		PathPrefix + "/clusters/o1/apis/tenants.railgrid.ai/v1alpha1/workspaces": Name,
		PathPrefix + "/apis/extensions.railgrid.ai/v1alpha1/addons":              Name,
		"/services/managementx":                                                  "",
		"/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/users":              "",
	} {
		got := ""
		for _, vw := range vws {
			if accepted, _, _ := vw.ResolveRootPath(ctx, framework.NewPathMatch(path, "", nil)); accepted {
				got = vw.Name
				break
			}
		}
		if got != want {
			t.Errorf("%s is served by %q, want %q", path, got, want)
		}
		if want == "" {
			continue
		}
		if rec := call(t, h, authenticated(bobIdentity), http.MethodGet, path); rec.Code != http.StatusForbidden {
			t.Errorf("non-manager GET %s = %d, want 403", path, rec.Code)
		}
	}
	if rec := call(t, h, authenticated(aliceIdentity), http.MethodPost, PathAccess); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("manager POST %s = %d, want 405", PathAccess, rec.Code)
	}
}

// The handler does not serve on the authorizer's word alone.
func TestHandlerRefusesOnItsOwn(t *testing.T) {
	h := newHandler("alice@example.com")
	for name, caller := range map[string]user.Info{"non-manager": authenticated(bobIdentity), "anonymous": anonymous, "nobody": nil} {
		ctx := context.Background()
		if caller != nil {
			ctx = genericapirequest.WithUser(ctx, caller)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, PathAccess, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: GET %s = %d, want 403", name, PathAccess, rec.Code)
		}
	}
}

// Who is a manager is read on every request: a User that signs in after the
// first refusal is admitted, and one that is deleted is refused.
func TestMembershipFollowsUsers(t *testing.T) {
	clientset := tenancyfake.NewSimpleClientset()
	users := clientset.TenantsV1alpha1()
	h := New(Options{Users: []string{"alice@example.com"}}, users, &fakeOps{}, &fakeWorkspaces{})
	ctx := context.Background()

	if rec := call(t, h, authenticated(aliceIdentity), http.MethodGet, PathAccess); rec.Code != http.StatusForbidden {
		t.Fatalf("before the User exists: %d, want 403", rec.Code)
	}
	if _, err := users.Users().Create(ctx, platformUser("user-alice", "alice@example.com", aliceIdentity), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if rec := call(t, h, authenticated(aliceIdentity), http.MethodGet, PathAccess); rec.Code != http.StatusOK {
		t.Fatalf("once the User exists: %d, want 200", rec.Code)
	}
	if err := users.Users().Delete(ctx, "user-alice", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if rec := call(t, h, authenticated(aliceIdentity), http.MethodGet, PathAccess); rec.Code != http.StatusForbidden {
		t.Fatalf("after the User is deleted: %d, want 403", rec.Code)
	}
}
