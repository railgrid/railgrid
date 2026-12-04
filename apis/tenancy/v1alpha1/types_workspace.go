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

// Workspace types.
const (
	// WorkspaceTypeTeam is a workspace where tenant work lives.
	WorkspaceTypeTeam = "Team"
	// WorkspaceTypeAddon is an add-on's workspace: it holds the add-on's
	// APIExport and its Addon. It is created and deleted through its Request
	// in the extensions API, not here.
	WorkspaceTypeAddon = "Addon"
)

// Workspace phases.
const (
	WorkspacePhaseProvisioning = "Provisioning"
	WorkspacePhaseReady        = "Ready"
	WorkspacePhaseTerminating  = "Terminating"
)

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Workspace is a workspace inside an Organization, as tenants see it through
// the tenancy virtual workspace. It is never stored: the hub maps it
// onto the kcp Workspace underneath, so kcp's own schema stays out of the
// tenant-facing API. metadata.name is the workspace UUID.
type Workspace struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   WorkspaceSpec   `json:"spec,omitempty"`
	Status WorkspaceStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// WorkspaceList is a list of Workspaces.
type WorkspaceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Workspace `json:"items"`
}

// WorkspaceSpec is the desired state of a Workspace.
type WorkspaceSpec struct {
	// DisplayName is the human-readable name.
	DisplayName string `json:"displayName"`
	// Type is Team or Addon. Set by the hub; a workspace created here is a
	// Team workspace.
	Type string `json:"type,omitempty"`
}

// WorkspaceStatus is the observed state of a Workspace.
type WorkspaceStatus struct {
	// Phase is Provisioning, Ready or Terminating.
	Phase string `json:"phase,omitempty"`
	// ClusterName is the kcp logical cluster backing the workspace: its
	// contents are reached at /clusters/<clusterName> on kcp's address. Empty
	// until the workspace is Ready.
	ClusterName string `json:"clusterName,omitempty"`
}
