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
	"strings"
	"testing"
	"testing/fstest"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const widgetCRD = `---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.dev
spec:
  group: example.dev
  names: {kind: Widget, listKind: WidgetList, plural: widgets, singular: widget}
  scope: %s
  versions:
  - name: v1
    served: true
    storage: true
    subresources: {status: {}}
    schema:
      openAPIV3Schema:
        type: object
        properties:
          spec:
            type: object
            properties:
              size: {type: %s}
`

func widgets(scope, sizeType string) fstest.MapFS {
	return fstest.MapFS{"example.dev_widgets.yaml": {Data: []byte(strings.NewReplacer("%s", scope).Replace(strings.Replace(widgetCRD, "{type: %s}", "{type: "+sizeType+"}", 1)))}}
}

// What Generate writes is what Bootstrap reads: schemas it accepts, and an
// APIExport that names them, the verbs and the reviews an add-on asks kcp for.
func TestGenerate(t *testing.T) {
	files, err := Generate(GenerateOptions{
		ExportName: "widgets", Group: "example.dev", Version: "v1",
		CRDs:     widgets("Cluster", "string"),
		Verbs:    []Verb{{Resource: "widgets", Name: "spin-up"}},
		MCP:      true,
		Endpoint: "widgets",
		Claims:   []Claim{{Resource: "secrets", Verbs: []string{"get"}, MatchLabels: map[string]string{"owner": "widgets"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	export, err := LoadAPIExport(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateClaimScopes(export); err != nil {
		t.Fatal(err)
	}
	names, err := schemaFiles(files)
	if err != nil || len(names) != 3 {
		t.Fatalf("schema files: %v, %v; want the kind's, the verb's and the MCP endpoint's", names, err)
	}
	schemas := map[string]*unstructured.Unstructured{}
	for _, name := range names {
		schema, err := readSchema(files, name)
		if err != nil {
			t.Fatal(err)
		}
		plural, _, _ := unstructured.NestedString(schema.Object, "spec", "names", "plural")
		if !strings.HasSuffix(schema.GetName(), "."+plural+".example.dev") {
			t.Errorf("schema %s is not named <prefix>.%s.example.dev", schema.GetName(), plural)
		}
		schemas[plural] = schema
	}
	if kind, _, _ := unstructured.NestedString(schemas["spin-up"].Object, "spec", "names", "kind"); kind != "SpinUpRequest" {
		t.Errorf("the verb's request kind is %q, want SpinUpRequest", kind)
	}
	if kind, _, _ := unstructured.NestedString(schemas[MCPResource].Object, "spec", "names", "kind"); kind != "McpRequest" {
		t.Errorf("the MCP endpoint's kind is %q, want McpRequest, as the core add-ons export it", kind)
	}

	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	got := map[string]string{}
	for _, raw := range resources {
		entry := raw.(map[string]any)
		got[entry["name"].(string)] = entry["schema"].(string)
		if entry["name"] == "widgets/spin-up" || entry["name"] == MCPResource {
			kind, _, _ := unstructured.NestedString(entry, "storage", "virtual", "reference", "kind")
			name, _, _ := unstructured.NestedString(entry, "storage", "virtual", "reference", "name")
			if kind != EndpointSliceKind || name != "widgets" {
				t.Errorf("%s is forwarded to %s %s, want the add-on's EndpointSlice", entry["name"], kind, name)
			}
		}
	}
	if got["widgets"] != schemas["widgets"].GetName() || got["widgets/spin-up"] != schemas["spin-up"].GetName() || got[MCPResource] != schemas[MCPResource].GetName() {
		t.Errorf("the export names %v, want the generated schemas", got)
	}
	claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	if len(claims) != 3 {
		t.Errorf("the export claims %v, want the two reviews and secrets", claims)
	}
}

// kcp keeps a schema immutable: a kind that changes gets a schema of another
// name, and the same kind the same one.
func TestGenerateNamesASchemaAfterItsContent(t *testing.T) {
	name := func(sizeType string) string {
		t.Helper()
		files, err := Generate(GenerateOptions{ExportName: "widgets", Group: "example.dev", Version: "v1", CRDs: widgets("Cluster", sizeType)})
		if err != nil {
			t.Fatal(err)
		}
		schema, err := readSchema(files, "apiresourceschema-widgets.example.dev.yaml")
		if err != nil {
			t.Fatal(err)
		}
		return schema.GetName()
	}
	first, again, changed := name("string"), name("string"), name("integer")
	if first != again {
		t.Error("the same kind got two schema names")
	}
	if first == changed {
		t.Error("a changed kind kept its schema name")
	}
}

func TestGenerateRefuses(t *testing.T) {
	for name, opts := range map[string]GenerateOptions{
		"a verb on a namespaced kind":       {CRDs: widgets("Namespaced", "string"), Verbs: []Verb{{Resource: "widgets", Name: "spin"}}, Endpoint: "widgets"},
		"a verb on an unknown kind":         {CRDs: widgets("Cluster", "string"), Verbs: []Verb{{Resource: "gadgets", Name: "spin"}}, Endpoint: "widgets"},
		"a verb with no endpoint":           {CRDs: widgets("Cluster", "string"), Verbs: []Verb{{Resource: "widgets", Name: "spin"}}},
		"a verb that is no label":           {CRDs: widgets("Cluster", "string"), Verbs: []Verb{{Resource: "widgets", Name: "Spin_Up"}}, Endpoint: "widgets"},
		"a verb named mcp":                  {CRDs: widgets("Cluster", "string"), Verbs: []Verb{{Resource: "widgets", Name: MCPResource}}, Endpoint: "widgets"},
		"a verb named ui":                   {CRDs: widgets("Cluster", "string"), Verbs: []Verb{{Resource: "widgets", Name: UIResource}}, Endpoint: "widgets"},
		"a verb named ui with UI enabled":   {CRDs: widgets("Cluster", "string"), Verbs: []Verb{{Resource: "widgets", Name: UIResource}}, UI: true, Endpoint: "widgets"},
		"a duplicate verb":                  {CRDs: widgets("Cluster", "string"), Verbs: []Verb{{Resource: "widgets", Name: "spin"}, {Resource: "widgets", Name: "spin"}}, Endpoint: "widgets"},
		"a duplicate endpoint verb":         {CRDs: widgets("Cluster", "string"), Endpoints: []string{"widget-stats"}, Verbs: []Verb{{Resource: "widget-stats", Name: "grants"}, {Resource: "widget-stats", Name: "grants"}}, Endpoint: "widgets"},
		"an add-on with no kind":            {CRDs: fstest.MapFS{}},
		"an MCP endpoint with no endpoint":  {CRDs: widgets("Cluster", "string"), MCP: true},
		"a micro-frontend with no endpoint": {CRDs: widgets("Cluster", "string"), UI: true},
		"a micro-frontend a kind shadows": {
			CRDs: fstest.MapFS{"example.dev_ui.yaml": {Data: []byte(strings.NewReplacer("widgets", "ui", "Widget", "UI", "widget", "ui", "%s", "Cluster").Replace(strings.Replace(widgetCRD, "{type: %s}", "{type: string}", 1)))}},
			UI:   true, Endpoint: "widgets",
		},
		"a backend endpoint with no endpoint": {CRDs: widgets("Cluster", "string"), Endpoints: []string{"search"}},
		"a backend endpoint a kind shadows":   {CRDs: widgets("Cluster", "string"), Endpoints: []string{"widgets"}, Endpoint: "widgets"},
		"a backend endpoint named mcp":        {CRDs: widgets("Cluster", "string"), Endpoints: []string{MCPResource}, Endpoint: "widgets"},
		"a backend endpoint named ui":         {CRDs: widgets("Cluster", "string"), Endpoints: []string{UIResource}, Endpoint: "widgets"},
		"a backend endpoint twice":            {CRDs: widgets("Cluster", "string"), Endpoints: []string{"search", "search"}, Endpoint: "widgets"},
		"a backend endpoint that is no label": {CRDs: widgets("Cluster", "string"), Endpoints: []string{"Search"}, Endpoint: "widgets"},
		"an MCP endpoint a kind shadows": {
			CRDs: fstest.MapFS{"example.dev_mcp.yaml": {Data: []byte(strings.NewReplacer("widgets", "mcp", "Widget", "Mcp", "widget", "mcp", "%s", "Cluster").Replace(strings.Replace(widgetCRD, "{type: %s}", "{type: string}", 1)))}},
			MCP:  true, Endpoint: "widgets",
		},
	} {
		opts.ExportName, opts.Group, opts.Version = "widgets", "example.dev", "v1"
		if _, err := Generate(opts); err == nil {
			t.Errorf("%s: generated", name)
		}
	}
}

// The micro-frontend is exported as the core add-ons export theirs: the
// workspace resource "ui" of kind UIRequest, forwarded to the add-on's
// EndpointSlice. An add-on without one exports no "ui".
func TestGenerateUI(t *testing.T) {
	resource := func(ui bool) (map[string]any, *unstructured.Unstructured) {
		t.Helper()
		files, err := Generate(GenerateOptions{
			ExportName: "widgets", Group: "example.dev", Version: "v1",
			CRDs: widgets("Cluster", "string"), UI: ui, Endpoint: "widgets",
		})
		if err != nil {
			t.Fatal(err)
		}
		export, err := LoadAPIExport(files)
		if err != nil {
			t.Fatal(err)
		}
		resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
		for _, raw := range resources {
			if entry := raw.(map[string]any); entry["name"] == UIResource {
				schema, err := readSchema(files, "apiresourceschema-ui.example.dev.yaml")
				if err != nil {
					t.Fatal(err)
				}
				return entry, schema
			}
		}
		return nil, nil
	}
	if entry, _ := resource(false); entry != nil {
		t.Fatalf("an add-on without a micro-frontend exports %v", entry)
	}
	entry, schema := resource(true)
	if entry == nil {
		t.Fatal("the export has no ui resource")
	}
	if entry["group"] != "example.dev" || entry["schema"] != schema.GetName() {
		t.Errorf("the ui resource is %v, want group example.dev and schema %s", entry, schema.GetName())
	}
	kind, _, _ := unstructured.NestedString(entry, "storage", "virtual", "reference", "kind")
	name, _, _ := unstructured.NestedString(entry, "storage", "virtual", "reference", "name")
	if kind != EndpointSliceKind || name != "widgets" {
		t.Errorf("ui is forwarded to %s %s, want the add-on's EndpointSlice", kind, name)
	}
	names, _, _ := unstructured.NestedStringMap(schema.Object, "spec", "names")
	if names["kind"] != "UIRequest" || names["plural"] != "ui" || names["singular"] != "uirequest" || names["listKind"] != "UIRequestList" {
		t.Errorf("the ui schema's names are %v, want those of the core add-ons", names)
	}
	if scope, _, _ := unstructured.NestedString(schema.Object, "spec", "scope"); scope != "Cluster" {
		t.Errorf("the ui schema is %s-scoped, want Cluster", scope)
	}
	versions, _, _ := unstructured.NestedSlice(schema.Object, "spec", "versions")
	if len(versions) != 1 || versions[0].(map[string]any)["name"] != "v1" {
		t.Errorf("the ui schema's versions are %v, want v1", versions)
	}
	if !strings.HasPrefix(schema.GetName(), "v") || !strings.HasSuffix(schema.GetName(), ".ui.example.dev") {
		t.Errorf("the ui schema is named %s", schema.GetName())
	}
}

// A backend endpoint is a workspace resource of the add-on's group, of a
// kind kcp serves no object of, forwarded to the add-on's EndpointSlice like
// the MCP endpoint.
func TestGenerateEndpoints(t *testing.T) {
	files, err := Generate(GenerateOptions{
		ExportName: "widgets", Group: "example.dev", Version: "v1",
		CRDs: widgets("Cluster", "string"), Endpoints: []string{"widget-stats"}, Endpoint: "widgets",
	})
	if err != nil {
		t.Fatal(err)
	}
	export, err := LoadAPIExport(files)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := readSchema(files, "apiresourceschema-widget-stats.example.dev.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if kind, _, _ := unstructured.NestedString(schema.Object, "spec", "names", "kind"); kind != "WidgetStatsRequest" {
		t.Errorf("the endpoint's kind is %q, want WidgetStatsRequest", kind)
	}
	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	for _, raw := range resources {
		entry := raw.(map[string]any)
		if entry["name"] != "widget-stats" {
			continue
		}
		name, _, _ := unstructured.NestedString(entry, "storage", "virtual", "reference", "name")
		if entry["group"] != "example.dev" || entry["schema"] != schema.GetName() || name != "widgets" {
			t.Errorf("the endpoint is exported as %v", entry)
		}
		return
	}
	t.Fatalf("the export has no widget-stats: %v", resources)
}

func TestGenerateAnnotatesReadOnlyVerbs(t *testing.T) {
	files, err := Generate(GenerateOptions{
		ExportName: "widgets", Group: "example.dev", Version: "v1",
		CRDs:     widgets("Cluster", "string"),
		Verbs:    []Verb{{Resource: "widgets", Name: "query", ReadOnly: true}, {Resource: "widgets", Name: "mutate"}},
		Endpoint: "widgets",
	})
	if err != nil {
		t.Fatal(err)
	}
	export, err := LoadAPIExport(files)
	if err != nil {
		t.Fatal(err)
	}
	if got := export.GetAnnotations()[ReadOnlyVerbsAnnotation]; got != "widgets/query" {
		t.Fatalf("%s annotation = %q, want widgets/query", ReadOnlyVerbsAnnotation, got)
	}
}

func TestGenerateEndpointVerbs(t *testing.T) {
	files, err := Generate(GenerateOptions{
		ExportName: "widgets", Group: "example.dev", Version: "v1",
		CRDs:      widgets("Cluster", "string"),
		Endpoints: []string{"widget-stats"},
		Verbs: []Verb{
			{Resource: "widget-stats", Name: "grants", ReadOnly: true},
			{Resource: "widget-stats", Name: "ws"},
		},
		Endpoint: "widgets",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	export, err := LoadAPIExport(files)
	if err != nil {
		t.Fatal(err)
	}
	if got := export.GetAnnotations()[ReadOnlyVerbsAnnotation]; got != "widget-stats/grants" {
		t.Fatalf("%s annotation = %q, want widget-stats/grants", ReadOnlyVerbsAnnotation, got)
	}
	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	found := map[string]string{}
	for _, raw := range resources {
		entry := raw.(map[string]any)
		refName, _, _ := unstructured.NestedString(entry, "storage", "virtual", "reference", "name")
		found[entry["name"].(string)] = refName
	}
	for _, want := range []string{"widget-stats", "widget-stats/grants", "widget-stats/ws"} {
		if found[want] != "widgets" {
			t.Errorf("%s virtual endpoint = %q, want widgets (resources=%v)", want, found[want], found)
		}
	}
	for _, bad := range []Verb{
		{Resource: "widget-stats", Name: "status"},
		{Resource: "widget-stats", Name: "scale"},
		{Resource: "unknown-endpoint", Name: "grants"},
	} {
		if _, err := Generate(GenerateOptions{
			ExportName: "widgets", Group: "example.dev", Version: "v1",
			CRDs: widgets("Cluster", "string"), Endpoints: []string{"widget-stats"},
			Verbs: []Verb{bad}, Endpoint: "widgets",
		}); err == nil {
			t.Errorf("Generate accepted invalid endpoint verb %+v", bad)
		}
	}
}
