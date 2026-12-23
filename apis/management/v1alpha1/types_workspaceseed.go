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

const (
	// WorkspaceSeedLabel marks an APIBinding or an object in a team
	// workspace as created by a WorkspaceSeed; its value is the seed's name.
	// The hub only rewrites, and only removes, what carries it.
	WorkspaceSeedLabel = "management.railgrid.ai/workspace-seed"

	// WorkspaceSeedFinalizer holds a WorkspaceSeed until what it created is
	// gone from every team workspace.
	WorkspaceSeedFinalizer = "management.railgrid.ai/workspace-seed-cleanup"

	// TenantAccessAnnotation on a seeded APIBinding bounds what the
	// workspace's members may do with the API groups the binding serves; its
	// value is a SeedTenantAccess. Members cannot write APIBindings, so only
	// the hub sets it.
	TenantAccessAnnotation = "management.railgrid.ai/tenant-access"

	// SeedBindingPrefix starts the name of every seeded APIBinding, which
	// keeps them apart from the bindings of add-ons, named after the add-on.
	SeedBindingPrefix = "seed-"

	// WorkspaceSeedFieldManager is the server-side-apply field manager the hub
	// writes a seed's objects under.
	WorkspaceSeedFieldManager = "railgrid-workspace-seed"

	// InitialSeedCompleteAnnotationPrefix prefixes the annotation written on a
	// workspace's hub.railgrid.ai APIBinding once an initialWorkspacesOnly seed
	// has finished provisioning that workspace. The suffix is a truncated
	// SHA-256 hash of the seed's name.
	InitialSeedCompleteAnnotationPrefix = "management.railgrid.ai/seed-complete-"

	// ConditionAccepted is True on a WorkspaceSeed whose spec is valid and
	// applied to team workspaces.
	ConditionAccepted = "Accepted"
)

// +genclient
// +genclient:nonNamespaced
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=workspaceseeds,singular=workspaceseed,scope=Cluster,shortName=wsseed
// +kubebuilder:printcolumn:name="Addons",type=integer,JSONPath=".status.addons"
// +kubebuilder:printcolumn:name="Bindings",type=integer,JSONPath=".status.bindings"
// +kubebuilder:printcolumn:name="Objects",type=integer,JSONPath=".status.objects"
// +kubebuilder:printcolumn:name="Accepted",type=string,JSONPath=".status.conditions[?(@.type==\"Accepted\")].status"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// WorkspaceSeed declares what team workspaces get without anyone binding it:
// APIExports the hub binds into the workspace and objects it creates there,
// or — with spec.initialWorkspacesOnly set — published core add-ons and
// starter objects provisioned once in each new organization's initial/default
// workspace.
//
// By default, the hub applies every accepted seed to every team workspace: to
// a new one as soon as it is there, to existing ones when the seed is created
// or changed, and again whenever an APIBinding of the workspace changes.
// Bindings are created with the hub's own credential, with exactly the
// permission claims the seed lists accepted. Objects are server-side applied
// under the field manager "railgrid-workspace-seed", with force, and carry
// WorkspaceSeedLabel: the seed wins over whoever else wrote the fields it
// sets, and an object a member deleted is created again on the next of those
// occasions. The hub does not watch the objects.
//
// For a continuous seed, what it created follows the seed: a binding or an
// object taken out of the spec is removed from every team workspace, and
// deleting the seed removes all of it before the seed goes
// (WorkspaceSeedFinalizer). Removing a binding deletes the workspace's objects
// of that API with it.
//
// When spec.initialWorkspacesOnly is true, the seed provisions once into the
// initial/default workspace (Organization.status.defaultWorkspace) of each
// organization created after the seed. Existing objects are preserved, add-ons
// in spec.addons are bound as normal catalog add-ons
// (extensions.railgrid.ai/addon), and completion is recorded on the
// workspace's hub.railgrid.ai APIBinding
// (InitialSeedCompleteAnnotationPrefix). Once complete, tenants own the
// add-ons and objects: editing or deleting the seed never prunes them.
//
// A seed whose spec is invalid is neither applied nor pruned: a mistake does
// not delete anything.
//
// Whoever may write a WorkspaceSeed decides what runs in every team workspace
// and with which permission claims accepted; it is platform management.
// +kubebuilder:validation:XValidation:rule="(has(self.spec) && has(self.spec.initialWorkspacesOnly) && self.spec.initialWorkspacesOnly) == (has(oldSelf.spec) && has(oldSelf.spec.initialWorkspacesOnly) && oldSelf.spec.initialWorkspacesOnly)",message="spec.initialWorkspacesOnly is immutable"
type WorkspaceSeed struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   WorkspaceSeedSpec   `json:"spec,omitempty"`
	Status WorkspaceSeedStatus `json:"status,omitempty"`
}

// WorkspaceSeedSpec is what team workspaces get.
type WorkspaceSeedSpec struct {
	// InitialWorkspacesOnly provisions once in the initial/default workspace
	// (Organization.status.defaultWorkspace) of each organization created
	// after this seed. Existing objects are preserved, completion is recorded
	// on the workspace's hub.railgrid.ai APIBinding, and editing or deleting
	// the seed never prunes what it created. Required when addons is set.
	// Immutable after creation.
	//
	// +optional
	InitialWorkspacesOnly bool `json:"initialWorkspacesOnly,omitempty"`

	// Addons names published core add-ons to bind as normal catalog add-on
	// APIBindings (labelled extensions.railgrid.ai/addon) into each new
	// organization's initial/default workspace. Requires
	// initialWorkspacesOnly: true. Every non-optional spec.requires
	// prerequisite of a listed add-on must also be listed explicitly.
	//
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	Addons []string `json:"addons,omitempty"`

	// Bindings are the APIExports bound into every team workspace (or once
	// into each new starter workspace when initialWorkspacesOnly is true).
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Bindings []SeedBinding `json:"bindings,omitempty"`

	// Objects are created in every team workspace (or once in each new starter
	// workspace when initialWorkspacesOnly is true) once every add-on and
	// binding of this seed is Bound there, in the order listed.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=32
	Objects []SeedObject `json:"objects,omitempty"`
}

// SeedTenantAccess is what the members of a workspace may do with the API
// groups a seeded binding serves.
//
// +kubebuilder:validation:Enum=ReadWrite;ReadOnly;None
type SeedTenantAccess string

const (
	// SeedTenantAccessReadWrite gives members full access to the groups, as
	// an add-on's binding does.
	SeedTenantAccessReadWrite SeedTenantAccess = "ReadWrite"
	// SeedTenantAccessReadOnly lets members get, list and watch.
	SeedTenantAccessReadOnly SeedTenantAccess = "ReadOnly"
	// SeedTenantAccessNone gives members nothing on the groups.
	SeedTenantAccessNone SeedTenantAccess = "None"
)

// SeedExportReference names an APIExport.
type SeedExportReference struct {
	// Path is the workspace path of the export, for example
	// root:railgrid:system:services:switchboard.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(:[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Path string `json:"path"`

	// Name is the APIExport's name.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// SeedBinding is one APIBinding created in every team workspace.
type SeedBinding struct {
	// Name names the binding; the APIBinding in the workspace is called
	// "seed-<name>". One of that name that this seed did not create, or that
	// references another export, is left alone and reported.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=58
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`
	Name string `json:"name"`

	// Export is the APIExport to bind.
	Export SeedExportReference `json:"export"`

	// PermissionClaims are the export's permission claims the binding
	// accepts. kcp serves nothing for a claim whose group, resource, verbs
	// and identity hash differ from what the export declares; a claim the
	// export declares and this list omits stays unaccepted.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=32
	PermissionClaims []SeedPermissionClaim `json:"permissionClaims,omitempty"`

	// TenantAccess bounds what workspace members may do with the API groups
	// this binding serves. With ReadOnly or None only the hub and the
	// export's own controllers write those objects, which is what makes an
	// object created by this seed something a member cannot delete and
	// create again.
	//
	// +optional
	// +kubebuilder:default=ReadWrite
	TenantAccess SeedTenantAccess `json:"tenantAccess,omitempty"`
}

// SeedPermissionClaim is one accepted permission claim.
type SeedPermissionClaim struct {
	// Group of the claimed resource; empty for the core group.
	//
	// +optional
	Group string `json:"group,omitempty"`

	// Resource is the claimed resource, plural.
	//
	// +kubebuilder:validation:MinLength=1
	Resource string `json:"resource"`

	// Verbs the export's controllers get on the resource.
	//
	// +kubebuilder:validation:MinItems=1
	// +listType=set
	Verbs []string `json:"verbs"`

	// IdentityHash of the export that serves the claimed resource, when it is
	// not a built-in one.
	//
	// +optional
	IdentityHash string `json:"identityHash,omitempty"`

	// Selector scopes the claim to the objects it matches. Without one the
	// claim covers every object of the resource in the workspace, which is
	// refused for core secrets and configmaps.
	//
	// +optional
	Selector *metav1.LabelSelector `json:"selector,omitempty"`
}

// SeedObject is one object created in every team workspace.
type SeedObject struct {
	// Resource is the plural resource name of the manifest's kind, for
	// example "requests". The hub does not run discovery per workspace.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Resource string `json:"resource"`

	// WhenBound lists exports that must have a Bound APIBinding in the
	// workspace before the object is created, beyond this seed's own
	// bindings. It is how an object of an add-on's API is created only in
	// workspaces that bound that add-on, and as soon as they do.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=8
	WhenBound []SeedExportReference `json:"whenBound,omitempty"`

	// Manifest is the object: apiVersion, kind, metadata.name and whatever
	// else it holds. It is namespaced when metadata.namespace is set; the
	// namespace must exist ("default" does in every team workspace). The
	// manifest is applied as written, the same in every workspace.
	//
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:EmbeddedResource
	Manifest runtime.RawExtension `json:"manifest"`
}

// WorkspaceSeedStatus is what the hub observed.
type WorkspaceSeedStatus struct {
	// ObservedGeneration is the generation the status was computed from.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Addons is the number of core add-ons the spec declares.
	//
	// +optional
	Addons int32 `json:"addons,omitempty"`

	// Bindings is the number of bindings the spec declares.
	//
	// +optional
	Bindings int32 `json:"bindings,omitempty"`

	// Objects is the number of objects the spec declares.
	//
	// +optional
	Objects int32 `json:"objects,omitempty"`

	// Resources are the resources the seed's objects are of, now and in
	// every earlier generation: where the hub looks for the objects it
	// labelled with the seed, to remove the ones the spec no longer names,
	// and all of them when the seed is deleted. The hub records a resource
	// here before it applies an object of it anywhere.
	//
	// +optional
	// +listType=atomic
	Resources []SeedResource `json:"resources,omitempty"`

	// Conditions describe the seed. Accepted is True when the spec is valid;
	// when False the message says what is wrong and the seed is applied to no
	// workspace. The status does not say how far the fleet has been seeded;
	// the hub logs each workspace it fails to seed.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// SeedResource is a resource a seed's objects are of.
type SeedResource struct {
	// Group of the resource; empty for the core group.
	//
	// +optional
	Group string `json:"group,omitempty"`

	// Version of the resource.
	Version string `json:"version"`

	// Resource is the plural resource name.
	Resource string `json:"resource"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// WorkspaceSeedList is a list of WorkspaceSeeds.
type WorkspaceSeedList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WorkspaceSeed `json:"items"`
}
