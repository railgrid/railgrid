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

package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
)

func TestSkillsSystemFSAndWorkspaceSkills(t *testing.T) {
	sysFS := fstest.MapFS{
		"build-app/SKILL.md":     {Data: []byte("---\nname: build-app\ndescription: Build web apps.\n---\nFollow these app rules.")},
		"build-app/templates.md": {Data: []byte("Use simple-webapp or application.")},
	}

	ctx := context.Background()
	set, err := Skills{SystemFS: sysFS}.Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatalf("SystemFS Open: %v", err)
	}
	if len(set.Instructions) != 1 || !strings.Contains(set.Instructions[0], "system:build-app") || !strings.Contains(set.Instructions[0], "Build web apps.") {
		t.Fatalf("unexpected instructions: %+v", set.Instructions)
	}

	byName := map[string]Tool{}
	for _, tool := range set.Tools {
		byName[tool.Name] = tool
	}
	loadTool, ok := byName["load_skill"]
	if !ok {
		t.Fatalf("expected load_skill tool")
	}
	readTool, ok := byName["read_skill_resource"]
	if !ok {
		t.Fatalf("expected read_skill_resource tool")
	}

	for _, id := range []string{"system:build-app", "build-app"} {
		out, err := call(ctx, loadTool, "c1", `{"id":"`+id+`"}`)
		if err != nil {
			t.Fatalf("load_skill(%s): %v", id, err)
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("parse load_skill output: %v", err)
		}
		if parsed["instructions"] != "Follow these app rules." {
			t.Fatalf("unexpected instructions for %s: %v", id, parsed["instructions"])
		}

		res, err := call(ctx, readTool, "c2", `{"skill":"`+id+`","path":"templates.md"}`)
		if err != nil {
			t.Fatalf("read_skill_resource(%s): %v", id, err)
		}
		if res != "Use simple-webapp or application." {
			t.Fatalf("unexpected resource content: %q", res)
		}
	}

	// Combined workspace + system skills both work without collision.
	reader := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithObjects(
		&aiv1alpha1.Skill{
			ObjectMeta: metav1.ObjectMeta{Name: "deploy"},
			Spec: aiv1alpha1.SkillSpec{
				Document:  "---\nname: deploy\ndescription: Ship.\n---\nCheck CI first.",
				Resources: []aiv1alpha1.SkillResource{{Name: "checks.md", Content: "make verify"}},
			},
		},
	).Build()

	combined, err := Skills{Reader: reader, Names: []string{"deploy"}, SystemFS: sysFS}.Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatalf("combined Open: %v", err)
	}
	if !strings.Contains(combined.Instructions[0], `<skill name="deploy">`) || !strings.Contains(combined.Instructions[0], "system:build-app") {
		t.Fatalf("expected both workspace and system skills in prompt: %s", combined.Instructions[0])
	}
	var combinedRead Tool
	for _, tool := range combined.Tools {
		if tool.Name == "read_skill_resource" {
			combinedRead = tool
		}
	}
	if res, err := call(ctx, combinedRead, "c3", `{"skill":"deploy","path":"checks.md"}`); err != nil || res != "make verify" {
		t.Fatalf("workspace read_skill_resource: res=%q err=%v", res, err)
	}
	if res, err := call(ctx, combinedRead, "c4", `{"skill":"system:build-app","path":"templates.md"}`); err != nil || res != "Use simple-webapp or application." {
		t.Fatalf("system read_skill_resource in combined set: res=%q err=%v", res, err)
	}
}
