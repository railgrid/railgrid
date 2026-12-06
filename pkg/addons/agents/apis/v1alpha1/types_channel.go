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

// Channel types.
const (
	ChannelTelegram = "telegram"
	ChannelSlack    = "slack"
	ChannelDiscord  = "discord"
	ChannelSMTP     = "smtp"
)

// Keys of a Channel's Secret.
const (
	// SecretKeyToken is the bot token (telegram, slack, discord) or the SMTP
	// password.
	SecretKeyToken = "token"
	// SecretKeySigningSecret is Slack's signing secret, which verifies what
	// Slack posts to the channel's inbound URL.
	SecretKeySigningSecret = "signing_secret"
)

// ChannelFinalizer holds a Channel until what it left outside kcp is gone:
// the chats' sessions and the telegram webhook registration, and an OAuth
// grant revoked. The Channel reconciler adds it before it registers
// anything.
const ChannelFinalizer = "agents.ai.railgrid.ai/channel"

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=channels,singular=channel,scope=Cluster,shortName=chan
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=".spec.type"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Channel is a chat an Agent talks on: a Telegram bot, a Slack app, a Discord
// bot or webhook, or an email address. Its credential is a Secret in the
// workspace, labelled railgrid.ai/owner: ai like every assistant credential;
// this object carries the type and what is not secret. An Agent names it in
// spec.channels; a Channel belongs to one Agent at most, since an inbound
// message has to reach exactly one.
type Channel struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ChannelSpec   `json:"spec,omitempty"`
	Status ChannelStatus `json:"status,omitempty"`
}

// ChannelSpec is the user-authored channel configuration.
type ChannelSpec struct {
	// Type is telegram, slack, discord or smtp.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=telegram;slack;discord;smtp
	Type string `json:"type"`

	// DisplayName is a label for the portal.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// SecretRef names the Secret, in the default namespace, holding the
	// credential: "token" (the bot token or SMTP password), and for Slack
	// "signing_secret". A Slack or Discord incoming-webhook target needs
	// none.
	// +optional
	SecretRef *LocalObjectReference `json:"secretRef,omitempty"`

	// Target is where messages go: a Telegram chat id, a Slack or Discord
	// channel id or incoming-webhook URL, or an email address.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	Target string `json:"target,omitempty"`

	// Config is what else the type needs that is not secret: for smtp host,
	// port, from, username and subject.
	// +optional
	Config map[string]string `json:"config,omitempty"`

	// Receive points a telegram bot's webhook at the channel's inbound URL,
	// so what people write to the bot reaches the Agent: the Channel
	// reconciler registers it with Telegram (status.inboundRegistered, the
	// InboundRegistered condition), redoes it when the token or the URL
	// changes, and unregisters it when this is unset or the Channel is
	// deleted. The enable-inbound verb sets it. A slack channel receives at
	// its inbound URL once a person pastes it into the Slack app, and a
	// discord one over the gateway, so neither reads it.
	// +optional
	Receive bool `json:"receive,omitempty"`
}

// ChannelStatus is the observed channel state.
type ChannelStatus struct {
	// ObservedGeneration is the generation the conditions are about.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// InboundURL is where the chat service posts what people write, for
	// telegram and slack: the add-on's public address and a token derived
	// from the channel's workspace and name. Empty until the add-on has a
	// public address.
	// +optional
	InboundURL string `json:"inboundURL,omitempty"`
	// AgentRef is the Agent that talks on this channel.
	// +optional
	AgentRef string `json:"agentRef,omitempty"`
	// InboundRegistered is a fingerprint of the webhook registration the
	// chat service holds for the channel (its URL, secret token and bot
	// token, hashed): empty when none is. A spec, token or address that no
	// longer matches it is registered again.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	InboundRegistered string `json:"inboundRegistered,omitempty"`
	// Conditions: Validated, CredentialResolved and Ready (see
	// conditions.go).
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// ChannelList contains a list of Channels.
type ChannelList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Channel `json:"items"`
}

// Inbound reports whether the type receives messages on an inbound URL.
func (s *ChannelSpec) Inbound() bool {
	return s.Type == ChannelTelegram || s.Type == ChannelSlack
}
