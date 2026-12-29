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

// Package codex adapts OpenAI Codex's official ACP adapter (`codex-acp`) to the
// runner harness.
//
// Each Run launches an isolated `codex-acp` process speaking ACP v1 JSON-RPC 2.0
// over stdin/stdout (bridging to `codex app-server` internally) and stops the
// process group or systemd user scope when the turn ends. Authentication uses
// the host account's native Codex login and config (~/.codex, or Config.Home
// when explicitly overridden), refused only when Config.AllowHostAuth is false.
//
// Runner-owned execution policies are forwarded via CODEX_CONFIG:
//
//   - features: { default_mode_request_user_input: true }
//   - sandbox_mode ("danger-full-access") and shell_environment_policy (inherit: "all")
//   - CODEX_ACP_APP_SERVER_CRASH_LIMIT=0 so codex-acp never respawns an orphan
//     app-server during shutdown or mid-turn failure.
package codex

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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/mcpproxy"
)

const (
	// HarnessName is what the runner advertises in its capabilities response.
	HarnessName = "codex"

	defaultBinary        = "codex-acp"
	processStopGrace     = 750 * time.Millisecond
	processStopTimeout   = 2 * time.Second
	hostAuthCacheTTL     = 60 * time.Second
	modelCatalogCacheTTL = 5 * time.Minute

	codexAuthFileName = "auth.json"
)

var versionPattern = regexp.MustCompile(`v?([0-9]+\.[0-9]+\.[0-9]+)`) //nolint:gochecknoglobals

// Host-managed auth states reported on harness.Info.HostAuth.
const (
	hostAuthDisabled      = "disabled"
	hostAuthLoginRequired = "login_required"
	hostAuthReady         = "ready"
)

// PermissionMode names a Codex permission ceiling supported by the runner.
type PermissionMode string

const (
	// PermissionPlan runs in read-only planning mode, gating mutating tool
	// calls until the user approves execution.
	PermissionPlan PermissionMode = harness.PermissionModePlan
	// PermissionDefault requests prompts for edits and commands/tools. Codex CLI
	// only exposes "on-request" and "never" approval policies ("untrusted" was
	// removed), so Codex maps both default and acceptEdits to "on-request".
	PermissionDefault PermissionMode = harness.PermissionModeDefault
	// PermissionAcceptEdits runs in host-workstation mode (sandbox_mode =
	// "danger-full-access") with on-request approvals forwarded to
	// Launch.Permissions or denied unattended.
	PermissionAcceptEdits PermissionMode = harness.PermissionModeAcceptEdits
	// PermissionBypass runs with Codex's agent-full-access mode so tool calls
	// run without prompting. Suitable only when the edge owner opted into
	// bypassPermissions.
	PermissionBypass PermissionMode = harness.PermissionModeBypass
)

// Config selects the Codex ACP adapter executable and optional overrides.
type Config struct {
	Environment harness.EnvironmentConfig
	// Binary is the `codex-acp` executable.
	Binary string
	// CLIBinary optionally overrides the underlying `codex` executable via
	// CODEX_PATH. Empty uses the @openai/codex binary bundled with codex-acp.
	CLIBinary string
	// Home is an optional CODEX_HOME override. Empty uses the host account's
	// native Codex home (~/.codex or ambient CODEX_HOME).
	Home string
	// WorktreeRoot permits managed task checkouts under it.
	WorktreeRoot string
	// AllowedWorkdirs are additional host-validated enrolled directories allowed
	// for direct folder-workspace launches and sibling folders.
	AllowedWorkdirs []string
	Model           string
	ExpectedVersion string
	PermissionMode  PermissionMode
	// AllowHostAuth permits CredentialCodexHost launches using the host
	// account's native login (or cached login in Home when overridden).
	AllowHostAuth bool
	// RegistryURLs are HTTPS endpoints checked before launches.
	RegistryURLs []string
	// MCPProxy is the single runner-owned loopback MCP reverse proxy shared
	// with the runner server so token rotation happens in-place with one hop.
	MCPProxy *mcpproxy.Proxy
}

// Adapter is the Codex ACP implementation of harness.Adapter.
type Adapter struct {
	cfg Config

	hostHomeLockOnce       sync.Once
	hostHomeLock           *acp.HostHomeLock
	poolMu                 sync.Mutex
	poolClosed             bool
	pool                   *acp.SessionPool
	metaCache              acp.MetaCache
	hostAuthMu             sync.Mutex
	hostAuthCacheState     string
	hostAuthCacheSig       string
	hostAuthCacheAt        time.Time
	hostAuthCacheModels    []harness.Model
	hostAuthCacheModelsSig string
	hostAuthCacheModelsAt  time.Time
	allowedWorkdirsMu      sync.RWMutex
	allowedWorkdirsSet     bool
	allowedWorkdirs        []string
}

// SetAllowedWorkdirs updates the host-validated enrolled folder workdirs
// accepted by validateWorkdir without restarting the runner process.
func (a *Adapter) SetAllowedWorkdirs(dirs []string) {
	copied := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			copied = append(copied, trimmed)
		}
	}
	a.allowedWorkdirsMu.Lock()
	a.allowedWorkdirs = copied
	a.allowedWorkdirsSet = true
	a.allowedWorkdirsMu.Unlock()
}

func (a *Adapter) effectiveAllowedWorkdirs() []string {
	a.allowedWorkdirsMu.RLock()
	defer a.allowedWorkdirsMu.RUnlock()
	if a.allowedWorkdirsSet {
		return a.allowedWorkdirs
	}
	return a.cfg.AllowedWorkdirs
}

func (a *Adapter) ensurePool() (*acp.SessionPool, error) {
	a.poolMu.Lock()
	defer a.poolMu.Unlock()
	if a.poolClosed {
		return nil, acp.ErrPoolClosed
	}
	if a.pool != nil {
		return a.pool, nil
	}
	pool, err := acp.NewSessionPool(acp.PoolConfig{
		MCPProxy:       a.cfg.MCPProxy,
		EnableMCPProxy: a.cfg.MCPProxy == nil,
	})
	if err != nil {
		return nil, err
	}
	a.pool = pool
	return pool, nil
}

// ProbeSessionMeta returns cached pre-turn ACP configOptions and
// availableCommands for cwd (or empty string for global defaults), running a
// single short-lived probe on cache miss.
func (a *Adapter) ProbeSessionMeta(ctx context.Context, cwd string) (harness.SessionMeta, error) {
	if err := a.cfg.Environment.ValidateForWorktreeRoot(a.cfg.WorktreeRoot); err != nil {
		return harness.SessionMeta{}, err
	}
	if strings.TrimSpace(a.cfg.Home) != "" {
		if err := ensureIsolatedDir(a.cfg.Home); err != nil {
			return harness.SessionMeta{}, err
		}
	}
	cwd = strings.TrimSpace(cwd)
	if cwd != "" {
		if err := a.validateWorkdir(cwd); err != nil {
			return harness.SessionMeta{}, err
		}
		cwd = filepath.Clean(cwd)
	}
	authSig := ""
	if a.cfg.AllowHostAuth {
		authSig = hostAuthFileSignature(a.hostConfigDir())
	}
	return a.metaCache.GetOrProbe(ctx, cwd, authSig, func(probeCtx context.Context) (harness.SessionMeta, error) {
		scratchDir, err := os.MkdirTemp("", "railgrid-codex-meta-*")
		if err != nil {
			return harness.SessionMeta{}, fmt.Errorf("creating codex meta probe directory: %w", err)
		}
		defer func() { _ = os.RemoveAll(scratchDir) }()
		probeDir := cwd
		if probeDir == "" {
			probeDir = scratchDir
		}
		homeForProbe := scratchDir
		if a.cfg.AllowHostAuth {
			releaseHostHome, lockErr := a.acquireHostHome(probeCtx)
			if lockErr != nil {
				return harness.SessionMeta{}, lockErr
			}
			defer releaseHostHome()
			homeForProbe = a.cfg.Home
		}
		procHandle, err := a.startServer(probeCtx, probeDir, a.baseEnv(homeForProbe, scratchDir), nil)
		if err != nil {
			return harness.SessionMeta{}, err
		}
		defer func() { _ = procHandle.Stop() }()
		initResp, err := procHandle.Conn.Call(probeCtx, "initialize", acp.InitializeParams(clientCapabilities()), nil)
		if err != nil {
			return harness.SessionMeta{}, fmt.Errorf("probing Codex ACP handshake: %w", acp.WithStderr(err, procHandle.Stderr))
		}
		caps := acp.ParseCapabilities(initResp.Result)
		ceiling, _ := a.permissionMode()
		_, probedConfigOpts, probedCmds, err := a.probeSessionMetaFromConn(probeCtx, procHandle.Conn, caps, probeDir, string(ceiling), acp.DefaultPreviewCommandsWait)
		if err != nil {
			return harness.SessionMeta{}, err
		}
		return harness.SessionMeta{
			ConfigOptions:     probedConfigOpts,
			AvailableCommands: probedCmds,
		}, nil
	})
}

// OpenSession opens or attaches a logical Codex ACP session without executing
// a prompt turn. The backing process stays warm up to the pool's idle TTL /
// LRU cap and hibernates transparently afterwards.
func (a *Adapter) OpenSession(ctx context.Context, req harness.OpenSessionRequest) (harness.SessionInfo, error) {
	if err := a.cfg.Environment.ValidateForWorktreeRoot(a.cfg.WorktreeRoot); err != nil {
		return harness.SessionInfo{}, err
	}
	if strings.TrimSpace(a.cfg.Home) != "" {
		if err := ensureIsolatedDir(a.cfg.Home); err != nil {
			return harness.SessionInfo{}, err
		}
	}
	if err := a.validateWorkdir(req.Workdir); err != nil {
		return harness.SessionInfo{}, err
	}
	for _, dir := range req.AdditionalDirs {
		if err := a.validateWorkdir(dir); err != nil {
			return harness.SessionInfo{}, fmt.Errorf("additional directory %q rejected: %w", dir, err)
		}
	}
	secrets := acp.MCPSecrets(req.Credential.MCPServers)
	var githubEnv []string
	for _, variable := range req.Credential.Environment {
		switch variable.Name {
		case "GH_TOKEN", "GITHUB_TOKEN":
			githubEnv = append(githubEnv, variable.Name+"="+variable.Value)
			secrets = append(secrets, variable.Value)
		default:
			return harness.SessionInfo{}, errors.New("unsupported Codex credential environment variable")
		}
	}
	effectiveMode, err := a.effectivePermissionMode(harness.Launch{PermissionMode: req.PermissionMode})
	if err != nil {
		return harness.SessionInfo{}, err
	}
	targetHome, blocker, err := a.resolveLaunchAuth(req.Credential)
	if err != nil {
		return harness.SessionInfo{}, err
	}
	if blocker != "" {
		return harness.SessionInfo{}, errors.New(blocker)
	}
	if err := a.prepareEnvironment(ctx); err != nil {
		return harness.SessionInfo{}, err
	}
	codexConfigJSON, err := a.buildCodexConfigJSON(effectiveMode)
	if err != nil {
		return harness.SessionInfo{}, err
	}
	pool, err := a.ensurePool()
	if err != nil {
		return harness.SessionInfo{}, err
	}
	attachedMCP := harness.SelfGated(req.Credential.MCPServers)
	// Use a distinct scopeTag when OpenSession creates an unregistered
	// systemd-user scope so Run always creates and registers its own tracked unit.
	scopeTag := a.cfg.Environment.ProcessScope
	if scopeTag == "systemd-user" {
		scopeTag = "systemd-user-open"
	}
	processFingerprint := acp.SessionFingerprint(
		a.cfg.Binary,
		a.cfg.CLIBinary,
		scopeTag,
		fmt.Sprint(effectiveMode == PermissionBypass),
		targetHome,
		strings.Join(githubEnv, "\x00"),
		codexConfigJSON,
	)
	fingerprint := acp.SessionFingerprint(
		req.Workdir,
		strings.Join(req.AdditionalDirs, "\x00"),
		scopeTag,
		fmt.Sprint(effectiveMode == PermissionBypass),
		targetHome,
		strings.Join(githubEnv, "\x00"),
		req.SystemPrompt,
		acp.MCPServerNames(attachedMCP),
	)
	spec := acp.SessionSpec{
		PrepareProcess: func() (acp.ProcessSpec, error) {
			scratchDir, err := os.MkdirTemp("", "railgrid-codex-launch-*")
			if err != nil {
				return acp.ProcessSpec{}, fmt.Errorf("creating codex launch scratch directory: %w", err)
			}
			baseEnv := a.baseEnv(targetHome, scratchDir)
			overrides := make([]string, 0, len(githubEnv)+2)
			overrides = append(overrides, githubEnv...)
			overrides = append(overrides, "CODEX_CONFIG="+codexConfigJSON)
			if mode := a.acpAgentModeFor(effectiveMode); mode != "" {
				overrides = append(overrides, "INITIAL_AGENT_MODE="+mode)
			}
			env := acp.OverrideEnv(baseEnv, overrides)
			procSpec := acp.ProcessSpec{
				Label:       "codex ACP",
				Binary:      a.cfg.Binary,
				Env:         env,
				Workdir:     req.Workdir,
				StopGrace:   processStopGrace,
				StopTimeout: processStopTimeout,
				KillGroup:   killProcessGroup,
				OnStop:      func() { _ = os.RemoveAll(scratchDir) },
			}
			if a.cfg.Environment.ProcessScope == "systemd-user" {
				scope, err := newUserSystemdScope(env)
				if err != nil {
					_ = os.RemoveAll(scratchDir)
					return acp.ProcessSpec{}, err
				}
				procSpec.BuildCommand = func() (*exec.Cmd, error) {
					return scope.command(a.cfg.Binary, nil, env), nil
				}
				procSpec.OnStarted = func() { scope.started = true }
				procSpec.StopScope = scope.stop
			}
			return procSpec, nil
		},
		ColdStartLock:      a.acquireHostHome,
		ClientCapabilities: clientCapabilities(),
		SessionID:          req.SessionID,
		Cwd:                req.Workdir,
		AdditionalDirs:     req.AdditionalDirs,
		SystemPrompt:       req.SystemPrompt,
		MCPServers:         attachedMCP,
		Secrets:            secrets,
		Fingerprint:        fingerprint,
		ProcessFingerprint: processFingerprint,
		SupportsMultiplex:  false,
	}
	info, err := pool.OpenOrAttach(ctx, req.SessionID, spec, req.DesiredConfigOptions, string(effectiveMode), acp.DefaultPreviewCommandsWait, secrets)
	if err != nil {
		_, err = acp.RedactResult(harness.Result{}, err, secrets)
		return info, err
	}
	if req.Workdir != "" && req.SystemPrompt == "" && len(req.Credential.Environment) == 0 && len(req.Credential.MCPServers) == 0 && len(req.AdditionalDirs) == 0 {
		if edgeCeiling, cErr := a.permissionMode(); cErr == nil && effectiveMode == edgeCeiling && len(req.DesiredConfigOptions) == 0 {
			authSig := ""
			if a.cfg.AllowHostAuth {
				authSig = hostAuthFileSignature(a.hostConfigDir())
			}
			a.metaCache.Put(req.Workdir, authSig, harness.SessionMeta{
				ConfigOptions:     info.ConfigOptions,
				AvailableCommands: info.AvailableCommands,
			})
		}
	}
	return info, nil
}

// Close shuts down all pooled ACP processes (and any adapter-owned MCP proxy).
func (a *Adapter) Close() error {
	a.poolMu.Lock()
	a.poolClosed = true
	pool := a.pool
	a.pool = nil
	a.poolMu.Unlock()
	a.metaCache.Close()
	if pool == nil {
		return nil
	}
	return pool.Close()
}

// EvictWorkdir stops and removes any pooled ACP session bound to workdir.
func (a *Adapter) EvictWorkdir(workdir string) error {
	a.metaCache.Evict(workdir)
	a.poolMu.Lock()
	pool := a.pool
	a.poolMu.Unlock()
	if pool == nil {
		return nil
	}
	return pool.EvictWorkdir(workdir)
}

// SetSessionConfig applies a live configuration option update to an idle pooled
// Codex session, enforcing the edge's permission ceiling generically.
func (a *Adapter) SetSessionConfig(ctx context.Context, sessionID, configID, value string) ([]harness.ConfigOption, error) {
	configID = strings.TrimSpace(configID)
	value = strings.TrimSpace(value)
	a.poolMu.Lock()
	closed := a.poolClosed
	pool := a.pool
	a.poolMu.Unlock()
	if closed {
		return nil, acp.ErrPoolClosed
	}
	if pool == nil {
		return nil, harness.ErrSessionNotFound
	}
	ceiling, _ := a.permissionMode()
	if err := pool.ValidateLiveConfigUpdate(sessionID, configID, value, string(ceiling)); err != nil {
		return nil, err
	}
	if strings.EqualFold(configID, "reasoning_effort") && value != "" {
		if err := harness.ValidateReasoningEffort(HarnessName, value); err != nil {
			return nil, err
		}
	}
	updated, err := pool.SetConfigOption(ctx, sessionID, configID, value)
	if err != nil {
		return nil, err
	}
	return acp.FilterConfigOptions(acp.NonModelConfigOptions(updated), string(ceiling)), nil
}

// CloseSession stops and removes an idle pooled Codex session for sessionID.
func (a *Adapter) CloseSession(sessionID string) error {
	a.poolMu.Lock()
	closed := a.poolClosed
	pool := a.pool
	a.poolMu.Unlock()
	if closed {
		return acp.ErrPoolClosed
	}
	if pool == nil {
		return harness.ErrSessionNotFound
	}
	return pool.EvictIdle(strings.TrimSpace(sessionID))
}

func (a *Adapter) ensureHostHomeLock() *acp.HostHomeLock {
	a.hostHomeLockOnce.Do(func() {
		if a.hostHomeLock == nil {
			a.hostHomeLock = &acp.HostHomeLock{}
		}
	})
	return a.hostHomeLock
}

func (a *Adapter) acquireHostHome(ctx context.Context) (func(), error) {
	return a.ensureHostHomeLock().Acquire(ctx)
}

var (
	_ harness.Adapter            = (*Adapter)(nil)
	_ harness.HostAuthProber     = (*Adapter)(nil)
	_ harness.ModelCatalogProber = (*Adapter)(nil)
	_ harness.SteerCapable       = (*Adapter)(nil)
	_ harness.WorkdirEvictor     = (*Adapter)(nil)
	_ harness.SessionController  = (*Adapter)(nil)
	_ harness.SessionMetaProber  = (*Adapter)(nil)
	_ io.Closer                  = (*Adapter)(nil)
)

// SupportsSteer reports that Codex ACP accepts mid-turn steering via the
// _session/steering extension.
func (*Adapter) SupportsSteer() bool { return true }

// New constructs a Codex ACP harness adapter without starting a process.
func New(cfg Config) harness.Adapter {
	if strings.TrimSpace(cfg.Binary) == "" {
		cfg.Binary = defaultBinary
	}
	cfg.Binary = harness.ResolveBinary(cfg.Binary)
	if trimmed := strings.TrimSpace(cfg.CLIBinary); trimmed != "" {
		cfg.CLIBinary = harness.ResolveBinary(trimmed)
	}
	cfg.ExpectedVersion = strings.TrimSpace(cfg.ExpectedVersion)
	return &Adapter{cfg: cfg, hostHomeLock: &acp.HostHomeLock{}}
}

// RecoverProcessCleanup retries cleanup of a previously saved systemd scope.
func (a *Adapter) RecoverProcessCleanup(ctx context.Context, reference string) (bool, error) {
	if a.cfg.Environment.ProcessScope != "systemd-user" {
		return false, errors.New("codex systemd scope recovery is not enabled")
	}
	return recoverUserSystemdScope(ctx, reference)
}

// Probe checks the codex-acp binary, its version, ACP initialize handshake,
// model catalog (via session/options), and host-auth status when enabled.
func (a *Adapter) Probe(ctx context.Context) (harness.Info, error) {
	info := harness.Info{Name: HarnessName, HostAuth: hostAuthDisabled}
	if err := a.cfg.Environment.ValidateForWorktreeRoot(a.cfg.WorktreeRoot); err != nil {
		return info, err
	}
	if strings.TrimSpace(a.cfg.Home) != "" {
		if err := ensureIsolatedDir(a.cfg.Home); err != nil {
			return info, err
		}
	}
	info.SandboxMode = a.sandboxMode()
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

	probeDir, err := os.MkdirTemp("", "railgrid-codex-probe-*")
	if err != nil {
		return info, fmt.Errorf("creating codex probe directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(probeDir) }()

	homeForProbe := probeDir
	if a.cfg.AllowHostAuth {
		releaseHostHome, lockErr := a.acquireHostHome(ctx)
		if lockErr != nil {
			return info, lockErr
		}
		defer releaseHostHome()
		homeForProbe = a.cfg.Home
	}
	env := a.baseEnv(homeForProbe, "")
	procHandle, err := a.startServer(ctx, probeDir, env, nil)
	if err != nil {
		return info, err
	}
	defer func() { _ = procHandle.Stop() }()

	initResp, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(clientCapabilities()), nil)
	if err != nil {
		return info, fmt.Errorf("probing Codex ACP handshake: %w", acp.WithStderr(err, procHandle.Stderr))
	}
	caps := acp.ParseCapabilities(initResp.Result)
	ceiling, _ := a.permissionMode()
	models, probedConfigOpts, probedCmds, _ := a.probeSessionMetaFromConn(ctx, procHandle.Conn, caps, probeDir, string(ceiling), acp.DefaultPreviewCommandsWait)
	info.Models = harness.CloneModels(models)
	info.ConfigOptions = probedConfigOpts
	info.AvailableCommands = probedCmds

	if a.cfg.AllowHostAuth {
		sig := hostAuthFileSignature(a.hostConfigDir())
		if state, definitive := a.probeHostAuth(ctx, procHandle.Conn); definitive {
			info.HostAuth = state
			a.hostAuthMu.Lock()
			a.hostAuthCacheState = state
			a.hostAuthCacheSig = sig
			a.hostAuthCacheAt = time.Now()
			a.hostAuthCacheModels = harness.CloneModels(models)
			a.hostAuthCacheModelsSig = sig
			a.hostAuthCacheModelsAt = time.Now()
			a.hostAuthMu.Unlock()
		} else {
			info.HostAuth = hostAuthLoginRequired
		}
	}
	info.Ready = len(info.Reasons) == 0
	return info, nil
}

func (a *Adapter) probeVersion(ctx context.Context) (string, error) {
	probeDir, err := os.MkdirTemp("", "railgrid-codex-version-*")
	if err != nil {
		return "", fmt.Errorf("creating codex version probe directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(probeDir) }()
	cmd := exec.CommandContext(ctx, a.cfg.Binary, "--version") //nolint:gosec // operator-configured binary
	cmd.Env = a.baseEnv(probeDir, "")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("running Codex ACP version probe: %w: %s", err, acp.TrimOutput(output))
	}
	match := versionPattern.FindSubmatch(output)
	if len(match) != 2 {
		return "", fmt.Errorf("parsing Codex ACP version from %q", acp.TrimOutput(output))
	}
	return string(match[1]), nil
}

// ProbeHostAuth refreshes the host-managed authentication state without making
// a model call.
func (a *Adapter) ProbeHostAuth(ctx context.Context) string {
	if !a.cfg.AllowHostAuth {
		return hostAuthDisabled
	}
	sig := hostAuthFileSignature(a.hostConfigDir())
	a.hostAuthMu.Lock()
	if a.hostAuthCacheState != "" && a.hostAuthCacheSig == sig && time.Since(a.hostAuthCacheAt) < hostAuthCacheTTL {
		cached := a.hostAuthCacheState
		a.hostAuthMu.Unlock()
		return cached
	}
	a.hostAuthMu.Unlock()

	releaseHostHome, lockErr := a.acquireHostHome(ctx)
	if lockErr != nil {
		return a.cachedOrIndeterminateHostAuthState(sig)
	}
	defer releaseHostHome()

	// Re-check cache after acquiring the lock (double-checked locking).
	sig = hostAuthFileSignature(a.hostConfigDir())
	a.hostAuthMu.Lock()
	if a.hostAuthCacheState != "" && a.hostAuthCacheSig == sig && time.Since(a.hostAuthCacheAt) < hostAuthCacheTTL {
		cached := a.hostAuthCacheState
		a.hostAuthMu.Unlock()
		return cached
	}
	a.hostAuthMu.Unlock()

	state, definitive := "", false
	if probeDir, err := os.MkdirTemp("", "railgrid-codex-auth-probe-*"); err == nil {
		defer func() { _ = os.RemoveAll(probeDir) }()
		env := a.baseEnv(a.cfg.Home, "")
		if procHandle, err := a.startServer(ctx, probeDir, env, nil); err == nil {
			func() {
				defer func() { _ = procHandle.Stop() }()
				if _, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(clientCapabilities()), nil); err == nil {
					state, definitive = a.probeHostAuth(ctx, procHandle.Conn)
				}
			}()
		}
	}

	if definitive && ctx.Err() == nil {
		sigAfter := hostAuthFileSignature(a.hostConfigDir())
		a.hostAuthMu.Lock()
		prevSig := a.hostAuthCacheSig
		a.hostAuthCacheState = state
		a.hostAuthCacheSig = sigAfter
		a.hostAuthCacheAt = time.Now()
		if state != hostAuthReady || sigAfter != prevSig {
			a.hostAuthCacheModels = nil
			a.hostAuthCacheModelsSig = ""
			a.hostAuthCacheModelsAt = time.Time{}
		}
		a.hostAuthMu.Unlock()
		return state
	}
	return a.fallbackHostAuthState(sig)
}

func (a *Adapter) cachedOrIndeterminateHostAuthState(sig string) string {
	a.hostAuthMu.Lock()
	defer a.hostAuthMu.Unlock()
	if a.hostAuthCacheSig == sig {
		return a.hostAuthCacheState
	}
	return ""
}

func (a *Adapter) fallbackHostAuthState(sig string) string {
	a.hostAuthMu.Lock()
	cached := ""
	if a.hostAuthCacheSig == sig {
		cached = a.hostAuthCacheState
	} else {
		a.hostAuthCacheState = ""
		a.hostAuthCacheSig = ""
		a.hostAuthCacheAt = time.Time{}
		a.hostAuthCacheModels = nil
		a.hostAuthCacheModelsSig = ""
		a.hostAuthCacheModelsAt = time.Time{}
	}
	a.hostAuthMu.Unlock()
	if cached != "" {
		return cached
	}
	return hostAuthLoginRequired
}

// ProbeModels returns the normalized model families reported by codex-acp.
func (a *Adapter) ProbeModels(ctx context.Context) ([]harness.Model, error) {
	sig := hostAuthFileSignature(a.hostConfigDir())
	a.hostAuthMu.Lock()
	if a.hostAuthCacheState == hostAuthReady && a.hostAuthCacheModelsSig == sig && !a.hostAuthCacheModelsAt.IsZero() && time.Since(a.hostAuthCacheModelsAt) < modelCatalogCacheTTL && len(a.hostAuthCacheModels) > 0 {
		cached := harness.CloneModels(a.hostAuthCacheModels)
		a.hostAuthMu.Unlock()
		return cached, nil
	}
	a.hostAuthMu.Unlock()

	if a.cfg.AllowHostAuth {
		releaseHostHome, lockErr := a.acquireHostHome(ctx)
		if lockErr != nil {
			return nil, lockErr
		}
		defer releaseHostHome()

		// Re-check cache after acquiring the lock (double-checked locking).
		sig = hostAuthFileSignature(a.hostConfigDir())
		a.hostAuthMu.Lock()
		if a.hostAuthCacheState == hostAuthReady && a.hostAuthCacheModelsSig == sig && !a.hostAuthCacheModelsAt.IsZero() && time.Since(a.hostAuthCacheModelsAt) < modelCatalogCacheTTL && len(a.hostAuthCacheModels) > 0 {
			cached := harness.CloneModels(a.hostAuthCacheModels)
			a.hostAuthMu.Unlock()
			return cached, nil
		}
		a.hostAuthMu.Unlock()
	}

	probeDir, err := os.MkdirTemp("", "railgrid-codex-models-*")
	if err != nil {
		return nil, fmt.Errorf("creating codex model probe directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(probeDir) }()
	homeForProbe := probeDir
	if a.cfg.AllowHostAuth {
		homeForProbe = a.cfg.Home
	}
	env := a.baseEnv(homeForProbe, "")
	procHandle, err := a.startServer(ctx, probeDir, env, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = procHandle.Stop() }()
	if _, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(clientCapabilities()), nil); err != nil {
		return nil, err
	}
	models, err := a.probeModelsFromConn(ctx, procHandle.Conn, probeDir)
	if err != nil {
		return nil, err
	}
	if len(models) == 0 {
		return nil, errors.New("codex session/options returned no models")
	}
	if ctx.Err() == nil {
		sigAfter := hostAuthFileSignature(a.hostConfigDir())
		a.hostAuthMu.Lock()
		if a.hostAuthCacheState == hostAuthReady {
			a.hostAuthCacheModels = harness.CloneModels(models)
			a.hostAuthCacheModelsSig = sigAfter
			a.hostAuthCacheModelsAt = time.Now()
		}
		a.hostAuthMu.Unlock()
	}
	return models, nil
}

func (a *Adapter) probeHostAuth(ctx context.Context, conn *acp.Conn) (string, bool) {
	state, definitive, _ := acp.ProbeAuthStatus(ctx, conn)
	if definitive {
		if state == acp.AuthStateAuthenticated {
			return hostAuthReady, true
		}
		return hostAuthLoginRequired, true
	}
	return "", false
}

func (a *Adapter) probeSessionMetaFromConn(ctx context.Context, conn *acp.Conn, caps acp.Capabilities, cwd, ceiling string, graceWait time.Duration) ([]harness.Model, []harness.ConfigOption, []harness.AvailableCommand, error) {
	raw, cmds, err := acp.ProbeSessionMetaFromConn(ctx, conn, caps, cwd, nil, graceWait)
	if err != nil {
		return nil, nil, nil, err
	}
	opts := acp.FilterConfigOptions(acp.NonModelConfigOptions(acp.ExtractConfigOptions(raw)), ceiling)
	normCmds := acp.NormalizeAvailableCommands(cmds, acp.MaxPreviewAvailableCommands, nil)
	return parseCodexModels(raw), opts, normCmds, nil
}

func (a *Adapter) probeModelsFromConn(ctx context.Context, conn *acp.Conn, cwd string) ([]harness.Model, error) {
	models, _, _, err := a.probeSessionMetaFromConn(ctx, conn, acp.Capabilities{SessionOptions: true}, cwd, string(a.cfg.PermissionMode), 0)
	return models, err
}

// Run executes one ACP turn via `codex-acp`.
func (a *Adapter) Run(ctx context.Context, launch harness.Launch, emit harness.Emit) (result harness.Result, err error) {
	secrets := acp.MCPSecrets(launch.Credential.MCPServers)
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
		emit = acp.RedactingEmit(emit, secrets)
		launch.Permissions = acp.RedactingPermissionAsker(launch.Permissions, secrets)
		launch.Elicitations = acp.RedactingElicitationAsker(launch.Elicitations, secrets)
		defer func() { result, err = acp.RedactResult(result, err, secrets) }()
	}

	// Codex app-server asks before commands and file changes, never before MCP
	// tool calls, so only self-gated servers are attached.
	attachedMCP := harness.SelfGated(launch.Credential.MCPServers)
	if err := a.cfg.Environment.ValidateForWorktreeRoot(a.cfg.WorktreeRoot); err != nil {
		return result, err
	}
	if strings.TrimSpace(a.cfg.Home) != "" {
		if err := ensureIsolatedDir(a.cfg.Home); err != nil {
			return result, err
		}
	}
	if err := validateLaunch(launch); err != nil {
		return result, err
	}
	if _, err := a.effectivePermissionMode(launch); err != nil {
		return result, err
	}
	if err := a.validateWorkdir(launch.Workdir); err != nil {
		return result, err
	}
	for _, dir := range launch.AdditionalDirs {
		if err := a.validateWorkdir(dir); err != nil {
			return result, fmt.Errorf("additional directory %q rejected: %w", dir, err)
		}
	}
	if launch.InputDir != "" {
		if err := a.validateWorkdir(launch.InputDir); err != nil {
			return result, fmt.Errorf("input directory %q rejected: %w", launch.InputDir, err)
		}
	}

	targetHome, blocker, err := a.resolveLaunchAuth(launch.Credential)
	if err != nil {
		return result, err
	}
	if blocker != "" {
		if emit != nil {
			_ = emit(harness.Event{Type: "auth_failure", SessionID: launch.SessionID, Message: blocker})
		}
		phase := "needs_input"
		if launch.Credential.Kind == harness.CredentialCodexHost && !a.cfg.AllowHostAuth {
			phase = "failed"
		}
		return harness.Result{Phase: phase, SessionID: launch.SessionID, Blocker: blocker}, nil
	}
	if err := a.prepareEnvironment(ctx); err != nil {
		return result, err
	}

	effectiveMode, err := a.effectivePermissionMode(launch)
	if err != nil {
		return result, err
	}
	codexConfigJSON, err := a.buildCodexConfigJSON(effectiveMode)
	if err != nil {
		return result, err
	}

	pool, err := a.ensurePool()
	if err != nil {
		return result, err
	}

	expandedSecrets := acp.ExpandSecrets(secrets)
	state := &acp.RunState{
		ShortName:               "codex",
		DisplayName:             "Codex",
		MsgIDPrefix:             "codex",
		HostAuthHint:            "Codex host login expired or missing; sign in with `codex login` on this edge",
		Emit:                    emit,
		SessionID:               launch.SessionID,
		AttemptID:               launch.AttemptID,
		Permissions:             launch.Permissions,
		Elicitations:            launch.Elicitations,
		PermissionCeiling:       string(effectiveMode),
		EffectivePermissionMode: string(effectiveMode),
		MCPPolicy:               acp.NewMCPToolPolicy(attachedMCP),
		Ctx:                     ctx,
		HostAuth:                launch.Credential.Kind == harness.CredentialCodexHost,
		Secrets:                 expandedSecrets,
	}

	ephemeral := launch.Ephemeral || (a.cfg.Environment.ProcessScope == "systemd-user" && launch.RegisterProcessScope != nil)
	scopeTag := "unscoped"
	if a.cfg.Environment.ProcessScope == "systemd-user" {
		scopeTag = "systemd-user"
	}
	processFingerprint := acp.SessionFingerprint(
		a.cfg.Binary,
		a.cfg.CLIBinary,
		a.cfg.Environment.ProcessScope,
		scopeTag,
		fmt.Sprint(effectiveMode == PermissionBypass),
		targetHome,
		strings.Join(githubEnv, "\x00"),
		codexConfigJSON,
	)
	fingerprint := acp.SessionFingerprint(
		launch.Workdir,
		strings.Join(launch.AdditionalDirs, "\x00"),
		a.cfg.Environment.ProcessScope,
		scopeTag,
		fmt.Sprint(effectiveMode == PermissionBypass),
		targetHome,
		strings.Join(githubEnv, "\x00"),
		launch.SystemPrompt,
		acp.MCPServerNames(attachedMCP),
	)

	return acp.RunTurn(ctx, acp.TurnSpec{
		Pool:       pool,
		SessionKey: launch.SessionID,
		Session: acp.SessionSpec{
			PrepareProcess: func() (acp.ProcessSpec, error) {
				scratchDir, err := os.MkdirTemp("", "railgrid-codex-launch-*")
				if err != nil {
					return acp.ProcessSpec{}, fmt.Errorf("creating codex launch scratch directory: %w", err)
				}
				baseEnv := a.baseEnv(targetHome, scratchDir)
				overrides := make([]string, 0, len(githubEnv)+2)
				overrides = append(overrides, githubEnv...)
				overrides = append(overrides, "CODEX_CONFIG="+codexConfigJSON)
				if mode := a.acpAgentModeFor(effectiveMode); mode != "" {
					overrides = append(overrides, "INITIAL_AGENT_MODE="+mode)
				}
				env := acp.OverrideEnv(baseEnv, overrides)
				spec := acp.ProcessSpec{
					Label:       "codex ACP",
					Binary:      a.cfg.Binary,
					Env:         env,
					Workdir:     launch.Workdir,
					StopGrace:   processStopGrace,
					StopTimeout: processStopTimeout,
					KillGroup:   killProcessGroup,
					OnStop:      func() { _ = os.RemoveAll(scratchDir) },
				}
				if a.cfg.Environment.ProcessScope == "systemd-user" {
					scope, err := newUserSystemdScope(env)
					if err != nil {
						_ = os.RemoveAll(scratchDir)
						return acp.ProcessSpec{}, err
					}
					if launch.RegisterProcessScope != nil {
						if err := launch.RegisterProcessScope(scope.unit); err != nil {
							_ = os.RemoveAll(scratchDir)
							return acp.ProcessSpec{}, err
						}
					}
					spec.BuildCommand = func() (*exec.Cmd, error) {
						return scope.command(a.cfg.Binary, nil, env), nil
					}
					spec.OnStarted = func() { scope.started = true }
					spec.StopScope = scope.stop
				}
				return spec, nil
			},
			ColdStartLock:      a.acquireHostHome,
			ClientCapabilities: clientCapabilities(),
			SessionID:          launch.SessionID,
			Cwd:                launch.Workdir,
			AdditionalDirs:     launch.AdditionalDirs,
			SystemPrompt:       launch.SystemPrompt,
			MCPServers:         attachedMCP,
			Secrets:            secrets,
			Fingerprint:        fingerprint,
			ProcessFingerprint: processFingerprint,
			SupportsMultiplex:  false,
		},
		State:               state,
		Ephemeral:           ephemeral,
		RawInstructions:     launch.Instructions,
		InputFiles:          launch.InputFiles,
		OnMCPProxyKey:       launch.OnMCPProxyKey,
		Steer:               launch.Steer,
		SteerMode:           acp.SteerExtension,
		SessionReadyMessage: "Codex session ready",
		Configure: func(ctx context.Context, h *acp.SessionHandle, _ bool, handle func(acp.WireMessage) error) error {
			if !acp.HasConfigOptionKey(launch.DesiredConfigOptions, "mode") {
				switch effectiveMode {
				case PermissionPlan:
					if h.SupportsMode("plan") {
						if _, _, err := h.SetConfigOptionIfChanged(ctx, "mode", "plan", handle); err != nil && !acp.IsRPCMethodNotFound(err) {
							return err
						}
					}
				case PermissionBypass:
					if mode := a.acpAgentModeFor(effectiveMode); mode != "" {
						if _, _, err := h.SetConfigOptionIfChanged(ctx, "mode", mode, handle); err != nil && !acp.IsRPCMethodNotFound(err) {
							return err
						}
					}
				case PermissionDefault, PermissionAcceptEdits:
					if strings.EqualFold(h.CurrentMode(), "plan") {
						if h.SupportsMode("default") {
							if _, _, err := h.SetConfigOptionIfChanged(ctx, "mode", "default", handle); err != nil && !acp.IsRPCMethodNotFound(err) {
								return err
							}
						} else if h.SupportsMode("code") {
							if _, _, err := h.SetConfigOptionIfChanged(ctx, "mode", "code", handle); err != nil && !acp.IsRPCMethodNotFound(err) {
								return err
							}
						}
					}
				}
			}
			if err := h.ApplyDesiredConfigOptions(ctx, launch.DesiredConfigOptions, string(effectiveMode), handle); err != nil {
				return err
			}
			if model := a.model(launch); model != "" {
				if _, _, err := h.SetConfigOptionIfChanged(ctx, "model", model, handle); err != nil {
					return err
				}
			}
			if effort := strings.TrimSpace(launch.ReasoningEffort); effort != "" {
				effortOptionID, err := validateEffortFromOptions(h.ConfigOptions(), effort)
				if err != nil {
					return err
				}
				if _, _, err := h.SetConfigOptionIfChanged(ctx, effortOptionID, effort, handle); err != nil {
					return err
				}
			}
			return nil
		},
	})
}

func (a *Adapter) resolveLaunchAuth(cred harness.Credential) (home string, blocker string, err error) {
	switch cred.Kind {
	case harness.CredentialCodexHost:
		if !a.cfg.AllowHostAuth {
			return "", "host-authenticated Codex is not enabled on this edge", nil
		}
		if strings.TrimSpace(cred.Value) != "" {
			return "", "", errors.New("codex-host credential must not carry a secret value")
		}
		return a.cfg.Home, "", nil
	default:
		if cred.Empty() {
			return "", "Codex authentication was not supplied with this attempt", nil
		}
		return "", fmt.Sprintf("Codex authentication requires a %s credential", harness.CredentialCodexHost), nil
	}
}

func (a *Adapter) buildCodexConfigJSON(mode PermissionMode) (string, error) {
	approvalPolicy := "on-request"
	if mode == PermissionBypass {
		approvalPolicy = "never"
	}
	cfg := map[string]any{
		"features": map[string]any{
			"default_mode_request_user_input": true,
		},
		"suppress_unstable_features_warning": true,
		"approval_policy":                    approvalPolicy,
		"sandbox_mode":                       a.sandboxMode(),
		"shell_environment_policy": map[string]any{
			"inherit":                 "all",
			"ignore_default_excludes": true,
		},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("encoding CODEX_CONFIG: %w", err)
	}
	return string(data), nil
}

func (a *Adapter) startServer(ctx context.Context, workdir string, env []string, registerScope func(string) error) (*acp.Process, error) {
	spec := acp.ProcessSpec{
		Label:       "codex ACP",
		Binary:      a.cfg.Binary,
		Env:         env,
		Workdir:     workdir,
		StopGrace:   processStopGrace,
		StopTimeout: processStopTimeout,
		KillGroup:   killProcessGroup,
	}
	if a.cfg.Environment.ProcessScope == "systemd-user" {
		scope, err := newUserSystemdScope(env)
		if err != nil {
			return nil, err
		}
		if registerScope != nil {
			if err := registerScope(scope.unit); err != nil {
				return nil, err
			}
		}
		spec.BuildCommand = func() (*exec.Cmd, error) {
			return scope.command(a.cfg.Binary, nil, env), nil
		}
		spec.OnStarted = func() { scope.started = true }
		spec.StopScope = scope.stop
	}
	return acp.StartProcess(ctx, spec)
}

func clientCapabilities() map[string]any {
	return map[string]any{
		"elicitation": map[string]any{
			"form": map[string]any{},
		},
		"subagents": map[string]any{},
		"plan":      map[string]any{},
	}
}

func (a *Adapter) acpAgentModeFor(mode PermissionMode) string {
	if mode == PermissionBypass {
		return "agent-full-access"
	}
	return ""
}

func (a *Adapter) permissionMode() (PermissionMode, error) {
	mode, err := harness.ResolvePermissionMode("Codex", string(a.cfg.PermissionMode), "")
	return PermissionMode(mode), err
}

func (a *Adapter) effectivePermissionMode(launch harness.Launch) (PermissionMode, error) {
	mode, err := harness.ResolvePermissionMode("Codex", string(a.cfg.PermissionMode), launch.PermissionMode)
	return PermissionMode(mode), err
}

func (a *Adapter) sandboxMode() string {
	return "danger-full-access"
}

func (a *Adapter) model(launch harness.Launch) string {
	if strings.TrimSpace(launch.Model) != "" {
		return launch.Model
	}
	return a.cfg.Model
}

func validateEffortFromOptions(opts []acp.ConfigOption, effort string) (string, error) {
	effortOpt, found := acp.FindConfigOption(opts, "reasoning_effort", "thought_level")
	if !found {
		return "reasoning_effort", nil
	}
	optionID := effortOpt.ID
	if optionID == "" {
		optionID = "reasoning_effort"
	}
	if len(effortOpt.Options) == 0 {
		return optionID, nil
	}
	supported := make([]string, 0, len(effortOpt.Options))
	for _, o := range effortOpt.Options {
		if o.Value == effort {
			return optionID, nil
		}
		if o.Value != "" {
			supported = append(supported, o.Value)
		}
	}
	if len(supported) == 0 || slices.Contains(supported, effort) {
		return optionID, nil
	}
	return optionID, fmt.Errorf("reasoningEffort %q is not supported by Codex model (supported: %s)", effort, strings.Join(supported, ", "))
}

// ensureIsolatedDir creates a 0700 directory for BYO-credential runs or an
// explicitly configured Home override. Native host homes are never inspected
// or restricted.
func ensureIsolatedDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return errors.New("codex isolated directory is required")
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("codex isolated directory must be absolute: %q", dir)
	}
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("codex isolated directory must not be a symlink: %q", dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect codex isolated directory: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating codex isolated directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("protecting codex isolated directory: %w", err)
	}
	return nil
}

func (a *Adapter) hostConfigDir() string {
	if override := strings.TrimSpace(a.cfg.Home); override != "" {
		return override
	}
	if envDir := strings.TrimSpace(os.Getenv("CODEX_HOME")); envDir != "" {
		return envDir
	}
	if h, err := os.UserHomeDir(); err == nil && strings.TrimSpace(h) != "" {
		return filepath.Join(h, ".codex")
	}
	return ""
}

func (a *Adapter) baseEnv(home, logDir string) []string {
	env := a.launchEnvForHome(home)
	env = append(env,
		"NO_BROWSER=1",
		"CODEX_ACP_PROMPT_SUGGESTIONS=false",
		"CODEX_ACP_APP_SERVER_CRASH_LIMIT=0",
		`CODEX_CONFIG={"suppress_unstable_features_warning":true}`,
	)
	if strings.TrimSpace(a.cfg.CLIBinary) != "" {
		env = append(env, "CODEX_PATH="+a.cfg.CLIBinary)
	}
	if logDir != "" {
		env = append(env, "APP_SERVER_LOGS="+logDir)
	}
	return env
}

func safeHostEnv(home string) []string {
	var extra []string
	blocked := blockedHostEnvKeyForHost
	if strings.TrimSpace(home) != "" {
		blocked = blockedHostEnvKey
		extra = append(extra, "CODEX_HOME="+home)
	}
	return harness.FilterHostEnv(os.Environ(), blocked, extra...)
}

func blockedHostEnvKey(key string) bool {
	if acp.IsRailgridInternalEnvKey(key) {
		return true
	}
	if key == "CODEX_HOME" || strings.HasPrefix(key, "CODEX_") || strings.HasPrefix(key, "OPENAI_") || key == "CHATGPT_API_KEY" {
		return true
	}
	if strings.HasPrefix(key, "ANTHROPIC_") || strings.HasPrefix(key, "CLAUDE_") {
		return true
	}
	return key == "INITIAL_AGENT_MODE" || key == "APP_SERVER_LOGS"
}

func blockedHostEnvKeyForHost(key string) bool {
	if key == "CODEX_HOME" {
		return false
	}
	return blockedHostEnvKey(key)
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

func hostAuthFileSignature(home string) string {
	path := filepath.Join(home, codexAuthFileName)
	info, err := os.Stat(path)
	if err != nil {
		return "0;"
	}
	return fmt.Sprintf("1:%d:%d;", info.Size(), info.ModTime().UnixNano())
}
