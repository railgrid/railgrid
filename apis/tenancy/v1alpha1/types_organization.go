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
	// OrganizationCreatorLabel records the creating User on both personal and
	// non-personal organizations. It also supports organization quota counting.
	OrganizationCreatorLabel = "tenants.railgrid.ai/created-by"
	// WorkspaceCreationMembers lets any Org member create child Workspaces.
	WorkspaceCreationMembers = "members"
	// WorkspaceCreationAdmin restricts child Workspace creation to Org admins.
	WorkspaceCreationAdmin = "admin"

	// OrganizationConditionReady reports completion of organization and default
	// workspace provisioning. It is False during bootstrap.
	OrganizationConditionReady = "Ready"

	// OrganizationConditionWorkspaceReady reports whether the underlying
	// kcp workspace at status.workspacePath has been provisioned.
	OrganizationConditionWorkspaceReady = "WorkspaceReady"

	// OrganizationConditionMembershipReady reports whether the admin
	// Membership for the Organization's creator has been written to the Org
	// workspace during bootstrap.
	OrganizationConditionMembershipReady = "MembershipReady"

	// OrganizationConditionIndexSynced reports whether the owning User's
	// UserMembershipIndex carries an entry for this Organization. Drives
	// the portal switcher: only Indexed Organizations are renderable.
	OrganizationConditionIndexSynced = "IndexSynced"

	// OrganizationConditionDefaultWorkspaceReady reports whether the
	// Organization's default child Workspace has been provisioned at
	// root:railgrid:tenants:{org-uuid}:{default-ws-uuid}.
	OrganizationConditionDefaultWorkspaceReady = "DefaultWorkspaceReady"

	// OrganizationConditionDefaultWorkspaceAdminReady reports whether
	// the user has been granted tenant-admin (via ClusterRoleBinding
	// against their rbacIdentity) inside the default child Workspace.
	OrganizationConditionDefaultWorkspaceAdminReady = "DefaultWorkspaceAdminReady"

	// OrganizationConditionInitialWorkspaceInitialized records completion of
	// an organization's one-time bootstrap. Later workspace deletion, renaming,
	// and membership changes must not restart that bootstrap.
	OrganizationConditionInitialWorkspaceInitialized = "InitialWorkspaceInitialized"

	// OrganizationConditionInitialWorkspaceAccessInitialized hands bootstrap
	// access ownership to membership management.
	OrganizationConditionInitialWorkspaceAccessInitialized = "InitialWorkspaceAccessInitialized"

	// ReasonAwaitingWorkspaceType marks an Organization whose kcp workspace
	// has not been created yet because the organization WorkspaceType is
	// not yet registered.
	ReasonAwaitingWorkspaceType = "AwaitingWorkspaceType"

	// CallerRoleAnnotation is set on objects served by the tenancy virtual
	// workspace: the role ("admin" or "member") the caller holds on that
	// object. It is computed per request and never stored.
	CallerRoleAnnotation = "tenants.railgrid.ai/role"

	// InitialWorkspacePendingAnnotation is set to "true" on an Organization
	// served by the tenancy virtual workspace while its first workspace is
	// still being prepared. Computed per request and never stored.
	InitialWorkspacePendingAnnotation = "tenants.railgrid.ai/initial-workspace-pending"

	// RequestIDAnnotation makes creating an Organization safe to retry. A
	// client sets it to a fresh version 7 UUID; repeating the create with the
	// same value returns the Organization the first attempt made.
	RequestIDAnnotation = "tenants.railgrid.ai/request-id"

	// InviteAnnotation, set to "true" on a Membership being created, lets
	// spec.user name an email address that has no account yet: the account
	// is created and the person joins on first sign-in.
	InviteAnnotation = "tenants.railgrid.ai/invite"

	// NotifyAnnotation, set to "false" on a Membership being created,
	// suppresses the automatic member.invited notification webhook so a caller
	// that fans out org + workspace memberships can trigger a single invite
	// notification via the membership invite subresource.
	NotifyAnnotation = "tenants.railgrid.ai/notify"

	// WorkspacesChangedAnnotation records when the hub last created or
	// deleted a workspace of the Organization. The workspace controller
	// writes it; what follows an Organization's workspaces (metering, which
	// counts them) watches Organizations and so learns of the change at once.
	// The value is the time of the change, so that every change is an update.
	WorkspacesChangedAnnotation = "tenants.railgrid.ai/workspaces-changed-at"

	// OrganizationFinalizer holds an Organization until its kcp workspace,
	// and everything in it, is gone. It is added before that workspace is
	// created.
	OrganizationFinalizer = "tenants.railgrid.ai/organization"
	// OrganizationPersonalOwnerLabel names the User a personal Organization
	// belongs to.
	OrganizationPersonalOwnerLabel = "tenants.railgrid.ai/personal-owner"
)

// +genclient
// +genclient:nonNamespaced
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="DisplayName",type="string",JSONPath=".spec.displayName"
// +kubebuilder:printcolumn:name="Personal",type="boolean",JSONPath=".spec.personal"
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type==\"Ready\")].status"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Organization is the unit of tenancy in railgrid. An Organization owns a kcp
// workspace at root:railgrid:tenants:{metadata.name} that holds the membership
// of its members. All tenant work lives in child Workspaces beneath the
// Organization, never in the Organization workspace itself.
//
// metadata.name is a server-assigned UUID; spec.displayName carries the
// human-facing label. Two Organizations may share a displayName. See
// docs/organizations.md decision O-1 for the rationale.
type Organization struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              OrganizationSpec   `json:"spec,omitempty"`
	Status            OrganizationStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// OrganizationList is a list of Organization resources.
type OrganizationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Organization `json:"items"`
}

// OrganizationSpec defines the desired state of an Organization.
type OrganizationSpec struct {
	// DisplayName is the human-facing label rendered in the portal switcher
	// and CLI output. Not unique — two Organizations may share a displayName;
	// the UUID in metadata.name disambiguates them. Editable after creation.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName"`

	// Personal marks the Organization auto-created for a single User at
	// User bootstrap. Set once at creation; immutable. Used by the portal
	// to badge / filter the switcher.
	//
	// +optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="personal is immutable"
	Personal bool `json:"personal,omitempty"`

	// WorkspaceCreation controls who can create child Workspaces:
	//   members — any Org Membership may create (default).
	//   admin   — only Org admins may create.
	//
	// +optional
	// +kubebuilder:default=members
	// +kubebuilder:validation:Enum=members;admin
	WorkspaceCreation string `json:"workspaceCreation,omitempty"`
}

// OrganizationStatus defines the observed state of an Organization.
type OrganizationStatus struct {
	// DefaultWorkspace is the UUID allocated for this organization's initial
	// workspace. The bootstrap controller persists it before provisioning and
	// retains it after completion, even if that workspace is later deleted.
	// +optional
	// +kubebuilder:validation:Format=uuid
	DefaultWorkspace string `json:"defaultWorkspace,omitempty"`

	// WorkspacePath is the path to the materialized kcp Workspace, always
	// root:railgrid:tenants:{metadata.name}. Set by the bootstrap controller once
	// the workspace has been provisioned.
	//
	// +optional
	WorkspacePath string `json:"workspacePath,omitempty"`

	// Conditions describe the current state.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`
}
