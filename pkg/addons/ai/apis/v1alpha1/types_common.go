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

// SecretKeyRef names one entry of a Secret in namespace "default" of the
// workspace. The Secret must carry the label railgrid.ai/owner: ai, or the
// add-on cannot see it.
type SecretKeyRef struct {
	// Name is the Secret's name.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Key is the entry of the Secret holding the credential. Empty is the
	// kind's default for its type.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key,omitempty"`
}

// LocalObjectReference names an object of this group in the same workspace.
type LocalObjectReference struct {
	// Name is the object's name.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// ConditionReady is the condition every reconciled kind of this group
// carries: whether the object can be used as it stands.
const ConditionReady = "Ready"

// Condition reasons.
const (
	ReasonReady = "Ready"
	// ReasonSecretUnresolved: the Secret is not there, or not visible to the
	// add-on (it lacks the owner label).
	ReasonSecretUnresolved = "SecretUnresolved"
	// ReasonSecretIncomplete: the Secret is there, its entry is missing or not
	// in the shape the type needs.
	ReasonSecretIncomplete = "SecretIncomplete"
	// ReasonProbeFailed: the provider did not answer the model listing.
	ReasonProbeFailed = "ProbeFailed"
	// ReasonAllowanceSpent: the provider refused the model listing with 402
	// Payment Required; the credential is valid but its allowance or credit
	// is used up.
	ReasonAllowanceSpent = "AllowanceSpent"
	// ReasonProviderNotFound: a Model names a ModelProvider that is not there.
	ReasonProviderNotFound = "ProviderNotFound"
	// ReasonProviderNotReady: a Model's ModelProvider is not Ready.
	ReasonProviderNotReady = "ProviderNotReady"
	// ReasonModelNotServed: the provider does not list the Model's id.
	ReasonModelNotServed = "ModelNotServed"
	// ReasonInvalidSpec: the spec cannot work as written.
	ReasonInvalidSpec = "InvalidSpec"
	// ReasonAuthorizationRequired: an OAuth connection has no token yet and
	// needs someone to complete sign-in.
	ReasonAuthorizationRequired = "AuthorizationRequired"
	// ReasonTokenExpired: an OAuth access token expired and could not be
	// refreshed yet.
	ReasonTokenExpired = "TokenExpired"
	// ReasonRefreshFailed: the OAuth server permanently rejected a refresh
	// token; someone must sign in again.
	ReasonRefreshFailed = "RefreshFailed"
	// ReasonHeaderSecretMissing: a header referencing secretKey has no entry in
	// spec.secretRef.
	ReasonHeaderSecretMissing = "HeaderSecretMissing"
)
