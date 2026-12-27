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

package harnessplane

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent/harnessplane/acpinstall"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/server"
)

const controllerName = "harness-plane"

// DefaultResync is how often the plane reconciles without a watch event. It is
// short because readiness is a live probe of a supervised process, not a cached
// fact, and because detection re-runs with it: a harness installed after
// onboarding becomes usable within a minute without touching the edge.
const DefaultResync = 60 * time.Second

// DefaultBasePort is the first loopback port a runner is offered. Allocation
// walks up from here so two harnesses on one machine never collide and nobody
// has to assign ports by hand.
const DefaultBasePort = 8787

const (
	defaultProbeDeadline  = 15 * time.Second
	defaultProbeTimeout   = 2 * time.Second
	defaultPendingRetry   = 3 * time.Second
	maxPendingFastRetries = 3
	// stopTimeout bounds a stop. It is longer than the supervisor's SIGTERM
	// grace so the child gets its full drain window before the agent gives up
	// waiting — an in-flight attempt is persisted and parked in that window.
	stopTimeout = 30 * time.Second
	// maxPortReallocAttempts bounds in-pass retries when another agent on the
	// same host wins the loopback port between PortFree and bind.
	maxPortReallocAttempts = 4
)

// Options configures a Manager.
type Options struct {
	// EdgeName is this edge's name and half of each runner's identity.
	EdgeName string
	// EdgeGVR addresses the agent's own edge object, which it watches for
	// spec.harness changes. Zero disables the watch (used by tests).
	EdgeGVR schema.GroupVersionResource
	// Executable is the agent's own binary, supervised as `<exe> runner`.
	Executable string
	// Account is the non-root account every runner child runs as.
	Account RunAsAccount
	// StateRoot is where each runner keeps its state, one directory per
	// harness, writable by Account. Empty means <Account.Home>/.railgrid/runner.
	StateRoot string
	// HubCA is the CA (PEM) the agent verifies kcp with, handed on to each
	// harness, which connects to kcp itself for its MCP servers. Empty means
	// the system pool is enough.
	HubCA []byte
	// CachePath is where the last OBSERVED setting is remembered, under the
	// agent's own home. See CachePath.
	CachePath string
	// Seed is the --harness flag value. It is written to CachePath only when no
	// cache exists yet and is never consulted again, which is the whole of the
	// "config wins over flags" rule.
	Seed Setting
	// Resync, PendingRetry, BasePort, probe and backoff knobs; zero means the default.
	Resync         time.Duration
	PendingRetry   time.Duration
	BasePort       int
	ProbeDeadline  time.Duration
	ProbeTimeout   time.Duration
	InitialBackoff time.Duration
	// HTTPClient probes the loopback runners; nil builds one.
	HTTPClient *http.Client
	// Detect reports the installed harnesses the runner account can launch, and
	// the installs it cannot; nil uses DetectInStateRoot(Account, StateRoot). Tests replace it.
	Detect func() (Detection, Blocked)
	// EnsureACP provisions the pinned ACP adapter for claude/codex and returns
	// its executable path. When Detect is nil and EnsureACP is nil, NewManager
	// defaults EnsureACP to acpinstall.Ensure under StateRoot. When Detect is
	// injected (tests), EnsureACP stays nil unless explicitly provided.
	EnsureACP func(ctx context.Context, name string) (string, error)
	// PortFree reports whether a loopback port can be bound; nil dials to find
	// out. Tests replace it.
	PortFree func(port int) bool
}

// Manager keeps the machine's supervised runners in step with spec.harness.
//
// It is the only writer of the harness cache file and the only owner of the
// runner children, so "what is this machine offering" has exactly one answer at
// any moment, whatever order kcp and the local clock deliver events in.
type Manager struct {
	hub  dynamic.Interface
	opts Options
	cfg  childConfig

	// reconcileMu serializes converge passes. The watch handler, the resync
	// timer and the initial apply all call the same code, and two of them
	// running at once could start the same harness twice or race on a port.
	reconcileMu sync.Mutex
	// wake shortens the Run loop's wait when a reconcile leaves a supervised
	// child still warming up and not yet reporting Ready.
	wake chan struct{}

	mu              sync.Mutex
	setting         Setting
	observed        bool
	folderSpecs     []FolderSpec
	foldersObserved bool
	folderStatuses  []FolderStatus
	enrolledFolders []server.EnrolledFolder
	detected        Detection
	enabled         []string
	// reasons holds why an enabled harness is not running — most importantly
	// "enabled but not installed", which must be reported rather than dropped.
	reasons map[string][]string
	// children are the supervised runners, keyed by harness. A child is created
	// when its harness is first enabled and kept (stopped) afterwards so its
	// port and bearer stay stable across an off/on cycle.
	children map[string]*child
	ports    map[string]int
}

// NewManager builds a manager. hub may be nil, in which case no edge is watched
// and the cached setting is all there is; that is the shape tests use.
func NewManager(hub dynamic.Interface, opts Options) (*Manager, error) {
	if opts.EdgeName == "" {
		return nil, fmt.Errorf("harness plane: edge name is required")
	}
	if opts.Executable == "" {
		return nil, fmt.Errorf("harness plane: executable path is required")
	}
	if opts.CachePath == "" {
		return nil, fmt.Errorf("harness plane: a cache path is required")
	}
	if opts.Account.Home == "" || !filepath.IsAbs(opts.Account.Home) || opts.Account.Home == "/" {
		return nil, fmt.Errorf("harness plane: an absolute non-root home is required, got %q", opts.Account.Home)
	}
	if !opts.Account.Inherited() && (opts.Account.UID == 0 || opts.Account.GID == 0) {
		return nil, fmt.Errorf("harness plane: refusing to run a harness as uid 0")
	}
	if err := opts.Seed.Validate(); err != nil {
		return nil, fmt.Errorf("harness plane: %w", err)
	}
	if opts.StateRoot == "" {
		opts.StateRoot = filepath.Join(opts.Account.Home, ".railgrid", "runner")
	}
	if opts.Resync <= 0 {
		opts.Resync = DefaultResync
	}
	if opts.PendingRetry <= 0 {
		opts.PendingRetry = defaultPendingRetry
		if opts.PendingRetry > opts.Resync {
			opts.PendingRetry = opts.Resync
		}
	}
	if opts.BasePort <= 0 {
		opts.BasePort = DefaultBasePort
	}
	if opts.ProbeDeadline <= 0 {
		opts.ProbeDeadline = defaultProbeDeadline
	}
	if opts.ProbeTimeout <= 0 {
		opts.ProbeTimeout = defaultProbeTimeout
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: opts.ProbeTimeout}
	}
	if opts.Detect == nil {
		account := opts.Account
		adapterRoot, adapterRootErr := ResolveAdapterStateRoot(account, opts.StateRoot)
		if adapterRootErr != nil {
			klog.ErrorS(adapterRootErr, "refusing managed ACP adapter root; managed adapter detection and auto-install disabled", "stateRoot", opts.StateRoot)
		}
		opts.Detect = func() (Detection, Blocked) { return DetectInStateRoot(account, adapterRoot) }
		if opts.EnsureACP == nil {
			uid, gid := account.chown()
			checkUID, checkGID := uid, gid
			if account.Inherited() {
				checkUID, checkGID = os.Geteuid(), os.Getegid()
			}
			opts.EnsureACP = func(ctx context.Context, name string) (string, error) {
				if adapterRootErr != nil {
					return "", adapterRootErr
				}
				return acpinstall.Ensure(ctx, acpinstall.Options{
					StateRoot:   adapterRoot,
					UID:         uid,
					GID:         gid,
					AccountHome: account.Home,
					Accessible:  func(p string) bool { return accessibleBy(p, checkUID, checkGID) },
				}, name)
			}
		}
	}
	if opts.PortFree == nil {
		opts.PortFree = portFree
	}
	return &Manager{
		hub:  hub,
		opts: opts,
		wake: make(chan struct{}, 1),
		cfg: childConfig{
			EdgeName:       opts.EdgeName,
			StateRoot:      opts.StateRoot,
			Executable:     opts.Executable,
			Account:        opts.Account,
			HubCA:          opts.HubCA,
			ProbeDeadline:  opts.ProbeDeadline,
			ProbeTimeout:   opts.ProbeTimeout,
			InitialBackoff: opts.InitialBackoff,
			HTTPClient:     opts.HTTPClient,
			PortFree:       opts.PortFree,
		},
		setting:  DefaultSetting(),
		detected: Detection{},
		reasons:  map[string][]string{},
		children: map[string]*child{},
		ports:    map[string]int{},
	}, nil
}

// Run starts the plane and blocks until ctx is cancelled, at which point every
// supervised runner is stopped with its full drain window.
//
// The order here is the cache-versus-spec precedence, and it is the only place
// the seed is read:
//
//  1. Seed the cache from --harness, but ONLY when no cache exists.
//  2. Apply whatever the cache says, before the first watch event, so a machine
//     that boots while kcp is unreachable runs what it was last told.
//  3. Watch the edge. The first observed spec.harness overwrites the cache, and
//     from then on nothing but an observation can change it.
func (m *Manager) Run(ctx context.Context) error {
	defer utilruntime.HandleCrash()
	logger := klog.FromContext(ctx).WithName(controllerName)

	seeded, err := SeedCache(m.opts.CachePath, m.opts.Seed)
	if err != nil {
		logger.Error(err, "seeding the harness cache", "path", m.opts.CachePath)
	} else if seeded {
		logger.Info("Seeded the harness cache from --harness; the first observed spec.harness replaces it",
			"path", m.opts.CachePath, "harness", m.opts.Seed.String())
	}
	cached, found, err := LoadCache(m.opts.CachePath)
	if err != nil {
		logger.Error(err, "reading the harness cache; falling back to the default", "path", m.opts.CachePath)
	}
	if !found || err != nil {
		cached = DefaultSetting()
	}
	m.mu.Lock()
	m.setting = cached
	m.mu.Unlock()
	logger.Info("Starting the harness plane", "edge", m.opts.EdgeName, "harness", cached.String(),
		"runAs", m.AccountDescription())
	if err := m.Reconcile(ctx); err != nil {
		logger.Error(err, "first harness reconcile")
	}

	if m.hub != nil && m.opts.EdgeGVR.Resource != "" {
		if err := m.watchEdge(ctx, logger); err != nil {
			// A failed watch is not fatal: the cached setting is already
			// applied, and losing the ability to see a change is better than
			// dropping the harnesses the machine was told to run.
			logger.Error(err, "watching this edge for spec.harness changes")
		}
	}

	timer := time.NewTimer(m.nextReconcileDelay())
	defer timer.Stop()
	resetTimer := func(d time.Duration) {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(d)
	}
	for {
		select {
		case <-ctx.Done():
			logger.Info("Shutting down the harness plane; stopping supervised runners")
			m.StopAll()
			return nil
		case <-m.wake:
			resetTimer(m.nextReconcileDelay())
		case <-timer.C:
			if err := m.Reconcile(ctx); err != nil {
				logger.Error(err, "harness reconcile")
			}
			select {
			case <-m.wake:
			default:
			}
			resetTimer(m.nextReconcileDelay())
		}
	}
}

func (m *Manager) hasPendingChildren() bool {
	m.mu.Lock()
	enabled := append([]string(nil), m.enabled...)
	children := make(map[string]*child, len(m.children))
	for name, c := range m.children {
		children[name] = c
	}
	m.mu.Unlock()
	for _, name := range enabled {
		if c, ok := children[name]; ok && c.warming(maxPendingFastRetries) {
			return true
		}
	}
	return false
}

func (m *Manager) nextReconcileDelay() time.Duration {
	if m.hasPendingChildren() {
		return m.opts.PendingRetry
	}
	return m.opts.Resync
}

// watchEdge starts an informer on this agent's OWN edge object. The agent holds
// list/watch on the kind and get on its own name; the field selector keeps the
// list to the one object it cares about.
func (m *Manager) watchEdge(ctx context.Context, logger klog.Logger) error {
	factory := dynamicinformer.NewFilteredDynamicSharedInformerFactory(
		m.hub, m.opts.Resync, metav1.NamespaceAll,
		func(opts *metav1.ListOptions) {
			opts.FieldSelector = "metadata.name=" + m.opts.EdgeName
		},
	)
	informer := factory.ForResource(m.opts.EdgeGVR).Informer()
	handle := func(obj interface{}) {
		setting, folders, ok := edgeConfigFromObject(obj, m.opts.EdgeName)
		if !ok {
			return
		}
		m.ObserveEdge(ctx, setting, folders)
	}
	if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    handle,
		UpdateFunc: func(_, obj interface{}) { handle(obj) },
		// A deleted edge is not an instruction to change anything: the object is
		// gone, the agent is about to lose its identity with it, and stopping
		// the harnesses on a transient cache delete would be wrong.
	}); err != nil {
		return err
	}
	factory.Start(ctx.Done())
	factory.WaitForCacheSync(ctx.Done())
	logger.Info("Watching this edge for spec.harness changes", "resource", m.opts.EdgeGVR.Resource)
	return nil
}

// settingFromObject decodes spec.harness from an edge object. The edge API is
// in a separate module, so only the fields this agent needs are decoded.
func settingFromObject(obj interface{}, edgeName string) (Setting, bool) {
	setting, _, ok := edgeConfigFromObject(obj, edgeName)
	return setting, ok
}

func edgeConfigFromObject(obj interface{}, edgeName string) (Setting, []FolderSpec, bool) {
	accessor, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return Setting{}, nil, false
	}
	var view edgeView
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(accessor.UnstructuredContent(), &view); err != nil {
		klog.Background().Error(err, "decoding this edge's spec.harness", "edge", edgeName)
		return Setting{}, nil, false
	}
	if view.Name != "" && view.Name != edgeName {
		return Setting{}, nil, false
	}
	setting := DefaultSetting()
	if view.Spec.Harness != nil {
		// No spec.harness at all means the API default, which is auto. Treating
		// it as "nothing" would disable every harness on an edge created before
		// the field existed.
		setting = *view.Spec.Harness
	}
	return setting, view.Spec.Folders, true
}

// edgeView is the subset of the edge object the plane reads.
type edgeView struct {
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              struct {
		Harness *Setting     `json:"harness,omitempty"`
		Folders []FolderSpec `json:"folders,omitempty"`
	} `json:"spec,omitempty"`
}

// ObserveEdge applies both spec.harness and spec.folders under one lock and
// triggers at most one reconcile (avoiding double runner restarts on startup).
func (m *Manager) ObserveEdge(ctx context.Context, setting Setting, specs []FolderSpec) {
	logger := klog.FromContext(ctx).WithName(controllerName)
	settingValid := true
	if err := setting.Validate(); err != nil {
		logger.Error(err, "ignoring an unusable spec.harness", "edge", m.opts.EdgeName)
		settingValid = false
	}
	m.mu.Lock()
	harnessChanged := false
	if settingValid {
		harnessChanged = !m.observed || !reflect.DeepEqual(m.setting, setting)
		m.setting = setting
		m.observed = true
	}
	foldersChanged := !m.foldersObserved || !reflect.DeepEqual(m.folderSpecs, specs)
	if foldersChanged {
		m.folderSpecs = append([]FolderSpec(nil), specs...)
		m.foldersObserved = true
	}
	m.mu.Unlock()
	if !harnessChanged && !foldersChanged {
		return
	}
	if harnessChanged {
		logger.Info("Observed spec.harness", "edge", m.opts.EdgeName, "harness", setting.String())
		if err := WriteCache(m.opts.CachePath, setting); err != nil {
			logger.Error(err, "caching the observed harness setting", "path", m.opts.CachePath)
		}
	}
	if foldersChanged {
		logger.Info("Observed spec.folders", "edge", m.opts.EdgeName, "count", len(specs))
	}
	if err := m.Reconcile(ctx); err != nil {
		logger.Error(err, "harness reconcile after edge spec change")
	}
}

// ObserveFolders records the edge's spec.folders and triggers a reconcile when changed.
func (m *Manager) ObserveFolders(ctx context.Context, specs []FolderSpec) {
	m.mu.Lock()
	changed := !m.foldersObserved || !reflect.DeepEqual(m.folderSpecs, specs)
	if changed {
		m.folderSpecs = append([]FolderSpec(nil), specs...)
		m.foldersObserved = true
	}
	m.mu.Unlock()
	if !changed {
		return
	}
	logger := klog.FromContext(ctx).WithName(controllerName)
	logger.Info("Observed spec.folders", "edge", m.opts.EdgeName, "count", len(specs))
	if err := m.Reconcile(ctx); err != nil {
		logger.Error(err, "harness reconcile after a spec.folders change")
	}
}

// Observe applies a setting seen on the edge object and records it on disk.
//
// This is the ONLY way the setting changes after start, and it always persists:
// the cache exists to remember the edge's last word, so an observation that
// disagrees with the flag that seeded it must win, permanently.
func (m *Manager) Observe(ctx context.Context, setting Setting) {
	logger := klog.FromContext(ctx).WithName(controllerName)
	if err := setting.Validate(); err != nil {
		// Keep running what we have: a spec this agent build cannot act on is
		// not a reason to tear down working harnesses.
		logger.Error(err, "ignoring an unusable spec.harness", "edge", m.opts.EdgeName)
		return
	}
	m.mu.Lock()
	changed := !m.observed || !reflect.DeepEqual(m.setting, setting)
	m.setting = setting
	m.observed = true
	m.mu.Unlock()
	if !changed {
		return
	}
	logger.Info("Observed spec.harness", "edge", m.opts.EdgeName, "harness", setting.String())
	if err := WriteCache(m.opts.CachePath, setting); err != nil {
		logger.Error(err, "caching the observed harness setting", "path", m.opts.CachePath)
	}
	if err := m.Reconcile(ctx); err != nil {
		logger.Error(err, "harness reconcile after a spec.harness change")
	}
}

// Setting returns the effective setting.
func (m *Manager) Setting() Setting {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.setting
}

// Reconcile converges the machine on the current setting: it re-runs detection,
// starts what is enabled and installed, stops what is not, and probes what is
// running. It is idempotent and safe to call on every event and every tick.
func (m *Manager) Reconcile(ctx context.Context) error {
	m.reconcileMu.Lock()
	defer m.reconcileMu.Unlock()

	logger := klog.FromContext(ctx).WithName(controllerName)
	m.mu.Lock()
	setting := m.setting
	folderSpecs := append([]FolderSpec(nil), m.folderSpecs...)
	m.mu.Unlock()

	folderStatuses, enrolledFolders := EvaluateFolders(ctx, m.opts.Account, folderSpecs)
	m.mu.Lock()
	m.folderStatuses = folderStatuses
	m.enrolledFolders = enrolledFolders
	m.mu.Unlock()

	// Detection runs on every pass, not once at startup: a harness installed
	// after the machine joined has to become usable without touching the edge.
	// Under mode explicit the resolution ignores it, so a named-but-missing
	// harness survives as an entry to report rather than being dropped.
	detection, blocked := m.opts.Detect()
	wanted := setting.Resolve(detection.Names())

	reasons := map[string][]string{}
	var errs []error

	// Stop first: a harness that is no longer wanted must let go of its port
	// before another one could be offered it.
	m.mu.Lock()
	children := make(map[string]*child, len(m.children))
	for name, c := range m.children {
		children[name] = c
	}
	m.mu.Unlock()
	for name, c := range children {
		if slices.Contains(wanted, name) && detection[name] != "" {
			continue
		}
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
		if err := c.stop(stopCtx); err != nil {
			logger.Error(err, "stopping a runner", "harness", name)
		}
		cancel()
	}

	for _, name := range wanted {
		binary := detection[name]
		if (name == HarnessClaude || name == HarnessCodex) && m.opts.EnsureACP != nil {
			if binary != "" || (setting.mode() == ModeExplicit && blocked[name] == "") {
				acpBin, err := m.opts.EnsureACP(ctx, name)
				if err != nil {
					if binary != "" && acpinstall.IsAdapterBinary(name, binary) {
						logger.Error(err, "managed ACP install failed; keeping accessible preinstalled adapter", "harness", name, "binary", binary)
					} else {
						if c, ok := children[name]; ok {
							stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
							if stopErr := c.stop(stopCtx); stopErr != nil {
								logger.Error(stopErr, "stopping a runner after ACP install failure", "harness", name)
							}
							cancel()
						}
						errs = append(errs, fmt.Errorf("harness %s: %w", name, err))
						reasons[name] = []string{err.Error()}
						continue
					}
				} else {
					binary = acpBin
					detection[name] = acpBin
				}
			}
		}
		if binary == "" {
			if path := blocked[name]; path != "" {
				reasons[name] = []string{m.blockedReason(name, path)}
			} else {
				reasons[name] = []string{fmt.Sprintf("%s is enabled but its executable is not installed on this machine", name)}
			}
			continue
		}
		c, err := m.childFor(name)
		if err != nil {
			errs = append(errs, err)
			reasons[name] = []string{err.Error()}
			continue
		}
		limits := permissionLimits{
			mode:            setting.ResolvePermissionMode(),
			allowedTools:    setting.AllowedTools,
			hostAuth:        setting.HostAuthEnabled(name),
			enrolledFolders: enrolledFolders,
		}
		var skipPorts map[int]bool
		for attempt := 0; attempt <= maxPortReallocAttempts; attempt++ {
			if err := c.ensure(ctx, binary, limits); err != nil {
				errs = append(errs, fmt.Errorf("harness %s: %w", name, err))
				reasons[name] = []string{err.Error()}
				break
			}
			probeErr := c.probe(ctx)
			if probeErr == nil {
				break
			}
			oldPort := c.listenPort()
			if attempt < maxPortReallocAttempts && m.portConflict(c, probeErr) {
				if skipPorts == nil {
					skipPorts = map[int]bool{}
				}
				skipPorts[oldPort] = true
				newPort, allocErr := m.reallocatePort(ctx, name, c, skipPorts)
				if allocErr != nil {
					errs = append(errs, allocErr)
					reasons[name] = []string{allocErr.Error()}
					break
				}
				logger.Info("moved runner off an occupied loopback port", "harness", name, "oldPort", oldPort, "newPort", newPort)
				continue
			}
			reason := probeErr.Error()
			if last := c.lastError(); last != nil {
				reason = last.Error()
			}
			reasons[name] = []string{reason}
			logger.V(2).Info("runner not answering yet", "harness", name, "port", oldPort, "err", reason)
			break
		}
	}

	// Under mode auto a blocked install is not wanted — it was never detected —
	// and would vanish from the status without a word. "Claude Code is right
	// there and the edge says it has nothing" is the one outcome this must not
	// produce, so the reason is published whether or not the harness is wanted.
	for name, path := range blocked {
		if _, reported := reasons[name]; !reported {
			reasons[name] = []string{m.blockedReason(name, path)}
		}
	}

	m.mu.Lock()
	m.detected = detection
	m.enabled = wanted
	m.reasons = reasons
	m.mu.Unlock()

	if m.hasPendingChildren() {
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}

	if len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// blockedReason explains an install the runner account cannot execute and says
// where one would work, in terms of this machine's actual account.
func (m *Manager) blockedReason(name, path string) string {
	account := m.opts.Account
	return fmt.Sprintf("%s is installed at %s, but the runner account (uid %d, gid %d) cannot execute it; install it where that account can reach it, such as /usr/local/bin or %s",
		name, path, account.UID, account.GID, filepath.Join(account.Home, ".local", "bin"))
}

// childFor returns the supervised runner for a harness, creating it (and
// allocating its port) on first use. The port is sticky unless another process
// has taken it while the runner was stopped.
func (m *Manager) childFor(name string) (*child, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.children[name]; ok {
		if !c.supervised() && !m.opts.PortFree(c.listenPort()) {
			port, err := m.allocatePortLocked(name, map[int]bool{c.listenPort(): true})
			if err != nil {
				return nil, err
			}
			c.setPort(port)
		}
		return c, nil
	}
	port, err := m.allocatePortLocked(name, nil)
	if err != nil {
		return nil, err
	}
	c := newChild(name, port, m.cfg)
	m.children[name] = c
	return c, nil
}

// portConflict reports whether a failed probe indicates another process holds
// the runner's loopback port rather than a transient startup or harness error.
func (m *Manager) portConflict(c *child, probeErr error) bool {
	if errors.Is(probeErr, errPortOccupied) {
		return true
	}
	return !c.supervised() && !m.opts.PortFree(c.listenPort())
}

// reallocatePort stops the runner outside m.mu, selects a new free loopback
// port excluding skipPorts, and updates the child's listen port.
func (m *Manager) reallocatePort(ctx context.Context, name string, c *child, skipPorts map[int]bool) (int, error) {
	occupiedPort := c.listenPort()
	stopCtx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	if err := c.stop(stopCtx); err != nil {
		klog.FromContext(ctx).Error(err, "stopping a runner before moving off an occupied port", "harness", name, "port", occupiedPort)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	newPort, err := m.allocatePortLocked(name, skipPorts)
	if err != nil {
		delete(m.ports, name)
		delete(m.children, name)
		return 0, err
	}
	c.setPort(newPort)
	return newPort, nil
}

// allocatePortLocked picks the first free loopback port from BasePort that
// this manager has not already handed out to another harness (and skipping any
// port in skipPorts). Deterministic order (Names) means one machine's claude
// runner lands on 8787 and its codex runner on 8788, which is what makes two
// harnesses on one host work with no configuration.
func (m *Manager) allocatePortLocked(name string, skipPorts map[int]bool) (int, error) {
	taken := map[int]bool{}
	for port, skip := range skipPorts {
		if skip && port > 0 {
			taken[port] = true
		}
	}
	for other, port := range m.ports {
		if other != name {
			taken[port] = true
		}
	}
	for port := m.opts.BasePort; port < m.opts.BasePort+64; port++ {
		if taken[port] || !m.opts.PortFree(port) {
			continue
		}
		m.ports[name] = port
		return port, nil
	}
	return 0, fmt.Errorf("no free loopback port for harness %q in %d..%d", name, m.opts.BasePort, m.opts.BasePort+63)
}

// portFree reports whether a loopback port can be bound right now. A port held
// by something else on the machine is skipped rather than fought over.
func portFree(port int) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// Statuses is what the agent reports on the edge's status.harnesses: one
// entry per harness this build knows, whether or not it is installed or enabled.
// Reporting all of them is the point — "installed but switched off" and "asked
// for but not installed" are both answers an operator needs.
func (m *Manager) Statuses() []HarnessStatus {
	m.mu.Lock()
	detected := m.detected
	enabled := append([]string(nil), m.enabled...)
	reasons := m.reasons
	children := make(map[string]*child, len(m.children))
	for name, c := range m.children {
		children[name] = c
	}
	m.mu.Unlock()

	out := make([]HarnessStatus, 0, len(Names))
	for _, name := range Names {
		status := HarnessStatus{
			Name:     name,
			Detected: detected[name] != "",
			Enabled:  slices.Contains(enabled, name),
			Reasons:  reasons[name],
		}
		if c, ok := children[name]; ok && status.Enabled {
			observed := c.snapshot()
			status.Version = observed.Version
			status.Ready = observed.Ready && c.supervised()
			status.HostAuth = observed.HostAuth
			if status.Ready {
				status.Models = observed.Models
			}
			if !status.Ready && len(status.Reasons) == 0 {
				status.Reasons = observed.Reasons
			}
		}
		out = append(out, status)
	}
	return out
}

// FolderStatuses returns the latest evaluated status for each spec.folders entry,
// and whether spec.folders has been observed at least once from the hub.
func (m *Manager) FolderStatuses() ([]FolderStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.foldersObserved {
		return nil, false
	}
	if len(m.folderStatuses) == 0 {
		return nil, true
	}
	return append([]FolderStatus(nil), m.folderStatuses...), true
}

// Runner returns the loopback port and the bearer of a harness's runner, for
// the tunnel to forward to. The bearer is injected there, which is why no
// caller ever holds it: a token kcp and the add-on never see is a token they
// cannot leak.
//
// A harness that is not enabled, or whose child is not running, gets nothing,
// so a request for it is refused rather than sent to a port someone else may
// have taken.
func (m *Manager) Runner(name string) (int, string, bool) {
	m.mu.Lock()
	enabled := slices.Contains(m.enabled, name)
	c, ok := m.children[name]
	m.mu.Unlock()
	if !enabled || !ok || !c.supervised() {
		return 0, "", false
	}
	token := c.token()
	if token == "" {
		return 0, "", false
	}
	return c.listenPort(), token, true
}

// StopAll stops every supervised runner, keeping all durable state. It uses its
// own context because the agent's is already cancelled by the time shutdown
// runs, and a stop still has to be able to wait out the drain window.
func (m *Manager) StopAll() {
	stopCtx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	m.mu.Lock()
	children := make(map[string]*child, len(m.children))
	for name, c := range m.children {
		children[name] = c
	}
	m.enabled = nil
	m.mu.Unlock()
	for name, c := range children {
		if err := c.stop(stopCtx); err != nil {
			klog.Background().Error(err, "stopping a runner", "harness", name)
		}
	}
}

// AccountDescription is a log-safe description of the runner account.
func (m *Manager) AccountDescription() string {
	if m.opts.Account.Inherited() {
		return "the agent's own account (home " + m.opts.Account.Home + ")"
	}
	return fmt.Sprintf("uid %d gid %d (home %s)", m.opts.Account.UID, m.opts.Account.GID, m.opts.Account.Home)
}
