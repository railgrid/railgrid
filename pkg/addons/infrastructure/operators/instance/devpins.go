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
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	krobackend "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend/kro"
)

// pinDevelopmentImages sets, on a development Instance's runtime values,
// the images its sandbox runs (krobackend devpins.go): the ones its runtime
// object already has, so a platform upgrade does not restart it, or this
// release's for a sandbox made now or one whose image the platform now takes
// from elsewhere. Any other Instance, and a tenant, set none: a value a
// tenant put under these names is dropped, never run.
func pinDevelopmentImages(values map[string]any, tmpl *infrav1alpha1.Template, currentRuntime *unstructured.Unstructured) {
	for field := range values {
		if krobackend.IsReservedDevImageField(field) {
			delete(values, field)
		}
	}
	if mode, _ := values[infrav1alpha1.RailgridModeField].(string); mode != infrav1alpha1.RailgridModeDevelopment {
		return
	}
	for field, current := range krobackend.DevelopmentImagePins(tmpl) {
		pinned := ""
		if currentRuntime != nil {
			pinned, _, _ = unstructured.NestedString(currentRuntime.Object, "spec", field)
		}
		if image := krobackend.PinnedImage(strings.TrimSpace(pinned), current); image != "" {
			values[field] = image
		}
	}
}
