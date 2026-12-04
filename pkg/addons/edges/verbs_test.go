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

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/railgrid/railgrid/pkg/addons/edges/agents"
	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	"github.com/railgrid/railgrid/pkg/addons/edges/utils/clustertest"
	edgesvw "github.com/railgrid/railgrid/pkg/addons/edges/virtual-workspaces/edges"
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
	var exported []string
	for _, entry := range resources {
		resource := entry.(map[string]any)
		name, _ := resource["name"].(string)
		if !strings.Contains(name, "/") {
			continue
		}
		exported = append(exported, name)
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

// The whole HTTP surface: health, the verbs kcp forwards, the agent tunnel,
// and nothing else.
func TestRoutes(t *testing.T) {
	conns, bound := tunnel.NewConnManager(), clustertest.New("11tcw27t4rdtnacy", clustertest.Reviews{})
	handler := routes(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
		edgesvw.New(edgesvw.Options{Conns: conns, Clusters: bound}).Handler(),
		agents.New(agents.Options{Conns: conns, Clusters: bound}).Handler(),
	)

	verb := "/clusters/11tcw27t4rdtnacy/apis/" + edgesv1alpha1.GroupName + "/" + edgesv1alpha1.Version + "/linuxservers/edge-1/ssh"
	for path, want := range map[string]int{
		"/healthz": http.StatusOK,
		"/readyz":  http.StatusTeapot,
		// A verb that does not say who asked: it reached the verb handler.
		verb: http.StatusUnauthorized,
		// A path that is not cleaned on its way to the verb's parser.
		"/clusters/11tcw27t4rdtnacy/apis/" + edgesv1alpha1.GroupName + "/" + edgesv1alpha1.Version + "/linuxservers/../ssh": http.StatusBadRequest,
		"/":           http.StatusNotFound,
		"/mcp":        http.StatusNotFound,
		"/api/edges":  http.StatusNotFound,
		"/clusters":   http.StatusNotFound,
		"/agentproxy": http.StatusNotFound,
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("GET %s = %d, want %d (%s)", path, rec.Code, want, strings.TrimSpace(rec.Body.String()))
		}
	}
}
