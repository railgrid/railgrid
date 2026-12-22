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

// Conditions. The schema cannot see across objects (does this agentRef
// exist? may this agent use that Model?), so the reconcilers say what is
// wrong on the object, where its author and the portal see it.
const (
	// ConditionValidated: is the spec usable as written? On every kind.
	ConditionValidated = "Validated"
	// ConditionReady: an Agent that can run, a Channel that can send. The
	// conjunction of the kind's other conditions.
	ConditionReady = "Ready"

	// ConditionIdentityReady: the Agent's ServiceAccount exists and is
	// recorded in status.serviceAccount.
	ConditionIdentityReady = "IdentityReady"
	// ConditionModelUsable: a usable Model the Agent names exists and is
	// Ready (the primary Model or a ready fallback for Model runtimes; the
	// primary Model for Harness runtimes, where all named Models must share
	// one coding-harness provider type).
	ConditionModelUsable = "ModelUsable"
	// ConditionToolConnectionsUsable: every ToolConnection the Agent names
	// exists.
	ConditionToolConnectionsUsable = "ToolConnectionsUsable"
	// ConditionPermissionsReady: the ClusterRole and ClusterRoleBinding the
	// add-on keeps for the Agent's ServiceAccount grant what the Agent names,
	// and kcp, asked now, lets the ServiceAccount do each of it.
	ConditionPermissionsReady = "PermissionsReady"
	// ConditionSkillsResolved: every Skill the Agent names exists.
	ConditionSkillsResolved = "SkillsResolved"
	// ConditionChannelsResolved: every Channel the Agent names exists and
	// belongs to no other Agent.
	ConditionChannelsResolved = "ChannelsResolved"
	// ConditionBackendReady: a harness Agent's edge exists. A Model Agent's
	// backend is its Model, which ModelUsable covers.
	ConditionBackendReady = "BackendReady"

	// ConditionCredentialResolved: a Channel's Secret is there with the keys
	// its type needs.
	ConditionCredentialResolved = "CredentialResolved"

	// ConditionTurnStarted: the Run's turn was handed to the assistant
	// engine. Reason RetryScheduled is a run whose turn failed before
	// anything ran, waiting for its next attempt.
	ConditionTurnStarted = "TurnStarted"
	// ConditionWorking: the Run's turn is running now. Its
	// lastTransitionTime is when the current stretch began, which the Run's
	// deadline is measured from; time spent waiting on a person does not
	// count.
	ConditionWorking = "Working"
	// ConditionDeadlineExceeded: the run ran past its agent's
	// limits.timeoutSeconds and was stopped.
	ConditionDeadlineExceeded = "DeadlineExceeded"
	// ConditionStructuredResult: the answer of a run asked for a
	// resultSchema, judged: reason Valid (the message carries its digest and
	// size), Missing or Invalid.
	ConditionStructuredResult = "StructuredResult"
	// ConditionCallbackDelivered: the run's callback was told it ended
	// (True), is being retried (False, DeliveryRetrying), or was given up on
	// (False, DeliveryFailed).
	ConditionCallbackDelivered = "CallbackDelivered"
	// ConditionDelivered: an unattended run's answer was posted to its
	// channel (True; status.delivered is set with it), is being sent (False,
	// Delivering: the claim made before sending), is being retried (False,
	// DeliveryRetrying), or was given up on (False, DeliveryFailed).
	ConditionDelivered = "Delivered"
	// ConditionAnnounced: everything a run's end is told to (its channel,
	// its callback) is settled and what was kept for it forgotten; nothing
	// more happens to the Run.
	ConditionAnnounced = "Announced"
	// ConditionApprovalNotified: the channel was told the run waits on a
	// person; the message names the request, so each one is told once.
	ConditionApprovalNotified = "ApprovalNotified"
	// ConditionCancelRequested: somebody asked the run to stop (the cancel
	// verb, the chat's /cancel, a parent's end); the Run reconciler stops its
	// turn and ends it.
	ConditionCancelRequested = "CancelRequested"

	// ConditionDelegatesResolved: every Agent in an Agent's spec.delegates is
	// there and Ready. It is not part of Ready: an agent whose delegate is
	// away still runs, and its delegate tool says so when called.
	ConditionDelegatesResolved = "DelegatesResolved"
	// ConditionSelfConfigured: the last change an Agent made to its own
	// configuration (or its Triggers and Schedules), and by which turn. True
	// once it has made one; the record of each call is the turn's tool-call
	// ledger.
	ConditionSelfConfigured = "SelfConfigured"

	// ConditionGatewayConnected: a discord Channel with a bot token holds
	// its Discord gateway connection open, which is how it receives. Set on
	// discord Channels that receive only.
	ConditionGatewayConnected = "GatewayConnected"
	// ConditionInboundRegistered: a telegram Channel that receives has its
	// bot's webhook pointed at the channel's inbound URL. Set on telegram
	// Channels with spec.receive only.
	ConditionInboundRegistered = "InboundRegistered"
	// ConditionCleanedUp: set on a Channel being deleted whose chat service
	// could not be told (reason GaveUp) before it was let go anyway.
	ConditionCleanedUp = "CleanedUp"
)

// Reasons.
const (
	ReasonValid       = "Valid"
	ReasonReady       = "Ready"
	ReasonNotReady    = "NotReady"
	ReasonInvalidSpec = "InvalidSpec"

	// ReasonIdentityPending: the ServiceAccount is not created yet.
	ReasonIdentityPending = "IdentityPending"
	// ReasonPermissionsPending: the role, the binding or kcp's authorizer
	// does not give the ServiceAccount what the Agent names yet.
	ReasonPermissionsPending = "PermissionsPending"
	// ReasonNotFound: a referenced object is not there.
	ReasonNotFound = "NotFound"
	// ReasonModelNotReady: a referenced Model's Ready is not True.
	ReasonModelNotReady = "ModelNotReady"
	// ReasonNotAHarnessCredential: a harness Agent's ModelProvider does not
	// match its configured harness type (claude-code, codex, or antigravity).
	ReasonNotAHarnessCredential = "NotAHarnessCredential"
	// ReasonHarnessNotReady: a harness Agent's server does not report
	// the configured harness ready in status.harnesses.
	ReasonHarnessNotReady = "HarnessNotReady"
	// ReasonHarnessHostAuthDisabled: an Agent using host-authenticated harness
	// auth targets an edge that has not enabled hostAuthHarnesses for that harness.
	ReasonHarnessHostAuthDisabled = "HarnessHostAuthDisabled"
	// ReasonHarnessHostAuthRequired: an Agent using host-authenticated harness
	// auth targets an edge whose runner is not signed in.
	ReasonHarnessHostAuthRequired = "HarnessHostAuthRequired"
	// ReasonChannelConflict: a Channel another Agent already talks on.
	ReasonChannelConflict = "ChannelConflict"
	// ReasonUnknownAgentRef: an agentRef naming no Agent.
	ReasonUnknownAgentRef = "UnknownAgentRef"
	// ReasonUnknownWebhookRef: a Trigger's webhookRef naming no Webhook.
	ReasonUnknownWebhookRef = "UnknownWebhookRef"
	// ReasonUnknownFilterKey: a filter key the matcher ignores, which makes
	// a typo a filter that lets everything through.
	ReasonUnknownFilterKey = "UnknownFilterKey"
	// ReasonSecretMissing and ReasonSecretIncomplete: a Channel's Secret is
	// not there (or not labelled for the add-on), or lacks a key.
	ReasonSecretMissing    = "SecretMissing"
	ReasonSecretIncomplete = "SecretIncomplete"
	// ReasonRetryScheduled: the run's turn failed before anything ran; the
	// next attempt starts after a backoff.
	ReasonRetryScheduled = "RetryScheduled"
	// ReasonRetriesExhausted: the run failed on every attempt it had.
	ReasonRetriesExhausted = "RetriesExhausted"
	// ReasonDeadlineExceeded: the run ran past its time limit.
	ReasonDeadlineExceeded = "DeadlineExceeded"
	// ReasonResultValid, ReasonResultMissing and ReasonResultInvalid judge a
	// structured answer.
	ReasonResultValid   = "Valid"
	ReasonResultMissing = "Missing"
	ReasonResultInvalid = "Invalid"
	// ReasonDelivered, ReasonDeliveryRetrying and ReasonDeliveryFailed say
	// how a channel post or a callback went.
	ReasonDelivered        = "Delivered"
	ReasonDelivering       = "Delivering"
	ReasonDeliveryRetrying = "DeliveryRetrying"
	ReasonDeliveryFailed   = "DeliveryFailed"
	// ReasonCancelled: a run stopped because somebody asked
	// (ConditionCancelRequested).
	ReasonCancelled = "Cancelled"
	// ReasonGaveUp: a cleanup that kept failing was abandoned.
	ReasonGaveUp = "GaveUp"
	// ReasonRegistered and ReasonRegistrationFailed say how pointing a
	// chat service at a channel went.
	ReasonRegistered         = "Registered"
	ReasonRegistrationFailed = "RegistrationFailed"
	// ReasonTokenRefreshFailed: a Channel's OAuth token is due and could not
	// be refreshed.
	ReasonTokenRefreshFailed = "TokenRefreshFailed"
	// ReasonGatewayFailed: the Discord gateway refused the connection.
	ReasonGatewayFailed = "GatewayFailed"
	// ReasonGatewayConnected: the Discord gateway connection is open.
	ReasonGatewayConnected = "Connected"
	// ReasonStartFailed: the engine refused to start the turn.
	ReasonStartFailed = "StartFailed"
	// ReasonAgentNotReady: the Run's Agent cannot run.
	ReasonAgentNotReady = "AgentNotReady"
	// ReasonDelegateNotReady: a delegate the Agent names is there but not
	// Ready.
	ReasonDelegateNotReady = "DelegateNotReady"
	// ReasonSelfDelegate: an Agent names itself as its delegate.
	ReasonSelfDelegate = "SelfDelegate"
	// ReasonSelfConfigured: the agent changed its own configuration.
	ReasonSelfConfigured = "Changed"
	// ReasonParentEnded: a delegated Run stopped because the turn that
	// handed it over ended.
	ReasonParentEnded = "ParentEnded"
)
