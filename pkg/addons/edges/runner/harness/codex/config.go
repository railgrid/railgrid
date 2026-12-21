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

package codex

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

const (
	codexConfigName     = "config.toml"
	maxCodexConfigBytes = 64 << 10
)

var errCodexConfigRejected = errors.New("codex config.toml is not an approved runner configuration")

type codexProjectConfig struct {
	TrustLevel string `toml:"trust_level"`
}

type codexConfig struct {
	SandboxMode           string                        `toml:"sandbox_mode"`
	Projects              map[string]codexProjectConfig `toml:"projects"`
	SandboxWorkspaceWrite *struct {
		NetworkAccess bool `toml:"network_access"`
	} `toml:"sandbox_workspace_write"`
}

// validateCodexConfig accepts managed checkout trust and the runner-local
// workspace network policy. Multiple checkout entries are permitted; the
// launch path is checked separately before starting a model process.
func validateCodexConfig(home, worktreeRoot string) (bool, error) {
	config, err := loadCodexConfig(home, worktreeRoot)
	return config != nil, err
}

func loadCodexConfig(home, worktreeRoot string) (*codexConfig, error) {
	path := filepath.Join(home, codexConfigName)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || !harness.TrustedFileOwner(info) {
		return nil, errCodexConfigRejected
	}
	root, err := normalizeWorktreeRoot(worktreeRoot)
	if err != nil {
		return nil, errCodexConfigRejected
	}
	if info.Size() < 0 || info.Size() > maxCodexConfigBytes {
		return nil, errCodexConfigRejected
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errCodexConfigRejected
	}
	defer func() { _ = f.Close() }()
	openedInfo, err := f.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) || openedInfo.Mode().Perm()&0022 != 0 || !harness.TrustedFileOwner(openedInfo) {
		return nil, errCodexConfigRejected
	}
	contents, err := io.ReadAll(io.LimitReader(f, maxCodexConfigBytes+1))
	if err != nil || len(contents) > maxCodexConfigBytes {
		return nil, errCodexConfigRejected
	}

	var parsed codexConfig
	metadata, err := toml.Decode(string(contents), &parsed)
	if err != nil || len(metadata.Undecoded()) != 0 || (len(parsed.Projects) == 0 && parsed.SandboxWorkspaceWrite == nil && !metadata.IsDefined("sandbox_mode")) {
		return nil, errCodexConfigRejected
	}
	if metadata.IsDefined("sandbox_mode") && parsed.SandboxMode != "workspace-write" && parsed.SandboxMode != "danger-full-access" {
		return nil, errCodexConfigRejected
	}
	for projectPath, project := range parsed.Projects {
		if project.TrustLevel != "trusted" && project.TrustLevel != "untrusted" {
			return nil, errCodexConfigRejected
		}
		if err := validateTrustProjectPath(root, projectPath); err != nil {
			return nil, errCodexConfigRejected
		}
	}
	return &parsed, nil
}

func normalizeWorktreeRoot(worktreeRoot string) (string, error) {
	if strings.TrimSpace(worktreeRoot) == "" || !filepath.IsAbs(worktreeRoot) {
		return "", errCodexConfigRejected
	}
	root := filepath.Clean(worktreeRoot)
	info, err := os.Lstat(root)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errCodexConfigRejected
		}
	} else {
		return "", errCodexConfigRejected
	}
	return root, nil
}

func validateTrustProjectPath(root, projectPath string) error {
	if !filepath.IsAbs(projectPath) || filepath.Clean(projectPath) != projectPath {
		return errCodexConfigRejected
	}
	rel, err := filepath.Rel(root, projectPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errCodexConfigRejected
	}
	parts := splitPath(rel)
	// Warm checkouts add a reserved namespace and a SHA-256 environment key.
	// Do not grant trust to the namespace or environment container itself.
	if len(parts) > 0 && parts[0] == ".environments" {
		if len(parts) != 3 || !validWarmEnvironmentKey(parts[1]) {
			return errCodexConfigRejected
		}
	} else if len(parts) > 0 && parts[0] == ".folder-worktrees" {
		if len(parts) != 3 {
			return errCodexConfigRejected
		}
	} else if len(parts) != 2 {
		return errCodexConfigRejected
	}
	return validateNoSymlinkComponents(root, projectPath)
}

// validWarmEnvironmentKey matches hex.EncodeToString(sha256(EnvironmentID))
// in the runner's warm checkout path producer (server/environment.go).
func validWarmEnvironmentKey(key string) bool {
	if len(key) != hex.EncodedLen(sha256.Size) {
		return false
	}
	for _, c := range key {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validateManagedWorktree(root, workdir string) error {
	if !filepath.IsAbs(workdir) || filepath.Clean(workdir) != workdir {
		return errCodexConfigRejected
	}
	if err := validateTrustProjectPath(root, workdir); err != nil {
		return err
	}
	info, err := os.Lstat(workdir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errCodexConfigRejected
	}
	return nil
}

func validateNoSymlinkComponents(root, candidate string) error {
	rootInfo, err := os.Lstat(root)
	if err == nil {
		if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
			return errCodexConfigRejected
		}
	} else {
		return errCodexConfigRejected
	}
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return errCodexConfigRejected
	}
	current := root
	for _, part := range splitPath(rel) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errCodexConfigRejected
		}
	}
	return nil
}

func splitPath(path string) []string {
	parts := strings.FieldsFunc(path, func(r rune) bool { return r == rune(filepath.Separator) })
	return parts
}

func (a *Adapter) validateLaunchConfiguration(workdir string) error {
	present, err := validateCodexConfig(a.cfg.Home, a.cfg.WorktreeRoot)
	if err != nil {
		return err
	}
	if matchedRoot, ok := acp.MatchAllowedWorkdir(workdir, a.cfg.AllowedWorkdirs); ok {
		resolvedDir, err := filepath.EvalSymlinks(workdir)
		if err != nil {
			return errCodexConfigRejected
		}
		return rejectLocalCodexConfiguration(matchedRoot, resolvedDir)
	}
	if !present && strings.TrimSpace(a.cfg.WorktreeRoot) == "" {
		return nil
	}
	root, err := normalizeWorktreeRoot(a.cfg.WorktreeRoot)
	if err != nil {
		return errCodexConfigRejected
	}
	if err := validateManagedWorktree(root, workdir); err != nil {
		return errCodexConfigRejected
	}
	return rejectLocalCodexConfiguration(root, workdir)
}

func rejectLocalCodexConfiguration(root, workdir string) error {
	current := workdir
	for {
		candidate := filepath.Join(current, ".codex")
		if _, err := os.Lstat(candidate); err == nil {
			return errCodexConfigRejected
		} else if !errors.Is(err, os.ErrNotExist) {
			return errCodexConfigRejected
		}
		if current == root {
			return nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return errCodexConfigRejected
		}
		current = parent
	}
}
