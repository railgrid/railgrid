// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package main

import (
	"io/fs"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/catalog"
	infravw "github.com/railgrid/railgrid/pkg/addons/infrastructure/virtual-workspaces/infrastructure"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// exportEntries is the APIExport's spec.resources.
func exportEntries(t *testing.T) []map[string]any {
	t.Helper()
	export, err := apiExport()
	if err != nil {
		t.Fatal(err)
	}
	if export.GetName() != infrav1alpha1.APIExportName {
		t.Fatalf("assets/kcp/apiexport.yaml is %q, the add-on publishes %q", export.GetName(), infrav1alpha1.APIExportName)
	}
	resources, _, err := unstructured.NestedSlice(export.Object, "spec", "resources")
	if err != nil {
		t.Fatal(err)
	}
	out := make([]map[string]any, 0, len(resources))
	for _, entry := range resources {
		out = append(out, entry.(map[string]any))
	}
	return out
}

// A verb exists twice: as an "instances/<verb>" entry of the APIExport, which
// is what makes kcp forward it, and in the server's table, which is what
// answers it. One without the other is a verb kcp forwards to a 404, or a
// handler nothing reaches. Every entry, and the mcp resource, also has to name
// the EndpointSlice `init` writes, or kcp has nowhere to forward it.
func TestExportedVerbsAreTheServedVerbs(t *testing.T) {
	var exported []string
	for _, entry := range exportEntries(t) {
		name, _ := entry["name"].(string)
		switch {
		case name == infravw.ResourceMCP || name == virtualworkspace.UIResource:
		case strings.Contains(name, "/"):
			exported = append(exported, name)
		default:
			continue
		}
		reference, _, _ := unstructured.NestedMap(entry, "storage", "virtual", "reference")
		want := map[string]any{"apiGroup": infrav1alpha1.GroupName, "kind": infrav1alpha1.EndpointSliceKind, "name": serverEndpointName}
		for key, value := range want {
			if reference[key] != value {
				t.Errorf("%s is forwarded through %v, want %v", name, reference, want)
				break
			}
		}
	}
	var served []string
	for resource, verbs := range infravw.Served() {
		for _, verb := range verbs {
			served = append(served, resource+"/"+verb)
		}
	}
	slices.Sort(exported)
	slices.Sort(served)
	if !slices.Equal(exported, served) {
		t.Errorf("the APIExport forwards %v\nthe server serves    %v", exported, served)
	}
}

// Instances are stored in the workspace that binds the add-on; the catalog
// is the add-on's own Templates, read through kcp's cache under the name
// init publishes them as. Nothing else is a kind of the export.
func TestExportServesInstancesAndTheCatalog(t *testing.T) {
	kinds := map[string]map[string]any{}
	for _, entry := range exportEntries(t) {
		name, _ := entry["name"].(string)
		if !strings.Contains(name, "/") && name != infravw.ResourceMCP && name != virtualworkspace.UIResource {
			kinds[name], _, _ = unstructured.NestedMap(entry, "storage")
		}
	}
	if len(kinds) != 2 {
		t.Fatalf("the APIExport serves the kinds %v, want instances and templates", kinds)
	}
	if _, ok := kinds["instances"]["crd"]; !ok {
		t.Errorf("instances are stored as %v, want a CRD", kinds["instances"])
	}
	reference, _, _ := unstructured.NestedMap(kinds["templates"], "virtual", "reference")
	want := map[string]any{"apiGroup": "cache.kcp.io", "kind": "ClusterCachedResourceEndpointSlice", "name": catalog.Name}
	for key, value := range want {
		if reference[key] != value {
			t.Fatalf("templates are served from %v, want %v", reference, want)
		}
	}
}

// The kinds init installs in the add-on's own workspace are the catalog's
// and the one that says where the server is.
func TestPrivateCRDs(t *testing.T) {
	crds, err := privateCRDs()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, crd := range crds {
		names = append(names, crd.GetName())
	}
	slices.Sort(names)
	if want := []string{"endpointslices.infrastructure.railgrid.ai", "templates.infrastructure.railgrid.ai"}; !slices.Equal(names, want) {
		t.Errorf("the private CRDs are %v, want %v", names, want)
	}
}

// The shipped Addon is the add-on's, names its export, and names the API the
// server serves its micro-frontend in.
func TestShippedAddon(t *testing.T) {
	shipped, err := addon()
	if err != nil {
		t.Fatal(err)
	}
	if shipped.Name != "infrastructure" {
		t.Errorf("assets/addon.yaml names the Addon %q, want infrastructure", shipped.Name)
	}
	if shipped.Spec.Export == nil || shipped.Spec.Export.Name != infrav1alpha1.APIExportName {
		t.Errorf("the Addon names the export %+v, want %s", shipped.Spec.Export, infrav1alpha1.APIExportName)
	}
	if ui := shipped.Spec.UI; ui == nil || ui.Group != infrav1alpha1.GroupName || ui.Version != infrav1alpha1.Version {
		t.Errorf("the Addon's pages are in %+v, the server serves them in %s/%s", ui, infrav1alpha1.GroupName, infrav1alpha1.Version)
	}
}

// Every Template the add-on seeds is a Template named after its file, so a
// re-run of init updates the one it created.
func TestSeededTemplates(t *testing.T) {
	files := templateFiles()
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("the add-on ships no Templates")
	}
	for _, entry := range entries {
		raw, err := fs.ReadFile(files, entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		template := &unstructured.Unstructured{}
		if err := utilyaml.Unmarshal(raw, &template.Object); err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if template.GetKind() != "Template" || template.GetAPIVersion() != infrav1alpha1.SchemeGroupVersion.String() {
			t.Errorf("%s is a %s, want a Template", entry.Name(), template.GroupVersionKind())
		}
		if want := strings.TrimSuffix(entry.Name(), ".yaml"); template.GetName() != want {
			t.Errorf("%s names the Template %q, want %q", entry.Name(), template.GetName(), want)
		}
	}
}
