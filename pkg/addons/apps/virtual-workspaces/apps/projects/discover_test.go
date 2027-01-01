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
	"slices"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

func TestDiscoverPNPMTurboMonorepo(t *testing.T) {
	paths := []string{
		"pnpm-workspace.yaml",
		"package.json",
		"pnpm-lock.yaml",
		"turbo.json",
		"apps/web/package.json",
		"apps/web/Dockerfile",
		"apps/api/package.json",
		"packages/ui/package.json",
		"packages/tokens/package.json",
		"node_modules/ignored/package.json",
	}
	contents := map[string]string{
		"pnpm-workspace.yaml": "packages:\n  - 'apps/*'\n  - 'packages/*'\n",
		"package.json":        `{"name":"acme-monorepo","private":true}`,
		"apps/web/package.json": `{
			"name": "@acme/web",
			"scripts": {"dev": "vite"},
			"dependencies": {"@acme/ui": "workspace:*", "react": "^19.0.0"}
		}`,
		"apps/api/package.json": `{
			"name": "@acme/api",
			"scripts": {"start": "node server.js"},
			"dependencies": {"fastify": "^5.0.0"}
		}`,
		"packages/ui/package.json": `{
			"name": "@acme/ui",
			"dependencies": {"@acme/tokens": "workspace:*"}
		}`,
		"packages/tokens/package.json": `{"name":"@acme/tokens"}`,
	}
	existing := []existingProjectSummary{
		{Name: "web-existing", DisplayName: "Web Existing", Path: "apps/web", Branch: "main"},
	}

	resp := discoverMonorepoTree(paths, contents, "acme", "main", existing)
	if len(resp.Candidates) != 2 {
		t.Fatalf("got %d candidates (%+v), want 2", len(resp.Candidates), resp.Candidates)
	}
	api := resp.Candidates[0]
	web := resp.Candidates[1]
	if api.Path != "apps/api" || api.SuggestedTemplate != "application" || api.ExistingProject != "" {
		t.Errorf("unexpected api candidate: %+v", api)
	}
	if web.Path != "apps/web" || web.SuggestedTemplate != "simple-webapp" || web.ExistingProject != "web-existing" {
		t.Errorf("unexpected web candidate: %+v", web)
	}
	for _, want := range []string{"pnpm-workspace.yaml", "package.json", "pnpm-lock.yaml", "turbo.json", "packages/ui/**", "packages/tokens/**"} {
		if !slices.Contains(web.IncludePaths, want) {
			t.Errorf("web includePaths %v missing %q", web.IncludePaths, want)
		}
	}
	if slices.Contains(api.IncludePaths, "packages/ui/**") {
		t.Errorf("api should not include unused packages/ui/**: %v", api.IncludePaths)
	}
}

func TestDiscoverGoWorkAndCmdMonorepo(t *testing.T) {
	paths := []string{
		"go.work",
		"go.mod",
		"go.sum",
		"cmd/server/main.go",
		"cmd/worker/main.go",
		"internal/auth/auth.go",
		"pkg/util/util.go",
		"services/billing/go.mod",
		"services/billing/Dockerfile",
	}
	contents := map[string]string{
		"go.work":                 "go 1.24\n\nuse (\n\t.\n\t./services/billing\n)\n",
		"go.mod":                  "module example.com/acme\n",
		"services/billing/go.mod": "module example.com/acme/billing\n\nreplace example.com/acme/shared => ../../pkg/util\n",
	}

	resp := discoverMonorepoTree(paths, contents, "acme-go", "main", nil)
	if len(resp.Candidates) != 3 {
		t.Fatalf("got %d candidates (%+v), want 3", len(resp.Candidates), resp.Candidates)
	}
	if resp.Candidates[0].Path != "cmd/server" || !slices.Contains(resp.Candidates[0].IncludePaths, "internal/**") {
		t.Errorf("unexpected cmd/server: %+v", resp.Candidates[0])
	}
	if resp.Candidates[2].Path != "services/billing" || !slices.Contains(resp.Candidates[2].IncludePaths, "pkg/util/**") {
		t.Errorf("unexpected services/billing: %+v", resp.Candidates[2])
	}
}

func TestDiscoverUVAndCargoMonorepos(t *testing.T) {
	uvPaths := []string{
		"pyproject.toml",
		"uv.lock",
		"apps/ml-api/pyproject.toml",
		"packages/common/pyproject.toml",
	}
	uvContents := map[string]string{
		"pyproject.toml":                 "[tool.uv.workspace]\nmembers = [\"apps/*\", \"packages/*\"]\n",
		"apps/ml-api/pyproject.toml":     "[project]\nname = \"ml-api\"\n[tool.uv.sources]\ncommon_lib = { workspace = true }\n",
		"packages/common/pyproject.toml": "[project]\nname = \"common-lib\"\n",
	}
	uvResp := discoverMonorepoTree(uvPaths, uvContents, "ml-repo", "main", nil)
	if len(uvResp.Candidates) != 1 || uvResp.Candidates[0].Path != "apps/ml-api" {
		t.Fatalf("unexpected uv candidates: %+v", uvResp.Candidates)
	}
	if !slices.Contains(uvResp.Candidates[0].IncludePaths, "packages/common/**") {
		t.Errorf("uv includePaths %v missing packages/common/**", uvResp.Candidates[0].IncludePaths)
	}

	cargoPaths := []string{
		"Cargo.toml",
		"Cargo.lock",
		"apps/gateway/Cargo.toml",
		"crates/core/Cargo.toml",
	}
	cargoContents := map[string]string{
		"Cargo.toml":              "[workspace]\nmembers = [\"apps/*\", \"crates/*\"]\n",
		"apps/gateway/Cargo.toml": "[package]\nname = \"gateway\"\n[dependencies]\ncore = { path = \"../../crates/core\" }\n",
	}
	cargoResp := discoverMonorepoTree(cargoPaths, cargoContents, "rust-repo", "main", nil)
	if len(cargoResp.Candidates) != 1 || cargoResp.Candidates[0].Path != "apps/gateway" {
		t.Fatalf("unexpected cargo candidates: %+v", cargoResp.Candidates)
	}
	if !slices.Contains(cargoResp.Candidates[0].IncludePaths, "crates/core/**") {
		t.Errorf("cargo includePaths %v missing crates/core/**", cargoResp.Candidates[0].IncludePaths)
	}
}

func TestDiscoverSingleRootAppFallback(t *testing.T) {
	paths := []string{"package.json", "index.html", "Dockerfile"}
	contents := map[string]string{"package.json": `{"name":"solo-app"}`}
	resp := discoverMonorepoTree(paths, contents, "solo-app", "main", nil)
	if len(resp.Candidates) != 1 || resp.Candidates[0].Path != "." {
		t.Fatalf("expected single root candidate, got %+v", resp.Candidates)
	}
}

func TestDiscoverExcludesNestedDeduplicatesNamesAndNegations(t *testing.T) {
	paths := []string{
		"pnpm-workspace.yaml",
		"apps/web/package.json",
		"apps/web/Dockerfile",
		"apps/web/sub/Dockerfile",
		"services/web/package.json",
		"apps/ignored/package.json",
	}
	contents := map[string]string{
		"pnpm-workspace.yaml":       "packages:\n  - 'apps/*'\n  - 'services/*'\n  - '!apps/ignored'\n",
		"apps/web/package.json":     `{"name":"web-a"}`,
		"services/web/package.json": `{"name":"web-b"}`,
		"apps/ignored/package.json": `{"name":"ignored"}`,
	}
	existing := []existingProjectSummary{
		{Name: "zeta", Path: "."},
		{Name: "alpha", Path: "."},
	}
	resp := discoverMonorepoTree(paths, contents, "mono", "main", existing)
	if len(resp.Candidates) != 2 {
		t.Fatalf("expected 2 candidates (nested and negated excluded), got %+v", resp.Candidates)
	}
	if resp.Candidates[0].SuggestedName == resp.Candidates[1].SuggestedName {
		t.Fatalf("expected deduplicated SuggestedName, got %+v", resp.Candidates)
	}
	if resp.Candidates[0].ExistingProject != "alpha" {
		t.Fatalf("expected deterministic overlap match 'alpha', got %q", resp.Candidates[0].ExistingProject)
	}
}

func TestDiscoverPartialCloneHardeningHelpers(t *testing.T) {
	for _, badURL := range []string{
		"http://example.com/repo.git",
		"https://user:pass@example.com/repo.git",
		"https:///no-host/repo.git",
	} {
		if _, _, err := discoverViaPartialCloneWithCreds(t.Context(), workspace.CloneCredentials{RemoteURL: badURL}, "main"); err == nil {
			t.Errorf("expected clone URL %q rejected", badURL)
		}
	}
	for _, bad := range []string{"--upload-pack=id", "-branch", "main..evil", "bad branch", "a:b"} {
		if err := validateOptionalBranch(bad); err == nil {
			t.Errorf("validateOptionalBranch(%q) expected error", bad)
		}
	}
	envSlice, _, _ := workspace.HardenedGitEnv(&workspace.CloneCredentials{Username: "user", Token: "secret"}, false, nil)
	env := strings.Join(envSlice, "\n")
	for _, want := range []string{
		"HOME=/nonexistent",
		"XDG_CONFIG_HOME=/nonexistent",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"http.followRedirects",
		"core.symlinks",
		"core.hooksPath",
		"protocol.file.allow",
		"protocol.ext.allow",
		"http.extraHeader",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("HardenedGitEnv missing %q", want)
		}
	}
	redacted := workspace.RedactGitToken("err raw=tok+1 enc=dXNlcjp0b2srMQ== url=tok%2B1", "user", "tok+1")
	if strings.Contains(redacted, "tok+1") || strings.Contains(redacted, "dXNlcjp0b2srMQ==") || strings.Contains(redacted, "tok%2B1") {
		t.Fatalf("secret not redacted: %s", redacted)
	}
	batch := "abc missing\n111 blob 4\nbody\n222 tree 3\nxyz\n"
	out := map[string]string{}
	parseCatFileBatch([]byte(batch), []string{"missing.json", "package.json", "dir"}, out)
	if len(out) != 1 || out["package.json"] != "body" {
		t.Fatalf("unexpected parseCatFileBatch result: %+v", out)
	}
}
