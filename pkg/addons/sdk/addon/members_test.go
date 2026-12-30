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
	"net/http"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

func memberAnnotation(t *testing.T, a Addon) (string, bool) {
	t.Helper()
	files, err := a.Generate()
	if err != nil {
		t.Fatal(err)
	}
	export, err := install.LoadAPIExport(files)
	if err != nil {
		t.Fatal(err)
	}
	value, ok := export.GetAnnotations()[install.MemberRulesAnnotation]
	return value, ok
}

// MemberAccess reaches the export as the member rules annotation: absent
// when the add-on does not narrow, "[]" when it narrows to nothing, the rules
// otherwise.
func TestMemberAccessIsWrittenOnTheExport(t *testing.T) {
	a := endpointAddon(func(http.ResponseWriter, *http.Request, Call) {})
	if value, ok := memberAnnotation(t, a); ok {
		t.Errorf("an add-on without MemberAccess is annotated %q", value)
	}

	a.MemberAccess = &MemberAccess{}
	if value, _ := memberAnnotation(t, a); value != "[]" {
		t.Errorf("MemberAccess with no rules: %q", value)
	}

	a.MemberAccess = &MemberAccess{Rules: []MemberRule{
		{Resources: []string{"widgets"}, Verbs: []string{"get", "list"}},
		{Resources: []string{"widget-stats"}, Verbs: []string{"get"}, ResourceNames: []string{"x"}},
	}}
	value, _ := memberAnnotation(t, a)
	rules, err := install.ParseMemberRules(value)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 || rules[1].Resources[0] != "widget-stats" || rules[1].ResourceNames[0] != "x" {
		t.Errorf("rules: %+v", rules)
	}
}

func TestMemberAccessIsValidated(t *testing.T) {
	for name, rule := range map[string]MemberRule{
		"no verbs":          {Resources: []string{"widgets"}},
		"a wildcard":        {Resources: []string{"*"}, Verbs: []string{"get"}},
		"an unknown verb":   {Resources: []string{"widgets"}, Verbs: []string{"bind"}},
		"no resources":      {Verbs: []string{"get"}},
		"an upper-case one": {Resources: []string{"widgets"}, Verbs: []string{"List"}},
	} {
		a := endpointAddon(func(http.ResponseWriter, *http.Request, Call) {})
		a.MemberAccess = &MemberAccess{Rules: []MemberRule{rule}}
		if err := a.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A resource the add-on does not export is refused when its export is
	// generated.
	a := endpointAddon(func(http.ResponseWriter, *http.Request, Call) {})
	a.MemberAccess = &MemberAccess{Rules: []MemberRule{{Resources: []string{"gadgets"}, Verbs: []string{"get"}}}}
	if _, err := a.Generate(); err == nil {
		t.Error("a rule on a resource the add-on does not export was accepted")
	}
}
