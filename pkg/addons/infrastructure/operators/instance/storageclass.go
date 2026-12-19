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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	krobackend "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend/kro"
)

// pinStorageClass sets, on an Instance's runtime values, the storage class
// of its volume claims (krobackend storageclass.go): the platform's default
// for an Instance made now, and the one its runtime object already has,
// none included, for one that exists, because a claim's class cannot
// change. A value a tenant put under the name is dropped, never used.
func pinStorageClass(values map[string]any, currentRuntime *unstructured.Unstructured) {
	delete(values, infrav1alpha1.RailgridStorageClassNameField)
	pinned := ""
	if currentRuntime != nil {
		pinned, _, _ = unstructured.NestedString(currentRuntime.Object, "spec", infrav1alpha1.RailgridStorageClassNameField)
	}
	if class, set := krobackend.StorageClassPin(pinned, currentRuntime != nil); set {
		values[infrav1alpha1.RailgridStorageClassNameField] = class
	}
}
