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

package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureIsolatedDir(t *testing.T) {
	if err := EnsureIsolatedDir("claude", "  "); err == nil || !strings.Contains(err.Error(), "claude isolated directory is required") {
		t.Fatalf("empty dir error = %v", err)
	}
	if err := EnsureIsolatedDir("codex", "relative/path"); err == nil || !strings.Contains(err.Error(), "must be absolute") {
		t.Fatalf("relative dir error = %v", err)
	}

	root := t.TempDir()
	target := t.TempDir()
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := EnsureIsolatedDir("antigravity", link); err == nil || !strings.Contains(err.Error(), "must not be a symlink") {
		t.Fatalf("symlink dir error = %v", err)
	}

	dir := filepath.Join(root, "nested", "iso")
	if err := EnsureIsolatedDir("claude", dir); err != nil {
		t.Fatalf("EnsureIsolatedDir valid dir: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("isolated dir mode = %v, want dir 0700", info.Mode())
	}
}

func TestBYOHome(t *testing.T) {
	credState := t.TempDir()
	homeOverride := filepath.Join(t.TempDir(), "override")

	dir, cleanup, err := BYOHome("claude", credState, homeOverride, "apikey-home")
	if err != nil {
		t.Fatalf("BYOHome with credentialStateDir: %v", err)
	}
	if cleanup != nil {
		t.Fatal("expected nil cleanup for persistent credentialStateDir")
	}
	if want := filepath.Join(credState, "apikey-home"); dir != want {
		t.Fatalf("dir = %q, want %q", dir, want)
	}

	dir, cleanup, err = BYOHome("codex", "", homeOverride, "auth-home")
	if err != nil {
		t.Fatalf("BYOHome with homeOverride: %v", err)
	}
	if cleanup != nil {
		t.Fatal("expected nil cleanup for homeOverride")
	}
	if want := homeOverride + ".auth-home"; dir != want {
		t.Fatalf("dir = %q, want %q", dir, want)
	}

	dir, cleanup, err = BYOHome("antigravity", "", "", "adc-home")
	if err != nil {
		t.Fatalf("BYOHome temp fallback: %v", err)
	}
	if cleanup == nil {
		t.Fatal("expected cleanup function for temp fallback")
	}
	if !strings.Contains(filepath.Base(dir), "railgrid-antigravity-adc-home-") {
		t.Fatalf("unexpected temp dir name: %q", dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("temp dir mode = %v, want 0700", info.Mode().Perm())
	}
	if err := cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected temp dir removed, stat err = %v", err)
	}
}

func TestAllowHostEnvKey(t *testing.T) {
	baseBlocked := func(key string) bool {
		return key == "CLAUDE_CONFIG_DIR" || key == "ANTHROPIC_API_KEY"
	}
	pred := AllowHostEnvKey("CLAUDE_CONFIG_DIR", baseBlocked)
	if pred("CLAUDE_CONFIG_DIR") {
		t.Fatal("expected CLAUDE_CONFIG_DIR to be allowed")
	}
	if !pred("ANTHROPIC_API_KEY") {
		t.Fatal("expected ANTHROPIC_API_KEY to remain blocked")
	}
	if pred("HOME") {
		t.Fatal("expected HOME to remain allowed")
	}
	nilPred := AllowHostEnvKey("CODEX_HOME", nil)
	if nilPred("CODEX_HOME") || nilPred("OTHER") {
		t.Fatal("expected nil blocked predicate to allow all keys")
	}
}
