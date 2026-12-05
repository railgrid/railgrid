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

// Webhook sources: who sends to the URL. Both are the same inbound POST;
// github only tells the portal to offer GitHub's event catalog to the
// Triggers routing from it.
const (
	WebhookSourceWebhook = "webhook"
	WebhookSourceGitHub  = "github"
)

// WebhookDeliveriesFinalizer holds a Webhook until its deliveries, kept by
// the add-on under the webhook's UID, are purged.
const WebhookDeliveriesFinalizer = "agents.ai.railgrid.ai/webhook-deliveries"

// WebhookDeliveryUnrouted is the rollup outcome of a delivery to a Webhook no
// Trigger routes from. The others are route outcomes: fired when any route
// fired, else failed when any failed, else filtered.
const WebhookDeliveryUnrouted = "unrouted"

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=webhooks,singular=webhook,scope=Cluster,shortName=wh
// +kubebuilder:printcolumn:name="Source",type=string,JSONPath=".spec.source"
// +kubebuilder:printcolumn:name="LastReceived",type=date,JSONPath=".status.lastReceived"
// +kubebuilder:printcolumn:name="Routes",type=string,JSONPath=".status.routes[*].name"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Webhook is one inbound URL and the record of what arrived at it. Any
// number of Triggers route from it, each with its own filter, so one GitHub
// webhook can drive a reviewer on pull requests and a releaser on tags.
type Webhook struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   WebhookSpec   `json:"spec,omitempty"`
	Status WebhookStatus `json:"status,omitempty"`
}

// WebhookSpec is the user-authored webhook configuration.
type WebhookSpec struct {
	// Source is webhook (anything that can POST) or github.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=webhook;github
	Source string `json:"source"`

	// DisplayName is a label for the portal.
	// +optional
	// +kubebuilder:validation:MaxLength=100
	DisplayName string `json:"displayName,omitempty"`

	// DeliveryRetention is how many recent deliveries the add-on keeps, so the
	// portal can show what came in and why it did not fire. Unset is 200; 0
	// keeps nothing.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=1000
	DeliveryRetention *int32 `json:"deliveryRetention,omitempty"`

	// RecordBodies says whether a kept delivery keeps its payload, which is
	// whatever the sender posted and anyone who can read the Webhook can read.
	// Unset is true.
	// +optional
	RecordBodies *bool `json:"recordBodies,omitempty"`
}

// WebhookDeliverySummary is the most recent delivery, as status reports it.
type WebhookDeliverySummary struct {
	// Time is when it arrived.
	Time metav1.Time `json:"time"`
	// Outcome is the rollup over the routes: fired, failed, unrouted or
	// filtered.
	Outcome string `json:"outcome"`
	// Reason explains a delivery that did not fire.
	// +optional
	Reason string `json:"reason,omitempty"`
	// DeliveryID is the add-on's id for it (webhooks/{name}/deliveries/{id}).
	// +optional
	DeliveryID string `json:"deliveryID,omitempty"`
	// Routed is how many triggers it was offered to.
	// +optional
	Routed int32 `json:"routed,omitempty"`
	// Fired is how many of those started a run.
	// +optional
	Fired int32 `json:"fired,omitempty"`
}

// WebhookRoute names one Trigger routing from a webhook.
type WebhookRoute struct {
	// Name is the Trigger's name.
	Name string `json:"name"`
}

// WebhookStatus is the observed webhook state.
type WebhookStatus struct {
	// URL is where senders POST. Its last segment is a token derived from the
	// webhook's workspace and name, so it is the webhook's whole credential
	// and a webhook recreated under its name answers the same URL. Empty
	// until the add-on has a public address.
	// +optional
	URL string `json:"url,omitempty"`
	// LastReceived is the most recent authenticated delivery, coalesced: a
	// burst with one outcome updates it at most once a minute.
	// +optional
	LastReceived *metav1.Time `json:"lastReceived,omitempty"`
	// LastDelivery summarises it.
	// +optional
	LastDelivery *WebhookDeliverySummary `json:"lastDelivery,omitempty"`
	// Routes are the Triggers whose spec.webhookRef names this webhook.
	// +optional
	// +listType=map
	// +listMapKey=name
	Routes []WebhookRoute `json:"routes,omitempty"`
	// Conditions: Validated (see conditions.go).
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// WebhookList contains a list of Webhooks.
type WebhookList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Webhook `json:"items"`
}
