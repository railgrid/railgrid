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

// Package skills is the skill catalog the add-ons share: parsing a SKILL.md,
// the sources a catalog is built from (files bundled with an add-on, the
// workspace's Skill objects), the activation that turns them on for one
// owner, and immutable snapshots with stable qualified IDs and digests.
//
// It models only bounded, declarative metadata and content. A skill is
// guidance, never authority: frontmatter that would grant some (context,
// agent, model) is refused when a document is parsed, and nothing here
// authorizes a source or decides what a turn may do.
package skills

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
)

// Scope is where a skill was loaded from. System entries are ordered before
// every other in a snapshot.
type Scope string

const (
	// ScopeSystem is skills the platform bundles: read-only.
	ScopeSystem Scope = "system"
	// ScopeAddon is skills bound add-ons bundle: read-only.
	ScopeAddon Scope = "addon"
	// ScopeProject is skills one project owns.
	ScopeProject Scope = "project"
	// ScopeWorkspace is the workspace's Skill objects.
	ScopeWorkspace Scope = "workspace"
)

// Limits bounds discovery, parsing, and resource materialization. Zero values
// are replaced with Defaults. Values above their corresponding hard maximum
// are clamped, so a caller cannot accidentally disable the safety limits.
type Limits struct {
	MaxPackages         int
	MaxWarnings         int
	MaxSkillBytes       int
	MaxAggregateBytes   int
	MaxResourceBytes    int
	MaxResourceCount    int
	MaxResourceRead     int
	MaxProjectFileCount int
}

const (
	DefaultMaxPackages         = 64
	DefaultMaxWarnings         = 64
	DefaultMaxSkillBytes       = 32 << 10
	DefaultMaxAggregateBytes   = 4 << 20
	DefaultMaxResourceBytes    = 64 << 10
	DefaultMaxResourceCount    = 256
	DefaultMaxResourceRead     = 64 << 10
	DefaultMaxProjectFileCount = 500

	HardMaxPackages         = 256
	HardMaxWarnings         = 256
	HardMaxSkillBytes       = 256 << 10
	HardMaxAggregateBytes   = 16 << 20
	HardMaxResourceBytes    = 1 << 20
	HardMaxResourceCount    = 1000
	HardMaxResourceRead     = 64 << 10
	HardMaxProjectFileCount = 500
)

// DefaultLimits returns the bounded defaults used by NewCatalog.
func DefaultLimits() Limits {
	return Limits{
		MaxPackages:         DefaultMaxPackages,
		MaxWarnings:         DefaultMaxWarnings,
		MaxSkillBytes:       DefaultMaxSkillBytes,
		MaxAggregateBytes:   DefaultMaxAggregateBytes,
		MaxResourceBytes:    DefaultMaxResourceBytes,
		MaxResourceCount:    DefaultMaxResourceCount,
		MaxResourceRead:     DefaultMaxResourceRead,
		MaxProjectFileCount: DefaultMaxProjectFileCount,
	}
}

func (l Limits) bounded() Limits {
	d := DefaultLimits()
	if l.MaxPackages <= 0 {
		l.MaxPackages = d.MaxPackages
	}
	if l.MaxWarnings <= 0 {
		l.MaxWarnings = d.MaxWarnings
	}
	if l.MaxSkillBytes <= 0 {
		l.MaxSkillBytes = d.MaxSkillBytes
	}
	if l.MaxAggregateBytes <= 0 {
		l.MaxAggregateBytes = d.MaxAggregateBytes
	}
	if l.MaxResourceBytes <= 0 {
		l.MaxResourceBytes = d.MaxResourceBytes
	}
	if l.MaxResourceCount <= 0 {
		l.MaxResourceCount = d.MaxResourceCount
	}
	if l.MaxResourceRead <= 0 {
		l.MaxResourceRead = d.MaxResourceRead
	}
	if l.MaxProjectFileCount <= 0 {
		l.MaxProjectFileCount = d.MaxProjectFileCount
	}
	if l.MaxPackages > HardMaxPackages {
		l.MaxPackages = HardMaxPackages
	}
	if l.MaxWarnings > HardMaxWarnings {
		l.MaxWarnings = HardMaxWarnings
	}
	if l.MaxSkillBytes > HardMaxSkillBytes {
		l.MaxSkillBytes = HardMaxSkillBytes
	}
	if l.MaxAggregateBytes > HardMaxAggregateBytes {
		l.MaxAggregateBytes = HardMaxAggregateBytes
	}
	if l.MaxResourceBytes > HardMaxResourceBytes {
		l.MaxResourceBytes = HardMaxResourceBytes
	}
	if l.MaxResourceCount > HardMaxResourceCount {
		l.MaxResourceCount = HardMaxResourceCount
	}
	if l.MaxResourceRead > HardMaxResourceRead {
		l.MaxResourceRead = HardMaxResourceRead
	}
	if l.MaxProjectFileCount > HardMaxProjectFileCount {
		l.MaxProjectFileCount = HardMaxProjectFileCount
	}
	return l
}

// Warning is a bounded, public-safe load warning. Paths are source-relative;
// no store roots or host paths are ever included.
type Warning struct {
	Scope       Scope  `json:"scope"`
	PackagePath string `json:"packagePath,omitempty"`
	Code        string `json:"code"`
	Message     string `json:"message"`
}

// ResourceRef describes a supporting resource before it is materialized into
// a snapshot. Path is relative to the containing skill package.
type ResourceRef struct {
	Path string `json:"path"`
	Size int64  `json:"size,omitempty"`
}

// Package is one source package. SkillContent is the raw SKILL.md document;
// resources are package-relative and contain no filesystem locators.
type Package struct {
	Path         string        `json:"path"`
	SkillContent []byte        `json:"-"`
	Resources    []ResourceRef `json:"resources,omitempty"`
	// Enabled is optional for sources that do not carry activation metadata.
	// EnabledSet distinguishes the absent (backwards-compatible enabled) state
	// from an explicit disabled package.
	Enabled    bool   `json:"enabled,omitempty"`
	EnabledSet bool   `json:"-"`
	Version    string `json:"version,omitempty"`
	// Digest is an immutable artifact digest a source declares. The sources
	// here leave it empty, and the catalog computes the entry's digest.
	Digest string `json:"-"`
}

// PackageList is returned by a Source. Warnings are already source-relative
// and are merged into the catalog warning budget.
type PackageList struct {
	Packages  []Package
	Warnings  []Warning
	Truncated bool
}

// ResourceReadOptions bounds one supporting-resource read. Offset and Limit
// are bytes, not runes. A zero Limit uses the catalog default.
type ResourceReadOptions struct {
	Offset int64
	Limit  int
}

// ResourceReadResult is a public-safe, paginated resource response. Content is
// copied for each call and can therefore not mutate the immutable snapshot.
type ResourceReadResult struct {
	Path       string `json:"path"`
	Content    []byte `json:"content,omitempty"`
	Size       int64  `json:"size"`
	Offset     int64  `json:"offset"`
	NextOffset int64  `json:"nextOffset,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// Resource is immutable metadata for one supporting resource.
type Resource struct {
	Path   string `json:"path"`
	Size   int64  `json:"size,omitempty"`
	Digest string `json:"sha256,omitempty"`
}

// Entry is one parsed skill in a Snapshot. PackagePath is relative to the
// source root. QualifiedName is stable and is the lookup key when names
// collide across system/project scopes (or within one scope).
type Entry struct {
	Name          string `json:"name"`
	QualifiedName string `json:"qualifiedName"`
	Description   string `json:"description"`
	// Tags say what the skill is about, from its frontmatter.
	Tags []string `json:"tags,omitempty"`
	// Attribution is who the skill is by and on what terms, from its
	// frontmatter: a credit to show, not instructions.
	Attribution *Attribution `json:"attribution,omitempty"`
	Scope       Scope        `json:"scope"`
	PackagePath string       `json:"packagePath"`
	PackageName string       `json:"packageName,omitempty"`
	Enabled     bool         `json:"enabled"`
	// DefaultEnabled is Enabled before an owner's overrides (Resolve's
	// SkillSettings): what removing the override returns the skill to.
	DefaultEnabled bool `json:"defaultEnabled"`
	// Overrides are the ids of the owner's overrides that name the skill,
	// as written: its qualified id, or an alias of it. Removing them returns
	// the skill to DefaultEnabled.
	Overrides     []string   `json:"overrides,omitempty"`
	Editable      bool       `json:"editable"`
	Version       string     `json:"version,omitempty"`
	Content       string     `json:"content"`
	ContentDigest string     `json:"contentSha256"`
	Digest        string     `json:"sha256"`
	Resources     []Resource `json:"resources,omitempty"`
}

// The sources a workspace's people know a skill by.
const (
	SourcePlatform = "platform"
	SourceAddon    = "addon"
	SourceUser     = "user"
	SourceProject  = "project"
)

// Source is where the skill comes from, as the console and the tools name
// it: the platform's, a bound add-on's, the workspace's own ("user"), or a
// project's.
func (e Entry) Source() string {
	switch e.Scope {
	case ScopeAddon:
		return SourceAddon
	case ScopeWorkspace:
		return SourceUser
	case ScopeProject:
		return SourceProject
	default:
		return SourcePlatform
	}
}

// ResourcePaths is the paths of the skill's files.
func (e Entry) ResourcePaths() []string {
	paths := make([]string, 0, len(e.Resources))
	for _, resource := range e.Resources {
		paths = append(paths, resource.Path)
	}
	return paths
}

// Snapshot is an immutable catalog result. Catalog.Load returns a deep copy;
// callers can safely retain or mutate their copy without changing subsequent
// snapshots. The unexported maps back resource reads with copied bytes.
type Snapshot struct {
	Entries        []Entry   `json:"entries"`
	Warnings       []Warning `json:"warnings,omitempty"`
	CatalogDigest  string    `json:"catalogSha256"`
	ContentDigest  string    `json:"contentSha256"`
	ResourceDigest string    `json:"resourceSha256"`

	resources       map[string]map[string]snapshotResource
	byName          map[string]int
	maxResourceRead int
}

type snapshotResource struct {
	data []byte
	size int64
}

// Source loads source-relative skill packages and bounded supporting
// resources. Implementations must never expose host paths through Package or
// Warning values.
type Source interface {
	Scope() Scope
	List(context.Context, int) (PackageList, error)
	ReadResource(context.Context, string, string, ResourceReadOptions) (ResourceReadResult, error)
}

// Catalog combines one or more bounded sources into deterministic snapshots.
type Catalog struct {
	sources   []Source
	limits    Limits
	objectIDs bool
}

// CatalogOptions configures a catalog. Sources are sorted by Scope and then by
// their deterministic package order; callers should generally provide one
// system and one project source.
type CatalogOptions struct {
	Sources []Source
	Limits  Limits
	// ObjectIDs identifies the entries of the system and workspace scopes by
	// package path, the name of the object each is kept in
	// ("workspace:<Skill name>", "system:<SharedSkill name>"), not by the
	// name in the document: an id an owner's settings can keep naming
	// whatever the document says. Resolve sets it.
	ObjectIDs bool
}

var (
	// ErrSkillNotFound is returned when a snapshot lookup does not resolve a
	// name or qualified name.
	ErrSkillNotFound = errors.New("skill not found")
	// ErrResourceNotFound is returned for an unknown package-relative resource.
	ErrResourceNotFound = errors.New("skill resource not found")
)

// NewCatalog validates and returns a read-only catalog configuration.
func NewCatalog(opts CatalogOptions) (*Catalog, error) {
	limits := opts.Limits.bounded()
	sources := append([]Source(nil), opts.Sources...)
	for _, source := range sources {
		if source == nil {
			return nil, errors.New("skill source cannot be nil")
		}
		if source.Scope() != ScopeSystem && source.Scope() != ScopeAddon && source.Scope() != ScopeProject && source.Scope() != ScopeWorkspace {
			return nil, fmt.Errorf("unsupported skill source scope %q", source.Scope())
		}
	}
	sort.SliceStable(sources, func(i, j int) bool {
		return scopeRank(sources[i].Scope()) < scopeRank(sources[j].Scope())
	})
	return &Catalog{sources: sources, limits: limits, objectIDs: opts.ObjectIDs}, nil
}

func scopeRank(scope Scope) int {
	switch scope {
	case ScopeSystem:
		return 0
	case ScopeAddon:
		return 1
	case ScopeProject:
		return 2
	default:
		return 3
	}
}

func cloneWarnings(in []Warning) []Warning {
	return append([]Warning(nil), in...)
}

func cloneResources(in []Resource) []Resource {
	return append([]Resource(nil), in...)
}

func cloneEntries(in []Entry) []Entry {
	out := make([]Entry, len(in))
	for i := range in {
		out[i] = in[i]
		out[i].Resources = cloneResources(in[i].Resources)
		out[i].Tags = append([]string(nil), in[i].Tags...)
		out[i].Attribution = in[i].Attribution.clone()
		out[i].Overrides = append([]string(nil), in[i].Overrides...)
	}
	return out
}

func (s Snapshot) clone() Snapshot {
	out := Snapshot{
		Entries:         cloneEntries(s.Entries),
		Warnings:        cloneWarnings(s.Warnings),
		CatalogDigest:   s.CatalogDigest,
		ContentDigest:   s.ContentDigest,
		ResourceDigest:  s.ResourceDigest,
		resources:       make(map[string]map[string]snapshotResource, len(s.resources)),
		byName:          make(map[string]int, len(s.byName)),
		maxResourceRead: s.maxResourceRead,
	}
	for name, index := range s.byName {
		out.byName[name] = index
	}
	for qualified, resources := range s.resources {
		copied := make(map[string]snapshotResource, len(resources))
		for path, resource := range resources {
			copied[path] = snapshotResource{data: append([]byte(nil), resource.data...), size: resource.size}
		}
		out.resources[qualified] = copied
	}
	return out
}

// EnabledOnly returns an immutable snapshot containing only packages that are
// active for model turns. Management callers should retain the full snapshot
// so disabled entries remain visible and editable through the project API.
func (s Snapshot) EnabledOnly() Snapshot {
	return s.filter(func(entry Entry) bool { return entry.Enabled })
}

// filter is a snapshot of the entries keep keeps, called once per entry in
// order, with digests of its own.
func (s Snapshot) filter(keep func(Entry) bool) Snapshot {
	out := Snapshot{Warnings: cloneWarnings(s.Warnings), maxResourceRead: s.maxResourceRead, resources: make(map[string]map[string]snapshotResource), byName: make(map[string]int)}
	kept := make(map[string]int)
	for _, entry := range s.Entries {
		if !keep(entry) {
			continue
		}
		index := len(out.Entries)
		entry.Resources = cloneResources(entry.Resources)
		entry.Tags = append([]string(nil), entry.Tags...)
		entry.Attribution = entry.Attribution.clone()
		out.Entries = append(out.Entries, entry)
		kept[entry.QualifiedName] = index
		if resources, ok := s.resources[entry.QualifiedName]; ok {
			copied := make(map[string]snapshotResource, len(resources))
			for resourcePath, resource := range resources {
				copied[resourcePath] = snapshotResource{data: append([]byte(nil), resource.data...), size: resource.size}
			}
			out.resources[entry.QualifiedName] = copied
		}
	}
	// The aliases are the ones the whole catalog has, for the entries kept:
	// leaving an entry out never hands its id, or a name it shared, to
	// another entry.
	for alias, index := range s.byName {
		if index < 0 || index >= len(s.Entries) {
			continue
		}
		if at, ok := kept[s.Entries[index].QualifiedName]; ok {
			out.byName[alias] = at
		}
	}
	computeSnapshotDigests(&out)
	return out
}

func cleanPublicPackagePath(raw string) (string, error) {
	return cleanRelative(raw, "package path")
}

// ValidatePackagePath validates a package-relative identity supplied by a
// management caller without exposing the internal path helper.
func ValidatePackagePath(raw string) (string, error) { return cleanPublicPackagePath(raw) }

func cleanPublicResourcePath(raw string) (string, error) {
	return cleanRelative(raw, "resource path")
}

// ValidateResourcePath validates a supporting-resource locator supplied by a
// management caller.
func ValidateResourcePath(raw string) (string, error) { return cleanPublicResourcePath(raw) }

func cleanRelative(raw, label string) (string, error) {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if raw == "" || raw == "." {
		return "", fmt.Errorf("%s cannot be empty", label)
	}
	if strings.HasPrefix(raw, "/") || strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("%s must be relative", label)
	}
	if len(raw) >= 2 && raw[1] == ':' {
		return "", fmt.Errorf("%s must be relative", label)
	}
	parts := strings.Split(raw, "/")
	for _, part := range parts {
		if part == ".." {
			return "", fmt.Errorf("%s cannot contain a %q segment", label, "..")
		}
		if part == "" {
			return "", fmt.Errorf("%s contains an empty segment", label)
		}
		if part == "." {
			return "", fmt.Errorf("%s is not clean", label)
		}
	}
	clean := path.Clean(raw)
	if clean == "" || clean == "." || clean != raw {
		return "", fmt.Errorf("%s is not clean", label)
	}
	return clean, nil
}

// Bounded applies default and hard catalog limits for source adapters.
func (l Limits) Bounded() Limits { return l.bounded() }
