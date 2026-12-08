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

package projects

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// The planner is told what each Template provides from the Template's own
// declaration. These tests run it over the infrastructure add-on's seed
// Templates, as a workspace's catalog lists them.

// seedTemplates reads every seed Template of the infrastructure add-on.
func seedTemplates(t *testing.T) []client.Object {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "..", "infrastructure", "assets", "templates")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []client.Object
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		obj := &unstructured.Unstructured{}
		if err := utilyaml.Unmarshal(raw, &obj.Object); err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		out = append(out, obj)
	}
	if len(out) == 0 {
		t.Fatal("no seed templates found")
	}
	return out
}

// promptCatalog is the catalog JSON planSystemPrompt gives the model.
func promptCatalog(t *testing.T, prompt string) []map[string]any {
	t.Helper()
	_, rest, found := strings.Cut(prompt, "Development-template catalog:\n")
	if !found {
		t.Fatalf("the prompt has no catalog:\n%s", prompt)
	}
	catalog, _, found := strings.Cut(rest, "\nDo not call tools")
	if !found {
		t.Fatalf("the catalog does not end where the prompt says:\n%s", rest)
	}
	var out []map[string]any
	if err := json.Unmarshal([]byte(catalog), &out); err != nil {
		t.Fatalf("the catalog is not JSON: %v\n%s", err, catalog)
	}
	return out
}

// Each value of the vocabularies is explained to the model, and nothing
// else is.
func TestPlanVocabularyIsExplained(t *testing.T) {
	if len(planPersistenceMeaning) != len(infrav1alpha1.PersistenceNames) || len(planComputeMeaning) != len(infrav1alpha1.ComputeNames) || len(planUserInterfaceMeaning) != len(infrav1alpha1.UserInterfaceNames) {
		t.Error("the prompt explains values that are not of the vocabularies")
	}
	vocabulary := planVocabulary()
	for _, line := range strings.Split(strings.TrimSpace(vocabulary), "\n") {
		if strings.HasSuffix(line, ": .") {
			t.Errorf("unexplained: %q", line)
		}
	}
	for _, v := range infrav1alpha1.PersistenceNames {
		if planPersistenceMeaning[v] == "" || !strings.Contains(vocabulary, "- persistence "+string(v)+": ") {
			t.Errorf("persistence %s is not explained", v)
		}
	}
	for _, v := range infrav1alpha1.ComputeNames {
		if planComputeMeaning[v] == "" || !strings.Contains(vocabulary, "- compute "+string(v)+": ") {
			t.Errorf("compute %s is not explained", v)
		}
	}
	for _, v := range infrav1alpha1.UserInterfaceNames {
		if planUserInterfaceMeaning[v] == "" || !strings.Contains(vocabulary, "- userInterface "+string(v)+": ") {
			t.Errorf("userInterface %s is not explained", v)
		}
	}
}

// The planning prompt's catalog of the seed Templates holds what each
// Template declares it provides, exactly, and none of the catalog's prose.
func TestPlanPromptCarriesTheSeedTemplatesDeclarations(t *testing.T) {
	seeds := seedTemplates(t)
	f := newFixture(t, seeds...)
	catalog, err := creationTemplates(context.Background(), f.client)
	if err != nil {
		t.Fatal(err)
	}
	prompt := planSystemPrompt(catalog)
	entries := promptCatalog(t, prompt)

	byName := map[string]map[string]any{}
	for _, entry := range entries {
		byName[entry["name"].(string)] = entry
	}
	for _, name := range []string{"addon", "addon-database", "addon-backend", "application", "simple-webapp"} {
		if _, ok := byName[name]; !ok {
			t.Errorf("%s is not offered to the planner; offered %v", name, entries)
		}
	}
	for _, obj := range seeds {
		u := obj.(*unstructured.Unstructured)
		entry, offered := byName[u.GetName()]
		if !offered {
			continue
		}
		info, err := templateinfo.FromUnstructured(u)
		if err != nil {
			t.Fatal(err)
		}
		declared, _ := json.Marshal(info.Provides)
		var want map[string]any
		_ = json.Unmarshal(declared, &want)
		for _, key := range []string{"persistence", "compute", "userInterface"} {
			if !reflect.DeepEqual(entry[key], want[key]) {
				t.Errorf("%s: the prompt says %s %v, the Template declares %v", u.GetName(), key, entry[key], want[key])
			}
		}
		for _, retired := range []string{"addon", "database"} {
			if _, found := entry[retired]; found {
				t.Errorf("%s: the prompt still carries the derived %q fact", u.GetName(), retired)
			}
		}
		for _, prose := range []string{"displayName", "description"} {
			text, _, _ := unstructured.NestedString(u.Object, "spec", prose)
			if text != "" && strings.Contains(prompt, text) {
				t.Errorf("%s: the prompt carries the Template's %s", u.GetName(), prose)
			}
		}
	}
	for _, want := range []string{"compute AddonServer", "persistence WorkspaceObjects", "persistence RelationalDatabase", "persistence DatabaseConnection", "AddonEndpoints and BackgroundReconciler"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt does not explain %q", want)
		}
	}
}

// No two Templates a project can be created from or switched to have the
// same facts: the planner can tell every one from every other without their
// names or prose. A Template added later that the model could not tell from
// another fails here.
func TestSeedTemplatesAreDistinguishableByFacts(t *testing.T) {
	f := newFixture(t, seedTemplates(t)...)
	offered, err := listTemplates(context.Background(), f.client)
	if err != nil {
		t.Fatal(err)
	}
	if len(offered) < 5 {
		t.Fatalf("only %d seed Templates are offered for projects", len(offered))
	}
	seen := map[string]string{}
	for _, topology := range planTopologies(offered) {
		name := topology.Name
		if topology.Persistence == nil || topology.Compute == nil || topology.UserInterface == nil {
			t.Errorf("%s is offered without declaring what it provides", name)
		}
		topology.Name = ""
		raw, _ := json.Marshal(topology)
		if other, taken := seen[string(raw)]; taken {
			t.Errorf("%s and %s have the same facts %s: the planner cannot tell them apart", name, other, raw)
		}
		seen[string(raw)] = name
	}
}
