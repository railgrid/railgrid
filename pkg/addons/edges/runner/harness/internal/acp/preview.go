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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	// DefaultPreviewMaxFolders caps distinct enrolled folders cached by one PreviewManager.
	DefaultPreviewMaxFolders = 8
	// DefaultPreviewIdleTTL evicts unused preview entries (and idle preview sessions).
	DefaultPreviewIdleTTL = 10 * time.Minute
	// DefaultPreviewFreshnessTTL bounds how long a cached preview entry is reused
	// even if skill-directory stat signatures have not changed.
	DefaultPreviewFreshnessTTL = 3 * time.Minute
	// DefaultPreviewReapInterval paces background idle reaping of preview entries.
	DefaultPreviewReapInterval = time.Minute
	// DefaultPreviewProbeTimeout bounds one shared in-flight preview probe so
	// detaching from a cancelled leader context cannot hang indefinitely.
	DefaultPreviewProbeTimeout = 15 * time.Second
)

// PreviewConfig configures a workspace PreviewManager isolated from the
// active-turn SessionPool budget.
type PreviewConfig struct {
	MaxFolders        int
	IdleTTL           time.Duration
	FreshnessTTL      time.Duration
	ReapInterval      time.Duration
	CommandsGraceWait time.Duration
	ProbeTimeout      time.Duration
	// SupportsMultiplex keeps 1 lightweight idle preview session per cached
	// folder on a single shared warm ACP preview process so live
	// available_commands_update / config_option_update notifications stream in
	// without spawning per-folder processes. When false, each cache miss runs
	// a serialized short-lived session/new + session/close probe and caches
	// the resulting SessionMeta in memory.
	SupportsMultiplex  bool
	PrepareProcess     func(cwd string) (ProcessSpec, error)
	ColdStartLock      func(ctx context.Context) (func(), error)
	ClientCapabilities map[string]any
	SessionMetaParams  func(cwd string) map[string]any
	PermissionCeiling  func() string
	GlobalSkillDirs    func() []string
	Secrets            func() []string
	Now                func() time.Time
}

type previewEntry struct {
	key       string
	cwd       string
	sig       string
	probedAt  time.Time
	lastUsed  time.Time
	sessionID string
	leaveIdle func()
	mu        sync.RWMutex
	config    []harness.ConfigOption
	commands  []harness.AvailableCommand
}

func (e *previewEntry) snapshot(ceiling string, secrets []string) harness.SessionMeta {
	e.mu.RLock()
	cfg := harness.CloneConfigOptions(e.config)
	cmds := harness.CloneAvailableCommands(e.commands)
	e.mu.RUnlock()
	return harness.SessionMeta{
		ConfigOptions:     FilterConfigOptions(NonModelConfigOptions(cfg), ceiling),
		AvailableCommands: NormalizeAvailableCommands(cmds, MaxPreviewAvailableCommands, secrets),
	}
}

func (e *previewEntry) updateConfigOptions(opts []harness.ConfigOption) {
	if len(opts) == 0 {
		return
	}
	e.mu.Lock()
	e.config = harness.CloneConfigOptions(opts)
	e.mu.Unlock()
}

func (e *previewEntry) updateAvailableCommands(cmds []harness.AvailableCommand) {
	e.mu.Lock()
	e.commands = harness.CloneAvailableCommands(cmds)
	e.mu.Unlock()
}

type previewInflight struct {
	done chan struct{}
	meta harness.SessionMeta
	err  error
}

// PreviewManager caches pre-turn ACP SessionMeta (configOptions and
// availableCommands) keyed by clean workspace cwd, bounded by an independent
// LRU and idle TTL so blank chat tabs never evict active SessionPool threads.
type PreviewManager struct {
	cfg PreviewConfig

	mu       sync.Mutex
	entries  map[string]*previewEntry
	inflight map[string]*previewInflight
	closed   bool

	// Shared warm preview process when cfg.SupportsMultiplex is true.
	procMu sync.Mutex
	proc   *Process
	caps   Capabilities

	// Serializes non-multiplexed short-lived probes so bursty folder switches
	// do not fork-bomb cold ACP processes.
	probeSerMu sync.Mutex

	stopCh   chan struct{}
	reapDone chan struct{}
	stopOnce sync.Once
}

// NewPreviewManager creates a PreviewManager and starts its idle reaper.
func NewPreviewManager(cfg PreviewConfig) *PreviewManager {
	if cfg.MaxFolders <= 0 {
		cfg.MaxFolders = DefaultPreviewMaxFolders
	}
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = DefaultPreviewIdleTTL
	}
	if cfg.FreshnessTTL <= 0 {
		cfg.FreshnessTTL = DefaultPreviewFreshnessTTL
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = DefaultPreviewReapInterval
	}
	if cfg.CommandsGraceWait <= 0 {
		cfg.CommandsGraceWait = DefaultPreviewCommandsWait
	}
	if cfg.ProbeTimeout <= 0 {
		cfg.ProbeTimeout = DefaultPreviewProbeTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	m := &PreviewManager{
		cfg:      cfg,
		entries:  make(map[string]*previewEntry),
		inflight: make(map[string]*previewInflight),
		stopCh:   make(chan struct{}),
		reapDone: make(chan struct{}),
	}
	go m.reapLoop()
	return m
}

// Probe returns pre-turn SessionMeta for cwd (or empty string for global
// defaults), serving from cache when fresh and skill-dir stat signatures match.
func (m *PreviewManager) Probe(ctx context.Context, cwd string) (harness.SessionMeta, error) {
	if err := ctx.Err(); err != nil {
		return harness.SessionMeta{}, err
	}
	key := cleanPreviewKey(cwd)
	sig := m.skillDirsSignature(key)
	now := m.cfg.Now()
	ceiling := m.ceiling()
	secrets := m.secrets()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return harness.SessionMeta{}, ErrPoolClosed
	}
	if entry, ok := m.entries[key]; ok {
		alive := !m.cfg.SupportsMultiplex || m.sharedProcessAlive()
		if alive && entry.sig == sig && now.Sub(entry.probedAt) < m.cfg.FreshnessTTL {
			entry.lastUsed = now
			m.mu.Unlock()
			return entry.snapshot(ceiling, secrets), nil
		}
	}
	if call, ok := m.inflight[key]; ok {
		m.mu.Unlock()
		select {
		case <-call.done:
			return cloneSessionMeta(call.meta), call.err
		case <-ctx.Done():
			return harness.SessionMeta{}, ctx.Err()
		}
	}
	call := &previewInflight{done: make(chan struct{})}
	m.inflight[key] = call
	probeTimeout := m.cfg.ProbeTimeout
	m.mu.Unlock()

	// Run the shared in-flight probe on a detached context with its own deadline
	// (still cancelled on PreviewManager.Close) so cancelling the first caller's
	// HTTP request does not fail other waiters sharing this single-flight call.
	probeCtx, cancelProbe := context.WithTimeout(context.WithoutCancel(ctx), probeTimeout)
	probeDone := make(chan struct{})
	go func() {
		select {
		case <-m.stopCh:
			cancelProbe()
		case <-probeDone:
		}
	}()
	go func() {
		defer close(probeDone)
		defer cancelProbe()

		var (
			entry *previewEntry
			err   error
		)
		if m.cfg.SupportsMultiplex {
			entry, err = m.probeMultiplexed(probeCtx, key, sig)
		} else {
			entry, err = m.probeShortLived(probeCtx, key, sig)
		}

		var (
			evicted     []*previewEntry
			meta        harness.SessionMeta
			closedAfter bool
		)
		m.mu.Lock()
		delete(m.inflight, key)
		closedAfter = m.closed
		if err == nil && closedAfter {
			err = ErrPoolClosed
			if entry != nil {
				evicted = append(evicted, entry)
			}
		} else if err == nil && entry != nil {
			if prev, ok := m.entries[key]; ok {
				evicted = append(evicted, prev)
			}
			m.entries[key] = entry
			for len(m.entries) > m.cfg.MaxFolders {
				if victim := m.popOldestLocked(key); victim != nil {
					evicted = append(evicted, victim)
				} else {
					break
				}
			}
			meta = entry.snapshot(ceiling, secrets)
		}
		call.meta = meta
		call.err = err
		close(call.done)
		m.mu.Unlock()

		for _, victim := range evicted {
			m.teardownEntry(victim)
		}
		if closedAfter {
			m.resetSharedProcess(nil)
		}
	}()

	select {
	case <-call.done:
		return cloneSessionMeta(call.meta), call.err
	case <-ctx.Done():
		return harness.SessionMeta{}, ctx.Err()
	}
}

func (m *PreviewManager) probeMultiplexed(ctx context.Context, key, sig string) (*previewEntry, error) {
	proc, caps, err := m.ensureSharedProcess(ctx, key)
	if err != nil {
		return nil, err
	}
	probeCwd := key
	var tempDir string
	if probeCwd == "" {
		tempDir, err = os.MkdirTemp("", "railgrid-acp-preview-*")
		if err != nil {
			return nil, fmt.Errorf("creating preview probe directory: %w", err)
		}
		probeCwd = tempDir
		defer func() { _ = os.RemoveAll(tempDir) }()
	}
	params := map[string]any{
		"cwd":        probeCwd,
		"mcpServers": []map[string]any{},
	}
	if m.cfg.SessionMetaParams != nil {
		if meta := m.cfg.SessionMetaParams(probeCwd); len(meta) > 0 {
			params["_meta"] = meta
		}
	}

	var (
		capturedCmds   []AvailableCommand
		capturedBySess = map[string][]AvailableCommand{}
		capturedOpts   []ConfigOption
		capturedOptMap = map[string][]ConfigOption{}
	)
	handleOpen := func(msg WireMessage) error {
		if msg.Method != "session/update" {
			if msg.Method != "" && HasID(msg.ID) {
				_ = proc.Conn.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported on preview session", msg.Method))
			}
			return nil
		}
		if sid, cmds, ok := extractAvailableCommandsUpdate(msg.Params); ok {
			if sid != "" {
				capturedBySess[sid] = cmds
			} else {
				capturedCmds = cmds
			}
			return nil
		}
		if sid, opts, ok := extractConfigOptionsUpdate(msg.Params); ok {
			if sid != "" {
				capturedOptMap[sid] = opts
			} else {
				capturedOpts = opts
			}
		}
		return nil
	}

	openCtx, cancelOpen := context.WithTimeout(ctx, 10*time.Second)
	defer cancelOpen()
	resp, err := proc.Conn.Call(openCtx, "session/new", params, handleOpen)
	if err != nil {
		if !proc.Conn.Alive() {
			m.resetSharedProcess(proc)
		}
		return nil, WithRedactedStderr(err, proc.Stderr, m.secrets())
	}
	sid := ExtractSessionID(resp.Result)
	if sid == "" {
		return nil, errors.New("ACP preview session/new did not return a sessionId")
	}
	opts := ExtractConfigOptions(resp.Result)
	if len(opts) == 0 {
		if len(capturedOptMap[sid]) > 0 {
			opts = capturedOptMap[sid]
		} else if len(capturedOpts) > 0 {
			opts = capturedOpts
		}
	}
	cmds := ExtractAvailableCommands(resp.Result)
	if len(cmds) == 0 {
		if len(capturedBySess[sid]) > 0 {
			cmds = capturedBySess[sid]
		} else if len(capturedCmds) > 0 {
			cmds = capturedCmds
		}
	}
	if len(cmds) == 0 && m.cfg.CommandsGraceWait > 0 {
		waitCtx, cancelWait := context.WithTimeout(openCtx, m.cfg.CommandsGraceWait)
		_ = proc.Conn.WaitSessionUpdate(waitCtx, sid, func(msg WireMessage) bool {
			if msg.Method != "session/update" {
				return false
			}
			if updSID, updOpts, ok := extractConfigOptionsUpdate(msg.Params); ok && (updSID == "" || updSID == sid) {
				opts = updOpts
			}
			if updSID, updCmds, ok := extractAvailableCommandsUpdate(msg.Params); ok && (updSID == "" || updSID == sid) {
				cmds = updCmds
				return true
			}
			return false
		})
		cancelWait()
	}

	now := m.cfg.Now()
	entry := &previewEntry{
		key:      key,
		cwd:      key,
		sig:      sig,
		probedAt: now,
		lastUsed: now,
		config:   harness.CloneConfigOptions(opts),
		commands: harness.CloneAvailableCommands(cmds),
	}

	// Keep 1 lightweight idle preview session for enrolled folders; for empty
	// cwd (temp dir), close immediately so the temp dir is not pinned.
	if key != "" && caps.CloseSession {
		entry.sessionID = sid
		entry.leaveIdle = proc.Conn.EnterIdleSession(sid, func(msg WireMessage) {
			if msg.Method != "session/update" {
				if HasID(msg.ID) {
					_ = proc.Conn.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported on preview session", msg.Method))
				}
				return
			}
			if updSID, updOpts, ok := extractConfigOptionsUpdate(msg.Params); ok && (updSID == "" || updSID == sid) {
				entry.updateConfigOptions(updOpts)
			}
			if updSID, updCmds, ok := extractAvailableCommandsUpdate(msg.Params); ok && (updSID == "" || updSID == sid) {
				entry.updateAvailableCommands(updCmds)
			}
		})
	} else {
		if caps.CloseSession && proc.Conn.Alive() {
			closeCtx, cancelClose := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_, _ = proc.Conn.Call(closeCtx, "session/close", map[string]any{"sessionId": sid}, nil)
			cancelClose()
		}
		proc.Conn.UnregisterSession(sid)
	}
	return entry, nil
}

func (m *PreviewManager) probeShortLived(ctx context.Context, key, sig string) (*previewEntry, error) {
	m.probeSerMu.Lock()
	defer m.probeSerMu.Unlock()

	if m.cfg.ColdStartLock != nil {
		release, err := m.cfg.ColdStartLock(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}

	probeCwd := key
	if probeCwd == "" {
		tempDir, err := os.MkdirTemp("", "railgrid-acp-preview-*")
		if err != nil {
			return nil, fmt.Errorf("creating preview probe directory: %w", err)
		}
		probeCwd = tempDir
		defer func() { _ = os.RemoveAll(tempDir) }()
	}
	procSpec, err := m.cfg.PrepareProcess(probeCwd)
	if err != nil {
		return nil, err
	}
	proc, err := StartProcess(ctx, procSpec)
	if err != nil {
		if procSpec.OnStop != nil {
			procSpec.OnStop()
		}
		return nil, err
	}
	defer func() { _ = proc.Stop() }()

	initResp, err := proc.Conn.Call(ctx, "initialize", InitializeParams(m.cfg.ClientCapabilities), nil)
	if err != nil {
		return nil, WithRedactedStderr(err, proc.Stderr, m.secrets())
	}
	caps := ParseCapabilities(initResp.Result)
	var metaParams map[string]any
	if m.cfg.SessionMetaParams != nil {
		metaParams = m.cfg.SessionMetaParams(probeCwd)
	}
	raw, cmds, err := ProbeSessionMetaFromConn(ctx, proc.Conn, caps, probeCwd, metaParams, m.cfg.CommandsGraceWait)
	if err != nil {
		return nil, WithRedactedStderr(err, proc.Stderr, m.secrets())
	}
	now := m.cfg.Now()
	return &previewEntry{
		key:      key,
		cwd:      key,
		sig:      sig,
		probedAt: now,
		lastUsed: now,
		config:   ExtractConfigOptions(raw),
		commands: cmds,
	}, nil
}

func (m *PreviewManager) ensureSharedProcess(ctx context.Context, cwd string) (*Process, Capabilities, error) {
	m.procMu.Lock()
	defer m.procMu.Unlock()
	if m.proc != nil && m.proc.Conn != nil && m.proc.Conn.Alive() {
		return m.proc, m.caps, nil
	}
	if m.proc != nil {
		_ = m.proc.Stop()
		m.proc = nil
		m.caps = Capabilities{}
	}
	if m.cfg.ColdStartLock != nil {
		release, err := m.cfg.ColdStartLock(ctx)
		if err != nil {
			return nil, Capabilities{}, err
		}
		defer release()
	}
	procSpec, err := m.cfg.PrepareProcess(cwd)
	if err != nil {
		return nil, Capabilities{}, err
	}
	proc, err := StartProcess(ctx, procSpec)
	if err != nil {
		if procSpec.OnStop != nil {
			procSpec.OnStop()
		}
		return nil, Capabilities{}, err
	}
	initResp, err := proc.Conn.Call(ctx, "initialize", InitializeParams(m.cfg.ClientCapabilities), nil)
	if err != nil {
		_ = proc.Stop()
		return nil, Capabilities{}, WithRedactedStderr(err, proc.Stderr, m.secrets())
	}
	caps := ParseCapabilities(initResp.Result)
	proc.Conn.SetSupportsCloseSession(caps.CloseSession)
	m.proc = proc
	m.caps = caps
	return m.proc, m.caps, nil
}

func (m *PreviewManager) sharedProcessAlive() bool {
	m.procMu.Lock()
	defer m.procMu.Unlock()
	return m.proc != nil && m.proc.Conn != nil && m.proc.Conn.Alive()
}

func (m *PreviewManager) resetSharedProcess(target *Process) {
	m.procMu.Lock()
	var stopProc *Process
	if m.proc != nil && (target == nil || m.proc == target) {
		stopProc = m.proc
		m.proc = nil
		m.caps = Capabilities{}
	}
	m.procMu.Unlock()
	if stopProc != nil {
		_ = stopProc.Stop()
	}
}

func (m *PreviewManager) teardownEntry(entry *previewEntry) {
	if entry == nil {
		return
	}
	if entry.leaveIdle != nil {
		entry.leaveIdle()
		entry.leaveIdle = nil
	}
	if entry.sessionID == "" {
		return
	}
	m.procMu.Lock()
	proc := m.proc
	caps := m.caps
	m.procMu.Unlock()
	if proc != nil && proc.Conn != nil {
		if caps.CloseSession && proc.Conn.Alive() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = proc.Conn.Call(closeCtx, "session/close", map[string]any{"sessionId": entry.sessionID}, nil)
			cancel()
		}
		proc.Conn.UnregisterSession(entry.sessionID)
	}
}

func (m *PreviewManager) stopSharedProcessIfUnused() {
	if !m.cfg.SupportsMultiplex {
		return
	}
	m.mu.Lock()
	empty := len(m.entries) == 0 && len(m.inflight) == 0
	m.mu.Unlock()
	if empty {
		m.resetSharedProcess(nil)
	}
}

func (m *PreviewManager) popOldestLocked(skipKey string) *previewEntry {
	var oldest *previewEntry
	for k, e := range m.entries {
		if k == skipKey {
			continue
		}
		if oldest == nil || e.lastUsed.Before(oldest.lastUsed) {
			oldest = e
		}
	}
	if oldest != nil {
		delete(m.entries, oldest.key)
	}
	return oldest
}

// EvictWorkdir evicts any cached preview entry for workdir.
func (m *PreviewManager) EvictWorkdir(workdir string) {
	key := cleanPreviewKey(workdir)
	if key == "" {
		return
	}
	m.mu.Lock()
	victim := m.entries[key]
	delete(m.entries, key)
	m.mu.Unlock()
	if victim != nil {
		m.teardownEntry(victim)
		m.stopSharedProcessIfUnused()
	}
}

// Reap evicts idle preview entries older than IdleTTL (or backed by a dead
// shared process) and stops the shared preview process if no entries remain.
func (m *PreviewManager) Reap() int {
	now := m.cfg.Now()
	alive := !m.cfg.SupportsMultiplex || m.sharedProcessAlive()
	var victims []*previewEntry
	m.mu.Lock()
	for k, e := range m.entries {
		if !alive || now.Sub(e.lastUsed) >= m.cfg.IdleTTL {
			victims = append(victims, e)
			delete(m.entries, k)
		}
	}
	m.mu.Unlock()
	for _, v := range victims {
		m.teardownEntry(v)
	}
	m.stopSharedProcessIfUnused()
	return len(victims)
}

func (m *PreviewManager) reapLoop() {
	defer close(m.reapDone)
	ticker := time.NewTicker(m.cfg.ReapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.Reap()
		}
	}
}

// Close stops the reaper, tears down all cached preview sessions, and stops
// any shared preview process.
func (m *PreviewManager) Close() error {
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
	<-m.reapDone

	m.mu.Lock()
	m.closed = true
	victims := make([]*previewEntry, 0, len(m.entries))
	for k, e := range m.entries {
		victims = append(victims, e)
		delete(m.entries, k)
	}
	m.mu.Unlock()

	for _, v := range victims {
		m.teardownEntry(v)
	}
	m.resetSharedProcess(nil)
	return nil
}

// CachedCount returns the number of currently cached folder preview entries.
func (m *PreviewManager) CachedCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries)
}

func (m *PreviewManager) ceiling() string {
	if m.cfg.PermissionCeiling != nil {
		return m.cfg.PermissionCeiling()
	}
	return harness.PermissionModeAcceptEdits
}

func (m *PreviewManager) secrets() []string {
	if m.cfg.Secrets != nil {
		return m.cfg.Secrets()
	}
	return nil
}

var workspaceSkillSubdirs = []string{
	filepath.Join(".claude", "skills"),
	filepath.Join(".claude", "commands"),
	filepath.Join(".gemini", "skills"),
	filepath.Join(".gemini", "antigravity", "skills"),
	filepath.Join(".agents", "skills"),
	filepath.Join(".agent", "skills"),
}

// DefaultGlobalSkillDirs returns standard host-level skill/command directories
// under homeDir for preview freshness invalidation.
func DefaultGlobalSkillDirs(homeDir string) []string {
	homeDir = strings.TrimSpace(homeDir)
	if homeDir == "" {
		if h, err := os.UserHomeDir(); err == nil {
			homeDir = strings.TrimSpace(h)
		}
	}
	if homeDir == "" {
		return nil
	}
	return []string{
		filepath.Join(homeDir, ".claude", "skills"),
		filepath.Join(homeDir, ".claude", "commands"),
		filepath.Join(homeDir, ".gemini", "skills"),
		filepath.Join(homeDir, ".gemini", "antigravity", "skills"),
		filepath.Join(homeDir, ".agents", "skills"),
		filepath.Join(homeDir, ".agent", "skills"),
		filepath.Join(homeDir, ".codex", "skills"),
	}
}

func (m *PreviewManager) skillDirsSignature(cwd string) string {
	var dirs []string
	if cwd != "" {
		for _, rel := range workspaceSkillSubdirs {
			dirs = append(dirs, filepath.Join(cwd, rel))
		}
	}
	if m.cfg.GlobalSkillDirs != nil {
		dirs = append(dirs, m.cfg.GlobalSkillDirs()...)
	} else {
		dirs = append(dirs, DefaultGlobalSkillDirs("")...)
	}
	return statDirsSignature(dirs)
}

// statDirsSignature computes a lightweight SHA-256 signature over each
// directory's mtime and immediate children (bounded so large dirs stay fast).
func statDirsSignature(dirs []string) string {
	const maxChildrenPerDir = 128
	h := sha256.New()
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil {
			h.Write([]byte(dir))
			h.Write([]byte(":missing\n"))
			continue
		}
		h.Write([]byte(dir))
		h.Write([]byte(":"))
		h.Write([]byte(strconv.FormatInt(info.ModTime().UnixNano(), 10)))
		h.Write([]byte("\n"))
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		names := make([]string, 0, min(len(entries), maxChildrenPerDir))
		for _, entry := range entries {
			names = append(names, entry.Name())
			if len(names) >= maxChildrenPerDir {
				break
			}
		}
		sort.Strings(names)
		for _, name := range names {
			childPath := filepath.Join(dir, name)
			ci, err := os.Stat(childPath)
			if err != nil {
				continue
			}
			h.Write([]byte("  "))
			h.Write([]byte(name))
			h.Write([]byte(":"))
			h.Write([]byte(strconv.FormatInt(ci.ModTime().UnixNano(), 10)))
			h.Write([]byte(":"))
			h.Write([]byte(strconv.FormatInt(ci.Size(), 10)))
			h.Write([]byte("\n"))
			// Also stat SKILL.md inside immediate skill subdirectories so editing a
			// skill's description invalidates the cache even when the dir mtime stays unchanged.
			if ci.IsDir() {
				if si, err := os.Stat(filepath.Join(childPath, "SKILL.md")); err == nil {
					h.Write([]byte("    SKILL.md:"))
					h.Write([]byte(strconv.FormatInt(si.ModTime().UnixNano(), 10)))
					h.Write([]byte(":"))
					h.Write([]byte(strconv.FormatInt(si.Size(), 10)))
					h.Write([]byte("\n"))
				}
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cleanPreviewKey(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	return filepath.Clean(cwd)
}

func cloneSessionMeta(meta harness.SessionMeta) harness.SessionMeta {
	return harness.SessionMeta{
		ConfigOptions:     harness.CloneConfigOptions(meta.ConfigOptions),
		AvailableCommands: harness.CloneAvailableCommands(meta.AvailableCommands),
	}
}

func extractConfigOptionsUpdate(raw json.RawMessage) (string, []ConfigOption, bool) {
	sid, kind, update, ok := parseSessionUpdate(raw)
	if !ok || kind != "config_option_update" {
		return "", nil, false
	}
	opts := ExtractConfigOptions(update)
	if len(opts) == 0 {
		return "", nil, false
	}
	return sid, opts, true
}
