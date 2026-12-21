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

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectEdgeRunnerDir(t *testing.T) {
	root := t.TempDir()
	if _, err := selectEdgeRunnerDir(root, ""); err == nil {
		t.Fatal("expected error when no edge dir exists")
	}

	edge1 := filepath.Join(root, "root-ws.linuxservers.build-01")
	if err := os.MkdirAll(edge1, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := selectEdgeRunnerDir(root, "")
	if err != nil || got != edge1 {
		t.Fatalf("single edge = (%q, %v), want %q", got, err, edge1)
	}

	edge2 := filepath.Join(root, "root-ws.macosservers.mac-01")
	if err := os.MkdirAll(edge2, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := selectEdgeRunnerDir(root, ""); err == nil {
		t.Fatal("expected error when multiple edge dirs exist without --edge")
	}
	got, err = selectEdgeRunnerDir(root, "mac-01")
	if err != nil || got != edge2 {
		t.Fatalf("short selector = (%q, %v), want %q", got, err, edge2)
	}
	if _, err := selectEdgeRunnerDir(root, "missing"); err == nil {
		t.Fatal("expected error for unknown --edge")
	}
}

func TestHarnessCommandValidationAndLogout(t *testing.T) {
	if err := HarnessCommand([]string{"login"}); err == nil {
		t.Fatal("expected usage error with missing harness name")
	}
	if err := HarnessCommand([]string{"login", "bogus"}); err == nil || !strings.Contains(err.Error(), "claude, codex, or antigravity") {
		t.Fatalf("expected supported harnesses error, got %v", err)
	}
	if err := HarnessCommand([]string{"install", "antigravity"}); err == nil || !strings.Contains(err.Error(), "claude, codex, or all") {
		t.Fatalf("expected install target error, got %v", err)
	}
	if err := HarnessCommand([]string{"bogus", "antigravity"}); err == nil {
		t.Fatal("expected invalid action error")
	}

	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".config", "agy"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli", "cache"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config", "agy", "creds.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gemini", "oauth_creds.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	oauthTokenPath := filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	if err := os.WriteFile(oauthTokenPath, []byte("secret-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	acpAuthCachePath := filepath.Join(home, ".gemini", "antigravity-cli", "cache", "acp-auth-state.json")
	if err := os.WriteFile(acpAuthCachePath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	onboardingCachePath := filepath.Join(home, ".gemini", "antigravity-cli", "cache", "onboarding.json")
	if err := os.WriteFile(onboardingCachePath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	if err := os.WriteFile(settingsPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := clearAntigravityAuth(home); err != nil {
		t.Fatalf("clearAntigravityAuth: %v", err)
	}
	for _, gone := range []string{
		filepath.Join(home, ".config"),
		filepath.Join(home, ".gemini", "oauth_creds.json"),
		oauthTokenPath,
		acpAuthCachePath,
		onboardingCachePath,
	} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed (err=%v)", gone, err)
		}
	}
	if _, err := os.Stat(settingsPath); err != nil {
		t.Fatalf("expected runner settings.json to remain: %v", err)
	}
}

func TestHarnessLoginEnvStripsProviderCredentials(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "/tmp/adc.json")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "proj-1")
	t.Setenv("GEMINI_API_KEY", "gem-key")
	t.Setenv("AGY_ADC_AUTH", "true")
	t.Setenv("RAILGRID_AGENT_CREDENTIAL", "edge-cred")

	home := filepath.Join(t.TempDir(), "agy-home")
	env := harnessLoginEnv(home)
	joined := strings.Join(env, "\n")
	for _, blocked := range []string{
		"GOOGLE_APPLICATION_CREDENTIALS=",
		"GOOGLE_CLOUD_PROJECT=",
		"GEMINI_API_KEY=",
		"AGY_ADC_AUTH=",
		"RAILGRID_AGENT_CREDENTIAL=",
	} {
		if strings.Contains(joined, blocked) {
			t.Fatalf("harnessLoginEnv retained blocked variable prefix %q", blocked)
		}
	}
	if !strings.Contains(joined, "HOME="+home) {
		t.Fatalf("harnessLoginEnv did not set HOME=%s", home)
	}
}

func TestClearAntigravityAuthRefusesSymlinks(t *testing.T) {
	t.Run("symlinked home", func(t *testing.T) {
		target := t.TempDir()
		secret := filepath.Join(target, ".gemini", "secret.json")
		if err := os.MkdirAll(filepath.Dir(secret), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(secret, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(t.TempDir(), "home-link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if err := clearAntigravityAuth(link); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink error, got %v", err)
		}
		if _, err := os.Stat(secret); err != nil {
			t.Fatalf("external file touched: %v", err)
		}
	})

	t.Run("symlinked .config", func(t *testing.T) {
		home := t.TempDir()
		target := t.TempDir()
		keep := filepath.Join(target, "keep.txt")
		if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(home, ".config")); err != nil {
			t.Fatal(err)
		}
		if err := clearAntigravityAuth(home); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink error, got %v", err)
		}
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("external file touched: %v", err)
		}
	})

	t.Run("symlinked .gemini", func(t *testing.T) {
		home := t.TempDir()
		target := t.TempDir()
		keep := filepath.Join(target, "secret.json")
		if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(home, ".gemini")); err != nil {
			t.Fatal(err)
		}
		if err := clearAntigravityAuth(home); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink error, got %v", err)
		}
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("external file touched: %v", err)
		}
	})

	t.Run("symlinked .gemini/antigravity-cli", func(t *testing.T) {
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".gemini"), 0o700); err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		keepToken := filepath.Join(target, "antigravity-oauth-token")
		keepCache := filepath.Join(target, "cache", "data.json")
		if err := os.MkdirAll(filepath.Dir(keepCache), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keepToken, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keepCache, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(home, ".gemini", "antigravity-cli")); err != nil {
			t.Fatal(err)
		}
		if err := clearAntigravityAuth(home); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink error, got %v", err)
		}
		if _, err := os.Stat(keepToken); err != nil {
			t.Fatalf("external token touched: %v", err)
		}
		if _, err := os.Stat(keepCache); err != nil {
			t.Fatalf("external cache touched: %v", err)
		}
	})

	t.Run("symlinked .gemini/antigravity-cli/cache", func(t *testing.T) {
		home := t.TempDir()
		cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(cliDir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		keep := filepath.Join(target, "keep.txt")
		if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(cliDir, "cache")); err != nil {
			t.Fatal(err)
		}
		if err := clearAntigravityAuth(home); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink error, got %v", err)
		}
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("external file touched: %v", err)
		}
	})
}

func TestClearClaudeAndCodexAuthAndSymlinks(t *testing.T) {
	claudeHome := t.TempDir()
	for _, rel := range []string{".credentials.json", ".claude.json", "oauth_extra.json", filepath.Join(".config", "claude", "creds")} {
		p := filepath.Join(claudeHome, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keepClaude := filepath.Join(claudeHome, "settings.json")
	if err := os.WriteFile(keepClaude, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := clearClaudeAuth(claudeHome); err != nil {
		t.Fatalf("clearClaudeAuth: %v", err)
	}
	for _, gone := range []string{".credentials.json", ".claude.json", "oauth_extra.json", ".config"} {
		if _, err := os.Stat(filepath.Join(claudeHome, gone)); !os.IsNotExist(err) {
			t.Fatalf("expected claude %s removed, err=%v", gone, err)
		}
	}
	if _, err := os.Stat(keepClaude); err != nil {
		t.Fatalf("expected claude settings.json kept: %v", err)
	}

	codexHome := t.TempDir()
	authPath := filepath.Join(codexHome, "auth.json")
	keepCodex := filepath.Join(codexHome, "config.toml")
	if err := os.WriteFile(authPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keepCodex, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := clearCodexAuth(codexHome); err != nil {
		t.Fatalf("clearCodexAuth: %v", err)
	}
	if _, err := os.Stat(authPath); !os.IsNotExist(err) {
		t.Fatalf("expected codex auth.json removed, err=%v", err)
	}
	if _, err := os.Stat(keepCodex); err != nil {
		t.Fatalf("expected codex config.toml kept: %v", err)
	}

	// Refuse symlinked auth.json.
	symHome := t.TempDir()
	ext := filepath.Join(t.TempDir(), "real-auth.json")
	if err := os.WriteFile(ext, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ext, filepath.Join(symHome, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err := clearCodexAuth(symHome); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink error, got %v", err)
	}
	if _, err := os.Stat(ext); err != nil {
		t.Fatalf("external file touched: %v", err)
	}
}

func TestMatchesWindowsUser(t *testing.T) {
	for _, tc := range []struct {
		current   string
		requested string
		want      bool
	}{
		{`HOST\alice`, "alice", true},
		{`HOST\alice`, "ALICE", true},
		{`HOST\alice`, `host\alice`, true},
		{`alice`, "alice", true},
		{`HOST\alice`, "bob", false},
		{`DOMAIN\alice`, `OTHER\alice`, false},
	} {
		if got := matchesWindowsUser(tc.current, tc.requested); got != tc.want {
			t.Errorf("matchesWindowsUser(%q, %q) = %v, want %v", tc.current, tc.requested, got, tc.want)
		}
	}
}

func TestResolveLoginAccountMismatch(t *testing.T) {
	if _, _, err := resolveLoginAccount(t.TempDir(), "nonexistent-user-for-test-12345"); err == nil {
		t.Fatal("expected mismatch error for unprivileged caller requesting another user")
	}
}
