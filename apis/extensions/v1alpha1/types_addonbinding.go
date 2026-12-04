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

// AddonBinding phases.
const (
	AddonBindingPhaseBinding = "Binding"
	AddonBindingPhaseBound   = "Bound"
)

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// AddonBinding is one workspace's use of an add-on, as tenants see it
// through the extensions virtual workspace. It is never stored: creating one
// writes the kcp APIBinding to the add-on's APIExport into the workspace,
// deleting it removes that binding. metadata.name is the Addon's name.
type AddonBinding struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Status AddonBindingStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// AddonBindingList is a list of AddonBindings.
type AddonBindingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AddonBinding `json:"items"`
}

// AddonBindingStatus is the observed state of an AddonBinding.
type AddonBindingStatus struct {
	// Phase is Binding until kcp serves the add-on's API in the workspace,
	// then Bound.
	Phase string `json:"phase,omitempty"`
	// Export is the APIExport the workspace is bound to.
	Export string `json:"export,omitempty"`
}
