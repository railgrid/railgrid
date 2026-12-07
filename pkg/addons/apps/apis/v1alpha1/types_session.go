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

// SessionFinalizer guards what a Session's conversation keeps outside kcp:
// its engine session, turns, transcript and attachments. The Session
// reconciler purges them before it lets the Session go
// (controllers/session).
const SessionFinalizer = "apps.ai.railgrid.ai/conversation"

// Session is one conversation with a project's assistant, as the control
// plane sees it. The assistant's store holds the conversation; the Session is
// its projection, so `kubectl get sessions` tells the truth without reading
// the store. It belongs to the person who started it (ActorID), and to its
// Project, which owns it: deleting the project deletes its sessions.
//
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories=railgrid
// +kubebuilder:printcolumn:name="Project",type=string,JSONPath=".spec.projectRef"
// +kubebuilder:printcolumn:name="Title",type=string,JSONPath=".status.title"
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
type Session struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   SessionSpec   `json:"spec"`
	Status SessionStatus `json:"status,omitempty"`
}

// SessionSpec says which conversation a Session is.
type SessionSpec struct {
	// ProjectRef names the Project the conversation belongs to.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	ProjectRef string `json:"projectRef"`

	// ThreadID is the assistant store's session this Session projects.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	ThreadID string `json:"threadID"`

	// ActorID is the person the conversation belongs to. Nobody else sees it.
	// +optional
	ActorID string `json:"actorID,omitempty"`

	// Title is the title the conversation is created with. The
	// conversation's current one is status.title.
	// +optional
	// +kubebuilder:validation:MaxLength=512
	Title string `json:"title,omitempty"`

	// Settings are the settings the conversation is created with (its
	// approval mode, say), opaque to the control plane.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Settings *runtime.RawExtension `json:"settings,omitempty"`
}

// SessionStatus mirrors the conversation's state in the store. The Session
// reconciler is its only writer; phase is set once the conversation exists
// in the store.
type SessionStatus struct {
	// Title is the conversation's title.
	// +optional
	Title string `json:"title,omitempty"`

	// Phase is active or archived.
	// +optional
	Phase string `json:"phase,omitempty"`

	// ActiveTurnID is the turn in flight, empty when idle.
	// +optional
	ActiveTurnID string `json:"activeTurnID,omitempty"`

	// ActiveTurnStatus is the state of the turn in flight.
	// +optional
	ActiveTurnStatus string `json:"activeTurnStatus,omitempty"`

	// ObservedEventSeq is the last event of the conversation's journal the
	// mirror counted turns up to, so a turn is counted once however often it
	// is observed.
	// +optional
	// +kubebuilder:validation:Minimum=0
	ObservedEventSeq int64 `json:"observedEventSeq,omitempty"`

	// UpdatedAt is the last store update the mirror observed.
	// +optional
	UpdatedAt *metav1.Time `json:"updatedAt,omitempty"`

	// TurnCount is how many turns the conversation has.
	// +optional
	// +kubebuilder:validation:Minimum=0
	TurnCount int32 `json:"turnCount,omitempty"`

	// LastActivityAt is when the conversation last moved. Retention is
	// measured from it.
	// +optional
	LastActivityAt *metav1.Time `json:"lastActivityAt,omitempty"`
}

// SessionList is a list of Sessions.
//
// +kubebuilder:object:root=true
type SessionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Session `json:"items"`
}
