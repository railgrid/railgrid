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

// Harness names. A harness is a coding CLI the edge agent supervises as a
// runner, reached through the LinuxServer's harness verb. Keep in step with
// runner/runnercli.Harnesses and agent/harnessplane.Names.
const (
	// HarnessClaude is headless Claude Code.
	HarnessClaude = "claude"
	// HarnessCodex is the Codex app-server.
	HarnessCodex = "codex"
	// HarnessAntigravity is the Antigravity CLI ACP server.
	HarnessAntigravity = "antigravity"
)

// HarnessNames are every harness an agent knows how to supervise.
var HarnessNames = []string{HarnessClaude, HarnessCodex, HarnessAntigravity} //nolint:gochecknoglobals

// HarnessMode decides which harnesses a machine offers.
type HarnessMode string

const (
	// HarnessModeAuto offers every harness whose executable is installed on
	// the machine. It is the DEFAULT, and it is what makes a connected
	// machine a harness host with no second step: the answer to "can this
	// edge run Claude Code" is "is Claude Code installed on it".
	HarnessModeAuto HarnessMode = "auto"
	// HarnessModeNone runs no harness. This is the opt-out, and the only one:
	// there is no agent-side flag that can override it.
	HarnessModeNone HarnessMode = "none"
	// HarnessModeExplicit offers exactly the harnesses in Enabled, whether or
	// not others are installed. A harness named here but not installed is
	// reported detected=false rather than silently dropped.
	HarnessModeExplicit HarnessMode = "explicit"
)

// EdgeHarnessSpec is the ONE place a machine's harness offering is decided.
//
// It lives on the edge object rather than on the agent's command line because
// it has to be changeable while the machine is running, from the console or
// kubectl, by whoever can update the edge. The agent watches its own edge and
// applies a change without a restart, caching the last value it saw on disk so
// a machine that starts while kcp is unreachable keeps running what it was
// last told rather than what its flags said.
//
// The agent's --harness flag only SEEDS that cache, for the window before it
// has ever seen the object. It never overrides it afterwards.
type EdgeHarnessSpec struct {
	// Mode decides which harnesses this machine offers. Defaults to auto.
	// +kubebuilder:validation:Enum=auto;none;explicit
	// +kubebuilder:default=auto
	// +optional
	Mode HarnessMode `json:"mode,omitempty"`

	// Enabled names the harnesses to offer. It is required with mode
	// "explicit" and rejected otherwise, so intent is never ambiguous: a list
	// that is silently ignored under "auto" would be the worst outcome.
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:items:Enum=claude;codex;antigravity
	// +optional
	Enabled []string `json:"enabled,omitempty"`

	// HostAuthHarnesses lists harnesses on this machine that are allowed to use
	// a host-cached login inside the runner's isolated home instead of a
	// per-launch caller credential. Empty (default) forbids host auth everywhere.
	// +kubebuilder:validation:MaxItems=4
	// +kubebuilder:validation:items:Enum=claude;codex;antigravity
	// +optional
	HostAuthHarnesses []string `json:"hostAuthHarnesses,omitempty"`

	// EnvironmentMode controls whether harness turns run in a sanitized,
	// isolated environment (default) or inherit the host user's real HOME,
	// git identity, gh auth, SSH agent, private module configs, kubectl/aws,
	// and toolchains ("personal workstation" mode).
	//
	// Harness config/auth directories (CLAUDE_CONFIG_DIR, CODEX_HOME,
	// Antigravity's --gemini-dir), LLM provider credentials, and Railgrid's
	// own internal secrets remain isolated in both modes.
	// +kubebuilder:validation:Enum=isolated;host
	// +kubebuilder:default=isolated
	// +optional
	EnvironmentMode HarnessEnvironmentMode `json:"environmentMode,omitempty"`

	// PermissionMode is the most a harness on this machine may do without
	// asking. Defaults to acceptEdits.
	//
	// It lives on the EDGE because the blast radius is the machine's: whoever
	// connected the machine owns what a turn can reach, and a caller asking
	// for more cannot grant themselves more. A caller may ask for less.
	// +kubebuilder:validation:Enum=acceptEdits;bypassPermissions
	// +kubebuilder:default=acceptEdits
	// +optional
	PermissionMode HarnessPermissionMode `json:"permissionMode,omitempty"`

	// AllowedTools are harness tool patterns pre-approved on this machine, e.g.
	// "Bash(git *)". They matter under acceptEdits, where a shell command is
	// otherwise denied outright, and they are how a machine owner opens a
	// specific door rather than all of them.
	// +kubebuilder:validation:MaxItems=64
	// +optional
	AllowedTools []string `json:"allowedTools,omitempty"`
}

// HarnessPermissionMode is how much a harness on this machine may do without
// asking. It is the MACHINE's ceiling, not a caller's request.
type HarnessPermissionMode string

const (
	// HarnessPermissionAcceptEdits auto-approves file edits inside the turn's
	// own working directory and denies anything else that would prompt. It is
	// the default, and it is why a harness on a machine nobody has configured
	// cannot reach the network or run arbitrary commands.
	HarnessPermissionAcceptEdits HarnessPermissionMode = "acceptEdits"
	// HarnessPermissionBypass approves every tool call. The runner account and
	// the working directory are then the only isolation left, so it belongs to
	// a machine whose owner has decided it is a sandbox — which is exactly why
	// it is set HERE, by whoever owns the edge, and not by a caller.
	HarnessPermissionBypass HarnessPermissionMode = "bypassPermissions"
)

// HarnessEnvironmentMode controls what host environment harness turns inherit.
type HarnessEnvironmentMode string

const (
	// HarnessEnvironmentIsolated builds a minimal, sanitized environment with an
	// isolated HOME, XDG dirs, and disabled git config (default).
	HarnessEnvironmentIsolated HarnessEnvironmentMode = "isolated"
	// HarnessEnvironmentHost preserves the host user's real HOME and ambient
	// environment (git identity, gh auth, SSH agent, private module configs,
	// kubectl/aws, toolchains) while keeping harness auth/config dirs, LLM
	// provider keys, and Railgrid internal secrets isolated.
	HarnessEnvironmentHost HarnessEnvironmentMode = "host"
)

// ResolveEnvironmentMode returns the effective environment mode.
// A nil spec, or one that names nothing, is isolated.
func (s *EdgeHarnessSpec) ResolveEnvironmentMode() HarnessEnvironmentMode {
	if s == nil || s.EnvironmentMode == "" {
		return HarnessEnvironmentIsolated
	}
	return s.EnvironmentMode
}

// ResolvePermissionMode is the mode a runner on this machine is started with.
// A nil spec, or one that names nothing, is acceptEdits.
func (s *EdgeHarnessSpec) ResolvePermissionMode() HarnessPermissionMode {
	if s == nil || s.PermissionMode == "" {
		return HarnessPermissionAcceptEdits
	}
	return s.PermissionMode
}

// ResolveHarnesses returns the harness names this spec asks for, given what is
// installed on the machine. It is the same decision the agent makes
// (harnessplane.Setting.Resolve), for anything that wants to predict it.
//
// A nil spec means the default, which is auto.
func (s *EdgeHarnessSpec) ResolveHarnesses(detected []string) []string {
	mode := HarnessModeAuto
	if s != nil && s.Mode != "" {
		mode = s.Mode
	}
	switch mode {
	case HarnessModeNone:
		return nil
	case HarnessModeExplicit:
		if s == nil {
			return nil
		}
		return append([]string(nil), s.Enabled...)
	default:
		return append([]string(nil), detected...)
	}
}

// Host-managed authentication states reported on HarnessStatus.HostAuth.
const (
	// HostAuthDisabled means host-managed authentication is not enabled on the edge.
	HostAuthDisabled = "disabled"
	// HostAuthLoginRequired means host-managed authentication is enabled, but no cached login is present.
	HostAuthLoginRequired = "login_required"
	// HostAuthReady means host-managed authentication is enabled and signed in.
	HostAuthReady = "ready"
)

// HarnessModel describes one model family supported by a harness on an edge.
type HarnessModel struct {
	// ID is the canonical base model id used in Model.spec.model (e.g.
	// "gemini-4-hydrogen", "gpt-5.4", "opus").
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ID string `json:"id"`
	// DisplayName is a human-readable label for the model.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	DisplayName string `json:"displayName,omitempty"`
	// ReasoningEfforts lists the thinking/effort levels this model accepts
	// (e.g. ["low", "medium", "high", "xhigh"]).
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=32
	// +optional
	ReasoningEfforts []string `json:"reasoningEfforts,omitempty"`
	// DefaultReasoningEffort is what the harness uses when no effort is sent.
	// +kubebuilder:validation:MaxLength=32
	// +optional
	DefaultReasoningEffort string `json:"defaultReasoningEffort,omitempty"`
}

// HarnessStatus is one coding harness as the agent on the machine sees it.
//
// Detected and Enabled are separate facts on purpose: Detected says the
// executable is installed; Enabled says spec.harness asks for it. A harness
// that is detected but not enabled is the opt-out working; one that is enabled
// but not detected is a machine that needs the binary installed, and saying so
// is more useful than dropping it from the list.
type HarnessStatus struct {
	// Name is the harness: "claude", "codex", or "antigravity".
	Name string `json:"name"`
	// Detected reports whether the executable was found on the machine.
	Detected bool `json:"detected"`
	// Enabled reports whether spec.harness asks for this harness.
	Enabled bool `json:"enabled"`
	// Ready reports whether the supervised runner answers runner/v1 with this
	// harness ready. False while it is starting, and false for a harness that
	// is not enabled.
	Ready bool `json:"ready"`
	// HostAuth reports whether host-managed auth is enabled and signed in on
	// this runner: "", "disabled", "login_required", or "ready".
	// +kubebuilder:validation:Enum="";disabled;login_required;ready
	// +optional
	HostAuth string `json:"hostAuth,omitempty"`
	// Version is the harness executable's version, when known.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Version string `json:"version,omitempty"`
	// Reasons say why Ready is false.
	// +kubebuilder:validation:MaxItems=16
	// +optional
	Reasons []string `json:"reasons,omitempty"`
	// Models lists the model families advertised by the harness runner.
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Models []HarnessModel `json:"models,omitempty"`
}

// LinuxServerConditionHarnessReady is True when at least one harness the
// machine is asked to offer has a runner that answers ready, and False with
// the reasons otherwise, among them that none is enabled. The edge's agent
// sets it together with status.harnesses.
const LinuxServerConditionHarnessReady = "HarnessReady"

// EdgeFolderMode controls how a coding harness operates on an enrolled local folder.
type EdgeFolderMode string

const (
	// EdgeFolderModeWorktree creates an isolated per-session git worktree from the
	// enrolled repository (default).
	EdgeFolderModeWorktree EdgeFolderMode = "worktree"
	// EdgeFolderModeDirect runs the harness directly inside the enrolled folder
	// path in place. Requires allowDirect=true on the folder spec.
	EdgeFolderModeDirect EdgeFolderMode = "direct"
)

// EdgeFolderSpec enrolls a local host folder or git repository on a server edge
// for ACP harness sessions. System and sensitive credential directories are rejected.
type EdgeFolderSpec struct {
	// ID is the stable identifier for this folder (used in folder sets and thread bindings).
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9._-]{0,62}$`
	ID string `json:"id"`

	// DisplayName is an optional human-friendly label shown in the console.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	DisplayName string `json:"displayName,omitempty"`

	// Path is the absolute directory path on the edge host.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Path string `json:"path"`

	// DefaultMode is the checkout mode when a thread does not specify one.
	// Defaults to worktree.
	// +kubebuilder:validation:Enum=worktree;direct
	// +kubebuilder:default=worktree
	// +optional
	DefaultMode EdgeFolderMode `json:"defaultMode,omitempty"`

	// AllowDirect permits threads to edit this folder in place without creating
	// a git worktree.
	// +optional
	AllowDirect bool `json:"allowDirect,omitempty"`

	// Description is an optional short summary shown in the folder picker and prompt.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Description string `json:"description,omitempty"`
}

// EdgeFolderSetSpec defines a named multi-folder preset (one primary cwd plus
// optional sibling folders) on a server edge.
type EdgeFolderSetSpec struct {
	// ID is the stable identifier for this folder set.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9._-]{0,62}$`
	ID string `json:"id"`

	// DisplayName is an optional human-friendly label shown in the console.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	DisplayName string `json:"displayName,omitempty"`

	// PrimaryFolderID names the folder used as the harness working directory.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	PrimaryFolderID string `json:"primaryFolderId"`

	// AdditionalFolderIDs lists optional sibling folders attached to the session.
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:items:MaxLength=63
	// +optional
	AdditionalFolderIDs []string `json:"additionalFolderIds,omitempty"`
}

// EdgeFolderStatus reports the edge agent's validation and git inspection
// result for one enrolled folder.
type EdgeFolderStatus struct {
	// ID matches EdgeFolderSpec.ID.
	ID string `json:"id"`

	// Path is the resolved canonical path when admitted, or the requested path otherwise.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Path string `json:"path,omitempty"`

	// Ready is true when the folder passed host ceiling validation and is
	// usable by the harness runners.
	Ready bool `json:"ready"`

	// IsGitRepo reports whether the folder is inside a git working tree.
	// +optional
	IsGitRepo bool `json:"isGitRepo,omitempty"`

	// DefaultBranch is the repository's default branch (e.g. "main") when known.
	// +kubebuilder:validation:MaxLength=255
	// +optional
	DefaultBranch string `json:"defaultBranch,omitempty"`

	// CurrentBranch is the checked-out branch name (or short SHA if detached) when known.
	// +kubebuilder:validation:MaxLength=255
	// +optional
	CurrentBranch string `json:"currentBranch,omitempty"`

	// AllowDirect mirrors whether direct in-place mode is allowed for this folder.
	// +optional
	AllowDirect bool `json:"allowDirect,omitempty"`

	// DefaultMode is the effective default mode ("worktree" or "direct").
	// +kubebuilder:validation:Enum="";worktree;direct
	// +optional
	DefaultMode EdgeFolderMode `json:"defaultMode,omitempty"`

	// Reason explains why Ready is false.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Reason string `json:"reason,omitempty"`
}
