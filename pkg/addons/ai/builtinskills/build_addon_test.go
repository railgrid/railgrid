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

func TestBuildAddonSkillAndUIGuideAreEmbedded(t *testing.T) {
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
	entry, ok := snapshot.Find("system:build-addon")
	if !ok {
		t.Fatalf("expected system:build-addon in snapshot; entries=%d warnings=%+v", len(snapshot.Entries), snapshot.Warnings)
	}
	for _, stale := range []string{"request_addon(", "list_addon_requests", "bind_addon", "get_runtime_logs", "replace_file", "exec_command"} {
		if strings.Contains(entry.Content, stale) {
			t.Fatalf("build-addon SKILL.md should not mention obsolete %s", stale)
		}
	}
	for _, want := range []string{"ui-guide.md", "portal/src/agentkit", "request-development-addon", "addon.SVGLogo", "Tabs.vue", "permissionClaims"} {
		if !strings.Contains(entry.Content, want) {
			t.Errorf("expected %q in system:build-addon SKILL.md", want)
		}
	}

	raw, err := FS.ReadFile("build-addon/ui-guide.md")
	if err != nil {
		t.Fatalf("FS.ReadFile(build-addon/ui-guide.md): %v", err)
	}
	guide := string(raw)
	for _, want := range []string{
		"--color-surface-raised",
		"--color-border-subtle",
		"--color-border-default",
		".k-btn--ghost",
		"@portal/agentkit/agentClient",
		"@portal/portalkit/Tabs.vue",
		"@portal/portalkit/FirstRunGuide.vue",
		"addon.SVGLogo",
		"Spec.Logo",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("expected %q in build-addon/ui-guide.md", want)
		}
	}
}
