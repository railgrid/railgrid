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

// ToolConnectionType is the kind of tool source.
//
// +kubebuilder:validation:Enum=mcp;http;github;websearch
type ToolConnectionType string

const (
	// ToolConnectionMCP is an MCP server at spec.url.
	ToolConnectionMCP ToolConnectionType = "mcp"
	// ToolConnectionHTTP is an HTTP API at spec.url.
	ToolConnectionHTTP ToolConnectionType = "http"
	// ToolConnectionGitHub is GitHub, as the account of the token in
	// spec.secretRef.
	ToolConnectionGitHub ToolConnectionType = "github"
	// ToolConnectionWebSearch is web search: a search API, its key in
	// spec.secretRef, or a self-hosted one at spec.url.
	ToolConnectionWebSearch ToolConnectionType = "websearch"
)

// SecretKeyToken is the Secret entry a ToolConnection reads when
// spec.secretRef.key is empty.
const SecretKeyToken = "token"

// ToolConnection is an external tool source an assistant may be granted: an
// MCP server, an HTTP API, GitHub or web search, and the Secret holding its
// credential when it needs one. The reconciler says whether it is usable as
// written; it does not call the source.
//
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories=railgrid,shortName=toolconn
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.spec.url`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type ToolConnection struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ToolConnectionSpec   `json:"spec"`
	Status ToolConnectionStatus `json:"status,omitempty"`
}

// ToolConnectionSpec is the source and its credential.
//
// +kubebuilder:validation:XValidation:rule="!(self.type in ['mcp', 'http']) || (has(self.url) && size(self.url) > 0)",message="spec.url is required for an mcp or http connection"
// +kubebuilder:validation:XValidation:rule="self.type != 'github' || has(self.secretRef)",message="a github connection needs spec.secretRef"
type ToolConnectionSpec struct {
	// Type is the kind of tool source.
	// +required
	Type ToolConnectionType `json:"type"`

	// DisplayName is how the connection is shown. Empty shows the name.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// URL is the endpoint of an mcp or http connection, or of a self-hosted
	// web search.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^(https?://[^\s]+)?$`
	URL string `json:"url,omitempty"`

	// SecretRef is the Secret entry holding the credential; the key defaults
	// to token. Optional: an mcp or http endpoint may need none.
	// +optional
	SecretRef *SecretKeyRef `json:"secretRef,omitempty"`
}

// SecretKey is the Secret entry the credential is read from, or "" when the
// connection has no Secret.
func (s ToolConnectionSpec) SecretKey() string {
	switch {
	case s.SecretRef == nil:
		return ""
	case s.SecretRef.Key != "":
		return s.SecretRef.Key
	}
	return SecretKeyToken
}

// ToolConnectionStatus is what the reconciler last observed.
type ToolConnectionStatus struct {
	// ObservedGeneration is the generation the status was computed from.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions carries Ready: the spec is complete and its Secret, if it
	// names one, holds the credential.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ToolConnectionList is a list of ToolConnections.
//
// +kubebuilder:object:root=true
type ToolConnectionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ToolConnection `json:"items"`
}
