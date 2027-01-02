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
	"slices"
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

func TestAppBuilderRulesScopedToDevAppsOnly(t *testing.T) {
	all := []string{"*"}
	bound := []rbacv1.PolicyRule{
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"mcp"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"studios"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"studios/create-project"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"studios/create-project-stream"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"studios/create-readiness"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"studios/development-template-list"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"studios/import-repository-list"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"studios/plan"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/view"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/checkpoint-list"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/file-list"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/files-content"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/files-raw"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/files-upload"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/set-template"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/scaffold"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/hydrate-workspace"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/restore-workspace"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/sync-development"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/restart-development"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/development-exec"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/development-logs"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/development-status"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/preview"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/authorize-development-preview"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/thumbnail"}, Verbs: all},
		// Duplicate entry when both agents and legacy apps are bound:
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"studios"}, Verbs: all},
		// Must stay excluded:
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/request-development-addon"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/promote"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/publishing"}, Verbs: all},
		{APIGroups: []string{"apps.ai.railgrid.ai"}, Resources: []string{"projects/integrations"}, Verbs: all},
		{APIGroups: []string{"data-warehouse.railgrid.ai"}, Resources: []string{"tables"}, Verbs: all},
		{APIGroups: []string{"extensions.railgrid.ai"}, Resources: []string{"addonrequests"}, Verbs: all},
	}

	got := appBuilderRules(bound)
	gotApps := map[string][]string{}
	gotCounts := map[string]int{}
	for _, rule := range got {
		if len(rule.APIGroups) == 0 {
			continue
		}
		group := rule.APIGroups[0]
		if group == "apis.kcp.io" || group == "core.kcp.io" {
			continue
		}
		if group != "apps.ai.railgrid.ai" {
			t.Fatalf("appBuilderRules leaked unexpected group %q: %+v", group, rule)
		}
		if len(rule.Resources) == 1 {
			gotApps[rule.Resources[0]] = rule.Verbs
			gotCounts[rule.Resources[0]]++
		}
	}

	if !slices.Equal(gotApps["studios"], []string{"get", "list", "watch", "create"}) {
		t.Errorf("studios verbs = %v, want [get list watch create]", gotApps["studios"])
	}
	if !slices.Equal(gotApps["projects"], []string{"get", "list", "watch"}) {
		t.Errorf("projects verbs = %v, want [get list watch]", gotApps["projects"])
	}
	if !slices.Equal(gotApps["projects/preview"], []string{"get"}) {
		t.Errorf("projects/preview verbs = %v, want [get]", gotApps["projects/preview"])
	}
	if !slices.Equal(gotApps["studios/create-project"], []string{"create"}) {
		t.Errorf("studios/create-project verbs = %v, want [create]", gotApps["studios/create-project"])
	}
	if !slices.Equal(gotApps["studios/import-repository-list"], []string{"get"}) {
		t.Errorf("studios/import-repository-list verbs = %v, want [get]", gotApps["studios/import-repository-list"])
	}
	if !slices.Equal(gotApps["projects/files-content"], []string{"get", "update", "delete"}) {
		t.Errorf("projects/files-content verbs = %v, want [get update delete]", gotApps["projects/files-content"])
	}
	if !slices.Equal(gotApps["projects/development-exec"], []string{"create"}) {
		t.Errorf("projects/development-exec verbs = %v, want [create]", gotApps["projects/development-exec"])
	}
	if !slices.Equal(gotApps["projects/set-template"], []string{"create"}) {
		t.Errorf("projects/set-template verbs = %v, want [create]", gotApps["projects/set-template"])
	}
	for res, count := range gotCounts {
		if count != 1 {
			t.Errorf("appBuilderRules emitted %d rules for %s, want 1", count, res)
		}
	}
	for _, excluded := range []string{"projects/request-development-addon", "projects/promote", "projects/publishing", "projects/integrations"} {
		if _, ok := gotApps[excluded]; ok {
			t.Errorf("appBuilderRules must exclude %s", excluded)
		}
	}
	if len(gotApps) != len(appBuilderAllowedVerbs) {
		t.Errorf("got %d apps resources, want %d", len(gotApps), len(appBuilderAllowedVerbs))
	}
}
