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

package development

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
)

func TestRouteClosureFilesPreservesRepoRelativePaths(t *testing.T) {
	files := []syncFile{
		{Path: "pnpm-workspace.yaml", Content: "packages:\n  - apps/*\n  - packages/*\n"},
		{Path: "package.json", Content: `{"private":true}`},
		{Path: "pnpm-lock.yaml", Content: "lockfileVersion: 9"},
		{Path: "packages/ui/src/Button.tsx", Content: "export const Button = 1;"},
		{Path: "apps/web/package.json", Content: `{"name":"web"}`},
		{Path: "apps/web/src/main.tsx", Content: "import Button from 'ui';"},
		{Path: "apps/api/main.go", Content: "package main"},
		{Path: ".github/workflows/build-web.yaml", Content: "name: build"},
	}
	components := map[string]templateinfo.Component{
		"web": {WorkspacePath: ".", Toolchain: "node", StartCommand: "pnpm dev"},
	}
	cfg := ClosureConfig{
		Path:         "apps/web",
		IncludePaths: []string{"packages/ui/**"},
		WorkflowFile: ".github/workflows/build-web.yaml",
		WatchPaths:   []string{"packages/shared/**"},
	}
	routed := routeClosureFiles(files, components, cfg)
	var got []string
	for _, f := range routed["web"] {
		got = append(got, f.Path)
	}
	want := []string{
		"pnpm-workspace.yaml",
		"package.json",
		"pnpm-lock.yaml",
		"packages/ui/src/Button.tsx",
		"apps/web/package.json",
		"apps/web/src/main.tsx",
		".github/workflows/build-web.yaml",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("routed paths = %v, want %v", got, want)
	}

	// Sibling apps/api is excluded from web's closure.
	if isClosureAffectedByChanges([]string{"apps/api/main.go"}, cfg, components) {
		t.Error("expected sibling edit not to affect web closure")
	}
	if !isClosureAffectedByChanges([]string{"packages/ui/src/Button.tsx"}, cfg, components) {
		t.Error("expected shared includePath edit to affect web closure")
	}
	if !isClosureAffectedByChanges([]string{"pnpm-lock.yaml"}, cfg, components) {
		t.Error("expected root lockfile edit to affect web closure")
	}
}

func TestRouteClosureLegacyBackwardCompat(t *testing.T) {
	files := []syncFile{
		{Path: "api/go.mod", Content: "module api"},
		{Path: "web/package.json", Content: "{}"},
		{Path: "README.md", Content: "hi"},
	}
	components := map[string]templateinfo.Component{
		"api": {WorkspacePath: "api", Toolchain: "go"},
		"web": {WorkspacePath: "web", Toolchain: "node"},
	}
	cfg := ClosureConfig{Path: "."}
	routed := routeClosureFiles(files, components, cfg)
	if len(routed["api"]) != 1 || routed["api"][0].Path != "go.mod" {
		t.Fatalf("legacy api routing broken: %+v", routed["api"])
	}
	if len(routed["web"]) != 1 || routed["web"][0].Path != "package.json" {
		t.Fatalf("legacy web routing broken: %+v", routed["web"])
	}
}

func TestValidateToolchainsWalksUpToRoot(t *testing.T) {
	components := map[string]templateinfo.Component{
		"web": {WorkspacePath: ".", Toolchain: "node", StartCommand: "pnpm dev"},
	}
	cfg := ClosureConfig{Path: "apps/web", IncludePaths: []string{"packages/ui/**"}}
	// Root package.json satisfies validation for apps/web even when apps/web has no package.json.
	routed := map[string][]syncFile{
		"web": {
			{Path: "package.json", Content: "{}"},
			{Path: "apps/web/src/index.ts", Content: "console.log(1)"},
		},
	}
	if err := validateToolchainsForClosure(routed, components, cfg); err != nil {
		t.Fatalf("expected root package.json to satisfy toolchain check, got: %v", err)
	}
	// Go workspace manifest go.work at root satisfies cmd/api.
	goComps := map[string]templateinfo.Component{
		"api": {WorkspacePath: ".", Toolchain: "go", StartCommand: "go run ."},
	}
	goCfg := ClosureConfig{Path: "cmd/api"}
	goRouted := map[string][]syncFile{
		"api": {
			{Path: "go.work", Content: "go 1.24"},
			{Path: "cmd/api/main.go", Content: "package main"},
		},
	}
	if err := validateToolchainsForClosure(goRouted, goComps, goCfg); err != nil {
		t.Fatalf("expected root go.work to satisfy Go toolchain check, got: %v", err)
	}
	// Missing everywhere still returns preconditionError.
	missing := map[string][]syncFile{"web": {{Path: "apps/web/src/index.ts", Content: "x"}}}
	if err := validateToolchainsForClosure(missing, components, cfg); err == nil {
		t.Fatal("expected missing manifest error")
	}
}

func TestPostComponentSyncDeltaFallbackOn409(t *testing.T) {
	wc := &tree{revision: 2, files: map[string]string{"web/package.json": "{}"}}
	e := newEnv(t, Options{SourceTree: wc}, project(t), template(), instance(map[string]any{}, nil))
	var modes []string
	e.runtime.answer = func(c call) (int, string) {
		if c.Verb == verbSync {
			if strings.Contains(string(c.Body), `"mode":"delta"`) {
				modes = append(modes, "delta")
				return http.StatusConflict, `{"error":"baseline missing","resyncRequired":true}`
			}
			modes = append(modes, "full")
			return http.StatusOK, `{"phase":"Synced","mode":"full","sourceRevision":2}`
		}
		return http.StatusOK, `{}`
	}
	s := newServer(e.opts)
	fullFiles := []syncFile{{Path: "apps/web/package.json", Content: "{}"}}
	fullDigest := syncDigest(fullFiles)
	deltaReq := syncRequest{
		Mode:         syncModeDelta,
		BaseRevision: 1,
		SourceDigest: fullDigest,
		Files:        fullFiles,
		Restart:      "auto",
	}
	fullReq := syncRequest{
		Mode:         syncModeFull,
		SourceDigest: fullDigest,
		Files:        fullFiles,
		Restart:      "auto",
	}
	if _, err := s.postComponentSyncWithFallback(t.Context(), sandbox{config: e.ws.ws.Config}, revisions{}, ref{Name: "shop-dev", Component: "web"}, 2, deltaReq, &fullReq); err != nil {
		t.Fatalf("delta fallback failed: %v", err)
	}
	if !reflect.DeepEqual(modes, []string{"delta", "full"}) {
		t.Fatalf("modes = %v, want [delta full]", modes)
	}
}

func TestEffectiveAppDir(t *testing.T) {
	cases := []struct {
		repo, comp, want string
	}{
		{".", ".", "."},
		{".", "web", "web"},
		{"apps/web", ".", "apps/web"},
		{"apps/web", "apps/web", "apps/web"},
		{"apps/shop", "web", "apps/shop/web"},
	}
	for _, tc := range cases {
		if got := effectiveAppDir(tc.repo, tc.comp); got != tc.want {
			t.Errorf("effectiveAppDir(%q, %q) = %q, want %q", tc.repo, tc.comp, got, tc.want)
		}
	}
}
