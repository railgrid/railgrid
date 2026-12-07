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

package infrastructure

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

func TestRecordActivityPatchesRuntimeAnnotation(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances"}
	runtimeObject := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1",
		"kind":       "Instance",
		"metadata": map[string]any{
			"name":      "sandbox",
			"namespace": "runtime-ns",
		},
	}}
	client := fake.NewSimpleDynamicClient(runtime.NewScheme(), runtimeObject)
	patchCalls := 0
	client.PrependReactor("patch", "instances", func(action clienttesting.Action) (bool, runtime.Object, error) {
		patchCalls++
		if patchCalls == 1 {
			return true, nil, apierrors.NewConflict(gvr.GroupResource(), "sandbox", nil)
		}
		return false, nil, nil
	})
	rt := &restRuntime{dynamicClient: client}
	instance := &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{
			"runtimeNamespace": "runtime-ns",
			"runtimeRef": map[string]any{
				"apiVersion": gvr.GroupVersion().String(),
				"resource":   gvr.Resource,
				"namespace":  "runtime-ns",
				"name":       "sandbox",
			},
		},
	}}

	if err := rt.RecordActivity(context.Background(), instance); err != nil {
		t.Fatalf("RecordActivity() error = %v", err)
	}
	if patchCalls != 2 {
		t.Fatalf("patch calls = %d, want one conflict retry", patchCalls)
	}
	got, err := client.Resource(gvr).Namespace("runtime-ns").Get(context.Background(), "sandbox", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get runtime object: %v", err)
	}
	value := got.GetAnnotations()[infrav1alpha1.RailgridLastActivityAnnotation]
	if value == "" {
		t.Fatal("activity annotation is empty")
	}
	if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
		t.Fatalf("activity annotation %q is not RFC3339Nano: %v", value, err)
	}
}

// A burst of verbs on one Instance writes its activity marker once per
// activityInterval, and a failed write is tried again on the next verb.
func TestRecordActivityIsRateLimitedPerObject(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "example.railgrid.ai", Version: "v1alpha1", Resource: "workloads"}
	object := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": gvr.GroupVersion().String(),
			"kind":       "Workload",
			"metadata":   map[string]any{"name": name, "namespace": "runtime-ns"},
		}}
	}
	instance := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{
			"runtimeRef": map[string]any{
				"apiVersion": gvr.GroupVersion().String(), "resource": gvr.Resource,
				"namespace": "runtime-ns", "name": name,
			},
		}}}
	}
	client := fake.NewSimpleDynamicClient(runtime.NewScheme(), object("a"), object("b"))
	patches := 0
	failNext := true
	client.PrependReactor("patch", gvr.Resource, func(clienttesting.Action) (bool, runtime.Object, error) {
		patches++
		if failNext {
			failNext = false
			return true, nil, apierrors.NewServiceUnavailable("runtime is down")
		}
		return false, nil, nil
	})
	rt := &restRuntime{dynamicClient: client}
	ctx := context.Background()

	if err := rt.RecordActivity(ctx, instance("a")); err == nil {
		t.Fatal("a failed write reported success")
	}
	for range 3 {
		if err := rt.RecordActivity(ctx, instance("a")); err != nil {
			t.Fatalf("RecordActivity() error = %v", err)
		}
	}
	if patches != 2 {
		t.Fatalf("patches = %d, want the failed one and one more", patches)
	}
	// Another object has its own budget.
	if err := rt.RecordActivity(ctx, instance("b")); err != nil || patches != 3 {
		t.Fatalf("other object: err %v, patches %d, want 3", err, patches)
	}
	// Past the interval the marker is written again.
	rt.activity.mu.Lock()
	for k := range rt.activity.last {
		rt.activity.last[k] = time.Now().Add(-activityInterval)
	}
	rt.activity.mu.Unlock()
	if err := rt.RecordActivity(ctx, instance("a")); err != nil || patches != 4 {
		t.Fatalf("after the interval: err %v, patches %d, want 4", err, patches)
	}
}

// The shortest idle timeout a Template may declare stays well clear of the
// activity marker's write interval, so a sandbox in use is never reaped
// between two markers.
func TestMinIdleTimeoutClearsTheActivityInterval(t *testing.T) {
	if floor := time.Duration(infrav1alpha1.MinIdleTimeoutSeconds) * time.Second; floor < 5*activityInterval {
		t.Fatalf("MinIdleTimeoutSeconds = %s, want at least 5x the %s activity interval", floor, activityInterval)
	}
}
