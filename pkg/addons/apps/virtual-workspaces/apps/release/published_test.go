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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

func publishedAddonProject(image, connRef string) *appsv1alpha1.Project {
	return &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Shop",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template:      "addon-database",
				Image:         image,
				ConnectionRef: connRef,
			},
		},
	}
}

// A published-image add-on project promotes directly from its configured GHCR
// digest or tag with no spec.template, no spec.repository, no commits, and no
// packages: workspace admin check still gates AddonRequest creation, and zero
// dev bindings or code Repositories are created.
func TestPromotePublishedAddon(t *testing.T) {
	digestA := "sha256:" + strings.Repeat("a", 64)
	p := publishedAddonProject("ghcr.io/acme/shop/addon@"+digestA, "")

	// Non-admin is refused before anything is written.
	nonAdminHub := newHub(false)
	eDenied := newEnv(t, nonAdminHub.options(), p.DeepCopy(), addonTemplate())
	var view PromotionResponse
	eDenied.result("promotion", nil, &view)
	if !view.Promotable || view.Template != "addon-database" || view.Addon == nil || view.Addon.MayPromote {
		t.Fatalf("non-admin promotion view = %+v (addon=%+v)", view, view.Addon)
	}
	status, envelope := eDenied.do(http.MethodPost, "promote", PromoteRequest{})
	if status != http.StatusForbidden || !strings.Contains(envelope.Error.Message, "only an admin") {
		t.Fatalf("non-admin promote answered %d %+v", status, envelope.Error)
	}
	if len(nonAdminHub.requests(t)) != 0 {
		t.Fatalf("non-admin created %d AddonRequests", len(nonAdminHub.requests(t)))
	}

	// Workspace admin promotes directly without any Repository, Package, or Connection.
	adminHub := newHub(true)
	e := newEnv(t, adminHub.options(), p.DeepCopy(), addonTemplate())

	var releases ReleasesResponse
	e.result("releases", nil, &releases)
	if len(releases.Items) != 0 {
		t.Errorf("published project releases = %+v, want empty", releases.Items)
	}

	e.result("promotion", nil, &view)
	if !view.Promotable || view.Build.Status != "built" || len(view.Build.Components) != 1 || view.Addon == nil || !view.Addon.MayPromote {
		t.Fatalf("admin promotion view = %+v", view)
	}

	// Selecting a commitSHA on a published-image project is refused.
	sha := shaNew
	rid := "sha256:anything"
	status, envelope = e.do(http.MethodPost, "promote", PromoteRequest{CommitSHA: &sha, ReleaseID: &rid})
	if status != http.StatusBadRequest || !strings.Contains(envelope.Error.Message, "published-image projects") {
		t.Fatalf("commitSHA promote answered %d %+v", status, envelope.Error)
	}

	var got PromoteResponse
	e.result("promote", PromoteRequest{
		Values: map[string]any{
			"database":    map[string]any{"size": "medium"},
			"secretFiles": map[string]any{"kubeconfig": "forged"},
		},
	}, &got)
	if got.Instance != "shop-prod" || got.Addon == nil || got.Addon.Request != "shop-prod" || got.CommitSHA != "" || got.ReleaseID != "" {
		t.Fatalf("promoted = %+v (addon=%+v)", got, got.Addon)
	}
	if e.mints.Load() != 0 {
		t.Errorf("minted %d pull credentials for public published image, want 0", e.mints.Load())
	}

	reqs := adminHub.requests(t)
	if len(reqs) != 1 || reqs[0].Name != "shop-prod" || reqs[0].Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation] != "alice" || addonrequests.Stage(&reqs[0]) != addonrequests.StageProduction {
		t.Fatalf("AddonRequests = %+v", reqs)
	}

	stored := e.stored()
	if stored.Status.ProductionAddon == nil || stored.Status.ProductionAddon.PromotedImages["image"] != "ghcr.io/acme/shop/addon@"+digestA {
		t.Fatalf("status.productionAddon.PromotedImages = %+v, want digestA", stored.Status.ProductionAddon)
	}
	origReq, origUID := stored.Status.ProductionAddon.Request, stored.Status.ProductionAddon.RequestUID
	if stored.Spec.Template != nil || stored.Spec.Repository != nil {
		t.Fatalf("published promote populated template/repository: template=%+v repo=%+v", stored.Spec.Template, stored.Spec.Repository)
	}
	if len(stored.Spec.Environments) != 1 || stored.Spec.Environments[0].Name != productionEnvironment {
		t.Fatalf("environments = %+v, want only production", stored.Spec.Environments)
	}
	binding := productionBinding(stored)
	if binding == nil || binding.Template != "addon-database" || binding.ImagePullSecretRef != nil {
		t.Fatalf("production binding = %+v", binding)
	}
	vals := bindingValues(binding)
	if vals["image"] != "ghcr.io/acme/shop/addon@"+digestA || vals["railgridMode"] != "production" {
		t.Errorf("production values = %v", vals)
	}
	if _, found, _ := unstructured.NestedFieldNoCopy(vals, "secretFiles", "kubeconfig"); found {
		t.Errorf("caller-supplied kubeconfig was not stripped: %v", vals["secretFiles"])
	}

	// Updating spec.published.image to a tag and re-promoting rolls the image
	// while keeping immutable database.size locked.
	stored.Spec.Published.Image = "ghcr.io/acme/shop/addon:v1.2.3"
	if err := e.client.Update(t.Context(), stored); err != nil {
		t.Fatal(err)
	}
	e.result("promote", PromoteRequest{}, &got)
	stored = e.stored()
	if stored.Status.ProductionAddon == nil || stored.Status.ProductionAddon.Request != origReq || stored.Status.ProductionAddon.RequestUID != origUID || stored.Status.ProductionAddon.PromotedImages["image"] != "ghcr.io/acme/shop/addon:v1.2.3" {
		t.Fatalf("status.productionAddon after re-promote = %+v", stored.Status.ProductionAddon)
	}
	vals = bindingValues(productionBinding(stored))
	if vals["image"] != "ghcr.io/acme/shop/addon:v1.2.3" {
		t.Errorf("re-promoted image = %v, want tag v1.2.3", vals["image"])
	}
	if size, _, _ := unstructured.NestedString(vals, "database", "size"); size != "medium" {
		t.Errorf("database.size after re-promote = %q, want medium", size)
	}
	status, envelope = e.do(http.MethodPost, "promote", PromoteRequest{Values: map[string]any{"database": map[string]any{"size": "large"}}})
	if status != http.StatusBadRequest || !strings.Contains(envelope.Error.Message, `"database.size" is locked`) {
		t.Errorf("resizing database answered %d %+v", status, envelope.Error)
	}
}

// A published-image project referencing private GHCR images can mint a pull
// credential via spec.published.connectionRef without creating any Repository.
// Admin promotion also approves spec.published.addonRequest even if status
// previously held an ApprovalRequired state or an older request name.
func TestPromotePublishedPrivateImageWithConnectionRef(t *testing.T) {
	h := newHub(true)
	p := publishedAddonProject("ghcr.io/acme/private/addon:v1.0.0", "acme")
	p.Spec.Published.AddonRequest = "custom-shop-prod"
	p.Status.ProductionAddon = &appsv1alpha1.ProjectProductionAddonStatus{
		Request: "older-shop-prod",
		Conditions: []metav1.Condition{{
			Type:   appsv1alpha1.ProductionAddonRequested,
			Status: metav1.ConditionFalse,
			Reason: "ApprovalRequired",
		}},
	}
	e := newEnv(t, h.options(), p, addonTemplate(), connection())

	var got PromoteResponse
	e.result("promote", PromoteRequest{}, &got)
	if e.mints.Load() != 1 {
		t.Fatalf("minted %d pull credentials, want 1", e.mints.Load())
	}
	if got.Addon == nil || got.Addon.Request != "custom-shop-prod" {
		t.Fatalf("expected promote to use spec.published.addonRequest custom-shop-prod, got %+v", got.Addon)
	}
	reqs := h.requests(t)
	if len(reqs) != 1 || reqs[0].Name != "custom-shop-prod" {
		t.Fatalf("AddonRequests = %+v, want [custom-shop-prod]", reqs)
	}
	binding := productionBinding(e.stored())
	if binding == nil || binding.ImagePullSecretRef == nil || binding.ImagePullSecretRef.Name != "shop-prod-pull-credential" {
		t.Fatalf("production binding = %+v", binding)
	}
}

// Multi-component published-image projects resolve every component from
// spec.published.images without needing a repository or dev sandbox.
func TestPromotePublishedMultiComponent(t *testing.T) {
	digestB := "sha256:" + strings.Repeat("b", 64)
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Shop",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template: "application",
				Images: map[string]string{
					"webImage": "ghcr.io/acme/shop/web:v1.0.0",
					"apiImage": "ghcr.io/acme/shop/api@" + digestB,
				},
			},
		},
	}
	e := newEnv(t, Options{}, p, template())
	var got PromoteResponse
	e.result("promote", PromoteRequest{Values: map[string]any{"replicas": 2}}, &got)
	if got.Instance != "shop-prod" || got.Addon != nil || len(got.Components) != 2 {
		t.Fatalf("promoted = %+v", got)
	}
	vals := bindingValues(productionBinding(e.stored()))
	if vals["webImage"] != "ghcr.io/acme/shop/web:v1.0.0" || vals["apiImage"] != "ghcr.io/acme/shop/api@"+digestB {
		t.Errorf("production values = %v", vals)
	}
}

func TestPromotePublishedValidationErrors(t *testing.T) {
	for name, p := range map[string]*appsv1alpha1.Project{
		"invalid image ref": publishedAddonProject("ghcr.io/acme/no-tag", ""),
		"missing component image": {
			ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1"},
			Spec: appsv1alpha1.ProjectSpec{
				DisplayName: "Shop",
				Published: &appsv1alpha1.ProjectPublishedSpec{
					Template: "application",
					Images:   map[string]string{"webImage": "ghcr.io/acme/shop/web:v1"},
				},
			},
		},
		"combined with spec.template": {
			ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1"},
			Spec: appsv1alpha1.ProjectSpec{
				DisplayName: "Shop",
				Template:    &appsv1alpha1.ProjectTemplateSpec{Name: "addon-database"},
				Published:   &appsv1alpha1.ProjectPublishedSpec{Template: "addon-database", Image: "ghcr.io/acme/shop/addon:v1"},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(true)
			e := newEnv(t, h.options(), p, addonTemplate(), template())
			status, _ := e.do(http.MethodPost, "promote", PromoteRequest{})
			if status != http.StatusBadRequest {
				t.Errorf("%s answered %d, want 400", name, status)
			}
		})
	}
}

// Monorepo subPath selects its own subdirectory package (never stealing a
// sibling subPath's package), reads railgrid-embed.json from under subPath,
// and rejects traversal subPaths.
func TestSubPathMonorepoPackageSelectionAndManifest(t *testing.T) {
	monoPkg := func(name, packageName, imageRepo, sha, digest string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{"repositoryRef": "shop"},
			"status": map[string]any{
				"packageName":     packageName,
				"imageRepository": imageRepo,
				"versions":        []any{map[string]any{"digest": digest, "tags": []any{"sha-" + sha}}},
			},
		}}
		obj.SetGroupVersionKind(codeGV.WithKind("Package"))
		obj.SetName(name)
		obj.SetLabels(map[string]string{codev1alpha1.LabelRepository: "shop"})
		return obj
	}

	billingPkg := monoPkg("mono-billing", "shop/addons/billing/addon", "ghcr.io/acme/shop/addons/billing/addon", shaNew, "sha256:bill1")
	crmPkg := monoPkg("mono-crm", "shop/addons/crm/addon", "ghcr.io/acme/shop/addons/crm/addon", shaNew, "sha256:crm1")

	repo := &unstructured.Unstructured{}
	repo.SetGroupVersionKind(codeGV.WithKind("Repository"))
	repo.SetName("shop")
	repo.SetUID("repo-uid-1")

	billingProj := addonProject()
	billingProj.Spec.Repository.SubPath = "addons/billing"

	var checkedOutPaths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/connections/acme/mint-registry-token"):
			_, _ = w.Write([]byte(`{"result":{"registry":"ghcr.io","username":"x","token":"t","scoped":true}}`))
		case strings.HasSuffix(r.URL.Path, "/repositories/shop/checkout"):
			var body struct {
				Input struct {
					Paths []string `json:"paths"`
				} `json:"input"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			checkedOutPaths = body.Input.Paths
			_, _ = w.Write([]byte(`{"result":{"files":[{"path":"addons/billing/railgrid-embed.json","encoding":"utf-8","content":"{\"version\":1,\"widgets\":[{\"id\":\"bill\",\"title\":\"Billing\",\"route\":\"/bill\"}]}"}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		templateGVK, instanceGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Project"),
		codeGV.WithKind("Repository"), codeGV.WithKind("RepositoryCommit"), codeGV.WithKind("Package"), codeGV.WithKind("Connection"), codeGV.WithKind("RepositoryBuildStatus"),
	} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)

	h := newHub(true)
	c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).WithObjects(
		billingProj, addonTemplate(), connection(), repo,
		commit("c-new", shaNew, "Succeeded", time.Now()),
		crmPkg, billingPkg,
	).WithStatusSubresource(&appsv1alpha1.Project{}).Build()

	e := &env{
		t:      t,
		client: c,
		table:  Table(h.options()),
		ws:     fakeWorkspaces{ws: verbs.Workspace{Client: c, Config: &rest.Config{Host: server.URL}}},
	}

	var got PromoteResponse
	e.result("promote", PromoteRequest{}, &got)
	if len(got.Components) != 1 || got.Components[0].Image != "ghcr.io/acme/shop/addons/billing/addon@sha256:bill1" {
		t.Fatalf("selected wrong monorepo package: %+v", got.Components)
	}
	if len(checkedOutPaths) != 1 || checkedOutPaths[0] != "addons/billing/railgrid-embed.json" {
		t.Errorf("checkedOutPaths = %v, want [addons/billing/railgrid-embed.json]", checkedOutPaths)
	}
	stored := e.stored()
	if stored.Spec.Embed == nil || len(stored.Spec.Embed.Widgets) != 1 || stored.Spec.Embed.Widgets[0].ID != "bill" {
		t.Errorf("embed = %+v, want widget bill from subPath", stored.Spec.Embed)
	}

	// An unbuilt sibling subPath must NOT steal billing, crm, or root packages.
	rootMonorepoPkg := monoPkg("mono-root", "shop/addon", "ghcr.io/acme/shop/addon", shaNew, "sha256:root0")
	unbuilt := addonProject()
	unbuilt.Spec.Repository.SubPath = "addons/unbuilt"
	eUnbuilt := newEnv(t, h.options(), unbuilt, addonTemplate(), connection(), commit("c-new", shaNew, "Succeeded", time.Now()), rootMonorepoPkg, crmPkg, billingPkg)
	check, err := CheckBuild(context.Background(), eUnbuilt.client, unbuilt)
	if err != nil {
		t.Fatal(err)
	}
	if check.Status != "none" || len(check.Missing) != 1 || check.Missing[0] != "addon" {
		t.Errorf("unbuilt sibling subPath check = %+v, want none/missing addon", check)
	}

	// Deeper path sharing the same suffix ("shop/experimental/addons/billing/addon")
	// must NOT match subPath "addons/billing".
	deeperPkg := monoPkg("mono-exp-billing", "shop/experimental/addons/billing/addon", "ghcr.io/acme/shop/experimental/addons/billing/addon", shaNew, "sha256:exp1")
	deepOnlyProj := addonProject()
	deepOnlyProj.Spec.Repository.SubPath = "addons/billing"
	eDeepOnly := newEnv(t, h.options(), deepOnlyProj, addonTemplate(), connection(), commit("c-new", shaNew, "Succeeded", time.Now()), deeperPkg)
	check, err = CheckBuild(context.Background(), eDeepOnly.client, deepOnlyProj)
	if err != nil {
		t.Fatal(err)
	}
	if check.Status != "none" || len(check.Missing) != 1 || check.Missing[0] != "addon" {
		t.Errorf("deeper suffix collision matched: %+v, want none/missing addon", check)
	}
	// Even when the deeper package appears earlier in the list, the exact depth
	// package wins for subPath "addons/billing".
	eBothDepths := newEnv(t, h.options(), deepOnlyProj.DeepCopy(), addonTemplate(), connection(), commit("c-new", shaNew, "Succeeded", time.Now()), deeperPkg.DeepCopy(), billingPkg.DeepCopy())
	check, err = CheckBuild(context.Background(), eBothDepths.client, deepOnlyProj)
	if err != nil {
		t.Fatal(err)
	}
	if check.Status != "built" || len(check.Components) != 1 || check.Components[0].Image != "ghcr.io/acme/shop/addons/billing/addon@sha256:bill1" {
		t.Errorf("exact depth package did not win over deeper suffix: %+v", check)
	}

	// Root project (subPath == "") must prefer root-level "shop/addon" over a
	// subdirectory package "shop/addons/billing/addon", even when the
	// subdirectory package comes earlier in slice order.
	rootPkg := monoPkg("mono-root-z", "shop/addon", "ghcr.io/acme/shop/addon", shaNew, "sha256:root1")
	subPkgFirst := monoPkg("mono-a-billing", "shop/addons/billing/addon", "ghcr.io/acme/shop/addons/billing/addon", shaNew, "sha256:bill1")
	rootProj := addonProject()
	eRoot := newEnv(t, h.options(), rootProj, addonTemplate(), connection(), commit("c-new", shaNew, "Succeeded", time.Now()), subPkgFirst, rootPkg)
	check, err = CheckBuild(context.Background(), eRoot.client, rootProj)
	if err != nil {
		t.Fatal(err)
	}
	if check.Status != "built" || len(check.Components) != 1 || check.Components[0].Image != "ghcr.io/acme/shop/addon@sha256:root1" {
		t.Errorf("root project stole subdirectory package: %+v", check)
	}

	// Traversal subPath is rejected with 400.
	bad := addonProject()
	bad.Spec.Repository.SubPath = "../escape"
	eBad := newEnv(t, h.options(), bad, addonTemplate(), connection())
	status, _ := eBad.do(http.MethodGet, "promotion", nil)
	if status != http.StatusBadRequest {
		t.Errorf("traversal subPath promotion answered %d, want 400", status)
	}
	if bindings.IsPublished(bad) {
		t.Error("repo project unexpectedly marked published")
	}
}
