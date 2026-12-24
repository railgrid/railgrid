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
// process group or systemd user scope when the turn ends. Two authentication
// modes are supported:
//
//   - codex-auth: materializes the caller's auth.json inside a separate
//     stateless home (auth-home) for the duration of one launch and deletes it
//     before returning, so it can never overwrite or fall back to host auth.
//   - codex-host: uses the host account's native Codex login and config
//     (~/.codex, or Config.Home when explicitly overridden). Refused only when
//     Config.AllowHostAuth is false.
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
	"crypto/sha256"
	"encoding/hex"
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
	maxCodexAuthBytes = 64 << 10
)

var (
	authTaskHomeRetention = 30 * 24 * time.Hour
	maxAuthTaskHomes      = 200
	authTaskPruneInterval = 10 * time.Minute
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
	// CredentialStateDir holds the isolated auth-home used only for explicit
	// BYO-credential turns (codex-auth).
	CredentialStateDir string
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
}

// Adapter is the Codex ACP implementation of harness.Adapter.
type Adapter struct {
	cfg Config

	homeLocks              acp.HomeLocks
	authPruneMu            sync.Mutex
	lastAuthPrune          time.Time
	hostAuthMu             sync.Mutex
	hostAuthCacheState     string
	hostAuthCacheSig       string
	hostAuthCacheAt        time.Time
	hostAuthCacheModels    []harness.Model
	hostAuthCacheModelsSig string
	hostAuthCacheModelsAt  time.Time
}

func (a *Adapter) hostLockKey() string {
	if dir := a.hostConfigDir(); dir != "" {
		return dir
	}
	return "__native_host__"
}

func (a *Adapter) acquireHostHome(ctx context.Context) (func(), error) {
	return a.homeLocks.Acquire(ctx, a.hostLockKey())
}

var (
	_ harness.Adapter            = (*Adapter)(nil)
	_ harness.HostAuthProber     = (*Adapter)(nil)
	_ harness.ModelCatalogProber = (*Adapter)(nil)
	_ harness.SteerCapable       = (*Adapter)(nil)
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
	return &Adapter{cfg: cfg}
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
	// Clean up any stale ephemeral auth.json left behind by crashed codex-auth turns.
	if authRoot := a.persistentBYOAuthHome(); authRoot != "" {
		_ = os.Remove(filepath.Join(authRoot, codexAuthFileName))
		if staleAuthFiles, globErr := filepath.Glob(filepath.Join(authRoot, "tasks", "*", codexAuthFileName)); globErr == nil {
			for _, path := range staleAuthFiles {
				_ = os.Remove(path)
			}
		}
		_ = os.RemoveAll(filepath.Join(authRoot, "launches"))
		a.pruneAuthTaskHomes(time.Now())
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

	if _, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(clientCapabilities()), nil); err != nil {
		return info, fmt.Errorf("probing Codex ACP handshake: %w", acp.WithStderr(err, procHandle.Stderr))
	}

	models, _ := a.probeModelsFromConn(ctx, procHandle.Conn, probeDir)
	info.Models = harness.CloneModels(models)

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

func (a *Adapter) probeModelsFromConn(ctx context.Context, conn *acp.Conn, cwd string) ([]harness.Model, error) {
	raw, err := acp.ProbeSessionOptions(ctx, conn, cwd, nil)
	if err != nil {
		return nil, err
	}
	return parseCodexModels(raw), nil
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
	if launch.Credential.Kind == harness.CredentialCodexAuth && launch.Credential.Value != "" {
		secrets = append(secrets, extractCodexAuthSecrets(launch.Credential.Value)...)
	}
	if len(secrets) > 0 {
		emit = acp.RedactingEmit(emit, secrets)
		launch.Permissions = acp.RedactingPermissionAsker(launch.Permissions, secrets)
		defer func() { result, err = acp.RedactResult(result, err, secrets) }()
	}

	// Codex app-server asks before commands and file changes, never before MCP
	// tool calls, so only self-gated servers are attached.
	attachedMCP := harness.SelfGated(launch.Credential.MCPServers)
	mcpServers, err := acp.EncodeMCPServers(attachedMCP)
	if err != nil {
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
	if _, err := a.effectivePermissionMode(launch); err != nil {
		return result, err
	}
	launch.Instructions = harness.AppendInputFiles(launch.Instructions, launch.InputFiles)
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

	targetHome, writeEphemeralAuth, removeTargetHome, blocker, err := a.resolveLaunchAuth(launch)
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
	if writeEphemeralAuth {
		// Hold the per-home lock until ensureIsolatedDir and ephemeral auth
		// cleanup complete so concurrent launches with the same task ID cannot
		// race on directory inspection or overwrite/remove each other's auth.json.
		// Distinct tasks use distinct targetHomes and run completely in parallel.
		releaseAuthHome, lockErr := a.homeLocks.Acquire(ctx, targetHome)
		if lockErr != nil {
			if removeTargetHome {
				_ = os.RemoveAll(targetHome)
			}
			if ctx.Err() != nil {
				return harness.Result{Phase: "cancelled", SessionID: launch.SessionID}, nil
			}
			return result, lockErr
		}
		defer func() { a.maybePruneAuthTaskHomes(time.Now()) }()
		defer releaseAuthHome()
	}
	if removeTargetHome {
		defer func() {
			removeErr := os.RemoveAll(targetHome)
			if removeErr == nil || errors.Is(removeErr, os.ErrNotExist) {
				return
			}
			if err == nil {
				err = fmt.Errorf("removing codex launch home: %w", removeErr)
			} else {
				err = errors.Join(err, removeErr)
			}
		}()
	}
	if strings.TrimSpace(targetHome) != "" {
		if err := ensureIsolatedDir(targetHome); err != nil {
			return result, err
		}
	}
	if err := a.prepareEnvironment(ctx); err != nil {
		return result, err
	}

	if writeEphemeralAuth {
		authPath, authErr := writeAuthSession(targetHome, launch.Credential.Value)
		if authErr != nil {
			return result, authErr
		}
		defer func() {
			removeErr := os.Remove(authPath)
			if removeErr == nil || errors.Is(removeErr, os.ErrNotExist) {
				return
			}
			if err == nil {
				err = fmt.Errorf("removing codex auth session: %w", removeErr)
			} else {
				err = errors.Join(err, removeErr)
			}
		}()
	}

	scratchDir, err := os.MkdirTemp("", "railgrid-codex-launch-*")
	if err != nil {
		return result, fmt.Errorf("creating codex launch scratch directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(scratchDir) }()

	effectiveMode, err := a.effectivePermissionMode(launch)
	if err != nil {
		return result, err
	}
	baseEnv := a.baseEnv(targetHome, scratchDir)
	codexConfigJSON, err := a.buildCodexConfigJSON(effectiveMode)
	if err != nil {
		return result, err
	}
	overrides := make([]string, 0, len(githubEnv)+2)
	overrides = append(overrides, githubEnv...)
	overrides = append(overrides, "CODEX_CONFIG="+codexConfigJSON)
	if mode := a.acpAgentModeFor(effectiveMode); mode != "" {
		overrides = append(overrides, "INITIAL_AGENT_MODE="+mode)
	}
	env := acp.OverrideEnv(baseEnv, overrides)

	releaseHostHome := func() {}
	if launch.Credential.Kind == harness.CredentialCodexHost {
		var lockErr error
		releaseHostHome, lockErr = a.acquireHostHome(ctx)
		if lockErr != nil {
			if ctx.Err() != nil {
				return harness.Result{Phase: "cancelled", SessionID: launch.SessionID}, nil
			}
			return result, lockErr
		}
		defer releaseHostHome()
	}
	procHandle, err := a.startServer(ctx, launch.Workdir, env, launch.RegisterProcessScope)
	if err != nil {
		if ctx.Err() != nil && !errors.Is(err, harness.ErrProcessCleanupUnconfirmed) {
			return harness.Result{Phase: "cancelled", SessionID: launch.SessionID}, nil
		}
		return result, err
	}
	defer func() {
		stopErr := procHandle.Stop()
		if stopErr != nil {
			if err != nil {
				err = errors.Join(err, stopErr)
			} else if errors.Is(stopErr, harness.ErrProcessCleanupUnconfirmed) {
				err = stopErr
			}
		}
		if ctx.Err() != nil && err == nil {
			result.Phase = "cancelled"
		}
	}()

	expandedSecrets := acp.ExpandSecrets(secrets)
	state := &acp.RunState{
		ShortName:    "codex",
		DisplayName:  "Codex",
		MsgIDPrefix:  "codex",
		HostAuthHint: "Codex host login expired or missing; sign in with `codex login` on this edge",
		Emit:         emit,
		SessionID:    launch.SessionID,
		AttemptID:    launch.AttemptID,
		Permissions:  launch.Permissions,
		MCPPolicy:    acp.NewMCPToolPolicy(attachedMCP),
		Ctx:          ctx,
		Conn:         procHandle.Conn,
		HostAuth:     launch.Credential.Kind == harness.CredentialCodexHost,
		Secrets:      expandedSecrets,
	}

	initResp, callErr := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(clientCapabilities()), state.Handle)
	if callErr != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.SessionID}, nil
		}
		detailed := acp.WithRedactedStderr(callErr, procHandle.Stderr, state.Secrets)
		return state.ErrorResult(detailed), detailed
	}
	caps := acp.ParseCapabilities(initResp.Result)

	sysPrompt, userPrompt := acp.BuildSystemAndUserPrompts(caps, launch.SystemPrompt, launch.Instructions)
	sessionResp, callErr := acp.OpenSession(ctx, procHandle.Conn, caps, acp.OpenSessionParams{
		SessionID:    launch.SessionID,
		Cwd:          launch.Workdir,
		MCPServers:   mcpServers,
		SystemPrompt: sysPrompt,
	}, state.Handle)
	if callErr != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.SessionID}, nil
		}
		if acp.NeedsInput(callErr) {
			return acp.NeedsInputResult(state, callErr), nil
		}
		if acp.IsAuthRPCError(callErr) {
			return state.AuthResult(callErr), nil
		}
		if launch.SessionID != "" && acp.IsMissingSessionError(callErr) {
			return state.MissingSessionResult(callErr), nil
		}
		detailed := acp.WithRedactedStderr(callErr, procHandle.Stderr, state.Secrets)
		return state.ErrorResult(detailed), detailed
	}

	responseSessionID := acp.ExtractSessionID(sessionResp.Result)
	if launch.SessionID != "" && responseSessionID == "" {
		responseSessionID = launch.SessionID
	}
	if responseSessionID == "" {
		return state.ErrorResult(errors.New("codex ACP session response did not include a sessionId")), nil
	}
	if state.SessionID != "" && state.SessionID != responseSessionID {
		return state.ErrorResult(fmt.Errorf("codex ACP session response referenced foreign session %q", responseSessionID)), nil
	}
	state.SessionID = responseSessionID
	releaseHostHome()

	if err := state.EmitEvent(harness.Event{
		Type:      "session",
		SessionID: state.SessionID,
		Message:   "Codex session ready",
		Data:      acp.JSONSystemInitPayload(),
	}); err != nil {
		return result, err
	}

	setConfigOption := func(configID, value string) (json.RawMessage, harness.Result, bool, error) {
		resp, callErr := acp.SetConfigOption(ctx, procHandle.Conn, state.SessionID, configID, value, state.Handle)
		if callErr == nil {
			return resp.Result, harness.Result{}, false, nil
		}
		if ctx.Err() != nil {
			return nil, harness.Result{Phase: "cancelled", SessionID: state.SessionID}, true, nil
		}
		if acp.NeedsInput(callErr) {
			return nil, acp.NeedsInputResult(state, callErr), true, nil
		}
		if acp.IsAuthRPCError(callErr) {
			return nil, state.AuthResult(callErr), true, nil
		}
		if configID == "mode" && acp.IsRPCMethodNotFound(callErr) {
			return nil, harness.Result{}, false, nil
		}
		detailed := acp.WithRedactedStderr(callErr, procHandle.Stderr, state.Secrets)
		return nil, state.ErrorResult(detailed), true, detailed
	}

	configOptionsRaw := sessionResp.Result
	if mode := a.acpAgentModeFor(effectiveMode); mode != "" {
		if respRaw, res, stop, err := setConfigOption("mode", mode); stop {
			return res, err
		} else if len(acp.ExtractConfigOptions(respRaw)) > 0 {
			configOptionsRaw = respRaw
		}
	}

	if model := a.model(launch); model != "" {
		if respRaw, res, stop, err := setConfigOption("model", model); stop {
			return res, err
		} else if len(acp.ExtractConfigOptions(respRaw)) > 0 {
			configOptionsRaw = respRaw
		}
	}

	if effort := strings.TrimSpace(launch.ReasoningEffort); effort != "" {
		effortOptionID, err := validateEffortOption(configOptionsRaw, effort)
		if err != nil {
			return state.ErrorResult(err), err
		}
		if _, res, stop, err := setConfigOption(effortOptionID, effort); stop {
			return res, err
		}
	}

	promptParams := map[string]any{
		"sessionId": state.SessionID,
		"prompt": []map[string]any{{
			"type": "text",
			"text": userPrompt,
		}},
	}
	promptResp, callErr := procHandle.Conn.PromptWithExtSteer(
		ctx,
		promptParams,
		launch.Steer,
		acp.SteerExtMethod,
		func(instructions string) map[string]any {
			return acp.ExtSteerParams(state.SessionID, instructions)
		},
		state.OnSteerAccepted,
		state.Handle,
		func() {
			_ = procHandle.Conn.Notify("session/cancel", map[string]any{"sessionId": state.SessionID})
		},
	)
	if callErr != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.SessionID}, nil
		}
		if acp.NeedsInput(callErr) {
			return acp.NeedsInputResult(state, callErr), nil
		}
		if acp.IsAuthRPCError(callErr) {
			return state.AuthResult(callErr), nil
		}
		detailed := acp.WithRedactedStderr(callErr, procHandle.Stderr, state.Secrets)
		return state.ErrorResult(detailed), detailed
	}

	return state.CompletePrompt(promptResp.Result)
}

func (a *Adapter) resolveLaunchAuth(launch harness.Launch) (home string, writeEphemeral, removeTargetHome bool, blocker string, err error) {
	cred := launch.Credential
	switch cred.Kind {
	case harness.CredentialCodexHost:
		if !a.cfg.AllowHostAuth {
			return "", false, false, "host-authenticated Codex is not enabled on this edge", nil
		}
		if strings.TrimSpace(cred.Value) != "" {
			return "", false, false, "", errors.New("codex-host credential must not carry a secret value")
		}
		return a.cfg.Home, false, false, "", nil
	case harness.CredentialCodexAuth:
		if cred.Empty() {
			return "", false, false, "Codex authentication was not supplied with this attempt", nil
		}
		if len(cred.Value) > maxCodexAuthBytes {
			return "", false, false, "Codex authentication payload exceeds the supported size", nil
		}
		if !isCodexAuthSession(cred.Value) {
			return "", false, false, "Codex authentication payload is not a Codex auth.json object", nil
		}
		authRoot := a.persistentBYOAuthHome()
		if authRoot == "" {
			launchHome, mkErr := os.MkdirTemp("", "railgrid-codex-auth-home-*")
			if mkErr != nil {
				return "", false, false, "", fmt.Errorf("creating codex launch home: %w", mkErr)
			}
			if chErr := os.Chmod(launchHome, 0o700); chErr != nil {
				_ = os.RemoveAll(launchHome)
				return "", false, false, "", fmt.Errorf("protecting codex launch home: %w", chErr)
			}
			return launchHome, true, true, "", nil
		}
		if err := ensureAuthContainerDir(authRoot); err != nil {
			return "", false, false, "", err
		}
		if taskID := strings.TrimSpace(launch.TaskID); taskID != "" {
			tasksDir := filepath.Join(authRoot, "tasks")
			if err := ensureAuthContainerDir(tasksDir); err != nil {
				return "", false, false, "", err
			}
			sum := sha256.Sum256([]byte(taskID))
			taskHome := filepath.Join(tasksDir, hex.EncodeToString(sum[:12]))
			if strings.TrimSpace(launch.SessionID) != "" {
				if _, statErr := os.Stat(taskHome); errors.Is(statErr, os.ErrNotExist) && hasLegacyCodexSessions(authRoot) {
					return authRoot, true, false, "", nil
				}
			}
			return taskHome, true, false, "", nil
		}
		launchesDir := filepath.Join(authRoot, "launches")
		if err := ensureAuthContainerDir(launchesDir); err != nil {
			return "", false, false, "", err
		}
		launchHome, mkErr := os.MkdirTemp(launchesDir, "launch-*")
		if mkErr != nil {
			return "", false, false, "", fmt.Errorf("creating codex launch home: %w", mkErr)
		}
		if chErr := os.Chmod(launchHome, 0o700); chErr != nil {
			_ = os.RemoveAll(launchHome)
			return "", false, false, "", fmt.Errorf("protecting codex launch home: %w", chErr)
		}
		return launchHome, true, true, "", nil
	default:
		if cred.Empty() {
			return "", false, false, "Codex authentication was not supplied with this attempt", nil
		}
		return "", false, false, fmt.Sprintf("Codex authentication requires a %s or %s credential", harness.CredentialCodexAuth, harness.CredentialCodexHost), nil
	}
}

func (a *Adapter) persistentBYOAuthHome() string {
	if base := strings.TrimSpace(a.cfg.CredentialStateDir); base != "" {
		return filepath.Join(base, "auth-home")
	}
	if base := strings.TrimSpace(a.cfg.Home); base != "" {
		return filepath.Clean(base) + ".auth-home"
	}
	return ""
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

func extractCodexAuthSecrets(raw string) []string {
	out := []string{raw}
	var parsed any
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return out
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				lk := strings.ToLower(k)
				if s, ok := val.(string); ok {
					if len(s) >= 8 && (strings.Contains(lk, "key") || strings.Contains(lk, "token") || strings.Contains(lk, "secret") || strings.Contains(lk, "auth")) {
						out = append(out, s)
					}
					continue
				}
				walk(val)
			}
		case []any:
			for _, elem := range x {
				walk(elem)
			}
		}
	}
	walk(parsed)
	return out
}

func validateEffortOption(raw json.RawMessage, effort string) (string, error) {
	opts := acp.ExtractConfigOptions(raw)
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

func hasLegacyCodexSessions(authRoot string) bool {
	entries, err := os.ReadDir(authRoot)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "sessions" && entry.IsDir() {
			return true
		}
		if name == "history.jsonl" {
			return true
		}
		if strings.HasPrefix(name, "state") && strings.Contains(name, ".sqlite") {
			return true
		}
	}
	return false
}

func (a *Adapter) maybePruneAuthTaskHomes(now time.Time) {
	a.authPruneMu.Lock()
	if !a.lastAuthPrune.IsZero() && now.Sub(a.lastAuthPrune) < authTaskPruneInterval {
		a.authPruneMu.Unlock()
		return
	}
	a.lastAuthPrune = now
	a.authPruneMu.Unlock()
	a.pruneAuthTaskHomes(now)
}

func (a *Adapter) pruneAuthTaskHomes(now time.Time) {
	authRoot := a.persistentBYOAuthHome()
	if authRoot == "" {
		return
	}
	tasksDir := filepath.Join(authRoot, "tasks")
	entries, err := os.ReadDir(tasksDir)
	if err != nil {
		return
	}
	type candidate struct {
		path    string
		modTime time.Time
		expired bool
	}
	var candidates []candidate
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		mod := info.ModTime()
		candidates = append(candidates, candidate{
			path:    filepath.Join(tasksDir, entry.Name()),
			modTime: mod,
			expired: authTaskHomeRetention > 0 && now.Sub(mod) > authTaskHomeRetention,
		})
	}
	var remove []string
	var active []candidate
	for _, c := range candidates {
		if c.expired {
			remove = append(remove, c.path)
		} else {
			active = append(active, c)
		}
	}
	if maxAuthTaskHomes >= 0 && len(active) > maxAuthTaskHomes {
		slices.SortFunc(active, func(a, b candidate) int {
			return a.modTime.Compare(b.modTime)
		})
		for _, c := range active[:len(active)-maxAuthTaskHomes] {
			remove = append(remove, c.path)
		}
	}
	for _, path := range remove {
		release, ok := a.homeLocks.TryAcquire(path)
		if !ok {
			continue
		}
		_ = os.RemoveAll(path)
		release()
	}
}

func ensureAuthContainerDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" || !filepath.IsAbs(dir) {
		return fmt.Errorf("codex auth container directory must be absolute: %q", dir)
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("codex auth container directory must not be a symlink: %q", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("codex auth container path is not a directory: %q", dir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect codex auth container directory: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating codex auth container directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("protecting codex auth container directory: %w", err)
	}
	return nil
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

func isCodexAuthSession(value string) bool {
	decoder := json.NewDecoder(strings.NewReader(value))
	var payload map[string]json.RawMessage
	if err := decoder.Decode(&payload); err != nil || payload == nil {
		return false
	}
	var extra any
	return errors.Is(decoder.Decode(&extra), io.EOF)
}

func writeAuthSession(home, value string) (string, error) {
	path := filepath.Join(home, codexAuthFileName)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("codex runner home entry %q must be a regular file", codexAuthFileName)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspecting codex auth session: %w", err)
	}
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		return "", fmt.Errorf("writing codex auth session: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("protecting codex auth session: %w", err)
	}
	return path, nil
}

func hostAuthFileSignature(home string) string {
	path := filepath.Join(home, codexAuthFileName)
	info, err := os.Stat(path)
	if err != nil {
		return "0;"
	}
	return fmt.Sprintf("1:%d:%d;", info.Size(), info.ModTime().UnixNano())
}
