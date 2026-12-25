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

func TestBuildSkillAndLearnBuiltins(t *testing.T) {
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
	for _, w := range snapshot.Warnings {
		if w.PackagePath == "build-skill" || w.PackagePath == "learn" {
			t.Errorf("unexpected warning for %s: %+v", w.PackagePath, w)
		}
	}

	cases := []struct {
		id       string
		contains []string
	}{
		{
			id: "system:build-skill",
			contains: []string{
				"skills_search",
				"ai__validate_skill",
				"ai__create_skill",
				"ai__update_skill",
				"upsertResources",
				"ask_user",
			},
		},
		{
			id: "system:learn",
			contains: []string{
				"memory_save",
				"self_prompt_update",
				"ai__validate_skill",
				"ai__create_skill",
				"ai__update_skill",
				"ask_user",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			entry, ok := snapshot.Find(tc.id)
			if !ok {
				t.Fatalf("expected %s in snapshot; warnings=%+v", tc.id, snapshot.Warnings)
			}
			if entry.Scope != aiskills.ScopeSystem {
				t.Fatalf("expected ScopeSystem, got %q", entry.Scope)
			}
			if !entry.Enabled {
				t.Fatalf("expected %s enabled by default", tc.id)
			}
			if strings.TrimSpace(entry.Description) == "" {
				t.Fatalf("expected non-empty description for %s", tc.id)
			}
			for _, tag := range []string{"planning", "writing"} {
				if !slices.Contains(entry.Tags, tag) {
					t.Errorf("expected tag %q in %s tags=%v", tag, tc.id, entry.Tags)
				}
			}
			for _, want := range tc.contains {
				if !strings.Contains(entry.Content, want) {
					t.Errorf("expected %q in %s content", want, tc.id)
				}
			}
		})
	}
}
