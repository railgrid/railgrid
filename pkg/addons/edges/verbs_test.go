// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package main

import (
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/railgrid/railgrid/pkg/addons/edges/agents"
	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	"github.com/railgrid/railgrid/pkg/addons/edges/utils/clustertest"
	edgesvw "github.com/railgrid/railgrid/pkg/addons/edges/virtual-workspaces/edges"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// A verb exists twice: as a "<resource>/<verb>" entry of the APIExport, which
// is what makes kcp forward it, and in the server's table, which is what
// answers it. One without the other is a verb kcp forwards to a 404, or a
// handler nothing reaches. A workspace resource (mcp) is the same with no
// slash. Every entry also has to name the EndpointSlice `init` writes, or kcp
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
		want := map[string]any{"apiGroup": edgesv1alpha1.GroupName, "kind": edgesv1alpha1.EndpointSliceKind, "name": serverEndpointName}
		for key, value := range want {
			if reference[key] != value {
				t.Errorf("%s is forwarded through %v, want %v", name, reference, want)
				break
			}
		}
	}
	var served []string
	for resource, verbs := range edgesvw.Verbs() {
		for _, verb := range verbs {
			served = append(served, resource+"/"+verb)
		}
	}
	sort.Strings(exported)
	sort.Strings(served)
	if strings.Join(exported, " ") != strings.Join(served, " ") {
		t.Fatalf("the APIExport declares\n  %v\nthe server answers\n  %v", exported, served)
	}
	// The same for the workspace resources: an export entry with virtual
	// storage and no slash. The micro-frontend (ui) is one too.
	servedResources := append(edgesvw.Resources(), virtualworkspace.UIResource)
	sort.Strings(exportedResources)
	sort.Strings(servedResources)
	if got, want := strings.Join(exportedResources, " "), strings.Join(servedResources, " "); got != want {
		t.Fatalf("the APIExport declares the workspace resources\n  %v\nthe server answers\n  %v", exportedResources, servedResources)
	}
}

// The kind the export's verbs are forwarded through is the one `init`
// installs.
func TestEndpointSliceCRDIsTheKindTheExportNames(t *testing.T) {
	crd, err := endpointSliceCRD()
	if err != nil {
		t.Fatal(err)
	}
	group, _, _ := unstructured.NestedString(crd.Object, "spec", "group")
	kind, _, _ := unstructured.NestedString(crd.Object, "spec", "names", "kind")
	plural, _, _ := unstructured.NestedString(crd.Object, "spec", "names", "plural")
	if group != edgesv1alpha1.GroupName || kind != edgesv1alpha1.EndpointSliceKind || plural != edgesv1alpha1.EndpointSliceResource {
		t.Fatalf("the CRD defines %s %s (%s)", group, kind, plural)
	}
}

// The whole HTTP surface: health, what kcp forwards (the verbs, the agent
// tunnel, the micro-frontend's files), and nothing else, on a server of its
// own and hosted at /services/edges alike.
func TestRoutes(t *testing.T) {
	for _, prefix := range []string{"", "/services/edges"} {
		t.Run("prefix="+prefix, func(t *testing.T) { testRoutes(t, prefix) })
	}
}

func testRoutes(t *testing.T, prefix string) {
	conns, bound := tunnel.NewConnManager(), clustertest.New("11tcw27t4rdtnacy", clustertest.Reviews{})
	verbs := edgesvw.New(edgesvw.Options{
		Conns: conns, Clusters: bound,
		Agents:     agents.New(agents.Options{Conns: conns, Clusters: bound}).Handler(),
		UI:         fstest.MapFS{"main.js": {Data: []byte("bundle")}},
		PathPrefix: prefix,
	})
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name:              "edges",
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{verbs.VirtualWorkspace(nil)},
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()

	api := prefix + "/clusters/11tcw27t4rdtnacy/apis/" + edgesv1alpha1.GroupName + "/" + edgesv1alpha1.Version
	// Health is the API server's own, and readiness includes each virtual
	// workspace's. (Its post-start hooks run only once the server runs.)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz?verbose", nil))
	for _, check := range []string{"[+]ping ok", "[+]edges ok"} {
		if !strings.Contains(rec.Body.String(), check) {
			t.Errorf("/readyz does not report %q:\n%s", check, rec.Body.String())
		}
	}

	routes := map[string]int{
		// What kcp forwards, with nothing saying who asked: each reached
		// the gate. The agent's tunnel and the micro-frontend are resources
		// like the verbs.
		api + "/linuxservers/edge-1/ssh":      http.StatusUnauthorized,
		api + "/linuxservers/edge-1/proxy":    http.StatusUnauthorized,
		api + "/macosservers/mac-1/ssh":          http.StatusUnauthorized,
		api + "/macosservers/mac-1/harness/x":    http.StatusUnauthorized,
		api + "/macosservers/mac-1/proxy":        http.StatusUnauthorized,
		api + "/windowsservers/win-1/ssh":        http.StatusUnauthorized,
		api + "/windowsservers/win-1/harness/x":  http.StatusUnauthorized,
		api + "/windowsservers/win-1/proxy":      http.StatusUnauthorized,
		api + "/ui/main.js":                      http.StatusUnauthorized,
		// Nothing is served outside what kcp forwards.
		"/agent/clusters/11tcw27t4rdtnacy/linuxservers/edge-1/proxy": http.StatusForbidden,
		"/ui/main.js": http.StatusForbidden,
		"/":           http.StatusForbidden,
		"/mcp":        http.StatusForbidden,
		"/api/edges":  http.StatusForbidden,
		"/clusters":   http.StatusForbidden,
		"/agentproxy": http.StatusForbidden,
	}
	if prefix != "" {
		// Hosted, the add-on is only at its prefix.
		routes["/clusters/11tcw27t4rdtnacy/apis/"+edgesv1alpha1.GroupName+"/"+edgesv1alpha1.Version+"/linuxservers/edge-1/ssh"] = http.StatusForbidden
	}
	for path, want := range routes {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("GET %s = %d, want %d (%s)", path, rec.Code, want, strings.TrimSpace(rec.Body.String()))
		}
	}
}

// The Addon the add-on ships is what a catalog shows, what binding brings and
// where the console finds the pages: it has to name the export `init`
// installs and the API the server serves its micro-frontend in.
func TestShippedAddon(t *testing.T) {
	shipped, err := addon()
	if err != nil {
		t.Fatal(err)
	}
	if shipped.Spec.DisplayName == "" || shipped.Spec.Description == "" {
		t.Errorf("the Addon is presented as %q, %q", shipped.Spec.DisplayName, shipped.Spec.Description)
	}
	if !strings.HasPrefix(shipped.Spec.Logo, "data:image/svg+xml;base64,") {
		t.Errorf("the Addon's logo is not an inline SVG")
	}
	if shipped.Spec.Export == nil || shipped.Spec.Export.Name != edgesv1alpha1.APIExportName {
		t.Errorf("the Addon names export %+v, want %s", shipped.Spec.Export, edgesv1alpha1.APIExportName)
	}
	if ui := shipped.Spec.UI; ui == nil || ui.Group != edgesv1alpha1.GroupName || ui.Version != edgesv1alpha1.Version {
		t.Errorf("the Addon's pages are in %+v, the server serves them in %s/%s", ui, edgesv1alpha1.GroupName, edgesv1alpha1.Version)
	}
	// The name is the one the dev loop and the e2e suite start the hub with.
	if shipped.Name != "edges" {
		t.Errorf("assets/addon.yaml names the Addon %q", shipped.Name)
	}
}
