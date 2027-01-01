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

// Package templates is the agent template catalog: curated starting points a
// person turns into an ordinary Agent (and the Schedules it needs) by wiring
// in only what a template cannot know about their workspace: which Model,
// which Channel, which ToolConnection, which machine.
//
// A template is shipped content, not tenant state. The built-in set is
// builtin/*.yaml, embedded into the add-on and served to the console as the
// workspace's agent-template-list resource; the create page instantiates one
// and writes the Agent with the kube client. The files are shaped as an
// AgentTemplate manifest of the agents API, but no such kind is stored:
// nothing here is read from or written to kcp.
package templates

import (
	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
)

// APIVersion and Kind are the manifest coordinates every template carries.
const (
	APIVersion = agentsv1alpha1.GroupName + "/" + agentsv1alpha1.Version
	Kind       = "AgentTemplate"
)

// Template is one agent template, in the shape of a Kubernetes manifest.
type Template struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   Metadata `json:"metadata"`
	Spec       Spec     `json:"spec"`
}

// Metadata is the manifest's metadata; only the name means anything.
type Metadata struct {
	Name string `json:"name"`
}

// Spec is what the template produces and what it needs wired in.
type Spec struct {
	// DisplayName is the card title, and the agent's display name unless the
	// person gives another.
	DisplayName string `json:"displayName"`
	// Description is a sentence or two on what the agent does.
	Description string `json:"description,omitempty"`
	// Category groups the cards: one of Categories.
	Category string `json:"category"`
	// SuggestedName is the agent name the create page proposes. A DNS label.
	SuggestedName string `json:"suggestedName,omitempty"`
	// Parameters are the template's inputs. Every {{key}} in its text is one
	// of them, and each one is used somewhere.
	Parameters []Parameter `json:"parameters,omitempty"`
	// Wiring is the workspace objects the template needs: each slot fills
	// exactly one Agent field and is never free text.
	Wiring []WiringSlot `json:"wiring,omitempty"`
	// Agent is the agent's spec with the wired fields left empty.
	Agent agentsv1alpha1.AgentSpec `json:"agent"`
	// Schedules are created with the agent, agentRef filled in and named
	// after it.
	Schedules []TemplateSchedule `json:"schedules,omitempty"`
}

// Parameter types.
const (
	ParameterString = "string"
	ParameterText   = "text"
	ParameterList   = "list"
)

// Parameter is one input substituted into the template's text.
type Parameter struct {
	// Key is the placeholder: {{key}}.
	Key string `json:"key"`
	// Label is the form's label.
	Label string `json:"label"`
	// Type is string (one line), text (several) or list (one item per line,
	// written as a markdown bullet list).
	Type string `json:"type"`
	// Required refuses an instantiation without a value, after Default.
	Required bool `json:"required,omitempty"`
	// Default is the value when none is given.
	Default string `json:"default,omitempty"`
	// Description is the form's hint.
	Description string `json:"description,omitempty"`
}

// Slot kinds. Each names the Agent field it fills.
const (
	// SlotModel fills runtime.model.modelRef with an ai.railgrid.ai Model.
	// Model runtime only.
	SlotModel = "model"
	// SlotChannel fills spec.channels with one primary role on the named
	// Channel.
	SlotChannel = "channel"
	// SlotConnection adds an ai.railgrid.ai ToolConnection of ConnectionType
	// to both tool grants. Model runtime only.
	SlotConnection = "connection"
	// SlotEdge fills runtime.harness.edgeRef; the value is "LinuxServer/<name>",
	// "MacOSServer/<name>", or "WindowsServer/<name>".
	// Harness runtime only.
	SlotEdge = "edge"
	// SlotHarness fills runtime.harness.harness with claude, codex, or
	// antigravity. Harness runtime only.
	SlotHarness = "harness"
	// SlotHarnessProvider optionally fills runtime.harness.providerRef with a
	// ModelProvider of matching type. Harness runtime only.
	SlotHarnessProvider = "harnessProvider"
	// SlotGitHubConnection fills runtime.harness.githubConnectionRef with a
	// github ToolConnection. Harness runtime only.
	SlotGitHubConnection = "githubConnection"
)

// WiringSlot is one workspace object the template needs.
type WiringSlot struct {
	// Key names the slot in Inputs.Wiring. The built-ins use the slot kind
	// where one of a kind is enough.
	Key string `json:"key"`
	// Slot is the kind: one of the Slot* constants.
	Slot string `json:"slot"`
	// ConnectionType is the ToolConnection type a connection slot takes
	// (mcp, http, github, websearch). Required there, refused elsewhere.
	ConnectionType string `json:"connectionType,omitempty"`
	// Required refuses an instantiation without a value.
	Required bool `json:"required,omitempty"`
	// Description says what the slot is for.
	Description string `json:"description,omitempty"`
}

// TemplateSchedule is a Schedule created with the agent.
type TemplateSchedule struct {
	// Name is appended to the agent's: <agent>-<name>.
	Name string `json:"name"`
	// Spec is the Schedule's, agentRef empty. Only cron: a wakeup is a
	// one-shot, and a heartbeat's checklist is the agent's standing state, not
	// a starting point.
	Spec agentsv1alpha1.ScheduleSpec `json:"spec"`
}

// Categories are the card groups, in display order.
var Categories = []string{"engineering", "research", "operations", "assistant"}

// Inputs is what a caller gives to instantiate a template.
type Inputs struct {
	// Name is the agent's name. Required.
	Name string `json:"name"`
	// DisplayName replaces the template's when set.
	DisplayName string `json:"displayName,omitempty"`
	// Parameters are values by key. A list is one item per line.
	Parameters map[string]string `json:"parameters,omitempty"`
	// Wiring are object names by slot key. An edge is "LinuxServer/<name>",
	// "MacOSServer/<name>", or "WindowsServer/<name>".
	Wiring map[string]string `json:"wiring,omitempty"`
}

// Result is what instantiation made, ready to create: the agent, then its
// schedules.
type Result struct {
	Agent     *agentsv1alpha1.Agent
	Schedules []*agentsv1alpha1.Schedule
}
