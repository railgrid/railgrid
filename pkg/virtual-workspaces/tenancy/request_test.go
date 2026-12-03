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
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

func TestResolveRootPath(t *testing.T) {
	for _, tc := range []struct {
		path     string
		accepted bool
		strip    string
		scope    scope
	}{
		{path: "/services/tenancy", accepted: true, strip: "/services/tenancy"},
		{path: "/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/organizations", accepted: true, strip: "/services/tenancy"},
		{path: "/services/tenancy/clusters/o1/apis/x", accepted: true, strip: "/services/tenancy/clusters/o1", scope: scope{org: "o1"}},
		{path: "/services/tenancy/clusters/o1:w1/apis/x", accepted: true, strip: "/services/tenancy/clusters/o1:w1", scope: scope{org: "o1", workspace: "w1"}},
		{path: "/services/tenancy/clusters/o1:w1:deeper/apis/x"},
		{path: "/services/tenancy/clusters//apis/x"},
		{path: "/services/tenancy/clusters/:w1/apis/x"},
		{path: "/services/tenancyother/apis"},
		{path: "/services/portal/"},
		{path: "/clusters/o1/apis/x"},
	} {
		accepted, strip, ctx := resolveRootPath(tc.path, context.Background())
		if accepted != tc.accepted || strip != tc.strip || scopeFrom(ctx) != tc.scope {
			t.Errorf("%s: got (%v, %q, %+v), want (%v, %q, %+v)", tc.path, accepted, strip, scopeFrom(ctx), tc.accepted, tc.strip, tc.scope)
		}
	}
}

// The caller is whoever kcp authenticated, mapped to an account. No account,
// no access: an identity is not signed up by using the API.
func TestCallerIsTheAccountBehindTheKCPIdentity(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	now := metav1.Now()
	e.user("leaving", func(u *tenancyv1alpha1.User) {
		u.DeletionTimestamp, u.Finalizers = &now, []string{tenancyv1alpha1.CleanupFinalizer}
	})
	users := e.mgr.users()

	if _, err := users.Get(as("alice"), SelfName, nil); err != nil {
		t.Fatalf("alice: %v", err)
	}
	// An identity provider may change the case of an email between sign-ins.
	shouting := genericapirequest.WithUser(context.Background(), &user.DefaultInfo{Name: "RAILGRID:Alice@Example.com"})
	got, err := users.Get(shouting, SelfName, nil)
	if err != nil || got.(*tenancyv1alpha1.User).Name != "alice" {
		t.Fatalf("case-insensitive identity: got %v, %v", got, err)
	}

	for name, ctx := range map[string]context.Context{
		"no user":         context.Background(),
		"anonymous":       genericapirequest.WithUser(context.Background(), &user.DefaultInfo{Name: user.Anonymous}),
		"no account":      as("stranger"),
		"account leaving": as("leaving"),
	} {
		_, err := users.Get(ctx, SelfName, nil)
		t.Run(name, func(t *testing.T) { wantCode(t, err, http.StatusUnauthorized) })
	}
}

func TestRoles(t *testing.T) {
	r := &request{rows: []tenancyv1alpha1.MembershipIndexEntry{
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
		got := r.orgRole(tc.org)
		if tc.ws != "" {
			got = r.workspaceRole(tc.org, tc.ws)
		}
		if got != tc.want {
			t.Errorf("%s/%s: got %q, want %q", tc.org, tc.ws, got, tc.want)
		}
	}
	if !r.inOrg("o3") || r.inOrg("o4") {
		t.Errorf("inOrg: o3=%v o4=%v, want true false", r.inOrg("o3"), r.inOrg("o4"))
	}
}
