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
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent/supervisor"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/server"
	"github.com/railgrid/railgrid/pkg/addons/edges/utils/safeio"
)

// tokenBytes is the size of the generated runner bearer token. 32 bytes of
// crypto/rand, hex-encoded, is 64 characters — well inside the runner's 4096
// character limit and far beyond guessing.
const tokenBytes = 32

// InheritUID marks an account as "the agent's own", for a non-root agent that
// launches the child as itself. Re-exported so callers do not have to import
// the supervisor package just to say so.
const InheritUID = supervisor.InheritUID

// identifierPattern mirrors pkg/runner's unexported identifierPattern. The
// runner rejects a bad ID at load time; rejecting it here turns a crash loop
// into a readable reason on the harness status.
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// errPortOccupied indicates that another process on the host holds the
// runner's assigned loopback port (either another runner answered HTTP 401
// to our bearer token, or our child exited while the port remains bound).
var errPortOccupied = errors.New("loopback port is occupied by another process")

// RunAsAccount is the local account the supervised runner runs as.
type RunAsAccount struct {
	// Home is the account's home directory; runner state lives under it.
	Home string
	// UID/GID are the account's ids, or InheritUID when the agent is already
	// non-root and the child runs as the agent's own account.
	UID int
	GID int
}

// Inherited reports whether the child runs as the agent's own account.
func (a RunAsAccount) Inherited() bool { return a.UID < 0 }

// chown returns the uid/gid to stamp on files, or (0, 0) meaning "leave
// ownership alone" when the agent already IS the account.
func (a RunAsAccount) chown() (int, int) {
	if a.Inherited() {
		return 0, 0
	}
	return a.UID, a.GID
}

// childConfig is what every supervised runner shares. One value per Manager.
type childConfig struct {
	EdgeName       string
	StateRoot      string
	Executable     string
	Account        RunAsAccount
	HubCA          []byte
	ProbeDeadline  time.Duration
	ProbeTimeout   time.Duration
	InitialBackoff time.Duration
	HTTPClient     *http.Client
	PortFree       func(port int) bool
}

// child supervises one `railgrid-agent runner --harness <name>` process.
type child struct {
	harness string
	port    int
	cfg     childConfig

	mu sync.Mutex
	// bearer is generated once, on the first reconcile that starts this
	// harness, and never rotated afterwards: rotating it on a re-reconcile
	// would break an in-flight attempt for no reason.
	bearer string
	sup    *supervisor.Supervisor
	// hash covers everything whose change requires a restart: the arguments and
	// the rendered enrollment. No credential goes into it because no credential
	// is on this host.
	hash string
	// observed is the last capabilities probe. It is what the heartbeat and the
	// tunnel report, so a probe that fails clears readiness rather
	// than leaving a stale "ready".
	observed                 observation
	consecutiveProbeFailures int
	// permissionMode and allowedTools are the machine's ceiling as of the last
	// reconcile. They are on the child rather than in childConfig because
	// spec.harness can change them while the machine runs, and the restart hash
	// covers them so a change actually takes effect.
	permissionMode  string
	allowedTools    []string
	hostAuth        bool
	enrolledFolders []server.EnrolledFolder
}

// permissionLimits is the machine's ceiling, passed to each reconcile.
type permissionLimits struct {
	mode            string
	allowedTools    []string
	hostAuth        bool
	enrolledFolders []server.EnrolledFolder
}

// observation is the readable part of a capabilities response.
type observation struct {
	Probed   bool
	Version  string
	Ready    bool
	HostAuth string
	Reasons  []string
	Models   []HarnessModel
}

func newChild(harnessName string, port int, cfg childConfig) *child {
	return &child{harness: harnessName, port: port, cfg: cfg}
}

func (c *child) listenPort() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.port
}

func (c *child) setPort(port int) {
	c.mu.Lock()
	c.port = port
	c.mu.Unlock()
}

// stateDir is <state root>/<harness>. Everything this harness owns lives under
// it, and nothing outside it is ever written.
func (c *child) stateDir() string {
	return filepath.Join(c.cfg.StateRoot, c.harness)
}

func (c *child) tokenPath() string   { return filepath.Join(c.stateDir(), "token") }
func (c *child) configPath() string  { return filepath.Join(c.stateDir(), "runner.json") }
func (c *child) runnerState() string { return filepath.Join(c.stateDir(), "state") }
func (c *child) logPath() string     { return filepath.Join(c.stateDir(), "runner.log") }
func (c *child) hubCAPath() string   { return filepath.Join(c.stateDir(), "hub-ca.crt") }

// runnerID is the identity the runner advertises: "<edge>-<harness>" is unique
// per tenant workspace and readable in a capabilities response.
func (c *child) runnerID() string { return c.cfg.EdgeName + "-" + c.harness }

// ensure converges the host and (re)starts the child. Ordering matters: state
// directories, then the token, then the enrollment, and only then the process —
// a runner must never come up before the files it loads at startup exist.
//
// binary is the detected executable, or empty when the harness is enabled but
// not installed; the caller refuses that case before calling ensure.
func (c *child) ensure(ctx context.Context, binary string, limits permissionLimits) error {
	c.permissionMode, c.allowedTools, c.hostAuth, c.enrolledFolders = limits.mode, limits.allowedTools, limits.hostAuth, limits.enrolledFolders
	uid, gid := c.cfg.Account.chown()
	for _, dir := range []string{c.stateDir(), c.runnerState()} {
		if err := safeio.EnsureDir(dir, 0700, uid, gid); err != nil {
			return fmt.Errorf("preparing %s: %w", dir, err)
		}
	}
	if err := c.ensureToken(uid, gid); err != nil {
		return fmt.Errorf("preparing the runner token: %w", err)
	}
	config, err := c.renderConfig()
	if err != nil {
		return err
	}
	if err := safeio.WriteFile(c.configPath(), config, 0600, uid, gid); err != nil {
		return fmt.Errorf("writing runner.json: %w", err)
	}
	if len(c.cfg.HubCA) > 0 {
		if err := safeio.WriteFile(c.hubCAPath(), c.cfg.HubCA, 0600, uid, gid); err != nil {
			return fmt.Errorf("writing the hub's CA: %w", err)
		}
	}
	// enrolledFolders is written atomically to runner.json above and
	// hot-reloaded by the runner process, so exclude it from the supervisor
	// restart hash to avoid bouncing active runners on spec.folders changes.
	supervisorConfig, err := c.renderConfigBytes(false)
	if err != nil {
		return err
	}
	return c.ensureSupervisor(ctx, c.childArgs(binary), supervisorConfig)
}

// childEnv builds the runner's host workstation environment via
// supervisor.HostEnv: it inherits the host user's ambient environment while
// stripping Railgrid's internal secrets, credentials, and agent state
// kubeconfigs so harness turns cannot impersonate railgrid-agent.
//
// It also carries the CA the agent verifies kcp with, when its credential
// brought one. A harness is handed MCP servers at kcp's address (the agents
// add-on's own) and connects to them itself, so with a CA no system pool knows
// it would refuse every one of them. Claude Code reads NODE_EXTRA_CA_CERTS,
// which adds to the system pool rather than replacing it.
func (c *child) childEnv() []string {
	overrideHome := ""
	if !c.cfg.Account.Inherited() {
		overrideHome = c.cfg.Account.Home
	}
	env := supervisor.HostEnv(os.Environ(), overrideHome, c.cfg.StateRoot, filepath.Dir(c.cfg.StateRoot))
	if c.cfg.Account.Inherited() {
		hasHome := false
		for i, item := range env {
			if strings.HasPrefix(item, "HOME=") {
				if strings.TrimPrefix(item, "HOME=") == "/" {
					env[i] = "HOME=" + c.cfg.Account.Home
				}
				hasHome = true
				break
			}
		}
		if !hasHome {
			env = append(env, "HOME="+c.cfg.Account.Home)
		}
	}
	if c.harness == HarnessCodex {
		uid, gid := c.cfg.Account.chown()
		if c.cfg.Account.Inherited() {
			uid, gid = os.Geteuid(), os.Getegid()
		}
		if nodeBin := harness.ResolveBinary("node"); nodeBin != "node" && accessibleBy(nodeBin, uid, gid) {
			nodeDir := filepath.Dir(nodeBin)
			for i, item := range env {
				if strings.HasPrefix(item, "PATH=") {
					cur := strings.TrimPrefix(item, "PATH=")
					if !strings.Contains(string(os.PathListSeparator)+cur+string(os.PathListSeparator), string(os.PathListSeparator)+nodeDir+string(os.PathListSeparator)) {
						env[i] = "PATH=" + cur + string(os.PathListSeparator) + nodeDir
					}
					break
				}
			}
		}
	}
	if len(c.cfg.HubCA) > 0 {
		filtered := make([]string, 0, len(env)+1)
		for _, item := range env {
			if strings.HasPrefix(strings.ToUpper(item), "NODE_EXTRA_CA_CERTS=") {
				continue
			}
			filtered = append(filtered, item)
		}
		env = append(filtered, "NODE_EXTRA_CA_CERTS="+c.hubCAPath())
	}
	return env
}

// stop terminates the child and keeps everything on disk. The token, the
// enrollment, the runner's state and its clones all survive,
// so switching a harness off and on again resumes the same sessions instead of
// destroying a developer's work.
func (c *child) stop(ctx context.Context) error {
	c.mu.Lock()
	sup := c.sup
	c.sup = nil
	c.hash = ""
	c.observed = observation{}
	c.consecutiveProbeFailures = 0
	c.mu.Unlock()
	if sup == nil {
		return nil
	}
	// The supervisor signals the child's whole process GROUP with SIGTERM and
	// waits out its grace period before escalating, which is the same graceful
	// drain an agent upgrade gives it: the runner persists its receipt and
	// parks the attempt rather than losing it.
	return sup.Stop(ctx)
}

// ensureToken generates the bearer exactly once and remembers it for the
// tunnel, which injects it so the token never leaves this host.
func (c *child) ensureToken(uid, gid int) error {
	existing, err := os.ReadFile(c.tokenPath()) //nolint:gosec // inside the runner's own 0700 state directory
	if err == nil {
		if token := strings.TrimSpace(string(existing)); token != "" {
			c.mu.Lock()
			c.bearer = token
			c.mu.Unlock()
			return nil
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	token := hex.EncodeToString(raw)
	if err := safeio.WriteFile(c.tokenPath(), []byte(token+"\n"), 0600, uid, gid); err != nil {
		return err
	}
	c.mu.Lock()
	c.bearer = token
	c.mu.Unlock()
	return nil
}

// token returns the bearer, or "" before the first successful ensure.
func (c *child) token() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bearer
}

// renderConfig turns the harness selection into the runner's JSON enrollment.
// The listener is pinned to loopback here, and this is the only place the
// address is constructed: a runner that bound anything else would be reachable
// without the tunnel's authorization.
func (c *child) renderConfig() ([]byte, error) {
	return c.renderConfigBytes(true)
}

func (c *child) renderConfigBytes(includeFolders bool) ([]byte, error) {
	id := c.runnerID()
	if !identifierPattern.MatchString(id) {
		return nil, fmt.Errorf("runner ID %q (edge name + harness) is not a valid runner identifier", id)
	}
	cfg := server.Config{
		ProtocolVersion: runner.ProtocolVersion,
		RunnerID:        id,
		Listen:          net.JoinHostPort("127.0.0.1", strconv.Itoa(c.listenPort())),
		StateDir:        c.runnerState(),
		TokenFile:       c.tokenPath(),
		// What this machine has, detected rather than declared: nobody writes
		// a supervised runner's config, and a caller matching a job to a
		// machine reads these (see knownToolchains).
		Toolchains: detectToolchains(),
		// No repositories: the caller names a clone URL with each attempt and
		// the runner keeps its own clone under its state directory, so nothing
		// has to be staged on this host.
	}
	if includeFolders {
		cfg.EnrolledFolders = append([]server.EnrolledFolder(nil), c.enrolledFolders...)
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// childArgs is the `railgrid-agent runner` command line. Paths are passed
// explicitly rather than relying on the runner's defaults so this package owns
// every location it touches, and the detected executable is passed so the child
// launches the same binary detection found — it must not depend on the service
// account's PATH agreeing with the agent's.
//
// There is deliberately no credential flag: the caller sends its own harness
// credential with each attempt.
func (c *child) childArgs(binary string) []string {
	args := []string{
		"runner",
		"--config", c.configPath(),
		"--state-dir", c.runnerState(),
		"--token-file", c.tokenPath(),
		"--harness", c.harness,
	}
	switch c.harness {
	case HarnessClaude:
		if binary != "" {
			args = append(args, "--claude-acp-binary", binary)
		}
		// The machine's ceiling. Without these the runner took the adapter's
		// default and denied anything that would prompt, with no way to ask —
		// which read, to whoever was using the agent, as "web access is blocked
		// in this session".
		args = append(args, "--claude-permission-mode", c.permissionMode)
		for _, tool := range c.allowedTools {
			if tool = strings.TrimSpace(tool); tool != "" {
				args = append(args, "--claude-allowed-tool", tool)
			}
		}
		args = append(args, fmt.Sprintf("--claude-host-auth=%t", c.hostAuth))
	case HarnessCodex:
		if binary != "" {
			args = append(args, "--codex-acp-binary", binary)
		}
		args = append(args, "--codex-permission-mode", c.permissionMode)
		args = append(args, fmt.Sprintf("--codex-host-auth=%t", c.hostAuth))
	case HarnessAntigravity:
		if binary != "" {
			args = append(args, "--antigravity-binary", binary)
		}
		args = append(args, "--antigravity-permission-mode", c.permissionMode)
		for _, tool := range c.allowedTools {
			if tool = strings.TrimSpace(tool); tool != "" {
				args = append(args, "--antigravity-allowed-tool", tool)
			}
		}
		args = append(args, fmt.Sprintf("--antigravity-host-auth=%t", c.hostAuth))
	}
	return args
}

// ensureSupervisor (re)starts the child when the arguments or the enrollment
// changed, and is otherwise a no-op, so a reconcile every 60 seconds does not
// bounce a working runner.
func (c *child) ensureSupervisor(ctx context.Context, args []string, config []byte) error {
	sum := sha256.New()
	for _, a := range args {
		sum.Write([]byte(a))
		sum.Write([]byte{0})
	}
	sum.Write(config)
	sum.Write(c.cfg.HubCA)
	hash := hex.EncodeToString(sum.Sum(nil))

	c.mu.Lock()
	unchanged := c.sup != nil && c.hash == hash
	current := c.sup
	c.mu.Unlock()
	if unchanged {
		current.Start(ctx) // no-op when already running; restarts nothing
		return nil
	}
	if current != nil {
		if err := current.Stop(ctx); err != nil {
			klog.FromContext(ctx).Error(err, "stopping a runner before restart", "harness", c.harness)
		}
	} else {
		// First child of this agent process: whatever holds the runner's state
		// lock now is a runner a previous agent left behind, and it would keep
		// the port with a stale build and configuration while this agent's own
		// child crash-loops on the lock.
		lockPath := filepath.Join(c.runnerState(), "runner.lock")
		if pid, err := supervisor.ReclaimStaleHolder(lockPath, supervisor.DefaultStopGrace); err != nil {
			klog.FromContext(ctx).Error(err, "reclaiming the runner state lock", "harness", c.harness)
		} else if pid != 0 {
			klog.FromContext(ctx).Info("terminated a runner left behind by a previous agent", "harness", c.harness, "pid", pid)
		}
	}

	sup, err := supervisor.New(supervisor.Config{
		Name:           "runner/" + c.harness,
		Executable:     c.cfg.Executable,
		Args:           args,
		Dir:            c.stateDir(),
		Env:            c.childEnv(),
		UID:            c.cfg.Account.UID,
		GID:            c.cfg.Account.GID,
		LogPath:        c.logPath(),
		InitialBackoff: c.cfg.InitialBackoff,
	})
	if err != nil {
		return err
	}
	sup.Start(ctx)

	c.mu.Lock()
	c.sup = sup
	c.hash = hash
	c.observed = observation{}
	c.consecutiveProbeFailures = 0
	c.mu.Unlock()
	return nil
}

// supervised reports whether this agent has a child for the harness that is
// running, or has not yet had its first chance to start. A child that started
// and exited (a crash loop on the state lock, say) is neither, and must not be
// advertised as a service.
func (c *child) supervised() bool {
	c.mu.Lock()
	sup := c.sup
	c.mu.Unlock()
	if sup == nil {
		return false
	}
	snap := sup.Snapshot()
	return snap.Alive || (snap.Starts == 0 && snap.LastError == nil)
}

// lastError is the most recent child failure, for a reason on the status.
func (c *child) lastError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sup == nil {
		return nil
	}
	return c.sup.LastError()
}

// snapshot returns the last probe result.
func (c *child) snapshot() observation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.observed
}

// warming reports whether a supervised child has not yet answered a
// capabilities probe and is still within its fast-retry budget. A child that
// already answered (even with Ready=false) or has exhausted its fast-retry
// budget falls back to the normal Resync interval.
func (c *child) warming(maxFastRetries int) bool {
	if !c.supervised() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.observed.Probed {
		return false
	}
	return c.consecutiveProbeFailures > 0 && c.consecutiveProbeFailures <= maxFastRetries
}

// probe asks the loopback runner for its capabilities with the same bearer the
// tunnel injects, and records what it said. Readiness is a live protocol
// answer, not merely a live process: a runner that is up but not serving
// runner/v1 is not a harness anyone can use.
func (c *child) probe(ctx context.Context) error {
	port := c.listenPort()
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/runner/v1/capabilities"
	token := c.token()
	deadline := time.Now().Add(c.cfg.ProbeDeadline)
	var lastErr error
	for {
		observed, err := c.probeOnce(ctx, url, token)
		if err == nil {
			c.mu.Lock()
			c.observed = observed
			c.consecutiveProbeFailures = 0
			c.mu.Unlock()
			return nil
		}
		lastErr = err
		if errors.Is(err, errPortOccupied) {
			c.mu.Lock()
			c.observed = observation{}
			c.consecutiveProbeFailures++
			c.mu.Unlock()
			return lastErr
		}
		if !c.supervised() && c.cfg.PortFree != nil && !c.cfg.PortFree(port) {
			c.mu.Lock()
			c.observed = observation{}
			c.consecutiveProbeFailures++
			c.mu.Unlock()
			return fmt.Errorf("%w: %w", lastErr, errPortOccupied)
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			c.mu.Lock()
			c.observed = observation{}
			c.consecutiveProbeFailures++
			c.mu.Unlock()
			return lastErr
		}
		select {
		case <-ctx.Done():
			c.mu.Lock()
			c.observed = observation{}
			c.consecutiveProbeFailures++
			c.mu.Unlock()
			return lastErr
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (c *child) probeOnce(ctx context.Context, url, token string) (observation, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.cfg.ProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return observation{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.cfg.HTTPClient.Do(req)
	if err != nil {
		return observation{}, err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode == http.StatusUnauthorized {
		return observation{}, fmt.Errorf("capabilities probe returned HTTP %d: %w", resp.StatusCode, errPortOccupied)
	}
	if resp.StatusCode != http.StatusOK {
		return observation{}, fmt.Errorf("capabilities probe returned HTTP %d", resp.StatusCode)
	}
	var caps capabilitiesResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxCapabilitiesBytes)).Decode(&caps); err != nil {
		return observation{}, fmt.Errorf("decoding capabilities: %w", err)
	}
	if caps.ProtocolVersion != runner.ProtocolVersion {
		return observation{}, fmt.Errorf("capabilities reported protocol %q, want %q", caps.ProtocolVersion, runner.ProtocolVersion)
	}
	// One runner process serves one harness — this child was launched with
	// --harness <name> — so the single entry is ours. It is deliberately not
	// matched by name: the capability carries the HARNESS's own name
	// ("claude-code"), while spec.harness and this package select it by
	// ("claude"), and requiring the two to be equal would report every Claude
	// Code runner as never ready.
	if len(caps.Harnesses) == 0 {
		return observation{}, fmt.Errorf("runner %s advertises no harness", c.runnerID())
	}
	h := caps.Harnesses[0]
	return observation{
		Probed:   true,
		Version:  truncateField(h.Version),
		Ready:    h.Ready,
		HostAuth: truncateField(h.HostAuth),
		Reasons:  truncateReasons(h.Reasons),
		Models:   truncateModels(h.Models),
	}, nil
}

// capabilitiesResponse is the subset of the runner's capabilities document the
// health probe reads.
type capabilitiesResponse struct {
	ProtocolVersion string                `json:"protocolVersion"`
	Version         string                `json:"version"`
	RunnerID        string                `json:"runnerID"`
	Harnesses       []harnessCapabilities `json:"harnesses"`
}

// harnessCapabilities mirrors runner.HarnessCapability.
type harnessCapabilities struct {
	Name     string         `json:"name"`
	Version  string         `json:"version"`
	Ready    bool           `json:"ready"`
	HostAuth string         `json:"hostAuth,omitempty"`
	Reasons  []string       `json:"reasons,omitempty"`
	Models   []HarnessModel `json:"models,omitempty"`
}

// maxCapabilitiesBytes bounds the probe response. The runner is our own
// process, but it is still a network peer.
const maxCapabilitiesBytes = 1 << 20

// maxHarnessReasons / maxHarnessField match the edge API's caps on
// status.harnesses, so a long reason is trimmed here rather than rejected by
// admission on every heartbeat.
const (
	maxHarnessReasons     = 16
	maxHarnessField       = 64
	maxReasonBytes        = 2048
	maxHarnessModels      = 64
	maxHarnessModelID     = 253
	maxHarnessDisplayName = 128
	maxHarnessEfforts     = 16
	maxHarnessEffortBytes = 32
)

func truncateTo(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

func truncateField(value string) string {
	return truncateTo(value, maxHarnessField)
}

func truncateModels(models []HarnessModel) []HarnessModel {
	if len(models) == 0 {
		return nil
	}
	if len(models) > maxHarnessModels {
		models = models[:maxHarnessModels]
	}
	out := make([]HarnessModel, 0, len(models))
	for _, m := range models {
		id := truncateTo(strings.TrimSpace(m.ID), maxHarnessModelID)
		if id == "" {
			continue
		}
		efforts := m.ReasoningEfforts
		if len(efforts) > maxHarnessEfforts {
			efforts = efforts[:maxHarnessEfforts]
		}
		var cleanEfforts []string
		for _, e := range efforts {
			if clean := truncateTo(strings.TrimSpace(e), maxHarnessEffortBytes); clean != "" {
				cleanEfforts = append(cleanEfforts, clean)
			}
		}
		out = append(out, HarnessModel{
			ID:                     id,
			DisplayName:            truncateTo(strings.TrimSpace(m.DisplayName), maxHarnessDisplayName),
			ReasoningEfforts:       cleanEfforts,
			DefaultReasoningEffort: truncateTo(strings.TrimSpace(m.DefaultReasoningEffort), maxHarnessEffortBytes),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func truncateReasons(reasons []string) []string {
	if len(reasons) > maxHarnessReasons {
		reasons = reasons[:maxHarnessReasons]
	}
	out := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		if len(reason) > maxReasonBytes {
			reason = reason[:maxReasonBytes]
		}
		out = append(out, reason)
	}
	return out
}
