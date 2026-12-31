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

package workspace

import (
	"testing"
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
		{"./apps/web/", "apps/web", false},
		{`apps\web\src`, "apps/web/src", false},
		{"/abs/path", "", true},
		{"../escape", "", true},
		{"apps/../other", "", true},
		{"apps/.git/config", "", true},
		{"bad\x00path", "", true},
	}
	for _, tc := range cases {
		got, err := NormalizeRepoPath(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("NormalizeRepoPath(%q) = %q, want error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("NormalizeRepoPath(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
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
		{".", ".", true},
		{"apps/web", "apps/web", true},
		{"apps/web", "apps/web/frontend", true},
		{"apps/a/b", "apps/a", true},
		{"apps/web", "apps/web2", false},
		{"apps/web", "apps/api", false},
		{"services/a", "apps/a", false},
	}
	for _, tc := range cases {
		got, err := PathsOverlap(tc.a, tc.b)
		if err != nil || got != tc.want {
			t.Errorf("PathsOverlap(%q, %q) = (%v, %v), want %v", tc.a, tc.b, got, err, tc.want)
		}
	}
}

func TestMatchesClosureAndOwnership(t *testing.T) {
	closure := ClosureSpec{
		Path:          "apps/web",
		IncludePaths:  []string{"pnpm-workspace.yaml", "packages/ui/**", "packages/shared/*.json"},
		WorkflowFile:  ".github/workflows/build-web.yaml",
		RootManifests: []string{"package.json", "pnpm-lock.yaml"},
	}
	for _, hit := range []string{
		"apps/web/src/main.tsx",
		"pnpm-workspace.yaml",
		"packages/ui/src/Button.tsx",
		"packages/shared/tsconfig.json",
		".github/workflows/build-web.yaml",
		"package.json",
		"pnpm-lock.yaml",
	} {
		if !MatchesClosure(hit, closure) {
			t.Errorf("MatchesClosure(%q) = false, want true", hit)
		}
	}
	for _, miss := range []string{
		"apps/api/main.go",
		"apps/web2/index.ts",
		"packages/shared/deep/file.json",
		".github/workflows/build-api.yaml",
	} {
		if MatchesClosure(miss, closure) {
			t.Errorf("MatchesClosure(%q) = true, want false", miss)
		}
	}

	if got := ClassifyPathOwnership("apps/web/a.ts", closure.Path, closure.IncludePaths, closure.WorkflowFile, []string{"apps/api"}); got != OwnershipOwned {
		t.Errorf("owned = %q", got)
	}
	if got := ClassifyPathOwnership("packages/ui/Button.tsx", closure.Path, closure.IncludePaths, closure.WorkflowFile, []string{"apps/api"}); got != OwnershipShared {
		t.Errorf("shared = %q", got)
	}
	if got := ClassifyPathOwnership("apps/api/main.go", closure.Path, closure.IncludePaths, closure.WorkflowFile, []string{"apps/api"}); got != OwnershipSibling {
		t.Errorf("sibling = %q", got)
	}
	if got := ClassifyPathOwnership("docs/README.md", closure.Path, closure.IncludePaths, closure.WorkflowFile, []string{"apps/api"}); got != OwnershipWorkspace {
		t.Errorf("workspace = %q", got)
	}
	// Sibling precedence beats broad includePaths globs (e.g. "**" or "apps/**").
	if got := ClassifyPathOwnership("apps/api/main.go", "apps/web", []string{"**", "apps/**"}, "", []string{"apps/api"}); got != OwnershipSibling {
		t.Errorf("sibling shadowed by broad glob: got %q, want %q", got, OwnershipSibling)
	}
	// Consecutive "**" segments and invalid includePaths validation.
	if err := ValidateIncludePaths([]string{"packages/ui/**", "packages/**/**/src/*.ts", "pnpm-lock.yaml"}); err != nil {
		t.Errorf("unexpected ValidateIncludePaths error: %v", err)
	}
	for _, bad := range []string{"/abs", "../escape", ".git/config", "bad\x00glob"} {
		if err := ValidateIncludePaths([]string{bad}); err == nil {
			t.Errorf("ValidateIncludePaths(%q) = nil, want error", bad)
		}
	}
	if got, err := NormalizeIncludeGlob("packages/**/**/ui/**"); err != nil || got != "packages/**/ui/**" {
		t.Errorf("NormalizeIncludeGlob collapse = (%q, %v)", got, err)
	}
	if !MatchesClosure("a/b/c/d/e/f.ts", ClosureSpec{Path: "apps/web", IncludePaths: []string{"**/**/**/f.ts"}}) {
		t.Errorf("expected collapsed multi-star glob to match")
	}
}
