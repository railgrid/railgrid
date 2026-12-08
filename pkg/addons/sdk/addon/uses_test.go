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
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

var edgesUse = Use{
	Addon: "edges",
	Group: "edges.railgrid.ai",
	Resources: []UsedResource{
		{Resource: "kubernetesclusters", Verbs: []string{"get", "list", "watch"}},
		{Resource: "kubernetesclusters/k8s", Verbs: []string{"get"}},
	},
}

// A Use requires its add-on and claims what it uses: both written from the
// one declaration, the requirement once however often it is named.
func TestUsesRequireAndClaim(t *testing.T) {
	a := widgetsAddon(nil)
	a.Spec.Requires = []extensionsv1alpha1.AddonRequirement{{Name: "edges"}, {Name: "ai"}}
	a.Uses = []Use{edgesUse}
	if got := a.requires(); len(got) != 2 || got[0].Name != "edges" || got[1].Name != "ai" {
		t.Fatalf("requires = %v", got)
	}
	files, err := a.Generate()
	if err != nil {
		t.Fatal(err)
	}
	export, err := install.LoadAPIExport(files)
	if err != nil {
		t.Fatal(err)
	}
	claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	found := map[string]bool{}
	for _, raw := range claims {
		claim := raw.(map[string]any)
		if claim["group"] == "edges.railgrid.ai" {
			found[claim["resource"].(string)] = true
		}
	}
	if !found["kubernetesclusters"] || !found["kubernetesclusters/k8s"] {
		t.Fatalf("claims = %v, want the kinds and the verb of the Use", claims)
	}
}

// A Use that cannot work is refused before anything is installed, saying
// what to change.
func TestUsesAreValidated(t *testing.T) {
	for name, tc := range map[string]struct {
		uses   []Use
		claims []install.Claim
		want   string
	}{
		"no add-on":  {uses: []Use{{Group: "edges.railgrid.ai", Resources: edgesUse.Resources}}, want: "use of add-on"},
		"no group":   {uses: []Use{{Addon: "edges", Resources: edgesUse.Resources}}, want: "is not another add-on's API group"},
		"own group":  {uses: []Use{{Addon: "edges", Group: "example.dev", Resources: edgesUse.Resources}}, want: "is not another add-on's API group"},
		"Kubernetes": {uses: []Use{{Addon: "edges", Group: "rbac.authorization.k8s.io", Resources: edgesUse.Resources}}, want: "is not another add-on's API group"},
		"nothing":    {uses: []Use{{Addon: "edges", Group: "edges.railgrid.ai"}}, want: "uses none of its resources"},
		"no verbs": {uses: []Use{{Addon: "edges", Group: "edges.railgrid.ai", Resources: []UsedResource{{Resource: "kubernetesclusters"}}}},
			want: "needs its plural and its verbs"},
		"a verb without its kind": {uses: []Use{{Addon: "edges", Group: "edges.railgrid.ai", Resources: []UsedResource{{Resource: "kubernetesclusters/k8s", Verbs: []string{"get"}}}}},
			want: "the verb kubernetesclusters/k8s needs kubernetesclusters with get beside it"},
		"a verb on a kind not read": {uses: []Use{{Addon: "edges", Group: "edges.railgrid.ai", Resources: []UsedResource{
			{Resource: "kubernetesclusters", Verbs: []string{"list"}}, {Resource: "kubernetesclusters/k8s", Verbs: []string{"get"}},
		}}}, want: "needs kubernetesclusters with get"},
		"one group twice": {uses: []Use{edgesUse, {Addon: "addon-other", Group: "edges.railgrid.ai", Resources: edgesUse.Resources}}, want: "are both of edges.railgrid.ai"},
		"the group in Claims too": {uses: []Use{edgesUse}, claims: []install.Claim{{Group: "edges.railgrid.ai", Resource: "linuxservers", Verbs: []string{"get"}}},
			want: "put it in the Use of edges"},
	} {
		a := widgetsAddon(nil)
		a.Uses, a.Claims = tc.uses, tc.claims
		if err := a.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error saying %q", name, err, tc.want)
		}
	}
	a := widgetsAddon(nil)
	a.Uses = []Use{edgesUse}
	if err := a.validate(); err != nil {
		t.Fatalf("a valid Use: %v", err)
	}
}
