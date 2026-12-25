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
	// APIExport and its Addon. It is asked for and removed through a Request
	// in the extensions API, not here.
	WorkspaceTypeAddon = "Addon"
)

// Workspace phases.
const (
	WorkspacePhaseProvisioning = "Provisioning"
	WorkspacePhaseReady        = "Ready"
	// WorkspacePhaseFailed is a workspace kcp refused, saying why in
	// status.message. It is not retried: it is deleted and asked for again.
	WorkspacePhaseFailed = "Failed"
)

const (
	// WorkspaceFinalizer holds a Workspace until its kcp workspace is gone.
	// It is added before that workspace is created.
	WorkspaceFinalizer = "tenants.railgrid.ai/workspace"

	// WorkspaceConditionCreatorAdmitted records that the Workspace's creator
	// was made its admin. It happens once: a creator removed later is not
	// added back.
	WorkspaceConditionCreatorAdmitted = "CreatorAdmitted"

	// WorkspaceConditionAddonServerKubeconfig records, on an add-on
	// workspace with spec.addonServer, whether the kubeconfig of the
	// add-on's server is in the workspace that names: True with the Secret's
	// name as the message, False with why not.
	WorkspaceConditionAddonServerKubeconfig = "AddonServerKubeconfig"
)

// +genclient
// +genclient:nonNamespaced
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Organization",type="string",JSONPath=".spec.organization"
// +kubebuilder:printcolumn:name="DisplayName",type="string",JSONPath=".spec.displayName"
// +kubebuilder:printcolumn:name="Type",type="string",JSONPath=".spec.type"
// +kubebuilder:printcolumn:name="Phase",type="string",JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Workspace is a workspace inside an Organization. It is stored in
// root:railgrid:system:tenants, owned by its Organization, and is the record
// of the kcp Workspace the hub keeps for it at
// root:railgrid:tenants:{organization}:{name} (an add-on workspace under the
// Organization's add-ons workspace): creating one provisions that workspace,
// deleting one removes it. metadata.name is the workspace UUID, or for an
// add-on workspace "addon-" and a UUID.
//
// The tenancy virtual workspace serves it to tenants per Organization, and the
// extensions virtual workspace serves an add-on workspace as a Request.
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
	// +optional
	Type string `json:"type,omitempty"`
	// Organization is the metadata.name of the Organization the workspace
	// belongs to. Set by the hub.
	// +optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="organization is immutable"
	Organization string `json:"organization,omitempty"`
	// Creator is the metadata.name of the User who asked for the workspace.
	// The hub makes them its admin once. Set by the hub.
	// +optional
	Creator string `json:"creator,omitempty"`
	// AddonServer, on an add-on workspace, is where the add-on's server
	// runs: the hub copies the server's kubeconfig there. Set by the hub
	// from the add-on's Request.
	// +optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="addonServer is immutable"
	AddonServer *WorkspaceAddonServer `json:"addonServer,omitempty"`
	// Navigation customizes how bound add-ons and built-in items are grouped
	// and ordered in the console's workspace navigation. Unset, the console
	// uses its built-in default sections (Work and Workspace) and ordering.
	//
	// +optional
	Navigation *WorkspaceNavigation `json:"navigation,omitempty"`
}

// WorkspaceNavigation stores a workspace's shared sidebar navigation layout.
// Section order is significant, so Sections is intentionally a plain list.
type WorkspaceNavigation struct {
	// Sections are the visible navigation sections in display order.
	//
	// +optional
	// +kubebuilder:validation:MaxItems=24
	Sections []WorkspaceNavSection `json:"sections,omitempty"`
	// Overflow lists item IDs tucked into the More overflow menu, in order.
	//
	// +optional
	// +kubebuilder:validation:MaxItems=64
	Overflow []string `json:"overflow,omitempty"`
}

// WorkspaceNavSection is one named section in a workspace's navigation.
type WorkspaceNavSection struct {
	// ID is the stable identifier for the section (for example "work",
	// "workspace", or a slug generated for a custom section).
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]*$`
	ID string `json:"id"`
	// Label is the display name shown in the navigation sidebar.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=40
	Label string `json:"label"`
	// Items lists the item IDs displayed in this section, in order.
	//
	// +optional
	// +kubebuilder:validation:MaxItems=64
	Items []string `json:"items,omitempty"`
}

// WorkspaceAddonServer is the team workspace an add-on's server runs in.
type WorkspaceAddonServer struct {
	// Workspace is the metadata.name of a team workspace of the same
	// Organization. The hub writes there only while the add-on workspace's
	// creator administers it.
	Workspace string `json:"workspace"`
}

// WorkspaceStatus is the observed state of a Workspace.
type WorkspaceStatus struct {
	// Phase is Provisioning, Ready or Failed. A workspace being deleted is
	// not served.
	// +optional
	Phase string `json:"phase,omitempty"`
	// Message says why a workspace Failed, or what provisioning waits on.
	// +optional
	Message string `json:"message,omitempty"`
	// ClusterName is the kcp logical cluster backing the workspace: its
	// contents are reached at /clusters/<clusterName> on kcp's address. Empty
	// until the workspace is Ready.
	// +optional
	ClusterName string `json:"clusterName,omitempty"`
	// Conditions describe the current state.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}
