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

package integrations

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// The assistant pins the Actions SDK release that lives in this add-on.
func TestActionsNodeVersionMatchesPackage(t *testing.T) {
	raw, err := os.ReadFile("../../../sdk/actions-node/package.json")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		t.Fatal(err)
	}
	if pkg.Name != "@railgrid/actions-node" || pkg.Version != ActionsNodeVersion {
		t.Fatalf("package %s@%s, want @railgrid/actions-node@%s", pkg.Name, pkg.Version, ActionsNodeVersion)
	}
}

func TestInstructionsNameTheActionsSDK(t *testing.T) {
	p := &appsv1alpha1.Project{Spec: appsv1alpha1.ProjectSpec{Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
		Name: "development",
		Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
			Name: "sales", Kind: appsv1alpha1.ProjectBindingKindProviderReference,
			ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{Name: "orders"},
		}},
	}}}}
	got := instructions(p, "")
	for _, want := range []string{
		`"@railgrid/actions-node": "` + ActionsNodeVersion + `"`,
		"invoke('<name>/<version>'",
		`{"input": {"action": "<name>", "actionVersion": "<version>", "input": {…}}}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("instructions lack %q:\n%s", want, got)
		}
	}
}
