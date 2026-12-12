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

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aivw "github.com/railgrid/railgrid/pkg/addons/ai/virtual-workspaces/ai"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// A verb exists twice: as a "<resource>/<verb>" entry of the APIExport, which
// is what makes kcp forward it, and in the server's table, which is what
// answers it. One without the other is a verb kcp forwards to a 404, or a
// handler nothing reaches. The workspace resources (mcp, ui) are the same
// with no slash. Every entry also has to name the EndpointSlice `init`
// writes, or kcp has nowhere to forward it.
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
		want := map[string]any{"apiGroup": aiv1alpha1.GroupName, "kind": aiv1alpha1.EndpointSliceKind, "name": serverEndpointName}
		for key, value := range want {
			if reference[key] != value {
				t.Errorf("%s is forwarded through %v, want %v", name, reference, want)
				break
			}
		}
	}
	var served []string
	for resource, verbs := range aivw.Served() {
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
	if want := []string{aivw.ResourceMCP, virtualworkspace.UIResource}; !slices.Equal(exportedResources, want) {
		t.Errorf("the APIExport forwards the workspace resources %v, want %v", exportedResources, want)
	}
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
	if want := []string{"modelproviders", "models", "skills", "toolconnections"}; !slices.Equal(stored, want) {
		t.Errorf("the APIExport stores %v, want %v", stored, want)
	}
}

// The export may read and write Secrets only when labelled for it: the
// add-on manages credentials for ToolConnections (including OAuth tokens) and
// reads ModelProvider keys under railgrid.ai/owner: ai.
func TestSecretsClaimIsScoped(t *testing.T) {
	export, err := apiExport()
	if err != nil {
		t.Fatal(err)
	}
	claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	found := false
	for _, entry := range claims {
		claim := entry.(map[string]any)
		if claim["resource"] != "secrets" {
			continue
		}
		found = true
		verbs, _, _ := unstructured.NestedStringSlice(claim, "verbs")
		if slices.Sort(verbs); !slices.Equal(verbs, []string{"create", "delete", "get", "list", "patch", "update", "watch"}) {
			t.Errorf("the secrets claim grants %v, want create, delete, get, list, patch, update, watch", verbs)
		}
		if label, _, _ := unstructured.NestedString(claim, "defaultSelector", "matchLabels", aiv1alpha1.OwnerLabel); label != aiv1alpha1.Owner {
			t.Errorf("the secrets claim selects %s=%q, want %q", aiv1alpha1.OwnerLabel, label, aiv1alpha1.Owner)
		}
	}
	if !found {
		t.Error("the APIExport does not claim secrets")
	}
}

// The shipped Addon is named what the server calls itself, and names the API
// the server serves its micro-frontend in.
func TestShippedAddon(t *testing.T) {
	shipped, err := addon()
	if err != nil {
		t.Fatal(err)
	}
	if shipped.Name != addonName {
		t.Errorf("assets/addon.yaml names the Addon %q, the server calls itself %q", shipped.Name, addonName)
	}
	if shipped.Spec.Export == nil || shipped.Spec.Export.Name != aiv1alpha1.APIExportName {
		t.Errorf("the Addon names the export %+v, want %s", shipped.Spec.Export, aiv1alpha1.APIExportName)
	}
	if ui := shipped.Spec.UI; ui == nil || ui.Group != aiv1alpha1.GroupName || ui.Version != aiv1alpha1.Version {
		t.Errorf("the Addon's pages are in %+v, the server serves them in %s/%s", ui, aiv1alpha1.GroupName, aiv1alpha1.Version)
	}
}
