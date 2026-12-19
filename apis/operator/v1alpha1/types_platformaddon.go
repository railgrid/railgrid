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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	// PlatformAddonConditionRequirementsReady reports whether everything
	// the add-on is installed into exists: its Platform is Ready, kcp has
	// the add-on's workspace, and the RuntimeCluster it names is Ready.
	PlatformAddonConditionRequirementsReady = "RequirementsReady"

	// PlatformAddonConditionDatabaseReady reports whether the add-on's
	// database URL is available. It is True for an add-on that uses none.
	PlatformAddonConditionDatabaseReady = "DatabaseReady"

	// PlatformAddonConditionInitialized reports whether the add-on's init
	// Job succeeded for the current status.initHash inputs.
	PlatformAddonConditionInitialized = "Initialized"

	// PlatformAddonConditionAvailable reports whether the add-on's server
	// is rolled out.
	PlatformAddonConditionAvailable = "Available"

	// DeletionPolicyRetain leaves the add-on's kcp workspace, and with it
	// every tenant object of the add-on's API, its database and its volume
	// claim when the PlatformAddon is deleted. What would keep working
	// without the add-on is taken away all the same: its Addon stops naming
	// an APIExport, so the catalog no longer offers it, and the server's
	// ServiceAccount and token in the workspace are deleted.
	DeletionPolicyRetain DeletionPolicy = "Retain"

	// PlacementDedicated runs the add-on's server as a Deployment of its
	// own, behind a Service of its own.
	PlacementDedicated Placement = "Dedicated"
	// PlacementHub runs the add-on inside the hub's process, at
	// /services/<name> of the hub's virtual workspace listener, with no pod
	// of its own.
	PlacementHub Placement = "Hub"
)

// Placement says where an add-on's server runs.
//
// +kubebuilder:validation:Enum=Dedicated;Hub
type Placement string

// DeletionPolicy says what happens to an add-on's kcp workspace when its
// PlatformAddon is deleted.
//
// +kubebuilder:validation:Enum=Retain
type DeletionPolicy string

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories=railgrid
// +kubebuilder:printcolumn:name="Platform",type="string",JSONPath=".spec.platformRef.name"
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Reason",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].reason",priority=1
// +kubebuilder:printcolumn:name="URL",type="string",JSONPath=".status.url",priority=1
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// PlatformAddon is one add-on running for a Platform. Its name is the
// add-on's name, which is also the name of its kcp workspace under
// root:railgrid:system:addons. It must be an add-on the operator's catalog
// knows unless spec.custom is set.
//
// The operator runs the add-on's init as a Job, then its server as a
// Deployment, both in the Platform's namespace.
//
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 40",message="metadata.name must be at most 40 characters: it is part of the names of the objects the operator creates"
// +kubebuilder:validation:XValidation:rule="!has(self.spec.custom) || !has(self.spec.custom.requires) || !self.spec.custom.requires.exists(r, r.name == self.metadata.name)",message="spec.custom.requires must not name the add-on itself"
type PlatformAddon struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PlatformAddonSpec   `json:"spec,omitempty"`
	Status PlatformAddonStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// PlatformAddonList is a list of PlatformAddons.
type PlatformAddonList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PlatformAddon `json:"items"`
}

// PlatformAddonSpec is the add-on an administrator asks for.
//
// +kubebuilder:validation:XValidation:rule="!has(self.custom) || has(self.image)",message="image is required with custom: the operator knows no image for an add-on outside its catalog"
// +kubebuilder:validation:XValidation:rule="!has(self.custom) || !has(self.placement) || self.placement == 'Dedicated'",message="placement Hub is only for add-ons of the catalog: the hub carries no custom add-on's code"
// +kubebuilder:validation:XValidation:rule="!has(self.sidecars) || size(self.sidecars) == 0 || !has(self.placement) || self.placement == 'Dedicated'",message="sidecars run in the add-on's own pod: with placement Hub it has none"
type PlatformAddonSpec struct {
	// PlatformRef names the Platform, in the same namespace, the add-on
	// runs for.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="platformRef is immutable"
	PlatformRef LocalObjectReference `json:"platformRef"`

	// Image overrides the add-on's image with a full image reference.
	// Unset, it is the Platform's image for the add-on.
	//
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Image string `json:"image,omitempty"`

	// Placement is where the add-on's server runs: Dedicated, a Deployment
	// of its own, or Hub, inside the hub's process at /services/<name>. A
	// hosted add-on runs at the hub's replica count, so it must be
	// configured to run correctly at that count, and at more than one when
	// it keeps durable files (it has no volume in the hub). Changing the
	// placement brings the new placement up first, points kcp at it, and
	// takes the old one down after. That rolls the hub: with a kcp of its
	// own and more than one hub replica nothing goes unserved, while with
	// embedded kcp the rollout restarts kcp, and the platform with it. With
	// Hub, image, replicas and resources do not apply, and storage must be
	// ReadWriteMany: the hub's replicas mount it all.
	//
	// +optional
	// +kubebuilder:default=Dedicated
	Placement Placement `json:"placement,omitempty"`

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

	// Env is appended to the environment the operator gives the add-on's
	// init and server, so an entry here wins over the operator's.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=128
	Env []corev1.EnvVar `json:"env,omitempty"`

	// Sidecars are containers that run beside the add-on's server, in each
	// of its pods: a helper the server uses that is a program of its own,
	// such as a headless browser it renders with. A sidecar shares the
	// pod's network, so the server reaches it on localhost at whatever
	// port the sidecar listens on, and nothing outside the pod is routed
	// to it: the add-on's Service carries the server's ports only.
	//
	// A sidecar is given none of the server's files: not its kubeconfig,
	// its serving certificate, its database URL or its volume. It runs
	// under the same restricted security profile and as the same
	// unprivileged user as the server, so its image must run as a user it
	// did not choose. Because it shares the pod's network it can open the
	// connections the server can; what it must not reach is for the
	// sidecar's own arguments to refuse.
	//
	// The pod is ready when every container is: a sidecar that does not
	// start keeps the add-on from becoming Available. Changing a sidecar
	// rolls the add-on's pods. Sidecars need placement Dedicated.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=4
	Sidecars []AddonSidecar `json:"sidecars,omitempty"`

	// RuntimeClusterRef names the RuntimeCluster, in the same namespace,
	// the add-on deploys workloads to. The infrastructure add-on needs it.
	//
	// +optional
	RuntimeClusterRef *LocalObjectReference `json:"runtimeClusterRef,omitempty"`

	// DatabaseSecretRef holds a postgres:// URL the add-on uses as its
	// database. Unset, the operator provisions a database for an add-on
	// that needs one in the Platform's Postgres.
	//
	// +optional
	DatabaseSecretRef *SecretKeyReference `json:"databaseSecretRef,omitempty"`

	// Storage is the volume the add-on keeps its durable files on: the ones
	// that must outlive its pods. Only an add-on that has such files takes
	// it (agents). With accessMode ReadWriteOnce, the default, the volume is
	// used only while the add-on runs a single replica of its own: more
	// replicas, or the hub's, keep what they can in an object store and
	// cannot run an add-on whose replicas must share files. With
	// ReadWriteMany every replica mounts the same volume, in a Deployment
	// of the add-on's own or in the hub, which is how an add-on whose
	// replicas must share files (agents' working copies) runs more than one.
	// A volume claim cannot be changed, so a change here after the claim
	// exists is reported and not applied. Unset, the volume is 10Gi of the
	// cluster's default storage class, ReadWriteOnce.
	//
	// +optional
	Storage *AddonStorage `json:"storage,omitempty"`

	// URL overrides the address the add-on's init registers with kcp: where
	// kcp forwards the add-on's verbs. Unset, it is the add-on's Service,
	// which a kcp inside the cluster reaches. A kcp outside the cluster
	// needs an address of its own here; whoever sets it routes it to the
	// add-on's Service.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://[^/?#]+$`
	URL string `json:"url,omitempty"`

	// Config is the add-on's own configuration. Its fields are specific to
	// the add-on; the operator's catalog maps them to the add-on's
	// environment.
	//
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Type=object
	Config *runtime.RawExtension `json:"config,omitempty"`

	// Custom marks an add-on the operator's catalog does not know and says
	// what the catalog would have: the operator runs spec.image with the
	// same init and serve contract as a first-party add-on.
	//
	// +optional
	Custom *CustomAddon `json:"custom,omitempty"`

	// DeletionPolicy says what happens to the add-on's kcp workspace, its
	// database and its volume claim when the PlatformAddon is deleted.
	// Retain, the only policy, leaves them, and unpublishes the add-on and
	// revokes its server's credential before the PlatformAddon goes.
	//
	// +optional
	// +kubebuilder:default=Retain
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// AddonSidecar is one container that runs beside an add-on's server.
type AddonSidecar struct {
	// Name is the container's name. "server" is the add-on's own.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:XValidation:rule="self != 'server'",message="server is the name of the add-on's own container"
	Name string `json:"name"`

	// Image is the sidecar's image, as a full image reference.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Image string `json:"image"`

	// Command replaces the image's entrypoint. Unset, the image's is used.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=64
	Command []string `json:"command,omitempty"`

	// Args are the arguments to the entrypoint. Unset, the image's are used.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=128
	Args []string `json:"args,omitempty"`

	// Env is the sidecar's environment: names and values only. A sidecar
	// is handed no Secret, so an entry may not take its value from one.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:XValidation:rule="self.all(e, !has(e.valueFrom))",message="a sidecar's env is names and values: valueFrom is not allowed"
	Env []corev1.EnvVar `json:"env,omitempty"`

	// Resources are the sidecar's resource requirements.
	//
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`
}

// AddonStorage is the volume of an add-on's durable files.
type AddonStorage struct {
	// Size is the size of the volume.
	//
	// +optional
	// +kubebuilder:default="10Gi"
	Size resource.Quantity `json:"size,omitempty"`

	// StorageClassName is the volume's storage class. Unset, the cluster's
	// default is used.
	//
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	StorageClassName *string `json:"storageClassName,omitempty"`

	// AccessMode is how the volume is mounted: ReadWriteOnce, by one
	// replica of the add-on's own, or ReadWriteMany, by every replica,
	// the hub's included. ReadWriteMany needs a storage class that offers
	// it (NFS, CephFS and the like). The two are different claims,
	// <platform>-addon-<name>-data and <platform>-addon-<name>-shared-data,
	// so changing the mode starts on an empty volume: copy the files from
	// the one claim to the other before the add-on moves.
	//
	// +optional
	// +kubebuilder:default=ReadWriteOnce
	AccessMode StorageAccessMode `json:"accessMode,omitempty"`
}

// StorageAccessMode says how many replicas mount an add-on's volume.
//
// +kubebuilder:validation:Enum=ReadWriteOnce;ReadWriteMany
type StorageAccessMode string

const (
	// StorageReadWriteOnce is a volume one replica of the add-on's own
	// mounts.
	StorageReadWriteOnce StorageAccessMode = "ReadWriteOnce"
	// StorageReadWriteMany is a volume every replica mounts, the hub's
	// included.
	StorageReadWriteMany StorageAccessMode = "ReadWriteMany"
)

// Shared reports whether every replica mounts the volume.
func (s *AddonStorage) Shared() bool {
	return s != nil && s.AccessMode == StorageReadWriteMany
}

// AddonRequirement names an add-on another one builds on.
type AddonRequirement struct {
	// Name is the required add-on's name: that of its PlatformAddon.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=40
	Name string `json:"name"`
}

// CustomAddon describes an add-on outside the operator's catalog.
type CustomAddon struct {
	// Port is the port the add-on's server listens on.
	//
	// +optional
	// +kubebuilder:default=8080
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port,omitempty"`

	// Database says the add-on keeps its state in a Postgres database: the
	// operator provisions one for it, or takes spec.databaseSecretRef, and
	// passes its URL in the variable DatabaseEnv names.
	//
	// +optional
	Database bool `json:"database,omitempty"`

	// DatabaseEnv is the environment variable the database URL is passed
	// to the add-on's server in. It is used only with Database.
	//
	// +optional
	// +kubebuilder:default=RAILGRID_ADDON_DATABASE_URL
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[A-Za-z_][A-Za-z0-9_]*$`
	DatabaseEnv string `json:"databaseEnv,omitempty"`

	// Requires names the add-ons this one builds on. Each must be installed
	// for the same Platform, and the add-on waits for them to be Available
	// before its own init runs.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Requires []AddonRequirement `json:"requires,omitempty"`
}

// PlatformAddonStatus is what the operator observed.
type PlatformAddonStatus struct {
	// ObservedGeneration is the generation the conditions describe.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions are RequirementsReady, DatabaseReady, Initialized,
	// Available and their aggregate, Ready.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// InitHash is the hash of the image and the init-relevant spec the last
	// successful init Job ran with. A different hash runs init again.
	//
	// +optional
	InitHash string `json:"initHash,omitempty"`

	// KubeconfigSecretRef holds the kubeconfig init wrote: the identity the
	// add-on's server runs as.
	//
	// +optional
	KubeconfigSecretRef *SecretKeyReference `json:"kubeconfigSecretRef,omitempty"`

	// URL is the address init registered with kcp for the add-on's server:
	// its Service, spec.url, or the hub's /services/<name> when the hub
	// hosts it.
	//
	// +optional
	URL string `json:"url,omitempty"`
}
