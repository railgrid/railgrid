// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package main

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	agentsvw "github.com/railgrid/railgrid/pkg/addons/agents/virtual-workspaces/agents"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// A verb exists twice: as a "<resource>/<verb>" entry of the APIExport, which
// is what makes kcp forward it, and in the server's table, which is what
// answers it. One without the other is a verb kcp forwards to a 404, or a
// handler nothing reaches. Every entry also names the EndpointSlice `init`
// writes, and a schema ending in ".<verb>.<group>".
func TestExportedVerbsAreTheServedVerbs(t *testing.T) {
	export, err := apiExport()
	if err != nil {
		t.Fatal(err)
	}
	resources, _, err := unstructured.NestedSlice(export.Object, "spec", "resources")
	if err != nil {
		t.Fatal(err)
	}
	var exported, exportedResources []string
	for _, entry := range resources {
		resource := entry.(map[string]any)
		name, _ := resource["name"].(string)
		if _, virtual, _ := unstructured.NestedMap(resource, "storage", "virtual"); !virtual {
			continue
		}
		schemaName, _ := resource["schema"].(string)
		verb := name
		if i := strings.Index(name, "/"); i >= 0 {
			exported = append(exported, name)
			verb = name[i+1:]
		} else {
			exportedResources = append(exportedResources, name)
		}
		if !strings.HasSuffix(schemaName, "."+verb+"."+agentsv1alpha1.GroupName) {
			t.Errorf("%s names schema %s, want one of kind %s", name, schemaName, verb)
		}
		reference, _, _ := unstructured.NestedMap(resource, "storage", "virtual", "reference")
		want := map[string]any{"apiGroup": agentsv1alpha1.GroupName, "kind": agentsv1alpha1.EndpointSliceKind, "name": serverEndpointName}
		for key, value := range want {
			if reference[key] != value {
				t.Errorf("%s is forwarded through %v, want %v", name, reference, want)
				break
			}
		}
	}
	var served []string
	for resource, verbs := range agentsvw.Served() {
		for _, verb := range verbs {
			served = append(served, resource+"/"+verb)
		}
	}
	slices.Sort(exported)
	slices.Sort(served)
	if !slices.Equal(exported, served) {
		t.Errorf("the APIExport forwards %v\nthe server serves  %v", exported, served)
	}
	slices.Sort(exportedResources)
	if want := []string{agentsvw.ResourceAgentTemplates, agentsvw.ResourceMCP, virtualworkspace.UIResource}; !slices.Equal(exportedResources, want) {
		t.Errorf("the APIExport forwards the workspace resources %v, want %v", exportedResources, want)
	}
}

// Every stored kind is an entry with CRD storage.
func TestExportNamesEveryStoredKind(t *testing.T) {
	export, err := apiExport()
	if err != nil {
		t.Fatal(err)
	}
	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	var stored []string
	for _, entry := range resources {
		resource := entry.(map[string]any)
		if _, crd, _ := unstructured.NestedMap(resource, "storage", "crd"); crd {
			stored = append(stored, resource["name"].(string))
		}
	}
	slices.Sort(stored)
	if want := []string{"agents", "channels", "runs", "schedules", "triggers", "webhooks"}; !slices.Equal(stored, want) {
		t.Errorf("the APIExport stores %v, want %v", stored, want)
	}
}

// The claims are what sdk/workloadidentity documents, the assistant
// credentials read-only, and the required add-ons' kinds read-only with no
// identity (init writes it).
func TestClaims(t *testing.T) {
	export, err := apiExport()
	if err != nil {
		t.Fatal(err)
	}
	claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	byResource := map[string]map[string]any{}
	for _, entry := range claims {
		claim := entry.(map[string]any)
		group, _ := claim["group"].(string)
		byResource[group+"/"+claim["resource"].(string)] = claim
	}
	verbs := func(key string) []string {
		v, _, _ := unstructured.NestedStringSlice(byResource[key], "verbs")
		slices.Sort(v)
		return v
	}
	selector := func(key string) string {
		v, _, _ := unstructured.NestedString(byResource[key], "defaultSelector", "matchLabels", agentsv1alpha1.OwnerLabel)
		return v
	}
	if got := verbs("/serviceaccounts"); !slices.Equal(got, []string{"create", "get", "list", "update", "watch"}) || selector("/serviceaccounts") != agentsv1alpha1.Owner {
		t.Errorf("serviceaccounts claim: %v, selector %q", got, selector("/serviceaccounts"))
	}
	if got := verbs("/serviceaccounts/token"); !slices.Equal(got, []string{"create"}) {
		t.Errorf("serviceaccounts/token claim: %v", got)
	}
	// Written only by a channel's OAuth sign-in, into the Secret it names;
	// never deleted.
	if got := verbs("/secrets"); !slices.Equal(got, []string{"create", "get", "list", "update", "watch"}) || selector("/secrets") != agentsv1alpha1.SecretOwner {
		t.Errorf("secrets claim: %v, selector %q", got, selector("/secrets"))
	}
	for _, key := range []string{"ai.railgrid.ai/models", "ai.railgrid.ai/modelproviders", "ai.railgrid.ai/skills", "ai.railgrid.ai/toolconnections", "edges.railgrid.ai/linuxservers", "edges.railgrid.ai/macosservers"} {
		if got := verbs(key); !slices.Equal(got, []string{"get", "list", "watch"}) {
			t.Errorf("%s claim: %v, want read", key, got)
		}
		if _, has := byResource[key]["identityHash"]; has {
			t.Errorf("%s carries an identityHash; init writes it", key)
		}
	}
	// The role and binding of every Agent (sdk/workloadidentity Uses), and
	// no others; never deleted, kcp's garbage collector removes them.
	for _, key := range []string{"rbac.authorization.k8s.io/clusterroles", "rbac.authorization.k8s.io/clusterrolebindings"} {
		if got := verbs(key); !slices.Equal(got, []string{"create", "get", "list", "update", "watch"}) || selector(key) != agentsv1alpha1.Owner {
			t.Errorf("%s claim: %v, selector %q", key, got, selector(key))
		}
	}
	for _, forbidden := range []string{"rbac.authorization.k8s.io/roles", "rbac.authorization.k8s.io/rolebindings"} {
		if _, has := byResource[forbidden]; has {
			t.Errorf("the add-on claims %s: it writes one ClusterRole and binding per Agent and nothing else", forbidden)
		}
	}
}

// Everything resolve.Model reads to run a turn on a Model is in reach of the
// export's claims: the Model, its ModelProvider, and the provider's Secret,
// which is labelled railgrid.ai/owner: ai.
func TestClaimsReachWhatAModelResolvesTo(t *testing.T) {
	export, err := apiExport()
	if err != nil {
		t.Fatal(err)
	}
	if err := resolve.CheckClaims(export); err != nil {
		t.Error(err)
	}
}

// The shipped Addon is named what the server calls itself, requires ai and
// edges, and names the API the server serves its micro-frontend in.
func TestShippedAddon(t *testing.T) {
	shipped, err := addon()
	if err != nil {
		t.Fatal(err)
	}
	if shipped.Name != addonName {
		t.Errorf("assets/addon.yaml names the Addon %q, the server calls itself %q", shipped.Name, addonName)
	}
	if shipped.Spec.Export == nil || shipped.Spec.Export.Name != agentsv1alpha1.APIExportName {
		t.Errorf("the Addon names the export %+v, want %s", shipped.Spec.Export, agentsv1alpha1.APIExportName)
	}
	var requires []string
	for _, r := range shipped.Spec.Requires {
		requires = append(requires, r.Name)
	}
	if !slices.Equal(requires, []string{"ai", "edges"}) {
		t.Errorf("the Addon requires %v, want ai and edges", requires)
	}
	if ui := shipped.Spec.UI; ui == nil || ui.Group != agentsv1alpha1.GroupName || ui.Version != agentsv1alpha1.Version {
		t.Errorf("the Addon's pages are in %+v, the server serves them in %s/%s", ui, agentsv1alpha1.GroupName, agentsv1alpha1.Version)
	}
	if _, err := portalFiles().Open("main.js"); err != nil {
		t.Errorf("the binary carries no micro-frontend: %v", err)
	}
}
