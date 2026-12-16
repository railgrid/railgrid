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

package instance

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// A development sandbox keeps the images it was made with across a platform
// upgrade; a new one, or one whose image now comes from elsewhere, gets this
// release's; a tenant's value is never used, and other modes pin nothing.
func TestPinDevelopmentImages(t *testing.T) {
	t.Setenv("RAILGRID_DEV_AGENT_IMAGE", "ghcr.io/railgrid/railgrid-dev-agent:v0.4.6")
	t.Setenv("RAILGRID_DEV_IMAGE_ADDON", "ghcr.io/railgrid/railgrid-addon-dev:v0.4.6")
	tmpl := &infrav1alpha1.Template{Spec: infrav1alpha1.TemplateSpec{Development: &infrav1alpha1.TemplateDevelopment{
		Components: map[string]infrav1alpha1.TemplateDevelopmentComponent{"addon": {DevImage: "${railgrid.devImage.addon}"}},
	}}}
	runtimeWith := func(spec map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	}
	dev := func() map[string]any {
		return map[string]any{infrav1alpha1.RailgridModeField: infrav1alpha1.RailgridModeDevelopment, "railgridDevImageAddon": "evil/image:latest"}
	}

	// A new sandbox: this release's images, the tenant's value dropped.
	values := dev()
	pinDevelopmentImages(values, tmpl, nil)
	if values[infrav1alpha1.RailgridDevAgentImageField] != "ghcr.io/railgrid/railgrid-dev-agent:v0.4.6" || values["railgridDevImageAddon"] != "ghcr.io/railgrid/railgrid-addon-dev:v0.4.6" {
		t.Errorf("new sandbox: %v", values)
	}

	// Made under v0.4.5: it keeps v0.4.5.
	values = dev()
	pinDevelopmentImages(values, tmpl, runtimeWith(map[string]any{
		infrav1alpha1.RailgridDevAgentImageField: "ghcr.io/railgrid/railgrid-dev-agent:v0.4.5",
		"railgridDevImageAddon":                  "ghcr.io/railgrid/railgrid-addon-dev:v0.4.5",
	}))
	if values[infrav1alpha1.RailgridDevAgentImageField] != "ghcr.io/railgrid/railgrid-dev-agent:v0.4.5" || values["railgridDevImageAddon"] != "ghcr.io/railgrid/railgrid-addon-dev:v0.4.5" {
		t.Errorf("upgraded platform: %v", values)
	}

	// The platform now takes the toolchain from elsewhere: that one moves.
	values = dev()
	pinDevelopmentImages(values, tmpl, runtimeWith(map[string]any{
		infrav1alpha1.RailgridDevAgentImageField: "ghcr.io/railgrid/railgrid-dev-agent:v0.4.5",
		"railgridDevImageAddon":                  "registry.local/addon-dev:old",
	}))
	if values[infrav1alpha1.RailgridDevAgentImageField] != "ghcr.io/railgrid/railgrid-dev-agent:v0.4.5" || values["railgridDevImageAddon"] != "ghcr.io/railgrid/railgrid-addon-dev:v0.4.6" {
		t.Errorf("moved repository: %v", values)
	}

	// Production: nothing pinned, the tenant's value dropped.
	values = map[string]any{infrav1alpha1.RailgridModeField: infrav1alpha1.RailgridModeProduction, infrav1alpha1.RailgridDevAgentImageField: "evil/agent"}
	pinDevelopmentImages(values, tmpl, nil)
	if len(values) != 1 {
		t.Errorf("production: %v", values)
	}
}
