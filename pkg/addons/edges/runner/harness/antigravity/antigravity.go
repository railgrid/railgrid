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

// Package antigravity adapts Antigravity CLI's ACP server (`agy acp`) to the
// runner harness.
//
// Each Run launches an isolated `agy acp` process speaking ACP v1 JSON-RPC 2.0
// over stdin/stdout and stops the process group when the turn ends.
// Authentication uses the host account's native Antigravity login and config
// (~/.gemini, or Config.Home when explicitly overridden), refused only when
// Config.AllowHostAuth is false.
package antigravity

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
	HarnessName = "antigravity"

	defaultBinary        = "agy"
	processStopGrace     = 750 * time.Millisecond
	processStopTimeout   = 2 * time.Second
	hostAuthCacheTTL     = 60 * time.Second
	modelCatalogCacheTTL = 5 * time.Minute
)

// PermissionMode names an Antigravity permission ceiling supported by the runner.
type PermissionMode string

const (
	// PermissionPlan runs in read-only planning mode, gating mutating tool
	// calls until the user approves execution.
	PermissionPlan PermissionMode = harness.PermissionModePlan
	// PermissionDefault keeps ACP in its default mode, prompting on edits and
	// commands/tools.
	PermissionDefault PermissionMode = harness.PermissionModeDefault
	// PermissionAcceptEdits runs with ACP permission prompts forwarded to the
	// caller when Launch.Permissions is set, or denied when unattended.
	PermissionAcceptEdits PermissionMode = harness.PermissionModeAcceptEdits
	// PermissionBypass passes --dangerously-skip-permissions to agy acp.
	// Suitable only when the edge owner opted into bypassPermissions.
	PermissionBypass PermissionMode = harness.PermissionModeBypass
)

// Host-managed auth states reported on harness.Info.HostAuth.
const (
	hostAuthDisabled      = "disabled"
	hostAuthLoginRequired = "login_required"
	hostAuthReady         = "ready"
)

var versionPattern = regexp.MustCompile(`([0-9]+\.[0-9]+\.[0-9]+)`) //nolint:gochecknoglobals

// Config selects the Antigravity CLI executable and optional overrides.
type Config struct {
	Environment harness.EnvironmentConfig
	Binary      string
	// Home is an optional HOME override. Empty uses the host account's native
	// HOME and ~/.gemini directory.
	Home string
	// WorktreeRoot is the managed checkout root; Launch.Workdir must sit under it
	// (or under AllowedWorkdirs) when configured.
	WorktreeRoot string
	// AllowedWorkdirs are additional host-validated enrolled directories allowed
	// for direct folder-workspace launches and sibling folders.
	AllowedWorkdirs []string
	// Model is selected via session/set_config_option when Launch.Model is empty.
	Model           string
	ExpectedVersion string
	PermissionMode  PermissionMode
	AllowedTools    []string
	// AllowHostAuth permits CredentialAntigravityHost launches using the host
	// account's native login (or cached login in Home when overridden).
	AllowHostAuth bool
	// MCPProxy is the single runner-owned loopback MCP reverse proxy shared
	// with the runner server so token rotation happens in-place with one hop.
	MCPProxy *mcpproxy.Proxy
}

// Adapter is the Antigravity ACP implementation of harness.Adapter.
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
		authSig = hostAuthFileSignature(a.hostHomeDir())
	}
	return a.metaCache.GetOrProbe(ctx, cwd, authSig, func(probeCtx context.Context) (harness.SessionMeta, error) {
		probeDir := cwd
		if probeDir == "" {
			d, err := os.MkdirTemp("", "railgrid-agy-meta-*")
			if err != nil {
				return harness.SessionMeta{}, fmt.Errorf("creating antigravity meta probe directory: %w", err)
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
			d, err := os.MkdirTemp("", "railgrid-agy-meta-home-*")
			if err != nil {
				return harness.SessionMeta{}, fmt.Errorf("creating antigravity meta home directory: %w", err)
			}
			homeForProbe = d
			defer func() { _ = os.RemoveAll(d) }()
		}
		args := []string{"acp", "--process-per-session", "--disable-telemetry", "--log-file", os.DevNull}
		if strings.TrimSpace(homeForProbe) != "" {
			args = append(args, "--gemini-dir", filepath.Join(homeForProbe, ".gemini"))
		}
		procHandle, err := a.startServer(probeCtx, probeDir, args, a.probeEnv(homeForProbe))
		if err != nil {
			return harness.SessionMeta{}, err
		}
		defer func() { _ = procHandle.Stop() }()
		initResp, err := procHandle.Conn.Call(probeCtx, "initialize", acp.InitializeParams(clientCapabilities()), nil)
		if err != nil {
			return harness.SessionMeta{}, fmt.Errorf("probing Antigravity ACP handshake: %w", acp.WithStderr(err, procHandle.Stderr))
		}
		caps := acp.ParseCapabilities(initResp.Result)
		ceiling, _ := a.permissionMode()
		rawOpts, probedCmds, err := acp.ProbeSessionMetaFromConn(probeCtx, procHandle.Conn, caps, probeDir, nil, acp.DefaultPreviewCommandsWait)
		if err != nil {
			return harness.SessionMeta{}, err
		}
		return harness.SessionMeta{
			ConfigOptions:     acp.FilterConfigOptions(acp.NonModelConfigOptions(acp.ExtractConfigOptions(rawOpts)), string(ceiling)),
			AvailableCommands: acp.NormalizeAvailableCommands(probedCmds, acp.MaxPreviewAvailableCommands, nil),
		}, nil
	})
}

// OpenSession opens or attaches a logical Antigravity ACP session without
// executing a prompt turn, keeping the handle warm/multiplexed in the pool.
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
	env := acp.OverrideEnv(a.cfg.Environment.Apply(safeHostEnv()), prep.env)
	attachedMCP := harness.SelfGated(req.Credential.MCPServers)
	processFingerprint := acp.SessionFingerprint(
		a.cfg.Binary,
		fmt.Sprint(mode == PermissionBypass),
		prep.home,
		strings.Join(prep.env, "\x00"),
	)
	fingerprint := acp.SessionFingerprint(
		req.Workdir,
		strings.Join(req.AdditionalDirs, "\x00"),
		fmt.Sprint(mode == PermissionBypass),
		prep.home,
		strings.Join(prep.env, "\x00"),
		req.SystemPrompt,
		acp.MCPServerNames(attachedMCP),
	)
	spec := acp.SessionSpec{
		PrepareProcess: func() (acp.ProcessSpec, error) {
			scratchDir, err := os.MkdirTemp("", "railgrid-agy-launch-*")
			if err != nil {
				return acp.ProcessSpec{}, fmt.Errorf("creating antigravity launch scratch directory: %w", err)
			}
			if err := os.Chmod(scratchDir, 0o700); err != nil {
				_ = os.RemoveAll(scratchDir)
				return acp.ProcessSpec{}, fmt.Errorf("protecting antigravity launch scratch directory: %w", err)
			}
			logPath := filepath.Join(scratchDir, "acp.log")
			return acp.ProcessSpec{
				Label:       "antigravity ACP",
				Binary:      a.cfg.Binary,
				Args:        a.acpArgs(mode, logPath, prep.home),
				Env:         env,
				Workdir:     scratchDir,
				StopGrace:   processStopGrace,
				StopTimeout: processStopTimeout,
				OnStop:      func() { _ = os.RemoveAll(scratchDir) },
			}, nil
		},
		ColdStartLock:      a.acquireHostHome,
		ClientCapabilities: clientCapabilities(),
		SessionID:          req.SessionID,
		Cwd:                req.Workdir,
		AdditionalDirs:     req.AdditionalDirs,
		SystemPrompt:       req.SystemPrompt,
		MCPServers:         attachedMCP,
		Secrets:            prep.secrets,
		Fingerprint:        fingerprint,
		ProcessFingerprint: processFingerprint,
		SupportsMultiplex:  true,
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
				authSig = hostAuthFileSignature(a.hostHomeDir())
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
// Antigravity session, enforcing the edge's permission ceiling generically.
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
	updated, err := pool.SetConfigOption(ctx, sessionID, configID, value)
	if err != nil {
		return nil, err
	}
	return acp.FilterConfigOptions(acp.NonModelConfigOptions(updated), string(ceiling)), nil
}

// CloseSession stops and removes an idle pooled Antigravity session for sessionID.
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

// SupportsSteer reports that Antigravity ACP accepts concurrent session/prompt
// requests to steer an active turn.
func (*Adapter) SupportsSteer() bool { return true }

// New constructs an Antigravity harness adapter without starting a process.
func New(cfg Config) harness.Adapter {
	if strings.TrimSpace(cfg.Binary) == "" {
		cfg.Binary = defaultBinary
	}
	cfg.Binary = harness.ResolveBinary(cfg.Binary)
	cfg.ExpectedVersion = strings.TrimSpace(cfg.ExpectedVersion)
	return &Adapter{cfg: cfg, hostHomeLock: &acp.HostHomeLock{}}
}

func (a *Adapter) permissionMode() (PermissionMode, error) {
	mode, err := harness.ResolvePermissionMode("Antigravity", string(a.cfg.PermissionMode), "")
	return PermissionMode(mode), err
}

func (a *Adapter) effectivePermissionMode(launch harness.Launch) (PermissionMode, error) {
	mode, err := harness.ResolvePermissionMode("Antigravity", string(a.cfg.PermissionMode), launch.PermissionMode)
	return PermissionMode(mode), err
}

// Probe checks the agy binary, its version, ACP initialize handshake, and
// host-auth status (without making a model call).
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
		info.Reasons = append(info.Reasons, fmt.Sprintf("expected Antigravity %s, found %s", a.cfg.ExpectedVersion, version))
	}

	probeDir, err := os.MkdirTemp("", "railgrid-agy-probe-*")
	if err != nil {
		return info, fmt.Errorf("creating antigravity probe directory: %w", err)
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
	env := a.probeEnv(homeForProbe)
	procHandle, err := a.startServer(ctx, probeDir, []string{"acp", "--disable-telemetry", "--log-file", os.DevNull}, env)
	if err != nil {
		return info, err
	}
	defer func() { _ = procHandle.Stop() }()

	initResp, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(clientCapabilities()), nil)
	if err != nil {
		return info, fmt.Errorf("probing Antigravity ACP handshake: %w", acp.WithStderr(err, procHandle.Stderr))
	}
	caps := acp.ParseCapabilities(initResp.Result)
	ceiling, _ := a.permissionMode()
	if rawOpts, probedCmds, optErr := acp.ProbeSessionMetaFromConn(ctx, procHandle.Conn, caps, probeDir, nil, acp.DefaultPreviewCommandsWait); optErr == nil {
		info.ConfigOptions = acp.FilterConfigOptions(acp.NonModelConfigOptions(acp.ExtractConfigOptions(rawOpts)), string(ceiling))
		info.AvailableCommands = acp.NormalizeAvailableCommands(probedCmds, acp.MaxPreviewAvailableCommands, nil)
	}
	if a.cfg.AllowHostAuth {
		sig := hostAuthFileSignature(a.hostHomeDir())
		if state, definitive := a.probeHostAuth(ctx, procHandle.Conn, env); definitive {
			info.HostAuth = state
			var models []harness.Model
			var modelsAt time.Time
			if state == hostAuthReady {
				if probed, mErr := a.probeModels(ctx, env); mErr == nil {
					models = probed
					modelsAt = time.Now()
					info.Models = harness.CloneModels(models)
				}
			}
			a.hostAuthMu.Lock()
			a.hostAuthCacheState = state
			a.hostAuthCacheSig = sig
			a.hostAuthCacheAt = time.Now()
			a.hostAuthCacheModels = harness.CloneModels(models)
			a.hostAuthCacheModelsSig = sig
			a.hostAuthCacheModelsAt = modelsAt
			a.hostAuthMu.Unlock()
		} else {
			info.HostAuth = hostAuthLoginRequired
		}
	}
	info.Ready = len(info.Reasons) == 0
	return info, nil
}

func (a *Adapter) probeEnv(overrideHome string) []string {
	if strings.TrimSpace(overrideHome) != "" {
		return a.cfg.Environment.Apply(safeEnv(overrideHome))
	}
	return a.cfg.Environment.Apply(safeHostEnv())
}

func (a *Adapter) hostHomeDir() string {
	if override := strings.TrimSpace(a.cfg.Home); override != "" {
		return override
	}
	if h, err := os.UserHomeDir(); err == nil {
		return strings.TrimSpace(h)
	}
	return ""
}

func (a *Adapter) probeVersion(ctx context.Context) (string, error) {
	probeDir, err := os.MkdirTemp("", "railgrid-agy-version-*")
	if err != nil {
		return "", fmt.Errorf("creating antigravity version probe directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(probeDir) }()
	cmd := exec.CommandContext(ctx, a.cfg.Binary, "--version") //nolint:gosec // operator-configured binary
	cmd.Env = a.probeEnv(probeDir)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("running Antigravity version probe: %w: %s", err, trimOutput(output))
	}
	match := versionPattern.FindSubmatch(output)
	if len(match) != 2 {
		return "", fmt.Errorf("parsing Antigravity version from %q", trimOutput(output))
	}
	return string(match[1]), nil
}

// ProbeHostAuth refreshes the host-managed authentication state without
// making a model call, so login/logout on the edge takes effect on the next
// capabilities probe without restarting the runner.
func (a *Adapter) ProbeHostAuth(ctx context.Context) string {
	if !a.cfg.AllowHostAuth {
		return hostAuthDisabled
	}
	a.hostAuthMu.Lock()
	sig := hostAuthFileSignature(a.hostHomeDir())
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
	a.hostAuthMu.Lock()
	sig = hostAuthFileSignature(a.hostHomeDir())
	if a.hostAuthCacheState != "" && a.hostAuthCacheSig == sig && time.Since(a.hostAuthCacheAt) < hostAuthCacheTTL {
		cached := a.hostAuthCacheState
		a.hostAuthMu.Unlock()
		return cached
	}
	a.hostAuthMu.Unlock()

	state, definitive := "", false
	if probeDir, err := os.MkdirTemp("", "railgrid-agy-auth-probe-*"); err == nil {
		defer func() { _ = os.RemoveAll(probeDir) }()
		env := a.probeEnv(a.cfg.Home)
		if procHandle, err := a.startServer(ctx, probeDir, []string{"acp", "--disable-telemetry", "--log-file", os.DevNull}, env); err == nil {
			func() {
				defer func() { _ = procHandle.Stop() }()
				if _, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(nil), nil); err == nil {
					state, definitive = a.probeHostAuth(ctx, procHandle.Conn, env)
				}
			}()
		}
	}

	if definitive && ctx.Err() == nil {
		sigAfter := hostAuthFileSignature(a.hostHomeDir())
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
	}
	a.hostAuthMu.Unlock()
	if cached != "" {
		return cached
	}
	return hostAuthLoginRequired
}

// ProbeModels returns the normalized model families available under host auth.
func (a *Adapter) ProbeModels(ctx context.Context) ([]harness.Model, error) {
	if !a.cfg.AllowHostAuth {
		return nil, nil
	}
	sig := hostAuthFileSignature(a.hostHomeDir())
	a.hostAuthMu.Lock()
	if a.hostAuthCacheState == hostAuthReady && a.hostAuthCacheModelsSig == sig && time.Since(a.hostAuthCacheModelsAt) < modelCatalogCacheTTL && !a.hostAuthCacheModelsAt.IsZero() {
		cached := harness.CloneModels(a.hostAuthCacheModels)
		a.hostAuthMu.Unlock()
		return cached, nil
	}
	a.hostAuthMu.Unlock()

	releaseHostHome, lockErr := a.acquireHostHome(ctx)
	if lockErr != nil {
		return nil, lockErr
	}
	defer releaseHostHome()

	// Re-check cache after acquiring the lock (double-checked locking).
	sig = hostAuthFileSignature(a.hostHomeDir())
	a.hostAuthMu.Lock()
	if a.hostAuthCacheState == hostAuthReady && a.hostAuthCacheModelsSig == sig && time.Since(a.hostAuthCacheModelsAt) < modelCatalogCacheTTL && !a.hostAuthCacheModelsAt.IsZero() {
		cached := harness.CloneModels(a.hostAuthCacheModels)
		a.hostAuthMu.Unlock()
		return cached, nil
	}
	a.hostAuthMu.Unlock()

	if strings.TrimSpace(a.cfg.Home) != "" {
		if err := ensureIsolatedDir(a.cfg.Home); err != nil {
			return nil, err
		}
	}
	env := a.probeEnv(a.cfg.Home)
	models, err := a.probeModels(ctx, env)
	if err != nil {
		return nil, err
	}
	if ctx.Err() == nil {
		sigAfter := hostAuthFileSignature(a.hostHomeDir())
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

func (a *Adapter) probeModels(ctx context.Context, env []string) ([]harness.Model, error) {
	cmd := exec.CommandContext(ctx, a.cfg.Binary, "models") //nolint:gosec // operator-configured binary
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("running Antigravity models probe: %w: %s", err, trimOutput(out))
	}
	return parseModelsCatalog(out), nil
}

// probeHostAuth checks whether cached host credentials exist and are usable
// without spending model tokens. The boolean reports whether the probe yielded
// a definitive auth result rather than a transient/timeout failure.
func (a *Adapter) probeHostAuth(ctx context.Context, conn *acp.Conn, env []string) (string, bool) {
	_, err := conn.Call(ctx, "session/list", map[string]any{}, nil)
	if err == nil {
		return hostAuthReady, true
	}
	if acp.IsAuthRPCError(err) {
		return hostAuthLoginRequired, true
	}
	// If session/list is not implemented (-32601) by an older ACP build,
	// query `agy models` (non-billable) in the same host home.
	if acp.IsRPCMethodNotFound(err) {
		cmd := exec.CommandContext(ctx, a.cfg.Binary, "models") //nolint:gosec // operator-configured binary
		cmd.Env = env
		if out, mErr := cmd.CombinedOutput(); mErr == nil {
			return hostAuthReady, true
		} else if acp.IsAuthOutput(out) {
			return hostAuthLoginRequired, true
		}
		return "", false
	}
	return "", false
}

// Run executes one ACP turn (`session/new` or `session/resume` + `session/prompt`).
func (a *Adapter) Run(ctx context.Context, launch harness.Launch, emit harness.Emit) (result harness.Result, err error) {
	if strings.TrimSpace(a.cfg.Home) != "" {
		if err := ensureIsolatedDir(a.cfg.Home); err != nil {
			return result, err
		}
	}
	if err := a.cfg.Environment.ValidateForWorktreeRoot(a.cfg.WorktreeRoot); err != nil {
		return result, err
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
		if launch.Credential.Kind == harness.CredentialAntigravityHost && !a.cfg.AllowHostAuth {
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

	if len(launch.AdditionalDirs) > 0 {
		launch.Instructions += "\n\nAdditional workspace folders attached to this session:\n- " + strings.Join(launch.AdditionalDirs, "\n- ")
	}

	// Nothing here tells an MCP tool call's permission prompt from any other
	// and pre-approves by tool name, so a server that pre-approves only some
	// of its tools is not attached.
	attachedMCP := harness.SelfGated(launch.Credential.MCPServers)
	env := acp.OverrideEnv(a.cfg.Environment.Apply(safeHostEnv()), prep.env)

	pool, err := a.ensurePool()
	if err != nil {
		return result, err
	}

	launchStartedAt := time.Now()
	state := newRunState(emit, launch.SessionID, launch.AttemptID, launch.Permissions, ctx, nil, launch.Credential.Kind == harness.CredentialAntigravityHost)
	state.Elicitations = launch.Elicitations
	state.PermissionCeiling = string(mode)
	state.EffectivePermissionMode = string(mode)
	state.Secrets = acp.ExpandSecrets(prep.secrets)
	state.MCPPolicy = acp.NewMCPToolPolicy(attachedMCP)

	processFingerprint := acp.SessionFingerprint(
		a.cfg.Binary,
		fmt.Sprint(mode == PermissionBypass),
		prep.home,
		strings.Join(prep.env, "\x00"),
	)
	fingerprint := acp.SessionFingerprint(
		launch.Workdir,
		strings.Join(launch.AdditionalDirs, "\x00"),
		fmt.Sprint(mode == PermissionBypass),
		prep.home,
		strings.Join(prep.env, "\x00"),
		launch.SystemPrompt,
		acp.MCPServerNames(attachedMCP),
	)

	res, callErr := acp.RunTurn(ctx, acp.TurnSpec{
		Pool:       pool,
		SessionKey: launch.SessionID,
		Session: acp.SessionSpec{
			PrepareProcess: func() (acp.ProcessSpec, error) {
				scratchDir, err := os.MkdirTemp("", "railgrid-agy-launch-*")
				if err != nil {
					return acp.ProcessSpec{}, fmt.Errorf("creating antigravity launch scratch directory: %w", err)
				}
				if err := os.Chmod(scratchDir, 0o700); err != nil {
					_ = os.RemoveAll(scratchDir)
					return acp.ProcessSpec{}, fmt.Errorf("protecting antigravity launch scratch directory: %w", err)
				}
				logPath := filepath.Join(scratchDir, "acp.log")
				return acp.ProcessSpec{
					Label:       "antigravity ACP",
					Binary:      a.cfg.Binary,
					Args:        a.acpArgs(mode, logPath, prep.home),
					Env:         env,
					Workdir:     scratchDir,
					StopGrace:   processStopGrace,
					StopTimeout: processStopTimeout,
					OnStop:      func() { _ = os.RemoveAll(scratchDir) },
				}, nil
			},
			ColdStartLock:      a.acquireHostHome,
			ClientCapabilities: clientCapabilities(),
			SessionID:          launch.SessionID,
			Cwd:                launch.Workdir,
			AdditionalDirs:     launch.AdditionalDirs,
			SystemPrompt:       launch.SystemPrompt,
			MCPServers:         attachedMCP,
			Secrets:            prep.secrets,
			Fingerprint:        fingerprint,
			ProcessFingerprint: processFingerprint,
			SupportsMultiplex:  true,
		},
		State:               state.RunState,
		Ephemeral:           launch.Ephemeral,
		RawInstructions:     launch.Instructions,
		InputFiles:          launch.InputFiles,
		OnMCPProxyKey:       launch.OnMCPProxyKey,
		Steer:               launch.Steer,
		SteerMode:           acp.SteerConcurrent,
		SessionReadyMessage: "Antigravity session ready",
		OnSteerAccepted:     state.onSteerAccepted,
		CompletePrompt:      state.completePrompt,
		Handle:              state.handle,
		OnSessionBound: func(h *acp.SessionHandle) {
			state.sessionID = h.SessionID
			state.conn = h.Conn
		},
		Configure: func(ctx context.Context, h *acp.SessionHandle, _ bool, handle func(acp.WireMessage) error) error {
			if !acp.HasConfigOptionKey(launch.DesiredConfigOptions, "mode") {
				switch mode {
				case PermissionPlan:
					if h.SupportsMode("plan") {
						if _, _, err := h.SetConfigOptionIfChanged(ctx, "mode", "plan", handle); err != nil && !acp.IsRPCMethodNotFound(err) {
							return err
						}
					}
				case PermissionAcceptEdits:
					if h.SupportsMode("accept-edits") {
						if _, _, err := h.SetConfigOptionIfChanged(ctx, "mode", "accept-edits", handle); err != nil && !acp.IsRPCMethodNotFound(err) {
							return err
						}
					}
				case PermissionDefault:
					if h.SupportsMode("default") {
						if _, _, err := h.SetConfigOptionIfChanged(ctx, "mode", "default", handle); err != nil && !acp.IsRPCMethodNotFound(err) {
							return err
						}
					}
				}
			}
			if err := h.ApplyDesiredConfigOptions(ctx, launch.DesiredConfigOptions, string(mode), handle); err != nil {
				return err
			}
			wireModel, wireThinking, err := resolveModelAndEffortFromOptions(h.ConfigOptions(), a.model(launch), launch.ReasoningEffort)
			if err != nil {
				return err
			}
			if wireModel != "" {
				if _, _, err := h.SetConfigOptionIfChanged(ctx, "model", wireModel, handle); err != nil {
					return err
				}
			}
			if wireThinking != "" {
				if _, _, err := h.SetConfigOptionIfChanged(ctx, "thinking_level", wireThinking, handle); err != nil {
					return err
				}
			}
			return nil
		},
		OnPromptComplete: func(h *acp.SessionHandle, res *harness.Result) {
			mediaHome := prep.home
			if strings.TrimSpace(mediaHome) == "" {
				mediaHome = a.hostHomeDir()
			}
			res.MediaRoots, res.MediaFreshRoots = antigravityMediaRoots(mediaHome, h.SessionID, state.Subagents, launchStartedAt)
		},
	})
	return res, callErr
}

func antigravityMediaRoots(home, sessionID string, subagents map[string]*acp.Subagent, launchStartedAt time.Time) ([]string, []harness.MediaFreshRoot) {
	home = strings.TrimSpace(home)
	if home == "" {
		return nil, nil
	}
	brainDirs := []string{
		filepath.Join(home, ".gemini", "antigravity-cli", "brain"),
		filepath.Join(home, ".gemini", "antigravity", "brain"),
	}
	var ids []string
	seenIDs := map[string]struct{}{}
	addID := func(raw string) {
		id := strings.TrimSpace(raw)
		if !isSafeSinglePathSegment(id) {
			return
		}
		if _, dup := seenIDs[id]; dup {
			return
		}
		seenIDs[id] = struct{}{}
		ids = append(ids, id)
	}
	addID(sessionID)
	for _, sub := range subagents {
		if sub != nil {
			addID(sub.ConversationID)
		}
	}
	var roots []string
	for _, brainDir := range brainDirs {
		for _, id := range ids {
			roots = append(roots, filepath.Join(brainDir, id))
		}
	}
	notBefore := launchStartedAt.Add(-2 * time.Second)
	freshRoots := make([]harness.MediaFreshRoot, 0, len(brainDirs))
	for _, brainDir := range brainDirs {
		freshRoots = append(freshRoots, harness.MediaFreshRoot{Dir: brainDir, NotBefore: notBefore})
	}
	return roots, freshRoots
}

func isSafeSinglePathSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	return !strings.ContainsAny(seg, `/\`+"\x00")
}

func clientCapabilities() map[string]any {
	return map[string]any{
		"elicitation": map[string]any{
			"form": map[string]any{},
		},
		"plan": map[string]any{},
	}
}

func (a *Adapter) acpArgs(mode PermissionMode, logPath, home string) []string {
	args := []string{
		"acp",
		"--process-per-session",
		"--disable-telemetry",
	}
	if strings.TrimSpace(home) != "" {
		args = append(args, "--gemini-dir", filepath.Join(home, ".gemini"))
	}
	if mode == PermissionBypass {
		args = append(args, "--dangerously-skip-permissions")
	}
	if logPath != "" {
		args = append(args, "--log-file", logPath)
	}
	return args
}

func (a *Adapter) model(launch harness.Launch) string {
	if m := strings.TrimSpace(launch.Model); m != "" {
		return m
	}
	return strings.TrimSpace(a.cfg.Model)
}

func mapThinkingLevel(effort string) string {
	switch strings.TrimSpace(effort) {
	case "minimal":
		return "Minimal"
	case "low":
		return "Low"
	case "medium":
		return "Medium"
	case "high":
		return "High"
	case "xhigh":
		return "Extra"
	case "max":
		return "Max"
	default:
		return ""
	}
}

var effortOrder = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

var effortSuffixes = []struct {
	suffix string
	effort string
}{
	{suffix: "-minimal", effort: "minimal"},
	{suffix: "-xhigh", effort: "xhigh"},
	{suffix: "-medium", effort: "medium"},
	{suffix: "-high", effort: "high"},
	{suffix: "-low", effort: "low"},
	{suffix: "-max", effort: "max"},
}

func splitModelEffortSuffix(id string) (base, effort string, ok bool) {
	for _, s := range effortSuffixes {
		if strings.HasSuffix(id, s.suffix) && len(id) > len(s.suffix) {
			return strings.TrimSuffix(id, s.suffix), s.effort, true
		}
	}
	return id, "", false
}

func stripEffortDisplaySuffix(displayName, effort string) string {
	displayName = strings.TrimSpace(displayName)
	if displayName == "" || effort == "" {
		return displayName
	}
	lower := strings.ToLower(displayName)
	tags := []string{strings.ToLower(effort)}
	if mapped := strings.ToLower(mapThinkingLevel(effort)); mapped != "" && mapped != tags[0] {
		tags = append(tags, mapped)
	}
	for _, level := range tags {
		for _, tag := range []string{" (" + level + ")", " [" + level + "]"} {
			if strings.HasSuffix(lower, tag) && len(displayName) > len(tag) {
				return strings.TrimSpace(displayName[:len(displayName)-len(tag)])
			}
		}
	}
	return displayName
}

func sortEfforts(efforts []string) []string {
	if len(efforts) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, want := range effortOrder {
		if slices.Contains(efforts, want) && !seen[want] {
			seen[want] = true
			out = append(out, want)
		}
	}
	for _, e := range efforts {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}

func defaultEffortForList(efforts []string) string {
	switch {
	case len(efforts) == 0:
		return ""
	case slices.Contains(efforts, "high"):
		return "high"
	case slices.Contains(efforts, "medium"):
		return "medium"
	default:
		return efforts[0]
	}
}

func parseModelsCatalog(output []byte) []harness.Model {
	type group struct {
		model   harness.Model
		efforts []string
	}
	var groups []*group
	byID := map[string]*group{}
	for _, rawLine := range strings.Split(string(output), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		rawID, rawDisplay, hasTab := strings.Cut(line, "\t")
		if !hasTab {
			continue
		}
		rawID = strings.TrimSpace(rawID)
		rawDisplay = strings.TrimSpace(rawDisplay)
		if rawID == "" {
			continue
		}
		baseID, effort, hasEffort := splitModelEffortSuffix(rawID)
		display := stripEffortDisplaySuffix(rawDisplay, effort)
		g, exists := byID[baseID]
		if !exists {
			g = &group{model: harness.Model{ID: baseID, DisplayName: display}}
			byID[baseID] = g
			groups = append(groups, g)
		} else if g.model.DisplayName == "" && display != "" {
			g.model.DisplayName = display
		}
		if hasEffort {
			g.efforts = append(g.efforts, effort)
		}
	}
	if len(groups) == 0 {
		return nil
	}
	out := make([]harness.Model, 0, len(groups))
	for _, g := range groups {
		m := g.model
		if len(g.efforts) > 0 {
			m.ReasoningEfforts = sortEfforts(g.efforts)
			m.DefaultReasoningEffort = defaultEffortForList(m.ReasoningEfforts)
		}
		out = append(out, m)
	}
	return out
}

func resolveSessionModelAndEffort(raw json.RawMessage, requestedModel, requestedEffort string) (wireModel, wireThinkingLevel string, err error) {
	if len(raw) == 0 {
		return resolveModelAndEffortFromOptions(nil, requestedModel, requestedEffort)
	}
	return resolveModelAndEffortFromOptions(acp.ExtractConfigOptions(raw), requestedModel, requestedEffort)
}

func resolveModelAndEffortFromOptions(opts []acp.ConfigOption, requestedModel, requestedEffort string) (wireModel, wireThinkingLevel string, err error) {
	model := strings.TrimSpace(requestedModel)
	effort := strings.TrimSpace(requestedEffort)
	if len(opts) == 0 {
		return model, mapThinkingLevel(effort), nil
	}
	var modelOptions []string
	var currentModel string
	if opt, ok := acp.FindConfigOption(opts, "model", "model"); ok {
		currentModel = strings.TrimSpace(opt.CurrentValue)
		for _, o := range opt.Options {
			if v := strings.TrimSpace(o.Value); v != "" {
				modelOptions = append(modelOptions, v)
			}
		}
	}
	_, hasThinkingOption := acp.FindConfigOption(opts, "thinking_level", "")
	if model == "" {
		if effort == "" {
			return "", "", nil
		}
		if hasThinkingOption {
			return "", mapThinkingLevel(effort), nil
		}
		if currentModel != "" && len(modelOptions) > 0 {
			curBase, _, _ := splitModelEffortSuffix(currentModel)
			if cand := curBase + "-" + effort; slices.Contains(modelOptions, cand) {
				return cand, "", nil
			}
			var supported []string
			for _, opt := range modelOptions {
				if optBase, optEffort, ok := splitModelEffortSuffix(opt); ok && optBase == curBase {
					supported = append(supported, optEffort)
				}
			}
			if len(supported) > 0 {
				return "", "", fmt.Errorf("antigravity model %q does not support reasoning effort %q (supported: %s)", curBase, effort, strings.Join(sortEfforts(supported), ", "))
			}
		}
		return "", "", nil
	}
	if len(modelOptions) == 0 {
		if hasThinkingOption {
			return model, mapThinkingLevel(effort), nil
		}
		return model, "", nil
	}
	base, _, _ := splitModelEffortSuffix(model)
	if effort != "" {
		if cand := model + "-" + effort; slices.Contains(modelOptions, cand) {
			return cand, "", nil
		}
		if base != model {
			if cand := base + "-" + effort; slices.Contains(modelOptions, cand) {
				return cand, "", nil
			}
		}
		var supported []string
		for _, opt := range modelOptions {
			if optBase, optEffort, ok := splitModelEffortSuffix(opt); ok && optBase == base {
				supported = append(supported, optEffort)
			}
		}
		if len(supported) > 0 {
			return "", "", fmt.Errorf("antigravity model %q does not support reasoning effort %q (supported: %s)", base, effort, strings.Join(sortEfforts(supported), ", "))
		}
		if slices.Contains(modelOptions, model) {
			if hasThinkingOption {
				return model, mapThinkingLevel(effort), nil
			}
			return model, "", nil
		}
		if hasThinkingOption {
			return model, mapThinkingLevel(effort), nil
		}
		return model, "", nil
	}
	if slices.Contains(modelOptions, model) {
		return model, "", nil
	}
	for _, fallbackEffort := range []string{"high", "medium", "low", "xhigh", "max", "minimal"} {
		if cand := model + "-" + fallbackEffort; slices.Contains(modelOptions, cand) {
			return cand, "", nil
		}
	}
	return model, "", nil
}

// ensureIsolatedDir creates a 0700 directory for BYO-credential runs or an
// explicitly configured Home override. Native host homes are never inspected
// or restricted.
func ensureIsolatedDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return errors.New("antigravity isolated directory is required")
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("antigravity isolated directory must be absolute: %q", dir)
	}
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("antigravity isolated directory must not be a symlink: %q", dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect antigravity isolated directory: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating antigravity isolated directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("protecting antigravity isolated directory: %w", err)
	}
	return nil
}

func validateLaunch(launch harness.Launch) error {
	if err := harness.ValidateReasoningEffort(HarnessName, launch.ReasoningEffort); err != nil {
		return err
	}
	if strings.TrimSpace(launch.Workdir) == "" {
		return errors.New("antigravity launch workdir is required")
	}
	if strings.TrimSpace(launch.Instructions) == "" {
		return errors.New("antigravity launch instructions are required")
	}
	return nil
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

var errWorkdirRejected = errors.New("antigravity launch workdir is not a managed task checkout")

func hostAuthFileSignature(home string) string {
	paths := []string{
		filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified"),
		filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified-session"),
		filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"),
		filepath.Join(home, ".gemini", "antigravity-cli", "cache", "acp-auth-state.json"),
		filepath.Join(home, ".gemini", "oauth_creds.json"),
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
	return b.String()
}

func safeHostEnv() []string {
	return harness.FilterHostEnv(os.Environ(), blockedHostEnvKey, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
}

func blockedHostEnvKey(key string) bool {
	if acp.IsRailgridInternalEnvKey(key) {
		return true
	}
	if strings.HasPrefix(key, "GEMINI_") || strings.HasPrefix(key, "GOOGLE_") || strings.HasPrefix(key, "AGY_") ||
		strings.HasPrefix(key, "ANTIGRAVITY_") || strings.HasPrefix(key, "VERTEX_") || strings.HasPrefix(key, "CLOUDSDK_") {
		return true
	}
	return strings.HasPrefix(key, "ANTHROPIC_") || strings.HasPrefix(key, "OPENAI_") ||
		strings.HasPrefix(key, "CLAUDE_") || strings.HasPrefix(key, "CODEX_")
}

func safeEnv(home string) []string {
	env := make([]string, 0, len(os.Environ())+12)
	for _, item := range os.Environ() {
		key, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		if blockedEnvKey(strings.ToUpper(key)) {
			continue
		}
		env = append(env, item)
	}
	if strings.TrimSpace(home) != "" {
		configHome := filepath.Join(home, ".config")
		dataHome := filepath.Join(home, ".local", "share")
		cacheHome := filepath.Join(home, ".cache")
		env = append(env,
			"HOME="+home,
			"XDG_CONFIG_HOME="+configHome,
			"XDG_DATA_HOME="+dataHome,
			"XDG_CACHE_HOME="+cacheHome,
			"AGY_CLI_DISABLE_AUTO_UPDATE=true",
			"GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_CONFIG_SYSTEM="+os.DevNull,
			"GIT_CONFIG_NOSYSTEM=1",
		)
	}
	return env
}

func blockedEnvKey(key string) bool {
	if acp.IsRailgridInternalEnvKey(key) {
		return true
	}
	if key == "HOME" || strings.HasPrefix(key, "XDG_") {
		return true
	}
	if strings.HasPrefix(key, "GEMINI_") || strings.HasPrefix(key, "GOOGLE_") || strings.HasPrefix(key, "AGY_") ||
		strings.HasPrefix(key, "ANTIGRAVITY_") || strings.HasPrefix(key, "VERTEX_") || strings.HasPrefix(key, "CLOUDSDK_") {
		return true
	}
	if strings.HasPrefix(key, "GH_") || strings.HasPrefix(key, "GITHUB_") {
		return true
	}
	if strings.HasPrefix(key, "GIT_CONFIG_") || key == "GIT_SSH" || key == "GIT_SSH_COMMAND" || key == "GIT_ASKPASS" || key == "SSH_AUTH_SOCK" || key == "SSH_AGENT_PID" {
		return true
	}
	return false
}

func (a *Adapter) startServer(ctx context.Context, workdir string, args, env []string) (*acp.Process, error) {
	return acp.StartProcess(ctx, acp.ProcessSpec{
		Label:       "antigravity ACP",
		Binary:      a.cfg.Binary,
		Args:        args,
		Env:         env,
		Workdir:     workdir,
		StopGrace:   processStopGrace,
		StopTimeout: processStopTimeout,
	})
}

func trimOutput(data []byte) string {
	return acp.TrimOutput(data)
}
