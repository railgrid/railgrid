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
	"slices"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

func document(name, description string, tags ...string) string {
	out := "---\nname: " + name + "\ndescription: " + description + "\n"
	if len(tags) > 0 {
		out += "tags: [" + strings.Join(tags, ", ") + "]\n"
	}
	return out + "---\n# " + name + " guide\n\nBody of " + name + ".\n"
}

func shared(name string, def aiv1alpha1.SkillDefault, tags ...string) *aiv1alpha1.SharedSkill {
	return &aiv1alpha1.SharedSkill{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: aiv1alpha1.SharedSkillSpec{
		Document: document(name, "Platform skill "+name+".", tags...), Default: def,
		Resources: []aiv1alpha1.SkillResource{{Name: "reference/more.md", Content: "more of " + name}},
	}}
}

func own(name string, tags ...string) *aiv1alpha1.Skill {
	return &aiv1alpha1.Skill{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: aiv1alpha1.SkillSpec{Document: document(name, "Workspace skill "+name+".", tags...)}}
}

func settings(overrides ...aiv1alpha1.SkillOverride) *aiv1alpha1.SkillSettings {
	return &aiv1alpha1.SkillSettings{ObjectMeta: metav1.ObjectMeta{Name: aiv1alpha1.SkillSettingsName}, Spec: aiv1alpha1.SkillSettingsSpec{Overrides: overrides}}
}

func aiScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := aiv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func reader(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(aiScheme(t)).WithObjects(objects...).Build()
}

// addonSource is the bundled skills of one add-on, as a caller fetched them.
type addonSource struct {
	addon string
	docs  map[string]string
}

func (s addonSource) Scope() Scope { return ScopeAddon }

func (s addonSource) List(context.Context, int) (PackageList, error) {
	names := make([]string, 0, len(s.docs))
	for name := range s.docs {
		names = append(names, name)
	}
	slices.Sort(names)
	var list PackageList
	for _, name := range names {
		list.Packages = append(list.Packages, Package{Path: s.addon + "/" + name, SkillContent: []byte(s.docs[name])})
	}
	return list, nil
}

func (s addonSource) ReadResource(context.Context, string, string, ResourceReadOptions) (ResourceReadResult, error) {
	return ResourceReadResult{}, ErrResourceNotFound
}

func byID(snapshot Snapshot) map[string]Entry {
	out := make(map[string]Entry, len(snapshot.Entries))
	for _, entry := range snapshot.Entries {
		out[entry.QualifiedName] = entry
	}
	return out
}

// The catalog is the three sources, each skill at its source's default until
// the workspace's SkillSettings say otherwise.
func TestResolve(t *testing.T) {
	ctx := context.Background()
	objects := []client.Object{
		shared("build-app", "", "apps", "code"),
		shared("experimental", aiv1alpha1.SkillDefaultDisabled),
		own("deploy", "code"),
		// Its document names it differently: the id is still the Skill's.
		&aiv1alpha1.Skill{ObjectMeta: metav1.ObjectMeta{Name: "house-style"}, Spec: aiv1alpha1.SkillSpec{Document: document("humanizer", "Write like a person.", "writing")}},
	}
	slides := addonSource{addon: "worksuite", docs: map[string]string{"worksuite-slides": document("worksuite-slides", "Design decks.", "slides", "design")}}

	snapshot, err := Resolve(ctx, ResolveOptions{Reader: reader(t, objects...), AddonSources: []Source{slides}})
	if err != nil {
		t.Fatal(err)
	}
	got := byID(snapshot)
	for id, want := range map[string]struct {
		enabled bool
		source  string
		tags    []string
	}{
		"system:build-app":                 {true, SourcePlatform, []string{"apps", "code"}},
		"system:experimental":              {false, SourcePlatform, nil},
		"addon:worksuite/worksuite-slides": {true, SourceAddon, []string{"slides", "design"}},
		"workspace:deploy":                 {true, SourceUser, []string{"code"}},
		"workspace:house-style":            {true, SourceUser, []string{"writing"}},
	} {
		entry, ok := got[id]
		if !ok {
			t.Errorf("%s is not in the catalog %v", id, slices.Sorted(func(yield func(string) bool) {
				for id := range got {
					if !yield(id) {
						return
					}
				}
			}))
			continue
		}
		if entry.Enabled != want.enabled || entry.DefaultEnabled != want.enabled || entry.Source() != want.source || !slices.Equal(entry.Tags, want.tags) {
			t.Errorf("%s: enabled %v (default %v), source %s, tags %v; want %+v", id, entry.Enabled, entry.DefaultEnabled, entry.Source(), entry.Tags, want)
		}
	}
	if len(snapshot.Entries) != 5 {
		t.Errorf("%d entries, want 5", len(snapshot.Entries))
	}
	if entry, err := snapshot.Get("humanizer"); err != nil || entry.QualifiedName != "workspace:house-style" {
		t.Errorf("the document's name finds %q, %v", entry.QualifiedName, err)
	}
	if read, err := snapshot.ReadResource(ctx, "system:build-app", "reference/more.md", ResourceReadOptions{}); err != nil || string(read.Content) != "more of build-app" {
		t.Errorf("a platform skill's file: %q, %v", read.Content, err)
	}

	// The workspace turns one of each on or off; an add-on's skill is named
	// by an alias too, and an id naming nothing is ignored.
	objects = append(objects, settings(
		aiv1alpha1.SkillOverride{ID: "system:build-app", Enabled: false},
		aiv1alpha1.SkillOverride{ID: "system:experimental", Enabled: true},
		aiv1alpha1.SkillOverride{ID: "addon:worksuite-slides", Enabled: false},
		aiv1alpha1.SkillOverride{ID: "workspace:deploy", Enabled: false},
		aiv1alpha1.SkillOverride{ID: "workspace:gone", Enabled: false},
	))
	overridden, err := Resolve(ctx, ResolveOptions{Reader: reader(t, objects...), AddonSources: []Source{slides}})
	if err != nil {
		t.Fatal(err)
	}
	got = byID(overridden)
	for id, enabled := range map[string]bool{
		"system:build-app": false, "system:experimental": true, "addon:worksuite/worksuite-slides": false,
		"workspace:deploy": false, "workspace:house-style": true,
	} {
		if got[id].Enabled != enabled {
			t.Errorf("%s enabled %v with the overrides, want %v", id, got[id].Enabled, enabled)
		}
	}
	if !got["system:build-app"].DefaultEnabled || got["system:experimental"].DefaultEnabled {
		t.Error("an override changed a skill's default")
	}
	if overridden.CatalogDigest == snapshot.CatalogDigest {
		t.Error("the overrides did not change the catalog's digest")
	}
	// The overrides that name a skill are told with it, as written.
	if names := got["addon:worksuite/worksuite-slides"].Overrides; !slices.Equal(names, []string{"addon:worksuite-slides"}) {
		t.Errorf("the add-on skill's overrides = %v, want the alias it was turned off by", names)
	}
	if names := got["workspace:house-style"].Overrides; len(names) != 0 {
		t.Errorf("a skill nothing overrides has overrides %v", names)
	}
	if on := overridden.EnabledOnly(); len(on.Entries) != 2 {
		t.Errorf("%d skills on, want 2", len(on.Entries))
	}
}

// What the reader may not read, or a workspace does not serve, is a warning.
func TestResolveWithoutTheNewKinds(t *testing.T) {
	denied := interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*aiv1alpha1.SharedSkillList); ok {
				return apierrors.NewForbidden(schema.GroupResource{Group: aiv1alpha1.GroupName, Resource: "sharedskills"}, "", nil)
			}
			return c.List(ctx, list, opts...)
		},
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*aiv1alpha1.SkillSettings); ok {
				return apierrors.NewNotFound(schema.GroupResource{Group: aiv1alpha1.GroupName, Resource: "skillsettings"}, key.Name)
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}
	c := fake.NewClientBuilder().WithScheme(aiScheme(t)).WithObjects(own("deploy")).WithInterceptorFuncs(denied).Build()
	snapshot, err := Resolve(context.Background(), ResolveOptions{Reader: c})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Entries) != 1 || !snapshot.Entries[0].Enabled {
		t.Errorf("entries %+v, want the workspace's one skill, on", snapshot.Entries)
	}
	if len(snapshot.Warnings) != 1 || snapshot.Warnings[0].Code != "shared_skills_unavailable" {
		t.Errorf("warnings %+v, want the platform's skills unavailable", snapshot.Warnings)
	}
	if _, err := Resolve(context.Background(), ResolveOptions{}); err == nil {
		t.Error("resolved without a reader")
	}

	// A reader refused the settings is refused the catalog: at the defaults
	// it would be handed the skills the workspace turned off.
	refused := interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*aiv1alpha1.SkillSettings); ok {
				return apierrors.NewForbidden(schema.GroupResource{Group: aiv1alpha1.GroupName, Resource: "skillsettings"}, key.Name, nil)
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}
	c = fake.NewClientBuilder().WithScheme(aiScheme(t)).WithObjects(own("deploy")).WithInterceptorFuncs(refused).Build()
	if _, err := Resolve(context.Background(), ResolveOptions{Reader: c}); !apierrors.IsForbidden(err) {
		t.Errorf("resolved without the settings: %v, want forbidden", err)
	}
}

// An owner inside the workspace layers its activations; what the workspace
// has off it is not offered.
func TestResolveLayer(t *testing.T) {
	objects := []client.Object{
		shared("build-app", ""), shared("grill-me", ""), shared("experimental", aiv1alpha1.SkillDefaultDisabled), shared("opt-in", aiv1alpha1.SkillDefaultDisabled),
		own("deploy"), own("review"), own("banned"),
		settings(
			aiv1alpha1.SkillOverride{ID: "workspace:banned", Enabled: false},
			aiv1alpha1.SkillOverride{ID: "system:opt-in", Enabled: true},
		),
	}
	layer := func(platform, workspace Source) (Source, Source, error) {
		platform, err := NewActivationSource(platform, map[string]Activation{"grill-me": {Enabled: false}}, false)
		if err != nil {
			return nil, nil, err
		}
		workspace, err = NewOptInSource(workspace, map[string]Activation{"deploy": {Enabled: true}, "banned": {Enabled: true}}, false)
		return platform, workspace, err
	}
	snapshot, err := Resolve(context.Background(), ResolveOptions{Reader: reader(t, objects...), Layer: layer})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, entry := range snapshot.Entries {
		got[entry.QualifiedName] = entry.Enabled
	}
	want := map[string]bool{
		"system:build-app": true, "system:grill-me": false, "system:opt-in": true,
		"workspace:deploy": true, "workspace:review": false,
	}
	if len(got) != len(want) {
		t.Fatalf("catalog %v, want %v", got, want)
	}
	for id, enabled := range want {
		if on, ok := got[id]; !ok || on != enabled {
			t.Errorf("%s: listed %v, enabled %v; want enabled %v", id, ok, on, enabled)
		}
	}
	if _, err := snapshot.Get("workspace:banned"); err == nil {
		t.Error("a skill the workspace disabled is offered to its owner")
	}
}

// One SharedSkill larger than kcp's cache should carry is left out.
func TestSharedSkillTooLarge(t *testing.T) {
	large := shared("large", "")
	large.Spec.Resources = nil
	for i := 0; i < 17; i++ {
		large.Spec.Resources = append(large.Spec.Resources, aiv1alpha1.SkillResource{Name: "f" + string(rune('a'+i)) + ".md", Content: strings.Repeat("x", 64<<10)})
	}
	snapshot, err := Resolve(context.Background(), ResolveOptions{Reader: reader(t, large, shared("small", ""))})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Entries) != 1 || snapshot.Entries[0].QualifiedName != "system:small" {
		t.Errorf("entries %+v, want only the small one", snapshot.Entries)
	}
	if len(snapshot.Warnings) != 1 || snapshot.Warnings[0].Code != "shared_skill_too_large" {
		t.Errorf("warnings %+v", snapshot.Warnings)
	}
}

func TestTags(t *testing.T) {
	parsed, err := ParseSkill([]byte("---\nname: n\ndescription: d\ntags: [Writing, design, design, \"not a tag\", 7, ui]\n---\nbody"), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(parsed.Tags, []string{"writing", "design", "7", "ui"}) || parsed.DroppedTags != 1 {
		t.Errorf("tags %v, dropped %d", parsed.Tags, parsed.DroppedTags)
	}
	// Tags that are not a sequence never fail the skill.
	parsed, err = ParseSkill([]byte("---\nname: n\ndescription: d\ntags: writing\n---\nbody"), DefaultLimits())
	if err != nil || len(parsed.Tags) != 0 || parsed.DroppedTags != 1 {
		t.Errorf("a scalar tags field: %v, %d, %v", parsed.Tags, parsed.DroppedTags, err)
	}
	snapshot, err := Resolve(context.Background(), ResolveOptions{Reader: reader(t,
		&aiv1alpha1.Skill{ObjectMeta: metav1.ObjectMeta{Name: "odd"}, Spec: aiv1alpha1.SkillSpec{Document: "---\nname: odd\ndescription: d\ntags: [ok, \"no good\"]\n---\nbody"}},
	)})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Entries) != 1 || !slices.Equal(snapshot.Entries[0].Tags, []string{"ok"}) {
		t.Errorf("entries %+v", snapshot.Entries)
	}
	if len(snapshot.Warnings) != 1 || snapshot.Warnings[0].Code != "invalid_tag" {
		t.Errorf("warnings %+v, want the dropped tag", snapshot.Warnings)
	}
	many := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		many = append(many, "t"+string(rune('a'+i)))
	}
	if tags, dropped := NormalizeTags(many); len(tags) != MaxSkillTags || dropped != 4 {
		t.Errorf("%d tags, %d dropped", len(tags), dropped)
	}
}

func TestSearch(t *testing.T) {
	objects := []client.Object{
		shared("build-app", "", "apps", "code"),
		shared("humanizer", "", "writing"),
		shared("off", aiv1alpha1.SkillDefaultDisabled, "writing"),
		own("deploy", "code"),
		&aiv1alpha1.Skill{ObjectMeta: metav1.ObjectMeta{Name: "deck"}, Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: deck\ndescription: Make presentations.\ntags: [slides, design, writing]\n---\n# Narrative arc\n\nbody\n```\n# humanizer in code is no heading\n```\n",
		}},
	}
	snapshot, err := Resolve(context.Background(), ResolveOptions{Reader: reader(t, objects...)})
	if err != nil {
		t.Fatal(err)
	}
	ids := func(entries []Entry) []string {
		out := make([]string, 0, len(entries))
		for _, entry := range entries {
			out = append(out, entry.QualifiedName)
		}
		return out
	}
	for _, c := range []struct {
		name  string
		query string
		tags  []string
		limit int
		want  []string
	}{
		{"everything on", "", nil, 0, []string{"system:build-app", "system:humanizer", "workspace:deck", "workspace:deploy"}},
		{"capped", "", nil, 2, []string{"system:build-app", "system:humanizer"}},
		{"by tag, the disabled one left out", "", []string{"Writing"}, 0, []string{"system:humanizer", "workspace:deck"}},
		{"any of the tags", "", []string{"slides", "apps"}, 0, []string{"system:build-app", "workspace:deck"}},
		{"name beats description", "deploy app", nil, 0, []string{"workspace:deploy", "system:build-app"}},
		{"a tag is a keyword", "slides", nil, 0, []string{"workspace:deck"}},
		{"a heading", "narrative", nil, 0, []string{"workspace:deck"}},
		{"query within tags", "humanizer", []string{"writing"}, 0, []string{"system:humanizer"}},
		{"nothing", "kubernetes", nil, 0, []string{}},
	} {
		if got := ids(snapshot.Search(c.query, c.tags, c.limit)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A caller that holds only a dynamic client resolves through it.
func TestDynamicReader(t *testing.T) {
	scheme := aiScheme(t)
	client := dynamicfake.NewSimpleDynamicClient(scheme, shared("build-app", ""), own("deploy"))
	// Created through its resource: the fake would guess another plural for
	// the kind.
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(settings(aiv1alpha1.SkillOverride{ID: "workspace:deploy", Enabled: false}))
	if err != nil {
		t.Fatal(err)
	}
	raw := &unstructured.Unstructured{Object: object}
	raw.SetGroupVersionKind(aiv1alpha1.SchemeGroupVersion.WithKind("SkillSettings"))
	if _, err := client.Resource(aiv1alpha1.SchemeGroupVersion.WithResource("skillsettings")).Create(context.Background(), raw, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := Resolve(context.Background(), ResolveOptions{Reader: DynamicReader(client)})
	if err != nil {
		t.Fatal(err)
	}
	got := byID(snapshot)
	if len(got) != 2 || !got["system:build-app"].Enabled || got["workspace:deploy"].Enabled {
		t.Errorf("catalog %+v", snapshot.Entries)
	}
}

// An add-on skill's id is its add-on and its package, whatever its document
// names it and whatever another add-on ships: the workspace's override of it
// keeps naming it when a second add-on bundles a skill of the same name.
func TestResolveAddonIDsAreStable(t *testing.T) {
	ctx := context.Background()
	off := settings(aiv1alpha1.SkillOverride{ID: "addon:worksuite/slides", Enabled: false})
	worksuite := NewAddonSource("worksuite", map[string][]byte{"slides/SKILL.md": []byte(document("slides", "Decks."))}, nil)
	other := NewAddonSource("other", map[string][]byte{"x/SKILL.md": []byte(document("slides", "Also decks."))}, nil)
	for name, sources := range map[string][]Source{"alone": {worksuite}, "beside another add-on's skill of the same name": {worksuite, other}} {
		snapshot, err := Resolve(ctx, ResolveOptions{Reader: reader(t, off), AddonSources: sources})
		if err != nil {
			t.Fatal(err)
		}
		entry, err := snapshot.Get("addon:worksuite/slides")
		if err != nil || entry.QualifiedName != "addon:worksuite/slides" || entry.Enabled {
			t.Errorf("%s: addon:worksuite/slides = %q enabled %v, %v; want it by that id, off", name, entry.QualifiedName, entry.Enabled, err)
		}
	}
	both, err := Resolve(ctx, ResolveOptions{Reader: reader(t, off), AddonSources: []Source{worksuite, other}})
	if err != nil {
		t.Fatal(err)
	}
	if entry, err := both.Get("addon:other/x"); err != nil || !entry.Enabled {
		t.Errorf("the other add-on's skill = %#v, %v; want it on under its own id", entry, err)
	}
	// The name the two share names neither.
	if entry, err := both.Get("addon:slides"); err == nil {
		t.Errorf("addon:slides = %s, with two add-on skills of that name", entry.QualifiedName)
	}
}

// A skill's credit is read from its frontmatter, kept out of its content,
// and anything that is not one line of text or a web address is left out.
func TestAttribution(t *testing.T) {
	document := "---\nname: humanize\ndescription: Rewrite.\nlicense: MIT\nmetadata:\n  author: Siqi Chen\n  site: https://example.com/humanizer\n  source: https://github.com/blader/humanizer\n  changes: Trimmed.\n---\nBody.\n"
	parsed, err := ParseSkill([]byte(document), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	want := Attribution{Author: "Siqi Chen", License: "MIT", Source: "https://github.com/blader/humanizer", Changes: "Trimmed."}
	if parsed.Attribution == nil || *parsed.Attribution != want {
		t.Errorf("attribution %+v, want %+v", parsed.Attribution, want)
	}
	if strings.Contains(parsed.Content, "Siqi") {
		t.Errorf("the credit is in the content a model reads: %q", parsed.Content)
	}
	snapshot, err := Build(context.Background(), CatalogOptions{Sources: []Source{NewSkillSource([]aiv1alpha1.Skill{{
		ObjectMeta: metav1.ObjectMeta{Name: "humanize"}, Spec: aiv1alpha1.SkillSpec{Document: document},
	}})}})
	if err != nil || len(snapshot.Entries) != 1 || snapshot.Entries[0].Attribution == nil || *snapshot.Entries[0].Attribution != want {
		t.Fatalf("the catalog's entry: %+v, %v", snapshot.Entries, err)
	}

	for name, frontmatter := range map[string]string{
		"none":            "",
		"script address":  "metadata:\n  source: javascript:alert(1)\n",
		"two lines":       "metadata:\n  author: \"a\\nb\"\n",
		"metadata a list": "metadata: [a, b]\n",
		"license a map":   "license: {a: b}\n",
	} {
		parsed, err := ParseSkill([]byte("---\nname: x\ndescription: y\n"+frontmatter+"---\nBody.\n"), DefaultLimits())
		if err != nil || parsed.Attribution != nil {
			t.Errorf("%s: attribution %+v, %v; want none and no error", name, parsed.Attribution, err)
		}
	}
}
