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
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/mcpproxy"
)

func randomHexSecret(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating random key: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// SessionFingerprint computes a deterministic SHA-256 hex digest over
// length-prefixed process-scoped invariant strings.
func SessionFingerprint(parts ...string) string {
	h := sha256.New()
	var lenBuf [8]byte
	for _, p := range parts {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(p)))
		h.Write(lenBuf[:])
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

const (
	// DefaultPoolIdleTTL is how long an idle pooled ACP session stays warm before eviction.
	DefaultPoolIdleTTL = 15 * time.Minute
	// DefaultPoolMaxSessions caps concurrent warm ACP processes owned by one SessionPool.
	DefaultPoolMaxSessions = 16
	// DefaultPoolReapInterval paces background idle-eviction sweeps.
	DefaultPoolReapInterval = time.Minute
)

// ErrSessionBusy is returned when Acquire is called for a session key that is
// currently checked out or cold-starting.
var ErrSessionBusy = errors.New("acp session is currently in use")

// ErrPoolClosed is returned when Acquire is called after SessionPool.Close.
var ErrPoolClosed = errors.New("acp session pool is closed")

// SessionSpec configures how SessionPool opens or validates a pooled ACP session.
type SessionSpec struct {
	Process        ProcessSpec
	PrepareProcess func() (ProcessSpec, error)
	// ColdStartLock optionally serializes the cold-start phase (StartProcess +
	// initialize + OpenSession) and is released immediately once OpenSession returns.
	ColdStartLock      func(ctx context.Context) (func(), error)
	ClientCapabilities map[string]any
	SessionID          string
	// Cwd is the primary working directory for the session.
	Cwd string
	// AdditionalDirs tracks extra directories mounted into the session so
	// EvictWorkdir removes pooled sessions holding any of them open.
	AdditionalDirs []string
	SystemPrompt   string
	Meta           map[string]any
	MCPServers     []harness.MCPServer
	// Secrets are caller-supplied secret values (e.g. GH_TOKEN, MCP bearers)
	// to scrub from cold-start stderr and OpenOrAttach responses/errors.
	Secrets []string
	// Fingerprint identifies session-scoped invariants (workdir, additionalDirs,
	// env, sandbox mode, systemPrompt, MCP server names). When a warm handle's
	// Fingerprint differs, the pool recycles the session and resumes SessionID.
	Fingerprint string
	// ProcessFingerprint identifies process-scoped invariants (binary, flags,
	// env, home, bypass mode). When SupportsMultiplex is true, SessionPool
	// shares one alive ACP process across concurrent sessions matching
	// ProcessFingerprint. When empty, defaults to Fingerprint.
	ProcessFingerprint string
	// SupportsMultiplex opts this session into sharing an ACP process across
	// concurrent sessions matching ProcessFingerprint. Enable only for adapters
	// verified to isolate concurrent sessions by sessionId, honor per-session
	// cwd, and tear down cleanly on session/close.
	SupportsMultiplex bool
	// PreOpen runs after initialize and before session/new or session/resume.
	PreOpen func(ctx context.Context, conn *Conn, caps Capabilities) error
}

// SessionHandle represents one persistent ACP session (either backed by a
// dedicated child process or multiplexed over a sharedProcess) and its cached
// live session state.
type SessionHandle struct {
	Key            string
	ProxyKey       string
	SessionID      string
	Fingerprint    string
	Workdir        string
	AdditionalDirs []string
	Process        *Process
	Conn           *Conn
	Caps           Capabilities
	ProxySecret    string
	OpenResult     json.RawMessage
	hasPrompted    atomic.Bool

	sharedProc *sharedProcess

	mu                sync.RWMutex
	configOptions     []ConfigOption
	availableCommands []AvailableCommand
	currentMode       string
	pendingTitle      string
	emittedTitle      string
}

// Alive reports whether the handle's underlying JSON-RPC reader is still active.
func (h *SessionHandle) Alive() bool {
	return h != nil && h.Conn != nil && h.Conn.Alive()
}

// HasPrompted reports whether this handle has begun at least one prompt turn
// or resumed a pre-existing session with transcript history.
func (h *SessionHandle) HasPrompted() bool {
	return h != nil && h.hasPrompted.Load()
}

// MarkPrompted records that this handle owns real prompt/transcript state.
func (h *SessionHandle) MarkPrompted() {
	if h != nil {
		h.hasPrompted.Store(true)
	}
}

// PID returns the OS process ID of the ACP child, or 0 if unavailable.
func (h *SessionHandle) PID() int {
	if h == nil || h.Process == nil || h.Process.Cmd == nil || h.Process.Cmd.Process == nil {
		return 0
	}
	return h.Process.Cmd.Process.Pid
}

// ConfigOptions returns a defensive copy of the session's cached ACP configOptions.
func (h *SessionHandle) ConfigOptions() []ConfigOption {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.configOptions) == 0 {
		return nil
	}
	out := make([]ConfigOption, len(h.configOptions))
	for i, opt := range h.configOptions {
		out[i] = opt
		if len(opt.Options) > 0 {
			out[i].Options = append([]ConfigOptionEntry(nil), opt.Options...)
		}
	}
	return out
}

// AvailableCommands returns a defensive copy of the session's cached slash commands.
func (h *SessionHandle) AvailableCommands() []AvailableCommand {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return append([]AvailableCommand(nil), h.availableCommands...)
}

// CurrentMode returns the session's last known ACP mode ID.
func (h *SessionHandle) CurrentMode() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.currentMode
}

// RecordPendingTitle stores a raw ACP title (capped safely for memory without
// truncating to display length) so redaction runs before truncation on emit.
// Reverting to the already-emitted title clears any stale pending title.
func (h *SessionHandle) RecordPendingTitle(raw string) {
	raw = truncateUTF8Bytes(strings.TrimSpace(raw), maxRawSessionTitleBytes)
	if raw == "" {
		return
	}
	h.mu.Lock()
	if raw == h.emittedTitle {
		h.pendingTitle = ""
	} else {
		h.pendingTitle = raw
	}
	h.mu.Unlock()
}

// PendingSessionTitle returns any raw ACP title awaiting emission.
func (h *SessionHandle) PendingSessionTitle() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.pendingTitle
}

// ClearPendingSessionTitle clears pendingTitle only if it still equals expected.
func (h *SessionHandle) ClearPendingSessionTitle(expected string) {
	h.mu.Lock()
	if h.pendingTitle == expected {
		h.pendingTitle = ""
	}
	h.mu.Unlock()
}

// EmittedSessionTitle returns the last normalized ACP title emitted.
func (h *SessionHandle) EmittedSessionTitle() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.emittedTitle
}

// MarkSessionTitleEmitted records clean as emitted and clears any pending title.
func (h *SessionHandle) MarkSessionTitleEmitted(clean string) {
	clean = NormalizeSessionTitle(clean)
	if clean == "" {
		return
	}
	h.mu.Lock()
	h.emittedTitle = clean
	h.pendingTitle = ""
	h.mu.Unlock()
}

// SessionTitle returns the session's last known normalized ACP title,
// preferring a newer pending title over a previously emitted one.
func (h *SessionHandle) SessionTitle() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return FirstNonEmpty(NormalizeSessionTitle(h.pendingTitle), h.emittedTitle)
}

// UpdateConfigOptions replaces the cached configOptions and refreshes
// currentMode when a mode option is present.
func (h *SessionHandle) UpdateConfigOptions(opts []ConfigOption) {
	copied := make([]ConfigOption, len(opts))
	for i, opt := range opts {
		copied[i] = opt
		if len(opt.Options) > 0 {
			copied[i].Options = append([]ConfigOptionEntry(nil), opt.Options...)
		}
	}
	h.mu.Lock()
	h.configOptions = copied
	if modeOpt, ok := FindConfigOption(copied, "mode", "mode"); ok && strings.TrimSpace(modeOpt.CurrentValue) != "" {
		h.currentMode = strings.TrimSpace(modeOpt.CurrentValue)
	}
	h.mu.Unlock()
}

// UpdateAvailableCommands replaces the cached slash command list.
func (h *SessionHandle) UpdateAvailableCommands(cmds []AvailableCommand) {
	h.mu.Lock()
	h.availableCommands = append([]AvailableCommand(nil), cmds...)
	h.mu.Unlock()
}

// UpdateCurrentMode updates the cached ACP mode ID.
func (h *SessionHandle) UpdateCurrentMode(mode string) {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return
	}
	h.mu.Lock()
	h.currentMode = mode
	for i := range h.configOptions {
		if h.configOptions[i].ID == "mode" || h.configOptions[i].Category == "mode" {
			h.configOptions[i].CurrentValue = mode
			break
		}
	}
	h.mu.Unlock()
}

// SupportsMode reports whether want is advertised in live configOptions or
// the initial legacy modes.availableModes response.
func (h *SessionHandle) SupportsMode(want string) bool {
	if h == nil || want == "" {
		return false
	}
	if opt, ok := FindConfigOption(h.ConfigOptions(), "mode", "mode"); ok {
		for _, o := range opt.Options {
			if strings.TrimSpace(o.Value) == want {
				return true
			}
		}
		return false
	}
	if len(h.OpenResult) == 0 {
		return false
	}
	var resp struct {
		Modes *struct {
			AvailableModes []struct {
				ID string `json:"id"`
			} `json:"availableModes"`
		} `json:"modes"`
	}
	if json.Unmarshal(h.OpenResult, &resp) != nil || resp.Modes == nil {
		return false
	}
	return slices.ContainsFunc(resp.Modes.AvailableModes, func(m struct {
		ID string `json:"id"`
	}) bool {
		return m.ID == want
	})
}

// SetConfigOptionIfChanged calls session/set_config_option only when the cached
// value differs from value (or the option is not present in the cache).
func (h *SessionHandle) SetConfigOptionIfChanged(
	ctx context.Context,
	configID, value string,
	handle func(WireMessage) error,
) (changed bool, raw json.RawMessage, err error) {
	targetID := strings.TrimSpace(configID)
	category := ""
	if strings.EqualFold(targetID, "mode") {
		category = "mode"
	}
	h.mu.RLock()
	if opt, ok := FindConfigOption(h.configOptions, targetID, category); ok {
		if opt.ID != "" {
			targetID = opt.ID
		}
		if opt.CurrentValue == value {
			h.mu.RUnlock()
			return false, nil, nil
		}
	} else if category == "mode" && h.currentMode != "" && h.currentMode == value {
		h.mu.RUnlock()
		return false, nil, nil
	}
	h.mu.RUnlock()

	resp, err := SetConfigOption(ctx, h.Conn, h.SessionID, targetID, value, handle)
	if err != nil {
		return false, nil, err
	}
	if updated := ExtractConfigOptions(resp.Result); len(updated) > 0 {
		h.UpdateConfigOptions(updated)
	} else {
		h.mu.Lock()
		for i := range h.configOptions {
			if h.configOptions[i].ID == targetID || (category == "mode" && strings.EqualFold(h.configOptions[i].Category, "mode")) {
				h.configOptions[i].CurrentValue = value
				break
			}
		}
		if category == "mode" && strings.TrimSpace(value) != "" {
			h.currentMode = strings.TrimSpace(value)
		}
		h.mu.Unlock()
	}
	return true, resp.Result, nil
}

// ApplyDesiredConfigOptions applies generic non-model ACP config option
// overrides in deterministic key order, enforcing ceiling before sending any
// RPC and skipping options not advertised by this session.
func (h *SessionHandle) ApplyDesiredConfigOptions(
	ctx context.Context,
	desired map[string]string,
	ceiling string,
	handle func(WireMessage) error,
) error {
	if len(desired) == 0 {
		return nil
	}
	keys := make([]string, 0, len(desired))
	for k := range desired {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	opts := h.ConfigOptions()
	for _, rawID := range keys {
		id := strings.TrimSpace(rawID)
		val := strings.TrimSpace(desired[rawID])
		if id == "" || val == "" || IsModelOrEffortConfigOption(id, "") {
			continue
		}
		if opt, found := FindConfigOption(opts, id, ""); found {
			if IsModelOrEffortConfigOption(opt.ID, opt.Category) {
				continue
			}
			if err := ValidateConfigOptionValue(opts, opt.ID, val, ceiling); err != nil {
				return err
			}
			if _, _, err := h.SetConfigOptionIfChanged(ctx, opt.ID, val, handle); err != nil {
				if IsRPCMethodNotFound(err) && strings.EqualFold(opt.Category, "mode") {
					if _, modeErr := h.Conn.Call(ctx, "session/set_mode", map[string]any{"sessionId": h.SessionID, "modeId": val}, handle); modeErr == nil {
						h.UpdateCurrentMode(val)
						opts = h.ConfigOptions()
						continue
					} else if !IsRPCMethodNotFound(modeErr) {
						return modeErr
					}
					continue
				}
				return err
			}
			opts = h.ConfigOptions()
			continue
		}
		// Legacy session/modes fallback when no configOptions entry exists for "mode".
		if strings.EqualFold(id, "mode") && h.SupportsMode(val) {
			if ValueExceedsPermissionCeiling(val, "", "", ceiling) {
				return fmt.Errorf("%w: %q exceeds edge ceiling %q", harness.ErrPermissionCeilingExceeded, val, ceiling)
			}
			if _, _, err := h.SetConfigOptionIfChanged(ctx, "mode", val, handle); err != nil {
				if IsRPCMethodNotFound(err) {
					if _, modeErr := h.Conn.Call(ctx, "session/set_mode", map[string]any{"sessionId": h.SessionID, "modeId": val}, handle); modeErr == nil {
						h.UpdateCurrentMode(val)
					} else if !IsRPCMethodNotFound(modeErr) {
						return modeErr
					}
				} else {
					return err
				}
			}
			opts = h.ConfigOptions()
			continue
		}
	}
	return nil
}

// PoolConfig configures a SessionPool.
type PoolConfig struct {
	IdleTTL        time.Duration
	MaxSessions    int
	ReapInterval   time.Duration
	MCPProxy       *mcpproxy.Proxy
	EnableMCPProxy bool
	Now            func() time.Time
}

type poolEntry struct {
	handle         *SessionHandle
	inUse          bool
	evictOnRelease bool
	lastUsed       time.Time
	leaveIdle      func()
}

// SessionPool manages persistent per-session ACP child processes with idle TTL
// eviction, LRU capping, live idle notification draining, and optional loopback
// MCP bearer-token proxying.
//
// Lock-ordering invariant: p.mu is never held while stopping processes, leaving
// idle pumps, running ACP RPCs, or calling MCPProxy. Idle handlers touch only
// SessionHandle.mu, never p.mu.
type startingEntry struct {
	workdir        string
	additionalDirs []string
	evicted        bool
}

type sharedProcess struct {
	fingerprint string
	process     *Process
	caps        Capabilities
	refs        int
	starting    bool
	readyCh     chan struct{}
	startErr    error
}

type SessionPool struct {
	idleTTL      time.Duration
	maxSessions  int
	reapInterval time.Duration
	now          func() time.Time
	mcpProxy     *mcpproxy.Proxy
	ownsProxy    bool

	mu          sync.Mutex
	entries     map[string]*poolEntry
	starting    map[string]*startingEntry
	sharedProcs map[string]*sharedProcess
	startingWG  sync.WaitGroup
	closed      bool

	stopCh   chan struct{}
	reapDone chan struct{}
	stopOnce sync.Once
}

// NewSessionPool creates a SessionPool and starts its background idle reaper.
func NewSessionPool(cfg PoolConfig) (*SessionPool, error) {
	idleTTL := cfg.IdleTTL
	if idleTTL <= 0 {
		idleTTL = DefaultPoolIdleTTL
	}
	maxSessions := cfg.MaxSessions
	if maxSessions <= 0 {
		maxSessions = DefaultPoolMaxSessions
	}
	reapInterval := cfg.ReapInterval
	if reapInterval <= 0 {
		reapInterval = DefaultPoolReapInterval
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	proxy := cfg.MCPProxy
	ownsProxy := false
	if proxy == nil && cfg.EnableMCPProxy {
		var err error
		proxy, err = mcpproxy.New(nil)
		if err != nil {
			return nil, err
		}
		ownsProxy = true
	}
	p := &SessionPool{
		idleTTL:      idleTTL,
		maxSessions:  maxSessions,
		reapInterval: reapInterval,
		now:          nowFn,
		mcpProxy:     proxy,
		ownsProxy:    ownsProxy,
		entries:      make(map[string]*poolEntry),
		starting:     make(map[string]*startingEntry),
		sharedProcs:  make(map[string]*sharedProcess),
		stopCh:       make(chan struct{}),
		reapDone:     make(chan struct{}),
	}
	go p.reapLoop()
	return p, nil
}

// Acquire returns a warm SessionHandle for key when alive and matching
// spec.Fingerprint, or cold-starts (and resumes spec.SessionID when provided)
// otherwise. When key is empty, a new session is opened and registered under
// its returned SessionID with a stable ProxyKey. Callers must call
// Release(handle.Key, healthy) when finished.
func (p *SessionPool) Acquire(
	ctx context.Context,
	key string,
	spec SessionSpec,
	openHandle func(WireMessage) error,
) (*SessionHandle, bool, error) {
	key = strings.TrimSpace(key)
	isNew := key == ""
	startKey := key
	if isNew {
		suffix, err := randomHexSecret(12)
		if err != nil {
			return nil, false, err
		}
		startKey = "new-" + suffix
	}

	var (
		staleHandle *SessionHandle
		evictKey    string
		evictHandle *SessionHandle
		evictLeave  func()
		existing    *poolEntry
		leaveOld    func()
	)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, false, ErrPoolClosed
	}
	if !isNew {
		if _, busy := p.starting[key]; busy {
			p.mu.Unlock()
			return nil, false, ErrSessionBusy
		}
		if e, ok := p.entries[key]; ok {
			if e.inUse {
				p.mu.Unlock()
				return nil, false, ErrSessionBusy
			}
			e.inUse = true
			existing = e
			leaveOld = e.leaveIdle
			e.leaveIdle = nil
		} else {
			p.starting[startKey] = &startingEntry{
				workdir:        filepath.Clean(spec.Cwd),
				additionalDirs: cleanDirSlice(spec.AdditionalDirs),
			}
			p.startingWG.Add(1)
			if len(p.entries)+len(p.starting)-1 >= p.maxSessions {
				evictKey, evictHandle, evictLeave = p.popOldestIdleLocked()
			}
		}
	} else {
		p.starting[startKey] = &startingEntry{
			workdir:        filepath.Clean(spec.Cwd),
			additionalDirs: cleanDirSlice(spec.AdditionalDirs),
		}
		p.startingWG.Add(1)
		if len(p.entries)+len(p.starting)-1 >= p.maxSessions {
			evictKey, evictHandle, evictLeave = p.popOldestIdleLocked()
		}
	}
	p.mu.Unlock()

	if existing != nil {
		if leaveOld != nil {
			leaveOld()
		}
		proxyKey := existing.handle.ProxyKey
		if proxyKey == "" {
			proxyKey = key
		}
		mcpStale := p.mcpProxy != nil && len(spec.MCPServers) > 0 && p.mcpProxy.SawClearedRequest(proxyKey)
		if existing.handle.Alive() && existing.handle.Fingerprint == spec.Fingerprint && !mcpStale {
			p.mu.Lock()
			stillValid := !p.closed && p.entries[key] == existing
			p.mu.Unlock()
			if !stillValid {
				return nil, false, errors.New("acp session was evicted while reusing")
			}
			if p.mcpProxy != nil {
				if len(spec.MCPServers) > 0 {
					if _, secret, err := p.mcpProxy.UpdateSession(proxyKey, spec.MCPServers); err != nil {
						p.releaseIfSame(key, existing, true)
						return nil, false, err
					} else {
						p.mu.Lock()
						valid := !p.closed && p.entries[key] == existing
						p.mu.Unlock()
						if !valid {
							p.mcpProxy.RemoveSession(proxyKey)
							return nil, false, errors.New("acp session was evicted while reusing")
						}
						existing.handle.ProxySecret = secret
					}
				} else {
					p.mcpProxy.RemoveSession(proxyKey)
					existing.handle.ProxySecret = ""
				}
			}
			return existing.handle, true, nil
		}

		// Dead or incompatible fingerprint: recycle the process. Only resume
		// the prior SessionID if it already has prompt/transcript state; a
		// 0-turn handle pre-opened by OpenOrAttach may have no transcript on
		// disk (e.g. Claude -32002, Codex -32603).
		staleHandle = existing.handle
		if !existing.handle.HasPrompted() {
			spec.SessionID = ""
			isNew = true
			if suffix, err := randomHexSecret(12); err == nil {
				startKey = "new-" + suffix
			} else {
				p.mu.Lock()
				if cur, ok := p.entries[key]; ok && cur == existing {
					delete(p.entries, key)
				}
				p.mu.Unlock()
				_ = p.stopSession(staleHandle, nil)
				if p.mcpProxy != nil && staleHandle.ProxyKey != "" {
					p.mcpProxy.RemoveSession(staleHandle.ProxyKey)
				}
				return nil, false, err
			}
		} else if spec.SessionID == "" && staleHandle.SessionID != "" {
			spec.SessionID = staleHandle.SessionID
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, false, ErrPoolClosed
		}
		if cur, ok := p.entries[key]; !ok || cur != existing {
			p.mu.Unlock()
			return nil, false, errors.New("acp session evicted while recycling")
		}
		delete(p.entries, key)
		stEntry := &startingEntry{
			workdir:        filepath.Clean(spec.Cwd),
			additionalDirs: cleanDirSlice(spec.AdditionalDirs),
		}
		p.starting[startKey] = stEntry
		deduct := 1
		// When recycling a 0-turn keyed session under a fresh startKey, also
		// reserve the original key so concurrent Acquire(ctx, key) returns ErrSessionBusy.
		if key != "" && startKey != key {
			p.starting[key] = stEntry
			deduct = 2
		}
		p.startingWG.Add(1)
		if len(p.entries)+len(p.starting)-deduct >= p.maxSessions {
			evictKey, evictHandle, evictLeave = p.popOldestIdleLocked()
		}
		p.mu.Unlock()
	}

	if staleHandle != nil {
		_ = p.stopSession(staleHandle, nil)
		if p.mcpProxy != nil && staleHandle.ProxyKey != "" && staleHandle.ProxyKey != startKey {
			p.mcpProxy.RemoveSession(staleHandle.ProxyKey)
		}
	}
	if evictHandle != nil {
		_ = p.stopSession(evictHandle, evictLeave)
		if p.mcpProxy != nil {
			p.mcpProxy.RemoveSession(FirstNonEmpty(evictHandle.ProxyKey, evictKey))
		}
	}

	handle, err := p.coldStart(ctx, startKey, spec, openHandle)
	if err != nil {
		p.mu.Lock()
		delete(p.starting, startKey)
		if key != "" && startKey != key {
			delete(p.starting, key)
		}
		p.mu.Unlock()
		p.startingWG.Done()
		if p.mcpProxy != nil {
			p.mcpProxy.RemoveSession(startKey)
		}
		return nil, false, err
	}

	finalKey := key
	if isNew {
		finalKey = handle.SessionID
	}
	handle.Key = finalKey
	handle.ProxyKey = startKey

	var (
		stopLate   *SessionHandle
		lateErr    error
		replaceOld *SessionHandle
		replaceLv  func()
	)
	p.mu.Lock()
	st := p.starting[startKey]
	delete(p.starting, startKey)
	if key != "" && startKey != key {
		delete(p.starting, key)
	}
	if p.closed {
		stopLate = handle
		lateErr = ErrPoolClosed
	} else if st != nil && st.evicted {
		stopLate = handle
		lateErr = errors.New("acp session workdir was evicted while starting")
	} else if prev, ok := p.entries[finalKey]; ok && (isNew || prev.inUse) {
		stopLate = handle
		if isNew && !prev.inUse {
			lateErr = fmt.Errorf("acp sessionId %q collided with an existing session", finalKey)
		} else {
			lateErr = ErrSessionBusy
		}
	} else {
		if prev, ok := p.entries[finalKey]; ok {
			replaceOld = prev.handle
			replaceLv = prev.leaveIdle
		}
		p.entries[finalKey] = &poolEntry{
			handle:   handle,
			inUse:    true,
			lastUsed: p.now(),
		}
	}
	p.mu.Unlock()
	p.startingWG.Done()
	if replaceOld != nil {
		_ = p.stopSession(replaceOld, replaceLv)
		if p.mcpProxy != nil {
			p.mcpProxy.RemoveSession(FirstNonEmpty(replaceOld.ProxyKey, replaceOld.Key))
		}
	}
	if stopLate != nil {
		_ = p.stopSession(stopLate, nil)
		if p.mcpProxy != nil {
			p.mcpProxy.RemoveSession(startKey)
		}
		return nil, false, lateErr
	}
	return handle, false, nil
}

func (p *SessionPool) popOldestIdleLocked() (string, *SessionHandle, func()) {
	var (
		oldestKey string
		oldest    *poolEntry
	)
	for k, e := range p.entries {
		if e.inUse {
			continue
		}
		if oldest == nil || e.lastUsed.Before(oldest.lastUsed) {
			oldestKey = k
			oldest = e
		}
	}
	if oldest == nil {
		return "", nil, nil
	}
	delete(p.entries, oldestKey)
	leave := oldest.leaveIdle
	oldest.leaveIdle = nil
	return oldestKey, oldest.handle, leave
}

func (p *SessionPool) acquireSharedProcess(
	ctx context.Context,
	procFP string,
	spec SessionSpec,
	openHandle func(WireMessage) error,
	proxySecrets []string,
) (*sharedProcess, error) {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, ErrPoolClosed
		}
		if sp, ok := p.sharedProcs[procFP]; ok {
			if sp.starting {
				ready := sp.readyCh
				p.mu.Unlock()
				select {
				case <-ready:
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if sp.process != nil && sp.process.Conn != nil && sp.process.Conn.Alive() {
				sp.refs++
				p.mu.Unlock()
				return sp, nil
			}
			// Dead shared process: detach it from the registry and spawn a fresh one.
			delete(p.sharedProcs, procFP)
		}
		sp := &sharedProcess{
			fingerprint: procFP,
			refs:        1,
			starting:    true,
			readyCh:     make(chan struct{}),
		}
		p.sharedProcs[procFP] = sp
		p.mu.Unlock()

		procHandle, caps, startErr := p.startAndInitializeProcess(ctx, spec, openHandle, proxySecrets, true)

		var (
			stopProcess *Process
			closed      bool
		)
		p.mu.Lock()
		sp.starting = false
		closed = p.closed
		if startErr != nil {
			sp.startErr = startErr
			if p.sharedProcs[procFP] == sp {
				delete(p.sharedProcs, procFP)
			}
		} else if closed {
			sp.startErr = ErrPoolClosed
			if p.sharedProcs[procFP] == sp {
				delete(p.sharedProcs, procFP)
			}
			stopProcess = procHandle
		} else {
			sp.process = procHandle
			sp.caps = caps
		}
		close(sp.readyCh)
		p.mu.Unlock()

		if stopProcess != nil {
			_ = stopProcess.Stop()
		}
		if startErr != nil {
			return nil, startErr
		}
		if closed {
			return nil, ErrPoolClosed
		}
		return sp, nil
	}
}

func (p *SessionPool) releaseSharedProcessRef(sp *sharedProcess) error {
	if sp == nil {
		return nil
	}
	var stopProc *Process
	p.mu.Lock()
	if sp.refs > 0 {
		sp.refs--
	}
	dead := sp.process != nil && (sp.process.Conn == nil || !sp.process.Conn.Alive())
	if sp.refs == 0 || dead {
		if p.sharedProcs[sp.fingerprint] == sp {
			delete(p.sharedProcs, sp.fingerprint)
		}
		if sp.refs == 0 {
			stopProc = sp.process
		}
	}
	p.mu.Unlock()
	if stopProc != nil {
		return stopProc.Stop()
	}
	return nil
}

func (p *SessionPool) startAndInitializeProcess(
	ctx context.Context,
	spec SessionSpec,
	openHandle func(WireMessage) error,
	proxySecrets []string,
	takeColdStartLock bool,
) (*Process, Capabilities, error) {
	procSpec := spec.Process
	if spec.PrepareProcess != nil {
		var err error
		procSpec, err = spec.PrepareProcess()
		if err != nil {
			return nil, Capabilities{}, err
		}
	}
	if origOnStop := procSpec.OnStop; origOnStop != nil {
		var once sync.Once
		procSpec.OnStop = func() { once.Do(origOnStop) }
	}
	if takeColdStartLock && spec.ColdStartLock != nil {
		releaseLock, lockErr := spec.ColdStartLock(ctx)
		if lockErr != nil {
			if procSpec.OnStop != nil {
				procSpec.OnStop()
			}
			return nil, Capabilities{}, lockErr
		}
		defer releaseLock()
	}
	procHandle, err := StartProcess(ctx, procSpec)
	if err != nil {
		if procSpec.OnStop != nil {
			procSpec.OnStop()
		}
		return nil, Capabilities{}, err
	}
	initResp, err := procHandle.Conn.Call(ctx, "initialize", InitializeParams(spec.ClientCapabilities), openHandle)
	allSecrets := append(append([]string(nil), proxySecrets...), spec.Secrets...)
	if err != nil {
		_ = procHandle.Stop()
		return nil, Capabilities{}, WithRedactedStderr(err, procHandle.Stderr, allSecrets)
	}
	caps := ParseCapabilities(initResp.Result)
	procHandle.Conn.SetSupportsCloseSession(caps.CloseSession)
	if spec.PreOpen != nil {
		if err := spec.PreOpen(ctx, procHandle.Conn, caps); err != nil {
			_ = procHandle.Stop()
			return nil, Capabilities{}, WithRedactedStderr(err, procHandle.Stderr, allSecrets)
		}
	}
	return procHandle, caps, nil
}

func (p *SessionPool) coldStart(
	ctx context.Context,
	proxyKey string,
	spec SessionSpec,
	openHandle func(WireMessage) error,
) (*SessionHandle, error) {
	servers := spec.MCPServers
	var proxySecret string
	if p.mcpProxy != nil && len(servers) > 0 {
		var err error
		servers, proxySecret, err = p.mcpProxy.UpdateSession(proxyKey, servers)
		if err != nil {
			return nil, err
		}
	}
	mcpServers, err := EncodeMCPServers(servers)
	if err != nil {
		return nil, err
	}

	var proxySecrets []string
	if proxySecret != "" {
		proxySecrets = []string{proxySecret}
	}

	var (
		sp          *sharedProcess
		procHandle  *Process
		caps        Capabilities
		cleanup     func()
		releaseLock = func() {}
	)
	if spec.SupportsMultiplex {
		procFP := FirstNonEmpty(spec.ProcessFingerprint, spec.Fingerprint)
		sp, err = p.acquireSharedProcess(ctx, procFP, spec, openHandle, proxySecrets)
		if err != nil {
			return nil, err
		}
		procHandle = sp.process
		caps = sp.caps
		cleanup = func() { _ = p.releaseSharedProcessRef(sp) }
	} else {
		if spec.ColdStartLock != nil {
			var lockErr error
			releaseLock, lockErr = spec.ColdStartLock(ctx)
			if lockErr != nil {
				return nil, lockErr
			}
			defer releaseLock()
		}
		procHandle, caps, err = p.startAndInitializeProcess(ctx, spec, openHandle, proxySecrets, false)
		if err != nil {
			return nil, err
		}
		cleanup = func() { _ = procHandle.Stop() }
	}
	const (
		maxCapturedTitleSessions  = 16
		maxCapturedUpdatesPerSess = 64
	)
	var capturedMu sync.Mutex
	capturedTitles := map[string]string{}
	capturedUpdates := map[string][]WireMessage{}
	interceptOpen := func(msg WireMessage) error {
		if msg.Method == "session/update" {
			var params struct {
				SessionID string          `json:"sessionId"`
				Update    json.RawMessage `json:"update"`
			}
			if json.Unmarshal(msg.Params, &params) == nil && len(params.Update) > 0 {
				var base struct {
					SessionUpdate string `json:"sessionUpdate"`
					Type          string `json:"type"`
				}
				if json.Unmarshal(params.Update, &base) == nil && FirstNonEmpty(base.SessionUpdate, base.Type) == "session_info_update" {
					if raw := ExtractRawSessionInfoTitle(params.Update); raw != "" {
						capturedMu.Lock()
						if _, exists := capturedTitles[params.SessionID]; exists || params.SessionID == "" || len(capturedTitles) < maxCapturedTitleSessions {
							capturedTitles[params.SessionID] = raw
						}
						capturedMu.Unlock()
					}
					return nil
				}
				// When opening a new session (spec.SessionID == ""), buffer
				// session/update notifications keyed by params.SessionID so
				// concurrent multiplexed session/new calls never leak foreign
				// updates into openHandle before sessionID is known.
				if spec.SessionID == "" {
					capturedMu.Lock()
					if _, exists := capturedUpdates[params.SessionID]; exists || params.SessionID == "" || len(capturedUpdates) < maxCapturedTitleSessions {
						if len(capturedUpdates[params.SessionID]) < maxCapturedUpdatesPerSess {
							capturedUpdates[params.SessionID] = append(capturedUpdates[params.SessionID], msg)
						}
					}
					capturedMu.Unlock()
					return nil
				}
				if params.SessionID != "" && params.SessionID != spec.SessionID {
					return nil
				}
			}
		}
		if openHandle != nil {
			return openHandle(msg)
		}
		if msg.Method != "" && HasID(msg.ID) {
			_ = procHandle.Conn.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported while opening session", msg.Method))
		}
		return nil
	}
	sysPrompt, _ := BuildSystemAndUserPrompts(caps, spec.SystemPrompt, "")
	sessionResp, err := OpenSession(ctx, procHandle.Conn, caps, OpenSessionParams{
		SessionID:    spec.SessionID,
		Cwd:          spec.Cwd,
		MCPServers:   mcpServers,
		Meta:         spec.Meta,
		SystemPrompt: sysPrompt,
	}, interceptOpen)
	if err != nil {
		if sp != nil && spec.SessionID != "" && procHandle != nil && procHandle.Conn != nil && !p.hasActiveSessionID(spec.SessionID) {
			procHandle.Conn.UnregisterSession(spec.SessionID)
		}
		cleanup()
		return nil, WithRedactedStderr(err, procHandle.Stderr, append(append([]string(nil), proxySecrets...), spec.Secrets...))
	}
	releaseLock()
	sessionID := ExtractSessionID(sessionResp.Result)
	if spec.SessionID != "" && sessionID == "" {
		sessionID = spec.SessionID
	}
	if sessionID == "" {
		cleanup()
		return nil, errors.New("ACP session response did not include a sessionId")
	}
	if spec.SessionID != "" && spec.SessionID != sessionID {
		if sp != nil && procHandle != nil && procHandle.Conn != nil && !p.hasActiveSessionID(sessionID) {
			if caps.CloseSession && procHandle.Conn.Alive() {
				closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_, _ = procHandle.Conn.Call(closeCtx, "session/close", map[string]any{"sessionId": sessionID}, nil)
				cancel()
			}
			procHandle.Conn.UnregisterSession(sessionID)
		}
		cleanup()
		return nil, fmt.Errorf("ACP session response referenced foreign session %q", sessionID)
	}
	procHandle.Conn.EnsureSession(sessionID)

	opts := ExtractConfigOptions(sessionResp.Result)
	cmds := ExtractAvailableCommands(sessionResp.Result)
	mode := extractInitialMode(sessionResp.Result, opts)

	h := &SessionHandle{
		Key:            proxyKey,
		ProxyKey:       proxyKey,
		SessionID:      sessionID,
		Fingerprint:    spec.Fingerprint,
		Workdir:        filepath.Clean(spec.Cwd),
		AdditionalDirs: cleanDirSlice(spec.AdditionalDirs),
		Process:        procHandle,
		Conn:           procHandle.Conn,
		Caps:           caps,
		ProxySecret:    proxySecret,
		OpenResult:     append(json.RawMessage(nil), sessionResp.Result...),
		sharedProc:     sp,
	}
	if spec.SessionID != "" {
		h.MarkPrompted()
	}
	if len(opts) > 0 {
		h.UpdateConfigOptions(opts)
	}
	if len(cmds) > 0 {
		h.UpdateAvailableCommands(cmds)
	}
	if mode != "" {
		h.UpdateCurrentMode(mode)
	}
	capturedMu.Lock()
	rawTitle := FirstNonEmpty(capturedTitles[sessionID], capturedTitles[""])
	matchedUpdates := append([]WireMessage(nil), capturedUpdates[sessionID]...)
	if !spec.SupportsMultiplex {
		matchedUpdates = append(matchedUpdates, capturedUpdates[""]...)
	}
	capturedMu.Unlock()
	if rawTitle != "" {
		h.RecordPendingTitle(rawTitle)
	}
	for _, msg := range matchedUpdates {
		handleIdleMessage(h, msg)
	}
	return h, nil
}

func extractInitialMode(raw json.RawMessage, opts []ConfigOption) string {
	if modeOpt, ok := FindConfigOption(opts, "mode", "mode"); ok && strings.TrimSpace(modeOpt.CurrentValue) != "" {
		return strings.TrimSpace(modeOpt.CurrentValue)
	}
	var resp struct {
		Modes *struct {
			CurrentModeID string `json:"currentModeId"`
		} `json:"modes"`
	}
	if json.Unmarshal(raw, &resp) == nil && resp.Modes != nil {
		return strings.TrimSpace(resp.Modes.CurrentModeID)
	}
	return ""
}

// Release returns a checked-out session to the pool and begins draining idle
// notifications. If healthy is false or the connection died, the process is
// stopped and evicted immediately.
func (p *SessionPool) Release(key string, healthy bool) {
	p.releaseIfSame(key, nil, healthy)
}

func (p *SessionPool) releaseIfSame(key string, expected *poolEntry, healthy bool) {
	p.mu.Lock()
	entry, ok := p.entries[key]
	if !ok || (expected != nil && entry != expected) {
		p.mu.Unlock()
		return
	}
	if !healthy || entry.evictOnRelease || !entry.handle.Alive() || p.closed {
		delete(p.entries, key)
		leave := entry.leaveIdle
		entry.leaveIdle = nil
		h := entry.handle
		p.mu.Unlock()
		_ = p.stopSession(h, leave)
		if p.mcpProxy != nil {
			p.mcpProxy.RemoveSession(FirstNonEmpty(h.ProxyKey, key))
		}
		return
	}
	if !entry.inUse {
		p.mu.Unlock()
		return
	}
	h := entry.handle
	entry.inUse = false
	entry.lastUsed = p.now()
	entry.leaveIdle = h.Conn.EnterIdleSession(h.SessionID, func(msg WireMessage) {
		handleIdleMessage(h, msg)
	})
	if p.mcpProxy != nil {
		p.mcpProxy.ClearSessionServers(FirstNonEmpty(h.ProxyKey, key))
	}
	p.mu.Unlock()
}

func (p *SessionPool) stopSession(h *SessionHandle, leave func()) error {
	if h == nil {
		if leave != nil {
			leave()
		}
		return nil
	}
	if h.sharedProc != nil {
		if leave != nil {
			leave()
		}
		if h.Conn != nil && h.SessionID != "" {
			if h.Conn.Alive() && h.Caps.CloseSession {
				closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_, _ = h.Conn.Call(closeCtx, "session/close", map[string]any{"sessionId": h.SessionID}, nil)
				cancel()
			}
			h.Conn.UnregisterSession(h.SessionID)
		}
		return p.releaseSharedProcessRef(h.sharedProc)
	}
	return stopAndLeave(h, leave)
}

func stopAndLeave(h *SessionHandle, leave func()) error {
	var err error
	if h != nil && h.Process != nil {
		// Stop the child process BEFORE waiting on leave() so a wedged child
		// whose stdin pipe buffer is full cannot deadlock handleIdleMessage.
		err = h.Process.Stop()
	}
	if leave != nil {
		leave()
	}
	return err
}

func cleanDirSlice(dirs []string) []string {
	if len(dirs) == 0 {
		return nil
	}
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if trimmed := strings.TrimSpace(d); trimmed != "" {
			out = append(out, filepath.Clean(trimmed))
		}
	}
	return out
}

func handleMatchesDir(h *SessionHandle, dir string) bool {
	if h == nil {
		return false
	}
	if h.Workdir == dir {
		return true
	}
	return slices.Contains(h.AdditionalDirs, dir)
}

func (p *SessionPool) hasActiveSessionID(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, entry := range p.entries {
		if entry != nil && entry.handle != nil && entry.handle.SessionID == sessionID {
			return true
		}
	}
	return false
}

func handleIdleMessage(h *SessionHandle, msg WireMessage) {
	if msg.Method == "" {
		return
	}
	if msg.Method == "session/update" {
		sid, kind, update, ok := parseSessionUpdate(msg.Params)
		if !ok {
			return
		}
		if sid != "" && h.SessionID != "" && sid != h.SessionID {
			return
		}
		switch kind {
		case "config_option_update":
			if opts := ExtractConfigOptions(update); len(opts) > 0 {
				h.UpdateConfigOptions(opts)
			}
		case "available_commands_update":
			if cmds, present := ExtractAvailableCommandsPresent(update); present {
				h.UpdateAvailableCommands(cmds)
			}
		case "current_mode_update":
			var payload struct {
				CurrentModeID string `json:"currentModeId"`
				ModeID        string `json:"modeId"`
				Mode          string `json:"mode"`
			}
			if json.Unmarshal(update, &payload) == nil {
				if mode := FirstNonEmpty(payload.CurrentModeID, payload.ModeID, payload.Mode); mode != "" {
					h.UpdateCurrentMode(mode)
				}
			}
		case "session_info_update":
			if raw := ExtractRawSessionInfoTitle(update); raw != "" {
				h.RecordPendingTitle(raw)
			}
		}
		return
	}
	if HasID(msg.ID) && h.Conn != nil {
		_ = h.Conn.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported while session is idle", msg.Method))
	}
}

// SetConfigOption applies a live configuration update to an idle pooled ACP
// session. It returns harness.ErrSessionNotFound when key is absent and
// harness.ErrSessionBusy when a turn is currently executing on the session.
func (p *SessionPool) SetConfigOption(ctx context.Context, key, configID, value string) ([]ConfigOption, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, harness.ErrSessionNotFound
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, ErrPoolClosed
	}
	if _, starting := p.starting[key]; starting {
		p.mu.Unlock()
		return nil, harness.ErrSessionBusy
	}
	entry, ok := p.entries[key]
	if !ok {
		p.mu.Unlock()
		return nil, harness.ErrSessionNotFound
	}
	if entry.inUse {
		p.mu.Unlock()
		return nil, harness.ErrSessionBusy
	}
	entry.inUse = true
	leaveOld := entry.leaveIdle
	entry.leaveIdle = nil
	h := entry.handle
	p.mu.Unlock()

	if leaveOld != nil {
		leaveOld()
	}
	handleIdleFn := func(msg WireMessage) error {
		handleIdleMessage(h, msg)
		return nil
	}
	_, _, err := h.SetConfigOptionIfChanged(ctx, configID, value, handleIdleFn)
	if err != nil && IsRPCMethodNotFound(err) {
		isModeOption := strings.EqualFold(strings.TrimSpace(configID), "mode")
		if !isModeOption {
			for _, opt := range h.ConfigOptions() {
				if strings.EqualFold(opt.ID, strings.TrimSpace(configID)) && strings.EqualFold(opt.Category, "mode") {
					isModeOption = true
					break
				}
			}
		}
		if isModeOption {
			if _, modeErr := h.Conn.Call(ctx, "session/set_mode", map[string]any{"sessionId": h.SessionID, "modeId": value}, handleIdleFn); modeErr == nil {
				h.UpdateCurrentMode(value)
				err = nil
			} else {
				err = modeErr
			}
		}
	}
	healthy := h.Alive()
	if err != nil {
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			healthy = false
		}
	}
	updated := h.ConfigOptions()
	p.Release(h.Key, healthy)
	return updated, err
}

// ConfigOptions returns a snapshot of the cached config options for an idle or
// active pooled session without mutating it.
func (p *SessionPool) ConfigOptions(key string) ([]ConfigOption, bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, false
	}
	p.mu.Lock()
	entry, ok := p.entries[key]
	var h *SessionHandle
	if ok {
		h = entry.handle
	}
	p.mu.Unlock()
	if h == nil {
		return nil, false
	}
	return h.ConfigOptions(), true
}

// ValidateLiveConfigUpdate checks configID/value generically against the pooled
// session's advertised configOptions and enforces the edge permission ceiling.
func (p *SessionPool) ValidateLiveConfigUpdate(sessionID, configID, value, ceiling string) error {
	id := strings.TrimSpace(configID)
	val := strings.TrimSpace(value)
	var opts []ConfigOption
	if p != nil {
		if cached, ok := p.ConfigOptions(sessionID); ok {
			opts = cached
		}
	}
	return ValidateConfigOptionValue(opts, id, val, ceiling)
}

// EvictIdle atomically stops and removes an idle pooled session for key.
// It returns harness.ErrSessionNotFound when key is absent and
// harness.ErrSessionBusy when a turn is currently starting or running.
func (p *SessionPool) EvictIdle(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return harness.ErrSessionNotFound
	}
	p.mu.Lock()
	if _, starting := p.starting[key]; starting {
		p.mu.Unlock()
		return harness.ErrSessionBusy
	}
	entry, ok := p.entries[key]
	if !ok {
		p.mu.Unlock()
		return harness.ErrSessionNotFound
	}
	if entry.inUse {
		p.mu.Unlock()
		return harness.ErrSessionBusy
	}
	delete(p.entries, key)
	leave := entry.leaveIdle
	entry.leaveIdle = nil
	h := entry.handle
	p.mu.Unlock()
	err := p.stopSession(h, leave)
	if p.mcpProxy != nil {
		p.mcpProxy.RemoveSession(FirstNonEmpty(h.ProxyKey, key))
	}
	return err
}

// Evict stops and removes the pooled session for key if present.
func (p *SessionPool) Evict(key string) error {
	p.mu.Lock()
	entry, ok := p.entries[key]
	if !ok {
		p.mu.Unlock()
		return nil
	}
	delete(p.entries, key)
	leave := entry.leaveIdle
	entry.leaveIdle = nil
	h := entry.handle
	p.mu.Unlock()
	err := p.stopSession(h, leave)
	if p.mcpProxy != nil {
		p.mcpProxy.RemoveSession(FirstNonEmpty(h.ProxyKey, key))
	}
	return err
}

// EvictWorkdir stops and removes all idle or active pooled sessions bound to workdir
// (including AdditionalDirs) and marks matching in-flight cold starts for abort.
func (p *SessionPool) EvictWorkdir(workdir string) error {
	clean := filepath.Clean(strings.TrimSpace(workdir))
	type victim struct {
		key    string
		handle *SessionHandle
		leave  func()
		inUse  bool
	}
	var victims []victim
	var activeShared []*SessionHandle
	p.mu.Lock()
	for k, e := range p.entries {
		if handleMatchesDir(e.handle, clean) {
			if e.inUse && e.handle != nil && e.handle.sharedProc != nil {
				// Keep the entry until Release runs full session/close +
				// UnregisterSession + releaseSharedProcessRef so nothing leaks.
				e.evictOnRelease = true
				activeShared = append(activeShared, e.handle)
				continue
			}
			victims = append(victims, victim{key: k, handle: e.handle, leave: e.leaveIdle, inUse: e.inUse})
			delete(p.entries, k)
		}
	}
	for _, st := range p.starting {
		if st.workdir == clean || slices.Contains(st.additionalDirs, clean) {
			st.evicted = true
		}
	}
	p.mu.Unlock()
	for _, h := range activeShared {
		if h.Conn != nil && h.SessionID != "" && h.Conn.Alive() {
			_ = h.Conn.Notify("session/cancel", map[string]any{"sessionId": h.SessionID})
		}
	}
	var errs []error
	for _, v := range victims {
		errs = append(errs, p.stopSession(v.handle, v.leave))
		if p.mcpProxy != nil {
			p.mcpProxy.RemoveSession(FirstNonEmpty(v.handle.ProxyKey, v.key))
		}
	}
	return errors.Join(errs...)
}

// Reap evicts all idle sessions that have died or exceeded IdleTTL.
func (p *SessionPool) Reap() int {
	type victim struct {
		key    string
		handle *SessionHandle
		leave  func()
	}
	now := p.now()
	var victims []victim
	p.mu.Lock()
	for k, e := range p.entries {
		if e.inUse {
			continue
		}
		if !e.handle.Alive() || now.Sub(e.lastUsed) >= p.idleTTL {
			victims = append(victims, victim{key: k, handle: e.handle, leave: e.leaveIdle})
			delete(p.entries, k)
		}
	}
	p.mu.Unlock()
	for _, v := range victims {
		_ = p.stopSession(v.handle, v.leave)
		if p.mcpProxy != nil {
			p.mcpProxy.RemoveSession(FirstNonEmpty(v.handle.ProxyKey, v.key))
		}
	}
	return len(victims)
}

func (p *SessionPool) reapLoop() {
	defer close(p.reapDone)
	ticker := time.NewTicker(p.reapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-p.stopCh:
			return
		case <-ticker.C:
			p.Reap()
		}
	}
}

// OpenOrAttach opens or attaches a pooled ACP session without running a prompt
// turn, waits briefly for async available_commands_update if none arrived
// inline, applies any desired non-model config options within ceiling, and
// releases the handle back to the pool warm.
func (p *SessionPool) OpenOrAttach(
	ctx context.Context,
	key string,
	spec SessionSpec,
	desired map[string]string,
	ceiling string,
	commandsGraceWait time.Duration,
	secrets []string,
) (harness.SessionInfo, error) {
	h, reused, err := p.Acquire(ctx, key, spec, nil)
	if err != nil {
		return harness.SessionInfo{}, err
	}
	healthy := true
	defer func() {
		p.Release(h.Key, healthy)
	}()

	allSecrets := append([]string(nil), secrets...)
	allSecrets = append(allSecrets, spec.Secrets...)
	if h.ProxySecret != "" {
		allSecrets = append(allSecrets, h.ProxySecret)
	}
	if len(desired) > 0 {
		if err := h.ApplyDesiredConfigOptions(ctx, desired, ceiling, func(msg WireMessage) error {
			handleIdleMessage(h, msg)
			return nil
		}); err != nil {
			if errors.Is(err, harness.ErrPermissionCeilingExceeded) || ctx.Err() != nil || !h.Alive() {
				if !reused {
					healthy = false
				}
				_, redErr := RedactResult(harness.Result{}, err, allSecrets)
				return harness.SessionInfo{}, redErr
			}
			// Non-fatal on initial attach if an option is unsupported.
		}
	}
	if len(h.AvailableCommands()) == 0 && commandsGraceWait > 0 && h.Alive() {
		leave := h.Conn.EnterIdleSession(h.SessionID, func(msg WireMessage) {
			handleIdleMessage(h, msg)
		})
		timer := time.NewTimer(commandsGraceWait)
		poll := time.NewTicker(25 * time.Millisecond)
		connDone := h.Conn.Done()
	waitLoop:
		for {
			select {
			case <-ctx.Done():
				break waitLoop
			case <-connDone:
				break waitLoop
			case <-timer.C:
				break waitLoop
			case <-poll.C:
				if len(h.AvailableCommands()) > 0 {
					break waitLoop
				}
			}
		}
		timer.Stop()
		poll.Stop()
		leave()
	}
	if !h.Alive() {
		healthy = false
	}
	evictPending := false
	p.mu.Lock()
	if e, ok := p.entries[h.Key]; ok && e.evictOnRelease {
		evictPending = true
	}
	p.mu.Unlock()
	filteredOpts := FilterConfigOptions(NonModelConfigOptions(h.ConfigOptions()), ceiling)
	for i := range filteredOpts {
		filteredOpts[i].Name = RedactSecrets(filteredOpts[i].Name, allSecrets)
		filteredOpts[i].CurrentValue = RedactSecrets(filteredOpts[i].CurrentValue, allSecrets)
		for j := range filteredOpts[i].Options {
			filteredOpts[i].Options[j].Name = RedactSecrets(filteredOpts[i].Options[j].Name, allSecrets)
			filteredOpts[i].Options[j].Description = RedactSecrets(filteredOpts[i].Options[j].Description, allSecrets)
		}
	}
	return harness.SessionInfo{
		SessionID:         h.SessionID,
		ConfigOptions:     filteredOpts,
		AvailableCommands: NormalizeAvailableCommands(h.AvailableCommands(), MaxPreviewAvailableCommands, allSecrets),
		CurrentMode:       RedactSecrets(h.CurrentMode(), allSecrets),
		Warm:              h.Alive() && !evictPending,
	}, nil
}

// SessionKeys returns a sorted snapshot of currently tracked session keys.
func (p *SessionPool) SessionKeys() []string {
	p.mu.Lock()
	keys := make([]string, 0, len(p.entries))
	for k := range p.entries {
		keys = append(keys, k)
	}
	p.mu.Unlock()
	slices.Sort(keys)
	return keys
}

// Close stops the reaper, terminates all pooled ACP processes, and closes the
// MCP proxy when owned by the pool.
func (p *SessionPool) Close() error {
	p.stopOnce.Do(func() {
		close(p.stopCh)
	})
	<-p.reapDone

	type victim struct {
		key    string
		handle *SessionHandle
		leave  func()
	}
	p.mu.Lock()
	p.closed = true
	victims := make([]victim, 0, len(p.entries))
	for k, e := range p.entries {
		victims = append(victims, victim{key: k, handle: e.handle, leave: e.leaveIdle})
		delete(p.entries, k)
	}
	p.mu.Unlock()

	var errs []error
	for _, v := range victims {
		errs = append(errs, p.stopSession(v.handle, v.leave))
		if p.mcpProxy != nil {
			p.mcpProxy.RemoveSession(FirstNonEmpty(v.handle.ProxyKey, v.key))
		}
	}
	p.startingWG.Wait()
	// Stop any remaining shared processes if refs leaked or Close raced with startup.
	var leftover []*Process
	p.mu.Lock()
	for fp, sp := range p.sharedProcs {
		if sp.process != nil {
			leftover = append(leftover, sp.process)
		}
		delete(p.sharedProcs, fp)
	}
	p.mu.Unlock()
	for _, proc := range leftover {
		errs = append(errs, proc.Stop())
	}
	if p.ownsProxy && p.mcpProxy != nil {
		errs = append(errs, p.mcpProxy.Close())
	}
	return errors.Join(errs...)
}
