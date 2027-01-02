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
	// StudioName is the singleton's name: one Studio per workspace.
	StudioName = "studio"

	// StudioFinalizer guards the teardown of the services a Studio owns.
	StudioFinalizer = "apps.ai.railgrid.ai/services"

	// SearchInstanceName and BrowserInstanceName are the infrastructure
	// Instances of the shared services. Fixed: there is one of each, and
	// every project addresses it.
	SearchInstanceName  = "apps-search"
	BrowserInstanceName = "apps-browser"

	// StudioConditionDefaultModel says whether the default model names a
	// Model of the workspace.
	StudioConditionDefaultModel = "DefaultModelFound"
)

// Studio service phases.
const (
	StudioServiceReady    = "Ready"
	StudioServicePending  = "Pending"
	StudioServiceDisabled = "Disabled"
)

// Studio is the workspace's shared project services, which every project
// uses rather than running its own: web search (one searxng for the
// workspace, a search index has no per-project state) and a headless browser
// for inspecting previews. Both are infrastructure Instances the Studio owns:
// deleting the Studio, or disabling a service, deletes them. It also names
// the model a project's assistant uses unless told otherwise.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories=railgrid
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
type Studio struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   StudioSpec   `json:"spec,omitempty"`
	Status StudioStatus `json:"status,omitempty"`
}

// StudioSpec is the workspace's choice of services and model.
type StudioSpec struct {
	// Search is the shared web-search backend.
	// +optional
	Search StudioService `json:"search,omitempty"`

	// Browser is the shared headless browser previews are inspected with.
	// +optional
	Browser StudioService `json:"browser,omitempty"`

	// DefaultModel names the ai.railgrid.ai Model a project's assistant uses
	// when a request names none.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	DefaultModel string `json:"defaultModel,omitempty"`
}

// StudioService is one shared service. Its zero value is the intended
// configuration, on and small: an assistant that cannot look anything up or
// see its preview sends the user off to do it.
type StudioService struct {
	// Disabled turns the service off for every project of the workspace.
	// +optional
	Disabled bool `json:"disabled,omitempty"`

	// Size is the Instance's size input.
	// +optional
	// +kubebuilder:validation:Enum=small;medium;large
	Size string `json:"size,omitempty"`
}

// StudioStatus is what the add-on observed.
type StudioStatus struct {
	// Phase is Ready when every service that is on is Ready.
	// +optional
	Phase string `json:"phase,omitempty"`

	// Search is the shared search backend.
	// +optional
	Search *StudioServiceStatus `json:"search,omitempty"`

	// Browser is the shared headless browser.
	// +optional
	Browser *StudioServiceStatus `json:"browser,omitempty"`

	// UpdatedAt is the last change the reconciler made here.
	// +optional
	UpdatedAt *metav1.Time `json:"updatedAt,omitempty"`

	// Conditions are what the reconciler asserts and no schema can: whether
	// the default model exists (StudioConditionDefaultModel).
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// StudioServiceStatus is one shared service as observed.
type StudioServiceStatus struct {
	// Instance is the infrastructure Instance behind it.
	// +optional
	Instance string `json:"instance,omitempty"`

	// Phase is Ready, Pending or Disabled.
	// +optional
	Phase string `json:"phase,omitempty"`

	// Reason says why it is not Ready.
	// +optional
	Reason string `json:"reason,omitempty"`
}

// StudioList is a list of Studios.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type StudioList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Studio `json:"items"`
}
