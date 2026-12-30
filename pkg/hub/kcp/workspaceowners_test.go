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
	"fmt"
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
)

func TestWorkspaceOwnersFollowTheAdmins(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		clusterRoleGVR: "ClusterRoleList", clusterRoleBindingGVR: "ClusterRoleBindingList",
	})
	subjects := func() []string {
		t.Helper()
		obj, err := client.Resource(clusterRoleBindingGVR).Get(ctx, WorkspaceAdminRoleName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var crb rbacv1.ClusterRoleBinding
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &crb); err != nil {
			t.Fatal(err)
		}
		if crb.RoleRef.Name != WorkspaceAdminRoleName {
			t.Fatalf("the binding names %s", crb.RoleRef.Name)
		}
		var out []string
		for _, s := range crb.Subjects {
			out = append(out, s.Kind+":"+s.Name)
		}
		return out
	}

	if err := syncWorkspaceOwners(ctx, client, []string{"railgrid:bob", "railgrid:alice", "railgrid:bob", ""}); err != nil {
		t.Fatal(err)
	}
	if got := subjects(); fmt.Sprint(got) != fmt.Sprint([]string{"User:railgrid:alice", "User:railgrid:bob"}) {
		t.Errorf("subjects: %v", got)
	}
	if got := crbSubjects(t, client, WorkspaceAdminAddonsRoleName); fmt.Sprint(got) != fmt.Sprint([]string{"railgrid:alice", "railgrid:bob"}) {
		t.Errorf("the admins' add-on binding: %v", got)
	}
	obj, err := client.Resource(clusterRoleGVR).Get(ctx, WorkspaceAdminRoleName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var role rbacv1.ClusterRole
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &role); err != nil {
		t.Fatal(err)
	}
	if len(role.Rules) == 0 || !slices.Contains(role.Rules[0].Resources, "addonrequests") || !slices.Contains(role.Rules[0].Verbs, "create") {
		t.Errorf("the role: %+v", role.Rules)
	}

	// An admin no more leaves the binding.
	if err := syncWorkspaceOwners(ctx, client, []string{"railgrid:alice"}); err != nil {
		t.Fatal(err)
	}
	if got := subjects(); fmt.Sprint(got) != fmt.Sprint([]string{"User:railgrid:alice"}) {
		t.Errorf("subjects after bob stopped administering: %v", got)
	}
	if got := crbSubjects(t, client, WorkspaceAdminAddonsRoleName); fmt.Sprint(got) != fmt.Sprint([]string{"railgrid:alice"}) {
		t.Errorf("the admins' add-on binding after bob stopped administering: %v", got)
	}
}

// Members hold the tenant-admin role and the Tokens the tools role; neither
// may ask for an add-on.
func TestOnlyTheAdminRoleGrantsAddonRequests(t *testing.T) {
	for name, rules := range map[string][]rbacv1.PolicyRule{
		"tenant-admin": tenantAdminRules(), "workspace-tools": workspaceToolsRules(nil), "workspace-access": workspaceAccessRules(nil), "app-builder": appBuilderRules(nil), "add-on authors": orgAddonRules(),
	} {
		for _, rule := range rules {
			if slices.Contains(rule.Resources, "addonrequests") || (slices.Contains(rule.APIGroups, "extensions.railgrid.ai") && slices.Contains(rule.Resources, "*")) {
				t.Errorf("%s grants AddonRequests: %+v", name, rule)
			}
		}
	}
}

func TestWorkspaceAccessRulesIncludeDeclaredReadOnlySubresourcesOnly(t *testing.T) {
	bound := []rbacv1.PolicyRule{
		{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"tables"}, Verbs: []string{"*"}},
		{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"tables/execute-sql"}, Verbs: []string{"*"}},
		{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"tables/mutate"}, Verbs: []string{"*"}},
		{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"mcp"}, Verbs: []string{"*"}},
	}
	readOnly := []rbacv1.PolicyRule{
		{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"tables/execute-sql"}, Verbs: []string{"create"}},
		{APIGroups: []string{"extensions.railgrid.ai"}, Resources: []string{"addonrequests/approve"}, Verbs: []string{"create"}},
	}
	rules := workspaceAccessRules(bound, readOnly)
	var hasExecuteSQL, hasMutate, hasAddonRequests bool
	for _, r := range rules {
		if slices.Contains(r.Resources, "tables/execute-sql") && slices.Equal(r.Verbs, []string{"create"}) {
			hasExecuteSQL = true
		}
		if slices.Contains(r.Resources, "tables/mutate") {
			hasMutate = true
		}
		if slices.Contains(r.Resources, "addonrequests/approve") {
			hasAddonRequests = true
		}
	}
	if !hasExecuteSQL || hasMutate || hasAddonRequests {
		t.Fatalf("unexpected subresource rules: executeSQL=%v mutate=%v addonrequests=%v rules=%+v", hasExecuteSQL, hasMutate, hasAddonRequests, rules)
	}
}
