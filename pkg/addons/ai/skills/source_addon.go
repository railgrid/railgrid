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
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

// NewAddonSource is the skills one bound add-on bundles, as files already
// fetched from it: the keys of files are "<package>/SKILL.md" and
// "<package>/<path>", as the add-on's railgrid+skill:// resources name them.
// Each package is listed as "<addon>/<package>", so two add-ons may bundle a
// package of the same name. warnings are what fetching found, carried into
// the catalog.
func NewAddonSource(addonName string, files map[string][]byte, warnings []Warning) Source {
	pkgs := map[string]fetchedAddonPackage{}
	prefix := strings.Trim(strings.TrimSpace(addonName), "/")
	for rel, data := range files {
		pkg, fileRel, ok := strings.Cut(rel, "/")
		if !ok || pkg == "" || fileRel == "" {
			continue
		}
		if prefix != "" {
			pkg = prefix + "/" + pkg
		}
		entry := pkgs[pkg]
		if entry.resources == nil {
			entry.resources = map[string][]byte{}
		}
		if fileRel == "SKILL.md" {
			entry.skillMD = data
		} else {
			entry.resources[fileRel] = data
		}
		pkgs[pkg] = entry
	}
	return &fetchedAddonSource{packages: pkgs, warnings: warnings}
}

type fetchedAddonSource struct {
	packages map[string]fetchedAddonPackage
	warnings []Warning
}

type fetchedAddonPackage struct {
	skillMD   []byte
	resources map[string][]byte
}

func (s *fetchedAddonSource) Scope() Scope { return ScopeAddon }

func (s *fetchedAddonSource) List(ctx context.Context, maxPackages int) (PackageList, error) {
	if err := ctx.Err(); err != nil {
		return PackageList{}, err
	}
	names := make([]string, 0, len(s.packages))
	for name, p := range s.packages {
		if len(p.skillMD) > 0 {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	truncated := false
	if maxPackages > 0 && len(names) > maxPackages {
		names = names[:maxPackages]
		truncated = true
	}
	out := make([]Package, 0, len(names))
	for _, name := range names {
		p := s.packages[name]
		resRefs := make([]ResourceRef, 0, len(p.resources))
		for rel, data := range p.resources {
			resRefs = append(resRefs, ResourceRef{Path: rel, Size: int64(len(data))})
		}
		sort.Slice(resRefs, func(i, j int) bool { return resRefs[i].Path < resRefs[j].Path })
		out = append(out, Package{Path: name, SkillContent: p.skillMD, Resources: resRefs})
	}
	return PackageList{Packages: out, Warnings: s.warnings, Truncated: truncated}, nil
}

func (s *fetchedAddonSource) ReadResource(ctx context.Context, packagePath, resourcePath string, opts ResourceReadOptions) (ResourceReadResult, error) {
	if err := ctx.Err(); err != nil {
		return ResourceReadResult{}, err
	}
	p, ok := s.packages[packagePath]
	if !ok {
		return ResourceReadResult{}, ErrResourceNotFound
	}
	data, ok := p.resources[resourcePath]
	if !ok {
		return ResourceReadResult{}, ErrResourceNotFound
	}
	if opts.Offset < 0 {
		return ResourceReadResult{}, fmt.Errorf("resource offset cannot be negative")
	}
	size := int64(len(data))
	if opts.Offset >= size {
		return ResourceReadResult{Path: path.Join(packagePath, resourcePath), Size: size, Offset: opts.Offset}, nil
	}
	limit := opts.Limit
	if limit <= 0 || limit > HardMaxResourceRead {
		limit = HardMaxResourceRead
	}
	r := bytes.NewReader(data[opts.Offset:])
	chunk, err := io.ReadAll(io.LimitReader(r, int64(limit)))
	if err != nil {
		return ResourceReadResult{}, err
	}
	truncated := opts.Offset+int64(len(chunk)) < size
	nextOffset := int64(0)
	if truncated {
		nextOffset = opts.Offset + int64(len(chunk))
	}
	return ResourceReadResult{
		Path:       path.Join(packagePath, resourcePath),
		Content:    chunk,
		Size:       size,
		Offset:     opts.Offset,
		NextOffset: nextOffset,
		Truncated:  truncated,
	}, nil
}
