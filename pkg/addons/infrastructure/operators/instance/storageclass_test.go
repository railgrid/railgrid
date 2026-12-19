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

// A new Instance gets the platform's storage class; one that exists keeps
// what its runtime object has, none included; a tenant's value is never
// used; and with no class configured the value is not set at all.
func TestPinStorageClass(t *testing.T) {
	field := infrav1alpha1.RailgridStorageClassNameField
	runtimeWith := func(spec map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	}
	tenant := func() map[string]any { return map[string]any{field: "tenant-chosen"} }

	t.Setenv("RAILGRID_DEFAULT_STORAGE_CLASS_NAME", "nas")

	values := tenant()
	pinStorageClass(values, nil)
	if values[field] != "nas" {
		t.Errorf("new Instance: %v", values)
	}

	// Made before the class was configured: it stays on the cluster's default.
	values = tenant()
	pinStorageClass(values, runtimeWith(map[string]any{}))
	if got, ok := values[field]; !ok || got != "" {
		t.Errorf("Instance made before the default: %v", values)
	}

	// Made with another class: it keeps it.
	values = tenant()
	pinStorageClass(values, runtimeWith(map[string]any{field: "ceph"}))
	if values[field] != "ceph" {
		t.Errorf("pinned Instance: %v", values)
	}

	t.Setenv("RAILGRID_DEFAULT_STORAGE_CLASS_NAME", "")
	values = tenant()
	pinStorageClass(values, nil)
	if _, ok := values[field]; ok {
		t.Errorf("no class configured: %v", values)
	}
}
