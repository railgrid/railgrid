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

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/actions"
	codevw "github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/code"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// A verb exists twice: as a "<resource>/<verb>" entry of the APIExport, which
// is what makes kcp forward it, and in the actions' table, which is what
// answers it. One without the other is a verb kcp forwards to a 404, or a
// handler nothing reaches. The workspace resources (mcp, and ui for the
// micro-frontend) are the same with no slash. Every entry also has to name the EndpointSlice `init` writes, or kcp
// has nowhere to forward it.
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
		if strings.Contains(name, "/") {
			exported = append(exported, name)
		} else {
			exportedResources = append(exportedResources, name)
		}
		reference, _, _ := unstructured.NestedMap(resource, "storage", "virtual", "reference")
		want := map[string]any{"apiGroup": codev1alpha1.GroupName, "kind": codev1alpha1.EndpointSliceKind, "name": serverEndpointName}
		for key, value := range want {
			if reference[key] != value {
				t.Errorf("%s is forwarded through %v, want %v", name, reference, want)
				break
			}
		}
	}
	var served []string
	for resource, verbs := range actions.Served() {
		for _, verb := range verbs {
			served = append(served, resource+"/"+verb)
		}
	}
	slices.Sort(exported)
	slices.Sort(served)
	if !slices.Equal(exported, served) {
		t.Errorf("the APIExport forwards %v\nthe actions serve   %v", exported, served)
	}
	slices.Sort(exportedResources)
	if want := []string{codevw.ResourceMCP, virtualworkspace.UIResource}; !slices.Equal(exportedResources, want) {
		t.Errorf("the APIExport forwards the workspace resources %v, want %v", exportedResources, want)
	}
}

// Every verb's request kind has to be a schema the export names, and every
// stored kind of the scheme an entry with CRD storage: a kind the scheme knows
// and the export does not is one tenants cannot create.
func TestExportNamesEveryStoredKind(t *testing.T) {
	export, err := apiExport()
	if err != nil {
		t.Fatal(err)
	}
	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	stored := map[string]bool{}
	for _, entry := range resources {
		resource := entry.(map[string]any)
		if _, crd, _ := unstructured.NestedMap(resource, "storage", "crd"); crd {
			stored[resource["name"].(string)] = true
		}
	}
	for _, want := range []string{"connections", "repositories", "repositorycommits", "repositorycheckouts", "repositorybuildstatuses", "deploykeys", "collaborators", "packages", "pullrequests"} {
		if !stored[want] {
			t.Errorf("the APIExport does not store %s", want)
		}
	}
	if len(stored) != 9 {
		t.Errorf("the APIExport stores %d kinds, want 9: %v", len(stored), stored)
	}
}

// The shipped Addon is named what the server builds the sign-in's callback
// from, and names the API the server serves its micro-frontend in.
func TestShippedAddon(t *testing.T) {
	shipped, err := addon()
	if err != nil {
		t.Fatal(err)
	}
	if shipped.Name != addonName {
		t.Errorf("assets/addon.yaml names the Addon %q, the server calls itself %q", shipped.Name, addonName)
	}
	if ui := shipped.Spec.UI; ui == nil || ui.Group != codev1alpha1.GroupName || ui.Version != codev1alpha1.Version {
		t.Errorf("the Addon's pages are in %+v, the server serves them in %s/%s", ui, codev1alpha1.GroupName, codev1alpha1.Version)
	}
}
