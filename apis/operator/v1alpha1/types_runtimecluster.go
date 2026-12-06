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
	// RuntimeClusterConditionReachable reports whether the cluster's API
	// server answers with the kubeconfig given.
	RuntimeClusterConditionReachable = "Reachable"

	// RuntimeClusterConditionKroReady reports whether kro runs on the
	// cluster at the version in status.kroVersion.
	RuntimeClusterConditionKroReady = "KroReady"

	// RuntimeClusterConditionGatewayReady reports whether the Gateway
	// spec.gateway names exists on the cluster. It is set, and counts
	// towards Ready, only while spec.gateway is set.
	RuntimeClusterConditionGatewayReady = "GatewayReady"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories=railgrid
// +kubebuilder:printcolumn:name="Kro",type="string",JSONPath=".status.kroVersion"
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Reason",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].reason",priority=1
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// RuntimeCluster is a Kubernetes cluster add-ons deploy workloads to: the
// infrastructure add-on runs its templates there through kro. It may be the
// hosting cluster itself or another one.
type RuntimeCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RuntimeClusterSpec   `json:"spec,omitempty"`
	Status RuntimeClusterStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// RuntimeClusterList is a list of RuntimeClusters.
type RuntimeClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []RuntimeCluster `json:"items"`
}

// RuntimeClusterSpec names the cluster and what the operator keeps on it.
type RuntimeClusterSpec struct {
	// KubeconfigSecretRef holds a kubeconfig for the cluster. It must be
	// allowed to install kro when spec.kro.managed is true, and its server
	// must be reachable from the hosting cluster's pods.
	//
	// +kubebuilder:validation:Required
	KubeconfigSecretRef SecretKeyReference `json:"kubeconfigSecretRef"`

	// Kro says who installs kro on the cluster. Unset, the operator does.
	//
	// +optional
	// +kubebuilder:default={managed: true}
	Kro RuntimeClusterKro `json:"kro,omitempty"`

	// Gateway is the cluster's own Gateway, the one that serves the
	// applications deployed to it. It is brought by the administrator.
	//
	// +optional
	Gateway *RuntimeClusterGateway `json:"gateway,omitempty"`
}

// RuntimeClusterKro says who installs kro.
//
// +kubebuilder:validation:XValidation:rule="!has(self.version) || !has(self.managed) || self.managed",message="version is only used when managed is true"
type RuntimeClusterKro struct {
	// Managed has the operator install kro and keep it at Version. False,
	// kro is expected to be there already.
	//
	// +optional
	// +kubebuilder:default=true
	Managed *bool `json:"managed,omitempty"`

	// Version is the kro release to install. Unset, it is the one this
	// operator release is pinned to.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=64
	Version string `json:"version,omitempty"`
}

// RuntimeClusterGateway names the Gateway that serves applications on the
// cluster.
type RuntimeClusterGateway struct {
	// Name is the Gateway's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Namespace is the Gateway's namespace on the cluster.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace"`

	// AppBaseDomain is the domain applications are published under: each
	// gets a host below it.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	AppBaseDomain string `json:"appBaseDomain"`

	// PublicPort is the port the Gateway is reached on from outside, when
	// it is not 443. It becomes part of the applications' URLs.
	//
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	PublicPort *int32 `json:"publicPort,omitempty"`
}

// RuntimeClusterStatus is what the operator observed.
type RuntimeClusterStatus struct {
	// ObservedGeneration is the generation the conditions describe.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions are Reachable, KroReady, GatewayReady while spec.gateway
	// is set, and their aggregate, Ready.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// KroVersion is the kro release found running on the cluster.
	//
	// +optional
	KroVersion string `json:"kroVersion,omitempty"`
}
