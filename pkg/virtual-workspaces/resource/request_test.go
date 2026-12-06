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

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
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
