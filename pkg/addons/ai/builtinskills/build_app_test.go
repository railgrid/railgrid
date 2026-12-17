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

package builtinskills

import (
	"context"
	"slices"
	"strings"
	"testing"

	aiskills "github.com/railgrid/railgrid/pkg/addons/ai/skills"
)

func TestBuildAppSkillParsesAsSystemSkill(t *testing.T) {
	source, err := aiskills.NewBundledSource(FS)
	if err != nil {
		t.Fatalf("NewBundledSource: %v", err)
	}
	snapshot, err := aiskills.Build(context.Background(), aiskills.CatalogOptions{
		Sources: []aiskills.Source{source},
	})
	if err != nil {
		t.Fatalf("skills.Build: %v", err)
	}
	entry, ok := snapshot.Find("system:build-app")
	if !ok {
		t.Fatalf("expected system:build-app in snapshot; entries=%d warnings=%+v", len(snapshot.Entries), snapshot.Warnings)
	}
	if entry.Scope != aiskills.ScopeSystem {
		t.Fatalf("expected ScopeSystem, got %q", entry.Scope)
	}
	if !entry.Enabled {
		t.Fatalf("expected system:build-app enabled by default")
	}
	if strings.TrimSpace(entry.Description) == "" || strings.TrimSpace(entry.Content) == "" {
		t.Fatalf("expected non-empty description and content for build-app")
	}
	var resources []string
	for _, r := range entry.Resources {
		resources = append(resources, r.Path)
	}
	for _, want := range []string{"templates.md", "sandbox-and-publishing.md"} {
		if !slices.Contains(resources, want) {
			t.Errorf("expected resource %q in build-app resources=%v", want, resources)
		}
	}
}
