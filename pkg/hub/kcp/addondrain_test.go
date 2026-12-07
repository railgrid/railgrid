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
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
)

func named(apiVersion, kind, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion, "kind": kind, "metadata": map[string]any{"name": name},
	}}
}

// The exports go before anything else, then what the authors cached; the
// workspace is drained once neither is left.
func TestDrainAddonWorkspace(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		apiExportGVR: "APIExportList", clusterCachedResourceGVR: "ClusterCachedResourceList",
	},
		named("apis.kcp.io/v1alpha2", "APIExport", "greetings.example.com"),
		named("cache.kcp.io/v1alpha1", "ClusterCachedResource", "apiexport-endpointslices-x"),
	)
	count := func(gvr schema.GroupVersionResource) int {
		list, err := client.Resource(gvr).List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return len(list.Items)
	}

	drained, err := drainAddonWorkspace(ctx, client)
	if err != nil || drained {
		t.Fatalf("first pass: drained=%v err=%v", drained, err)
	}
	if count(apiExportGVR) != 0 || count(clusterCachedResourceGVR) != 1 {
		t.Fatal("the first pass must take the exports, and only them")
	}

	drained, err = drainAddonWorkspace(ctx, client)
	if err != nil || drained {
		t.Fatalf("second pass: drained=%v err=%v", drained, err)
	}
	if count(clusterCachedResourceGVR) != 0 {
		t.Fatal("the cached resource left after the exports was not deleted")
	}

	if drained, err = drainAddonWorkspace(ctx, client); err != nil || !drained {
		t.Fatalf("an empty workspace: drained=%v err=%v", drained, err)
	}
}
