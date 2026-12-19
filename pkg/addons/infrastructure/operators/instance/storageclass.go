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
// for an Instance made now, and for one that exists the class it was made
// with, none included, because a claim's class cannot change. A value a
// tenant put under the name is dropped, never used.
//
// The class an Instance was made with is read from its runtime object's
// RailgridStorageClassAnnotation, which the result holds for an Instance
// made now, and not from the spec field: the API server prunes that field
// from an object written before kro has put it into the kind's CRD (the
// add-on just got the variable, or kro refuses the graph for want of its
// feature gate), and an Instance made then would be taken for one made
// before the platform had a default and left on the cluster's for good. A
// runtime object without the annotation was made while there was none.
func pinStorageClass(values map[string]any, currentRuntime *unstructured.Unstructured) map[string]string {
	delete(values, infrav1alpha1.RailgridStorageClassNameField)
	pinned := ""
	if currentRuntime != nil {
		pinned = currentRuntime.GetAnnotations()[infrav1alpha1.RailgridStorageClassAnnotation]
	}
	class, set := krobackend.StorageClassPin(pinned, currentRuntime != nil)
	if !set {
		return nil
	}
	values[infrav1alpha1.RailgridStorageClassNameField] = class
	if currentRuntime != nil {
		return nil
	}
	return map[string]string{infrav1alpha1.RailgridStorageClassAnnotation: class}
}
