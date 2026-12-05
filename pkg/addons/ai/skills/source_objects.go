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

// NewSkillSource is a source of Skill objects, the workspace's skills: each
// is one package, whose path is the object's name and whose resources are
// the Skill's. The source copies what it is given; reading the objects, as
// whom, is the caller's.
func NewSkillSource(skills []aiv1alpha1.Skill) Source {
	source := &skillSource{byName: make(map[string]aiv1alpha1.SkillSpec, len(skills)), limits: DefaultLimits()}
	for _, skill := range skills {
		if _, dup := source.byName[skill.Name]; dup {
			continue
		}
		source.names = append(source.names, skill.Name)
		source.byName[skill.Name] = *skill.Spec.DeepCopy()
	}
	sort.Strings(source.names)
	return source
}

type skillSource struct {
	names  []string
	byName map[string]aiv1alpha1.SkillSpec
	limits Limits
}

func (s *skillSource) Scope() Scope { return ScopeWorkspace }

func (s *skillSource) List(ctx context.Context, maxPackages int) (PackageList, error) {
	if err := ctx.Err(); err != nil {
		return PackageList{}, err
	}
	limit := maxPackages
	if limit <= 0 || limit > s.limits.MaxPackages {
		limit = s.limits.MaxPackages
	}
	var list PackageList
	for _, name := range s.names {
		if len(list.Packages) >= limit {
			list.Truncated = true
			break
		}
		if _, err := cleanPublicPackagePath(name); err != nil {
			list.Warnings = appendBoundedWarning(list.Warnings, Warning{Scope: ScopeWorkspace, Code: "invalid_package_path", Message: "skill name is not a package identity"}, s.limits.MaxWarnings)
			continue
		}
		spec := s.byName[name]
		pkg := Package{Path: name, SkillContent: []byte(spec.Document)}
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
	spec, ok := s.byName[packagePath]
	if !ok {
		return ResourceReadResult{}, ErrResourceNotFound
	}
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
