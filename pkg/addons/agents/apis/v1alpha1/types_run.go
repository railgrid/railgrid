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

// Run triggers: what started a run.
const (
	RunTriggerSchedule  = "schedule"
	RunTriggerHeartbeat = "heartbeat"
	RunTriggerWakeup    = "wakeup"
	RunTriggerEvent     = "event"
	RunTriggerAPI       = "api"
	RunTriggerChannel   = "channel"
)

// Run phases. A run is Pending until its turn starts, Running while the turn
// works, PendingApproval while it waits on a person, and ends Succeeded,
// Failed or Aborted.
const (
	RunPhasePending         = "Pending"
	RunPhaseRunning         = "Running"
	RunPhasePendingApproval = "PendingApproval"
	RunPhaseSucceeded       = "Succeeded"
	RunPhaseFailed          = "Failed"
	RunPhaseAborted         = "Aborted"
)

// RunFinished reports whether nothing further happens to a run in phase.
func RunFinished(phase string) bool {
	return phase == RunPhaseSucceeded || phase == RunPhaseFailed || phase == RunPhaseAborted
}

// Delivery kinds: what submitted an unattended run.
const (
	DeliverySchedule = "schedule"
	DeliveryTrigger  = "trigger"
	DeliveryChannel  = "channel"
)

// RunAgentLabel carries a Run's spec.agentRef, so the runs of one agent are
// one label selector away.
const RunAgentLabel = "agents.ai.railgrid.ai/agent"

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=runs,singular=run,scope=Cluster
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=".spec.agentRef"
// +kubebuilder:printcolumn:name="Trigger",type=string,JSONPath=".spec.trigger"
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Started",type=date,JSONPath=".status.startedAt"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Run is one unattended turn of an Agent: what a Schedule, a Trigger, a
// channel message or the `run` verb asked for, and how it went.
//
// It is a projection. The turn the assistant engine runs is the record: its
// transcript, tool calls and journal are rows in the assistant store, and
// status here is what a tenant needs to ask about the run without reading
// them: the phase, the timings, what it cost. The engine's end of a turn
// writes it back.
//
// The add-on writes spec; a Run is the record of a request. Deleting one is
// how a run is discarded. Its owner is the Agent, so deleting the agent
// garbage-collects its runs.
type Run struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RunSpec   `json:"spec,omitempty"`
	Status RunStatus `json:"status,omitempty"`
}

// RunSpec is what the run was asked to do. It is written once.
//
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="a Run's spec is immutable"
type RunSpec struct {
	// AgentRef is the Agent the run executes.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	AgentRef string `json:"agentRef"`

	// Trigger is what started the run: schedule, heartbeat, wakeup, event,
	// api or channel.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=schedule;heartbeat;wakeup;event;api;channel
	Trigger string `json:"trigger"`

	// SessionID is the assistant session the turn continues. Empty starts a
	// session of its own.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	SessionID string `json:"sessionID,omitempty"`

	// Delivery is where the run's answer goes. It is part of the request: the
	// process that ends the turn has to know where to send it.
	// +optional
	Delivery *RunDelivery `json:"delivery,omitempty"`

	// IdempotencyKey is the caller's de-duplication token the run was
	// accepted under: the same key on the same agent is the same run.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	IdempotencyKey string `json:"idempotencyKey,omitempty"`

	// InputPreview is the opening of the task, so `kubectl get run -o yaml`
	// says what the run is about. The whole input, which can carry a webhook's
	// payload, is kept by the add-on and becomes the turn's first message.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	InputPreview string `json:"inputPreview,omitempty"`

	// HarnessSettings freezes the model and effort a harness run uses.
	// +optional
	HarnessSettings *RunHarnessSettings `json:"harnessSettings,omitempty"`

	// Repository makes the run a repository attempt on a harness agent: a
	// fresh clone of an approved commit instead of the agent's workspace.
	// +optional
	Repository *RunRepository `json:"repository,omitempty"`
}

// RunHarnessSettings records choices resolved before execution.
type RunHarnessSettings struct {
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Model string `json:"model,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=32
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}

// RunRepository is what a repository run runs against.
type RunRepository struct {
	// EnvironmentID identifies an opt-in reusable development checkout.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	EnvironmentID string `json:"environmentID,omitempty"`
	// RepositoryID is the repository's id on the runner.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	RepositoryID string `json:"repositoryID"`
	// BaseCommit is the approved commit the attempt starts from.
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{40}$`
	BaseCommit string `json:"baseCommit"`
	// CommitMessage is the subject of the exported commit; empty is the
	// runner's.
	// +optional
	// +kubebuilder:validation:MaxLength=200
	CommitMessage string `json:"commitMessage,omitempty"`
}

// RunDelivery is where a run's answer goes.
type RunDelivery struct {
	// Kind is what submitted the run: schedule, trigger or channel. Empty for
	// a run somebody started and is watching.
	// +optional
	// +kubebuilder:validation:MaxLength=32
	Kind string `json:"kind,omitempty"`
	// SourceName is the Schedule, Trigger or Channel that asked, or the
	// caller who did. A label, never a credential.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	SourceName string `json:"sourceName,omitempty"`
	// ReplyTarget pins the chat inside a channel (the Telegram chat, the
	// Slack thread) the question came from.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	ReplyTarget string `json:"replyTarget,omitempty"`
	// NotifyChannel is the role, in the agent's spec.channels, the answer goes
	// to. Empty is the agent's primary channel. It is resolved when the answer
	// is ready, so re-pointing a role takes effect at once.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	NotifyChannel string `json:"notifyChannel,omitempty"`
}

// RunStatus is what happened.
type RunStatus struct {
	// Phase is Pending, Running, PendingApproval, Succeeded, Failed or
	// Aborted.
	// +optional
	Phase string `json:"phase,omitempty"`
	// Message explains a phase other than Succeeded.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	Message string `json:"message,omitempty"`
	// StartedAt is when the turn started, not when the run was accepted.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`
	// FinishedAt is when the run ended.
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
	// Turn locates the run's turn in the assistant store: the coordinate the
	// trace verb reads, and the record status is projected from.
	// +optional
	Turn *RunTurnRef `json:"turn,omitempty"`
	// Usage is what the run cost.
	// +optional
	Usage *RunUsage `json:"usage,omitempty"`
	// Output is the opening of the run's final answer.
	// +optional
	// +kubebuilder:validation:MaxLength=4096
	Output string `json:"output,omitempty"`
	// Result is a repository run's Git result.
	// +optional
	Result *RunResult `json:"result,omitempty"`
	// Delivered records that the answer was posted to its channel, so a
	// projection repeated after a restart does not post it twice.
	// +optional
	Delivered bool `json:"delivered,omitempty"`
	// Conditions follows the standard Kubernetes conditions pattern.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// RunTurnRef points at a run's turn.
type RunTurnRef struct {
	// SessionID is the session the turn is in.
	// +kubebuilder:validation:MaxLength=253
	SessionID string `json:"sessionID"`
	// TurnID is the turn.
	// +kubebuilder:validation:MaxLength=253
	TurnID string `json:"turnID"`
}

// RunUsage is a run's cost.
type RunUsage struct {
	// +optional
	InputTokens int64 `json:"inputTokens,omitempty"`
	// +optional
	OutputTokens int64 `json:"outputTokens,omitempty"`
	// USDMicros is the cost in millionths of a USD.
	// +optional
	USDMicros int64 `json:"usdMicros,omitempty"`
	// DurationMS is wall-clock time from startedAt to finishedAt.
	// +optional
	DurationMS int64 `json:"durationMS,omitempty"`
	// WorkedDurationMS is model and tool time, without the pauses spent
	// waiting on a person.
	// +optional
	WorkedDurationMS int64 `json:"workedDurationMS,omitempty"`
	// Completeness says whether all, some or none of the usage was observed.
	// +optional
	// +kubebuilder:validation:Enum=complete;partial;unavailable
	Completeness string `json:"completeness,omitempty"`
	// CostBasis says where USDMicros came from.
	// +optional
	// +kubebuilder:validation:Enum=provider_reported;catalog_estimate;unavailable
	CostBasis string `json:"costBasis,omitempty"`
}

// RunResult is what a repository run produced.
type RunResult struct {
	// BaseCommit is the approved base the attempt ran against.
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{40}$`
	BaseCommit string `json:"baseCommit"`
	// Commit is the exported commit; absent when NoChanges.
	// +optional
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{40}$`
	Commit string `json:"commit,omitempty"`
	// NoChanges reports that the worktree still matched the base.
	// +optional
	NoChanges bool `json:"noChanges,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// RunList contains a list of Runs.
type RunList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Run `json:"items"`
}

// Background reports whether nobody is watching the run: everything but a
// channel conversation.
func (r *Run) Background() bool { return r.Spec.Trigger != RunTriggerChannel }
