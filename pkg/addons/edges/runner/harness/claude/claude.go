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

// Package claude adapts headless Claude Code to the runner harness.
//
// One Run is one `claude --print` invocation: one turn, one process, one
// session. The process speaks `--output-format stream-json`, which this
// adapter parses line by line into bounded harness.Events and one terminal
// harness.Result. There is no long-lived server as there is for Codex.
//
// # Credentials
//
// Headless Claude Code authenticates through ONE environment variable, and
// this adapter is the only thing that ever sets it. The value is read from a
// runner-owned 0600 file named by Config.CredentialFile — never from the
// runner's own environment, which is why blockedEnvKey strips every inherited
// ANTHROPIC_*/CLAUDE_* variable before the child is started. Two kinds are
// supported:
//
//	oauth-token -> CLAUDE_CODE_OAUTH_TOKEN (produced by `claude setup-token`)
//	api-key     -> ANTHROPIC_API_KEY
//
// The value never appears in an event, a blocker, a log line, an error or the
// capabilities response: every string that leaves this package goes through
// redact() first.
//
// # Isolation: what is enforced by a flag, and what is not
//
// Enforced by flags (verified against `claude --help`, 2.1.273):
//
//	--print                       non-interactive; the workspace trust dialog is skipped
//	--output-format stream-json   machine-readable events instead of prose
//	--verbose                     required for stream-json to emit per-turn records
//	--permission-mode <mode>      Config.PermissionMode: acceptEdits (default) lets the
//	                              model edit files inside the worktree without asking;
//	                              bypassPermissions additionally allows every tool,
//	                              including arbitrary shell, and is for sandboxed hosts
//	--permission-prompts none     nobody to ask: anything that would still prompt is
//	                              DENIED. Used when Launch.Permissions is nil.
//	--permission-prompts host     somebody CAN be asked, and the request goes to the
//	                              --permission-prompt-tool below. The permission mode
//	                              still decides everything else; this widens nothing,
//	                              it only replaces a silent denial with a question.
//	--permission-prompt-tool      the one-tool MCP server this adapter hosts on
//	                              loopback for the child; see permission.go
//	--allowedTools <list>         Config.AllowedTools: tool patterns granted up front
//	                              (e.g. "Bash(git *)") so acceptEdits can run tests
//	--safe-mode                   disables CLAUDE.md, skills, plugins, hooks, MCP servers,
//	                              custom commands/agents, output styles, workflows — i.e.
//	                              every project-controlled code and config path. Auth,
//	                              model selection, built-in tools and permissions still work.
//	                              It is passed ONLY when the launch has no MCP server at
//	                              all: measured against 2.1.281, --safe-mode disables
//	                              --mcp-config servers too, so it cannot coexist with a
//	                              permission prompt tool or a remote server. See the
//	                              trade documented on args().
//	--mcp-config <file>           the launch's one MCP document: the permission prompt
//	                              server and any remote server the identity brought
//	                              (Credential.MCPServers), each with its secret in a
//	                              0600 file, never on argv; see mcp.go
//	--strict-mcp-config           no MCP server but the ones in that document, and with
//	                              no --mcp-config at all, none whatsoever
//	--disable-slash-commands      no skills
//	--no-chrome                   no browser integration
//	--setting-sources ""          no user, project or local settings files
//	--session-id / --resume       the session identity is ours, never discovered
//
// Enforced by environment (variable names verified present in the 2.1.273
// binary): CLAUDE_CONFIG_DIR pins the config directory to the runner-owned
// home; DISABLE_AUTOUPDATER, DISABLE_TELEMETRY, DISABLE_ERROR_REPORTING,
// DISABLE_BUG_COMMAND, DISABLE_COST_WARNINGS and
// CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC turn off self-update and
// non-essential network traffic. The IDE integration is opt-in (--ide), so not
// passing it is the disabled state.
//
// NOT available, and therefore NOT enforced:
//
//   - No max-turns flag exists in this release, so a turn is bounded by the
//     runner's own execution limits and by context cancellation, not by the
//     harness.
//   - No network sandbox. Unlike the Codex adapter's workspace-write sandbox,
//     Claude Code has no flag that disables network access for the turn. Tools
//     that reach the network are reachable unless removed with --restricted,
//     which also removes Bash and would make a coding runner useless.
//   - No filesystem sandbox beyond the working directory: file tools are
//     confined to the cwd and --add-dir entries (we pass none), but Bash can
//     still reach anything the runner account can.
//
// The privilege boundary for an add-on-managed runner is therefore the
// dedicated non-root account the agent supervises it under, not this adapter.
// See docs/edge-harness.md.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/proc"
)

const (
	// HarnessName is what the runner advertises in its capabilities response.
	HarnessName = "claude-code"

	defaultBinary = "claude"
	// There is deliberately no default version pin: unlike Codex, Claude Code
	// self-updates on a fast cadence and an operator who has not chosen a pin
	// is better served by "whatever is installed" than by a stale constant.
	maxEventData         = 64 << 10
	maxWireLine          = 2 << 20
	maxStreamBytes       = 64 << 20
	maxCredentialBytes   = 64 << 10
	maxSystemPromptBytes = 64 << 10
	maxMessageText       = 8 << 10
	processStopGrace     = 750 * time.Millisecond
	processStopTimeout   = 2 * time.Second
)

// A Claude Code home may hold session state and the config the adapter itself
// pins, but never anything that would execute project-controlled code. These
// entries are refused outright rather than ignored: their presence means the
// home is not dedicated to the runner.
var unsafeHomeEntries = map[string]struct{}{ //nolint:gochecknoglobals // immutable worker-home policy
	".claude":          {},
	".mcp.json":        {},
	"agents":           {},
	"claude.md":        {},
	"commands":         {},
	"hooks":            {},
	"mcp.json":         {},
	"mcp_servers.json": {},
	"output-styles":    {},
	"plugins":          {},
	"settings.json":    {},
	"skills":           {},
}

var versionPattern = regexp.MustCompile(`([0-9]+\.[0-9]+\.[0-9]+)`) //nolint:gochecknoglobals

// Config selects the Claude Code executable and its isolated home. The
// credential is NOT configuration: it arrives with each launch.
type Config struct {
	Environment harness.EnvironmentConfig
	Binary      string
	// Home is a runner-owned CLAUDE_CONFIG_DIR. It must be dedicated to the
	// worker and is created 0700.
	Home string
	// WorktreeRoot is the managed checkout root; Launch.Workdir must be a task
	// directory beneath it. Shares the Codex adapter's rule.
	WorktreeRoot string
	// Model is passed as --model when set; empty leaves the account default.
	Model string
	// ExpectedVersion, when set, produces a readiness Reason on mismatch.
	ExpectedVersion string
	// PermissionMode is what the model may do without asking. Empty means
	// PermissionAcceptEdits. A coding runner cannot work under "dontAsk": with
	// prompts denied, every file edit is refused and each turn ends with no
	// changes.
	PermissionMode PermissionMode
	// AllowedTools are Claude Code tool patterns granted for the session, e.g.
	// "Bash(git *)" or "Bash(npm test)". They matter under PermissionAcceptEdits,
	// where shell commands are otherwise denied.
	AllowedTools []string
}

// PermissionMode names a Claude Code --permission-mode value the runner supports.
type PermissionMode string

const (
	// PermissionDefault prompts on edits and commands/tools.
	PermissionDefault PermissionMode = harness.PermissionModeDefault
	// PermissionAcceptEdits auto-approves file edits within the working
	// directory; anything else that would prompt is denied.
	PermissionAcceptEdits PermissionMode = harness.PermissionModeAcceptEdits
	// PermissionBypass approves every tool call. The dedicated runner account
	// and the worktree are then the only isolation; Claude Code documents it
	// as suitable only for sandboxes.
	PermissionBypass PermissionMode = harness.PermissionModeBypass
)

// permissionMode resolves the configured mode, validating it.
func (a *Adapter) permissionMode() (PermissionMode, error) {
	mode, err := harness.ResolvePermissionMode("Claude Code", string(a.cfg.PermissionMode), "")
	return PermissionMode(mode), err
}

// effectivePermissionMode resolves the mode for launch, capped at the edge's
// configured ceiling. An empty launch.PermissionMode keeps the ceiling.
func (a *Adapter) effectivePermissionMode(launch harness.Launch) (PermissionMode, error) {
	mode, err := harness.ResolvePermissionMode("Claude Code", string(a.cfg.PermissionMode), launch.PermissionMode)
	return PermissionMode(mode), err
}

// Adapter is the Claude Code implementation of harness.Adapter.
type Adapter struct {
	cfg Config
}

var _ harness.Adapter = (*Adapter)(nil)

// New constructs a Claude Code harness adapter. The returned adapter starts no
// process and reads no credential until Probe or Run is called.
func New(cfg Config) harness.Adapter {
	if strings.TrimSpace(cfg.Binary) == "" {
		cfg.Binary = defaultBinary
	}
	// A managed runner's PATH is the service account's, not a login shell's;
	// resolve the usual install locations so a normal install just works.
	cfg.Binary = harness.ResolveBinary(cfg.Binary)
	return &Adapter{cfg: cfg}
}

// Probe checks the executable and its version without making a model call.
//
// It deliberately does NOT check authentication: the credential arrives with
// each launch, so there is nothing to check here, and a runner that reported
// itself unready until one showed up would never accept the attempt that
// carries it. An unusable credential is a per-attempt needs_input outcome.
func (a *Adapter) Probe(ctx context.Context) (harness.Info, error) {
	info := harness.Info{Name: HarnessName}
	if err := a.ensureHome(); err != nil {
		return info, err
	}
	version, err := a.probeVersion(ctx)
	if err != nil {
		return info, err
	}
	info.Version = version
	if a.cfg.ExpectedVersion != "" && version != a.cfg.ExpectedVersion {
		info.Reasons = append(info.Reasons, fmt.Sprintf("expected Claude Code %s, found %s", a.cfg.ExpectedVersion, version))
	}
	if _, err := a.permissionMode(); err != nil {
		info.Reasons = append(info.Reasons, err.Error())
	}
	info.Models = []harness.Model{
		{ID: "opus", DisplayName: "Claude Opus"},
		{ID: "sonnet", DisplayName: "Claude Sonnet"},
		{ID: "haiku", DisplayName: "Claude Haiku"},
	}
	info.Ready = len(info.Reasons) == 0
	return info, nil
}

func (a *Adapter) probeVersion(ctx context.Context) (string, error) {
	// No credential: --version makes no model call, and the probe must work on
	// a runner that has not been given one yet.
	var credential credential
	cmd := exec.CommandContext(ctx, a.cfg.Binary, "--version")
	cmd.Env = a.childEnv(credential)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("running Claude Code version probe: %w: %s", credential.redactError(err), redact(trimOutput(output), credential))
	}
	match := versionPattern.FindSubmatch(output)
	if len(match) != 2 {
		return "", fmt.Errorf("parsing Claude Code version from %q", redact(trimOutput(output), credential))
	}
	return string(match[1]), nil
}

// Run executes exactly one headless turn. A Launch that carries a SessionID
// resumes that session; one that does not starts a new one. The session id is
// returned in every outcome — including failures — so a caller can always
// resume rather than silently starting a second conversation.
func (a *Adapter) Run(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
	if err := harness.ValidateReasoningEffort(HarnessName, launch.ReasoningEffort); err != nil {
		return harness.Result{}, err
	}
	var result harness.Result
	if err := a.ensureHome(); err != nil {
		return result, err
	}
	if err := validateLaunch(launch); err != nil {
		return result, err
	}
	launch.Instructions = harness.AppendInputFiles(launch.Instructions, launch.InputFiles)
	if err := a.validateWorkdir(launch.Workdir); err != nil {
		return result, err
	}
	mode, err := a.effectivePermissionMode(launch)
	if err != nil {
		return result, err
	}
	credential, err := credentialFor(launch)
	if err != nil {
		if emit != nil {
			_ = emit(harness.Event{Type: "auth_failure", Message: "Claude Code authentication is not usable"})
		}
		return harness.Result{
			Phase:     "needs_input",
			SessionID: launch.SessionID,
			Blocker:   "Claude Code authentication is not usable: " + err.Error(),
		}, nil
	}

	// The permission server exists only when there is somebody to ask AND the
	// effective mode still has something to ask about. Under bypassPermissions
	// nothing ever prompts, so hosting one would be a port and a secret for a
	// question that is never asked.
	var permissions *permissionServer
	if launch.Permissions != nil && mode != PermissionBypass {
		permissions, err = startPermissionServer(launch.Permissions, launch.AttemptID)
		if err != nil {
			return result, err
		}
		defer func() { _ = permissions.Close() }()
	}
	mcpConfig, err := writeMCPConfig(a.cfg.Home, permissions, attachable(launch.Credential.MCPServers))
	if err != nil {
		return result, credential.redactError(err)
	}
	if mcpConfig != "" {
		// The document holds the permission secret and every remote bearer;
		// it lives exactly as long as the launch it was written for.
		defer func() { _ = os.Remove(mcpConfig) }()
	}

	cmd := exec.Command(a.cfg.Binary, a.args(launch, permissions, mcpConfig)...) //nolint:gosec // the binary is operator-configured enrollment, never request data
	cmd.Env = a.childEnv(credential)
	cmd.Dir = launch.Workdir
	proc.Configure(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return result, fmt.Errorf("opening Claude Code stdout: %w", err)
	}
	stderr := &limitedBuffer{limit: 32 << 10}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return result, fmt.Errorf("opening Claude Code stdin: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return result, fmt.Errorf("starting Claude Code: %w", err)
	}

	// The instructions go over stdin as the prompt, never as an argv element
	// and never through a shell: a prompt is caller-influenced text and must
	// not be able to become part of a command line.
	writeErr := writePrompt(stdin, promptPreamble+launch.Instructions)

	state := &runState{emit: emit, sessionID: launch.SessionID, credential: credential}
	parseErr := a.consume(ctx, stdout, state, cmd)

	// Wait only after the stream has been drained: cmd.Wait closes the stdout
	// pipe as soon as the process exits, and a reader still draining buffered
	// records would then fail with "file already closed".
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	stopErr := stopProcess(cmd, waited)
	if ctx.Err() != nil {
		return harness.Result{Phase: "cancelled", SessionID: state.sessionID}, nil
	}
	if writeErr != nil && state.result == nil {
		return failed(state, fmt.Errorf("writing the Claude Code prompt: %w", writeErr)), nil
	}
	if parseErr != nil {
		return failed(state, parseErr), nil
	}
	if state.result == nil {
		detail := redact(strings.TrimSpace(stderr.String()), credential)
		if detail == "" {
			detail = "no result record was produced"
		}
		return failed(state, errors.New("the Claude Code process exited without a result: "+detail)), errors.Join(stopErr)
	}
	return state.terminalResult(), nil
}

// args builds the headless command line. See the package comment for what each
// flag is protecting against; the ordering is stable so contract tests can pin
// it. mcpConfig is the document writeMCPConfig wrote, or "" when the launch has
// no MCP server at all.
func (a *Adapter) args(launch harness.Launch, permissions *permissionServer, mcpConfig string) []string {
	mode, _ := a.effectivePermissionMode(launch)
	args := []string{
		"--print",
		"--output-format", "stream-json",
		"--verbose",
		"--permission-mode", string(mode),
	}
	if permissions == nil {
		// Nothing may prompt: the mode decides what is pre-approved, and "none"
		// means a request that would still have prompted is denied outright
		// rather than parked.
		args = append(args, "--permission-prompts", "none")
	} else {
		// Somebody can be asked, so ask: "host" routes anything the mode does
		// not pre-approve to the permission prompt tool instead of denying it.
		// The mode still decides everything else — this widens nothing.
		args = append(args,
			"--permission-prompts", "host",
			"--permission-prompt-tool", permissionToolRef,
		)
	}
	if mcpConfig == "" {
		// Every project-controlled execution path off.
		args = append(args, "--safe-mode", "--strict-mcp-config")
	} else {
		// --safe-mode is NOT passed here, and it is not an oversight.
		// Measured against 2.1.281: --safe-mode disables MCP servers including
		// ones given with --mcp-config, so neither the permission prompt tool
		// nor a remote server the identity brought would be found, and a launch
		// that needs either would fail outright or run without it. That holds
		// whichever of the two put a server in the document. The flags that
		// remain were measured to still cover the execution paths that matter:
		// with --setting-sources "" a project .claude/settings.json hook does
		// not run, and with --strict-mcp-config a project .mcp.json server is
		// not started. What --safe-mode ALSO removed and these do not is
		// project-supplied PROMPT text — ./CLAUDE.md and .claude/agents — which
		// the model now reads. That is text, not code: it can steer the model,
		// but with a permission server every action it steers the model into
		// that the mode does not pre-approve stops at a human, and without one
		// it is denied as before. The remote servers' tools are the exception,
		// pre-approved below, which is why they are only ever servers the
		// identity brought and never ones a project names.
		//
		// --strict-mcp-config still applies and now carries more weight: it is
		// what keeps the document's servers the ONLY ones the child can reach,
		// rather than some of however many a project asked for.
		args = append(args, "--mcp-config", mcpConfig, "--strict-mcp-config")
	}
	args = append(args,
		"--disable-slash-commands",
		"--no-chrome",
		// An empty source list means "load no user, project or local settings
		// file". The flag and its three accepted values are documented; that an
		// EMPTY value is accepted has not been verified against a real binary,
		// because doing so needs a live invocation. If a Claude Code release
		// ever rejects it, every turn fails immediately and visibly rather than
		// silently loading settings — which is the safe direction for a flag
		// whose job is to remove a project-controlled input.
		"--setting-sources", "",
	)
	if launch.SessionID != "" {
		args = append(args, "--resume", launch.SessionID)
	} else if launch.AttemptID != "" && isUUID(launch.AttemptID) {
		// A caller whose attempt id is already a UUID gets a session id it
		// chose; otherwise Claude Code mints one and we learn it from the
		// stream's init record.
		args = append(args, "--session-id", launch.AttemptID)
	}
	if model := a.model(launch); model != "" {
		args = append(args, "--model", model)
	}
	if sys := strings.TrimSpace(launch.SystemPrompt); sys != "" {
		args = append(args, "--append-system-prompt", sys)
	}
	// One flag per pattern: a pattern may contain spaces ("Bash(git *)"), and
	// each argv element is passed through unchanged. Under default mode, the
	// caller asked to prompt for every tool call, so edge-level pre-approvals
	// are omitted.
	if mode != PermissionDefault {
		for _, tool := range a.cfg.AllowedTools {
			if tool = strings.TrimSpace(tool); tool != "" {
				args = append(args, "--allowedTools", tool)
			}
		}
	}
	// Only when the document exists: a pattern for a server the child was
	// never given is harmless, but it would be a line in the contract that
	// describes nothing.
	if mcpConfig != "" {
		for _, server := range launch.Credential.MCPServers {
			if server.Name == droppedMCPServerName {
				continue
			}
			for _, pattern := range remoteToolPatterns(server) {
				args = append(args, "--allowedTools", pattern)
			}
		}
	}
	return args
}

func (a *Adapter) model(launch harness.Launch) string {
	if model := strings.TrimSpace(launch.Model); model != "" {
		return model
	}
	return strings.TrimSpace(a.cfg.Model)
}

// consume reads the stream-json output until the process ends, the stream is
// exhausted, or the context is cancelled. Cancellation kills the whole process
// group: Claude Code starts compilers, test runners and git.
func (a *Adapter) consume(ctx context.Context, stdout io.Reader, state *runState, cmd *exec.Cmd) error {
	done := make(chan error, 1)
	go func() { done <- state.consume(stdout) }()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// Killing the group ends the stream; the reader then reaches EOF and
		// the caller's Wait reaps the process.
		_ = proc.KillGroup(cmd)
		select {
		case <-done:
		case <-time.After(processStopTimeout):
		}
		return nil
	}
}

func stopProcess(cmd *exec.Cmd, waited <-chan error) error {
	select {
	case err := <-waited:
		return err
	case <-time.After(processStopGrace):
	}
	killErr := proc.KillGroup(cmd)
	select {
	case <-waited:
		return killErr
	case <-time.After(processStopTimeout):
		return errors.Join(killErr, errors.New("timed out stopping the Claude Code process"))
	}
}

func writePrompt(stdin io.WriteCloser, prompt string) error {
	_, writeErr := io.WriteString(stdin, prompt)
	closeErr := stdin.Close()
	return errors.Join(writeErr, closeErr)
}

// ensureHome creates and validates the runner-owned CLAUDE_CONFIG_DIR. The
// rules mirror the Codex adapter's worker home: absolute, not a symlink, 0700,
// and free of anything that would load project-controlled code.
func (a *Adapter) ensureHome() error {
	if err := a.cfg.Environment.ValidateForWorktreeRoot(a.cfg.WorktreeRoot); err != nil {
		return err
	}
	home := strings.TrimSpace(a.cfg.Home)
	if home == "" {
		return errors.New("claude runner home is required and must be dedicated to the worker")
	}
	if !filepath.IsAbs(home) {
		return fmt.Errorf("claude runner home must be absolute: %q", home)
	}
	if info, err := os.Lstat(home); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("claude runner home must not be a symlink: %q", home)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect claude runner home: %w", err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("creating claude runner home: %w", err)
	}
	if err := os.Chmod(home, 0o700); err != nil {
		return fmt.Errorf("protecting claude runner home: %w", err)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		return fmt.Errorf("reading claude runner home: %w", err)
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), "plugins") && entry.IsDir() && builtinPluginBookkeepingOnly(filepath.Join(home, entry.Name())) {
			continue
		}
		if _, unsafe := unsafeHomeEntries[strings.ToLower(entry.Name())]; unsafe {
			return fmt.Errorf("claude runner home contains interactive configuration %q; use a dedicated worker home", entry.Name())
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("claude runner home contains symlink %q; use a dedicated worker home", entry.Name())
		}
	}
	return nil
}

// builtinPluginBookkeepingOnly reports whether a home's plugins directory holds
// nothing but the state Claude Code writes for its own built-in plugins during
// a session: plugins/store/<name>_builtin-<hash>.json, regular files only, each
// a small flat JSON object of scalar values (observed: a usage-queue marker).
// No installed or marketplace plugin can live there, so the home stays
// dedicated to the runner; anything else under plugins (a cache, a
// marketplace, a symlink, another file, or a store file shaped like a manifest
// with nested hooks, commands or servers) is still refused by the caller.
func builtinPluginBookkeepingOnly(dir string) bool {
	top, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range top {
		if entry.Name() != "store" || !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return false
		}
		files, err := os.ReadDir(filepath.Join(dir, entry.Name()))
		if err != nil {
			return false
		}
		for _, f := range files {
			if !f.Type().IsRegular() || !builtinPluginStatePattern.MatchString(f.Name()) {
				return false
			}
			if !flatScalarJSONFile(filepath.Join(dir, entry.Name(), f.Name())) {
				return false
			}
		}
	}
	return true
}

var builtinPluginStatePattern = regexp.MustCompile(`^[a-z0-9-]+_builtin-[0-9a-f]+\.json$`) //nolint:gochecknoglobals // immutable worker-home policy

// maxBuiltinPluginStateBytes bounds a built-in bookkeeping file; the real ones
// are under a hundred bytes.
const maxBuiltinPluginStateBytes = 64 << 10

// flatScalarJSONFile reports whether path holds a bounded JSON object whose
// values are all strings, numbers, booleans or null — the bookkeeping shape —
// rather than anything nested that could describe plugin behaviour.
func flatScalarJSONFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxBuiltinPluginStateBytes+1))
	if err != nil || len(data) > maxBuiltinPluginStateBytes {
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		return false
	}
	for _, v := range obj {
		var scalar any
		if err := json.Unmarshal(v, &scalar); err != nil {
			return false
		}
		switch scalar.(type) {
		case string, float64, bool, nil:
		default:
			return false
		}
	}
	return true
}

// validateWorkdir requires the launch directory to be a managed task checkout
// under WorktreeRoot when a root is configured. Library callers that leave the
// root empty opt out, exactly as the Codex adapter allows.
func (a *Adapter) validateWorkdir(workdir string) error {
	if strings.TrimSpace(a.cfg.WorktreeRoot) == "" {
		return nil
	}
	root, err := filepath.Abs(a.cfg.WorktreeRoot)
	if err != nil {
		return errWorkdirRejected
	}
	root = filepath.Clean(root)
	if !filepath.IsAbs(workdir) || filepath.Clean(workdir) != workdir {
		return errWorkdirRejected
	}
	rel, err := filepath.Rel(root, workdir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errWorkdirRejected
	}
	// <root>/<taskID>/<attemptID>, the shape the runner's workspace builds.
	if len(strings.FieldsFunc(rel, func(r rune) bool { return r == filepath.Separator })) != 2 {
		return errWorkdirRejected
	}
	current := root
	for _, part := range strings.FieldsFunc(rel, func(r rune) bool { return r == filepath.Separator }) {
		current = filepath.Join(current, part)
		info, lerr := os.Lstat(current)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errWorkdirRejected
		}
	}
	return nil
}

var errWorkdirRejected = errors.New("claude launch workdir is not a managed task checkout")

func validateLaunch(launch harness.Launch) error {
	if strings.TrimSpace(launch.Workdir) == "" {
		return errors.New("claude launch workdir is required")
	}
	if strings.TrimSpace(launch.Instructions) == "" {
		return errors.New("claude launch instructions are required")
	}
	if len(launch.SystemPrompt) > maxSystemPromptBytes {
		return fmt.Errorf("claude launch systemPrompt exceeds the %d-byte limit", maxSystemPromptBytes)
	}
	if strings.ContainsRune(launch.SystemPrompt, 0) {
		return errors.New("claude launch systemPrompt must not contain NUL bytes")
	}
	if !utf8.ValidString(launch.SystemPrompt) {
		return errors.New("claude launch systemPrompt must be valid UTF-8")
	}
	return nil
}

func isUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, r := range value {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			isHex := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}

type limitedBuffer struct {
	buf   strings.Builder
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		b.buf.Write(p[:min(len(p), remaining)])
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }

func trimOutput(data []byte) string {
	text := strings.TrimSpace(string(data))
	if len(text) > 512 {
		return text[:512]
	}
	return text
}
