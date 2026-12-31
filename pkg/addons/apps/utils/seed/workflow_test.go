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
		`context: "apps/web"`,
		`file: "apps/web/Dockerfile"`,
		`id: railgrid_lc`,
		`OWNER: ${{ github.repository_owner }}`,
		`REPO: ${{ github.event.repository.name }}`,
		`ghcr.io/${{ steps.railgrid_lc.outputs.owner }}/${{ steps.railgrid_lc.outputs.repo }}/web/web:sha-${{ github.sha }}`,
	} {
		if !strings.Contains(rewritten, want) {
			t.Errorf("rewritten workflow missing %q:\n%s", want, rewritten)
		}
	}
}

func TestRewriteWorkflowSubdirContextAndYAMLFormats(t *testing.T) {
	opts := SubpathOptions{
		ProjectName:   "Api",
		Repository:    "Acme/MyMono",
		Path:          "apps/api",
		IncludePaths:  []string{"packages/shared/**"},
		PackagePrefix: "custom-$1-prefix",
	}
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "inline on list and relative context",
			in: `name: Build
on: [push, pull_request]
jobs:
  build:
    steps:
      - uses: docker/build-push-action@v6
        with:
          context: ./svc
          file: "my docker/Dockerfile"
          tags: ghcr.io/${{ github.repository }}/Api:sha-${{ github.sha }}
`,
			want: []string{
				"on:\n  push:\n    paths:",
				"  pull_request:",
				`context: "apps/api/svc"`,
				`file: "apps/api/my docker/Dockerfile"`,
				`ghcr.io/${{ steps.railgrid_lc.outputs.owner }}/custom-$1-prefix/api:sha-${{ github.sha }}`,
			},
		},
		{
			name: "empty push mapping and inline paths list",
			in: `name: Build
on:
  push: {}
jobs:
  build:
    steps:
      - run: echo ok
`,
			want: []string{
				"  push:\n    paths:\n      - \"apps/api/**\"",
			},
		},
		{
			name: "replaces inline paths list",
			in: `name: Build
on:
  push:
    paths: ["**"]
jobs:
  build:
    steps:
      - run: echo ok
`,
			want: []string{
				"    paths:\n      - \"apps/api/**\"",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RewriteWorkflowForSubpath(tc.in, opts, ".github/workflows/build-api.yaml")
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in:\n%s", w, got)
				}
			}
			if strings.Contains(got, `["**"]`) {
				t.Errorf("inline paths list was not replaced:\n%s", got)
			}
		})
	}
}

func TestValidateWorkflowFile(t *testing.T) {
	ok := map[string]string{
		"":                                 "",
		"build-web.yaml":                   ".github/workflows/build-web.yaml",
		".github/workflows/custom-ci.yml":  ".github/workflows/custom-ci.yml",
		"  .github/workflows/build.yaml  ": ".github/workflows/build.yaml",
	}
	for in, want := range ok {
		got, err := ValidateWorkflowFile(in)
		if err != nil || got != want {
			t.Errorf("ValidateWorkflowFile(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	bad := []string{
		".",
		"scripts/deploy.yaml",
		"../evil.yaml",
		".github/workflows/nested/build.yaml",
		".github/workflows/build.sh",
		"build\n- run: id.yaml",
		"${{ github.ref }}.yaml",
		`.github\workflows\build.yaml`,
	}
	for _, in := range bad {
		if got, err := ValidateWorkflowFile(in); err == nil {
			t.Errorf("ValidateWorkflowFile(%q) = %q, want error", in, got)
		}
	}
}
