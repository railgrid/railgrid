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
// over stdin/stdout and stops the process group when the turn ends. Three
// authentication modes are supported:
//
//   - antigravity-apikey: injects GEMINI_API_KEY and sets modelProvider=gemini
//     inside a separate stateless home so it can never fall back to host auth.
//   - antigravity-adc: materializes an ephemeral 0600 ADC JSON file in a
//     per-launch scratch directory, sets GOOGLE_APPLICATION_CREDENTIALS and
//     AGY_ADC_AUTH=true inside a separate stateless home, and deletes the file
//     before returning.
//   - antigravity-host: explicitly opted-in host-managed login cached inside
//     Config.Home via `railgrid-agent harness login antigravity`. Refused
//     unless Config.AllowHostAuth is true.
package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// unsafeHomeEntries are interactive customization entries refused at the root
// of the runner home and directly inside .gemini, .gemini/antigravity-cli,
// and .agents (along with any symlinks in those directories). agy's own
// auto-managed .gemini/config and .gemini/antigravity-cli/builtin trees are
// left alone.
var unsafeHomeEntries = map[string]struct{}{ //nolint:gochecknoglobals // immutable worker-home policy
	"hooks.json":      {},
	"mcp_config.json": {},
	"plugins":         {},
}

// Config selects the Antigravity CLI executable and its isolated worker home.
type Config struct {
	Environment harness.EnvironmentConfig
	Binary      string
	// Home is a runner-owned directory holding host-auth state and settings.
	// It must be absolute, non-symlink, and 0700.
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
	// AllowHostAuth permits CredentialAntigravityHost launches using cached
	// credentials in Home. False (default) refuses host-auth launches.
	AllowHostAuth bool
}

// Adapter is the Antigravity ACP implementation of harness.Adapter.
type Adapter struct {
	cfg Config

	homeLocks              acp.HomeLocks
	hostAuthMu             sync.Mutex
	hostAuthCacheState     string
	hostAuthCacheSig       string
	hostAuthCacheAt        time.Time
	hostAuthCacheModels    []harness.Model
	hostAuthCacheModelsSig string
	hostAuthCacheModelsAt  time.Time
}

func (a *Adapter) acquireHostHome(ctx context.Context) (func(), error) {
	return a.homeLocks.Acquire(ctx, a.cfg.Home)
}

var (
	_ harness.Adapter            = (*Adapter)(nil)
	_ harness.HostAuthProber     = (*Adapter)(nil)
	_ harness.ModelCatalogProber = (*Adapter)(nil)
	_ harness.SteerCapable       = (*Adapter)(nil)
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
	return &Adapter{cfg: cfg}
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
	if err := ensureHomeDir(a.cfg.Home); err != nil {
		return info, err
	}
	if err := a.cfg.Environment.ValidateForWorktreeRoot(a.cfg.WorktreeRoot); err != nil {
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
		info.Reasons = append(info.Reasons, fmt.Sprintf("expected Antigravity %s, found %s", a.cfg.ExpectedVersion, version))
	}

	probeHome := filepath.Clean(a.cfg.Home) + ".probe-home"
	if err := ensureHomeDir(probeHome); err != nil {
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
	env := a.cfg.Environment.Apply(safeEnv(homeForProbe))
	procHandle, err := a.startServer(ctx, probeHome, []string{"acp", "--disable-telemetry", "--log-file", os.DevNull}, env)
	if err != nil {
		return info, err
	}
	defer func() { _ = procHandle.Stop() }()

	if _, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(nil), nil); err != nil {
		return info, fmt.Errorf("probing Antigravity ACP handshake: %w", acp.WithStderr(err, procHandle.Stderr))
	}
	if a.cfg.AllowHostAuth {
		sig := hostAuthFileSignature(a.cfg.Home)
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

func (a *Adapter) probeVersion(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, a.cfg.Binary, "--version") //nolint:gosec // operator-configured binary
	cmd.Env = a.cfg.Environment.Apply(safeEnv(filepath.Clean(a.cfg.Home) + ".probe-home"))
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
	sig := hostAuthFileSignature(a.cfg.Home)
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
	sig = hostAuthFileSignature(a.cfg.Home)
	if a.hostAuthCacheState != "" && a.hostAuthCacheSig == sig && time.Since(a.hostAuthCacheAt) < hostAuthCacheTTL {
		cached := a.hostAuthCacheState
		a.hostAuthMu.Unlock()
		return cached
	}
	a.hostAuthMu.Unlock()

	state, definitive := "", false
	var env []string
	if err := ensureHomeDir(a.cfg.Home); err == nil {
		probeHome := filepath.Clean(a.cfg.Home) + ".probe-home"
		if err := ensureHomeDir(probeHome); err == nil {
			env = a.cfg.Environment.Apply(safeEnv(a.cfg.Home))
			if procHandle, err := a.startServer(ctx, probeHome, []string{"acp", "--disable-telemetry", "--log-file", os.DevNull}, env); err == nil {
				func() {
					defer func() { _ = procHandle.Stop() }()
					if _, err := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(nil), nil); err == nil {
						state, definitive = a.probeHostAuth(ctx, procHandle.Conn, env)
					}
				}()
			}
		}
	}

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
	sig := hostAuthFileSignature(a.cfg.Home)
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
	sig = hostAuthFileSignature(a.cfg.Home)
	a.hostAuthMu.Lock()
	if a.hostAuthCacheState == hostAuthReady && a.hostAuthCacheModelsSig == sig && time.Since(a.hostAuthCacheModelsAt) < modelCatalogCacheTTL && !a.hostAuthCacheModelsAt.IsZero() {
		cached := harness.CloneModels(a.hostAuthCacheModels)
		a.hostAuthMu.Unlock()
		return cached, nil
	}
	a.hostAuthMu.Unlock()

	if err := ensureHomeDir(a.cfg.Home); err != nil {
		return nil, err
	}
	env := a.cfg.Environment.Apply(safeEnv(a.cfg.Home))
	models, err := a.probeModels(ctx, env)
	if err != nil {
		return nil, err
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
	if err := ensureHomeDir(a.cfg.Home); err != nil {
		return result, err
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
		defer func() { result, err = acp.RedactResult(result, err, prep.secrets) }()
	}
	defer func() {
		if cleanErr := prep.cleanup(); cleanErr != nil {
			if err == nil {
				err = cleanErr
			} else {
				err = errors.Join(err, cleanErr)
			}
		}
	}()

	launch.Instructions = harness.AppendInputFiles(launch.Instructions, launch.InputFiles)
	if len(launch.AdditionalDirs) > 0 {
		launch.Instructions += "\n\nAdditional workspace folders attached to this session:\n- " + strings.Join(launch.AdditionalDirs, "\n- ")
	}

	args := a.acpArgs(mode, prep.logPath, prep.home)
	env := acp.OverrideEnv(a.cfg.Environment.Apply(safeHostEnv()), prep.env)

	releaseHome, lockErr := a.homeLocks.Acquire(ctx, prep.home)
	if lockErr != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: launch.SessionID}, nil
		}
		return result, lockErr
	}
	defer releaseHome()
	if err := a.writeRunnerSettings(prep.home, prep.modelProvider); err != nil {
		return result, err
	}
	launchStartedAt := time.Now()
	procHandle, err := a.startServer(ctx, launch.Workdir, args, env)
	if err != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: launch.SessionID}, nil
		}
		return result, err
	}
	defer func() {
		stopErr := procHandle.Stop()
		// The turn's outcome is already known from the ACP response; the child's
		// exit status after stdin closes must not turn a completed turn into a
		// failed one. Surface stop problems only when the turn itself failed.
		if stopErr != nil && err != nil {
			err = errors.Join(err, stopErr)
		}
		if ctx.Err() != nil && err == nil {
			result.Phase = "cancelled"
		}
	}()

	state := newRunState(emit, launch.SessionID, launch.AttemptID, launch.Permissions, ctx, procHandle.Conn, launch.Credential.Kind == harness.CredentialAntigravityHost)
	state.Secrets = acp.ExpandSecrets(prep.secrets)

	initResp, callErr := procHandle.Conn.Call(ctx, "initialize", acp.InitializeParams(clientCapabilities()), state.handle)
	if callErr != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.sessionID}, nil
		}
		detailed := acp.WithRedactedStderr(callErr, procHandle.Stderr, state.Secrets)
		return state.ErrorResult(detailed), detailed
	}
	caps := acp.ParseCapabilities(initResp.Result)

	// Nothing here tells an MCP tool call's permission prompt from any other
	// and pre-approves by tool name, so a server that pre-approves only some
	// of its tools is not attached.
	attachedMCP := harness.SelfGated(launch.Credential.MCPServers)
	mcpServers, err := acp.EncodeMCPServers(attachedMCP)
	if err != nil {
		return result, err
	}
	state.MCPPolicy = acp.NewMCPToolPolicy(attachedMCP)

	sysPrompt, userPrompt := acp.BuildSystemAndUserPrompts(caps, launch.SystemPrompt, launch.Instructions)
	sessionResp, callErr := acp.OpenSession(ctx, procHandle.Conn, caps, acp.OpenSessionParams{
		SessionID:    launch.SessionID,
		Cwd:          launch.Workdir,
		MCPServers:   mcpServers,
		SystemPrompt: sysPrompt,
	}, state.handle)
	if callErr != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.sessionID}, nil
		}
		if acp.NeedsInput(callErr) {
			return acp.NeedsInputResult(state.RunState, callErr), nil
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
		return state.ErrorResult(errors.New("antigravity ACP session response did not include a sessionId")), nil
	}
	if state.SessionID != "" && state.SessionID != responseSessionID {
		return state.ErrorResult(fmt.Errorf("antigravity ACP session response referenced foreign session %q", responseSessionID)), nil
	}
	state.SessionID = responseSessionID
	state.sessionID = responseSessionID
	releaseHome()

	if err := state.EmitEvent(harness.Event{
		Type:      "session",
		SessionID: state.SessionID,
		Message:   "Antigravity session ready",
		Data:      acp.JSONSystemInitPayload(),
	}); err != nil {
		return result, err
	}

	setConfigOption := func(configID, value string) (harness.Result, bool, error) {
		_, callErr := acp.SetConfigOption(ctx, procHandle.Conn, state.SessionID, configID, value, state.handle)
		if callErr == nil {
			return harness.Result{}, false, nil
		}
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.SessionID}, true, nil
		}
		if acp.NeedsInput(callErr) {
			return acp.NeedsInputResult(state.RunState, callErr), true, nil
		}
		if acp.IsAuthRPCError(callErr) {
			return state.AuthResult(callErr), true, nil
		}
		if configID == "mode" && acp.IsRPCMethodNotFound(callErr) {
			return harness.Result{}, false, nil
		}
		detailed := acp.WithRedactedStderr(callErr, procHandle.Stderr, state.Secrets)
		return state.ErrorResult(detailed), true, detailed
	}

	switch mode {
	case PermissionAcceptEdits:
		if sessionSupportsMode(sessionResp.Result, "accept-edits") {
			if res, stop, err := setConfigOption("mode", "accept-edits"); stop {
				return res, err
			}
		}
	case PermissionDefault:
		if sessionSupportsMode(sessionResp.Result, "default") {
			if res, stop, err := setConfigOption("mode", "default"); stop {
				return res, err
			}
		}
	}

	wireModel, wireThinking, err := resolveSessionModelAndEffort(sessionResp.Result, a.model(launch), launch.ReasoningEffort)
	if err != nil {
		return state.ErrorResult(err), err
	}
	if wireModel != "" {
		if res, stop, err := setConfigOption("model", wireModel); stop {
			return res, err
		}
	}

	if wireThinking != "" {
		if res, stop, err := setConfigOption("thinking_level", wireThinking); stop {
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
	promptResp, callErr := procHandle.Conn.PromptWithSteer(
		ctx,
		promptParams,
		launch.Steer,
		func(instructions string) map[string]any {
			return map[string]any{
				"sessionId": state.SessionID,
				"prompt":    []map[string]any{{"type": "text", "text": instructions}},
			}
		},
		state.onSteerAccepted,
		state.handle,
		func() {
			_ = procHandle.Conn.Notify("session/cancel", map[string]any{"sessionId": state.SessionID})
		},
	)
	if callErr != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.SessionID}, nil
		}
		if acp.NeedsInput(callErr) {
			return acp.NeedsInputResult(state.RunState, callErr), nil
		}
		if acp.IsAuthRPCError(callErr) {
			return state.AuthResult(callErr), nil
		}
		detailed := acp.WithRedactedStderr(callErr, procHandle.Stderr, state.Secrets)
		return state.ErrorResult(detailed), detailed
	}

	res, callErr := state.completePrompt(promptResp.Result)
	if callErr == nil && res.Phase == "completed" {
		mediaHome := prep.home
		if strings.TrimSpace(mediaHome) == "" {
			mediaHome = a.cfg.Home
		}
		res.MediaRoots, res.MediaFreshRoots = antigravityMediaRoots(mediaHome, state.SessionID, state.Subagents, launchStartedAt)
	}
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
	args = append(args, "--include-default-customizations=false")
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
	model := strings.TrimSpace(requestedModel)
	effort := strings.TrimSpace(requestedEffort)
	if len(raw) == 0 {
		return model, mapThinkingLevel(effort), nil
	}
	opts := acp.ExtractConfigOptions(raw)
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

func ensureHomeDir(home string) error {
	home = strings.TrimSpace(home)
	if home == "" {
		return errors.New("antigravity runner home is required and must be dedicated to the worker")
	}
	if !filepath.IsAbs(home) {
		return fmt.Errorf("antigravity runner home must be absolute: %q", home)
	}
	if info, err := os.Lstat(home); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("antigravity runner home must not be a symlink: %q", home)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect antigravity runner home: %w", err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("creating antigravity runner home: %w", err)
	}
	if err := os.Chmod(home, 0o700); err != nil {
		return fmt.Errorf("protecting antigravity runner home: %w", err)
	}
	for _, rel := range []string{"", ".gemini", filepath.Join(".gemini", "antigravity-cli"), ".agents"} {
		dir := home
		if rel != "" {
			dir = filepath.Join(home, rel)
		}
		if err := inspectHomeEntries(dir, rel); err != nil {
			return err
		}
	}
	return nil
}

func inspectHomeEntries(dir, rel string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("inspecting antigravity runner home %s: %w", rel, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("antigravity runner home contains symlink %q; use a dedicated worker home", rel)
	}
	if !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("reading antigravity runner home: %w", err)
	}
	for _, entry := range entries {
		display := entry.Name()
		if rel != "" {
			display = filepath.Join(rel, display)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if isAllowedAgyLogSymlink(dir, rel, entry.Name()) {
				continue
			}
			return fmt.Errorf("antigravity runner home contains symlink %q; use a dedicated worker home", display)
		}
		if _, unsafe := unsafeHomeEntries[strings.ToLower(entry.Name())]; unsafe {
			return fmt.Errorf("antigravity runner home contains interactive configuration %q; use a dedicated worker home", display)
		}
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

func isAllowedAgyLogSymlink(dir, rel, name string) bool {
	if rel != filepath.Join(".gemini", "antigravity-cli") || name != "cli.log" {
		return false
	}
	target, err := os.Readlink(filepath.Join(dir, name))
	if err != nil || filepath.IsAbs(target) {
		return false
	}
	clean := filepath.Clean(target)
	return strings.HasPrefix(clean, "log"+string(filepath.Separator))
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

var errWorkdirRejected = errors.New("antigravity launch workdir is not a managed task checkout")

func sessionSupportsMode(raw json.RawMessage, want string) bool {
	if len(raw) == 0 {
		return false
	}
	if opt, ok := acp.FindConfigOption(acp.ExtractConfigOptions(raw), "mode", "mode"); ok {
		for _, o := range opt.Options {
			if strings.TrimSpace(o.Value) == want {
				return true
			}
		}
	}
	var resp struct {
		Modes *struct {
			AvailableModes []struct {
				ID string `json:"id"`
			} `json:"availableModes"`
		} `json:"modes"`
	}
	if json.Unmarshal(raw, &resp) != nil || resp.Modes == nil {
		return false
	}
	return slices.ContainsFunc(resp.Modes.AvailableModes, func(m struct {
		ID string `json:"id"`
	}) bool {
		return m.ID == want
	})
}

func hostAuthFileSignature(home string) string {
	paths := []string{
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
