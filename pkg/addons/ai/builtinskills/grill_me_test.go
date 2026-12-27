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
	"strings"
	"testing"

	aiskills "github.com/railgrid/railgrid/pkg/addons/ai/skills"
)

func TestGrillMeSkillReplacesProjectSummary(t *testing.T) {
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
	if _, ok := snapshot.Find("system:project-summary"); ok {
		t.Fatal("unexpected removed skill system:project-summary in snapshot")
	}
	entry, ok := snapshot.Find("system:grill-me")
	if !ok {
		t.Fatalf("expected system:grill-me in snapshot; entries=%d warnings=%+v", len(snapshot.Entries), snapshot.Warnings)
	}
	if entry.Scope != aiskills.ScopeSystem {
		t.Fatalf("expected ScopeSystem, got %q", entry.Scope)
	}
	if !entry.Enabled {
		t.Fatalf("expected system:grill-me enabled by default")
	}
	if strings.TrimSpace(entry.Description) == "" {
		t.Fatal("expected non-empty description for grill-me")
	}
	for _, want := range []string{"<GRILL_ME>", "ask_user", "ask_question", "AskUserQuestion", "(Recommended)", "</GRILL_ME>"} {
		if !strings.Contains(entry.Content, want) {
			t.Errorf("expected %q in system:grill-me content:\n%s", want, entry.Content)
		}
	}
}
