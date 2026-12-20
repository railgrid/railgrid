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

package acpinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestTarGz(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o755,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestInstallClaudeACPVerifiesChecksumAndExtracts(t *testing.T) {
	data, sum := buildTestTarGz(t, map[string]string{
		"claude-agent-acp": "#!/bin/sh\necho 0.118.1\n",
		"claude":           "#!/bin/sh\necho 2.1.347\n",
	})
	prev := claudeACPAssets["linux/amd64"]
	claudeACPAssets["linux/amd64"] = releaseAsset{filename: "claude-agent-acp-linux-x64.tar.gz", sha256: sum}
	defer func() { claudeACPAssets["linux/amd64"] = prev }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	stateRoot := t.TempDir()
	bin, err := Ensure(context.Background(), Options{
		StateRoot:     stateRoot,
		ClaudeBaseURL: srv.URL,
		Platform:      "linux/amd64",
		HTTPClient:    srv.Client(),
	}, "claude")
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !isExecutable(bin) {
		t.Fatalf("expected executable binary at %s", bin)
	}
	if sibling := filepath.Join(filepath.Dir(bin), "claude"); !isExecutable(sibling) {
		t.Fatalf("expected sibling claude binary at %s", sibling)
	}
	if found := FindInstalled(stateRoot, "claude"); found != bin {
		t.Fatalf("FindInstalled = %q, want %q", found, bin)
	}

	// Bad checksum must fail cleanly.
	claudeACPAssets["linux/amd64"] = releaseAsset{filename: "claude-agent-acp-linux-x64.tar.gz", sha256: "0000"}
	if _, err := Ensure(context.Background(), Options{
		StateRoot:     t.TempDir(),
		ClaudeBaseURL: srv.URL,
		Platform:      "linux/amd64",
		HTTPClient:    srv.Client(),
		Force:         true,
	}, "claude"); err == nil {
		t.Fatal("expected checksum mismatch error")
	}

	// Clean temp directory check.
	entries, err := os.ReadDir(filepath.Join(stateRoot, InstallRootDir, "claude-agent-acp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != ClaudeACPVersion {
		t.Fatalf("unexpected staging leftovers: %+v", entries)
	}
}

func TestCodexACPLockfilePinsIntegrity(t *testing.T) {
	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(codexPackageJSON, &pkg); err != nil {
		t.Fatalf("decode codex-package.json: %v", err)
	}
	if got := pkg.Dependencies["@agentclientprotocol/codex-acp"]; got != CodexACPVersion {
		t.Fatalf("codex-package.json pins %q, want %q", got, CodexACPVersion)
	}

	var lock struct {
		LockfileVersion int `json:"lockfileVersion"`
		Packages        map[string]struct {
			Version   string `json:"version"`
			Integrity string `json:"integrity"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(codexPackageLockJSON, &lock); err != nil {
		t.Fatalf("decode codex-package-lock.json: %v", err)
	}
	if lock.LockfileVersion < 3 || len(lock.Packages) < 2 {
		t.Fatalf("unexpected lockfile shape: version=%d packages=%d", lock.LockfileVersion, len(lock.Packages))
	}
	root := lock.Packages["node_modules/@agentclientprotocol/codex-acp"]
	if root.Version != CodexACPVersion {
		t.Fatalf("lockfile codex-acp version = %q, want %q", root.Version, CodexACPVersion)
	}
	for name, entry := range lock.Packages {
		if name == "" {
			continue
		}
		if !strings.HasPrefix(entry.Integrity, "sha512-") {
			t.Errorf("lockfile package %q missing sha512 integrity pin (got %q)", name, entry.Integrity)
		}
	}
}

func TestInstallCodexACPUsesNPMCIWithEmbeddedLockfile(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "npm.log")
	fakeNPM := filepath.Join(binDir, "npm")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" > "` + logPath + `"
test -f package.json
test -f package-lock.json
mkdir -p node_modules/.bin
printf '#!/bin/sh\necho codex-acp\n' > node_modules/.bin/codex-acp
chmod 0755 node_modules/.bin/codex-acp
`
	if err := os.WriteFile(fakeNPM, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	stateRoot := t.TempDir()
	bin, err := installCodexACP(context.Background(), Options{StateRoot: stateRoot})
	if err != nil {
		t.Fatalf("installCodexACP: %v", err)
	}
	if !isExecutable(bin) {
		t.Fatalf("expected executable binary at %s", bin)
	}
	args, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "ci --ignore-scripts --no-audit --no-fund --omit=dev"
	if got := strings.TrimSpace(string(args)); got != want {
		t.Fatalf("npm args = %q, want %q", got, want)
	}
}

func TestPass1InstallSecurityChecks(t *testing.T) {
	// 1. Empty sha256 must be refused.
	data, _ := buildTestTarGz(t, map[string]string{"claude-agent-acp": "#!/bin/sh\necho ok\n"})
	prev := claudeACPAssets["linux/amd64"]
	claudeACPAssets["linux/amd64"] = releaseAsset{filename: "claude-agent-acp-linux-x64.tar.gz", sha256: ""}
	defer func() { claudeACPAssets["linux/amd64"] = prev }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(data) }))
	defer srv.Close()
	if _, err := Ensure(context.Background(), Options{
		StateRoot:     t.TempDir(),
		ClaudeBaseURL: srv.URL,
		Platform:      "linux/amd64",
		HTTPClient:    srv.Client(),
	}, "claude"); err == nil {
		t.Fatal("expected empty sha256 asset to be refused")
	}

	// 2. existingAccessible honors opts.Accessible.
	stateRoot := t.TempDir()
	binDir := filepath.Join(stateRoot, InstallRootDir, "claude-agent-acp", ClaudeACPVersion)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(binDir, "claude-agent-acp")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := existingAccessible(Options{StateRoot: stateRoot, Accessible: func(string) bool { return false }}, "claude"); got != "" {
		t.Fatalf("existingAccessible should reject inaccessible binary, got %q", got)
	}
	if got := existingAccessible(Options{StateRoot: stateRoot, Accessible: func(string) bool { return true }}, "claude"); got != bin {
		t.Fatalf("existingAccessible = %q, want %q", got, bin)
	}

	// 3. npmInstallEnv allow-list drops arbitrary host secrets.
	t.Setenv("RAILGRID_SUPER_SECRET", "must-not-leak")
	env := npmInstallEnv("/tmp/npm", "/tmp/home", "/tmp/cache", "/tmp/tmp")
	for _, kv := range env {
		if len(kv) >= len("RAILGRID_SUPER_SECRET") && kv[:len("RAILGRID_SUPER_SECRET")] == "RAILGRID_SUPER_SECRET" {
			t.Fatalf("npmInstallEnv leaked secret env var: %q", kv)
		}
	}

	// 4. verifyNoEscapingSymlinks rejects escaping symlink.
	root := t.TempDir()
	escape := filepath.Join(root, "escape")
	if err := os.Symlink("/etc/passwd", escape); err != nil {
		t.Fatal(err)
	}
	if err := verifyNoEscapingSymlinks(root); err == nil {
		t.Fatal("expected escaping symlink to be rejected")
	}

	// 5. Two-symlink chain bypass (d1/d2/x -> ../.., d1/d2/y -> x/../secret) must also be rejected.
	chainRoot := t.TempDir()
	nested := filepath.Join(chainRoot, "d1", "d2")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../..", filepath.Join(nested, "x")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("x/../secret", filepath.Join(nested, "y")); err != nil {
		t.Fatal(err)
	}
	if err := verifyNoEscapingSymlinks(chainRoot); err == nil {
		t.Fatal("expected two-symlink chain escape to be rejected")
	}

	// 6. chmodReadableTree clears special bits (setuid/setgid/sticky).
	permRoot := t.TempDir()
	file := filepath.Join(permRoot, "tool")
	if err := os.WriteFile(file, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o755|os.ModeSetgid|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if err := chmodReadableTree(permRoot); err != nil {
		t.Fatalf("chmodReadableTree: %v", err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		t.Fatalf("expected special mode bits cleared, got mode %v", info.Mode())
	}

	// 7. chownTree skips negative ids without error.
	if err := chownTree(permRoot, -1, -1); err != nil {
		t.Fatalf("chownTree(-1,-1) = %v, want nil", err)
	}

	// 8. chmodReadableTree strips group/world write bits (0o022).
	wDir := t.TempDir()
	wFile := filepath.Join(wDir, "writable.js")
	if err := os.WriteFile(wFile, []byte("ok"), 0o666); err != nil {
		t.Fatal(err)
	}
	wExec := filepath.Join(wDir, "exec.sh")
	if err := os.WriteFile(wExec, []byte("#!/bin/sh\n"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wFile, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wExec, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := chmodReadableTree(wDir); err != nil {
		t.Fatalf("chmodReadableTree writable: %v", err)
	}
	if fi, _ := os.Stat(wDir); fi.Mode().Perm() != 0o755 {
		t.Fatalf("dir perm = %o, want 755", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(wFile); fi.Mode().Perm() != 0o644 {
		t.Fatalf("file perm = %o, want 644", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(wExec); fi.Mode().Perm() != 0o755 {
		t.Fatalf("exec perm = %o, want 755", fi.Mode().Perm())
	}

	// 9. copyVerifiedTree copies regular files and safe relative symlinks to fresh inodes with exact modes.
	cleanDst := filepath.Join(t.TempDir(), "clean")
	if err := os.Symlink("writable.js", filepath.Join(wDir, "link.js")); err != nil {
		t.Fatal(err)
	}
	if err := copyVerifiedTree(wDir, cleanDst); err != nil {
		t.Fatalf("copyVerifiedTree: %v", err)
	}
	srcFI, _ := os.Stat(wFile)
	dstFI, _ := os.Stat(filepath.Join(cleanDst, "writable.js"))
	if os.SameFile(srcFI, dstFI) {
		t.Fatal("expected copyVerifiedTree to create a fresh inode, not reuse source")
	}
	if dstFI.Mode().Perm() != 0o644 {
		t.Fatalf("copied file perm = %o, want 644", dstFI.Mode().Perm())
	}
	if target, err := os.Readlink(filepath.Join(cleanDst, "link.js")); err != nil || target != "writable.js" {
		t.Fatalf("copied symlink = %q, %v", target, err)
	}

	// 10. Ensure rejects when post-install opts.Accessible returns false.
	validData, validSum := buildTestTarGz(t, map[string]string{"claude-agent-acp": "#!/bin/sh\necho ok\n"})
	claudeACPAssets["linux/amd64"] = releaseAsset{filename: "claude-agent-acp-linux-x64.tar.gz", sha256: validSum}
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(validData) }))
	defer srv2.Close()
	if _, err := Ensure(context.Background(), Options{
		StateRoot:     t.TempDir(),
		ClaudeBaseURL: srv2.URL,
		Platform:      "linux/amd64",
		HTTPClient:    srv2.Client(),
		Accessible:    func(string) bool { return false },
	}, "claude"); err == nil {
		t.Fatal("expected Ensure to fail when newly installed binary is not accessible")
	}

	// 11. copyVerifiedTree skips .npm-home/.npm-cache and rejects exit-and-reenter or absolute symlinks.
	npmSkipSrc := t.TempDir()
	if err := os.MkdirAll(filepath.Join(npmSkipSrc, ".npm-home"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(npmSkipSrc, ".npm-home", "cfg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(npmSkipSrc, "ok.js"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	npmSkipDst := filepath.Join(t.TempDir(), "dst")
	if err := copyVerifiedTree(npmSkipSrc, npmSkipDst); err != nil {
		t.Fatalf("copyVerifiedTree skip .npm-home: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(npmSkipDst, ".npm-home")); !os.IsNotExist(err) {
		t.Fatalf("expected .npm-home skipped, err=%v", err)
	}
	// Exit-and-reenter symlink (../<basename>/ok.js) must be rejected.
	reenterSrc := filepath.Join(t.TempDir(), "clean")
	if err := os.MkdirAll(reenterSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reenterSrc, "ok.js"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../clean/ok.js", filepath.Join(reenterSrc, "escape.js")); err != nil {
		t.Fatal(err)
	}
	if err := copyVerifiedTree(reenterSrc, filepath.Join(t.TempDir(), "dst2")); err == nil {
		t.Fatal("expected exit-and-reenter symlink to be rejected by copyVerifiedTree")
	}
	// Absolute symlink must be rejected.
	absSrc := t.TempDir()
	if err := os.Symlink("/etc/passwd", filepath.Join(absSrc, "abs")); err != nil {
		t.Fatal(err)
	}
	if err := copyVerifiedTree(absSrc, filepath.Join(t.TempDir(), "dst3")); err == nil {
		t.Fatal("expected absolute symlink to be rejected by copyVerifiedTree")
	}

	// 12. Empty stateRoot never produces CWD-relative paths.
	if got := InstallDir("", "claude"); got != "" {
		t.Fatalf("InstallDir empty stateRoot = %q, want empty", got)
	}
	if got := ManagedBinaryPath("", "codex"); got != "" {
		t.Fatalf("ManagedBinaryPath empty stateRoot = %q, want empty", got)
	}
	if got := FindInstalled("", "claude"); got != "" {
		t.Fatalf("FindInstalled empty stateRoot = %q, want empty", got)
	}

	// 13. installCodexACP rejects partial or negative uid/gid pairs.
	for _, tc := range [][2]int{{1000, 0}, {0, 1000}, {-1, 1000}, {1000, -1}} {
		if _, err := installCodexACP(context.Background(), Options{StateRoot: t.TempDir(), UID: tc[0], GID: tc[1]}); err == nil {
			t.Fatalf("expected installCodexACP to reject uid=%d gid=%d", tc[0], tc[1])
		}
	}
}
