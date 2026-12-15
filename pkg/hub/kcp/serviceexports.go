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
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var apiExportEndpointSliceGVR = schema.GroupVersionResource{
	Group: "apis.kcp.io", Version: "v1alpha1", Resource: "apiexportendpointslices",
}

// ServiceExport is an APIExport of a platform service's workspace and the
// virtual workspace URLs, one per shard, that serve its objects in every
// workspace that binds it.
type ServiceExport struct {
	Name string
	// Endpoints are the URLs of the export's virtual workspace, from the
	// APIExportEndpointSlices in the service's workspace that select it.
	// Sorted, without duplicates. Empty until kcp has filled a slice.
	Endpoints []string
}

// SystemServiceExports lists the APIExports of the workspace of the platform
// service name with their endpoints. The hub reaches those endpoints with
// its own credential (KCPTransport): the URLs are kcp's shards, verified
// against the same certificate authority as kcp itself.
func (b *Bootstrapper) SystemServiceExports(ctx context.Context, name string) ([]ServiceExport, error) {
	client, err := dynamic.NewForConfig(b.SystemServiceConfig(name))
	if err != nil {
		return nil, fmt.Errorf("creating client for service %s: %w", name, err)
	}
	exports, err := client.Resource(apiExportGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing APIExports of service %s: %w", name, err)
	}
	slices, err := client.Resource(apiExportEndpointSliceGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing APIExportEndpointSlices of service %s: %w", name, err)
	}
	return serviceExportsFrom(exports.Items, slices.Items, SystemServicePath(name)), nil
}

// serviceExportsFrom joins the exports of the workspace at path with the
// endpoint slices there that select them: by name, with no path or this
// workspace's own path. A slice for an export of another workspace is not
// this service's.
func serviceExportsFrom(exports, slices []unstructured.Unstructured, path string) []ServiceExport {
	endpoints := map[string]map[string]bool{}
	for _, slice := range slices {
		exportName, _, _ := unstructured.NestedString(slice.Object, "spec", "export", "name")
		exportPath, _, _ := unstructured.NestedString(slice.Object, "spec", "export", "path")
		if exportName == "" || (exportPath != "" && exportPath != path) {
			continue
		}
		list, _, _ := unstructured.NestedSlice(slice.Object, "status", "endpoints")
		for _, item := range list {
			endpoint, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			if url, _ := endpoint["url"].(string); url != "" {
				if endpoints[exportName] == nil {
					endpoints[exportName] = map[string]bool{}
				}
				endpoints[exportName][url] = true
			}
		}
	}
	out := make([]ServiceExport, 0, len(exports))
	for _, export := range exports {
		e := ServiceExport{Name: export.GetName(), Endpoints: []string{}}
		for url := range endpoints[e.Name] {
			e.Endpoints = append(e.Endpoints, url)
		}
		sort.Strings(e.Endpoints)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
