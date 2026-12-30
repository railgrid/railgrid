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

package addon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

func endpointAddon(handle func(http.ResponseWriter, *http.Request, Call)) Addon {
	return Addon{
		Name: "widgets", Group: "example.dev", Version: "v1",
		CRDs:      fstest.MapFS{"example.dev_widgets.yaml": {Data: []byte(widgetCRD)}},
		Endpoints: []Endpoint{{Name: "widget-stats", Handle: handle}},
	}
}

// An endpoint gets the call a verb gets: the workspace, the caller, the
// object it names, if any, and the Kubernetes verb kcp authorized; it reads
// its input with Input and answers with Result.
func TestAnEndpointServesTheCall(t *testing.T) {
	var got Call
	a := endpointAddon(func(w http.ResponseWriter, r *http.Request, call Call) {
		got = call
		var in struct{ Size int }
		if err := Input(r, &in); err != nil {
			Fail(w, http.StatusBadRequest, "BadInput", err.Error())
			return
		}
		Result(w, map[string]any{"size": in.Size, "q": r.URL.Query().Get("q"), "to": call.Caller.GetName()})
	})
	req := virtualworkspace.Request{Cluster: "team1", Group: "example.dev", Version: "v1", Resource: "widget-stats", Name: "w1", KubeVerb: "update"}
	server := serve(a, &reviews{}, req, &user.DefaultInfo{Name: "alice"})
	defer server.Close()

	httpReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, server.URL+"?q=big", strings.NewReader(`{"input":{"size":3}}`))
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Result struct {
			Size  int
			Q, To string
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%d %v", resp.StatusCode, err)
	}
	if out.Result.Size != 3 || out.Result.Q != "big" || out.Result.To != "alice" {
		t.Fatalf("answered %+v", out.Result)
	}
	if got.Cluster != "team1" || got.Name != "w1" || got.KubeVerb != "update" || got.Workspace == nil {
		t.Fatalf("the endpoint was handed %+v", got)
	}
}

// What the add-on does not serve is a 404, endpoint or not: an undeclared
// verb on an endpoint, a collection of another name.
func TestAnEndpointServesOnlyItself(t *testing.T) {
	a := endpointAddon(func(w http.ResponseWriter, _ *http.Request, _ Call) { Result(w, "served") })
	for name, req := range map[string]virtualworkspace.Request{
		"an undeclared verb on the endpoint": {Cluster: "team1", Group: "example.dev", Version: "v1", Resource: "widget-stats", Name: "w1", Verb: "poke", KubeVerb: "create"},
		"another collection":                 {Cluster: "team1", Group: "example.dev", Version: "v1", Resource: "gadget-stats", KubeVerb: "list"},
	} {
		server := serve(a, &reviews{}, req, &user.DefaultInfo{Name: "alice"})
		resp, err := http.Get(server.URL)
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", name, resp.StatusCode)
		}
	}
}

// An endpoint is exported as a workspace resource of the add-on's group,
// and is the name of no kind, of mcp or of ui.
func TestAnEndpointIsExported(t *testing.T) {
	a := endpointAddon(func(http.ResponseWriter, *http.Request, Call) {})
	files, err := a.Generate()
	if err != nil {
		t.Fatal(err)
	}
	export, err := install.LoadAPIExport(files)
	if err != nil {
		t.Fatal(err)
	}
	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	found := false
	for _, raw := range resources {
		found = found || raw.(map[string]any)["name"] == "widget-stats"
	}
	if !found {
		t.Fatalf("the export has no widget-stats: %v", resources)
	}
	for _, name := range []string{"widgets", install.MCPResource, install.UIResource, "Widget_Stats"} {
		a := endpointAddon(func(http.ResponseWriter, *http.Request, Call) {})
		a.Endpoints[0].Name = name
		if _, err := a.Generate(); err == nil {
			t.Errorf("an endpoint named %s was exported", name)
		}
	}
	twice := endpointAddon(func(http.ResponseWriter, *http.Request, Call) {})
	twice.Endpoints = append(twice.Endpoints, twice.Endpoints[0])
	if err := twice.validate(); err == nil {
		t.Error("two endpoints of one name were accepted")
	}
	// A resource route may target an exported endpoint, not mcp or ui.
	routed := endpointAddon(func(http.ResponseWriter, *http.Request, Call) {})
	routed.UI = &UI{Files: fstest.MapFS{}, ResourceRoutes: []extensionsv1alpha1.AddonResourceRoute{{Resource: "widget-stats"}}}
	if _, err := routed.Generate(); err != nil {
		t.Errorf("a resource route to an endpoint was rejected: %v", err)
	}
	for _, forbidden := range []string{install.MCPResource, install.UIResource, "missing-endpoint"} {
		bad := endpointAddon(func(http.ResponseWriter, *http.Request, Call) {})
		bad.UI = &UI{Files: fstest.MapFS{}, ResourceRoutes: []extensionsv1alpha1.AddonResourceRoute{{Resource: forbidden}}}
		if _, err := bad.Generate(); err == nil {
			t.Errorf("a resource route to %s was accepted", forbidden)
		}
	}
}

func TestAnEndpointSupportsDeclaredVerbs(t *testing.T) {
	var got Call
	a := endpointAddon(func(w http.ResponseWriter, _ *http.Request, _ Call) { Result(w, "endpoint") })
	a.Verbs = []Verb{{
		Resource: "widget-stats",
		Name:     "grants",
		ReadOnly: true,
		Handle: func(w http.ResponseWriter, _ *http.Request, call Call) {
			got = call
			Result(w, map[string]any{"name": call.Name, "verb": call.Verb, "tail": call.Tail})
		},
	}}
	files, err := a.Generate()
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	export, err := install.LoadAPIExport(files)
	if err != nil {
		t.Fatal(err)
	}
	if ann := export.GetAnnotations()[install.ReadOnlyVerbsAnnotation]; ann != "widget-stats/grants" {
		t.Fatalf("ReadOnlyVerbsAnnotation = %q, want widget-stats/grants", ann)
	}
	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	found := false
	for _, raw := range resources {
		found = found || raw.(map[string]any)["name"] == "widget-stats/grants"
	}
	if !found {
		t.Fatalf("export missing widget-stats/grants: %v", resources)
	}

	req := virtualworkspace.Request{Cluster: "team1", Group: "example.dev", Version: "v1", Resource: "widget-stats", Name: "w1", Verb: "grants", Tail: "share/u1", KubeVerb: "get"}
	server := serve(a, &reviews{}, req, &user.DefaultInfo{Name: "alice"})
	defer server.Close()

	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got.Resource != "widget-stats" || got.Name != "w1" || got.Verb != "grants" || got.Tail != "share/u1" || got.KubeVerb != "get" {
		t.Fatalf("verb handler received %+v", got)
	}
}

// fakeDependency is ready once started, unless it never gets there.
type fakeDependency struct {
	name    string
	started bool
}

func (f *fakeDependency) Name() string          { return f.name }
func (f *fakeDependency) Start(context.Context) { f.started = true }
func (f *fakeDependency) Check() error {
	if !f.started {
		return errors.New("not started")
	}
	return nil
}

func TestDependenciesNeedNamesOfTheirOwn(t *testing.T) {
	a := endpointAddon(func(http.ResponseWriter, *http.Request, Call) {})
	a.Dependencies = []Dependency{&fakeDependency{name: "database"}}
	if err := a.validate(); err != nil {
		t.Fatalf("one dependency: %v", err)
	}
	a.Dependencies = append(a.Dependencies, &fakeDependency{name: "database"})
	if err := a.validate(); err == nil {
		t.Error("two dependencies of one name were accepted")
	}
	a.Dependencies = []Dependency{&fakeDependency{}}
	if err := a.validate(); err == nil {
		t.Error("a dependency with no name was accepted")
	}
}
