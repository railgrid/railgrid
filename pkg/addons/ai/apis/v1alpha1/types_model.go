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

// Model is one model of a ModelProvider: what an agent or an app selects, and
// the unit of permission. Granting someone a Model is granting them that
// model on that provider's key, without the key.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories=railgrid
// +kubebuilder:printcolumn:name="Provider",type=string,JSONPath=`.spec.providerRef.name`
// +kubebuilder:printcolumn:name="Model",type=string,JSONPath=`.spec.model`
// +kubebuilder:printcolumn:name="Default",type=string,JSONPath=`.status.conditions[?(@.type=="Default")].status`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type Model struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelSpec   `json:"spec"`
	Status ModelStatus `json:"status,omitempty"`
}

// ModelSpec is the provider and the model id sent to it.
type ModelSpec struct {
	// ProviderRef names the ModelProvider serving the model.
	// +required
	ProviderRef LocalObjectReference `json:"providerRef"`

	// Model is the id sent to the provider, e.g. gpt-5.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Model string `json:"model"`

	// DisplayName is how the model is shown. Empty shows the name.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// ReasoningEffort is sent with every request, e.g. low, medium or high.
	// Empty is the provider's default. What a model accepts is the model's.
	// +optional
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^$|^[a-z][a-z0-9_-]*$`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`

	// Default makes this the workspace's model where nothing names one. Of
	// several Models marked default the oldest is honoured; each one's Default
	// condition says whether it is the one.
	// +optional
	Default bool `json:"default,omitempty"`

	// Wire is how the model is called: chat (Chat Completions, or the
	// provider's OpenAI-compatible endpoint), responses (OpenAI's Responses
	// API) or messages (Anthropic's native Messages API). Empty is the
	// provider type's: responses for openai, messages for anthropic, chat for
	// the rest. Meaningless for a coding-harness credential.
	// +optional
	Wire ModelWire `json:"wire,omitempty"`

	// ContextWindow is how many tokens the model reads at once. When unset,
	// resolve.Model applies a built-in default for recognized model families
	// and leaves unrecognized models at 0 so the runtime uses its fallback.
	// +optional
	// +kubebuilder:validation:Minimum=1
	ContextWindow int64 `json:"contextWindow,omitempty"`

	// MaxOutputTokens is the most tokens the model writes in one answer.
	// Unset is unknown.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxOutputTokens int64 `json:"maxOutputTokens,omitempty"`

	// Price is what the model costs. Unset is unknown: there is no catalog
	// to fall back to.
	// +optional
	Price *ModelPrice `json:"price,omitempty"`
}

// ModelWire is the API a model is called through.
//
// +kubebuilder:validation:Enum=chat;responses;messages
type ModelWire string

const (
	ModelWireChat      ModelWire = "chat"
	ModelWireResponses ModelWire = "responses"
	ModelWireMessages  ModelWire = "messages"
)

// DefaultWire is the wire a model of a provider type is called through when
// its Model names none, or "" for a coding-harness credential, which is not
// called at all.
func (t ModelProviderType) DefaultWire() ModelWire {
	switch {
	case t.Harness():
		return ""
	case t == ModelProviderOpenAI:
		return ModelWireResponses
	case t == ModelProviderAnthropic:
		return ModelWireMessages
	}
	return ModelWireChat
}

// ModelPrice is a model's price in US dollars per million tokens, as decimal
// strings ("2.50"). Either unset is unknown.
type ModelPrice struct {
	// InputPerMillion is the price of a million tokens read.
	// +optional
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?$`
	InputPerMillion string `json:"inputPerMillion,omitempty"`
	// OutputPerMillion is the price of a million tokens written.
	// +optional
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?$`
	OutputPerMillion string `json:"outputPerMillion,omitempty"`
}

// ModelStatus is what the reconciler last observed.
type ModelStatus struct {
	// ObservedGeneration is the generation the status was computed from.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions carries Ready (the provider is there and Ready, and serves
	// the model id) and, for a Model marked default, Default (whether it is
	// the workspace's default, and if not, which one is).
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ConditionDefault is a Model marked default: True for the one the workspace
// honours, False for the others, naming it.
const ConditionDefault = "Default"

// ReasonDefaultOverridden is a Model marked default that is not the one
// honoured: an older one is.
const ReasonDefaultOverridden = "DefaultOverridden"

// ModelList is a list of Models.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ModelList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Model `json:"items"`
}
