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

// Virtual kinds: one per verb of the API, and one for the workspace's MCP
// endpoint.
//
// A verb is served by the add-on's own server; kcp forwards it as the
// APIExport entry "<resource>/<verb>", to the address in the add-on's
// EndpointSlice. Every such entry has to name an APIResourceSchema whose name
// ends in ".<verb>.<group>". These types are that schema. Nothing is stored
// under them. The "mcp" resource is forwarded the same way, as a resource of
// the workspace rather than of one object.

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// ProxyRequest is the payload of the "proxy" custom subresource on kubernetesclusters, linuxservers.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=proxy,scope=Cluster
type ProxyRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body's "input" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// ProxyResponse is what the "proxy" verb answers with.
type ProxyResponse struct {
	// Result is the response's "result" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// AgentCredentialRequest is the payload of the "agent-credential" custom subresource on kubernetesclusters, linuxservers.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=agent-credential,scope=Cluster
type AgentCredentialRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body's "input" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// AgentCredentialResponse is what the "agent-credential" verb answers with.
type AgentCredentialResponse struct {
	// Result is the response's "result" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// K8sRequest is the payload of the "k8s" custom subresource on kubernetesclusters, linuxservers.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=k8s,scope=Cluster
type K8sRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body's "input" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// K8sResponse is what the "k8s" verb answers with.
type K8sResponse struct {
	// Result is the response's "result" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// UIRequest is the kind of the "ui" resource: the add-on's micro-frontend,
// each object one of its files (main.js). The add-on's server answers a GET
// with the file; the console reads it through kcp from the add-on's own
// workspace, which binds the export for that.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=ui,scope=Cluster
type UIRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
}

// McpRequest is the payload of the "mcp" resource: the workspace's MCP
// endpoint, which serves the tools of every edge in it. Unlike the other kinds
// here it is a resource of the workspace, not a subresource of an edge.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=mcp,scope=Cluster
type McpRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body's "input" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// McpResponse is what the "mcp" verb answers with.
type McpResponse struct {
	// Result is the response's "result" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// SshRequest is the payload of the "ssh" custom subresource on kubernetesclusters, linuxservers.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=ssh,scope=Cluster
type SshRequest struct { //nolint:staticcheck // the kind kcp serves for the "ssh" verb is named after it
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body's "input" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// SshResponse is what the "ssh" verb answers with.
type SshResponse struct { //nolint:staticcheck // named after the "ssh" verb, as its request kind is
	// Result is the response's "result" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// SshCredentialsRequest is the payload of the "ssh-credentials" custom subresource on linuxservers.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=ssh-credentials,scope=Cluster
type SshCredentialsRequest struct { //nolint:staticcheck // as SshRequest
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body's "input" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// SshCredentialsResponse is what the "ssh-credentials" verb answers with.
type SshCredentialsResponse struct { //nolint:staticcheck // named after the "ssh-credentials" verb, as its request kind is
	// Result is the response's "result" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// HarnessRequest is the payload of the "harness" custom subresource on
// linuxservers: the runner of one harness on the machine, reached through the
// edge's tunnel. Its body is runner/v1's.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=harness,scope=Cluster
type HarnessRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body's "input" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// HarnessResponse is what the "harness" verb answers with.
type HarnessResponse struct {
	// Result is the response's "result" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(SchemeGroupVersion,
			&ProxyRequest{},
			&AgentCredentialRequest{},
			&K8sRequest{},
			&UIRequest{},
			&McpRequest{},
			&SshRequest{},
			&SshCredentialsRequest{},
			&HarnessRequest{},
		)
		return nil
	})
}
