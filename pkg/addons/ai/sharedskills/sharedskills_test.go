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

package sharedskills

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/builtinskills"
	aiskills "github.com/railgrid/railgrid/pkg/addons/ai/skills"
)

// Every skill the add-on ships loads as a SharedSkill a catalog takes, with
// its files and tags.
func TestLoadShippedSkills(t *testing.T) {
	skills, err := Load(builtinskills.FS)
	if err != nil {
		t.Fatal(err)
	}
	if len(skills) != 10 {
		t.Fatalf("%d skills, want the 10 the add-on ships", len(skills))
	}
	for _, skill := range skills {
		parsed, err := aiskills.ParseSkill([]byte(skill.Spec.Document), aiskills.DefaultLimits())
		if err != nil {
			t.Errorf("%s: %v", skill.Name, err)
			continue
		}
		if parsed.Name != skill.Name {
			t.Errorf("%s names itself %q", skill.Name, parsed.Name)
		}
		if len(parsed.Tags) == 0 || parsed.DroppedTags != 0 {
			t.Errorf("%s: tags %v, %d dropped", skill.Name, parsed.Tags, parsed.DroppedTags)
		}
		if skill.Labels[SeededLabel] != "true" || skill.Spec.Default != aiv1alpha1.SkillDefaultEnabled {
			t.Errorf("%s: labels %v, default %q", skill.Name, skill.Labels, skill.Spec.Default)
		}
	}
	source := aiskills.NewSharedSkillSource(skills)
	snapshot, err := aiskills.Build(context.Background(), aiskills.CatalogOptions{Sources: []aiskills.Source{source}, ObjectIDs: true})
	if err != nil || len(snapshot.Entries) != len(skills) || len(snapshot.Warnings) != 0 {
		t.Fatalf("catalog of the shipped skills: %d entries, warnings %v, %v", len(snapshot.Entries), snapshot.Warnings, err)
	}
	entry, err := snapshot.Get("system:build-addon")
	if err != nil || len(entry.Resources) != 2 {
		t.Errorf("build-addon: %+v, %v", entry.Resources, err)
	}
}

func skillFiles(body string) fstest.MapFS {
	return fstest.MapFS{
		"notes/SKILL.md":          {Data: []byte("---\nname: notes\ndescription: Keep notes.\n---\n" + body)},
		"notes/reference/tips.md": {Data: []byte("tips")},
		"_shared/x.md":            {Data: []byte("not a skill")},
	}
}

// Seeding creates, then keeps a seeded skill in step with the binary while
// leaving an operator's default, and an operator's own skill, alone.
func TestSeed(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := aiv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	theirs := &aiv1alpha1.SharedSkill{ObjectMeta: metav1.ObjectMeta{Name: "notes"}, Spec: aiv1alpha1.SharedSkillSpec{Document: "theirs"}}
	client := dynamicfake.NewSimpleDynamicClient(scheme)

	read := func() aiv1alpha1.SharedSkill {
		t.Helper()
		got, err := client.Resource(GVR).Get(ctx, "notes", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var skill aiv1alpha1.SharedSkill
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(got.Object, &skill); err != nil {
			t.Fatal(err)
		}
		return skill
	}

	if count, err := Seed(ctx, client, skillFiles("first")); err != nil || count != 1 {
		t.Fatalf("seed: %d, %v", count, err)
	}
	skill := read()
	if skill.Labels[SeededLabel] != "true" || len(skill.Spec.Resources) != 1 || skill.Spec.Resources[0].Name != "reference/tips.md" || skill.Spec.Default != aiv1alpha1.SkillDefaultEnabled {
		t.Fatalf("seeded %+v", skill)
	}

	// An operator turns it off by default; the next release changes its text.
	current, _ := client.Resource(GVR).Get(ctx, "notes", metav1.GetOptions{})
	_ = unstructured.SetNestedField(current.Object, string(aiv1alpha1.SkillDefaultDisabled), "spec", "default")
	if _, err := client.Resource(GVR).Update(ctx, current, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Seed(ctx, client, skillFiles("second")); err != nil {
		t.Fatal(err)
	}
	if skill = read(); skill.Spec.Default != aiv1alpha1.SkillDefaultDisabled || skill.Spec.Document != "---\nname: notes\ndescription: Keep notes.\n---\nsecond" {
		t.Errorf("after an upgrade: default %q, document %q", skill.Spec.Default, skill.Spec.Document)
	}

	// One of that name init did not write is an operator's.
	if err := client.Resource(GVR).Delete(ctx, "notes", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	object, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(theirs)
	raw := &unstructured.Unstructured{Object: object}
	raw.SetAPIVersion(aiv1alpha1.SchemeGroupVersion.String())
	raw.SetKind("SharedSkill")
	if _, err := client.Resource(GVR).Create(ctx, raw, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Seed(ctx, client, skillFiles("third")); err != nil {
		t.Fatal(err)
	}
	if skill = read(); skill.Spec.Document != "theirs" {
		t.Errorf("an operator's skill was overwritten: %q", skill.Spec.Document)
	}

	if _, err := Load(fstest.MapFS{"bad/SKILL.md": {Data: []byte("no frontmatter")}}); err == nil {
		t.Error("a skill that does not parse loaded")
	}
}

// A skill a release no longer ships goes with it; an operator's own stays.
// A write that loses to another init's is tried again.
func TestSeedPrunesAndRetries(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := aiv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	client := dynamicfake.NewSimpleDynamicClient(scheme)
	names := func() string {
		t.Helper()
		list, err := client.Resource(GVR).List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, item := range list.Items {
			out = append(out, item.GetName())
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	two := skillFiles("first")
	two["dropped/SKILL.md"] = &fstest.MapFile{Data: []byte("---\nname: dropped\ndescription: Shipped once.\n---\nbody")}
	if count, err := Seed(ctx, client, two); err != nil || count != 2 {
		t.Fatalf("seed: %d, %v", count, err)
	}
	object, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&aiv1alpha1.SharedSkill{ObjectMeta: metav1.ObjectMeta{Name: "theirs"}, Spec: aiv1alpha1.SharedSkillSpec{Document: "theirs"}})
	raw := &unstructured.Unstructured{Object: object}
	raw.SetAPIVersion(aiv1alpha1.SchemeGroupVersion.String())
	raw.SetKind("SharedSkill")
	if _, err := client.Resource(GVR).Create(ctx, raw, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	// The next release ships one of the two, and its first write of it loses
	// to another init's.
	conflicts := 0
	client.PrependReactor("update", GVR.Resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		if conflicts++; conflicts == 1 {
			return true, nil, apierrors.NewConflict(GVR.GroupResource(), "notes", errors.New("written since it was read"))
		}
		return false, nil, nil
	})
	if count, err := Seed(ctx, client, skillFiles("second")); err != nil || count != 1 {
		t.Fatalf("seed of the next release: %d, %v", count, err)
	}
	if conflicts < 2 {
		t.Errorf("the update was tried %d times, want it tried again after the conflict", conflicts)
	}
	if got := names(); got != "notes,theirs" {
		t.Errorf("SharedSkills after the next release = %s, want the dropped one gone and the operator's kept", got)
	}
	got, err := client.Resource(GVR).Get(ctx, "notes", metav1.GetOptions{})
	if document, _, _ := unstructured.NestedString(got.Object, "spec", "document"); err != nil || !strings.HasSuffix(document, "second") {
		t.Errorf("notes after the retried update = %q, %v", document, err)
	}
}
