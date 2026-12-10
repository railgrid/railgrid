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

package addon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

// SkillURIScheme is the URI scheme for add-on-bundled skill resources:
// railgrid+skill://<addon>/<package>/<path>
const SkillURIScheme = "railgrid+skill"

const (
	maxSkillPackages     = 64
	maxSkillMDBytes      = 32 << 10
	maxSkillFileBytes    = 64 << 10
	maxSkillPackageFiles = 256
)

type skillResourceEntry struct {
	uri         string
	name        string
	title       string
	description string
	content     string
}

func collectSkillResources(addonName string, skillsFS fs.FS) ([]skillResourceEntry, error) {
	if skillsFS == nil {
		return nil, nil
	}
	entries, err := fs.ReadDir(skillsFS, ".")
	if err != nil {
		return nil, fmt.Errorf("skills directory: %w", err)
	}
	var packages []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		packages = append(packages, name)
	}
	sort.Strings(packages)
	if len(packages) > maxSkillPackages {
		return nil, fmt.Errorf("skills exceed %d packages", maxSkillPackages)
	}
	var out []skillResourceEntry
	for _, pkg := range packages {
		skillBytes, err := readBoundedSkillFile(skillsFS, path.Join(pkg, "SKILL.md"), maxSkillMDBytes)
		if err != nil {
			return nil, fmt.Errorf("skill %q SKILL.md: %w", pkg, err)
		}
		skillName, skillDesc, err := parseSkillFrontmatter(skillBytes)
		if err != nil {
			return nil, fmt.Errorf("skill %q SKILL.md: %w", pkg, err)
		}
		fileCount := 0
		err = fs.WalkDir(skillsFS, pkg, func(filePath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			if d.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("symlink %q is not allowed in skills", filePath)
			}
			fileCount++
			if fileCount > maxSkillPackageFiles {
				return fmt.Errorf("skill %q exceeds %d files", pkg, maxSkillPackageFiles)
			}
			rel := strings.TrimPrefix(filePath, pkg+"/")
			if rel == "" || rel == filePath || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") {
				return fmt.Errorf("invalid skill resource path %q", filePath)
			}
			var content []byte
			if rel == "SKILL.md" {
				content = skillBytes
			} else {
				content, err = readBoundedSkillFile(skillsFS, filePath, maxSkillFileBytes)
				if err != nil {
					return fmt.Errorf("skill resource %q: %w", filePath, err)
				}
			}
			title := skillName
			desc := skillDesc
			if rel != "SKILL.md" {
				title = skillName + ": " + rel
				desc = fmt.Sprintf("Supporting reference %q for skill %s", rel, skillName)
			}
			out = append(out, skillResourceEntry{
				uri:         SkillURIScheme + "://" + addonName + "/" + pkg + "/" + rel,
				name:        pkg + "/" + rel,
				title:       title,
				description: desc,
				content:     string(content),
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func registerSkillResources(srv *mcp.Server, addonName string, skillsFS fs.FS) {
	resources, err := collectSkillResources(addonName, skillsFS)
	if err != nil {
		return
	}
	for _, res := range resources {
		entry := res
		srv.AddResource(&mcp.Resource{
			URI:         entry.uri,
			Name:        entry.name,
			Title:       entry.title,
			Description: entry.description,
			MIMEType:    "text/markdown",
		}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{
				Contents: []*mcp.ResourceContents{{
					URI:      req.Params.URI,
					MIMEType: "text/markdown",
					Text:     entry.content,
				}},
			}, nil
		})
	}
}

func readBoundedSkillFile(fsys fs.FS, filePath string, maxBytes int) ([]byte, error) {
	f, err := fsys.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("exceeds %d bytes", maxBytes)
	}
	return data, nil
}

func parseSkillFrontmatter(data []byte) (name, description string, err error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	firstEnd := bytes.IndexByte(data, '\n')
	if firstEnd < 0 || strings.TrimSpace(strings.TrimSuffix(string(data[:firstEnd]), "\r")) != "---" {
		return "", "", errors.New("must start with YAML frontmatter delimiter")
	}
	rest := data[firstEnd+1:]
	idx := bytes.Index(rest, []byte("\n---"))
	if idx < 0 {
		return "", "", errors.New("closing frontmatter delimiter not found")
	}
	fm := rest[:idx]
	var meta struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
		Context     any    `yaml:"context"`
		Agent       any    `yaml:"agent"`
		Model       any    `yaml:"model"`
	}
	if err := yaml.Unmarshal(fm, &meta); err != nil {
		return "", "", fmt.Errorf("invalid YAML frontmatter: %w", err)
	}
	if meta.Context != nil || meta.Agent != nil || meta.Model != nil {
		return "", "", errors.New("unsupported authority-bearing frontmatter field")
	}
	name = strings.TrimSpace(meta.Name)
	description = strings.TrimSpace(meta.Description)
	if name == "" || description == "" {
		return "", "", errors.New("frontmatter name and description are required")
	}
	if len(name) > 64 || len(description) > 1024 {
		return "", "", errors.New("frontmatter name or description exceeds bounds")
	}
	return name, description, nil
}
