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

package projects

import (
	"strings"
	"testing"
	"time"
)

func TestNormalizeRepoPath(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", ".", false},
		{".", ".", false},
		{"./", ".", false},
		{"apps/web", "apps/web", false},
		{"apps/web/", "apps/web", false},
		{"./apps/web", "apps/web", false},
		{"/apps/web", "", true},
		{"../secret", "", true},
		{"apps/../../secret", "", true},
		{`apps\web`, "apps/web", false},
	}
	for _, tc := range cases {
		got, err := normalizeRepoPath(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("normalizeRepoPath(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("normalizeRepoPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPathsOverlap(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{".", "apps/web", true},
		{"apps/web", ".", true},
		{"apps/web", "apps/web", true},
		{"apps/web", "apps/web/admin", true},
		{"apps/a/b", "apps/a", true},
		{"apps/web", "apps/website", false},
		{"apps/web", "apps/api", false},
	}
	for _, tc := range cases {
		if got := pathsOverlap(tc.a, tc.b); got != tc.want {
			t.Errorf("pathsOverlap(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestMatchClosureGlob(t *testing.T) {
	cases := []struct {
		pattern string
		path    string
		want    bool
	}{
		{"pnpm-lock.yaml", "pnpm-lock.yaml", true},
		{"pnpm-lock.yaml", "apps/web/pnpm-lock.yaml", false},
		{"packages/ui/**", "packages/ui/src/Button.tsx", true},
		{"packages/ui/**", "packages/ui-kit/index.ts", false},
		{"packages/ui/", "packages/ui/package.json", true},
		{"**/*.proto", "api/v1/service.proto", true},
		{"apps/*/package.json", "apps/web/package.json", true},
		{"apps/*/package.json", "apps/web/nested/package.json", false},
	}
	for _, tc := range cases {
		if got := matchClosureGlob(tc.pattern, tc.path); got != tc.want {
			t.Errorf("matchClosureGlob(%q, %q) = %v, want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
}

func TestClosureOwnershipAndWriteBoundary(t *testing.T) {
	closure := projectClosure{
		Path:         "apps/web",
		IncludePaths: []string{"pnpm-lock.yaml", "packages/ui/**"},
		WorkflowFile: ".github/workflows/build-web.yaml",
	}
	siblings := []siblingProject{
		{Name: "api-proj", Path: "apps/api"},
	}

	if own, owner := classifyOwnership(closure, siblings, "apps/web/src/App.tsx"); own != ownershipOwned || owner != "" {
		t.Errorf("owned got (%q, %q)", own, owner)
	}
	if own, owner := classifyOwnership(closure, siblings, "packages/ui/Button.tsx"); own != ownershipShared || owner != "" {
		t.Errorf("shared got (%q, %q)", own, owner)
	}
	if own, owner := classifyOwnership(closure, siblings, "apps/api/main.go"); own != ownershipSibling || owner != "api-proj" {
		t.Errorf("sibling got (%q, %q)", own, owner)
	}
	if own, owner := classifyOwnership(closure, siblings, "docs/guide.md"); own != ownershipWorkspace || owner != "" {
		t.Errorf("workspace got (%q, %q)", own, owner)
	}

	for _, allowed := range []string{"apps/web/src/App.tsx", "packages/ui/Button.tsx", "pnpm-lock.yaml", ".github/workflows/build-web.yaml"} {
		if ok, owner, reason := closure.allowsWrite(siblings, allowed); !ok {
			t.Errorf("expected %q to be writable, got owner=%q reason=%q", allowed, owner, reason)
		}
	}
	if ok, owner, _ := closure.allowsWrite(siblings, "apps/api/main.go"); ok || owner != "api-proj" {
		t.Errorf("expected sibling write rejected with api-proj, got ok=%v owner=%q", ok, owner)
	}
	if ok, owner, _ := closure.allowsWrite(siblings, "docs/guide.md"); ok || owner != "" {
		t.Errorf("expected outside-closure write rejected, got ok=%v owner=%q", ok, owner)
	}
}

func TestNormalizeIncludePatternRejectsGitAndNUL(t *testing.T) {
	for _, bad := range []string{".git", ".git/config", "apps/web/.GIT/**", "foo\x00bar", "../escape", "/abs/path", "foo\nbar", "${{ github.sha }}"} {
		if _, err := normalizeIncludePattern(bad); err == nil {
			t.Errorf("normalizeIncludePattern(%q) expected error, got nil", bad)
		}
	}
	if got, err := normalizeIncludePattern("packages/ui/"); err != nil || got != "packages/ui/**" {
		t.Errorf("normalizeIncludePattern(packages/ui/) = (%q, %v)", got, err)
	}
}

func TestMatchClosureGlobLinearTimeNoReDoS(t *testing.T) {
	pat := strings.Repeat("**/a", 25) + "/**/b"
	path := strings.Repeat("a/", 60) + "c"
	start := time.Now()
	if matchClosureGlob(pat, path) {
		t.Fatal("expected mismatch")
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("glob matching took too long (%v); possible backtracking blowup", d)
	}
}

func TestSiblingWorkflowFileProtected(t *testing.T) {
	closure := projectClosure{
		Path:         "apps/web",
		IncludePaths: []string{".github/workflows/**"},
		WorkflowFile: ".github/workflows/build-web.yaml",
	}
	siblings := []siblingProject{
		{Name: "api", Path: "apps/api", WorkflowFile: ".github/workflows/build-api.yaml"},
	}
	if own, owner := classifyOwnership(closure, siblings, ".github/workflows/build-api.yaml"); own != ownershipSibling || owner != "api" {
		t.Fatalf("sibling workflow classifyOwnership = (%q, %q), want (sibling, api)", own, owner)
	}
	if ok, owner, _ := closure.allowsWrite(siblings, ".github/workflows/build-api.yaml"); ok || owner != "api" {
		t.Fatalf("sibling workflow allowsWrite = (%v, %q), want (false, api)", ok, owner)
	}
	if ok, _, _ := closure.allowsWrite(siblings, ".github/workflows/build-web.yaml"); !ok {
		t.Fatal("own workflow file must remain writable")
	}
}
