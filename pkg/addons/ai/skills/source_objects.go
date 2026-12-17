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
	"fmt"
	"sort"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

// MaxSharedSkillBytes is how large one SharedSkill may be, its document and
// files together: what kcp's cache carries of it to every workspace. A
// larger one is left out of the catalog, with a warning.
const MaxSharedSkillBytes = 1 << 20

// NewSkillSource is a source of Skill objects, the workspace's skills: each
// is one package, whose path is the object's name and whose resources are
// the Skill's. The source copies what it is given; reading the objects, as
// whom, is the caller's.
func NewSkillSource(skills []aiv1alpha1.Skill) Source {
	source := &skillSource{scope: ScopeWorkspace, byName: make(map[string]objectSkill, len(skills)), limits: DefaultLimits()}
	for _, skill := range skills {
		source.add(skill.Name, objectSkill{spec: *skill.Spec.DeepCopy()})
	}
	sort.Strings(source.names)
	return source
}

// NewSharedSkillSource is a source of SharedSkill objects, the platform's
// skills as a workspace reads them: each is one system package, whose path is
// the object's name, on or off as its spec.default says. One larger than
// MaxSharedSkillBytes is left out, with a warning.
func NewSharedSkillSource(shared []aiv1alpha1.SharedSkill) Source {
	return newSharedSkillSource(shared, true)
}

// newSharedSkillSource leaves every package's Enabled to the catalog (on)
// when withDefault is false: an owner layering its own activations decides.
func newSharedSkillSource(shared []aiv1alpha1.SharedSkill, withDefault bool) Source {
	source := &skillSource{scope: ScopeSystem, byName: make(map[string]objectSkill, len(shared)), limits: DefaultLimits()}
	for _, skill := range shared {
		size := len(skill.Spec.Document)
		for _, resource := range skill.Spec.Resources {
			size += len(resource.Name) + len(resource.Content)
		}
		if size > MaxSharedSkillBytes {
			source.warnings = append(source.warnings, Warning{Scope: ScopeSystem, PackagePath: skill.Name, Code: "shared_skill_too_large", Message: "platform skill exceeds its size bound and is left out"})
			continue
		}
		object := objectSkill{spec: aiv1alpha1.SkillSpec{Document: skill.Spec.Document, Resources: append([]aiv1alpha1.SkillResource(nil), skill.Spec.Resources...)}}
		if withDefault {
			enabled := skill.Spec.Default != aiv1alpha1.SkillDefaultDisabled
			object.enabled = &enabled
		}
		source.add(skill.Name, object)
	}
	sort.Strings(source.names)
	return source
}

// objectSkill is one skill kept as an object: its document and files, and
// whether it is on where the object says so (nil leaves it to the catalog).
type objectSkill struct {
	spec    aiv1alpha1.SkillSpec
	enabled *bool
}

type skillSource struct {
	scope    Scope
	names    []string
	byName   map[string]objectSkill
	warnings []Warning
	limits   Limits
}

func (s *skillSource) add(name string, skill objectSkill) {
	if _, dup := s.byName[name]; dup {
		return
	}
	s.names = append(s.names, name)
	s.byName[name] = skill
}

func (s *skillSource) Scope() Scope { return s.scope }

func (s *skillSource) List(ctx context.Context, maxPackages int) (PackageList, error) {
	if err := ctx.Err(); err != nil {
		return PackageList{}, err
	}
	limit := maxPackages
	if limit <= 0 || limit > s.limits.MaxPackages {
		limit = s.limits.MaxPackages
	}
	list := PackageList{Warnings: append([]Warning(nil), s.warnings...)}
	for _, name := range s.names {
		if len(list.Packages) >= limit {
			list.Truncated = true
			break
		}
		if _, err := cleanPublicPackagePath(name); err != nil {
			list.Warnings = appendBoundedWarning(list.Warnings, Warning{Scope: s.scope, Code: "invalid_package_path", Message: "skill name is not a package identity"}, s.limits.MaxWarnings)
			continue
		}
		skill := s.byName[name]
		spec := skill.spec
		pkg := Package{Path: name, SkillContent: []byte(spec.Document)}
		if skill.enabled != nil {
			pkg.Enabled, pkg.EnabledSet = *skill.enabled, true
		}
		for _, resource := range spec.Resources {
			pkg.Resources = append(pkg.Resources, ResourceRef{Path: resource.Name, Size: int64(len(resource.Content))})
		}
		sort.Slice(pkg.Resources, func(i, j int) bool { return pkg.Resources[i].Path < pkg.Resources[j].Path })
		list.Packages = append(list.Packages, pkg)
	}
	return list, nil
}

func (s *skillSource) ReadResource(ctx context.Context, packagePath, resourcePath string, opts ResourceReadOptions) (ResourceReadResult, error) {
	if err := ctx.Err(); err != nil {
		return ResourceReadResult{}, err
	}
	resourcePath, err := cleanPublicResourcePath(resourcePath)
	if err != nil {
		return ResourceReadResult{}, err
	}
	if resourcePath == "SKILL.md" {
		return ResourceReadResult{}, fmt.Errorf("SKILL.md is not a supporting resource")
	}
	opts, err = boundedReadOptions(opts, s.limits.MaxResourceRead)
	if err != nil {
		return ResourceReadResult{}, err
	}
	skill, ok := s.byName[packagePath]
	if !ok {
		return ResourceReadResult{}, ErrResourceNotFound
	}
	spec := skill.spec
	for _, resource := range spec.Resources {
		if resource.Name != resourcePath {
			continue
		}
		data := []byte(resource.Content)
		size := int64(len(data))
		if opts.Offset > size {
			return ResourceReadResult{Path: resourcePath, Size: size, Offset: opts.Offset}, nil
		}
		end := min(size, opts.Offset+int64(opts.Limit))
		result := ResourceReadResult{Path: resourcePath, Content: append([]byte(nil), data[opts.Offset:end]...), Size: size, Offset: opts.Offset}
		if end < size {
			result.Truncated = true
			result.NextOffset = end
		}
		return result, nil
	}
	return ResourceReadResult{}, ErrResourceNotFound
}
