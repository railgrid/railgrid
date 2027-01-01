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
	"context"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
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
		PackagePrefix: "custom-1-prefix",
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
				`ghcr.io/${{ steps.railgrid_lc.outputs.owner }}/custom-1-prefix/api:sha-${{ github.sha }}`,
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

func TestValidatePackagePrefixAndEffectiveStripsOwner(t *testing.T) {
	ok := map[string]string{
		"":                "",
		"acme/web_app-1":  "acme/web_app-1",
		"my.repo/api/v2":  "my.repo/api/v2",
		"solo":            "solo",
		"trailing/slash/": "trailing/slash",
	}
	for in, want := range ok {
		got, err := ValidatePackagePrefix(in)
		if err != nil || got != want {
			t.Errorf("ValidatePackagePrefix(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	bad := []string{
		"custom-$1-prefix",
		"foo${{ github.sha }}",
		"foo: bar",
		"foo # comment",
		"foo;id",
		`foo"bar`,
		"foo'bar",
		"foo..bar",
		"../evil",
		"Acme/Upper",
		"foo bar",
		"foo\nbar: 1",
		"-leading",
		"trailing-",
	}
	for _, in := range bad {
		if got, err := ValidatePackagePrefix(in); err == nil {
			t.Errorf("ValidatePackagePrefix(%q) = %q, want error", in, got)
		}
	}

	sub := SubpathOptions{ProjectName: "web", Repository: "Acme/MonoRepo", Path: "apps/web"}
	if got := sub.EffectivePackagePrefix(); got != "monorepo/web" {
		t.Errorf("EffectivePackagePrefix stripped owner = %q, want monorepo/web", got)
	}
	injected := SubpathOptions{ProjectName: "web", Repository: "Acme/MonoRepo", Path: "apps/web", PackagePrefix: "bad\n  - run: evil"}
	if got := injected.EffectivePackagePrefix(); got != "monorepo/web" {
		t.Errorf("EffectivePackagePrefix with injection = %q, want monorepo/web", got)
	}
	wf := "name: Build\non:\n  push:\njobs:\n  build:\n    steps:\n      - with:\n          tags: ghcr.io/${{ github.repository }}/web:latest\n"
	out := RewriteWorkflowForSubpath(wf, injected, ".github/workflows/build-web.yaml")
	if strings.Contains(out, "run: evil") || !strings.Contains(out, "${{ steps.railgrid_lc.outputs.repo }}/web/web:latest") {
		t.Fatalf("injected packagePrefix leaked into rewritten workflow:\n%s", out)
	}
}

func TestRewriteWorkflowRound2Fixes(t *testing.T) {
	opts := SubpathOptions{ProjectName: "web", Repository: "Acme/Mono", Path: "apps/web", IncludePaths: []string{"packages/ui/**"}}

	// (a) Comma-separated GHCR tags AND both forms on the same line.
	tagsWF := `name: Build
on:
  push:
    branches: [main]
jobs:
  build:
    steps:
      - uses: docker/build-push-action@v6
        with:
          tags: ghcr.io/${{ github.repository }}/web:latest,ghcr.io/${{ github.repository_owner }}/${{ github.event.repository.name }}/web:sha-${{ github.sha }}
`
	got := RewriteWorkflowForSubpath(tagsWF, opts, ".github/workflows/build-web.yaml")
	if gotCount := strings.Count(got, "steps.railgrid_lc.outputs.owner"); gotCount != 2 {
		t.Errorf("expected both comma-separated GHCR refs rewritten (count=2), got %d:\n%s", gotCount, got)
	}
	if !strings.Contains(got, ":latest,ghcr.io/${{ steps.railgrid_lc.outputs.owner }}") {
		t.Errorf("comma delimiter was swallowed:\n%s", got)
	}

	// (b) Scalar `on: push`, trailing comments, and NOT adding `push:` to `on: [workflow_dispatch]`.
	for _, tc := range []struct {
		name      string
		in        string
		wantPush  bool
		wantPaths bool
	}{
		{"scalar push with comment", "on: push # trigger\njobs:\n  b:\n    steps:\n      - run: echo ok\n", true, true},
		{"inline list with comment", "on: [push] # trigger\njobs:\n  b:\n    steps:\n      - run: echo ok\n", true, true},
		{"block push with comment", "on:\n  push: # trigger\n    branches: [main]\njobs:\n  b:\n    steps:\n      - run: echo ok\n", true, true},
		{"workflow_dispatch only", "on: [workflow_dispatch]\njobs:\n  b:\n    steps:\n      - run: echo ok\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := RewriteWorkflowForSubpath(tc.in, opts, ".github/workflows/build-web.yaml")
			if gotPush := strings.Contains(out, "  push:"); gotPush != tc.wantPush {
				t.Errorf("contains push = %v, want %v:\n%s", gotPush, tc.wantPush, out)
			}
			if gotPaths := strings.Contains(out, `"apps/web/**"`); gotPaths != tc.wantPaths {
				t.Errorf("contains paths filter = %v, want %v:\n%s", gotPaths, tc.wantPaths, out)
			}
		})
	}

	// (c) Same-indent YAML list under paths: is skipped/replaced cleanly.
	sameIndentWF := `on:
  push:
    paths:
    - '**'
    - 'old/**'
    branches: [main]
jobs:
  build:
    steps:
      - run: echo ok
`
	got = RewriteWorkflowForSubpath(sameIndentWF, opts, ".github/workflows/build-web.yaml")
	if strings.Contains(got, "'**'") || strings.Contains(got, "'old/**'") {
		t.Errorf("same-indent paths list items were not removed:\n%s", got)
	}
	if !strings.Contains(got, `"apps/web/**"`) || !strings.Contains(got, "branches: [main]") {
		t.Errorf("expected new paths and preserved branches:\n%s", got)
	}

	// (d) Column-0 comment and leading comment inside steps: do not break injectLowercaseStep.
	commentStepsWF := `on:
  push:
jobs:
  build:
    steps:
      # leading comment before first step
# column zero comment
      - uses: docker/build-push-action@v6
        with:
          tags: ghcr.io/${{ github.repository }}/web:sha-${{ github.sha }}
`
	got = RewriteWorkflowForSubpath(commentStepsWF, opts, ".github/workflows/build-web.yaml")
	if !strings.Contains(got, "      - name: Lowercase image repository\n        id: railgrid_lc") {
		t.Errorf("expected railgrid_lc injected with 6-space item indent:\n%s", got)
	}
}

func TestScaffoldSubpathValidationAndPostFetchExistingPaths(t *testing.T) {
	store := workspace.NewFileStore(t.TempDir())
	scope := workspace.Scope{Cluster: "ws1", ProjectName: "web", ProjectUID: "uid-web"}
	tmpl := Template{ScaffoldRepo: "https://example.com/repo.git", ScaffoldRef: "main"}
	noopFetch := func(context.Context, string, string) ([]workspace.File, error) {
		return []workspace.File{{Path: "index.html", Content: "<h1>hi</h1>"}}, nil
	}
	if _, err := ScaffoldSubpath(t.Context(), store, scope, tmpl, noopFetch, SubpathOptions{Path: "apps/web", WorkflowFile: "../evil.yaml"}); err == nil {
		t.Fatalf("expected error on invalid WorkflowFile in ScaffoldSubpath")
	}
	if _, err := ScaffoldSubpath(t.Context(), store, scope, tmpl, noopFetch, SubpathOptions{Path: "apps/web", PackagePrefix: "bad${{expr}}"}); err == nil {
		t.Fatalf("expected error on invalid PackagePrefix in ScaffoldSubpath")
	}
	if _, err := BuildWorkflowSubpath(t.Context(), store, scope, Template{Info: templateinfo.Info{BuildWorkflowPath: ".github/workflows/build.yaml"}, ScaffoldRepo: "https://example.com/repo.git"}, noopFetch, SubpathOptions{Path: "apps/web", PackagePrefix: "bad: yaml"}); err == nil {
		t.Fatalf("expected error on invalid PackagePrefix in BuildWorkflowSubpath")
	}
	// File created during fetch() must be detected by post-fetch existingPaths so subpath seed skips overwriting it.
	raceFetch := func(context.Context, string, string) ([]workspace.File, error) {
		if _, err := store.WriteFile(t.Context(), scope, workspace.WriteOptions{Path: ".github/workflows/build-web.yaml", Content: "existing"}); err != nil {
			t.Fatal(err)
		}
		return []workspace.File{
			{Path: "index.html", Content: "<h1>web</h1>"},
			{Path: ".github/workflows/build.yaml", Content: "on: push\n"},
		}, nil
	}
	tmpl.BuildWorkflowPath = ".github/workflows/build.yaml"
	n, err := ScaffoldSubpath(t.Context(), store, scope, tmpl, raceFetch, SubpathOptions{ProjectName: "web", Repository: "mono", Path: "apps/web"})
	if err != nil {
		t.Fatalf("ScaffoldSubpath raceFetch: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected only apps/web/index.html written (skipping existing workflow), got n=%d", n)
	}
	wf, err := store.ReadFile(t.Context(), scope, workspace.ReadOptions{Path: ".github/workflows/build-web.yaml"})
	if err != nil || wf.Content != "existing" {
		t.Fatalf("existing workflow created during fetch was overwritten: %+v err=%v", wf, err)
	}
}
