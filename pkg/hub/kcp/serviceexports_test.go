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

package kcp

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestServiceExportsFrom(t *testing.T) {
	export := func(name string) unstructured.Unstructured {
		return unstructured.Unstructured{Object: map[string]interface{}{"metadata": map[string]interface{}{"name": name}}}
	}
	slice := func(exportName, exportPath string, urls ...string) unstructured.Unstructured {
		endpoints := []interface{}{}
		for _, u := range urls {
			endpoints = append(endpoints, map[string]interface{}{"url": u})
		}
		return unstructured.Unstructured{Object: map[string]interface{}{
			"spec":   map[string]interface{}{"export": map[string]interface{}{"name": exportName, "path": exportPath}},
			"status": map[string]interface{}{"endpoints": endpoints},
		}}
	}
	const path = "root:railgrid:system:services:switchboard"

	got := serviceExportsFrom(
		[]unstructured.Unstructured{export("switchboard.railgrid.ai"), export("another")},
		[]unstructured.Unstructured{
			slice("switchboard.railgrid.ai", "", "https://b", "https://a"),
			slice("switchboard.railgrid.ai", path, "https://a", "https://c"),
			// A slice for an export of another workspace is not this one's.
			slice("switchboard.railgrid.ai", "root:elsewhere", "https://evil"),
			// A slice for an export the workspace does not have is ignored.
			slice("gone", "", "https://gone"),
		},
		path,
	)
	want := []ServiceExport{
		{Name: "another", Endpoints: []string{}},
		{Name: "switchboard.railgrid.ai", Endpoints: []string{"https://a", "https://b", "https://c"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
