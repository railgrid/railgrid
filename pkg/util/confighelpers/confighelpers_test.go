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

package confighelpers

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func workspaceType(bindings []interface{}, limit string, annotations map[string]interface{}) *unstructured.Unstructured {
	spec := map[string]interface{}{"limitAllowedChildren": map[string]interface{}{"none": limit == "none"}}
	if bindings != nil {
		spec["defaultAPIBindings"] = bindings
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "tenancy.kcp.io/v1alpha1", "kind": "WorkspaceType",
		"metadata": map[string]interface{}{"name": "workspace", "annotations": annotations},
		"spec":     spec,
	}}
}

// A create-only object gets the maintained fields of the manifest and keeps
// every other field as its operator left it.
func TestMaintainFields(t *testing.T) {
	hub := []interface{}{map[string]interface{}{"path": "root:railgrid:system:controllers", "export": "hub.railgrid.ai"}}
	manifest := workspaceType(hub, "none", map[string]interface{}{
		annotationCreateOnly: "true", annotationMaintainedFields: "spec.defaultAPIBindings",
	})
	// Created before the binding was part of the type, and edited since.
	existing := workspaceType(nil, "some", map[string]interface{}{annotationCreateOnly: "true"})

	next, changed := maintainFields(existing, manifest)
	if !changed {
		t.Fatal("the missing binding was not brought")
	}
	if got, _, _ := unstructured.NestedSlice(next.Object, "spec", "defaultAPIBindings"); !reflect.DeepEqual(got, hub) {
		t.Errorf("defaultAPIBindings = %v", got)
	}
	if none, _, _ := unstructured.NestedBool(next.Object, "spec", "limitAllowedChildren", "none"); none {
		t.Error("a field that is not maintained was overwritten")
	}
	if _, changed := maintainFields(next, manifest); changed {
		t.Error("an object already at the manifest changed again")
	}
	// Without the annotation nothing is maintained.
	plain := workspaceType(hub, "none", map[string]interface{}{annotationCreateOnly: "true"})
	if _, changed := maintainFields(existing, plain); changed {
		t.Error("a create-only object without maintained fields changed")
	}
}
