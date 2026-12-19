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

// A new Instance gets the platform's storage class and the annotation that
// records it; one that exists keeps what its annotation says, none included;
// a tenant's value is never used; and with no class configured the value is
// not set at all.
func TestPinStorageClass(t *testing.T) {
	field := infrav1alpha1.RailgridStorageClassNameField
	annotation := infrav1alpha1.RailgridStorageClassAnnotation
	runtimeWith := func(spec map[string]any, annotations map[string]string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
		obj.SetAnnotations(annotations)
		return obj
	}
	tenant := func() map[string]any { return map[string]any{field: "tenant-chosen"} }

	t.Setenv("RAILGRID_DEFAULT_STORAGE_CLASS_NAME", "nas")

	values := tenant()
	pins := pinStorageClass(values, nil)
	if values[field] != "nas" || pins[annotation] != "nas" {
		t.Errorf("new Instance: values %v, pins %v", values, pins)
	}

	// Made before the class was configured: it stays on the cluster's default.
	values = tenant()
	pins = pinStorageClass(values, runtimeWith(map[string]any{}, nil))
	if got, ok := values[field]; !ok || got != "" || pins != nil {
		t.Errorf("Instance made before the default: values %v, pins %v", values, pins)
	}

	// Made with the class configured, but before kro's CRD had the field:
	// the API server pruned it from the spec, and the annotation still says
	// what the Instance was made with.
	values = tenant()
	pins = pinStorageClass(values, runtimeWith(map[string]any{}, map[string]string{annotation: "nas"}))
	if values[field] != "nas" || pins != nil {
		t.Errorf("Instance whose field was pruned: values %v, pins %v", values, pins)
	}

	// Made with another class: it keeps it, whatever its spec says now.
	values = tenant()
	pinStorageClass(values, runtimeWith(map[string]any{field: "nas"}, map[string]string{annotation: "ceph"}))
	if values[field] != "ceph" {
		t.Errorf("pinned Instance: %v", values)
	}

	t.Setenv("RAILGRID_DEFAULT_STORAGE_CLASS_NAME", "")
	values = tenant()
	if pins = pinStorageClass(values, nil); pins != nil {
		t.Errorf("no class configured: pins %v", pins)
	}
	if _, ok := values[field]; ok {
		t.Errorf("no class configured: %v", values)
	}
}
