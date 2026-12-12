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
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/controller-runtime/pkg/client"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
)

// addonPreviewTemplate is an add-on Template as the catalog has it: one
// component serving on a port, known as an add-on by its serving-certificate
// input; a database flavour has a database input and declares a relational
// database beside its objects in the workspace.
func addonPreviewTemplate(name string, database bool) *unstructured.Unstructured {
	obj := previewTemplate(name, nil)
	properties := map[string]any{
		templateinfo.AddonServingInput: map[string]any{"type": "string"},
		bindings.SecretFilesField:      map[string]any{"type": "object", "properties": map[string]any{"kubeconfig": map[string]any{"type": "string"}}},
	}
	if database {
		properties[templateinfo.DatabaseInput] = map[string]any{"type": "object", "properties": map[string]any{
			"size": map[string]any{"type": "string", "enum": []any{"small", "medium", "large"}},
		}}
	}
	_ = unstructured.SetNestedMap(obj.Object, properties, "spec", "schema", "properties")
	persistence := []any{map[string]any{"name": "WorkspaceObjects"}}
	if database {
		persistence = append(persistence, map[string]any{"name": "RelationalDatabase"})
	}
	_ = unstructured.SetNestedMap(obj.Object, map[string]any{
		"persistence":   persistence,
		"compute":       []any{map[string]any{"name": "AddonServer"}},
		"userInterface": []any{map[string]any{"name": "ConsolePages"}},
	}, "spec", "provides")
	return obj
}

// Creating a project from any add-on Template asks for its development
// add-on and hands the sandbox its kubeconfig; the Template is recognised by
// its schema, not its name. A project of another Template asks for none.
func TestCreateProjectOfAnAddonTemplateAsksForItsDevelopmentAddon(t *testing.T) {
	f := newFixture(t, addonPreviewTemplate("addon-database", true), addonPreviewTemplate("in-house-addon", false), previewTemplate("web", nil))
	var asked []string
	f.server.opts.DevelopmentAddon = func(_ context.Context, cluster string, caller user.Info, p *appsv1alpha1.Project) (*extensionsv1alpha1.AddonRequest, error) {
		asked = append(asked, p.Name)
		ar := &extensionsv1alpha1.AddonRequest{}
		ar.Name = addonrequests.DevelopmentName(p.Name)
		ar.Status.Addon = "addon-" + p.Name
		return ar, nil
	}

	for _, template := range []string{"addon-database", "in-house-addon"} {
		p := createProject(t, f, map[string]any{"displayName": "Notes " + template, "templateName": template, "repositoryMode": "none"})
		if got := bindings.DevelopmentSecretFile(p, addonrequests.KubeconfigSlot); got != extensionsv1alpha1.ServerKubeconfigSecretName("addon-"+p.Name) {
			t.Errorf("%s: the sandbox's kubeconfig is %q", template, got)
		}
	}
	createProject(t, f, map[string]any{"displayName": "Shop", "templateName": "web", "repositoryMode": "none"})
	if len(asked) != 2 || asked[0] == "shop" || asked[1] == "shop" {
		t.Fatalf("development add-ons asked for %v, want the two add-on projects only", asked)
	}

	var listed struct {
		Templates []developmentTemplateView `json:"templates"`
	}
	result(t, f.call(http.MethodGet, "studios", "studio", "development-templates", "", "", nil), &listed)
	// The catalog shows what each Template declares it provides, and
	// nothing for one that declares nothing.
	got := map[string]string{}
	for _, tmpl := range listed.Templates {
		raw, _ := json.Marshal(tmpl.Provides)
		got[tmpl.Name] = string(raw)
	}
	want := map[string]string{
		"addon-database": `{"persistence":["WorkspaceObjects","RelationalDatabase"],"compute":["AddonServer"],"userInterface":["ConsolePages"]}`,
		"in-house-addon": `{"persistence":["WorkspaceObjects"],"compute":["AddonServer"],"userInterface":["ConsolePages"]}`,
		"web":            `null`,
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s listed as providing %s, want %s", name, got[name], w)
		}
	}
}

func TestProjectViewIncludesDevelopmentAddonForAddonTemplatesOnly(t *testing.T) {
	f := newFixture(t, addonPreviewTemplate("addon-backend", true), previewTemplate("web", nil))
	f.server.opts.DevelopmentAddon = func(_ context.Context, _ string, _ user.Info, p *appsv1alpha1.Project) (*extensionsv1alpha1.AddonRequest, error) {
		return &extensionsv1alpha1.AddonRequest{
			Status: extensionsv1alpha1.AddonRequestStatus{Addon: "addon-" + p.Name},
		}, nil
	}

	addonProj := createProject(t, f, map[string]any{"displayName": "Renewal Radar", "templateName": "addon-backend", "repositoryMode": "none"})
	webProj := createProject(t, f, map[string]any{"displayName": "Shop", "templateName": "web", "repositoryMode": "none"})

	// Create the development AddonRequest in the workspace as the hub leaves it.
	arObj, err := addonrequests.New(addonrequests.DevelopmentName(addonProj.Name), "Renewal Radar (dev)", "railgrid:admin@example.com", addonrequests.StageDevelopment, true, addonProj)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.Create(t.Context(), arObj); err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(arObj.Object, "addon-rr-123", "status", "addon")
	_ = unstructured.SetNestedField(arObj.Object, extensionsv1alpha1.AddonRequestPhaseReady, "status", "phase")
	_ = unstructured.SetNestedField(arObj.Object, "Bound", "status", "binding")
	_ = unstructured.SetNestedField(arObj.Object, "Bound in this workspace.", "status", "message")
	_ = unstructured.SetNestedField(arObj.Object, "addon-rr-123-server-kubeconfig", "status", "kubeconfigSecret")
	if err := f.client.Update(t.Context(), arObj); err != nil {
		t.Fatal(err)
	}

	var addonView projectView
	result(t, f.call(http.MethodGet, "projects", addonProj.Name, "view", "", "", nil), &addonView)
	if addonView.DevelopmentAddon == nil {
		t.Fatalf("expected developmentAddon on add-on project view")
	}
	if addonView.DevelopmentAddon.Request != "renewal-radar-dev" ||
		addonView.DevelopmentAddon.DisplayName != "Renewal Radar (dev)" ||
		addonView.DevelopmentAddon.Addon != "addon-rr-123" ||
		addonView.DevelopmentAddon.Phase != extensionsv1alpha1.AddonRequestPhaseReady ||
		addonView.DevelopmentAddon.Binding != "Bound" ||
		addonView.DevelopmentAddon.KubeconfigSecret != "addon-renewal-radar-server-kubeconfig" {
		t.Fatalf("unexpected developmentAddon: %+v", addonView.DevelopmentAddon)
	}

	var webView projectView
	result(t, f.call(http.MethodGet, "projects", webProj.Name, "view", "", "", nil), &webView)
	if webView.DevelopmentAddon != nil {
		t.Fatalf("expected nil developmentAddon on web project view, got %+v", webView.DevelopmentAddon)
	}
}

func TestDevelopmentAddonViewEdgeCases(t *testing.T) {
	f := newFixture(t, addonPreviewTemplate("addon-backend", true))
	f.server.opts.DevelopmentAddon = func(_ context.Context, _ string, _ user.Info, p *appsv1alpha1.Project) (*extensionsv1alpha1.AddonRequest, error) {
		return nil, addonrequests.ErrRefused
	}

	proj := createProject(t, f, map[string]any{"displayName": "Edge Radar", "templateName": "addon-backend", "repositoryMode": "none"})
	if proj.Annotations == nil {
		proj.Annotations = map[string]string{}
	}
	proj.Annotations[addonrequests.DevelopmentAnnotation] = "the author has no account on the platform"
	if err := f.client.Update(t.Context(), proj); err != nil {
		t.Fatal(err)
	}

	// 1. Missing AddonRequest falls back to annotation Problem and default DisplayName.
	var missingView projectView
	result(t, f.call(http.MethodGet, "projects", proj.Name, "view", "", "", nil), &missingView)
	if missingView.DevelopmentAddon == nil || missingView.DevelopmentAddon.DisplayName != "Edge Radar (dev)" ||
		missingView.DevelopmentAddon.Problem != "the author has no account on the platform" ||
		missingView.DevelopmentAddon.Addon != "" {
		t.Fatalf("missing AddonRequest view = %+v", missingView.DevelopmentAddon)
	}

	// 2. AddonRequest labeled for a different project is ignored.
	otherProj := &appsv1alpha1.Project{}
	otherProj.Name = "other-project"
	arObj, err := addonrequests.New(addonrequests.DevelopmentName(proj.Name), "Wrong (dev)", "railgrid:admin@example.com", addonrequests.StageDevelopment, true, otherProj)
	if err != nil {
		t.Fatal(err)
	}
	arObj.SetFinalizers([]string{extensionsv1alpha1.AddonRequestFinalizer})
	if err := f.client.Create(t.Context(), arObj); err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(arObj.Object, "addon-wrong", "status", "addon")
	if err := f.client.Update(t.Context(), arObj); err != nil {
		t.Fatal(err)
	}
	var mismatchedView projectView
	result(t, f.call(http.MethodGet, "projects", proj.Name, "view", "", "", nil), &mismatchedView)
	if mismatchedView.DevelopmentAddon == nil || mismatchedView.DevelopmentAddon.Addon != "" || mismatchedView.DevelopmentAddon.DisplayName != "Edge Radar (dev)" {
		t.Fatalf("mismatched label should be ignored, got %+v", mismatchedView.DevelopmentAddon)
	}

	// 3. Matching AddonRequest with DeletionTimestamp surfaces Phase "Deleting" and keeps Problem while unbound.
	_ = unstructured.SetNestedField(arObj.Object, proj.Name, "metadata", "labels", bindings.ProjectLabel)
	_ = unstructured.SetNestedField(arObj.Object, "Edge Radar (dev)", "spec", "displayName")
	_ = unstructured.SetNestedField(arObj.Object, "addon-edge-123", "status", "addon")
	_ = unstructured.SetNestedField(arObj.Object, extensionsv1alpha1.AddonRequestPhaseReady, "status", "phase")
	_ = unstructured.SetNestedField(arObj.Object, "WaitingForPublication", "status", "binding")
	if err := f.client.Update(t.Context(), arObj); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Delete(t.Context(), arObj); err != nil {
		t.Fatal(err)
	}
	var deletingView projectView
	result(t, f.call(http.MethodGet, "projects", proj.Name, "view", "", "", nil), &deletingView)
	if deletingView.DevelopmentAddon == nil || deletingView.DevelopmentAddon.Phase != "Deleting" ||
		deletingView.DevelopmentAddon.Problem != "the author has no account on the platform" {
		t.Fatalf("deleting AddonRequest view = %+v", deletingView.DevelopmentAddon)
	}

	// 4. Ready + Bound clears a stale development-addon-problem annotation on the Project.
	boundProj := createProject(t, f, map[string]any{"displayName": "Bound Radar", "templateName": "addon-backend", "repositoryMode": "none"})
	if boundProj.Annotations == nil {
		boundProj.Annotations = map[string]string{}
	}
	boundProj.Annotations[addonrequests.DevelopmentAnnotation] = "stale problem before binding"
	if err := f.client.Update(t.Context(), boundProj); err != nil {
		t.Fatal(err)
	}
	arBound, err := addonrequests.New(addonrequests.DevelopmentName(boundProj.Name), "Bound Radar (dev)", "railgrid:admin@example.com", addonrequests.StageDevelopment, true, boundProj)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.Create(t.Context(), arBound); err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(arBound.Object, "addon-bound-123", "status", "addon")
	_ = unstructured.SetNestedField(arBound.Object, extensionsv1alpha1.AddonRequestPhaseReady, "status", "phase")
	_ = unstructured.SetNestedField(arBound.Object, "Bound", "status", "binding")
	if err := f.client.Update(t.Context(), arBound); err != nil {
		t.Fatal(err)
	}
	var boundView projectView
	result(t, f.call(http.MethodGet, "projects", boundProj.Name, "view", "", "", nil), &boundView)
	if boundView.DevelopmentAddon == nil || boundView.DevelopmentAddon.Binding != "Bound" || boundView.DevelopmentAddon.Problem != "" {
		t.Fatalf("bound AddonRequest should clear stale problem, got %+v", boundView.DevelopmentAddon)
	}
}

type countingTemplateClient struct {
	client.Client
	counts map[string]int
}

func (c *countingTemplateClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if obj.GetObjectKind().GroupVersionKind().Kind == "Template" {
		c.counts[key.Name]++
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func TestProjectViewCachesTemplateAddonLookup(t *testing.T) {
	f := newFixture(t, addonPreviewTemplate("addon-backend", true), previewTemplate("web", nil))
	f.server.opts.DevelopmentAddon = func(_ context.Context, _ string, _ user.Info, p *appsv1alpha1.Project) (*extensionsv1alpha1.AddonRequest, error) {
		return &extensionsv1alpha1.AddonRequest{Status: extensionsv1alpha1.AddonRequestStatus{Addon: "addon-" + p.Name}}, nil
	}

	web1 := createProject(t, f, map[string]any{"displayName": "Web One", "templateName": "web", "repositoryMode": "none"})
	web2 := createProject(t, f, map[string]any{"displayName": "Web Two", "templateName": "web", "repositoryMode": "none"})
	addon1 := createProject(t, f, map[string]any{"displayName": "Addon One", "templateName": "addon-backend", "repositoryMode": "none"})
	addon2 := createProject(t, f, map[string]any{"displayName": "Addon Two", "templateName": "addon-backend", "repositoryMode": "none"})

	counted := &countingTemplateClient{Client: f.client, counts: map[string]int{}}
	f.client = counted
	f.server.addonTemplateCache = utilcache.NewLRUExpireCache(addonTemplateCacheSize)

	for _, p := range []*appsv1alpha1.Project{web1, web2, web1} {
		var view projectView
		result(t, f.call(http.MethodGet, "projects", p.Name, "view", "", "", nil), &view)
		if view.DevelopmentAddon != nil {
			t.Fatalf("%s: expected nil developmentAddon, got %+v", p.Name, view.DevelopmentAddon)
		}
	}
	for _, p := range []*appsv1alpha1.Project{addon1, addon2, addon1} {
		var view projectView
		result(t, f.call(http.MethodGet, "projects", p.Name, "view", "", "", nil), &view)
		if view.DevelopmentAddon == nil {
			t.Fatalf("%s: expected developmentAddon", p.Name)
		}
	}

	if counted.counts["web"] != 1 {
		t.Fatalf("web Template read %d times, want 1", counted.counts["web"])
	}
	if counted.counts["addon-backend"] != 1 {
		t.Fatalf("addon-backend Template read %d times, want 1", counted.counts["addon-backend"])
	}
}
