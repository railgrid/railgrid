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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// PlatformServiceConditionRequirementsReady reports whether the
	// Platform the service runs for is Ready.
	PlatformServiceConditionRequirementsReady = "RequirementsReady"

	// PlatformServiceConditionWorkspaceReady reports whether the hub
	// provisioned the service's kcp workspace and its kubeconfig is in the
	// Secret status.kubeconfigSecretRef names.
	PlatformServiceConditionWorkspaceReady = "WorkspaceReady"

	// PlatformServiceConditionAvailable reports whether the service's
	// workload is rolled out.
	PlatformServiceConditionAvailable = "Available"

	// ServiceDeletionPolicyRetain leaves the service's SystemWorkspace, and
	// with it its kcp workspace and every API in it, when the
	// PlatformService is deleted. The token of the SystemWorkspace's
	// ServiceAccount stays valid too: the hub mints it, and only deleting
	// the SystemWorkspace revokes it today.
	ServiceDeletionPolicyRetain ServiceDeletionPolicy = "Retain"

	// ServiceDeletionPolicyDelete deletes the SystemWorkspace the operator
	// created for the service when the PlatformService is deleted; the hub
	// then removes its kcp workspace. A SystemWorkspace a platform manager
	// created and the operator only found is left.
	ServiceDeletionPolicyDelete ServiceDeletionPolicy = "Delete"
)

// ServiceDeletionPolicy says what happens to a service's SystemWorkspace when
// its PlatformService is deleted.
//
// +kubebuilder:validation:Enum=Retain;Delete
type ServiceDeletionPolicy string

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories=railgrid
// +kubebuilder:printcolumn:name="Platform",type="string",JSONPath=".spec.platformRef.name"
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Reason",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].reason",priority=1
// +kubebuilder:printcolumn:name="Workspace",type="string",JSONPath=".status.workspacePath",priority=1
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// PlatformService is a platform service that is not an add-on, running for a
// Platform: a program with an API of its own in kcp that tenants do not bind
// from the catalog. It reaches their workspaces because a platform manager
// writes a WorkspaceSeed for it (management.railgrid.ai), or not at all.
//
// Its name is the service's name, which is also the name of the
// SystemWorkspace the operator asks the hub for, and so of its kcp workspace,
// root:railgrid:system:services:<name>.
//
// The operator knows nothing of the program. It gives it what any such
// service needs and runs spec.image as told:
//
//   - a kubeconfig that administers the service's workspace and nothing
//     else, mounted at /etc/railgrid/kubeconfig/kubeconfig and named by
//     KUBECONFIG;
//   - RAILGRID_SERVICE_WORKSPACE, the path of that workspace;
//   - RAILGRID_SERVICE_PUBLIC_URL, the address of its first public port;
//   - /var/run/railgrid, an in-memory directory the init container and the
//     server share and nothing else sees.
//
// The variables can be used in spec.init.args and spec.args as $(NAME).
//
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 40",message="metadata.name must be at most 40 characters: it is part of the names of the objects the operator creates"
type PlatformService struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PlatformServiceSpec   `json:"spec,omitempty"`
	Status PlatformServiceStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// PlatformServiceList is a list of PlatformServices.
type PlatformServiceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PlatformService `json:"items"`
}

// PlatformServiceSpec is the service an administrator asks for.
type PlatformServiceSpec struct {
	// PlatformRef names the Platform, in the same namespace, the service
	// runs for.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="platformRef is immutable"
	PlatformRef LocalObjectReference `json:"platformRef"`

	// DisplayName is shown for the service in the management console.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// Image is the service's image, a full image reference. The operator
	// knows no image for a service: it is not part of Railgrid.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Image string `json:"image"`

	// ImagePullSecrets are the Secrets, in the same namespace, the image is
	// pulled with.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=8
	ImagePullSecrets []LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// Init runs the image once before the server starts, in every pod: the
	// service's own installer, which puts its API into its workspace.
	// Unset, the server starts at once.
	//
	// +optional
	Init *ServiceInit `json:"init,omitempty"`

	// Args are the server's arguments.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=64
	Args []string `json:"args,omitempty"`

	// Env is appended to the environment the operator gives the init
	// container and the server, so an entry here wins over the operator's.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=128
	Env []corev1.EnvVar `json:"env,omitempty"`

	// Ports are the ports the server listens on. Each is a port of the
	// service's Service; one with a hostname is also published on the
	// Platform's Gateway.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=8
	Ports []ServicePort `json:"ports,omitempty"`

	// Probe is the HTTP endpoint that says the server is up: its readiness
	// and its liveness. Unset, a pod is ready once its container runs.
	//
	// +optional
	Probe *ServiceProbe `json:"probe,omitempty"`

	// Replicas is how many server pods run.
	//
	// +optional
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=0
	Replicas *int32 `json:"replicas,omitempty"`

	// Resources are the server container's resource requirements.
	//
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// DeletionPolicy says what happens to the service's kcp workspace when
	// the PlatformService is deleted. Retain, the default, leaves the
	// SystemWorkspace, and with it the token of its ServiceAccount, valid: a
	// platform manager deletes it when it is to go, since every team
	// workspace a seed bound the service's API into loses that API with it. Delete has the operator delete the SystemWorkspace it created,
	// and the PlatformService waits until it is gone.
	//
	// +optional
	// +kubebuilder:default=Retain
	DeletionPolicy ServiceDeletionPolicy `json:"deletionPolicy,omitempty"`
}

// ServiceInit is what runs before a service's server.
type ServiceInit struct {
	// Args are the init container's arguments.
	//
	// +kubebuilder:validation:Required
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	Args []string `json:"args"`
}

// ServicePort is one port a service's server listens on.
type ServicePort struct {
	// Name names the port, on the container and the Service.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[a-z]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// Port is the port's number.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port"`

	// Hostname publishes the port: the operator keeps an HTTPRoute on the
	// Platform's Gateway that sends this host to the port. It is a host of
	// the service's own, not the Platform's, whose paths are kcp's. The
	// Gateway must have a listener for it; with spec.gateway unset on the
	// Platform whoever runs the cluster routes it.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Hostname string `json:"hostname,omitempty"`
}

// ServiceProbe is an HTTP endpoint of a service's server.
type ServiceProbe struct {
	// Port names the port of spec.ports the endpoint is on.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=15
	Port string `json:"port"`

	// Path is the endpoint's path.
	//
	// +optional
	// +kubebuilder:default=/readyz
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^/`
	Path string `json:"path,omitempty"`
}

// PlatformServiceStatus is what the operator observed.
type PlatformServiceStatus struct {
	// ObservedGeneration is the generation the conditions describe.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions are RequirementsReady, WorkspaceReady, Available and their
	// aggregate, Ready.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// WorkspacePath is the path of the service's kcp workspace: what a
	// WorkspaceSeed names as the workspace of the service's exports.
	//
	// +optional
	WorkspacePath string `json:"workspacePath,omitempty"`

	// KubeconfigSecretRef holds the kubeconfig the service runs with.
	//
	// +optional
	KubeconfigSecretRef *SecretKeyReference `json:"kubeconfigSecretRef,omitempty"`

	// URL is the address of the service's first public port.
	//
	// +optional
	URL string `json:"url,omitempty"`
}
