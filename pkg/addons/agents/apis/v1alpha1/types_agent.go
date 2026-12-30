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
	"strings"
	"unicode"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

// Autonomy postures: suggest gates every consequential tool behind approval,
// ask honours the grant's requireApproval list, auto never gates.
const (
	AutonomySuggest = "suggest"
	AutonomyAsk     = "ask"
	AutonomyAuto    = "auto"
)

// Runtime types: where an Agent's turns execute.
const (
	// RuntimeModel runs a turn in the add-on against a chat Model.
	RuntimeModel = "Model"
	// RuntimeHarness runs a turn on a coding harness on an edge.
	RuntimeHarness = "Harness"
)

// Workspace dispositions for a harness agent.
const (
	// HarnessWorkspacePersistent keeps one runner directory across turns.
	HarnessWorkspacePersistent = "persistent"
	// HarnessWorkspaceEphemeral asks for a fresh directory per turn.
	HarnessWorkspaceEphemeral = "ephemeral"
)

// AgentFinalizer holds an Agent until what it left outside kcp is gone: its
// turns interrupted, its sessions, transcripts and attachments deleted from
// the assistant store, and its memory notes from the add-on's store. The
// Agent reconciler adds it before the Agent is Ready, so before any of
// these exists.
const AgentFinalizer = "agents.ai.railgrid.ai/agent"

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=agents,singular=agent,scope=Cluster,shortName=agt
// +kubebuilder:printcolumn:name="DisplayName",type=string,JSONPath=".spec.displayName"
// +kubebuilder:printcolumn:name="Runtime",type=string,JSONPath=".spec.runtime.type"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Agent is a long-running assistant of a workspace. It chats, runs on its
// own clock and on events, uses the tools it is granted and keeps a memory.
// Sessions, transcripts and turns live in the assistant store; this object is
// the configuration, and its status says whether it can run.
//
// Every Agent has a ServiceAccount of its own (status.serviceAccount). What
// the agent may do is what the workspace's users grant that ServiceAccount
// with RBAC: it may run on a Model and call a ToolConnection only with the
// `use` verb on it.
type Agent struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentSpec   `json:"spec,omitempty"`
	Status AgentStatus `json:"status,omitempty"`
}

// AgentSpec is the user-authored agent configuration.
type AgentSpec struct {
	// DisplayName is the human-readable agent name.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName"`

	// Description is a short summary of what this agent is for.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	Description string `json:"description,omitempty"`

	// SystemPrompt is the agent's persona and standing instructions, at the
	// head of every turn.
	// +optional
	// +kubebuilder:validation:MaxLength=32768
	SystemPrompt string `json:"systemPrompt,omitempty"`

	// Runtime says where the agent's turns execute: in the add-on against a
	// Model, or on a coding harness on an edge.
	// +kubebuilder:validation:Required
	Runtime AgentRuntime `json:"runtime"`

	// Skills are the ai.railgrid.ai Skills pinned to the agent: their
	// instructions are part of every turn. Every other skill that is on in
	// the workspace (the platform's, the bound add-ons', the workspace's own)
	// is found and read on demand, pinned or not.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Skills []LocalObjectReference `json:"skills,omitempty"`

	// SkillTags are the tags the agent always wants skills for: each turn is
	// given a short list of the skills that are on and carry one of them.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9][a-z0-9-]{0,31}$`
	SkillTags []string `json:"skillTags,omitempty"`

	// Tools grants tool connections, per kind of turn, so unattended turns can
	// be held to less than a person watching gets. What the platform's own
	// tools let the agent do is its ServiceAccount's RBAC, not a grant here.
	// +optional
	Tools AgentTools `json:"tools,omitempty"`

	// WorkspacePermissions is how far the agent reaches into the workspace it is
	// in and the add-ons bound there, through a role the hub keeps in step
	// with the bound add-ons and binds to its ServiceAccount:
	//
	//   - Write (the default): railgrid:workspace-tools, every verb of every
	//     bound add-on, so the agent can create and change what it is asked
	//     to (a deck, a document, a service). Of an add-on that narrows what
	//     members get (its MemberAccess), only what a member holds. Whether a
	//     call waits for a person is spec.autonomy's, not this.
	//   - Read: railgrid:workspace-access, get, list and watch on every kind
	//     of each bound add-on, the call of each one's mcp endpoint and the
	//     verbs it marks read-only, each within what a member holds; a tool
	//     that writes is refused.
	//   - None: neither; the agent reaches only what people grant its
	//     ServiceAccount.
	// +optional
	// +kubebuilder:default=Write
	WorkspacePermissions WorkspaceAccessLevel `json:"workspacePermissions,omitempty"`

	// Memory configures long-term memory.
	// +optional
	Memory AgentMemory `json:"memory,omitempty"`

	// Limits bounds a single turn.
	// +optional
	Limits AgentLimits `json:"limits,omitempty"`

	// Channels are the chats the agent talks on. The one marked primary (else
	// the first) is where output that names no channel goes: approval
	// requests, questions, and the results of schedules and triggers with no
	// channelRef. A message arriving on any of them reaches the agent.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Channels []AgentChannel `json:"channels,omitempty"`

	// Autonomy is the agent's posture toward acting: "suggest" drafts but
	// never acts, "ask" acts after approval where the grant says so, "auto"
	// acts freely within what it is granted.
	// +optional
	// +kubebuilder:validation:Enum=suggest;ask;auto
	// +kubebuilder:default=ask
	Autonomy string `json:"autonomy,omitempty"`

	// Delegates are the other Agents this agent may hand a task to, with the
	// delegate, spawn and join tools. A task handed over is a Run of the
	// delegate (spec.parentRunRef names this agent's turn), run as the
	// delegate's own identity: this agent's ServiceAccount is granted
	// `create` on agents/run of exactly these. Empty gives the agent none of
	// those tools.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=32
	Delegates []LocalObjectReference `json:"delegates,omitempty"`

	// SelfConfiguration lets the agent change parts of its own configuration
	// from inside a turn: its prompt, the Triggers and Schedules that start
	// it, and its memory settings. Off unless enabled. Its tools, runtime,
	// autonomy, limits, channels, delegates and this block itself are never
	// self-configurable: they bound what the agent may do, and an agent that
	// could widen them would be bounded by nothing.
	// +optional
	SelfConfiguration *AgentSelfConfiguration `json:"selfConfiguration,omitempty"`
}

// Parts of its own configuration an agent may change, for
// AgentSelfConfiguration.Scopes.
const (
	// SelfConfigScopePrompt covers spec.systemPrompt and spec.description.
	SelfConfigScopePrompt = "Prompt"
	// SelfConfigScopeTriggers covers the Triggers and Schedules whose
	// agentRef is this agent: creating, retasking, refiltering, retiming,
	// pausing and deleting them. Webhooks are read, never created.
	SelfConfigScopeTriggers = "Triggers"
	// SelfConfigScopeMemory covers spec.memory.
	SelfConfigScopeMemory = "Memory"
)

// SelfConfigScopes is every scope, in the order the portal lists them.
var SelfConfigScopes = []string{SelfConfigScopePrompt, SelfConfigScopeTriggers, SelfConfigScopeMemory}

// When a self-configuration change waits for a person, for
// AgentSelfConfiguration.Approval.
const (
	// SelfConfigApprovalAlways gates every change.
	SelfConfigApprovalAlways = "Always"
	// SelfConfigApprovalUnattended gates a change made by a turn nobody is
	// watching (a schedule, a trigger, a delegation, whose input may be a
	// webhook's payload) and lets a chat apply its change directly.
	SelfConfigApprovalUnattended = "Unattended"
	// SelfConfigApprovalNever applies every change directly. Autonomy
	// suggest still gates them, as it gates every consequential tool.
	SelfConfigApprovalNever = "Never"
)

// AgentSelfConfiguration says whether, and how far, an agent may reconfigure
// itself.
type AgentSelfConfiguration struct {
	// Enabled gives the agent its self-configuration tools.
	// +optional
	Enabled bool `json:"enabled,omitempty"`

	// Scopes lists the parts of its configuration the agent may change.
	// Empty means every scope.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=3
	Scopes []AgentSelfConfigurationScope `json:"scopes,omitempty"`

	// Approval says which changes wait for a person to approve them: Always,
	// Unattended (the default: changes made by turns nobody is watching) or
	// Never.
	// +optional
	// +kubebuilder:validation:Enum=Always;Unattended;Never
	Approval string `json:"approval,omitempty"`
}

// AgentSelfConfigurationScope names one part of the agent's configuration.
type AgentSelfConfigurationScope struct {
	// Name is the scope: Prompt, Triggers or Memory.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=Prompt;Triggers;Memory
	Name string `json:"name"`
}

// SelfConfigures reports whether the agent may change scope of its own
// configuration.
func (s *AgentSpec) SelfConfigures(scope string) bool {
	sc := s.SelfConfiguration
	if sc == nil || !sc.Enabled {
		return false
	}
	if len(sc.Scopes) == 0 {
		return true
	}
	for _, sp := range sc.Scopes {
		if sp.Name == scope {
			return true
		}
	}
	return false
}

// SelfConfigEnabled reports whether the agent has self-configuration on.
func (s *AgentSpec) SelfConfigEnabled() bool {
	return s.SelfConfiguration != nil && s.SelfConfiguration.Enabled
}

// SelfConfigApproval is spec.selfConfiguration.approval with its default.
func (s *AgentSpec) SelfConfigApproval() string {
	if s.SelfConfiguration == nil || s.SelfConfiguration.Approval == "" {
		return SelfConfigApprovalUnattended
	}
	return s.SelfConfiguration.Approval
}

// SelfConfigScopesGranted is the scopes the agent may change, in
// SelfConfigScopes order.
func (s *AgentSpec) SelfConfigScopesGranted() []string {
	var out []string
	for _, scope := range SelfConfigScopes {
		if s.SelfConfigures(scope) {
			out = append(out, scope)
		}
	}
	return out
}

// DelegateNames is every delegate the agent names, once each, in order.
func (s *AgentSpec) DelegateNames() []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range s.Delegates {
		if name := strings.TrimSpace(d.Name); name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// HasDelegate reports whether the agent may hand a task to the Agent name.
func (s *AgentSpec) HasDelegate(name string) bool {
	for _, d := range s.DelegateNames() {
		if d == name {
			return true
		}
	}
	return false
}

// Self-configuration's record on what it changed.
const (
	// SelfConfiguredByAnnotation is on an Agent, Trigger or Schedule the
	// agent changed or created through its self-configuration tools: the
	// turn that last did, as "<session>/<turn>", with " run/<name>" after it
	// for a turn of a Run.
	SelfConfiguredByAnnotation = "agents.ai.railgrid.ai/self-configured-by"
	// SelfConfiguredAnnotation is on an Agent: the last change it made to
	// its own configuration, its Triggers or its Schedules, as JSON
	// {"at": RFC 3339, "message": what and by which turn}. The tool call
	// writes it (with the change itself, for a change of the Agent); the
	// Agent reconciler says it on the SelfConfigured condition.
	SelfConfiguredAnnotation = "agents.ai.railgrid.ai/self-configured"
	// CreatedByAgentAnnotation is on a Trigger or Schedule an agent created
	// for itself: the agent's name. The object is owned by the Agent too,
	// so it goes with it.
	CreatedByAgentAnnotation = "agents.ai.railgrid.ai/created-by-agent"
)

// LocalObjectReference names an object in the same workspace.
type LocalObjectReference struct {
	// Name is the object's name.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// AgentRuntime selects where an agent's turns execute, and configures the one
// selected. The two blocks exclude each other: an agent that carried both
// would read as configured for either.
//
// +kubebuilder:validation:XValidation:rule="self.type != 'Model' || (has(self.model) && !has(self.harness))",message="runtime type Model needs runtime.model and no runtime.harness"
// +kubebuilder:validation:XValidation:rule="self.type != 'Harness' || (has(self.harness) && !has(self.model))",message="runtime type Harness needs runtime.harness and no runtime.model"
type AgentRuntime struct {
	// Type is Model (a chat model called by the add-on, with its own tool
	// loop) or Harness (a Claude Code or Codex session on an edge, which
	// brings its own tools).
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=Model;Harness
	Type string `json:"type"`

	// Model configures a Model runtime.
	// +optional
	Model *AgentModelRuntime `json:"model,omitempty"`

	// Harness configures a Harness runtime.
	// +optional
	Harness *AgentHarnessRuntime `json:"harness,omitempty"`
}

// AgentModelRuntime names the ai.railgrid.ai Models an agent runs on.
type AgentModelRuntime struct {
	// ModelRef is the Model interactive turns run on, and every turn when
	// background is not set.
	// +kubebuilder:validation:Required
	ModelRef LocalObjectReference `json:"modelRef"`

	// Background is the Model unattended turns (schedules, triggers) run on,
	// usually a cheaper one.
	// +optional
	Background *LocalObjectReference `json:"background,omitempty"`

	// Fallbacks are tried, in order, when the model does not answer at all: a
	// provider outage, a rate limit, a timeout.
	// +optional
	// +kubebuilder:validation:MaxItems=8
	Fallbacks []LocalObjectReference `json:"fallbacks,omitempty"`
}

// HarnessName identifies a coding harness on an edge.
// +kubebuilder:validation:Enum=claude;codex;antigravity
type HarnessName string

const (
	// HarnessClaude runs Claude Code on an edge.
	HarnessClaude HarnessName = "claude"
	// HarnessCodex runs Codex on an edge.
	HarnessCodex HarnessName = "codex"
	// HarnessAntigravity runs Antigravity on an edge.
	HarnessAntigravity HarnessName = "antigravity"
)

// Valid reports whether h is a supported coding harness name.
func (h HarnessName) Valid() bool {
	return h == HarnessClaude || h == HarnessCodex || h == HarnessAntigravity
}

// ProviderType returns the ai.railgrid.ai ModelProviderType matching h.
func (h HarnessName) ProviderType() aiv1alpha1.ModelProviderType {
	switch h {
	case HarnessClaude:
		return aiv1alpha1.ModelProviderClaudeCode
	case HarnessCodex:
		return aiv1alpha1.ModelProviderCodex
	case HarnessAntigravity:
		return aiv1alpha1.ModelProviderAntigravity
	default:
		return ""
	}
}

// ValidHarnessModelID reports whether id is a safe, non-empty ACP model ID:
// at most 253 bytes, no leading or trailing whitespace, and no control characters.
func ValidHarnessModelID(id string) bool {
	if id == "" || len(id) > 253 || strings.TrimSpace(id) != id {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// AgentHarnessRuntime points an agent at a coding harness on an edge.
//
// Models are discovered dynamically from the edge's status.harnesses[].models[]
// catalog rather than through ai.railgrid.ai Model CRs. Omit ProviderRef to
// authenticate with the edge's host login; set ProviderRef to a matching
// ModelProvider to authenticate with a workspace Secret instead.
type AgentHarnessRuntime struct {
	// EdgeRef names the machine whose runner executes the agent's turns.
	// +kubebuilder:validation:Required
	EdgeRef HarnessEdgeRef `json:"edgeRef"`

	// Harness names the coding harness on the edge: claude, codex, or antigravity.
	// +kubebuilder:validation:Required
	Harness HarnessName `json:"harness"`

	// ProviderRef optionally names an ai.railgrid.ai ModelProvider whose type
	// matches Harness. When omitted, turns use the edge's host login for Harness.
	// +optional
	ProviderRef *LocalObjectReference `json:"providerRef,omitempty"`

	// DefaultModel is an optional ACP model ID reported by the harness on the
	// edge. When empty, the harness's own default model is used.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	DefaultModel string `json:"defaultModel,omitempty"`

	// BackgroundModel is an optional ACP model ID used for unattended turns
	// (schedules, triggers). Falls back to DefaultModel when empty.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	BackgroundModel string `json:"backgroundModel,omitempty"`

	// Workspace decides whether consecutive turns share the runner's working
	// directory: persistent (the default) keeps one per agent, ephemeral
	// starts each turn in a fresh one.
	// +optional
	// +kubebuilder:validation:Enum=persistent;ephemeral
	// +kubebuilder:default=persistent
	Workspace string `json:"workspace,omitempty"`

	// GitHubConnectionRef names an ai.railgrid.ai ToolConnection of type
	// github whose token the harness runs with, as GH_TOKEN and GITHUB_TOKEN,
	// for the length of one turn.
	// +optional
	GitHubConnectionRef *LocalObjectReference `json:"githubConnectionRef,omitempty"`
}

// HarnessEdgeRef names the edge a harness runs on. A runner is a process on a
// machine, so only a server can be one: a LinuxServer, a MacOSServer, or a
// WindowsServer.
type HarnessEdgeRef struct {
	// Kind is the edge kind.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=LinuxServer;MacOSServer;WindowsServer
	Kind string `json:"kind"`
	// Name is the edge's name in this workspace.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// AgentTools grants tool connections per kind of turn.
type AgentTools struct {
	// Interactive applies to chat and channel turns, where a person is there
	// to approve.
	// +optional
	Interactive ToolGrant `json:"interactive,omitempty"`
	// Background applies to schedule and trigger turns.
	// +optional
	Background ToolGrant `json:"background,omitempty"`
}

// ToolGrant is what one kind of turn may call.
type ToolGrant struct {
	// Connections are the ai.railgrid.ai ToolConnections whose tools are
	// offered. The agent's ServiceAccount needs `use` on each.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=32
	Connections []LocalObjectReference `json:"connections,omitempty"`
	// RequireApproval lists tool names, or "<connection>:*" wildcards, that a
	// person approves before they run.
	// +optional
	// +kubebuilder:validation:MaxItems=64
	RequireApproval []string `json:"requireApproval,omitempty"`
}

// AgentMemory configures long-term memory.
type AgentMemory struct {
	// Enabled turns long-term memory notes on. Defaults to true.
	// +optional
	// +kubebuilder:default=true
	Enabled *bool `json:"enabled,omitempty"`
	// MaxNotes bounds how many notes go into a turn's context. Zero is the
	// add-on's default.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxNotes int32 `json:"maxNotes,omitempty"`
}

// AgentLimits bounds a single turn.
type AgentLimits struct {
	// MaxToolTurns caps tool-call iterations in one turn. Zero is the
	// engine's default.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxToolTurns int32 `json:"maxToolTurns,omitempty"`
	// TimeoutSeconds is the wall-clock budget of one turn. Zero is the
	// engine's default.
	// +optional
	// +kubebuilder:validation:Minimum=0
	TimeoutSeconds int32 `json:"timeoutSeconds,omitempty"`
	// MaxSpawnsPerRun caps how many tasks one turn may hand to its delegates
	// (delegate and spawn together). Zero is the add-on's default, 10.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=20
	MaxSpawnsPerRun int32 `json:"maxSpawnsPerRun,omitempty"`
	// MaxConcurrentSpawns caps how many of those work at the same time; a
	// spawn past it is refused until one is joined. Zero is the add-on's
	// default, 4.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=8
	MaxConcurrentSpawns int32 `json:"maxConcurrentSpawns,omitempty"`
}

// AgentChannel binds a Channel to the agent under a role name schedules and
// triggers refer to.
type AgentChannel struct {
	// Name is the role, e.g. "primary", "incidents". Unique within the agent.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`
	// ChannelRef names the Channel.
	// +kubebuilder:validation:Required
	ChannelRef LocalObjectReference `json:"channelRef"`
	// Primary marks the default channel.
	// +optional
	Primary bool `json:"primary,omitempty"`
}

// AgentStatus is the observed agent state.
type AgentStatus struct {
	// ObservedGeneration is the generation the conditions are about.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// ServiceAccount is the agent's identity in this workspace. Grant it what
	// the agent may do: `use` on its Models and ToolConnections, and whatever
	// the platform's tools should reach.
	// +optional
	ServiceAccount *ServiceAccountReference `json:"serviceAccount,omitempty"`
	// Conditions: Ready, and the ones it is made of (see conditions.go).
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ServiceAccountReference names a ServiceAccount.
type ServiceAccountReference struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// AgentList contains a list of Agents.
type AgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Agent `json:"items"`
}

// ServiceAccount is the ServiceAccount recorded on the status
// (workloadidentity.Owner).
func (a *Agent) ServiceAccount() (namespace, name string) {
	if a.Status.ServiceAccount == nil {
		return "", ""
	}
	return a.Status.ServiceAccount.Namespace, a.Status.ServiceAccount.Name
}

// SetServiceAccount records it (workloadidentity.Owner).
func (a *Agent) SetServiceAccount(namespace, name string) {
	a.Status.ServiceAccount = &ServiceAccountReference{Namespace: namespace, Name: name}
}

// HarnessBacked reports whether the agent's turns run on an edge harness.
func (s *AgentSpec) HarnessBacked() bool { return s.Runtime.Type == RuntimeHarness }

// ModelFor is the ai.railgrid.ai Model CR a turn runs on: background for an
// unattended turn when one is set, else the agent's model. Harness agents do
// not use Model CRs and return "".
func (s *AgentSpec) ModelFor(background bool) string {
	if s.Runtime.Type == RuntimeHarness || s.Runtime.Model == nil {
		return ""
	}
	if background && s.Runtime.Model.Background != nil {
		return s.Runtime.Model.Background.Name
	}
	return s.Runtime.Model.ModelRef.Name
}

// HarnessModelFor returns the configured ACP model ID for a Harness agent:
// BackgroundModel for unattended turns when set, else DefaultModel ("" means
// the harness's own default).
func (s *AgentSpec) HarnessModelFor(background bool) string {
	h := s.Runtime.Harness
	if h == nil {
		return ""
	}
	if background && strings.TrimSpace(h.BackgroundModel) != "" {
		return strings.TrimSpace(h.BackgroundModel)
	}
	return strings.TrimSpace(h.DefaultModel)
}

// HarnessProvider returns the ModelProvider name referenced by a Harness agent,
// or "" when the agent uses host login on its edge.
func (s *AgentSpec) HarnessProvider() string {
	if h := s.Runtime.Harness; h != nil && h.ProviderRef != nil {
		return strings.TrimSpace(h.ProviderRef.Name)
	}
	return ""
}

// Models is every ai.railgrid.ai Model CR the agent names, once each, in the
// order named. Harness agents do not reference Model CRs.
func (s *AgentSpec) Models() []string {
	var out []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		for _, seen := range out {
			if seen == name {
				return
			}
		}
		if name != "" {
			out = append(out, name)
		}
	}
	if m := s.Runtime.Model; m != nil {
		add(m.ModelRef.Name)
		if m.Background != nil {
			add(m.Background.Name)
		}
		for _, f := range m.Fallbacks {
			add(f.Name)
		}
	}
	return out
}

// ToolConnections is every ToolConnection the agent names, once each.
func (s *AgentSpec) ToolConnections() []string {
	var out []string
	seen := map[string]bool{}
	refs := append(append([]LocalObjectReference{}, s.Tools.Interactive.Connections...), s.Tools.Background.Connections...)
	if h := s.Runtime.Harness; h != nil && h.GitHubConnectionRef != nil {
		refs = append(refs, *h.GitHubConnectionRef)
	}
	for _, ref := range refs {
		if name := strings.TrimSpace(ref.Name); name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// Grant is the tool grant of a turn.
func (s *AgentSpec) Grant(background bool) ToolGrant {
	if background {
		return s.Tools.Background
	}
	return s.Tools.Interactive
}

// MemoryEnabled reports whether long-term memory is on; it is unless turned
// off.
func (s *AgentSpec) MemoryEnabled() bool {
	return s.Memory.Enabled == nil || *s.Memory.Enabled
}

// WorkspaceAccessLevel is how far an Agent reaches into its workspace
// (spec.workspacePermissions).
// +kubebuilder:validation:Enum=None;Read;Write
type WorkspaceAccessLevel string

const (
	// WorkspaceAccessNone binds no workspace role.
	WorkspaceAccessNone WorkspaceAccessLevel = "None"
	// WorkspaceAccessRead binds railgrid:workspace-access.
	WorkspaceAccessRead WorkspaceAccessLevel = "Read"
	// WorkspaceAccessWrite binds railgrid:workspace-tools.
	WorkspaceAccessWrite WorkspaceAccessLevel = "Write"
)

// EffectiveWorkspaceAccess is spec.workspacePermissions, Write when unset.
func (s *AgentSpec) EffectiveWorkspaceAccess() WorkspaceAccessLevel {
	if s.WorkspacePermissions == "" {
		return WorkspaceAccessWrite
	}
	return s.WorkspacePermissions
}

// PrimaryChannel is the agent's default channel: the one marked primary,
// else the first. ok is false for an agent with none.
func (s *AgentSpec) PrimaryChannel() (AgentChannel, bool) {
	if len(s.Channels) == 0 {
		return AgentChannel{}, false
	}
	for _, ch := range s.Channels {
		if ch.Primary {
			return ch, true
		}
	}
	return s.Channels[0], true
}

// ResolveChannel is the Channel a role names. An empty role, or one the
// agent does not have, is the primary channel: a mistyped channelRef
// delivers rather than drops. ok is false for an agent with no channel.
func (s *AgentSpec) ResolveChannel(role string) (string, bool) {
	role = strings.TrimSpace(role)
	for _, ch := range s.Channels {
		if role != "" && ch.Name == role {
			return ch.ChannelRef.Name, true
		}
	}
	ch, ok := s.PrimaryChannel()
	return ch.ChannelRef.Name, ok
}

// HasChannel reports whether the agent talks on the Channel name.
func (s *AgentSpec) HasChannel(name string) bool {
	for _, ch := range s.Channels {
		if ch.ChannelRef.Name == name {
			return true
		}
	}
	return false
}
