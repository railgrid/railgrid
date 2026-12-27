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
	"crypto/sha256"
	"encoding/hex"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// MembershipScopeOrg marks a Membership that grants access to the Org
	// itself (e.g. "Bob is an admin of acme Org"). An org admin is an admin
	// of every Workspace of the Org.
	MembershipScopeOrg = "org"

	// MembershipScopeWorkspace marks a Membership that grants access to one
	// Workspace of an Org ("Bob is admin of acme/platform"). It makes its
	// User a member of the Org too.
	MembershipScopeWorkspace = "workspace"

	// MembershipRoleAdmin grants full administrative access in the target
	// (manage Memberships, write Org-Private CatalogEntries, create child
	// Workspaces when scope=org, etc.).
	MembershipRoleAdmin = "admin"

	// MembershipRoleMember grants normal-tenant access — list/read the
	// workspace and (with scope=workspace) edit objects in it. Members
	// cannot manage Memberships.
	MembershipRoleMember = "member"

	// MembershipOrganizationLabel carries spec.organization on a stored
	// Membership, and on a stored Workspace its Organization's name, so
	// either can be listed per Organization.
	MembershipOrganizationLabel = "tenants.railgrid.ai/organization"
	// MembershipWorkspaceLabel carries spec.workspace on a stored
	// scope=workspace Membership.
	MembershipWorkspaceLabel = "tenants.railgrid.ai/workspace"
	// MembershipUserLabel carries spec.user on a stored Membership.
	MembershipUserLabel = "tenants.railgrid.ai/user"
	// InviteEmailAnnotation is set on a Membership written for an email
	// address that has no account yet. spec.user is then InvitedUserName of
	// that address, and the hub creates that pending User; the first sign-in
	// with the address adopts it.
	InviteEmailAnnotation = "tenants.railgrid.ai/invite-email"
	// InvitedUserLabel marks a pending User created for an invitation until
	// the person's first sign-in adopts it and removes the label.
	InvitedUserLabel = "tenants.railgrid.ai/invited"
)

// MembershipName is the metadata.name of the Membership of user in the
// Organization org (workspace "") or in its Workspace workspace.
func MembershipName(org, workspace, user string) string {
	if workspace == "" {
		return org + "." + user
	}
	return org + "." + workspace + "." + user
}

// MembershipLabels are the labels of the Membership of user in the
// Organization org (workspace "") or in its Workspace workspace.
func MembershipLabels(org, workspace, user string) map[string]string {
	labels := map[string]string{MembershipOrganizationLabel: org, MembershipUserLabel: user}
	if workspace != "" {
		labels[MembershipWorkspaceLabel] = workspace
	}
	return labels
}

// InvitedUserName is the metadata.name of the pending User an invitation of
// email creates. It is derived from the address, so inviting one person twice,
// even at once, names one User.
func InvitedUserName(email string) string {
	sum := sha256.Sum256([]byte("railgrid:invite:" + strings.ToLower(strings.TrimSpace(email))))
	return "invited-" + hex.EncodeToString(sum[:])[:32]
}

// +genclient
// +genclient:nonNamespaced
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="User",type="string",JSONPath=".spec.user"
// +kubebuilder:printcolumn:name="Scope",type="string",JSONPath=".spec.scope"
// +kubebuilder:printcolumn:name="Role",type="string",JSONPath=".spec.role"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Membership grants a User access to an Organization (scope="org") or to
// one Workspace of it (scope="workspace"). It is the record of that access:
// every Membership is stored in root:railgrid:system:tenants, next to the
// User and the Organization, and the hub derives everything else from it:
// the member's UserMembershipIndex rows and their kcp role bindings in the
// Organization's workspaces. Removing a Membership removes that access.
//
// metadata.name is MembershipName(spec.organization, spec.workspace,
// spec.user), so one person holds at most one Membership per Organization and
// per Workspace. An org-scope Membership is owned by its Organization and a
// workspace-scope one by its Workspace, and goes with it.
type Membership struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              MembershipSpec   `json:"spec,omitempty"`
	Status            MembershipStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// MembershipList is a list of Membership resources.
type MembershipList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Membership `json:"items"`
}

// MembershipSpec defines the desired state of a Membership.
type MembershipSpec struct {
	// User is the metadata.name of the User this Membership applies to.
	// Users are cluster-scoped next to the Membership, so a bare name (not
	// an ObjectReference) is sufficient. An invited person's User may not
	// exist yet: see InviteEmailAnnotation.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	User string `json:"user"`

	// Organization is the metadata.name of the Organization this Membership
	// belongs to.
	//
	// +optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="organization is immutable"
	Organization string `json:"organization,omitempty"`

	// Workspace is the metadata.name of the Workspace a scope=workspace
	// Membership grants access to. Empty for scope=org.
	//
	// +optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="workspace is immutable"
	Workspace string `json:"workspace,omitempty"`

	// Scope reports whether this Membership grants access to the Org
	// itself (org) or to one of its Workspaces (workspace, naming it in
	// spec.workspace).
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=org;workspace
	Scope string `json:"scope"`

	// Role grants admin or member privileges in the target. See
	// MembershipRole* constants.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=admin;member
	Role string `json:"role"`
}

// MembershipStatus defines the observed state of a Membership.
type MembershipStatus struct {
	// Conditions describe the current state of this Membership.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// Email, DisplayName and RBACIdentity describe the member as a person.
	// They are filled in by the tenancy virtual workspace when it serves a
	// Membership, from the member's User, and never stored. RBACIdentity is
	// the username kcp authenticates the member as: the subject to bind in
	// workspace RBAC.
	//
	// +optional
	Email string `json:"email,omitempty"`
	// +optional
	DisplayName string `json:"displayName,omitempty"`
	// +optional
	RBACIdentity string `json:"rbacIdentity,omitempty"`
}
