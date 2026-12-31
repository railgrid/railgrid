//go:build linux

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

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const (
	runtimeConfigFileName = "runtime-config.json"

	syncModeFull  = "full"
	syncModeDelta = "delta"

	maxRuntimeCommandBytes = 4096
	maxRuntimeWatchPaths   = 64
	maxRuntimePathBytes    = 256
)

// sandboxRuntimeConfig is the per-project execution overlay applied on top of
// the Template's defaults. It is stored strictly in coordinator-owned state
// (RAILGRID_DEV_STATE_DIR) and never permits overriding devImage.
type sandboxRuntimeConfig struct {
	AppDir         string   `json:"appDir,omitempty"`
	InstallCommand string   `json:"installCommand,omitempty"`
	StartCommand   string   `json:"startCommand,omitempty"`
	WatchPaths     []string `json:"watchPaths,omitempty"`
	StartAtRoot    bool     `json:"startAtRoot,omitempty"`
}

// reloadExecution pairs a shell command with the repo-relative directory
// inside RAILGRID_DEV_WORKDIR where it executes ("." means workspace root).
type reloadExecution struct {
	Command string `json:"command"`
	Dir     string `json:"dir,omitempty"`
}

func (c sandboxRuntimeConfig) normalizedAppDir() string {
	d := strings.TrimSpace(c.AppDir)
	if d == "" || d == "." {
		return "."
	}
	return path.Clean(d)
}

func (c sandboxRuntimeConfig) effectiveStartDir() string {
	if c.StartAtRoot {
		return "."
	}
	return c.normalizedAppDir()
}

func (c sandboxRuntimeConfig) digest() string {
	norm := sandboxRuntimeConfig{
		AppDir:         c.normalizedAppDir(),
		InstallCommand: strings.TrimSpace(c.InstallCommand),
		StartCommand:   strings.TrimSpace(c.StartCommand),
		WatchPaths:     slices.Clone(c.WatchPaths),
		StartAtRoot:    c.StartAtRoot,
	}
	slices.Sort(norm.WatchPaths)
	raw, _ := json.Marshal(norm)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func normalizeRuntimeConfig(in sandboxRuntimeConfig) (sandboxRuntimeConfig, error) {
	out := sandboxRuntimeConfig{
		AppDir:         ".",
		InstallCommand: strings.TrimSpace(in.InstallCommand),
		StartCommand:   strings.TrimSpace(in.StartCommand),
		StartAtRoot:    in.StartAtRoot,
	}
	rawDir := strings.TrimSpace(in.AppDir)
	if rawDir != "" && rawDir != "." {
		if len(rawDir) > maxRuntimePathBytes || strings.ContainsRune(rawDir, '\x00') {
			return sandboxRuntimeConfig{}, fmt.Errorf("appDir must be at most %d bytes and contain no NUL", maxRuntimePathBytes)
		}
		clean, err := cleanWorkspacePath(rawDir)
		if err != nil {
			return sandboxRuntimeConfig{}, fmt.Errorf("invalid appDir: %w", err)
		}
		if err := validateManagedWorkspacePath(clean); err != nil {
			return sandboxRuntimeConfig{}, fmt.Errorf("invalid appDir: %w", err)
		}
		out.AppDir = clean
	}
	if len(out.InstallCommand) > maxRuntimeCommandBytes || strings.ContainsRune(out.InstallCommand, '\x00') {
		return sandboxRuntimeConfig{}, fmt.Errorf("installCommand must be at most %d bytes and contain no NUL", maxRuntimeCommandBytes)
	}
	if len(out.StartCommand) > maxRuntimeCommandBytes || strings.ContainsRune(out.StartCommand, '\x00') {
		return sandboxRuntimeConfig{}, fmt.Errorf("startCommand must be at most %d bytes and contain no NUL", maxRuntimeCommandBytes)
	}
	if len(in.WatchPaths) > maxRuntimeWatchPaths {
		return sandboxRuntimeConfig{}, fmt.Errorf("watchPaths may contain at most %d entries", maxRuntimeWatchPaths)
	}
	seen := make(map[string]struct{}, len(in.WatchPaths))
	for i, raw := range in.WatchPaths {
		p := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
		if p == "" {
			continue
		}
		if len(p) > maxRuntimePathBytes || strings.ContainsRune(p, '\x00') {
			return sandboxRuntimeConfig{}, fmt.Errorf("watchPaths[%d] must be at most %d bytes and contain no NUL", i, maxRuntimePathBytes)
		}
		if path.IsAbs(p) {
			return sandboxRuntimeConfig{}, fmt.Errorf("watchPaths[%d]: absolute path %q is not allowed", i, raw)
		}
		for _, part := range strings.Split(p, "/") {
			if part == ".." {
				return sandboxRuntimeConfig{}, fmt.Errorf("watchPaths[%d]: path %q escapes workspace", i, raw)
			}
			if strings.EqualFold(part, ".git") {
				return sandboxRuntimeConfig{}, fmt.Errorf("watchPaths[%d]: reserved component %q is not allowed", i, part)
			}
		}
		clean := path.Clean(p)
		if clean == ".." || strings.HasPrefix(clean, "../") {
			return sandboxRuntimeConfig{}, fmt.Errorf("watchPaths[%d]: path %q escapes workspace", i, raw)
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out.WatchPaths = append(out.WatchPaths, clean)
	}
	slices.Sort(out.WatchPaths)
	return out, nil
}

func defaultRuntimeConfigFromEnv() (sandboxRuntimeConfig, error) {
	raw := sandboxRuntimeConfig{
		AppDir:         os.Getenv("RAILGRID_DEV_APP_DIR"),
		InstallCommand: os.Getenv("RAILGRID_DEV_INSTALL_COMMAND"),
		StartAtRoot:    strings.EqualFold(strings.TrimSpace(os.Getenv("RAILGRID_DEV_START_AT_ROOT")), "true"),
	}
	if wp := strings.TrimSpace(os.Getenv("RAILGRID_DEV_WATCH_PATHS")); wp != "" {
		if strings.HasPrefix(wp, "[") {
			var parsed []string
			if err := json.Unmarshal([]byte(wp), &parsed); err != nil {
				return sandboxRuntimeConfig{}, fmt.Errorf("RAILGRID_DEV_WATCH_PATHS is not a JSON string list: %w", err)
			}
			raw.WatchPaths = parsed
		} else {
			for _, item := range strings.Split(wp, ",") {
				if trimmed := strings.TrimSpace(item); trimmed != "" {
					raw.WatchPaths = append(raw.WatchPaths, trimmed)
				}
			}
		}
	}
	return normalizeRuntimeConfig(raw)
}

func readCoordinatorRuntimeConfig(stateDir string) (sandboxRuntimeConfig, bool, error) {
	if strings.TrimSpace(stateDir) == "" {
		return sandboxRuntimeConfig{}, false, nil
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, runtimeConfigFileName))
	if errors.Is(err, fs.ErrNotExist) {
		return sandboxRuntimeConfig{}, false, nil
	}
	if err != nil {
		return sandboxRuntimeConfig{}, false, err
	}
	var cfg sandboxRuntimeConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return sandboxRuntimeConfig{}, false, err
	}
	norm, err := normalizeRuntimeConfig(cfg)
	if err != nil {
		return sandboxRuntimeConfig{}, false, err
	}
	return norm, true, nil
}

func writeCoordinatorRuntimeConfig(stateDir string, cfg sandboxRuntimeConfig) error {
	if strings.TrimSpace(stateDir) == "" {
		return nil
	}
	norm, err := normalizeRuntimeConfig(cfg)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(norm)
	if err != nil {
		return err
	}
	target := filepath.Join(stateDir, runtimeConfigFileName)
	tmp, err := os.CreateTemp(stateDir, "."+runtimeConfigFileName+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	success := false
	defer func() {
		_ = tmp.Close()
		if !success {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	success = true
	return nil
}

type manifestEcosystem string

const (
	ecosystemUnknown manifestEcosystem = ""
	ecosystemNode    manifestEcosystem = "node"
	ecosystemGo      manifestEcosystem = "go"
	ecosystemPython  manifestEcosystem = "python"
	ecosystemRust    manifestEcosystem = "rust"
	ecosystemRuby    manifestEcosystem = "ruby"
)

func allManifestEcosystems() map[manifestEcosystem]bool {
	return map[manifestEcosystem]bool{
		ecosystemNode:   true,
		ecosystemGo:     true,
		ecosystemPython: true,
		ecosystemRust:   true,
		ecosystemRuby:   true,
	}
}

func manifestEcosystemOf(p string) manifestEcosystem {
	base := path.Base(path.Clean(strings.TrimSpace(p)))
	switch base {
	case "pnpm-lock.yaml", "pnpm-workspace.yaml",
		"package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "bun.lockb", "bun.lock", "package.json":
		return ecosystemNode
	case "go.mod", "go.sum", "go.work", "go.work.sum":
		return ecosystemGo
	case "uv.lock", "poetry.lock", "pyproject.toml", "requirements.txt", "Pipfile", "Pipfile.lock":
		return ecosystemPython
	case "Cargo.lock", "Cargo.toml":
		return ecosystemRust
	case "Gemfile", "Gemfile.lock":
		return ecosystemRuby
	default:
		return ecosystemUnknown
	}
}

// isRootWorkspaceManifestOrLockfile reports whether p is a dependency manifest
// or lockfile sitting directly at the workspace root (no directory prefix).
// Keep aligned with development/closure.go:isRootWorkspaceManifest.
func isRootWorkspaceManifestOrLockfile(p string) bool {
	p = path.Clean(strings.TrimSpace(p))
	if strings.Contains(p, "/") {
		return false
	}
	return manifestEcosystemOf(p) != ecosystemUnknown
}

// workspaceRootManifestEcosystems returns the set of dependency ecosystems that
// have at least one regular manifest or lockfile at the workspace root.
func workspaceRootManifestEcosystems(root *os.Root) map[manifestEcosystem]bool {
	if root == nil {
		return nil
	}
	dir, err := root.Open(".")
	if err != nil {
		return nil
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil
	}
	var out map[manifestEcosystem]bool
	for _, name := range names {
		if strings.Contains(name, "/") {
			continue
		}
		eco := manifestEcosystemOf(name)
		if eco == ecosystemUnknown {
			continue
		}
		if info, statErr := root.Lstat(name); statErr == nil && info.Mode().IsRegular() {
			if out == nil {
				out = make(map[manifestEcosystem]bool)
			}
			out[eco] = true
		}
	}
	return out
}

func isLockfileOrManifest(p string) bool {
	return manifestEcosystemOf(p) != ecosystemUnknown
}

// matchGlob matches pattern against target (both slash-separated,
// workspace-relative). It supports "**" spanning zero or more path segments
// and treats bare directory paths (without glob metacharacters) as matching
// the path itself or descendants beneath it.
func matchGlob(pattern, target string) bool {
	raw := strings.TrimSpace(pattern)
	if raw == "" {
		return false
	}
	pattern = strings.TrimPrefix(path.Clean(raw), "./")
	target = strings.TrimPrefix(path.Clean(strings.TrimSpace(target)), "./")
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
	return matchGlobSegments(collapseDoubleStarSegments(strings.Split(pattern, "/")), strings.Split(target, "/"))
}

func collapseDoubleStarSegments(segs []string) []string {
	out := make([]string, 0, len(segs))
	for _, s := range segs {
		if s == "**" && len(out) > 0 && out[len(out)-1] == "**" {
			continue
		}
		out = append(out, s)
	}
	return out
}

// matchGlobSegments matches glob segments iteratively in O(N*M) time,
// mirroring workspace/sourceworkspace.go:matchSegments.
func matchGlobSegments(patSegs, pathSegs []string) bool {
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

// matchReloadRulePattern reports whether pattern matches target in a repo-
// relative workspace where the component lives at appDir.
func matchReloadRulePattern(pattern, target, appDir string) bool {
	pattern = strings.TrimPrefix(strings.TrimSpace(pattern), "./")
	if pattern == "" {
		return false
	}
	target = strings.TrimPrefix(path.Clean(strings.TrimSpace(target)), "./")
	if matchGlob(pattern, target) {
		return true
	}
	if !strings.Contains(pattern, "/") {
		if matchGlob(pattern, path.Base(target)) {
			return true
		}
	}
	if appDir != "" && appDir != "." {
		if matchGlob(path.Join(appDir, pattern), target) {
			return true
		}
	}
	return false
}

// matchAnyWatchPath reports whether any touched path matches any watchPath glob.
func matchAnyWatchPath(watchPaths, touched []string) bool {
	for _, wp := range watchPaths {
		for _, p := range touched {
			if matchGlob(wp, p) {
				return true
			}
		}
	}
	return false
}

// matchReloadExecutions resolves which reload commands must run for touched
// paths and what repo-relative directory each should run in.
//   - A root lockfile/manifest change triggers root (".").
//   - An explicit runtimeCfg.InstallCommand runs at "." when any root
//     lockfile/manifest changes (or at appDir when only appDir manifests change
//     and no root manifest exists in touched).
//   - Template reload rules matching root files run at "."; matches inside
//     appDir run at appDir.
func matchReloadExecutions(rules []reloadRule, runtimeCfg sandboxRuntimeConfig, touched []string) []reloadExecution {
	return matchReloadExecutionsWithRoot(rules, runtimeCfg, touched, false)
}

func matchReloadExecutionsWithRoot(rules []reloadRule, runtimeCfg sandboxRuntimeConfig, touched []string, hasRootManifest bool) []reloadExecution {
	var ecosystems map[manifestEcosystem]bool
	if hasRootManifest {
		ecosystems = allManifestEcosystems()
	}
	return matchReloadExecutionsWithEcosystems(rules, runtimeCfg, touched, ecosystems)
}

func matchReloadExecutionsWithEcosystems(rules []reloadRule, runtimeCfg sandboxRuntimeConfig, touched []string, rootEcosystems map[manifestEcosystem]bool) []reloadExecution {
	appDir := runtimeCfg.normalizedAppDir()
	var out []reloadExecution
	seen := map[reloadExecution]bool{}
	add := func(cmd, dir string) {
		cmd = strings.TrimSpace(cmd)
		if cmd == "" {
			return
		}
		if dir == "" {
			dir = "."
		}
		item := reloadExecution{Command: cmd, Dir: dir}
		if seen[item] {
			return
		}
		seen[item] = true
		out = append(out, item)
	}

	var (
		rootManifestChanged  bool
		appManifestChanged   bool
		otherManifestChanged bool
		appHasMatchingRoot   bool
		otherHasMatchingRoot bool
	)
	for _, p := range touched {
		clean := path.Clean(strings.TrimSpace(p))
		eco := manifestEcosystemOf(clean)
		if eco == ecosystemUnknown {
			continue
		}
		if isRootWorkspaceManifestOrLockfile(clean) {
			rootManifestChanged = true
		} else if appDir != "." && strings.HasPrefix(clean, appDir+"/") {
			appManifestChanged = true
			if rootEcosystems[eco] {
				appHasMatchingRoot = true
			}
		} else {
			otherManifestChanged = true
			if rootEcosystems[eco] {
				otherHasMatchingRoot = true
			}
		}
	}

	installCmd := strings.TrimSpace(runtimeCfg.InstallCommand)
	if installCmd != "" {
		if rootManifestChanged || otherHasMatchingRoot || appHasMatchingRoot {
			add(installCmd, ".")
		} else if appManifestChanged || otherManifestChanged {
			// Without a root manifest of the same ecosystem, run installCmd in
			// appDir rather than at "." where that ecosystem's manifest is absent.
			add(installCmd, appDir)
		}
	}

	for _, rule := range rules {
		matchedRoot := false
		matchedOther := false
		matchedOtherManifest := false
		allOtherManifestsHaveRoot := true
		matchedNonManifest := false
		for _, pattern := range rule.Paths {
			for _, p := range touched {
				clean := path.Clean(strings.TrimSpace(p))
				if !matchReloadRulePattern(pattern, clean, appDir) {
					continue
				}
				if isRootWorkspaceManifestOrLockfile(clean) {
					matchedRoot = true
				} else {
					matchedOther = true
					eco := manifestEcosystemOf(clean)
					if eco == ecosystemUnknown {
						matchedNonManifest = true
					} else {
						matchedOtherManifest = true
						if !rootEcosystems[eco] {
							allOtherManifestsHaveRoot = false
						}
					}
				}
			}
		}
		if installCmd != "" && !matchedNonManifest && (matchedRoot || matchedOther) {
			// An explicit installCommand replaces template rules that only
			// matched dependency manifests/lockfiles.
			continue
		}
		if matchedRoot || (matchedOtherManifest && allOtherManifestsHaveRoot && !matchedNonManifest) {
			add(rule.Command, ".")
		} else if matchedOther {
			add(rule.Command, appDir)
		}
	}
	return out
}

func reloadExecutionsCommands(items []reloadExecution) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		cmd := strings.TrimSpace(item.Command)
		if cmd == "" || seen[cmd] {
			continue
		}
		seen[cmd] = true
		out = append(out, cmd)
	}
	return out
}

func mergeReloadExecutions(groups ...[]reloadExecution) []reloadExecution {
	var out []reloadExecution
	seen := map[reloadExecution]bool{}
	for _, group := range groups {
		for _, item := range group {
			cmd := strings.TrimSpace(item.Command)
			if cmd == "" {
				continue
			}
			dir := item.Dir
			if dir == "" {
				dir = "."
			}
			norm := reloadExecution{Command: cmd, Dir: dir}
			if seen[norm] {
				continue
			}
			seen[norm] = true
			out = append(out, norm)
		}
	}
	return out
}

func reloadExecutionsFromCommands(commands []string, dir string) []reloadExecution {
	if len(commands) == 0 {
		return nil
	}
	if dir == "" {
		dir = "."
	}
	out := make([]reloadExecution, 0, len(commands))
	for _, cmd := range commands {
		if trimmed := strings.TrimSpace(cmd); trimmed != "" {
			out = append(out, reloadExecution{Command: trimmed, Dir: dir})
		}
	}
	return out
}

func declaredReloadExecutions(rules []reloadRule, carried []reloadExecution) []reloadExecution {
	declared := map[string]bool{}
	for _, rule := range rules {
		declared[strings.TrimSpace(rule.Command)] = true
	}
	var out []reloadExecution
	for _, item := range carried {
		cmd := strings.TrimSpace(item.Command)
		if cmd == "" || !declared[cmd] {
			continue
		}
		dir := strings.TrimSpace(item.Dir)
		if dir == "" {
			dir = "."
		}
		out = append(out, reloadExecution{Command: cmd, Dir: dir})
	}
	return out
}
