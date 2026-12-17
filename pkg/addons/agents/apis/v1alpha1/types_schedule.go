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

// Schedule types.
const (
	// ScheduleTypeCron runs a task on a recurring cron expression.
	ScheduleTypeCron = "cron"
	// ScheduleTypeWakeup runs once at a time ("check again in 2h").
	ScheduleTypeWakeup = "wakeup"
	// ScheduleTypeHeartbeat runs a standing checklist on a recurring pulse,
	// quiet unless something is actionable.
	ScheduleTypeHeartbeat = "heartbeat"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=schedules,singular=schedule,scope=Cluster,shortName=sched
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=".spec.agentRef"
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=".spec.type"
// +kubebuilder:printcolumn:name="Schedule",type=string,JSONPath=".spec.schedule"
// +kubebuilder:printcolumn:name="NextRun",type=string,JSONPath=".status.nextRun"
// +kubebuilder:printcolumn:name="Suspended",type=boolean,JSONPath=".spec.suspend"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Schedule runs an agent on its own clock: a recurring cron task, a one-shot
// wakeup, or a periodic heartbeat. Its fire times are on its status, so a
// restart or a new leader derives the same answer from the same state, and
// every fire is a Run.
type Schedule struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ScheduleSpec   `json:"spec,omitempty"`
	Status ScheduleStatus `json:"status,omitempty"`
}

// ScheduleSpec is the user-authored schedule configuration.
type ScheduleSpec struct {
	// AgentRef names the Agent this schedule runs.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	AgentRef string `json:"agentRef"`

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
	// LastRunName is the Run the most recent fire created.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	LastRunName string `json:"lastRunName,omitempty"`
	// DisabledReason is set when the schedule cannot fire as written: a cron
	// expression or time zone that does not parse, nothing to run.
	// +optional
	DisabledReason string `json:"disabledReason,omitempty"`
	// Conditions: Validated (see conditions.go).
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
