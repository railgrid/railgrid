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

// Package codex adapts the Codex app-server protocol to the runner harness.
//
// # Credentials
//
// The Codex login session is supplied by the caller with every launch
// (harness.Launch.Credential) and materialized as the worker home's auth.json
// for the duration of that one launch. Nothing on the host stays signed in, so
// authentication is an outcome of an attempt rather than a property of the
// runner: Probe never reports on it.
package codex

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	// HarnessName is what the runner advertises in its capabilities response.
	// It happens to equal the selector a person writes, unlike Claude Code's;
	// see harness/names.go for why both names exist.
	HarnessName = "codex"

	defaultBinary      = "codex"
	maxEventData       = 64 << 10
	maxWireLine        = 2 << 20
	processStopGrace   = 750 * time.Millisecond
	processStopTimeout = 2 * time.Second
	interruptTimeout   = 1500 * time.Millisecond

	// codexAuthFileName is the login session Codex reads from its home.
	codexAuthFileName = "auth.json"
	maxCodexAuthBytes = 64 << 10
)

// Codex creates skills and plugin cache directories in its own home. Plugin
// caches are permitted below, but extensions are explicitly disabled for every
// app-server process. Interactive config, MCP, and hook entries remain rejected.
var unsafeHomeEntries = map[string]struct{}{ //nolint:gochecknoglobals // immutable worker-home policy
	".codex":      {},
	".mcp.json":   {},
	".mcp.toml":   {},
	"config":      {},
	"config.json": {},
	"config.toml": {},
	"hooks":       {},
	"mcp":         {},
	"mcp.json":    {},
	"mcp.toml":    {},
	"plugins":     {},
	"prompts":     {},
}

var versionPattern = regexp.MustCompile(`(?:codex-cli\s+)?v?([0-9]+\.[0-9]+\.[0-9]+)`) //nolint:gochecknoglobals

// PermissionMode names a Codex permission ceiling supported by the runner.
type PermissionMode string

const (
	// PermissionDefault requests prompts for edits and commands/tools.
	PermissionDefault PermissionMode = harness.PermissionModeDefault
	// PermissionAcceptEdits runs with Codex's on-request approval policy,
	// forwarding approval prompts when Launch.Permissions is set or denying
	// them when unattended.
	PermissionAcceptEdits PermissionMode = harness.PermissionModeAcceptEdits
	// PermissionBypass runs with Codex's "never" approval policy so tool
	// calls run without prompting. Suitable only when the edge owner opted
	// into bypassPermissions.
	PermissionBypass PermissionMode = harness.PermissionModeBypass
)

// Config selects the Codex executable and its isolated worker home.
type Config struct {
	Environment harness.EnvironmentConfig
	Binary      string
	// Home is a runner-owned CODEX_HOME. It must be separate from an
	// interactive user's Codex home and independently signed in by the worker.
	Home string
	// WorktreeRoot permits trust-only configuration for managed task checkouts.
	WorktreeRoot    string
	Model           string
	ExpectedVersion string
	PermissionMode  PermissionMode
	networkAccess   bool
	sandboxMode     string
	// RegistryURLs are HTTPS endpoints checked before network-enabled launches.
	RegistryURLs []string
	cacheDir     string
	cacheScope   string
}

// Adapter is the Codex implementation of harness.Adapter.
type Adapter struct {
	cfg Config
}

var _ harness.Adapter = (*Adapter)(nil)

// New constructs a Codex harness adapter. The returned adapter starts no
// process until Probe or Run is called.
func New(cfg Config) harness.Adapter {
	if strings.TrimSpace(cfg.Binary) == "" {
		cfg.Binary = defaultBinary
	}
	// See harness.ResolveBinary: the runner account's PATH is not the
	// operator's interactive PATH.
	cfg.Binary = harness.ResolveBinary(cfg.Binary)
	// An empty pin accepts any installed version. The readiness handshake does
	// not validate the full attempt protocol; pin a release validated by the operator
	// when that compatibility guarantee is required.
	cfg.ExpectedVersion = strings.TrimSpace(cfg.ExpectedVersion)
	return &Adapter{cfg: cfg}
}

// RecoverProcessCleanup retries cleanup of a previously saved systemd scope.
func (a *Adapter) RecoverProcessCleanup(ctx context.Context, reference string) (bool, error) {
	if a.cfg.Environment.ProcessScope != "systemd-user" {
		return false, errors.New("codex systemd scope recovery is not enabled")
	}
	return recoverUserSystemdScope(ctx, reference)
}

// Probe checks the binary version and that the app-server answers the
// handshake. It deliberately reports nothing about authentication: the harness
// credential arrives with each launch, so a host with no Codex login is still a
// ready runner and a signed-out state is a per-attempt outcome.
func (a *Adapter) Probe(ctx context.Context) (harness.Info, error) {
	info := harness.Info{Name: HarnessName}
	if err := a.ensureHome(); err != nil {
		return info, err
	}
	policy, err := loadCodexConfig(a.cfg.Home, a.cfg.WorktreeRoot)
	if err != nil {
		return info, err
	}
	info.SandboxMode = "workspace-write"
	if policy != nil && policy.SandboxMode != "" {
		info.SandboxMode = policy.SandboxMode
	}
	version, err := a.probeVersion(ctx)
	if err != nil {
		return info, err
	}
	info.Version = version
	if a.cfg.ExpectedVersion != "" && version != a.cfg.ExpectedVersion {
		info.Reasons = append(info.Reasons, fmt.Sprintf("expected Codex %s, found %s", a.cfg.ExpectedVersion, version))
	}
	if _, err := a.permissionMode(); err != nil {
		info.Reasons = append(info.Reasons, err.Error())
	}

	proc, err := a.startServer(ctx, "", nil, nil, nil, nil)
	if err != nil {
		return info, err
	}
	defer func() { _ = proc.stop() }()
	conn := proc.conn

	handler := func(msg wireMessage) error {
		if isInteractiveRequest(msg.Method) || isAuthNotification(msg.Method) {
			return &needsInputError{method: msg.Method, data: boundedData(msg.Params), message: "Codex requires user input"}
		}
		return nil
	}
	if _, err := conn.call(ctx, "initialize", initializeParams(), handler); err != nil {
		// An app-server that answers the handshake with an authentication demand
		// is alive and responsive, which is all readiness claims.
		if needsInput(err) || isAuthRPCError(err) {
			return infoWithReady(info), nil
		}
		return info, err
	}
	if proc.scope != nil {
		proc.scope.started = true
	}
	if err := conn.notify("initialized", map[string]any{}); err != nil {
		return info, err
	}
	info.Models = probeCodexModels(ctx, conn, handler)
	return infoWithReady(info), nil
}

func infoWithReady(info harness.Info) harness.Info {
	info.Ready = len(info.Reasons) == 0
	return info
}

func (a *Adapter) probeVersion(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, a.cfg.Binary, "--version")
	cmd.Env = a.launchEnv()
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("running Codex version probe: %w: %s", err, trimOutput(output))
	}
	match := versionPattern.FindSubmatch(output)
	if len(match) != 2 {
		return "", fmt.Errorf("parsing Codex version from %q", trimOutput(output))
	}
	return string(match[1]), nil
}

// Run materializes the launch credential as the home's auth.json, starts one
// dedicated app-server process, creates or resumes exactly one thread, starts
// one turn, forwards events, then stops the process and removes the credential
// before it returns. A resumed session is never silently replaced with a new
// thread, and a launch without a usable Codex credential starts no process.
func (a *Adapter) Run(ctx context.Context, launch harness.Launch, emit harness.Emit) (result harness.Result, err error) {
	// Registered first so it runs last, after every other deferred step has
	// had its chance to set result or err.
	secrets := mcpSecrets(launch.Credential.MCPServers)
	var githubEnv []string
	for _, variable := range launch.Credential.Environment {
		switch variable.Name {
		case "GH_TOKEN", "GITHUB_TOKEN":
			githubEnv = append(githubEnv, variable.Name+"="+variable.Value)
			secrets = append(secrets, variable.Value)
		default:
			return result, errors.New("unsupported Codex credential environment variable")
		}
	}
	if len(secrets) > 0 {
		emit = redactingEmit(emit, secrets)
		defer func() { result, err = redactResult(result, err, secrets) }()
	}
	// Codex asks before a command or a file change, never before an MCP tool
	// call, so a server that pre-approves only some of its tools is not
	// attached: every other tool of it would run unasked.
	mcpServers := harness.SelfGated(launch.Credential.MCPServers)
	mcpArgs, mcpEnv, err := mcpOverrides(mcpServers)
	if err != nil {
		return result, err
	}
	if err := a.ensureHome(); err != nil {
		return result, err
	}
	if err := validateLaunch(launch); err != nil {
		return result, err
	}
	if _, err := a.effectivePermissionMode(launch); err != nil {
		return result, err
	}
	launch.Instructions = harness.AppendInputFiles(launch.Instructions, launch.InputFiles)
	if err := a.validateLaunchConfiguration(launch.Workdir); err != nil {
		return result, err
	}
	if blocker := credentialBlocker(launch.Credential); blocker != "" {
		return credentialRefusal(launch.SessionID, blocker, emit), nil
	}
	// Load only the validated, runner-owned policy; never project settings.
	policy, err := loadCodexConfig(a.cfg.Home, a.cfg.WorktreeRoot)
	if err != nil {
		return result, err
	}
	local := *a
	if policy != nil && policy.SandboxWorkspaceWrite != nil {
		local.cfg.networkAccess = policy.SandboxWorkspaceWrite.NetworkAccess
	}
	if policy != nil {
		local.cfg.sandboxMode = policy.SandboxMode
	}
	if local.sandboxMode() == "danger-full-access" {
		local.cfg.networkAccess = true
		klog.Warningf("Codex launching without OS sandbox (danger-full-access), attempt %q", launch.AttemptID)
	}
	// Scope mutable caches to the runner-owned checkout and execution policy.
	// Warm follow-ups reuse this path; another checkout or privilege mode cannot.
	local.cfg.cacheScope = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%t", filepath.Clean(launch.Workdir), local.sandboxMode(), local.cfg.networkAccess))))
	a = &local
	// Retain concurrency-safe package caches; remove launch-local scratch on exit.
	cacheDir, err := a.prepareEnvironment(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = os.RemoveAll(cacheDir) }()
	a.cfg.cacheDir = cacheDir
	authPath, authErr := a.writeAuthSession(launch.Credential.Value)
	if authErr != nil {
		return result, authErr
	}
	// Registered before the process defer so the child is gone before the
	// session file is.
	defer func() {
		removeErr := os.Remove(authPath)
		if removeErr == nil || errors.Is(removeErr, os.ErrNotExist) {
			return
		}
		// A session left on disk is worth reporting, but never in place of the
		// failure the caller came for.
		if err == nil {
			err = fmt.Errorf("removing codex auth session: %w", removeErr)
		} else {
			err = errors.Join(err, removeErr)
		}
	}()
	proc, err := a.startServer(ctx, launch.Workdir, mcpArgs, mcpEnv, githubEnv, launch.RegisterProcessScope)
	if err != nil {
		return result, err
	}
	defer func() {
		stopErr := proc.stop()
		if stopErr != nil {
			if err == nil {
				err = stopErr
			} else {
				err = errors.Join(err, stopErr)
			}
		}
		if ctx.Err() != nil && err == nil {
			result.Phase = "cancelled"
		}
	}()

	conn := proc.conn
	state := &runState{
		emit:        emit,
		sessionID:   launch.SessionID,
		attemptID:   launch.AttemptID,
		permissions: launch.Permissions,
		ctx:         ctx,
		conn:        conn,
	}
	if _, callErr := conn.call(ctx, "initialize", initializeParams(), state.handle); callErr != nil {
		return resultForError(callErr, state), normalizeContextError(ctx, callErr)
	}
	if proc.scope != nil {
		proc.scope.started = true
	}
	if callErr := conn.notify("initialized", map[string]any{}); callErr != nil {
		return result, callErr
	}

	threadMethod := "thread/start"
	threadParams := a.threadStartParams(launch)
	if launch.SessionID != "" {
		threadMethod = "thread/resume"
		threadParams = a.threadResumeParams(launch)
	}
	threadResponse, callErr := conn.call(ctx, threadMethod, threadParams, state.handle)
	if callErr != nil {
		if needsInput(callErr) {
			return needsInputResult(state, callErr), nil
		}
		if isAuthRPCError(callErr) {
			return authResult(state, callErr, emit), nil
		}
		if launch.SessionID != "" && isMissingThreadError(callErr) {
			return missingSessionResult(state, callErr, emit), nil
		}
		return resultForError(callErr, state), normalizeContextError(ctx, callErr)
	}
	responseSessionID := threadID(threadResponse.Result)
	if responseSessionID == "" {
		return resultForError(errors.New("codex thread response did not include an id"), state), nil
	}
	if state.sessionID != "" && state.sessionID != responseSessionID {
		return resultForError(fmt.Errorf("codex thread response referenced foreign session %q", responseSessionID), state), nil
	}
	state.sessionID = responseSessionID
	if err := state.emitEvent(harness.Event{
		Type:      "session",
		SessionID: state.sessionID,
		Message:   "Codex session ready",
		Data:      boundedData(threadResponse.Result),
	}); err != nil {
		return result, err
	}

	if launch.ReasoningEffort != "" {
		var thread struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(threadResponse.Result, &thread); err != nil {
			return resultForError(fmt.Errorf("reading resolved Codex model: %w", err), state), nil
		}
		if err := validateModelEffort(ctx, conn, state, thread.Model, launch.ReasoningEffort); err != nil {
			return resultForError(err, state), nil
		}
	}
	turnParams := a.turnStartParams(launch, state.sessionID)
	turnResponse, callErr := conn.call(ctx, "turn/start", turnParams, state.handle)
	if callErr != nil {
		if needsInput(callErr) {
			return needsInputResult(state, callErr), nil
		}
		if isAuthRPCError(callErr) {
			return authResult(state, callErr, emit), nil
		}
		return resultForError(callErr, state), normalizeContextError(ctx, callErr)
	}
	if state.turnID == "" {
		state.turnID = turnID(turnResponse.Result)
	}
	if state.done {
		return state.result(), nil
	}

	for {
		select {
		case <-ctx.Done():
			if state.turnID != "" {
				interruptCtx, cancel := context.WithTimeout(context.Background(), interruptTimeout)
				_, _ = conn.call(interruptCtx, "turn/interrupt", map[string]any{
					"threadId": state.sessionID,
					"turnId":   state.turnID,
				}, state.handle)
				cancel()
			}
			result = harness.Result{Phase: "cancelled", SessionID: state.sessionID}
			return result, nil
		case msg := <-conn.messages:
			if handleErr := state.handle(msg); handleErr != nil {
				if needsInput(handleErr) {
					return needsInputResult(state, handleErr), nil
				}
				return resultForError(handleErr, state), nil
			}
			if state.done {
				return state.result(), nil
			}
		case readErr := <-conn.errors:
			if readErr == nil {
				readErr = io.EOF
			}
			return resultForError(fmt.Errorf("reading Codex app-server: %w", readErr), state), normalizeContextError(ctx, readErr)
		}
	}
}

func (a *Adapter) ensureHome() error {
	if err := a.cfg.Environment.ValidateForWorktreeRoot(a.cfg.WorktreeRoot); err != nil {
		return err
	}
	home := strings.TrimSpace(a.cfg.Home)
	if home == "" {
		return errors.New("codex runner home is required and must be dedicated to the worker")
	}
	if !filepath.IsAbs(home) {
		return fmt.Errorf("codex runner home must be absolute: %q", home)
	}
	if info, err := os.Lstat(home); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("codex runner home must not be a symlink: %q", home)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect codex runner home: %w", err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("creating codex runner home: %w", err)
	}
	if err := os.Chmod(home, 0o700); err != nil {
		return fmt.Errorf("protecting codex runner home: %w", err)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		return fmt.Errorf("reading codex runner home: %w", err)
	}
	for _, entry := range entries {
		name := strings.ToLower(entry.Name())
		if entry.Name() == "plugins" && entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		if name == codexConfigName && entry.Name() == codexConfigName {
			if _, err := validateCodexConfig(home, a.cfg.WorktreeRoot); err != nil {
				return err
			}
			continue
		}
		if _, unsafe := unsafeHomeEntries[name]; unsafe {
			return fmt.Errorf("codex runner home contains interactive configuration %q; use a dedicated worker home", entry.Name())
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("codex runner home contains symlink %q; use a dedicated worker home", entry.Name())
		}
	}
	return nil
}

func validateLaunch(launch harness.Launch) error {
	if err := harness.ValidateReasoningEffort(HarnessName, launch.ReasoningEffort); err != nil {
		return err
	}
	if strings.TrimSpace(launch.Workdir) == "" {
		return errors.New("codex launch workdir is required")
	}
	if strings.TrimSpace(launch.Instructions) == "" {
		return errors.New("codex launch instructions are required")
	}
	return nil
}

func normalizeContextError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (a *Adapter) permissionMode() (PermissionMode, error) {
	switch a.cfg.PermissionMode {
	case "", PermissionAcceptEdits:
		return PermissionAcceptEdits, nil
	case PermissionBypass:
		return PermissionBypass, nil
	default:
		return "", fmt.Errorf("unsupported Codex permission mode %q (use %s or %s)", a.cfg.PermissionMode, PermissionAcceptEdits, PermissionBypass)
	}
}

func (a *Adapter) effectivePermissionMode(launch harness.Launch) (PermissionMode, error) {
	ceiling, err := a.permissionMode()
	if err != nil {
		return "", err
	}
	if !harness.ValidPermissionMode(launch.PermissionMode) {
		return "", fmt.Errorf("unsupported Codex launch permission mode %q (use %s, %s, or %s)", launch.PermissionMode, PermissionDefault, PermissionAcceptEdits, PermissionBypass)
	}
	return PermissionMode(harness.EffectivePermissionMode(string(ceiling), launch.PermissionMode)), nil
}

func (a *Adapter) approvalPolicy() string {
	return a.approvalPolicyFor(harness.Launch{})
}

func (a *Adapter) approvalPolicyFor(launch harness.Launch) string {
	if mode, _ := a.effectivePermissionMode(launch); mode == PermissionBypass {
		return "never"
	}
	return "on-request"
}

func (a *Adapter) threadStartParams(launch harness.Launch) map[string]any {
	params := map[string]any{
		"approvalPolicy": a.approvalPolicyFor(launch),
		"cwd":            launch.Workdir,
		"sandbox":        a.sandboxMode(),
	}
	if model := a.model(launch); model != "" {
		params["model"] = model
	}
	return params
}

func (a *Adapter) threadResumeParams(launch harness.Launch) map[string]any {
	params := map[string]any{
		"approvalPolicy": a.approvalPolicyFor(launch),
		"cwd":            launch.Workdir,
		"sandbox":        a.sandboxMode(),
		"threadId":       launch.SessionID,
	}
	if model := a.model(launch); model != "" {
		params["model"] = model
	}
	return params
}

func (a *Adapter) turnStartParams(launch harness.Launch, sessionID string) map[string]any {
	params := map[string]any{
		"approvalPolicy": a.approvalPolicyFor(launch),
		"cwd":            launch.Workdir,
		"input": []map[string]string{{
			"type": "text",
			"text": clarificationPreamble + launch.Instructions,
		}},
		"sandboxPolicy": map[string]any{
			"networkAccess": a.cfg.networkAccess,
			"type":          "workspaceWrite",
			"writableRoots": append([]string{launch.Workdir}, a.cacheRoots()...),
		},
		"threadId": sessionID,
	}
	if a.sandboxMode() == "danger-full-access" {
		params["sandboxPolicy"] = map[string]any{"type": "dangerFullAccess"}
	}
	if model := a.model(launch); model != "" {
		params["model"] = model
	}
	if launch.ReasoningEffort != "" {
		params["effort"] = launch.ReasoningEffort
	}
	return params
}

// sandboxMode is selected only by the validated runner-owned configuration.
func (a *Adapter) sandboxMode() string {
	if a.cfg.sandboxMode == "danger-full-access" {
		return "danger-full-access"
	}
	return "workspace-write"
}

func (a *Adapter) model(launch harness.Launch) string {
	if strings.TrimSpace(launch.Model) != "" {
		return launch.Model
	}
	return a.cfg.Model
}

func initializeParams() map[string]any {
	return map[string]any{
		"capabilities": map[string]any{
			"experimentalApi": true,
		},
		"clientInfo": map[string]string{
			"name":    "railgrid-runner",
			"title":   "Railgrid Runner",
			"version": "0.1.0",
		},
	}
}

func safeEnv(home string) []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, item := range os.Environ() {
		key, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if blockedEnvKey(upper) {
			continue
		}
		env = append(env, item)
	}
	if strings.TrimSpace(home) != "" {
		cacheHome := filepath.Join(home, "cache")
		env = append(env, "HOME="+home)
		env = append(env, "CODEX_HOME="+home)
		env = append(env, "XDG_CONFIG_HOME="+home)
		env = append(env, "XDG_DATA_HOME="+home)
		env = append(env, "XDG_CACHE_HOME="+cacheHome)
		env = append(env, "GIT_CONFIG_GLOBAL="+os.DevNull)
		env = append(env, "GIT_CONFIG_SYSTEM="+os.DevNull)
		env = append(env, "GIT_CONFIG_NOSYSTEM=1")
	}
	return env
}

func blockedEnvKey(key string) bool {
	if key == "HOME" || key == "CODEX_HOME" || strings.HasPrefix(key, "XDG_") {
		return true
	}
	if key == "GH_TOKEN" || strings.HasPrefix(key, "GH_") || key == "GITHUB_TOKEN" || strings.HasPrefix(key, "GITHUB_") {
		return true
	}
	if key == "GIT_CONFIG_GLOBAL" || key == "GIT_CONFIG_SYSTEM" || key == "GIT_CONFIG_NOSYSTEM" || strings.HasPrefix(key, "GIT_CONFIG_") {
		return true
	}
	if key == "GIT_SSH" || key == "GIT_SSH_COMMAND" || key == "GIT_ASKPASS" || key == "SSH_AUTH_SOCK" || key == "SSH_AGENT_PID" {
		return true
	}
	// A bearer variable is set only from the launch's own servers; one
	// inherited from the runner's environment would attach a server nobody
	// asked this launch to reach.
	if strings.HasPrefix(key, mcpTokenEnvPrefix) {
		return true
	}
	return key == "OPENAI_API_KEY" || key == "CODEX_API_KEY" || key == "CHATGPT_API_KEY"
}

type serverProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	conn    *rpcConn
	done    chan error
	stopMu  sync.Mutex
	stopped bool
	scope   *userSystemdScope
}

// startServer starts one app-server. mcpArgs and mcpEnv attach the launch's
// remote MCP servers (see mcp.go). githubEnv is scoped to the turn.
func (a *Adapter) startServer(ctx context.Context, workdir string, mcpArgs, mcpEnv, githubEnv []string, registerScope func(string) error) (*serverProcess, error) {
	// The -c overrides are root-level options of the codex CLI, so they come
	// before the subcommand.
	launchEnv := a.launchEnv()
	args := append([]string(nil), mcpArgs...)
	if len(githubEnv) > 0 {
		args = append(args, shellEnvironmentPolicyArgs(launchEnv, githubEnv)...)
	}
	args = append(args, "app-server", "--listen", "stdio://",
		// Keep extension execution policy independent of whether Codex has
		// created its cache directories. Apply it to probes, new sessions, and
		// resumed ones.
		"--enable", "default_mode_request_user_input",
		"--disable", "apps", "--disable", "plugins", "--disable", "hooks")
	cmdEnv := append(append(append([]string(nil), launchEnv...), githubEnv...), mcpEnv...)
	var scope *userSystemdScope
	var cmd *exec.Cmd
	if a.cfg.Environment.ProcessScope == "systemd-user" {
		var err error
		scope, err = newUserSystemdScope(launchEnv)
		if err != nil {
			return nil, err
		}
		if registerScope != nil {
			if err := registerScope(scope.unit); err != nil {
				return nil, err
			}
		}
		cmd = scope.command(a.cfg.Binary, args, cmdEnv)
	} else {
		cmd = exec.Command(a.cfg.Binary, args...)
		cmd.Env = cmdEnv
	}
	if workdir != "" {
		cmd.Dir = workdir
	}
	configureProcess(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("opening codex app-server stdout: %w", err)
	}
	cmd.Stderr = &limitedBuffer{limit: 32 << 10}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("opening codex app-server stdin: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("starting codex app-server: %w", err)
	}
	proc := &serverProcess{cmd: cmd, stdin: stdin, done: make(chan error, 1), scope: scope}
	proc.conn = newRPCConn(stdin, stdout)
	go func() { proc.done <- cmd.Wait() }()
	if ctx.Err() != nil {
		_ = proc.stop()
		return nil, ctx.Err()
	}
	return proc, nil
}

// shellEnvironmentPolicyArgs keeps Codex's default secret exclusions for
// inherited variables while allowing the GitHub credentials supplied for this
// turn. Only variable names appear in the arguments.
func shellEnvironmentPolicyArgs(inherited, githubEnv []string) []string {
	names := make([]string, 0, len(inherited)+len(githubEnv))
	for _, item := range inherited {
		name, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(name)
		if strings.Contains(upper, "KEY") || strings.Contains(upper, "SECRET") || strings.Contains(upper, "TOKEN") {
			continue
		}
		names = append(names, name)
	}
	for _, item := range githubEnv {
		name, _, _ := strings.Cut(item, "=")
		names = append(names, name)
	}
	sort.Strings(names)
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, strconv.Quote(name))
	}
	return []string{"-c", "shell_environment_policy.ignore_default_excludes=true", "-c", "shell_environment_policy.include_only=[" + strings.Join(quoted, ",") + "]"}
}

func (p *serverProcess) stop() error {
	p.stopMu.Lock()
	defer p.stopMu.Unlock()
	if p.stopped {
		return nil
	}
	p.stopped = true
	closeErr := p.stdin.Close()
	// exec.Cmd.Wait closes StdinPipe when the child exits. Shutdown can race
	// with that close; an already-closed pipe is successful cleanup.
	if errors.Is(closeErr, os.ErrClosed) {
		closeErr = nil
	}
	select {
	case waitErr := <-p.done:
		if p.scope != nil {
			scopeErr := p.scope.stop()
			if scopeErr != nil {
				return errors.Join(closeErr, waitErr, scopeErr, p.killLocalGroup())
			}
			return errors.Join(closeErr, waitErr)
		}
		// A clean app-server exit does not imply its command descendants exited.
		// Sweep the original group on this early path too; an empty group returns
		// ESRCH and is treated as successful cleanup by KillGroup.
		return errors.Join(closeErr, waitErr, p.killLocalGroup())
	case <-time.After(processStopGrace):
	}
	var killErr, scopeErr error
	if p.scope != nil {
		scopeErr = p.scope.stop()
		if scopeErr != nil {
			killErr = p.killLocalGroup()
		}
	} else {
		killErr = p.killLocalGroup()
	}
	select {
	case waitErr := <-p.done:
		// A process-group kill is expected to report an interrupted wait. The
		// cleanup itself succeeded when the group was signalled and the child
		// exited within the bounded wait below.
		if killErr == nil && scopeErr == nil {
			return closeErr
		}
		return errors.Join(closeErr, scopeErr, killErr, waitErr)
	case <-time.After(processStopTimeout):
		if p.scope != nil && killErr == nil {
			killErr = p.killLocalGroup()
		}
		return errors.Join(closeErr, scopeErr, killErr, errors.New("timed out stopping codex app-server process"))
	}
}

func (p *serverProcess) killLocalGroup() error {
	if p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	return killProcessGroup(p.cmd)
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		_, _ = b.buf.Write(p[:min(len(p), remaining)])
	}
	return len(p), nil
}

type wireMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("codex app-server error %d: %s", e.Code, e.Message)
}

type rpcConn struct {
	stdin    io.Writer
	writeMu  sync.Mutex
	nextID   uint64
	messages chan wireMessage
	errors   chan error
}

func newRPCConn(stdin io.Writer, stdout io.Reader) *rpcConn {
	c := &rpcConn{
		stdin:    stdin,
		messages: make(chan wireMessage, 64),
		errors:   make(chan error, 1),
	}
	go c.read(stdout)
	return c
}

func (c *rpcConn) read(stdout io.Reader) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), maxWireLine)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var msg wireMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			c.errors <- fmt.Errorf("decoding Codex app-server message: %w", err)
			return
		}
		c.messages <- msg
	}
	if err := scanner.Err(); err != nil {
		c.errors <- err
		return
	}
	c.errors <- io.EOF
}

func (c *rpcConn) notify(method string, params any) error {
	return c.send(map[string]any{"method": method, "params": params})
}

func (c *rpcConn) respond(id json.RawMessage, result any) error {
	if !hasID(id) {
		return errors.New("codex app-server request has no JSON-RPC id")
	}
	return c.send(map[string]any{"id": id, "result": result})
}

func (c *rpcConn) respondError(id json.RawMessage, code int, message string) error {
	if !hasID(id) {
		return errors.New("codex app-server request has no JSON-RPC id")
	}
	return c.send(map[string]any{"id": id, "error": map[string]any{"code": code, "message": message}})
}

func (c *rpcConn) call(ctx context.Context, method string, params any, handle func(wireMessage) error) (wireMessage, error) {
	c.nextID++
	id := c.nextID
	if err := c.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return wireMessage{}, err
	}
	for {
		select {
		case <-ctx.Done():
			return wireMessage{}, ctx.Err()
		case msg := <-c.messages:
			// Each peer allocates request IDs independently. A server-initiated
			// request can therefore share an id with the call we are awaiting.
			// Route method-bearing messages first so they cannot masquerade as
			// that call's response.
			if msg.Method != "" {
				if handle != nil {
					if err := handle(msg); err != nil {
						return wireMessage{}, err
					}
				}
				continue
			}
			if hasID(msg.ID) && string(bytes.TrimSpace(msg.ID)) == strconv.FormatUint(id, 10) {
				if msg.Error != nil {
					return msg, msg.Error
				}
				return msg, nil
			}
		case err := <-c.errors:
			if err == nil {
				err = io.EOF
			}
			return wireMessage{}, err
		}
	}
}

func (c *rpcConn) send(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(data)
	return err
}

func hasID(id json.RawMessage) bool {
	id = bytes.TrimSpace(id)
	return len(id) > 0 && !bytes.Equal(id, []byte("null"))
}

type needsInputError struct {
	method        string
	data          json.RawMessage
	message       string
	clarification *harness.Clarification
}

func (e *needsInputError) Error() string {
	if e.message != "" {
		return e.message
	}
	return "codex requires user input"
}

func needsInput(err error) bool {
	var target *needsInputError
	return errors.As(err, &target)
}

type runState struct {
	emit        harness.Emit
	sessionID   string
	turnID      string
	attemptID   string
	permissions harness.PermissionAsker
	ctx         context.Context
	conn        *rpcConn
	phase       string
	blocker     string
	done        bool
	children    map[string]*childThread
}

func (s *runState) handle(msg wireMessage) error {
	if msg.Method == "" {
		return nil
	}
	if handled, err := s.routeThreadEvent(msg); handled || err != nil {
		return err
	}
	if msg.Method == "item/completed" {
		if payload, matched := normalizeAsyncQuestion(msg.Params); matched {
			return s.handle(wireMessage{Method: "item/tool/requestUserInput", Params: payload})
		}
	}
	if isRequestUserInput(msg.Method) {
		clarification, clarificationErr := parseClarification(s.sessionID, s.turnID, msg.Params)
		if clarificationErr != nil {
			message := "Codex request-user-input payload was rejected: " + clarificationErr.Error()
			if err := s.emitEvent(harness.Event{
				Type:      "needs_input",
				SessionID: s.sessionID,
				TurnID:    turnIDFromParams(msg.Params, s.turnID),
				Message:   message,
			}); err != nil {
				return err
			}
			return &needsInputError{method: msg.Method, message: message}
		}
		if err := s.observeSessionID(threadIDFromParams(msg.Params)); err != nil {
			return err
		}
		if err := s.emitEvent(harness.Event{
			Type:          msg.Method,
			SessionID:     s.sessionID,
			TurnID:        turnIDFromParams(msg.Params, s.turnID),
			Message:       clarification.Text,
			Clarification: clarification,
		}); err != nil {
			return err
		}
		return &needsInputError{method: msg.Method, message: "Codex requires user input", clarification: clarification}
	}
	if isApprovalRequest(msg.Method) {
		return s.handleApprovalRequest(msg)
	}
	if isAuthNotification(msg.Method) {
		if err := s.observeSessionID(threadIDFromParams(msg.Params)); err != nil {
			return err
		}
		if err := s.emitEvent(harness.Event{
			Type:      "auth_failure",
			SessionID: s.sessionID,
			TurnID:    turnIDFromParams(msg.Params, s.turnID),
			Message:   "Codex authentication requires user input",
			Data:      authEventData(msg.Params),
		}); err != nil {
			return err
		}
		return &needsInputError{method: msg.Method, data: authEventData(msg.Params), message: "Codex authentication requires user input"}
	}

	switch msg.Method {
	case "thread/started":
		if err := s.observeSessionID(threadID(msg.Params)); err != nil {
			return err
		}
	case "turn/started":
		if err := s.observeSessionID(threadIDFromParams(msg.Params)); err != nil {
			return err
		}
		if id := turnID(msg.Params); id != "" {
			s.turnID = id
		}
		if err := s.emitEvent(harness.Event{
			Type:      "turn_started",
			SessionID: s.sessionID,
			TurnID:    s.turnID,
			Data:      boundedData(msg.Params),
		}); err != nil {
			return err
		}
	case "item/agentMessage/delta":
		var params struct {
			Delta    string `json:"delta"`
			ThreadID string `json:"threadId"`
			TurnID   string `json:"turnId"`
		}
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return fmt.Errorf("decoding Codex message delta: %w", err)
		}
		if err := s.observeSessionID(params.ThreadID); err != nil {
			return err
		}
		if err := s.emitEvent(harness.Event{
			Type:      "message",
			SessionID: s.sessionID,
			TurnID:    firstNonEmpty(params.TurnID, s.turnID),
			Message:   params.Delta,
			Data:      boundedData(msg.Params),
		}); err != nil {
			return err
		}
	case "item/started", "item/completed":
		if err := s.observeSessionID(threadIDFromParams(msg.Params)); err != nil {
			return err
		}
		// The runner normalizes event types to progress. Keep the lifecycle
		// boundary beside the original payload so consumers can distinguish a
		// started item from its completed canonical text.
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(msg.Params, &payload); err != nil {
			return err
		}
		if payload == nil {
			return errors.New("codex item notification has no payload")
		}
		payload["_railgridEvent"], _ = json.Marshal(msg.Method)
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		return s.emitEvent(harness.Event{Type: msg.Method, SessionID: s.sessionID,
			TurnID: turnIDFromParams(msg.Params, s.turnID), Data: boundedData(data)})
	case "error":
		if err := s.observeSessionID(threadIDFromParams(msg.Params)); err != nil {
			return err
		}
		if authData(msg.Params) {
			if err := s.emitEvent(harness.Event{
				Type:      "auth_failure",
				SessionID: s.sessionID,
				TurnID:    turnIDFromParams(msg.Params, s.turnID),
				Message:   "Codex authentication requires user input",
				Data:      authEventData(msg.Params),
			}); err != nil {
				return err
			}
			return &needsInputError{method: msg.Method, data: authEventData(msg.Params), message: "Codex authentication requires user input"}
		}
		if err := s.emitEvent(harness.Event{
			Type:      msg.Method,
			SessionID: s.sessionID,
			TurnID:    turnIDFromParams(msg.Params, s.turnID),
			Data:      boundedData(msg.Params),
		}); err != nil {
			return err
		}
	case "turn/completed":
		var params struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID     string          `json:"id"`
				Status string          `json:"status"`
				Error  json.RawMessage `json:"error"`
			} `json:"turn"`
		}
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return fmt.Errorf("decoding Codex turn completion: %w", err)
		}
		if err := s.observeSessionID(params.ThreadID); err != nil {
			return err
		}
		s.done = true
		if params.Turn.ID != "" {
			s.turnID = params.Turn.ID
		}
		s.phase = "completed"
		authTurnError := authData(params.Turn.Error)
		if params.Turn.Status == "failed" || len(bytes.TrimSpace(params.Turn.Error)) > 0 && !bytes.Equal(bytes.TrimSpace(params.Turn.Error), []byte("null")) {
			s.phase = "failed"
			s.blocker = "Codex turn failed"
			if authTurnError {
				s.phase = "needs_input"
				s.blocker = "Codex authentication requires user input"
			}
		} else if params.Turn.Status == "interrupted" {
			s.phase = "cancelled"
		}
		data := boundedData(msg.Params)
		if authTurnError {
			data = authEventData(msg.Params)
		}
		if err := s.emitEvent(harness.Event{
			Type:      "turn_completed",
			SessionID: s.sessionID,
			TurnID:    s.turnID,
			Message:   s.phase,
			Data:      data,
		}); err != nil {
			return err
		}
	default:
		if err := s.observeSessionID(threadIDFromParams(msg.Params)); err != nil {
			return err
		}
		if err := s.emitEvent(harness.Event{
			Type:      msg.Method,
			SessionID: s.sessionID,
			TurnID:    turnIDFromParams(msg.Params, s.turnID),
			Data:      boundedData(msg.Params),
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *runState) emitEvent(event harness.Event) error {
	if s.emit == nil {
		return nil
	}
	return s.emit(event)
}

// handleApprovalRequest parks the live attempt on a permission verdict, then
// sends that verdict to the server request so Codex can continue this turn.
func (s *runState) handleApprovalRequest(msg wireMessage) error {
	return s.handleThreadApprovalRequest(msg, s.sessionID, s.turnID)
}

func (s *runState) handleThreadApprovalRequest(msg wireMessage, sessionID, turnID string) error {
	if s.conn == nil {
		return errors.New("codex approval request has no app-server connection")
	}
	if !hasID(msg.ID) {
		return errors.New("codex approval request has no JSON-RPC id")
	}
	if codexApprovalTool(msg.Method) == "" {
		const message = "railgrid does not support this Codex approval request"
		if err := s.conn.respondError(msg.ID, -32601, message); err != nil {
			return err
		}
		if sessionID != s.sessionID {
			return nil
		}
		return errors.New(message)
	}
	request, err := codexPermissionRequest(s.attemptID, sessionID, turnID, msg)
	if err != nil {
		if responseErr := s.conn.respond(msg.ID, map[string]string{"decision": "decline"}); responseErr != nil {
			return errors.Join(err, responseErr)
		}
		if sessionID != s.sessionID {
			return nil
		}
		return err
	}
	decision := "decline"
	if s.permissions != nil {
		ctx := s.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		verdict, askErr := s.permissions.AskPermission(ctx, request)
		if askErr == nil && verdict.Allow {
			decision = "accept"
		}
	}
	return s.conn.respond(msg.ID, map[string]string{"decision": decision})
}

func codexPermissionRequest(attemptID, expectedSessionID, expectedTurnID string, msg wireMessage) (harness.PermissionRequest, error) {
	if len(msg.Params) == 0 || len(msg.Params) > maxEventData || !json.Valid(msg.Params) {
		return harness.PermissionRequest{}, errors.New("codex approval request payload is invalid or oversized")
	}
	input := bytes.TrimSpace(msg.Params)
	if len(input) > harness.MaxPermissionInputBytes {
		return harness.PermissionRequest{}, errors.New("codex approval request payload exceeds the permission input limit")
	}
	var params struct {
		ThreadID   string `json:"threadId"`
		TurnID     string `json:"turnId"`
		ItemID     string `json:"itemId"`
		ApprovalID string `json:"approvalId"`
	}
	if err := json.Unmarshal(msg.Params, &params); err != nil {
		return harness.PermissionRequest{}, errors.New("codex approval request payload is malformed")
	}
	if params.ThreadID == "" || params.TurnID == "" || params.ItemID == "" ||
		len(params.ThreadID) > maxClarificationField || len(params.TurnID) > maxClarificationField || len(params.ItemID) > maxClarificationField || len(params.ApprovalID) > maxClarificationField {
		return harness.PermissionRequest{}, errors.New("codex approval request payload is missing its session identity")
	}
	if expectedSessionID != "" && expectedSessionID != params.ThreadID {
		return harness.PermissionRequest{}, errors.New("codex approval request referenced a foreign session")
	}
	if expectedTurnID != "" && expectedTurnID != params.TurnID {
		return harness.PermissionRequest{}, errors.New("codex approval request referenced a foreign turn")
	}
	tool := codexApprovalTool(msg.Method)
	if tool == "" {
		return harness.PermissionRequest{}, errors.New("codex approval request method is unsupported")
	}
	return harness.PermissionRequest{
		ID:    stablePermissionID(attemptID, msg.Method, params.ThreadID, params.TurnID, params.ItemID, params.ApprovalID),
		Tool:  tool,
		Input: string(input),
	}, nil
}

func codexApprovalTool(method string) string {
	switch method {
	case "item/commandExecution/requestApproval":
		return "Bash"
	case "item/fileChange/requestApproval":
		return "Edit"
	default:
		return ""
	}
}

func (s *runState) observeSessionID(sessionID string) error {
	if sessionID == "" {
		return nil
	}
	if s.sessionID == "" {
		s.sessionID = sessionID
		return nil
	}
	if s.sessionID != sessionID {
		return fmt.Errorf("codex event referenced foreign session %q", sessionID)
	}
	return nil
}

func (s *runState) result() harness.Result {
	phase := s.phase
	if phase == "" {
		phase = "completed"
	}
	return harness.Result{Phase: phase, SessionID: s.sessionID, Blocker: s.blocker}
}

func resultForError(err error, state *runState) harness.Result {
	result := state.result()
	result.Phase = "failed"
	if result.Blocker == "" {
		result.Blocker = err.Error()
	}
	return result
}

func needsInputResult(state *runState, err error) harness.Result {
	result := state.result()
	result.Phase = "needs_input"
	var target *needsInputError
	if errors.As(err, &target) {
		if target.message != "" {
			result.Blocker = target.message
		}
		if target.clarification != nil {
			clarification := *target.clarification
			result.Clarification = &clarification
		}
	}
	if result.Blocker == "" {
		result.Blocker = "Codex requires user input"
	}
	return result
}

func authResult(state *runState, err error, emit harness.Emit) harness.Result {
	data := json.RawMessage(nil)
	var target *rpcError
	if errors.As(err, &target) {
		data = authEventData(target.Data)
	}
	if emit != nil {
		_ = emit(harness.Event{
			Type:      "auth_failure",
			SessionID: state.sessionID,
			TurnID:    state.turnID,
			Message:   "Codex authentication requires user input",
			Data:      data,
		})
	}
	return harness.Result{Phase: "needs_input", SessionID: state.sessionID, Blocker: "Codex authentication requires user input"}
}

// credentialBlocker reports why launch.Credential cannot run a Codex turn, or
// "" when it can. Every message it returns is derived from the shape of the
// credential, never from its bytes.
func credentialBlocker(cred harness.Credential) string {
	if cred.Empty() {
		return "Codex authentication was not supplied with this attempt"
	}
	if cred.Kind != harness.CredentialCodexAuth {
		return fmt.Sprintf("Codex authentication requires a %s credential", harness.CredentialCodexAuth)
	}
	if len(cred.Value) > maxCodexAuthBytes {
		return "Codex authentication payload exceeds the supported size"
	}
	if !isCodexAuthSession(cred.Value) {
		return "Codex authentication payload is not a Codex auth.json object"
	}
	return ""
}

// isCodexAuthSession reports whether value is exactly one JSON object, which is
// what Codex expects to find in auth.json.
func isCodexAuthSession(value string) bool {
	decoder := json.NewDecoder(strings.NewReader(value))
	var payload map[string]json.RawMessage
	if err := decoder.Decode(&payload); err != nil || payload == nil {
		return false
	}
	var extra any
	return errors.Is(decoder.Decode(&extra), io.EOF)
}

// credentialRefusal reports a launch the adapter refused before starting any
// process. It mirrors authResult so a rejected credential and a missing one
// reach the caller the same way, and neither carries credential bytes.
func credentialRefusal(sessionID, blocker string, emit harness.Emit) harness.Result {
	if emit != nil {
		_ = emit(harness.Event{
			Type:      "auth_failure",
			SessionID: sessionID,
			Message:   blocker,
		})
	}
	return harness.Result{Phase: "needs_input", SessionID: sessionID, Blocker: blocker}
}

// writeAuthSession materializes the caller's login session as the home's
// auth.json and returns its path. Runner capacity is pinned to one launch at a
// time, so a single shared home cannot be raced by a second attempt.
func (a *Adapter) writeAuthSession(value string) (string, error) {
	path := filepath.Join(a.cfg.Home, codexAuthFileName)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("codex runner home entry %q must be a regular file", codexAuthFileName)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspecting codex auth session: %w", err)
	}
	// The errors below name the path only: session bytes never reach a message.
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		return "", fmt.Errorf("writing codex auth session: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("protecting codex auth session: %w", err)
	}
	return path, nil
}

func missingSessionResult(state *runState, err error, emit harness.Emit) harness.Result {
	data := json.RawMessage(nil)
	var target *rpcError
	if errors.As(err, &target) {
		data = boundedData(target.Data)
	}
	if emit != nil {
		_ = emit(harness.Event{
			Type:      "session_error",
			SessionID: state.sessionID,
			Message:   "Codex session was not found",
			Data:      data,
		})
	}
	return harness.Result{Phase: "needs_input", SessionID: state.sessionID, Blocker: "Codex session was not found"}
}

func isInteractiveRequest(method string) bool {
	return isApprovalRequest(method) || isRequestUserInput(method)
}

func isRequestUserInput(method string) bool {
	// This exact app-server method is the only interaction that represents a
	// product question. Approval, auth, MCP elicitation, and compatibility
	// aliases remain operator blockers and never become clarifications.
	return method == "item/tool/requestUserInput"
}

func isApprovalRequest(method string) bool {
	method = strings.ToLower(method)
	return strings.Contains(method, "requestapproval") || strings.Contains(method, "approval")
}

func isAuthNotification(method string) bool {
	method = strings.ToLower(method)
	if strings.Contains(method, "login") || strings.Contains(method, "reauth") {
		return true
	}
	if strings.Contains(method, "auth") {
		return strings.Contains(method, "refresh") || strings.Contains(method, "recovery") || strings.Contains(method, "required") || strings.Contains(method, "failure") || strings.Contains(method, "error")
	}
	return false
}

func isAuthRPCError(err error) bool {
	var target *rpcError
	if !errors.As(err, &target) {
		return false
	}
	message := strings.ToLower(target.Message)
	return target.Code == 401 || target.Code == 403 || strings.Contains(message, "auth") || strings.Contains(message, "unauthorized") || strings.Contains(message, "login") || strings.Contains(message, "credential")
}

func isMissingThreadError(err error) bool {
	var target *rpcError
	if !errors.As(err, &target) {
		return false
	}
	message := strings.ToLower(target.Message)
	return strings.Contains(message, "thread") && (strings.Contains(message, "not found") || strings.Contains(message, "unknown") || strings.Contains(message, "missing") || strings.Contains(message, "invalid session"))
}

func authData(data json.RawMessage) bool {
	message := strings.ToLower(string(data))
	return strings.Contains(message, "auth") || strings.Contains(message, "unauthorized") || strings.Contains(message, "credential") || strings.Contains(message, "login")
}

func boundedData(data json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if len(data) <= maxEventData {
		return append(json.RawMessage(nil), data...)
	}
	return json.RawMessage(fmt.Sprintf(`{"truncated":true,"bytes":%d}`, len(data)))
}

func authEventData(data json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if len(data) > maxEventData {
		return boundedData(data)
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil || payload == nil {
		return json.RawMessage(`{"redacted":true}`)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return json.RawMessage(`{"redacted":true}`)
	}

	for key, value := range payload {
		if sensitiveAuthField(key) {
			delete(payload, key)
			continue
		}
		payload[key] = redactAuthValue(value)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return json.RawMessage(`{"redacted":true}`)
	}
	return boundedData(encoded)
}

func redactAuthValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, nested := range typed {
			if sensitiveAuthField(key) {
				delete(typed, key)
				continue
			}
			typed[key] = redactAuthValue(nested)
		}
	case []any:
		for index, nested := range typed {
			typed[index] = redactAuthValue(nested)
		}
	}
	return value
}

func sensitiveAuthField(key string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "_", ""), "-", ""))
	return strings.Contains(normalized, "token") ||
		strings.Contains(normalized, "secret") ||
		strings.Contains(normalized, "apikey") ||
		strings.Contains(normalized, "authorization") ||
		strings.Contains(normalized, "password") ||
		strings.Contains(normalized, "credential")
}

func threadID(data json.RawMessage) string {
	var value struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return ""
	}
	return value.Thread.ID
}

func threadIDFromParams(data json.RawMessage) string {
	var value struct {
		ThreadID string `json:"threadId"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return ""
	}
	return value.ThreadID
}

func turnID(data json.RawMessage) string {
	var value struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return ""
	}
	return value.Turn.ID
}

func turnIDFromParams(data json.RawMessage, fallback string) string {
	var value struct {
		TurnID string `json:"turnId"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return fallback
	}
	return firstNonEmpty(value.TurnID, fallback)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func trimOutput(data []byte) string {
	return strings.TrimSpace(string(bytes.TrimSpace(data)))
}
