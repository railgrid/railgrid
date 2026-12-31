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
	// RunTriggerAddonEvent is a turn an add-on woke on a session
	// (agents/{name}/wake), continuing it for the session's creator. It is a
	// turn's trigger, not a Run's: the Run reconciler fails a Run that
	// claims it.
	RunTriggerAddonEvent = "AddonEvent"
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

// RunSubagentGroupLabel labels Runs belonging to a delegated subagent group
// so watching add-ons receive instant kcp watch notifications.
const RunSubagentGroupLabel = "agents.ai.railgrid.ai/subagent-group"

// RunFinalizer holds a Run until what it started outside kcp is stopped and
// forgotten: its turn interrupted, the Runs it handed over deleted, and its
// input and options deleted from the add-on's store. The Run reconciler adds
// it before the turn starts.
const RunFinalizer = "agents.ai.railgrid.ai/run"

// RunInputAnnotation says where a Run's whole input is: what runs.Create
// makes carries it, pending when the Run is created and stored once its
// options and input are in the add-on's store, a second write that wakes the
// Run reconciler. The reconciler starts a pending Run only once it is
// stored, and fails one still pending after a grace period (its creator died
// between the writes and nobody asked again). A Run without it (made by
// hand) runs its spec.inputPreview.
const RunInputAnnotation = "agents.ai.railgrid.ai/input"

// RunInputAnnotation's values.
const (
	RunInputPending = "pending"
	RunInputStored  = "stored"
)

// RunCancelAnnotation asks a Run to stop: its value says who asked and why,
// and becomes the run's message. It is the intent the cancel verb, a chat's
// /cancel and the Run reconciler (for a delegated run whose parent ended)
// write; the Run reconciler stops the turn and ends the Run.
const RunCancelAnnotation = "agents.ai.railgrid.ai/cancel"

// RunCancelSignatureAnnotation signs RunCancelAnnotation's value with the
// add-on's key: what the cancel verb, a chat's /cancel and the reconciler
// write. Anyone who may patch a Run can ask it to stop, but only a signed
// ask is said on the Run as who asked; an unsigned one is an unattributed
// cancel.
const RunCancelSignatureAnnotation = "agents.ai.railgrid.ai/cancel-signature"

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
	// api, channel, delegation or AddonEvent.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=schedule;heartbeat;wakeup;event;api;channel;delegation;AddonEvent
	Trigger string `json:"trigger"`

	// SessionID is the assistant session the turn continues. Empty starts a
	// session of its own.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	SessionID string `json:"sessionID,omitempty"`

	// Session configures a newly created assistant session (title, folder or
	// project placement). Ignored once a session already exists.
	// +optional
	Session *RunSessionSettings `json:"session,omitempty"`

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

	// ParentRunRef is the turn of another agent that handed this run over
	// (trigger delegation): its answer goes back there, and it is cancelled
	// when that turn ends.
	// +optional
	ParentRunRef *RunParentRef `json:"parentRunRef,omitempty"`
}

// RunHarnessSettings records choices resolved before execution.
type RunHarnessSettings struct {
	// Model is an optional ACP model ID reported by the harness on the edge.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Model string `json:"model,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=32
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}

// RunEdgeWorkspaceSettings binds a newly created run session to a registered
// folder on the harness agent's edge (defaulting to isolated worktree mode).
type RunEdgeWorkspaceSettings struct {
	// PrimaryFolderID names the registered folder ID on the agent's edge.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`
	PrimaryFolderID string `json:"primaryFolderId"`
	// Mode is "worktree" (default) or "direct".
	// +optional
	// +kubebuilder:validation:Enum=worktree;direct
	Mode string `json:"mode,omitempty"`
	// BaseRef is the git ref to base a worktree on (e.g. "main").
	// +optional
	// +kubebuilder:validation:MaxLength=255
	BaseRef string `json:"baseRef,omitempty"`
	// ReuseWorkspaceKey reuses an existing authorized worktree workspace key
	// (for example, the parent session's or a sibling subagent's worktree).
	// +optional
	// +kubebuilder:validation:MaxLength=128
	ReuseWorkspaceKey string `json:"reuseWorkspaceKey,omitempty"`
}

// RunResourceRef identifies a workspace resource for console deep-linking.
type RunResourceRef struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Group string `json:"group"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Version string `json:"version"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Resource string `json:"resource"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// RunVerbTarget identifies a custom verb invoked by the portal as the signed-in user.
type RunVerbTarget struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Group string `json:"group"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Version string `json:"version"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Resource string `json:"resource"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Verb string `json:"verb"`
}

// RunSubagentBadge is one generic pill rendered on a delegated subagent group header.
type RunSubagentBadge struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=80
	Label string `json:"label"`
	// +optional
	// +kubebuilder:validation:Enum="";neutral;info;success;warning;danger
	Tone string `json:"tone,omitempty"`
	// +optional
	ResourceRef *RunResourceRef `json:"resourceRef,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=512
	Href string `json:"href,omitempty"`
}

// RunSubagentMetaItem is one key/value item shown in a drilled-in worker header.
type RunSubagentMetaItem struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=40
	Label string `json:"label"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=200
	Value string `json:"value"`
	// +optional
	Mono bool `json:"mono,omitempty"`
}

// RunSubagentGroupStatus is the live group-wide status shown on delegated workers.
type RunSubagentGroupStatus struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=80
	Label string `json:"label"`
	// +optional
	// +kubebuilder:validation:Enum="";neutral;info;success;warning;danger
	Tone string `json:"tone,omitempty"`
	// +optional
	Actionable bool `json:"actionable,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxItems=8
	Badges []RunSubagentBadge `json:"badges,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=64
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// RunSubagentGroupActions names user-invoked lifecycle verbs for the Delete modal.
type RunSubagentGroupActions struct {
	// +optional
	Cancel *RunVerbTarget `json:"cancel,omitempty"`
	// +optional
	Detach *RunVerbTarget `json:"detach,omitempty"`
}

// RunSubagentSettings stores domain-agnostic metadata for a kind:"subagent" session.
type RunSubagentSettings struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	GroupID string `json:"groupId"`
	// +optional
	// +kubebuilder:validation:MaxLength=200
	GroupTitle string `json:"groupTitle,omitempty"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=40
	KindLabel string `json:"kindLabel"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Addon string `json:"addon"`
	// +optional
	GroupResource *RunResourceRef `json:"groupResource,omitempty"`
	// +optional
	GroupStatus *RunSubagentGroupStatus `json:"groupStatus,omitempty"`
	// +optional
	GroupActions *RunSubagentGroupActions `json:"groupActions,omitempty"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	Role string `json:"role"`
	// +kubebuilder:validation:Enum=worker;reviewer;planner;custom
	RoleKind string `json:"roleKind"`
	// +kubebuilder:validation:Enum=parent-snapshot;artifacts-only;none
	ContextMode string `json:"contextMode"`
	// +optional
	// +kubebuilder:validation:Enum="";working;waiting;blocked;done;failed
	WorkerState string `json:"workerState,omitempty"`
	// Summary is an optional concise label describing the worker's slice.
	// +optional
	// +kubebuilder:validation:MaxLength=120
	Summary string `json:"summary,omitempty"`
	// Model records the resolved model ID shown quietly on the worker row.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	Model string `json:"model,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxItems=8
	Metadata []RunSubagentMetaItem `json:"metadata,omitempty"`
}

// RunSessionSettings configures the assistant session created for a new run.
// Folder and Project are mutually exclusive.
//
// +kubebuilder:validation:XValidation:rule="!(has(self.folder) && size(self.folder) > 0 && has(self.project) && size(self.project) > 0)",message="session folder and project are mutually exclusive"
type RunSessionSettings struct {
	// Title names the new session. Empty falls back to the run's input preview.
	// +optional
	// +kubebuilder:validation:MaxLength=200
	Title string `json:"title,omitempty"`

	// Folder places the new session in a Threads sidebar custom folder (session.settings.folder).
	// +optional
	// +kubebuilder:validation:MaxLength=128
	Folder string `json:"folder,omitempty"`

	// Project associates the new session with an Apps Project (session.settings.project / projects).
	// Soft metadata link: does not fail if the project does not exist.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Project string `json:"project,omitempty"`

	// EdgeWorkspace binds the new session to a registered folder on the harness agent's edge.
	// +optional
	EdgeWorkspace *RunEdgeWorkspaceSettings `json:"edgeWorkspace,omitempty"`

	// Hidden hides a newly created session from Threads and session lists
	// (it remains reachable directly by session ID, e.g. from Run detail).
	// When nil: runs placed in a Folder, Project, or EdgeWorkspace default to
	// visible (false); unplaced api and delegation runs default to hidden
	// (true); other triggers (schedule, heartbeat, wakeup, event, channel)
	// default to visible (false).
	// +optional
	Hidden *bool `json:"hidden,omitempty"`

	// Kind marks a delegated child session ("subagent"). Empty creates a normal top-level session.
	// +optional
	// +kubebuilder:validation:Enum="";subagent
	Kind string `json:"kind,omitempty"`

	// ParentSessionID links a delegated subagent session to its parent session.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	ParentSessionID string `json:"parentSessionId,omitempty"`

	// ParentAgentRef names the parent session's agent (supports cross-agent children).
	// +optional
	// +kubebuilder:validation:MaxLength=253
	ParentAgentRef string `json:"parentAgentRef,omitempty"`

	// ParentItemSeq pins the parent transcript snapshot cutoff for parent-snapshot / artifacts-only.
	// +optional
	// +kubebuilder:validation:Minimum=0
	ParentItemSeq int64 `json:"parentItemSeq,omitempty"`

	// Visibility sets a delegated subagent session's visibility ("shared" or "private").
	// +optional
	// +kubebuilder:validation:Enum="";shared;private
	Visibility string `json:"visibility,omitempty"`

	// Owner records the verified owning human user when Visibility is "private".
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Owner string `json:"owner,omitempty"`

	// Subagent holds domain-agnostic delegated subagent metadata.
	// +optional
	Subagent *RunSubagentSettings `json:"subagent,omitempty"`

	// Model persists a default harness model ID on the newly created session.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	Model string `json:"model,omitempty"`

	// ReasoningEffort persists a default reasoning/thinking effort on the newly created session.
	// +optional
	// +kubebuilder:validation:MaxLength=32
	ReasoningEffort string `json:"reasoningEffort,omitempty"`

	// ConfigOptions persists non-model session config options (e.g. mode) on the newly created session.
	// +optional
	ConfigOptions map[string]string `json:"configOptions,omitempty"`
}

// RunRepository is what a repository run runs against: a code.railgrid.ai
// Repository of the workspace, at an approved commit. The runner clones it
// with a short-lived read-only token minted for every start, and the work
// comes back as one snapshot commit on top of BaseCommit, which is
// published to Branch (and proposed as a pull request when PullRequest
// says so). The Agent's ServiceAccount does all of it: it needs, on the
// Repository, what README "Repository runs" lists.
type RunRepository struct {
	// RepositoryRef names the code.railgrid.ai Repository, in the Run's
	// workspace.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	RepositoryRef string `json:"repositoryRef"`
	// BaseCommit is the approved commit the attempt starts from.
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{40}$`
	BaseCommit string `json:"baseCommit"`
	// EnvironmentID identifies an opt-in reusable development checkout on
	// the runner.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`
	EnvironmentID string `json:"environmentID,omitempty"`
	// CommitMessage is the subject of the snapshot commit: one line. Empty is
	// the runner's canonical one.
	// +optional
	// +kubebuilder:validation:MaxLength=200
	CommitMessage string `json:"commitMessage,omitempty"`
	// Branch is where the snapshot commit is published. It must not exist
	// yet, or already be at that commit. Empty is agents/<run>.
	// +optional
	// +kubebuilder:validation:MaxLength=255
	Branch string `json:"branch,omitempty"`
	// PullRequest proposes the published branch as a pull request.
	// +optional
	PullRequest *RunPullRequestSpec `json:"pullRequest,omitempty"`
	// Artifacts are files under artifacts/ in the worktree the runner
	// collects when the attempt completes. A missing file is left out.
	// +optional
	// +kubebuilder:validation:MaxItems=8
	// +listType=map
	// +listMapKey=name
	Artifacts []RunArtifactSpec `json:"artifacts,omitempty"`
	// Verification names the checks the runner reports, and the commands it
	// runs, before the result is exported.
	// +optional
	Verification *RunVerification `json:"verification,omitempty"`
	// RequiredToolchains are what the runner must offer to take the attempt
	// (go, node, ...).
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=128
	RequiredToolchains []string `json:"requiredToolchains,omitempty"`
}

// RunPullRequestSpec is the pull request a repository run opens from its
// branch.
type RunPullRequestSpec struct {
	// Title is the pull request's title.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Title string `json:"title"`
	// Body is its description.
	// +optional
	// +kubebuilder:validation:MaxLength=16384
	Body string `json:"body,omitempty"`
	// Base is the branch it merges into. Empty is the Repository's default
	// branch.
	// +optional
	// +kubebuilder:validation:MaxLength=255
	Base string `json:"base,omitempty"`
	// Draft opens it as a draft.
	// +optional
	Draft bool `json:"draft,omitempty"`
}

// RunArtifactSpec is one file a repository run hands back besides its
// commit.
type RunArtifactSpec struct {
	// Name is the artifact's name: a runner identifier, not one of the
	// names the runner and the add-on keep for themselves (git-result.json,
	// git-result.bundle, screenshots.json).
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`
	Name string `json:"name"`
	// Path is the file, relative to the worktree, under artifacts/.
	// +kubebuilder:validation:MinLength=11
	// +kubebuilder:validation:MaxLength=1024
	Path string `json:"path"`
	// MediaType is what the file is; empty is what the runner says.
	// +optional
	// +kubebuilder:validation:MaxLength=127
	MediaType string `json:"mediaType,omitempty"`
}

// RunVerification is what the runner checks before it exports a result.
type RunVerification struct {
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=128
	Names []string `json:"names,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=4096
	Commands []string `json:"commands,omitempty"`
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
	// Result is a repository run's Git result, verified against the attempt
	// and the base it was asked for, and where it was published.
	// +optional
	Result *RunResult `json:"result,omitempty"`
	// Artifacts are the files a repository run handed back, kept by the
	// add-on: their receipts, verified when they were fetched from the
	// runner and again whenever they are read (runs/{name}/artifact).
	// +optional
	// +kubebuilder:validation:MaxItems=16
	// +listType=map
	// +listMapKey=name
	Artifacts []RunArtifact `json:"artifacts,omitempty"`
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
	// WorkspaceKey is the runner-allocated folder workspace key for this session, when bound.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	WorkspaceKey string `json:"workspaceKey,omitempty"`
	// Branch is the checked-out git branch for this session's folder workspace, when bound.
	// +optional
	// +kubebuilder:validation:MaxLength=255
	Branch string `json:"branch,omitempty"`
}

// RunUsage is a run's cost.
type RunUsage struct {
	// +optional
	InputTokens int64 `json:"inputTokens,omitempty"`
	// +optional
	OutputTokens int64 `json:"outputTokens,omitempty"`
	// CacheReadTokens is the subset of InputTokens served from a prompt cache.
	// +optional
	CacheReadTokens int64 `json:"cacheReadTokens,omitempty"`
	// CacheWriteTokens is the subset of InputTokens written into a prompt cache.
	// +optional
	CacheWriteTokens int64 `json:"cacheWriteTokens,omitempty"`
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

// RunResult is what a repository run produced: the snapshot commit on top of
// the approved base, or that nothing changed, and where it went.
type RunResult struct {
	// BaseCommit is the approved base the attempt ran against.
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{40}$`
	BaseCommit string `json:"baseCommit"`
	// Commit is the exported commit; absent when NoChanges.
	// +optional
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{40}$`
	Commit string `json:"commit,omitempty"`
	// Tree is the snapshot commit's tree; absent when NoChanges.
	// +optional
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{40}$`
	Tree string `json:"tree,omitempty"`
	// NoChanges reports that the worktree still matched the base: there is
	// no commit, no bundle and nothing published.
	// +optional
	NoChanges bool `json:"noChanges,omitempty"`
	// ResultDigest is the sha256 (hex) of the runner's git-result.json.
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{64}$`
	ResultDigest string `json:"resultDigest"`
	// BundleDigest and BundleSize are the git-result.bundle's sha256 (hex)
	// and length; absent when NoChanges.
	// +optional
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{64}$`
	BundleDigest string `json:"bundleDigest,omitempty"`
	// +optional
	BundleSize int64 `json:"bundleSize,omitempty"`
	// SnapshotRef is the code add-on's handle on the staged bundle
	// (repositories/stage-snapshot).
	// +optional
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{64}$`
	SnapshotRef string `json:"snapshotRef,omitempty"`
	// Branch is where Commit was published, once it was.
	// +optional
	// +kubebuilder:validation:MaxLength=255
	Branch string `json:"branch,omitempty"`
	// PullRequest is the pull request proposing Branch, once it is open.
	// +optional
	PullRequest *RunPullRequest `json:"pullRequest,omitempty"`
}

// RunPullRequest is the pull request a repository run opened.
type RunPullRequest struct {
	// +kubebuilder:validation:Minimum=1
	Number int `json:"number"`
	// URL is where the forge shows it.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	URL string `json:"url,omitempty"`
	// Base is the branch it merges into.
	// +optional
	// +kubebuilder:validation:MaxLength=255
	Base string `json:"base,omitempty"`
}

// RunArtifact is the receipt of one file a repository run handed back.
type RunArtifact struct {
	// Name is the artifact's name: git-result.json, git-result.bundle,
	// screenshots.json, or one the run declared.
	// +kubebuilder:validation:MaxLength=128
	Name string `json:"name"`
	// MediaType is what the runner said it is.
	// +optional
	// +kubebuilder:validation:MaxLength=127
	MediaType string `json:"mediaType,omitempty"`
	// Digest is the sha256 (hex) of its bytes.
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{64}$`
	Digest string `json:"digest"`
	// Size is its length in bytes.
	Size int64 `json:"size"`
	// CreatedAt is when the add-on kept it.
	// +optional
	CreatedAt *metav1.Time `json:"createdAt,omitempty"`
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
