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
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
)

func TestSkillsProgressiveCatalogSelectionAndSecurity(t *testing.T) {
	ctx := context.Background()
	sysFS := fstest.MapFS{
		"sys-guide/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: sys-guide\ndescription: Platform guide.\n---\nSystem skill full body.\n"),
		},
		"sys-guide/ref.md": &fstest.MapFile{
			Data: []byte("system resource body"),
		},
	}

	reader := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithObjects(
		&aiv1alpha1.Skill{
			ObjectMeta: metav1.ObjectMeta{Name: "deploy"},
			Spec: aiv1alpha1.SkillSpec{
				Document: "---\nname: deploy\ndescription: Deploy safely.\n---\nDeploy full instructions only when loaded.\n",
				Resources: []aiv1alpha1.SkillResource{
					{Name: "checklist.md", Content: "check-1\ncheck-2"},
				},
			},
		},
		&aiv1alpha1.Skill{
			ObjectMeta: metav1.ObjectMeta{Name: "plain"},
			Spec: aiv1alpha1.SkillSpec{
				Document: "Plain guidance without frontmatter.",
				Resources: []aiv1alpha1.SkillResource{
					{Name: "notes.txt", Content: "plain notes"},
				},
			},
		},
		&aiv1alpha1.Skill{
			ObjectMeta: metav1.ObjectMeta{Name: "authority"},
			Spec: aiv1alpha1.SkillSpec{
				Document: "---\nname: authority\ndescription: Grants role.\ncontext: global\n---\nShould never load.\n",
			},
		},
		&aiv1alpha1.Skill{
			ObjectMeta: metav1.ObjectMeta{Name: "unconfigured"},
			Spec: aiv1alpha1.SkillSpec{
				Document: "---\nname: unconfigured\ndescription: Secret unconfigured skill.\n---\nShould not be selectable.\n",
			},
		},
	).Build()

	set, err := Skills{
		Reader:      reader,
		Names:       []string{"deploy", "plain", "authority"},
		SystemFS:    sysFS,
		Progressive: true,
		Selected:    []string{"workspace:deploy", "deploy", "unconfigured", "authority"},
	}.Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(set.Instructions) != 1 {
		t.Fatalf("expected 1 instruction block, got %d", len(set.Instructions))
	}
	instr := set.Instructions[0]

	// Selected workspace skill is injected inline (and deduplicated once).
	if count := strings.Count(instr, `<selected_skill id="workspace:deploy"`); count != 1 {
		t.Fatalf("expected workspace:deploy selected once, count=%d in:\n%s", count, instr)
	}
	if !strings.Contains(instr, "Deploy full instructions only when loaded.") {
		t.Fatalf("missing selected skill instructions:\n%s", instr)
	}
	// Unselected progressive skills appear as metadata only, not inline bodies.
	if !strings.Contains(instr, "- workspace:plain (plain):") {
		t.Fatalf("missing fallback plain skill in catalog:\n%s", instr)
	}
	if strings.Contains(instr, "Plain guidance without frontmatter.") {
		t.Fatalf("unselected plain skill body should not be inline in prompt:\n%s", instr)
	}
	if !strings.Contains(instr, "- system:sys-guide (sys-guide): Platform guide. [files: ref.md]") {
		t.Fatalf("missing system skill in catalog:\n%s", instr)
	}
	if strings.Contains(instr, "System skill full body.") {
		t.Fatalf("unselected system skill body should not be inline in prompt:\n%s", instr)
	}
	// Authority-bearing and unconfigured skills are refused.
	if strings.Contains(instr, "Should never load.") || strings.Contains(instr, "authority (authority)") {
		t.Fatalf("authority-bearing skill must be excluded:\n%s", instr)
	}
	if !strings.Contains(instr, `Requested skill "authority" is not available`) {
		t.Fatalf("expected unavailable note for authority skill:\n%s", instr)
	}
	if strings.Contains(instr, "Should not be selectable.") || !strings.Contains(instr, `Requested skill "unconfigured" is not available`) {
		t.Fatalf("unconfigured skill must not load:\n%s", instr)
	}

	var loadTool, resTool *Tool
	for i := range set.Tools {
		switch set.Tools[i].Name {
		case "load_skill":
			loadTool = &set.Tools[i]
		case "read_skill_resource":
			resTool = &set.Tools[i]
		}
	}
	if loadTool == nil || resTool == nil {
		t.Fatalf("expected load_skill and read_skill_resource tools, got %+v", set.Tools)
	}

	// load_skill loads fallback workspace skill, system skill, and refuses unconfigured skill.
	raw, err := loadTool.Exec(ctx, json.RawMessage(`{"id":"workspace:plain"}`))
	if err != nil {
		t.Fatalf("load_skill plain: %v", err)
	}
	if !strings.Contains(raw, "Plain guidance without frontmatter.") {
		t.Fatalf("unexpected load_skill plain output: %s", raw)
	}
	raw, err = loadTool.Exec(ctx, json.RawMessage(`{"id":"system:sys-guide"}`))
	if err != nil {
		t.Fatalf("load_skill system: %v", err)
	}
	if !strings.Contains(raw, "System skill full body.") {
		t.Fatalf("unexpected load_skill system output: %s", raw)
	}
	if _, err := loadTool.Exec(ctx, json.RawMessage(`{"id":"unconfigured"}`)); err == nil {
		t.Fatalf("expected load_skill to refuse unconfigured skill")
	}

	// read_skill_resource works for both workspace fallback and system skills.
	resOut, err := resTool.Exec(ctx, json.RawMessage(`{"skill":"workspace:plain","path":"notes.txt"}`))
	if err != nil || resOut != "plain notes" {
		t.Fatalf("read_skill_resource plain: out=%q err=%v", resOut, err)
	}
	resOut, err = resTool.Exec(ctx, json.RawMessage(`{"skill":"system:sys-guide","path":"ref.md"}`))
	if err != nil || resOut != "system resource body" {
		t.Fatalf("read_skill_resource system: out=%q err=%v", resOut, err)
	}
}

func TestSkillsProgressiveLimits(t *testing.T) {
	ctx := context.Background()
	names := make([]string, 0, 10)
	objs := make([]*aiv1alpha1.Skill, 0, 10)
	builder := fake.NewClientBuilder().WithScheme(aischeme.NewScheme())
	for i := range 10 {
		name := fmt.Sprintf("skill-%02d", i)
		names = append(names, name)
		objs = append(objs, &aiv1alpha1.Skill{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: aiv1alpha1.SkillSpec{
				Document: fmt.Sprintf("---\nname: %s\ndescription: Skill %d.\n---\nBody %d.\n", name, i, i),
			},
		})
	}
	for _, o := range objs {
		builder = builder.WithObjects(o)
	}
	reader := builder.Build()

	// >8 configured skills is allowed in Progressive mode.
	if _, err := (Skills{Reader: reader, Names: names, Progressive: true}).Open(ctx, TurnInfo{}); err != nil {
		t.Fatalf("expected >8 configured Names in Progressive mode to succeed: %v", err)
	}
	// >8 distinct Selected skills is rejected.
	if _, err := (Skills{Reader: reader, Names: names, Progressive: true, Selected: names[:9]}).Open(ctx, TurnInfo{}); err == nil {
		t.Fatalf("expected >8 Selected skills to fail")
	}
}
