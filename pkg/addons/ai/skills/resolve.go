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
	"fmt"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

// ResolveOptions is what Resolve builds a workspace's catalog from.
type ResolveOptions struct {
	// Reader reads the workspace: its SharedSkills (the platform's, through
	// kcp's cache), its Skills and its SkillSettings. As whom is the
	// caller's: what the reader may not list is left out, with a warning.
	Reader client.Reader
	// AddonSources are the skills the workspace's bound add-ons bundle,
	// fetched by the caller. Resolve fair-shares its bundled budget over
	// them.
	AddonSources []Source
	// Layer, when set, is an owner inside the workspace (a project) putting
	// its own activations over the platform's and the workspace's skills: it
	// wraps the two sources, and its catalog is theirs as it turned them on
	// or off. What the workspace has off is then left out altogether: an
	// owner is not offered a skill its workspace disabled.
	Layer func(platform, workspace Source) (Source, Source, error)
	// Limits bounds the catalog. Zero MaxPackages means HardMaxPackages: a
	// workspace's catalog is the three sources together.
	Limits Limits
}

// Resolve is the one catalog of a workspace: every skill of the three
// sources (the platform's SharedSkills, the bound add-ons' bundled ones, the
// workspace's Skills), each with Enabled set from its source's default and
// the workspace's SkillSettings. A platform skill follows its
// spec.default; an add-on's and the workspace's own are on. Disabled entries
// are kept (the view shows them); callers that act use
// snapshot.EnabledOnly(). A missing, unbound or forbidden SharedSkill or
// Skill API is a warning, not an error, and so is a workspace that does not
// serve SkillSettings. A reader refused the SkillSettings is refused the
// catalog: it cannot be told which skills are off.
func Resolve(ctx context.Context, opts ResolveOptions) (Snapshot, error) {
	if opts.Reader == nil {
		return Snapshot{}, errors.New("resolving skills needs a reader of the workspace")
	}
	limits := opts.Limits
	if limits.MaxPackages <= 0 {
		limits.MaxPackages = HardMaxPackages
	}
	limits = limits.bounded()
	var warnings []Warning

	var shared aiv1alpha1.SharedSkillList
	if err := listObjects(ctx, opts.Reader, &shared, "SharedSkillList"); err != nil {
		if !unavailable(err) {
			return Snapshot{}, fmt.Errorf("listing the platform's skills: %w", err)
		}
		warnings = append(warnings, Warning{Scope: ScopeSystem, Code: "shared_skills_unavailable", Message: "the platform's skills could not be read"})
	}
	var own aiv1alpha1.SkillList
	if err := listObjects(ctx, opts.Reader, &own, "SkillList"); err != nil {
		if !unavailable(err) {
			return Snapshot{}, fmt.Errorf("listing the workspace's skills: %w", err)
		}
		warnings = append(warnings, Warning{Scope: ScopeWorkspace, Code: "skills_unavailable", Message: "the workspace's skills could not be read"})
	}
	overrides, err := readOverrides(ctx, opts.Reader)
	if err != nil {
		// A reader refused the settings cannot be told which skills the
		// workspace turned off, so it is told none: resolving them at their
		// defaults would hand it the ones that are off.
		if apierrors.IsForbidden(err) || !unavailable(err) {
			return Snapshot{}, fmt.Errorf("reading the workspace's skill settings: %w", err)
		}
		warnings = append(warnings, Warning{Scope: ScopeWorkspace, Code: "skill_settings_unavailable", Message: "the workspace does not serve skill settings; every skill is at its default"})
	}

	platform, workspace := newSharedSkillSource(shared.Items, opts.Layer == nil), NewSkillSource(own.Items)
	if opts.Layer != nil {
		if platform, workspace, err = opts.Layer(platform, workspace); err != nil {
			return Snapshot{}, err
		}
		if platform == nil || workspace == nil || platform.Scope() != ScopeSystem || workspace.Scope() != ScopeWorkspace {
			return Snapshot{}, errors.New("a skill layer must return the platform's and the workspace's sources")
		}
	}
	sources := []Source{platform}
	addonSources := make([]Source, 0, len(opts.AddonSources))
	for _, source := range opts.AddonSources {
		if source != nil {
			addonSources = append(addonSources, source)
		}
	}
	sources = append(sources, BoundSystemSources(ctx, addonSources, limits.MaxPackages/2, limits.MaxAggregateBytes/2)...)
	sources = append(sources, workspace)

	catalog, err := NewCatalog(CatalogOptions{Sources: sources, Limits: limits, ObjectIDs: true})
	if err != nil {
		return Snapshot{}, err
	}
	snapshot, err := catalog.Load(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot.Warnings = appendBoundedWarnings(snapshot.Warnings, warnings, limits.MaxWarnings)
	if opts.Layer == nil {
		snapshot.override(overrides)
		return snapshot, nil
	}
	// The workspace's verdict on each skill, which the layer does not see: a
	// platform skill's default, and the overrides.
	off := make(map[int]bool)
	for _, skill := range shared.Items {
		if skill.Spec.Default != aiv1alpha1.SkillDefaultDisabled {
			continue
		}
		for index, entry := range snapshot.Entries {
			if entry.Scope == ScopeSystem && entry.PackagePath == skill.Name {
				off[index] = true
			}
		}
	}
	for _, o := range overrides {
		if index, ok := snapshot.byName[strings.TrimSpace(o.ID)]; ok {
			off[index] = !o.Enabled
		}
	}
	index := -1
	return snapshot.filter(func(Entry) bool { index++; return !off[index] }), nil
}

// override sets Enabled of the entries overrides name, by qualified id or an
// alias of one, and brings the digests to it. An id that names no entry is
// ignored: the skill it was written for is gone.
func (s *Snapshot) override(overrides []aiv1alpha1.SkillOverride) {
	if len(overrides) == 0 {
		return
	}
	changed := false
	for _, o := range overrides {
		index, ok := s.byName[strings.TrimSpace(o.ID)]
		if !ok || index < 0 || index >= len(s.Entries) {
			continue
		}
		entry := &s.Entries[index]
		entry.Overrides = append(entry.Overrides, strings.TrimSpace(o.ID))
		if entry.Enabled == o.Enabled {
			continue
		}
		entry.Enabled = o.Enabled
		entry.Digest = digestEntry(*entry)
		changed = true
	}
	if changed {
		computeSnapshotDigests(s)
	}
}

// OverrideOf is what the workspace's SkillSettings says of the skill id
// names by its qualified id: whether it is on, and whether the settings say
// anything of it. It is for a caller that holds a skill the catalog does not
// carry (a Skill whose document the catalog refuses, or one past its
// bounds); every skill of a snapshot has its override applied already. No
// settings, or settings this reader may not read, say nothing.
func OverrideOf(ctx context.Context, reader client.Reader, id string) (enabled, set bool, err error) {
	overrides, err := readOverrides(ctx, reader)
	if err != nil {
		if unavailable(err) {
			return false, false, nil
		}
		return false, false, err
	}
	for _, o := range overrides {
		if strings.TrimSpace(o.ID) == id {
			enabled, set = o.Enabled, true
		}
	}
	return enabled, set, nil
}

// readOverrides is the overrides of the workspace's SkillSettings, none when
// it has no such object.
func readOverrides(ctx context.Context, reader client.Reader) ([]aiv1alpha1.SkillOverride, error) {
	key := types.NamespacedName{Name: aiv1alpha1.SkillSettingsName}
	var settings aiv1alpha1.SkillSettings
	err := reader.Get(ctx, key, &settings)
	if runtime.IsNotRegisteredError(err) {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(aiv1alpha1.SchemeGroupVersion.WithKind("SkillSettings"))
		if err = reader.Get(ctx, key, u); err == nil {
			err = runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &settings)
		}
	}
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return settings.Spec.Overrides, nil
}

// listObjects lists into a typed list of this group, through the reader's
// scheme when it knows the kind and as unstructured when it does not.
func listObjects(ctx context.Context, reader client.Reader, into client.ObjectList, kind string) error {
	err := reader.List(ctx, into)
	if !runtime.IsNotRegisteredError(err) {
		return err
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(aiv1alpha1.SchemeGroupVersion.WithKind(kind))
	if err := reader.List(ctx, list); err != nil {
		return err
	}
	return runtime.DefaultUnstructuredConverter.FromUnstructured(list.UnstructuredContent(), into)
}

// unavailable says a read failed because the API is not there for this
// reader: not served in the workspace (an ai add-on from before the kind, or
// not bound), or not the reader's to read.
func unavailable(err error) bool {
	return apierrors.IsNotFound(err) || apierrors.IsForbidden(err) || apierrors.IsMethodNotSupported(err) || meta.IsNoMatchError(err)
}

// Search ranks the enabled entries by keyword match over name, description,
// tags and markdown headings, best first. tags filters to the entries
// carrying any of them. An empty query with tags returns the tagged entries;
// both empty returns every enabled entry. limit caps the result; zero or
// less does not.
func (s Snapshot) Search(query string, tags []string, limit int) []Entry {
	wanted, _ := NormalizeTags(tags)
	terms := searchTerms(query)
	type scored struct {
		entry Entry
		score int
		order int
	}
	var matches []scored
	for index, entry := range s.Entries {
		if !entry.Enabled {
			continue
		}
		if len(wanted) > 0 && !carriesAny(entry.Tags, wanted) {
			continue
		}
		score := 0
		if len(terms) > 0 {
			if score = searchScore(entry, terms); score == 0 {
				continue
			}
		}
		matches = append(matches, scored{entry: entry, score: score, order: index})
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].order < matches[j].order
	})
	if limit > 0 && len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]Entry, 0, len(matches))
	for _, match := range matches {
		entry := match.entry
		entry.Resources = cloneResources(entry.Resources)
		entry.Tags = append([]string(nil), entry.Tags...)
		out = append(out, entry)
	}
	return out
}

func carriesAny(have, wanted []string) bool {
	for _, tag := range have {
		for _, want := range wanted {
			if tag == want {
				return true
			}
		}
	}
	return false
}

// searchTerms is the query's words, lowercased, each once, at most 16.
func searchTerms(query string) []string {
	fields := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r <= 127
	})
	seen := make(map[string]struct{}, len(fields))
	var terms []string
	for _, field := range fields {
		if _, dup := seen[field]; dup || len(terms) >= 16 {
			continue
		}
		seen[field] = struct{}{}
		terms = append(terms, field)
	}
	return terms
}

// searchScore is how well entry matches terms: a term in the name counts
// most, then a tag, the description, a heading of the instructions.
func searchScore(entry Entry, terms []string) int {
	name := strings.ToLower(entry.Name)
	description := strings.ToLower(entry.Description)
	headings := strings.ToLower(markdownHeadings(entry.Content))
	score := 0
	for _, term := range terms {
		switch {
		case name == term:
			score += 12
		case strings.Contains(name, term):
			score += 8
		}
		for _, tag := range entry.Tags {
			if tag == term {
				score += 8
				break
			}
		}
		if strings.Contains(description, term) {
			score += 3
		}
		if strings.Contains(headings, term) {
			score += 2
		}
	}
	return score
}

// markdownHeadings is the heading lines of a markdown document, outside
// fenced code.
func markdownHeadings(content string) string {
	var builder strings.Builder
	fenced := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced || !strings.HasPrefix(trimmed, "#") {
			continue
		}
		builder.WriteString(strings.TrimLeft(trimmed, "# "))
		builder.WriteByte('\n')
	}
	return builder.String()
}
