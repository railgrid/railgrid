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

// ConditionReady is True once the add-on has planned the Rota's shifts for
// its current spec.
const ConditionReady = "Ready"

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=rotas,scope=Cluster
// +kubebuilder:printcolumn:name="Members",type="integer",JSONPath=".status.members"
// +kubebuilder:printcolumn:name="Shifts",type="integer",JSONPath=".status.shifts"
// +kubebuilder:printcolumn:name="Until",type="string",JSONPath=".status.until"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// Rota is an on-call rota: who takes turns, from when, in shifts of how
// long, for how many weeks. The rota is this object, in kcp: what users
// manage. Its shifts are rows of the add-on's database, which the add-on's
// reconciler plans from the spec; the add-on's backend answers who is on
// call, across every Rota of the workspace.
type Rota struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              RotaSpec   `json:"spec,omitempty"`
	Status            RotaStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// RotaList is a list of Rotas.
type RotaList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Rota `json:"items"`
}

// RotaSpec is the rota.
type RotaSpec struct {
	// Members take turns, in this order.
	//
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=50
	// +listType=map
	// +listMapKey=name
	Members []RotaMember `json:"members"`
	// Start is when the first shift starts, RFC 3339 (2026-12-07T09:00:00Z).
	//
	// +kubebuilder:validation:Format=date-time
	Start metav1.Time `json:"start"`
	// ShiftHours is how long a shift is.
	//
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=168
	// +kubebuilder:default=24
	// +optional
	ShiftHours int32 `json:"shiftHours,omitempty"`
	// Weeks is how far ahead shifts are planned.
	//
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=12
	// +kubebuilder:default=4
	// +optional
	Weeks int32 `json:"weeks,omitempty"`
}

// RotaMember is one person who takes turns.
type RotaMember struct {
	// Name is who: a name the workspace knows them by.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Name string `json:"name"`
}

// RotaStatus is what the add-on planned.
type RotaStatus struct {
	// ObservedGeneration is the generation the shifts were planned for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Members is how many people take turns.
	// +optional
	Members int32 `json:"members,omitempty"`
	// Shifts is how many shifts are planned.
	// +optional
	Shifts int32 `json:"shifts,omitempty"`
	// Until is when the last planned shift ends.
	// +optional
	Until *metav1.Time `json:"until,omitempty"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}
