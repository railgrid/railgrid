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
	// SystemWorkspaceAnnotation marks a kcp Workspace under
	// root:railgrid:system:services as created for a SystemWorkspace; its
	// value is the SystemWorkspace's name. The hub only provisions into, and
	// only deletes, workspaces that carry it.
	SystemWorkspaceAnnotation = "management.railgrid.ai/system-workspace"

	// SystemWorkspaceTypeName is the WorkspaceType (in root:railgrid) of the
	// workspaces a SystemWorkspace provisions.
	SystemWorkspaceTypeName = "service"

	// SystemWorkspaceFinalizer holds a SystemWorkspace until its workspace is
	// gone.
	SystemWorkspaceFinalizer = "management.railgrid.ai/system-workspace-cleanup"

	// SystemWorkspaceServiceAccount is the ServiceAccount, in the workspace's
	// default namespace, the minted kubeconfig authenticates as.
	SystemWorkspaceServiceAccount = "service"

	// ConditionReady is True on a SystemWorkspace once its workspace,
	// ServiceAccount and kubeconfig Secret exist.
	ConditionReady = "Ready"
)

// +genclient
// +genclient:nonNamespaced
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=systemworkspaces,singular=systemworkspace,scope=Cluster,shortName=sysws
// +kubebuilder:printcolumn:name="Workspace",type=string,JSONPath=".status.workspacePath"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type==\"Ready\")].status"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// SystemWorkspace is the kcp-side home of a platform service that is not an
// add-on: the workspace root:railgrid:system:services:<name>, a "service"
// ServiceAccount that administers it, and a kubeconfig for that account in a
// Secret next to this object.
//
// Such a service reaches team workspaces through a WorkspaceSeed, not through
// the add-on catalog: it has no Addon, nobody binds it, and its workspace is
// outside root:railgrid:system:addons. Its APIExports, schemas and
// configuration are its installer's, run with the minted kubeconfig.
//
// A workspace of the requested name that this object did not create is left
// alone and reported.
//
// Deleting a SystemWorkspace deletes the workspace and every APIExport in it:
// team workspaces a WorkspaceSeed bound to them lose the API and its objects.
// The management API refuses the delete while a seed references the workspace.
type SystemWorkspace struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   SystemWorkspaceSpec   `json:"spec,omitempty"`
	Status SystemWorkspaceStatus `json:"status,omitempty"`
}

// SystemWorkspaceSpec is the workspace a manager asks for. Its name
// (metadata.name) is the last segment of the workspace's path.
type SystemWorkspaceSpec struct {
	// DisplayName is shown in the management console.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// ServerURLOverride is the kcp address written into the minted
	// kubeconfig. Unset, it is the platform's public address; a service that
	// runs next to kcp sets the address it reaches kcp by, and the kubeconfig
	// then carries the certificate authority the hub verifies kcp against.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^https?://[^/?#]+$`
	ServerURLOverride string `json:"serverURLOverride,omitempty"`
}

// SecretKeyReference locates a key of a Secret in the workspace that holds
// the object naming it.
type SecretKeyReference struct {
	// Namespace of the Secret.
	Namespace string `json:"namespace"`
	// Name of the Secret.
	Name string `json:"name"`
	// Key holding the value.
	Key string `json:"key"`
}

// SystemWorkspaceStatus is what the hub observed.
type SystemWorkspaceStatus struct {
	// WorkspacePath is the path of the provisioned workspace, for example
	// root:railgrid:system:services:switchboard. It is what a WorkspaceSeed
	// names as the path of the service's exports.
	//
	// +optional
	WorkspacePath string `json:"workspacePath,omitempty"`

	// WorkspaceCluster is the workspace's logical cluster.
	//
	// +optional
	WorkspaceCluster string `json:"workspaceCluster,omitempty"`

	// SecretRef is the Secret holding the kubeconfig.
	//
	// +optional
	SecretRef *SecretKeyReference `json:"secretRef,omitempty"`

	// Conditions describe the SystemWorkspace: Ready.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// SystemWorkspaceList is a list of SystemWorkspaces.
type SystemWorkspaceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []SystemWorkspace `json:"items"`
}
