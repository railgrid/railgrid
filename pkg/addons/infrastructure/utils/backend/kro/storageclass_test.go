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

package kro

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// claimClasses is the storageClassName of every volume claim in the RGD, by
// "<resource id>" or "<resource id>/<claim template name>", and whether the
// claim has one.
func claimClasses(t *testing.T, rgd *unstructured.Unstructured) map[string]any {
	t.Helper()
	out := map[string]any{}
	for id, res := range rgdResources(t, rgd) {
		tpl, _ := res["template"].(map[string]any)
		switch tpl["kind"] {
		case "PersistentVolumeClaim":
			spec, _ := tpl["spec"].(map[string]any)
			out[id] = spec["storageClassName"]
		case "StatefulSet":
			spec, _ := tpl["spec"].(map[string]any)
			claims, _ := spec["volumeClaimTemplates"].([]any)
			for _, c := range claims {
				claim := c.(map[string]any)
				name, _, _ := unstructured.NestedString(claim, "metadata", "name")
				claimSpec, _ := claim["spec"].(map[string]any)
				out[id+"/"+name] = claimSpec["storageClassName"]
			}
		}
	}
	return out
}

// With a default storage class configured every claim of a graph, the dev
// overlay's included, takes the Instance's pinned class; with none the
// graph is what it was, and needs no kro feature gate.
func TestDefaultStorageClass(t *testing.T) {
	seed := func(name string) *infrav1alpha1.Template {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "assets", "templates", name))
		if err != nil {
			t.Fatal(err)
		}
		return decodeTemplate(t, raw)
	}
	templates := map[string]*infrav1alpha1.Template{
		"dev overlay": devTestTemplate(t),
		"database":    seed("database.yaml"),
		"application": seed("application.yaml"),
	}
	for name, tmpl := range templates {
		t.Run(name+"/set", func(t *testing.T) {
			tokens := devTestTokens()
			tokens[defaultStorageClassNameConfigKey] = "nas"
			rgd, err := buildRGD(tmpl, tokens)
			if err != nil {
				t.Fatalf("buildRGD: %v", err)
			}
			classes := claimClasses(t, rgd)
			if len(classes) == 0 {
				t.Fatal("the template has no volume claim; the test covers nothing")
			}
			for claim, class := range classes {
				if class != storageClassNameExpr {
					t.Errorf("claim %s: storageClassName = %v, want %s", claim, class, storageClassNameExpr)
				}
			}
			field, _, _ := unstructured.NestedString(rgd.Object, "spec", "schema", "spec", infrav1alpha1.RailgridStorageClassNameField)
			if field != `string | default=""` {
				t.Errorf("schema field = %q, want an empty default so an existing Instance keeps its class", field)
			}
			// The class itself is an Instance's value, never the graph's.
			if raw := mustJSON(t, rgd.Object); strings.Contains(raw, `"nas"`) || strings.Contains(raw, defaultStorageClassNameConfigKey) {
				t.Error("the configured class or its config key is written into the RGD")
			}
		})
		t.Run(name+"/unset", func(t *testing.T) {
			rgd, err := buildRGD(tmpl, devTestTokens())
			if err != nil {
				t.Fatalf("buildRGD: %v", err)
			}
			for claim, class := range claimClasses(t, rgd) {
				if class != nil {
					t.Errorf("claim %s: storageClassName = %v, want none", claim, class)
				}
			}
			if raw := mustJSON(t, rgd.Object); strings.Contains(raw, "omit()") || strings.Contains(raw, infrav1alpha1.RailgridStorageClassNameField) {
				t.Error("an RGD built with no default class uses omit() or the reserved field")
			}
		})
	}
}

// A class a Template's author named is kept.
func TestDefaultStorageClassKeepsAuthoredClass(t *testing.T) {
	authored := map[string]any{"template": map[string]any{
		"apiVersion": "v1", "kind": "PersistentVolumeClaim",
		"spec": map[string]any{"storageClassName": "fast"},
	}}
	bare := map[string]any{"template": map[string]any{
		"apiVersion": "v1", "kind": "PersistentVolumeClaim",
		"spec": map[string]any{},
	}}
	simpleSpec := map[string]any{}
	if err := applyDefaultStorageClass("t", simpleSpec, []any{authored, bare}, "nas"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := unstructured.NestedString(authored, "template", "spec", "storageClassName"); got != "fast" {
		t.Errorf("authored class = %q, want fast", got)
	}
	if got, _, _ := unstructured.NestedString(bare, "template", "spec", "storageClassName"); got != storageClassNameExpr {
		t.Errorf("unnamed class = %q, want the pinned expression", got)
	}
}

// No Template may declare the reserved field, configured or not.
func TestDefaultStorageClassReservedField(t *testing.T) {
	for _, class := range []string{"", "nas"} {
		simpleSpec := map[string]any{infrav1alpha1.RailgridStorageClassNameField: "string"}
		if err := applyDefaultStorageClass("t", simpleSpec, nil, class); err == nil {
			t.Errorf("class %q: a schema declaring the reserved field was accepted", class)
		}
	}
}

func TestStorageClassPin(t *testing.T) {
	for _, tc := range []struct {
		name, configured, pinned string
		exists                   bool
		want                     string
		wantSet                  bool
	}{
		{name: "nothing configured, new", wantSet: false},
		{name: "nothing configured, pinned earlier", pinned: "nas", exists: true, wantSet: false},
		{name: "new Instance", configured: "nas", want: "nas", wantSet: true},
		{name: "made before the default was set", configured: "nas", exists: true, want: "", wantSet: true},
		{name: "default changed since", configured: "ceph", pinned: "nas", exists: true, want: "nas", wantSet: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(defaultStorageClassNameEnv, tc.configured)
			got, set := StorageClassPin(tc.pinned, tc.exists)
			if got != tc.want || set != tc.wantSet {
				t.Errorf("StorageClassPin(%q, %v) = %q, %v, want %q, %v", tc.pinned, tc.exists, got, set, tc.want, tc.wantSet)
			}
		})
	}
}
