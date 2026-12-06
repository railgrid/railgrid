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
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
)

// writes reports whether rules let their holder change the resource.
func writes(rules []rbacv1.PolicyRule, resource string) bool {
	for _, rule := range rules {
		if !slices.Contains(rule.Resources, resource) && !slices.Contains(rule.Resources, "*") {
			continue
		}
		for _, verb := range rule.Verbs {
			switch verb {
			case "create", "update", "patch", "*":
				return true
			}
		}
	}
	return false
}

// An endpoint slice names an address kcp dials. The authors of an
// organization's add-on are its members, so their role may neither write one
// nor define a kind to hold one; a core add-on's may do both.
func TestOnlyACoreAddonNamesAnEndpoint(t *testing.T) {
	author := append(tenantAdminRules(), addonAuthorRules()...)
	for _, resource := range []string{"endpointslices", "endpointslices/status", "customresourcedefinitions"} {
		if writes(author, resource) {
			t.Errorf("the authors of an organization's add-on may write %s", resource)
		}
		if !writes(coreAddonRules(), resource) {
			t.Errorf("a core add-on may not write %s", resource)
		}
	}
	// What publishing an API takes stays with the authors.
	for _, resource := range []string{"apiresourceschemas", "apiexports", "addons"} {
		if !writes(author, resource) {
			t.Errorf("the authors of an organization's add-on may not write %s", resource)
		}
	}
}

// A UsageRecord counts against the limits of the workspace it names, so only
// a core add-on's role may write one.
func TestOnlyACoreAddonReportsUsage(t *testing.T) {
	if writes(append(tenantAdminRules(), addonAuthorRules()...), "usagerecords") {
		t.Error("the authors of an organization's add-on may write usagerecords")
	}
	if !writes(coreAddonRules(), "usagerecords") {
		t.Error("a core add-on may not write usagerecords")
	}
}
