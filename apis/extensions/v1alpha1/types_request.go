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

// The add-on's server identity. With every add-on workspace of an
// organization the hub keeps an identity for the add-on's server: the
// ServiceAccount ServerServiceAccount of the add-on workspace's default
// namespace, holding the authors' role there (railgrid:tenant-admin), and a
// kubeconfig for it, addressed at kcp's public address and the add-on
// workspace's logical cluster. The kubeconfig is in the add-on workspace, in
// the Secret ServerKubeconfigSecret of its default namespace, under
// ServerKubeconfigKey.
//
// A Request with spec.server names a team workspace of the organization the
// server runs in. The hub copies the kubeconfig there, into the Secret
// ServerKubeconfigSecretName(<request>) of its default namespace, under
// ServerKubeconfigKey, labelled with ServerKubeconfigLabels(<request>): it
// keeps it current, removes it when the request is deleted, and removes it
// when the request's creator no longer administers that workspace.
const (
	// ServerServiceAccount is the ServiceAccount the add-on's server runs as,
	// in the default namespace of the add-on workspace.
	ServerServiceAccount = "railgrid-addon-server"
	// ServerKubeconfigSecret is the Secret, in the default namespace of the
	// add-on workspace, holding the server's kubeconfig.
	ServerKubeconfigSecret = "railgrid-addon-server-kubeconfig"
	// ServerKubeconfigNamespace is the namespace the kubeconfig Secrets are
	// in, in the add-on workspace and in the server's workspace.
	ServerKubeconfigNamespace = "default"
	// ServerKubeconfigKey is the key of the kubeconfig in its Secrets.
	ServerKubeconfigKey = "kubeconfig"
	// ServerKubeconfigShardsCluster names a second cluster of the server's
	// kubeconfig, besides its current context. Its certificate authority is
	// the one kcp's shards serve with. The current context reaches kcp at its
	// public address, verified against the system roots. The APIExport's
	// endpoint slice names each shard by its own address instead, and the
	// server watches those directly: one shard's virtual workspace serves
	// only the workspaces on that shard. Absent, the endpoint URLs are
	// verified like the current context.
	ServerKubeconfigShardsCluster = "kcp-shards"
	// ServerKubeconfigLabel marks a copy of a server's kubeconfig the hub
	// wrote into a team workspace. AddonLabel names the add-on.
	ServerKubeconfigLabel = "extensions.railgrid.ai/server-kubeconfig"
	// ServerKubeconfigOwnerLabel and ServerKubeconfigOwner make the copy one
	// the infrastructure add-on reads: its export's claim on Secrets reaches
	// only those labelled railgrid.ai/owner: infrastructure, and an Instance
	// of it is what runs the server.
	ServerKubeconfigOwnerLabel = "railgrid.ai/owner"
	ServerKubeconfigOwner      = "infrastructure"
)

// ServerKubeconfigSecretName is the Secret, in the default namespace of the
// team workspace spec.server names, holding a copy of the server's
// kubeconfig of the add-on request.
func ServerKubeconfigSecretName(request string) string {
	return request + "-server-kubeconfig"
}

// ServerKubeconfigLabels are the labels of that Secret.
func ServerKubeconfigLabels(request string) map[string]string {
	return map[string]string{
		AddonLabel:                 request,
		ServerKubeconfigLabel:      "true",
		ServerKubeconfigOwnerLabel: ServerKubeconfigOwner,
	}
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
	// Server says where the add-on's server runs, for the hub to hand it its
	// kubeconfig there. Only set when the request is created.
	// +optional
	Server *RequestServer `json:"server,omitempty"`
}

// RequestServer is where an add-on's server runs.
type RequestServer struct {
	// Workspace is the metadata.name of a team workspace of the request's
	// organization. Whoever creates the request must administer it.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Workspace string `json:"workspace"`
}

// RequestServerStatus is how far handing the server its kubeconfig got.
type RequestServerStatus struct {
	// SecretName names the Secret, in the default namespace of the workspace
	// spec.server names, holding the server's kubeconfig under the key
	// "kubeconfig". Empty while there is none.
	// +optional
	SecretName string `json:"secretName,omitempty"`
	// Message says why there is none.
	// +optional
	Message string `json:"message,omitempty"`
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
	// Server is where the server's kubeconfig is, for a request with
	// spec.server, once the hub has looked at it.
	// +optional
	Server *RequestServerStatus `json:"server,omitempty"`
}
