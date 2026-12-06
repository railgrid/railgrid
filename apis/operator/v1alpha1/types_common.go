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

const (
	// ConditionReady is the aggregate condition of every kind in this group:
	// True once every other condition of the object is True for its current
	// generation.
	ConditionReady = "Ready"

	// ReasonNotImplemented marks a condition whose reconciler does not exist
	// yet.
	ReasonNotImplemented = "NotImplemented"

	// Finalizer holds an object of this group until the operator has undone
	// what an owner reference cannot undo: what it did in kcp or in another
	// cluster for a PlatformAddon or a PlatformService, and, for a Platform
	// or a RuntimeCluster, until no object of the namespace depends on it.
	Finalizer = GroupName + "/cleanup"
)

// SecretKeyReference names one key of a Secret in the namespace of the object
// that carries the reference.
type SecretKeyReference struct {
	// Name is the Secret's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Key is the key in the Secret's data.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key"`
}

// LocalObjectReference names an object in the namespace of the object that
// carries the reference.
type LocalObjectReference struct {
	// Name is the object's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}
