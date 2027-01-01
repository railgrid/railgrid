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

// ModelProviderType says what a ModelProvider is and how it is called.
//
// There are two families, and they are not variants of each other:
//
//   - API endpoints: openai-compatible (anything serving OpenAI's API and
//     GET /models), openai, anthropic and google. A base URL and an API key;
//     the add-on asks the endpoint which models it serves.
//   - Coding-harness credentials: claude-code, codex, and antigravity. A
//     subscription login, API key, or GCP ADC a coding harness on an edge
//     machine runs as. There is no endpoint to ask, so the add-on checks only
//     that the Secret holds one in the right shape (or, for antigravity with
//     authMode=host, that no Secret is needed).
//
// +kubebuilder:validation:Enum=openai-compatible;openai;anthropic;google;claude-code;codex;antigravity
type ModelProviderType string

const (
	ModelProviderOpenAICompatible ModelProviderType = "openai-compatible"
	ModelProviderOpenAI           ModelProviderType = "openai"
	ModelProviderAnthropic        ModelProviderType = "anthropic"
	ModelProviderGoogle           ModelProviderType = "google"
	// ModelProviderClaudeCode is a Claude Code login: the Secret entry
	// oauthToken (a `claude setup-token` value, the default) or apiKey (an
	// Anthropic API key). Which entry it is says how the harness is given it.
	ModelProviderClaudeCode ModelProviderType = "claude-code"
	// ModelProviderCodex is a Codex login: the Secret entry auth.json, Codex's
	// login session file.
	ModelProviderCodex ModelProviderType = "codex"
	// ModelProviderAntigravity is an Antigravity CLI ACP harness provider:
	// Secret entry apiKey (default), adc.json (GCP Application Default
	// Credentials), or authMode=host (edge-managed login on opted-in edges).
	ModelProviderAntigravity ModelProviderType = "antigravity"
)

// ModelProviderAuthMode selects how a harness ModelProvider authenticates.
//
// +kubebuilder:validation:Enum=secret;host
type ModelProviderAuthMode string

const (
	// ModelProviderAuthSecret reads credentials from spec.secretRef (default).
	ModelProviderAuthSecret ModelProviderAuthMode = "secret"
	// ModelProviderAuthHost uses the edge host account's native CLI login
	// (enabled by default unless disabled in spec.harness.disabledHostAuthHarnesses).
	ModelProviderAuthHost ModelProviderAuthMode = "host"
)

// Secret entries a ModelProvider reads when spec.secretRef.key is empty.
const (
	// SecretKeyAPIKey is an API endpoint's key, Claude Code's API key, and
	// Antigravity's default Gemini API key.
	SecretKeyAPIKey = "apiKey"
	// SecretKeyOAuthToken is a Claude Code subscription token.
	SecretKeyOAuthToken = "oauthToken"
	// SecretKeyCodexAuth is a Codex login session file.
	SecretKeyCodexAuth = "auth.json"
	// SecretKeyADC is a Google Cloud Application Default Credentials JSON file.
	SecretKeyADC = "adc.json"
)

// Harness reports whether t is a coding-harness credential rather than an
// API endpoint.
func (t ModelProviderType) Harness() bool {
	return t == ModelProviderClaudeCode || t == ModelProviderCodex || t == ModelProviderAntigravity
}

// DefaultBaseURL is where a type is served when spec.baseURL is empty, or ""
// for a type that has no default (openai-compatible) or no endpoint at all
// (the harness credentials).
func (t ModelProviderType) DefaultBaseURL() string {
	switch t {
	case ModelProviderOpenAI:
		return "https://api.openai.com/v1"
	case ModelProviderAnthropic:
		return "https://api.anthropic.com/v1"
	case ModelProviderGoogle:
		return "https://generativelanguage.googleapis.com"
	}
	return ""
}

// ModelProvider is where models are served and with what key: an endpoint and
// a Secret, or a coding harness's login. Models name one, and the key never
// leaves the Secret: the object is safe to list and show, and its status says
// whether the pair works and which models it serves.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories=railgrid,shortName=mprov
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Base URL",type=string,JSONPath=`.spec.baseURL`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type ModelProvider struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelProviderSpec   `json:"spec"`
	Status ModelProviderStatus `json:"status,omitempty"`
}

// ModelProviderSpec is the endpoint and the credential.
//
// +kubebuilder:validation:XValidation:rule="self.type != 'openai-compatible' || (has(self.baseURL) && size(self.baseURL) > 0)",message="spec.baseURL is required for an openai-compatible provider"
// +kubebuilder:validation:XValidation:rule="!(self.type in ['claude-code', 'codex', 'antigravity']) || !has(self.baseURL) || size(self.baseURL) == 0",message="a coding-harness credential has no baseURL"
// +kubebuilder:validation:XValidation:rule="!has(self.authMode) || self.authMode != 'host' || self.type in ['claude-code', 'codex', 'antigravity']",message="authMode 'host' is only supported for harness providers (claude-code, codex, antigravity)"
// +kubebuilder:validation:XValidation:rule="(has(self.authMode) && self.authMode == 'host') ? !has(self.secretRef) : has(self.secretRef)",message="spec.secretRef is required unless authMode is 'host', and forbidden when authMode is 'host'"
// +kubebuilder:validation:XValidation:rule="self.type != 'claude-code' || !has(self.secretRef) || !has(self.secretRef.key) || self.secretRef.key in ['oauthToken', 'apiKey']",message="a claude-code credential is the Secret entry oauthToken or apiKey"
// +kubebuilder:validation:XValidation:rule="self.type != 'codex' || !has(self.secretRef) || !has(self.secretRef.key) || self.secretRef.key == 'auth.json'",message="a codex credential is the Secret entry auth.json"
// +kubebuilder:validation:XValidation:rule="self.type != 'antigravity' || !has(self.secretRef) || !has(self.secretRef.key) || self.secretRef.key in ['apiKey', 'adc.json']",message="an antigravity Secret credential is the Secret entry apiKey or adc.json"
type ModelProviderSpec struct {
	// Type says what the provider is and how it is called.
	// +required
	Type ModelProviderType `json:"type"`

	// AuthMode selects how a harness ModelProvider authenticates. Empty
	// ("secret") reads credentials from secretRef; "host" uses the edge host
	// account's native CLI login (enabled by default unless disabled in
	// spec.harness.disabledHostAuthHarnesses; claude-code, codex, or
	// antigravity).
	// +optional
	AuthMode ModelProviderAuthMode `json:"authMode,omitempty"`

	// BaseURL is the API root, e.g. https://api.openai.com/v1. Empty is the
	// type's own endpoint; an openai-compatible provider has none and needs
	// one, a coding-harness credential has none at all.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^(https?://[^\s]+)?$`
	BaseURL string `json:"baseURL,omitempty"`

	// SecretRef is the Secret entry holding the credential. Required unless
	// authMode is "host", and forbidden when authMode is "host". The key
	// defaults to apiKey (and antigravity), oauthToken for claude-code, and
	// auth.json for codex.
	// +optional
	SecretRef *SecretKeyRef `json:"secretRef,omitempty"`
}

// HostAuth reports whether the provider uses an edge-managed host login.
func (s ModelProviderSpec) HostAuth() bool {
	return s.Type.Harness() && s.AuthMode == ModelProviderAuthHost
}

// SecretKey is the Secret entry the credential is read from, or "" for host auth.
func (s ModelProviderSpec) SecretKey() string {
	if s.HostAuth() {
		return ""
	}
	if s.SecretRef != nil && s.SecretRef.Key != "" {
		return s.SecretRef.Key
	}
	switch s.Type {
	case ModelProviderClaudeCode:
		return SecretKeyOAuthToken
	case ModelProviderCodex:
		return SecretKeyCodexAuth
	}
	return SecretKeyAPIKey
}

// Endpoint is the API root the provider is called at: spec.baseURL, else the
// type's default. "" for a coding-harness credential.
func (s ModelProviderSpec) Endpoint() string {
	if s.Type.Harness() {
		return ""
	}
	if s.BaseURL != "" {
		return s.BaseURL
	}
	return s.Type.DefaultBaseURL()
}

// ModelProviderStatus is what the reconciler last observed.
type ModelProviderStatus struct {
	// ObservedGeneration is the generation the status was computed from.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Models are the model ids the provider served at the last successful
	// probe, sorted. A coding harness cannot be asked; for claude-code these
	// are the aliases it accepts. An endpoint that serves more than the bound
	// is cut off there.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=500
	// +kubebuilder:validation:items:MaxLength=253
	Models []string `json:"models,omitempty"`

	// LastProbeTime is when the provider was last asked.
	// +optional
	LastProbeTime *metav1.Time `json:"lastProbeTime,omitempty"`

	// Conditions carries Ready: the Secret resolves and the provider answered
	// with it. A failure's message says what to fix; it never carries the key
	// or what the provider answered.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ModelProviderList is a list of ModelProviders.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ModelProviderList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ModelProvider `json:"items"`
}
