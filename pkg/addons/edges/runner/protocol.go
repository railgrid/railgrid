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

// Package runner is runner/v1, what a coding-harness runner on an edge and the
// caller that dispatches to it say to each other: the requests, receipts,
// events and errors. The runner itself is server; reaching one through the
// edges add-on is client, and following an attempt to its end is dispatch.
// This package and those two are what a consumer imports, and none of them
// pulls in the edge's side.
package runner

import (
	"encoding/json"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// ProtocolVersion is the wire protocol implemented by the local runner.
const ProtocolVersion = "runner/v1"

// MaxSteerInstructionsBytes bounds SteerRequest.Instructions accepted by runner/v1.
const MaxSteerInstructionsBytes = 64 << 10

// Phase describes the durable lifecycle of an attempt.
type Phase string

const (
	PhaseAccepted   Phase = "accepted"
	PhaseStarting   Phase = "starting"
	PhaseRunning    Phase = "running"
	PhaseNeedsInput Phase = "needs_input"
	PhaseCancelling Phase = "cancelling"
	PhaseCancelled  Phase = "cancelled"
	PhaseCompleted  Phase = "completed"
	PhaseFailed     Phase = "failed"
)

// IsTerminal reports whether p no longer has a live execution.
func (p Phase) IsTerminal() bool {
	switch p {
	case PhaseCancelled, PhaseCompleted, PhaseFailed:
		return true
	default:
		return false
	}
}

// EventType values are the bounded, replayable events exposed by the runner.
const (
	EventAccepted   = "accepted"
	EventStarted    = "started"
	EventProgress   = "progress"
	EventCheckpoint = "checkpoint"
	EventNeedsInput = "needs_input"
	EventArtifact   = "artifact"
	EventCompleted  = "completed"
	EventFailed     = "failed"
	EventCancelled  = "cancelled"
)

// ErrorCode values are stable protocol errors. Callers should branch on Code,
// not on Message.
const (
	ErrorInvalidRequest        = "invalid_request"
	ErrorUnauthorized          = "unauthorized"
	ErrorForbidden             = "forbidden"
	ErrorNotFound              = "not_found"
	ErrorUnsupportedVersion    = "unsupported_version"
	ErrorUnsupportedCapability = "unsupported_capability"
	ErrorBusy                  = "busy"
	ErrorStaleAttempt          = "stale_attempt"
	ErrorIdempotencyConflict   = "idempotency_conflict"
	ErrorCheckpointUnavailable = "checkpoint_unavailable"
	ErrorCursorExpired         = "cursor_expired"
	ErrorUnavailable           = "unavailable"
)

// InputFilesCapability is the versioned capability for authenticated file
// staging before Start. A coordinator must check for it before uploading or
// including InputFiles in a StartRequest; older runners may reject unknown
// fields and cannot serve the staged bytes to a harness.
const InputFilesCapability = "input-files-v1"

// Per-attempt permission mode values, ordered from strictest to most
// permissive. Requests are always capped by the edge's configured ceiling.
const (
	PermissionModePlan        = harness.PermissionModePlan
	PermissionModeDefault     = harness.PermissionModeDefault
	PermissionModeAcceptEdits = harness.PermissionModeAcceptEdits
	PermissionModeBypass      = harness.PermissionModeBypass
)

// ACPSessionsCapability advertises that this runner manages first-class logical
// ACP sessions under /runner/v1/sessions (open/attach, inspect, config,
// mcp-tokens, close) with hibernatable process backing.
const ACPSessionsCapability = "acp-sessions-v2"

// InBandElicitationCapability advertises that this runner parks ACP
// elicitation/create and session/request_input requests in-band and accepts
// structured answers on Resume (with durable fallback after park TTL expiry or
// runner restart).
const InBandElicitationCapability = "elicitation-inband-v1"

// OpenSessionRequest opens or attaches a logical ACP session without executing
// a prompt turn. HarnessCredential is dispatch-only and never persisted.
type OpenSessionRequest struct {
	ProtocolVersion      string                  `json:"protocolVersion,omitempty"`
	SessionKey           string                  `json:"sessionKey,omitempty"`
	SessionID            string                  `json:"sessionID,omitempty"`
	WorkspaceID          string                  `json:"workspaceID,omitempty"`
	FolderWorkspace      *FolderWorkspaceRequest `json:"folderWorkspace,omitempty"`
	SystemPrompt         string                  `json:"systemPrompt,omitempty"`
	PermissionMode       string                  `json:"permissionMode,omitempty"`
	DesiredConfigOptions map[string]string       `json:"desiredConfigOptions,omitempty"`
	HarnessCredential    *HarnessCredential      `json:"harnessCredential,omitempty"`
}

// SessionInfo describes the logical state of one runner-managed ACP session.
type SessionInfo struct {
	SessionID         string                     `json:"sessionId"`
	SessionKey        string                     `json:"sessionKey,omitempty"`
	Harness           string                     `json:"harness,omitempty"`
	Workdir           string                     `json:"workdir,omitempty"`
	FolderWorkspace   *FolderWorkspaceReceipt    `json:"folderWorkspace,omitempty"`
	ConfigOptions     []harness.ConfigOption     `json:"configOptions"`
	AvailableCommands []harness.AvailableCommand `json:"availableCommands"`
	Models            []harness.Model            `json:"models,omitempty"`
	CurrentMode       string                     `json:"currentMode,omitempty"`
	Warm              bool                       `json:"warm"`
	UpdatedAt         time.Time                  `json:"updatedAt"`
}

// RefreshSessionMCPTokensRequest replaces upstream MCP bearer tokens on a
// logical session's single loopback MCP proxy.
type RefreshSessionMCPTokensRequest struct {
	ProtocolVersion string            `json:"protocolVersion,omitempty"`
	Tokens          map[string]string `json:"tokens"`
}

// SessionMetaResponse is returned by GET /runner/v1/session-meta.
type SessionMetaResponse struct {
	Harness           string                     `json:"harness,omitempty"`
	FolderID          string                     `json:"folderId,omitempty"`
	ConfigOptions     []harness.ConfigOption     `json:"configOptions,omitempty"`
	AvailableCommands []harness.AvailableCommand `json:"availableCommands,omitempty"`
}

// SessionConfigRequest updates one live config option on a logical ACP session.
type SessionConfigRequest struct {
	ConfigID          string `json:"configId"`
	Value             string `json:"value"`
	MaxPermissionMode string `json:"maxPermissionMode,omitempty"`
}

// SessionConfigResponse echoes the updated config option for a logical ACP session.
type SessionConfigResponse struct {
	SessionID         string                     `json:"sessionId"`
	ConfigID          string                     `json:"configId"`
	Value             string                     `json:"value"`
	ConfigOptions     []harness.ConfigOption     `json:"configOptions,omitempty"`
	AvailableCommands []harness.AvailableCommand `json:"availableCommands,omitempty"`
	CurrentMode       string                     `json:"currentMode,omitempty"`
	Warm              bool                       `json:"warm"`
}

// PermissionOption describes one ceiling-filtered choice offered on an ACP
// permission request (for example ExitPlanMode options).
type PermissionOption = harness.PermissionOption

// SteerCapability advertises that this runner accepts mid-turn steering
// requests on POST /runner/v1/attempts/{id}/steer.
const SteerCapability = "steer-v1"

// MCPTokenRefreshCapability advertises that this runner proxies remote MCP
// servers locally and accepts mid-attempt MCP bearer token updates on
// POST /runner/v1/attempts/{id}/mcp-tokens.
const MCPTokenRefreshCapability = "mcp-token-refresh-v1"

// EnrolledFoldersCapability advertises that this runner accepts
// StartRequest.FolderWorkspace and DELETE /runner/v1/folder-workspaces/{key}.
const EnrolledFoldersCapability = "enrolled-folders-v1"

// WorkspaceGitCapability advertises that this runner serves read-only git
// status and diff endpoints under /runner/v1/folder-workspaces/{key}/git/.
const WorkspaceGitCapability = "workspace-git-v1"

// WorkspaceFilesCapability advertises that this runner serves read-only lazy
// directory listings and bounded file reads under
// /runner/v1/folder-workspaces/{key}/files/.
const WorkspaceFilesCapability = "workspace-files-v1"

// FolderCatalogCapability advertises host directory browsing (defaulting to
// $HOME), branch listing, and managed + external worktree discovery/reuse
// endpoints.
const FolderCatalogCapability = "folder-catalog-v1"

// FolderWorkspaceRequest binds a conversational turn to one or more host-enrolled
// local folders (in isolated git worktree mode by default, or direct in-place mode).
type FolderWorkspaceRequest struct {
	PrimaryFolderID       string            `json:"primaryFolderId"`
	AdditionalFolderIDs   []string          `json:"additionalFolderIds,omitempty"`
	Mode                  string            `json:"mode,omitempty"`
	BaseRef               string            `json:"baseRef,omitempty"`
	BaseRefs              map[string]string `json:"baseRefs,omitempty"`
	WorkspaceKey          string            `json:"workspaceKey,omitempty"`
	ReuseWorkspaceKey     string            `json:"reuseWorkspaceKey,omitempty"`
	ExternalWorktreePaths map[string]string `json:"externalWorktreePaths,omitempty"`
}

// ResolvedFolderRef describes one resolved folder attached to a folder-bound attempt.
type ResolvedFolderRef struct {
	ID         string `json:"id"`
	Path       string `json:"path"`
	Branch     string `json:"branch,omitempty"`
	BaseCommit string `json:"baseCommit,omitempty"`
	Mode       string `json:"mode"`
	External   bool   `json:"external,omitempty"`
}

// FolderWorkspaceReceipt reports the resolved working directory, mode, branch,
// and attached sibling folders for a folder-bound attempt.
type FolderWorkspaceReceipt struct {
	PrimaryFolderID   string              `json:"primaryFolderId"`
	Mode              string              `json:"mode"`
	Workdir           string              `json:"workdir"`
	Branch            string              `json:"branch,omitempty"`
	BaseCommit        string              `json:"baseCommit,omitempty"`
	WorkspaceKey      string              `json:"workspaceKey,omitempty"`
	External          bool                `json:"external,omitempty"`
	AdditionalFolders []ResolvedFolderRef `json:"additionalFolders,omitempty"`
}

// WorkspaceGitFile describes one changed or untracked file in a folder workspace.
type WorkspaceGitFile struct {
	Path      string `json:"path"`
	Status    string `json:"status"`
	Staged    bool   `json:"staged,omitempty"`
	Additions int    `json:"additions,omitempty"`
	Deletions int    `json:"deletions,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
}

// WorkspaceGitStatus is the bounded read-only git status of one folder in a session workspace.
type WorkspaceGitStatus struct {
	FolderID   string             `json:"folderId"`
	Path       string             `json:"path"`
	Mode       string             `json:"mode"`
	External   bool               `json:"external,omitempty"`
	Branch     string             `json:"branch,omitempty"`
	BaseCommit string             `json:"baseCommit,omitempty"`
	HeadCommit string             `json:"headCommit,omitempty"`
	Ahead      int                `json:"ahead,omitempty"`
	Behind     int                `json:"behind,omitempty"`
	Clean      bool               `json:"clean"`
	Files      []WorkspaceGitFile `json:"files,omitempty"`
	Truncated  bool               `json:"truncated,omitempty"`
}

// BrowseEntry describes one subdirectory visible in the host folder browser.
type BrowseEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsGitRepo bool   `json:"isGitRepo"`
}

// FolderBrowseResponse is returned by GET /runner/v1/folders/browse.
type FolderBrowseResponse struct {
	Roots   []string      `json:"roots"`
	Path    string        `json:"path"`
	Parent  string        `json:"parent,omitempty"`
	Entries []BrowseEntry `json:"entries"`
}

// FolderBranch describes one local or remote git branch in an enrolled folder.
type FolderBranch struct {
	Name    string `json:"name"`
	Current bool   `json:"current,omitempty"`
	Remote  bool   `json:"remote,omitempty"`
}

// FolderBranchesResponse is returned by GET /runner/v1/folders/{folderId}/branches.
type FolderBranchesResponse struct {
	FolderID       string         `json:"folderId"`
	CurrentBranch  string         `json:"currentBranch,omitempty"`
	DefaultBranch  string         `json:"defaultBranch,omitempty"`
	DefaultBaseRef string         `json:"defaultBaseRef,omitempty"`
	Branches       []FolderBranch `json:"branches"`
}

// WorktreeSummary describes one managed or external git worktree eligible for reuse.
type WorktreeSummary struct {
	Name          string            `json:"name"`
	Branch        string            `json:"branch,omitempty"`
	Path          string            `json:"path"`
	Managed       bool              `json:"managed"`
	External      bool              `json:"external"`
	Busy          bool              `json:"busy,omitempty"`
	WorkspaceKey  string            `json:"workspaceKey,omitempty"`
	ExternalPaths map[string]string `json:"externalPaths,omitempty"`
	UpdatedAt     string            `json:"updatedAt,omitempty"`
}

// FolderWorktreesResponse is returned by GET /runner/v1/folder-workspaces.
type FolderWorktreesResponse struct {
	Worktrees []WorktreeSummary `json:"worktrees"`
}

// WorkspaceGitDiff is a bounded unified diff for one folder or file in a session workspace.
type WorkspaceGitDiff struct {
	FolderID    string `json:"folderId"`
	Path        string `json:"path,omitempty"`
	Scope       string `json:"scope"`
	UnifiedDiff string `json:"unifiedDiff"`
	Binary      bool   `json:"binary,omitempty"`
	Truncated   bool   `json:"truncated,omitempty"`
}

// WorkspaceFileEntry describes one file or subdirectory inside a session folder workspace.
type WorkspaceFileEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Dir  bool   `json:"dir,omitempty"`
	Size int64  `json:"size,omitempty"`
}

// WorkspaceFileList is a bounded single-directory listing inside a session folder workspace.
type WorkspaceFileList struct {
	FolderID  string               `json:"folderId"`
	Path      string               `json:"path"`
	Entries   []WorkspaceFileEntry `json:"entries"`
	Truncated bool                 `json:"truncated,omitempty"`
}

// WorkspaceFileContent is a bounded read-only file preview inside a session folder workspace.
type WorkspaceFileContent struct {
	FolderID  string `json:"folderId"`
	Path      string `json:"path"`
	Content   string `json:"content,omitempty"`
	Size      int64  `json:"size"`
	Binary    bool   `json:"binary,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// WorkspaceFileResolveRequest asks the runner to check which candidate paths
// resolve to existing regular files inside a session folder workspace.
type WorkspaceFileResolveRequest struct {
	Paths []string `json:"paths"`
}

// WorkspaceFileResolveMatch describes one candidate path that resolved to an
// existing regular file inside a session folder workspace.
type WorkspaceFileResolveMatch struct {
	Input    string `json:"input"`
	FolderID string `json:"folderId"`
	Path     string `json:"path"`
	HostPath string `json:"hostPath,omitempty"`
}

// WorkspaceFileResolveResponse returns the subset of requested paths that exist
// as regular, readable-confined files inside the session workspace.
type WorkspaceFileResolveResponse struct {
	Matches []WorkspaceFileResolveMatch `json:"matches"`
}

// HarnessCapability describes an installed harness and its readiness.
type HarnessCapability struct {
	Name              string                     `json:"name"`
	Version           string                     `json:"version"`
	Ready             bool                       `json:"ready"`
	HostAuth          string                     `json:"hostAuth,omitempty"`
	Reasons           []string                   `json:"reasons,omitempty"`
	Models            []harness.Model            `json:"models,omitempty"`
	ConfigOptions     []harness.ConfigOption     `json:"configOptions,omitempty"`
	AvailableCommands []harness.AvailableCommand `json:"availableCommands,omitempty"`
}

// Capacity is the execution capacity advertised by a runner.
// Maximum <= 0 means unlimited concurrent executions.
type Capacity struct {
	Maximum int `json:"maximum"`
	Used    int `json:"used"`
}

// Capabilities is returned by GET /runner/v1/capabilities.
type Capabilities struct {
	ProtocolVersion string              `json:"protocolVersion"`
	RunnerID        string              `json:"runnerID"`
	Version         string              `json:"version"`
	OS              string              `json:"os"`
	Architecture    string              `json:"architecture"`
	Harnesses       []HarnessCapability `json:"harnesses,omitempty"`
	Toolchains      []string            `json:"toolchains,omitempty"`
	Environment     []string            `json:"environment,omitempty"`
	Verification    []string            `json:"verificationCapabilities,omitempty"`
	Capacity        Capacity            `json:"capacity"`
	Ready           bool                `json:"ready"`
	Reasons         []string            `json:"reasons,omitempty"`
}

// ExecutionLimits bounds adapter execution. The runner enforces duration and
// emitted-output limits; MaxTurns is limited to one because one adapter launch
// represents one turn in this protocol revision.
type ExecutionLimits struct {
	MaxDurationSeconds int `json:"maxDurationSeconds,omitempty"`
	MaxOutputBytes     int `json:"maxOutputBytes,omitempty"`
	MaxTurns           int `json:"maxTurns,omitempty"`
}

// VerificationRequirements records the checks approved for an attempt.
type VerificationRequirements struct {
	Names    []string `json:"names,omitempty"`
	Commands []string `json:"commands,omitempty"`
}

// ResourceRequest identifies a preconfigured shared resource. Resource values
// are names only: the runner never provisions ports, containers, or clusters.
type ResourceRequest struct {
	Name string `json:"name"`
}

// InputFile identifies one immutable file staged for an attempt. The runner
// verifies Size and Digest both when it receives the bytes and when Start
// consumes them. Name is a single filename. GroupID and RelativePath preserve
// a selected resource set's relative layout; files without a group get a
// private directory of their own.
type InputFile struct {
	ID string `json:"id"`
	// Name is the final path component and a display label.
	Name string `json:"name"`
	// GroupID lets related files share a directory for relative links. It is
	// usually the selected skill's stable ID and is never a filesystem path.
	GroupID string `json:"groupID,omitempty"`
	// RelativePath is the safe source path beneath GroupID's private directory.
	RelativePath string `json:"relativePath,omitempty"`
	MediaType    string `json:"mediaType"`
	Digest       string `json:"digest"`
	Size         int64  `json:"size"`
}

// ArtifactSpec is an approved logical artifact. Path is relative to the task
// worktree and is only used when the adapter reports an artifact event.
type ArtifactSpec struct {
	Name      string `json:"name"`
	Path      string `json:"path,omitempty"`
	MediaType string `json:"mediaType,omitempty"`
	Digest    string `json:"digest,omitempty"`
	// CollectOnCompletion asks Runner to copy this fixed path after a successful
	// adapter run. The artifact is optional: a missing file is ignored, and one
	// that is unsafe, oversize or unreadable is skipped with an artifact event
	// whose data carries "skipped"; neither changes the attempt's phase. Older
	// event-only artifact declarations retain their behavior.
	CollectOnCompletion bool `json:"collectOnCompletion,omitempty"`
}

// RepositorySource tells the runner where to get a repository it does not
// keep a local checkout of. The coordinator sends it with each start; the
// runner clones into a cache it owns under its state directory.
//
// It is dispatch data, not approved attempt input: Start strips it before the
// request is fingerprinted or persisted, so the credential never reaches the
// runner's durable state and a retry carrying a freshly minted one is still
// the same request.
type RepositorySource struct {
	// RemoteURL is the Git URL to clone from. HTTPS and SSH are accepted;
	// the URL itself must never carry embedded credentials.
	RemoteURL string `json:"remoteURL"`
	// Username accompanies Token for HTTPS remotes. Empty means the usual
	// token-bearing placeholder.
	Username string `json:"username,omitempty"`
	// Token is a short-lived read-only credential. It is used for one fetch
	// and is never written to disk, logged, or passed on the command line.
	Token string `json:"token,omitempty"`
}

// HarnessCredential is the caller's harness identity for one attempt.
//
// Like RepositorySource it is DISPATCH DATA, not approved attempt input: Start
// and Resume strip it before the request is fingerprinted or persisted, so it
// never reaches the runner's durable journal and a retry carrying a freshly
// minted value is still the same request. The runner holds it in memory for the
// life of the attempt and hands it to the adapter for each launch.
//
// A runner has no identity of its own. Every start must carry one, which is
// what keeps a machine that hosts a harness from being a shared model account.
type HarnessCredential struct {
	// Kind is one of the host-managed harness.Credential kinds: claude-host,
	// codex-host, or antigravity-host.
	Kind string `json:"kind"`
	// Value is unused for host-managed credentials and must be empty.
	Value string `json:"value"`
	// Environment is what else the identity brings: further credentials the
	// turn runs with, exported into the harness child's environment under the
	// names given — a GitHub token as GH_TOKEN is the case this exists for. It
	// is dispatch data like Value: stripped with it, held in memory for the
	// attempt, and sent again on every resume. The runner accepts only the
	// names on its allow-list (GH_TOKEN, GITHUB_TOKEN): a caller may bring a
	// credential, never configure the child's environment.
	Environment []EnvironmentVariable `json:"environment,omitempty"`
	// MCPServers are remote MCP servers the identity may reach during the
	// turn, attached to the harness alongside the runner's own permission
	// server. The case this exists for is the agent's own configuration
	// endpoint, which lets the turn edit the agent it runs as. Each carries a
	// bearer valid for this attempt only, so like Value it is dispatch data:
	// stripped, held in memory, sent again on every resume, never written
	// down. Only a runner advertising the remote-mcp-v1 capability accepts the
	// field; an older one refuses the request as an unknown field.
	MCPServers []MCPServer `json:"mcpServers,omitempty"`
}

// EnvironmentVariable is one name=value an identity brings to a launch.
type EnvironmentVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MCPServer is one remote streamable-HTTP MCP server a launch may reach.
type MCPServer struct {
	// Name is how the harness addresses the server: its tools appear as
	// mcp__<name>__<tool> to Claude Code. Lowercase letters, digits and
	// dashes; "railgrid" is the runner's own permission server and is refused.
	Name string `json:"name"`
	// URL is the server's https endpoint.
	URL string `json:"url"`
	// Token is the bearer sent as Authorization on every request. Never
	// logged and never placed on a command line.
	Token string `json:"token"`
	// AllowedTools says which of the server's tools the harness may call
	// without asking. Empty is a server that gates its own calls (the agent's
	// configuration endpoint): every tool of it is pre-approved. Set, only
	// the tools named are; any other tool of the server goes through the
	// harness's permission prompts, and a harness that cannot ask per tool is
	// not given the server at all. Only a runner advertising the
	// remote-mcp-tools-v1 capability accepts the field.
	AllowedTools []string `json:"allowedTools,omitempty"`
}

// StartRequest is the approved execution envelope accepted by Start.
//
// There are two shapes. A REPOSITORY attempt names RepositoryID and BaseCommit
// and runs in a fresh task clone at that commit; this is what a coding
// coordinator sends. A WORKSPACE attempt names WorkspaceID instead and runs in a
// directory the runner keeps across attempts; this is what a conversational
// agent sends, where there is no commit to pin and the working files are the
// point. The two are mutually exclusive.
type StartRequest struct {
	ProtocolVersion string `json:"protocolVersion,omitempty"`
	RequestID       string `json:"requestID"`
	TaskID          string `json:"taskID"`
	AttemptID       string `json:"attemptID"`
	AttemptEpoch    uint64 `json:"attemptEpoch"`
	// RepositoryID and BaseCommit are required unless WorkspaceID is set.
	RepositoryID string `json:"repositoryID,omitempty"`
	// EnvironmentID is a coordinator-scoped ticket identity. Reuse also requires
	// an opt-in policy in the approved repository revision.
	EnvironmentID string `json:"environmentID,omitempty"`
	BaseCommit    string `json:"baseCommit,omitempty"`
	// WorkspaceID names a directory the runner owns and keeps across
	// attempts, under its managed worktree root. Mutually exclusive with
	// RepositoryID: a workspace has no approved commit to verify.
	WorkspaceID string `json:"workspaceID,omitempty"`
	// SessionID continues an existing harness session in a NEW attempt, which
	// is how consecutive turns of one conversation stay one session. Resuming
	// a parked attempt uses ResumeRequest instead.
	SessionID string `json:"sessionID,omitempty"`
	// HarnessCredential is the identity this attempt runs as. Required, and
	// stripped before anything durable is derived from the request.
	HarnessCredential      *HarnessCredential `json:"harnessCredential,omitempty"`
	SystemPrompt           string             `json:"systemPrompt,omitempty"`
	Instructions           string             `json:"instructions"`
	Model                  string             `json:"model,omitempty"`
	ReasoningEffort        string             `json:"reasoningEffort,omitempty"`
	ApprovedInput          json.RawMessage    `json:"approvedInput,omitempty"`
	RequiredCapabilities   []string           `json:"requiredCapabilities,omitempty"`
	RequiredToolchains     []string           `json:"requiredToolchains,omitempty"`
	RequiredEnvironment    []string           `json:"requiredEnvironment,omitempty"`
	RequiredHarness        string             `json:"requiredHarness,omitempty"`
	RequiredHarnessVersion string             `json:"requiredHarnessVersion,omitempty"`
	// AskPermission opts this attempt into the permission round-trip: a tool
	// call the harness's permission mode does not pre-approve becomes a
	// needs_input on the attempt, carrying Receipt.Permission, instead of being
	// denied where nobody can see it. The resume answers it with a verdict.
	//
	// It is opt-in because answering one is work a coordinator has to do. A
	// coordinator that does not send it — or an older one that has never heard
	// of the field — gets exactly the behaviour it had before: anything that
	// would have prompted is denied and the turn carries on.
	AskPermission bool `json:"askPermission,omitempty"`
	// PermissionMode optionally requests a per-attempt permission mode (plan,
	// default, acceptEdits, or bypassPermissions). Empty keeps the edge's configured
	// ceiling; requests more permissive than the ceiling are capped to it.
	PermissionMode string `json:"permissionMode,omitempty"`
	// DesiredConfigOptions carries generic ACP config option overrides (such as
	// mode or collaboration_mode) validated against the edge permission ceiling.
	DesiredConfigOptions map[string]string `json:"desiredConfigOptions,omitempty"`
	ExportGitResult      bool              `json:"exportGitResult,omitempty"`
	// CommitMessage is the subject the exported git result's snapshot commit
	// is stamped with: one line of coordinator-authored public text, such as
	// the ticket's title or "Address review on #7". It is the coordinator's
	// to choose and the coordinator's to verify downstream — nothing the model
	// wrote reaches git metadata. Empty keeps the canonical message.
	CommitMessage   string                   `json:"commitMessage,omitempty"`
	Limits          ExecutionLimits          `json:"limits,omitempty"`
	Verification    VerificationRequirements `json:"verification,omitempty"`
	Resources       []ResourceRequest        `json:"resources,omitempty"`
	Artifacts       []ArtifactSpec           `json:"artifacts,omitempty"`
	InputFiles      []InputFile              `json:"inputFiles,omitempty"`
	Repository      *RepositorySource        `json:"repository,omitempty"`
	FolderWorkspace *FolderWorkspaceRequest  `json:"folderWorkspace,omitempty"`
}

// CancelRequest requests cancellation of an active attempt.
type CancelRequest struct {
	ProtocolVersion string `json:"protocolVersion,omitempty"`
	RequestID       string `json:"requestID"`
	TaskID          string `json:"taskID"`
	AttemptID       string `json:"attemptID"`
	AttemptEpoch    uint64 `json:"attemptEpoch"`
}

// SteerRequest injects a mid-turn user steering message into an active attempt.
type SteerRequest struct {
	ProtocolVersion string `json:"protocolVersion,omitempty"`
	TaskID          string `json:"taskID"`
	AttemptID       string `json:"attemptID"`
	AttemptEpoch    uint64 `json:"attemptEpoch"`
	RequestID       string `json:"requestID"`
	Instructions    string `json:"instructions"`
}

// RefreshMCPTokensRequest replaces the in-memory upstream bearer tokens used
// by a live attempt's local MCP auth proxy without restarting the harness.
type RefreshMCPTokensRequest struct {
	ProtocolVersion string            `json:"protocolVersion,omitempty"`
	TaskID          string            `json:"taskID"`
	AttemptID       string            `json:"attemptID"`
	AttemptEpoch    uint64            `json:"attemptEpoch"`
	RequestID       string            `json:"requestID"`
	Tokens          map[string]string `json:"tokens"`
}

// ResumeRequest continues a needs-input attempt in its existing session.
//
// It carries the harness credential again rather than relying on one the runner
// kept: a resume may arrive after a runner restart, and nothing about the
// caller's identity survives on the host.
type ResumeRequest struct {
	ProtocolVersion   string             `json:"protocolVersion,omitempty"`
	RequestID         string             `json:"requestID"`
	TaskID            string             `json:"taskID"`
	AttemptID         string             `json:"attemptID"`
	AttemptEpoch      uint64             `json:"attemptEpoch"`
	SessionID         string             `json:"sessionID,omitempty"`
	ClarificationID   string             `json:"clarificationID,omitempty"`
	ApprovedInput     json.RawMessage    `json:"approvedInput,omitempty"`
	Resolution        string             `json:"resolution,omitempty"`
	Instructions      string             `json:"instructions,omitempty"`
	HarnessCredential *HarnessCredential `json:"harnessCredential,omitempty"`
	// PermissionID answers an outstanding Receipt.Permission, and must equal
	// its ID. It is the fence: a verdict that names a different request is
	// refused rather than applied to whatever the harness is waiting on now.
	PermissionID string `json:"permissionID,omitempty"`
	// PermissionDecision is the verdict, PermissionAllow or PermissionDeny. It
	// is required whenever PermissionID is set, and forbidden otherwise.
	//
	// A permission resume does NOT relaunch the harness: the tool call is still
	// open on a child that never stopped, so the verdict is handed to it and
	// the SAME turn continues. Resolution, when present, is the human's own
	// words and is passed to the harness as the reason for a denial.
	PermissionDecision string `json:"permissionDecision,omitempty"`
	// PermissionOptionID optionally selects one advertised option from
	// Receipt.Permission.Options (for example ExitPlanMode choices).
	PermissionOptionID string `json:"permissionOptionID,omitempty"`
}

// Error describes a structured protocol failure.
type Error struct {
	Code             string   `json:"code"`
	Retryable        bool     `json:"retryable"`
	Message          string   `json:"message"`
	Receipt          *Receipt `json:"receipt,omitempty"`
	SnapshotRequired bool     `json:"snapshotRequired,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Clarification is a bounded product question captured from a genuine
// request-user-input harness interaction. Its ID is stable for one session,
// turn, and interaction item and must be echoed by a matching resume.
type Clarification = harness.Clarification

// PermissionDecision values are the verdicts a resume may carry. They are
// spelled out rather than being a bool so that "no decision" is a distinct,
// refusable state: a resume that forgot to say must not silently allow.
const (
	PermissionAllow = "allow"
	PermissionDeny  = "deny"
)

// PermissionRequest is a harness permission prompt waiting on a human.
//
// It is NOT a Clarification, and a caller must not treat it as one. A
// clarification is a product question answered with text, which becomes the
// next turn's instructions. A permission request is a named tool call, with the
// input the harness is holding, waiting on a verdict that is delivered back
// into the call that is still open — so the same turn continues.
//
// Its ID is stable for one session and one tool call and must be echoed by the
// matching resume, exactly as a Clarification's is.
type PermissionRequest struct {
	ID   string `json:"id"`
	Tool string `json:"tool"`
	// Input is a bounded JSON rendering of the tool's input, and it is what the
	// verdict authorizes: that call, those arguments.
	Input string `json:"input,omitempty"`
	// Options carries ceiling-filtered ACP permission choices when the prompt
	// offers more than binary Allow/Deny.
	Options []PermissionOption `json:"options,omitempty"`
}

// Event is an ordered, durable attempt event. Data is bounded by the runner
// before the event is persisted.
type Event struct {
	Cursor       uint64          `json:"cursor"`
	Timestamp    time.Time       `json:"timestamp"`
	AttemptEpoch uint64          `json:"attemptEpoch"`
	Type         string          `json:"type"`
	Message      string          `json:"message,omitempty"`
	Data         json.RawMessage `json:"data,omitempty"`
}

// Artifact is an immutable, named result reference.
type Artifact struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Digest    string    `json:"digest"`
	Length    int64     `json:"length"`
	MediaType string    `json:"mediaType"`
	CreatedAt time.Time `json:"createdAt"`
}

// Receipt is the durable view of an attempt returned by start and inspect.
type Receipt struct {
	ProtocolVersion string                  `json:"protocolVersion"`
	TaskID          string                  `json:"taskID"`
	AttemptID       string                  `json:"attemptID"`
	AttemptEpoch    uint64                  `json:"attemptEpoch"`
	Phase           Phase                   `json:"phase"`
	SessionID       string                  `json:"sessionID,omitempty"`
	Workdir         string                  `json:"workdir,omitempty"`
	FolderWorkspace *FolderWorkspaceReceipt `json:"folderWorkspace,omitempty"`
	Cursor          uint64                  `json:"cursor"`
	Blocker         string                  `json:"blocker,omitempty"`
	Clarification   *Clarification          `json:"clarification,omitempty"`
	// Permission is set when the attempt is parked on a permission prompt
	// rather than on a question. At most one of Clarification and Permission is
	// ever set: they are answered differently and a caller has to know which.
	Permission *PermissionRequest `json:"permission,omitempty"`
	Resources  []string           `json:"resources,omitempty"`
	LastError  *Error             `json:"lastError,omitempty"`
	Artifacts  []Artifact         `json:"artifacts,omitempty"`
	// Cleanup is the runner's current journal observation for terminal cleanup.
	// It is populated by Inspect; older runners omit it.
	Cleanup    *CleanupObservation `json:"cleanup,omitempty"`
	AcceptedAt time.Time           `json:"acceptedAt"`
	UpdatedAt  time.Time           `json:"updatedAt"`
}

// CleanupObservation describes what the runner journal currently knows about
// post-run cleanup. It deliberately contains no hook output or filesystem path.
type CleanupObservation struct {
	State      CleanupState `json:"state"`
	Attempts   int          `json:"attempts,omitempty"`
	ObservedAt time.Time    `json:"observedAt"`
	ExpiresAt  *time.Time   `json:"expiresAt,omitempty"`
	Reason     string       `json:"reason,omitempty"`
}

// CleanupState is the bounded lifecycle state of post-run cleanup.
type CleanupState string

const (
	CleanupUnknown       CleanupState = "unknown"
	CleanupNotApplicable CleanupState = "not_applicable"
	CleanupPending       CleanupState = "pending"
	CleanupRunning       CleanupState = "running"
	CleanupDone          CleanupState = "done"
	CleanupFailed        CleanupState = "failed"
	CleanupRetained      CleanupState = "retained"
	CleanupDelegated     CleanupState = "delegated"
)

// ArtifactResponse contains immutable artifact metadata and bytes are served
// by the artifact endpoint. It is kept separate so callers never receive a
// filesystem path.
type ArtifactResponse struct {
	Artifact
}
