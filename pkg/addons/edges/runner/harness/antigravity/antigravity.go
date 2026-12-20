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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/proc"
)

const (
	// HarnessName is what the runner advertises in its capabilities response.
	HarnessName = "antigravity"

	defaultBinary        = "agy"
	maxEventData         = 64 << 10
	maxWireLine          = 2 << 20
	maxMessageText       = 8 << 10
	processStopGrace     = 750 * time.Millisecond
	processStopTimeout   = 2 * time.Second
	interruptTimeout     = 1500 * time.Millisecond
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
	// when configured.
	WorktreeRoot string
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

	hostAuthMu            sync.Mutex
	hostAuthCacheState    string
	hostAuthCacheSig      string
	hostAuthCacheAt       time.Time
	hostAuthCacheModels   []harness.Model
	hostAuthCacheModelsAt time.Time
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
		homeForProbe = a.cfg.Home
	}
	env := a.cfg.Environment.Apply(safeEnv(homeForProbe))
	procHandle, err := a.startServer(ctx, probeHome, []string{"acp", "--disable-telemetry", "--log-file", os.DevNull}, env)
	if err != nil {
		return info, err
	}
	defer func() { _ = procHandle.stop() }()

	if _, err := procHandle.conn.call(ctx, "initialize", initializeParams(), nil); err != nil {
		return info, fmt.Errorf("probing Antigravity ACP handshake: %w", withStderr(err, procHandle.stderr))
	}
	if a.cfg.AllowHostAuth {
		sig := hostAuthFileSignature(a.cfg.Home)
		if state, definitive := a.probeHostAuth(ctx, procHandle.conn, env); definitive {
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

	state, definitive := "", false
	var env []string
	if err := ensureHomeDir(a.cfg.Home); err == nil {
		probeHome := filepath.Clean(a.cfg.Home) + ".probe-home"
		if err := ensureHomeDir(probeHome); err == nil {
			env = a.cfg.Environment.Apply(safeEnv(a.cfg.Home))
			if procHandle, err := a.startServer(ctx, probeHome, []string{"acp", "--disable-telemetry", "--log-file", os.DevNull}, env); err == nil {
				func() {
					defer func() { _ = procHandle.stop() }()
					if _, err := procHandle.conn.call(ctx, "initialize", initializeParams(), nil); err == nil {
						state, definitive = a.probeHostAuth(ctx, procHandle.conn, env)
					}
				}()
			}
		}
	}

	if definitive && ctx.Err() == nil {
		a.hostAuthMu.Lock()
		prevSig := a.hostAuthCacheSig
		a.hostAuthCacheState = state
		a.hostAuthCacheSig = sig
		a.hostAuthCacheAt = time.Now()
		if state != hostAuthReady || sig != prevSig {
			a.hostAuthCacheModels = nil
			a.hostAuthCacheModelsAt = time.Time{}
		}
		a.hostAuthMu.Unlock()
		return state
	}
	a.hostAuthMu.Lock()
	cached := a.hostAuthCacheState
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
	if a.hostAuthCacheState == hostAuthReady && a.hostAuthCacheSig == sig && time.Since(a.hostAuthCacheModelsAt) < modelCatalogCacheTTL && !a.hostAuthCacheModelsAt.IsZero() {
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
		a.hostAuthMu.Lock()
		a.hostAuthCacheModels = harness.CloneModels(models)
		a.hostAuthCacheModelsAt = time.Now()
		if a.hostAuthCacheSig == "" {
			a.hostAuthCacheSig = sig
		}
		a.hostAuthMu.Unlock()
	}
	return models, nil
}

func (a *Adapter) probeModels(ctx context.Context, env []string) ([]harness.Model, error) {
	cmd := exec.CommandContext(ctx, a.cfg.Binary, "models", "--log-file", os.DevNull) //nolint:gosec // operator-configured binary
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
func (a *Adapter) probeHostAuth(ctx context.Context, conn *rpcConn, env []string) (string, bool) {
	_, err := conn.call(ctx, "session/list", map[string]any{}, nil)
	if err == nil {
		return hostAuthReady, true
	}
	if isAuthRPCError(err) {
		return hostAuthLoginRequired, true
	}
	// If session/list is not implemented (-32601) by an older ACP build,
	// query `agy models` (non-billable) in the same host home.
	var rpcErr *rpcError
	if errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
		cmd := exec.CommandContext(ctx, a.cfg.Binary, "models", "--log-file", os.DevNull) //nolint:gosec // operator-configured binary
		cmd.Env = env
		if out, mErr := cmd.CombinedOutput(); mErr == nil {
			return hostAuthReady, true
		} else if isAuthOutput(out) {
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
	defer func() {
		if cleanErr := prep.cleanup(); cleanErr != nil {
			if err == nil {
				err = cleanErr
			} else {
				err = errors.Join(err, cleanErr)
			}
		}
	}()

	if len(prep.secrets) > 0 {
		emit = redactingEmit(emit, prep.secrets)
		defer func() { result, err = redactResult(result, err, prep.secrets) }()
	}

	launch.Instructions = harness.AppendInputFiles(launch.Instructions, launch.InputFiles)

	args := a.acpArgs(mode, prep.logPath)
	env := a.cfg.Environment.Apply(safeEnv(prep.home))
	env = append(env, prep.env...)

	procHandle, err := a.startServer(ctx, launch.Workdir, args, env)
	if err != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: launch.SessionID}, nil
		}
		return result, err
	}
	defer func() {
		stopErr := procHandle.stop()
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

	state := &runState{
		emit:        emit,
		sessionID:   launch.SessionID,
		attemptID:   launch.AttemptID,
		permissions: launch.Permissions,
		ctx:         ctx,
		conn:        procHandle.conn,
		hostAuth:    launch.Credential.Kind == harness.CredentialAntigravityHost,
	}

	initResp, callErr := procHandle.conn.call(ctx, "initialize", initializeParams(), state.handle)
	if callErr != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.sessionID}, nil
		}
		detailed := withStderr(callErr, procHandle.stderr)
		return state.errorResult(detailed), detailed
	}
	nativeSystemPrompt := supportsSystemPromptAppend(initResp.Result)
	promptCaps := parsePromptCapabilities(initResp.Result)

	// Nothing here tells an MCP tool call's permission prompt from any other
	// and pre-approves by tool name, so a server that pre-approves only some
	// of its tools is not attached.
	mcpServers, err := acpMCPServers(harness.SelfGated(launch.Credential.MCPServers))
	if err != nil {
		return result, err
	}

	sessionMethod := "session/new"
	sessionParams := map[string]any{
		"cwd":        launch.Workdir,
		"mcpServers": mcpServers,
	}
	if nativeSystemPrompt {
		appendText := clarificationSystemPrompt
		if sys := strings.TrimSpace(launch.SystemPrompt); sys != "" {
			appendText = sys + "\n\n" + clarificationSystemPrompt
		}
		sessionParams["_meta"] = map[string]any{
			"antigravity": map[string]any{
				"systemPrompt": map[string]any{
					"append": appendText,
				},
			},
		}
	}
	if launch.SessionID != "" {
		sessionMethod = "session/resume"
		sessionParams["sessionId"] = launch.SessionID
	}

	sessionResp, callErr := procHandle.conn.call(ctx, sessionMethod, sessionParams, state.handle)
	if callErr != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.sessionID}, nil
		}
		if needsInput(callErr) {
			return needsInputResult(state, callErr), nil
		}
		if isAuthRPCError(callErr) {
			return state.authResult(callErr), nil
		}
		if launch.SessionID != "" && isMissingSessionError(callErr) {
			return state.missingSessionResult(callErr), nil
		}
		detailed := withStderr(callErr, procHandle.stderr)
		return state.errorResult(detailed), detailed
	}

	responseSessionID := extractSessionID(sessionResp.Result)
	if launch.SessionID != "" && responseSessionID == "" {
		responseSessionID = launch.SessionID
	}
	if responseSessionID == "" {
		return state.errorResult(errors.New("antigravity ACP session response did not include a sessionId")), nil
	}
	if state.sessionID != "" && state.sessionID != responseSessionID {
		return state.errorResult(fmt.Errorf("antigravity ACP session response referenced foreign session %q", responseSessionID)), nil
	}
	state.sessionID = responseSessionID

	if err := state.emitEvent(harness.Event{
		Type:      "session",
		SessionID: state.sessionID,
		Message:   "Antigravity session ready",
		Data:      jsonSystemInitPayload(),
	}); err != nil {
		return result, err
	}

	setConfigOption := func(configID, value string) (harness.Result, bool, error) {
		_, callErr := procHandle.conn.call(ctx, "session/set_config_option", map[string]any{
			"sessionId": state.sessionID,
			"configId":  configID,
			"value":     value,
		}, state.handle)
		if callErr == nil {
			return harness.Result{}, false, nil
		}
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.sessionID}, true, nil
		}
		if needsInput(callErr) {
			return needsInputResult(state, callErr), true, nil
		}
		if isAuthRPCError(callErr) {
			return state.authResult(callErr), true, nil
		}
		var rpcErr *rpcError
		if configID == "mode" && errors.As(callErr, &rpcErr) && rpcErr.Code == -32601 {
			return harness.Result{}, false, nil
		}
		detailed := withStderr(callErr, procHandle.stderr)
		return state.errorResult(detailed), true, detailed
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
		return state.errorResult(err), err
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

	promptText := launch.Instructions
	if !nativeSystemPrompt {
		if sys := strings.TrimSpace(launch.SystemPrompt); sys != "" {
			promptText = "[standing instructions]\n" + sys + "\n\n" + clarificationPreamble + launch.Instructions
		} else {
			promptText = clarificationPreamble + launch.Instructions
		}
	}
	promptParams := map[string]any{
		"sessionId": state.sessionID,
		"prompt":    buildPromptBlocks(promptText, launch.Workdir, launch.InputFiles, promptCaps),
	}
	promptResp, callErr := procHandle.conn.promptWithSteer(
		ctx,
		promptParams,
		launch.Steer,
		func(instructions string) map[string]any {
			return map[string]any{
				"sessionId": state.sessionID,
				"prompt":    []map[string]any{{"type": "text", "text": instructions}},
			}
		},
		state.onSteerAccepted,
		state.handle,
		func() {
			_ = procHandle.conn.notify("session/cancel", map[string]any{"sessionId": state.sessionID})
		},
	)
	if callErr != nil {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.sessionID}, nil
		}
		if needsInput(callErr) {
			return needsInputResult(state, callErr), nil
		}
		if isAuthRPCError(callErr) {
			return state.authResult(callErr), nil
		}
		detailed := withStderr(callErr, procHandle.stderr)
		return state.errorResult(detailed), detailed
	}

	return state.completePrompt(promptResp.Result)
}

func (a *Adapter) acpArgs(mode PermissionMode, logPath string) []string {
	args := []string{
		"acp",
		"--process-per-session",
		"--disable-telemetry",
		"--sandbox",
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
	model := strings.TrimSpace(requestedModel)
	effort := strings.TrimSpace(requestedEffort)
	if model == "" {
		return "", mapThinkingLevel(effort), nil
	}
	if len(raw) == 0 {
		return model, mapThinkingLevel(effort), nil
	}
	var resp struct {
		ConfigOptions []struct {
			ID      string `json:"id"`
			Options []struct {
				Value string `json:"value"`
			} `json:"options"`
		} `json:"configOptions"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return model, mapThinkingLevel(effort), nil
	}
	var modelOptions []string
	hasThinkingOption := false
	for _, opt := range resp.ConfigOptions {
		switch opt.ID {
		case "model":
			for _, o := range opt.Options {
				if v := strings.TrimSpace(o.Value); v != "" {
					modelOptions = append(modelOptions, v)
				}
			}
		case "thinking_level":
			hasThinkingOption = true
		}
	}
	if len(modelOptions) == 0 {
		return model, mapThinkingLevel(effort), nil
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
		if slices.Contains(modelOptions, model) {
			if hasThinkingOption {
				return model, mapThinkingLevel(effort), nil
			}
			return model, "", nil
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

func initializeParams() map[string]any {
	return map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo": map[string]string{
			"name":    "railgrid-runner",
			"version": "0.1.0",
		},
	}
}

func supportsSystemPromptAppend(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var resp struct {
		AgentCapabilities struct {
			Meta struct {
				Antigravity struct {
					SystemPrompt struct {
						Append bool `json:"append"`
					} `json:"systemPrompt"`
				} `json:"antigravity"`
			} `json:"_meta"`
		} `json:"agentCapabilities"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return false
	}
	return resp.AgentCapabilities.Meta.Antigravity.SystemPrompt.Append
}

type promptCapabilities struct {
	Image           bool `json:"image"`
	Audio           bool `json:"audio"`
	EmbeddedContext bool `json:"embeddedContext"`
}

func parsePromptCapabilities(raw json.RawMessage) promptCapabilities {
	if len(raw) == 0 {
		return promptCapabilities{}
	}
	var resp struct {
		AgentCapabilities struct {
			PromptCapabilities promptCapabilities `json:"promptCapabilities"`
		} `json:"agentCapabilities"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return promptCapabilities{}
	}
	return resp.AgentCapabilities.PromptCapabilities
}

const (
	maxInlineImageBytes = int64(8 << 20)
	maxInlineAudioBytes = int64(8 << 20)
	maxInlineTextBytes  = int64(256 << 10)
	maxInlineTotalBytes = int64(12 << 20)
)

func buildPromptBlocks(promptText, workdir string, files []harness.InputFile, caps promptCapabilities) []map[string]any {
	blocks := []map[string]any{{
		"type": "text",
		"text": promptText,
	}}
	if !caps.Image && !caps.Audio && !caps.EmbeddedContext {
		return blocks
	}
	remaining := maxInlineTotalBytes
	for _, file := range files {
		if remaining <= 0 || strings.TrimSpace(file.Path) == "" {
			continue
		}
		mediaType, _, err := mime.ParseMediaType(file.MediaType)
		if err != nil {
			continue
		}
		mediaType = strings.ToLower(strings.TrimSpace(mediaType))
		var (
			kind    string
			maxSize int64
		)
		switch {
		case caps.Image && isInlineImageMediaType(mediaType):
			kind, maxSize = "image", maxInlineImageBytes
		case caps.Audio && isInlineAudioMediaType(mediaType):
			kind, maxSize = "audio", maxInlineAudioBytes
		case caps.EmbeddedContext && isInlineTextMediaType(mediaType):
			kind, maxSize = "resource", maxInlineTextBytes
		default:
			continue
		}
		readMax := min(maxSize, remaining)
		if kind == "image" || kind == "audio" {
			// Base64 expands raw bytes by ~4/3; bound raw read so wire size fits remaining.
			maxRaw := (remaining / 4) * 3
			if maxRaw <= 0 {
				continue
			}
			readMax = min(maxSize, maxRaw)
		}
		data, ok := readContainedInputFile(workdir, file.Path, readMax)
		if !ok {
			continue
		}
		var wireCost int64
		switch kind {
		case "image", "audio":
			encodedLen := int64(base64.StdEncoding.EncodedLen(len(data)))
			if encodedLen > remaining {
				continue
			}
			blocks = append(blocks, map[string]any{
				"type":     kind,
				"data":     base64.StdEncoding.EncodeToString(data),
				"mimeType": mediaType,
			})
			wireCost = encodedLen
		case "resource":
			if !utf8.Valid(data) {
				continue
			}
			slashPath := filepath.ToSlash(file.Path)
			if !strings.HasPrefix(slashPath, "/") {
				slashPath = "/" + slashPath
			}
			uri := (&url.URL{Scheme: "file", Path: slashPath}).String()
			blocks = append(blocks, map[string]any{
				"type": "resource",
				"resource": map[string]any{
					"uri":      uri,
					"mimeType": mediaType,
					"text":     string(data),
				},
			})
			wireCost = int64(len(data))
		}
		remaining -= wireCost
	}
	return blocks
}

func readContainedInputFile(workdir, filePath string, maxSize int64) ([]byte, bool) {
	if maxSize <= 0 {
		return nil, false
	}
	cleanPath, err := filepath.Abs(filePath)
	if err != nil {
		return nil, false
	}
	cleanPath = filepath.Clean(cleanPath)
	if strings.TrimSpace(workdir) != "" {
		cleanRoot, err := filepath.Abs(workdir)
		if err != nil {
			return nil, false
		}
		cleanRoot = filepath.Clean(cleanRoot)
		rel, err := filepath.Rel(cleanRoot, cleanPath)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, false
		}
		// Reject any symlink component inside workdir along the path to the file.
		cur := cleanRoot
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			if part == "" || part == "." {
				continue
			}
			cur = filepath.Join(cur, part)
			st, err := os.Lstat(cur)
			if err != nil || st.Mode()&os.ModeSymlink != 0 {
				return nil, false
			}
		}
	}
	info, err := os.Lstat(cleanPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 || info.Size() > maxSize {
		return nil, false
	}
	f, err := os.Open(cleanPath)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() || opened.Size() <= 0 || opened.Size() > maxSize {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(data) == 0 || int64(len(data)) > maxSize {
		return nil, false
	}
	return data, true
}

func isInlineImageMediaType(mediaType string) bool {
	switch mediaType {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

func isInlineAudioMediaType(mediaType string) bool {
	switch mediaType {
	case "audio/mpeg", "audio/mp3", "audio/wav", "audio/x-wav", "audio/ogg", "audio/flac", "audio/aac", "audio/mp4", "audio/webm":
		return true
	default:
		return false
	}
}

func isInlineTextMediaType(mediaType string) bool {
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "image/svg+xml",
		"application/json",
		"application/xml",
		"application/yaml",
		"application/x-yaml",
		"application/javascript",
		"application/typescript",
		"application/toml",
		"application/sql":
		return true
	default:
		return false
	}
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
	parts := strings.FieldsFunc(rel, func(r rune) bool { return r == filepath.Separator })
	if len(parts) != 2 {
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

var errWorkdirRejected = errors.New("antigravity launch workdir is not a managed task checkout")

func sessionSupportsMode(raw json.RawMessage, want string) bool {
	if len(raw) == 0 {
		return false
	}
	var resp struct {
		Modes *struct {
			AvailableModes []struct {
				ID string `json:"id"`
			} `json:"availableModes"`
		} `json:"modes"`
		ConfigOptions []struct {
			ID      string `json:"id"`
			Options []struct {
				Value string `json:"value"`
			} `json:"options"`
		} `json:"configOptions"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return false
	}
	for _, opt := range resp.ConfigOptions {
		if opt.ID == "mode" {
			if slices.ContainsFunc(opt.Options, func(o struct {
				Value string `json:"value"`
			}) bool {
				return o.Value == want
			}) {
				return true
			}
		}
	}
	if resp.Modes != nil {
		return slices.ContainsFunc(resp.Modes.AvailableModes, func(m struct {
			ID string `json:"id"`
		}) bool {
			return m.ID == want
		})
	}
	return false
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
	if key == "HOME" || strings.HasPrefix(key, "XDG_") {
		return true
	}
	if strings.HasPrefix(key, "GEMINI_") || strings.HasPrefix(key, "GOOGLE_") || strings.HasPrefix(key, "AGY_") {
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

type serverProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stderr  *limitedBuffer
	conn    *rpcConn
	done    chan error
	stopMu  sync.Mutex
	stopped bool
}

func (a *Adapter) startServer(ctx context.Context, workdir string, args, env []string) (*serverProcess, error) {
	cmd := exec.Command(a.cfg.Binary, args...) //nolint:gosec // operator-configured binary
	cmd.Env = env
	if workdir != "" {
		cmd.Dir = workdir
	}
	proc.Configure(cmd)
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("opening antigravity ACP stdout: %w", err)
	}
	stderrBuf := &limitedBuffer{limit: 32 << 10}
	cmd.Stderr = stderrBuf
	cmd.Stdout = stdoutW
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("opening antigravity ACP stdin: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("starting antigravity ACP: %w", err)
	}
	_ = stdoutW.Close()
	p := &serverProcess{cmd: cmd, stdin: stdin, stderr: stderrBuf, done: make(chan error, 1)}
	p.conn = newRPCConn(stdin, stdoutR)
	go func() { p.done <- cmd.Wait() }()
	if ctx.Err() != nil {
		_ = p.stop()
		return nil, ctx.Err()
	}
	return p, nil
}

func (p *serverProcess) stop() error {
	p.stopMu.Lock()
	defer p.stopMu.Unlock()
	if p.stopped {
		return nil
	}
	p.stopped = true
	closeErr := p.stdin.Close()
	if errors.Is(closeErr, os.ErrClosed) {
		closeErr = nil
	}
	if p.conn != nil {
		p.conn.drain()
		defer p.conn.close()
	}
	select {
	case waitErr := <-p.done:
		return errors.Join(closeErr, waitErr, proc.KillGroup(p.cmd))
	case <-time.After(processStopGrace):
	}
	killErr := proc.KillGroup(p.cmd)
	select {
	case waitErr := <-p.done:
		if killErr == nil {
			return closeErr
		}
		return errors.Join(closeErr, killErr, waitErr)
	case <-time.After(processStopTimeout):
		return errors.Join(closeErr, killErr, errors.New("timed out stopping antigravity ACP process"))
	}
}

type limitedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		_, _ = b.buf.Write(p[:min(len(p), remaining)])
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func withStderr(err error, stderr *limitedBuffer) error {
	if err == nil || stderr == nil {
		return err
	}
	text := trimOutput([]byte(stderr.String()))
	if text == "" || strings.Contains(err.Error(), text) {
		return err
	}
	return fmt.Errorf("%w: %s", err, text)
}

func trimOutput(data []byte) string {
	text := strings.TrimSpace(string(data))
	if len(text) > 512 {
		return text[:512]
	}
	return text
}
