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
	"fmt"
	"slices"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

// What the members of a team workspace may do with the add-ons it binds.
//
// An ordinary add-on export gives every member every verb on each of its
// resources (exportBlanketRules), and the workspace's Tokens and agents the
// same. An export annotated install.MemberRulesAnnotation narrows that: the
// add-on scopes access per object itself, so members hold only the rules it
// declares, plus its mcp and ui resources, and the blanket rules go to the
// workspace's admins alone, through WorkspaceAdminAddonsRoleName. Tokens
// and agents hold those declared rules too, and never more: any member can mint a Token and bind
// the tools role to an agent, so anything wider would be a way around the
// narrowing.
const (
	// WorkspaceAdminAddonsRoleName is the ClusterRole, and the
	// ClusterRoleBinding to the workspace's admins, with the blanket rules of
	// every bound add-on that narrows what members get. With none bound the
	// role has no rules; it and its binding stay.
	WorkspaceAdminAddonsRoleName = "railgrid:workspace-admin-addons"
	// WorkspaceMembersTokensBindingName binds install.WorkspaceMembersRoleName
	// to the workspace's Tokens, so a member's Token sees what members see.
	// It is apart from the members' own binding (install.WorkspaceMembersRoleName)
	// because the Tokens and the Memberships are reconciled by different
	// controllers, and two writers of one subject list would undo each other.
	WorkspaceMembersTokensBindingName = "railgrid:workspace-members-tokens"
)

// plainResourceVerbs are the verbs a member holds on a kind or endpoint of
// an ordinary add-on. "use" is what an agent's or a project's ServiceAccount
// needs on a Model or a ToolConnection. A member can already rewrite the
// object, so holding it gives them nothing; they hold it so that kcp lets
// them grant it to such a ServiceAccount.
var plainResourceVerbs = []string{"get", "list", "watch", "create", "update", "patch", "delete", "deletecollection", "use"}

// workspaceAddonRules is what the add-ons bound in a team workspace add to
// its roles.
type workspaceAddonRules struct {
	// Member is what every member holds (tenant-admin), and the Tokens and
	// agents (workspace-tools).
	Member []rbacv1.PolicyRule
	// AdminOnly is the blanket rules of the narrowed exports, which only the
	// workspace's admins hold (WorkspaceAdminAddonsRoleName).
	AdminOnly []rbacv1.PolicyRule
	// Access is the read-only part, for workspace-access: always within
	// Member.
	Access []rbacv1.PolicyRule
	// AppBuilder is the allowlisted part of the apps add-on, for
	// app-builder: always within Member.
	AppBuilder []rbacv1.PolicyRule
	// Invalid names each export whose member rules could not be read, and
	// why; its members get its mcp and ui resources alone.
	Invalid []error
}

// addonRulesFrom is workspaceAddonRules of the APIExports a team workspace
// binds, as they are now.
func addonRulesFrom(exports []*unstructured.Unstructured) workspaceAddonRules {
	var out workspaceAddonRules
	var ordinary, ordinaryReadOnly []rbacv1.PolicyRule
	for _, export := range exports {
		blanket, readOnly := exportBlanketRules(export)
		raw, narrowed := export.GetAnnotations()[install.MemberRulesAnnotation]
		if !narrowed {
			out.Member = append(out.Member, blanket...)
			ordinary = append(ordinary, blanket...)
			ordinaryReadOnly = append(ordinaryReadOnly, readOnly...)
			continue
		}
		out.AdminOnly = append(out.AdminOnly, blanket...)
		member, err := narrowedMemberRules(export, blanket, raw)
		if err != nil {
			out.Invalid = append(out.Invalid, fmt.Errorf("APIExport %s: %w", export.GetName(), err))
		}
		out.Member = append(out.Member, member...)
		out.Access = append(out.Access, narrowedAccessRules(member, readOnly)...)
		out.AppBuilder = append(out.AppBuilder, narrowedAppBuilderRules(member)...)
	}
	out.Access = append(accessRulesOf(ordinary, ordinaryReadOnly), out.Access...)
	out.AppBuilder = append(appBuilderRulesOf(ordinary), out.AppBuilder...)
	return out
}

// exportBlanketRules is every verb on every resource of export, and the
// create of each custom verb it marks read-only
// (install.ReadOnlyVerbsAnnotation).
func exportBlanketRules(export *unstructured.Unstructured) (rules, readOnlySubresources []rbacv1.PolicyRule) {
	readOnly := parseReadOnlyVerbs(export)
	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	for _, r := range resources {
		res, _ := r.(map[string]interface{})
		group, _ := res["group"].(string)
		name, _ := res["name"].(string)
		if name == "" {
			continue
		}
		verbs := slices.Clone(plainResourceVerbs)
		if strings.Contains(name, "/") {
			// A verb the add-on serves on the resource. kcp names the
			// permission after the HTTP method the caller used.
			verbs = []string{"*"}
			if readOnly[name] {
				readOnlySubresources = append(readOnlySubresources, rbacv1.PolicyRule{
					APIGroups: []string{group}, Resources: []string{name}, Verbs: []string{"create"},
				})
			}
		}
		rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{group}, Resources: []string{name}, Verbs: verbs})
	}
	return rules, readOnlySubresources
}

// narrowedMemberRules is what a member holds of an export annotated with the
// member rules raw: the export's mcp and ui resources, as its blanket rules
// have them, and each rule in the add-on's own group, on the resources of
// the export it names. Rules that cannot be read give the mcp and ui
// resources alone, and the error.
func narrowedMemberRules(export *unstructured.Unstructured, blanket []rbacv1.PolicyRule, raw string) ([]rbacv1.PolicyRule, error) {
	var out []rbacv1.PolicyRule
	for _, rule := range blanket {
		if rule.Resources[0] == install.MCPResource || rule.Resources[0] == install.UIResource {
			out = append(out, rule)
		}
	}
	rules, err := install.ParseMemberRules(raw)
	if err != nil {
		return out, err
	}
	group, ok := exportOwnGroup(export)
	if !ok {
		return out, fmt.Errorf("cannot tell the add-on's own API group among the export's resources")
	}
	exported := map[string]bool{}
	for _, rule := range blanket {
		if rule.APIGroups[0] == group {
			exported[rule.Resources[0]] = true
		}
	}
	for _, rule := range rules {
		var resources []string
		for _, resource := range rule.Resources {
			if exported[resource] && !slices.Contains(resources, resource) {
				resources = append(resources, resource)
			}
		}
		if len(resources) == 0 {
			continue
		}
		out = append(out, rbacv1.PolicyRule{
			APIGroups: []string{group}, Resources: resources,
			Verbs: slices.Clone(rule.Verbs), ResourceNames: slices.Clone(rule.ResourceNames),
		})
	}
	return out, nil
}

// exportOwnGroup is the add-on's own API group among the resources of its
// export: the group of what it serves itself (its verbs, endpoints, mcp and
// ui, all forwarded to it), else the group the export is named after, else
// the one group all its resources share.
func exportOwnGroup(export *unstructured.Unstructured) (string, bool) {
	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	groups := map[string]bool{}
	for _, r := range resources {
		res, _ := r.(map[string]interface{})
		group, _ := res["group"].(string)
		if storage, _ := res["storage"].(map[string]interface{}); storage != nil {
			if _, served := storage["virtual"]; served {
				return group, true
			}
		}
		groups[group] = true
	}
	if groups[export.GetName()] {
		return export.GetName(), true
	}
	if len(groups) != 1 {
		return "", false
	}
	only := ""
	for group := range groups {
		only = group
	}
	return only, true
}

var readVerbs = []string{"get", "list", "watch"}

// accessRulesOf is what workspace-access holds of the ordinary exports bound
// (bound, their blanket rules): reading every kind and endpoint, calling the
// mcp endpoints, reading the ui, and creating only the custom verbs the
// add-ons mark read-only (readOnlyVerbs).
func accessRulesOf(bound []rbacv1.PolicyRule, readOnlyVerbs ...[]rbacv1.PolicyRule) []rbacv1.PolicyRule {
	var rules []rbacv1.PolicyRule
	for _, rule := range bound {
		if len(rule.Resources) != 1 || strings.Contains(rule.Resources[0], "/") {
			continue
		}
		verbs := slices.Clone(readVerbs)
		switch rule.Resources[0] {
		case install.MCPResource:
			// An MCP call is a POST, which kcp names create; a client may
			// also GET the endpoint's event stream.
			verbs = []string{"create", "get"}
		case install.UIResource:
			verbs = []string{"get"}
		}
		rules = append(rules, rbacv1.PolicyRule{APIGroups: rule.APIGroups, Resources: rule.Resources, Verbs: verbs})
	}
	for _, group := range readOnlyVerbs {
		for _, rule := range group {
			if len(rule.Resources) != 1 || !strings.Contains(rule.Resources[0], "/") || strings.HasPrefix(rule.Resources[0], "addonrequests") {
				continue
			}
			rules = append(rules, rbacv1.PolicyRule{
				APIGroups: rule.APIGroups, Resources: rule.Resources, Verbs: []string{"create"},
			})
		}
	}
	return rules
}

// narrowedAccessRules is what workspace-access holds of a narrowed export:
// of what a member holds (member), the read verbs on kinds and endpoints,
// the mcp call and the ui read, and the create of a custom verb the add-on
// marks read-only (readOnly), each on the objects the member rule names.
// Every other custom verb is left out, whatever its method: only the add-on
// knows which ones change nothing, and it said so in readOnly.
func narrowedAccessRules(member, readOnly []rbacv1.PolicyRule) []rbacv1.PolicyRule {
	marked := map[string]bool{}
	for _, rule := range readOnly {
		marked[rule.APIGroups[0]+"/"+rule.Resources[0]] = true
	}
	var out []rbacv1.PolicyRule
	for _, rule := range member {
		for _, resource := range rule.Resources {
			var allowed []string
			switch {
			case resource == install.MCPResource:
				allowed = []string{"create", "get"}
			case resource == install.UIResource:
				allowed = []string{"get"}
			case strings.Contains(resource, "/"):
				if !marked[rule.APIGroups[0]+"/"+resource] {
					continue
				}
				allowed = []string{"create"}
			default:
				allowed = readVerbs
			}
			verbs := intersectVerbs(rule.Verbs, allowed)
			if len(verbs) == 0 {
				continue
			}
			out = append(out, rbacv1.PolicyRule{
				APIGroups: rule.APIGroups, Resources: []string{resource},
				Verbs: verbs, ResourceNames: slices.Clone(rule.ResourceNames),
			})
		}
	}
	return out
}

// narrowedAppBuilderRules is what app-builder holds of a narrowed export:
// its allowlist (appBuilderAllowedVerbs), within what a member holds.
func narrowedAppBuilderRules(member []rbacv1.PolicyRule) []rbacv1.PolicyRule {
	var out []rbacv1.PolicyRule
	for _, rule := range member {
		if len(rule.APIGroups) != 1 || rule.APIGroups[0] != appsGroup {
			continue
		}
		for _, resource := range rule.Resources {
			verbs := intersectVerbs(rule.Verbs, appBuilderAllowedVerbs[resource])
			if len(verbs) == 0 {
				continue
			}
			out = append(out, rbacv1.PolicyRule{
				APIGroups: []string{appsGroup}, Resources: []string{resource},
				Verbs: verbs, ResourceNames: slices.Clone(rule.ResourceNames),
			})
		}
	}
	return out
}

// intersectVerbs is the verbs of allowed that held covers, in allowed's
// order.
func intersectVerbs(held, allowed []string) []string {
	var out []string
	for _, verb := range allowed {
		if slices.Contains(held, verb) || slices.Contains(held, "*") {
			out = append(out, verb)
		}
	}
	return out
}
