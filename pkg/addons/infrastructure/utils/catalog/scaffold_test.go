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

package catalog

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestScaffoldRef(t *testing.T) {
	for _, tc := range []struct {
		flavour, version, want string
	}{
		// A release pins the tags publish-addon-scaffold.yaml creates for it.
		{"base", "v0.4.0", "v0.4.0"},
		{"base", "v0.4.0-rc.5", "v0.4.0-rc.5"},
		{"database", "v0.4.0-rc.5", "database-v0.4.0-rc.5"},
		{"backend", "v1.2.3", "backend-v1.2.3"},
		// Anything else follows the flavour's branch, the newest release.
		{"base", "dev", "main"},
		{"base", "", "main"},
		{"base", "v0.4.0-dirty", "main"},
		{"database", "v0.4.0-12-gabcdef", "database"},
		{"backend", "dev", "backend"},
	} {
		if got := ScaffoldRef(tc.flavour, tc.version); got != tc.want {
			t.Errorf("ScaffoldRef(%q, %q) = %q, want %q", tc.flavour, tc.version, got, tc.want)
		}
	}
}

func template(ref string) map[string]any {
	return map[string]any{
		"spec": map[string]any{
			"development": map[string]any{
				"scaffold": map[string]any{
					"repository": "https://github.com/railgrid/scaffold-addon",
					"ref":        ref,
				},
			},
		},
	}
}

func TestResolveScaffoldRef(t *testing.T) {
	for _, tc := range []struct {
		name, ref, version, want string
		wantErr                  bool
	}{
		{name: "release", ref: "${railgrid.scaffold.database}", version: "v0.4.0-rc.5", want: "database-v0.4.0-rc.5"},
		{name: "dev", ref: "${railgrid.scaffold.base}", version: "dev", want: "main"},
		{name: "a ref as written stays", ref: "v0.3.0", version: "v0.4.0", want: "v0.3.0"},
		{name: "an unfinished token", ref: "${railgrid.scaffold.base", version: "dev", wantErr: true},
		{name: "an empty flavour", ref: "${railgrid.scaffold.}", version: "dev", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			object := template(tc.ref)
			err := resolveScaffoldRef(object, tc.version)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolved %q, want an error", tc.ref)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, _, _ := unstructured.NestedString(object, "spec", "development", "scaffold", "ref")
			if got != tc.want {
				t.Errorf("ref %q, want %q", got, tc.want)
			}
		})
	}
	// A Template without a scaffold is untouched.
	object := map[string]any{"spec": map[string]any{}}
	if err := resolveScaffoldRef(object, "v0.4.0"); err != nil {
		t.Fatal(err)
	}
}
