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

// AddonBinding phases.
const (
	AddonBindingPhaseBinding = "Binding"
	AddonBindingPhaseBound   = "Bound"
)

// What the console may do with an organization add-on's micro-frontend, for
// the caller (AddonBindingUIStatus.Access).
const (
	// AddonUIAccessAllowed: the console loads the script at
	// AddonBindingUIStatus.Script.
	AddonUIAccessAllowed = "Allowed"
	// AddonUIAccessApprovalRequired: no workspace admin has approved the
	// add-on's main.js as it is now.
	AddonUIAccessApprovalRequired = "ApprovalRequired"
	// AddonUIAccessAuthorsOnly: a development add-on, whose micro-frontend
	// runs for its authors alone.
	AddonUIAccessAuthorsOnly = "AuthorsOnly"
	// AddonUIAccessDisabled: the platform runs no organization's add-on
	// micro-frontend (the hub's --organization-addon-ui).
	AddonUIAccessDisabled = "Disabled"
	// AddonUIAccessUnavailable: the hub could not read the add-on's
	// main.js; Message says why.
	AddonUIAccessUnavailable = "Unavailable"
)

const (
	// AddonUIApprovedDigestAnnotation, on a team workspace's kcp APIBinding
	// of an organization's add-on, is the Subresource Integrity digest of the
	// add-on's main.js a workspace admin approved for the workspace. The hub
	// writes it (AddonBinding spec.ui); tenants read it, and cannot write the
	// APIBinding. A new build of the add-on has another digest and needs
	// another approval.
	AddonUIApprovedDigestAnnotation = "extensions.railgrid.ai/ui-approved-digest"
	// AddonUIApprovedByAnnotation is the User who approved it.
	AddonUIApprovedByAnnotation = "extensions.railgrid.ai/ui-approved-by"
)

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// AddonBinding is one workspace's use of an add-on, as tenants see it
// through the extensions virtual workspace. It is never stored: creating one
// writes the kcp APIBinding to the add-on's APIExport into the workspace,
// deleting it removes that binding. metadata.name is the Addon's name.
//
// Updating it changes spec.ui alone: a workspace admin's approval of an
// organization add-on's micro-frontend, stored on the APIBinding as
// AddonUIApprovedDigestAnnotation.
type AddonBinding struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AddonBindingSpec   `json:"spec,omitempty"`
	Status AddonBindingStatus `json:"status,omitempty"`
}

// AddonBindingSpec is what the workspace's admins decided about the add-on.
type AddonBindingSpec struct {
	// UI is the workspace's approval of an organization add-on's
	// micro-frontend. A core add-on's needs none.
	//
	// +optional
	UI *AddonBindingUI `json:"ui,omitempty"`
}

// AddonBindingUI is an approval of one build of an organization add-on's
// micro-frontend for the workspace.
//
// The micro-frontend runs in the console's own document, with everything
// the signed-in person may do, so the members of a workspace run only a
// build an admin of it approved: the exact bytes of main.js, named by their
// digest. The add-on's authors run theirs without one.
type AddonBindingUI struct {
	// ApprovedDigest is the Subresource Integrity digest
	// ("sha384-<base64>") of the main.js approved: status.ui.digest when
	// the admin looked. An approval is accepted only for the build the hub
	// serves now; empty withdraws it.
	//
	// +optional
	ApprovedDigest string `json:"approvedDigest,omitempty"`
	// ApprovedBy is the User who approved it. The hub sets it; what a
	// caller writes here is ignored.
	//
	// +optional
	ApprovedBy string `json:"approvedBy,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// AddonBindingList is a list of AddonBindings.
type AddonBindingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AddonBinding `json:"items"`
}

// AddonBindingStatus is the observed state of an AddonBinding.
type AddonBindingStatus struct {
	// Phase is Binding until kcp serves the add-on's API in the workspace,
	// then Bound.
	Phase string `json:"phase,omitempty"`
	// Export is the APIExport the workspace is bound to.
	Export string `json:"export,omitempty"`
	// UI is what the caller's console may load of an organization add-on's
	// micro-frontend. It is the caller's own: it is filled for a single
	// AddonBinding read with get, and left unset in a list, for a core
	// add-on (whose micro-frontend the console always loads) and for an
	// add-on without one.
	//
	// +optional
	UI *AddonBindingUIStatus `json:"ui,omitempty"`
}

// AddonBindingUIStatus is the caller's access to an organization add-on's
// micro-frontend in the workspace.
type AddonBindingUIStatus struct {
	// Access is Allowed, ApprovalRequired, AuthorsOnly, Disabled or
	// Unavailable.
	Access string `json:"access"`
	// Digest is the Subresource Integrity digest ("sha384-<base64>") of the
	// add-on's main.js as the hub read it now: what an approval names, and
	// what the console pins the script to.
	//
	// +optional
	Digest string `json:"digest,omitempty"`
	// Script is where the caller's console loads main.js from, on its own
	// origin, while Access is Allowed. It serves those exact bytes, and only
	// for a few minutes: read the AddonBinding again for a new one.
	//
	// +optional
	Script string `json:"script,omitempty"`
	// Author says the caller is one of the add-on's authors: an admin of
	// its workspace by a membership of their own. Authors run every build
	// of it.
	//
	// +optional
	Author bool `json:"author,omitempty"`
	// Development says the add-on was asked for as a development add-on
	// (an App Studio project's sandbox): it runs for its authors alone, and
	// cannot be approved for a workspace.
	//
	// +optional
	Development bool `json:"development,omitempty"`
	// CanApprove says the caller may approve this build for the workspace:
	// they are its admin, and the add-on can be approved.
	//
	// +optional
	CanApprove bool `json:"canApprove,omitempty"`
	// Message says why Access is not Allowed.
	//
	// +optional
	Message string `json:"message,omitempty"`
}
