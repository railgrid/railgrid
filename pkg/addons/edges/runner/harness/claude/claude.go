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
// ends. Three authentication modes are supported:
//
//   - claude-oauth: injects CLAUDE_CODE_OAUTH_TOKEN inside a separate stateless
//     home so it can never fall back to host auth.
//   - claude-apikey: injects ANTHROPIC_API_KEY inside a separate stateless home
//     so it can never fall back to host auth.
//   - claude-host: explicitly opted-in host-managed login cached inside
//     Config.Home via `railgrid-agent harness login claude`. Refused unless
//     Config.AllowHostAuth is true.
//
// Project isolation is enforced via `_meta.claudeCode.options`:
//
//   - settingSources: [] suppresses project .claude/settings.json hooks/rules.
//   - extraArgs passes --strict-mcp-config, --disable-slash-commands, and
//     --no-chrome so only runner-attached MCP servers can be reached.
//   - mode is explicitly set to acceptEdits or bypassPermissions via
//     session/set_config_option so Claude never stays on its default "auto".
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
)

const (
	// HarnessName is what the runner advertises in its capabilities response.
	HarnessName = "claude-code"

	defaultBinary        = "claude-agent-acp"
	droppedMCPServerName = "workspace"

	maxCredentialBytes   = 64 << 10
	processStopGrace     = 750 * time.Millisecond
	processStopTimeout   = 2 * time.Second
	hostAuthCacheTTL     = 60 * time.Second
	modelCatalogCacheTTL = 5 * time.Minute
)

// Host-managed auth states reported on harness.Info.HostAuth.
const (
	hostAuthDisabled      = "disabled"
	hostAuthLoginRequired = "login_required"
	hostAuthReady         = "ready"
)

// A Claude Code home may hold session state and auth credentials managed by
// Claude Code, but never anything that would execute project-controlled code.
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

// PermissionMode names a Claude Code permission mode supported by the runner.
type PermissionMode string

const (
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

// Config selects the Claude Code ACP adapter executable and its isolated home.
type Config struct {
	Environment harness.EnvironmentConfig
	// Binary is the `claude-agent-acp` executable.
	Binary string
	// CLIBinary optionally overrides the underlying `claude` CLI via
	// CLAUDE_CODE_EXECUTABLE. Empty uses the CLI bundled beside claude-agent-acp.
	CLIBinary string
	// Home is a runner-owned CLAUDE_CONFIG_DIR. It must be dedicated to the
	// worker and is created 0700.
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
	// AllowHostAuth permits CredentialClaudeHost launches using cached
	// credentials in Home. False (default) refuses host-auth launches.
	AllowHostAuth bool
}

// Adapter is the Claude Code ACP implementation of harness.Adapter.
type Adapter struct {
	cfg Config

	hostHomeLockOnce       sync.Once
	hostHomeLock           *acp.HostHomeLock
	hostAuthMu             sync.Mutex
	hostAuthCacheState     string
	hostAuthCacheSig       string
	hostAuthCacheAt        time.Time
	hostAuthCacheModels    []harness.Model
	hostAuthCacheModelsSig string
	hostAuthCacheModelsAt  time.Time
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
	if err := a.ensureHome(a.cfg.Home); err != nil {
		return info, err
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

	probeHome := filepath.Clean(a.cfg.Home) + ".probe-home"
	if err := a.ensureHome(probeHome); err != nil {
		return info, err
	}
	homeForProbe := probeHome
	if a.cfg.AllowHostAuth {
		releaseHostHome, lockErr := a.acquireHostHome(ctx)
		if lockErr != nil {
			return info, lockErr
		}
		defer releaseHostHome()
		homeForProbe = a.cfg.Home
	}
	env := a.baseEnv(homeForProbe)
	procHandle, err := a.startServer(ctx, probeHome, env)
	if err != nil {
		return info, err
	}
	defer func() { _ = procHandle.Stop() }()

	if _, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(clientCapabilities()), nil); err != nil {
		return info, fmt.Errorf("probing Claude Code ACP handshake: %w", acp.WithStderr(err, procHandle.Stderr))
	}

	models := a.probeModelsFromConn(ctx, procHandle.Conn, probeHome)
	probedLiveModels := len(models) > 0
	if !probedLiveModels {
		models = defaultClaudeModels()
	}
	info.Models = harness.CloneModels(models)

	if a.cfg.AllowHostAuth {
		sig := hostAuthFileSignature(a.cfg.Home)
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
	probeHome := filepath.Clean(a.cfg.Home) + ".probe-home"
	cmd := exec.CommandContext(ctx, a.cfg.Binary, "--version") //nolint:gosec // operator-configured binary
	cmd.Env = a.baseEnv(probeHome)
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
	sig := hostAuthFileSignature(a.cfg.Home)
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
	sig = hostAuthFileSignature(a.cfg.Home)
	a.hostAuthMu.Lock()
	if a.hostAuthCacheState != "" && a.hostAuthCacheSig == sig && time.Since(a.hostAuthCacheAt) < hostAuthCacheTTL {
		cached := a.hostAuthCacheState
		a.hostAuthMu.Unlock()
		return cached
	}
	a.hostAuthMu.Unlock()

	state, definitive := a.probeHostAuthLocal(ctx)
	if definitive && ctx.Err() == nil {
		sigAfter := hostAuthFileSignature(a.cfg.Home)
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
	sig := hostAuthFileSignature(a.cfg.Home)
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
		sig = hostAuthFileSignature(a.cfg.Home)
		a.hostAuthMu.Lock()
		if a.hostAuthCacheState == hostAuthReady && a.hostAuthCacheModelsSig == sig && !a.hostAuthCacheModelsAt.IsZero() && len(a.hostAuthCacheModels) > 0 {
			cached := harness.CloneModels(a.hostAuthCacheModels)
			a.hostAuthMu.Unlock()
			return cached, nil
		}
		a.hostAuthMu.Unlock()
	}

	probeHome := filepath.Clean(a.cfg.Home) + ".probe-home"
	if err := a.ensureHome(probeHome); err != nil {
		return nil, err
	}
	homeForProbe := probeHome
	if a.cfg.AllowHostAuth {
		if err := a.ensureHome(a.cfg.Home); err == nil {
			homeForProbe = a.cfg.Home
		}
	}
	env := a.baseEnv(homeForProbe)
	procHandle, err := a.startServer(ctx, probeHome, env)
	if err != nil {
		return nil, err
	}
	defer func() { _ = procHandle.Stop() }()
	if _, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(clientCapabilities()), nil); err != nil {
		return nil, err
	}
	models := a.probeModelsFromConn(ctx, procHandle.Conn, probeHome)
	if len(models) == 0 {
		return nil, errors.New("claude ACP model probe returned no models")
	}
	if ctx.Err() == nil {
		sigAfter := hostAuthFileSignature(a.cfg.Home)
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
	if err := a.ensureHome(a.cfg.Home); err != nil {
		return "", false
	}
	env := a.baseEnv(a.cfg.Home)
	if state, definitive := a.probeHostAuthCLI(ctx, env); definitive {
		return state, true
	}
	return probeHostAuthCredentialFiles(a.cfg.Home)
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

func probeHostAuthCredentialFiles(home string) (string, bool) {
	now := time.Now()
	for _, name := range []string{".credentials.json", "credentials.json"} {
		data, err := os.ReadFile(filepath.Join(home, name))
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
	if claudeAccountSignature(filepath.Join(home, ".claude.json")) == "0;" {
		return hostAuthLoginRequired, true
	}
	return "", false
}

func (a *Adapter) probeModelsFromConn(ctx context.Context, conn *acp.Conn, cwd string) []harness.Model {
	meta := sessionMeta(PermissionAcceptEdits, nil, nil)
	raw, err := acp.ProbeSessionOptions(ctx, conn, cwd, meta)
	if err != nil {
		return nil
	}
	return parseClaudeModels(raw)
}

// Run executes one ACP turn (`session/new` or `session/resume`/`session/load`
// followed by `session/prompt`).
func (a *Adapter) Run(ctx context.Context, launch harness.Launch, emit harness.Emit) (result harness.Result, err error) {
	if err := harness.ValidateReasoningEffort(HarnessName, launch.ReasoningEffort); err != nil {
		return result, err
	}
	if err := a.ensureHome(a.cfg.Home); err != nil {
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
		if launch.Credential.Kind == harness.CredentialClaudeHost && !a.cfg.AllowHostAuth {
			phase = "failed"
		}
		return harness.Result{Phase: phase, SessionID: launch.SessionID, Blocker: blocker}, nil
	}
	if len(prep.secrets) > 0 {
		emit = acp.RedactingEmit(emit, prep.secrets)
		launch.Permissions = acp.RedactingPermissionAsker(launch.Permissions, prep.secrets)
		defer func() { result, err = acp.RedactResult(result, err, prep.secrets) }()
	}

	launch.Instructions = harness.AppendInputFiles(launch.Instructions, launch.InputFiles)

	attachedMCP := attachable(launch.Credential.MCPServers)
	mcpServers, err := acp.EncodeMCPServers(attachedMCP)
	if err != nil {
		return result, err
	}
	configuredTools := a.cfg.AllowedTools
	if mode == PermissionDefault {
		configuredTools = nil
	}
	allowedTools := buildAllowedTools(configuredTools, attachedMCP)

	env := acp.OverrideEnv(a.baseEnv(prep.home), prep.env)
	releaseHostHome := func() {}
	if launch.Credential.Kind == harness.CredentialClaudeHost {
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
	procHandle, err := a.startServer(ctx, launch.Workdir, env)
	if err != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: launch.SessionID}, nil
		}
		return result, err
	}
	defer func() {
		stopErr := procHandle.Stop()
		if stopErr != nil && err != nil {
			err = errors.Join(err, stopErr)
		}
		if ctx.Err() != nil && err == nil {
			result.Phase = "cancelled"
		}
	}()

	expandedSecrets := acp.ExpandSecrets(prep.secrets)
	state := &acp.RunState{
		ShortName:    "claude",
		DisplayName:  "Claude Code",
		MsgIDPrefix:  "claude",
		HostAuthHint: "Claude Code host login expired or missing; run `railgrid-agent harness login claude` on this edge",
		Emit:         emit,
		SessionID:    launch.SessionID,
		AttemptID:    launch.AttemptID,
		Permissions:  launch.Permissions,
		MCPPolicy:    acp.NewMCPToolPolicy(attachedMCP),
		Ctx:          ctx,
		Conn:         procHandle.Conn,
		HostAuth:     launch.Credential.Kind == harness.CredentialClaudeHost,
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
	extraDirs := launch.AdditionalDirs
	if launch.InputDir != "" && !slices.Contains(launch.AdditionalDirs, launch.InputDir) {
		extraDirs = append(append([]string(nil), launch.AdditionalDirs...), launch.InputDir)
	}
	sessionResp, callErr := acp.OpenSession(ctx, procHandle.Conn, caps, acp.OpenSessionParams{
		SessionID:    launch.SessionID,
		Cwd:          launch.Workdir,
		MCPServers:   mcpServers,
		Meta:         sessionMeta(mode, allowedTools, extraDirs),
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
		return state.ErrorResult(errors.New("claude ACP session response did not include a sessionId")), nil
	}
	if state.SessionID != "" && state.SessionID != responseSessionID {
		return state.ErrorResult(fmt.Errorf("claude ACP session response referenced foreign session %q", responseSessionID)), nil
	}
	state.SessionID = responseSessionID
	releaseHostHome()

	if err := state.EmitEvent(harness.Event{
		Type:      "session",
		SessionID: state.SessionID,
		Message:   "Claude Code session ready",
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
			if _, modeErr := procHandle.Conn.Call(ctx, "session/set_mode", map[string]any{"sessionId": state.SessionID, "modeId": value}, state.Handle); modeErr == nil || acp.IsRPCMethodNotFound(modeErr) {
				return nil, harness.Result{}, false, nil
			} else if ctx.Err() != nil {
				return nil, harness.Result{Phase: "cancelled", SessionID: state.SessionID}, true, nil
			} else if acp.IsAuthRPCError(modeErr) {
				return nil, state.AuthResult(modeErr), true, nil
			} else {
				detailed := acp.WithRedactedStderr(modeErr, procHandle.Stderr, state.Secrets)
				return nil, state.ErrorResult(detailed), true, detailed
			}
		}
		detailed := acp.WithRedactedStderr(callErr, procHandle.Stderr, state.Secrets)
		return nil, state.ErrorResult(detailed), true, detailed
	}

	// Always set the explicit permission mode so Claude never remains on its
	// default "auto" mode when the edge requested acceptEdits or bypassPermissions.
	configOptionsRaw := sessionResp.Result
	if respRaw, res, stop, err := setConfigOption("mode", string(mode)); stop {
		return res, err
	} else if len(acp.ExtractConfigOptions(respRaw)) > 0 {
		configOptionsRaw = respRaw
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
	}
}

func sessionMeta(mode PermissionMode, allowedTools, additionalDirs []string) map[string]any {
	opts := map[string]any{
		// Block repo-controlled .claude/settings.json hooks, skills, and rules.
		"settingSources":                  []string{},
		"permissionMode":                  string(mode),
		"allowDangerouslySkipPermissions": mode == PermissionBypass,
		"extraArgs": map[string]any{
			"strict-mcp-config":      nil,
			"disable-slash-commands": nil,
			"no-chrome":              nil,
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

func validateEffortOption(raw json.RawMessage, effort string) (string, error) {
	opts := acp.ExtractConfigOptions(raw)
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

// ensureHome creates and validates a runner-owned CLAUDE_CONFIG_DIR.
func (a *Adapter) ensureHome(home string) error {
	if err := a.cfg.Environment.ValidateForWorktreeRoot(a.cfg.WorktreeRoot); err != nil {
		return err
	}
	home = strings.TrimSpace(home)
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

const maxBuiltinPluginStateBytes = 64 << 10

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

func (a *Adapter) validateWorkdir(workdir string) error {
	if strings.TrimSpace(a.cfg.WorktreeRoot) == "" && len(a.cfg.AllowedWorkdirs) == 0 {
		return nil
	}
	if _, ok := acp.MatchAllowedWorkdir(workdir, a.cfg.AllowedWorkdirs); ok {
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

const maxClaudeJSONInspectBytes = 512 << 10

func claudeAccountSignature(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return "0;"
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxClaudeJSONInspectBytes+1))
	if err != nil || len(data) > maxClaudeJSONInspectBytes {
		return "0;"
	}
	var doc struct {
		OAuthAccount json.RawMessage `json:"oauthAccount"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return "0;"
	}
	trimmed := bytes.TrimSpace(doc.OAuthAccount)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "0;"
	}
	sum := sha256.Sum256(trimmed)
	return "1:" + hex.EncodeToString(sum[:]) + ";"
}

func hostAuthFileSignature(home string) string {
	paths := []string{
		filepath.Join(home, ".credentials.json"),
		filepath.Join(home, "credentials.json"),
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
	b.WriteString(claudeAccountSignature(filepath.Join(home, ".claude.json")))
	return b.String()
}
