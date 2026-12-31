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

package development

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

const (
	syncModeFull  = "full"
	syncModeDelta = "delta"
)

// syncRuntimeConfig mirrors dev-agent's sandboxRuntimeConfig: per-project
// execution overrides applied on top of Template defaults. Never includes
// devImage.
type syncRuntimeConfig struct {
	AppDir         string   `json:"appDir,omitempty"`
	InstallCommand string   `json:"installCommand,omitempty"`
	StartCommand   string   `json:"startCommand,omitempty"`
	WatchPaths     []string `json:"watchPaths,omitempty"`
	StartAtRoot    bool     `json:"startAtRoot,omitempty"`
}

// ClosureConfig describes a Project's monorepo closure and optional
// development execution overrides.
type ClosureConfig struct {
	// Path is the normalized repo-relative project directory (default ".").
	Path string
	// IncludePaths lists shared repo-relative paths/globs included in the
	// dev-sandbox closure.
	IncludePaths []string
	// WorkflowFile is the optional repo-relative CI workflow path.
	WorkflowFile string
	// RootManifests lists root workspace manifests/lockfiles automatically
	// included alongside Path and IncludePaths.
	RootManifests []string
	// InstallCommand overrides the sandbox dependency-install command.
	InstallCommand string
	// StartCommand overrides the sandbox start command.
	StartCommand string
	// WatchPaths lists extra repo-relative globs that trigger reload/restart.
	WatchPaths []string
	// StartAtRoot runs StartCommand at /workspace instead of /workspace/<appDir>.
	StartAtRoot bool
}

func normalizeClosurePath(raw string) string {
	cleaned := strings.TrimPrefix(strings.TrimSpace(raw), "./")
	if cleaned == "" || cleaned == "." {
		return "."
	}
	cleaned = path.Clean(cleaned)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || path.IsAbs(cleaned) {
		return "."
	}
	return cleaned
}

// isMonorepoClosure reports whether cfg uses repo-relative closure syncing
// rather than the legacy root-stripping 1:1 layout.
func isMonorepoClosure(cfg ClosureConfig) bool {
	p := normalizeClosurePath(cfg.Path)
	return p != "." || len(cfg.IncludePaths) > 0 || len(cfg.RootManifests) > 0
}

func hasRuntimeOverrides(cfg ClosureConfig) bool {
	return strings.TrimSpace(cfg.InstallCommand) != "" ||
		strings.TrimSpace(cfg.StartCommand) != "" ||
		len(cfg.WatchPaths) > 0 ||
		cfg.StartAtRoot
}

// effectiveAppDir returns the repo-relative directory for a component within
// a project's repoPath.
func effectiveAppDir(repoPath, componentWorkspacePath string) string {
	rp := normalizeClosurePath(repoPath)
	wp := normalizeClosurePath(componentWorkspacePath)
	if rp == "." {
		return wp
	}
	if wp == "." {
		return rp
	}
	if rp == wp || strings.HasPrefix(rp, wp+"/") {
		return rp
	}
	return path.Join(rp, wp)
}

func runtimeConfigForComponent(cfg ClosureConfig, comp templateinfo.Component, agentSupportsRuntimeConfig bool) *syncRuntimeConfig {
	appDir := "."
	if isMonorepoClosure(cfg) {
		appDir = effectiveAppDir(cfg.Path, comp.WorkspacePath)
	}
	if !agentSupportsRuntimeConfig && !isMonorepoClosure(cfg) && !hasRuntimeOverrides(cfg) {
		return nil
	}
	return &syncRuntimeConfig{
		AppDir:         appDir,
		InstallCommand: strings.TrimSpace(cfg.InstallCommand),
		StartCommand:   strings.TrimSpace(cfg.StartCommand),
		WatchPaths:     slices.Clone(cfg.WatchPaths),
		StartAtRoot:    cfg.StartAtRoot,
	}
}

// isRootWorkspaceManifest reports whether p is a known workspace manifest or
// lockfile sitting directly at the repo root (no directory separator).
// Keep aligned with dev-agent/runtime_config.go:isRootWorkspaceManifestOrLockfile.
func isRootWorkspaceManifest(p string) bool {
	clean := path.Clean(strings.TrimSpace(p))
	if strings.Contains(clean, "/") {
		return false
	}
	switch clean {
	case "pnpm-workspace.yaml", "pnpm-lock.yaml",
		"package.json", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "bun.lockb", "bun.lock",
		"go.mod", "go.sum", "go.work", "go.work.sum",
		"pyproject.toml", "uv.lock", "poetry.lock", "requirements.txt", "Pipfile", "Pipfile.lock",
		"Cargo.toml", "Cargo.lock",
		"Gemfile", "Gemfile.lock":
		return true
	default:
		return false
	}
}

// detectRootManifests returns sorted root workspace manifest/lockfile paths
// present in files.
func detectRootManifests(files []syncFile) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range files {
		clean := path.Clean(strings.TrimSpace(f.Path))
		if isRootWorkspaceManifest(clean) && !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	sort.Strings(out)
	return out
}

// matchClosureGlob matches pattern against target (both slash-separated,
// repo-relative), supporting "**" spanning zero or more segments and bare
// directory prefixes (e.g. "packages/ui" matches "packages/ui/Button.tsx").
// Empty patterns return false.
func matchClosureGlob(pattern, target string) bool {
	raw := strings.TrimSpace(pattern)
	if raw == "" {
		return false
	}
	pattern = strings.TrimPrefix(path.Clean(raw), "./")
	target = strings.TrimPrefix(path.Clean(strings.ReplaceAll(target, "\\", "/")), "./")
	if pattern == "" {
		return false
	}
	if pattern == "." || pattern == "**" {
		return true
	}
	if !strings.ContainsAny(pattern, "*?[") {
		return target == pattern || strings.HasPrefix(target, pattern+"/")
	}
	if !strings.Contains(pattern, "**") {
		ok, err := path.Match(pattern, target)
		return err == nil && ok
	}
	return matchClosureSegments(collapseClosureDoubleStars(strings.Split(pattern, "/")), strings.Split(target, "/"))
}

func collapseClosureDoubleStars(segs []string) []string {
	out := make([]string, 0, len(segs))
	for _, s := range segs {
		if s == "**" && len(out) > 0 && out[len(out)-1] == "**" {
			continue
		}
		out = append(out, s)
	}
	return out
}

// matchClosureSegments matches glob segments iteratively in O(N*M) time,
// mirroring workspace/sourceworkspace.go:matchSegments.
func matchClosureSegments(patSegs, pathSegs []string) bool {
	pi, si := 0, 0
	starPI, starSI := -1, -1
	for si < len(pathSegs) {
		if pi < len(patSegs) && patSegs[pi] == "**" {
			starPI = pi
			starSI = si
			pi++
			continue
		}
		if pi < len(patSegs) {
			if ok, err := path.Match(patSegs[pi], pathSegs[si]); err == nil && ok {
				pi++
				si++
				continue
			}
		}
		if starPI >= 0 {
			pi = starPI + 1
			starSI++
			si = starSI
			continue
		}
		return false
	}
	for pi < len(patSegs) && patSegs[pi] == "**" {
		pi++
	}
	return pi == len(patSegs)
}

// cleanClosureFilePath normalizes a repo-relative file path while allowing
// spaces inside filenames (e.g. "apps/web/public/My Logo.png"). Control
// characters, absolute paths, "..", and ".git" segments are rejected.
func cleanClosureFilePath(relPath string) (string, bool) {
	raw := strings.ReplaceAll(relPath, "\\", "/")
	if raw == "" {
		return "", false
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	if strings.HasPrefix(raw, "/") || path.IsAbs(raw) {
		return "", false
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." || strings.EqualFold(seg, ".git") {
			return "", false
		}
	}
	clean := strings.TrimPrefix(path.Clean(raw), "./")
	if clean == "" || clean == "." {
		return "", false
	}
	return clean, true
}

// matchesComponentClosure reports whether repo-relative relPath belongs to
// the component's scoped closure.
func matchesComponentClosure(relPath string, cfg ClosureConfig, componentWorkspacePath string) bool {
	clean, ok := cleanClosureFilePath(relPath)
	if !ok {
		return false
	}
	if isRootWorkspaceManifest(clean) {
		return true
	}
	for _, rm := range cfg.RootManifests {
		if matchClosureGlob(rm, clean) {
			return true
		}
	}
	rp := normalizeClosurePath(cfg.Path)
	if rp == "." || clean == rp || strings.HasPrefix(clean, rp+"/") {
		return true
	}
	appDir := effectiveAppDir(rp, componentWorkspacePath)
	if appDir == "." || clean == appDir || strings.HasPrefix(clean, appDir+"/") {
		return true
	}
	if wf := strings.TrimPrefix(path.Clean(strings.TrimSpace(cfg.WorkflowFile)), "./"); wf != "" && wf != "." && clean == wf {
		return true
	}
	for _, inc := range cfg.IncludePaths {
		if matchClosureGlob(inc, clean) {
			return true
		}
	}
	for _, wp := range cfg.WatchPaths {
		if matchClosureGlob(wp, clean) {
			return true
		}
	}
	return false
}

// routeClosureFiles routes files to components:
//   - For legacy 1:1 projects (path=="." and no includePaths/rootManifests), it
//     delegates verbatim to routeFiles (prefix stripping preserved).
//   - For monorepo projects, it preserves real repo-relative paths and sends
//     each component its scoped closure (path/** + includePaths + root
//     manifests + workflowFile + watchPaths).
func routeClosureFiles(files []syncFile, components map[string]templateinfo.Component, cfg ClosureConfig) map[string][]syncFile {
	if !isMonorepoClosure(cfg) {
		return routeFiles(files, components)
	}
	out := make(map[string][]syncFile, len(components))
	for component, comp := range components {
		for _, f := range files {
			if matchesComponentClosure(f.Path, cfg, comp.WorkspacePath) {
				out[component] = append(out[component], f)
			}
		}
	}
	return out
}

// routeClosureDeletedPaths mirrors routeClosureFiles for deleted paths.
func routeClosureDeletedPaths(paths []string, components map[string]templateinfo.Component, cfg ClosureConfig) map[string][]string {
	if !isMonorepoClosure(cfg) {
		return routeDeletedPaths(paths, components)
	}
	out := make(map[string][]string, len(components))
	for component, comp := range components {
		for _, raw := range paths {
			clean, ok := cleanClosureFilePath(raw)
			if ok && matchesComponentClosure(clean, cfg, comp.WorkspacePath) {
				out[component] = append(out[component], clean)
			}
		}
		sort.Strings(out[component])
	}
	return out
}

// validateToolchainsForClosure validates each component's toolchain manifest.
// In monorepo mode it walks up parent directories from effectiveAppDir to "."
// (/workspace root), so a root pnpm/npm/Go/Python workspace manifest satisfies
// toolchain validation for apps/web or cmd/api.
func validateToolchainsForClosure(routed map[string][]syncFile, components map[string]templateinfo.Component, cfg ClosureConfig) error {
	if !isMonorepoClosure(cfg) {
		return validateToolchains(routed, components)
	}
	names := make([]string, 0, len(routed))
	for name := range routed {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		files := routed[name]
		if len(files) == 0 {
			continue
		}
		comp, ok := components[name]
		if !ok {
			continue
		}
		manifest, known := toolchainManifests[comp.Toolchain]
		if !known || startCommandHandlesMissingManifest(comp.StartCommand, manifest.Files) {
			continue
		}
		accepted := slices.Clone(manifest.Files)
		if comp.Toolchain == "go" || comp.Toolchain == "addon" {
			accepted = append(accepted, "go.work")
		}
		appDir := effectiveAppDir(cfg.Path, comp.WorkspacePath)
		if filesContainManifestWalkingUp(files, appDir, accepted) {
			continue
		}
		where := appDir
		if where == "." {
			where = "the workspace root"
		} else {
			where += "/ (or any parent directory up to workspace root)"
		}
		return &preconditionError{msg: fmt.Sprintf(
			"component %q has no %s in %s; the %s (%s) development sandbox needs one — %s, or skip the sandbox and promote. The sandbox has no other toolchain installed and starts this component with: %s",
			name, humanizeManifests(manifest.Files), where, manifest.Label, comp.Toolchain, manifest.Hint, summarizeStartCommand(comp.StartCommand))}
	}
	return nil
}

// filesContainManifestWalkingUp checks startDir, then each parent directory up
// to "." (the workspace root), for any filename in accepted.
func filesContainManifestWalkingUp(files []syncFile, startDir string, accepted []string) bool {
	present := make(map[string]struct{}, len(files))
	for _, f := range files {
		present[strings.TrimPrefix(path.Clean(strings.TrimSpace(f.Path)), "./")] = struct{}{}
	}
	dir := normalizeClosurePath(startDir)
	for {
		for _, name := range accepted {
			candidate := name
			if dir != "." {
				candidate = path.Join(dir, name)
			}
			if _, ok := present[candidate]; ok {
				return true
			}
		}
		if dir == "." {
			return false
		}
		parent := path.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

// ProjectClosureConfig builds the monorepo ClosureConfig and execution
// overrides for p.
func ProjectClosureConfig(p *appsv1alpha1.Project) ClosureConfig {
	cfg := ClosureConfig{Path: "."}
	if p == nil {
		return cfg
	}
	if p.Spec.Repository != nil {
		cfg.Path = normalizeClosurePath(p.Spec.Repository.Path)
		cfg.IncludePaths = slices.Clone(p.Spec.Repository.IncludePaths)
		cfg.WorkflowFile = strings.TrimSpace(p.Spec.Repository.WorkflowFile)
	}
	if p.Spec.Development != nil {
		cfg.InstallCommand = strings.TrimSpace(p.Spec.Development.InstallCommand)
		cfg.StartCommand = strings.TrimSpace(p.Spec.Development.StartCommand)
		cfg.WatchPaths = slices.Clone(p.Spec.Development.WatchPaths)
		cfg.StartAtRoot = startCommandTargetsRepoRoot(cfg.StartCommand, cfg.Path)
	}
	return cfg
}

// startCommandTargetsRepoRoot reports whether an explicit Project startCommand
// override is written to run from the repo root (e.g. pnpm --filter, turbo, or
// referencing the project path prefix) rather than inside <appDir>.
func startCommandTargetsRepoRoot(cmd, repoPath string) bool {
	if cmd == "" || repoPath == "" || repoPath == "." {
		return false
	}
	tokens := strings.Fields(cmd)
	if len(tokens) == 0 {
		return false
	}
	normRepo := normalizeClosurePath(repoPath)
	isWorkspaceTool := false
	for _, tok := range tokens {
		if tok == "&&" || tok == "||" || tok == ";" || tok == "|" {
			isWorkspaceTool = false
			continue
		}
		base := path.Base(tok)
		if base == "pnpm" || base == "npm" || base == "yarn" || base == "bun" {
			isWorkspaceTool = true
		}
		if base == "turbo" {
			return true
		}
		if tok == "--filter" || strings.HasPrefix(tok, "--filter=") {
			return true
		}
		if tok == "--workspace" || strings.HasPrefix(tok, "--workspace=") || (isWorkspaceTool && (tok == "-w" || tok == "workspace")) {
			return true
		}
		trimmed := strings.Trim(tok, `"'`)
		trimmed = strings.TrimPrefix(trimmed, "./")
		if trimmed == normRepo || strings.HasPrefix(trimmed, normRepo+"/") {
			return true
		}
	}
	return false
}

func projectEffectiveAppDir(p *appsv1alpha1.Project, comp templateinfo.Component) string {
	cfg := ProjectClosureConfig(p)
	if !isMonorepoClosure(cfg) {
		return "."
	}
	return effectiveAppDir(cfg.Path, comp.WorkspacePath)
}

func toWorkspaceClosure(cfg ClosureConfig) workspace.ClosureSpec {
	var includes []string
	seen := make(map[string]struct{}, len(cfg.IncludePaths)+len(cfg.WatchPaths))
	for _, raw := range cfg.IncludePaths {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			if _, ok := seen[trimmed]; !ok {
				seen[trimmed] = struct{}{}
				includes = append(includes, trimmed)
			}
		}
	}
	for _, raw := range cfg.WatchPaths {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			if _, ok := seen[trimmed]; !ok {
				seen[trimmed] = struct{}{}
				includes = append(includes, trimmed)
			}
		}
	}
	return workspace.ClosureSpec{
		Path:          normalizeClosurePath(cfg.Path),
		IncludePaths:  includes,
		WorkflowFile:  strings.TrimSpace(cfg.WorkflowFile),
		RootManifests: slices.Clone(cfg.RootManifests),
	}
}

// IsClosureAffectedByChanges reports whether any path in changedPaths touches
// cfg's closure (used by the development controller to fan out shared
// includePath / root-lockfile edits across all affected Projects).
func IsClosureAffectedByChanges(changedPaths []string, cfg ClosureConfig, components map[string]templateinfo.Component) bool {
	return isClosureAffectedByChanges(changedPaths, cfg, components)
}

// isClosureAffectedByChanges reports whether any path in changedPaths touches
// cfg's closure.
func isClosureAffectedByChanges(changedPaths []string, cfg ClosureConfig, components map[string]templateinfo.Component) bool {
	for _, p := range changedPaths {
		if len(components) == 0 {
			if matchesComponentClosure(p, cfg, ".") {
				return true
			}
			continue
		}
		for _, comp := range components {
			if matchesComponentClosure(p, cfg, comp.WorkspacePath) {
				return true
			}
		}
	}
	return false
}
