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

package seed

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// SubpathOptions customizes scaffolding and CI workflow generation for a
// Project located at a subdirectory (Path != ".") of a shared repository.
// When Path is empty or ".", existing 1:1 behavior is preserved verbatim.
type SubpathOptions struct {
	ProjectName   string
	Repository    string
	Branch        string
	Path          string
	IncludePaths  []string
	WorkflowFile  string
	PackagePrefix string
}

// IsSubpath reports whether opts targets a subdirectory rather than repo root.
func (o SubpathOptions) IsSubpath() bool {
	p := normalizePath(o.Path)
	return p != "" && p != "."
}

// EffectiveWorkflowFile returns the workflow path for the Project.
// Root projects keep ".github/workflows/build.yaml"; subpath projects default
// to ".github/workflows/build-<project>.yaml".
func (o SubpathOptions) EffectiveWorkflowFile(templateDefault string) string {
	if wf := strings.TrimSpace(o.WorkflowFile); wf != "" {
		clean := path.Clean(strings.TrimPrefix(wf, "/"))
		if !strings.Contains(clean, "/") {
			return ".github/workflows/" + clean
		}
		return clean
	}
	if o.IsSubpath() && strings.TrimSpace(o.ProjectName) != "" {
		return ".github/workflows/build-" + strings.TrimSpace(o.ProjectName) + ".yaml"
	}
	if strings.TrimSpace(templateDefault) != "" {
		return path.Clean(strings.TrimPrefix(strings.TrimSpace(templateDefault), "/"))
	}
	return ".github/workflows/build.yaml"
}

// EffectivePackagePrefix returns the GHCR package prefix (under owner/).
// Root projects use "<repo>"; subpath projects default to "<repo>/<project>".
func (o SubpathOptions) EffectivePackagePrefix() string {
	if p := strings.Trim(strings.TrimSpace(o.PackagePrefix), "/"); p != "" {
		return p
	}
	repo := strings.Trim(strings.TrimSpace(o.Repository), "/")
	if o.IsSubpath() && strings.TrimSpace(o.ProjectName) != "" {
		if repo != "" {
			return repo + "/" + strings.TrimSpace(o.ProjectName)
		}
		return strings.TrimSpace(o.ProjectName)
	}
	return repo
}

// ClosurePathFilters returns the GitHub Actions `on.push.paths` entries
// covering the Project's subpath, includePaths, and workflowFile.
func (o SubpathOptions) ClosurePathFilters(workflowPath string) []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	p := normalizePath(o.Path)
	if p != "" && p != "." {
		add(p + "/**")
	}
	for _, inc := range o.IncludePaths {
		add(inc)
	}
	if workflowPath != "" {
		add(workflowPath)
	}
	return out
}

func normalizePath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "." || raw == "./" {
		return "."
	}
	return path.Clean(strings.TrimSuffix(strings.TrimPrefix(raw, "./"), "/"))
}

// RewriteScaffoldForSubpath adapts a scaffold's file list to land under
// opts.Path without clobbering root files or sibling projects. When
// !opts.IsSubpath(), files are returned unchanged.
func RewriteScaffoldForSubpath(files []workspace.File, opts SubpathOptions, templateWorkflow string) []workspace.File {
	if !opts.IsSubpath() {
		return files
	}
	sub := normalizePath(opts.Path)
	srcWorkflow := ".github/workflows/build.yaml"
	if strings.TrimSpace(templateWorkflow) != "" {
		srcWorkflow = path.Clean(strings.TrimPrefix(strings.TrimSpace(templateWorkflow), "/"))
	}
	dstWorkflow := opts.EffectiveWorkflowFile(templateWorkflow)

	out := make([]workspace.File, 0, len(files))
	for _, f := range files {
		clean := path.Clean(strings.TrimPrefix(f.Path, "./"))
		if clean == "" || clean == "." || clean == "README.md" || clean == "LICENSE" {
			continue
		}
		if clean == srcWorkflow {
			rewritten := RewriteWorkflowForSubpath(f.Content, opts, dstWorkflow)
			out = append(out, workspace.File{Path: dstWorkflow, Content: rewritten})
			continue
		}
		// Avoid scattering extra root .github files or replacing root .gitignore
		// when scaffolding a subpath inside an existing repository.
		if clean == ".gitignore" || strings.HasPrefix(clean, ".github/") {
			continue
		}
		out = append(out, workspace.File{Path: path.Join(sub, clean), Content: f.Content})
	}
	return out
}

var (
	dockerContextRE = regexp.MustCompile(`^(\s*context:\s*)(\S+)(.*)$`)
	dockerFileRE    = regexp.MustCompile(`^(\s*file:\s*)(\S+)(.*)$`)
	ghcrRepoVarRE   = regexp.MustCompile(`ghcr\.io/\$\{\{\s*github\.repository\s*\}\}/([^\s"']+)`)
	ghcrRepoNameRE  = regexp.MustCompile(`ghcr\.io/\$\{\{\s*github\.repository_owner\s*\}\}/\$\{\{\s*github\.event\.repository\.name\s*\}\}/([^\s"']+)`)
)

// RewriteWorkflowForSubpath rewrites a scaffold's GitHub Actions build workflow
// for a subpath Project:
//   - adds `on.push.paths` covering the Project's closure
//   - updates Docker `context:` to `.` and prefixes `file:` with `<path>/`
//   - disambiguates GHCR image names to `<owner>/<packagePrefix>/<component>`
func RewriteWorkflowForSubpath(rawYAML string, opts SubpathOptions, workflowPath string) string {
	if !opts.IsSubpath() {
		return rawYAML
	}
	sub := normalizePath(opts.Path)
	prefix := opts.EffectivePackagePrefix()
	repo := strings.Trim(strings.TrimSpace(opts.Repository), "/")

	// Determine the GHCR namespace segment replacing `<repo>/` or `${{ github.repository }}/`.
	pkgSegment := "${{ github.event.repository.name }}/" + strings.TrimSpace(opts.ProjectName)
	if prefix != "" {
		if repo != "" && strings.HasPrefix(prefix, repo+"/") {
			pkgSegment = "${{ github.event.repository.name }}/" + strings.TrimPrefix(prefix, repo+"/")
		} else if repo != "" && prefix == repo {
			pkgSegment = "${{ github.event.repository.name }}"
		} else {
			pkgSegment = prefix
		}
	}

	lines := strings.Split(rawYAML, "\n")
	out := make([]string, 0, len(lines)+16)
	inOnPush := false
	pushIndent := ""
	hasPushPaths := false
	injectedPaths := false

	filters := opts.ClosurePathFilters(workflowPath)
	formatPaths := func(indent string) []string {
		block := []string{indent + "paths:"}
		for _, f := range filters {
			block = append(block, fmt.Sprintf("%s  - %q", indent, f))
		}
		return block
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		leading := line[:len(line)-len(strings.TrimLeft(line, " \t"))]

		// Track `on: -> push:` block to inject `paths:` if not already present.
		if trimmed == "push:" {
			inOnPush = true
			pushIndent = leading
			hasPushPaths = false
			injectedPaths = false
			out = append(out, line)
			continue
		}
		if inOnPush {
			if trimmed != "" && len(leading) <= len(pushIndent) {
				if !hasPushPaths && !injectedPaths && len(filters) > 0 {
					out = append(out, formatPaths(pushIndent+"  ")...)
					injectedPaths = true
				}
				inOnPush = false
			} else if strings.HasPrefix(trimmed, "paths:") {
				hasPushPaths = true
				out = append(out, line)
				for _, f := range filters {
					out = append(out, fmt.Sprintf("%s  - %q", leading, f))
				}
				continue
			}
		}

		// Rewrite Docker build context & file paths.
		if m := dockerContextRE.FindStringSubmatch(line); m != nil {
			out = append(out, m[1]+"."+m[3])
			continue
		}
		if m := dockerFileRE.FindStringSubmatch(line); m != nil {
			orig := strings.Trim(m[2], `"'`)
			orig = strings.TrimPrefix(orig, "./")
			if !strings.HasPrefix(orig, sub+"/") {
				orig = path.Join(sub, orig)
			}
			out = append(out, m[1]+orig+m[3])
			continue
		}

		// Disambiguate GHCR image references (single pass so we never double-prefix).
		if ghcrRepoVarRE.MatchString(line) {
			line = ghcrRepoVarRE.ReplaceAllString(line, "ghcr.io/${{ github.repository_owner }}/"+pkgSegment+"/$1")
		} else if ghcrRepoNameRE.MatchString(line) {
			line = ghcrRepoNameRE.ReplaceAllString(line, "ghcr.io/${{ github.repository_owner }}/"+pkgSegment+"/$1")
		}

		out = append(out, line)

		// Handle EOF while still inside `on.push:`.
		if i == len(lines)-1 && inOnPush && !hasPushPaths && !injectedPaths && len(filters) > 0 {
			out = append(out, formatPaths(pushIndent+"  ")...)
		}
	}
	return strings.Join(out, "\n")
}
