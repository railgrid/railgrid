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

package release

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

func monorepoPkg(repo, pkgName, sha string) unstructured.Unstructured {
	digest := "sha256:" + strings.ReplaceAll(pkgName, "/", "-")
	obj := unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"repositoryRef": repo},
		"status": map[string]any{
			"packageName":     pkgName,
			"imageRepository": "ghcr.io/acme/" + pkgName,
			"versions": []any{
				map[string]any{"digest": digest, "tags": []any{"sha-" + sha}},
			},
		},
	}}
	obj.SetGroupVersionKind(codeGV.WithKind("Package"))
	obj.SetName(pkgName)
	obj.SetLabels(map[string]string{codev1alpha1.LabelRepository: repo})
	return obj
}

func TestPackageDisambiguationForMonorepo(t *testing.T) {
	items := []unstructured.Unstructured{
		monorepoPkg("mono", "mono/web/app", shaNew),
		monorepoPkg("mono", "mono/api/app", shaNew),
	}
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web"},
		Spec: appsv1alpha1.ProjectSpec{
			Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Path: "apps/web"},
		},
	}
	api := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "api"},
		Spec: appsv1alpha1.ProjectSpec{
			Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Path: "apps/api"},
		},
	}
	missing := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "worker"},
		Spec: appsv1alpha1.ProjectSpec{
			Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Path: "apps/worker"},
		},
	}
	comps := []buildComponent{{Name: "app", ImageInput: "appImage"}}
	webImgs := imagesFromPackagesWithPrefix(items, "mono", packagePrefixFor(web), true, comps, shaNew)
	apiImgs := imagesFromPackagesWithPrefix(items, "mono", packagePrefixFor(api), true, comps, shaNew)
	workerImgs := imagesFromPackagesWithPrefix(items, "mono", packagePrefixFor(missing), true, comps, shaNew)

	if webImgs["app"].Image != "ghcr.io/acme/mono/web/app@sha256:mono-web-app" {
		t.Fatalf("unexpected web image: %+v", webImgs)
	}
	if apiImgs["app"].Image != "ghcr.io/acme/mono/api/app@sha256:mono-api-app" {
		t.Fatalf("unexpected api image: %+v", apiImgs)
	}
	if len(workerImgs) != 0 {
		t.Fatalf("worker must NOT match sibling web/api packages: %+v", workerImgs)
	}
}

func TestPackagePrefixPrefersRepositoryNameOverCRRef(t *testing.T) {
	items := []unstructured.Unstructured{
		monorepoPkg("acme-mono-cr", "monorepo/web/app", shaNew),
	}
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web"},
		Spec: appsv1alpha1.ProjectSpec{
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "acme-mono-cr",
				Name:          "acme/monorepo",
				Path:          "apps/web",
			},
		},
	}
	if got := packagePrefixFor(web); got != "monorepo/web" {
		t.Fatalf("packagePrefixFor = %q, want monorepo/web", got)
	}
	comps := []buildComponent{{Name: "app", ImageInput: "appImage"}}
	imgs := imagesFromPackagesWithPrefix(items, "acme-mono-cr", packagePrefixFor(web), true, comps, shaNew)
	if imgs["app"].Image != "ghcr.io/acme/monorepo/web/app@sha256:monorepo-web-app" {
		t.Fatalf("expected package match via Repository.Name, got %+v", imgs)
	}
}

func TestReleaseIDIncludesProjectAndPath(t *testing.T) {
	comps := []BuildComponent{{Name: "app", ImageInput: "appImage", Built: true, Image: "ghcr.io/acme/mono/web/app@sha256:abc", Digest: "sha256:abc"}}
	idWeb := ReleaseIDForProject("mono", "web", "apps/web", shaNew, comps)
	idAdmin := ReleaseIDForProject("mono", "admin", "apps/admin", shaNew, comps)
	idRoot := ReleaseID("mono", shaNew, comps)
	if idWeb == "" || idAdmin == "" || idWeb == idAdmin || idWeb == idRoot {
		t.Fatalf("expected distinct release IDs: web=%q admin=%q root=%q", idWeb, idAdmin, idRoot)
	}
}

func TestEmbedManifestPathForSubpath(t *testing.T) {
	root := &appsv1alpha1.Project{Spec: appsv1alpha1.ProjectSpec{Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Path: "."}}}
	sub := &appsv1alpha1.Project{Spec: appsv1alpha1.ProjectSpec{Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Path: "apps/web"}}}
	if got := embedManifestPath(root); got != "railgrid-embed.json" {
		t.Errorf("root embed path = %q", got)
	}
	if got := embedManifestPath(sub); got != "apps/web/railgrid-embed.json" {
		t.Errorf("sub embed path = %q", got)
	}
}

type fakeReleaseHistory struct {
	head    string
	commits []workspace.CommitSummary
	lastRef string
	err     error
}

func (h *fakeReleaseHistory) HeadCommit(context.Context, workspace.SourceWorkspaceScope) (string, error) {
	return h.head, h.err
}
func (h *fakeReleaseHistory) Log(_ context.Context, _ workspace.SourceWorkspaceScope, opts workspace.LogOptions) ([]workspace.CommitSummary, error) {
	h.lastRef = opts.Ref
	return h.commits, h.err
}
func (h *fakeReleaseHistory) ReadAtCommit(context.Context, workspace.SourceWorkspaceScope, string, string) ([]byte, error) {
	return nil, nil
}
func (h *fakeReleaseHistory) ListTreeAtCommit(context.Context, workspace.SourceWorkspaceScope, string, string) ([]workspace.FileInfo, error) {
	return nil, nil
}
func (h *fakeReleaseHistory) RestoreSubpath(context.Context, workspace.SourceWorkspaceScope, string, string, []string) (workspace.ReplaceTreeResult, error) {
	return workspace.ReplaceTreeResult{}, nil
}

func TestHistoryBackedBuildReleasesAndPromoteWithoutCommitCRs(t *testing.T) {
	swName := appsv1alpha1.SourceWorkspaceName("mono", "main")
	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swName, UID: "sw-uid"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main"},
		Status:     appsv1alpha1.SourceWorkspaceStatus{HeadCommitSHA: shaNew, UpstreamCommitSHA: shaNew},
	}
	proj := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "p-uid"},
		Spec: appsv1alpha1.ProjectSpec{
			Template:           &appsv1alpha1.ProjectTemplateSpec{Name: "simple-webapp"},
			SourceWorkspaceRef: swName,
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono",
				Name:          "Acme/MyMono",
				ConnectionRef: "acme",
				Branch:        "main",
				Path:          "apps/shop",
				IncludePaths:  []string{"packages/ui/**"},
			},
		},
	}
	tmpl := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"production": map[string]any{
				"schema": map[string]any{"type": "object", "properties": map[string]any{"webImage": map[string]any{"type": "string"}}},
			},
			"development": map[string]any{
				"components": map[string]any{"web": map[string]any{"imageInput": "webImage", "workspacePath": "."}},
			},
		},
	}}
	tmpl.SetGroupVersionKind(templateGVK)
	tmpl.SetName("simple-webapp")
	conn := &unstructured.Unstructured{Object: map[string]any{}}
	conn.SetGroupVersionKind(codeGV.WithKind("Connection"))
	conn.SetName("acme")
	conn.SetUID("conn-uid")
	// Lowercase GHCR package name must match mixed-case Repository.Name "Acme/MyMono".
	pkg := monorepoPkg("mono", "mymono/shop/web", shaNew)
	hist := &fakeReleaseHistory{
		head: shaNew,
		commits: []workspace.CommitSummary{
			{SHA: shaNew, ShortSHA: "2222222", Subject: "feat(shop): ship", AuthoredAt: time.Now()},
		},
	}
	e := newEnv(t, Options{History: hist}, sw, proj, tmpl, conn, &pkg)

	// Zero RepositoryCommit CRs exist — CheckBuildWithHistory, releases, and promote must all work.
	check, err := CheckBuildWithHistory(t.Context(), e.client, "ws1", hist, proj)
	if err != nil {
		t.Fatalf("CheckBuildWithHistory: %v", err)
	}
	if check.Status != "built" || check.CommitSHA != shaNew {
		t.Fatalf("unexpected build check: %+v", check)
	}
	rels, err := projectReleasesWithHistory(t.Context(), e.client, "ws1", hist, proj)
	if err != nil {
		t.Fatalf("projectReleasesWithHistory: %v", err)
	}
	if len(rels.Items) != 1 || rels.Items[0].CommitSHA != shaNew || !rels.Items[0].Deployable {
		t.Fatalf("unexpected releases: %+v", rels.Items)
	}
	code, env := e.do("POST", "promote", map[string]any{})
	if code != 200 || env.Error != nil {
		t.Fatalf("promote failed: %d %+v", code, env.Error)
	}
	var promoted PromoteResponse
	if err := json.Unmarshal(env.Result, &promoted); err != nil {
		t.Fatalf("decode promote response: %v", err)
	}
	if promoted.CommitSHA != shaNew {
		t.Fatalf("expected promoted commit %s, got %+v", shaNew, promoted)
	}
	if hist.lastRef != shaNew {
		t.Fatalf("expected History.Log called with UpstreamCommitSHA %s, got %q", shaNew, hist.lastRef)
	}

	// PR mode must query PublishedCommitSHA, not local HeadCommitSHA.
	prSW := sw.DeepCopy()
	prSW.Spec.PublishMode = appsv1alpha1.SourcePublishModePullRequest
	prSW.Status.HeadCommitSHA = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	prSW.Status.UpstreamCommitSHA = shaOld
	prSW.Status.PublishedCommitSHA = shaNew
	ePR := newEnv(t, Options{History: hist}, prSW, proj, tmpl, conn, &pkg)
	hist.lastRef = ""
	if _, err := CheckBuildWithHistory(t.Context(), ePR.client, "ws1", hist, proj); err != nil {
		t.Fatalf("CheckBuildWithHistory (PR mode): %v", err)
	}
	if hist.lastRef != shaNew {
		t.Fatalf("PR mode must query PublishedCommitSHA %s, got %q", shaNew, hist.lastRef)
	}

	// Quiet monorepo app with 0 commits in shallow --depth=50 window MUST fall back to RepositoryCommit CRs.
	emptyHist := &fakeReleaseHistory{head: shaNew, commits: nil}
	cr := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": "mono", "branch": "main"},
		"status": map[string]any{"phase": "Succeeded", "commitSHA": shaOld, "branch": "main"},
	}}
	cr.SetGroupVersionKind(codeGV.WithKind("RepositoryCommit"))
	cr.SetName("legacy-cr")
	cr.SetLabels(map[string]string{codev1alpha1.LabelRepository: "mono"})
	e2 := newEnv(t, Options{History: emptyHist}, sw, proj, tmpl, conn, &pkg, cr)
	emptyCheck, err := CheckBuildWithHistory(t.Context(), e2.client, "ws1", emptyHist, proj)
	if err != nil {
		t.Fatal(err)
	}
	if emptyCheck.CommitSHA != shaOld {
		t.Fatalf("expected fallback to RepositoryCommit SHA %s on empty shallow history, got %+v", shaOld, emptyCheck)
	}
	emptyRels, err := projectReleasesWithHistory(t.Context(), e2.client, "ws1", emptyHist, proj)
	if err != nil {
		t.Fatal(err)
	}
	if len(emptyRels.Items) != 1 || emptyRels.Items[0].CommitSHA != shaOld {
		t.Fatalf("expected fallback release %s on empty shallow history, got %+v", shaOld, emptyRels.Items)
	}
}

func TestProjectClosureWorkflowAndSourceWorkspaceDirtyCheck(t *testing.T) {
	swName := appsv1alpha1.SourceWorkspaceName("mono", "main")
	sub := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "w-uid"},
		Spec: appsv1alpha1.ProjectSpec{
			SourceWorkspaceRef: swName,
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono",
				Path:          "apps/web",
				IncludePaths:  []string{"packages/ui/**"},
			},
		},
	}
	if got := projectClosureOf(sub).WorkflowFile; got != ".github/workflows/build-web.yaml" {
		t.Fatalf("default subpath workflowFile = %q, want .github/workflows/build-web.yaml", got)
	}
	bare := sub.DeepCopy()
	bare.Spec.Repository.WorkflowFile = "custom.yml"
	if got := projectClosureOf(bare).WorkflowFile; got != ".github/workflows/custom.yml" {
		t.Fatalf("bare workflowFile = %q, want .github/workflows/custom.yml", got)
	}

	// Sibling edit to shared includePaths recorded on SourceWorkspace.Status.UncommittedPaths must block promote.
	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swName, UID: "sw-uid"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main"},
		Status:     appsv1alpha1.SourceWorkspaceStatus{UncommittedPaths: []string{"packages/ui/Button.tsx"}},
	}
	tmpl := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"production":  map[string]any{"schema": map[string]any{"type": "object"}},
			"development": map[string]any{"components": map[string]any{"web": map[string]any{"imageInput": "webImage", "workspacePath": "."}}},
		},
	}}
	tmpl.SetGroupVersionKind(templateGVK)
	tmpl.SetName("simple-webapp")
	sub.Name = "shop"
	sub.Spec.Template = &appsv1alpha1.ProjectTemplateSpec{Name: "simple-webapp"}
	e := newEnv(t, Options{}, sw, sub, tmpl)
	code, env := e.do("POST", "promote", map[string]any{})
	if code != 400 || env.Error == nil || !strings.Contains(env.Error.Message, "uncommitted file") {
		t.Fatalf("expected promote blocked on SourceWorkspace uncommitted shared path, got %d %+v", code, env.Error)
	}

	// Mutated spec.sourceWorkspaceRef pointing at another repository's SourceWorkspace must be rejected.
	hijacked := sub.DeepCopy()
	hijacked.Spec.SourceWorkspaceRef = appsv1alpha1.SourceWorkspaceName("other-repo", "main")
	otherSW := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: hijacked.Spec.SourceWorkspaceRef, UID: "other-sw-uid"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "other-repo", Branch: "main"},
		Status:     appsv1alpha1.SourceWorkspaceStatus{UncommittedPaths: []string{"packages/ui/Button.tsx"}},
	}
	eHijack := newEnv(t, Options{}, otherSW, hijacked, tmpl)
	if _, _, ok := sourceWorkspaceScope(t.Context(), eHijack.client, "ws1", hijacked); ok {
		t.Fatalf("sourceWorkspaceScope must reject mismatched SourceWorkspaceRef pointing to another repository")
	}
}

func TestPackageForComponentCaseFolded(t *testing.T) {
	items := []unstructured.Unstructured{
		monorepoPkg("mono", "mymono/web/app", shaNew),
	}
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "Web"},
		Spec: appsv1alpha1.ProjectSpec{
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono",
				Name:          "Acme/MyMono",
				Path:          "apps/web",
			},
		},
	}
	imgs := imagesFromPackagesWithPrefix(items, "mono", packagePrefixFor(p), true, []buildComponent{{Name: "App", ImageInput: "appImage"}}, shaNew)
	if imgs["App"].Image == "" {
		t.Fatalf("expected case-folded package match, got %+v", imgs)
	}
}
