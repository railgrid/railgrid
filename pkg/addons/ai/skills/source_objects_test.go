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

package skills

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

func skill(name, document string, resources ...aiv1alpha1.SkillResource) aiv1alpha1.Skill {
	return aiv1alpha1.Skill{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: aiv1alpha1.SkillSpec{Document: document, Resources: resources}}
}

// A Skill object is a workspace package named after the object, its
// resources readable in pages.
func TestSkillSource(t *testing.T) {
	ctx := context.Background()
	source := NewSkillSource([]aiv1alpha1.Skill{
		skill("deploy", "---\nname: deploy\ndescription: Ship it\n---\nsteps", aiv1alpha1.SkillResource{Name: "docs/notes.md", Content: "abcdef"}),
		skill("broken", "no frontmatter"),
	})
	snapshot, err := Build(ctx, CatalogOptions{Sources: []Source{source}, Limits: Limits{MaxResourceRead: 4}})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Entries) != 1 || len(snapshot.Warnings) != 1 || snapshot.Warnings[0].Code != "invalid_skill" {
		t.Fatalf("entries %+v warnings %+v, want deploy and a warning for broken", snapshot.Entries, snapshot.Warnings)
	}
	entry, ok := snapshot.Find("workspace:deploy")
	if !ok || entry.PackagePath != "deploy" || !entry.Editable || !entry.Enabled || len(entry.Resources) != 1 || entry.Resources[0].Size != 6 {
		t.Fatalf("entry %+v", entry)
	}
	page, err := snapshot.ReadResource(ctx, entry.QualifiedName, "docs/notes.md", ResourceReadOptions{Offset: 1})
	if err != nil || string(page.Content) != "bcde" || !page.Truncated || page.NextOffset != 5 {
		t.Fatalf("page %+v: %v", page, err)
	}
	if _, err := source.ReadResource(ctx, "deploy", "missing", ResourceReadOptions{}); !errors.Is(err, ErrResourceNotFound) {
		t.Errorf("missing resource: %v", err)
	}
}

// A workspace Skill is off for an owner until that owner turns it on, for
// the content it turned on; a bundled one is on until turned off.
func TestActivation(t *testing.T) {
	ctx := context.Background()
	document := "---\nname: deploy\ndescription: Ship it\n---\nsteps"
	workspace := NewSkillSource([]aiv1alpha1.Skill{skill("deploy", document), skill("other", "---\nname: other\ndescription: Other\n---\nx")})
	bundled, err := NewBundledSource(fstest.MapFS{"summary/SKILL.md": {Data: []byte("---\nname: summary\ndescription: Sum up\n---\nbody")}})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseSkill([]byte(document), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	version := digestBytes([]byte(parsed.Content))

	optIn, err := NewOptInSource(workspace, map[string]Activation{"deploy": {Enabled: true, Version: version}}, false)
	if err != nil {
		t.Fatal(err)
	}
	optOut, err := NewActivationSource(bundled, map[string]Activation{}, false)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := Build(ctx, CatalogOptions{Sources: []Source{optIn, optOut}})
	if err != nil {
		t.Fatal(err)
	}
	enabled := map[string]bool{}
	for _, entry := range snapshot.Entries {
		enabled[entry.QualifiedName] = entry.Enabled
	}
	if want := map[string]bool{"system:summary": true, "workspace:deploy": true, "workspace:other": false}; len(enabled) != 3 ||
		enabled["system:summary"] != want["system:summary"] || enabled["workspace:deploy"] != want["workspace:deploy"] || enabled["workspace:other"] != want["workspace:other"] {
		t.Errorf("enabled %v, want %v", enabled, want)
	}
	if got := snapshot.EnabledOnly(); len(got.Entries) != 2 {
		t.Errorf("enabled-only %+v", got.Entries)
	}

	// The Skill changed after it was turned on: it is off, and says why.
	changed := NewSkillSource([]aiv1alpha1.Skill{skill("deploy", "---\nname: deploy\ndescription: Ship it\n---\nnew steps")})
	optIn, err = NewOptInSource(changed, map[string]Activation{"deploy": {Enabled: true, Version: version}}, false)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err = Build(ctx, CatalogOptions{Sources: []Source{optIn}})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Entries[0].Enabled || len(snapshot.Warnings) != 1 || snapshot.Warnings[0].Code != "activation_stale" || snapshot.Warnings[0].Scope != ScopeWorkspace {
		t.Errorf("stale activation: %+v %+v", snapshot.Entries[0], snapshot.Warnings)
	}

	if _, err := NewOptInSource(bundled, nil, false); err == nil {
		t.Error("an opt-in system source was accepted")
	}
	if _, err := NewActivationSource(workspace, nil, false); err == nil {
		t.Error("an opt-out workspace source was accepted")
	}
}
