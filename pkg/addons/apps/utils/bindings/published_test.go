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

package bindings

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

func TestValidateSubPath(t *testing.T) {
	valid := []string{
		"",
		"addons",
		"addons/billing",
		"packages/a/b/c",
		"apps/.hidden",
		"apps/v1.0",
		"apps/a..b",
	}
	for _, tc := range valid {
		got, err := ValidateSubPath(tc)
		if err != nil {
			t.Errorf("ValidateSubPath(%q) returned unexpected error: %v", tc, err)
		}
		if got != tc {
			t.Errorf("ValidateSubPath(%q) = %q, want %q", tc, got, tc)
		}
	}

	invalid := []string{
		"/",
		"/addons",
		"/addons/billing",
		"addons/",
		"addons/billing/",
		"addons//billing",
		"\\",
		"addons\\billing",
		".",
		"./addons",
		"addons/.",
		"addons/./billing",
		"..",
		"../secret",
		"../../etc/passwd",
		"addons/..",
		"addons/../other",
		" ",
		" addons/billing",
		"addons/billing ",
		"addons/billing\n",
		"addons/\x00bad",
		strings.Repeat("a", 513),
	}
	for _, tc := range invalid {
		if got, err := ValidateSubPath(tc); err == nil {
			t.Errorf("ValidateSubPath(%q) = %q, want error", tc, got)
		}
	}
}

func TestSubPathHelpers(t *testing.T) {
	if got := RepoPath("", "main.go"); got != "main.go" {
		t.Errorf("RepoPath root = %q", got)
	}
	if got := RepoPath("addons/billing", "portal/package.json"); got != "addons/billing/portal/package.json" {
		t.Errorf("RepoPath scoped = %q", got)
	}

	if rel, ok := StripSubPath("", "main.go"); !ok || rel != "main.go" {
		t.Errorf("StripSubPath root = (%q, %v)", rel, ok)
	}
	if rel, ok := StripSubPath("addons/billing", "addons/billing/main.go"); !ok || rel != "main.go" {
		t.Errorf("StripSubPath match = (%q, %v)", rel, ok)
	}
	// Sibling prefix must never match.
	for _, outside := range []string{"addons/billing", "addons/billing/", "addons/billing-v2/main.go", "addons/other/main.go", "README.md"} {
		if rel, ok := StripSubPath("addons/billing", outside); ok {
			t.Errorf("StripSubPath(addons/billing, %q) unexpectedly matched %q", outside, rel)
		}
	}
	if got := SubPathSlug("addons/billing"); got != "addons-billing" {
		t.Errorf("SubPathSlug = %q, want addons-billing", got)
	}
	if got := SubPathSlug("Apps/My_Addon.v1"); got != "apps-my-addon-v1" {
		t.Errorf("SubPathSlug normalized = %q", got)
	}
}

func TestParsePublishedImageRef(t *testing.T) {
	sha256A := "sha256:" + strings.Repeat("a", 64)
	sha256Hex := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	sha512Hex := "sha512:" + strings.Repeat("0123456789abcdef", 8)
	for _, tc := range []struct {
		raw        string
		wantOK     bool
		wantDigest string
		wantTag    string
	}{
		{raw: "ghcr.io/acme/billing/addon@" + sha256Hex, wantOK: true, wantDigest: sha256Hex},
		{raw: "ghcr.io/acme/billing/addon@" + sha512Hex, wantOK: true, wantDigest: sha512Hex},
		{raw: "ghcr.io/acme/billing/addon:v1.2.3", wantOK: true, wantTag: "v1.2.3"},
		{raw: "ghcr.io/acme/billing/addon:v1.2.3@" + sha256A, wantOK: true, wantDigest: sha256A, wantTag: "v1.2.3"},
		{raw: "localhost:5000/org/addon:latest", wantOK: true, wantTag: "latest"},
		{raw: "127.0.0.1:5000/org/my__addon.v1:release_2026-01", wantOK: true, wantTag: "release_2026-01"},
		{raw: "[::1]:5000/org/addon:v1", wantOK: true, wantTag: "v1"},
		{raw: "alpine:3.20", wantOK: true, wantTag: "3.20"},
		{raw: "ghcr.io/acme/billing/addon:" + strings.Repeat("a", 128), wantOK: true, wantTag: strings.Repeat("a", 128)},
		{raw: "", wantOK: false},
		{raw: "   ", wantOK: false},
		{raw: "ghcr.io/acme/billing/addon", wantOK: false},
		{raw: "localhost:5000/org/addon", wantOK: false},
		{raw: "ghcr.io/acme/billing/addon:", wantOK: false},
		{raw: "ghcr.io/acme/billing/addon@", wantOK: false},
		{raw: "ghcr.io/acme/billing/addon@sha256:", wantOK: false},
		{raw: "ghcr.io/acme/billing/addon@sha256:abcdef0123", wantOK: false},
		{raw: "ghcr.io/acme/billing/addon@sha256:" + strings.Repeat("A", 64), wantOK: false},
		{raw: "ghcr.io/acme/billing/addon@sha256:" + strings.Repeat("g", 64), wantOK: false},
		{raw: "ghcr.io/acme/billing/addon@sha512:" + strings.Repeat("a", 64), wantOK: false},
		{raw: "ghcr.io/acme/billing/addon@foo:bar", wantOK: false},
		{raw: "ghcr.io/acme/billing/addon@sha256:extra:" + strings.Repeat("a", 64), wantOK: false},
		{raw: "ghcr.io/Acme/billing/addon:v1", wantOK: false},
		{raw: "GHCR.IO/acme/billing/addon:v1", wantOK: false},
		{raw: "ghcr.io/acme/addon\x01:v1", wantOK: false},
		{raw: "ghcr.io/acme/addon\x7f:v1", wantOK: false},
		{raw: `ghcr.io/acme/"addon":v1`, wantOK: false},
		{raw: "ghcr.io/acme/addon?foo=1:v1", wantOK: false},
		{raw: "ghcr.io/acme/addon#frag:v1", wantOK: false},
		{raw: "ghcr.io/acme/addon:.leadingdot", wantOK: false},
		{raw: "ghcr.io/acme/addon:-leadingdash", wantOK: false},
		{raw: "ghcr.io/acme/addon:" + strings.Repeat("a", 129), wantOK: false},
		{raw: "ghcr.io/acme/addon:v1 bad", wantOK: false},
		{raw: "ghcr.io/acme/my___addon:v1", wantOK: false},
		{raw: "ghcr.io/acme/my..addon:v1", wantOK: false},
		{raw: "localhost:0/org/addon:v1", wantOK: false},
		{raw: "localhost:70000/org/addon:v1", wantOK: false},
		{raw: "/ghcr.io/acme/addon:v1", wantOK: false},
		{raw: ":v1", wantOK: false},
	} {
		img, digest, tag, ok := ParsePublishedImageRef(tc.raw)
		if ok != tc.wantOK {
			t.Errorf("ParsePublishedImageRef(%q) ok = %v, want %v", tc.raw, ok, tc.wantOK)
			continue
		}
		if !ok {
			continue
		}
		if img != strings.TrimSpace(tc.raw) || digest != tc.wantDigest || tag != tc.wantTag {
			t.Errorf("ParsePublishedImageRef(%q) = (%q, %q, %q), want digest=%q tag=%q", tc.raw, img, digest, tag, tc.wantDigest, tc.wantTag)
		}
	}
}

func TestValidatePublished(t *testing.T) {
	validDigest := "sha256:" + strings.Repeat("a", 64)
	valid := &appsv1alpha1.Project{Spec: appsv1alpha1.ProjectSpec{
		Published: &appsv1alpha1.ProjectPublishedSpec{
			Template: "addon",
			Image:    "ghcr.io/acme/billing/addon@" + validDigest,
		},
	}}
	if err := ValidatePublished(valid); err != nil {
		t.Fatalf("valid published project rejected: %v", err)
	}

	for name, p := range map[string]*appsv1alpha1.Project{
		"combined with template": {Spec: appsv1alpha1.ProjectSpec{
			Template:  &appsv1alpha1.ProjectTemplateSpec{Name: "addon"},
			Published: &appsv1alpha1.ProjectPublishedSpec{Template: "addon", Image: "ghcr.io/acme/addon:v1"},
		}},
		"combined with repository": {Spec: appsv1alpha1.ProjectSpec{
			Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "repo"},
			Published:  &appsv1alpha1.ProjectPublishedSpec{Template: "addon", Image: "ghcr.io/acme/addon:v1"},
		}},
		"missing template": {Spec: appsv1alpha1.ProjectSpec{
			Published: &appsv1alpha1.ProjectPublishedSpec{Image: "ghcr.io/acme/addon:v1"},
		}},
		"missing image and images": {Spec: appsv1alpha1.ProjectSpec{
			Published: &appsv1alpha1.ProjectPublishedSpec{Template: "addon"},
		}},
		"malformed image": {Spec: appsv1alpha1.ProjectSpec{
			Published: &appsv1alpha1.ProjectPublishedSpec{Template: "addon", Image: "ghcr.io/acme/no-tag"},
		}},
		"short sha256 digest": {Spec: appsv1alpha1.ProjectSpec{
			Published: &appsv1alpha1.ProjectPublishedSpec{Template: "addon", Image: "ghcr.io/acme/addon@sha256:aaa"},
		}},
		"malformed map image": {Spec: appsv1alpha1.ProjectSpec{
			Published: &appsv1alpha1.ProjectPublishedSpec{Template: "application", Images: map[string]string{"webImage": "bad ref"}},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidatePublished(p); err == nil {
				t.Errorf("ValidatePublished(%s) succeeded, want error", name)
			}
		})
	}
}

func TestDesiredResolvesPublishedAndBindingTemplate(t *testing.T) {
	p := &appsv1alpha1.Project{}
	p.Name, p.UID = "billing", "uid-1"
	p.Spec.Published = &appsv1alpha1.ProjectPublishedSpec{
		Template: "addon",
		Image:    "ghcr.io/acme/billing/addon@sha256:" + strings.Repeat("a", 64),
	}
	binding := appsv1alpha1.ProjectProviderBindingSpec{
		Name:     ProductionBinding,
		Provider: DevelopmentProvider,
		Kind:     appsv1alpha1.ProjectBindingKindProviderResource,
		ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{
			Name:       "billing-prod",
			APIVersion: "infrastructure.railgrid.ai/v1alpha1",
			Kind:       "Instance",
			Resource:   "instances",
		},
		Values: runtime.RawExtension{Raw: []byte(`{"name":"billing-prod","railgridMode":"production"}`)},
	}
	want, _, err := Desired(p, binding)
	if err != nil {
		t.Fatalf("Desired with spec.published: %v", err)
	}
	if tmpl, _, _ := unstructured.NestedString(want.Object, "spec", "template"); tmpl != "addon" {
		t.Errorf("template = %q, want addon", tmpl)
	}

	// Explicit binding.Template takes precedence.
	binding.Template = "addon-database"
	want, _, err = Desired(p, binding)
	if err != nil {
		t.Fatalf("Desired with binding.Template: %v", err)
	}
	if tmpl, _, _ := unstructured.NestedString(want.Object, "spec", "template"); tmpl != "addon-database" {
		t.Errorf("template = %q, want addon-database", tmpl)
	}
}

func TestWithPublishedImages(t *testing.T) {
	p := &appsv1alpha1.Project{
		Spec: appsv1alpha1.ProjectSpec{
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template: "addon",
				Image:    "ghcr.io/acme/billing/addon:v2.0.0",
			},
		},
	}
	prod := appsv1alpha1.ProjectProviderBindingSpec{
		Name:     ProductionBinding,
		Provider: DevelopmentProvider,
		Kind:     appsv1alpha1.ProjectBindingKindProviderResource,
		Values:   runtime.RawExtension{Raw: []byte(`{"name":"billing-prod","railgridMode":"production"}`)},
	}
	updated, err := WithPublishedImages(p, ProductionEnvironment, prod)
	if err != nil {
		t.Fatalf("WithPublishedImages: %v", err)
	}
	vals, _ := Values(updated)
	if vals["image"] != "ghcr.io/acme/billing/addon:v2.0.0" {
		t.Errorf("values = %v, want image overlaid", vals)
	}

	// A promoted binding on a single-component Template with a custom imageInput
	// rolls out spec.published.image into customImage (even with
	// railgridRedeployRevision set) and never adds a spurious "image" key.
	custom := appsv1alpha1.ProjectProviderBindingSpec{
		Name:     ProductionBinding,
		Provider: DevelopmentProvider,
		Kind:     appsv1alpha1.ProjectBindingKindProviderResource,
		Values:   runtime.RawExtension{Raw: []byte(`{"customImage":"ghcr.io/acme/billing/addon:v1.0.0","railgridRedeployRevision":"rev-1"}`)},
	}
	rolled, err := WithPublishedImages(p, ProductionEnvironment, custom, PublishedComponent{Name: "worker", ImageInput: "customImage"})
	if err != nil {
		t.Fatalf("WithPublishedImages custom: %v", err)
	}
	vals, _ = Values(rolled)
	if vals["customImage"] != "ghcr.io/acme/billing/addon:v2.0.0" {
		t.Errorf("customImage not rolled out: %v", vals)
	}
	if _, hasImage := vals["image"]; hasImage {
		t.Errorf("unexpected extra image key added to custom promote binding: %v", vals)
	}

	// Component-name alias in spec.published.images populates comp.ImageInput
	// without injecting the component name key into binding values.
	aliased := &appsv1alpha1.Project{
		Spec: appsv1alpha1.ProjectSpec{
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template: "addon",
				Images:   map[string]string{"web": "ghcr.io/acme/web:v1.0.0"},
			},
		},
	}
	aliasOut, err := WithPublishedImages(aliased, ProductionEnvironment, prod, PublishedComponent{Name: "web", ImageInput: "image"})
	if err != nil {
		t.Fatalf("WithPublishedImages component alias: %v", err)
	}
	aliasVals, _ := Values(aliasOut)
	if aliasVals["image"] != "ghcr.io/acme/web:v1.0.0" {
		t.Errorf("image not resolved from component alias: %v", aliasVals)
	}
	if _, hasWeb := aliasVals["web"]; hasWeb {
		t.Errorf("unexpected component-name alias key written to binding values: %v", aliasVals)
	}

	// A multi-component Template without an "image" input rejects bare
	// spec.published.image and also rejects missing image inputs.
	multi := []PublishedComponent{
		{Name: "api", ImageInput: "apiImage"},
		{Name: "web", ImageInput: "webImage"},
	}
	if _, err := WithPublishedImages(p, ProductionEnvironment, prod, multi...); err == nil || !strings.Contains(err.Error(), "spec.published.images") {
		t.Errorf("multi-input template with bare spec.published.image err = %v, want spec.published.images error", err)
	}
	partial := &appsv1alpha1.Project{
		Spec: appsv1alpha1.ProjectSpec{
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template: "application",
				Images:   map[string]string{"webImage": "ghcr.io/acme/web:v1.0.0"},
			},
		},
	}
	if _, err := WithPublishedImages(partial, ProductionEnvironment, prod, multi...); err == nil || !strings.Contains(err.Error(), "apiImage") {
		t.Errorf("multi-input template missing apiImage err = %v, want missing apiImage error", err)
	}

	// When both spec.published.image and spec.published.images are set, image
	// applies to "image" and images overrides any key it names.
	both := &appsv1alpha1.Project{
		Spec: appsv1alpha1.ProjectSpec{
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template: "addon",
				Image:    "ghcr.io/acme/app:v1.0.0",
				Images: map[string]string{
					"workerImage": "ghcr.io/acme/worker:v1.0.0",
				},
			},
		},
	}
	merged, err := WithPublishedImages(both, ProductionEnvironment, prod)
	if err != nil {
		t.Fatalf("WithPublishedImages both: %v", err)
	}
	vals, _ = Values(merged)
	if vals["image"] != "ghcr.io/acme/app:v1.0.0" || vals["workerImage"] != "ghcr.io/acme/worker:v1.0.0" {
		t.Errorf("both image+images values = %v, want both applied", vals)
	}

	override := &appsv1alpha1.Project{
		Spec: appsv1alpha1.ProjectSpec{
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template: "addon",
				Image:    "ghcr.io/acme/app:v1.0.0",
				Images: map[string]string{
					"image":       "ghcr.io/acme/app:v2.0.0",
					"workerImage": "ghcr.io/acme/worker:v1.0.0",
				},
			},
		},
	}
	overridden, err := WithPublishedImages(override, ProductionEnvironment, prod)
	if err != nil {
		t.Fatalf("WithPublishedImages override: %v", err)
	}
	vals, _ = Values(overridden)
	if vals["image"] != "ghcr.io/acme/app:v2.0.0" || vals["workerImage"] != "ghcr.io/acme/worker:v1.0.0" {
		t.Errorf("override values = %v, want images['image'] to win", vals)
	}
}
