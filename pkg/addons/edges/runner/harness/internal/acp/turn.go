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

package acp

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// SteerMode selects which ACP steering wire protocol RunTurn uses during session/prompt.
type SteerMode int

const (
	// SteerConcurrent sends concurrent session/prompt requests (Antigravity).
	SteerConcurrent SteerMode = iota
	// SteerExtension sends _session/steering requests (Claude Code, Codex).
	SteerExtension
)

// TurnSpec describes one ACP turn executed through a shared SessionPool.
type TurnSpec struct {
	Pool                *SessionPool
	SessionKey          string
	Session             SessionSpec
	State               *RunState
	Ephemeral           bool
	RawInstructions     string
	InputFiles          []harness.InputFile
	OnMCPProxyKey       func(proxyKey string)
	Steer               <-chan harness.SteerRequest
	SteerMode           SteerMode
	SessionReadyMessage string
	Configure           func(ctx context.Context, h *SessionHandle, reused bool, handle func(WireMessage) error) error
	OnPromptComplete    func(h *SessionHandle, res *harness.Result)
	OnSteerAccepted     func(json.RawMessage) error
	CompletePrompt      func(json.RawMessage) (harness.Result, error)
	Handle              func(WireMessage) error
	OnSessionBound      func(h *SessionHandle)
}

// RunTurn acquires (or cold-starts) a pooled ACP session, configures changed
// options, executes session/prompt with steering support, and releases the
// session back to the pool (or stops it when ephemeral/unhealthy).
func RunTurn(ctx context.Context, spec TurnSpec) (harness.Result, error) {
	state := spec.State
	handleFn := spec.Handle
	if handleFn == nil {
		handleFn = state.Handle
	}
	onSteerAccepted := spec.OnSteerAccepted
	if onSteerAccepted == nil {
		onSteerAccepted = state.OnSteerAccepted
	}
	completePrompt := spec.CompletePrompt
	if completePrompt == nil {
		completePrompt = state.CompletePrompt
	}

	classifyErr := func(err error, stderr *LimitedBuffer, checkMissingSession bool) (harness.Result, error) {
		if ctx.Err() != nil {
			return harness.Result{Phase: "cancelled", SessionID: state.SessionID}, nil
		}
		if NeedsInput(err) {
			return NeedsInputResult(state, err), nil
		}
		if IsAuthRPCError(err) {
			return state.AuthResult(err), nil
		}
		if checkMissingSession && spec.SessionKey != "" && IsMissingSessionError(err) {
			return state.MissingSessionResult(err), nil
		}
		detailed := WithRedactedStderr(err, stderr, state.Secrets)
		return state.ErrorResult(detailed), detailed
	}

	h, reused, err := spec.Pool.Acquire(ctx, spec.SessionKey, spec.Session, handleFn)
	if err != nil {
		return classifyErr(err, nil, true)
	}

	state.SessionID = h.SessionID
	state.Conn = h.Conn
	state.OnConfigOptions = h.UpdateConfigOptions
	state.OnAvailableCommands = h.UpdateAvailableCommands
	state.OnModeChanged = h.UpdateCurrentMode
	state.OnSessionTitle = h.MarkSessionTitleEmitted
	state.lastSessionTitle = h.EmittedSessionTitle()
	if spec.OnSessionBound != nil {
		spec.OnSessionBound(h)
	}
	if spec.OnMCPProxyKey != nil && h.ProxyKey != "" {
		spec.OnMCPProxyKey(h.ProxyKey)
	}
	var proxySecrets []string
	if h.ProxySecret != "" {
		proxySecrets = []string{h.ProxySecret}
		state.Secrets = append(state.Secrets, ExpandSecrets(proxySecrets)...)
		state.Emit = RedactingEmit(state.Emit, proxySecrets)
		state.Permissions = RedactingPermissionAsker(state.Permissions, proxySecrets)
		state.Elicitations = RedactingElicitationAsker(state.Elicitations, proxySecrets)
	}
	evictWithErr := func(baseErr error) error {
		if evErr := spec.Pool.Evict(h.Key); errors.Is(evErr, harness.ErrProcessCleanupUnconfirmed) {
			if baseErr != nil {
				return errors.Join(baseErr, evErr)
			}
			return evErr
		}
		return baseErr
	}
	finalize := func(res harness.Result, err error) (harness.Result, error) {
		if len(proxySecrets) > 0 {
			return RedactResult(res, err, proxySecrets)
		}
		return res, err
	}

	if err := state.EmitEvent(harness.Event{
		Type:      "session",
		SessionID: state.SessionID,
		Message:   spec.SessionReadyMessage,
		Data:      JSONSystemInitPayload(),
	}); err != nil {
		return finalize(harness.Result{}, evictWithErr(err))
	}

	userPrompt := spec.RawInstructions
	if !h.HasPrompted() {
		_, userPrompt = BuildSystemAndUserPrompts(h.Caps, spec.Session.SystemPrompt, spec.RawInstructions)
	}

	if spec.Configure != nil {
		if cfgErr := spec.Configure(ctx, h, reused, handleFn); cfgErr != nil {
			res, err := classifyErr(cfgErr, h.Process.Stderr, false)
			return finalize(res, evictWithErr(err))
		}
	}
	if opts := h.ConfigOptions(); len(opts) > 0 {
		_ = state.EmitConfigOptions(opts)
	}
	if cmds := h.AvailableCommands(); len(cmds) > 0 {
		_ = state.EmitAvailableCommands(cmds)
	}
	if pending := h.PendingSessionTitle(); pending != "" {
		if err := state.EmitSessionTitle(pending); err != nil {
			return finalize(harness.Result{}, evictWithErr(err))
		}
		h.ClearPendingSessionTitle(pending)
	}

	promptParams := map[string]any{
		"sessionId": state.SessionID,
		"prompt":    BuildPromptBlocks(userPrompt, spec.InputFiles, h.Caps.PromptImage),
	}
	onCancel := func() {
		_ = h.Conn.Notify("session/cancel", map[string]any{"sessionId": state.SessionID})
	}
	state.PromptActive = true
	h.MarkPrompted()
	defer func() { state.PromptActive = false }()
	var promptResp WireMessage
	var callErr error
	if spec.SteerMode == SteerExtension {
		promptResp, callErr = h.Conn.PromptWithExtSteer(
			ctx,
			promptParams,
			spec.Steer,
			SteerExtMethod,
			func(instructions string) map[string]any {
				return ExtSteerParams(state.SessionID, instructions)
			},
			onSteerAccepted,
			handleFn,
			onCancel,
		)
	} else {
		promptResp, callErr = h.Conn.PromptWithSteer(
			ctx,
			promptParams,
			spec.Steer,
			func(instructions string) map[string]any {
				return map[string]any{
					"sessionId": state.SessionID,
					"prompt":    []map[string]any{{"type": "text", "text": instructions}},
				}
			},
			onSteerAccepted,
			handleFn,
			onCancel,
		)
	}
	if callErr != nil {
		res, err := classifyErr(callErr, h.Process.Stderr, false)
		return finalize(res, evictWithErr(err))
	}

	res, completeErr := completePrompt(promptResp.Result)
	if ctx.Err() != nil && completeErr == nil {
		res.Phase = "cancelled"
	}
	keepWarm := !spec.Ephemeral && completeErr == nil && ctx.Err() == nil &&
		(res.Phase == "completed" || res.Phase == "needs_input") && h.Alive()
	if keepWarm {
		spec.Pool.Release(h.Key, true)
	} else {
		completeErr = evictWithErr(completeErr)
	}

	if completeErr == nil && res.Phase == "completed" && spec.OnPromptComplete != nil {
		spec.OnPromptComplete(h, &res)
	}
	return finalize(res, completeErr)
}
