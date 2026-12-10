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
	"reflect"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
)

// The access role reads the bound add-ons' kinds and calls their mcp
// endpoints, and nothing else of them: no write on a kind, no verb.
func TestWorkspaceAccessRulesReadAndCallOnly(t *testing.T) {
	all := []string{"get", "list", "watch", "create", "update", "patch", "delete", "deletecollection", "use"}
	bound := []rbacv1.PolicyRule{
		{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"tables"}, Verbs: all},
		{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"tables/import"}, Verbs: []string{"*"}},
		{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"mcp"}, Verbs: all},
		{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"ui"}, Verbs: all},
	}
	got := workspaceAccessRules(bound)
	want := append(workspaceToolsRules(nil),
		rbacv1.PolicyRule{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"tables"}, Verbs: []string{"get", "list", "watch"}},
		rbacv1.PolicyRule{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"mcp"}, Verbs: []string{"create", "get"}},
		rbacv1.PolicyRule{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"ui"}, Verbs: []string{"get"}},
	)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("workspaceAccessRules:\n got %+v\nwant %+v", got, want)
	}
	for _, rule := range got {
		for _, verb := range rule.Verbs {
			if len(rule.APIGroups) > 0 && rule.APIGroups[0] == "data-warehouse.railgrid.ai" && rule.Resources[0] != "mcp" && verb != "get" && verb != "list" && verb != "watch" {
				t.Errorf("the access role lets a client %s %s", verb, rule.Resources[0])
			}
		}
	}
}
