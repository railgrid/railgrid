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
	"fmt"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var clusterCachedResourceGVR = schema.GroupVersionResource{
	Group: "cache.kcp.io", Version: "v1alpha1", Resource: "clustercachedresources",
}

// drainAddonWorkspace takes an add-on workspace's APIExports down ahead of
// the workspace itself, and reports whether they, and the cached resources
// kcp keeps for them, are gone.
//
// kcp keeps a ClusterCachedResource for every object an APIExport references
// (an add-on's EndpointSlice, the kind its verbs are forwarded by). Its
// finalizer is released by a controller that needs that kind to be served.
// Deleting the whole workspace removes the kind's CRD in no particular order
// with the rest, and a cached resource whose kind went first keeps its
// finalizer for good: the workspace is never removed. Deleting the exports
// first makes kcp delete their cached resources while the kinds are still
// there.
func drainAddonWorkspace(ctx context.Context, client dynamic.Interface) (bool, error) {
	exports, err := client.Resource(apiExportGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		if errors.IsNotFound(err) || errors.IsForbidden(err) || meta.IsNoMatchError(err) {
			// Nothing to drain in a workspace that is not served any more.
			return true, nil
		}
		return false, fmt.Errorf("listing the add-on's APIExports: %w", err)
	}
	for i := range exports.Items {
		export := &exports.Items[i]
		if export.GetDeletionTimestamp() != nil {
			continue
		}
		if err := client.Resource(apiExportGVR).Delete(ctx, export.GetName(), metav1.DeleteOptions{}); err != nil && !errors.IsNotFound(err) {
			return false, fmt.Errorf("deleting the add-on's APIExport %s: %w", export.GetName(), err)
		}
	}
	if len(exports.Items) > 0 {
		// Their cached resources go with them; looked at again on the
		// next pass.
		return false, nil
	}
	cached, err := client.Resource(clusterCachedResourceGVR).List(ctx, metav1.ListOptions{})
	switch {
	case err != nil && (errors.IsNotFound(err) || meta.IsNoMatchError(err)):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("listing the add-on's cached resources: %w", err)
	}
	// What is left the authors made themselves (a catalog served from
	// kcp's cache): deleted now, while its kinds are served.
	for i := range cached.Items {
		ccr := &cached.Items[i]
		if ccr.GetDeletionTimestamp() != nil {
			continue
		}
		if err := client.Resource(clusterCachedResourceGVR).Delete(ctx, ccr.GetName(), metav1.DeleteOptions{}); err != nil && !errors.IsNotFound(err) {
			return false, fmt.Errorf("deleting the add-on's cached resource %s: %w", ccr.GetName(), err)
		}
	}
	return len(cached.Items) == 0, nil
}
