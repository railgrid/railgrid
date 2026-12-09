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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsvw "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// A verb exists twice: as a "<resource>/<verb>" entry of the APIExport, which
// is what makes kcp forward it, and in the server's table, which is what
// answers it. One without the other is a verb kcp forwards to a 404, or a
// handler nothing reaches. Every entry also has to name the EndpointSlice
// `init` writes, or kcp has nowhere to forward it.
func TestExportedVerbsAreTheServedVerbs(t *testing.T) {
	export, err := apiExport()
	if err != nil {
		t.Fatal(err)
	}
	resources, _, err := unstructured.NestedSlice(export.Object, "spec", "resources")
	if err != nil {
		t.Fatal(err)
	}
	exported := []string{}
	exportedResources := []string{}
	for _, entry := range resources {
		resource := entry.(map[string]any)
		name, _ := resource["name"].(string)
		if _, virtual, _ := unstructured.NestedMap(resource, "storage", "virtual"); !virtual {
			continue
		}
		reference, _, _ := unstructured.NestedMap(resource, "storage", "virtual", "reference")
		if !strings.Contains(name, "/") {
			exportedResources = append(exportedResources, name)
		} else {
			exported = append(exported, name)
		}
		want := map[string]any{"apiGroup": appsv1alpha1.GroupName, "kind": appsv1alpha1.EndpointSliceKind, "name": serverEndpointName}
		for key, value := range want {
			if reference[key] != value {
				t.Errorf("%s is forwarded through %v, want %v", name, reference, want)
				break
			}
		}
	}
	slices.Sort(exportedResources)
	if want := []string{appsvw.ResourceMCP, virtualworkspace.UIResource}; !slices.Equal(exportedResources, want) {
		t.Errorf("the APIExport forwards the workspace resources %v, want %v", exportedResources, want)
	}
	served := []string{}
	for resource, verbs := range appsvw.Served() {
		for _, verb := range verbs {
			served = append(served, resource+"/"+verb)
		}
	}
	slices.Sort(exported)
	slices.Sort(served)
	if !slices.Equal(exported, served) {
		t.Errorf("the APIExport forwards %v\nthe server serves  %v", exported, served)
	}
	// The assistant's Session verbs are exported and served, and nothing
	// else is on sessions.
	if !slices.Equal(appsvw.Served()[appsvw.SessionsResource], sortedCopy(appsvw.AssistantVerbs)) {
		t.Errorf("sessions serve %v, the assistant's are %v", appsvw.Served()[appsvw.SessionsResource], appsvw.AssistantVerbs)
	}
}

func sortedCopy(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

// Every stored kind is an entry with CRD storage: a kind the scheme knows and
// the export does not is one tenants cannot create.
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
	if want := []string{"projects", "sessions", "studios"}; !slices.Equal(stored, want) {
		t.Errorf("the APIExport stores %v, want %v", stored, want)
	}
}

// The export claims the core objects it writes only within its own label
// (its Secrets also within the ai add-on's, whose keys a turn's Model
// resolves to), RBAC only for the one role and binding of each Project, and
// the kinds of the add-ons it requires with no identity: init writes that in.
func TestClaims(t *testing.T) {
	export, err := apiExport()
	if err != nil {
		t.Fatal(err)
	}
	shipped, err := addon()
	if err != nil {
		t.Fatal(err)
	}
	required := map[string]bool{}
	for _, r := range shipped.Spec.Requires {
		required[r.Name+".railgrid.ai"] = true
	}
	claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	scoped := map[string]bool{}
	for _, entry := range claims {
		claim := entry.(map[string]any)
		group, _ := claim["group"].(string)
		resource, _ := claim["resource"].(string)
		verbs, _, _ := unstructured.NestedStringSlice(claim, "verbs")
		slices.Sort(verbs)
		label, _, _ := unstructured.NestedString(claim, "defaultSelector", "matchLabels", appsv1alpha1.OwnerLabel)
		switch resource {
		case "roles", "rolebindings":
			t.Errorf("the APIExport claims %s: the add-on writes one ClusterRole and binding per Project and nothing else", resource)
		case "clusterroles", "clusterrolebindings":
			if label != appsv1alpha1.Owner || !slices.Equal(verbs, []string{"create", "get", "list", "update", "watch"}) {
				t.Errorf("the %s claim: %v selecting %s=%q, want its own label and no delete", resource, verbs, appsv1alpha1.OwnerLabel, label)
			}
			scoped[resource] = true
		case "serviceaccounts":
			if group != "" {
				continue
			}
			if label != appsv1alpha1.Owner {
				t.Errorf("the %s claim selects %s=%q, want %q", resource, appsv1alpha1.OwnerLabel, label, appsv1alpha1.Owner)
			}
			scoped[resource] = true
		case "secrets":
			raw, _, _ := unstructured.NestedMap(claim, "defaultSelector")
			var selector metav1.LabelSelector
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &selector); err != nil {
				t.Fatal(err)
			}
			s, err := metav1.LabelSelectorAsSelector(&selector)
			if err != nil {
				t.Fatal(err)
			}
			for owner, want := range map[string]bool{appsv1alpha1.Owner: true, "ai": true, "agents": false, "edges": false, "": false} {
				if got := s.Matches(labels.Set{appsv1alpha1.OwnerLabel: owner}); got != want {
					t.Errorf("the secrets claim (%s) reaches a Secret of %q: %v, want %v", s, owner, got, want)
				}
			}
			if s.Matches(labels.Set{}) {
				t.Errorf("the secrets claim (%s) reaches an unlabelled Secret", s)
			}
			scoped[resource] = true
		}
		if _, ok := claim["identityHash"]; ok {
			t.Errorf("the claim on %s/%s carries an identityHash: init writes it from the binding of the required add-on", group, resource)
		}
		// The hub's own kinds are served by the hub's exports, which every
		// add-on workspace binds: AddonRequests, read only, are the one the
		// add-on claims (the production add-on a promotion asked for).
		if group == "extensions.railgrid.ai" {
			if resource != "addonrequests" || !slices.Equal(verbs, []string{"get", "list", "watch"}) {
				t.Errorf("the hub claim %s/%s: %v, want addonrequests read only", group, resource, verbs)
			}
			continue
		}
		if strings.HasSuffix(group, ".railgrid.ai") && !required[group] {
			t.Errorf("the APIExport claims %s/%s of an add-on it does not require", group, resource)
		}
	}
	for _, want := range []string{"secrets", "serviceaccounts", "clusterroles", "clusterrolebindings"} {
		if !scoped[want] {
			t.Errorf("the APIExport does not claim %s within a selector (claimed: %v)", want, scoped)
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

// The shipped Addon is named what the server calls itself, names the export
// the server serves, and requires the add-ons a Project runs on.
func TestShippedAddon(t *testing.T) {
	shipped, err := addon()
	if err != nil {
		t.Fatal(err)
	}
	if shipped.Name != addonName {
		t.Errorf("assets/addon.yaml names the Addon %q, the server calls itself %q", shipped.Name, addonName)
	}
	if shipped.Spec.Export == nil || shipped.Spec.Export.Name != appsv1alpha1.APIExportName {
		t.Errorf("the Addon names the export %+v, want %s", shipped.Spec.Export, appsv1alpha1.APIExportName)
	}
	var requires []string
	for _, r := range shipped.Spec.Requires {
		requires = append(requires, r.Name)
	}
	slices.Sort(requires)
	if want := []string{"ai", "code", "infrastructure"}; !slices.Equal(requires, want) {
		t.Errorf("the Addon requires %v, want %v", requires, want)
	}
	if ui := shipped.Spec.UI; ui == nil || ui.Group != appsv1alpha1.GroupName || ui.Version != appsv1alpha1.Version {
		t.Errorf("the Addon's pages are in %+v, the server serves them in %s/%s", ui, appsv1alpha1.GroupName, appsv1alpha1.Version)
	}
}
