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

func TestHarnessCommandValidation(t *testing.T) {
	if err := HarnessCommand([]string{"install"}); err == nil {
		t.Fatal("expected usage error with missing harness name")
	}
	if err := HarnessCommand([]string{"install", "antigravity"}); err == nil || !strings.Contains(err.Error(), "claude, codex, or all") {
		t.Fatalf("expected install target error, got %v", err)
	}
	if err := HarnessCommand([]string{"login", "claude"}); err == nil || !strings.Contains(err.Error(), "use install") {
		t.Fatalf("expected login action to be rejected, got %v", err)
	}
	if err := HarnessCommand([]string{"logout", "claude"}); err == nil || !strings.Contains(err.Error(), "use install") {
		t.Fatalf("expected logout action to be rejected, got %v", err)
	}
	if err := HarnessCommand([]string{"bogus", "antigravity"}); err == nil {
		t.Fatal("expected invalid action error")
	}
	if _, _, err := resolveInstallAccount(t.TempDir(), "nonexistent-user-for-test-12345"); err == nil {
		t.Fatal("expected error resolving nonexistent runner user")
	}
}
