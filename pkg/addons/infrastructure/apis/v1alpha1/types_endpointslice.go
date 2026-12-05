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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// EndpointSliceResource is the plural of EndpointSlice.
	EndpointSliceResource = "endpointslices"
	// EndpointSliceKind is what the APIExport's verb entries reference.
	EndpointSliceKind = "EndpointSlice"
)

// EndpointSliceGVR is the kind that says where the add-on's server is.
var EndpointSliceGVR = SchemeGroupVersion.WithResource(EndpointSliceResource)

// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="URL",type="string",JSONPath=".status.endpoints[0].url"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// EndpointSlice says where the infrastructure server is reached. It is not
// exported: it lives in the add-on's own workspace, next to the APIExport, and
// has one reader. Every verb of the export (instances/exec, instances/log,
// ...) and the workspace resources (mcp, ui) are entries whose
// storage.virtual.reference names an EndpointSlice, and kcp forwards a request
// for them to a URL in its status.
//
// `init` writes it; nothing reconciles it.
type EndpointSlice struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Status            EndpointSliceStatus `json:"status,omitempty"`
}

// EndpointSliceStatus has the shape kcp reads an endpoint list in, the same
// as an APIExportEndpointSlice's.
type EndpointSliceStatus struct {
	// endpoints are the addresses kcp forwards the export's verbs to.
	// +optional
	Endpoints []Endpoint `json:"endpoints,omitempty"`
}

// Endpoint is one address of the infrastructure server.
type Endpoint struct {
	// url is the base URL kcp reaches the server at.
	// +kubebuilder:validation:MinLength=1
	URL string `json:"url"`
	// shards says which kcp shards forward to this URL.
	// +optional
	Shards *EndpointShards `json:"shards,omitempty"`
}

// EndpointShards selects kcp shards.
type EndpointShards struct {
	// matchAll makes every shard use the URL: one server for the whole
	// installation.
	// +optional
	MatchAll bool `json:"matchAll,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// EndpointSliceList is a list of EndpointSlices.
type EndpointSliceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []EndpointSlice `json:"items"`
}
