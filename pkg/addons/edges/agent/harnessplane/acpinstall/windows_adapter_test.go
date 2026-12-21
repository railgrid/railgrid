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
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBaseBinaryNameAndBinaryNameForOS(t *testing.T) {
	if got := BaseBinaryName("claude"); got != "claude-agent-acp" {
		t.Fatalf("BaseBinaryName(claude) = %q, want claude-agent-acp", got)
	}
	if got := BaseBinaryName("codex"); got != "codex-acp" {
		t.Fatalf("BaseBinaryName(codex) = %q, want codex-acp", got)
	}
	if got := BaseBinaryName("antigravity"); got != "agy" {
		t.Fatalf("BaseBinaryName(antigravity) = %q, want agy", got)
	}
	if got := binaryNameForOS("windows", "claude"); got != "claude-agent-acp.exe" {
		t.Fatalf("binaryNameForOS(windows, claude) = %q, want claude-agent-acp.exe", got)
	}
	if got := binaryNameForOS("windows", "codex"); got != "codex-acp.cmd" {
		t.Fatalf("binaryNameForOS(windows, codex) = %q, want codex-acp.cmd", got)
	}
	if got := binaryNameForOS("linux", "claude"); got != "claude-agent-acp" {
		t.Fatalf("binaryNameForOS(linux, claude) = %q, want claude-agent-acp", got)
	}
	if got := binaryNameForOS("linux", "codex"); got != "codex-acp" {
		t.Fatalf("binaryNameForOS(linux, codex) = %q, want codex-acp", got)
	}
}

func TestIsAdapterBinaryForOS(t *testing.T) {
	t.Setenv("PATHEXT", ".COM;.EXE;.BAT;.CMD")
	cases := []struct {
		goos    string
		harness string
		path    string
		want    bool
	}{
		{"linux", "claude", "/usr/local/bin/claude-agent-acp", true},
		{"linux", "claude", "/usr/local/bin/claude-agent-acp.exe", false},
		{"linux", "claude", "/usr/local/bin/claude", false},
		{"windows", "claude", `C:\Users\dev\claude-agent-acp.exe`, true},
		{"windows", "claude", `C:\Users\dev\CLAUDE-AGENT-ACP.CMD`, true},
		{"windows", "claude", `C:\Users\dev\claude-agent-acp.bat`, true},
		{"windows", "claude", `C:/Users/dev/claude-agent-acp.cmd`, true},
		{"windows", "claude", `C:\Users\dev\claude-agent-acp`, false},
		{"windows", "claude", `C:\Users\dev\claude-agent-acp.txt`, false},
		{"windows", "claude", `C:\Users\dev\claude.exe`, false},
		{"windows", "codex", `C:\Users\dev\node_modules\.bin\codex-acp.cmd`, true},
		{"windows", "codex", `C:\Users\dev\codex-acp.exe`, true},
		{"windows", "codex", `C:\Users\dev\codex.cmd`, false},
		{"windows", "unknown", `C:\Users\dev\foo.exe`, false},
	}
	for _, tc := range cases {
		if got := isAdapterBinaryForOS(tc.goos, tc.harness, tc.path); got != tc.want {
			t.Errorf("isAdapterBinaryForOS(%q, %q, %q) = %v, want %v", tc.goos, tc.harness, tc.path, got, tc.want)
		}
	}
}

func TestFindPreinstalledUsesBaseName(t *testing.T) {
	home := t.TempDir()
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := BaseBinaryName("claude")
	if runtime.GOOS == "windows" {
		name += ".cmd"
	}
	binPath := filepath.Join(binDir, name)
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := findPreinstalled("claude", Options{AccountHome: home})
	if got != binPath {
		t.Fatalf("findPreinstalled(claude) = %q, want %q", got, binPath)
	}
}

func TestNPMInstallEnvForOSIsolatesWindowsProfile(t *testing.T) {
	t.Setenv("APPDATA", `C:\host\roaming`)
	t.Setenv("LOCALAPPDATA", `C:\host\local`)
	t.Setenv("SystemRoot", `C:\Windows`)

	winEnv := envToMap(npmInstallEnvForOS("windows", "/tmp/npm", "/tmp/home", "/tmp/cache", "/tmp/tmp"))
	want := map[string]string{
		"USERPROFILE":  "/tmp/home",
		"APPDATA":      filepath.Join("/tmp/home", "AppData", "Roaming"),
		"LOCALAPPDATA": filepath.Join("/tmp/home", "AppData", "Local"),
		"TEMP":         "/tmp/tmp",
		"TMP":          "/tmp/tmp",
		"SystemRoot":   `C:\Windows`,
	}
	for k, v := range want {
		if winEnv[k] != v {
			t.Errorf("windows env %s = %q, want %q", k, winEnv[k], v)
		}
	}

	linuxEnv := envToMap(npmInstallEnvForOS("linux", "/tmp/npm", "/tmp/home", "/tmp/cache", "/tmp/tmp"))
	if linuxEnv["HOME"] != "/tmp/home" || linuxEnv["TMPDIR"] != "/tmp/tmp" {
		t.Errorf("unexpected linux env: %v", linuxEnv)
	}
	if _, leaked := linuxEnv["APPDATA"]; leaked {
		t.Errorf("linux env unexpectedly contained APPDATA=%q", linuxEnv["APPDATA"])
	}
}

func envToMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}
