//go:build linux

/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

// Command railgrid-dev-agent provides four capability-separated modes for
// development components. Default mode is the trusted coordinator: it serves
// authenticated public control on :7070 and execution sessions on :7071,
// owns workspace sync serialization, and stores durable records only beneath
// RAILGRID_DEV_STATE_DIR. --runtime-supervisor is the unprivileged app-container
// process supervisor. --executor is an unprivileged stateless direct-argv
// executor. The two internal modes bind loopback-only narrow APIs and receive
// neither the public control token nor coordinator state.
//
// The public control contract remains:
//
//	GET  /healthz  liveness; no auth.
//	GET  /readyz   coordinator readiness; no auth.
//	POST /sync     write/delete workspace files; restart: ""|"auto"|"always".
//	               File entries carry encoding "utf-8" (default) or "base64".
//	POST /restart  stop + start the dev process.
//	POST /env      set non-secret env for the dev process; optional restart.
//	GET  /logs     current dev-process attempt output (text/plain).
//	GET  /status   current child-process and declared-port readiness (JSON),
//	               plus syncEncodings, the /sync encodings this agent decodes.
//
// Every endpoint except /healthz and /readyz requires X-Sandbox-Control-Token (constant-
// time compared against RAILGRID_DEV_CONTROL_TOKEN, read once then cleared).
// File writes are confined to the workdir via os.Root.
//
// Invoked as `railgrid-dev-agent --install <dir>` it copies its own executable
// into <dir> and exits — the init-container injection mode, which is what
// lets the dev image stay a plain toolchain image with nothing railgrid-specific
// baked in.
// Invoked as `railgrid-dev-agent --healthcheck <address>` it performs a
// container-local TCP health check and exits. This mode is used by the
// runtime-supervisor and executor Kubernetes exec probes; it intentionally
// does not load the coordinator configuration or expose a shell.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	defaultControlAddr      = ":7070"
	defaultExecAddr         = ":7071"
	defaultRuntimeAddr      = "127.0.0.1:7072"
	defaultExecutorAddr     = "127.0.0.1:7073"
	runtimeOperationTimeout = 5 * time.Minute
	controlTokenHeader      = "X-Sandbox-Control-Token"
	agentBinaryName         = "railgrid-dev-agent"

	previewBridgePluginName = "preview-bridge-plugin.mjs"
	previewBridgeConfigName = "preview-bridge-config.json"
	previewBridgeOriginsEnv = "RAILGRID_PREVIEW_BRIDGE_PORTAL_ORIGINS"
	previewBridgeMaxOrigins = 8
	workspaceManifestName   = ".railgrid-workspace-manifest.json"
)

//go:embed preview-bridge-plugin.mjs
var previewBridgePlugin []byte

// reloadRule mirrors TemplateDevelopmentReloadRule: changed-path globs that
// require a command before the process restarts.
type reloadRule struct {
	Paths   []string `json:"paths"`
	Command string   `json:"command"`
}

type agentConfig struct {
	WorkDir              string
	StartCommand         string
	Port                 string
	Component            string // RAILGRID_COMPONENT; only the executor exposes it to commands
	ControlToken         string
	RuntimeToken         string
	ReloadStrategy       string // "process" (default) | "container"
	ReloadRules          []reloadRule
	AllowInsecureControl bool
	StateDir             string
	RuntimeURL           string
	ExecutorURL          string
}

func main() {
	if len(os.Args) >= 2 && os.Args[1] == execWorkerArg {
		if err := runExecWorker(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) >= 3 && os.Args[1] == "--install" {
		if err := installSelf(os.Args[2]); err != nil {
			log.Fatalf("install: %v", err)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "--healthcheck" {
		if len(os.Args) != 3 {
			log.Printf("healthcheck: one address is required")
			os.Exit(1)
		}
		if err := runHealthcheck(os.Args[2]); err != nil {
			log.Printf("healthcheck %s: %v", os.Args[2], err)
			os.Exit(1)
		}
		return
	}
	cfg, err := configFromEnv()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if len(os.Args) >= 2 && os.Args[1] == "--runtime-supervisor" {
		cfg.ControlToken = ""
		cfg.StateDir = ""
		if err := runRuntimeSupervisor(ctx, cfg); err != nil {
			log.Fatalf("runtime supervisor: %v", err)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "--executor" {
		cfg.ControlToken = ""
		cfg.RuntimeToken = ""
		cfg.StateDir = ""
		cfg.StartCommand = ""
		cfg.ReloadRules = nil
		if err := runStatelessExecutor(ctx, cfg); err != nil {
			log.Fatalf("stateless executor: %v", err)
		}
		return
	}
	if err := runCoordinator(ctx, cfg); err != nil {
		log.Fatalf("coordinator: %v", err)
	}
}

const healthcheckTimeout = time.Second

// runHealthcheck verifies that an internal control listener is accepting TCP
// connections from the current container. Callers provide a fixed loopback
// address from the generated development deployment; no HTTP client, shell,
// or pod-network address is involved.
func runHealthcheck(address string) error {
	address = strings.TrimSpace(address)
	if address == "" {
		return errors.New("address is required")
	}
	conn, err := net.DialTimeout("tcp", address, healthcheckTimeout)
	if err != nil {
		return err
	}
	return conn.Close()
}

func runRuntimeSupervisor(ctx context.Context, cfg *agentConfig) error {
	logs := newRingLog(500)
	supervisor := newSupervisor(ctx, cfg, logs)
	startInitialProcess(ctx, cfg, supervisor, logs)
	srv := &http.Server{Addr: defaultRuntimeAddr, Handler: newRuntimeSupervisorServer(supervisor, logs, nil), ReadHeaderTimeout: 10 * time.Second}
	return serveUntilDone(ctx, srv, func() { _ = supervisor.stop() })
}

// waitingForFirstSyncLine is what the process's logs say while a fresh
// workspace waits for its source.
const waitingForFirstSyncLine = "[railgrid] waiting for the first workspace sync before starting"

// startInitialProcess starts the configured process when the runtime
// supervisor comes up, unless the workspace waits for its first sync. A
// waiting process stays configured and not running, so the first sync
// (Restart "auto") starts it.
func startInitialProcess(ctx context.Context, cfg *agentConfig, supervisor *supervisor, logs *ringLog) {
	if strings.TrimSpace(cfg.StartCommand) == "" {
		return
	}
	start, err := shouldStartBeforeFirstSync(cfg.WorkDir)
	if err != nil {
		log.Printf("inspecting the workspace before the first start: %v; starting anyway", err)
		start = true
	}
	if !start {
		log.Print(waitingForFirstSyncLine)
		logs.append(waitingForFirstSyncLine)
		return
	}
	if err := supervisor.start(ctx); err != nil {
		log.Printf("initial process start failed: %v", err)
	}
}

// shouldStartBeforeFirstSync reports whether the process starts before the
// platform has synced the workspace. A fresh sandbox's workspace is empty
// until then and its start command can only fail; a workspace that was
// synced, or that has source of its own (baked into the image), starts at
// once. Dotfiles and lost+found do not count as source.
func shouldStartBeforeFirstSync(workdir string) (bool, error) {
	root, err := openWorkspaceRoot(workdir)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	if _, found, err := readWorkspaceManifest(root); found || err != nil {
		// An unreadable manifest is still the trace of a sync.
		return true, nil
	}
	dir, err := root.Open(".")
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return false, err
	}
	for _, name := range names {
		if !strings.HasPrefix(name, ".") && name != "lost+found" {
			return true, nil
		}
	}
	return false, nil
}

func runStatelessExecutor(ctx context.Context, cfg *agentConfig) error {
	executor := &statelessExecutor{
		workspace: cfg.WorkDir,
		env:       execContext{Port: cfg.Port, Component: cfg.Component, Toolchain: toolchainEnvironment(os.Environ())},
		startExec: startPersistentExecHelper,
		exit:      os.Exit,
	}
	srv := &http.Server{Addr: defaultExecutorAddr, Handler: executor, ReadHeaderTimeout: 10 * time.Second}
	return serveUntilDone(ctx, srv, nil)
}

func runCoordinator(ctx context.Context, cfg *agentConfig) error {
	if strings.TrimSpace(cfg.StateDir) == "" {
		return errors.New("RAILGRID_DEV_STATE_DIR is required in coordinator mode")
	}
	mutationMu := &sync.Mutex{}
	runtime := &httpRuntimeClient{baseURL: cfg.RuntimeURL, token: cfg.RuntimeToken, client: &http.Client{Timeout: runtimeOperationTimeout}}
	control := newCoordinatorServer(cfg, runtime, mutationMu)
	if persisted, found, loadErr := readCoordinatorRuntimeConfig(cfg.StateDir); loadErr != nil {
		log.Printf("ignoring invalid coordinator runtime config: %v", loadErr)
	} else if found {
		control.setRuntimeConfigLocked(persisted)
		control.setRuntimeConfigPersisted(true)
	}
	go startRuntimeConfigReconciler(ctx, control, runtime, mutationMu)
	execCoordinator, err := newExecCoordinator(cfg.WorkDir, cfg.StateDir, cfg.ControlToken,
		&httpExecDispatcher{url: strings.TrimRight(cfg.ExecutorURL, "/") + "/internal/exec", client: &http.Client{}}, mutationMu)
	if err != nil {
		return err
	}
	execCoordinator.getRuntimeConfig = control.getRuntimeConfig
	controlSrv := &http.Server{Addr: defaultControlAddr, Handler: control, ReadHeaderTimeout: 10 * time.Second}
	execSrv := &http.Server{Addr: defaultExecAddr, Handler: execCoordinator, ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 2)
	for _, srv := range []*http.Server{controlSrv, execSrv} {
		go func(server *http.Server) {
			err := server.ListenAndServe()
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			errCh <- err
		}(srv)
	}
	var serveErr error
	select {
	case <-ctx.Done():
	case err := <-errCh:
		serveErr = err
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = controlSrv.Shutdown(shutdown)
	_ = execSrv.Shutdown(shutdown)
	return serveErr
}

func serveUntilDone(ctx context.Context, srv *http.Server, cleanup func()) error {
	errCh := make(chan error, 1)
	go func() {
		err := srv.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()
	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil {
			return err
		}
	}
	if cleanup != nil {
		cleanup()
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// installSelf atomically installs the agent executable, the platform-owned
// preview-bridge Vite plugin, and its optional portal-origin allowlist into dir,
// the shared emptyDir the dev container mounts at /railgrid/bin. Plain copies are
// used because the injector image may be scratch. Application dependencies are
// deliberately not projected here: generated applications install their
// declared package aliases through the component toolchain.
//
// Missing or invalid origin configuration disables the optional browser
// bridge without blocking the application. Any stale configuration is removed
// so an old origin cannot be trusted accidentally after a bad rollout.
func installSelf(dir string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate own executable: %w", err)
	}
	src, err := os.Open(self)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := atomicInstall(dir, agentBinaryName, 0o755, src); err != nil {
		return fmt.Errorf("install agent: %w", err)
	}
	if err := atomicInstall(dir, previewBridgePluginName, 0o644, bytes.NewReader(previewBridgePlugin)); err != nil {
		return fmt.Errorf("install preview bridge plugin: %w", err)
	}

	configPath := filepath.Join(dir, previewBridgeConfigName)
	rawOrigins := strings.TrimSpace(os.Getenv(previewBridgeOriginsEnv))
	if rawOrigins == "" {
		if err := os.Remove(configPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove stale preview bridge configuration: %w", err)
		}
		log.Printf("preview bridge disabled: %s is unset", previewBridgeOriginsEnv)
	} else if config, err := previewBridgeConfig(rawOrigins); err != nil {
		if removeErr := os.Remove(configPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return fmt.Errorf("remove stale preview bridge configuration after invalid configuration: %w", removeErr)
		}
		log.Printf("preview bridge disabled: invalid %s: %v", previewBridgeOriginsEnv, err)
	} else if err := atomicInstall(dir, previewBridgeConfigName, 0o644, bytes.NewReader(config)); err != nil {
		return fmt.Errorf("install preview bridge configuration: %w", err)
	}

	if dirHandle, err := os.Open(dir); err == nil {
		_ = dirHandle.Sync()
		_ = dirHandle.Close()
	}
	log.Printf("installed %s and %s", filepath.Join(dir, agentBinaryName), filepath.Join(dir, previewBridgePluginName))
	return nil
}

func atomicInstall(dir, name string, mode os.FileMode, src io.Reader) (retErr error) {
	target := filepath.Join(dir, name)
	tmp, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		if retErr != nil {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if _, err := io.Copy(tmp, src); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	return nil
}

// previewBridgeConfig turns the comma-separated portal origin allowlist into
// the plugin's JSON configuration. Every entry must be an exact http(s)
// origin: the bridge compares it byte-for-byte with the browser-stamped
// MessageEvent.origin and uses it as the postMessage targetOrigin.
func previewBridgeConfig(raw string) ([]byte, error) {
	seen := map[string]bool{}
	origins := []string{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		origin, err := exactPreviewBridgeOrigin(entry)
		if err != nil {
			return nil, err
		}
		if !seen[origin] {
			seen[origin] = true
			origins = append(origins, origin)
		}
	}
	if len(origins) == 0 || len(origins) > previewBridgeMaxOrigins {
		return nil, fmt.Errorf("want 1-%d portal origins, got %d", previewBridgeMaxOrigins, len(origins))
	}
	return json.Marshal(struct {
		PortalOrigins []string `json:"portalOrigins"`
	}{PortalOrigins: origins})
}

func exactPreviewBridgeOrigin(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
		parsed.User != nil || parsed.Opaque != "" || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Path != "" && parsed.Path != "/") {
		return "", fmt.Errorf("%q must be an http(s) origin without path, query or credentials", raw)
	}
	host := strings.ToLower(parsed.Host)
	// Go's url.Parse and the browser's URL parser disagree on IDN hosts,
	// percent-escapes, unusual host characters, leading-zero ports and IPv6
	// spelling. The Vite plugin re-checks each origin against the browser's
	// canonical form and disables the bridge on a mismatch, so accept only
	// the form both parsers agree on and fail here, in the installer log.
	if !canonicalPreviewBridgeHost.MatchString(host) {
		return "", fmt.Errorf("%q must use an ASCII DNS name or IPv4 address (punycode for IDN) and a port without leading zeros", raw)
	}
	if (parsed.Scheme == "https" && strings.HasSuffix(host, ":443")) || (parsed.Scheme == "http" && strings.HasSuffix(host, ":80")) {
		host = host[:strings.LastIndex(host, ":")]
	}
	return parsed.Scheme + "://" + host, nil
}

// canonicalPreviewBridgeHost matches a lowercase host[:port] already in the
// WHATWG URL canonical form: DNS labels or an IPv4 address, and a port of
// 1-65535 without leading zeros.
var canonicalPreviewBridgeHost = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?$`)

func configFromEnv() (*agentConfig, error) {
	workdir := strings.TrimSpace(os.Getenv("RAILGRID_DEV_WORKDIR"))
	if workdir == "" {
		workdir = "/workspace"
	}
	token := strings.TrimSpace(os.Getenv("RAILGRID_DEV_CONTROL_TOKEN"))
	_ = os.Unsetenv("RAILGRID_DEV_CONTROL_TOKEN")
	runtimeToken := strings.TrimSpace(os.Getenv("RAILGRID_DEV_RUNTIME_TOKEN"))
	_ = os.Unsetenv("RAILGRID_DEV_RUNTIME_TOKEN")

	strategy := strings.ToLower(strings.TrimSpace(os.Getenv("RAILGRID_DEV_RELOAD_STRATEGY")))
	switch strategy {
	case "", "process":
		strategy = "process"
	case "container":
	default:
		return nil, fmt.Errorf("unknown RAILGRID_DEV_RELOAD_STRATEGY %q", strategy)
	}

	rules, err := reloadRulesFromEnv(os.Getenv("RAILGRID_DEV_RELOAD_RULES"))
	if err != nil {
		return nil, err
	}

	insecure := strings.TrimSpace(os.Getenv("RAILGRID_DEV_ALLOW_INSECURE_CONTROL"))
	cfg := &agentConfig{
		WorkDir:              workdir,
		StartCommand:         strings.TrimSpace(os.Getenv("RAILGRID_DEV_START_COMMAND")),
		Port:                 strings.TrimSpace(os.Getenv("RAILGRID_DEV_PORT")),
		Component:            strings.TrimSpace(os.Getenv("RAILGRID_COMPONENT")),
		ControlToken:         token,
		RuntimeToken:         runtimeToken,
		ReloadStrategy:       strategy,
		ReloadRules:          rules,
		AllowInsecureControl: strings.EqualFold(insecure, "true"),
		StateDir:             strings.TrimSpace(os.Getenv("RAILGRID_DEV_STATE_DIR")),
		RuntimeURL:           strings.TrimSpace(os.Getenv("RAILGRID_DEV_RUNTIME_URL")),
		ExecutorURL:          strings.TrimSpace(os.Getenv("RAILGRID_DEV_EXECUTOR_URL")),
	}
	if cfg.RuntimeURL == "" {
		cfg.RuntimeURL = "http://" + defaultRuntimeAddr
	}
	if cfg.ExecutorURL == "" {
		cfg.ExecutorURL = "http://" + defaultExecutorAddr
	}
	return cfg, nil
}

func reloadRulesFromEnv(raw string) ([]reloadRule, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var rules []reloadRule
	if err := json.Unmarshal([]byte(raw), &rules); err != nil {
		return nil, fmt.Errorf("RAILGRID_DEV_RELOAD_RULES is not a JSON rule list: %w", err)
	}
	for i, r := range rules {
		if len(r.Paths) == 0 || strings.TrimSpace(r.Command) == "" {
			return nil, fmt.Errorf("RAILGRID_DEV_RELOAD_RULES[%d] needs paths and a command", i)
		}
	}
	return rules, nil
}

// declaredReloadCommands keeps the carried commands that a reload rule still
// declares. A carried command is the Template's, from before the pod's
// configuration changed: one the Template no longer declares is not owed, and
// carrying it would keep failing every sync after it was fixed in the
// Template.
func declaredReloadCommands(rules []reloadRule, carried []string) []string {
	declared := map[string]bool{}
	for _, rule := range rules {
		declared[strings.TrimSpace(rule.Command)] = true
	}
	var out []string
	for _, command := range carried {
		if declared[strings.TrimSpace(command)] {
			out = append(out, command)
		}
	}
	return out
}

const (
	// syncRequestMaxBytes bounds one /sync JSON body. It is sized for the
	// decoded limits below after base64 expansion (4/3) plus JSON framing;
	// overflow is a 413, never a silent truncation.
	syncRequestMaxBytes = 96 << 20
	// syncMaxFiles, syncMaxFileBytes, and syncMaxTotalBytes bound one sync
	// request in DECODED bytes, whatever the wire encoding.
	syncMaxFiles      = 5000
	syncMaxFileBytes  = 25 << 20
	syncMaxTotalBytes = 48 << 20

	syncEncodingUTF8   = "utf-8"
	syncEncodingBase64 = "base64"
)

// syncEncodings is advertised by GET /status so senders can tell whether this
// agent decodes base64 entries (an older agent would write the base64 text
// itself as the file content).
var syncEncodings = []string{syncEncodingUTF8, syncEncodingBase64}

// syncModes is advertised by GET /status so senders can tell whether this
// agent supports incremental delta syncs.
var syncModes = []string{syncModeFull, syncModeDelta}

// errSyncTooLarge marks a sync request that exceeds a decoded-size or
// file-count limit (HTTP 413).
var errSyncTooLarge = errors.New("sync request too large")

// syncFile is one file entry on the /sync wire.
type syncFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	// Encoding is "utf-8" (the default when empty) or "base64" (RFC 4648
	// standard alphabet with padding). Sizes, limits, and digests are always
	// computed over the decoded bytes.
	Encoding string `json:"encoding,omitempty"`
}

// decodedSyncFile is a sync entry after strict decoding: Path is cleaned and
// Content holds the exact bytes to write.
type decodedSyncFile struct {
	Path    string
	Content []byte
	Binary  bool // sent as base64
}

type syncRequest struct {
	Files                []syncFile            `json:"files"`
	DeletePaths          []string              `json:"deletePaths"`
	ExplicitSourceDigest string                `json:"explicitSourceDigest,omitempty"`
	Restart              string                `json:"restart"`
	SourceRevision       uint64                `json:"sourceRevision,omitempty"`
	SourceDigest         string                `json:"sourceDigest,omitempty"`
	Mode                 string                `json:"mode,omitempty"`
	BaseRevision         uint64                `json:"baseRevision,omitempty"`
	BaseDigest           string                `json:"baseDigest,omitempty"`
	RuntimeConfig        *sandboxRuntimeConfig `json:"runtimeConfig,omitempty"`
}

type syncResponse struct {
	Phase          string   `json:"phase"`
	Mode           string   `json:"mode,omitempty"`
	Changed        []string `json:"changed"`
	Deleted        []string `json:"deleted,omitempty"`
	ReloadRuns     []string `json:"reloadRuns,omitempty"`
	Restarted      bool     `json:"restarted"`
	ReloadError    string   `json:"reloadError,omitempty"`
	SourceRevision uint64   `json:"sourceRevision,omitempty"`
	SourceDigest   string   `json:"sourceDigest,omitempty"`
	ResyncRequired bool     `json:"resyncRequired,omitempty"`
}

// workspaceManifest is synchronization metadata, not a security boundary.
// The agent rehashes every listed file before execution, so a stale or
// tampered manifest cannot make an old workspace look current. Runtime-created
// files (node_modules, build output, logs) are intentionally absent and are
// never deleted by authoritative sync.
type workspaceManifest struct {
	SourceRevision          uint64            `json:"sourceRevision"`
	SourceDigest            string            `json:"sourceDigest"`
	Files                   []string          `json:"files"`
	PendingReloadCommands   []string          `json:"pendingReloadCommands,omitempty"`
	PendingReloadExecutions []reloadExecution `json:"pendingReloadExecutions,omitempty"`
	// PendingRestart records a restart decision before it is sent to the
	// runtime supervisor. A later eligible sync replays the effect until it is
	// acknowledged and this bit is cleared; a request that defers restart keeps
	// the intent without performing the effect.
	PendingRestart bool `json:"pendingRestart,omitempty"`
}

func manifestHasPendingReload(m workspaceManifest) bool {
	return len(m.PendingReloadExecutions) > 0 || len(m.PendingReloadCommands) > 0
}

type envRequest struct {
	Env     map[string]string `json:"env"`
	Restart bool              `json:"restart"`
}

type envResponse struct {
	Phase     string   `json:"phase"`
	Applied   []string `json:"applied"`
	Restarted bool     `json:"restarted"`
}

type agentServer struct {
	mux                  *http.ServeMux
	config               *agentConfig
	supervisor           *supervisor
	logs                 *ringLog
	runtime              runtimeOperations
	mutationMu           *sync.Mutex
	configMu             sync.RWMutex
	runtimeConfig        sandboxRuntimeConfig
	runtimeConfigApplied bool
	checkpoints          map[string]workspaceCheckpoint
}

func (s *agentServer) getRuntimeConfig() sandboxRuntimeConfig {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	return s.runtimeConfig
}

func (s *agentServer) setRuntimeConfigLocked(cfg sandboxRuntimeConfig) {
	s.configMu.Lock()
	s.runtimeConfig = cfg
	s.configMu.Unlock()
}

func (s *agentServer) setRuntimeConfigPersisted(applied bool) {
	s.configMu.Lock()
	s.runtimeConfigApplied = applied
	s.configMu.Unlock()
}

func (s *agentServer) hasAppliedRuntimeConfig() bool {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	return s.runtimeConfigApplied
}

// startRuntimeConfigReconciler pushes the coordinator's persisted runtimeConfig
// to the runtime supervisor on startup and after supervisor restarts/reconnects.
var runtimeConfigPollInterval = 2 * time.Second

func startRuntimeConfigReconciler(ctx context.Context, s *agentServer, rt runtimeOperations, mutationMu *sync.Mutex) {
	ticker := time.NewTicker(runtimeConfigPollInterval)
	defer ticker.Stop()
	var (
		restartPending       bool
		restartPendingDigest string
	)
	reconcileOnce := func() {
		if !s.hasAppliedRuntimeConfig() {
			return
		}
		mutationMu.Lock()
		defer mutationMu.Unlock()
		if !s.hasAppliedRuntimeConfig() {
			return
		}
		desired := s.getRuntimeConfig()
		desiredDigest := desired.digest()
		status, err := rt.Status(ctx)
		if err != nil {
			return
		}
		drifted := status.ConfigDigest != desiredDigest
		if !drifted && (!restartPending || restartPendingDigest != desiredDigest) {
			return
		}
		if drifted {
			if err := applyRuntimeConfig(ctx, rt, desired); err != nil {
				log.Printf("re-push runtime config to supervisor failed: %v", err)
				return
			}
			restartPending = false
			restartPendingDigest = ""
		}
		shouldStart := status.Running || restartPending
		if !shouldStart && (status.Configured || strings.TrimSpace(desired.StartCommand) != "") {
			if ok, startErr := shouldStartBeforeFirstSync(s.config.WorkDir); startErr == nil && ok {
				shouldStart = true
			}
		}
		if shouldStart {
			if err := rt.Restart(ctx); err != nil {
				log.Printf("restart supervisor after runtime config drift failed: %v", err)
				restartPending = true
				restartPendingDigest = desiredDigest
				return
			}
			restartPending = false
			restartPendingDigest = ""
		}
	}
	reconcileOnce()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reconcileOnce()
		}
	}
}

func newAgentServer(ctx context.Context, cfg *agentConfig) *agentServer {
	logs := newRingLog(500)
	rtCfg, err := defaultRuntimeConfigFromEnv()
	if err != nil {
		log.Printf("ignoring invalid default runtime config: %v", err)
		rtCfg = sandboxRuntimeConfig{AppDir: "."}
	}
	s := &agentServer{config: cfg, logs: logs, mutationMu: &sync.Mutex{}, runtimeConfig: rtCfg, checkpoints: map[string]workspaceCheckpoint{}}
	s.supervisor = newSupervisor(ctx, cfg, logs)
	s.supervisor.applyRuntimeConfig(rtCfg)
	s.runtime = &localRuntime{supervisor: s.supervisor, logs: logs}
	s.initMux()
	return s
}

func newCoordinatorServer(cfg *agentConfig, runtime runtimeOperations, mutationMu *sync.Mutex) *agentServer {
	rtCfg, err := defaultRuntimeConfigFromEnv()
	if err != nil {
		log.Printf("ignoring invalid default runtime config: %v", err)
		rtCfg = sandboxRuntimeConfig{AppDir: "."}
	}
	s := &agentServer{config: cfg, runtime: runtime, mutationMu: mutationMu, runtimeConfig: rtCfg, checkpoints: map[string]workspaceCheckpoint{}}
	s.initMux()
	return s
}

func (s *agentServer) initMux() {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/readyz", s.handleReadyz)
	mux.HandleFunc("/sync", s.handleSync)
	mux.HandleFunc("/restart", s.handleRestart)
	mux.HandleFunc("/env", s.handleEnv)
	mux.HandleFunc("/logs", s.handleLogs)
	mux.HandleFunc("/status", s.handleStatus)
	mux.HandleFunc("/workspace/", s.handleWorkspace)
	s.mux = mux
}

func (s *agentServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *agentServer) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleReadyz reports the coordinator ready once it serves: it holds no
// credential that could still be pending. Provider Actions tokens reach the
// app from the instance's actions-credential Secret, never through the
// coordinator.
func (s *agentServer) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func writeResyncRequired(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error":          msg,
		"resyncRequired": true,
	})
}

func (s *agentServer) handleSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorizeControl(w, r) {
		return
	}
	// The body is read and decoded before the mutation lock is taken so a
	// slow upload never blocks exec or other workspace operations.
	r.Body = http.MaxBytesReader(w, r.Body, syncRequestMaxBytes)
	var req syncRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, fmt.Sprintf("sync request body exceeds %d bytes; send fewer or smaller files per request", syncRequestMaxBytes), http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case "", syncModeFull:
		mode = syncModeFull
	case syncModeDelta:
	default:
		http.Error(w, fmt.Sprintf("unsupported sync mode %q (want %q or %q)", req.Mode, syncModeFull, syncModeDelta), http.StatusBadRequest)
		return
	}
	isDelta := mode == syncModeDelta
	var (
		hasRuntimeConfig bool
		nextRuntimeCfg   sandboxRuntimeConfig
	)
	if req.RuntimeConfig != nil {
		norm, err := normalizeRuntimeConfig(*req.RuntimeConfig)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		hasRuntimeConfig = true
		nextRuntimeCfg = norm
	}
	files, err := decodeSyncFiles(req.Files, true)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errSyncTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, err.Error(), status)
		return
	}
	// Only the decoded bytes are used from here on; drop the encoded copies.
	req.Files = nil
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	root, err := openWorkspaceRoot(s.config.WorkDir)
	if err != nil {
		http.Error(w, "open workspace: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = root.Close() }()
	explicitDeletes := req.ExplicitSourceDigest != ""
	if explicitDeletes {
		if req.SourceDigest != "" {
			http.Error(w, "sourceDigest and explicitSourceDigest are mutually exclusive", http.StatusBadRequest)
			return
		}
		req.SourceDigest = req.ExplicitSourceDigest
	}
	if isDelta {
		if req.SourceRevision == 0 || req.BaseRevision == 0 || strings.TrimSpace(req.SourceDigest) == "" {
			http.Error(w, "delta sync requires baseRevision, sourceRevision, and sourceDigest", http.StatusBadRequest)
			return
		}
	}
	configWillChange := hasRuntimeConfig && s.getRuntimeConfig().digest() != nextRuntimeCfg.digest()
	authoritative := isDelta || req.SourceRevision != 0 || strings.TrimSpace(req.SourceDigest) != ""
	if authoritative && (req.SourceRevision == 0 || strings.TrimSpace(req.SourceDigest) == "") {
		http.Error(w, "sourceRevision and sourceDigest must be supplied together", http.StatusBadRequest)
		return
	}
	previous, found, err := readWorkspaceManifest(root)
	if err != nil {
		// A protected manifest is synchronization metadata, not source of truth.
		// If it is corrupted, an authoritative full-file sync can safely rebuild
		// it, but must not delete paths that are no longer known to be managed.
		// A plain sync rebuilds it from the paths it writes.
		log.Printf("workspace manifest is invalid; rebuilding from sync: %v", err)
		previous, found = workspaceManifest{}, false
	}
	var incomingPaths map[string]struct{}
	incomingByPath := make(map[string]decodedSyncFile, len(files))
	cleanDeletePaths := make([]string, 0, len(req.DeletePaths))
	for _, raw := range req.DeletePaths {
		clean, err := cleanWorkspacePath(raw)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if authoritative {
			if err := validateManagedWorkspacePath(clean); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		cleanDeletePaths = append(cleanDeletePaths, clean)
	}
	var targetPaths []string
	effectiveCfg := s.getRuntimeConfig()
	if hasRuntimeConfig {
		effectiveCfg = nextRuntimeCfg
	}
	var autoStatus processStatusResponse
	autoStatusKnown := false
	isAutoRestart := strings.EqualFold(strings.TrimSpace(req.Restart), "auto")
	if isAutoRestart {
		autoStatus, err = s.runtime.Status(r.Context())
		if err != nil {
			status := http.StatusBadGateway
			if isRuntimeUnavailable(err) {
				status = http.StatusServiceUnavailable
			}
			http.Error(w, "runtime status: "+err.Error(), status)
			return
		}
		autoStatusKnown = true
	}
	supervisorConfigMismatch := autoStatusKnown && autoStatus.ConfigDigest != "" && autoStatus.ConfigDigest != effectiveCfg.digest()
	if authoritative {
		incomingPaths, err = validateAuthoritativeSyncFiles(files)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, f := range files {
			incomingByPath[f.Path] = f
		}
		if isDelta {
			targetDigest := normalizeSourceDigest(req.SourceDigest)
			isSameRevSameDigest := found && req.SourceRevision == previous.SourceRevision && normalizeSourceDigest(previous.SourceDigest) == targetDigest
			// Check idempotent retry first so a gateway 504 resend after a
			// completed delta returns 200 OK instead of a baseline mismatch.
			// Never short-circuit when runtimeConfig changed or drifted on the
			// supervisor: a config-only update or restarted app container must
			// apply the config and restart the supervisor.
			if isSameRevSameDigest && !configWillChange && !supervisorConfigMismatch &&
				!manifestHasPendingReload(previous) && !previous.PendingRestart && verifyWorkspaceManifest(root, previous) == nil {
				writeJSON(w, http.StatusOK, syncResponse{Phase: "Synced", Mode: mode, SourceRevision: previous.SourceRevision, SourceDigest: previous.SourceDigest})
				return
			}
			if !found {
				writeResyncRequired(w, "delta sync baseline is missing; full resync required")
				return
			}
			if req.SourceRevision < previous.SourceRevision {
				http.Error(w, "workspace sync revision is older than the applied revision", http.StatusConflict)
				return
			}
			if req.SourceRevision == previous.SourceRevision && normalizeSourceDigest(previous.SourceDigest) != targetDigest {
				http.Error(w, "workspace sync revision was already applied with a different digest", http.StatusConflict)
				return
			}
			isRetryOfCurrent := isSameRevSameDigest && verifyWorkspaceManifest(root, previous) == nil
			if isRetryOfCurrent {
				targetPaths = slices.Clone(previous.Files)
				slices.Sort(targetPaths)
			} else {
				if previous.SourceRevision != req.BaseRevision {
					writeResyncRequired(w, fmt.Sprintf("delta sync baseRevision %d does not match applied revision %d; full resync required", req.BaseRevision, previous.SourceRevision))
					return
				}
				if strings.TrimSpace(req.BaseDigest) != "" && normalizeSourceDigest(previous.SourceDigest) != normalizeSourceDigest(req.BaseDigest) {
					writeResyncRequired(w, "delta sync baseDigest does not match applied digest; full resync required")
					return
				}
				if err := verifyWorkspaceManifest(root, previous); err != nil {
					writeResyncRequired(w, fmt.Sprintf("delta sync baseline verification failed: %v; full resync required", err))
					return
				}
				targetSet := make(map[string]struct{}, len(previous.Files)+len(incomingPaths))
				for _, p := range previous.Files {
					targetSet[p] = struct{}{}
				}
				for _, del := range cleanDeletePaths {
					delete(targetSet, del)
				}
				for p := range incomingPaths {
					targetSet[p] = struct{}{}
				}
				targetPaths = make([]string, 0, len(targetSet))
				for p := range targetSet {
					targetPaths = append(targetPaths, p)
				}
				slices.Sort(targetPaths)
				if len(targetPaths) > syncMaxFiles {
					http.Error(w, fmt.Sprintf("%s: %d files; at most %d files may be managed", errSyncTooLarge, len(targetPaths), syncMaxFiles), http.StatusRequestEntityTooLarge)
					return
				}
			}
			// Verify the post-delta full-closure digest before touching disk.
			digester := newSyncDigester()
			for _, clean := range targetPaths {
				if incoming, ok := incomingByPath[clean]; ok && !isRetryOfCurrent {
					digester.add(clean, incoming.Content)
					continue
				}
				if err := ensureExecPathNoSymlink(root, clean, true); err != nil {
					writeResyncRequired(w, fmt.Sprintf("delta baseline path %q invalid: %v; full resync required", clean, err))
					return
				}
				info, statErr := root.Lstat(clean)
				if statErr != nil || !info.Mode().IsRegular() {
					writeResyncRequired(w, fmt.Sprintf("delta baseline path %q missing or not regular; full resync required", clean))
					return
				}
				if _, _, addErr := digester.addFile(root, clean); addErr != nil {
					writeResyncRequired(w, fmt.Sprintf("delta baseline path %q unreadable: %v; full resync required", clean, addErr))
					return
				}
			}
			if digester.sum() != targetDigest {
				writeResyncRequired(w, "delta sync target digest does not match sourceDigest; full resync required")
				return
			}
		} else {
			gotDigest := digestDecodedSyncFiles(files)
			if normalizeSourceDigest(req.SourceDigest) != gotDigest {
				http.Error(w, "sourceDigest does not match the supplied workspace files", http.StatusConflict)
				return
			}
			if found {
				switch {
				case req.SourceRevision < previous.SourceRevision:
					http.Error(w, "workspace sync revision is older than the applied revision", http.StatusConflict)
					return
				case req.SourceRevision == previous.SourceRevision && normalizeSourceDigest(previous.SourceDigest) != gotDigest:
					http.Error(w, "workspace sync revision was already applied with a different digest", http.StatusConflict)
					return
				case !configWillChange && !supervisorConfigMismatch && req.SourceRevision == previous.SourceRevision && len(cleanDeletePaths) == 0 && !manifestHasPendingReload(previous) && !previous.PendingRestart && verifyWorkspaceManifest(root, previous) == nil:
					writeJSON(w, http.StatusOK, syncResponse{Phase: "Synced", Mode: mode, SourceRevision: previous.SourceRevision, SourceDigest: previous.SourceDigest})
					return
				}
			}
			targetPaths = make([]string, 0, len(incomingPaths))
			for clean := range incomingPaths {
				targetPaths = append(targetPaths, clean)
			}
			slices.Sort(targetPaths)
		}
	}
	priorRestartPending := found && previous.PendingRestart
	configChanged := supervisorConfigMismatch || configWillChange

	deleted := make([]string, 0, len(req.DeletePaths))
	if authoritative && len(cleanDeletePaths) > 0 {
		var err error
		deleted, err = prepareExplicitSyncPaths(root, cleanDeletePaths, incomingPaths)
		if err != nil {
			http.Error(w, "prepare explicit workspace file transitions: "+err.Error(), http.StatusConflict)
			return
		}
	}
	changed := make([]string, 0, len(files))
	written := make([]string, 0, len(files))
	for _, f := range files {
		// Paths were cleaned by decodeSyncFiles and, for authoritative syncs,
		// checked against reserved components by validateAuthoritativeSyncFiles.
		clean := f.Path
		if err := ensureExecPathNoSymlink(root, clean, false); err != nil {
			http.Error(w, fmt.Sprintf("write %q: %v", clean, err), http.StatusConflict)
			return
		}
		if err := ensureExecPathNoSymlink(root, clean, true); err != nil {
			http.Error(w, fmt.Sprintf("write %q: %v", clean, err), http.StatusConflict)
			return
		}
		written = append(written, clean)
		content := f.Content
		if !workspaceFileContentChanged(root, clean, content) {
			continue
		}
		if err := writeWorkspaceFile(root, clean, content); err != nil {
			http.Error(w, fmt.Sprintf("write %q: %v", clean, err), http.StatusInternalServerError)
			return
		}
		changed = append(changed, clean)
	}
	if authoritative {
		var err error
		var remaining []string
		remaining, err = deleteAuthoritativeWorkspaceCandidates(root, previous, found, cleanDeletePaths, incomingPaths, explicitDeletes || isDelta)
		deleted = append(deleted, remaining...)
		if err != nil {
			http.Error(w, "delete authoritative workspace files: "+err.Error(), http.StatusInternalServerError)
			return
		}
	} else {
		for _, clean := range cleanDeletePaths {
			if err := root.RemoveAll(clean); err != nil {
				http.Error(w, fmt.Sprintf("delete %q: %v", clean, err), http.StatusInternalServerError)
				return
			}
			deleted = append(deleted, clean)
		}
	}

	resp := syncResponse{Phase: "Synced", Mode: mode, Changed: changed, Deleted: deleted, SourceRevision: req.SourceRevision, SourceDigest: req.SourceDigest}
	var appliedManifest workspaceManifest
	if authoritative {
		appliedManifest = workspaceManifest{SourceRevision: req.SourceRevision, SourceDigest: req.SourceDigest, Files: slices.Clone(targetPaths)}
	}

	// The Template-declared reload procedure: run matching rule commands
	// first (dependency installs), then restart per policy/strategy.
	touched := append(append([]string{}, changed...), deleted...)
	rootEcosystems := workspaceRootManifestEcosystems(root)
	ruleItems := matchReloadExecutionsWithEcosystems(s.config.ReloadRules, effectiveCfg, touched, rootEcosystems)
	if found {
		// Unfinished commands from an earlier sync (failed, or never run
		// because no restart was requested) are carried until they succeed,
		// for plain and authoritative syncs alike.
		allowedRules := s.config.ReloadRules
		installCmd := strings.TrimSpace(effectiveCfg.InstallCommand)
		if installCmd != "" {
			allowedRules = append(slices.Clone(allowedRules), reloadRule{Paths: []string{"*"}, Command: installCmd})
		}
		var carriedItems []reloadExecution
		if len(previous.PendingReloadExecutions) > 0 {
			carriedItems = declaredReloadExecutions(allowedRules, previous.PendingReloadExecutions)
		} else {
			carried := declaredReloadCommands(allowedRules, previous.PendingReloadCommands)
			carriedItems = reloadExecutionsFromCommands(carried, effectiveCfg.normalizedAppDir())
			if installCmd != "" {
				for i := range carriedItems {
					if carriedItems[i].Command == installCmd {
						carriedItems[i].Dir = "."
					}
				}
			}
		}
		ruleItems = mergeReloadExecutions(carriedItems, ruleItems)
	}
	ruleCommands := reloadExecutionsCommands(ruleItems)
	// pendingItems is what remains to run after this sync: every rule command
	// until a reload runs them successfully.
	pendingItems := slices.Clone(ruleItems)
	// stampPlain records the plain sync's result as a new applied revision so
	// exec (and /status) keep working after plain syncs. See
	// stampPlainSyncManifest for the authoritative revision caveat.
	stampPlain := func(pendingExecs []reloadExecution, pendingRestart bool) error {
		manifest, stamped, err := stampPlainSyncManifest(root, previous, found, written, cleanDeletePaths, pendingExecs, pendingRestart)
		if err != nil {
			return err
		}
		if stamped {
			resp.SourceRevision, resp.SourceDigest = manifest.SourceRevision, manifest.SourceDigest
		}
		return nil
	}
	clearPendingRestart := func() error {
		if authoritative {
			appliedManifest.PendingRestart = false
			return writeWorkspaceManifest(root, appliedManifest)
		}
		manifest, found, err := readWorkspaceManifest(root)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		manifest.PendingRestart = false
		return writeWorkspaceManifest(root, manifest)
	}
	// Keep durable restart intent separate from whether this request may run it.
	// A no-restart request preserves earlier intent without executing it, while
	// an auto retry checks that the runtime is configured before replaying it.
	effectiveAutoStatus := autoStatus
	if hasRuntimeConfig && strings.TrimSpace(effectiveCfg.StartCommand) != "" {
		effectiveAutoStatus.Configured = true
	}
	restartPending := priorRestartPending
	restartNeeded := false
	watchMatched := matchAnyWatchPath(effectiveCfg.WatchPaths, touched)
	if priorRestartPending {
		switch strings.ToLower(strings.TrimSpace(req.Restart)) {
		case "always":
			restartNeeded = true
		case "auto":
			restartNeeded = autoStatusKnown && effectiveAutoStatus.Configured
		}
	} else {
		if autoStatusKnown {
			restartNeeded = shouldRestartAfterSyncStatus(effectiveAutoStatus, len(ruleItems) > 0 || watchMatched || configChanged, len(s.config.ReloadRules) > 0, touched)
		} else {
			restartNeeded, err = s.shouldRestartAfterSync(r.Context(), req.Restart, len(ruleItems) > 0 || watchMatched || configChanged, len(s.config.ReloadRules) > 0, touched)
		}
		if err != nil {
			status := http.StatusBadGateway
			if isRuntimeUnavailable(err) {
				status = http.StatusServiceUnavailable
			}
			http.Error(w, "runtime status: "+err.Error(), status)
			return
		}
		restartPending = restartNeeded
	}
	if configChanged && !isAutoRestart && !strings.EqualFold(strings.TrimSpace(req.Restart), "always") {
		// Deferred-restart requests ("", "never") still apply runtimeConfig
		// below; persist PendingRestart so the next auto/always sync restarts
		// instead of short-circuiting on matching ConfigDigest.
		restartPending = true
	}
	if authoritative {
		appliedManifest.PendingReloadCommands = append([]string(nil), ruleCommands...)
		appliedManifest.PendingReloadExecutions = slices.Clone(ruleItems)
		appliedManifest.PendingRestart = restartPending
		if err := writeWorkspaceManifest(root, appliedManifest); err != nil {
			http.Error(w, "write workspace manifest: "+err.Error(), http.StatusInternalServerError)
			return
		}
	} else if restartPending {
		// Plain syncs need the same write-ahead intent as authoritative syncs.
		// This occurs before reload hooks or the restart effect can run, and
		// retains an earlier intent when the current request defers it.
		if err := stampPlain(pendingItems, true); err != nil {
			http.Error(w, "write workspace manifest: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	// Apply and persist runtimeConfig only after file writes succeeded and
	// PendingRestart write-ahead intent is durable, so mid-sync failures never
	// leave coordinator and supervisor with matching digests that suppress
	// restart on retry.
	if hasRuntimeConfig || supervisorConfigMismatch {
		if err := applyRuntimeConfig(r.Context(), s.runtime, effectiveCfg); err != nil {
			status := http.StatusBadGateway
			if isRuntimeUnavailable(err) {
				status = http.StatusServiceUnavailable
			}
			http.Error(w, "apply runtime config: "+err.Error(), status)
			return
		}
		if hasRuntimeConfig {
			if err := writeCoordinatorRuntimeConfig(s.config.StateDir, nextRuntimeCfg); err != nil {
				http.Error(w, "persist runtime config: "+err.Error(), http.StatusInternalServerError)
				return
			}
			s.setRuntimeConfigLocked(nextRuntimeCfg)
			s.setRuntimeConfigPersisted(true)
			effectiveCfg = nextRuntimeCfg
		}
		if autoStatusKnown {
			if refreshed, statusErr := s.runtime.Status(r.Context()); statusErr == nil {
				autoStatus = refreshed
			}
			if strings.TrimSpace(effectiveCfg.StartCommand) != "" {
				autoStatus.Configured = true
			}
		}
	}
	if restartNeeded && len(ruleItems) > 0 {
		resp.ReloadRuns = ruleCommands
		reloadCtx, cancelReload := detachedRuntimeContext(r.Context())
		reloadErr := reloadRuntimeItems(reloadCtx, s.runtime, ruleItems)
		cancelReload()
		if authoritative {
			// Reload hooks are allowed to install dependencies, but they must not
			// become a second source of truth for managed files. A hook can mutate
			// package-lock.json (or fail after doing so), so restore the exact
			// authoritative bundle and verify the original manifest before any
			// restart or response is accepted.
			if len(cleanDeletePaths) > 0 {
				if _, err := prepareExplicitSyncPaths(root, cleanDeletePaths, incomingPaths); err != nil {
					http.Error(w, "restore explicit workspace file transitions: "+err.Error(), http.StatusInternalServerError)
					return
				}
			}
			if err := restoreAuthoritativeWorkspaceFiles(root, files); err != nil {
				http.Error(w, "restore authoritative workspace after reload: "+err.Error(), http.StatusInternalServerError)
				return
			}
			if err := writeWorkspaceManifest(root, appliedManifest); err != nil {
				http.Error(w, "restore workspace manifest after reload: "+err.Error(), http.StatusInternalServerError)
				return
			}
			if _, err := deleteAuthoritativeWorkspaceCandidates(root, previous, found, cleanDeletePaths, incomingPaths, explicitDeletes || isDelta); err != nil {
				http.Error(w, "re-delete authoritative workspace files after reload: "+err.Error(), http.StatusInternalServerError)
				return
			}
			if err := verifyWorkspaceManifest(root, appliedManifest); err != nil {
				if isDelta {
					writeResyncRequired(w, fmt.Sprintf("reload hook mutated a managed file outside this delta (%v); full resync required", err))
					return
				}
				http.Error(w, "workspace manifest verification after reload: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if reloadErr != nil {
			// Keep the sync result; surface the reload failure for the caller
			// (the dev process keeps running against the old dependencies). The
			// authoritative source has already been restored above.
			resp.ReloadError = reloadErr.Error()
			if !authoritative {
				// A plain reload hook may have changed managed files before it
				// failed. Re-hash that resulting workspace while retaining the
				// durable reload and restart intents written before the hook ran.
				if err := stampPlain(pendingItems, restartPending); err != nil {
					http.Error(w, "write workspace manifest: "+err.Error(), http.StatusInternalServerError)
					return
				}
			}
			if isRuntimeUnavailable(reloadErr) {
				http.Error(w, "reload: "+reloadErr.Error(), http.StatusServiceUnavailable)
				return
			}
			writeJSON(w, http.StatusOK, resp)
			return
		}
		if authoritative {
			appliedManifest.PendingReloadCommands = nil
			appliedManifest.PendingReloadExecutions = nil
			if err := writeWorkspaceManifest(root, appliedManifest); err != nil {
				http.Error(w, "clear completed workspace reload: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
		// The rule commands (including carried ones) ran successfully.
		pendingItems = nil
	}
	if !authoritative {
		// Hashed after reload hooks ran: for a plain sync the disk is the
		// source of truth, so hook output to managed files (a regenerated
		// lockfile) is part of the applied revision.
		if err := stampPlain(pendingItems, restartPending); err != nil {
			http.Error(w, "write workspace manifest: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if restartNeeded {
		restartCtx, cancelRestart := detachedRuntimeContext(r.Context())
		defer cancelRestart()
		if s.config.ReloadStrategy == "container" {
			// The runtime supervisor lives in the app container. Ask that narrow
			// internal authority to exit; the coordinator must remain available.
			if err := s.runtime.ExitContainer(restartCtx); err != nil {
				status := http.StatusBadGateway
				if isRuntimeUnavailable(err) {
					status = http.StatusServiceUnavailable
				}
				http.Error(w, "restart container: "+err.Error(), status)
				return
			}
			resp.Restarted = true
			if err := clearPendingRestart(); err != nil {
				http.Error(w, "clear completed workspace restart: "+err.Error(), http.StatusInternalServerError)
				return
			}
			writeJSON(w, http.StatusOK, resp)
			return
		}
		if err := s.runtime.Restart(restartCtx); err != nil {
			status := http.StatusInternalServerError
			if isRuntimeUnavailable(err) {
				status = http.StatusServiceUnavailable
			}
			http.Error(w, "restart: "+err.Error(), status)
			return
		}
		resp.Restarted = true
		if err := clearPendingRestart(); err != nil {
			http.Error(w, "clear completed workspace restart: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// decodeSyncContent strictly decodes one entry's content: utf-8 (or empty)
// entries are taken verbatim; base64 entries must be canonical RFC 4648
// standard-alphabet base64 with padding and no line breaks.
func decodeSyncContent(file syncFile) (content []byte, binary bool, err error) {
	switch file.Encoding {
	case "", syncEncodingUTF8:
		return []byte(file.Content), false, nil
	case syncEncodingBase64:
		// Wrapped base64 (76-column line breaks from `base64` on some
		// systems) is normalized rather than rejected: the digest and every
		// consumer cover the decoded bytes, so one byte sequence still has one
		// accepted meaning.
		decoded, err := base64.StdEncoding.Strict().DecodeString(stripBase64Whitespace(file.Content))
		if err != nil {
			return nil, true, fmt.Errorf("file %q: invalid base64 content: %v", file.Path, err)
		}
		return decoded, true, nil
	default:
		return nil, false, fmt.Errorf("file %q: unsupported encoding %q (want %q or %q)", file.Path, file.Encoding, syncEncodingUTF8, syncEncodingBase64)
	}
}

// stripBase64Whitespace drops the line breaks, tabs and spaces that
// line-wrapping encoders insert; everything else is left for the strict
// decoder to judge.
func stripBase64Whitespace(s string) string {
	if !strings.ContainsAny(s, "\r\n\t ") {
		return s
	}
	return strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', '\t', ' ':
			return -1
		}
		return r
	}, s)
}

// decodeSyncFiles cleans every path and strictly decodes every entry. With
// enforceLimits it applies the per-request limits (file count, per-file and
// total decoded bytes), failing with errSyncTooLarge.
func decodeSyncFiles(files []syncFile, enforceLimits bool) ([]decodedSyncFile, error) {
	if enforceLimits && len(files) > syncMaxFiles {
		return nil, fmt.Errorf("%w: %d files; at most %d files may be sent per request", errSyncTooLarge, len(files), syncMaxFiles)
	}
	out := make([]decodedSyncFile, 0, len(files))
	total := 0
	for _, file := range files {
		clean, err := cleanWorkspacePath(file.Path)
		if err != nil {
			return nil, err
		}
		content, binary, err := decodeSyncContent(file)
		if err != nil {
			return nil, err
		}
		if enforceLimits {
			if len(content) > syncMaxFileBytes {
				return nil, fmt.Errorf("%w: file %q is %d bytes after decoding, above the %d-byte per-file limit", errSyncTooLarge, clean, len(content), syncMaxFileBytes)
			}
			total += len(content)
			if total > syncMaxTotalBytes {
				return nil, fmt.Errorf("%w: files exceed the %d-byte total decoded limit; send fewer files per request", errSyncTooLarge, syncMaxTotalBytes)
			}
		}
		out = append(out, decodedSyncFile{Path: clean, Content: content, Binary: binary})
	}
	return out, nil
}

// validateAuthoritativeSyncFiles checks a decoded authoritative bundle:
// managed paths only, no duplicates, and utf-8 entries must be text without
// NUL bytes. base64 entries may hold any bytes.
func validateAuthoritativeSyncFiles(files []decodedSyncFile) (map[string]struct{}, error) {
	paths := make(map[string]struct{}, len(files))
	for _, file := range files {
		if err := validateManagedWorkspacePath(file.Path); err != nil {
			return nil, err
		}
		if !file.Binary && (!utf8.Valid(file.Content) || bytes.IndexByte(file.Content, 0) >= 0) {
			return nil, fmt.Errorf("source file %q must be UTF-8 text without NUL bytes (send binary files with encoding %q)", file.Path, syncEncodingBase64)
		}
		if _, exists := paths[file.Path]; exists {
			return nil, fmt.Errorf("duplicate source path %q", file.Path)
		}
		paths[file.Path] = struct{}{}
	}
	return paths, nil
}

// digestSyncFiles computes the workspace source digest of wire entries over
// their decoded bytes. Request limits are not applied here.
func digestSyncFiles(files []syncFile) (string, error) {
	decoded, err := decodeSyncFiles(files, false)
	if err != nil {
		return "", err
	}
	for _, file := range decoded {
		if err := validateManagedWorkspacePath(file.Path); err != nil {
			return "", err
		}
	}
	return digestDecodedSyncFiles(decoded), nil
}

// digestDecodedSyncFiles computes the workspace source digest of decoded
// entries whose paths are already cleaned and validated.
func digestDecodedSyncFiles(files []decodedSyncFile) string {
	sorted := slices.Clone(files)
	slices.SortFunc(sorted, func(a, b decodedSyncFile) int { return strings.Compare(a.Path, b.Path) })
	digester := newSyncDigester()
	for _, file := range sorted {
		digester.add(file.Path, file.Content)
	}
	return digester.sum()
}

// syncDigester accumulates the workspace source digest: sha256 over entries
// in ascending path order, each written as `path \0 bytes \0`. Callers add
// entries in sorted order. File bytes can be streamed from disk so large
// binaries are never loaded into memory just to be hashed.
type syncDigester struct{ hash hash.Hash }

func newSyncDigester() *syncDigester { return &syncDigester{hash: sha256.New()} }

func (d *syncDigester) add(clean string, content []byte) {
	_, _ = d.hash.Write([]byte(clean))
	_, _ = d.hash.Write([]byte{0})
	_, _ = d.hash.Write(content)
	_, _ = d.hash.Write([]byte{0})
}

// addFile streams one workspace file into the digest and returns that file's
// own sha256 (hex) and size. The caller has already checked that clean is a
// regular, non-symlinked file.
func (d *syncDigester) addFile(root *os.Root, clean string) (string, int64, error) {
	file, err := root.Open(clean)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = file.Close() }()
	fileHash := sha256.New()
	_, _ = d.hash.Write([]byte(clean))
	_, _ = d.hash.Write([]byte{0})
	size, err := io.Copy(io.MultiWriter(d.hash, fileHash), file)
	if err != nil {
		return "", 0, err
	}
	_, _ = d.hash.Write([]byte{0})
	return hex.EncodeToString(fileHash.Sum(nil)), size, nil
}

func (d *syncDigester) sum() string { return hex.EncodeToString(d.hash.Sum(nil)) }

func readWorkspaceManifest(root *os.Root) (workspaceManifest, bool, error) {
	raw, err := root.ReadFile(workspaceManifestName)
	if errors.Is(err, fs.ErrNotExist) {
		return workspaceManifest{}, false, nil
	}
	if err != nil {
		return workspaceManifest{}, false, err
	}
	var manifest workspaceManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return workspaceManifest{}, false, err
	}
	if manifest.SourceRevision == 0 || normalizeSourceDigest(manifest.SourceDigest) == "" {
		return workspaceManifest{}, false, errors.New("manifest has no source revision or digest")
	}
	seen := make(map[string]struct{}, len(manifest.Files))
	for i, rawPath := range manifest.Files {
		clean, err := cleanWorkspacePath(rawPath)
		if err != nil {
			return workspaceManifest{}, false, fmt.Errorf("manifest files[%d]: %w", i, err)
		}
		if err := validateManagedWorkspacePath(clean); err != nil {
			return workspaceManifest{}, false, fmt.Errorf("manifest files[%d]: %w", i, err)
		}
		if _, exists := seen[clean]; exists {
			return workspaceManifest{}, false, fmt.Errorf("manifest duplicates path %q", clean)
		}
		seen[clean] = struct{}{}
		manifest.Files[i] = clean
	}
	if len(manifest.PendingReloadCommands) > 32 {
		return workspaceManifest{}, false, errors.New("manifest has too many pending reload commands")
	}
	for i, rawCommand := range manifest.PendingReloadCommands {
		command := strings.TrimSpace(rawCommand)
		if command == "" || len(command) > 4096 {
			return workspaceManifest{}, false, fmt.Errorf("manifest pendingReloadCommands[%d] is empty or too large", i)
		}
		manifest.PendingReloadCommands[i] = command
	}
	if len(manifest.PendingReloadExecutions) > 32 {
		return workspaceManifest{}, false, errors.New("manifest has too many pending reload executions")
	}
	for i, item := range manifest.PendingReloadExecutions {
		command := strings.TrimSpace(item.Command)
		if command == "" || len(command) > 4096 {
			return workspaceManifest{}, false, fmt.Errorf("manifest pendingReloadExecutions[%d] is empty or too large", i)
		}
		dir := strings.TrimSpace(item.Dir)
		if dir == "" {
			dir = "."
		} else {
			cleanDir, err := cleanExecWorkDir(dir)
			if err != nil {
				return workspaceManifest{}, false, fmt.Errorf("manifest pendingReloadExecutions[%d] invalid dir %q: %w", i, item.Dir, err)
			}
			dir = cleanDir
		}
		manifest.PendingReloadExecutions[i] = reloadExecution{Command: command, Dir: dir}
	}
	slices.Sort(manifest.Files)
	return manifest, true, nil
}

func writeWorkspaceManifest(root *os.Root, manifest workspaceManifest) error {
	slices.Sort(manifest.Files)
	raw, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	tmp := workspaceManifestName + ".tmp"
	if err := root.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := root.Rename(tmp, workspaceManifestName); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

func removeManagedWorkspaceFile(root *os.Root, raw string) (bool, error) {
	clean, err := cleanWorkspacePath(raw)
	if err != nil {
		return false, err
	}
	if err := ensureExecPathNoSymlink(root, clean, true); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	info, err := root.Lstat(clean)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("managed path is not a regular file")
	}
	if err := root.Remove(clean); err != nil {
		return false, err
	}
	return true, nil
}

func normalizeSourceDigest(raw string) string {
	return strings.TrimPrefix(strings.TrimSpace(raw), "sha256:")
}

func validateManagedWorkspacePath(clean string) error {
	for _, part := range strings.Split(clean, "/") {
		switch strings.ToLower(part) {
		case ".git", "node_modules", ".assistant-snapshots":
			return fmt.Errorf("workspace path contains reserved component %q", part)
		}
	}
	return nil
}

func verifyWorkspaceManifest(root *os.Root, manifest workspaceManifest) error {
	if manifest.SourceRevision == 0 || normalizeSourceDigest(manifest.SourceDigest) == "" {
		return errors.New("workspace manifest has no source revision or digest")
	}
	paths := make([]string, 0, len(manifest.Files))
	for _, raw := range manifest.Files {
		clean, err := cleanWorkspacePath(raw)
		if err != nil {
			return err
		}
		if err := validateManagedWorkspacePath(clean); err != nil {
			return err
		}
		paths = append(paths, clean)
	}
	slices.Sort(paths)
	// Files are streamed one at a time: /status and exec verify on every call,
	// and a workspace may hold tens of MiB of binary assets.
	digester := newSyncDigester()
	for _, clean := range paths {
		if err := ensureExecPathNoSymlink(root, clean, true); err != nil {
			return err
		}
		info, err := root.Lstat(clean)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("managed path %q is not a regular file", clean)
		}
		if _, _, err := digester.addFile(root, clean); err != nil {
			return err
		}
	}
	if normalizeSourceDigest(manifest.SourceDigest) != digester.sum() {
		return fmt.Errorf("workspace manifest digest does not match managed files")
	}
	return nil
}

// shouldRestartAfterSync decides the post-sync restart. "always" restarts
// unconditionally; "auto" restarts when a reload rule fired, when the process
// isn't running, or — for templates that declare no rules — when the legacy
// startup-affecting heuristic matches (the sandbox-runner behavior).
func (s *agentServer) shouldRestartAfterSync(ctx context.Context, policy string, ruleFired, rulesDeclared bool, touched []string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "always":
		return true, nil
	case "auto":
		status, err := s.runtime.Status(ctx)
		if err != nil {
			return false, err
		}
		return shouldRestartAfterSyncStatus(status, ruleFired, rulesDeclared, touched), nil
	default:
		return false, nil
	}
}

func shouldRestartAfterSyncStatus(status processStatusResponse, ruleFired, rulesDeclared bool, touched []string) bool {
	if !status.Configured {
		return status.Running
	}
	if !status.Running || ruleFired {
		return true
	}
	if !rulesDeclared {
		for _, p := range touched {
			if isStartupAffectingPath(p) {
				return true
			}
		}
	}
	return false
}

// isRuntimeUnavailable recognizes only connection refusal from the runtime
// supervisor. It is safe for callers to retry because the supervisor never
// accepted the request; timeouts and command failures remain non-retryable.
func isRuntimeUnavailable(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}

func openWorkspaceRoot(workdir string) (*os.Root, error) {
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		return nil, err
	}
	return os.OpenRoot(workdir)
}

func writeWorkspaceFile(root *os.Root, clean string, content []byte) error {
	parent := path.Dir(clean)
	if parent != "." {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return fmt.Errorf("create parent: %w", err)
		}
	}
	return root.WriteFile(clean, content, 0o644)
}

func workspaceFileContentChanged(root *os.Root, clean string, next []byte) bool {
	// A size mismatch settles it without reading a possibly large file.
	if info, err := root.Stat(clean); err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(next)) {
		return true
	}
	current, err := root.ReadFile(clean)
	return err != nil || !bytes.Equal(current, next)
}

// restoreAuthoritativeWorkspaceFiles repairs managed source files after a
// reload hook. Hooks may legitimately create runtime output, but they must not
// mutate the submitted source bundle or make the manifest claim hook output as
// the current source digest.
func restoreAuthoritativeWorkspaceFiles(root *os.Root, files []decodedSyncFile) error {
	if _, err := validateAuthoritativeSyncFiles(files); err != nil {
		return err
	}
	for _, file := range files {
		clean := file.Path
		if err := ensureExecPathNoSymlink(root, clean, false); err != nil {
			return err
		}
		if err := ensureExecPathNoSymlink(root, clean, true); err != nil {
			return err
		}
		content := file.Content
		if workspaceFileContentChanged(root, clean, content) {
			if err := writeWorkspaceFile(root, clean, content); err != nil {
				return fmt.Errorf("restore %q: %w", clean, err)
			}
		}
	}
	return nil
}

// prepareExplicitSyncPaths handles file/directory transitions before writes.
func prepareExplicitSyncPaths(root *os.Root, deletions []string, incoming map[string]struct{}) ([]string, error) {
	files := map[string]bool{}
	directories := map[string]bool{}
	for _, deleted := range deletions {
		blocking := false
		for incomingPath := range incoming {
			switch {
			case strings.HasPrefix(incomingPath, deleted+"/"):
				blocking = true
			case strings.HasPrefix(deleted, incomingPath+"/"):
				blocking = true
				for dir := path.Dir(deleted); dir == incomingPath || strings.HasPrefix(dir, incomingPath+"/"); dir = path.Dir(dir) {
					directories[dir] = true
				}
			}
		}
		if !blocking {
			continue
		}
		info, err := root.Lstat(deleted)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || err == nil && info.IsDir() {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := ensureExecPathNoSymlink(root, deleted, true); err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("managed path %q is not a regular file", deleted)
		}
		files[deleted] = true
	}

	// Check the entire removal and write plan before touching a listed file.
	// A directory may contain runtime files outside the synchronization set.
	var removeDirs []string
	dirs := slices.Sorted(maps.Keys(directories))
	slices.Reverse(dirs) // descendants sort after their parents
	for _, dir := range dirs {
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || err == nil && !info.IsDir() {
			delete(directories, dir)
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := ensureExecPathNoSymlink(root, dir, true); err != nil {
			return nil, err
		}
		entries, err := fs.ReadDir(root.FS(), dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			child := path.Join(dir, entry.Name())
			if !files[child] && !directories[child] {
				return nil, fmt.Errorf("cannot replace directory %q: unlisted path %q would remain", dir, child)
			}
		}
		removeDirs = append(removeDirs, dir)
	}
	if len(files) == 0 && len(removeDirs) == 0 {
		return nil, nil
	}
	for _, target := range slices.Sorted(maps.Keys(incoming)) {
		for parent := path.Dir(target); parent != "."; parent = path.Dir(parent) {
			if _, exists := incoming[parent]; exists {
				return nil, fmt.Errorf("cannot write %q: parent %q is also an incoming file", target, parent)
			}
		}
		current := ""
		for part := range strings.SplitSeq(target, "/") {
			current = path.Join(current, part)
			if files[current] || directories[current] {
				break // the original path will be gone by the time we write
			}
			info, err := root.Lstat(current)
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				return nil, err
			}
			if current == target && !info.Mode().IsRegular() || current != target && !info.IsDir() {
				return nil, fmt.Errorf("cannot write %q: conflicting path %q", target, current)
			}
		}
	}

	var removed []string
	for _, file := range slices.Sorted(maps.Keys(files)) {
		didRemove, err := removeManagedWorkspaceFile(root, file)
		if err != nil {
			return nil, err
		}
		if didRemove {
			removed = append(removed, file)
		}
	}
	for _, dir := range removeDirs {
		if err := root.Remove(dir); err != nil {
			return nil, err
		}
	}
	return removed, nil
}

// deleteAuthoritativeWorkspaceCandidates removes requested files and, in
// replacement mode, prunes omitted paths from the previous manifest. The set
// is replayed after reload hooks so they cannot recreate removed source.
func deleteAuthoritativeWorkspaceCandidates(root *os.Root, previous workspaceManifest, found bool, deletePaths []string, incoming map[string]struct{}, explicit bool) ([]string, error) {
	candidates := make(map[string]struct{}, len(previous.Files)+len(deletePaths))
	if !explicit {
		for _, raw := range previous.Files {
			candidates[raw] = struct{}{}
		}
	}
	for _, raw := range deletePaths {
		candidates[raw] = struct{}{}
	}
	paths := make([]string, 0, len(candidates))
	for raw := range candidates {
		paths = append(paths, raw)
	}
	slices.Sort(paths)
	managed := make(map[string]struct{}, len(previous.Files))
	for _, raw := range previous.Files {
		managed[raw] = struct{}{}
	}
	explicitDelete := make(map[string]struct{}, len(deletePaths))
	for _, raw := range deletePaths {
		explicitDelete[raw] = struct{}{}
	}
	deleted := make([]string, 0, len(paths))
	for _, raw := range paths {
		if _, keep := incoming[raw]; keep {
			continue
		}
		if explicit || len(deletePaths) > 0 {
			transition := false
			for target := range incoming {
				if strings.HasPrefix(target, raw+"/") || strings.HasPrefix(raw, target+"/") {
					transition = true
					break
				}
			}
			if transition {
				continue
			}
		}
		// When a valid prior manifest exists, prune stale files that were
		// previously managed alongside any explicitly requested deletions,
		// without deleting unmanaged runtime files (e.g., node_modules).
		if found && !explicit {
			_, wasManaged := managed[raw]
			_, wasRequested := explicitDelete[raw]
			if !wasManaged && !wasRequested {
				continue
			}
		}
		removed, err := removeManagedWorkspaceFile(root, raw)
		if err != nil {
			return nil, fmt.Errorf("delete %q: %w", raw, err)
		}
		if removed {
			deleted = append(deleted, raw)
		}
	}
	return deleted, nil
}

// stampPlainSyncManifest turns a plain sync (no sourceRevision/sourceDigest)
// into an applied revision, so exec and /status keep working and a plain sync
// after an authoritative one no longer leaves a manifest that fails
// verification.
//
// The managed set is the previous manifest's files (when readable) plus every
// written path, minus deleted paths and anything beneath a deleted directory.
// Reserved paths (.git, node_modules, ...) are never managed. The digest is
// computed over the current disk content of that set; paths that no longer
// exist as regular, non-symlinked files drop out. The revision is bumped
// (previous+1, or 1) only when the digest changed; otherwise it is kept.
// pending is written verbatim as the manifest's PendingReloadCommands.
// Nothing is written when there is neither a previous manifest nor a managed
// file (stamped=false).
//
// CAVEAT for authoritative writers (the Apps add-on): the Apps add-on sends
// authoritative syncs numbered by its own counter. Once a plain sync has
// bumped the agent's revision, an authoritative sync whose revision is lower
// than or equal to (with a different digest) the agent's current revision is
// rejected with 409 ("older than the applied revision"). Writers that mix
// both kinds of sync must adopt the sourceRevision returned by /sync (or read
// from /status) and continue numbering from it.
func stampPlainSyncManifest(root *os.Root, previous workspaceManifest, found bool, written, deletedPaths []string, pending []reloadExecution, pendingRestart bool) (workspaceManifest, bool, error) {
	managed := make(map[string]struct{}, len(previous.Files)+len(written))
	if found {
		for _, clean := range previous.Files {
			managed[clean] = struct{}{}
		}
	}
	for _, clean := range written {
		if validateManagedWorkspacePath(clean) == nil {
			managed[clean] = struct{}{}
		}
	}
	for _, removed := range deletedPaths {
		for clean := range managed {
			if clean == removed || strings.HasPrefix(clean, removed+"/") {
				delete(managed, clean)
			}
		}
	}
	paths := make([]string, 0, len(managed))
	for clean := range managed {
		paths = append(paths, clean)
	}
	slices.Sort(paths)
	digester := newSyncDigester()
	files := make([]string, 0, len(paths))
	for _, clean := range paths {
		if err := ensureExecPathNoSymlink(root, clean, true); err != nil {
			// A symlinked managed path cannot be verified; it is no longer
			// managed. Other errors are real I/O failures.
			if errors.Is(err, errExecSymlink) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || strings.Contains(err.Error(), "is not a directory") {
				continue
			}
			return workspaceManifest{}, false, fmt.Errorf("inspect %q: %w", clean, err)
		}
		info, err := root.Lstat(clean)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return workspaceManifest{}, false, fmt.Errorf("inspect %q: %w", clean, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if _, _, err := digester.addFile(root, clean); err != nil {
			return workspaceManifest{}, false, fmt.Errorf("read %q: %w", clean, err)
		}
		files = append(files, clean)
	}
	if !found && len(files) == 0 && !pendingRestart {
		return workspaceManifest{}, false, nil
	}
	digest := digester.sum()
	revision := uint64(1)
	if found {
		revision = previous.SourceRevision
		if digest != normalizeSourceDigest(previous.SourceDigest) {
			if revision == ^uint64(0) {
				return workspaceManifest{}, false, errors.New("workspace revision exhausted")
			}
			revision++
		}
	}
	manifest := workspaceManifest{SourceRevision: revision, SourceDigest: digest, Files: make([]string, 0, len(files))}
	if revision == previous.SourceRevision && found {
		// Unchanged content keeps the recorded digest spelling (an
		// authoritative writer may have used the "sha256:" prefix).
		manifest.SourceDigest = previous.SourceDigest
	}
	manifest.Files = append(manifest.Files, files...)
	manifest.PendingReloadExecutions = slices.Clone(pending)
	manifest.PendingReloadCommands = reloadExecutionsCommands(pending)
	manifest.PendingRestart = pendingRestart
	if err := writeWorkspaceManifest(root, manifest); err != nil {
		return workspaceManifest{}, false, err
	}
	return manifest, true, nil
}

// isStartupAffectingPath is the legacy node-shaped heuristic, used only when
// the template declares no reload rules.
func isStartupAffectingPath(clean string) bool {
	switch path.Base(clean) {
	case "package.json", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml", "bun.lockb", "server.js":
		return true
	}
	return strings.HasPrefix(path.Base(clean), "vite.config.")
}

func (s *agentServer) handleRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorizeControl(w, r) {
		return
	}
	if s.mutationMu != nil {
		s.mutationMu.Lock()
		defer s.mutationMu.Unlock()
	}
	if err := applyRuntimeConfig(r.Context(), s.runtime, s.getRuntimeConfig()); err != nil {
		http.Error(w, "apply runtime config: "+err.Error(), http.StatusBadGateway)
		return
	}
	if err := s.runtime.Restart(r.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"restarted": true})
}

func (s *agentServer) handleEnv(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorizeControl(w, r) {
		return
	}
	var req envRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if s.mutationMu != nil {
		s.mutationMu.Lock()
		defer s.mutationMu.Unlock()
	}
	applied, err := s.runtime.SetEnv(r.Context(), req.Env)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	restarted := false
	if req.Restart {
		if err := s.runtime.Restart(r.Context()); err != nil {
			http.Error(w, "restart: "+err.Error(), http.StatusInternalServerError)
			return
		}
		restarted = true
	}
	writeJSON(w, http.StatusOK, envResponse{Phase: "EnvUpdated", Applied: applied, Restarted: restarted})
}

func (s *agentServer) handleLogs(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeControl(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	logs, err := s.runtime.Logs(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	_, _ = io.WriteString(w, logs)
}

type processStatusResponse struct {
	AttemptID               uint64 `json:"attemptID"`
	AttemptStartedUnixMilli int64  `json:"attemptStartedUnixMilli,omitempty"`
	Configured              bool   `json:"configured"`
	Running                 bool   `json:"running"`
	Port                    string `json:"port,omitempty"`
	PortReachable           bool   `json:"portReachable,omitempty"`
	SourceRevision          uint64 `json:"sourceRevision,omitempty"`
	SourceDigest            string `json:"sourceDigest,omitempty"`
	// SyncEncodings lists the /sync file encodings this agent decodes. A
	// sender must not send base64 entries unless "base64" is listed.
	SyncEncodings []string `json:"syncEncodings,omitempty"`
	// SyncModes lists the /sync modes this agent supports ("full", "delta").
	SyncModes    []string `json:"syncModes,omitempty"`
	AppDir       string   `json:"appDir,omitempty"`
	ConfigDigest string   `json:"configDigest,omitempty"`
}

type runtimeOperations interface {
	Restart(context.Context) error
	ExitContainer(context.Context) error
	Reload(context.Context, []string) error
	SetEnv(context.Context, map[string]string) ([]string, error)
	Logs(context.Context) (string, error)
	Status(context.Context) (processStatusResponse, error)
}

type runtimeConfigApplier interface {
	ApplyConfig(context.Context, sandboxRuntimeConfig) error
}

type runtimeReloadItemsRunner interface {
	ReloadItems(context.Context, []reloadExecution) error
}

func applyRuntimeConfig(ctx context.Context, rt runtimeOperations, cfg sandboxRuntimeConfig) error {
	if applier, ok := rt.(runtimeConfigApplier); ok {
		return applier.ApplyConfig(ctx, cfg)
	}
	return nil
}

func reloadRuntimeItems(ctx context.Context, rt runtimeOperations, items []reloadExecution) error {
	if runner, ok := rt.(runtimeReloadItemsRunner); ok {
		return runner.ReloadItems(ctx, items)
	}
	return rt.Reload(ctx, reloadExecutionsCommands(items))
}

type localRuntime struct {
	supervisor *supervisor
	logs       *ringLog
}

func (r *localRuntime) ApplyConfig(_ context.Context, cfg sandboxRuntimeConfig) error {
	r.supervisor.applyRuntimeConfig(cfg)
	return nil
}
func (r *localRuntime) Restart(ctx context.Context) error { return r.supervisor.restart(ctx) }
func (r *localRuntime) ExitContainer(context.Context) error {
	return errors.New("container exit is unavailable in the in-process runtime adapter")
}
func (r *localRuntime) Reload(ctx context.Context, commands []string) error {
	return r.supervisor.runReloadCommands(ctx, commands)
}
func (r *localRuntime) ReloadItems(ctx context.Context, items []reloadExecution) error {
	return r.supervisor.runReloadExecutions(ctx, items)
}
func (r *localRuntime) SetEnv(_ context.Context, env map[string]string) ([]string, error) {
	return r.supervisor.setEnv(env)
}
func (r *localRuntime) Logs(context.Context) (string, error) {
	return strings.Join(r.logs.lines(), "\n"), nil
}
func (r *localRuntime) Status(context.Context) (processStatusResponse, error) {
	return r.supervisor.status(), nil
}

type httpRuntimeClient struct {
	baseURL string
	token   string
	client  *http.Client
}

func (c *httpRuntimeClient) setAuthHeader(req *http.Request) {
	if token := strings.TrimSpace(c.token); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
}

func (c *httpRuntimeClient) call(ctx context.Context, method, operation string, requestBody, responseBody any) error {
	var body io.Reader
	if requestBody != nil {
		raw, err := json.Marshal(requestBody)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.baseURL, "/")+"/internal/"+operation, body)
	if err != nil {
		return err
	}
	c.setAuthHeader(req)
	if requestBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("runtime supervisor %s: %w", operation, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("runtime supervisor %s rejected request: %s", operation, strings.TrimSpace(string(raw)))
	}
	if responseBody != nil && len(raw) != 0 {
		if err := json.Unmarshal(raw, responseBody); err != nil {
			return err
		}
	}
	return nil
}

func (c *httpRuntimeClient) ApplyConfig(ctx context.Context, cfg sandboxRuntimeConfig) error {
	return c.call(ctx, http.MethodPost, "config", cfg, nil)
}
func (c *httpRuntimeClient) Restart(ctx context.Context) error {
	return c.call(ctx, http.MethodPost, "restart", struct{}{}, nil)
}
func (c *httpRuntimeClient) ExitContainer(ctx context.Context) error {
	return c.call(ctx, http.MethodPost, "exit", struct{}{}, nil)
}
func (c *httpRuntimeClient) Reload(ctx context.Context, commands []string) error {
	return c.call(ctx, http.MethodPost, "reload", map[string]any{"commands": commands}, nil)
}
func (c *httpRuntimeClient) ReloadItems(ctx context.Context, items []reloadExecution) error {
	return c.call(ctx, http.MethodPost, "reload", map[string]any{"commands": reloadExecutionsCommands(items), "items": items}, nil)
}
func (c *httpRuntimeClient) SetEnv(ctx context.Context, env map[string]string) ([]string, error) {
	var response struct {
		Applied []string `json:"applied"`
	}
	err := c.call(ctx, http.MethodPost, "env", map[string]any{"env": env}, &response)
	return response.Applied, err
}
func (c *httpRuntimeClient) Logs(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.baseURL, "/")+"/internal/logs", nil)
	if err != nil {
		return "", err
	}
	c.setAuthHeader(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("runtime supervisor logs: %s", strings.TrimSpace(string(raw)))
	}
	return string(raw), nil
}
func (c *httpRuntimeClient) Status(ctx context.Context) (processStatusResponse, error) {
	var status processStatusResponse
	err := c.call(ctx, http.MethodGet, "status", nil, &status)
	return status, err
}

func authorizeRuntimeInternal(w http.ResponseWriter, r *http.Request, cfg *agentConfig) bool {
	if cfg == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	token := strings.TrimSpace(cfg.RuntimeToken)
	if token == "" {
		if cfg.AllowInsecureControl {
			return true
		}
		http.Error(w, "runtime supervisor token is not configured", http.StatusUnauthorized)
		return false
	}
	if subtleConstantTimeCompare(r.Header.Get("Authorization"), "Bearer "+token) {
		return true
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
	return false
}

func newRuntimeSupervisorServer(supervisor *supervisor, logs *ringLog, exit func(int)) http.Handler {
	if exit == nil {
		exit = os.Exit
	}
	auth := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !authorizeRuntimeInternal(w, r, supervisor.config) {
				return
			}
			next(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/internal/restart", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := supervisor.restart(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"restarted": true})
	}))
	mux.HandleFunc("/internal/exit", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct{}
		if err := decodeBoundedJSON(w, r, 1024, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"exiting": true})
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		go func() {
			time.Sleep(50 * time.Millisecond)
			log.Print("reload strategy container: exiting runtime supervisor")
			exit(0)
		}()
	}))
	mux.HandleFunc("/internal/config", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req sandboxRuntimeConfig
		if err := decodeBoundedJSON(w, r, 64<<10, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		norm, err := normalizeRuntimeConfig(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		supervisor.applyRuntimeConfig(norm)
		writeJSON(w, http.StatusOK, map[string]any{"applied": true, "appDir": norm.normalizedAppDir(), "configDigest": norm.digest()})
	}))
	mux.HandleFunc("/internal/reload", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Commands []string          `json:"commands"`
			Items    []reloadExecution `json:"items,omitempty"`
		}
		if err := decodeBoundedJSON(w, r, 64<<10, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		items := req.Items
		if len(items) == 0 {
			if len(req.Commands) == 0 || len(req.Commands) > 32 {
				http.Error(w, "reload requires 1 to 32 commands", http.StatusBadRequest)
				return
			}
			items = reloadExecutionsFromCommands(req.Commands, supervisor.defaultAppDir())
		}
		if len(items) == 0 || len(items) > 32 {
			http.Error(w, "reload requires 1 to 32 commands", http.StatusBadRequest)
			return
		}
		for _, item := range items {
			if strings.TrimSpace(item.Command) == "" || len(item.Command) > maxRuntimeCommandBytes {
				http.Error(w, "reload command is empty or too large", http.StatusBadRequest)
				return
			}
		}
		baseCtx := supervisor.ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		reloadCtx, cancel := context.WithTimeout(baseCtx, runtimeOperationTimeout)
		defer cancel()
		if err := supervisor.runReloadExecutions(reloadCtx, items); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"reloaded": true})
	}))
	mux.HandleFunc("/internal/env", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Env map[string]string `json:"env"`
		}
		if err := decodeBoundedJSON(w, r, 64<<10, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		applied, err := supervisor.setEnv(req.Env)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"applied": applied})
	}))
	mux.HandleFunc("/internal/logs", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, strings.Join(logs.lines(), "\n"))
	}))
	mux.HandleFunc("/internal/status", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, http.StatusOK, supervisor.status())
	}))
	return mux
}

func decodeBoundedJSON(w http.ResponseWriter, r *http.Request, limit int64, target any) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain one JSON object")
	}
	return nil
}

func (s *agentServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorizeControl(w, r) {
		return
	}
	status, err := s.runtime.Status(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	root, manifestErr := openWorkspaceRoot(s.config.WorkDir)
	if manifestErr == nil {
		manifest, found, readErr := readWorkspaceManifest(root)
		current := readErr == nil && found && !manifestHasPendingReload(manifest) && !manifest.PendingRestart && verifyWorkspaceManifest(root, manifest) == nil
		_ = root.Close()
		if current {
			status.SourceRevision = manifest.SourceRevision
			status.SourceDigest = manifest.SourceDigest
		}
	}
	status.SyncEncodings = slices.Clone(syncEncodings)
	status.SyncModes = slices.Clone(syncModes)
	writeJSON(w, http.StatusOK, status)
}

func (s *agentServer) authorizeControl(w http.ResponseWriter, r *http.Request) bool {
	token := strings.TrimSpace(s.config.ControlToken)
	if token == "" {
		if s.config.AllowInsecureControl {
			return true
		}
		http.Error(w, "dev agent control token is not configured", http.StatusUnauthorized)
		return false
	}
	if subtleConstantTimeCompare(r.Header.Get(controlTokenHeader), token) {
		return true
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
	return false
}

func subtleConstantTimeCompare(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

func cleanWorkspacePath(raw string) (string, error) {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if raw == "" {
		return "", errors.New("path is required")
	}
	if path.IsAbs(raw) {
		return "", fmt.Errorf("absolute path %q is not allowed", raw)
	}
	clean := path.Clean(raw)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("path %q escapes workspace", raw)
	}
	if clean == workspaceManifestName {
		return "", fmt.Errorf("path %q is reserved for the platform sync manifest", raw)
	}
	return clean, nil
}

type supervisor struct {
	config              *agentConfig
	defaultStartCommand string
	logs                *ringLog
	ctx                 context.Context
	// opMu serializes lifecycle operations (start, restart, stop, and reload
	// commands) without blocking status/isRunning/setEnv reads on mu. Always
	// acquire opMu before mu.
	opMu           sync.Mutex
	mu             sync.Mutex
	runtimeConfig  sandboxRuntimeConfig
	cmd            *exec.Cmd
	done           chan struct{}
	attempt        uint64
	attemptStarted time.Time
	// customEnv holds non-secret environment variables set at runtime via
	// /env, merged over the process environment on the next (re)start.
	customEnv map[string]string
}

func (s *supervisor) applyRuntimeConfig(cfg sandboxRuntimeConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runtimeConfig = cfg
	if override := strings.TrimSpace(cfg.StartCommand); override != "" {
		s.config.StartCommand = override
	} else {
		s.config.StartCommand = s.defaultStartCommand
	}
}

func (s *supervisor) defaultAppDir() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runtimeConfig.normalizedAppDir()
}

// detachedRuntimeContext derives a bounded context that is unaffected by an
// inbound HTTP disconnect (for example, a kcp/gateway 504 on /sync) so an
// in-flight reload or restart completes cleanly and retry calls converge.
func detachedRuntimeContext(base context.Context) (context.Context, context.CancelFunc) {
	if base == nil {
		base = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(base), runtimeOperationTimeout)
}

const maxRuntimeEnvKeys = 32

// reservedEnvPrefixes protect the agent's own control plane from being
// overridden through /env or child env merging.
var reservedEnvPrefixes = []string{"RAILGRID_DEV_"}

func hasReservedEnvPrefix(name string) bool {
	return slices.ContainsFunc(reservedEnvPrefixes, func(p string) bool {
		return strings.HasPrefix(name, p)
	})
}

func (s *supervisor) setEnv(env map[string]string) ([]string, error) {
	if len(env) == 0 {
		return nil, fmt.Errorf("at least one environment variable is required")
	}
	if len(env) > maxRuntimeEnvKeys {
		return nil, fmt.Errorf("at most %d environment variables may be set in one call", maxRuntimeEnvKeys)
	}
	for key := range env {
		name := strings.TrimSpace(key)
		if !isValidRuntimeEnvName(name) {
			return nil, fmt.Errorf("invalid environment variable name %q; use letters, digits, and underscores", key)
		}
		if hasReservedEnvPrefix(name) {
			return nil, fmt.Errorf("environment variable %q is reserved for the dev agent", name)
		}
		if isSecretLikeRuntimeEnvName(name) {
			return nil, fmt.Errorf("secret-looking environment variable %q cannot be set through /env", name)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.customEnv == nil {
		s.customEnv = map[string]string{}
	}
	applied := make([]string, 0, len(env))
	for key, value := range env {
		name := strings.TrimSpace(key)
		s.customEnv[name] = value
		applied = append(applied, name)
	}
	sort.Strings(applied)
	return applied, nil
}

func isValidRuntimeEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r == '_':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

func isSecretLikeRuntimeEnvName(name string) bool {
	upper := strings.ToUpper(name)
	for _, marker := range []string{"SECRET", "TOKEN", "PASSWORD", "PASSWD", "APIKEY", "API_KEY", "PRIVATE_KEY", "CREDENTIAL", "ACCESS_KEY"} {
		if strings.Contains(upper, marker) {
			return true
		}
	}
	return upper == "KEY" || strings.HasSuffix(upper, "_KEY")
}

func newSupervisor(ctx context.Context, cfg *agentConfig, logs *ringLog) *supervisor {
	if ctx == nil {
		ctx = context.Background()
	}
	rtCfg, err := defaultRuntimeConfigFromEnv()
	if err != nil {
		rtCfg = sandboxRuntimeConfig{AppDir: "."}
	}
	return &supervisor{
		config:              cfg,
		defaultStartCommand: cfg.StartCommand,
		logs:                logs,
		ctx:                 ctx,
		runtimeConfig:       rtCfg,
	}
}

func (s *supervisor) start(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.config.StartCommand == "" {
		return nil
	}
	return s.startLocked(ctx)
}

func (s *supervisor) restart(_ context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.stopLocked(); err != nil {
		return err
	}
	if s.config.StartCommand == "" {
		return nil
	}
	return s.startLocked(s.ctx)
}

// runReloadCommands executes rule commands sequentially in the workdir,
// logging their output into the same ring buffer as the dev process so the
// caller sees "npm install" progress in /logs. Fails on the first error.
func (s *supervisor) runReloadCommands(ctx context.Context, commands []string) error {
	return s.runReloadExecutions(ctx, reloadExecutionsFromCommands(commands, s.defaultAppDir()))
}

func (s *supervisor) runReloadExecutions(ctx context.Context, items []reloadExecution) error {
	// Serialize reload work with start/restart via opMu so a restart begins a
	// new log epoch after reload exits, while keeping mu free for /status.
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	childEnv := make(map[string]string, len(s.customEnv))
	maps.Copy(childEnv, s.customEnv)
	s.mu.Unlock()
	root, rootErr := openWorkspaceRoot(s.config.WorkDir)
	if rootErr != nil {
		return fmt.Errorf("open workspace for reload: %w", rootErr)
	}
	defer func() { _ = root.Close() }()
	for _, item := range items {
		command := strings.TrimSpace(item.Command)
		relDir, err := cleanExecWorkDir(item.Dir)
		if err != nil {
			return fmt.Errorf("reload command %q invalid dir %q: %w", command, item.Dir, err)
		}
		if err := ensureExecDirectory(root, relDir); err != nil {
			return fmt.Errorf("reload command %q dir %q: %w", command, relDir, err)
		}
		workDir := s.config.WorkDir
		if relDir != "." {
			workDir = filepath.Join(s.config.WorkDir, filepath.FromSlash(relDir))
		}
		prefix := "[railgrid reload]"
		if relDir != "." {
			prefix = fmt.Sprintf("[railgrid reload @ %s]", relDir)
		}
		s.logs.append(prefix + " " + command)
		cmd := shellCommand(ctx, command)
		cmd.Dir = workDir
		cmd.Env = mergeChildEnv(os.Environ(), childEnv, s.config.Port)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		for line := range strings.SplitSeq(strings.TrimRight(string(out), "\n"), "\n") {
			if line != "" {
				s.logs.append(line)
			}
		}
		if err != nil {
			s.logs.append("[railgrid reload] failed: " + err.Error())
			return fmt.Errorf("reload command %q: %w", command, err)
		}
	}
	return nil
}

func (s *supervisor) isRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return processRunning(s.done, s.cmd)
}

func (s *supervisor) status() processStatusResponse {
	s.mu.Lock()
	status := processStatusResponse{
		AttemptID:    s.attempt,
		Configured:   strings.TrimSpace(s.config.StartCommand) != "",
		Running:      processRunning(s.done, s.cmd),
		Port:         strings.TrimSpace(s.config.Port),
		AppDir:       s.runtimeConfig.normalizedAppDir(),
		ConfigDigest: s.runtimeConfig.digest(),
	}
	if !s.attemptStarted.IsZero() {
		status.AttemptStartedUnixMilli = s.attemptStarted.UnixMilli()
	}
	s.mu.Unlock()
	if status.Running && status.Port != "" {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", status.Port), 250*time.Millisecond)
		if err == nil {
			status.PortReachable = true
			_ = conn.Close()
		}
	}
	return status
}

func processRunning(done chan struct{}, cmd *exec.Cmd) bool {
	if cmd == nil || done == nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return true
	}
}

func (s *supervisor) stop() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopLocked()
}

func (s *supervisor) startLocked(ctx context.Context) error {
	if err := os.MkdirAll(s.config.WorkDir, 0o755); err != nil {
		return err
	}
	relDir := s.runtimeConfig.effectiveStartDir()
	startDir := s.config.WorkDir
	if relDir != "" && relDir != "." {
		root, err := openWorkspaceRoot(s.config.WorkDir)
		if err != nil {
			return err
		}
		err = ensureExecDirectory(root, relDir)
		_ = root.Close()
		if err != nil {
			return fmt.Errorf("start directory %q: %w", relDir, err)
		}
		startDir = filepath.Join(s.config.WorkDir, filepath.FromSlash(relDir))
	}
	cmd := shellCommand(ctx, s.config.StartCommand)
	cmd.Dir = startDir
	cmd.Env = mergeChildEnv(os.Environ(), s.customEnv, s.config.Port)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	attempt := s.logs.beginAttempt()
	s.cmd = cmd
	s.attempt = attempt
	s.attemptStarted = time.Now()
	done := make(chan struct{})
	s.done = done
	go s.scanOutput(attempt, stdout)
	go s.scanOutput(attempt, stderr)
	go func() {
		err := cmd.Wait()
		if err != nil && ctx.Err() == nil {
			s.logs.appendAttempt(attempt, "process exited: "+err.Error())
		}
		close(done)
	}()
	return nil
}

// shellCommand runs a Template's start or reload command with the container's
// own environment. The shell is deliberately not a login shell: a login shell
// sources /etc/profile, which on Debian-based images resets PATH to a fixed
// system list and so drops the toolchain the image put on PATH with ENV
// (golang:*-bookworm loses /usr/local/go/bin, and `go` is not found). The
// image's environment, the overlay's env and the runtime env set through
// /env are what a command needs; no profile script adds to them.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	return exec.CommandContext(ctx, "/bin/sh", "-c", command)
}

func sanitizedChildEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if hasReservedEnvPrefix(name) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// mergeChildEnv layers custom runtime env over the sanitized process
// environment. Reserved-prefix names are skipped so custom env cannot touch
// the control plane. When the component declares a dev port, PORT is exported
// for the child unless already set.
func mergeChildEnv(base []string, custom map[string]string, devPort string) []string {
	out := sanitizedChildEnv(base)
	index := make(map[string]int, len(out))
	for i, entry := range out {
		if name, _, ok := strings.Cut(entry, "="); ok {
			index[name] = i
		}
	}
	set := func(name, value string, override bool) {
		if i, ok := index[name]; ok {
			if override {
				out[i] = name + "=" + value
			}
			return
		}
		index[name] = len(out)
		out = append(out, name+"="+value)
	}
	if devPort = strings.TrimSpace(devPort); devPort != "" {
		set("PORT", devPort, false)
	}
	names := make([]string, 0, len(custom))
	for name := range custom {
		if name == "" || hasReservedEnvPrefix(name) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		set(name, custom[name], true)
	}
	return out
}

func (s *supervisor) stopLocked() error {
	if s.cmd == nil || s.cmd.Process == nil {
		return nil
	}
	pid := s.cmd.Process.Pid
	done := s.done
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}
	s.cmd = nil
	s.done = nil
	return nil
}

func (s *supervisor) scanOutput(attempt uint64, r io.Reader) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		s.logs.appendAttempt(attempt, scanner.Text())
	}
}

type ringLog struct {
	mu       sync.Mutex
	limit    int
	attempt  uint64
	linesBuf []string
}

func newRingLog(limit int) *ringLog {
	return &ringLog{limit: limit}
}

func (r *ringLog) append(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.appendLocked(line)
}

func (r *ringLog) beginAttempt() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempt++
	r.linesBuf = nil
	return r.attempt
}

func (r *ringLog) appendAttempt(attempt uint64, line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if attempt != r.attempt {
		return
	}
	r.appendLocked(line)
}

func (r *ringLog) appendLocked(line string) {
	r.linesBuf = append(r.linesBuf, line)
	if len(r.linesBuf) > r.limit {
		copy(r.linesBuf, r.linesBuf[len(r.linesBuf)-r.limit:])
		r.linesBuf = r.linesBuf[:r.limit]
	}
}

func (r *ringLog) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.linesBuf))
	copy(out, r.linesBuf)
	return out
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
