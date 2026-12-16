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

package kro

import (
	"regexp"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

var schemaDefaultRE = regexp.MustCompile(`default="([^"]*)"`)

// pinnedImage is the image a sandbox made now runs for a container image of
// the RGD: a reference to a pinned field is that field's default.
func pinnedImage(t *testing.T, rgd *unstructured.Unstructured, image any) string {
	t.Helper()
	ref, _ := image.(string)
	field, ok := strings.CutPrefix(ref, "${schema.spec.")
	if !ok {
		return ref
	}
	field = strings.TrimSuffix(field, "}")
	if !IsReservedDevImageField(field) {
		t.Fatalf("image %s references %s, which is no pinned image field", ref, field)
	}
	marker, found, _ := unstructured.NestedString(rgd.Object, "spec", "schema", "spec", field)
	if !found {
		t.Fatalf("image %s references %s, which the schema does not declare", ref, field)
	}
	m := schemaDefaultRE.FindStringSubmatch(marker)
	if m == nil {
		t.Fatalf("field %s (%s) has no default", field, marker)
	}
	return m[1]
}

func TestDevImageFieldNames(t *testing.T) {
	for token, want := range map[string]string{
		"${railgrid.devImage.addon}":     "railgridDevImageAddon",
		"${railgrid.devImage.add-on}":    "railgridDevImageAddOn",
		"${railgrid.devImage.universal}": "railgridDevImageUniversal",
	} {
		if got := devImageField(token); got != want {
			t.Errorf("devImageField(%s) = %s, want %s", token, got, want)
		}
		if !IsReservedDevImageField(want) {
			t.Errorf("%s is not reserved", want)
		}
	}
	if !IsReservedDevImageField(infrav1alpha1.RailgridDevAgentImageField) || IsReservedDevImageField("image") {
		t.Error("reserved fields misjudged")
	}
}

// A pin is kept across releases while the platform takes the image from the
// same repository; it moves when there is none yet, or the repository moved.
func TestPinnedImage(t *testing.T) {
	for _, tc := range []struct{ pinned, current, want string }{
		{"", "ghcr.io/railgrid/railgrid-addon-dev:v0.4.6", "ghcr.io/railgrid/railgrid-addon-dev:v0.4.6"},
		{"ghcr.io/railgrid/railgrid-addon-dev:v0.4.5", "ghcr.io/railgrid/railgrid-addon-dev:v0.4.6", "ghcr.io/railgrid/railgrid-addon-dev:v0.4.5"},
		{"ghcr.io/railgrid/railgrid-dev-agent@sha256:aa", "ghcr.io/railgrid/railgrid-dev-agent:v0.4.6", "ghcr.io/railgrid/railgrid-dev-agent@sha256:aa"},
		{"localhost:5000/dev-agent:dev", "ghcr.io/railgrid/railgrid-dev-agent:v0.4.6", "ghcr.io/railgrid/railgrid-dev-agent:v0.4.6"},
		{"ghcr.io/railgrid/railgrid-addon-dev:v0.4.5", "", "ghcr.io/railgrid/railgrid-addon-dev:v0.4.5"},
	} {
		if got := PinnedImage(tc.pinned, tc.current); got != tc.want {
			t.Errorf("PinnedImage(%q, %q) = %q, want %q", tc.pinned, tc.current, got, tc.want)
		}
	}
}

// The overlay's containers name the pinned fields, whose defaults are this
// release's images; DevelopmentImagePins agrees with them; and a Template
// may not declare one.
func TestDevOverlayPinsItsImages(t *testing.T) {
	t.Setenv("RAILGRID_DEV_AGENT_IMAGE", "ghcr.io/example/dev-agent:v1")
	t.Setenv("RAILGRID_DEV_IMAGE_ADDON", "ghcr.io/example/addon-dev:v1")
	tmpl := &infrav1alpha1.Template{Spec: infrav1alpha1.TemplateSpec{Development: &infrav1alpha1.TemplateDevelopment{
		Components: map[string]infrav1alpha1.TemplateDevelopmentComponent{"addon": {DevImage: "${railgrid.devImage.addon}"}},
	}}}
	pins := DevelopmentImagePins(tmpl)
	if pins[infrav1alpha1.RailgridDevAgentImageField] != "ghcr.io/example/dev-agent:v1" || pins["railgridDevImageAddon"] != "ghcr.io/example/addon-dev:v1" || len(pins) != 2 {
		t.Errorf("pins %v", pins)
	}
	if DevelopmentImagePins(&infrav1alpha1.Template{}) != nil {
		t.Error("a Template without development pins images")
	}

	simpleSpec := map[string]any{infrav1alpha1.RailgridDevAgentImageField: "string"}
	if _, _, err := applyDevOverlay(&infrav1alpha1.Template{Spec: tmpl.Spec}, simpleSpec, nil, nil, devImageTokens()); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("a Template declaring a pinned field: %v", err)
	}
}
