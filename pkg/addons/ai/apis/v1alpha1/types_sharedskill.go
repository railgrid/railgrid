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

// SkillDefault says whether a SharedSkill is on in a workspace that has not
// said otherwise in its SkillSettings.
// +kubebuilder:validation:Enum=Enabled;Disabled
type SkillDefault string

const (
	// SkillDefaultEnabled: on unless the workspace turns it off.
	SkillDefaultEnabled SkillDefault = "Enabled"
	// SkillDefaultDisabled: off unless the workspace turns it on.
	SkillDefaultDisabled SkillDefault = "Disabled"
)

// SharedSkill is a skill of the platform: a SKILL.md document and the files it
// refers to, kept in the ai add-on's own workspace and read, read-only, by
// every workspace that binds the add-on (through kcp's cache). `ai init`
// seeds the ones the add-on ships; an operator adds or changes one there.
// Nothing reconciles it.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:scope=Cluster,categories=railgrid
// +kubebuilder:printcolumn:name="Default",type=string,JSONPath=`.spec.default`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type SharedSkill struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec SharedSkillSpec `json:"spec"`
}

// SharedSkillSpec is the document, its files, and whether it is on by default.
type SharedSkillSpec struct {
	// Document is the SKILL.md: name, description and tags frontmatter, then
	// the instructions.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32768
	Document string `json:"document"`

	// Resources are the files the document refers to, by path relative to it.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Resources []SkillResource `json:"resources,omitempty"`

	// Default says whether the skill is on in a workspace whose SkillSettings
	// do not name it.
	// +optional
	// +kubebuilder:default=Enabled
	Default SkillDefault `json:"default,omitempty"`
}

// SharedSkillList is a list of SharedSkills.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type SharedSkillList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []SharedSkill `json:"items"`
}

// SkillSettingsName is the name of a workspace's one SkillSettings.
const SkillSettingsName = "default"

// SkillSettings is which skills a workspace has turned on or off, against
// each one's default: a platform skill follows its SharedSkill's
// spec.default, an add-on's and the workspace's own are on. There is one per
// workspace, named "default"; without it nothing is overridden.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:scope=Cluster,categories=railgrid
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'default'",message="a workspace has one SkillSettings, named default"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type SkillSettings struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +optional
	Spec SkillSettingsSpec `json:"spec,omitempty"`
}

// SkillSettingsSpec is the workspace's overrides.
type SkillSettingsSpec struct {
	// Overrides turn single skills on or off, by qualified id. One wins over
	// the skill's default; removing it returns the skill to its default.
	// +optional
	// +listType=map
	// +listMapKey=id
	// +kubebuilder:validation:MaxItems=512
	Overrides []SkillOverride `json:"overrides,omitempty"`
}

// SkillOverride turns one skill on or off.
type SkillOverride struct {
	// ID is the skill's qualified id, as the catalog lists it:
	// "system:<name>" for a platform skill, "workspace:<name>" for one of the
	// workspace's own, and an add-on's as its add-on qualifies it.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	ID string `json:"id"`

	// Enabled says whether the skill is on.
	// +required
	Enabled bool `json:"enabled"`
}

// SkillSettingsList is a list of SkillSettings.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type SkillSettingsList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []SkillSettings `json:"items"`
}
