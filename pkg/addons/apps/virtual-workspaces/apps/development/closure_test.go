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
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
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
	// Regression: empty pattern never matches; bare directory matches descendants only.
	if matchClosureGlob("", "apps/api/main.go") {
		t.Error("empty pattern must not match any file")
	}
	if !matchClosureGlob("packages/ui", "packages/ui/Button.tsx") || matchClosureGlob("packages/ui", "packages/ui-kit/Button.tsx") {
		t.Error("bare directory glob mismatch")
	}
	// Regression: capable agents always receive runtimeConfig even when overrides are cleared.
	if rt := runtimeConfigForComponent(ClosureConfig{Path: "."}, templateinfo.Component{WorkspacePath: "."}, true); rt == nil || rt.AppDir != "." {
		t.Fatalf("expected non-nil runtimeConfig for capable agent reset, got %+v", rt)
	}
	if rt := runtimeConfigForComponent(ClosureConfig{Path: "."}, templateinfo.Component{WorkspacePath: "."}, false); rt != nil {
		t.Fatalf("expected nil runtimeConfig for legacy agent without overrides, got %+v", rt)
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

type closureTree struct {
	tree
	delta workspace.ClosureDelta
}

func (c *closureTree) ReadClosureSnapshot(context.Context, Scope, workspace.SourceWorkspaceScope, workspace.ClosureSpec) (workspace.ClosureSnapshot, error) {
	return workspace.ClosureSnapshot{}, nil
}

func (c *closureTree) ReadClosureDelta(context.Context, Scope, workspace.SourceWorkspaceScope, uint64, string, workspace.ClosureSpec) (workspace.ClosureDelta, error) {
	return c.delta, nil
}

func TestSyncMonorepoClosureAndDelta(t *testing.T) {
	p := project(t)
	p.Spec.SourceWorkspaceRef = "sws-mono-main"
	p.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{
		RepositoryRef: "mono",
		Branch:        "main",
		Path:          "apps/web",
		IncludePaths:  []string{"packages/ui/**"},
		WorkflowFile:  ".github/workflows/build-web.yaml",
	}
	p.Spec.Development = &appsv1alpha1.ProjectDevelopmentSpec{
		InstallCommand: "pnpm install --frozen-lockfile",
		StartCommand:   "pnpm --filter web dev",
		WatchPaths:     []string{"packages/ui/**"},
	}
	p.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{
		Instance:       "shop-dev",
		InstanceUID:    "inst-uid-1",
		SyncedRevision: 1,
	}

	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-mono-main", UID: "sws-uid-1"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main"},
	}
	tmpl := template()
	// Make web a root-relative component so effectiveAppDir = apps/web.
	specDev := tmpl.Object["spec"].(map[string]any)["development"].(map[string]any)["components"].(map[string]any)
	delete(specDev, "api")
	specDev["web"].(map[string]any)["workspacePath"] = "."

	inst := instance(map[string]any{}, nil)
	inst.SetUID("inst-uid-1")

	allFiles := map[string]string{
		"pnpm-workspace.yaml":              "packages:\n  - apps/*\n",
		"package.json":                     `{"private":true}`,
		"pnpm-lock.yaml":                   "lockfileVersion: 9",
		"packages/ui/Button.tsx":           "export const Button = 2;",
		"apps/web/src/main.tsx":            "import Button from 'ui';",
		"apps/api/main.go":                 "package main",
		".github/workflows/build-web.yaml": "name: build",
	}
	wc := &closureTree{
		tree: tree{
			revision: 2,
			files:    allFiles,
			binaries: map[string][]byte{"apps/web/logo.png": {0x89, 'P', 'N', 'G'}},
			change:   &SourceChange{SourceRevision: 2},
		},
		delta: workspace.ClosureDelta{
			Revision: 2,
			Changed:  []workspace.File{{Path: "packages/ui/Button.tsx", Content: "export const Button = 2;"}},
		},
	}

	e := newEnv(t, Options{SourceTree: wc}, p, sw, tmpl, inst)
	if err := e.client.Get(t.Context(), client.ObjectKey{Name: "shop"}, p); err != nil {
		t.Fatal(err)
	}
	var gotReq map[string]any
	e.runtime.answer = func(c call) (int, string) {
		if c.Verb == verbProcess {
			return http.StatusOK, `{"syncEncodings":["utf-8","base64"],"syncModes":["full","delta"],"sourceRevision":1,"sourceDigest":"` + strings.Repeat("a", 64) + `"}`
		}
		if c.Verb == verbSync {
			_ = json.Unmarshal(c.Body, &gotReq)
			return http.StatusOK, `{"phase":"Synced","mode":"delta","sourceRevision":2}`
		}
		return http.StatusOK, `{}`
	}
	if rec := e.syncNow(); rec.Code != http.StatusOK {
		t.Fatalf("monorepo delta sync failed: %d: %s", rec.Code, rec.Body.String())
	}
	if gotReq["mode"] != "delta" {
		t.Fatalf("expected mode=delta, got %v", gotReq["mode"])
	}
	rtCfg, _ := gotReq["runtimeConfig"].(map[string]any)
	if rtCfg == nil || rtCfg["appDir"] != "apps/web" || rtCfg["installCommand"] != "pnpm install --frozen-lockfile" || rtCfg["startAtRoot"] != true {
		t.Fatalf("unexpected runtimeConfig: %+v", rtCfg)
	}
	sentFiles, _ := gotReq["files"].([]any)
	if len(sentFiles) != 1 || sentFiles[0].(map[string]any)["path"] != "packages/ui/Button.tsx" {
		t.Fatalf("expected only delta file packages/ui/Button.tsx, got %+v", sentFiles)
	}
}
