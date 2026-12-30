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

package install

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// MemberRulesAnnotation on an add-on's APIExport says that the add-on narrows
// what an ordinary member of a workspace that binds it may do with its API,
// and to what: a JSON list of MemberRule. Without it, every member of the
// workspace holds every verb on every resource of the export. With it, the
// hub gives members only these rules (and the export's mcp and ui resources),
// gives the workspace's admins everything, and leaves the add-on to grant
// the rest per object. An annotation the hub cannot read gives members the
// mcp and ui resources alone.
const MemberRulesAnnotation = "extensions.railgrid.ai/member-rules"

// The subject "every member of this workspace". The hub keeps, in every team
// workspace, the ClusterRole WorkspaceMembersRoleName, bound to each member,
// to each organization admin and to each workspace Token. Its rules are
// aggregated by kcp from every ClusterRole of the workspace labelled
// WorkspaceMembersAggregationLabel=WorkspaceMembersAggregationValue: an
// add-on makes something available to all members by writing such a
// ClusterRole (through its permission claim on clusterroles), with no
// binding of its own. An agent is not a member: its identity is bound to the
// workspace tools role, never to this one, so it holds neither what is
// aggregated here nor the marker of membership below.
const (
	// WorkspaceMembersRoleName is the aggregated ClusterRole, and the
	// ClusterRoleBinding granting it to the workspace's members.
	WorkspaceMembersRoleName = "railgrid:workspace-members"
	// WorkspaceMembersAggregationLabel and WorkspaceMembersAggregationValue
	// are the label a ClusterRole carries to be aggregated into
	// WorkspaceMembersRoleName.
	WorkspaceMembersAggregationLabel = "rbac.railgrid.ai/aggregate-to-workspace-members"
	WorkspaceMembersAggregationValue = "true"
)

// The marker of membership. The hub keeps the ClusterRole
// WorkspaceMemberMarkerRoleName, aggregated into WorkspaceMembersRoleName,
// with the one rule WorkspaceMemberVerb on WorkspaceMemberResource in
// WorkspaceMemberGroup. Every member therefore holds it, and an add-on asks
// whether a caller is a member of the workspace with one SubjectAccessReview
// of that verb on that resource. Nothing serves the resource: it exists to
// be asked about.
const (
	WorkspaceMemberMarkerRoleName = "railgrid:workspace-member"
	WorkspaceMemberGroup          = "extensions.railgrid.ai"
	WorkspaceMemberResource       = "workspacemembers"
	WorkspaceMemberVerb           = "use"
)

// MemberRule is one rule of what an ordinary member of a workspace may do
// with an add-on's API (MemberRulesAnnotation). Its API group is the
// add-on's own.
type MemberRule struct {
	// Resources are resources of the add-on's export: the plural of a kind,
	// "<plural>/<verb>" for a verb the add-on serves, or the name of a
	// backend endpoint. The mcp and ui resources are given to members anyway
	// and need not be listed.
	Resources []string `json:"resources"`
	// Verbs are Kubernetes verbs, in lower case; a verb the add-on serves is
	// named after the HTTP method its caller uses (create for POST).
	Verbs []string `json:"verbs"`
	// ResourceNames narrows the rule to these objects. RBAC matches them
	// against the name in the request, and creating an object (or a POST to
	// an endpoint) has none, so with them create is only for
	// "<plural>/<verb>", whose request names the object the verb is on. list,
	// watch and deletecollection match only a request that selects one object
	// by metadata.name.
	ResourceNames []string `json:"resourceNames,omitempty"`
}

// memberVerbs are the verbs a MemberRule may name. Wildcards, and the verbs
// that act on RBAC itself (bind, escalate, impersonate), are not among them.
var memberVerbs = map[string]bool{
	"get": true, "list": true, "watch": true, "create": true, "update": true,
	"patch": true, "delete": true, "deletecollection": true, "use": true,
}

// ValidateMemberRule reports what is wrong with rule on its own: a rule needs
// resources and verbs, no "*" anywhere, only lower-case Kubernetes verbs, and
// no create by name except of a "<plural>/<verb>". Whether its resources are the export's is Generate's to check.
func ValidateMemberRule(rule MemberRule) error {
	if len(rule.Resources) == 0 {
		return fmt.Errorf("member rule names no resource")
	}
	if len(rule.Verbs) == 0 {
		return fmt.Errorf("member rule on %s names no verb", strings.Join(rule.Resources, ","))
	}
	for _, resource := range rule.Resources {
		if resource == "" || strings.Contains(resource, "*") {
			return fmt.Errorf("member rule resource %q: a resource of the add-on's export, without wildcards", resource)
		}
	}
	for _, verb := range rule.Verbs {
		if !memberVerbs[verb] {
			return fmt.Errorf("member rule on %s: verb %q is none of get, list, watch, create, update, patch, delete, deletecollection, use", strings.Join(rule.Resources, ","), verb)
		}
	}
	for _, name := range rule.ResourceNames {
		if name == "" || strings.Contains(name, "*") {
			return fmt.Errorf("member rule on %s: resource name %q", strings.Join(rule.Resources, ","), name)
		}
	}
	if len(rule.ResourceNames) > 0 && slices.Contains(rule.Verbs, "create") {
		for _, resource := range rule.Resources {
			if !strings.Contains(resource, "/") {
				return fmt.Errorf("member rule on %s: create with resource names grants nothing, since a create request names no object; put create in a rule without resourceNames", resource)
			}
		}
	}
	return nil
}

// RenderMemberRules is the value of MemberRulesAnnotation for rules: compact
// JSON, in the order given, "[]" for none.
func RenderMemberRules(rules []MemberRule) (string, error) {
	if rules == nil {
		rules = []MemberRule{}
	}
	raw, err := json.Marshal(rules)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// ParseMemberRules reads the value of MemberRulesAnnotation. Anything that is
// not a JSON list of valid rules (ValidateMemberRule), unknown fields
// included, is an error: the hub then gives members nothing of the add-on
// beyond its mcp and ui resources.
func ParseMemberRules(annotation string) ([]MemberRule, error) {
	decoder := json.NewDecoder(bytes.NewReader([]byte(annotation)))
	decoder.DisallowUnknownFields()
	var rules []MemberRule
	if err := decoder.Decode(&rules); err != nil {
		return nil, fmt.Errorf("%s: %w", MemberRulesAnnotation, err)
	}
	if decoder.More() {
		return nil, fmt.Errorf("%s: trailing data after the list", MemberRulesAnnotation)
	}
	if rules == nil {
		return nil, fmt.Errorf("%s: not a list", MemberRulesAnnotation)
	}
	for _, rule := range rules {
		if err := ValidateMemberRule(rule); err != nil {
			return nil, fmt.Errorf("%s: %w", MemberRulesAnnotation, err)
		}
	}
	return rules, nil
}

// validateMemberRules checks rules against the resources of group the export
// has (exported).
func validateMemberRules(rules []MemberRule, group string, exported map[string]bool) error {
	for _, rule := range rules {
		if err := ValidateMemberRule(rule); err != nil {
			return err
		}
		for _, resource := range rule.Resources {
			if !exported[resource] {
				return fmt.Errorf("member rule resource %s: the export has no resource of that name in %s (a kind's plural, a declared <plural>/<verb>, a backend endpoint, mcp or ui)", resource, group)
			}
		}
	}
	return nil
}
