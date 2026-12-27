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

package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/mcpproxy"
)

func hashPrompt(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}

func mcpServerNamesKey(servers []harness.MCPServer) string {
	if len(servers) == 0 {
		return ""
	}
	names := make([]string, len(servers))
	for i, s := range servers {
		names[i] = s.Name
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

func validateDesiredConfigOptions(opts map[string]string) error {
	if len(opts) > 16 {
		return errors.New("desiredConfigOptions exceeds 16 entries")
	}
	for k, v := range opts {
		if strings.TrimSpace(k) == "" || len(k) > 128 || strings.ContainsAny(k, "\x00\r\n") {
			return fmt.Errorf("desiredConfigOptions key %q is invalid", k)
		}
		if strings.TrimSpace(v) == "" || len(v) > 128 || strings.ContainsAny(v, "\x00\r\n") {
			return fmt.Errorf("desiredConfigOptions value for %q is invalid", k)
		}
	}
	return nil
}

func effectivePermissionCeiling(mode string) string {
	return strings.TrimSpace(mode)
}

func permissionModeRank(mode string) int {
	switch strings.TrimSpace(mode) {
	case harness.PermissionModePlan:
		return 0
	case harness.PermissionModeDefault:
		return 1
	case harness.PermissionModeAcceptEdits:
		return 2
	case harness.PermissionModeBypass:
		return 3
	default:
		return -1
	}
}

func stricterPermissionMode(a, b string) string {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	ra, rb := permissionModeRank(a), permissionModeRank(b)
	if ra < 0 {
		return b
	}
	if rb < 0 {
		return a
	}
	if ra <= rb {
		return a
	}
	return b
}

func cloneFolderWorkspaceReceipt(in *runner.FolderWorkspaceReceipt) *runner.FolderWorkspaceReceipt {
	if in == nil {
		return nil
	}
	cp := *in
	if in.AdditionalFolders != nil {
		cp.AdditionalFolders = append([]runner.ResolvedFolderRef(nil), in.AdditionalFolders...)
	}
	return &cp
}

func randomSessionWSKey() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "session-" + hex.EncodeToString(b[:]), nil
}

// OpenSession opens or attaches a first-class logical ACP session without
// starting a prompt turn. Credentials are dispatch-only and never persisted.
func (r *Runner) OpenSession(ctx context.Context, req runner.OpenSessionRequest) (runner.SessionInfo, error) {
	if req.ProtocolVersion != "" && req.ProtocolVersion != runner.ProtocolVersion {
		return runner.SessionInfo{}, protocolError(runner.ErrorUnsupportedVersion, false, "protocolVersion must be runner/v1", nil)
	}
	credential, err := harnessCredentialOf(req.HarnessCredential)
	if err != nil {
		return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	if !harness.ValidPermissionMode(req.PermissionMode) {
		return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, "unsupported permissionMode", nil)
	}
	if err := validateDesiredConfigOptions(req.DesiredConfigOptions); err != nil {
		return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	if strings.TrimSpace(req.WorkspaceID) != "" && req.FolderWorkspace != nil {
		return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, "workspaceID and folderWorkspace are mutually exclusive", nil)
	}
	ctrl, ok := r.adapter.(harness.SessionController)
	if !ok {
		return runner.SessionInfo{}, protocolError(runner.ErrorUnsupportedCapability, false, "adapter does not support logical sessions", nil)
	}
	if req.SessionID != "" && !validSessionID(req.SessionID) {
		return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, "sessionID is invalid", nil)
	}
	if req.SessionKey != "" && !identifierPattern.MatchString(req.SessionKey) {
		return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, "sessionKey is invalid", nil)
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return runner.SessionInfo{}, protocolError(runner.ErrorUnavailable, false, "runner is shutting down", nil)
	}
	if !r.capabilities.Ready {
		r.mu.Unlock()
		return runner.SessionInfo{}, protocolError(runner.ErrorUnavailable, true, "runner harness is not ready", nil)
	}
	r.wg.Add(1)
	cfgSnap := r.cfg
	var harnessName string
	if len(r.capabilities.Harnesses) > 0 {
		harnessName = r.capabilities.Harnesses[0].Name
	}
	var fwWSKey string
	if req.FolderWorkspace != nil {
		wsKey := strings.TrimSpace(req.SessionKey)
		if wsKey == "" && strings.TrimSpace(req.SessionID) != "" && identifierPattern.MatchString(req.SessionID) {
			wsKey = strings.TrimSpace(req.SessionID)
		}
		if wsKey == "" {
			if generated, genErr := randomSessionWSKey(); genErr == nil {
				wsKey = generated
			}
		}
		if wsKey == "" || !identifierPattern.MatchString(wsKey) {
			r.wg.Done()
			r.mu.Unlock()
			return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, "sessionKey is invalid for folder workspace", nil)
		}
		if fwKey := folderWorkspaceKey(req.FolderWorkspace, wsKey); fwKey != "" {
			if _, deleting := r.deletingWorkspaces[fwKey]; deleting {
				r.wg.Done()
				r.mu.Unlock()
				return runner.SessionInfo{}, protocolError(runner.ErrorBusy, true, fmt.Sprintf("workspace %q is currently being deleted", fwKey), nil)
			}
			if _, preparing := r.preparingWorkspaces[fwKey]; preparing {
				r.wg.Done()
				r.mu.Unlock()
				return runner.SessionInfo{}, protocolError(runner.ErrorBusy, true, fmt.Sprintf("workspace %q is currently being prepared", fwKey), nil)
			}
			if r.preparingWorkspaces == nil {
				r.preparingWorkspaces = map[string]struct{}{}
			}
			r.preparingWorkspaces[fwKey] = struct{}{}
			fwWSKey = fwKey
		}
	}
	r.mu.Unlock()
	defer r.wg.Done()
	defer func() {
		if fwWSKey != "" {
			r.mu.Lock()
			delete(r.preparingWorkspaces, fwWSKey)
			r.mu.Unlock()
		}
	}()

	var (
		workdir    string
		addDirs    []string
		fwRec      *runner.FolderWorkspaceReceipt
		folderID   string
		rollbackWS func()
	)
	if req.FolderWorkspace != nil {
		folderID = strings.TrimSpace(req.FolderWorkspace.PrimaryFolderID)
		wsKey := fwWSKey
		if wsKey == "" {
			wsKey = strings.TrimSpace(req.SessionKey)
		}
		resolved, rb, resolveErr := prepareFolderWorkspaceWithRollback(ctx, cfgSnap, runner.StartRequest{
			TaskID:          wsKey,
			AttemptID:       "open-" + hashPrompt(wsKey+folderID)[:12],
			FolderWorkspace: req.FolderWorkspace,
		}, r.lockFolderRepo)
		if resolveErr != nil {
			var protoErr *runner.Error
			if errors.As(resolveErr, &protoErr) {
				return runner.SessionInfo{}, protoErr
			}
			return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, resolveErr.Error(), nil)
		}
		rollbackWS = rb
		workdir = resolved.Workdir
		addDirs = additionalDirsOf(resolved)
		fwRec = cloneFolderWorkspaceReceipt(resolved)
	} else if wsID := strings.TrimSpace(req.WorkspaceID); wsID != "" {
		if !identifierPattern.MatchString(wsID) {
			return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, "workspaceID is invalid", nil)
		}
		dir, wsErr := prepareWorkspace(ctx, cfgSnap, runner.StartRequest{
			WorkspaceID: wsID,
		}, nil)
		if wsErr != nil {
			return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, wsErr.Error(), nil)
		}
		workdir = dir
	} else {
		return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, "workspaceID or folderWorkspace is required", nil)
	}

	commitWS := false
	defer func() {
		if !commitWS && rollbackWS != nil {
			rollbackWS()
		}
	}()

	openInfo, err := ctrl.OpenSession(ctx, harness.OpenSessionRequest{
		SessionKey:           req.SessionKey,
		SessionID:            req.SessionID,
		Workdir:              workdir,
		AdditionalDirs:       addDirs,
		SystemPrompt:         req.SystemPrompt,
		PermissionMode:       req.PermissionMode,
		DesiredConfigOptions: req.DesiredConfigOptions,
		Credential:           credential,
	})
	if err != nil {
		if errors.Is(err, harness.ErrPermissionCeilingExceeded) {
			return runner.SessionInfo{}, protocolError(runner.ErrorForbidden, false, "requested permission mode exceeds edge ceiling", nil)
		}
		return runner.SessionInfo{}, protocolError(runner.ErrorUnavailable, true, err.Error(), nil)
	}
	if strings.TrimSpace(openInfo.SessionID) == "" || !validSessionID(openInfo.SessionID) {
		return runner.SessionInfo{}, protocolError(runner.ErrorUnavailable, true, "harness returned invalid sessionID", nil)
	}
	info := runner.SessionInfo{
		SessionID:         openInfo.SessionID,
		SessionKey:        req.SessionKey,
		Harness:           harnessName,
		Workdir:           workdir,
		FolderWorkspace:   cloneFolderWorkspaceReceipt(fwRec),
		ConfigOptions:     harness.CloneConfigOptions(openInfo.ConfigOptions),
		AvailableCommands: harness.CloneAvailableCommands(openInfo.AvailableCommands),
		CurrentMode:       openInfo.CurrentMode,
		Warm:              openInfo.Warm,
		UpdatedAt:         eventNow(),
	}
	if info.ConfigOptions == nil {
		info.ConfigOptions = []harness.ConfigOption{}
	}
	if info.AvailableCommands == nil {
		info.AvailableCommands = []harness.AvailableCommand{}
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		_ = ctrl.CloseSession(info.SessionID)
		return runner.SessionInfo{}, protocolError(runner.ErrorUnavailable, false, "runner is shutting down", nil)
	}
	if r.state.Sessions == nil {
		r.state.Sessions = map[string]*sessionRecord{}
	}
	existing := r.state.Sessions[info.SessionID]
	hasTurn := req.SessionID != ""
	var desiredCopy map[string]string
	if existing != nil {
		hasTurn = existing.HasTurn
		if len(existing.DesiredConfigOptions) > 0 {
			desiredCopy = maps.Clone(existing.DesiredConfigOptions)
		}
	}
	if len(req.DesiredConfigOptions) > 0 {
		if desiredCopy == nil {
			desiredCopy = make(map[string]string, len(req.DesiredConfigOptions))
		}
		maps.Copy(desiredCopy, req.DesiredConfigOptions)
	}
	var proxyKey string
	if existing != nil {
		proxyKey = existing.ProxyKey
	}
	r.state.Sessions[info.SessionID] = &sessionRecord{
		Info:                 cloneSessionInfo(info),
		FolderID:             folderID,
		SystemPromptHash:     hashPrompt(req.SystemPrompt),
		PermissionMode:       effectivePermissionCeiling(req.PermissionMode),
		MCPServerNames:       mcpServerNamesKey(credential.MCPServers),
		DesiredConfigOptions: desiredCopy,
		ProxyKey:             proxyKey,
		HasTurn:              hasTurn,
	}
	if err := r.persistLocked(); err != nil {
		if existing != nil {
			r.state.Sessions[info.SessionID] = existing
		} else {
			delete(r.state.Sessions, info.SessionID)
		}
		r.mu.Unlock()
		if existing == nil {
			_ = ctrl.CloseSession(info.SessionID)
		}
		return runner.SessionInfo{}, protocolError(runner.ErrorUnavailable, true, "persist session: "+err.Error(), nil)
	}
	commitWS = true
	r.mu.Unlock()
	return info, nil
}

// GetSession returns the persisted logical state of sessionID without waking
// a hibernated ACP process.
func (r *Runner) GetSession(_ context.Context, sessionID string) (runner.SessionInfo, error) {
	sessionID = strings.TrimSpace(sessionID)
	if !validSessionID(sessionID) {
		return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, "sessionID is invalid", nil)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return runner.SessionInfo{}, protocolError(runner.ErrorUnavailable, false, "runner is shutting down", nil)
	}
	rec, ok := r.state.Sessions[sessionID]
	if !ok || rec == nil {
		return runner.SessionInfo{}, protocolError(runner.ErrorNotFound, false, fmt.Sprintf("session %q not found", sessionID), nil)
	}
	return cloneSessionInfo(rec.Info), nil
}

// RefreshSessionMCPTokens rotates upstream MCP bearer tokens in-place on the
// single shared loopback proxy for a logical session.
func (r *Runner) RefreshSessionMCPTokens(_ context.Context, sessionID string, req runner.RefreshSessionMCPTokensRequest) (runner.SessionInfo, error) {
	if req.ProtocolVersion != "" && req.ProtocolVersion != runner.ProtocolVersion {
		return runner.SessionInfo{}, protocolError(runner.ErrorUnsupportedVersion, false, "protocolVersion must be runner/v1", nil)
	}
	sessionID = strings.TrimSpace(sessionID)
	if !validSessionID(sessionID) {
		return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, "sessionID is invalid", nil)
	}
	if len(req.Tokens) == 0 {
		return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, "tokens map must not be empty", nil)
	}
	for name, token := range req.Tokens {
		if err := mcpproxy.ValidateToken(name, token); err != nil {
			return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
		}
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return runner.SessionInfo{}, protocolError(runner.ErrorUnavailable, false, "runner is shutting down", nil)
	}
	rec := r.state.Sessions[sessionID]
	if rec == nil {
		r.mu.Unlock()
		return runner.SessionInfo{}, protocolError(runner.ErrorNotFound, false, fmt.Sprintf("session %q not found", sessionID), nil)
	}
	proxy := r.mcpProxy
	proxyKey := rec.ProxyKey
	if proxyKey == "" {
		proxyKey = sessionID
	}
	var (
		activeAttemptID string
		activeRunning   bool
		activeEpoch     uint64
		activeUpdatedAt time.Time
		activeProxyKey  string
	)
	for attemptID, att := range r.state.Attempts {
		if att == nil || att.Receipt.Phase.IsTerminal() ||
			(att.Receipt.SessionID != sessionID && att.Start.SessionID != sessionID) {
			continue
		}
		_, isRunning := r.running[attemptID]
		pk := r.mcpProxyKeys[attemptID]
		better := activeAttemptID == "" ||
			(isRunning && !activeRunning) ||
			(isRunning == activeRunning && att.Receipt.AttemptEpoch > activeEpoch) ||
			(isRunning == activeRunning && att.Receipt.AttemptEpoch == activeEpoch && att.Receipt.UpdatedAt.After(activeUpdatedAt))
		if better {
			activeAttemptID = attemptID
			activeRunning = isRunning
			activeEpoch = att.Receipt.AttemptEpoch
			activeUpdatedAt = att.Receipt.UpdatedAt
			activeProxyKey = pk
		}
	}
	if activeProxyKey != "" {
		proxyKey = activeProxyKey
	}
	infoCopy := cloneSessionInfo(rec.Info)
	if activeAttemptID != "" && activeProxyKey == "" && activeRunning {
		if cred, ok := r.credentials[activeAttemptID]; ok {
			known := make(map[string]struct{}, len(cred.MCPServers))
			for _, srv := range cred.MCPServers {
				known[srv.Name] = struct{}{}
			}
			for name := range req.Tokens {
				if _, exists := known[name]; !exists {
					r.mu.Unlock()
					return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("MCP server %q is not configured for this session", name), nil)
				}
			}
		}
		if r.pendingMCPTokens == nil {
			r.pendingMCPTokens = map[string]map[string]string{}
		}
		if r.pendingMCPTokens[activeAttemptID] == nil {
			r.pendingMCPTokens[activeAttemptID] = map[string]string{}
		}
		maps.Copy(r.pendingMCPTokens[activeAttemptID], req.Tokens)
		if cred, ok := r.credentials[activeAttemptID]; ok && len(cred.MCPServers) > 0 {
			updated := append([]harness.MCPServer(nil), cred.MCPServers...)
			for i := range updated {
				if tok, ok := req.Tokens[updated[i].Name]; ok {
					updated[i].Token = tok
				}
			}
			cred.MCPServers = updated
			r.credentials[activeAttemptID] = cred
		}
		r.mu.Unlock()
		return infoCopy, nil
	}
	r.mu.Unlock()
	if proxy == nil {
		return runner.SessionInfo{}, protocolError(runner.ErrorUnavailable, false, "runner MCP proxy unavailable", nil)
	}
	if err := proxy.UpdateTokens(proxyKey, req.Tokens); err != nil {
		return runner.SessionInfo{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	if activeAttemptID != "" {
		r.mu.Lock()
		if cred, ok := r.credentials[activeAttemptID]; ok && len(cred.MCPServers) > 0 {
			updated := append([]harness.MCPServer(nil), cred.MCPServers...)
			for i := range updated {
				if tok, ok := req.Tokens[updated[i].Name]; ok {
					updated[i].Token = tok
				}
			}
			cred.MCPServers = updated
			r.credentials[activeAttemptID] = cred
		}
		r.mu.Unlock()
	}
	return infoCopy, nil
}

// cachedSessionMetaForFolder returns cached configOptions and availableCommands
// from the most recently updated logical session bound to folderID, if any.
func (r *Runner) cachedSessionMetaForFolder(folderID string) (harness.SessionMeta, bool) {
	if folderID == "" {
		return harness.SessionMeta{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var bestCmds *sessionRecord
	for _, rec := range r.state.Sessions {
		if rec == nil || rec.FolderID != folderID {
			continue
		}
		if len(rec.Info.AvailableCommands) == 0 {
			continue
		}
		if bestCmds == nil || rec.Info.UpdatedAt.After(bestCmds.Info.UpdatedAt) {
			bestCmds = rec
		}
	}
	if bestCmds == nil {
		return harness.SessionMeta{}, false
	}
	return harness.SessionMeta{
		AvailableCommands: harness.CloneAvailableCommands(bestCmds.Info.AvailableCommands),
	}, true
}

// updateSessionFromTurnLocked records or updates logical session metadata
// observed during an interactive turn.
func (r *Runner) updateSessionFromTurnLocked(attempt *attemptRecord, sessionID string, opts []harness.ConfigOption, cmds []harness.AvailableCommand, mode string) {
	if attempt == nil || attempt.Start.RepositoryID != "" || sessionID == "" {
		return
	}
	if r.state.Sessions == nil {
		r.state.Sessions = map[string]*sessionRecord{}
	}
	if oldID := attempt.Start.SessionID; oldID != "" && oldID != sessionID {
		if old := r.state.Sessions[oldID]; old != nil && !old.HasTurn {
			delete(r.state.Sessions, oldID)
		}
	}
	rec := r.state.Sessions[sessionID]
	if rec == nil {
		folderID := ""
		if attempt.Start.FolderWorkspace != nil {
			folderID = strings.TrimSpace(attempt.Start.FolderWorkspace.PrimaryFolderID)
		} else if attempt.Receipt.FolderWorkspace != nil {
			folderID = strings.TrimSpace(attempt.Receipt.FolderWorkspace.PrimaryFolderID)
		}
		var harnessName string
		if len(r.capabilities.Harnesses) > 0 {
			harnessName = r.capabilities.Harnesses[0].Name
		}
		rec = &sessionRecord{
			Info: runner.SessionInfo{
				SessionID:       sessionID,
				SessionKey:      attempt.Receipt.TaskID,
				Harness:         harnessName,
				Workdir:         attempt.Receipt.Workdir,
				FolderWorkspace: cloneFolderWorkspaceReceipt(attempt.Receipt.FolderWorkspace),
			},
			FolderID:         folderID,
			SystemPromptHash: hashPrompt(attempt.Start.SystemPrompt),
			PermissionMode:   effectivePermissionCeiling(attempt.Start.PermissionMode),
		}
		r.state.Sessions[sessionID] = rec
	}
	rec.HasTurn = true
	if pk := r.mcpProxyKeys[attempt.Receipt.AttemptID]; pk != "" {
		rec.ProxyKey = pk
	}
	if attempt.Receipt.FolderWorkspace != nil && rec.Info.FolderWorkspace == nil {
		rec.Info.FolderWorkspace = cloneFolderWorkspaceReceipt(attempt.Receipt.FolderWorkspace)
	}
	if len(opts) > 0 {
		rec.Info.ConfigOptions = harness.CloneConfigOptions(opts)
		if len(rec.DesiredConfigOptions) > 0 {
			for _, opt := range opts {
				if want, ok := rec.DesiredConfigOptions[opt.ID]; ok && strings.EqualFold(strings.TrimSpace(opt.CurrentValue), strings.TrimSpace(want)) {
					delete(rec.DesiredConfigOptions, opt.ID)
				}
				if opt.Category == "mode" {
					if want, ok := rec.DesiredConfigOptions["mode"]; ok && strings.EqualFold(strings.TrimSpace(opt.CurrentValue), strings.TrimSpace(want)) {
						delete(rec.DesiredConfigOptions, "mode")
					}
				}
			}
			if len(rec.DesiredConfigOptions) == 0 {
				rec.DesiredConfigOptions = nil
			}
		}
	}
	if cmds != nil {
		rec.Info.AvailableCommands = harness.CloneAvailableCommands(cmds)
	}
	if mode != "" {
		rec.Info.CurrentMode = mode
		if len(rec.DesiredConfigOptions) > 0 {
			if want, ok := rec.DesiredConfigOptions["mode"]; ok && strings.EqualFold(strings.TrimSpace(mode), strings.TrimSpace(want)) {
				delete(rec.DesiredConfigOptions, "mode")
			}
			for _, opt := range rec.Info.ConfigOptions {
				if opt.Category == "mode" {
					if want, ok := rec.DesiredConfigOptions[opt.ID]; ok && strings.EqualFold(strings.TrimSpace(mode), strings.TrimSpace(want)) {
						delete(rec.DesiredConfigOptions, opt.ID)
					}
				}
			}
			if len(rec.DesiredConfigOptions) == 0 {
				rec.DesiredConfigOptions = nil
			}
		}
	}
	rec.Info.Warm = true
	rec.Info.UpdatedAt = eventNow()
}

func cloneSessionInfo(in runner.SessionInfo) runner.SessionInfo {
	out := in
	out.FolderWorkspace = cloneFolderWorkspaceReceipt(in.FolderWorkspace)
	out.ConfigOptions = harness.CloneConfigOptions(in.ConfigOptions)
	out.AvailableCommands = harness.CloneAvailableCommands(in.AvailableCommands)
	out.Models = harness.CloneModels(in.Models)
	if out.ConfigOptions == nil {
		out.ConfigOptions = []harness.ConfigOption{}
	}
	if out.AvailableCommands == nil {
		out.AvailableCommands = []harness.AvailableCommand{}
	}
	return out
}

// RefreshMCPTokens updates the in-memory upstream bearer tokens for a live
// attempt on the single shared loopback MCP proxy without restarting the harness.
func (r *Runner) RefreshMCPTokens(_ context.Context, request runner.RefreshMCPTokensRequest) (runner.Receipt, error) {
	if err := validateMutationIdentity(request.TaskID, request.AttemptID, request.AttemptEpoch, request.RequestID); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	if request.ProtocolVersion != runner.ProtocolVersion {
		return runner.Receipt{}, protocolError(runner.ErrorUnsupportedVersion, false, "unsupported protocol version", nil)
	}
	if len(request.Tokens) == 0 {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, "tokens map must not be empty", nil)
	}
	for name, token := range request.Tokens {
		if err := mcpproxy.ValidateToken(name, token); err != nil {
			return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, false, "runner is shutting down", nil)
	}
	attempt, err := r.attemptForMutationLocked(request.TaskID, request.AttemptID, request.AttemptEpoch)
	if err != nil {
		return runner.Receipt{}, err
	}
	receipt := receiptForResponse(attempt.Receipt)
	if attempt.Receipt.Phase.IsTerminal() || attempt.Receipt.Phase == runner.PhaseCancelling || attempt.CancelPending {
		return runner.Receipt{}, protocolError(runner.ErrorStaleAttempt, false, "attempt is no longer running", &receipt)
	}
	cred, ok := r.credentials[request.AttemptID]
	if !ok || len(cred.MCPServers) == 0 {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, "attempt has no remote mcp servers", &receipt)
	}
	known := make(map[string]int, len(cred.MCPServers))
	for i, s := range cred.MCPServers {
		known[s.Name] = i
	}
	for name := range request.Tokens {
		if _, exists := known[name]; !exists {
			return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("unknown mcp server %q", name), &receipt)
		}
	}
	if proxyKey := r.mcpProxyKeys[request.AttemptID]; proxyKey != "" && r.mcpProxy != nil {
		if err := r.mcpProxy.UpdateTokens(proxyKey, request.Tokens); err != nil {
			return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), &receipt)
		}
	} else {
		if r.pendingMCPTokens == nil {
			r.pendingMCPTokens = map[string]map[string]string{}
		}
		if r.pendingMCPTokens[request.AttemptID] == nil {
			r.pendingMCPTokens[request.AttemptID] = map[string]string{}
		}
		maps.Copy(r.pendingMCPTokens[request.AttemptID], request.Tokens)
	}
	updated := append([]harness.MCPServer(nil), cred.MCPServers...)
	for name, token := range request.Tokens {
		idx := known[name]
		updated[idx].Token = token
	}
	cred.MCPServers = updated
	r.credentials[request.AttemptID] = cred
	return receipt, nil
}
