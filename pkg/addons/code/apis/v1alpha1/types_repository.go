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

// Repository is the desired state for one git repository on the host the
// referenced Connection authenticates. The RepositoryController creates (and,
// on delete, removes) the repo via the sub-provider backend and records its
// URLs + host-side id in status.
//
// +crd
// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories=railgrid,shortName=grepo
// +kubebuilder:printcolumn:name="Connection",type=string,JSONPath=`.spec.connectionRef`
// +kubebuilder:printcolumn:name="Repo",type=string,JSONPath=`.spec.name`
// +kubebuilder:printcolumn:name="Visibility",type=string,JSONPath=`.spec.visibility`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.status.htmlURL`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type Repository struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RepositorySpec   `json:"spec"`
	Status RepositoryStatus `json:"status,omitempty"`
}

// RepositoryList is the standard k8s list wrapper.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type RepositoryList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Repository `json:"items"`
}

// RepositoryVisibility controls who can see the repository.
//
// +kubebuilder:validation:Enum=private;public;internal
type RepositoryVisibility string

const (
	VisibilityPrivate  RepositoryVisibility = "private"
	VisibilityPublic   RepositoryVisibility = "public"
	VisibilityInternal RepositoryVisibility = "internal"
)

// RepositoryDeletionPolicy controls what happens to the remote git repository
// when the Repository CR is deleted.
//
// +kubebuilder:validation:Enum=Retain;Delete
type RepositoryDeletionPolicy string

const (
	// DeletionPolicyRetain removes the Railgrid CR and revokes deploy keys
	// while keeping the repository on the git host.
	DeletionPolicyRetain RepositoryDeletionPolicy = "Retain"
	// DeletionPolicyDelete deletes the repository on the git host before
	// releasing the CR finalizer.
	DeletionPolicyDelete RepositoryDeletionPolicy = "Delete"
)

// RepositorySpec is the desired state.
type RepositorySpec struct {
	// ConnectionRef names the Connection (same workspace) whose credential
	// + owner this repository is created under.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ConnectionRef string `json:"connectionRef"`

	// Name is the repository name on the git host (the path segment after
	// the owner). DNS-ish; the host enforces its own rules.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=100
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_.-]+$`
	// +kubebuilder:validation:XValidation:rule="self != '.' && self != '..'",message="repository name cannot be a dot segment"
	Name string `json:"name"`

	// Owner overrides the Connection's owner for this single repository
	// (e.g. to create under a different org the same credential controls).
	// Empty inherits Connection.spec.owner.
	// +optional
	// +kubebuilder:validation:MaxLength=100
	Owner string `json:"owner,omitempty"`

	// Visibility defaults to private when empty.
	// +optional
	Visibility RepositoryVisibility `json:"visibility,omitempty"`

	// Description is set as the repository description on the host.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	Description string `json:"description,omitempty"`

	// DefaultBranch names the initial default branch. Empty uses the host
	// default (e.g. "main").
	// +optional
	// +kubebuilder:validation:MaxLength=255
	DefaultBranch string `json:"defaultBranch,omitempty"`

	// AutoInit creates an initial commit (README) so the repository has a
	// default branch immediately. Required if DeployKeys/clones must
	// succeed right after creation.
	// +optional
	AutoInit bool `json:"autoInit,omitempty"`

	// DeletionPolicy controls whether deleting this Repository removes the
	// remote repository on the git host. Defaults to Retain so deleting a CR
	// never destroys git history unless explicitly opted in.
	//
	// The legacy code.railgrid.ai/existing-only="true" annotation still
	// forces retention regardless of this field.
	// +optional
	// +kubebuilder:default=Retain
	DeletionPolicy RepositoryDeletionPolicy `json:"deletionPolicy,omitempty"`
}

// RepositoryStatus is the observed state.
type RepositoryStatus struct {
	// ObservedGeneration mirrors metadata.generation last reconciled.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// RepoID is the host-side numeric/opaque id of the repository.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	RepoID string `json:"repoID,omitempty"`

	// HTMLURL is the browser URL of the repository.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	HTMLURL string `json:"htmlURL,omitempty"`

	// CloneURL is the HTTPS clone URL.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	CloneURL string `json:"cloneURL,omitempty"`

	// SSHURL is the SSH clone URL (used together with a DeployKey).
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	SSHURL string `json:"sshURL,omitempty"`

	// Conditions follows the standard Kubernetes conditions pattern.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ExistingOnlyAnnotation marks a Repository that only registers an existing
// remote repository (it must neither create a missing remote nor delete it).
const ExistingOnlyAnnotation = "code.railgrid.ai/existing-only"

// FinalizerRepository is added by the RepositoryController so the host-side
// repository is deleted before the CR disappears when spec.deletionPolicy is Delete.
const FinalizerRepository = "repositories.code.railgrid.ai/finalizer"

// FinalizerRepositoryRetain releases a registration without deleting the remote repository.
const FinalizerRepositoryRetain = "repositories.code.railgrid.ai/retain-remote"

// RetainsRemote reports whether deleting this Repository leaves the remote
// repository intact on the git host. It returns true unless
// spec.deletionPolicy is explicitly Delete (and the legacy existing-only
// annotation is not set to "true").
func (r *Repository) RetainsRemote() bool {
	if r.Annotations[ExistingOnlyAnnotation] == "true" {
		return true
	}
	return r.Spec.DeletionPolicy != DeletionPolicyDelete
}
