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

// Package harness defines the public execution seam for runner adapters.
package harness

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Model describes one model family supported by a harness adapter.
type Model struct {
	ID                     string   `json:"id"`
	DisplayName            string   `json:"displayName,omitempty"`
	ReasoningEfforts       []string `json:"reasoningEfforts,omitempty"`
	DefaultReasoningEffort string   `json:"defaultReasoningEffort,omitempty"`
}

// CloneModels returns a deep copy of a harness model slice.
func CloneModels(models []Model) []Model {
	if len(models) == 0 {
		return nil
	}
	out := make([]Model, len(models))
	for i, m := range models {
		out[i] = m
		out[i].ReasoningEfforts = append([]string(nil), m.ReasoningEfforts...)
	}
	return out
}

// Info describes an adapter's executable and readiness state.
type Info struct {
	Name              string             `json:"name"`
	SandboxMode       string             `json:"sandboxMode,omitempty"`
	Version           string             `json:"version"`
	Ready             bool               `json:"ready"`
	HostAuth          string             `json:"hostAuth,omitempty"`
	Reasons           []string           `json:"reasons,omitempty"`
	Models            []Model            `json:"models,omitempty"`
	ConfigOptions     []ConfigOption     `json:"configOptions,omitempty"`
	AvailableCommands []AvailableCommand `json:"availableCommands,omitempty"`
}

// CredentialKind names which host-managed harness identity a launch requests.
// BYO per-turn credential injection has been removed; every harness launch uses
// the edge host's native authenticated session.
type CredentialKind string

const (
	// CredentialClaudeHost is an explicit sentinel requesting the edge's
	// opted-in host-managed Claude Code login, carrying an empty Value.
	CredentialClaudeHost CredentialKind = "claude-host"
	// CredentialCodexHost is an explicit sentinel requesting the edge's
	// opted-in host-managed Codex login, carrying an empty Value.
	CredentialCodexHost CredentialKind = "codex-host"
	// CredentialAntigravityHost is an explicit sentinel requesting the edge's
	// opted-in host-managed Antigravity login, carrying an empty Value.
	CredentialAntigravityHost CredentialKind = "antigravity-host"
)

// IsHostAuth reports whether k requests an edge-managed host login rather than
// carrying a per-launch secret value.
func (k CredentialKind) IsHostAuth() bool {
	return k == CredentialClaudeHost || k == CredentialCodexHost || k == CredentialAntigravityHost
}

// Credential is the caller's harness identity for ONE launch.
//
// It is dispatch data, not enrollment: the coordinator sends it with every
// start and resume, the runner keeps it in memory for the life of the attempt
// and never writes it to durable state, and an adapter puts it in front of its
// child for exactly one turn. That is what makes a runner a shared machine
// rather than a shared billable identity — nothing on the host authenticates
// to a model provider on its own.
//
// It carries no json tags because it must never be serialized: every wire
// shape that could hold one (the runner's StartRequest, its durable journal)
// strips it before anything is written down.
type Credential struct {
	Kind  CredentialKind
	Value string
	// Environment is what else the identity brings to the launch: further
	// credentials the caller wants the turn to run with, exported into the
	// child's environment under the names given (a GitHub token as GH_TOKEN,
	// say). They travel, live and die exactly as Value does — per launch, in
	// memory, never on disk — and the runner has already refused every name
	// outside its allow-list, so an adapter sees only credential names.
	Environment []EnvironmentVariable
	// MCPServers are remote MCP servers the launch attaches, each with a
	// bearer that lives exactly as Value does. The runner has validated the
	// names and URLs; an adapter wires them into the harness's MCP
	// configuration and redacts every Token from what it emits.
	MCPServers []MCPServer
}

// MCPServer is one remote streamable-HTTP MCP server for a launch.
type MCPServer struct {
	Name  string
	URL   string
	Token string
	// AllowedTools are the only tools of the server a harness may call
	// without asking. Empty is a server that gates its own calls: every tool
	// of it is pre-approved. An adapter that cannot ask per tool does not
	// attach a server that names some (SelfGated).
	AllowedTools []string
}

// SelfGated is the servers of a launch that gate their own calls, the ones
// an adapter with no per-tool permission prompt for MCP tools may attach: a
// server that pre-approves only some of its tools is left out, because there
// every other tool would run unasked.
func SelfGated(servers []MCPServer) []MCPServer {
	out := make([]MCPServer, 0, len(servers))
	for _, server := range servers {
		if len(server.AllowedTools) == 0 {
			out = append(out, server)
		}
	}
	return out
}

// InputFile is a verified runner-staged file made available to one harness
// launch. Path is inside that attempt's managed workdir and is never part of
// the runner wire manifest.
type InputFile struct {
	ID           string
	Name         string
	GroupID      string
	RelativePath string
	MediaType    string
	Digest       string
	Size         int64
	Path         string
}

// EnvironmentVariable is one name=value an identity brings to a launch.
type EnvironmentVariable struct {
	Name  string
	Value string
}

// Empty reports whether c carries nothing to inject.
func (c Credential) Empty() bool {
	return c.Kind == "" || (!c.Kind.IsHostAuth() && c.Value == "")
}

// Launch identifies one worker attempt and the thread turn it should execute.
//
// SessionID, when set, is the harness session this turn continues. It may be a
// session an earlier ATTEMPT created — that is how a conversation spans turns —
// so an adapter must resume it rather than assume it owns it.
type Launch struct {
	TaskID          string   `json:"taskID,omitempty"`
	AttemptID       string   `json:"attemptID"`
	Workdir         string   `json:"workdir"`
	AdditionalDirs  []string `json:"additionalDirs,omitempty"`
	SessionID       string   `json:"sessionID,omitempty"`
	SystemPrompt    string   `json:"systemPrompt,omitempty"`
	Instructions    string   `json:"instructions"`
	Model           string   `json:"model,omitempty"`
	ReasoningEffort string   `json:"reasoningEffort,omitempty"`
	// Credential is the identity this turn runs as. It is never serialized.
	Credential Credential `json:"-"`
	// InputFiles are the selected files staged for this attempt. The adapter
	// uses their paths in the user prompt so both supported harnesses can read
	// images and documents through their normal file tools.
	InputFiles []InputFile `json:"inputFiles,omitempty"`
	// InputDir is the runner-managed directory holding materialized InputFiles
	// when they are staged outside Workdir (e.g. for local folder workspaces).
	InputDir string `json:"inputDir,omitempty"`
	// RegisterProcessScope durably records an adapter-owned process scope
	// before the adapter starts the scoped process. It is never serialized.
	RegisterProcessScope func(string) error `json:"-"`
	// Permissions, when set, is how this launch reaches a human for a tool call
	// the permission mode does not pre-approve. nil means there is nobody to
	// ask, and an adapter must then keep its harness from prompting at all —
	// which is what every caller that predates this field gets, unchanged.
	Permissions PermissionAsker `json:"-"`
	// Elicitations, when set, parks ACP elicitation/create and
	// session/request_input calls in-band until a human answers (or the park
	// TTL expires, falling back to durable resume). nil keeps unattended runs
	// cancelling the RPC and parking durably.
	Elicitations ElicitationAsker `json:"-"`
	// OnMCPProxyKey reports the session-keyed MCP proxy key assigned to this
	// launch so the runner can rotate upstream bearer tokens in-place on the
	// single shared loopback proxy.
	OnMCPProxyKey func(proxyKey string) `json:"-"`
	// PermissionMode optionally lowers this launch below the adapter's
	// configured edge ceiling (plan, default, acceptEdits, or bypassPermissions).
	// Empty keeps the edge ceiling; values above the ceiling are capped to it.
	PermissionMode string `json:"permissionMode,omitempty"`
	// DesiredConfigOptions carries generic ACP config option overrides (such as
	// mode or collaboration_mode) validated against the edge permission ceiling.
	DesiredConfigOptions map[string]string `json:"desiredConfigOptions,omitempty"`
	// Steer receives mid-turn steering messages while Run is active. It is nil
	// for repository attempts or adapters that do not implement SteerCapable.
	Steer <-chan SteerRequest `json:"-"`
	// Ephemeral marks one-shot attempts (such as repository runs whose checkout
	// is removed on completion) that should tear down their harness process
	// instead of keeping it warm in a session pool.
	Ephemeral bool `json:"-"`
}

// AppendInputFiles adds stable paths for the current turn's selected files to
// the prompt. Names and paths are quoted so filenames cannot create extra
// prompt lines; file contents remain in the staged files, not in this text.
func AppendInputFiles(instructions string, files []InputFile) string {
	if len(files) == 0 {
		return instructions
	}
	var prompt strings.Builder
	prompt.WriteString(instructions)
	prompt.WriteString("\n\nFiles attached to this turn are available at these paths:\n")
	for _, file := range files {
		prompt.WriteString("- ")
		if file.RelativePath != "" {
			prompt.WriteString("resource group ")
			prompt.WriteString(strconv.Quote(file.GroupID))
			prompt.WriteString(" source ")
			prompt.WriteString(strconv.Quote(file.RelativePath))
			prompt.WriteString(" -> ")
		} else {
			prompt.WriteString(strconv.Quote(file.Name))
			prompt.WriteString(" at ")
		}
		prompt.WriteString(strconv.Quote(file.Path))
		prompt.WriteString(" (")
		prompt.WriteString(strconv.Quote(file.MediaType))
		prompt.WriteString(")\n")
	}
	return prompt.String()
}

// Event is a bounded adapter event forwarded to the runner state engine.
type Event struct {
	Type          string          `json:"type"`
	SessionID     string          `json:"sessionID,omitempty"`
	TurnID        string          `json:"turnID,omitempty"`
	Message       string          `json:"message,omitempty"`
	Data          json.RawMessage `json:"data,omitempty"`
	Clarification *Clarification  `json:"clarification,omitempty"`
}

// Clarification is a bounded product question that can be answered by a
// caller before resuming the existing harness session.
type Clarification struct {
	ID        string     `json:"id"`
	Text      string     `json:"text"`
	Questions []Question `json:"questions,omitempty"`
}

// Question is one prompt in a clarification group.
type Question struct {
	ID      string           `json:"id"`
	Prompt  string           `json:"prompt"`
	Options []QuestionOption `json:"options,omitempty"`
}

type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// ErrProcessCleanupUnconfirmed means a launched adapter could not prove its
// isolated process scope stopped. The runner retains the worktree and exposes
// failed cleanup rather than handing it to another attempt.
var ErrProcessCleanupUnconfirmed = errors.New("harness process cleanup could not be confirmed")

// ProcessCleanupError carries the adapter-owned reference needed to retry a
// process-scope cleanup after a runner restart. References are private durable
// state; they are never returned through the runner API.
type ProcessCleanupError struct {
	Reference string
}

func (e *ProcessCleanupError) Error() string        { return ErrProcessCleanupUnconfirmed.Error() }
func (e *ProcessCleanupError) Is(target error) bool { return target == ErrProcessCleanupUnconfirmed }

// ProcessCleanupRecovery is implemented by adapters that can safely retry a
// previously unconfirmed isolated-process cleanup using its saved reference.
type ProcessCleanupRecovery interface {
	RecoverProcessCleanup(context.Context, string) (bool, error)
}

// MediaFreshRoot names an adapter-managed parent directory (for example an
// agent CLI's brain directory) whose files created or modified at or after
// NotBefore may be exported when explicitly referenced by the reply.
type MediaFreshRoot struct {
	Dir       string
	NotBefore time.Time
}

// OutputImage is a validated raster image delivered natively in an ACP content
// block (agent_message_chunk or tool_call_update).
type OutputImage struct {
	Filename  string
	MediaType string
	Digest    string
	Data      []byte
}

// Result is the terminal state of one adapter launch.
type Result struct {
	Phase           string           `json:"phase"`
	SessionID       string           `json:"sessionID,omitempty"`
	Blocker         string           `json:"blocker,omitempty"`
	Clarification   *Clarification   `json:"clarification,omitempty"`
	Final           string           `json:"final,omitempty"`
	OutputImages    []OutputImage    `json:"-"`
	MediaRoots      []string         `json:"-"`
	MediaFreshRoots []MediaFreshRoot `json:"-"`
}

// Emit receives adapter events. Implementations must treat an error as a
// terminal failure and stop producing events for the launch.
type Emit func(Event) error

// Adapter probes its executable and runs one isolated agent turn.
type Adapter interface {
	Probe(context.Context) (Info, error)
	Run(context.Context, Launch, Emit) (Result, error)
}

// HostAuthProber is optionally implemented by adapters that support
// opt-in host-managed authentication and can refresh host auth status
// without restarting the runner.
type HostAuthProber interface {
	ProbeHostAuth(context.Context) string
}

// ErrSteerWaitingForInput reports that a mid-turn steer cannot be delivered
// right now because the harness is blocked waiting on a permission or question.
var ErrSteerWaitingForInput = errors.New("harness is waiting for permission or input")

// SteerCapable is implemented by adapters that accept mid-turn steering
// messages while Run is active.
type SteerCapable interface {
	SupportsSteer() bool
}

// SteerRequest delivers one mid-turn steering message to a running adapter.
// Reply receives exactly one error (nil on acceptance) once handled or rejected.
type SteerRequest struct {
	Instructions string
	Reply        chan<- error
}

// ModelCatalogProber is optionally implemented by adapters that can refresh
// their discovered model catalog without restarting the runner (e.g. after
// host-managed sign-in completes).
type ModelCatalogProber interface {
	ProbeModels(context.Context) ([]Model, error)
}

// WorkdirEvictor is optionally implemented by adapters that pool persistent
// processes bound to a working directory and can evict them before worktree removal.
type WorkdirEvictor interface {
	EvictWorkdir(workdir string) error
}

// Sentinel errors returned by SessionController methods.
var (
	ErrSessionNotFound = errors.New("pooled session not found")
	ErrSessionBusy     = errors.New("pooled session is busy with an active turn")
)

// OpenSessionRequest configures opening or attaching a logical ACP session
// without executing a prompt turn.
type OpenSessionRequest struct {
	SessionKey           string
	SessionID            string
	Workdir              string
	AdditionalDirs       []string
	SystemPrompt         string
	PermissionMode       string
	DesiredConfigOptions map[string]string
	Credential           Credential
}

// SessionInfo describes the live or cached state of one logical ACP session.
type SessionInfo struct {
	SessionID         string             `json:"sessionId"`
	ConfigOptions     []ConfigOption     `json:"configOptions,omitempty"`
	AvailableCommands []AvailableCommand `json:"availableCommands,omitempty"`
	CurrentMode       string             `json:"currentMode,omitempty"`
	Warm              bool               `json:"warm"`
}

// SessionController is optionally implemented by adapters that pool persistent
// ACP sessions and support opening/attaching sessions, live config updates, and
// explicit eviction.
type SessionController interface {
	OpenSession(ctx context.Context, req OpenSessionRequest) (SessionInfo, error)
	SetSessionConfig(ctx context.Context, sessionID, configID, value string) ([]ConfigOption, error)
	CloseSession(sessionID string) error
}

// SessionMetaProber is optionally implemented by adapters that can preview
// pre-turn ACP configOptions and availableCommands for an enrolled working
// directory (or empty cwd for global defaults) without starting a turn.
type SessionMetaProber interface {
	ProbeSessionMeta(ctx context.Context, cwd string) (SessionMeta, error)
}

// AllowedWorkdirsUpdater is an optional interface implemented by adapters that
// support hot-reloading host-validated enrolled folder workdirs without a
// runner process restart.
type AllowedWorkdirsUpdater interface {
	SetAllowedWorkdirs(dirs []string)
}
