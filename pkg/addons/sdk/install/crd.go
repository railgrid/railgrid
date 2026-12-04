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

package install

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
)

var crdGVR = schema.GroupVersionResource{
	Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions",
}

// waitForCRDEstablished waits until the named CustomResourceDefinition is
// served.
func waitForCRDEstablished(ctx context.Context, cl dynamic.Interface, name string) error {
	return wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		crd, err := cl.Resource(crdGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		// A just-created CRD serialises status.conditions as an explicit null
		// until the establishing controller fills it; NestedSlice reports that
		// as a type error, and it only means "not yet".
		raw, found, err := unstructured.NestedFieldNoCopy(crd.Object, "status", "conditions")
		if err != nil {
			return false, err
		}
		if !found || raw == nil {
			return false, nil
		}
		conditions, ok := raw.([]any)
		if !ok {
			return false, fmt.Errorf("CustomResourceDefinition %s: .status.conditions is %T, expected a list", name, raw)
		}
		for _, condition := range conditions {
			entry, ok := condition.(map[string]any)
			if !ok {
				continue
			}
			if entry["type"] == "Established" && entry["status"] == "True" {
				return true, nil
			}
		}
		return false, nil
	})
}
