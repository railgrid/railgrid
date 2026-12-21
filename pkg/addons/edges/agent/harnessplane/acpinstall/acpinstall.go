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

// Package acpinstall manages pinned ACP adapter installations for Claude Code
// (`@agentclientprotocol/claude-agent-acp`) and Codex
// (`@agentclientprotocol/codex-acp`) under the edge agent's runner state root.
package acpinstall

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/utils/safeio"
)

const (
	// ClaudeACPVersion is the pinned @agentclientprotocol/claude-agent-acp release.
	ClaudeACPVersion = "v0.118.1"
	// CodexACPVersion is the pinned @agentclientprotocol/codex-acp npm version.
	CodexACPVersion = "2.16.1"

	// InstallRootDir is the subdirectory under StateRoot holding managed adapters.
	InstallRootDir = ".acp-adapters"

	defaultDownloadTimeout = 5 * time.Minute
	maxArchiveBytes        = 512 << 20
	maxExtractedFileBytes  = 512 << 20
)

//go:embed codex-package.json
var codexPackageJSON []byte

//go:embed codex-package-lock.json
var codexPackageLockJSON []byte

type releaseAsset struct {
	filename string
	sha256   string
	isZip    bool
}

// Pinned SHA-256 digests fetched directly from GitHub Releases for v0.118.1.
var claudeACPAssets = map[string]releaseAsset{ //nolint:gochecknoglobals // immutable pinned release manifest
	"linux/amd64": {
		filename: "claude-agent-acp-linux-x64.tar.gz",
		sha256:   "803c87cf98d0b4e2b2ac14bf7d29b8c95618df77f6be6bf6b6d1170ec6b568d3",
	},
	"linux/arm64": {
		filename: "claude-agent-acp-linux-arm64.tar.gz",
		sha256:   "fe94ba58d0057920098b038c367af9ccf8bdc129cdaaf4f158876b22a54907bb",
	},
	"darwin/amd64": {
		filename: "claude-agent-acp-darwin-x64.zip",
		sha256:   "e3a36cbbeb9bd322ece5c8acd032a07858ad50a3a2f6b26a796caf1d8d7c54a5",
		isZip:    true,
	},
	"darwin/arm64": {
		filename: "claude-agent-acp-darwin-arm64.zip",
		sha256:   "70b58429c886114e06c808ae7f3fa5367999920d2859eceaff6321aa431cabf0",
		isZip:    true,
	},
	"windows/amd64": {
		filename: "claude-agent-acp-windows-x64.zip",
		sha256:   "85c91056fc299783b94dbb2bf73589b8f13b5ed77320baefcf75f867ea39222b",
		isZip:    true,
	},
	"windows/arm64": {
		filename: "claude-agent-acp-windows-arm64.zip",
		sha256:   "8736f2bed479f92ae9531d43a0fc47308d506ba5d456034cb2c4c7bbe1ac7019",
		isZip:    true,
	},
}

// Options configures managed adapter installation.
type Options struct {
	// StateRoot is the runner state root directory (e.g. ~/.railgrid/runners/<edge>).
	StateRoot string
	// UID/GID own the installed files when the agent runs as root. Leave 0,0
	// when running as the runner account itself.
	UID int
	GID int
	// AccountHome is the runner account's home directory, searched when locating
	// preinstalled adapters so root-only binaries are not picked for an unprivileged runner.
	AccountHome string
	// Accessible reports whether the runner account can execute path.
	Accessible func(string) bool
	// HTTPClient overrides the HTTP client used for downloads.
	HTTPClient *http.Client
	// ClaudeBaseURL overrides the GitHub release download base URL (for tests/mirrors).
	ClaudeBaseURL string
	// Offline disables network downloads and only checks already-installed binaries.
	Offline bool
	// Force reinstalls even when the pinned version is already present.
	Force bool
	// Platform overrides GOOS/GOARCH for tests.
	Platform string
}

// BaseBinaryName returns the platform-independent ACP adapter executable stem
// (without Windows extensions) for a harness selector.
func BaseBinaryName(harnessName string) string {
	switch harnessName {
	case "claude":
		return "claude-agent-acp"
	case "codex":
		return "codex-acp"
	case "antigravity":
		return "agy"
	default:
		return ""
	}
}

// BinaryName returns the expected managed ACP adapter executable name for a
// harness selector on the current OS.
func BinaryName(harnessName string) string {
	return binaryNameForOS(runtime.GOOS, harnessName)
}

func binaryNameForOS(goos, harnessName string) string {
	base := BaseBinaryName(harnessName)
	if base == "" || goos != "windows" {
		return base
	}
	switch harnessName {
	case "claude":
		return base + ".exe"
	case "codex":
		return base + ".cmd"
	default:
		return base
	}
}

// IsAdapterBinary reports whether path names the ACP adapter executable for
// harnessName on the current OS (accepting Windows executable extensions such
// as .exe and .cmd case-insensitively).
func IsAdapterBinary(harnessName, path string) bool {
	return isAdapterBinaryForOS(runtime.GOOS, harnessName, path)
}

func isAdapterBinaryForOS(goos, harnessName, path string) bool {
	base := BaseBinaryName(harnessName)
	if base == "" || strings.TrimSpace(path) == "" {
		return false
	}
	if goos != "windows" {
		return filepath.Base(path) == base
	}
	// Split on both / and \ so Windows paths evaluate identically on non-Windows hosts/tests.
	name := path
	if idx := strings.LastIndexAny(path, `/\`); idx >= 0 {
		name = path[idx+1:]
	}
	ext := filepath.Ext(name)
	if ext == "" {
		return false
	}
	stem := strings.TrimSuffix(name, ext)
	if !strings.EqualFold(stem, base) {
		return false
	}
	return harness.HasWindowsExecutableExt(name, os.Getenv("PATHEXT"))
}

// InstallDir returns the version-pinned directory for harnessName under stateRoot.
func InstallDir(stateRoot, harnessName string) string {
	if strings.TrimSpace(stateRoot) == "" {
		return ""
	}
	switch harnessName {
	case "claude":
		return filepath.Join(stateRoot, InstallRootDir, "claude-agent-acp", ClaudeACPVersion)
	case "codex":
		return filepath.Join(stateRoot, InstallRootDir, "codex-acp", CodexACPVersion)
	default:
		return ""
	}
}

// ManagedBinaryPath returns the expected executable path of the pinned adapter.
func ManagedBinaryPath(stateRoot, harnessName string) string {
	dir := InstallDir(stateRoot, harnessName)
	if dir == "" {
		return ""
	}
	switch harnessName {
	case "claude":
		return filepath.Join(dir, BinaryName("claude"))
	case "codex":
		return filepath.Join(dir, "node_modules", ".bin", BinaryName("codex"))
	default:
		return ""
	}
}

// FindInstalled returns the managed pinned adapter binary path if it exists and
// is executable, or "" otherwise. It performs no network access.
func FindInstalled(stateRoot, harnessName string) string {
	path := ManagedBinaryPath(stateRoot, harnessName)
	if path != "" && isExecutable(path) {
		return path
	}
	return ""
}

func managedDirOwner() (int, int) {
	return 0, 0
}

func existingAccessible(opts Options, harnessName string) string {
	existing := FindInstalled(opts.StateRoot, harnessName)
	if existing == "" {
		return ""
	}
	if opts.Accessible != nil && !opts.Accessible(existing) {
		return ""
	}
	return existing
}

func npmInstallEnv(npmDir, npmHome, npmCache, tmpDir string) []string {
	return npmInstallEnvForOS(runtime.GOOS, npmDir, npmHome, npmCache, tmpDir)
}

func npmInstallEnvForOS(goos, npmDir, npmHome, npmCache, tmpDir string) []string {
	pathVal := npmDir
	if cur := os.Getenv("PATH"); cur != "" {
		pathVal = npmDir + string(os.PathListSeparator) + cur
	}
	env := []string{
		"PATH=" + pathVal,
		"HOME=" + npmHome,
		"npm_config_cache=" + npmCache,
		"TMPDIR=" + tmpDir,
	}
	if goos == "windows" {
		env = append(env,
			"USERPROFILE="+npmHome,
			"APPDATA="+filepath.Join(npmHome, "AppData", "Roaming"),
			"LOCALAPPDATA="+filepath.Join(npmHome, "AppData", "Local"),
			"TEMP="+tmpDir,
			"TMP="+tmpDir,
		)
		for _, key := range []string{
			"SystemRoot", "WINDIR", "ComSpec", "PATHEXT",
			"ProgramFiles", "ProgramData",
		} {
			if val, ok := os.LookupEnv(key); ok && val != "" {
				env = append(env, key+"="+val)
			}
		}
	}
	for _, key := range []string{
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "no_proxy",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS",
	} {
		if val, ok := os.LookupEnv(key); ok && val != "" {
			env = append(env, key+"="+val)
		}
	}
	return env
}

func ensureManagedDir(path string, dirUID, dirGID int) error {
	if err := safeio.EnsureDir(path, 0o755, dirUID, dirGID); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		if err := os.Lchown(path, 0, 0); err != nil {
			return err
		}
		if err := os.Chmod(path, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func verifyNoEscapingSymlinks(root string) error {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return err
	}
	return filepath.Walk(realRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		realTarget, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("symlink %q cannot be resolved: %w", path, err)
		}
		rel, err := filepath.Rel(realRoot, realTarget)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("symlink %q escapes staging dir (%q)", path, realTarget)
		}
		return nil
	})
}

func chmodReadableTree(root string) error {
	return filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		perm := info.Mode().Perm()
		hasSpecial := info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0
		if info.IsDir() {
			if hasSpecial || perm != 0o755 {
				return os.Chmod(path, 0o755)
			}
			return nil
		}
		want := os.FileMode(0o644)
		if perm&0o111 != 0 {
			want = 0o755
		}
		if hasSpecial || perm != want {
			return os.Chmod(path, want)
		}
		return nil
	})
}

const maxCopyTreeBytes int64 = 512 << 20

func relativeLinkStaysInsideRoot(childRel, linkTarget string) bool {
	if linkTarget == "" || filepath.IsAbs(linkTarget) || strings.HasPrefix(linkTarget, "/") {
		return false
	}
	dir := filepath.ToSlash(filepath.Dir(childRel))
	depth := 0
	if dir != "." && dir != "" {
		depth = len(strings.Split(dir, "/"))
	}
	for _, seg := range strings.Split(filepath.ToSlash(linkTarget), "/") {
		switch seg {
		case "", ".":
		case "..":
			depth--
			if depth < 0 {
				return false
			}
		default:
			depth++
		}
	}
	return true
}

// copyVerifiedTree copies regular files and syntactically bounded relative
// symlinks into fresh inodes inside dstRoot. Callers must still run
// verifyNoEscapingSymlinks(dstRoot) before activating dstRoot to reject
// multi-hop symlink chains.
func copyVerifiedTree(srcRoot, dstRoot string) error {
	src, err := os.OpenRoot(srcRoot)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	if err := os.MkdirAll(dstRoot, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(dstRoot, 0o755); err != nil {
		return err
	}
	var totalBytes int64
	var walk func(rel string) error
	walk = func(rel string) error {
		dirF, err := openRootDir(src, rel)
		if err != nil {
			return err
		}
		entries, err := dirF.ReadDir(-1)
		closeErr := dirF.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		for _, entry := range entries {
			name := entry.Name()
			if rel == "." && (name == ".npm-home" || name == ".npm-cache") {
				continue
			}
			childRel := name
			if rel != "." {
				childRel = filepath.Join(rel, name)
			}
			info, err := src.Lstat(childRel)
			if err != nil {
				return err
			}
			dstPath := filepath.Join(dstRoot, childRel)
			mode := info.Mode()
			switch {
			case mode.IsDir():
				if err := os.Mkdir(dstPath, 0o755); err != nil {
					return err
				}
				if err := os.Chmod(dstPath, 0o755); err != nil {
					return err
				}
				if err := walk(childRel); err != nil {
					return err
				}
			case mode&os.ModeSymlink != 0:
				linkTarget, err := src.Readlink(childRel)
				if err != nil {
					return err
				}
				if !relativeLinkStaysInsideRoot(childRel, linkTarget) {
					return fmt.Errorf("symlink %q escapes staging dir (%q)", childRel, linkTarget)
				}
				if err := os.Symlink(linkTarget, dstPath); err != nil {
					return err
				}
			case mode.IsRegular():
				wantMode := os.FileMode(0o644)
				if mode.Perm()&0o111 != 0 {
					wantMode = 0o755
				}
				f, err := openRootRegular(src, childRel)
				if err != nil {
					return err
				}
				srcInfo, err := f.Stat()
				if err != nil {
					_ = f.Close()
					return err
				}
				if !srcInfo.Mode().IsRegular() || !os.SameFile(info, srcInfo) {
					_ = f.Close()
					return fmt.Errorf("refusing replaced or non-regular file %q", childRel)
				}
				dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, wantMode) //nolint:gosec // fresh root-owned file in quarantine dir
				if err != nil {
					_ = f.Close()
					return err
				}
				n, copyErr := io.Copy(dst, io.LimitReader(f, maxExtractedFileBytes+1))
				closeSrcErr := f.Close()
				chmodErr := dst.Chmod(wantMode)
				closeDstErr := dst.Close()
				if copyErr != nil {
					return copyErr
				}
				if n > maxExtractedFileBytes {
					return fmt.Errorf("file %q exceeds max size (%d bytes)", childRel, maxExtractedFileBytes)
				}
				totalBytes += n
				if totalBytes > maxCopyTreeBytes {
					return fmt.Errorf("codex-acp tree exceeds max size (%d bytes)", maxCopyTreeBytes)
				}
				if closeSrcErr != nil {
					return closeSrcErr
				}
				if chmodErr != nil {
					return chmodErr
				}
				if closeDstErr != nil {
					return closeDstErr
				}
			default:
				return fmt.Errorf("refusing special file %q (mode %v)", childRel, mode)
			}
		}
		return nil
	}
	return walk(".")
}

// Ensure guarantees that the pinned ACP adapter binary for harnessName is
// installed and ready to run, returning its absolute path.
// Antigravity ships ACP natively inside `agy` and is not managed here.
func Ensure(ctx context.Context, opts Options, harnessName string) (string, error) {
	if harnessName != "claude" && harnessName != "codex" {
		return "", fmt.Errorf("acpinstall: unsupported harness %q (supported: claude, codex)", harnessName)
	}
	if strings.TrimSpace(opts.StateRoot) == "" {
		return "", errors.New("acpinstall: StateRoot is required")
	}
	if !opts.Force {
		if existing := existingAccessible(opts, harnessName); existing != "" {
			return existing, nil
		}
	}
	offline := opts.Offline || envTruthy("RAILGRID_ACP_INSTALL_OFFLINE")
	if offline {
		if fallback := findPreinstalled(harnessName, opts); fallback != "" {
			return fallback, nil
		}
		return "", fmt.Errorf("acpinstall: %s ACP adapter is not installed and offline mode is enabled", harnessName)
	}

	dirUID, dirGID := managedDirOwner()
	rootDir := filepath.Join(opts.StateRoot, InstallRootDir)
	if err := ensureManagedDir(rootDir, dirUID, dirGID); err != nil {
		return "", err
	}
	unlock, err := lockInstallDir(rootDir, dirUID, dirGID)
	if err != nil {
		return "", fmt.Errorf("acpinstall: locking %s: %w", rootDir, err)
	}
	defer unlock()

	// Re-check after acquiring the install lock in case another process installed it.
	if !opts.Force {
		if existing := existingAccessible(opts, harnessName); existing != "" {
			return existing, nil
		}
	}

	var bin string
	switch harnessName {
	case "claude":
		bin, err = installClaudeACP(ctx, opts)
	case "codex":
		bin, err = installCodexACP(ctx, opts)
	}
	if err != nil {
		if fallback := findPreinstalled(harnessName, opts); fallback != "" && !opts.Force {
			return fallback, nil
		}
		return "", err
	}
	if opts.Accessible != nil && !opts.Accessible(bin) {
		return "", fmt.Errorf("acpinstall: installed %s adapter at %s is not accessible by runner account", harnessName, bin)
	}
	return bin, nil
}

func installClaudeACP(ctx context.Context, opts Options) (string, error) {
	platform := opts.Platform
	if platform == "" {
		platform = runtime.GOOS + "/" + runtime.GOARCH
	}
	asset, ok := claudeACPAssets[platform]
	if !ok {
		return "", fmt.Errorf("acpinstall: no pinned claude-agent-acp %s release asset for %s", ClaudeACPVersion, platform)
	}
	baseURL := strings.TrimRight(opts.ClaudeBaseURL, "/")
	if baseURL == "" {
		baseURL = "https://github.com/agentclientprotocol/claude-agent-acp/releases/download/" + ClaudeACPVersion
	}
	downloadURL := baseURL + "/" + asset.filename

	dirUID, dirGID := managedDirOwner()
	destDir := InstallDir(opts.StateRoot, "claude")
	parentDir := filepath.Dir(destDir)
	if err := ensureManagedDir(filepath.Join(opts.StateRoot, InstallRootDir), dirUID, dirGID); err != nil {
		return "", err
	}
	if err := ensureManagedDir(parentDir, dirUID, dirGID); err != nil {
		return "", err
	}

	dlCtx, cancel := context.WithTimeout(ctx, defaultDownloadTimeout)
	defer cancel()
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultDownloadTimeout}
	}
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", fmt.Errorf("acpinstall: building download request for %s: %w", downloadURL, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("acpinstall: downloading claude-agent-acp %s: %w", ClaudeACPVersion, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("acpinstall: downloading claude-agent-acp %s returned HTTP %d", ClaudeACPVersion, resp.StatusCode)
	}

	tmpDir, err := os.MkdirTemp(parentDir, ".tmp-claude-acp-*")
	if err != nil {
		return "", fmt.Errorf("acpinstall: creating staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	archivePath := filepath.Join(tmpDir, asset.filename)
	archiveFile, err := os.OpenFile(archivePath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(archiveFile, hasher), io.LimitReader(resp.Body, maxArchiveBytes+1))
	closeErr := archiveFile.Close()
	if copyErr != nil || closeErr != nil {
		return "", fmt.Errorf("acpinstall: saving claude-agent-acp archive: %w", errors.Join(copyErr, closeErr))
	}
	if written > maxArchiveBytes {
		return "", errors.New("acpinstall: claude-agent-acp archive exceeded maximum size")
	}
	gotSum := hex.EncodeToString(hasher.Sum(nil))
	if strings.TrimSpace(asset.sha256) == "" {
		return "", fmt.Errorf("acpinstall: missing pinned sha256 checksum for %s", asset.filename)
	}
	if !strings.EqualFold(gotSum, asset.sha256) {
		return "", fmt.Errorf("acpinstall: checksum mismatch for %s: got %s, want %s", asset.filename, gotSum, asset.sha256)
	}

	stageDir := filepath.Join(tmpDir, "unpacked")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return "", err
	}
	if asset.isZip {
		err = extractZip(archivePath, stageDir)
	} else {
		err = extractTarGz(archivePath, stageDir)
	}
	if err != nil {
		return "", fmt.Errorf("acpinstall: extracting %s: %w", asset.filename, err)
	}
	if err := chmodReadableTree(stageDir); err != nil {
		return "", fmt.Errorf("acpinstall: setting permissions on claude-agent-acp: %w", err)
	}
	if os.Geteuid() == 0 {
		if err := chownTree(stageDir, 0, 0); err != nil {
			return "", fmt.Errorf("acpinstall: setting ownership on claude-agent-acp: %w", err)
		}
	}

	binPath := filepath.Join(stageDir, BinaryName("claude"))
	if !isExecutable(binPath) {
		return "", fmt.Errorf("acpinstall: extracted archive did not contain executable %s", BinaryName("claude"))
	}
	if err := replaceDir(stageDir, destDir); err != nil {
		return "", fmt.Errorf("acpinstall: activating claude-agent-acp %s: %w", ClaudeACPVersion, err)
	}
	return ManagedBinaryPath(opts.StateRoot, "claude"), nil
}

func installCodexACP(ctx context.Context, opts Options) (string, error) {
	if opts.UID < 0 || opts.GID < 0 || ((opts.UID > 0) != (opts.GID > 0)) {
		return "", fmt.Errorf("acpinstall: invalid install uid/gid (%d/%d): both must be 0 or both positive", opts.UID, opts.GID)
	}
	npmBin := resolveNPM()
	if npmBin == "" {
		return "", errors.New("acpinstall: npm is required to install @agentclientprotocol/codex-acp@" + CodexACPVersion)
	}
	dirUID, dirGID := managedDirOwner()
	destDir := InstallDir(opts.StateRoot, "codex")
	parentDir := filepath.Dir(destDir)
	if err := ensureManagedDir(filepath.Join(opts.StateRoot, InstallRootDir), dirUID, dirGID); err != nil {
		return "", err
	}
	if err := ensureManagedDir(parentDir, dirUID, dirGID); err != nil {
		return "", err
	}

	tmpDir, err := os.MkdirTemp(parentDir, ".tmp-codex-acp-*")
	if err != nil {
		return "", fmt.Errorf("acpinstall: creating staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return "", err
	}
	if os.Geteuid() == 0 && opts.UID > 0 && opts.GID > 0 {
		if err := chownTree(tmpDir, opts.UID, opts.GID); err != nil {
			return "", fmt.Errorf("acpinstall: preparing staging dir ownership: %w", err)
		}
	}

	npmHome := filepath.Join(tmpDir, ".npm-home")
	npmCache := filepath.Join(tmpDir, ".npm-cache")
	if err := os.MkdirAll(npmHome, 0o700); err != nil {
		return "", fmt.Errorf("acpinstall: creating npm home: %w", err)
	}
	if err := os.MkdirAll(npmCache, 0o700); err != nil {
		return "", fmt.Errorf("acpinstall: creating npm cache: %w", err)
	}
	if runtime.GOOS == "windows" {
		for _, sub := range []string{"Roaming", "Local"} {
			if err := os.MkdirAll(filepath.Join(npmHome, "AppData", sub), 0o700); err != nil {
				return "", fmt.Errorf("acpinstall: creating npm AppData/%s: %w", sub, err)
			}
		}
	}
	if os.Geteuid() == 0 && opts.UID > 0 && opts.GID > 0 {
		if err := chownTree(npmHome, opts.UID, opts.GID); err != nil {
			return "", fmt.Errorf("acpinstall: setting npm home ownership: %w", err)
		}
		if err := chownTree(npmCache, opts.UID, opts.GID); err != nil {
			return "", fmt.Errorf("acpinstall: setting npm cache ownership: %w", err)
		}
	}

	for _, f := range []struct {
		name string
		data []byte
	}{
		{name: "package.json", data: codexPackageJSON},
		{name: "package-lock.json", data: codexPackageLockJSON},
	} {
		dst := filepath.Join(tmpDir, f.name)
		if err := os.WriteFile(dst, f.data, 0o644); err != nil {
			return "", fmt.Errorf("acpinstall: writing %s: %w", f.name, err)
		}
		if os.Geteuid() == 0 && (opts.UID > 0 || opts.GID > 0) {
			if err := chownTree(dst, opts.UID, opts.GID); err != nil {
				return "", fmt.Errorf("acpinstall: setting ownership on %s: %w", f.name, err)
			}
		}
	}

	installCtx, cancel := context.WithTimeout(ctx, defaultDownloadTimeout)
	defer cancel()
	pkg := "@agentclientprotocol/codex-acp@" + CodexACPVersion
	cmd := exec.CommandContext(installCtx, npmBin, "ci", "--ignore-scripts", "--no-audit", "--no-fund", "--omit=dev") //nolint:gosec // pinned lockfile install
	cmd.Dir = tmpDir
	configureInstallCmd(cmd, opts.UID, opts.GID)
	cmd.Env = npmInstallEnv(filepath.Dir(npmBin), npmHome, npmCache, tmpDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("acpinstall: npm install %s failed: %w: %s", pkg, err, trimMsg(out))
	}
	treeDir := tmpDir
	if os.Geteuid() == 0 {
		// Move into a 0700 root-owned quarantine directory and copy via
		// os.OpenRoot + O_NOFOLLOW/O_NONBLOCK into brand-new root-owned inodes
		// so any pre-opened fds/dirfds held by opts.UID cannot race validation
		// or mutate the activated adapter.
		quarantineDir, err := os.MkdirTemp(parentDir, ".reclaim-codex-acp-*")
		if err != nil {
			return "", fmt.Errorf("acpinstall: creating reclaim quarantine dir: %w", err)
		}
		defer func() { _ = os.RemoveAll(quarantineDir) }()
		if err := os.Lchown(quarantineDir, 0, 0); err != nil {
			return "", fmt.Errorf("acpinstall: setting quarantine ownership: %w", err)
		}
		if err := os.Chmod(quarantineDir, 0o700); err != nil {
			return "", fmt.Errorf("acpinstall: setting quarantine permissions: %w", err)
		}
		untrustedDir := filepath.Join(quarantineDir, "untrusted")
		if err := os.Rename(tmpDir, untrustedDir); err != nil {
			return "", fmt.Errorf("acpinstall: quarantining codex-acp tree: %w", err)
		}
		cleanDir := filepath.Join(quarantineDir, "clean")
		if err := copyVerifiedTree(untrustedDir, cleanDir); err != nil {
			return "", fmt.Errorf("acpinstall: copying verified codex-acp tree: %w", err)
		}
		if err := chownTree(cleanDir, 0, 0); err != nil {
			return "", fmt.Errorf("acpinstall: setting ownership on codex-acp: %w", err)
		}
		treeDir = cleanDir
	} else {
		_ = os.RemoveAll(npmHome)
		_ = os.RemoveAll(npmCache)
	}
	if err := verifyNoEscapingSymlinks(treeDir); err != nil {
		return "", fmt.Errorf("acpinstall: validating codex-acp tree: %w", err)
	}
	if err := chmodReadableTree(treeDir); err != nil {
		return "", fmt.Errorf("acpinstall: setting permissions on codex-acp: %w", err)
	}
	binPath := filepath.Join(treeDir, "node_modules", ".bin", BinaryName("codex"))
	if !isExecutable(binPath) {
		return "", fmt.Errorf("acpinstall: installed %s did not contain executable %s", pkg, BinaryName("codex"))
	}
	if err := replaceDir(treeDir, destDir); err != nil {
		return "", fmt.Errorf("acpinstall: activating codex-acp %s: %w", CodexACPVersion, err)
	}
	return ManagedBinaryPath(opts.StateRoot, "codex"), nil
}

func resolveNPM() string {
	resolved := harness.ResolveBinary("npm")
	if resolved != "npm" && isExecutable(resolved) {
		return resolved
	}
	if p, err := exec.LookPath("npm"); err == nil {
		return p
	}
	return ""
}

func findPreinstalled(harnessName string, opts Options) string {
	name := BaseBinaryName(harnessName)
	if name == "" {
		return ""
	}
	accessible := func(p string) bool {
		if !isExecutable(p) {
			return false
		}
		if opts.Accessible != nil {
			return opts.Accessible(p)
		}
		return true
	}
	if home := strings.TrimSpace(opts.AccountHome); home != "" {
		for _, dir := range []string{
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, "bin"),
		} {
			for _, cand := range harness.ResolveCandidatesInDir(dir, name) {
				if accessible(cand) {
					return cand
				}
			}
		}
	}
	resolved := harness.ResolveBinary(name)
	if resolved != name && accessible(resolved) {
		return resolved
	}
	if p, err := exec.LookPath(name); err == nil && accessible(p) {
		return p
	}
	return ""
}

func safeArchiveTarget(destDir, rawName string) (string, bool) {
	cleaned := filepath.Clean(filepath.FromSlash(rawName))
	if cleaned == "." || cleaned == ".." || cleaned == "" || filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, ".."+string(os.PathSeparator)) {
		return "", false
	}
	target := filepath.Join(destDir, cleaned)
	rel, err := filepath.Rel(destDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return target, true
}

func safeArchiveMode(mode os.FileMode) os.FileMode {
	perm := (mode.Perm() & 0o755) | 0o644
	if mode.Perm()&0o111 != 0 {
		perm |= 0o755
	}
	return perm
}

func extractTarGz(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		target, ok := safeArchiveTarget(destDir, hdr.Name)
		if !ok {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		perm := safeArchiveMode(hdr.FileInfo().Mode())
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm) //nolint:gosec // validated archive target under destDir
		if err != nil {
			return err
		}
		n, err := io.Copy(out, io.LimitReader(tr, maxExtractedFileBytes+1))
		if err != nil {
			_ = out.Close()
			return err
		}
		if n > maxExtractedFileBytes {
			_ = out.Close()
			return fmt.Errorf("archive entry %q exceeds %d bytes", hdr.Name, maxExtractedFileBytes)
		}
		if err := out.Close(); err != nil {
			return err
		}
		_ = os.Chmod(target, perm)
	}
	return nil
}

func extractZip(archivePath, destDir string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		target, ok := safeArchiveTarget(destDir, f.Name)
		if !ok {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		perm := safeArchiveMode(f.Mode())
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm) //nolint:gosec // validated archive target under destDir
		if err != nil {
			_ = rc.Close()
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(rc, maxExtractedFileBytes+1))
		closeErr := errors.Join(out.Close(), rc.Close())
		if copyErr != nil || closeErr != nil {
			return errors.Join(copyErr, closeErr)
		}
		if n > maxExtractedFileBytes {
			return fmt.Errorf("archive entry %q exceeds %d bytes", f.Name, maxExtractedFileBytes)
		}
		_ = os.Chmod(target, perm)
	}
	return nil
}

func replaceDir(src, dst string) error {
	backup := dst + ".old"
	_ = os.RemoveAll(backup)
	hadOld := false
	if _, err := os.Lstat(dst); err == nil {
		if err := os.Rename(dst, backup); err != nil {
			return err
		}
		hadOld = true
	}
	if err := os.Rename(src, dst); err != nil {
		if hadOld {
			_ = os.Rename(backup, dst)
		}
		return err
	}
	if hadOld {
		_ = os.RemoveAll(backup)
	}
	return nil
}

func chownTree(root string, uid, gid int) error {
	if uid < 0 || gid < 0 {
		return nil
	}
	var paths []string
	if err := filepath.Walk(root, func(path string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		paths = append(paths, path)
		return nil
	}); err != nil {
		return err
	}
	// Chown bottom-up so directories stay owned by root until all children are done.
	for i := len(paths) - 1; i >= 0; i-- {
		if err := os.Lchown(paths[i], uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func isExecutable(path string) bool {
	return harness.IsExecutableFile(path)
}

func envTruthy(key string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	return v == "1" || v == "true" || v == "yes"
}

func trimMsg(data []byte) string {
	s := strings.TrimSpace(string(data))
	if len(s) > 512 {
		return s[:512]
	}
	return s
}
