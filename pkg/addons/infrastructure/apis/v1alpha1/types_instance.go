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
	"k8s.io/apimachinery/pkg/runtime"
)

// Instance is one provisioned unit of a catalog Template — a deployed
// application, a search backend, a database. It is the ONE tenant-facing
// instance kind of the infrastructure provider: which product an Instance
// is comes from spec.template (data), not from its GroupVersionKind, so
// adding a Template to the catalog never changes the API surface, the
// APIExport's resource list, or any consumer's permission claims.
//
// spec.values carries the template-shaped input, validated by the instance
// controller against Template.spec.schema (structural schema, defaults, and
// CEL rules) rather than by the apiserver — an invalid Instance is admitted
// and reports Ready=False/InvalidValues instead of being rejected at
// admission. The controller materializes the instance as a per-template kro
// CR on the runtime cluster and mirrors that CR's status back here, so
// status carries the platform baseline (phase/message/conditions) plus
// whatever the template's backend projects (url, runtimeNamespace,
// components, outputs, …).
//
// +crd
// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories=railgrid,shortName=inst
// +kubebuilder:printcolumn:name="Template",type=string,JSONPath=`.spec.template`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.status.url`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type Instance struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   InstanceSpec   `json:"spec"`
	Status InstanceStatus `json:"status,omitempty"`
}

// InstanceList is the standard k8s list wrapper.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type InstanceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Instance `json:"items"`
}

// InstanceSpec is the desired state.
type InstanceSpec struct {
	// Template names the catalog Template this instance is provisioned from
	// (Template.metadata.name in the provider workspace, discoverable through
	// the read-only templates catalog). Immutable: changing the product of a
	// live instance would strand the old backend state, so it is a delete +
	// recreate.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec.template is immutable"
	Template string `json:"template"`

	// Values is the template-shaped input — exactly the object
	// Template.spec.schema describes, the same payload that used to be the
	// whole spec of the retired per-template kinds. The platform-reserved
	// fields (railgridMode, railgridActions*, plus controller-stamped fields like
	// expose.fqdn, railgridCluster, credentialsSecretName) live in here too, so
	// "spec" in template schemas, RGD ${schema.spec.*} expressions, and view
	// definitions all keep meaning this object.
	//
	// The apiserver preserves it verbatim; the instance controller validates
	// it against the Template's schema and reports violations on the Ready
	// condition.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:XPreserveUnknownFields
	Values *runtime.RawExtension `json:"values,omitempty"`

	// ImagePullSecretRef names the Secret in the tenant's credentials
	// namespace that holds a kubernetes.io/dockerconfigjson credential for
	// the instance's private image. The instance controller bridges it into
	// the runtime namespace and attaches it to that namespace's default
	// ServiceAccount, so every pod of every component can pull.
	//
	// It is a typed reference because the alternative is a naming
	// convention: this provider used to look for "<instance>-registry" and
	// the Apps add-on used to mint exactly that name, which coupled the two
	// providers by a string neither of them validated
	// (docs/provider-contract-review.md M8). A producer now says which
	// Secret it wrote, and an unset ref means "this instance pulls from a
	// public registry" — never "guess a name and see".
	// +optional
	ImagePullSecretRef *SecretReference `json:"imagePullSecretRef,omitempty"`

	// OIDCBridgeSecretRef names the Secret in the tenant's credentials
	// namespace that holds the BYO OIDC client secret, under the key
	// "oidc_client_secret". The instance controller bridges that one key
	// into the runtime namespace for the template's oauth2-proxy, so the
	// client secret never sits in spec.values in clear text.
	//
	// Required when spec.values.oidc.mode is "byo"; an instance that asks
	// for a BYO gate without naming its Secret reports OIDCConfigured=False
	// rather than falling back to a well-known name.
	// +optional
	OIDCBridgeSecretRef *SecretReference `json:"oidcBridgeSecretRef,omitempty"`

	// Lifecycle optionally tightens the development lifecycle timeouts declared
	// by the Template. Values may only shorten (or match) the Template's own
	// idleTimeoutSeconds / maxLifetimeSeconds; they can never lengthen them or
	// apply when the Template has no development block.
	// +optional
	Lifecycle *InstanceLifecycle `json:"lifecycle,omitempty"`
}

// InstanceLifecycle declares optional tighten-only lifecycle timeout overrides
// for an Instance. Non-zero values must be between MinIdleTimeoutSeconds (300)
// and 604800 (7 days), and may only be less than or equal to the Template's
// configured limit when the Template declares one.
type InstanceLifecycle struct {
	// IdleTimeoutSeconds shortens the Template's idle timeout for this
	// Instance. Zero inherits the Template's value.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=604800
	// +kubebuilder:validation:XValidation:rule="self == 0 || self >= 300",message="idleTimeoutSeconds is 0 or at least 300"
	IdleTimeoutSeconds int64 `json:"idleTimeoutSeconds,omitempty"`

	// MaxLifetimeSeconds shortens the Template's max lifetime for this
	// Instance. Zero inherits the Template's value.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=604800
	// +kubebuilder:validation:XValidation:rule="self == 0 || self >= 300",message="maxLifetimeSeconds is 0 or at least 300"
	MaxLifetimeSeconds int64 `json:"maxLifetimeSeconds,omitempty"`
}

// SecretReference names a Secret in the tenant workspace's credentials
// namespace (the provider's RAILGRID_CREDENTIALS_NAMESPACE). Only the name is
// carried: the namespace is the provider's, not the caller's, so a reference
// cannot be pointed at a Secret the caller could not otherwise reach.
type SecretReference struct {
	// Name is the Secret's metadata.name.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`
	Name string `json:"name"`
}

// InstanceStatus is the observed state: a platform-guaranteed baseline plus
// whatever the template's backend projects. The struct only types the
// baseline — backend-projected fields (url, runtimeNamespace, components,
// outputs, controlSecretRef, …) are preserved as unknown fields, exactly as
// the retired per-template CRDs did, so a template's status contract is
// still authored in its RGD statusMapping and not here.
//
// +kubebuilder:pruning:PreserveUnknownFields
// +kubebuilder:validation:XPreserveUnknownFields
type InstanceStatus struct {
	// ObservedGeneration mirrors metadata.generation last reconciled by the
	// instance controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// NetworkPhase is the controller-owned runtime network phase. It is
	// mirrored from the runtime Instance only after the runtime reports Ready;
	// callers must not use spec.values as an execution-readiness signal.
	// +optional
	NetworkPhase string `json:"railgridNetworkPhase,omitempty"`

	// Template echoes spec.template as resolved at last reconcile.
	// +optional
	Template string `json:"template,omitempty"`

	// TemplateVersion is the Template.spec.version the instance was last
	// reconciled against.
	// +optional
	TemplateVersion string `json:"templateVersion,omitempty"`

	// Phase is the coarse lifecycle summary (Pending / Ready / Failed),
	// derived from conditions for consumers that want one word.
	// +optional
	Phase string `json:"phase,omitempty"`

	// Message carries human-readable detail for the current phase.
	// +optional
	Message string `json:"message,omitempty"`

	// Conditions carries both provider-owned conditions (Valid,
	// OIDCConfigured) and conditions mirrored from the runtime kro instance
	// (Ready, ResourcesReady, …). The shape is deliberately looser than
	// metav1.Condition because mirrored backend conditions may omit reason.
	// +optional
	Conditions []InstanceCondition `json:"conditions,omitempty"`
}

// InstanceCondition is the loose condition shape shared by the platform
// baseline and mirrored backend conditions (matches the status schema the
// retired per-template CRDs carried).
type InstanceCondition struct {
	// +required
	Type string `json:"type"`
	// +required
	Status string `json:"status"`
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +optional
	LastTransitionTime string `json:"lastTransitionTime,omitempty"`
	// +optional
	Reason string `json:"reason,omitempty"`
	// +optional
	Message string `json:"message,omitempty"`
}

// Condition types the instance controller owns on an Instance. Backend
// conditions (Ready, ResourcesReady, …) are mirrored from the runtime kro
// instance and owned by kro.
const (
	// ConditionInstanceValid reports whether spec.values passed validation
	// against the Template's schema (structural + defaults + CEL). False
	// means the instance is not synced to the runtime cluster.
	ConditionInstanceValid = "Valid"

	// ConditionInstanceSecretsBridged reports whether every Secret the
	// instance's typed cross-provider references name was found in the
	// tenant's credentials namespace and bridged to the runtime. False means
	// a reference points at nothing: the controller reports it instead of
	// falling back to a derived name, because a guessed name that happens to
	// exist is how the wrong credential reaches a workload.
	ConditionInstanceSecretsBridged = "SecretsBridged"

	// ConditionInstanceAccessReady reports, for a Template with the
	// platform's access input, whether the access gate in front of the app's
	// URL can serve the access asked for. False means the URL answers no
	// one: private access needs the platform sign-in, and the installation
	// has none for the gate to send a browser to.
	ConditionInstanceAccessReady = "AccessReady"
)

// Reasons for ConditionInstanceAccessReady.
const (
	// ReasonAccessPublic: anyone with the URL reaches the app.
	ReasonAccessPublic = "Public"
	// ReasonAccessPrivate: the gate signs a browser in through the platform.
	ReasonAccessPrivate = "Private"
	// ReasonPrivateAccessUnavailable: private access was asked for and the
	// installation has no platform sign-in for the gate.
	ReasonPrivateAccessUnavailable = "PrivateAccessUnavailable"
)

// Reason strings for ConditionInstanceValid and the mirrored baseline.
const (
	// ReasonInvalidValues marks spec.values that failed Template schema
	// validation.
	ReasonInvalidValues = "InvalidValues"
	// ReasonTemplateNotFound marks an Instance whose spec.template names no
	// catalog Template.
	ReasonTemplateNotFound = "TemplateNotFound"

	// ReasonSecretsBridged marks an instance whose referenced Secrets were
	// all found and bridged (including the case where it references none).
	ReasonSecretsBridged = "Bridged"
	// ReasonSecretRefNotFound marks an instance whose imagePullSecretRef or
	// oidcBridgeSecretRef names a Secret that does not exist.
	ReasonSecretRefNotFound = "SecretRefNotFound"
	// ReasonSecretRefInvalid marks a referenced Secret that exists but does
	// not carry the key the reference is for.
	ReasonSecretRefInvalid = "SecretRefInvalid"
	// ReasonBridgeSecretRefMissing marks an instance that asked for a BYO
	// OIDC gate without naming the Secret its client secret lives in.
	ReasonBridgeSecretRefMissing = "BridgeSecretRefMissing"
	// ReasonRuntimeConflict marks an Instance whose runtime object name is
	// already taken on the runtime cluster by an object this add-on did not
	// write for it. The add-on never adopts an object by name alone.
	ReasonRuntimeConflict = "RuntimeConflict"
	// ReasonAddonEndpointUnavailable marks an instance whose Template serves
	// an add-on to kcp on an installation that cannot issue it a serving
	// certificate kcp trusts, or hand it the CA of kcp's client certificate.
	ReasonAddonEndpointUnavailable = "AddonEndpointUnavailable"
)

// ReasonInstancesRemain marks a deleting Template whose teardown waits for the
// runtime objects of its Instances to go: the backend cannot tear the
// Template down under them (see backend.ErrInstancesRemain).
const ReasonInstancesRemain = "InstancesRemain"

// FinalizerInstanceRuntime guards the runtime-cluster state an Instance owns
// (the per-template kro CR and any bridged Secrets) — none of it is
// reachable by kcp garbage collection, so the instance controller cleans up
// before releasing the object.
const FinalizerInstanceRuntime = "instances.infrastructure.railgrid.ai/runtime"

// InstancesResource is the stable resource name consumers claim and address
// ("instances"). Kept as a constant so claim lists and data-plane paths
// reference it instead of re-deriving it.
const InstancesResource = "instances"

// ImagePullCredentialVerb is the custom subresource on instances through which
// another provider gives this one a registry pull credential for an Instance
// (instances/{name}/image-pull-credential). The caller cannot write the
// Secret itself: a provider's `secrets` claim reaches only Secrets labelled
// with its own name, so no other provider can create one labelled for this
// provider. This provider writes it, under its own label, and returns the
// name for spec.imagePullSecretRef.
const ImagePullCredentialVerb = "image-pull-credential"

// ActionsCredentialVerb is the custom subresource on instances through which
// another provider gives a running Instance the short-lived token its
// application calls actions with (instances/{name}/actions-credential). The
// verb keeps it as a tenant Secret owned by the Instance
// (ActionsCredentialSecretName); the instance controller bridges that Secret
// beside the workload on the runtime cluster, where the development overlay
// mounts it at RAILGRID_ACTIONS_TOKEN_FILE, and removes the runtime copy when
// the caller clears it.
const ActionsCredentialVerb = "actions-credential"

// CredentialsNamespace is the namespace in the tenant workspace that holds
// the Secrets spec.imagePullSecretRef and spec.oidcBridgeSecretRef name.
const CredentialsNamespace = "default"

// ImagePullCredentialSecretName is the tenant Secret the image-pull-credential
// verb writes for an Instance. The name belongs to this provider. Callers use
// the name the verb returns, not this function.
func ImagePullCredentialSecretName(instance string) string {
	return instance + "-image-pull"
}

// ActionsCredentialSecretName is the tenant Secret, in CredentialsNamespace,
// the actions-credential verb keeps an Instance's token in. The name belongs
// to this provider; the instance controller reads it by this name.
func ActionsCredentialSecretName(instance string) string {
	return instance + "-actions-credential"
}

// ActionsCredentialExpiresAnnotation records, on the actions-credential Secret
// and its runtime copy, when the token stops working (RFC 3339).
const ActionsCredentialExpiresAnnotation = "infrastructure.railgrid.ai/actions-credential-expires-at"
