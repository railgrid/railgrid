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
	"net/url"
	"path"
	"sort"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

// SkillURIScheme is the URI scheme for add-on-bundled skill resources:
// railgrid+skill://<addon>/<package>/<path>. They are how the hub and the
// agents add-on fetch the skills into a workspace's catalog, not something
// a model reads: agents find skills with skills_search and skills_read.
const SkillURIScheme = "railgrid+skill"

const (
	maxSkillPackages       = 64
	maxSkillMDBytes        = 32 << 10
	maxSkillFileBytes      = 64 << 10
	maxSkillPackageFiles   = 256
	maxSkillAggregateBytes = 4 << 20
)

type skillResourceEntry struct {
	uri         string
	name        string
	title       string
	description string
	content     string
}

func validateSkillRelPath(rel string) error {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") ||
		strings.ContainsAny(rel, "?#%\\") {
		return fmt.Errorf("invalid skill resource path %q", rel)
	}
	for _, r := range rel {
		if unicode.IsControl(r) {
			return fmt.Errorf("invalid control character in skill resource path %q", rel)
		}
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("invalid path segment in skill resource %q", rel)
		}
	}
	return nil
}

func collectSkillResources(addonName string, skillsFS fs.FS) ([]skillResourceEntry, error) {
	if skillsFS == nil {
		return nil, nil
	}
	if err := validateSkillRelPath(addonName); err != nil || strings.Contains(addonName, "/") {
		return nil, fmt.Errorf("invalid add-on name %q for skills URI", addonName)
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
		if err := validateSkillRelPath(name); err != nil || strings.Contains(name, "/") {
			return nil, fmt.Errorf("invalid skill package name %q", name)
		}
		packages = append(packages, name)
	}
	sort.Strings(packages)
	if len(packages) > maxSkillPackages {
		return nil, fmt.Errorf("skills exceed %d packages", maxSkillPackages)
	}
	var out []skillResourceEntry
	totalBytes := 0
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
			if rel == filePath {
				return fmt.Errorf("invalid skill resource path %q", filePath)
			}
			if err := validateSkillRelPath(rel); err != nil {
				return err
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
			totalBytes += len(content)
			if totalBytes > maxSkillAggregateBytes {
				return fmt.Errorf("skills total size exceeds %d bytes", maxSkillAggregateBytes)
			}
			uri := SkillURIScheme + "://" + addonName + "/" + pkg + "/" + rel
			u, err := url.Parse(uri)
			if err != nil || u.RawQuery != "" || u.Fragment != "" {
				return fmt.Errorf("invalid skill resource URI %q", uri)
			}
			title := skillName
			desc := skillDesc
			if rel != "SKILL.md" {
				title = skillName + ": " + rel
				desc = fmt.Sprintf("Supporting reference %q for skill %s", rel, skillName)
			}
			out = append(out, skillResourceEntry{
				uri:         uri,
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

func registerSkillEntries(srv *mcp.Server, resources []skillResourceEntry) {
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
	frontmatterStart := firstEnd + 1
	var fm []byte
	foundClose := false
	for lineStart := frontmatterStart; lineStart <= len(data); {
		lineEnd := bytes.IndexByte(data[lineStart:], '\n')
		if lineEnd < 0 {
			lineEnd = len(data)
		} else {
			lineEnd += lineStart
		}
		line := strings.TrimSpace(strings.TrimSuffix(string(data[lineStart:lineEnd]), "\r"))
		if line == "---" {
			fm = data[frontmatterStart:lineStart]
			foundClose = true
			break
		}
		if lineEnd >= len(data) {
			break
		}
		lineStart = lineEnd + 1
	}
	if !foundClose {
		return "", "", errors.New("closing frontmatter delimiter not found")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(fm, &doc); err != nil {
		return "", "", fmt.Errorf("invalid YAML frontmatter: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return "", "", errors.New("YAML frontmatter must be a mapping")
	}
	values := make(map[string]*yaml.Node, len(doc.Content[0].Content)/2)
	for i := 0; i+1 < len(doc.Content[0].Content); i += 2 {
		k := doc.Content[0].Content[i]
		if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
			return "", "", errors.New("frontmatter keys must be strings")
		}
		if _, dup := values[k.Value]; dup {
			return "", "", fmt.Errorf("duplicate frontmatter field %q", k.Value)
		}
		values[k.Value] = doc.Content[0].Content[i+1]
	}
	for _, field := range []string{"context", "agent", "model"} {
		if node := values[field]; node != nil && (node.Kind != yaml.ScalarNode || (node.Tag != "!!null" && strings.TrimSpace(node.Value) != "")) {
			return "", "", fmt.Errorf("unsupported authority-bearing frontmatter field %q", field)
		}
	}
	rawName := ""
	if n := values["name"]; n != nil && n.Kind == yaml.ScalarNode && n.Tag != "!!null" {
		rawName = n.Value
	}
	rawDesc := ""
	if d := values["description"]; d != nil && d.Kind == yaml.ScalarNode && d.Tag != "!!null" {
		rawDesc = d.Value
	}
	name = strings.TrimSpace(rawName)
	description = strings.TrimSpace(rawDesc)
	if name == "" || description == "" {
		return "", "", errors.New("frontmatter name and description are required")
	}
	if len(name) > 64 || len(description) > 1024 {
		return "", "", errors.New("frontmatter name or description exceeds bounds")
	}
	for _, r := range name {
		if unicode.IsControl(r) || r == '/' || r == '\\' {
			return "", "", errors.New("skill name cannot contain control characters or path separators")
		}
	}
	for _, r := range rawDesc {
		if unicode.IsControl(r) || r == '\n' || r == '\r' {
			return "", "", errors.New("skill description must be a single line without control characters")
		}
	}
	return name, description, nil
}
