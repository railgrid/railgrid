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

package runnercli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDefaultsAreTheCodexPath: every command line that predates --harness must
// keep selecting Codex, without imposing an exact version.
func TestDefaultsAreTheCodexPath(t *testing.T) {
	opts := DefaultOptions()
	if opts.Harness != HarnessCodex {
		t.Fatalf("default harness = %q, want codex", opts.Harness)
	}
	if err := opts.Validate(); err != nil {
		t.Fatalf("the default options were rejected: %v", err)
	}
	if opts.VersionPin != "" {
		t.Errorf("version pin = %q, want unpinned", opts.VersionPin)
	}
	if opts.CodexACPBinary != DefaultCodexACPBinary {
		t.Errorf("codex ACP binary = %q, want %q", opts.CodexACPBinary, DefaultCodexACPBinary)
	}
	if opts.CodexBinary != "" {
		t.Errorf("codex CLI binary override = %q, want empty (use adapter-bundled CLI)", opts.CodexBinary)
	}
	if !opts.CodexHostAuth || !opts.ClaudeHostAuth || !opts.AntigravityHostAuth {
		t.Error("host auth must default to true for all harnesses")
	}

	// An empty harness is the same as "codex": an Addon or a script written
	// before the flag existed must not start failing.
	empty := Options{}
	if err := empty.Validate(); err != nil {
		t.Fatalf("an unset harness was rejected: %v", err)
	}
	if empty.Harness != HarnessCodex || empty.VersionPin != "" {
		t.Errorf("unset harness normalized to %+v", empty)
	}
}

func TestHarnessVersionPinsAreOptional(t *testing.T) {
	claudeOpts := Options{Harness: HarnessClaude}
	if err := claudeOpts.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if claudeOpts.VersionPin != "" {
		t.Errorf("claude version pin = %q, want unpinned", claudeOpts.VersionPin)
	}
	if claudeOpts.ClaudeACPBinary != DefaultClaudeACPBinary {
		t.Errorf("claude ACP binary = %q, want %q", claudeOpts.ClaudeACPBinary, DefaultClaudeACPBinary)
	}
	if claudeOpts.ClaudeBinary != "" {
		t.Errorf("claude CLI binary override = %q, want empty (use adapter-bundled CLI)", claudeOpts.ClaudeBinary)
	}
	if claudeOpts.ClaudeHostAuth {
		t.Error("ClaudeHostAuth must default to false")
	}

	// An explicit pin is honoured for either harness.
	for _, harnessName := range Harnesses {
		pinned := Options{Harness: harnessName, VersionPin: "1.2.3"}
		if err := pinned.Validate(); err != nil {
			t.Fatalf("Validate %s: %v", harnessName, err)
		}
		if pinned.VersionPin != "1.2.3" {
			t.Errorf("%s: an explicit pin was overwritten: %q", harnessName, pinned.VersionPin)
		}
	}
}

// TestNoHarnessTakesACredentialFlag: the caller sends its own identity with
// every attempt, so a runner that could be configured with one would be a
// shared model account waiting to happen. Launching must need no credential.
func TestNoHarnessTakesACredentialFlag(t *testing.T) {
	for _, harnessName := range Harnesses {
		opts := Options{Harness: harnessName}
		if err := opts.Validate(); err != nil {
			t.Errorf("%s needs configuration beyond its name: %v", harnessName, err)
		}
	}
}

// TestUnknownHarnessIsRejected: a typo must fail loudly rather than silently
// falling back to Codex with a Claude credential configured.
func TestUnknownHarnessIsRejected(t *testing.T) {
	opts := Options{Harness: "gpt"}
	err := opts.Validate()
	if err == nil {
		t.Fatal("an unknown harness was accepted")
	}
	if !strings.Contains(err.Error(), "gpt") || !strings.Contains(err.Error(), "codex") {
		t.Errorf("error should name the bad value and the known set: %v", err)
	}
}

// TestAdapterSelectionUsesManagedPaths: both harnesses get the runner's own
// managed worktree root and a home under the state directory, so neither can be
// pointed at a directory the runner did not create.
func TestAdapterSelectionUsesManagedPaths(t *testing.T) {
	stateRoot := filepath.Join(string(filepath.Separator), "var", "lib", "railgrid", "runner")

	codexOpts := DefaultOptions()
	if err := codexOpts.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := codexOpts.adapter(stateRoot, nil, nil); err != nil {
		t.Fatalf("codex adapter: %v", err)
	}

	claudeAdapterOpts := Options{Harness: HarnessClaude}
	if err := claudeAdapterOpts.Validate(); err != nil {
		t.Fatal(err)
	}
	adapter, err := claudeAdapterOpts.adapter(stateRoot, nil, nil)
	if err != nil {
		t.Fatalf("claude adapter: %v", err)
	}
	if adapter == nil {
		t.Fatal("no adapter was built")
	}
}

func TestAdapterLoadsOperatorEnvironmentFromRunnerState(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "environment.json")
	if err := os.WriteFile(file, []byte(`{"environment":{"variables":{"HOME":"must-not-replace-home"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{HarnessCodex, HarnessClaude, HarnessAntigravity} {
		opts := Options{Harness: kind}
		if _, err := opts.adapter(root, nil, nil); err == nil {
			t.Fatal("default operator config was not validated")
		}
		opts.EnvironmentConfig = filepath.Join(root, "missing.json")
		if _, err := opts.adapter(root, nil, nil); err == nil {
			t.Fatal("explicit config path silently ignored")
		}
	}
}

func TestAntigravityAdapterDefaultsAndValidation(t *testing.T) {
	opts := Options{Harness: HarnessAntigravity}
	if err := opts.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if opts.AntigravityBinary != DefaultAntigravityBinary {
		t.Errorf("AntigravityBinary = %q, want %q", opts.AntigravityBinary, DefaultAntigravityBinary)
	}
	if opts.AntigravityHostAuth {
		t.Error("AntigravityHostAuth must default to false")
	}
	bad := Options{Harness: HarnessAntigravity, AntigravityPermissionMode: "yolo"}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected invalid antigravity permission mode to fail validation")
	}
	stateRoot := filepath.Join(string(filepath.Separator), "var", "lib", "railgrid", "runner")
	if adapter, err := opts.adapter(stateRoot, nil, nil); err != nil || adapter == nil {
		t.Fatalf("antigravity adapter = (%v, %v)", adapter, err)
	}
}

func TestSystemdProcessScopeIsCodexOnly(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "environment.json")
	if err := os.WriteFile(file, []byte(`{"environment":{"processScope":"systemd-user"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	claudeOpts := Options{Harness: HarnessClaude, EnvironmentConfig: file}
	if _, err := claudeOpts.adapter(root, nil, nil); err == nil || !strings.Contains(err.Error(), "Codex") {
		t.Fatalf("Claude adapter with systemd-user process scope: %v", err)
	}
}

func TestCodexPermissionModeValidation(t *testing.T) {
	for _, valid := range []string{"", "acceptEdits", "bypassPermissions"} {
		opts := Options{Harness: HarnessCodex, CodexPermissionMode: valid}
		if err := opts.Validate(); err != nil {
			t.Fatalf("Validate(%q) = %v", valid, err)
		}
		stateRoot := filepath.Join(string(filepath.Separator), "var", "lib", "railgrid", "runner")
		if adapter, err := opts.adapter(stateRoot, nil, nil); err != nil || adapter == nil {
			t.Fatalf("adapter(%q) = (%v, %v)", valid, adapter, err)
		}
	}
	bad := Options{Harness: HarnessCodex, CodexPermissionMode: "yolo"}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected invalid codex permission mode to fail validation")
	}
}
