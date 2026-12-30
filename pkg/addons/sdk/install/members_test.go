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
	"context"
	"os"
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func memberExport(t *testing.T, rules *[]MemberRule) (map[string]string, error) {
	t.Helper()
	files, err := Generate(GenerateOptions{
		ExportName: "widgets", Group: "example.dev", Version: "v1",
		CRDs:      widgets("Cluster", "string"),
		Verbs:     []Verb{{Resource: "widgets", Name: "spin"}},
		Endpoints: []string{"search"},
		MCP:       true, UI: true,
		Endpoint:    "widgets",
		MemberRules: rules,
	})
	if err != nil {
		return nil, err
	}
	export, err := LoadAPIExport(files)
	if err != nil {
		t.Fatal(err)
	}
	return export.GetAnnotations(), nil
}

// An add-on that does not narrow what members get carries no annotation; one
// that does carries its rules as compact JSON, "[]" when it gives members
// nothing beyond mcp and ui.
func TestGenerateRendersMemberRules(t *testing.T) {
	annotations, err := memberExport(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := annotations[MemberRulesAnnotation]; ok {
		t.Errorf("an add-on that does not narrow is annotated: %v", annotations)
	}

	annotations, err = memberExport(t, &[]MemberRule{})
	if err != nil {
		t.Fatal(err)
	}
	if got := annotations[MemberRulesAnnotation]; got != "[]" {
		t.Errorf("no rules: %q, want []", got)
	}

	rules := []MemberRule{
		{Resources: []string{"widgets"}, Verbs: []string{"get", "list", "watch", "create"}},
		{Resources: []string{"widgets/spin"}, Verbs: []string{"create"}, ResourceNames: []string{"w1"}},
		{Resources: []string{"search", "mcp", "ui"}, Verbs: []string{"get"}},
	}
	annotations, err = memberExport(t, &rules)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"resources":["widgets"],"verbs":["get","list","watch","create"]},{"resources":["widgets/spin"],"verbs":["create"],"resourceNames":["w1"]},{"resources":["search","mcp","ui"],"verbs":["get"]}]`
	if got := annotations[MemberRulesAnnotation]; got != want {
		t.Errorf("annotation:\n got %s\nwant %s", got, want)
	}
	parsed, err := ParseMemberRules(annotations[MemberRulesAnnotation])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parsed, rules) {
		t.Errorf("round trip: %+v", parsed)
	}
}

func TestGenerateRefusesMemberRules(t *testing.T) {
	for name, rule := range map[string]MemberRule{
		"a resource the export lacks":      {Resources: []string{"gadgets"}, Verbs: []string{"get"}},
		"a verb the add-on does not serve": {Resources: []string{"widgets/explode"}, Verbs: []string{"create"}},
		"the status subresource":           {Resources: []string{"widgets/status"}, Verbs: []string{"get"}},
		"a wildcard resource":              {Resources: []string{"*"}, Verbs: []string{"get"}},
		"a wildcard verb":                  {Resources: []string{"widgets"}, Verbs: []string{"*"}},
		"no verbs":                         {Resources: []string{"widgets"}},
		"no resources":                     {Verbs: []string{"get"}},
		"an upper-case verb":               {Resources: []string{"widgets"}, Verbs: []string{"GET"}},
		"an RBAC verb":                     {Resources: []string{"widgets"}, Verbs: []string{"escalate"}},
		"a wildcard name":                  {Resources: []string{"widgets"}, Verbs: []string{"get"}, ResourceNames: []string{"*"}},
		"create of a kind by name":         {Resources: []string{"widgets"}, Verbs: []string{"get", "create"}, ResourceNames: []string{"w1"}},
		"create of an endpoint by name":    {Resources: []string{"search"}, Verbs: []string{"create"}, ResourceNames: []string{"x"}},
		"create of a kind among verbs":     {Resources: []string{"widgets/spin", "widgets"}, Verbs: []string{"create"}, ResourceNames: []string{"w1"}},
	} {
		if _, err := memberExport(t, &[]MemberRule{rule}); err == nil {
			t.Errorf("%s: generated", name)
		}
	}
}

func TestParseMemberRulesRefusesMalformedInput(t *testing.T) {
	for name, value := range map[string]string{
		"empty":            ``,
		"not JSON":         `widgets:get`,
		"null":             `null`,
		"an object":        `{"resources":["widgets"],"verbs":["get"]}`,
		"an unknown field": `[{"resources":["widgets"],"verbs":["get"],"apiGroups":["*"]}]`,
		"trailing data":    `[] []`,
		"a wildcard":       `[{"resources":["widgets"],"verbs":["*"]}]`,
		"no verbs":         `[{"resources":["widgets"],"verbs":[]}]`,
	} {
		if rules, err := ParseMemberRules(value); err == nil {
			t.Errorf("%s: parsed as %+v", name, rules)
		}
	}
	if rules, err := ParseMemberRules(`[]`); err != nil || rules == nil || len(rules) != 0 {
		t.Errorf("[]: %+v, %v", rules, err)
	}
}

// ApplyAPIExport keeps the member rules of an existing export in step with
// what was generated, as it does the read-only verbs.
func TestApplyAPIExportReconcilesMemberRulesAnnotation(t *testing.T) {
	ctx := context.Background()
	cl := exportClient(t, seedSchema("v1.connections.code.railgrid.ai"))
	base, err := LoadAPIExport(os.DirFS(writeKCPDir(t, testExportYAML, nil)))
	if err != nil {
		t.Fatal(err)
	}
	seeded := base.DeepCopy()
	seeded.SetAnnotations(map[string]string{"example.com/keep": "true"})
	if _, err := cl.Resource(apiExportGVR).Create(ctx, seeded, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	current := func() map[string]string {
		t.Helper()
		got, err := cl.Resource(apiExportGVR).Get(ctx, "code.providers.railgrid.ai", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return got.GetAnnotations()
	}
	for _, value := range []string{`[]`, `[{"resources":["connections"],"verbs":["get"]}]`} {
		desired := base.DeepCopy()
		desired.SetAnnotations(map[string]string{MemberRulesAnnotation: value})
		if err := ApplyAPIExport(ctx, cl, desired, nil); err != nil {
			t.Fatal(err)
		}
		if got := current(); got[MemberRulesAnnotation] != value || got["example.com/keep"] != "true" {
			t.Fatalf("after applying %s: %v", value, got)
		}
	}
	if err := ApplyAPIExport(ctx, cl, base.DeepCopy(), nil); err != nil {
		t.Fatal(err)
	}
	if got := current(); got[MemberRulesAnnotation] != "" || got["example.com/keep"] != "true" {
		t.Fatalf("after the add-on stopped narrowing: %v", got)
	}
	if _, ok := current()[MemberRulesAnnotation]; ok {
		t.Fatal("the annotation is still there")
	}
}
