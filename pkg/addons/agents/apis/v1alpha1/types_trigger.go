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

// Trigger delivery outcomes: what one routed trigger made of one delivery.
const (
	// TriggerDeliveryFired: the delivery passed the filter and a Run was
	// created for it.
	TriggerDeliveryFired = "fired"
	// TriggerDeliveryFiltered: spec.filter rejected it; it was acked.
	TriggerDeliveryFiltered = "filtered"
	// TriggerDeliverySuspended: it arrived while spec.suspend was set.
	TriggerDeliverySuspended = "suspended"
	// TriggerDeliveryNoTask: the trigger has no task, so nothing to run.
	TriggerDeliveryNoTask = "noTask"
	// TriggerDeliveryFailed: it passed every check but the Run could not be
	// created; the sender was told to retry.
	TriggerDeliveryFailed = "failed"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=triggers,singular=trigger,scope=Cluster,shortName=trig
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=".spec.agentRef"
// +kubebuilder:printcolumn:name="Webhook",type=string,JSONPath=".spec.webhookRef"
// +kubebuilder:printcolumn:name="LastFired",type=date,JSONPath=".status.lastFired"
// +kubebuilder:printcolumn:name="Suspended",type=boolean,JSONPath=".spec.suspend"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Trigger runs an agent on an external event, the event half of what
// Schedule does on a clock. Events arrive at a Webhook (spec.webhookRef);
// every Trigger routing from it judges each delivery with its own filter.
type Trigger struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   TriggerSpec   `json:"spec,omitempty"`
	Status TriggerStatus `json:"status,omitempty"`
}

// TriggerSpec is the user-authored trigger configuration.
type TriggerSpec struct {
	// AgentRef names the Agent this trigger runs.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	AgentRef string `json:"agentRef"`

	// WebhookRef names the Webhook this trigger routes from.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	WebhookRef string `json:"webhookRef"`

	// Filter narrows which deliveries fire the trigger; every key must pass.
	// "eventType" matches the event header (X-GitHub-Event, X-Event-Type) or
	// the body's top-level type/action, "action" the body's top-level action,
	// "repository" the body's repository.full_name, "match" a substring of the
	// raw payload and "header.<name>" a request header. eventType, action and
	// repository take a comma-separated any-of list.
	// +optional
	Filter map[string]string `json:"filter,omitempty"`

	// Task is the prompt a fire runs. The payload is handed to the run as
	// quarantined input after it.
	// +optional
	// +kubebuilder:validation:MaxLength=32768
	Task string `json:"task,omitempty"`

	// ChannelRef is the role, in the agent's spec.channels, the output goes
	// to. Empty is the agent's primary channel.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	ChannelRef string `json:"channelRef,omitempty"`

	// Session configures the assistant session created for each trigger run
	// (title, folder or project placement).
	// +optional
	Session *RunSessionSettings `json:"session,omitempty"`

	// Suspend halts firing without deleting the trigger.
	// +optional
	Suspend bool `json:"suspend,omitempty"`
}

// TriggerDeliverySummary is the most recent delivery routed to the trigger.
type TriggerDeliverySummary struct {
	// Time is when it arrived.
	Time metav1.Time `json:"time"`
	// Outcome is fired, filtered, suspended, noTask or failed.
	Outcome string `json:"outcome"`
	// Reason explains a delivery that did not fire.
	// +optional
	Reason string `json:"reason,omitempty"`
	// DeliveryID is the add-on's id for it, in the webhook's deliveries.
	// +optional
	DeliveryID string `json:"deliveryID,omitempty"`
}

// TriggerStatus is the observed trigger state.
type TriggerStatus struct {
	// LastFired is the most recent time a delivery started a run.
	// +optional
	LastFired *metav1.Time `json:"lastFired,omitempty"`
	// LastRunName is the Run that fire created.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	LastRunName string `json:"lastRunName,omitempty"`
	// LastReceived is the most recent delivery routed here, fired or not,
	// coalesced like the webhook's.
	// +optional
	LastReceived *metav1.Time `json:"lastReceived,omitempty"`
	// LastDelivery summarises it.
	// +optional
	LastDelivery *TriggerDeliverySummary `json:"lastDelivery,omitempty"`
	// Conditions: Validated (see conditions.go).
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// TriggerList contains a list of Triggers.
type TriggerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Trigger `json:"items"`
}
