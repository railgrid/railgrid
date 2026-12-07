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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// EndpointSliceKind is the kind an add-on says where its server is in: one
// of its own group, kept in its own workspace and not exported.
const (
	EndpointSliceKind     = "EndpointSlice"
	EndpointSliceResource = "endpointslices"
)

// EndpointSliceCRD is the CustomResourceDefinition of EndpointSliceKind in
// group, for an add-on that does not ship one of its own. Its status has the
// shape kcp reads an endpoint list in, an APIExportEndpointSlice's.
func EndpointSliceCRD(group, version string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata":   map[string]any{"name": EndpointSliceResource + "." + group},
		"spec": map[string]any{
			"group": group,
			"names": map[string]any{
				"kind": EndpointSliceKind, "listKind": EndpointSliceKind + "List",
				"plural": EndpointSliceResource, "singular": "endpointslice",
			},
			"scope": "Cluster",
			"versions": []any{map[string]any{
				"name": version, "served": true, "storage": true,
				"subresources": map[string]any{"status": map[string]any{}},
				"schema": map[string]any{"openAPIV3Schema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"status": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"endpoints": map[string]any{
									"type": "array",
									"items": map[string]any{
										"type":     "object",
										"required": []any{"url"},
										"properties": map[string]any{
											"url": map[string]any{"type": "string"},
											"shards": map[string]any{
												"type":                                 "object",
												"x-kubernetes-preserve-unknown-fields": true,
											},
										},
									},
								},
							},
						},
					},
				}},
			}},
		},
	}}
}

// PublishEndpoint writes the EndpointSlice name of group and version, saying
// kcp reaches the add-on's server at url from every shard. It is the one
// object that says where kcp forwards the verbs of an export that names it.
func PublishEndpoint(ctx context.Context, client dynamic.Interface, group, version, name, url string) error {
	slices := client.Resource(schema.GroupVersionResource{Group: group, Version: version, Resource: EndpointSliceResource})
	slice, err := slices.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		slice, err = slices.Create(ctx, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": group + "/" + version,
			"kind":       EndpointSliceKind,
			"metadata":   map[string]any{"name": name},
		}}, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("EndpointSlice %s: %w", name, err)
	}
	endpoints := []any{map[string]any{
		"url":    url,
		"shards": map[string]any{"matchAll": true},
	}}
	if current, _, _ := unstructured.NestedSlice(slice.Object, "status", "endpoints"); len(current) == 1 {
		if entry, ok := current[0].(map[string]any); ok && entry["url"] == url {
			return nil
		}
	}
	slice.Object["status"] = map[string]any{"endpoints": endpoints}
	if _, err := slices.UpdateStatus(ctx, slice, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("EndpointSlice %s status: %w", name, err)
	}
	return nil
}
