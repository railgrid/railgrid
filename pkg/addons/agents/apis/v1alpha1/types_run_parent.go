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

// RunTriggerDelegation is a Run one agent handed to another, with the
// delegate or spawn tool: spec.parentRunRef says which turn.
const RunTriggerDelegation = "delegation"

// Resources an Agent's identity is granted on, by the add-on, for what its
// spec allows (controllers/agent Uses).
const (
	// RunVerbResource is the run verb on an Agent: `create` on it is what
	// lets one agent hand another a task.
	RunVerbResource = "agents/run"
	// SelfConfigurationResource is what an Agent's identity holds, on its
	// own Agent, one verb per scope of spec.selfConfiguration (prompt,
	// triggers, memory). Nothing serves it: the add-on asks kcp for it
	// before it writes a change the agent asked for.
	SelfConfigurationResource = "agents/self-configuration"
	// MCPResource is the add-on's MCP endpoint in a workspace.
	MCPResource = "mcp"
)

// Labels on a delegated Run, so a turn's delegated runs, and a Run's, are one
// label selector away.
const (
	// RunParentTurnLabel carries ParentTurnLabel of the turn that handed the
	// run over.
	RunParentTurnLabel = "agents.ai.railgrid.ai/parent-turn"
	// RunParentRunLabel carries the parent's Run name, when the turn that
	// handed it over was a Run's.
	RunParentRunLabel = "agents.ai.railgrid.ai/parent-run"
	// RunCollectedLabel marks a delegated Run whose answer the parent turn
	// has collected with join.
	RunCollectedLabel = "agents.ai.railgrid.ai/collected"
)

// RunParentRef is the turn of another agent that handed a Run over: where
// its answer goes back to. The add-on writes it; the run verb does not take
// it, since lineage decides what a parent's end cancels and how deep a chain
// of delegations may go.
type RunParentRef struct {
	// Name is the parent's Run. Empty when the parent was a chat turn,
	// which has none.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name,omitempty"`
	// AgentRef is the Agent that handed the run over.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	AgentRef string `json:"agentRef"`
	// SessionID and TurnID locate the parent's turn in the assistant store.
	// +kubebuilder:validation:MaxLength=253
	SessionID string `json:"sessionID"`
	// +kubebuilder:validation:MaxLength=253
	TurnID string `json:"turnID"`
	// CallID is the parent's tool call that started the run: the same call
	// asked again (a parent turn resumed after a crash) finds this Run
	// rather than starting another.
	// +kubebuilder:validation:MaxLength=253
	CallID string `json:"callID"`
}
