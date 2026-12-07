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

// Request phases.
const (
	RequestPhaseProvisioning = "Provisioning"
	RequestPhaseReady        = "Ready"
	RequestPhaseFailed       = "Failed"
)

// +genclient
// +genclient:nonNamespaced
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="DisplayName",type="string",JSONPath=".spec.displayName"
// +kubebuilder:printcolumn:name="Phase",type="string",JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Request asks for an add-on workspace in an organization. It is never
// stored: the extensions virtual workspace serves the add-on workspace's
// stored tenancy Workspace (of type Addon) as its Request. Creating one stores
// that Workspace, and the hub provisions the add-on workspace and its Addon;
// deleting one removes them.
//
// metadata.name is assigned by the hub and is also the name of the add-on
// workspace and of the Addon inside it.
type Request struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              RequestSpec   `json:"spec,omitempty"`
	Status            RequestStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// RequestList is a list of Requests.
type RequestList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Request `json:"items"`
}

// RequestSpec is what was asked for.
type RequestSpec struct {
	// DisplayName names the add-on workspace and seeds the Addon's own
	// display name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName"`
}

// RequestStatus is how far the request got.
type RequestStatus struct {
	// Phase is Provisioning, Ready or Failed.
	// +optional
	Phase string `json:"phase,omitempty"`
	// Message says why a request Failed.
	// +optional
	Message string `json:"message,omitempty"`
	// ClusterName is the kcp logical cluster backing the add-on workspace:
	// its contents are reached at /clusters/<clusterName> on kcp's address.
	// Empty until the request is Ready.
	// +optional
	ClusterName string `json:"clusterName,omitempty"`
}
