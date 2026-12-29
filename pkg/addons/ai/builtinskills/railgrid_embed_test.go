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

func TestRailgridEmbedSkillBundled(t *testing.T) {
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
	entry, ok := snapshot.Find("system:railgrid-embed")
	if !ok {
		t.Fatalf("expected system:railgrid-embed in snapshot; entries=%d warnings=%+v", len(snapshot.Entries), snapshot.Warnings)
	}
	if entry.Scope != aiskills.ScopeSystem || !entry.Enabled {
		t.Fatalf("expected enabled system skill, got scope=%q enabled=%t", entry.Scope, entry.Enabled)
	}
	if strings.TrimSpace(entry.Description) == "" {
		t.Fatal("expected non-empty description for railgrid-embed")
	}
	for _, want := range []string{"railgrid-embed.json", "@railgrid/embed"} {
		if !strings.Contains(entry.Content, want) {
			t.Errorf("expected %q in system:railgrid-embed content", want)
		}
	}
	wantPaths := map[string]bool{"manifest.md": false, "bridge.md": false}
	for _, r := range entry.Resources {
		if _, ok := wantPaths[r.Path]; ok {
			wantPaths[r.Path] = true
		}
	}
	for path, seen := range wantPaths {
		if !seen {
			t.Errorf("expected resource %q in system:railgrid-embed", path)
		}
	}
}
