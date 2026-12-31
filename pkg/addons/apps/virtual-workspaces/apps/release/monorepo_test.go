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
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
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
