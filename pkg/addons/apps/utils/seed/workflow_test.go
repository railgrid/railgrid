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

package seed

import (
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

func TestSubpathWorkflowDefaults(t *testing.T) {
	root := SubpathOptions{ProjectName: "solo", Repository: "solo", Path: "."}
	if got := root.EffectiveWorkflowFile(""); got != ".github/workflows/build.yaml" {
		t.Errorf("root workflow = %q", got)
	}
	if got := root.EffectivePackagePrefix(); got != "solo" {
		t.Errorf("root packagePrefix = %q", got)
	}

	sub := SubpathOptions{
		ProjectName:  "web",
		Repository:   "monorepo",
		Path:         "apps/web",
		IncludePaths: []string{"pnpm-lock.yaml", "packages/ui/**"},
	}
	if got := sub.EffectiveWorkflowFile(""); got != ".github/workflows/build-web.yaml" {
		t.Errorf("sub workflow = %q", got)
	}
	if got := sub.EffectivePackagePrefix(); got != "monorepo/web" {
		t.Errorf("sub packagePrefix = %q", got)
	}
}

func TestRewriteScaffoldForSubpath(t *testing.T) {
	wf := `name: Build
on:
  push:
    branches: [main]
jobs:
  build:
    steps:
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: Dockerfile
          tags: ghcr.io/${{ github.repository }}/web:sha-${{ github.sha }}
`
	files := []workspace.File{
		{Path: "README.md", Content: "skip"},
		{Path: ".gitignore", Content: "skip"},
		{Path: "index.html", Content: "<h1>hi</h1>"},
		{Path: ".github/workflows/build.yaml", Content: wf},
		{Path: ".github/CODEOWNERS", Content: "skip"},
	}
	opts := SubpathOptions{
		ProjectName:  "web",
		Repository:   "monorepo",
		Path:         "apps/web",
		IncludePaths: []string{"pnpm-lock.yaml", "packages/ui/**"},
	}
	got := RewriteScaffoldForSubpath(files, opts, ".github/workflows/build.yaml")
	if len(got) != 2 {
		t.Fatalf("got %d files (%+v), want 2", len(got), got)
	}
	if got[0].Path != "apps/web/index.html" {
		t.Errorf("file[0].Path = %q, want apps/web/index.html", got[0].Path)
	}
	if got[1].Path != ".github/workflows/build-web.yaml" {
		t.Errorf("file[1].Path = %q, want .github/workflows/build-web.yaml", got[1].Path)
	}
	rewritten := got[1].Content
	for _, want := range []string{
		`paths:`,
		`"apps/web/**"`,
		`"pnpm-lock.yaml"`,
		`"packages/ui/**"`,
		`".github/workflows/build-web.yaml"`,
		`context: .`,
		`file: apps/web/Dockerfile`,
		`ghcr.io/${{ github.repository_owner }}/${{ github.event.repository.name }}/web/web:sha-${{ github.sha }}`,
	} {
		if !strings.Contains(rewritten, want) {
			t.Errorf("rewritten workflow missing %q:\n%s", want, rewritten)
		}
	}
}
