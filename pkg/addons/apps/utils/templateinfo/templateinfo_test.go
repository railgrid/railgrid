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

package templateinfo

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestFromUnstructured(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"schema": map[string]any{"properties": map[string]any{
				"access": map[string]any{"type": "string", "enum": []any{"public", "private", "sso"}},
			}},
			"development": map[string]any{
				"components": map[string]any{
					"api": map[string]any{"devImage": "${railgrid.devImage.go}", "startCommand": " go run . ", "port": "http", "imageInput": "apiImage"},
					"web": map[string]any{"workspacePath": "web", "devImage": "ghcr.io/x/y"},
				},
				"build": map[string]any{"workflowPath": ".github/workflows/build.yaml"},
			},
		},
	}}
	obj.SetName("application")
	obj.SetAnnotations(map[string]string{ImmutableInputsAnnotation: "region, name"})
	info, err := FromUnstructured(obj)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Component{
		"api": {WorkspacePath: "api", Toolchain: "go", StartCommand: "go run .", Port: "http", ImageInput: "apiImage"},
		"web": {WorkspacePath: "web"},
	}
	if !reflect.DeepEqual(info.Components, want) {
		t.Errorf("components %+v, want %+v", info.Components, want)
	}
	if !reflect.DeepEqual(info.PreviewAccessModes, []string{"private", "public"}) {
		t.Errorf("access modes %v", info.PreviewAccessModes)
	}
	if !reflect.DeepEqual(info.ImmutableProductionInputs, []string{"name", "region"}) || info.BuildWorkflowPath != ".github/workflows/build.yaml" {
		t.Errorf("info %+v", info)
	}
	if !reflect.DeepEqual(info.SortedComponents(), []string{"api", "web"}) {
		t.Errorf("sorted %v", info.SortedComponents())
	}
}

// An access input that is not the platform's private/public enum is left
// alone.
func TestPreviewAccessModesNeedsBoth(t *testing.T) {
	for _, schema := range []map[string]any{
		{"properties": map[string]any{"access": map[string]any{"type": "string", "enum": []any{"public"}}}},
		{"properties": map[string]any{"access": map[string]any{"type": "boolean"}}},
		{},
	} {
		if got := PreviewAccessModes(schema); got != nil {
			t.Errorf("%v: modes %v", schema, got)
		}
	}
}
