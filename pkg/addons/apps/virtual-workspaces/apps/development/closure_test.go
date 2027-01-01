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
	"slices"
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

func TestLegacyMultiComponentTemplateRuntimeConfigAndExec(t *testing.T) {
	p := project(t)
	p.Spec.Repository = nil // legacy 1:1 layout (Path: ".")
	comp := templateinfo.Component{WorkspacePath: "web", Toolchain: "node", StartCommand: "npm run dev"}

	if got := projectEffectiveAppDir(p, comp); got != "." {
		t.Fatalf("projectEffectiveAppDir(legacy web) = %q, want %q", got, ".")
	}
	rt := runtimeConfigForComponent(ProjectClosureConfig(p), comp, true)
	if rt == nil || rt.AppDir != "." {
		t.Fatalf("runtimeConfigForComponent(legacy web, capable=true) = %+v, want AppDir=.", rt)
	}
	// Monorepo layout keeps effective appDir.
	p.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{Path: "apps/web"}
	if got := projectEffectiveAppDir(p, templateinfo.Component{WorkspacePath: "."}); got != "apps/web" {
		t.Fatalf("projectEffectiveAppDir(monorepo) = %q, want apps/web", got)
	}
}

type filteredClosureTree struct {
	closureTree
	lastFilter func(relPath string) bool
	onDelta    func()
}

func (f *filteredClosureTree) ReadFiltered(ctx context.Context, scope Scope, maxTextBytes int64, filter func(relPath string) bool) (Tree, error) {
	f.lastFilter = filter
	tr, err := f.Read(ctx, scope, maxTextBytes)
	if err != nil || filter == nil {
		return tr, err
	}
	var kept []TreeFile
	for _, tf := range tr.Files {
		if filter(tf.Path) {
			kept = append(kept, tf)
		}
	}
	tr.Files = kept
	return tr, nil
}

func (f *filteredClosureTree) ReadClosureDelta(ctx context.Context, scope Scope, sw workspace.SourceWorkspaceScope, sinceRev uint64, sinceSHA string, closure workspace.ClosureSpec) (workspace.ClosureDelta, error) {
	if f.onDelta != nil {
		f.onDelta()
	}
	return f.delta, nil
}

func TestNonMonorepoSourceWorkspaceSkipsDeltaAndMonorepoBinaryFallback(t *testing.T) {
	// Part 1: Non-monorepo 1:1 SourceWorkspace project must use mode=full (never delta).
	p := project(t)
	p.Spec.SourceWorkspaceRef = "sws-legacy-main"
	p.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "legacy", Branch: "main", Path: "."}
	p.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{Instance: "shop-dev", InstanceUID: "inst-uid-1", SyncedRevision: 1}
	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-legacy-main", UID: "sws-uid-1"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "legacy", Branch: "main"},
	}
	tmpl := template()
	specDev := tmpl.Object["spec"].(map[string]any)["development"].(map[string]any)["components"].(map[string]any)
	delete(specDev, "api")
	inst := instance(map[string]any{}, nil)
	inst.SetUID("inst-uid-1")
	wc := &closureTree{
		tree: tree{
			revision: 2,
			files:    map[string]string{"web/package.json": "{}"},
			binaries: map[string][]byte{"web/logo.png": {0x89, 'P', 'N', 'G', 0, 1}},
			change:   &SourceChange{SourceRevision: 2},
		},
		delta: workspace.ClosureDelta{Revision: 2, Changed: []workspace.File{{Path: "web/logo.png", Content: string([]byte{0x89, 'P', 'N', 'G', 0, 1})}}},
	}
	e := newEnv(t, Options{SourceTree: wc}, p, sw, tmpl, inst)
	var gotReq syncRequest
	e.runtime.answer = func(c call) (int, string) {
		if c.Verb == verbProcess {
			return http.StatusOK, `{"syncEncodings":["utf-8","base64"],"syncModes":["full","delta"],"sourceRevision":1,"sourceDigest":"` + strings.Repeat("a", 64) + `"}`
		}
		if c.Verb == verbSync {
			_ = json.Unmarshal(c.Body, &gotReq)
			return http.StatusOK, `{"phase":"Synced","mode":"full","sourceRevision":2}`
		}
		return http.StatusOK, `{}`
	}
	if rec := e.syncNow(); rec.Code != http.StatusOK {
		t.Fatalf("legacy SourceWorkspace sync failed: %d: %s", rec.Code, rec.Body.String())
	}
	if gotReq.Mode == syncModeDelta {
		t.Fatalf("non-monorepo SourceWorkspace must not send delta sync")
	}
	if gotReq.RuntimeConfig == nil || gotReq.RuntimeConfig.AppDir != "." {
		t.Fatalf("expected runtimeConfig.AppDir='.' for legacy template, got %+v", gotReq.RuntimeConfig)
	}

	// Part 2: Monorepo delta returning binary bytes falls back cleanly to full sync.
	mp := project(t)
	mp.Spec.SourceWorkspaceRef = "sws-mono-main"
	mp.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Branch: "main", Path: "apps/web"}
	mp.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{Instance: "shop-dev", InstanceUID: "inst-uid-2", SyncedRevision: 1}
	msw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-mono-main", UID: "sws-uid-2"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main"},
	}
	mtmpl := template()
	mspecDev := mtmpl.Object["spec"].(map[string]any)["development"].(map[string]any)["components"].(map[string]any)
	delete(mspecDev, "api")
	mspecDev["web"].(map[string]any)["workspacePath"] = "."
	minst := instance(map[string]any{}, nil)
	minst.SetUID("inst-uid-2")
	mwc := &filteredClosureTree{
		closureTree: closureTree{
			tree: tree{
				revision: 2,
				files:    map[string]string{"apps/web/package.json": "{}", "apps/web/asset.bin": "text"},
				change:   &SourceChange{SourceRevision: 2},
			},
			delta: workspace.ClosureDelta{
				Revision: 2,
				Changed:  []workspace.File{{Path: "apps/web/asset.bin", Content: string([]byte{0x89, 0x00, 0x01})}},
			},
		},
	}
	me := newEnv(t, Options{SourceTree: mwc}, mp, msw, mtmpl, minst)
	var mGot syncRequest
	me.runtime.answer = func(c call) (int, string) {
		if c.Verb == verbProcess {
			return http.StatusOK, `{"syncEncodings":["utf-8","base64"],"syncModes":["full","delta"],"sourceRevision":1,"sourceDigest":"` + strings.Repeat("b", 64) + `"}`
		}
		if c.Verb == verbSync {
			_ = json.Unmarshal(c.Body, &mGot)
			return http.StatusOK, `{"phase":"Synced","mode":"full","sourceRevision":2}`
		}
		return http.StatusOK, `{}`
	}
	if rec := me.syncNow(); rec.Code != http.StatusOK {
		t.Fatalf("monorepo binary-delta fallback failed: %d: %s", rec.Code, rec.Body.String())
	}
	if mGot.Mode != syncModeFull {
		t.Fatalf("expected fallback to full sync when delta contains unknown binary, got mode=%q", mGot.Mode)
	}

	// Part 3: Revision advancing during ReadClosureDelta returns ErrRevisionChanged (502/retryable).
	mwc.onDelta = func() { mwc.revision = 3 }
	if _, _, err := newServer(me.opts).sync(t.Context(), me.client, sandbox{config: me.ws.ws.Config}, scopeOf("ws1", mp), mp, Target{ResourceName: "shop-dev", Components: map[string]templateinfo.Component{"web": {WorkspacePath: ".", Toolchain: "node"}}}, revisions{}); err == nil || !strings.Contains(err.Error(), ErrRevisionChanged.Error()) {
		t.Fatalf("expected ErrRevisionChanged when revision moved during delta read, got %v", err)
	}
}

func TestWatchPathsIncludedInFilteredReadAndClosureGlobLinear(t *testing.T) {
	cfg := ClosureConfig{
		Path:         "apps/web",
		IncludePaths: []string{"packages/ui/**"},
		WatchPaths:   []string{"packages/config/**", "packages/ui/**"},
	}
	ws := toWorkspaceClosure(cfg)
	if !reflect.DeepEqual(ws.IncludePaths, []string{"packages/ui/**", "packages/config/**"}) {
		t.Fatalf("toWorkspaceClosure IncludePaths = %v, want deduped WatchPaths merged", ws.IncludePaths)
	}
	if !workspace.MatchesClosure("packages/config/tsconfig.json", ws) {
		t.Fatal("expected watchPath file to match toWorkspaceClosure")
	}

	// Linear matcher handles pathological backtracking pattern without hanging.
	pat := strings.Repeat("**/a", 16) + "/**/b"
	target := strings.Repeat("a/", 32) + "c"
	if matchClosureGlob(pat, target) {
		t.Fatal("expected non-matching ReDoS pattern to return false")
	}
	// "." alignment with workspace/sourceworkspace.go.
	if !matchClosureGlob(".", "apps/web/index.ts") {
		t.Fatal("expected '.' pattern to match repo-relative file")
	}

	// startCommandTargetsRepoRoot token matching.
	for cmd, want := range map[string]bool{
		"node -w index.js":                 false,
		"pnpm -w":                          true,
		"pnpm dev -w":                      true,
		"npm --workspace=apps/web run dev": true,
		"turbo dev":                        true,
		"echo apps/web-2":                  false,
		"sh ./apps/web/start.sh":           true,
	} {
		if got := startCommandTargetsRepoRoot(cmd, "apps/web"); got != want {
			t.Errorf("startCommandTargetsRepoRoot(%q, apps/web) = %v, want %v", cmd, got, want)
		}
	}
}

func TestOldDevAgentRejectedAndHTTP413Permanent(t *testing.T) {
	p := project(t)
	p.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{Path: "apps/web"}
	tmpl := template()
	specDev := tmpl.Object["spec"].(map[string]any)["development"].(map[string]any)["components"].(map[string]any)
	delete(specDev, "api")
	specDev["web"].(map[string]any)["workspacePath"] = "."
	inst := instance(map[string]any{}, nil)
	wc := &tree{
		revision: 1,
		files:    map[string]string{"apps/web/package.json": "{}"},
		change:   &SourceChange{SourceRevision: 1},
	}
	e := newEnv(t, Options{SourceTree: wc}, p, tmpl, inst)
	e.runtime.answer = func(c call) (int, string) {
		if c.Verb == verbProcess {
			return http.StatusOK, `{"syncEncodings":["utf-8"]}`
		}
		return http.StatusOK, `{}`
	}
	rec := e.syncNow()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 precondition error for old dev-agent, got %d: %s", rec.Code, rec.Body.String())
	}

	// HTTP 413 is permanent (ErrRefused) and mapped to 413.
	err413 := &syncHTTPError{component: "web", status: http.StatusRequestEntityTooLarge, detail: "too large"}
	if !Permanent(err413) {
		t.Fatal("expected HTTP 413 sync error to be Permanent (ErrRefused)")
	}
	if verr := syncError(err413); verr.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("syncError(413).Status = %d, want 413", verr.Status)
	}
}

func TestMissingSourceWorkspaceFailsFast(t *testing.T) {
	p := project(t)
	p.Spec.SourceWorkspaceRef = "sws-missing"
	tmpl := template()
	inst := instance(map[string]any{}, nil)
	wc := &tree{revision: 1, files: map[string]string{"web/package.json": "{}"}}
	e := newEnv(t, Options{SourceTree: wc}, p, tmpl, inst)
	s := newServer(e.opts)
	_, _, err := s.sync(t.Context(), e.client, sandbox{config: e.ws.ws.Config}, scopeOf("ws1", p), p, Target{ResourceName: "shop-dev", Components: map[string]templateinfo.Component{"web": {WorkspacePath: "web", Toolchain: "node"}}}, revisions{})
	if err == nil || !strings.Contains(err.Error(), "sws-missing") {
		t.Fatalf("expected error referencing missing SourceWorkspace, got %v", err)
	}
}

func TestReadAgentCapabilitiesErrorFailsRequiredSync(t *testing.T) {
	// Case 1: Monorepo project — transient /status 503 must fail sync instead of bypassing capability gate.
	mp := project(t)
	mp.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{Path: "apps/web"}
	tmpl := template()
	specDev := tmpl.Object["spec"].(map[string]any)["development"].(map[string]any)["components"].(map[string]any)
	delete(specDev, "api")
	specDev["web"].(map[string]any)["workspacePath"] = "."
	inst := instance(map[string]any{}, nil)
	wc := &tree{
		revision: 1,
		files:    map[string]string{"apps/web/package.json": "{}"},
		change:   &SourceChange{SourceRevision: 1},
	}
	e := newEnv(t, Options{SourceTree: wc}, mp, tmpl, inst)
	syncCalled := false
	e.runtime.answer = func(c call) (int, string) {
		if c.Verb == verbProcess {
			return http.StatusServiceUnavailable, "starting"
		}
		if c.Verb == verbSync {
			syncCalled = true
		}
		return http.StatusOK, `{}`
	}
	rec := e.syncNow()
	if rec.Code == http.StatusOK || syncCalled {
		t.Fatalf("expected /status 503 to fail monorepo sync before /sync, got code=%d syncCalled=%v body=%s", rec.Code, syncCalled, rec.Body.String())
	}

	// Case 2: Already-synced project clearing StartCommand override — transient /status error must fail sync so reset is not dropped.
	lp := project(t)
	lp.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{Instance: "shop-dev", InstanceUID: "inst-uid-1", SyncedRevision: 1}
	ltmpl := template()
	lspecDev := ltmpl.Object["spec"].(map[string]any)["development"].(map[string]any)["components"].(map[string]any)
	delete(lspecDev, "api")
	linst := instance(map[string]any{}, nil)
	linst.SetUID("inst-uid-1")
	lwc := &tree{
		revision: 2,
		files:    map[string]string{"web/package.json": "{}"},
		change:   &SourceChange{SourceRevision: 2},
	}
	le := newEnv(t, Options{SourceTree: lwc}, lp, ltmpl, linst)
	le.runtime.answer = func(c call) (int, string) {
		if c.Verb == verbProcess {
			return http.StatusBadGateway, "gateway error"
		}
		return http.StatusOK, `{}`
	}
	if lrec := le.syncNow(); lrec.Code == http.StatusOK {
		t.Fatalf("expected /status 502 to fail sync when Status.Development != nil, got %d: %s", lrec.Code, lrec.Body.String())
	}
}

func TestClosurePreservesWhitespaceFilenames(t *testing.T) {
	cfg := ClosureConfig{
		Path:         "apps/web",
		IncludePaths: []string{"packages/ui/**"},
	}
	components := map[string]templateinfo.Component{
		"web": {WorkspacePath: ".", Toolchain: "node"},
	}
	files := []syncFile{
		{Path: "apps/web/package.json", Content: "{}"},
		{Path: "apps/web/public/My Logo.png", Content: "png"},
		{Path: "packages/ui/Brand Icon.svg", Content: "<svg/>"},
		{Path: "apps/api/My Secret.txt", Content: "no"},
		{Path: "../escape.txt", Content: "no"},
		{Path: ".git/config", Content: "no"},
	}
	routed := routeClosureFiles(files, components, cfg)
	var got []string
	for _, f := range routed["web"] {
		got = append(got, f.Path)
	}
	want := []string{
		"apps/web/package.json",
		"apps/web/public/My Logo.png",
		"packages/ui/Brand Icon.svg",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("routeClosureFiles whitespace = %v, want %v", got, want)
	}

	deleted := routeClosureDeletedPaths([]string{"apps/web/public/My Logo.png", "../bad", ".git/HEAD"}, components, cfg)
	if !reflect.DeepEqual(deleted["web"], []string{"apps/web/public/My Logo.png"}) {
		t.Fatalf("routeClosureDeletedPaths whitespace = %v", deleted["web"])
	}

	// Verify readSnapshotOnce via FilteredSourceTree keeps "apps/web/public/My Logo.png".
	ft := &filteredClosureTree{
		closureTree: closureTree{
			tree: tree{
				revision: 1,
				files: map[string]string{
					"apps/web/package.json":       "{}",
					"apps/web/public/My Logo.png": "png-bytes",
					"apps/api/other.go":           "package main",
				},
			},
		},
	}
	s := newServer(Options{SourceTree: ft})
	snap, err := s.readSnapshotOnce(t.Context(), Scope{Cluster: "ws1", Project: "web"}, 1, cfg)
	if err != nil {
		t.Fatalf("readSnapshotOnce failed: %v", err)
	}
	var snapPaths []string
	for _, f := range snap.Files {
		snapPaths = append(snapPaths, f.Path)
	}
	slices.Sort(snapPaths)
	if !reflect.DeepEqual(snapPaths, []string{"apps/web/package.json", "apps/web/public/My Logo.png"}) {
		t.Fatalf("readSnapshotOnce dropped whitespace filename: got %v", snapPaths)
	}
}
