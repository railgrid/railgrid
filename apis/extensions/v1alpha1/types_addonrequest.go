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

// AddonRequest phases.
const (
	AddonRequestPhaseProvisioning = "Provisioning"
	AddonRequestPhaseReady        = "Ready"
	AddonRequestPhaseFailed       = "Failed"
)

// AddonRequest binding states (status.binding).
const (
	// AddonRequestBindingWaiting: bind was asked for and the add-on is not
	// published yet. Its server publishes it when it first runs.
	AddonRequestBindingWaiting = "WaitingForPublication"
	AddonRequestBindingBinding = "Binding"
	AddonRequestBindingBound   = "Bound"
)

const (
	// AddonRequestAuthorAnnotation is the kcp username of whoever created
	// the AddonRequest. The creator writes it; the hub's admission policy in
	// system:controllers (config/kcp/admissionpolicy-addonrequests.yaml)
	// refuses a create whose annotation is not the requesting user's
	// username, and any update that changes it. kcp evaluates that policy for
	// every AddonRequest, because a bound kind is admitted by the policies of
	// its export's workspace, which no tenant can write. So the annotation is
	// who kcp authenticated, and the hub takes the add-on's creator from it.
	AddonRequestAuthorAnnotation = "extensions.railgrid.ai/author"

	// AddonRequestFinalizer keeps an AddonRequest until the add-on it made is
	// unbound and its workspace removed.
	AddonRequestFinalizer = "extensions.railgrid.ai/addonrequest"

	// AddonRequestClusterLabel, on the stored tenancy Workspace of an add-on
	// an AddonRequest made, is the logical cluster of the team workspace the
	// AddonRequest is in; AddonRequestNameAnnotation and
	// AddonRequestUIDAnnotation name it. They tie the add-on to its request.
	AddonRequestClusterLabel   = "extensions.railgrid.ai/addonrequest-cluster"
	AddonRequestNameAnnotation = "extensions.railgrid.ai/addonrequest"
	AddonRequestUIDAnnotation  = "extensions.railgrid.ai/addonrequest-uid"

	// AddonRequestStageLabel says which of an App Studio project's add-ons
	// an AddonRequest asks for (pkg/addons/apps/utils/addonrequests).
	// AddonRequestStageDevelopment is the one its development sandbox runs:
	// the hub runs that add-on's micro-frontend for the add-on's authors
	// alone. Whoever writes the AddonRequest sets the label, so the hub takes
	// it only as a narrowing: with it nobody but the authors runs the
	// micro-frontend; without it a workspace admin has to approve each build.
	AddonRequestStageLabel       = "apps.ai.railgrid.ai/addon-stage"
	AddonRequestStageDevelopment = "development"
	// AddonRequestConditionReady says whether the add-on workspace is there
	// and its server's kubeconfig is in this workspace.
	AddonRequestConditionReady = "Ready"
	// AddonRequestConditionBound says whether the add-on is bound here, for
	// a request with spec.bind.
	AddonRequestConditionBound = "Bound"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="DisplayName",type="string",JSONPath=".spec.displayName"
// +kubebuilder:printcolumn:name="Addon",type="string",JSONPath=".status.addon"
// +kubebuilder:printcolumn:name="Phase",type="string",JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Binding",type="string",JSONPath=".status.binding"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// AddonRequest asks, from inside a team workspace, for an add-on of the
// organization whose server runs in that workspace. It is the stored,
// kcp-authorized counterpart of Request: Request is served by the hub's
// extensions virtual workspace to a person's bearer, while an AddonRequest is
// an object in the team workspace, so whoever kcp lets write there (a
// workspace admin, or a core add-on acting for one by impersonation) can ask
// for an add-on without a bearer the hub authenticates.
//
// Only the workspace's admins may create one (the hub's
// railgrid:workspace-admin role); members and the workspace's Tokens may
// not. Its creator is AddonRequestAuthorAnnotation, checked by kcp's
// admission.
//
// The hub makes from it what a Request with spec.server naming this
// workspace makes, under the same rules and with the author as the creator:
// the add-on workspace and its Addon, the author as its admin, and the
// server's kubeconfig in this workspace (status.kubeconfigSecret). With
// spec.bind it binds the add-on here once it is published. Deleting the
// AddonRequest unbinds it here and removes the add-on workspace; while
// another workspace binds the add-on, the deletion waits.
type AddonRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              AddonRequestSpec   `json:"spec,omitempty"`
	Status            AddonRequestStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// AddonRequestList is a list of AddonRequests.
type AddonRequestList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AddonRequest `json:"items"`
}

// AddonRequestSpec is what was asked for. The server always runs in the
// workspace the AddonRequest is in.
type AddonRequestSpec struct {
	// DisplayName names the add-on workspace and seeds the Addon's display
	// name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec.displayName is immutable"
	DisplayName string `json:"displayName"`
	// Bind asks for the add-on to be bound in this workspace once its server
	// has published it. Setting it back to false unbinds it here.
	// +optional
	Bind bool `json:"bind,omitempty"`
}

// AddonRequestStatus is how far the request got.
type AddonRequestStatus struct {
	// ObservedGeneration is the generation last reconciled.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Phase is Provisioning, Ready or Failed. A Failed request is not tried
	// again: delete it and ask again.
	// +optional
	Phase string `json:"phase,omitempty"`
	// Message says why a request Failed, or what it waits for.
	// +optional
	Message string `json:"message,omitempty"`
	// Author is the platform User the hub took the author annotation for.
	// +optional
	Author string `json:"author,omitempty"`
	// Addon is the add-on's name: of its workspace, its Addon and its
	// AddonBinding. Chosen by the hub before it makes anything.
	// +optional
	Addon string `json:"addon,omitempty"`
	// ClusterName is the logical cluster of the add-on workspace, once
	// Ready.
	// +optional
	ClusterName string `json:"clusterName,omitempty"`
	// KubeconfigSecret names the Secret, in the default namespace of this
	// workspace, holding the server's kubeconfig under the key "kubeconfig".
	// It is labelled for the infrastructure add-on to mount
	// (ServerKubeconfigLabels).
	// +optional
	KubeconfigSecret string `json:"kubeconfigSecret,omitempty"`
	// Binding is WaitingForPublication, Binding or Bound for a request with
	// spec.bind, empty otherwise.
	// +optional
	Binding string `json:"binding,omitempty"`
	// Conditions are Ready and Bound.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}
