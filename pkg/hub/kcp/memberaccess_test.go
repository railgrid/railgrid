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

package kcp

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/component-helpers/auth/rbac/validation"

	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

// testExport is an APIExport of resources in group, annotated with
// annotations. A verb, an endpoint, mcp and ui are forwarded to the add-on
// (virtual storage); a kind is stored.
func testExport(name, group string, annotations map[string]string, kinds, served []string) *unstructured.Unstructured {
	var resources []any
	for _, kind := range kinds {
		resources = append(resources, map[string]any{"group": group, "name": kind, "schema": "v1." + kind, "storage": map[string]any{"crd": map[string]any{}}})
	}
	for _, resource := range served {
		resources = append(resources, map[string]any{"group": group, "name": resource, "schema": "v1." + resource, "storage": map[string]any{"virtual": map[string]any{}}})
	}
	export := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2", "kind": "APIExport",
		"metadata": map[string]any{"name": name},
		"spec":     map[string]any{"resources": resources},
	}}
	if annotations != nil {
		export.SetAnnotations(annotations)
	}
	return export
}

const docsGroup = "docs.example.dev"

func docsExport(annotations map[string]string) *unstructured.Unstructured {
	return testExport(docsGroup, docsGroup, annotations,
		[]string{"documents", "folders"},
		[]string{"documents/share", "documents/render", "search", install.MCPResource, install.UIResource})
}

func narrowed(rules string) map[string]string {
	return map[string]string{
		install.MemberRulesAnnotation:   rules,
		install.ReadOnlyVerbsAnnotation: "documents/render",
	}
}

func rule(group string, resources, verbs []string, names ...string) rbacv1.PolicyRule {
	return rbacv1.PolicyRule{APIGroups: []string{group}, Resources: resources, Verbs: verbs, ResourceNames: names}
}

// holds reports whether rules let their holder verb resource (the object
// name, "" for any).
func holds(rules []rbacv1.PolicyRule, group, resource, verb, name string) bool {
	ok, _ := validation.Covers(rules, []rbacv1.PolicyRule{rule(group, []string{resource}, []string{verb}, nonEmpty(name)...)})
	return ok
}

func nonEmpty(name string) []string {
	if name == "" {
		return nil
	}
	return []string{name}
}

func TestAddonRulesFrom(t *testing.T) {
	type check struct {
		resource, verb, name string
		member, admin        bool // what the members' and the admins' roles hold
		access               bool // what workspace-access holds
	}
	for _, tc := range []struct {
		name    string
		exports []*unstructured.Unstructured
		checks  []check
		invalid int
	}{{
		name:    "an ordinary export gives members everything, as before",
		exports: []*unstructured.Unstructured{docsExport(map[string]string{install.ReadOnlyVerbsAnnotation: "documents/render"})},
		checks: []check{
			{resource: "documents", verb: "list", member: true, admin: true, access: true},
			{resource: "documents", verb: "update", member: true, admin: true},
			{resource: "documents/share", verb: "create", member: true, admin: true},
			{resource: "documents/render", verb: "create", member: true, admin: true, access: true},
			{resource: "search", verb: "get", member: true, admin: true, access: true},
			{resource: install.MCPResource, verb: "create", member: true, admin: true, access: true},
		},
	}, {
		name: "a narrowed export gives members its rules, mcp and ui, and admins everything",
		exports: []*unstructured.Unstructured{docsExport(narrowed(
			`[{"resources":["documents"],"verbs":["create"]},` +
				`{"resources":["documents"],"verbs":["get","update"],"resourceNames":["d1"]},` +
				`{"resources":["documents/render","documents/share"],"verbs":["create"],"resourceNames":["d1"]},` +
				`{"resources":["search"],"verbs":["get"]}]`))},
		checks: []check{
			{resource: "documents", verb: "create", member: true, admin: true},
			{resource: "documents", verb: "list", admin: true},
			{resource: "documents", verb: "get", admin: true},
			{resource: "documents", verb: "get", name: "d1", member: true, admin: true, access: true},
			{resource: "documents", verb: "update", name: "d1", member: true, admin: true},
			{resource: "documents", verb: "update", name: "d2", admin: true},
			{resource: "documents", verb: "delete", name: "d1", admin: true},
			{resource: "folders", verb: "get", admin: true},
			{resource: "documents/share", verb: "create", name: "d1", member: true, admin: true},
			{resource: "documents/share", verb: "create", name: "d2", admin: true},
			// Marked read-only and given to members on d1: access may call it there.
			{resource: "documents/render", verb: "create", name: "d1", member: true, admin: true, access: true},
			{resource: "search", verb: "get", member: true, admin: true, access: true},
			{resource: "search", verb: "list", admin: true},
			{resource: install.MCPResource, verb: "create", member: true, admin: true, access: true},
			{resource: install.UIResource, verb: "get", member: true, admin: true, access: true},
		},
	}, {
		name:    "an export narrowed to nothing leaves members mcp and ui",
		exports: []*unstructured.Unstructured{docsExport(narrowed(`[]`))},
		checks: []check{
			{resource: "documents", verb: "get", admin: true},
			{resource: install.MCPResource, verb: "create", member: true, admin: true, access: true},
			{resource: install.UIResource, verb: "get", member: true, admin: true, access: true},
		},
	}, {
		name:    "member rules that cannot be read fail closed",
		exports: []*unstructured.Unstructured{docsExport(narrowed(`[{"resources":["documents"],"verbs":["*"]}]`))},
		invalid: 1,
		checks: []check{
			{resource: "documents", verb: "get", admin: true},
			{resource: install.MCPResource, verb: "create", member: true, admin: true, access: true},
		},
	}, {
		name: "a member rule reaches only resources the export has",
		exports: []*unstructured.Unstructured{
			docsExport(narrowed(`[{"resources":["documents","gadgets"],"verbs":["get"]},{"resources":["widgets"],"verbs":["get"]}]`)),
			testExport("widgets", "widgets.example.dev", nil, []string{"widgets"}, nil),
		},
		checks: []check{
			{resource: "documents", verb: "get", member: true, admin: true, access: true},
			{resource: "gadgets", verb: "get"},
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			got := addonRulesFrom(tc.exports)
			if len(got.Invalid) != tc.invalid {
				t.Errorf("invalid: %v, want %d", got.Invalid, tc.invalid)
			}
			admin := append(slices.Clone(got.Member), got.AdminOnly...)
			for _, c := range tc.checks {
				if m := holds(got.Member, docsGroup, c.resource, c.verb, c.name); m != c.member {
					t.Errorf("member %s %s %q: %v, want %v", c.verb, c.resource, c.name, m, c.member)
				}
				if a := holds(admin, docsGroup, c.resource, c.verb, c.name); a != c.admin {
					t.Errorf("admin %s %s %q: %v, want %v", c.verb, c.resource, c.name, a, c.admin)
				}
				if a := holds(got.Access, docsGroup, c.resource, c.verb, c.name); a != c.access {
					t.Errorf("access %s %s %q: %v, want %v", c.verb, c.resource, c.name, a, c.access)
				}
			}
		})
	}
}

// The rules of another add-on bound beside a narrowed one stay as they were,
// and a member rule is in the narrowing add-on's own group only.
func TestNarrowingIsPerExport(t *testing.T) {
	widgets := testExport("widgets", "widgets.example.dev", nil, []string{"widgets"}, []string{install.MCPResource})
	got := addonRulesFrom([]*unstructured.Unstructured{docsExport(narrowed(`[]`)), widgets})
	if !holds(got.Member, "widgets.example.dev", "widgets", "delete", "") {
		t.Error("members lost the ordinary add-on's kinds")
	}
	for _, r := range got.Member {
		if r.APIGroups[0] == "widgets.example.dev" {
			continue
		}
		if r.APIGroups[0] != docsGroup || (r.Resources[0] != install.MCPResource && r.Resources[0] != install.UIResource) {
			t.Errorf("members hold %+v of the narrowed add-on", r)
		}
	}
	for _, r := range got.AdminOnly {
		if r.APIGroups[0] != docsGroup {
			t.Errorf("admins hold %+v apart from members, of an add-on that does not narrow", r)
		}
	}
}

// Members bind workspace-tools, workspace-access and app-builder to agents'
// ServiceAccounts, which kcp allows only when the member holds every rule of
// the role; and any member can mint a Token, which holds workspace-tools. So
// each of the three stays within tenant-admin, whatever is bound.
func TestToolsAccessAndAppBuilderStayWithinTenantAdmin(t *testing.T) {
	apps := func(annotations map[string]string) *unstructured.Unstructured {
		return testExport(appsGroup, appsGroup, annotations, []string{"studios", "projects"},
			[]string{"studios/create-project", "projects/files-content", "projects/delete", install.MCPResource, install.UIResource})
	}
	for name, exports := range map[string][]*unstructured.Unstructured{
		"nothing bound": nil,
		"ordinary":      {docsExport(map[string]string{install.ReadOnlyVerbsAnnotation: "documents/render"}), apps(nil)},
		"narrowed": {
			docsExport(narrowed(`[{"resources":["documents"],"verbs":["get","list"]},{"resources":["documents/render"],"verbs":["create"],"resourceNames":["d1"]}]`)),
			apps(map[string]string{install.MemberRulesAnnotation: `[{"resources":["studios"],"verbs":["get","create"]},{"resources":["projects/files-content"],"verbs":["get","update","delete","patch"],"resourceNames":["p1"]}]`}),
		},
		"narrowed to nothing": {docsExport(narrowed(`[]`)), apps(map[string]string{install.MemberRulesAnnotation: `[]`})},
		"unreadable":          {docsExport(narrowed(`{`)), apps(map[string]string{install.MemberRulesAnnotation: `nope`})},
	} {
		got := addonRulesFrom(exports)
		tenantAdmin := append(tenantAdminRules(), got.Member...)
		for role, rules := range map[string][]rbacv1.PolicyRule{
			"workspace-tools":  workspaceToolsRules(got.Member),
			"workspace-access": append(workspaceToolsRules(nil), got.Access...),
			"app-builder":      append(workspaceToolsRules(nil), got.AppBuilder...),
		} {
			if ok, missing := validation.Covers(tenantAdmin, rules); !ok {
				t.Errorf("%s: %s holds what tenant-admin does not: %+v", name, role, missing)
			}
		}
	}
	// A narrowed apps add-on gives app-builder only what members hold of it.
	got := addonRulesFrom([]*unstructured.Unstructured{apps(map[string]string{install.MemberRulesAnnotation: `[{"resources":["projects/files-content"],"verbs":["get"],"resourceNames":["p1"]}]`})})
	if holds(got.AppBuilder, appsGroup, "studios", "create", "") || holds(got.AppBuilder, appsGroup, "projects/files-content", "update", "p1") {
		t.Errorf("app-builder holds more than members: %+v", got.AppBuilder)
	}
	if !holds(got.AppBuilder, appsGroup, "projects/files-content", "get", "p1") || !holds(got.AppBuilder, appsGroup, install.MCPResource, "create", "") {
		t.Errorf("app-builder lost what members hold: %+v", got.AppBuilder)
	}
}

func clusterRole(t *testing.T, client interface {
	Get(context.Context, string, metav1.GetOptions, ...string) (*unstructured.Unstructured, error)
}, name string) *rbacv1.ClusterRole {
	t.Helper()
	obj, err := client.Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get ClusterRole %s: %v", name, err)
	}
	var role rbacv1.ClusterRole
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &role); err != nil {
		t.Fatal(err)
	}
	return &role
}

// The roles that follow the bound add-ons include the admins' one, which has
// no rules while nothing narrows and is kept anyway.
func TestSyncWorkspaceToolsRoleWritesTheAdminsAddonRole(t *testing.T) {
	ctx := context.Background()
	client := newCRBClient(t)
	roles := client.Resource(clusterRoleGVR)
	if err := syncWorkspaceToolsRole(ctx, client, addonRulesFrom([]*unstructured.Unstructured{docsExport(nil)})); err != nil {
		t.Fatal(err)
	}
	if role := clusterRole(t, roles, WorkspaceAdminAddonsRoleName); len(role.Rules) != 0 {
		t.Errorf("nothing narrows, yet the admins' role has %+v", role.Rules)
	}
	if role := clusterRole(t, roles, WorkspaceToolsRoleName); !holds(role.Rules, docsGroup, "documents", "update", "") {
		t.Errorf("the tools role lost an ordinary add-on: %+v", role.Rules)
	}

	addons := addonRulesFrom([]*unstructured.Unstructured{docsExport(narrowed(`[{"resources":["documents"],"verbs":["get"],"resourceNames":["d1"]}]`))})
	if err := syncWorkspaceToolsRole(ctx, client, addons); err != nil {
		t.Fatal(err)
	}
	if role := clusterRole(t, roles, WorkspaceAdminAddonsRoleName); !holds(role.Rules, docsGroup, "documents", "delete", "") {
		t.Errorf("the admins' role: %+v", role.Rules)
	}
	tools := clusterRole(t, roles, WorkspaceToolsRoleName)
	if holds(tools.Rules, docsGroup, "documents", "list", "") || !holds(tools.Rules, docsGroup, "documents", "get", "d1") {
		t.Errorf("the tools role: %+v", tools.Rules)
	}
	access := clusterRole(t, roles, "railgrid:workspace-access")
	if holds(access.Rules, docsGroup, "documents", "list", "") || holds(access.Rules, docsGroup, "documents", "get", "d2") {
		t.Errorf("the access role reads what members may not: %+v", access.Rules)
	}

	// The add-on is unbound: the admins' role loses its rules.
	if err := syncWorkspaceToolsRole(ctx, client, addonRulesFrom(nil)); err != nil {
		t.Fatal(err)
	}
	if role := clusterRole(t, roles, WorkspaceAdminAddonsRoleName); len(role.Rules) != 0 {
		t.Errorf("after unbinding, the admins' role has %+v", role.Rules)
	}
}

// The members' role is created with only its aggregationRule, and its rules,
// which kcp's aggregation fills, are never written by the hub; the marker is
// labelled into it, and the binding follows the members.
func TestSyncWorkspaceMembers(t *testing.T) {
	ctx := context.Background()
	client := newCRBClient(t)
	roles := client.Resource(clusterRoleGVR)
	if err := syncWorkspaceMembers(ctx, client, []string{"railgrid:bob", "railgrid:alice", "", "railgrid:bob"}); err != nil {
		t.Fatal(err)
	}
	created, err := roles.Get(ctx, install.WorkspaceMembersRoleName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := created.Object["rules"]; ok {
		t.Errorf("the members' role was created with rules: %v", created.Object)
	}
	members := clusterRole(t, roles, install.WorkspaceMembersRoleName)
	if members.AggregationRule == nil || len(members.AggregationRule.ClusterRoleSelectors) != 1 ||
		members.AggregationRule.ClusterRoleSelectors[0].MatchLabels[install.WorkspaceMembersAggregationLabel] != install.WorkspaceMembersAggregationValue {
		t.Errorf("aggregationRule: %+v", members.AggregationRule)
	}
	if members.Labels[install.WorkspaceMembersAggregationLabel] != "" {
		t.Error("the members' role selects itself")
	}
	marker := clusterRole(t, roles, install.WorkspaceMemberMarkerRoleName)
	if marker.Labels[install.WorkspaceMembersAggregationLabel] != install.WorkspaceMembersAggregationValue || marker.Labels[managedByLabel] != "hub" {
		t.Errorf("marker labels: %v", marker.Labels)
	}
	if !holds(marker.Rules, install.WorkspaceMemberGroup, install.WorkspaceMemberResource, install.WorkspaceMemberVerb, "") || len(marker.Rules) != 1 {
		t.Errorf("marker rules: %+v", marker.Rules)
	}
	if got := crbSubjects(t, client, install.WorkspaceMembersRoleName); !reflect.DeepEqual(got, []string{"railgrid:alice", "railgrid:bob"}) {
		t.Errorf("members binding: %v", got)
	}

	// kcp's aggregation fills the rules; the hub leaves them.
	aggregated := created.DeepCopy()
	aggregated.Object["rules"] = []any{map[string]any{"apiGroups": []any{install.WorkspaceMemberGroup}, "resources": []any{install.WorkspaceMemberResource}, "verbs": []any{"use"}}}
	if _, err := roles.Update(ctx, aggregated, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := syncWorkspaceMembers(ctx, client, []string{"railgrid:alice"}); err != nil {
		t.Fatal(err)
	}
	if got := clusterRole(t, roles, install.WorkspaceMembersRoleName); len(got.Rules) != 1 {
		t.Errorf("the hub rewrote the aggregated rules: %+v", got.Rules)
	}
	if got := crbSubjects(t, client, install.WorkspaceMembersRoleName); !reflect.DeepEqual(got, []string{"railgrid:alice"}) {
		t.Errorf("members binding after bob left: %v", got)
	}
}

// A workspace made before the members' role existed gets it on the next
// projection of the same members, and an existing role whose aggregation was
// changed is put back without its rules being touched.
func TestSyncWorkspaceMembersUpgradesAnExistingWorkspace(t *testing.T) {
	ctx := context.Background()
	client := newCRBClient(t)
	if err := syncWorkspaceAdmins(ctx, client, []string{"railgrid:alice"}); err != nil {
		t.Fatal(err)
	}
	tampered := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
		"metadata":        map[string]any{"name": install.WorkspaceMembersRoleName},
		"aggregationRule": map[string]any{"clusterRoleSelectors": []any{map[string]any{"matchLabels": map[string]any{"other": "true"}}}},
		"rules":           []any{map[string]any{"apiGroups": []any{"x"}, "resources": []any{"y"}, "verbs": []any{"get"}}},
	}}
	if _, err := client.Resource(clusterRoleGVR).Create(ctx, tampered, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// The same members as before: what the projection does on a hub's start.
	if err := syncWorkspaceAdmins(ctx, client, []string{"railgrid:alice"}); err != nil {
		t.Fatal(err)
	}
	if err := syncWorkspaceMembers(ctx, client, []string{"railgrid:alice"}); err != nil {
		t.Fatal(err)
	}
	role := clusterRole(t, client.Resource(clusterRoleGVR), install.WorkspaceMembersRoleName)
	if role.AggregationRule.ClusterRoleSelectors[0].MatchLabels[install.WorkspaceMembersAggregationLabel] != install.WorkspaceMembersAggregationValue || role.Labels[managedByLabel] != "hub" {
		t.Errorf("the aggregation was not put back: %+v %v", role.AggregationRule, role.Labels)
	}
	if len(role.Rules) != 1 || role.Rules[0].APIGroups[0] != "x" {
		t.Errorf("the rules were touched: %+v", role.Rules)
	}
	if got := crbSubjects(t, client, install.WorkspaceMembersRoleName); !reflect.DeepEqual(got, []string{"railgrid:alice"}) {
		t.Errorf("members binding: %v", got)
	}
	if got := crbSubjects(t, client, userAdminCRBName("railgrid:alice")); !reflect.DeepEqual(got, []string{"railgrid:alice"}) {
		t.Errorf("the member's tenant-admin binding: %v", got)
	}
	// The members' binding is no per-user binding: a projection that drops
	// everyone keeps it, binding nobody.
	if err := syncWorkspaceAdmins(ctx, client, nil); err != nil {
		t.Fatal(err)
	}
	if crbMissing(t, client, install.WorkspaceMembersRoleName) {
		t.Error("the per-user cleanup removed the members' binding")
	}
}

// Nothing a member, a Token or an agent holds says it is a member: only the
// members' aggregated role does.
func TestOnlyTheMarkerSaysMember(t *testing.T) {
	got := addonRulesFrom([]*unstructured.Unstructured{docsExport(nil)})
	for name, rules := range map[string][]rbacv1.PolicyRule{
		"tenant-admin":     append(tenantAdminRules(), got.Member...),
		"workspace-tools":  workspaceToolsRules(got.Member),
		"workspace-access": workspaceAccessRules(nil),
		"admin":            workspaceAdminOnlyRules(),
	} {
		if holds(rules, install.WorkspaceMemberGroup, install.WorkspaceMemberResource, install.WorkspaceMemberVerb, "") {
			t.Errorf("%s holds the marker", name)
		}
	}
	if !strings.HasPrefix(install.WorkspaceMembersRoleName, "railgrid:") {
		t.Error("the members' role is not the hub's")
	}
}
