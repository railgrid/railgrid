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
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/mcpproxy"
)

const (
	maxIdentifierBytes   = 128
	maxMessageBytes      = 8 << 10
	maxArtifactSpecs     = 8
	maxArtifactTotalSize = 32 << 20

	// serverReadHeaderTimeout bounds a connection that never sends a request
	// head; serverIdleTimeout reaps keep-alive connections a client abandons
	// without closing. Attempt streams are long-lived response bodies, which
	// neither touches.
	serverReadHeaderTimeout = 10 * time.Second
	serverIdleTimeout       = 2 * time.Minute

	// legacyShutdownCancellationBlocker is the blocker that runner/v1 wrote when
	// Close cancelled an adapter. Keep it exact because the v1 -> v2 migration
	// only reopens this ambiguous receipt when the rest of the durable state
	// proves that no operator cancellation was requested.
	legacyShutdownCancellationBlocker = "harness exited after cancellation"
	shutdownBlocker                   = "runner shut down while harness was active; reconcile the existing harness session before resuming"
	hostAuthProbeTimeout              = 10 * time.Second
)

// Runner is the generic local execution service. It owns protocol state and
// workspace/resource boundaries; harness.Adapter owns the child process.
type Runner struct {
	cleanupSlots    chan struct{}
	environmentStop chan struct{}
	cfg             Config
	adapter         harness.Adapter
	store           *stateStore
	state           persistedState
	lock            *processLock

	mu          sync.Mutex
	running     map[string]context.CancelFunc
	subscribers map[string]map[chan runner.Event]struct{}
	// credentials holds each live attempt's harness identity, by attempt ID.
	// It is deliberately NOT part of persistedState: a credential belongs to
	// the caller, not to this machine, so it lives only as long as the process
	// and a resume after a restart must present it again.
	credentials map[string]harness.Credential
	// permissions holds each live attempt's permission gate, by attempt ID.
	// Like credentials it is in-process only: it is the waiting state of a
	// running child, and a restart takes the child with it.
	permissions               map[string]*permissionGate
	elicitations              map[string]*elicitationGate
	steers                    map[string]*steerGate
	mcpProxy                  *mcpproxy.Proxy
	ownsMCPProxy              bool
	mcpProxyKeys              map[string]string
	pendingMCPTokens          map[string]map[string]string
	wg                        sync.WaitGroup
	listener                  net.Listener
	closed                    bool
	closeDone                 chan struct{}
	closeErr                  error
	shutdown                  map[string]struct{}
	deletingWorkspaces        map[string]struct{}
	preparingWorkspaces       map[string]struct{}
	preparingAttempts         map[string]struct{}
	testBeforeFolderRollback  func()
	testAfterExportReplyMedia func(attemptID string)
	folderRepoMuLock          sync.Mutex
	folderRepoMu              map[string]*sync.Mutex
	capabilities              runner.Capabilities
	hostAuthCtx               context.Context
	hostAuthCancel            context.CancelFunc
	hostAuthRefreshing        bool
	// lastPurge paces the retention sweep (retention.go).
	lastPurge time.Time

	// configReloadMu serializes hot-reload reads of cfg.ConfigPath so disk I/O
	// never blocks r.mu. r.cfg itself stays immutable after server.New.
	configReloadMu        sync.Mutex
	lastConfigRaw         []byte
	enrolledFoldersLoaded bool
	enrolledFolders       []EnrolledFolder
}

// executionGate keeps adapter callbacks ordered with terminal result
// reconciliation. An adapter may emit from another goroutine, so the runner
// must wait for callbacks that started before Run returned before accepting
// the adapter's result.
type executionGate struct {
	mu     sync.Mutex
	cond   *sync.Cond
	active int
	closed bool
}

func newExecutionGate() *executionGate {
	gate := &executionGate{}
	gate.cond = sync.NewCond(&gate.mu)
	return gate
}

func (g *executionGate) begin() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.active++
	return true
}

func (g *executionGate) end() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active--
	if g.active == 0 {
		g.cond.Broadcast()
	}
}

func (g *executionGate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	for g.active > 0 {
		g.cond.Wait()
	}
}

// New creates a runner, loads durable state, probes the harness without model
// calls, and acquires the state-directory singleton lock.
func New(cfg Config, adapter harness.Adapter) (*Runner, error) {
	if adapter == nil {
		return nil, errors.New("runner harness adapter is required")
	}
	if err := cfg.applyDefaults(); err != nil {
		return nil, err
	}
	store, err := newStateStore(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	lock, err := acquireProcessLock(filepath.Join(cfg.StateDir, "runner.lock"))
	if err != nil {
		return nil, err
	}
	if err := store.loadJournalUsage(); err != nil {
		_ = lock.Close()
		return nil, err
	}
	state, err := store.load()
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	info, probeErr := adapter.Probe(context.Background())
	capabilities := runner.Capabilities{
		ProtocolVersion: cfg.ProtocolVersion,
		RunnerID:        cfg.RunnerID,
		Version:         cfg.Version,
		OS:              runtime.GOOS,
		Architecture:    runtime.GOARCH,
		Toolchains:      append([]string(nil), cfg.Toolchains...),
		Environment:     append([]string(nil), cfg.Environment...),
		Capacity:        runner.Capacity{Maximum: cfg.MaximumCapacity},
		Ready:           probeErr == nil && info.Ready && len(info.Reasons) == 0,
	}
	verificationCapabilities := append([]string(nil), cfg.Verification...)
	verificationCapabilities = appendUnique(verificationCapabilities, gitResultCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, clarificationCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, permissionPromptCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, RemoteMCPCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, RemoteMCPToolsCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, CompletionArtifactsCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, "cancel-unseen-v1")
	verificationCapabilities = appendUnique(verificationCapabilities, "warm-environments-v1")
	verificationCapabilities = appendUnique(verificationCapabilities, runner.InputFilesCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, runner.EnrolledFoldersCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, runner.WorkspaceGitCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, runner.WorkspaceFilesCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, runner.FolderCatalogCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, runner.ReplyMediaCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, runner.MCPTokenRefreshCapability)
	verificationCapabilities = appendUnique(verificationCapabilities, runner.InBandElicitationCapability)
	if _, ok := adapter.(harness.SessionController); ok {
		verificationCapabilities = appendUnique(verificationCapabilities, runner.ACPSessionsCapability)
	}
	if adapterSupportsSteer(adapter) {
		verificationCapabilities = appendUnique(verificationCapabilities, runner.SteerCapability)
	}
	// The runner fetches for itself now: it either refreshes the enrolled
	// checkout or maintains its own clone of a remote it is given, so the
	// capability no longer depends on an enrollment naming a remote.
	verificationCapabilities = appendUnique(verificationCapabilities, gitFetchCapability)
	capabilities.Verification = verificationCapabilities
	harnessReasons := append([]string(nil), info.Reasons...)
	if probeErr != nil {
		reason := "harness probe failed: " + probeErr.Error()
		capabilities.Reasons = []string{reason}
		harnessReasons = append(harnessReasons, reason)
	}
	capabilities.Harnesses = []runner.HarnessCapability{{
		Name:              info.Name,
		Version:           info.Version,
		Ready:             probeErr == nil && info.Ready && len(info.Reasons) == 0,
		HostAuth:          info.HostAuth,
		Reasons:           harnessReasons,
		Models:            harness.CloneModels(info.Models),
		ConfigOptions:     harness.CloneConfigOptions(info.ConfigOptions),
		AvailableCommands: harness.CloneAvailableCommands(info.AvailableCommands),
	}}
	capabilities.Reasons = append(capabilities.Reasons, info.Reasons...)
	if !info.Ready && probeErr == nil && len(info.Reasons) == 0 {
		capabilities.Reasons = append(capabilities.Reasons, "harness is not ready")
	}
	hostAuthCtx, hostAuthCancel := context.WithCancel(context.Background())
	proxy := cfg.MCPProxy
	ownsProxy := false
	if proxy == nil {
		var proxyErr error
		proxy, proxyErr = mcpproxy.New(nil)
		if proxyErr != nil {
			hostAuthCancel()
			_ = store.closeJournals()
			_ = lock.Close()
			return nil, proxyErr
		}
		ownsProxy = true
	}
	// Leave lastConfigRaw nil so the first syncEnrolledFolders always parses
	// runner.json on disk and never drops an update written between LoadConfig
	// and server.New finishing adapter.Probe().
	var initialConfigRaw []byte
	r := &Runner{
		cleanupSlots:     make(chan struct{}, 2),
		environmentStop:  make(chan struct{}),
		cfg:              cfg,
		adapter:          adapter,
		store:            store,
		state:            state,
		lock:             lock,
		running:          map[string]context.CancelFunc{},
		subscribers:      map[string]map[chan runner.Event]struct{}{},
		credentials:      map[string]harness.Credential{},
		permissions:      map[string]*permissionGate{},
		elicitations:     map[string]*elicitationGate{},
		steers:           map[string]*steerGate{},
		mcpProxy:         proxy,
		ownsMCPProxy:     ownsProxy,
		mcpProxyKeys:     map[string]string{},
		pendingMCPTokens: map[string]map[string]string{},
		closeDone:        make(chan struct{}),
		shutdown:         map[string]struct{}{},
		capabilities:     capabilities,
		hostAuthCtx:      hostAuthCtx,
		hostAuthCancel:   hostAuthCancel,
		lastConfigRaw:    initialConfigRaw,
		enrolledFolders:  append([]EnrolledFolder(nil), cfg.EnrolledFolders...),
	}
	closeProxyOnErr := func() {
		if ownsProxy && proxy != nil {
			_ = proxy.Close()
		}
	}
	if err := store.pruneJournals(state); err != nil {
		hostAuthCancel()
		closeProxyOnErr()
		_ = store.closeJournals()
		_ = lock.Close()
		return nil, err
	}
	if err := r.recoverLocked(); err != nil {
		hostAuthCancel()
		closeProxyOnErr()
		_ = store.closeJournals()
		_ = lock.Close()
		return nil, err
	}
	r.recoverProcessCleanupsAtStartup()
	if removed := r.purgeLocked(time.Now()); removed > 0 {
		log.Printf("retention: dropped %d expired attempt(s) at startup", removed)
	}
	if err := r.persistLocked(); err != nil {
		hostAuthCancel()
		closeProxyOnErr()
		_ = store.closeJournals()
		_ = lock.Close()
		return nil, err
	}
	r.mu.Lock()
	for _, attempt := range r.state.Attempts {
		r.scheduleCleanupLocked(attempt)
	}
	r.mu.Unlock()
	r.startEnvironmentExpiry()
	return r, nil
}

// NewRunner is an explicit alias for callers that prefer the type name.
func NewRunner(cfg Config, adapter harness.Adapter) (*Runner, error) {
	return New(cfg, adapter)
}

// NewServer is retained as a transport-oriented constructor alias.
func NewServer(cfg Config, adapter harness.Adapter) (*Runner, error) {
	return New(cfg, adapter)
}

// Capabilities returns a copy of the current discovery document without
// blocking on host-auth subprocess probes. When host-managed authentication is
// enabled, callers receive the cached state immediately while at most one
// coalesced background refresh runs when needed.
func (r *Runner) hasActiveHostAuthRunLocked() bool {
	for attemptID := range r.running {
		if cred, ok := r.credentials[attemptID]; ok && cred.Kind.IsHostAuth() {
			return true
		}
	}
	return false
}

// syncEnrolledFolders atomically checks cfg.ConfigPath for enrolledFolders
// updates written by the edge agent and propagates them to both runner state
// and adapters implementing harness.AllowedWorkdirsUpdater. r.cfg stays
// immutable after server.New; callers use configWithFolders* to read the
// effective slice.
func (r *Runner) syncEnrolledFolders() {
	if strings.TrimSpace(r.cfg.ConfigPath) == "" {
		return
	}
	r.configReloadMu.Lock()
	defer r.configReloadMu.Unlock()

	raw, err := os.ReadFile(r.cfg.ConfigPath)
	if err != nil {
		log.Printf("runner: reload enrolledFolders from %s: %v", r.cfg.ConfigPath, err)
		return
	}
	if len(r.lastConfigRaw) > 0 && bytes.Equal(raw, r.lastConfigRaw) {
		return
	}
	var disk struct {
		EnrolledFolders []EnrolledFolder `json:"enrolledFolders,omitempty"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil {
		log.Printf("runner: reload enrolledFolders from %s: decode: %v", r.cfg.ConfigPath, err)
		return
	}
	normalized, err := validateEnrolledFolders(disk.EnrolledFolders)
	if err != nil {
		log.Printf("runner: reload enrolledFolders from %s: validate: %v", r.cfg.ConfigPath, err)
		return
	}
	r.lastConfigRaw = raw
	r.mu.Lock()
	r.enrolledFolders = normalized
	r.enrolledFoldersLoaded = true
	r.mu.Unlock()
	if updater, ok := r.adapter.(harness.AllowedWorkdirsUpdater); ok {
		dirs := make([]string, 0, len(normalized))
		for _, f := range normalized {
			if strings.TrimSpace(f.Path) != "" {
				dirs = append(dirs, f.Path)
			}
		}
		updater.SetAllowedWorkdirs(dirs)
	}
}

func (r *Runner) configWithFoldersLocked() Config {
	cfg := r.cfg
	if r.enrolledFoldersLoaded {
		cfg.EnrolledFolders = r.enrolledFolders
	}
	return cfg
}

func (r *Runner) configWithFolders() Config {
	r.syncEnrolledFolders()
	r.mu.Lock()
	cfg := r.configWithFoldersLocked()
	r.mu.Unlock()
	return cfg
}

func (r *Runner) Capabilities() runner.Capabilities {
	r.mu.Lock()
	c := r.capabilitiesLocked()
	shouldRefresh := !r.closed && !r.hostAuthRefreshing &&
		!r.hasActiveHostAuthRunLocked() &&
		len(r.capabilities.Harnesses) == 1 &&
		r.capabilities.Harnesses[0].HostAuth != "" &&
		r.capabilities.Harnesses[0].HostAuth != "disabled"
	if shouldRefresh {
		if _, ok := r.adapter.(harness.HostAuthProber); ok {
			r.hostAuthRefreshing = true
			r.wg.Add(1)
		} else {
			shouldRefresh = false
		}
	}
	r.mu.Unlock()
	if shouldRefresh {
		go r.refreshHostAuth()
	}
	return c
}

func (r *Runner) refreshHostAuth() {
	defer r.wg.Done()
	r.mu.Lock()
	if r.closed || r.hasActiveHostAuthRunLocked() {
		r.hostAuthRefreshing = false
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	prober, ok := r.adapter.(harness.HostAuthProber)
	if !ok {
		r.mu.Lock()
		r.hostAuthRefreshing = false
		r.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(r.hostAuthCtx, hostAuthProbeTimeout)
	state := prober.ProbeHostAuth(ctx)
	var models []harness.Model
	var modelsErr error
	hasModels := false
	if state == "ready" {
		r.mu.Lock()
		busy := r.closed || r.hasActiveHostAuthRunLocked()
		r.mu.Unlock()
		if !busy {
			if cat, ok := r.adapter.(harness.ModelCatalogProber); ok {
				models, modelsErr = cat.ProbeModels(ctx)
				hasModels = true
			}
		}
	}
	cancel()

	r.mu.Lock()
	r.hostAuthRefreshing = false
	if !r.closed && !r.hasActiveHostAuthRunLocked() && state != "" && len(r.capabilities.Harnesses) == 1 &&
		r.capabilities.Harnesses[0].HostAuth != "" && r.capabilities.Harnesses[0].HostAuth != "disabled" {
		r.capabilities.Harnesses[0].HostAuth = state
		switch {
		case state != "ready":
			r.capabilities.Harnesses[0].Models = nil
		case hasModels && modelsErr == nil:
			r.capabilities.Harnesses[0].Models = harness.CloneModels(models)
		}
	}
	r.mu.Unlock()
}

func (r *Runner) capabilitiesLocked() runner.Capabilities {
	c := r.capabilities
	c.Harnesses = make([]runner.HarnessCapability, len(r.capabilities.Harnesses))
	for i, h := range r.capabilities.Harnesses {
		c.Harnesses[i] = h
		c.Harnesses[i].Reasons = append([]string(nil), h.Reasons...)
		c.Harnesses[i].Models = harness.CloneModels(h.Models)
		c.Harnesses[i].ConfigOptions = harness.CloneConfigOptions(h.ConfigOptions)
		c.Harnesses[i].AvailableCommands = harness.CloneAvailableCommands(h.AvailableCommands)
	}
	c.Toolchains = append([]string(nil), c.Toolchains...)
	c.Environment = append([]string(nil), c.Environment...)
	c.Verification = append([]string(nil), c.Verification...)
	c.Reasons = append([]string(nil), c.Reasons...)
	c.Capacity.Used = r.activeCountLocked()
	return c
}

// Handler returns the authenticated loopback runner protocol handler. The
// handler itself does not bind a socket; ListenAndServe enforces loopback.
func (r *Runner) Handler() http.Handler {
	return http.HandlerFunc(r.serveHTTP)
}

// ListenAndServe starts the runner on the configured loopback address and
// stops when ctx is cancelled.
func (r *Runner) ListenAndServe(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !isLoopbackListenAddress(r.cfg.Listen) {
		return fmt.Errorf("runner listen address %q is not loopback-only", r.cfg.Listen)
	}
	listener, err := net.Listen("tcp", r.cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen for runner: %w", err)
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		_ = listener.Close()
		return errors.New("runner is closed")
	}
	r.listener = listener
	r.mu.Unlock()
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	// A leaky caller must not be able to pin the runner's descriptors forever.
	server := &http.Server{
		Handler:           r.Handler(),
		ReadHeaderTimeout: serverReadHeaderTimeout,
		IdleTimeout:       serverIdleTimeout,
	}
	err = server.Serve(listener)
	if errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
}

// Close gracefully drains active adapters, waits for them to exit, closes the
// listener, and releases the singleton state lock. An adapter interrupted by
// this shutdown remains resumable; an explicit Cancel request is still
// terminal.
func (r *Runner) Close() error {
	r.mu.Lock()
	if r.closed {
		done := r.closeDone
		r.mu.Unlock()
		<-done
		r.mu.Lock()
		err := r.closeErr
		r.mu.Unlock()
		return err
	}
	r.closed = true
	if r.hostAuthCancel != nil {
		r.hostAuthCancel()
	}
	close(r.environmentStop)
	for attemptID, cancel := range r.running {
		r.shutdown[attemptID] = struct{}{}
		cancel()
	}
	for _, sg := range r.steers {
		sg.close()
	}
	var closeProxy *mcpproxy.Proxy
	if r.ownsMCPProxy && r.mcpProxy != nil {
		closeProxy = r.mcpProxy
		r.mcpProxy = nil
	}
	listener := r.listener
	r.mu.Unlock()
	if closeProxy != nil {
		_ = closeProxy.Close()
	}
	if listener != nil {
		_ = listener.Close()
	}
	r.wg.Wait()
	var adapterCloseErr error
	if closer, ok := r.adapter.(io.Closer); ok {
		adapterCloseErr = closer.Close()
	}
	r.mu.Lock()
	journalErr := r.store.closeJournals()
	r.mu.Unlock()
	closeErr := errors.Join(adapterCloseErr, journalErr, r.lock.Close())
	r.mu.Lock()
	r.closeErr = closeErr
	close(r.closeDone)
	r.mu.Unlock()
	return closeErr
}

// Start accepts an approved attempt and returns once its receipt and accepted
// event have been durably persisted. Execution continues asynchronously.
func (r *Runner) Start(ctx context.Context, request runner.StartRequest) (runner.Receipt, error) {
	if err := validateProtocolVersion(request.ProtocolVersion); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorUnsupportedVersion, false, err.Error(), nil)
	}
	if request.ReasoningEffort != "" {
		name := request.RequiredHarness
		if name == "" {
			r.mu.Lock()
			if len(r.capabilities.Harnesses) == 1 {
				name = r.capabilities.Harnesses[0].Name
			}
			r.mu.Unlock()
		}
		if err := harness.ValidateReasoningEffort(name, request.ReasoningEffort); err != nil {
			return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
		}
	}
	if err := validateStartRequest(request); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	// The clone source and the harness credential are dispatch data and are
	// deliberately removed here, before anything durable is derived from the
	// request: both hold a credential, and a retry that mints a fresh one must
	// remain the same request rather than an idempotency conflict.
	dispatched := request.Repository
	request.Repository = nil
	credential, err := harnessCredentialOf(request.HarnessCredential)
	if err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	request.HarnessCredential = nil
	fingerprint := fingerprintOf(request)
	opKey := operationKey("start", request.TaskID, request.AttemptID, request.AttemptEpoch, request.RequestID)
	var (
		pendingFolderRollback func()
		pendingPreparingWSKey string
	)
	defer func() {
		if pendingFolderRollback != nil {
			if r.testBeforeFolderRollback != nil {
				r.testBeforeFolderRollback()
			}
			pendingFolderRollback()
		}
		if pendingPreparingWSKey != "" {
			r.mu.Lock()
			delete(r.preparingWorkspaces, pendingPreparingWSKey)
			r.mu.Unlock()
		}
	}()
	if request.FolderWorkspace != nil {
		r.syncEnrolledFolders()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "runner is closed", nil)
	}
	if prior, ok := r.state.Operations[opKey]; ok {
		if prior.Fingerprint != fingerprint {
			priorReceipt, _ := r.receiptForAttemptLocked(prior.AttemptID)
			return runner.Receipt{}, protocolError(runner.ErrorIdempotencyConflict, false, "request ID was already used with different content", &priorReceipt)
		}
		if attempt := r.state.Attempts[prior.AttemptID]; attempt != nil && attempt.Receipt.Phase == runner.PhaseAccepted && !attempt.CancelPending {
			// A retry carries a freshly minted credential for the same
			// request. Take it: the old one may already have expired, and
			// the request is identical by fingerprint precisely because the
			// credential was stripped before fingerprinting.
			r.credentials[prior.AttemptID] = credential
			if err := r.startExecutionLocked(prior.AttemptID, attempt.Start.Instructions, attempt.Start.Model); err != nil {
				return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "persist starting attempt: "+err.Error(), &attempt.Receipt)
			}
		}
		return r.receiptForAttemptLocked(prior.AttemptID)
	}
	if err := r.checkEpochLocked(request.TaskID, request.AttemptID, request.AttemptEpoch); err != nil {
		return runner.Receipt{}, err
	}
	if existing, ok := r.state.Attempts[request.AttemptID]; ok {
		if existing.Fingerprint != fingerprint || existing.Receipt.TaskID != request.TaskID || existing.Receipt.AttemptEpoch != request.AttemptEpoch {
			return runner.Receipt{}, protocolError(runner.ErrorIdempotencyConflict, false, "attempt ID is already bound to different content", &existing.Receipt)
		}
		return existing.Receipt, nil
	}
	if err := r.checkStartRequirementsLocked(request); err != nil {
		return runner.Receipt{}, err
	}
	if _, preparingAttempt := r.preparingAttempts[request.AttemptID]; preparingAttempt {
		return runner.Receipt{}, protocolError(runner.ErrorBusy, true, fmt.Sprintf("attempt %q is already being prepared", request.AttemptID), nil)
	}
	if err := r.reserveResourcesLocked(request.AttemptID, request.Resources); err != nil {
		return runner.Receipt{}, err
	}
	var previousEnvironment *warmEnvironment
	if env := r.state.Environments[request.EnvironmentID]; env != nil {
		prev := *env
		previousEnvironment = &prev
	}
	var (
		workdir         string
		folderWorkspace *runner.FolderWorkspaceReceipt
		folderRollback  func()
	)
	if request.FolderWorkspace != nil {
		wsKey := folderWorkspaceKey(request.FolderWorkspace, request.TaskID)
		_, deleting := r.deletingWorkspaces[wsKey]
		_, preparing := r.preparingWorkspaces[wsKey]
		if wsKey != "" && (deleting || preparing) {
			err = protocolError(runner.ErrorBusy, true, fmt.Sprintf("workspace %q is currently being prepared or deleted", wsKey), nil)
		} else {
			if r.preparingWorkspaces == nil {
				r.preparingWorkspaces = map[string]struct{}{}
			}
			if r.preparingAttempts == nil {
				r.preparingAttempts = map[string]struct{}{}
			}
			if wsKey != "" {
				r.preparingWorkspaces[wsKey] = struct{}{}
				pendingPreparingWSKey = wsKey
			}
			r.preparingAttempts[request.AttemptID] = struct{}{}
			cfgSnap := r.configWithFoldersLocked()
			r.mu.Unlock()
			folderWorkspace, folderRollback, err = prepareFolderWorkspaceWithRollback(ctx, cfgSnap, request, r.lockFolderRepo)
			r.mu.Lock()
			delete(r.preparingAttempts, request.AttemptID)
			if err == nil && folderWorkspace != nil {
				workdir = folderWorkspace.Workdir
			}
			releaseIfUnowned := func() {
				if existing := r.state.Attempts[request.AttemptID]; existing == nil || existing.Receipt.Phase.IsTerminal() {
					r.releaseResourcesLocked(request.AttemptID, request.Resources)
				}
			}
			// Re-verify runner state/idempotency/epoch/capacity after re-acquiring r.mu.
			if err == nil {
				if r.closed {
					err = protocolError(runner.ErrorUnavailable, true, "runner is closed", nil)
				} else if prior, ok := r.state.Operations[opKey]; ok {
					pendingFolderRollback = folderRollback
					releaseIfUnowned()
					if prior.Fingerprint != fingerprint {
						priorReceipt, _ := r.receiptForAttemptLocked(prior.AttemptID)
						return runner.Receipt{}, protocolError(runner.ErrorIdempotencyConflict, false, "request ID was already used with different content", &priorReceipt)
					}
					return r.receiptForAttemptLocked(prior.AttemptID)
				} else if epochErr := r.checkEpochLocked(request.TaskID, request.AttemptID, request.AttemptEpoch); epochErr != nil {
					err = epochErr
				} else if existing, ok := r.state.Attempts[request.AttemptID]; ok {
					pendingFolderRollback = folderRollback
					releaseIfUnowned()
					if existing.Fingerprint != fingerprint || existing.Receipt.TaskID != request.TaskID || existing.Receipt.AttemptEpoch != request.AttemptEpoch {
						return runner.Receipt{}, protocolError(runner.ErrorIdempotencyConflict, false, "attempt ID is already bound to different content", &existing.Receipt)
					}
					return existing.Receipt, nil
				} else if reqErr := r.checkStartRequirementsLocked(request); reqErr != nil {
					err = reqErr
				}
			}
		}
	} else {
		workdir, err = r.prepareEnvironmentLocked(ctx, request, dispatched)
	}
	if err != nil {
		pendingFolderRollback = folderRollback
		if existing := r.state.Attempts[request.AttemptID]; existing == nil || existing.Receipt.Phase.IsTerminal() {
			r.releaseResourcesLocked(request.AttemptID, request.Resources)
		}
		var protocolErr *runner.Error
		if errors.As(err, &protocolErr) {
			return runner.Receipt{}, protocolErr
		}
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, err.Error(), nil)
	}
	if _, err := r.consumeStagedInputs(workdir, request.AttemptID, request.FolderWorkspace != nil, request.InputFiles); err != nil {
		pendingFolderRollback = folderRollback
		if existing := r.state.Attempts[request.AttemptID]; existing == nil || existing.Receipt.Phase.IsTerminal() {
			r.releaseResourcesLocked(request.AttemptID, request.Resources)
		}
		var inputErr *runner.Error
		if errors.As(err, &inputErr) {
			return runner.Receipt{}, inputErr
		}
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "consume staged inputs: "+err.Error(), nil)
	}
	now := eventNow()
	receipt := runner.Receipt{
		ProtocolVersion: runner.ProtocolVersion,
		TaskID:          request.TaskID,
		AttemptID:       request.AttemptID,
		AttemptEpoch:    request.AttemptEpoch,
		Phase:           runner.PhaseAccepted,
		Workdir:         workdir,
		FolderWorkspace: folderWorkspace,
		Resources:       resourceNames(request.Resources),
		AcceptedAt:      now,
		UpdatedAt:       now,
	}
	// Acceptance is where the state grows, so it is where the cap is applied:
	// the oldest finished attempts make room before the new one is written.
	r.purgeLocked(now)
	r.state.Attempts[request.AttemptID] = &attemptRecord{
		CleanupEligible: true,
		Receipt:         receipt,
		Start:           cloneStartRequest(request),
		Fingerprint:     fingerprint,
		Resources:       resourceNames(request.Resources),
		ArtifactSpecs:   append([]runner.ArtifactSpec(nil), request.Artifacts...),
	}
	r.credentials[request.AttemptID] = credential
	r.state.Operations[opKey] = operationRecord{Fingerprint: fingerprint, AttemptID: request.AttemptID}
	if _, err := r.appendEventLocked(request.AttemptID, runner.EventAccepted, "attempt accepted", nil); err != nil {
		delete(r.state.Operations, opKey)
		delete(r.state.Attempts, request.AttemptID)
		// Acceptance did not become durable. Restore the idle owner rather than
		// leaving a lease attached to an attempt that does not exist.
		if env := r.state.Environments[request.EnvironmentID]; env != nil && env.AttemptID == request.AttemptID {
			if previousEnvironment == nil {
				delete(r.state.Environments, request.EnvironmentID)
			} else {
				// Acceptance failed after a possible HEAD/index change. Do not bless
				// a new fingerprint: preserve the files and retire the lease safely.
				previousEnvironment.Evicting = true
				r.state.Environments[request.EnvironmentID] = previousEnvironment
				if prior := r.state.Attempts[previousEnvironment.AttemptID]; prior != nil {
					prior.CleanupDelegated = false
				}
			}
		}
		pendingFolderRollback = folderRollback
		err = errors.Join(err, r.store.removeEvents(request.AttemptID))
		delete(r.credentials, request.AttemptID)
		r.releaseResourcesLocked(request.AttemptID, request.Resources)
		if err := removeMaterializedInputs(r.cfg.StateDir, workdir, request.AttemptID, request.FolderWorkspace != nil); err != nil {
			log.Printf("input staging: remove unaccepted attempt %s: %v", request.AttemptID, err)
		}
		return runner.Receipt{}, err
	}
	if err := r.persistLocked(); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "persist accepted attempt: "+err.Error(), nil)
	}
	if pendingPreparingWSKey != "" {
		delete(r.preparingWorkspaces, pendingPreparingWSKey)
		pendingPreparingWSKey = ""
	}
	if len(request.InputFiles) > 0 {
		if err := os.RemoveAll(stagedInputDir(r.cfg.StateDir, request.AttemptID)); err != nil {
			log.Printf("input staging: remove accepted staging files for %s: %v", request.AttemptID, err)
		}
	}
	if err := r.startExecutionLocked(request.AttemptID, request.Instructions, request.Model); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "persist starting attempt: "+err.Error(), &r.state.Attempts[request.AttemptID].Receipt)
	}
	return receiptForResponse(r.state.Attempts[request.AttemptID].Receipt), nil
}

// Inspect returns the durable current receipt.
func (r *Runner) Inspect(_ context.Context, attemptID string) (runner.Receipt, error) {
	if err := validateIdentifier("attemptID", attemptID); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	attempt, ok := r.state.Attempts[attemptID]
	if !ok {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, false, "attempt not found", nil)
	}
	receipt := receiptForResponse(attempt.Receipt)
	receipt.Cleanup = r.cleanupObservationLocked(attempt)
	return receipt, nil
}

// Cancel requests adapter cancellation. Active attempts remain cancelling until
// adapter exit. Unseen attempts receive a durable cancellation fence before
// acknowledgement, so a delayed Start cannot launch them.
func (r *Runner) Cancel(_ context.Context, request runner.CancelRequest) (runner.Receipt, error) {
	if err := validateMutationIdentity(request.TaskID, request.AttemptID, request.AttemptEpoch, request.RequestID); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	if request.ProtocolVersion != runner.ProtocolVersion {
		return runner.Receipt{}, protocolError(runner.ErrorUnsupportedVersion, false, "protocolVersion must be runner/v1", nil)
	}
	fingerprint := fingerprintOf(request)
	opKey := operationKey("cancel", request.TaskID, request.AttemptID, request.AttemptEpoch, request.RequestID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "runner is closed", nil)
	}
	if prior, ok := r.state.Operations[opKey]; ok {
		if prior.Fingerprint != fingerprint {
			priorReceipt, _ := r.receiptForAttemptLocked(prior.AttemptID)
			return runner.Receipt{}, protocolError(runner.ErrorIdempotencyConflict, false, "request ID was already used with different content", &priorReceipt)
		}
		return r.receiptForAttemptLocked(prior.AttemptID)
	}
	if _, exists := r.state.Attempts[request.AttemptID]; !exists {
		return r.cancelUnseenLocked(request, opKey, fingerprint)
	}
	attempt, err := r.attemptForMutationLocked(request.TaskID, request.AttemptID, request.AttemptEpoch)
	if err != nil {
		return runner.Receipt{}, err
	}
	r.state.Operations[opKey] = operationRecord{Fingerprint: fingerprint, AttemptID: request.AttemptID}
	if attempt.Receipt.Phase.IsTerminal() {
		if err := r.persistLocked(); err != nil {
			return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, err.Error(), &attempt.Receipt)
		}
		return receiptForResponse(attempt.Receipt), nil
	}
	attempt.CancelPending = true
	attempt.Receipt.Phase = runner.PhaseCancelling
	attempt.Receipt.Blocker = "cancellation requested; waiting for harness exit"
	attempt.Receipt.UpdatedAt = eventNow()
	if _, err := r.appendEventLocked(request.AttemptID, runner.EventProgress, "cancellation requested", nil); err != nil {
		return runner.Receipt{}, err
	}
	if err := r.persistLocked(); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, err.Error(), &attempt.Receipt)
	}
	if cancel := r.running[request.AttemptID]; cancel != nil {
		cancel()
	} else {
		// A recovered attempt has no child to wait for. It is safe to acknowledge
		// cancellation immediately while retaining the worktree and session.
		r.finishLocked(attempt, runner.PhaseCancelled, "cancelled after restart; no active harness process", nil)
	}
	return receiptForResponse(attempt.Receipt), nil
}

// Resume continues a needs-input attempt with its existing session and
// worktree. It never accepts a different instruction envelope or session ID.
func (r *Runner) Resume(ctx context.Context, request runner.ResumeRequest) (runner.Receipt, error) {
	if err := validateMutationIdentity(request.TaskID, request.AttemptID, request.AttemptEpoch, request.RequestID); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	if request.ProtocolVersion != runner.ProtocolVersion {
		return runner.Receipt{}, protocolError(runner.ErrorUnsupportedVersion, false, "protocolVersion must be runner/v1", nil)
	}
	// Dispatch data, stripped before fingerprinting for the same reason as on
	// Start. A resume may be the first request after a runner restart, so it
	// carries the credential rather than expecting one to have survived here.
	credential, err := harnessCredentialOf(request.HarnessCredential)
	if err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	request.HarnessCredential = nil
	fingerprint := fingerprintOf(request)
	opKey := operationKey("resume", request.TaskID, request.AttemptID, request.AttemptEpoch, request.RequestID)
	r.syncEnrolledFolders()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "runner is closed", nil)
	}
	if prior, ok := r.state.Operations[opKey]; ok {
		if prior.Fingerprint != fingerprint {
			priorReceipt, _ := r.receiptForAttemptLocked(prior.AttemptID)
			return runner.Receipt{}, protocolError(runner.ErrorIdempotencyConflict, false, "request ID was already used with different content", &priorReceipt)
		}
		return r.receiptForAttemptLocked(prior.AttemptID)
	}
	attempt, err := r.attemptForMutationLocked(request.TaskID, request.AttemptID, request.AttemptEpoch)
	if err != nil {
		return runner.Receipt{}, err
	}
	if attempt.ProcessCleanupUnconfirmed {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "previous process scope cleanup is still unconfirmed; wait for recovery before resuming", &attempt.Receipt)
	}
	if attempt.Receipt.Phase != runner.PhaseNeedsInput {
		if attempt.Receipt.Phase.IsTerminal() {
			return runner.Receipt{}, protocolError(runner.ErrorCheckpointUnavailable, false, "attempt is not resumable", &attempt.Receipt)
		}
		return runner.Receipt{}, protocolError(runner.ErrorBusy, true, "attempt is still executing", &attempt.Receipt)
	}
	if request.SessionID == "" || request.SessionID != attempt.Receipt.SessionID {
		return runner.Receipt{}, protocolError(runner.ErrorCheckpointUnavailable, false, "resume session does not match the attempt", &attempt.Receipt)
	}
	if request.ClarificationID != "" {
		if !validClarificationID(request.ClarificationID) {
			return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, "clarificationID is invalid", &attempt.Receipt)
		}
	}
	// A permission verdict is answered here and RETURNS here: it is handed to a
	// tool call that is still open on a child that never stopped, so the same
	// turn continues. Nothing below this block applies to it — there is no new
	// launch, no instructions to amend and no workspace to re-verify, because
	// the attempt never stopped running in the first place.
	if receipt, handled, err := r.resumePermissionLocked(attempt, request, opKey, fingerprint); handled {
		return receipt, err
	}
	if receipt, handled, err := r.resumeElicitationLocked(attempt, request, credential, opKey, fingerprint); handled {
		return receipt, err
	}
	if _, running := r.running[request.AttemptID]; running {
		return runner.Receipt{}, protocolError(runner.ErrorBusy, true, "attempt is still finalizing previous execution", &attempt.Receipt)
	}
	if outstanding := attempt.Receipt.Clarification; outstanding != nil {
		if request.ClarificationID == "" || request.ClarificationID != outstanding.ID {
			return runner.Receipt{}, protocolError(runner.ErrorCheckpointUnavailable, false, "resume clarification does not match the outstanding question", &attempt.Receipt)
		}
	} else if request.ClarificationID != "" {
		return runner.Receipt{}, protocolError(runner.ErrorCheckpointUnavailable, false, "attempt has no outstanding clarification", &attempt.Receipt)
	}
	if len(request.ApprovedInput) > 0 && !equivalentJSON(request.ApprovedInput, attempt.Start.ApprovedInput) {
		return runner.Receipt{}, protocolError(runner.ErrorForbidden, false, "resume cannot amend approved input", &attempt.Receipt)
	}
	if request.Instructions != "" && request.Instructions != attempt.Start.Instructions {
		return runner.Receipt{}, protocolError(runner.ErrorForbidden, false, "resume cannot amend approved instructions", &attempt.Receipt)
	}
	if strings.TrimSpace(request.Resolution) == "" {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, "resume requires an explicit resolution", &attempt.Receipt)
	}
	if attempt.Receipt.SessionID == "" {
		return runner.Receipt{}, protocolError(runner.ErrorCheckpointUnavailable, false, "attempt has no recoverable session", &attempt.Receipt)
	}
	// Re-verify workspace outside r.mu so blocking git/fs calls do not stall other RPCs.
	cfgSnap := r.configWithFoldersLocked()
	startSnap := cloneStartRequest(attempt.Start)
	workdirSnap := attempt.Receipt.Workdir
	var fwReceiptSnap *runner.FolderWorkspaceReceipt
	var fwWSKey string
	if attempt.Receipt.FolderWorkspace != nil {
		cp := *attempt.Receipt.FolderWorkspace
		cp.AdditionalFolders = append([]runner.ResolvedFolderRef(nil), attempt.Receipt.FolderWorkspace.AdditionalFolders...)
		fwReceiptSnap = &cp
		fwWSKey = cp.WorkspaceKey
		if r.preparingWorkspaces == nil {
			r.preparingWorkspaces = map[string]struct{}{}
		}
		if fwWSKey != "" {
			if _, deleting := r.deletingWorkspaces[fwWSKey]; deleting {
				return runner.Receipt{}, protocolError(runner.ErrorBusy, true, fmt.Sprintf("workspace %q is currently being deleted", fwWSKey), &attempt.Receipt)
			}
			if _, preparing := r.preparingWorkspaces[fwWSKey]; preparing {
				return runner.Receipt{}, protocolError(runner.ErrorBusy, true, fmt.Sprintf("workspace %q is currently being prepared", fwWSKey), &attempt.Receipt)
			}
			r.preparingWorkspaces[fwWSKey] = struct{}{}
		}
	}
	r.mu.Unlock()
	verifyErr := verifyWorkspace(ctx, cfgSnap, startSnap, workdirSnap, fwReceiptSnap)
	r.mu.Lock()
	if fwWSKey != "" {
		delete(r.preparingWorkspaces, fwWSKey)
	}
	if r.closed {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "runner is closed", nil)
	}
	if prior, ok := r.state.Operations[opKey]; ok {
		if prior.Fingerprint != fingerprint {
			priorReceipt, _ := r.receiptForAttemptLocked(prior.AttemptID)
			return runner.Receipt{}, protocolError(runner.ErrorIdempotencyConflict, false, "request ID was already used with different content", &priorReceipt)
		}
		return r.receiptForAttemptLocked(prior.AttemptID)
	}
	attempt, err = r.attemptForMutationLocked(request.TaskID, request.AttemptID, request.AttemptEpoch)
	if err != nil {
		return runner.Receipt{}, err
	}
	if attempt.Receipt.Phase != runner.PhaseNeedsInput {
		if attempt.Receipt.Phase.IsTerminal() {
			return runner.Receipt{}, protocolError(runner.ErrorCheckpointUnavailable, false, "attempt is not resumable", &attempt.Receipt)
		}
		return runner.Receipt{}, protocolError(runner.ErrorBusy, true, "attempt is still executing", &attempt.Receipt)
	}
	if _, running := r.running[request.AttemptID]; running {
		return runner.Receipt{}, protocolError(runner.ErrorBusy, true, "attempt is still finalizing previous execution", &attempt.Receipt)
	}
	if attempt.Receipt.SessionID == "" || request.SessionID != attempt.Receipt.SessionID {
		return runner.Receipt{}, protocolError(runner.ErrorCheckpointUnavailable, false, "resume session does not match the attempt", &attempt.Receipt)
	}
	if verifyErr != nil {
		return runner.Receipt{}, protocolError(runner.ErrorCheckpointUnavailable, false, verifyErr.Error(), &attempt.Receipt)
	}
	if err := r.checkStartRequirementsLocked(attempt.Start); err != nil {
		return runner.Receipt{}, err
	}
	if err := r.reserveResourcesLocked(request.AttemptID, resourceRequests(attempt.Resources)); err != nil {
		return runner.Receipt{}, err
	}
	r.state.Operations[opKey] = operationRecord{Fingerprint: fingerprint, AttemptID: request.AttemptID}
	r.credentials[request.AttemptID] = credential
	attempt.CancelPending = false
	attempt.Receipt.Phase = runner.PhaseAccepted
	attempt.Receipt.Blocker = ""
	attempt.Receipt.Clarification = nil
	attempt.Receipt.LastError = nil
	attempt.Receipt.UpdatedAt = eventNow()
	if _, err := r.appendEventLocked(request.AttemptID, runner.EventAccepted, "resume accepted", nil); err != nil {
		return runner.Receipt{}, err
	}
	if err := r.persistLocked(); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, err.Error(), &attempt.Receipt)
	}
	instructions := attempt.Start.Instructions + "\n\nResolution:\n" + request.Resolution
	if err := r.startExecutionLocked(request.AttemptID, instructions, attempt.Start.Model); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "persist starting resume: "+err.Error(), &attempt.Receipt)
	}
	return receiptForResponse(attempt.Receipt), nil
}

// SessionMeta previews pre-turn ACP configOptions and availableCommands for an
// enrolled folderID (or global defaults when folderID is empty). Raw filesystem
// paths are never accepted; folderID must match an enrolled folder identifier.
func (r *Runner) SessionMeta(ctx context.Context, folderID string) (runner.SessionMetaResponse, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID != "" {
		r.syncEnrolledFolders()
	}
	r.mu.Lock()
	closed := r.closed
	cfg := r.configWithFoldersLocked()
	var harnessName string
	var cachedOpts []harness.ConfigOption
	var cachedCmds []harness.AvailableCommand
	if len(r.capabilities.Harnesses) > 0 {
		h := r.capabilities.Harnesses[0]
		harnessName = h.Name
		cachedOpts = harness.CloneConfigOptions(h.ConfigOptions)
		cachedCmds = harness.CloneAvailableCommands(h.AvailableCommands)
	}
	r.mu.Unlock()
	if closed {
		return runner.SessionMetaResponse{}, protocolError(runner.ErrorUnavailable, false, "runner is shutting down", nil)
	}
	var cwd string
	if folderID != "" {
		if !identifierPattern.MatchString(folderID) {
			return runner.SessionMetaResponse{}, protocolError(runner.ErrorInvalidRequest, false, "folderId must be a valid identifier", nil)
		}
		enrolled, ok := cfg.findEnrolledFolder(folderID)
		if !ok {
			return runner.SessionMetaResponse{}, protocolError(runner.ErrorNotFound, false, fmt.Sprintf("enrolled folder %q not found", folderID), nil)
		}
		cwd = enrolled.Path
	}

	resp := runner.SessionMetaResponse{
		Harness:           harnessName,
		FolderID:          folderID,
		ConfigOptions:     cachedOpts,
		AvailableCommands: cachedCmds,
	}
	if folderID != "" {
		if cached, ok := r.cachedSessionMetaForFolder(folderID); ok {
			resp.ConfigOptions = cached.ConfigOptions
			resp.AvailableCommands = cached.AvailableCommands
			return resp, nil
		}
	}
	prober, ok := r.adapter.(harness.SessionMetaProber)
	if !ok {
		return resp, nil
	}
	meta, err := prober.ProbeSessionMeta(ctx, cwd)
	if err != nil {
		if ctx.Err() != nil {
			return runner.SessionMetaResponse{}, protocolError(runner.ErrorUnavailable, true, ctx.Err().Error(), nil)
		}
		if len(cachedOpts) > 0 || len(cachedCmds) > 0 {
			return resp, nil
		}
		return runner.SessionMetaResponse{}, protocolError(runner.ErrorUnavailable, true, err.Error(), nil)
	}
	if len(meta.ConfigOptions) > 0 {
		resp.ConfigOptions = harness.CloneConfigOptions(meta.ConfigOptions)
	}
	if meta.AvailableCommands != nil {
		resp.AvailableCommands = harness.CloneAvailableCommands(meta.AvailableCommands)
	}
	return resp, nil
}

func validateSessionConfigLocked(rec *sessionRecord, configID, value, maxPermissionMode string) (harness.ConfigOption, string, error) {
	category := ""
	if strings.EqualFold(configID, "mode") {
		category = "mode"
	}
	var matchedOpt harness.ConfigOption
	var hasOpt bool
	var recMode string
	if rec != nil {
		recMode = rec.PermissionMode
		matchedOpt, hasOpt = harness.FindConfigOption(rec.Info.ConfigOptions, configID, category)
	}
	if harness.IsModelOrEffortConfigOption(configID, matchedOpt.Category) {
		return matchedOpt, category, protocolError(runner.ErrorInvalidRequest, false, "model and effort options cannot be changed via session config", nil)
	}
	ceiling := harness.StricterPermissionMode(recMode, maxPermissionMode)
	if ceiling == "" {
		// Fail closed whenever neither session nor caller specifies a ceiling
		// so unverified values cannot widen permissions or poison wake-up.
		ceiling = harness.PermissionModeDefault
	}
	entryName, entryDesc := "", ""
	if hasOpt {
		for _, e := range matchedOpt.Options {
			if e.Value == value {
				entryName, entryDesc = e.Name, e.Description
				break
			}
		}
	}
	if harness.ValueExceedsPermissionCeiling(value, entryName, entryDesc, ceiling) {
		return matchedOpt, category, protocolError(runner.ErrorForbidden, false, "requested permission mode exceeds session permission ceiling", nil)
	}
	if hasOpt && rec != nil {
		if valErr := harness.ValidateConfigOptionValue(rec.Info.ConfigOptions, configID, value, ceiling); valErr != nil {
			if errors.Is(valErr, harness.ErrPermissionCeilingExceeded) {
				return matchedOpt, category, protocolError(runner.ErrorForbidden, false, "requested permission mode exceeds session permission ceiling", nil)
			}
			return matchedOpt, category, protocolError(runner.ErrorInvalidRequest, false, valErr.Error(), nil)
		}
	}
	return matchedOpt, category, nil
}

// SetSessionConfig applies a live configuration update to an idle pooled ACP
// session managed by the adapter.
func (r *Runner) SetSessionConfig(ctx context.Context, sessionID string, req runner.SessionConfigRequest) (runner.SessionConfigResponse, error) {
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return runner.SessionConfigResponse{}, protocolError(runner.ErrorUnavailable, false, "runner is shutting down", nil)
	}
	sessionID = strings.TrimSpace(sessionID)
	if !validSessionID(sessionID) || strings.ContainsAny(sessionID, "/\\ \t\r\n") || strings.Contains(sessionID, "..") {
		return runner.SessionConfigResponse{}, protocolError(runner.ErrorInvalidRequest, false, "sessionID is invalid", nil)
	}
	configID := strings.TrimSpace(req.ConfigID)
	value := strings.TrimSpace(req.Value)
	if configID == "" || value == "" {
		return runner.SessionConfigResponse{}, protocolError(runner.ErrorInvalidRequest, false, "configId and value are required", nil)
	}
	if req.MaxPermissionMode != "" && !harness.ValidPermissionMode(req.MaxPermissionMode) {
		return runner.SessionConfigResponse{}, protocolError(runner.ErrorInvalidRequest, false, "unsupported maxPermissionMode", nil)
	}
	ctrl, ok := r.adapter.(harness.SessionController)
	if !ok {
		return runner.SessionConfigResponse{}, protocolError(runner.ErrorUnsupportedCapability, false, "adapter does not support live session configuration", nil)
	}
	r.mu.Lock()
	rec := r.state.Sessions[sessionID]
	if _, _, valErr := validateSessionConfigLocked(rec, configID, value, req.MaxPermissionMode); valErr != nil {
		r.mu.Unlock()
		return runner.SessionConfigResponse{}, valErr
	}
	r.mu.Unlock()
	updatedOpts, err := ctrl.SetSessionConfig(ctx, sessionID, configID, value)
	if err != nil {
		if errors.Is(err, harness.ErrSessionNotFound) {
			r.mu.Lock()
			rec := r.state.Sessions[sessionID]
			if rec == nil {
				r.mu.Unlock()
				return runner.SessionConfigResponse{}, protocolError(runner.ErrorNotFound, false, err.Error(), nil)
			}
			matchedOpt, category, valErr := validateSessionConfigLocked(rec, configID, value, req.MaxPermissionMode)
			if valErr != nil {
				r.mu.Unlock()
				return runner.SessionConfigResponse{}, valErr
			}
			nextDesired := maps.Clone(rec.DesiredConfigOptions)
			if nextDesired == nil {
				nextDesired = map[string]string{}
			}
			matchedMode := strings.EqualFold(configID, "mode") || matchedOpt.Category == "mode"
			if matchedMode {
				delete(nextDesired, "mode")
				for _, opt := range rec.Info.ConfigOptions {
					if opt.Category == "mode" {
						delete(nextDesired, opt.ID)
					}
				}
			}
			nextDesired[configID] = value
			if err := validateDesiredConfigOptions(nextDesired); err != nil {
				r.mu.Unlock()
				return runner.SessionConfigResponse{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
			}
			prevInfo := cloneSessionInfo(rec.Info)
			prevDesired := maps.Clone(rec.DesiredConfigOptions)
			for i := range rec.Info.ConfigOptions {
				if rec.Info.ConfigOptions[i].ID == configID || (category == "mode" && rec.Info.ConfigOptions[i].Category == "mode") {
					rec.Info.ConfigOptions[i].CurrentValue = value
					if rec.Info.ConfigOptions[i].Category == "mode" {
						matchedMode = true
					}
					break
				}
			}
			if matchedMode {
				rec.Info.CurrentMode = value
			}
			rec.DesiredConfigOptions = nextDesired
			rec.Info.Warm = false
			rec.Info.UpdatedAt = eventNow()
			if err := r.persistLocked(); err != nil {
				rec.Info = prevInfo
				rec.DesiredConfigOptions = prevDesired
				r.mu.Unlock()
				return runner.SessionConfigResponse{}, protocolError(runner.ErrorUnavailable, true, "persist session config: "+err.Error(), nil)
			}
			optsCopy := harness.CloneConfigOptions(rec.Info.ConfigOptions)
			cmdsCopy := harness.CloneAvailableCommands(rec.Info.AvailableCommands)
			modeCopy := rec.Info.CurrentMode
			r.mu.Unlock()
			return runner.SessionConfigResponse{
				SessionID:         sessionID,
				ConfigID:          configID,
				Value:             value,
				ConfigOptions:     optsCopy,
				AvailableCommands: cmdsCopy,
				CurrentMode:       modeCopy,
				Warm:              false,
			}, nil
		}
		if errors.Is(err, harness.ErrSessionBusy) {
			return runner.SessionConfigResponse{}, protocolError(runner.ErrorBusy, true, err.Error(), nil)
		}
		if errors.Is(err, harness.ErrPermissionCeilingExceeded) {
			return runner.SessionConfigResponse{}, protocolError(runner.ErrorForbidden, false, "requested permission mode exceeds edge ceiling", nil)
		}
		if strings.Contains(err.Error(), "pool is closed") {
			return runner.SessionConfigResponse{}, protocolError(runner.ErrorUnavailable, false, "runner session pool is closed", nil)
		}
		return runner.SessionConfigResponse{}, protocolError(runner.ErrorInvalidRequest, false, "session config update rejected", nil)
	}
	r.mu.Lock()
	var cmdsCopy []harness.AvailableCommand
	var modeCopy string
	if rec := r.state.Sessions[sessionID]; rec != nil {
		prevInfo := cloneSessionInfo(rec.Info)
		prevDesired := maps.Clone(rec.DesiredConfigOptions)
		rec.Info.ConfigOptions = harness.CloneConfigOptions(updatedOpts)
		matchedMode := strings.EqualFold(configID, "mode")
		for _, opt := range updatedOpts {
			if opt.ID == configID && opt.Category == "mode" {
				matchedMode = true
				break
			}
		}
		if matchedMode {
			rec.Info.CurrentMode = value
			delete(rec.DesiredConfigOptions, "mode")
			for _, opt := range updatedOpts {
				if opt.Category == "mode" {
					delete(rec.DesiredConfigOptions, opt.ID)
				}
			}
		}
		delete(rec.DesiredConfigOptions, configID)
		if len(rec.DesiredConfigOptions) == 0 {
			rec.DesiredConfigOptions = nil
		}
		rec.Info.Warm = true
		rec.Info.UpdatedAt = eventNow()
		if err := r.persistLocked(); err != nil {
			rec.Info = prevInfo
			rec.DesiredConfigOptions = prevDesired
			r.mu.Unlock()
			return runner.SessionConfigResponse{}, protocolError(runner.ErrorUnavailable, true, "persist session config: "+err.Error(), nil)
		}
		cmdsCopy = harness.CloneAvailableCommands(rec.Info.AvailableCommands)
		modeCopy = rec.Info.CurrentMode
	}
	r.mu.Unlock()
	return runner.SessionConfigResponse{
		SessionID:         sessionID,
		ConfigID:          configID,
		Value:             value,
		ConfigOptions:     harness.CloneConfigOptions(updatedOpts),
		AvailableCommands: cmdsCopy,
		CurrentMode:       modeCopy,
		Warm:              true,
	}, nil
}

// CloseSession stops and evicts an idle pooled ACP session managed by the adapter.
func (r *Runner) CloseSession(_ context.Context, sessionID string) error {
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return protocolError(runner.ErrorUnavailable, false, "runner is shutting down", nil)
	}
	sessionID = strings.TrimSpace(sessionID)
	if !validSessionID(sessionID) {
		return protocolError(runner.ErrorInvalidRequest, false, "sessionID is invalid", nil)
	}
	ctrl, ok := r.adapter.(harness.SessionController)
	if !ok {
		return protocolError(runner.ErrorUnsupportedCapability, false, "adapter does not support live session eviction", nil)
	}
	closeErr := ctrl.CloseSession(sessionID)
	if closeErr != nil && !errors.Is(closeErr, harness.ErrSessionNotFound) {
		if errors.Is(closeErr, harness.ErrSessionBusy) {
			return protocolError(runner.ErrorBusy, true, closeErr.Error(), nil)
		}
		return protocolError(runner.ErrorUnavailable, false, "session eviction failed", nil)
	}
	r.mu.Lock()
	rec, hadRecord := r.state.Sessions[sessionID]
	proxyKey := sessionID
	if rec != nil && rec.ProxyKey != "" {
		proxyKey = rec.ProxyKey
	}
	delete(r.state.Sessions, sessionID)
	proxy := r.mcpProxy
	if hadRecord {
		if err := r.persistLocked(); err != nil {
			r.state.Sessions[sessionID] = rec
			r.mu.Unlock()
			return protocolError(runner.ErrorUnavailable, true, "persist session deletion: "+err.Error(), nil)
		}
	}
	r.mu.Unlock()
	if proxy != nil {
		proxy.RemoveSession(proxyKey)
		if proxyKey != sessionID {
			proxy.RemoveSession(sessionID)
		}
	}
	if !hadRecord && errors.Is(closeErr, harness.ErrSessionNotFound) {
		return protocolError(runner.ErrorNotFound, false, harness.ErrSessionNotFound.Error(), nil)
	}
	return nil
}

// resumePermissionLocked handles a resume that carries a verdict on an
// outstanding permission request, and reports whether it did.
//
// handled is false only when the resume names no permission AND the attempt is
// not parked on one — the ordinary clarification-or-plain resume, which the
// caller goes on to process. Every other combination is decided here, including
// the mismatches, because answering the wrong request is exactly what the id is
// there to prevent.
func (r *Runner) resumePermissionLocked(attempt *attemptRecord, request runner.ResumeRequest, opKey, fingerprint string) (runner.Receipt, bool, error) {
	outstanding := attempt.Receipt.Permission
	if request.PermissionID == "" && outstanding == nil {
		if request.PermissionDecision != "" || request.PermissionOptionID != "" {
			return runner.Receipt{}, true, protocolError(runner.ErrorInvalidRequest, false, "permissionDecision requires permissionID", &attempt.Receipt)
		}
		return runner.Receipt{}, false, nil
	}
	if outstanding == nil {
		return runner.Receipt{}, true, protocolError(runner.ErrorCheckpointUnavailable, false, "attempt has no outstanding permission request", &attempt.Receipt)
	}
	if request.PermissionID == "" {
		return runner.Receipt{}, true, protocolError(runner.ErrorCheckpointUnavailable, false, "resume must answer the outstanding permission request", &attempt.Receipt)
	}
	if !validClarificationID(request.PermissionID) {
		return runner.Receipt{}, true, protocolError(runner.ErrorInvalidRequest, false, "permissionID is invalid", &attempt.Receipt)
	}
	// The fence. A verdict for another request is not a verdict for this one,
	// however plausible it looks: the human who gave it was shown a different
	// call.
	if request.PermissionID != outstanding.ID {
		return runner.Receipt{}, true, protocolError(runner.ErrorCheckpointUnavailable, false, "resume permission does not match the outstanding request", &attempt.Receipt)
	}
	if request.ClarificationID != "" {
		return runner.Receipt{}, true, protocolError(runner.ErrorCheckpointUnavailable, false, "attempt has no outstanding clarification", &attempt.Receipt)
	}
	var verdict harness.PermissionVerdict
	optionID := strings.TrimSpace(request.PermissionOptionID)
	if optionID != "" {
		var matched *runner.PermissionOption
		for i := range outstanding.Options {
			if outstanding.Options[i].OptionID == optionID {
				matched = &outstanding.Options[i]
				break
			}
		}
		if matched == nil {
			return runner.Receipt{}, true, protocolError(runner.ErrorInvalidRequest, false, "permissionOptionID is not an advertised option for this request", &attempt.Receipt)
		}
		optAllow, optKnown := harness.ClassifyPermissionOptionKind(matched.Kind)
		if !optKnown {
			return runner.Receipt{}, true, protocolError(runner.ErrorInvalidRequest, false, "permissionOptionID has an unsupported option kind", &attempt.Receipt)
		}
		switch request.PermissionDecision {
		case runner.PermissionAllow:
			if !optAllow {
				return runner.Receipt{}, true, protocolError(runner.ErrorInvalidRequest, false, "permissionDecision allow conflicts with reject optionID", &attempt.Receipt)
			}
			verdict.Allow = true
		case runner.PermissionDeny:
			if optAllow {
				return runner.Receipt{}, true, protocolError(runner.ErrorInvalidRequest, false, "permissionDecision deny conflicts with allow optionID", &attempt.Receipt)
			}
			verdict.Allow = false
		case "":
			verdict.Allow = optAllow
		default:
			return runner.Receipt{}, true, protocolError(runner.ErrorInvalidRequest, false, "permissionDecision must be allow or deny", &attempt.Receipt)
		}
		verdict.OptionID = matched.OptionID
	} else {
		switch request.PermissionDecision {
		case runner.PermissionAllow:
			verdict.Allow = true
		case runner.PermissionDeny:
			verdict.Allow = false
		default:
			return runner.Receipt{}, true, protocolError(runner.ErrorInvalidRequest, false, "permissionDecision must be allow or deny", &attempt.Receipt)
		}
	}
	// Resolution is the human's own words and the only thing they say that
	// reaches the model. It is optional: a bare verdict is a complete answer.
	verdict.Message = boundedMessage(strings.TrimSpace(request.Resolution))
	if !verdict.Allow && verdict.Message == "" {
		verdict.Message = "A human denied this tool call. Do not retry it; explain what you would have done, or take another route."
	}
	if err := r.answerPermissionLocked(attempt, request.PermissionID, verdict); err != nil {
		return runner.Receipt{}, true, protocolError(runner.ErrorCheckpointUnavailable, false, err.Error(), &attempt.Receipt)
	}
	// Recorded only once the verdict is delivered, so a replay of the same
	// request ID returns this receipt instead of being refused as a mismatch.
	r.state.Operations[opKey] = operationRecord{Fingerprint: fingerprint, AttemptID: request.AttemptID}
	if err := r.persistLocked(); err != nil {
		return runner.Receipt{}, true, protocolError(runner.ErrorUnavailable, true, err.Error(), &attempt.Receipt)
	}
	return receiptForResponse(attempt.Receipt), true, nil
}

func (r *Runner) checkStartRequirementsLocked(request runner.StartRequest) error {
	if !r.capabilities.Ready {
		return protocolError(runner.ErrorUnavailable, true, "runner is not ready: "+strings.Join(r.capabilities.Reasons, "; "), nil)
	}
	if request.Limits.MaxTurns > 1 {
		return protocolError(runner.ErrorUnsupportedCapability, false, "runner supports at most one harness turn per execution", nil)
	}
	for _, required := range request.RequiredCapabilities {
		if !contains(r.capabilities.Verification, required) && !contains(r.cfg.Environment, required) && !contains(r.cfg.Toolchains, required) {
			return protocolError(runner.ErrorUnsupportedCapability, false, "required capability is unavailable: "+required, nil)
		}
	}
	for _, required := range request.RequiredToolchains {
		if !contains(r.cfg.Toolchains, required) {
			return protocolError(runner.ErrorUnsupportedCapability, false, "required toolchain is unavailable: "+required, nil)
		}
	}
	for _, required := range request.RequiredEnvironment {
		if !contains(r.cfg.Environment, required) {
			return protocolError(runner.ErrorUnsupportedCapability, false, "required environment is unavailable: "+required, nil)
		}
	}
	if request.RequiredHarness != "" {
		found := false
		for _, h := range r.capabilities.Harnesses {
			if h.Name == request.RequiredHarness && (request.RequiredHarnessVersion == "" || h.Version == request.RequiredHarnessVersion) && h.Ready {
				found = true
				break
			}
		}
		if !found {
			offered := make([]string, 0, len(r.capabilities.Harnesses))
			for _, h := range r.capabilities.Harnesses {
				state := "ready"
				if !h.Ready {
					state = "not ready"
				}
				offered = append(offered, h.Name+" "+h.Version+" ("+state+")")
			}
			want := request.RequiredHarness
			if request.RequiredHarnessVersion != "" {
				want += " " + request.RequiredHarnessVersion
			}
			return protocolError(runner.ErrorUnsupportedCapability, false, "required harness "+want+" is unavailable; this runner offers "+strings.Join(offered, ", "), nil)
		}
	}
	for _, resource := range request.Resources {
		if _, ok := r.cfg.Resources[resource.Name]; !ok {
			return protocolError(runner.ErrorUnsupportedCapability, false, "resource is not configured: "+resource.Name, nil)
		}
	}
	if r.cfg.MaximumCapacity > 0 && r.activeCountLocked() >= r.cfg.MaximumCapacity {
		return protocolError(runner.ErrorBusy, true, "runner execution capacity is full", nil)
	}
	return nil
}

func (r *Runner) checkEpochLocked(taskID, attemptID string, epoch uint64) error {
	var highest uint64
	for id, attempt := range r.state.Attempts {
		if attempt.Receipt.TaskID != taskID || id == attemptID {
			continue
		}
		if attempt.Receipt.AttemptEpoch > highest {
			highest = attempt.Receipt.AttemptEpoch
		}
	}
	if highest != 0 && epoch <= highest {
		for _, attempt := range r.state.Attempts {
			if attempt.Receipt.TaskID == taskID && attempt.Receipt.AttemptEpoch == highest {
				return protocolError(runner.ErrorStaleAttempt, false, "attempt epoch is obsolete", &attempt.Receipt)
			}
		}
	}
	return nil
}

func (r *Runner) attemptForMutationLocked(taskID, attemptID string, epoch uint64) (*attemptRecord, error) {
	attempt, ok := r.state.Attempts[attemptID]
	if !ok {
		return nil, protocolError(runner.ErrorUnavailable, false, "attempt not found", nil)
	}
	if attempt.Receipt.TaskID != taskID || attempt.Receipt.AttemptEpoch != epoch {
		return nil, protocolError(runner.ErrorStaleAttempt, false, "attempt identity or epoch is obsolete", &attempt.Receipt)
	}
	return attempt, nil
}

func (r *Runner) reserveResourcesLocked(attemptID string, requested []runner.ResourceRequest) error {
	for _, request := range requested {
		resource, ok := r.cfg.Resources[request.Name]
		if !ok {
			return protocolError(runner.ErrorUnsupportedCapability, false, "resource is not configured: "+request.Name, nil)
		}
		used := 0
		for key, reservation := range r.state.Reservations {
			if reservation.AttemptID == attemptID {
				continue
			}
			separator := strings.LastIndexByte(key, '/')
			if separator > 0 && key[:separator] == request.Name {
				used++
			}
		}
		if used >= resource.Capacity {
			return protocolError(runner.ErrorBusy, true, "resource is already reserved: "+request.Name, nil)
		}
	}
	for _, request := range requested {
		r.state.Reservations[request.Name+"/"+attemptID] = reservationRecord{AttemptID: attemptID}
	}
	return nil
}

func (r *Runner) releaseResourcesLocked(attemptID string, requested []runner.ResourceRequest) {
	for _, request := range requested {
		delete(r.state.Reservations, request.Name+"/"+attemptID)
	}
}

func (r *Runner) startExecutionLocked(attemptID, instructions, model string) error {
	if _, running := r.running[attemptID]; running {
		return nil
	}
	attempt, ok := r.state.Attempts[attemptID]
	if !ok {
		return errors.New("attempt not found")
	}
	if attempt.ProcessCleanupUnconfirmed {
		return errors.New("previous process scope cleanup is still unconfirmed; wait for recovery before resuming")
	}
	// The credential is in memory only. Absent means this process never
	// received one for this attempt — a restart, almost always — and there is
	// nothing to run as. Say so instead of launching a harness that would
	// authenticate as nobody.
	credential, ok := r.credentials[attemptID]
	if !ok || credential.Empty() {
		return errors.New("attempt has no harness credential in this process; resume it with one")
	}
	inputFiles, err := launchInputFiles(r.cfg.StateDir, attempt.Receipt.Workdir, attemptID, attempt.Start.FolderWorkspace != nil, attempt.Start.InputFiles)
	if err != nil {
		return err
	}
	previousPhase := attempt.Receipt.Phase
	previousBlocker := attempt.Receipt.Blocker
	previousUpdatedAt := attempt.Receipt.UpdatedAt
	// The duration limit is enforced by a workClock rather than by
	// context.WithTimeout, because an attempt parked on a permission prompt is
	// waiting on a human, not working. A wall-clock deadline would kill a turn
	// for taking an hour that it spent doing nothing but waiting to be allowed
	// to continue. With no limit the clock is nil and cancellation is the only
	// way the context ends, exactly as before.
	execCtx, cancel := context.WithCancel(context.Background())
	clock := newWorkClock(time.Duration(attempt.Start.Limits.MaxDurationSeconds)*time.Second, cancel)
	r.running[attemptID] = cancel
	r.permissions[attemptID] = &permissionGate{clock: clock}
	r.elicitations[attemptID] = &elicitationGate{clock: clock}
	attempt.Receipt.Phase = runner.PhaseStarting
	attempt.Receipt.Blocker = ""
	attempt.Receipt.UpdatedAt = eventNow()
	launchCredential := credential
	if err := r.persistLocked(); err != nil {
		cancel()
		clock.stop()
		delete(r.running, attemptID)
		delete(r.permissions, attemptID)
		delete(r.elicitations, attemptID)
		attempt.Receipt.Phase = previousPhase
		attempt.Receipt.Blocker = previousBlocker
		attempt.Receipt.UpdatedAt = previousUpdatedAt
		return err
	}
	// Which session this turn continues, in precedence order: the session this
	// ATTEMPT is already in (a resume), then the session the START asked to
	// continue (the previous turn of the same conversation). The harness may
	// answer with a different session id when it forks one, and the caller
	// learns the real one from the receipt.
	sessionID := attempt.Receipt.SessionID
	var desiredConfigOptions map[string]string
	if len(attempt.Start.DesiredConfigOptions) > 0 {
		desiredConfigOptions = make(map[string]string, len(attempt.Start.DesiredConfigOptions))
		for k, v := range attempt.Start.DesiredConfigOptions {
			desiredConfigOptions[k] = v
		}
	}
	if sessionID == "" {
		sessionID = attempt.Start.SessionID
		if sessionID != "" {
			if rec := r.state.Sessions[sessionID]; rec != nil {
				if len(rec.DesiredConfigOptions) > 0 {
					if desiredConfigOptions == nil {
						desiredConfigOptions = make(map[string]string, len(rec.DesiredConfigOptions))
					}
					for k, v := range rec.DesiredConfigOptions {
						if _, exists := desiredConfigOptions[k]; !exists {
							desiredConfigOptions[k] = v
						}
					}
				}
				if !rec.HasTurn && (!rec.Info.Warm || rec.SystemPromptHash != hashPrompt(attempt.Start.SystemPrompt) || rec.MCPServerNames != mcpServerNamesKey(launchCredential.MCPServers)) {
					evictID := sessionID
					delete(r.state.Sessions, evictID)
					sessionID = ""
					if ctrl, ok := r.adapter.(harness.SessionController); ok {
						r.wg.Add(1)
						go func(id string) {
							defer r.wg.Done()
							_ = ctrl.CloseSession(id)
						}(evictID)
					}
				}
			}
		}
	} else if rec := r.state.Sessions[sessionID]; rec != nil && len(rec.DesiredConfigOptions) > 0 {
		if desiredConfigOptions == nil {
			desiredConfigOptions = make(map[string]string, len(rec.DesiredConfigOptions))
		}
		for k, v := range rec.DesiredConfigOptions {
			if _, exists := desiredConfigOptions[k]; !exists {
				desiredConfigOptions[k] = v
			}
		}
	}
	if attempt.Start.ExportGitResult {
		instructions += screenshotInstructions(attempt.Receipt.Workdir)
	}
	if env := r.state.Environments[attempt.Start.EnvironmentID]; env != nil && env.AttemptID == attemptID {
		instructions += "\n\nWarm development environment lease: this checkout is exclusively assigned to this attempt. Leave a healthy stack running at completion; the runner owns idle cleanup. During active work (never while awaiting a user answer), you may repair or recreate this checkout's failed disposable development resources using the repository's documented ownership-checked cleanup and startup commands. This is recovery, not end-of-run cleanup. Preserve checkout files, logs, and screenshots; never delete ownership records, infer cleanup targets from the active Kubernetes context, or touch shared/unrelated resources. Follow only the repository-documented command sequence, stopping at the first failing command. Try at most one scoped teardown/recreate cycle per runner attempt; record it in your progress log and do not repeat it after a context reset. Report any reset of development data, recreate task-required records, rerun readiness, and capture fresh browser evidence. If ownership cannot be verified or recovery still fails, report the concrete blocker and incomplete verification. Keep screenshots in artifacts/screenshots.\n"
	}
	var inputDir string
	if attempt.Start.FolderWorkspace != nil && len(inputFiles) > 0 {
		inputDir = folderMaterializedInputDir(r.cfg.StateDir, attemptID)
	}
	launch := harness.Launch{
		TaskID:               attempt.Receipt.TaskID,
		AttemptID:            attemptID,
		Workdir:              attempt.Receipt.Workdir,
		AdditionalDirs:       additionalDirsOf(attempt.Receipt.FolderWorkspace),
		SessionID:            sessionID,
		SystemPrompt:         attempt.Start.SystemPrompt,
		Instructions:         instructions,
		Model:                model,
		ReasoningEffort:      attempt.Start.ReasoningEffort,
		Credential:           launchCredential,
		InputFiles:           inputFiles,
		InputDir:             inputDir,
		PermissionMode:       attempt.Start.PermissionMode,
		DesiredConfigOptions: desiredConfigOptions,
		Ephemeral:            attempt.Start.WorkspaceID == "" && attempt.Start.FolderWorkspace == nil,
		RegisterProcessScope: func(reference string) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			current := r.state.Attempts[attemptID]
			if current == nil || current.Receipt.Phase.IsTerminal() {
				return errors.New("attempt ended before process scope registration")
			}
			previous := current.ProcessCleanupReference
			current.ProcessCleanupReference = reference
			if err := r.persistLocked(); err != nil {
				current.ProcessCleanupReference = previous
				return fmt.Errorf("persist process scope reference: %w", err)
			}
			return nil
		},
	}
	if attempt.Start.AskPermission {
		// The adapter reaches a human through the runner, which is the only
		// thing here that knows what a human is. Left nil — the default, and
		// what every coordinator that has not opted in gets — an adapter keeps
		// its harness from prompting at all.
		launch.Permissions = &attemptPermissions{runner: r, attemptID: attemptID}
		launch.Elicitations = &attemptElicitations{runner: r, attemptID: attemptID, timeout: r.cfg.elicitationParkTimeout()}
	}
	launch.OnMCPProxyKey = func(proxyKey string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, active := r.running[attemptID]; !active {
			return
		}
		r.mcpProxyKeys[attemptID] = proxyKey
		if att := r.state.Attempts[attemptID]; att != nil && att.Receipt.SessionID != "" {
			if rec := r.state.Sessions[att.Receipt.SessionID]; rec != nil {
				rec.ProxyKey = proxyKey
			}
		}
		if pending := r.pendingMCPTokens[attemptID]; len(pending) > 0 && r.mcpProxy != nil {
			if err := r.mcpProxy.UpdateTokens(proxyKey, pending); err == nil {
				delete(r.pendingMCPTokens, attemptID)
			}
		}
	}
	if adapterSupportsSteer(r.adapter) && attempt.Start.RepositoryID == "" && !attempt.Start.ExportGitResult {
		sg := newSteerGate()
		r.steers[attemptID] = sg
		launch.Steer = sg.ch
	}
	r.wg.Add(1)
	go r.execute(execCtx, launch, attemptID)
	return nil
}

func (r *Runner) execute(ctx context.Context, launch harness.Launch, attemptID string) {
	defer r.wg.Done()
	gate := newExecutionGate()
	result, runErr := func() (harness.Result, error) {
		if err := r.prepareLeasedEnvironment(ctx, attemptID); err != nil {
			return harness.Result{}, err
		}
		return r.adapter.Run(ctx, launch, func(event harness.Event) error {
			if !gate.begin() {
				return errors.New("harness event arrived after adapter execution ended")
			}
			defer gate.end()
			return r.handleHarnessEvent(attemptID, event)
		})
	}()
	gate.close()
	r.mu.Lock()
	// The permission gate and its working clock belong to this execution. Take
	// them down first: whatever the result turns out to be, the child is gone
	// and nothing can be waiting on a verdict any more. Reading the clock here
	// is also the only place that can still tell a duration overrun apart from
	// any other cancellation, because the clock is what cancelled the context.
	durationExceeded := false
	if permissions := r.permissions[attemptID]; permissions != nil {
		durationExceeded = permissions.clock.expired()
		permissions.clock.stop()
		permissions.close()
		delete(r.permissions, attemptID)
	}
	if elic := r.elicitations[attemptID]; elic != nil {
		elic.close()
		delete(r.elicitations, attemptID)
	}
	if sg := r.steers[attemptID]; sg != nil {
		sg.close()
		delete(r.steers, attemptID)
	}
	delete(r.mcpProxyKeys, attemptID)
	delete(r.pendingMCPTokens, attemptID)
	attempt, ok := r.state.Attempts[attemptID]
	if !ok {
		delete(r.shutdown, attemptID)
		delete(r.running, attemptID)
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	r.mu.Lock()
	_, shutdown := r.shutdown[attemptID]
	if errors.Is(runErr, harness.ErrProcessCleanupUnconfirmed) {
		attempt.ProcessCleanupUnconfirmed = true
		var cleanupErr *harness.ProcessCleanupError
		if errors.As(runErr, &cleanupErr) && cleanupErr.Reference != "" {
			attempt.ProcessCleanupReference = cleanupErr.Reference
		}
	} else {
		attempt.ProcessCleanupUnconfirmed = false
		attempt.ProcessCleanupReference = ""
	}
	if attempt.Receipt.LastError != nil {
		blocker := attempt.Receipt.Blocker
		if blocker == "" {
			blocker = attempt.Receipt.LastError.Message
		}
		if attempt.Receipt.SessionID != "" {
			if rec := r.state.Sessions[attempt.Receipt.SessionID]; rec != nil {
				rec.Info.Warm = false
				rec.Info.UpdatedAt = eventNow()
			}
		}
		delete(r.running, attemptID)
		delete(r.shutdown, attemptID)
		r.finishLocked(attempt, runner.PhaseFailed, blocker, nil)
		r.mu.Unlock()
		return
	}
	if attempt.Receipt.SessionID == "" && result.SessionID != "" {
		attempt.Receipt.SessionID = result.SessionID
	}
	if attempt.Receipt.SessionID != "" && attempt.Start.RepositoryID == "" {
		r.updateSessionFromTurnLocked(attempt, attempt.Receipt.SessionID, nil, nil, "")
		if rec := r.state.Sessions[attempt.Receipt.SessionID]; rec != nil {
			phase := runner.Phase(result.Phase)
			warm := runErr == nil && !shutdown && !launch.Ephemeral && !attempt.LimitExceeded && !durationExceeded && !attempt.CancelPending &&
				(phase == runner.PhaseCompleted || phase == runner.PhaseNeedsInput)
			rec.Info.Warm = warm
			rec.Info.UpdatedAt = eventNow()
		}
	}
	if result.SessionID != "" && result.SessionID != attempt.Receipt.SessionID {
		delete(r.running, attemptID)
		delete(r.shutdown, attemptID)
		r.finishLocked(attempt, runner.PhaseFailed, "harness returned a foreign session ID", errors.New("foreign session ID"))
		r.mu.Unlock()
		return
	}
	if result.Clarification != nil {
		if runner.Phase(result.Phase) != runner.PhaseNeedsInput || !validHarnessClarification(result.Clarification) {
			// A clarification is meaningful only as the result of a genuine
			// needs-input interaction. Invalid or misplaced adapter data must not
			// turn an auth, approval, error, or terminal blocker into a product
			// question.
			result.Clarification = nil
		}
	}
	if attempt.LimitExceeded || durationExceeded {
		blocker := attempt.Receipt.Blocker
		if blocker == "" && durationExceeded {
			blocker = "harness exceeded the approved execution duration"
		}
		delete(r.running, attemptID)
		delete(r.shutdown, attemptID)
		r.finishLocked(attempt, runner.PhaseFailed, blocker, nil)
		r.mu.Unlock()
		return
	}
	if attempt.CancelPending {
		delete(r.running, attemptID)
		delete(r.shutdown, attemptID)
		r.finishLocked(attempt, runner.PhaseCancelled, legacyShutdownCancellationBlocker, nil)
		r.mu.Unlock()
		return
	}
	// Close cancels the adapter context so the child process can be drained.
	// That cancellation is a resumable interruption, unlike an explicit
	// Cancel request. Only map a context cancellation to needs_input here; if
	// an adapter completed or failed before shutdown won the reconciliation
	// race, its terminal result below remains authoritative.
	resultPhase := runner.Phase(result.Phase)
	shutdownInterrupted := (resultPhase == runner.PhaseCancelled || resultPhase == runner.PhaseNeedsInput || resultPhase == "") && (runErr == nil || errors.Is(runErr, context.Canceled))
	if shutdown && errors.Is(ctx.Err(), context.Canceled) && shutdownInterrupted {
		delete(r.running, attemptID)
		delete(r.shutdown, attemptID)
		r.finishLocked(attempt, runner.PhaseNeedsInput, shutdownBlocker, nil)
		r.mu.Unlock()
		return
	}
	if runErr != nil {
		delete(r.running, attemptID)
		delete(r.shutdown, attemptID)
		r.finishLocked(attempt, runner.PhaseFailed, runErr.Error(), runErr)
		r.mu.Unlock()
		return
	}
	switch runner.Phase(result.Phase) {
	case runner.PhaseCompleted:
		if !attempt.Start.ExportGitResult {
			var exportedMedia []replyMediaArtifact
			if runner.MayContainMarkdownMedia(result.Final) || len(result.OutputImages) > 0 {
				cfgSnap := r.cfg
				afterExport := r.testAfterExportReplyMedia
				roots := replyMediaRoots{
					Workdir:         attempt.Receipt.Workdir,
					MediaRoots:      append([]string(nil), result.MediaRoots...),
					MediaFreshRoots: append([]harness.MediaFreshRoot(nil), result.MediaFreshRoots...),
					TurnStartedAt:   attempt.Receipt.AcceptedAt,
				}
				if fw := attempt.Receipt.FolderWorkspace; fw != nil {
					for _, f := range fw.AdditionalFolders {
						if f.Path != "" {
							roots.AdditionalDirs = append(roots.AdditionalDirs, f.Path)
						}
					}
				}
				replyText := result.Final
				nativeImages := append([]harness.OutputImage(nil), result.OutputImages...)
				r.mu.Unlock()
				exportedMedia = exportReplyMedia(cfgSnap, attemptID, replyText, roots, nativeImages)
				if afterExport != nil {
					afterExport(attemptID)
				}
				r.mu.Lock()
				attempt, ok = r.state.Attempts[attemptID]
				if !ok {
					cleanupReplyMediaArtifacts(exportedMedia)
					delete(r.running, attemptID)
					delete(r.shutdown, attemptID)
					r.mu.Unlock()
					return
				}
				_, shutdown = r.shutdown[attemptID]
				if attempt.CancelPending {
					cleanupReplyMediaArtifacts(exportedMedia)
					delete(r.running, attemptID)
					delete(r.shutdown, attemptID)
					r.finishLocked(attempt, runner.PhaseCancelled, legacyShutdownCancellationBlocker, nil)
					r.mu.Unlock()
					return
				}
				if shutdown && errors.Is(ctx.Err(), context.Canceled) {
					cleanupReplyMediaArtifacts(exportedMedia)
					delete(r.running, attemptID)
					delete(r.shutdown, attemptID)
					r.finishLocked(attempt, runner.PhaseNeedsInput, shutdownBlocker, nil)
					r.mu.Unlock()
					return
				}
			}
			delete(r.running, attemptID)
			delete(r.shutdown, attemptID)
			for _, item := range exportedMedia {
				if !pathWithin(r.cfg.StateDir, item.path) {
					_ = os.Remove(item.path)
					continue
				}
				if _, exists := r.state.Artifacts[item.artifact.ID]; exists {
					_ = os.Remove(item.path)
					continue
				}
				r.state.Artifacts[item.artifact.ID] = artifactRecord{Artifact: item.artifact, Path: item.path}
				attempt.Receipt.Artifacts = append(attempt.Receipt.Artifacts, item.artifact)
			}
			if err := r.collectDeclaredArtifactsLocked(attempt); err != nil {
				r.finishLocked(attempt, runner.PhaseFailed, declaredArtifactPersistBlocker, err)
				r.mu.Unlock()
				return
			}
			r.finishLocked(attempt, runner.PhaseCompleted, "", nil)
			r.mu.Unlock()
			return
		}
		request := cloneStartRequest(attempt.Start)
		workdir := attempt.Receipt.Workdir
		r.mu.Unlock()
		gitResult, exportErr := exportGitResult(ctx, r.cfg, request, workdir)
		r.mu.Lock()
		attempt, ok = r.state.Attempts[attemptID]
		if !ok {
			cleanupGitResultArtifacts(gitResult)
			delete(r.running, attemptID)
			delete(r.shutdown, attemptID)
			r.mu.Unlock()
			return
		}
		_, shutdown = r.shutdown[attemptID]
		if attempt.CancelPending {
			cleanupGitResultArtifacts(gitResult)
			delete(r.running, attemptID)
			delete(r.shutdown, attemptID)
			r.finishLocked(attempt, runner.PhaseCancelled, legacyShutdownCancellationBlocker, nil)
			r.mu.Unlock()
			return
		}
		if shutdown && errors.Is(ctx.Err(), context.Canceled) {
			cleanupGitResultArtifacts(gitResult)
			delete(r.running, attemptID)
			delete(r.shutdown, attemptID)
			r.finishLocked(attempt, runner.PhaseNeedsInput, shutdownBlocker, nil)
			r.mu.Unlock()
			return
		}
		if exportErr != nil {
			cleanupGitResultArtifacts(gitResult)
			delete(r.running, attemptID)
			delete(r.shutdown, attemptID)
			message := "git result export failed: " + exportErr.Error()
			r.finishLocked(attempt, runner.PhaseFailed, message, errors.New(message))
			r.mu.Unlock()
			return
		}
		delete(r.running, attemptID)
		delete(r.shutdown, attemptID)
		if err := r.collectDeclaredArtifactsLocked(attempt); err != nil {
			cleanupGitResultArtifacts(gitResult)
			r.finishLocked(attempt, runner.PhaseFailed, declaredArtifactPersistBlocker, err)
			r.mu.Unlock()
			return
		}
		if err := r.finishGitResultLocked(attempt, gitResult); err != nil {
			cleanupGitResultArtifacts(gitResult)
			// The durable state transaction failed before a completed receipt
			// could be committed. Keep the attempt terminally failed so callers
			// never observe completion without its immutable result artifacts.
			message := "persist git result export: " + err.Error()
			r.finishLocked(attempt, runner.PhaseFailed, message, errors.New(message))
		}
		r.mu.Unlock()
	case runner.PhaseCancelled:
		delete(r.running, attemptID)
		delete(r.shutdown, attemptID)
		r.finishLocked(attempt, runner.PhaseCancelled, "harness cancelled", nil)
		r.mu.Unlock()
	case runner.PhaseNeedsInput:
		delete(r.running, attemptID)
		delete(r.shutdown, attemptID)
		if result.Clarification != nil {
			attempt.Receipt.Clarification = cloneClarification(result.Clarification)
		}
		r.finishLocked(attempt, runner.PhaseNeedsInput, result.Blocker, nil)
		r.mu.Unlock()
	case runner.PhaseFailed:
		delete(r.running, attemptID)
		delete(r.shutdown, attemptID)
		r.finishLocked(attempt, runner.PhaseFailed, result.Blocker, nil)
		r.mu.Unlock()
	default:
		delete(r.running, attemptID)
		delete(r.shutdown, attemptID)
		r.finishLocked(attempt, runner.PhaseFailed, "harness returned no terminal phase", nil)
		r.mu.Unlock()
	}
}

func (r *Runner) handleHarnessEvent(attemptID string, event harness.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	attempt, ok := r.state.Attempts[attemptID]
	if !ok {
		return errors.New("attempt no longer exists")
	}
	if attempt.Receipt.LastError != nil {
		return firstHarnessFailure(attempt)
	}
	if attempt.Receipt.Phase.IsTerminal() {
		return fmt.Errorf("harness event arrived after attempt entered terminal phase %s", attempt.Receipt.Phase)
	}
	fail := func(err error) error {
		return r.failHarnessEventLocked(attemptID, attempt, err)
	}
	if event.SessionID != "" {
		if attempt.Receipt.SessionID != "" && event.SessionID != attempt.Receipt.SessionID {
			return fail(errors.New("harness event returned a foreign session ID"))
		}
		if attempt.Receipt.SessionID == "" {
			// The adapter's session event is the first durable identity of a new
			// Codex thread. Persisting it in the same journal transaction makes
			// it available before any turn event and avoids passing a fabricated
			// resume ID to a fresh harness session.
			attempt.Receipt.SessionID = event.SessionID
		}
	}
	if event.Data != nil && len(event.Data) > r.cfg.MaxEventBytes {
		return fail(fmt.Errorf("harness event exceeds %d-byte limit", r.cfg.MaxEventBytes))
	}
	if event.Message != "" && len(event.Message) > maxMessageBytes {
		event.Message = event.Message[:maxMessageBytes]
	}
	eventBytes := int64(len(event.Message) + len(event.Data))
	if limit := attempt.Start.Limits.MaxOutputBytes; limit > 0 && attempt.OutputBytes+eventBytes > int64(limit) {
		attempt.LimitExceeded = true
		return fail(errors.New("harness output limit exceeded"))
	}
	attempt.OutputBytes += eventBytes
	if event.Type == "" {
		event.Type = runner.EventProgress
	}
	if attempt.Receipt.SessionID != "" && attempt.Start.RepositoryID == "" {
		switch event.Type {
		case "session", "turn_started", "turn_completed":
			r.updateSessionFromTurnLocked(attempt, attempt.Receipt.SessionID, nil, nil, "")
		}
		if len(event.Data) > 0 {
			var meta struct {
				Type              string                     `json:"type"`
				ConfigOptions     []harness.ConfigOption     `json:"options"`
				AvailableCommands []harness.AvailableCommand `json:"commands"`
				Mode              string                     `json:"mode"`
			}
			if json.Unmarshal(event.Data, &meta) == nil {
				switch meta.Type {
				case "railgrid.config_options":
					r.updateSessionFromTurnLocked(attempt, attempt.Receipt.SessionID, meta.ConfigOptions, nil, "")
				case "railgrid.available_commands":
					r.updateSessionFromTurnLocked(attempt, attempt.Receipt.SessionID, nil, meta.AvailableCommands, "")
				case "railgrid.mode":
					r.updateSessionFromTurnLocked(attempt, attempt.Receipt.SessionID, nil, nil, meta.Mode)
				}
			}
		}
	}
	protocolType := event.Type
	switch event.Type {
	case "session", "turn_started", "turn_completed":
		protocolType = runner.EventProgress
	case runner.EventAccepted, runner.EventStarted, runner.EventProgress, runner.EventCheckpoint, runner.EventNeedsInput, runner.EventArtifact, runner.EventCompleted, runner.EventFailed, runner.EventCancelled:
	default:
		protocolType = runner.EventProgress
	}
	if _, err := r.appendEventLocked(attemptID, protocolType, event.Message, event.Data); err != nil {
		return fail(err)
	}
	switch protocolType {
	case runner.EventStarted, runner.EventProgress, runner.EventCheckpoint:
		if attempt.Receipt.Phase != runner.PhaseCancelling && attempt.Receipt.Phase != runner.PhaseNeedsInput && attempt.Receipt.Permission == nil && attempt.Receipt.Clarification == nil {
			attempt.Receipt.Phase = runner.PhaseRunning
		}
	case runner.EventNeedsInput:
		attempt.Receipt.Phase = runner.PhaseNeedsInput
		attempt.Receipt.Blocker = event.Message
		if sg := r.steers[attemptID]; sg != nil {
			sg.setParked(true)
		}
	case runner.EventCompleted, runner.EventFailed:
		// The adapter's terminal result is authoritative. Recording the event
		// before Run returns must not make cancellation look complete.
		if attempt.Receipt.Phase != runner.PhaseCancelling {
			attempt.Receipt.Phase = runner.PhaseRunning
		}
	case runner.EventCancelled:
		// Cancellation is terminal only after Adapter.Run returns.
		attempt.Receipt.Phase = runner.PhaseCancelling
	}
	attempt.Receipt.UpdatedAt = eventNow()
	if protocolType == runner.EventArtifact {
		if err := r.recordArtifactLocked(attempt, event.Data); err != nil {
			return fail(err)
		}
	}
	if event.Clarification != nil && isClarificationEvent(event.Type) && validHarnessClarification(event.Clarification) {
		attempt.Receipt.Clarification = cloneClarification(event.Clarification)
	}
	if err := r.persistLocked(); err != nil {
		return fail(err)
	}
	return nil
}

func (r *Runner) failHarnessEventLocked(attemptID string, attempt *attemptRecord, failure error) error {
	if failure == nil {
		return nil
	}
	if attempt.Receipt.LastError != nil {
		return firstHarnessFailure(attempt)
	}
	message := failure.Error()
	if message == "" {
		message = "harness event handling failed"
	}
	attempt.CancelPending = true
	attempt.Receipt.Phase = runner.PhaseCancelling
	attempt.Receipt.Blocker = message
	attempt.Receipt.LastError = &runner.Error{Code: runner.ErrorUnavailable, Retryable: false, Message: message}
	attempt.Receipt.UpdatedAt = eventNow()
	_, appendErr := r.appendEventLocked(attemptID, runner.EventProgress, message, nil)
	persistErr := r.persistLocked()
	if cancel := r.running[attemptID]; cancel != nil {
		cancel()
	}
	if appendErr != nil || persistErr != nil {
		return errors.Join(failure, appendErr, persistErr)
	}
	return failure
}

func firstHarnessFailure(attempt *attemptRecord) error {
	if attempt.Receipt.LastError != nil && attempt.Receipt.LastError.Message != "" {
		return errors.New(attempt.Receipt.LastError.Message)
	}
	return errors.New("harness event handling failed")
}

func (r *Runner) recordArtifactLocked(attempt *attemptRecord, data json.RawMessage) error {
	return r.recordArtifactLockedFrom(attempt, data, nil, noAggregateLimit)
}

// noAggregateLimit tells recordArtifactLockedFrom that the caller supplied no
// completion-collection budget. A computed budget of zero is a real limit.
const noAggregateLimit int64 = -1

// declaredArtifactPersistBlocker is the remote-visible blocker when the
// runner cannot durably record that it collected or skipped a declared
// artifact. Local paths stay in the runner's own log.
const declaredArtifactPersistBlocker = "collect declared artifacts: the runner could not persist the collection result"

var errArtifactAggregateLimit = fmt.Errorf("collected artifacts exceed the %d-byte aggregate limit", maxArtifactTotalSize)

// recordArtifactLockedFrom accepts a pre-opened source only for opt-in
// completion collection. The rooted descriptor keeps a concurrent path swap
// from redirecting the copy outside artifacts/.
func (r *Runner) recordArtifactLockedFrom(attempt *attemptRecord, data json.RawMessage, opened *os.File, aggregateLimit int64) error {
	var input struct {
		Name      string `json:"name"`
		Path      string `json:"path"`
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
	}
	if len(data) == 0 || json.Unmarshal(data, &input) != nil {
		return errors.New("artifact event requires a JSON name/path payload")
	}
	if attempt.Start.ExportGitResult && isGitResultArtifactName(input.Name) {
		return errors.New("artifact name is reserved for the runner Git result export")
	}
	var spec *runner.ArtifactSpec
	for i := range attempt.ArtifactSpecs {
		if attempt.ArtifactSpecs[i].Name == input.Name {
			spec = &attempt.ArtifactSpecs[i]
			break
		}
	}
	if spec == nil {
		return errors.New("artifact name is not in the approved allowlist")
	}
	for _, prior := range attempt.Receipt.Artifacts {
		if prior.Name == input.Name {
			return errors.New("artifact name has already been recorded and is immutable")
		}
	}
	if spec.Path != "" && spec.Path != input.Path {
		return errors.New("artifact path differs from the approved allowlist")
	}
	if input.MediaType == "" {
		input.MediaType = spec.MediaType
	}
	if input.MediaType == "" {
		input.MediaType = "application/octet-stream"
	}
	var f *os.File
	var err error
	if opened != nil {
		f = opened
	} else if spec.CollectOnCompletion {
		f, err = openDeclaredArtifact(attempt.Receipt.Workdir, input.Path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if aggregateLimit < 0 {
			var collected int64
			for _, prior := range attempt.Receipt.Artifacts {
				for _, priorSpec := range attempt.ArtifactSpecs {
					if prior.Name == priorSpec.Name && priorSpec.CollectOnCompletion {
						collected += prior.Length
						break
					}
				}
			}
			aggregateLimit = maxArtifactTotalSize - collected
			if aggregateLimit < 0 {
				aggregateLimit = 0
			}
		}
	} else {
		source, resolveErr := artifactSource(attempt.Receipt.Workdir, input.Path)
		if resolveErr != nil {
			return resolveErr
		}
		f, err = os.OpenFile(source, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		if err == nil {
			err = errors.New("artifact source is not a regular file")
		}
		return err
	}
	fileLimit := r.cfg.MaxArtifactSize
	if aggregateLimit >= 0 && aggregateLimit < fileLimit {
		fileLimit = aggregateLimit
	}
	if info.Size() > fileLimit {
		return fmt.Errorf("artifact exceeds %d-byte limit", fileLimit)
	}
	artifactDir := filepath.Join(r.cfg.StateDir, "artifacts", attempt.Receipt.AttemptID)
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		return err
	}
	artifactID := newArtifactID(input.Name)
	dest := filepath.Join(artifactDir, artifactID+".bin")
	tmp, err := os.CreateTemp(artifactDir, ".artifact-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}()
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(f, fileLimit+1))
	if err != nil {
		return err
	}
	if written > fileLimit {
		return fmt.Errorf("artifact exceeds %d-byte limit", fileLimit)
	}
	digest := "sha256:" + hex.EncodeToString(hash.Sum(nil))
	if spec.Digest != "" && spec.Digest != digest {
		return errors.New("artifact digest differs from the approved allowlist")
	}
	if input.Digest != "" && input.Digest != digest {
		return errors.New("artifact event digest does not match bytes")
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return err
	}
	artifact := runner.Artifact{ID: artifactID, Name: input.Name, Digest: digest, Length: written, MediaType: input.MediaType, CreatedAt: eventNow()}
	r.state.Artifacts[artifactID] = artifactRecord{Artifact: artifact, Path: dest}
	attempt.Receipt.Artifacts = append(attempt.Receipt.Artifacts, artifact)
	return nil
}

// collectDeclaredArtifactsLocked copies optional fixed paths after the
// adapter completes. Harnesses can stay unaware of the artifact API; the
// caller's allowlist is the only source of names and paths, and all bytes pass
// through the same path, type, size and digest checks as emitted artifacts.
//
// The artifacts are optional evidence, so one that is unsafe, oversize or
// unreadable is skipped and reported by an artifact event; it never turns a
// completed attempt into a failure or discards its Git result. Only a failure
// to persist that report is returned.
func (r *Runner) collectDeclaredArtifactsLocked(attempt *attemptRecord) error {
	for _, spec := range attempt.ArtifactSpecs {
		if !spec.CollectOnCompletion {
			continue
		}
		alreadyRecorded := false
		for _, prior := range attempt.Receipt.Artifacts {
			if prior.Name == spec.Name {
				alreadyRecorded = true
				break
			}
		}
		if alreadyRecorded {
			continue
		}
		collectErr := r.collectDeclaredArtifactLocked(attempt, spec)
		if errors.Is(collectErr, os.ErrNotExist) {
			continue
		}
		data, err := json.Marshal(map[string]string{"name": spec.Name, "path": spec.Path, "mediaType": spec.MediaType, "digest": spec.Digest})
		message := "Declared artifact collected: " + spec.Name
		if collectErr != nil {
			data, err = json.Marshal(map[string]string{"name": spec.Name, "path": spec.Path, "skipped": declaredArtifactSkipReason(collectErr)})
			message = "Declared artifact skipped: " + spec.Name + ": " + declaredArtifactSkipReason(collectErr)
		}
		if err != nil {
			return err
		}
		if _, err := r.appendEventLocked(attempt.Receipt.AttemptID, runner.EventArtifact, message, data); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) collectDeclaredArtifactLocked(attempt *attemptRecord, spec runner.ArtifactSpec) error {
	f, err := openDeclaredArtifact(attempt.Receipt.Workdir, spec.Path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	var collectedBytes int64
	for _, prior := range attempt.Receipt.Artifacts {
		for _, priorSpec := range attempt.ArtifactSpecs {
			if prior.Name == priorSpec.Name && priorSpec.CollectOnCompletion {
				collectedBytes += prior.Length
				break
			}
		}
	}
	if collectedBytes+info.Size() > maxArtifactTotalSize {
		return errArtifactAggregateLimit
	}
	data, err := json.Marshal(map[string]string{"name": spec.Name, "path": spec.Path, "mediaType": spec.MediaType, "digest": spec.Digest})
	if err != nil {
		return err
	}
	return r.recordArtifactLockedFrom(attempt, data, f, maxArtifactTotalSize-collectedBytes)
}

// declaredArtifactSkipReason describes why a declared artifact was skipped
// without the runner-local paths that file-system errors carry: the reason
// is returned to remote callers in the receipt's events.
func declaredArtifactSkipReason(err error) string {
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	switch {
	case errors.As(err, &pathErr):
		return pathErr.Op + ": " + pathErr.Err.Error()
	case errors.As(err, &linkErr):
		return linkErr.Op + ": " + linkErr.Err.Error()
	default:
		return err.Error()
	}
}

func (r *Runner) finishLocked(attempt *attemptRecord, phase runner.Phase, blocker string, lastErr error) {
	if attempt.Receipt.Phase.IsTerminal() && phase != runner.PhaseCancelling {
		return
	}
	attempt.Receipt.Phase = phase
	attempt.Receipt.Blocker = blocker
	if phase != runner.PhaseNeedsInput {
		attempt.Receipt.Clarification = nil
	}
	// A permission park is only ever live: it exists because a child process is
	// blocked on a tool call, and finishLocked is called when that process is
	// gone. Leaving one on the receipt would advertise a verdict nobody could
	// deliver.
	attempt.Receipt.Permission = nil
	attempt.Receipt.UpdatedAt = eventNow()
	if lastErr != nil && attempt.Receipt.LastError == nil {
		attempt.Receipt.LastError = &runner.Error{Code: runner.ErrorUnavailable, Retryable: false, Message: lastErr.Error()}
	}
	eventType := runner.EventProgress
	switch phase {
	case runner.PhaseCompleted:
		eventType = runner.EventCompleted
	case runner.PhaseFailed:
		eventType = runner.EventFailed
	case runner.PhaseCancelled:
		eventType = runner.EventCancelled
	case runner.PhaseNeedsInput:
		eventType = runner.EventNeedsInput
	}
	alreadyRecorded := false
	if events := r.state.Events[attempt.Receipt.AttemptID]; len(events) > 0 {
		last := events[len(events)-1]
		alreadyRecorded = last.Type == eventType && phase == runner.PhaseNeedsInput
	}
	if !alreadyRecorded {
		if _, err := r.appendEventLocked(attempt.Receipt.AttemptID, eventType, blocker, nil); err != nil {
			attempt.Receipt.Blocker = boundedMessage(blocker + " (event journal unavailable: " + err.Error() + ")")
			attempt.Receipt.LastError = &runner.Error{Code: runner.ErrorUnavailable, Retryable: false, Message: "record final event: " + err.Error()}
			if phase == runner.PhaseCompleted {
				attempt.Receipt.Phase = runner.PhaseFailed
			}
		}
	}
	r.releaseResourcesLocked(attempt.Receipt.AttemptID, resourceRequests(attempt.Resources))
	if phase.IsTerminal() || phase == runner.PhaseNeedsInput {
		// The caller's identity is kept only while a turn is actually
		// executing. A terminal attempt will never launch again, and a parked
		// one is revived by a resume that carries the credential itself — so
		// holding it here would only widen the window in which somebody else's
		// credential sits in this process's memory.
		delete(r.credentials, attempt.Receipt.AttemptID)
	}
	_ = r.persistLocked()
	r.scheduleCleanupLocked(attempt)
}

func (r *Runner) appendEventLocked(attemptID, eventType, message string, data json.RawMessage) (runner.Event, error) {
	attempt, ok := r.state.Attempts[attemptID]
	if !ok {
		return runner.Event{}, errors.New("attempt not found")
	}
	if len(data) > r.cfg.MaxEventBytes {
		return runner.Event{}, fmt.Errorf("event data exceeds %d-byte limit", r.cfg.MaxEventBytes)
	}
	events := r.state.Events[attemptID]
	var cursor uint64
	if len(events) > 0 {
		cursor = events[len(events)-1].Cursor
	}
	event := runner.Event{Cursor: cursor + 1, Timestamp: eventNow(), AttemptEpoch: attempt.Receipt.AttemptEpoch, Type: eventType, Message: boundedMessage(message), Data: cloneRaw(data)}
	// Append before exposing the cursor; persistLocked syncs the journal before
	// committing its offset. MaxEvents bounds only the hot cache.
	end, err := r.store.appendEvent(attemptID, attempt.EventJournalBytes, events, event)
	if err != nil {
		return runner.Event{}, err
	}
	attempt.EventJournalBytes = end
	events = append(events, event)
	if len(events) > r.cfg.MaxEvents {
		events = events[len(events)-r.cfg.MaxEvents:]
	}
	r.state.Events[attemptID] = events
	attempt.Receipt.Cursor = event.Cursor
	attempt.Receipt.UpdatedAt = event.Timestamp
	for subscriber := range r.subscribers[attemptID] {
		select {
		case subscriber <- event:
		default:
		}
	}
	return event, nil
}

func (r *Runner) recoverLocked() error {
	changed := false
	for attemptID, attempt := range r.state.Attempts {
		if attempt == nil {
			delete(r.state.Attempts, attemptID)
			if err := r.store.removeEvents(attemptID); err != nil {
				return err
			}
			changed = true
			continue
		}
		// A permission park is the live state of a child process this runner no
		// longer has. Nothing in the new process can deliver a verdict into it,
		// so the request is dropped and the attempt is left waiting on an
		// ordinary resume, which relaunches the harness.
		if attempt.Receipt.Permission != nil {
			attempt.Receipt.Permission = nil
			attempt.Receipt.Blocker = "runner restarted while the harness was waiting on a permission verdict; resume to continue the session"
			attempt.Receipt.UpdatedAt = eventNow()
			changed = true
		}
		if _, migrated := r.state.migratedLegacyShutdown[attemptID]; migrated {
			delete(r.state.migratedLegacyShutdown, attemptID)
			if _, err := r.appendEventLocked(attemptID, runner.EventNeedsInput, attempt.Receipt.Blocker, nil); err != nil {
				return err
			}
			changed = true
			continue
		}
		if attempt.Receipt.Phase.IsTerminal() || attempt.Receipt.Phase == runner.PhaseNeedsInput {
			continue
		}
		attempt.Receipt.Phase = runner.PhaseNeedsInput
		attempt.Receipt.Blocker = "runner restarted; reconcile the existing harness session before resuming"
		attempt.Receipt.UpdatedAt = eventNow()
		if _, err := r.appendEventLocked(attemptID, runner.EventNeedsInput, attempt.Receipt.Blocker, nil); err != nil {
			return err
		}
		changed = true
	}
	for sid, rec := range r.state.Sessions {
		if rec == nil || !rec.HasTurn {
			delete(r.state.Sessions, sid)
			changed = true
			continue
		}
		if rec.Info.Warm {
			rec.Info.Warm = false
			changed = true
		}
	}
	if changed {
		return nil
	}
	return nil
}

func (r *Runner) persistLocked() error {
	if err := r.store.save(r.state); err != nil {
		return err
	}
	for id := range r.store.journals {
		attempt := r.state.Attempts[id]
		if attempt == nil || attempt.Receipt.Phase.IsTerminal() || attempt.Receipt.Phase == runner.PhaseNeedsInput {
			if err := r.store.closeJournal(id); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Runner) receiptForAttemptLocked(attemptID string) (runner.Receipt, error) {
	attempt, ok := r.state.Attempts[attemptID]
	if !ok {
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, false, "attempt not found", nil)
	}
	return receiptForResponse(attempt.Receipt), nil
}

func (r *Runner) activeCountLocked() int {
	count := 0
	for attemptID, attempt := range r.state.Attempts {
		if attempt.Receipt.Phase.IsTerminal() {
			continue
		}
		// A needs_input attempt ordinarily holds nothing: its harness turn
		// ended and the resume launches a new one. An attempt parked on a
		// PERMISSION prompt is the exception — its child is alive and blocked,
		// so it is still occupying the machine and must still count against
		// capacity.
		if attempt.Receipt.Phase == runner.PhaseNeedsInput && r.permissions[attemptID] == nil {
			continue
		}
		count++
	}
	return count
}

// lockFolderRepo serializes git worktree administrative operations against a
// single enrolled repository path. Never call while holding r.mu.
func (r *Runner) lockFolderRepo(repoPath string) func() {
	key := filepath.Clean(repoPath)
	r.folderRepoMuLock.Lock()
	if r.folderRepoMu == nil {
		r.folderRepoMu = map[string]*sync.Mutex{}
	}
	mu := r.folderRepoMu[key]
	if mu == nil {
		mu = &sync.Mutex{}
		r.folderRepoMu[key] = mu
	}
	r.folderRepoMuLock.Unlock()
	mu.Lock()
	return mu.Unlock
}

func validateStartRequest(request runner.StartRequest) error {
	if request.EnvironmentID != "" && (!identifierPattern.MatchString(request.EnvironmentID) || request.WorkspaceID != "") {
		return errors.New("environmentID requires a repository attempt and must be a runner identifier")
	}
	if err := validateProtocolVersion(request.ProtocolVersion); err != nil {
		return err
	}
	if err := validateMutationIdentity(request.TaskID, request.AttemptID, request.AttemptEpoch, request.RequestID); err != nil {
		return err
	}
	// One of the two attempt shapes, never both. A workspace attempt has no
	// commit to verify and a repository attempt has no directory to keep, so
	// accepting both together would leave it ambiguous which one the runner is
	// meant to guarantee.
	workspaceID := strings.TrimSpace(request.WorkspaceID)
	repositoryID := strings.TrimSpace(request.RepositoryID)
	hasFolderWorkspace := request.FolderWorkspace != nil
	switch {
	case hasFolderWorkspace:
		if repositoryID != "" {
			return errors.New("folderWorkspace and repositoryID are mutually exclusive")
		}
		if workspaceID != "" {
			return errors.New("folderWorkspace and workspaceID are mutually exclusive")
		}
		if strings.TrimSpace(request.BaseCommit) != "" {
			return errors.New("a folderWorkspace attempt cannot pin a base commit")
		}
		if request.Repository != nil {
			return errors.New("a folderWorkspace attempt cannot name a repository source")
		}
		if request.ExportGitResult {
			return errors.New("a folderWorkspace attempt cannot export a Git result")
		}
		if request.EnvironmentID != "" {
			return errors.New("a folderWorkspace attempt cannot use a warm environmentID")
		}
		if err := validateFolderWorkspaceRequest(request.FolderWorkspace); err != nil {
			return err
		}
	case workspaceID != "" && repositoryID != "":
		return errors.New("workspaceID and repositoryID are mutually exclusive")
	case workspaceID != "":
		if !identifierPattern.MatchString(workspaceID) {
			return errors.New("workspaceID is not a valid identifier")
		}
		if strings.TrimSpace(request.BaseCommit) != "" {
			return errors.New("a workspace attempt cannot pin a base commit")
		}
		if request.Repository != nil {
			return errors.New("a workspace attempt cannot name a repository source")
		}
		if request.ExportGitResult {
			return errors.New("a workspace attempt cannot export a Git result")
		}
	default:
		if repositoryID == "" || strings.TrimSpace(request.BaseCommit) == "" {
			return errors.New("repositoryID and baseCommit are required unless workspaceID or folderWorkspace is set")
		}
		if !identifierPattern.MatchString(repositoryID) {
			return errors.New("repositoryID is not a valid identifier")
		}
		if request.Repository != nil {
			if _, err := validateCloneSource(*request.Repository); err != nil {
				return err
			}
		}
	}
	if len(request.InputFiles) > 0 && workspaceID == "" && !hasFolderWorkspace {
		return errors.New("inputFiles require a persistent workspace attempt")
	}
	if err := validateCommitMessage(request.CommitMessage); err != nil {
		return err
	}
	if session := strings.TrimSpace(request.SessionID); session != "" && !identifierPattern.MatchString(session) {
		return errors.New("sessionID is not a valid identifier")
	}
	if strings.TrimSpace(request.Instructions) == "" {
		return errors.New("instructions are required")
	}
	if len(request.ApprovedInput) == 0 {
		return errors.New("approvedInput provenance envelope is required")
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(request.ApprovedInput, &envelope); err != nil || len(envelope) == 0 {
		return errors.New("approvedInput must be a nonempty JSON object")
	}
	if !nonEmptyJSON(envelope["provenance"]) && !nonEmptyJSON(envelope["manualAuthorization"]) && !nonEmptyJSON(envelope["authorization"]) {
		return errors.New("approvedInput must include provenance or manualAuthorization")
	}
	for _, resource := range request.Resources {
		if err := validateIdentifier("resource name", resource.Name); err != nil {
			return err
		}
	}
	if err := runner.ValidateInputFiles(request.InputFiles); err != nil {
		return err
	}
	resourceNamesSeen := map[string]struct{}{}
	for _, resource := range request.Resources {
		if _, ok := resourceNamesSeen[resource.Name]; ok {
			return errors.New("resource reservations contain duplicate names")
		}
		resourceNamesSeen[resource.Name] = struct{}{}
	}
	seen := map[string]struct{}{}
	collectedArtifactCount := 0
	for _, artifact := range request.Artifacts {
		if err := validateIdentifier("artifact name", artifact.Name); err != nil {
			return err
		}
		if request.ExportGitResult && isGitResultArtifactName(artifact.Name) {
			return errors.New("artifact name is reserved for the runner Git result export")
		}
		if _, ok := seen[artifact.Name]; ok {
			return errors.New("artifact allowlist contains duplicate names")
		}
		seen[artifact.Name] = struct{}{}
		if artifact.CollectOnCompletion {
			collectedArtifactCount++
		}
		if err := validateArtifactRelativePath(artifact.Path); err != nil {
			return err
		}
	}
	if collectedArtifactCount > maxArtifactSpecs {
		return fmt.Errorf("completion-collected artifact allowlist exceeds %d entries", maxArtifactSpecs)
	}
	if request.Limits.MaxDurationSeconds < 0 || request.Limits.MaxOutputBytes < 0 || request.Limits.MaxTurns < 0 {
		return errors.New("execution limits cannot be negative")
	}
	if !harness.ValidPermissionMode(request.PermissionMode) {
		return fmt.Errorf("permissionMode %q is invalid (use %s, %s, %s, or %s)", request.PermissionMode, harness.PermissionModePlan, harness.PermissionModeDefault, harness.PermissionModeAcceptEdits, harness.PermissionModeBypass)
	}
	if err := validateDesiredConfigOptions(request.DesiredConfigOptions); err != nil {
		return err
	}
	return nil
}

// maxHarnessCredentialBytes bounds each brought environment variable value.
const maxHarnessCredentialBytes = 64 << 10

// harnessCredentialOf validates the caller's host-managed harness identity and
// converts it to the adapter-facing type.
//
// It is required on every start and resume. Only host-auth sentinels are
// supported; non-empty credential values are rejected.
func harnessCredentialOf(value *runner.HarnessCredential) (harness.Credential, error) {
	if value == nil {
		return harness.Credential{}, errors.New("harnessCredential is required")
	}
	kind := harness.CredentialKind(strings.TrimSpace(value.Kind))
	switch kind {
	case harness.CredentialClaudeHost, harness.CredentialCodexHost, harness.CredentialAntigravityHost:
	default:
		return harness.Credential{}, fmt.Errorf("harnessCredential kind %q is not supported", value.Kind)
	}
	if strings.TrimSpace(value.Value) != "" {
		return harness.Credential{}, fmt.Errorf("%s credential must not carry a secret value", kind)
	}
	environment, err := credentialEnvironmentOf(value.Environment)
	if err != nil {
		return harness.Credential{}, err
	}
	servers, err := credentialMCPServersOf(value.MCPServers)
	if err != nil {
		return harness.Credential{}, err
	}
	return harness.Credential{Kind: kind, Environment: environment, MCPServers: servers}, nil
}

// maxCredentialEnvironment bounds how many variables an identity may bring.
const maxCredentialEnvironment = 8

// credentialEnvironmentPattern is the shape of a variable name an identity may
// bring: upper-case, the way every credential the harnesses read is spelled.
var credentialEnvironmentPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// allowedCredentialEnvironment is every name an identity may bring. It is an
// allow-list, not a deny-list, on purpose: the child's environment is what
// decides where it runs (HOME, XDG_*), what it authenticates to a model with
// (ANTHROPIC_*, CLAUDE_*), what code runs at start (NODE_OPTIONS, BASH_ENV,
// LD_*), where its traffic goes (HTTPS_PROXY, NODE_EXTRA_CA_CERTS) and which
// host a GitHub token is sent to (GH_HOST), and a list of names to refuse is
// never finished. A caller gets to bring a credential under a name the
// harnesses read, and nothing else; adding one is a deliberate change here.
var allowedCredentialEnvironment = map[string]struct{}{
	"GH_TOKEN":     {},
	"GITHUB_TOKEN": {},
}

// credentialEnvironmentOf validates the variables an identity brings.
func credentialEnvironmentOf(variables []runner.EnvironmentVariable) ([]harness.EnvironmentVariable, error) {
	if len(variables) == 0 {
		return nil, nil
	}
	if len(variables) > maxCredentialEnvironment {
		return nil, fmt.Errorf("harnessCredential environment has %d variables, more than %d", len(variables), maxCredentialEnvironment)
	}
	out := make([]harness.EnvironmentVariable, 0, len(variables))
	seen := make(map[string]struct{}, len(variables))
	for _, variable := range variables {
		name := strings.TrimSpace(variable.Name)
		if !credentialEnvironmentPattern.MatchString(name) {
			return nil, fmt.Errorf("harnessCredential environment name %q is not an upper-case variable name", variable.Name)
		}
		if _, ok := allowedCredentialEnvironment[name]; !ok {
			return nil, fmt.Errorf("harnessCredential environment name %q is not allowed; a credential may be brought only as one of the names the runner lists", name)
		}
		if _, dup := seen[name]; dup {
			return nil, fmt.Errorf("harnessCredential environment names %q twice", name)
		}
		seen[name] = struct{}{}
		if variable.Value == "" {
			return nil, fmt.Errorf("harnessCredential environment %s is empty", name)
		}
		if len(variable.Value) > maxHarnessCredentialBytes {
			return nil, fmt.Errorf("harnessCredential environment %s is oversized", name)
		}
		if strings.ContainsAny(variable.Value, "\r\n\x00") {
			return nil, fmt.Errorf("harnessCredential environment %s contains invalid whitespace", name)
		}
		out = append(out, harness.EnvironmentVariable{Name: name, Value: variable.Value})
	}
	return out, nil
}

// maxCredentialMCPServers bounds how many remote MCP servers an identity may
// attach. The case they exist for is one server, the agent's own config
// endpoint; the bound leaves room without letting a caller fan a turn out.
const maxCredentialMCPServers = 4

// reservedMCPServerName is the key the Claude adapter gives the runner's own
// permission server. A caller's server under that name would replace it in
// the one config document a launch writes, and with it the permission gate.
const reservedMCPServerName = "railgrid"

// credentialMCPServersOf validates the remote MCP servers an identity brings.
//
// The URL is held to https because the bearer travels on every request; plain
// http is accepted only to a loopback host, where nothing leaves the machine,
// which is what a test or a local hub needs. Userinfo and fragments are
// refused because neither has a meaning to an MCP client, and a credential
// hidden in userinfo would be one nobody redacts.
func credentialMCPServersOf(servers []runner.MCPServer) ([]harness.MCPServer, error) {
	if len(servers) == 0 {
		return nil, nil
	}
	if len(servers) > maxCredentialMCPServers {
		return nil, fmt.Errorf("harnessCredential mcpServers has %d servers, more than %d", len(servers), maxCredentialMCPServers)
	}
	out := make([]harness.MCPServer, 0, len(servers))
	seen := make(map[string]struct{}, len(servers))
	for _, server := range servers {
		name := server.Name
		if !mcpproxy.ServerNamePattern.MatchString(name) {
			return nil, fmt.Errorf("harnessCredential mcpServers name %q is not a lower-case server name", server.Name)
		}
		if name == reservedMCPServerName {
			return nil, fmt.Errorf("harnessCredential mcpServers name %q is reserved for the runner", name)
		}
		if _, dup := seen[name]; dup {
			return nil, fmt.Errorf("harnessCredential mcpServers names %q twice", name)
		}
		seen[name] = struct{}{}
		if err := validateMCPServerURL(server.URL); err != nil {
			return nil, fmt.Errorf("harnessCredential mcpServers %s url: %w", name, err)
		}
		if err := mcpproxy.ValidateToken(name, server.Token); err != nil {
			return nil, err
		}
		if len(server.AllowedTools) > maxMCPServerAllowedTools {
			return nil, fmt.Errorf("harnessCredential mcpServers %s allows %d tools, more than %d", name, len(server.AllowedTools), maxMCPServerAllowedTools)
		}
		for _, tool := range server.AllowedTools {
			if !mcpToolNamePattern.MatchString(tool) {
				return nil, fmt.Errorf("harnessCredential mcpServers %s allowedTools names %q, which is not a tool name", name, tool)
			}
		}
		out = append(out, harness.MCPServer{Name: name, URL: server.URL, Token: server.Token, AllowedTools: append([]string(nil), server.AllowedTools...)})
	}
	return out, nil
}

// maxMCPServerAllowedTools bounds the tools one server pre-approves.
const maxMCPServerAllowedTools = 16

// mcpToolNamePattern is the shape of a pre-approved tool name. It becomes
// part of a permission pattern (mcp__<server>__<tool>), so it stays to the
// characters a tool name has and a pattern does not read as syntax.
var mcpToolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func validateMCPServerURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("does not parse")
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return errors.New("has no host")
	}
	if parsed.User != nil {
		return errors.New("carries userinfo")
	}
	if parsed.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("carries a fragment")
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(parsed.Hostname()) {
			return nil
		}
		return errors.New("must be https unless the host is loopback")
	default:
		return fmt.Errorf("scheme %q is not https", parsed.Scheme)
	}
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func nonEmptyJSON(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var value any
	return json.Unmarshal(raw, &value) == nil && value != nil
}

func equivalentJSON(left, right json.RawMessage) bool {
	var leftValue, rightValue any
	if json.Unmarshal(left, &leftValue) != nil || json.Unmarshal(right, &rightValue) != nil {
		return false
	}
	return fingerprintOf(leftValue) == fingerprintOf(rightValue)
}

func validateMutationIdentity(taskID, attemptID string, epoch uint64, requestID string) error {
	if err := validateIdentifier("taskID", taskID); err != nil {
		return err
	}
	if err := validateIdentifier("attemptID", attemptID); err != nil {
		return err
	}
	if epoch == 0 {
		return errors.New("attemptEpoch is required")
	}
	return validateIdentifier("requestID", requestID)
}

func validateProtocolVersion(value string) error {
	if value != runner.ProtocolVersion {
		return errors.New("protocolVersion must be runner/v1")
	}
	return nil
}

func validateIdentifier(name, value string) error {
	if value == "" || len(value) > maxIdentifierBytes || !identifierPattern.MatchString(value) {
		return fmt.Errorf("%s is invalid", name)
	}
	return nil
}

func protocolError(code string, retryable bool, message string, receipt *runner.Receipt) *runner.Error {
	var copied *runner.Receipt
	if receipt != nil {
		c := receiptForResponse(*receipt)
		copied = &c
	}
	return &runner.Error{Code: code, Retryable: retryable, Message: message, Receipt: copied}
}

func operationKey(kind, taskID, attemptID string, epoch uint64, requestID string) string {
	return kind + "\x00" + taskID + "\x00" + attemptID + "\x00" + fmt.Sprint(epoch) + "\x00" + requestID
}

func fingerprintOf(value any) string {
	b, _ := json.Marshal(value)
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:])
}

func cloneStartRequest(request runner.StartRequest) runner.StartRequest {
	// Belt and braces on a security property: the clone is what becomes
	// durable state, and neither credential may ever reach it. Both callers
	// already strip them, and this makes a future one that forgets harmless.
	request.Repository = nil
	request.HarnessCredential = nil
	request.ApprovedInput = cloneRaw(request.ApprovedInput)
	request.RequiredCapabilities = append([]string(nil), request.RequiredCapabilities...)
	request.RequiredToolchains = append([]string(nil), request.RequiredToolchains...)
	request.RequiredEnvironment = append([]string(nil), request.RequiredEnvironment...)
	request.Verification.Names = append([]string(nil), request.Verification.Names...)
	request.Verification.Commands = append([]string(nil), request.Verification.Commands...)
	request.Resources = append([]runner.ResourceRequest(nil), request.Resources...)
	request.Artifacts = append([]runner.ArtifactSpec(nil), request.Artifacts...)
	request.InputFiles = append([]runner.InputFile(nil), request.InputFiles...)
	if request.FolderWorkspace != nil {
		fw := *request.FolderWorkspace
		fw.AdditionalFolderIDs = append([]string(nil), fw.AdditionalFolderIDs...)
		fw.BaseRefs = maps.Clone(fw.BaseRefs)
		fw.ExternalWorktreePaths = maps.Clone(fw.ExternalWorktreePaths)
		request.FolderWorkspace = &fw
	}
	return request
}

func receiptForResponse(receipt runner.Receipt) runner.Receipt {
	receipt.Artifacts = append([]runner.Artifact(nil), receipt.Artifacts...)
	receipt.Resources = append([]string(nil), receipt.Resources...)
	receipt.Clarification = cloneClarification(receipt.Clarification)
	receipt.Permission = clonePermission(receipt.Permission)
	if receipt.FolderWorkspace != nil {
		fw := *receipt.FolderWorkspace
		fw.AdditionalFolders = append([]runner.ResolvedFolderRef(nil), fw.AdditionalFolders...)
		receipt.FolderWorkspace = &fw
	}
	if receipt.LastError != nil {
		lastErr := *receipt.LastError
		receipt.LastError = &lastErr
	}
	return receipt
}

func cloneClarification(value *runner.Clarification) *runner.Clarification {
	if value == nil {
		return nil
	}
	copy := *value
	copy.Questions = slices.Clone(value.Questions)
	for i := range copy.Questions {
		copy.Questions[i].Options = slices.Clone(value.Questions[i].Options)
	}
	return &copy
}

func validHarnessClarification(value *harness.Clarification) bool {
	if value == nil || !validClarificationID(value.ID) {
		return false
	}
	return utf8.ValidString(value.Text) && strings.TrimSpace(value.Text) != "" && len(value.Text) <= maxMessageBytes
}

func validClarificationID(value string) bool {
	return value != "" && value == strings.TrimSpace(value) && len(value) <= maxIdentifierBytes && utf8.ValidString(value) && !strings.ContainsAny(value, " \t\r\n")
}

func isClarificationEvent(eventType string) bool {
	return eventType == runner.EventNeedsInput || eventType == "item/tool/requestUserInput"
}

func boundedMessage(value string) string {
	if len(value) <= maxMessageBytes {
		return value
	}
	return value[:maxMessageBytes]
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

func contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

func appendUnique(values []string, value string) []string {
	if contains(values, value) {
		return values
	}
	return append(values, value)
}

func resourceNames(requests []runner.ResourceRequest) []string {
	result := make([]string, 0, len(requests))
	for _, request := range requests {
		result = append(result, request.Name)
	}
	sort.Strings(result)
	return result
}

func resourceRequests(names []string) []runner.ResourceRequest {
	result := make([]runner.ResourceRequest, 0, len(names))
	for _, name := range names {
		result = append(result, runner.ResourceRequest{Name: name})
	}
	return result
}

func newArtifactID(name string) string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "artifact-" + name + "-" + fmt.Sprint(time.Now().UnixNano())
	}
	return "artifact-" + name + "-" + hex.EncodeToString(raw[:])
}
