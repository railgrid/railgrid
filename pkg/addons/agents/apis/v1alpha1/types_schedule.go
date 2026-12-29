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
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Schedule types.
const (
	// ScheduleTypeCron runs a task or add-on verb on a recurring cron expression.
	ScheduleTypeCron = "cron"
	// ScheduleTypeWakeup runs once at a time ("check again in 2h").
	ScheduleTypeWakeup = "wakeup"
	// ScheduleTypeHeartbeat runs a standing checklist on a recurring pulse,
	// quiet unless something is actionable. Only supported for agentRef schedules.
	ScheduleTypeHeartbeat = "heartbeat"
)

// Schedule addonVerb condition and reasons.
const (
	// ConditionVerbInvoked reports the outcome of the most recent addonVerb
	// fire (identified by status.lastRunName / Idempotency-Key).
	ConditionVerbInvoked = "VerbInvoked"

	// ReasonInvoked: the target add-on verb returned a 2xx response.
	ReasonInvoked = "Invoked"
	// ReasonRetrying: a transient error (network, 5xx, 429, or retryable: true)
	// occurred; the controller will retry within the retry window reusing the
	// same Idempotency-Key.
	ReasonRetrying = "Retrying"
	// ReasonForbidden: the schedule's ServiceAccount was denied by RBAC (403);
	// this fire is not retried.
	ReasonForbidden = "Forbidden"
	// ReasonUnauthorized: the minted token was rejected (401); not retried.
	ReasonUnauthorized = "Unauthorized"
	// ReasonBadRequest: the target add-on rejected the request (400); not retried.
	ReasonBadRequest = "BadRequest"
	// ReasonInvocationFailed: a non-retryable error prevented invoking the verb.
	ReasonInvocationFailed = "InvocationFailed"
)

// ScheduleVerbStatus outcomes.
const (
	ScheduleVerbOutcomeSucceeded = "Succeeded"
	ScheduleVerbOutcomeRetrying  = "Retrying"
	ScheduleVerbOutcomeFailed    = "Failed"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=schedules,singular=schedule,scope=Cluster,shortName=sched
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=".spec.agentRef"
// +kubebuilder:printcolumn:name="Verb",type=string,JSONPath=".spec.addonVerb.verb"
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=".spec.type"
// +kubebuilder:printcolumn:name="Schedule",type=string,JSONPath=".spec.schedule"
// +kubebuilder:printcolumn:name="NextRun",type=string,JSONPath=".status.nextRun"
// +kubebuilder:printcolumn:name="Suspended",type=boolean,JSONPath=".spec.suspend"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Schedule runs an agent or invokes an add-on verb on its own clock: a
// recurring cron task, a one-shot wakeup, or (for agents) a periodic heartbeat.
// Its fire times are on its status, so a restart or a new leader derives the
// same answer from the same state; every agent fire is a Run, and every
// addonVerb fire carries its fire ID as an Idempotency-Key.
type Schedule struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ScheduleSpec   `json:"spec,omitempty"`
	Status ScheduleStatus `json:"status,omitempty"`
}

// ScheduleAddonVerbTarget identifies a workspace add-on custom verb invoked on
// each schedule fire:
// POST /clusters/<cluster>/apis/<group>/<version>/<resource>/<name>/<verb>
// with body {"input": <input>} and Idempotency-Key: <fireID>.
type ScheduleAddonVerbTarget struct {
	// Group is the API group of the target add-on resource (e.g. "crm.acme.io").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Group string `json:"group"`

	// Version is the API version of the target add-on resource. Defaults to
	// "v1alpha1" when omitted.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	Version string `json:"version,omitempty"`

	// Resource is the plural resource name of the target kind (e.g. "syncjobs").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Resource string `json:"resource"`

	// Name is the cluster-scoped object name to invoke the verb on.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Verb is the custom subresource verb name (e.g. "sync").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Verb string `json:"verb"`

	// Input is an optional JSON payload sent inside {"input": <input>}. When
	// omitted, {"input": {}} is sent.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input *apiextensionsv1.JSON `json:"input,omitempty"`

	// ServiceAccountRef optionally names a workspace ServiceAccount (in the
	// default namespace) whose RBAC governs the verb call via a short-lived
	// TokenRequest. When omitted, the controller creates and uses a dedicated
	// per-schedule ServiceAccount recorded in status.serviceAccount. Verb calls
	// never run as cluster-admin.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	ServiceAccountRef string `json:"serviceAccountRef,omitempty"`
}

// ScheduleSpec is the user-authored schedule configuration.
type ScheduleSpec struct {
	// AgentRef names the Agent this schedule runs. Mutually exclusive with
	// AddonVerb.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	AgentRef string `json:"agentRef,omitempty"`

	// AddonVerb configures a workspace add-on custom verb invoked directly on
	// each fire without creating an Agent Run. Mutually exclusive with AgentRef;
	// only supported for cron and wakeup schedules.
	// +optional
	AddonVerb *ScheduleAddonVerbTarget `json:"addonVerb,omitempty"`

	// Type is cron, wakeup, or heartbeat.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=cron;wakeup;heartbeat
	Type string `json:"type"`

	// Schedule is a 5-field cron expression, for cron and heartbeat.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Schedule string `json:"schedule,omitempty"`

	// TimeZone is the IANA time zone the cron expression is read in
	// ("Europe/Vilnius"). Empty is UTC.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	TimeZone string `json:"timeZone,omitempty"`

	// RunAt is when a wakeup fires.
	// +optional
	RunAt *metav1.Time `json:"runAt,omitempty"`

	// Task is the prompt each fire of a cron or wakeup schedule runs.
	// +optional
	// +kubebuilder:validation:MaxLength=32768
	Task string `json:"task,omitempty"`

	// ChannelRef is the role, in the agent's spec.channels, the output goes
	// to. Empty is the agent's primary channel.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	ChannelRef string `json:"channelRef,omitempty"`

	// Session configures the assistant session created when this schedule
	// first starts a conversation (title, folder or project placement).
	// +optional
	Session *RunSessionSettings `json:"session,omitempty"`

	// Checklist is the standing markdown a heartbeat reviews on each pulse.
	// +optional
	// +kubebuilder:validation:MaxLength=32768
	Checklist string `json:"checklist,omitempty"`

	// Suspend halts firing without deleting the schedule.
	// +optional
	Suspend bool `json:"suspend,omitempty"`
}

// ScheduleVerbStatus records the outcome of the most recent addonVerb fire.
type ScheduleVerbStatus struct {
	// FireID is the fire identifier sent as Idempotency-Key (matches
	// status.lastRunName).
	// +optional
	// +kubebuilder:validation:MaxLength=253
	FireID string `json:"fireID,omitempty"`
	// StatusCode is the HTTP status returned by the verb endpoint (0 on
	// transport error).
	// +optional
	StatusCode int `json:"statusCode,omitempty"`
	// Outcome is Succeeded, Retrying, or Failed.
	// +optional
	// +kubebuilder:validation:Enum=Succeeded;Retrying;Failed
	Outcome string `json:"outcome,omitempty"`
	// ErrorCode is the structured error code when the verb returned an error
	// envelope or Kubernetes Status reason.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	ErrorCode string `json:"errorCode,omitempty"`
	// Message is a bounded summary of the invocation outcome.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Message string `json:"message,omitempty"`
	// Attempts is the number of invocation attempts made for FireID.
	// +optional
	Attempts int32 `json:"attempts,omitempty"`
	// LastAttemptAt is when the most recent invocation attempt finished.
	// +optional
	LastAttemptAt *metav1.Time `json:"lastAttemptAt,omitempty"`
}

// ScheduleStatus is the observed schedule state.
type ScheduleStatus struct {
	// ObservedGeneration is the spec generation NextRun was derived from. An
	// edited schedule derives it again.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// NextRun is the next planned fire.
	// +optional
	NextRun *metav1.Time `json:"nextRun,omitempty"`
	// LastRun is the most recent fire.
	// +optional
	LastRun *metav1.Time `json:"lastRun,omitempty"`
	// LastRunName is the Run the most recent fire created, or the fire ID
	// (Idempotency-Key) for addonVerb schedules.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	LastRunName string `json:"lastRunName,omitempty"`
	// ServiceAccount is the workspace ServiceAccount used to mint short-lived
	// tokens for addonVerb fires. Unset for agentRef schedules.
	// +optional
	ServiceAccount *ServiceAccountReference `json:"serviceAccount,omitempty"`
	// LastVerbStatus records the outcome of the most recent addonVerb fire.
	// Unset for agentRef schedules.
	// +optional
	LastVerbStatus *ScheduleVerbStatus `json:"lastVerbStatus,omitempty"`
	// DisabledReason is set when the schedule cannot fire as written: a cron
	// expression or time zone that does not parse, nothing to run.
	// +optional
	DisabledReason string `json:"disabledReason,omitempty"`
	// Conditions: Validated, RunCreated (agentRef), VerbInvoked (addonVerb).
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// ScheduleList contains a list of Schedules.
type ScheduleList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Schedule `json:"items"`
}
