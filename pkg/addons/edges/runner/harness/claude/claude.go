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

// Package claude adapts Claude Code's official ACP adapter (`claude-agent-acp`)
// to the runner harness.
//
// Each Run launches an isolated `claude-agent-acp` process speaking ACP v1
// JSON-RPC 2.0 over stdin/stdout and stops the process group when the turn
// ends. Authentication uses the host account's native Claude Code login and
// config (~/.claude, or Config.Home when explicitly overridden), refused only
// when Config.AllowHostAuth is false.
package claude

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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
	HarnessName = "claude-code"

	defaultBinary        = "claude-agent-acp"
	droppedMCPServerName = "workspace"

	maxCredentialBytes = 64 << 10
	processStopGrace   = 750 * time.Millisecond
	processStopTimeout = 2 * time.Second
	hostAuthCacheTTL   = 60 * time.Second
)

// Host-managed auth states reported on harness.Info.HostAuth.
const (
	hostAuthDisabled      = "disabled"
	hostAuthLoginRequired = "login_required"
	hostAuthReady         = "ready"
)

var versionPattern = regexp.MustCompile(`([0-9]+\.[0-9]+\.[0-9]+)`) //nolint:gochecknoglobals

// PermissionMode names a Claude Code permission mode supported by the runner.
type PermissionMode string

const (
	// PermissionPlan runs in read-only planning mode, gating mutating tool
	// calls until the user approves execution.
	PermissionPlan PermissionMode = harness.PermissionModePlan
	// PermissionDefault prompts on edits and commands/tools.
	PermissionDefault PermissionMode = harness.PermissionModeDefault
	// PermissionAcceptEdits auto-approves file edits within the working
	// directory; anything else prompts via ACP session/request_permission or is
	// denied when unattended.
	PermissionAcceptEdits PermissionMode = harness.PermissionModeAcceptEdits
	// PermissionBypass approves every tool call. Suitable only when the edge
	// owner opted into bypassPermissions.
	PermissionBypass PermissionMode = harness.PermissionModeBypass
)

// Config selects the Claude Code ACP adapter executable and optional overrides.
type Config struct {
	Environment harness.EnvironmentConfig
	// Binary is the `claude-agent-acp` executable.
	Binary string
	// CLIBinary optionally overrides the underlying `claude` CLI via
	// CLAUDE_CODE_EXECUTABLE. Empty uses the CLI bundled beside claude-agent-acp.
	CLIBinary string
	// Home is an optional CLAUDE_CONFIG_DIR override. Empty uses the host
	// account's native Claude config directory (~/.claude or ambient
	// CLAUDE_CONFIG_DIR).
	Home string
	// WorktreeRoot is the managed checkout root; Launch.Workdir must sit under it
	// (or under AllowedWorkdirs) when configured.
	WorktreeRoot string
	// AllowedWorkdirs are additional host-validated enrolled directories allowed
	// for direct folder-workspace launches and sibling folders.
	AllowedWorkdirs []string
	// Model is selected via session/set_config_option when Launch.Model is empty.
	Model string
	// ExpectedVersion, when set, produces a readiness Reason on mismatch.
	ExpectedVersion string
	// PermissionMode is acceptEdits (default) or bypassPermissions.
	PermissionMode PermissionMode
	// AllowedTools are Claude Code tool patterns granted for the session, e.g.
	// "Bash(git *)".
	AllowedTools []string
	// AllowHostAuth permits CredentialClaudeHost launches using the host
	// account's native login (or cached login in Home when overridden).
	AllowHostAuth bool
	// MCPProxy is the single runner-owned loopback MCP reverse proxy shared
	// with the runner server so token rotation happens in-place with one hop.
	MCPProxy *mcpproxy.Proxy
}

// Adapter is the Claude Code ACP implementation of harness.Adapter.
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
		configDir, userHome := a.hostConfigDir()
		authSig = hostAuthFileSignature(configDir, userHome)
	}
	return a.metaCache.GetOrProbe(ctx, cwd, authSig, func(probeCtx context.Context) (harness.SessionMeta, error) {
		probeDir := cwd
		if probeDir == "" {
			d, err := os.MkdirTemp("", "railgrid-claude-meta-*")
			if err != nil {
				return harness.SessionMeta{}, fmt.Errorf("creating claude meta probe directory: %w", err)
			}
			probeDir = d
			defer func() { _ = os.RemoveAll(d) }()
		}
		homeForProbe := probeDir
		if a.cfg.AllowHostAuth {
			releaseHostHome, lockErr := a.acquireHostHome(probeCtx)
			if lockErr != nil {
				return harness.SessionMeta{}, lockErr
			}
			defer releaseHostHome()
			homeForProbe = a.cfg.Home
		} else if cwd != "" {
			d, err := os.MkdirTemp("", "railgrid-claude-meta-home-*")
			if err != nil {
				return harness.SessionMeta{}, fmt.Errorf("creating claude meta home directory: %w", err)
			}
			homeForProbe = d
			defer func() { _ = os.RemoveAll(d) }()
		}
		procHandle, err := a.startServer(probeCtx, probeDir, a.baseEnv(homeForProbe))
		if err != nil {
			return harness.SessionMeta{}, err
		}
		defer func() { _ = procHandle.Stop() }()
		initResp, err := procHandle.Conn.Call(probeCtx, "initialize", acp.InitializeParams(clientCapabilities()), nil)
		if err != nil {
			return harness.SessionMeta{}, fmt.Errorf("probing Claude Code ACP handshake: %w", acp.WithStderr(err, procHandle.Stderr))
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

// OpenSession opens or attaches a logical Claude Code ACP session without
// executing a prompt turn. The backing process stays warm up to the pool's
// idle TTL / LRU cap and hibernates transparently afterwards.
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
	mode, err := a.effectivePermissionMode(harness.Launch{PermissionMode: req.PermissionMode})
	if err != nil {
		return harness.SessionInfo{}, err
	}
	prep, blocker, err := a.prepareLaunchCredential(harness.Launch{Credential: req.Credential})
	if err != nil {
		return harness.SessionInfo{}, err
	}
	if blocker != "" {
		return harness.SessionInfo{}, errors.New(blocker)
	}
	pool, err := a.ensurePool()
	if err != nil {
		return harness.SessionInfo{}, err
	}
	attachedMCP := attachable(req.Credential.MCPServers)
	configuredTools := a.cfg.AllowedTools
	if mode == PermissionDefault {
		configuredTools = nil
	}
	allowedTools := buildAllowedTools(configuredTools, attachedMCP)
	env := acp.OverrideEnv(a.baseEnv(prep.home), prep.env)
	processFingerprint := acp.SessionFingerprint(
		a.cfg.Binary,
		a.cfg.CLIBinary,
		prep.home,
		strings.Join(prep.env, "\x00"),
	)
	fingerprint := acp.SessionFingerprint(
		req.Workdir,
		strings.Join(req.AdditionalDirs, "\x00"),
		fmt.Sprint(mode == PermissionBypass),
		fmt.Sprint(mode == PermissionDefault),
		strings.Join(allowedTools, "\x00"),
		prep.home,
		strings.Join(prep.env, "\x00"),
		req.SystemPrompt,
		acp.MCPServerNames(attachedMCP),
	)
	spec := acp.SessionSpec{
		Process: acp.ProcessSpec{
			Label:       "claude ACP",
			Binary:      a.cfg.Binary,
			Env:         env,
			Workdir:     req.Workdir,
			StopGrace:   processStopGrace,
			StopTimeout: processStopTimeout,
		},
		ColdStartLock:      a.acquireHostHome,
		ClientCapabilities: clientCapabilities(),
		SessionID:          req.SessionID,
		Cwd:                req.Workdir,
		AdditionalDirs:     req.AdditionalDirs,
		SystemPrompt:       req.SystemPrompt,
		Meta:               sessionMeta(mode, allowedTools, req.AdditionalDirs),
		MCPServers:         attachedMCP,
		Secrets:            prep.secrets,
		Fingerprint:        fingerprint,
		ProcessFingerprint: processFingerprint,
		SupportsMultiplex:  false,
	}
	info, err := pool.OpenOrAttach(ctx, req.SessionID, spec, req.DesiredConfigOptions, string(mode), acp.DefaultPreviewCommandsWait, prep.secrets)
	if err != nil {
		_, err = acp.RedactResult(harness.Result{}, err, prep.secrets)
		return info, err
	}
	if req.Workdir != "" && req.SystemPrompt == "" && len(req.Credential.Environment) == 0 && len(req.Credential.MCPServers) == 0 && len(req.AdditionalDirs) == 0 {
		if edgeCeiling, cErr := a.permissionMode(); cErr == nil && mode == edgeCeiling && len(req.DesiredConfigOptions) == 0 {
			authSig := ""
			if a.cfg.AllowHostAuth {
				configDir, userHome := a.hostConfigDir()
				authSig = hostAuthFileSignature(configDir, userHome)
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
// Claude Code session, enforcing the edge's permission ceiling generically.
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
	if strings.EqualFold(configID, "effort") && value != "" {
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

// CloseSession stops and removes an idle pooled Claude Code session for sessionID.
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

// SupportsSteer reports that Claude Code ACP accepts mid-turn steering via
// the _session/steering extension.
func (*Adapter) SupportsSteer() bool { return true }

// New constructs a Claude Code ACP harness adapter without starting a process.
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

// Probe checks the claude-agent-acp binary, its version, ACP initialize
// handshake, model catalog (via session/options), and host-auth status when enabled.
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
	if _, err := a.permissionMode(); err != nil {
		info.Reasons = append(info.Reasons, err.Error())
	}
	version, err := a.probeVersion(ctx)
	if err != nil {
		return info, err
	}
	info.Version = version
	if a.cfg.ExpectedVersion != "" && version != a.cfg.ExpectedVersion {
		info.Reasons = append(info.Reasons, fmt.Sprintf("expected Claude Code %s, found %s", a.cfg.ExpectedVersion, version))
	}

	probeDir, err := os.MkdirTemp("", "railgrid-claude-probe-*")
	if err != nil {
		return info, fmt.Errorf("creating claude probe directory: %w", err)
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
	env := a.baseEnv(homeForProbe)
	procHandle, err := a.startServer(ctx, probeDir, env)
	if err != nil {
		return info, err
	}
	defer func() { _ = procHandle.Stop() }()

	initResp, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(clientCapabilities()), nil)
	if err != nil {
		return info, fmt.Errorf("probing Claude Code ACP handshake: %w", acp.WithStderr(err, procHandle.Stderr))
	}
	caps := acp.ParseCapabilities(initResp.Result)
	ceiling, _ := a.permissionMode()
	models, probedConfigOpts, probedCmds, _ := a.probeSessionMetaFromConn(ctx, procHandle.Conn, caps, probeDir, string(ceiling), acp.DefaultPreviewCommandsWait)
	info.ConfigOptions = probedConfigOpts
	info.AvailableCommands = probedCmds
	probedLiveModels := len(models) > 0
	if !probedLiveModels {
		models = defaultClaudeModels()
	}
	info.Models = harness.CloneModels(models)

	if a.cfg.AllowHostAuth {
		configDir, userHome := a.hostConfigDir()
		sig := hostAuthFileSignature(configDir, userHome)
		if state, definitive := a.probeHostAuth(ctx, procHandle.Conn, env); definitive {
			info.HostAuth = state
			a.hostAuthMu.Lock()
			a.hostAuthCacheState = state
			a.hostAuthCacheSig = sig
			a.hostAuthCacheAt = time.Now()
			if probedLiveModels {
				a.hostAuthCacheModels = harness.CloneModels(models)
				a.hostAuthCacheModelsSig = sig
				a.hostAuthCacheModelsAt = time.Now()
			}
			a.hostAuthMu.Unlock()
		} else {
			info.HostAuth = hostAuthLoginRequired
		}
	}
	info.Ready = len(info.Reasons) == 0
	return info, nil
}

func (a *Adapter) probeVersion(ctx context.Context) (string, error) {
	probeDir, err := os.MkdirTemp("", "railgrid-claude-version-*")
	if err != nil {
		return "", fmt.Errorf("creating claude version probe directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(probeDir) }()
	cmd := exec.CommandContext(ctx, a.cfg.Binary, "--version") //nolint:gosec // operator-configured binary
	cmd.Env = a.baseEnv(probeDir)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("running Claude Code ACP version probe: %w: %s", err, acp.TrimOutput(output))
	}
	match := versionPattern.FindSubmatch(output)
	if len(match) != 2 {
		return "", fmt.Errorf("parsing Claude Code ACP version from %q", acp.TrimOutput(output))
	}
	return string(match[1]), nil
}

// ProbeHostAuth refreshes the host-managed authentication state locally
// (without spawning claude-agent-acp or making a model call).
func (a *Adapter) ProbeHostAuth(ctx context.Context) string {
	if !a.cfg.AllowHostAuth {
		return hostAuthDisabled
	}
	configDir, userHome := a.hostConfigDir()
	sig := hostAuthFileSignature(configDir, userHome)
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
	configDir, userHome = a.hostConfigDir()
	sig = hostAuthFileSignature(configDir, userHome)
	a.hostAuthMu.Lock()
	if a.hostAuthCacheState != "" && a.hostAuthCacheSig == sig && time.Since(a.hostAuthCacheAt) < hostAuthCacheTTL {
		cached := a.hostAuthCacheState
		a.hostAuthMu.Unlock()
		return cached
	}
	a.hostAuthMu.Unlock()

	state, definitive := a.probeHostAuthLocal(ctx)
	if definitive && ctx.Err() == nil {
		configDirAfter, userHomeAfter := a.hostConfigDir()
		sigAfter := hostAuthFileSignature(configDirAfter, userHomeAfter)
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

// ProbeModels returns the normalized model families available from Claude Code ACP.
// Once populated, cached models are reused until the credential file signature changes.
func (a *Adapter) ProbeModels(ctx context.Context) ([]harness.Model, error) {
	configDir, userHome := a.hostConfigDir()
	sig := hostAuthFileSignature(configDir, userHome)
	a.hostAuthMu.Lock()
	if a.hostAuthCacheState == hostAuthReady && a.hostAuthCacheModelsSig == sig && !a.hostAuthCacheModelsAt.IsZero() && len(a.hostAuthCacheModels) > 0 {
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
		configDir, userHome = a.hostConfigDir()
		sig = hostAuthFileSignature(configDir, userHome)
		a.hostAuthMu.Lock()
		if a.hostAuthCacheState == hostAuthReady && a.hostAuthCacheModelsSig == sig && !a.hostAuthCacheModelsAt.IsZero() && len(a.hostAuthCacheModels) > 0 {
			cached := harness.CloneModels(a.hostAuthCacheModels)
			a.hostAuthMu.Unlock()
			return cached, nil
		}
		a.hostAuthMu.Unlock()
	}

	probeDir, err := os.MkdirTemp("", "railgrid-claude-models-*")
	if err != nil {
		return nil, fmt.Errorf("creating claude model probe directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(probeDir) }()
	homeForProbe := probeDir
	if a.cfg.AllowHostAuth {
		homeForProbe = a.cfg.Home
	}
	env := a.baseEnv(homeForProbe)
	procHandle, err := a.startServer(ctx, probeDir, env)
	if err != nil {
		return nil, err
	}
	defer func() { _ = procHandle.Stop() }()
	if _, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(clientCapabilities()), nil); err != nil {
		return nil, err
	}
	models := a.probeModelsFromConn(ctx, procHandle.Conn, probeDir)
	if len(models) == 0 {
		return nil, errors.New("claude ACP model probe returned no models")
	}
	if ctx.Err() == nil {
		configDirAfter, userHomeAfter := a.hostConfigDir()
		sigAfter := hostAuthFileSignature(configDirAfter, userHomeAfter)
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

func (a *Adapter) probeHostAuth(ctx context.Context, conn *acp.Conn, env []string) (string, bool) {
	state, definitive, err := acp.ProbeAuthStatus(ctx, conn)
	if definitive {
		if state == acp.AuthStateAuthenticated {
			return hostAuthReady, true
		}
		return hostAuthLoginRequired, true
	}
	if acp.IsRPCMethodNotFound(err) {
		return a.probeHostAuthCLI(ctx, env)
	}
	return "", false
}

func (a *Adapter) probeHostAuthLocal(ctx context.Context) (string, bool) {
	env := a.baseEnv(a.cfg.Home)
	if state, definitive := a.probeHostAuthCLI(ctx, env); definitive {
		return state, true
	}
	configDir, userHome := a.hostConfigDir()
	return probeHostAuthCredentialFiles(configDir, userHome)
}

func (a *Adapter) probeHostAuthCLI(ctx context.Context, env []string) (string, bool) {
	cliBin := a.resolveClaudeCLIBinary()
	if cliBin == "" {
		return "", false
	}
	cmd := exec.CommandContext(ctx, cliBin, "auth", "status", "--json") //nolint:gosec // operator-configured binary
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cliErr := cmd.Run()
	var parsed struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if json.Unmarshal(stdout.Bytes(), &parsed) == nil && parsed.LoggedIn != nil {
		if *parsed.LoggedIn {
			return hostAuthReady, true
		}
		return hostAuthLoginRequired, true
	}
	combined := append(append([]byte(nil), stdout.Bytes()...), stderr.Bytes()...)
	if cliErr != nil && acp.IsAuthOutput(combined) {
		return hostAuthLoginRequired, true
	}
	return "", false
}

func probeHostAuthCredentialFiles(configDir, userHome string) (string, bool) {
	now := time.Now()
	var credPaths []string
	var accountPaths []string
	if configDir != "" {
		credPaths = append(credPaths,
			filepath.Join(configDir, ".credentials.json"),
			filepath.Join(configDir, "credentials.json"),
		)
		accountPaths = append(accountPaths, filepath.Join(configDir, ".claude.json"))
	}
	if userHome != "" {
		p := filepath.Join(userHome, ".claude.json")
		if !slices.Contains(accountPaths, p) {
			accountPaths = append(accountPaths, p)
		}
	}
	for _, path := range credPaths {
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", false
		}
		if len(data) == 0 || len(data) > maxCredentialBytes {
			return hostAuthLoginRequired, true
		}
		var doc struct {
			ClaudeAiOauth *struct {
				AccessToken  string `json:"accessToken"`
				RefreshToken string `json:"refreshToken"`
				ExpiresAt    int64  `json:"expiresAt"`
			} `json:"claudeAiOauth"`
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresAt    int64  `json:"expiresAt"`
		}
		if json.Unmarshal(data, &doc) != nil {
			return hostAuthLoginRequired, true
		}
		access, refresh, expiresAt := doc.AccessToken, doc.RefreshToken, doc.ExpiresAt
		if doc.ClaudeAiOauth != nil {
			if doc.ClaudeAiOauth.AccessToken != "" || doc.ClaudeAiOauth.RefreshToken != "" {
				access = doc.ClaudeAiOauth.AccessToken
				refresh = doc.ClaudeAiOauth.RefreshToken
				expiresAt = doc.ClaudeAiOauth.ExpiresAt
			}
		}
		access = strings.TrimSpace(access)
		refresh = strings.TrimSpace(refresh)
		if access == "" && refresh == "" {
			return hostAuthLoginRequired, true
		}
		if refresh == "" && expiresAt > 0 {
			exp := time.Unix(expiresAt, 0)
			if expiresAt > 1e12 {
				exp = time.UnixMilli(expiresAt)
			}
			if !exp.After(now) {
				return hostAuthLoginRequired, true
			}
		}
		return hostAuthReady, true
	}
	hasAccount := false
	hasOversized := false
	for _, p := range accountPaths {
		sig, oversized := claudeAccountSignature(p)
		if oversized {
			hasOversized = true
			continue
		}
		if sig != "0;" {
			hasAccount = true
			break
		}
	}
	if !hasAccount && hasOversized {
		return "", false
	}
	if !hasAccount {
		return hostAuthLoginRequired, true
	}
	return "", false
}

func (a *Adapter) probeSessionMetaFromConn(ctx context.Context, conn *acp.Conn, caps acp.Capabilities, cwd, ceiling string, graceWait time.Duration) ([]harness.Model, []harness.ConfigOption, []harness.AvailableCommand, error) {
	metaMode := PermissionMode(ceiling)
	if metaMode == "" {
		metaMode = PermissionAcceptEdits
	}
	meta := sessionMeta(metaMode, nil, nil)
	raw, cmds, err := acp.ProbeSessionMetaFromConn(ctx, conn, caps, cwd, meta, graceWait)
	if err != nil {
		return nil, nil, nil, err
	}
	opts := acp.FilterConfigOptions(acp.NonModelConfigOptions(acp.ExtractConfigOptions(raw)), ceiling)
	normCmds := acp.NormalizeAvailableCommands(cmds, acp.MaxPreviewAvailableCommands, nil)
	return parseClaudeModels(raw), opts, normCmds, nil
}

func (a *Adapter) probeModelsFromConn(ctx context.Context, conn *acp.Conn, cwd string) []harness.Model {
	models, _, _, _ := a.probeSessionMetaFromConn(ctx, conn, acp.Capabilities{SessionOptions: true}, cwd, string(a.cfg.PermissionMode), 0)
	return models
}

// Run executes one ACP turn (`session/new` or `session/resume`/`session/load`
// followed by `session/prompt`).
func (a *Adapter) Run(ctx context.Context, launch harness.Launch, emit harness.Emit) (result harness.Result, err error) {
	if err := harness.ValidateReasoningEffort(HarnessName, launch.ReasoningEffort); err != nil {
		return result, err
	}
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
	mode, err := a.effectivePermissionMode(launch)
	if err != nil {
		return result, err
	}

	prep, blocker, err := a.prepareLaunchCredential(launch)
	if err != nil {
		return result, err
	}
	if blocker != "" {
		if emit != nil {
			_ = emit(harness.Event{Type: "auth_failure", SessionID: launch.SessionID, Message: blocker})
		}
		phase := "needs_input"
		if launch.Credential.Kind == harness.CredentialClaudeHost && !a.cfg.AllowHostAuth {
			phase = "failed"
		}
		return harness.Result{Phase: phase, SessionID: launch.SessionID, Blocker: blocker}, nil
	}
	if len(prep.secrets) > 0 {
		emit = acp.RedactingEmit(emit, prep.secrets)
		launch.Permissions = acp.RedactingPermissionAsker(launch.Permissions, prep.secrets)
		launch.Elicitations = acp.RedactingElicitationAsker(launch.Elicitations, prep.secrets)
		defer func() { result, err = acp.RedactResult(result, err, prep.secrets) }()
	}

	attachedMCP := attachable(launch.Credential.MCPServers)
	configuredTools := a.cfg.AllowedTools
	if mode == PermissionDefault {
		configuredTools = nil
	}
	allowedTools := buildAllowedTools(configuredTools, attachedMCP)

	env := acp.OverrideEnv(a.baseEnv(prep.home), prep.env)
	pool, err := a.ensurePool()
	if err != nil {
		return result, err
	}

	if _, err := a.permissionMode(); err != nil {
		return result, err
	}
	expandedSecrets := acp.ExpandSecrets(prep.secrets)
	state := &acp.RunState{
		ShortName:               "claude",
		DisplayName:             "Claude Code",
		MsgIDPrefix:             "claude",
		HostAuthHint:            "Claude Code host login expired or missing; sign in with `claude auth login` on this edge",
		Emit:                    emit,
		SessionID:               launch.SessionID,
		AttemptID:               launch.AttemptID,
		Permissions:             launch.Permissions,
		Elicitations:            launch.Elicitations,
		PermissionCeiling:       string(mode),
		EffectivePermissionMode: string(mode),
		MCPPolicy:               acp.NewMCPToolPolicy(attachedMCP),
		Ctx:                     ctx,
		HostAuth:                launch.Credential.Kind == harness.CredentialClaudeHost,
		Secrets:                 expandedSecrets,
	}

	extraDirs := launch.AdditionalDirs
	if launch.InputDir != "" && !slices.Contains(launch.AdditionalDirs, launch.InputDir) {
		extraDirs = append(append([]string(nil), launch.AdditionalDirs...), launch.InputDir)
	}
	processFingerprint := acp.SessionFingerprint(
		a.cfg.Binary,
		a.cfg.CLIBinary,
		prep.home,
		strings.Join(prep.env, "\x00"),
	)
	fingerprint := acp.SessionFingerprint(
		launch.Workdir,
		strings.Join(extraDirs, "\x00"),
		fmt.Sprint(mode == PermissionBypass),
		fmt.Sprint(mode == PermissionDefault),
		strings.Join(allowedTools, "\x00"),
		prep.home,
		strings.Join(prep.env, "\x00"),
		launch.SystemPrompt,
		acp.MCPServerNames(attachedMCP),
	)

	return acp.RunTurn(ctx, acp.TurnSpec{
		Pool:       pool,
		SessionKey: launch.SessionID,
		Session: acp.SessionSpec{
			Process: acp.ProcessSpec{
				Label:       "claude ACP",
				Binary:      a.cfg.Binary,
				Env:         env,
				Workdir:     launch.Workdir,
				StopGrace:   processStopGrace,
				StopTimeout: processStopTimeout,
			},
			ColdStartLock:      a.acquireHostHome,
			ClientCapabilities: clientCapabilities(),
			SessionID:          launch.SessionID,
			Cwd:                launch.Workdir,
			AdditionalDirs:     extraDirs,
			SystemPrompt:       launch.SystemPrompt,
			Meta:               sessionMeta(mode, allowedTools, extraDirs),
			MCPServers:         attachedMCP,
			Secrets:            prep.secrets,
			Fingerprint:        fingerprint,
			ProcessFingerprint: processFingerprint,
			SupportsMultiplex:  false,
		},
		State:               state,
		Ephemeral:           launch.Ephemeral,
		RawInstructions:     launch.Instructions,
		InputFiles:          launch.InputFiles,
		OnMCPProxyKey:       launch.OnMCPProxyKey,
		Steer:               launch.Steer,
		SteerMode:           acp.SteerExtension,
		SessionReadyMessage: "Claude Code session ready",
		Configure: func(ctx context.Context, h *acp.SessionHandle, _ bool, handle func(acp.WireMessage) error) error {
			if !acp.HasConfigOptionKey(launch.DesiredConfigOptions, "mode") {
				// Always set the explicit permission mode so Claude never remains on its
				// default "auto" mode when the edge requested acceptEdits or bypassPermissions.
				if _, _, err := h.SetConfigOptionIfChanged(ctx, "mode", string(mode), handle); err != nil {
					if acp.IsRPCMethodNotFound(err) {
						if _, modeErr := h.Conn.Call(ctx, "session/set_mode", map[string]any{"sessionId": h.SessionID, "modeId": string(mode)}, handle); modeErr == nil {
							h.UpdateCurrentMode(string(mode))
						} else if !acp.IsRPCMethodNotFound(modeErr) {
							return modeErr
						}
					} else {
						return err
					}
				}
			}
			if err := h.ApplyDesiredConfigOptions(ctx, launch.DesiredConfigOptions, string(mode), handle); err != nil {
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

func (a *Adapter) model(launch harness.Launch) string {
	if model := strings.TrimSpace(launch.Model); model != "" {
		return model
	}
	return strings.TrimSpace(a.cfg.Model)
}

func (a *Adapter) startServer(ctx context.Context, workdir string, env []string) (*acp.Process, error) {
	return acp.StartProcess(ctx, acp.ProcessSpec{
		Label:       "claude ACP",
		Binary:      a.cfg.Binary,
		Env:         env,
		Workdir:     workdir,
		StopGrace:   processStopGrace,
		StopTimeout: processStopTimeout,
	})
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

func sessionMeta(mode PermissionMode, allowedTools, additionalDirs []string) map[string]any {
	opts := map[string]any{
		"permissionMode":                  string(mode),
		"allowDangerouslySkipPermissions": mode == PermissionBypass,
		"extraArgs": map[string]any{
			"no-chrome": nil,
		},
	}
	if len(allowedTools) > 0 {
		opts["allowedTools"] = allowedTools
	}
	if len(additionalDirs) > 0 {
		opts["additionalDirectories"] = append([]string(nil), additionalDirs...)
	}
	return map[string]any{
		"claudeCode": map[string]any{
			"options": opts,
		},
	}
}

func attachable(servers []harness.MCPServer) []harness.MCPServer {
	out := make([]harness.MCPServer, 0, len(servers))
	for _, server := range servers {
		if server.Name == droppedMCPServerName {
			log.Printf("claude: remote MCP server %q is left out of the launch: Claude Code reserves the name and would not load it", server.Name)
			continue
		}
		out = append(out, server)
	}
	return out
}

func buildAllowedTools(configured []string, remote []harness.MCPServer) []string {
	var out []string
	for _, tool := range configured {
		if trimmed := strings.TrimSpace(tool); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	for _, server := range remote {
		if len(server.AllowedTools) == 0 {
			out = append(out, "mcp__"+server.Name)
			continue
		}
		for _, tool := range server.AllowedTools {
			if trimmed := strings.TrimSpace(tool); trimmed != "" {
				out = append(out, "mcp__"+server.Name+"__"+trimmed)
			}
		}
	}
	return out
}

func (a *Adapter) resolveClaudeCLIBinary() string {
	if cli := strings.TrimSpace(a.cfg.CLIBinary); cli != "" {
		return cli
	}
	if a.cfg.Binary != "" {
		sibling := filepath.Join(filepath.Dir(a.cfg.Binary), "claude")
		if info, err := os.Stat(sibling); err == nil && !info.IsDir() {
			return sibling
		}
	}
	if resolved := harness.ResolveBinary("claude"); resolved != "claude" {
		return resolved
	}
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	return ""
}

func validateEffortFromOptions(opts []acp.ConfigOption, effort string) (string, error) {
	effortOpt, found := acp.FindConfigOption(opts, "effort", "thought_level")
	if !found {
		return "effort", nil
	}
	optionID := effortOpt.ID
	if optionID == "" {
		optionID = "effort"
	}
	if len(effortOpt.Options) == 0 {
		return optionID, nil
	}
	supported := make([]string, 0, len(effortOpt.Options))
	for _, o := range effortOpt.Options {
		if o.Value == effort {
			return optionID, nil
		}
		if o.Value != "default" && o.Value != "" {
			supported = append(supported, o.Value)
		}
	}
	if len(supported) == 0 || slices.Contains(supported, effort) {
		return optionID, nil
	}
	return optionID, fmt.Errorf("claude reasoningEffort %q is not supported (supported: %s)", effort, strings.Join(supported, ", "))
}

// ensureIsolatedDir creates a 0700 directory for BYO-credential runs or an
// explicitly configured Home override. Native host homes are never inspected
// or restricted.
func ensureIsolatedDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return errors.New("claude isolated directory is required")
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("claude isolated directory must be absolute: %q", dir)
	}
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("claude isolated directory must not be a symlink: %q", dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect claude isolated directory: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating claude isolated directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("protecting claude isolated directory: %w", err)
	}
	return nil
}

// hostConfigDir returns the host account's Claude Code config directory and
// user home directory (non-empty when native ~/.claude is used, because native
// Claude Code stores account metadata in ~/.claude.json).
func (a *Adapter) hostConfigDir() (configDir, userHome string) {
	if override := strings.TrimSpace(a.cfg.Home); override != "" {
		return override, ""
	}
	if envDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); envDir != "" {
		return envDir, ""
	}
	if h, err := os.UserHomeDir(); err == nil && strings.TrimSpace(h) != "" {
		return filepath.Join(h, ".claude"), h
	}
	return "", ""
}

func (a *Adapter) validateWorkdir(workdir string) error {
	allowed := a.effectiveAllowedWorkdirs()
	if strings.TrimSpace(a.cfg.WorktreeRoot) == "" && len(allowed) == 0 {
		return nil
	}
	if _, ok := acp.MatchAllowedWorkdir(workdir, allowed); ok {
		return nil
	}
	if strings.TrimSpace(a.cfg.WorktreeRoot) == "" {
		return errWorkdirRejected
	}
	root, err := filepath.Abs(a.cfg.WorktreeRoot)
	if err != nil {
		return errWorkdirRejected
	}
	root = filepath.Clean(root)
	if rootInfo, lerr := os.Lstat(root); lerr != nil || rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return errWorkdirRejected
	}
	if !filepath.IsAbs(workdir) || filepath.Clean(workdir) != workdir {
		return errWorkdirRejected
	}
	rel, err := filepath.Rel(root, workdir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errWorkdirRejected
	}
	parts := strings.FieldsFunc(rel, func(r rune) bool { return r == filepath.Separator })
	validLayout := (len(parts) == 2 && parts[0] != ".environments" && parts[0] != ".folder-worktrees") ||
		(len(parts) == 3 && parts[0] == ".environments" && isSHA256Hex(parts[1])) ||
		(len(parts) == 3 && parts[0] == ".folder-worktrees")
	if !validLayout {
		return errWorkdirRejected
	}
	current := root
	for _, part := range parts {
		current = filepath.Join(current, part)
		info, lerr := os.Lstat(current)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errWorkdirRejected
		}
	}
	return nil
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

var errWorkdirRejected = errors.New("claude launch workdir is not a managed task checkout")

func validateLaunch(launch harness.Launch) error {
	if strings.TrimSpace(launch.Workdir) == "" {
		return errors.New("claude launch workdir is required")
	}
	if strings.TrimSpace(launch.Instructions) == "" {
		return errors.New("claude launch instructions are required")
	}
	return nil
}

const maxClaudeJSONInspectBytes = 8 << 20

func claudeAccountSignature(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "0;", false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "0;", false
	}
	if info.Size() > maxClaudeJSONInspectBytes {
		return fmt.Sprintf("2:%d:%d;", info.Size(), info.ModTime().UnixNano()), true
	}
	data, err := io.ReadAll(io.LimitReader(f, maxClaudeJSONInspectBytes+1))
	if err != nil {
		return "0;", false
	}
	if len(data) > maxClaudeJSONInspectBytes {
		return fmt.Sprintf("2:%d:%d;", info.Size(), info.ModTime().UnixNano()), true
	}
	var doc struct {
		OAuthAccount json.RawMessage `json:"oauthAccount"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return "0;", false
	}
	trimmed := bytes.TrimSpace(doc.OAuthAccount)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "0;", false
	}
	sum := sha256.Sum256(trimmed)
	return "1:" + hex.EncodeToString(sum[:]) + ";", false
}

func hostAuthFileSignature(configDir, userHome string) string {
	var paths []string
	var accountPaths []string
	if configDir != "" {
		paths = append(paths,
			filepath.Join(configDir, ".credentials.json"),
			filepath.Join(configDir, "credentials.json"),
		)
		accountPaths = append(accountPaths, filepath.Join(configDir, ".claude.json"))
	}
	if userHome != "" {
		p := filepath.Join(userHome, ".claude.json")
		if !slices.Contains(accountPaths, p) {
			accountPaths = append(accountPaths, p)
		}
	}
	var b strings.Builder
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			b.WriteString("0;")
			continue
		}
		fmt.Fprintf(&b, "1:%d:%d;", info.Size(), info.ModTime().UnixNano())
	}
	for _, path := range accountPaths {
		sig, _ := claudeAccountSignature(path)
		b.WriteString(sig)
	}
	return b.String()
}
