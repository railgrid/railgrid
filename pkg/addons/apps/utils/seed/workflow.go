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

// ValidateWorkflowFile restricts workflowFile strictly to a single YAML file
// under .github/workflows/ (or a bare filename, which is prefixed with
// .github/workflows/). Empty input returns "", nil.
func ValidateWorkflowFile(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsRune(trimmed, '\\') {
		return "", fmt.Errorf("workflowFile %q must use forward slashes", raw)
	}
	if strings.Contains(trimmed, "${{") {
		return "", fmt.Errorf("workflowFile %q must not contain GitHub Actions expressions", raw)
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' {
			return "", fmt.Errorf("workflowFile %q must not contain whitespace or control characters", raw)
		}
	}
	norm, err := workspace.NormalizeRepoPath(trimmed)
	if err != nil {
		return "", fmt.Errorf("workflowFile: %w", err)
	}
	if norm == "." || norm == "" {
		return "", fmt.Errorf("workflowFile %q must name a YAML file under .github/workflows/", raw)
	}
	name := norm
	if strings.Contains(norm, "/") {
		const prefix = ".github/workflows/"
		if !strings.HasPrefix(norm, prefix) {
			return "", fmt.Errorf("workflowFile %q must be inside .github/workflows/", raw)
		}
		name = strings.TrimPrefix(norm, prefix)
		if name == "" || strings.Contains(name, "/") {
			return "", fmt.Errorf("workflowFile %q must be a direct YAML file under .github/workflows/", raw)
		}
	}
	if strings.Contains(name, "..") || !validWorkflowFilenameRE.MatchString(name) {
		return "", fmt.Errorf("workflowFile %q must match <name>.yml or <name>.yaml", raw)
	}
	return ".github/workflows/" + name, nil
}

var (
	validWorkflowFilenameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.(ya?ml)$`)
	validPackagePrefixRE    = regexp.MustCompile(`^[a-z0-9]+([._/-][a-z0-9]+)*$`)
	invalidPkgSegmentChars  = regexp.MustCompile(`[^a-z0-9._/-]+`)
)

// ValidatePackagePrefix restricts packagePrefix strictly to lowercase
// path-safe segments matching ^[a-z0-9]+([._/-][a-z0-9]+)*$ without "..",
// whitespace, control characters, or YAML/expression metacharacters.
// Empty input returns "", nil.
func ValidatePackagePrefix(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return "", fmt.Errorf("packagePrefix %q must not contain whitespace", raw)
	}
	trimmed := strings.Trim(raw, "/")
	if trimmed == "" || strings.Contains(trimmed, "..") || !validPackagePrefixRE.MatchString(trimmed) {
		return "", fmt.Errorf("packagePrefix %q must match ^[a-z0-9]+([._/-][a-z0-9]+)*$ without '..'", raw)
	}
	return trimmed, nil
}

// EffectiveWorkflowFile returns the workflow path for the Project.
// Root projects keep ".github/workflows/build.yaml"; subpath projects default
// to ".github/workflows/build-<project>.yaml".
func (o SubpathOptions) EffectiveWorkflowFile(templateDefault string) string {
	if wf := strings.TrimSpace(o.WorkflowFile); wf != "" {
		if validated, err := ValidateWorkflowFile(wf); err == nil && validated != "" {
			return validated
		}
	}
	if o.IsSubpath() && strings.TrimSpace(o.ProjectName) != "" {
		return ".github/workflows/build-" + strings.TrimSpace(o.ProjectName) + ".yaml"
	}
	if strings.TrimSpace(templateDefault) != "" {
		if validated, err := ValidateWorkflowFile(templateDefault); err == nil && validated != "" {
			return validated
		}
		return path.Clean(strings.TrimPrefix(strings.TrimSpace(templateDefault), "/"))
	}
	return ".github/workflows/build.yaml"
}

// EffectivePackagePrefix returns the lowercased GHCR package prefix (under owner/).
// Root projects use "<repo>"; subpath projects default to "<repo>/<project>".
// Any owner/ prefix on Repository is stripped, and an invalid PackagePrefix is
// ignored so untrusted CR patches can never leak into generated workflows.
func (o SubpathOptions) EffectivePackagePrefix() string {
	if p := strings.TrimSpace(o.PackagePrefix); p != "" {
		if validated, err := ValidatePackagePrefix(p); err == nil && validated != "" {
			return validated
		}
	}
	repo := strings.Trim(strings.TrimSpace(o.Repository), "/")
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		repo = repo[i+1:]
	}
	if o.IsSubpath() && strings.TrimSpace(o.ProjectName) != "" {
		if repo != "" {
			return strings.ToLower(repo + "/" + strings.TrimSpace(o.ProjectName))
		}
		return strings.ToLower(strings.TrimSpace(o.ProjectName))
	}
	return strings.ToLower(repo)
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
	norm, err := workspace.NormalizeRepoPath(raw)
	if err != nil || norm == "" {
		return "."
	}
	return norm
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
	dockerContextRE = regexp.MustCompile(`^(\s*context:\s*)("[^"]*"|'[^']*'|[^#\r\n]+?)(\s*(?:#.*)?)$`)
	dockerFileRE    = regexp.MustCompile(`^(\s*file:\s*)("[^"]*"|'[^']*'|[^#\r\n]+?)(\s*(?:#.*)?)$`)
	ghcrRepoVarRE   = regexp.MustCompile(`ghcr\.io/\$\{\{\s*github\.repository\s*\}\}/([^\s"',]+)`)
	ghcrRepoNameRE  = regexp.MustCompile(`ghcr\.io/\$\{\{\s*github\.repository_owner\s*\}\}/\$\{\{\s*github\.event\.repository\.name\s*\}\}/([^\s"',]+)`)
)

const (
	lowercaseStepID       = "railgrid_lc"
	lowercaseOwnerExpr    = "${{ steps.railgrid_lc.outputs.owner }}"
	lowercaseRepoNameExpr = "${{ steps.railgrid_lc.outputs.repo }}"
)

func unquoteYAMLValue(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		return val[1 : len(val)-1]
	}
	return val
}

func lowercaseImageRef(rest string) string {
	// Lowercase only the image name portion before any tag/digest delimiter
	// so expressions like :sha-${{ github.sha }} remain intact.
	if idx := strings.IndexAny(rest, ":@"); idx >= 0 {
		return strings.ToLower(rest[:idx]) + rest[idx:]
	}
	return strings.ToLower(rest)
}

func sanitizePkgSegment(seg string) string {
	seg = strings.ToLower(strings.TrimSpace(seg))
	seg = invalidPkgSegmentChars.ReplaceAllString(seg, "")
	seg = strings.ReplaceAll(seg, "..", "")
	return strings.Trim(seg, "/")
}

// stripYAMLComment removes an unquoted trailing "# ..." comment from a single
// YAML line while preserving "#" inside single- or double-quoted strings.
func stripYAMLComment(s string) string {
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if inDouble {
				i++
			}
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble {
				return strings.TrimSpace(s[:i])
			}
		}
	}
	return strings.TrimSpace(s)
}

// RewriteWorkflowForSubpath rewrites a scaffold's GitHub Actions build workflow
// for a subpath Project:
//   - adds `on.push.paths` covering the Project's closure
//   - updates relative Docker `context:` and `file:` paths to resolve under `<path>/`
//   - disambiguates and lowercases GHCR image names to `<owner>/<packagePrefix>/<component>`
func RewriteWorkflowForSubpath(rawYAML string, opts SubpathOptions, workflowPath string) string {
	if !opts.IsSubpath() {
		return rawYAML
	}
	// Strictly validate PackagePrefix so direct CR patches or direct callers
	// can never inject YAML or GitHub Actions expressions into workflows.
	if opts.PackagePrefix != "" {
		if validated, err := ValidatePackagePrefix(opts.PackagePrefix); err == nil {
			opts.PackagePrefix = validated
		} else {
			opts.PackagePrefix = ""
		}
	}
	sub := normalizePath(opts.Path)
	prefix := opts.EffectivePackagePrefix()
	repo := strings.ToLower(strings.Trim(strings.TrimSpace(opts.Repository), "/"))
	repoBase := repo
	if i := strings.LastIndex(repoBase, "/"); i >= 0 {
		repoBase = repoBase[i+1:]
	}

	// Determine the GHCR namespace segment replacing `<repo>/` or `${{ github.repository }}/`.
	// Use steps.railgrid_lc.outputs.repo so mixed-case GitHub repos still publish valid lowercase GHCR refs.
	cleanProject := sanitizePkgSegment(strings.ToLower(strings.TrimSpace(opts.ProjectName)))
	pkgSegment := lowercaseRepoNameExpr + "/" + cleanProject
	if prefix != "" {
		switch {
		case repo != "" && strings.HasPrefix(prefix, repo+"/"):
			pkgSegment = lowercaseRepoNameExpr + "/" + sanitizePkgSegment(strings.TrimPrefix(prefix, repo+"/"))
		case repoBase != "" && strings.HasPrefix(prefix, repoBase+"/"):
			pkgSegment = lowercaseRepoNameExpr + "/" + sanitizePkgSegment(strings.TrimPrefix(prefix, repoBase+"/"))
		case (repo != "" && prefix == repo) || (repoBase != "" && prefix == repoBase):
			pkgSegment = lowercaseRepoNameExpr
		default:
			pkgSegment = sanitizePkgSegment(prefix)
		}
	}

	lines := strings.Split(rawYAML, "\n")
	out := make([]string, 0, len(lines)+24)
	inOn := false
	onIndent := ""
	inOnPush := false
	pushIndent := ""
	hasPushPaths := false
	injectedPaths := false
	skippingPathsList := false
	pathsListIndent := ""

	filters := opts.ClosurePathFilters(workflowPath)
	formatPaths := func(indent string) []string {
		block := []string{indent + "paths:"}
		for _, f := range filters {
			block = append(block, fmt.Sprintf("%s  - %q", indent, f))
		}
		return block
	}

	rewriteRelativePath := func(rawVal string) string {
		orig := unquoteYAMLValue(rawVal)
		if orig == "" || strings.HasPrefix(orig, "${{") {
			return orig
		}
		orig = strings.TrimPrefix(orig, "./")
		if orig == "" || orig == "." {
			return sub
		}
		if orig == sub || strings.HasPrefix(orig, sub+"/") {
			return orig
		}
		return path.Clean(path.Join(sub, orig))
	}

	rewriteGHCR := func(re *regexp.Regexp, line string) string {
		return re.ReplaceAllStringFunc(line, func(match string) string {
			m := re.FindStringSubmatch(match)
			if len(m) < 2 {
				return match
			}
			return "ghcr.io/" + lowercaseOwnerExpr + "/" + pkgSegment + "/" + lowercaseImageRef(m[1])
		})
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		leading := line[:len(line)-len(strings.TrimLeft(line, " \t"))]

		if skippingPathsList {
			if trimmed == "" {
				continue
			}
			if len(leading) >= len(pathsListIndent) && strings.HasPrefix(trimmed, "-") {
				continue
			}
			skippingPathsList = false
		}

		// Handle scalar `on: push` and inline `on: [push]` / `on: [push, pull_request]`
		// (with optional trailing YAML comments) by expanding to block form.
		trimmedNoComment := stripYAMLComment(trimmed)
		if strings.HasPrefix(trimmedNoComment, "on:") && !inOn && len(leading) == 0 {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmedNoComment, "on:"))
			if rest == "push" {
				out = append(out, "on:", "  push:")
				if len(filters) > 0 {
					out = append(out, formatPaths("    ")...)
				}
				continue
			}
			if strings.HasPrefix(rest, "[") && strings.HasSuffix(rest, "]") {
				events := strings.Split(strings.TrimSuffix(strings.TrimPrefix(rest, "["), "]"), ",")
				out = append(out, "on:")
				for _, ev := range events {
					evName := strings.Trim(strings.TrimSpace(ev), `"'`)
					if evName == "" {
						continue
					}
					if evName == "push" {
						out = append(out, "  push:")
						if len(filters) > 0 {
							out = append(out, formatPaths("    ")...)
						}
					} else {
						out = append(out, "  "+evName+":")
					}
				}
				continue
			}
			if rest == "" {
				inOn = true
				onIndent = leading
			}
			out = append(out, line)
			continue
		}
		if inOn && trimmed != "" && !strings.HasPrefix(trimmed, "#") && len(leading) <= len(onIndent) {
			if inOnPush && !hasPushPaths && !injectedPaths && len(filters) > 0 {
				out = append(out, formatPaths(pushIndent+"  ")...)
				injectedPaths = true
			}
			inOnPush = false
			inOn = false
		}

		// Track `on: -> push:` block (including `push: {}` and trailing comments) to inject/replace `paths:`.
		if inOn && (trimmedNoComment == "push:" || trimmedNoComment == "push: {}") {
			inOnPush = true
			pushIndent = leading
			hasPushPaths = false
			injectedPaths = false
			if trimmedNoComment == "push: {}" {
				out = append(out, leading+"push:")
				if len(filters) > 0 {
					out = append(out, formatPaths(leading+"  ")...)
					hasPushPaths = true
					injectedPaths = true
				}
			} else {
				out = append(out, line)
			}
			continue
		}
		if inOnPush {
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") && len(leading) <= len(pushIndent) {
				if !hasPushPaths && !injectedPaths && len(filters) > 0 {
					out = append(out, formatPaths(pushIndent+"  ")...)
					injectedPaths = true
				}
				inOnPush = false
			} else if strings.HasPrefix(trimmedNoComment, "paths:") {
				hasPushPaths = true
				injectedPaths = true
				rest := strings.TrimSpace(strings.TrimPrefix(trimmedNoComment, "paths:"))
				out = append(out, leading+"paths:")
				for _, f := range filters {
					out = append(out, fmt.Sprintf("%s  - %q", leading, f))
				}
				if rest == "" {
					// Skip any pre-existing block list items under paths:.
					skippingPathsList = true
					pathsListIndent = leading
				}
				continue
			}
		}

		// Rewrite Docker build context & file paths (quoted to prevent YAML injection).
		if m := dockerContextRE.FindStringSubmatch(line); m != nil {
			orig := unquoteYAMLValue(m[2])
			if strings.HasPrefix(orig, "${{") {
				out = append(out, line)
			} else {
				out = append(out, fmt.Sprintf("%s%q%s", m[1], rewriteRelativePath(m[2]), m[3]))
			}
			continue
		}
		if m := dockerFileRE.FindStringSubmatch(line); m != nil {
			orig := unquoteYAMLValue(m[2])
			if strings.HasPrefix(orig, "${{") {
				out = append(out, line)
			} else {
				out = append(out, fmt.Sprintf("%s%q%s", m[1], rewriteRelativePath(m[2]), m[3]))
			}
			continue
		}

		// Disambiguate and lowercase GHCR image references without `$` backref expansion.
		if ghcrRepoVarRE.MatchString(line) {
			line = rewriteGHCR(ghcrRepoVarRE, line)
		}
		if ghcrRepoNameRE.MatchString(line) {
			line = rewriteGHCR(ghcrRepoNameRE, line)
		}

		out = append(out, line)

		// Handle EOF while still inside `on.push:`.
		if i == len(lines)-1 && inOnPush && !hasPushPaths && !injectedPaths && len(filters) > 0 {
			out = append(out, formatPaths(pushIndent+"  ")...)
		}
	}

	return injectLowercaseStep(strings.Join(out, "\n"))
}

// injectLowercaseStep inserts an env-safe lowercasing step at the start of
// `steps:` for any job that references `steps.railgrid_lc.outputs.`.
func injectLowercaseStep(doc string) string {
	const needle = "steps." + lowercaseStepID + ".outputs."
	if !strings.Contains(doc, needle) || strings.Contains(doc, "id: "+lowercaseStepID) {
		return doc
	}
	lines := strings.Split(doc, "\n")
	// Precompute which `steps:` line indices belong to jobs that reference needle.
	injectAt := map[int]string{}
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed != "steps:" {
			continue
		}
		stepsIndent := lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " \t"))]
		itemIndent := stepsIndent + "  "
		hasItemIndent := false
		usesNeedle := false
		for j := i + 1; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			ind := lines[j][:len(lines[j])-len(strings.TrimLeft(lines[j], " \t"))]
			if len(ind) <= len(stepsIndent) && !strings.HasPrefix(t, "-") {
				break
			}
			if !hasItemIndent && strings.HasPrefix(t, "-") && len(ind) >= len(stepsIndent) {
				itemIndent = ind
				hasItemIndent = true
			}
			if strings.Contains(lines[j], needle) {
				usesNeedle = true
			}
		}
		if usesNeedle {
			injectAt[i] = itemIndent
		}
	}
	if len(injectAt) == 0 {
		return doc
	}
	out := make([]string, 0, len(lines)+len(injectAt)*9)
	for i, line := range lines {
		out = append(out, line)
		if ind, ok := injectAt[i]; ok {
			out = append(out,
				ind+"- name: Lowercase image repository",
				ind+"  id: "+lowercaseStepID,
				ind+"  env:",
				ind+"    OWNER: ${{ github.repository_owner }}",
				ind+"    REPO: ${{ github.event.repository.name }}",
				ind+"  run: |",
				ind+`    echo "owner=$(printf '%s' "$OWNER" | tr '[:upper:]' '[:lower:]')" >> "$GITHUB_OUTPUT"`,
				ind+`    echo "repo=$(printf '%s' "$REPO" | tr '[:upper:]' '[:lower:]')" >> "$GITHUB_OUTPUT"`,
			)
		}
	}
	return strings.Join(out, "\n")
}
