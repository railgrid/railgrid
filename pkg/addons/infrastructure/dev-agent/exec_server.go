//go:build linux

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

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	execRequestMaxBytes = 512 << 10
	// execWorkerInputMaxBytes bounds internal JSON hops after virtual-workspace
	// admission (VW keeps its strict 512 KiB / 64 KiB stdin bounds). The extra
	// headroom covers wrapper metadata and non-HTML JSON escaping (quotes,
	// backslashes, control characters).
	execWorkerInputMaxBytes = 1 << 20
	execResponseMaxBytes    = 4 << 20
	execDefaultTimeout      = 30 * time.Second
	// execMaxTimeout is the infrastructure add-on's exec ceiling
	// (virtual-workspaces/infrastructure ExecMaxTimeoutSeconds): a cold build
	// of a compiled toolchain's dependencies takes minutes. The Template's
	// limit, which the add-on enforces, is usually lower.
	execMaxTimeout         = 10 * time.Minute
	execDefaultOutputBytes = 256 << 10
	execMaxOutputBytes     = 256 << 10
	execMaxStdinBytes      = 64 << 10
	execMaxWorkDirBytes    = 256
	execStartedHeader      = "X-Railgrid-Exec-Started"
	execWorkerArg          = "--exec-worker"
	execHelperStartTimeout = 30 * time.Second
	// A canceled helper may need WaitDelay to reap its child, then the bounded
	// process-tree cleanup pass. Keep slack in one shared grace period for both
	// post-start cancellation and pre-start helper shutdown.
	execCommandWaitDelay        = 2 * time.Second
	execProcessCleanupTimeout   = 2 * time.Second
	execHelperCancelSlack       = 4 * time.Second
	execHelperCancelGrace       = execCommandWaitDelay + execProcessCleanupTimeout + execHelperCancelSlack
	execRejectionInvalidWorkdir = "invalid_workdir"
)

var (
	errExecPathEscape     = errors.New("path escapes execution workspace")
	errExecSourceConflict = errors.New("source revision conflict")
	errExecInvalidWorkdir = errors.New("invalid execution workdir")
	errExecNotDirectory   = errors.New("workdir is not a directory")
	errExecSymlink        = errors.New("symbolic links are not allowed in execution workspace paths")
)

type execResponse struct {
	Phase           string   `json:"phase"`
	Argv            []string `json:"argv,omitempty"`
	WorkDir         string   `json:"workDir"`
	ExitCode        int      `json:"exitCode"`
	TimedOut        bool     `json:"timedOut,omitempty"`
	Cancelled       bool     `json:"cancelled,omitempty"`
	Stdout          string   `json:"stdout,omitempty"`
	Stderr          string   `json:"stderr,omitempty"`
	StdoutTruncated bool     `json:"stdoutTruncated,omitempty"`
	StderrTruncated bool     `json:"stderrTruncated,omitempty"`
	SourceRevision  uint64   `json:"sourceRevision,omitempty"`
	SourceDigest    string   `json:"sourceDigest,omitempty"`
	DurationMS      int64    `json:"durationMs"`
	Error           string   `json:"error,omitempty"`
	CleanupUnproven bool     `json:"cleanupUnproven,omitempty"`
}

// persistentExecRequest is the normal dev-agent protocol. Source files are
// deliberately absent: /sync owns the persistent workspace and this endpoint
// verifies the platform-applied revision/digest before launching argv unless
// AllowUnsynced is explicitly enabled with zero revision and empty digest.
type persistentExecRequest struct {
	Argv           []string `json:"argv"`
	WorkDir        string   `json:"workDir,omitempty"`
	DefaultWorkDir string   `json:"defaultWorkDir,omitempty"`
	TimeoutMS      int      `json:"timeoutMs,omitempty"`
	MaxOutputBytes int      `json:"maxOutputBytes,omitempty"`
	SourceRevision uint64   `json:"sourceRevision,omitempty"`
	SourceDigest   string   `json:"sourceDigest,omitempty"`
	AllowUnsynced  bool     `json:"allowUnsynced,omitempty"`
	// Stdin is ephemeral command input passed only via an in-memory pipe to
	// cmd.Stdin. It must never be echoed, logged, or persisted to disk.
	Stdin string `json:"stdin,omitempty"`
}

// execContext is the non-secret, platform-owned context an executed command
// may see: the component's app port (as PORT, so a command can reach the dev
// server), the component name, and where the executor container's toolchain
// is. It never carries the app's own environment.
type execContext struct {
	Port      string
	Component string
	// Toolchain holds the execToolchainEnv variables the executor container
	// was started with: the image's PATH above all.
	Toolchain map[string]string
}

// execToolchainEnv are the variables a command inherits from the executor
// container when they are set there. They say where the image's toolchain
// and its caches are (golang images put go in /usr/local/go/bin and set
// GOTOOLCHAIN=local; the overlay moves Go's caches to a shared volume), and
// none of them authorizes anything, so a command still sees no credential:
// everything else in the container's environment stays behind.
var execToolchainEnv = []string{
	"PATH",
	"GOROOT", "GOPATH", "GOMODCACHE", "GOCACHE", "GOTOOLCHAIN",
	"CARGO_HOME", "RUSTUP_HOME",
	"JAVA_HOME",
}

// toolchainEnvironment picks the execToolchainEnv variables out of environ.
// PATH keeps only absolute directories, the only kind an executable is
// resolved in; a PATH without one is left out and the default applies.
func toolchainEnvironment(environ []string) map[string]string {
	out := map[string]string{}
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || !slices.Contains(execToolchainEnv, name) || strings.ContainsAny(value, "\x00\n") {
			continue
		}
		if name == "PATH" {
			var dirs []string
			for dir := range strings.SplitSeq(value, string(os.PathListSeparator)) {
				if filepath.IsAbs(dir) {
					dirs = append(dirs, dir)
				}
			}
			value = strings.Join(dirs, string(os.PathListSeparator))
		}
		if value != "" {
			out[name] = value
		}
	}
	return out
}

type statelessExecutor struct {
	workspace     string
	env           execContext
	execute       func(context.Context, string, persistentExecRequest) (execResponse, error)
	startExec     func(context.Context, string, execContext, persistentExecRequest) (execExecution, error)
	exit          func(int)
	mu            sync.Mutex
	execSlotsOnce sync.Once
	execSlots     chan struct{}
	failed        atomic.Bool
}

func (s *statelessExecutor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/internal/exec" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.failed.Load() {
		http.Error(w, "executor is unavailable after an unproven process cleanup", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, execWorkerInputMaxBytes)
	var req persistentExecRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		http.Error(w, "request body must contain one JSON object", http.StatusBadRequest)
		return
	}
	startExec := s.startExec
	if startExec == nil && s.execute == nil {
		startExec = startPersistentExecHelper
	}
	if startExec != nil {
		slots := s.admissionSlots()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-r.Context().Done():
			return
		}
		if r.Context().Err() != nil {
			return
		}
		// Serialize only verification and process launch. The helper acknowledges
		// after cmd.Start, so a later workspace sync cannot invalidate the
		// pre-dispatch fence but may proceed while the command is running.
		s.mu.Lock()
		if r.Context().Err() != nil {
			s.mu.Unlock()
			return
		}
		if s.failed.Load() {
			s.mu.Unlock()
			http.Error(w, "executor is unavailable after an unproven process cleanup", http.StatusServiceUnavailable)
			return
		}
		execCtx, cancelExec := context.WithCancel(r.Context())
		defer cancelExec()
		execution, err := startExec(execCtx, s.workspace, s.env, req)
		if errors.Is(err, errExecCleanupUnproven) {
			// Close admission before another startup can pass the failed check.
			s.failStop()
		}
		s.mu.Unlock()
		if err == nil && s.failed.Load() {
			// Another command proved cleanup uncertain while this helper was
			// starting. Stop this newly admitted tree before acknowledging it.
			cancelExec()
			_, waitErr := execution.Wait(execCtx)
			if errors.Is(waitErr, errExecCleanupUnproven) {
				s.failStop()
			}
			http.Error(w, "executor is unavailable after an unproven process cleanup", http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			s.writeExecStartError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(execStartedHeader, "true")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		result, err := execution.Wait(execCtx)
		if errors.Is(err, errExecCleanupUnproven) {
			// Admission must close before encoding a potentially slow response or
			// releasing this command's slot.
			s.failStop()
		}
		if err != nil {
			result.Phase = "failed"
			result.ExitCode = -1
			result.Error = err.Error()
			result.CleanupUnproven = errors.Is(err, errExecCleanupUnproven)
			if result.Stderr == "" {
				result.Stderr = err.Error()
			}
		}
		_ = json.NewEncoder(w).Encode(result)
		return
	}

	// Keep a synchronous execution hook for focused tests and compatibility
	// callers. Production executor requests use the acknowledged helper path.
	s.mu.Lock()
	if s.failed.Load() {
		s.mu.Unlock()
		http.Error(w, "executor is unavailable after an unproven process cleanup", http.StatusServiceUnavailable)
		return
	}
	execute := s.execute
	if execute == nil {
		execute = func(ctx context.Context, workspace string, req persistentExecRequest) (execResponse, error) {
			return runPersistentExecWithContext(ctx, workspace, s.env, req)
		}
	}
	result, err := execute(r.Context(), s.workspace, req)
	if errors.Is(err, errExecCleanupUnproven) {
		s.failStop()
	}
	s.mu.Unlock()
	if err != nil {
		s.writeExecStartError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *statelessExecutor) admissionSlots() chan struct{} {
	s.execSlotsOnce.Do(func() {
		s.execSlots = make(chan struct{}, execMaxConcurrentCommands)
	})
	return s.execSlots
}

// runExecWorker is the child-process entry point used to isolate each
// command's subreaper and process baseline from other active commands.
func runExecWorker() error {
	writeMessage := func(message execWorkerMessage) error {
		return json.NewEncoder(os.Stdout).Encode(message)
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, execWorkerInputMaxBytes+1))
	if err != nil {
		return fmt.Errorf("read execution helper request: %w", err)
	}
	if len(raw) > execWorkerInputMaxBytes {
		return writeMessage(execWorkerMessage{Phase: "error", Error: "execution helper request is too large"})
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var input execWorkerInput
	if err := decoder.Decode(&input); err != nil {
		return writeMessage(execWorkerMessage{Phase: "error", Error: "invalid execution helper request: " + err.Error()})
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return writeMessage(execWorkerMessage{Phase: "error", Error: "execution helper request must contain one JSON object"})
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	process, err := startPersistentExecWithContext(ctx, input.Workspace, input.Env, input.Request, func() error {
		return writeMessage(execWorkerMessage{Phase: "started"})
	})
	if err != nil {
		_ = writeMessage(execWorkerMessage{
			Phase: "error", Error: err.Error(), CleanupUnproven: errors.Is(err, errExecCleanupUnproven),
			SourceConflict: errors.Is(err, errExecSourceConflict), RejectionCode: execStartRejectionCode(err),
		})
		return nil
	}
	response, runErr := process.wait(ctx)
	message := execWorkerMessage{Phase: "completed", Response: &response}
	if runErr != nil {
		message.Error = runErr.Error()
		message.CleanupUnproven = errors.Is(runErr, errExecCleanupUnproven)
		message.SourceConflict = errors.Is(runErr, errExecSourceConflict)
		response.Error = runErr.Error()
		response.CleanupUnproven = message.CleanupUnproven
		message.Response = &response
	}
	if err := writeMessage(message); err != nil {
		return fmt.Errorf("write execution helper result: %w", err)
	}
	return runErr
}

func (s *statelessExecutor) writeExecStartError(w http.ResponseWriter, err error) {
	if err != nil {
		if errors.Is(err, errExecInvalidWorkdir) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(execStartRejection{RejectionCode: execRejectionInvalidWorkdir, Error: err.Error()})
			return
		}
		// Revision/digest mismatch is a conflict: the caller must wait for the
		// authoritative sync evidence rather than retrying the same command.
		status := http.StatusBadRequest
		if errors.Is(err, errExecCleanupUnproven) {
			status = http.StatusInternalServerError
		} else if errors.Is(err, errExecSourceConflict) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
	}
}

type execStartRejection struct {
	RejectionCode string `json:"rejectionCode"`
	Error         string `json:"error"`
}

// failStop makes cleanup uncertainty terminal for this executor. Continuing to
// accept commands after uncertain cleanup could let escaped work overlap
// unrelated commands; the pod restart restores a clean PID namespace.
func (s *statelessExecutor) failStop() {
	if !s.failed.CompareAndSwap(false, true) {
		return
	}
	exit := s.exit
	if exit == nil {
		exit = os.Exit
	}
	go func() {
		// Give the HTTP server a brief opportunity to flush the cleanup failure
		// to the coordinator before terminating the executor process.
		time.Sleep(10 * time.Millisecond)
		exit(1)
	}()
}

func runPersistentExec(parent context.Context, workspace string, req persistentExecRequest) (execResponse, error) {
	return runPersistentExecWithContext(parent, workspace, execContext{}, req)
}

func runPersistentExecWithContext(parent context.Context, workspace string, execEnv execContext, req persistentExecRequest) (execResponse, error) {
	process, err := startPersistentExecWithContext(parent, workspace, execEnv, req, nil)
	if err != nil {
		return execResponse{}, err
	}
	return process.wait(parent)
}

type persistentExecProcess struct {
	cmd             *exec.Cmd
	waitCh          <-chan error
	marker          string
	processBaseline map[execProcessIdentity]struct{}
	started         time.Time
	timeout         time.Duration
	stdout          *execOutputBuffer
	stderr          *execOutputBuffer
	response        execResponse
}

func startPersistentExecWithContext(parent context.Context, workspace string, execEnv execContext, req persistentExecRequest, onStarted func() error) (*persistentExecProcess, error) {
	if parent == nil {
		parent = context.Background()
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	if err := validatePersistentExecRequest(req); err != nil {
		return nil, err
	}
	rootPath, err := filepath.Abs(strings.TrimSpace(workspace))
	if err != nil || strings.TrimSpace(workspace) == "" {
		return nil, errors.New("execution workspace is required")
	}
	if err := rejectRootSymlink(rootPath); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(rootPath, 0o755); err != nil {
		return nil, fmt.Errorf("create execution workspace: %w", err)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, fmt.Errorf("open execution workspace: %w", err)
	}
	defer func() { _ = root.Close() }()
	effectiveWorkDir := req.WorkDir
	if strings.TrimSpace(effectiveWorkDir) == "" {
		effectiveWorkDir = req.DefaultWorkDir
	}
	workDir, err := cleanExecWorkDir(effectiveWorkDir)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errExecInvalidWorkdir, err)
	}
	if err := ensureExecDirectory(root, workDir); err != nil {
		if errors.Is(err, errExecSymlink) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, errExecNotDirectory) {
			return nil, fmt.Errorf("%w: %w", errExecInvalidWorkdir, err)
		}
		return nil, err
	}
	unsynced := req.AllowUnsynced && req.SourceRevision == 0 && req.SourceDigest == ""
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil {
		return nil, fmt.Errorf("%w: read workspace manifest: %w", errExecSourceConflict, err)
	}
	if unsynced {
		if found && manifestHasPendingReload(manifest) {
			return nil, fmt.Errorf("%w: source revision dependency reload is still pending", errExecSourceConflict)
		}
	} else {
		if !found {
			return nil, fmt.Errorf("%w: source revision is not synchronized: workspace manifest is missing", errExecSourceConflict)
		}
		if manifest.SourceRevision != req.SourceRevision {
			return nil, fmt.Errorf("%w: source revision %d is not the applied source revision %d", errExecSourceConflict, req.SourceRevision, manifest.SourceRevision)
		}
		if normalizeSourceDigest(manifest.SourceDigest) != normalizeSourceDigest(req.SourceDigest) {
			return nil, fmt.Errorf("%w: source digest does not match the applied workspace manifest", errExecSourceConflict)
		}
		if manifestHasPendingReload(manifest) {
			return nil, fmt.Errorf("%w: source revision dependency reload is still pending", errExecSourceConflict)
		}
		if err := verifyWorkspaceManifest(root, manifest); err != nil {
			return nil, fmt.Errorf("%w: workspace manifest verification failed: %w", errExecSourceConflict, err)
		}
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}

	workPath := filepath.Join(rootPath, filepath.FromSlash(workDir))
	env := sanitizedExecEnvironment(workPath, execEnv)
	executable, err := resolveExecExecutable(req.Argv[0], env, workPath)
	if err != nil {
		return nil, err
	}
	outputLimit := boundedExecOutput(req.MaxOutputBytes)
	started := time.Now()
	stdout := newExecOutputBuffer(outputLimit)
	stderr := newExecOutputBuffer(outputLimit)
	cmd := exec.Command(executable, req.Argv[1:]...)
	cmd.Dir = workPath
	cmd.Env = env
	execMarker := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	cmd.Env = append(cmd.Env, "RAILGRID_EXEC_SESSION="+execMarker)
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = execCommandWaitDelay
	if err := enableChildSubreaper(); err != nil {
		return nil, fmt.Errorf("enable child subreaper: %w", err)
	}
	processBaseline, err := captureExecProcessBaseline()
	if err != nil {
		return nil, fmt.Errorf("capture exec process baseline: %w", err)
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %q: %w", req.Argv[0], err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	process := &persistentExecProcess{
		cmd: cmd, waitCh: waitCh, marker: execMarker, processBaseline: processBaseline,
		started: started, timeout: boundedExecTimeout(req.TimeoutMS), stdout: stdout, stderr: stderr,
		response: execResponse{
			Phase: "completed", Argv: append([]string(nil), req.Argv...), WorkDir: workDir,
			ExitCode: -1, SourceRevision: req.SourceRevision, SourceDigest: req.SourceDigest,
		},
	}
	if onStarted != nil {
		if err := onStarted(); err != nil {
			if killErr := killExecProcessGroup(cmd.Process.Pid); killErr != nil {
				return nil, fmt.Errorf("%w: terminate command after start acknowledgement failure: %v", errExecCleanupUnproven, killErr)
			}
			<-waitCh
			if cleanupErr := cleanupExecProcesses(execMarker, processBaseline, execProcessCleanupTimeout); cleanupErr != nil {
				return nil, cleanupErr
			}
			return nil, fmt.Errorf("write execution start acknowledgement: %w", err)
		}
	}
	return process, nil
}

func (p *persistentExecProcess) wait(parent context.Context) (execResponse, error) {
	if parent == nil {
		parent = context.Background()
	}
	timer := time.NewTimer(p.timeout)
	defer timer.Stop()
	response := p.response
	var waitErr error
	select {
	case waitErr = <-p.waitCh:
	case <-timer.C:
		response.Phase = "timed_out"
		response.TimedOut = true
		if err := killExecProcessGroup(p.cmd.Process.Pid); err != nil {
			return execResponse{}, fmt.Errorf("%w: terminate timed-out command: %v", errExecCleanupUnproven, err)
		}
		waitErr = <-p.waitCh
	case <-parent.Done():
		response.Phase = "cancelled"
		response.Cancelled = true
		if err := killExecProcessGroup(p.cmd.Process.Pid); err != nil {
			return execResponse{}, fmt.Errorf("%w: terminate cancelled command: %v", errExecCleanupUnproven, err)
		}
		waitErr = <-p.waitCh
	}
	if err := cleanupExecProcesses(p.marker, p.processBaseline, execProcessCleanupTimeout); err != nil {
		return execResponse{}, err
	}
	reapExitedChildren()
	response.DurationMS = time.Since(p.started).Milliseconds()
	response.Stdout = p.stdout.String()
	response.Stderr = p.stderr.String()
	response.StdoutTruncated = p.stdout.Truncated()
	response.StderrTruncated = p.stderr.Truncated()
	if exitCode, ok := execExitCode(waitErr); ok {
		response.ExitCode = exitCode
	}
	if waitErr != nil && !response.TimedOut && !response.Cancelled {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			response.Error = waitErr.Error()
		}
	}
	return response, nil
}

type execWorkerInput struct {
	Workspace string                `json:"workspace"`
	Env       execContext           `json:"env"`
	Request   persistentExecRequest `json:"request"`
}

type execWorkerMessage struct {
	Phase           string        `json:"phase"`
	Response        *execResponse `json:"response,omitempty"`
	Error           string        `json:"error,omitempty"`
	RejectionCode   string        `json:"rejectionCode,omitempty"`
	CleanupUnproven bool          `json:"cleanupUnproven,omitempty"`
	SourceConflict  bool          `json:"sourceConflict,omitempty"`
}

func execStartRejectionCode(err error) string {
	if errors.Is(err, errExecInvalidWorkdir) {
		return execRejectionInvalidWorkdir
	}
	return ""
}

type execWorkerStartResult struct {
	message execWorkerMessage
	err     error
}

// dev-agent keeps imports strictly to stdlib + golang.org/x/sys
// (TestAgentImportsOnlyTheStandardLibraryAndSys), so this helper stays local.
func marshalJSONNoEscapeHTML(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// startPersistentExecHelper starts one small subreaper process per command.
// That gives each command an isolated process tree for cancellation and
// cleanup while keeping all commands in the same shared workspace/runtime.
func startPersistentExecHelper(ctx context.Context, workspace string, execEnv execContext, req persistentExecRequest) (execExecution, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	raw, err := marshalJSONNoEscapeHTML(execWorkerInput{Workspace: workspace, Env: execEnv, Request: req})
	if err != nil {
		return nil, err
	}
	binary, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate execution helper: %w", err)
	}
	cmd := exec.Command(binary, execWorkerArg)
	cmd.Env = []string{}
	cmd.Stdin = bytes.NewReader(raw)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr := newExecOutputBuffer(16 << 10)
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("open execution helper output: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start execution helper: %w", err)
	}
	reader := bufio.NewReader(stdout)
	started := make(chan execWorkerStartResult, 1)
	go func() {
		message, err := readExecWorkerMessage(reader)
		started <- execWorkerStartResult{message: message, err: err}
	}()
	timer := time.NewTimer(execHelperStartTimeout)
	defer timer.Stop()
	var first execWorkerStartResult
	select {
	case first = <-started:
	case <-ctx.Done():
		return nil, stopExecHelper(cmd, reader, started, false, ctx.Err())
	case <-timer.C:
		return nil, stopExecHelper(cmd, reader, started, false, errors.New("execution helper start acknowledgement timed out"))
	}
	if first.err != nil {
		stopErr := stopExecHelper(cmd, reader, started, true, first.err)
		return nil, fmt.Errorf("%w: execution helper failed before start: %v", errExecCleanupUnproven, stopErr)
	}
	message := first.message
	if message.Phase != "started" {
		if message.Phase != "error" || message.Error == "" {
			stopErr := stopExecHelper(cmd, reader, started, true, errors.New("execution helper returned an invalid start acknowledgement"))
			return nil, fmt.Errorf("%w: %v", errExecCleanupUnproven, stopErr)
		}
		waitErr := cmd.Wait()
		if message.Error == "" {
			message.Error = "execution helper did not acknowledge process start"
		}
		if message.CleanupUnproven || waitErr != nil {
			return nil, fmt.Errorf("%w: %s", errExecCleanupUnproven, message.Error)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if message.SourceConflict {
			return nil, fmt.Errorf("%w: %s", errExecSourceConflict, message.Error)
		}
		if message.RejectionCode == execRejectionInvalidWorkdir {
			return nil, fmt.Errorf("%w: %s", errExecInvalidWorkdir, message.Error)
		}
		return nil, errors.New(message.Error)
	}
	return &execWorkerExecution{cmd: cmd, reader: reader, stderr: stderr}, nil
}

func readExecWorkerMessage(reader *bufio.Reader) (execWorkerMessage, error) {
	line := make([]byte, 0, 4096)
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > execResponseMaxBytes {
			return execWorkerMessage{}, errors.New("execution helper response is too large")
		}
		line = append(line, fragment...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return execWorkerMessage{}, err
		}
		break
	}
	var message execWorkerMessage
	if err := json.Unmarshal(line, &message); err != nil {
		return execWorkerMessage{}, fmt.Errorf("decode execution helper response: %w", err)
	}
	return message, nil
}

func stopExecHelper(cmd *exec.Cmd, reader *bufio.Reader, started <-chan execWorkerStartResult, alreadyRead bool, cause error) error {
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan error, 1)
	go func() {
		// The start-frame reader owns the stream until it returns. Drain any
		// completion frame after that so the helper cannot block writing it.
		if !alreadyRead {
			<-started
		}
		_, _ = io.Copy(io.Discard, reader)
		done <- cmd.Wait()
	}()
	timer := time.NewTimer(execHelperCancelGrace)
	defer timer.Stop()
	select {
	case waitErr := <-done:
		if waitErr != nil {
			return fmt.Errorf("%w: stop execution helper after %v: %v", errExecCleanupUnproven, cause, waitErr)
		}
		return cause
	case <-timer.C:
		// The helper owns command descendants in a separate process group and
		// must finish its own cleanup. Killing only the helper cannot prove that
		// cleanup, so force a fail-stop of the executor's container.
		_ = killExecProcessGroup(cmd.Process.Pid)
		return fmt.Errorf("%w: execution helper did not stop after %v", errExecCleanupUnproven, cause)
	}
}

type execWorkerWaitResult struct {
	response execResponse
	err      error
}

type execWorkerExecution struct {
	cmd    *exec.Cmd
	reader *bufio.Reader
	stderr *execOutputBuffer
	once   sync.Once
	result execWorkerWaitResult
}

func (e *execWorkerExecution) Wait(ctx context.Context) (execResponse, error) {
	e.once.Do(func() {
		done := make(chan execWorkerWaitResult, 1)
		go func() {
			message, err := readExecWorkerMessage(e.reader)
			waitErr := e.cmd.Wait()
			if err != nil {
				if e.stderr.String() != "" {
					err = fmt.Errorf("%w (helper stderr: %s)", err, strings.TrimSpace(e.stderr.String()))
				} else if waitErr != nil {
					err = fmt.Errorf("%w (helper exit: %v)", err, waitErr)
				}
				done <- execWorkerWaitResult{err: fmt.Errorf("%w: execution helper failed: %v", errExecCleanupUnproven, err)}
				return
			}
			if message.Phase != "completed" || message.Response == nil {
				done <- execWorkerWaitResult{err: fmt.Errorf("%w: execution helper returned an invalid completion frame", errExecCleanupUnproven)}
				return
			}
			result := execWorkerWaitResult{response: *message.Response}
			if message.Error != "" {
				if message.CleanupUnproven {
					result.err = fmt.Errorf("%w: %s", errExecCleanupUnproven, message.Error)
				} else if message.SourceConflict {
					result.err = fmt.Errorf("%w: %s", errExecSourceConflict, message.Error)
				} else {
					result.err = errors.New(message.Error)
				}
			} else if waitErr != nil {
				result.err = fmt.Errorf("execution helper exited: %w", waitErr)
			}
			done <- result
		}()
		if ctx == nil {
			e.result = <-done
			return
		}
		select {
		case e.result = <-done:
		case <-ctx.Done():
			// Let the helper handle SIGTERM, cancel its command, and prove its
			// descendant cleanup before the executor considers it finished.
			_ = e.cmd.Process.Signal(syscall.SIGTERM)
			timer := time.NewTimer(execHelperCancelGrace)
			defer timer.Stop()
			select {
			case e.result = <-done:
			case <-timer.C:
				_ = killExecProcessGroup(e.cmd.Process.Pid)
				e.result = execWorkerWaitResult{err: fmt.Errorf("%w: execution helper did not stop after cancellation", errExecCleanupUnproven)}
			}
		}
	})
	return e.result.response, e.result.err
}

func validatePersistentExecRequest(req persistentExecRequest) error {
	if len(req.Argv) == 0 || strings.TrimSpace(req.Argv[0]) == "" {
		return errors.New("argv must contain an executable")
	}
	if len(req.Argv) > 128 {
		return errors.New("argv contains too many arguments")
	}
	for i, arg := range req.Argv {
		if strings.ContainsRune(arg, '\x00') {
			return fmt.Errorf("argv[%d] contains NUL", i)
		}
		if len([]byte(arg)) > 16<<10 {
			return fmt.Errorf("argv[%d] is too large", i)
		}
	}
	if len(req.Stdin) > execMaxStdinBytes {
		return fmt.Errorf("stdin exceeds %d bytes", execMaxStdinBytes)
	}
	if !req.AllowUnsynced || req.SourceRevision != 0 || req.SourceDigest != "" {
		if req.SourceRevision == 0 {
			return errors.New("source revision is required")
		}
		digest := normalizeSourceDigest(req.SourceDigest)
		if len(digest) != sha256.Size*2 {
			return errors.New("source digest is required")
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return errors.New("source digest must be a SHA-256 hex digest")
		}
	}
	if req.TimeoutMS < 0 || (req.TimeoutMS > 0 && time.Duration(req.TimeoutMS)*time.Millisecond > execMaxTimeout) {
		return fmt.Errorf("timeout must be between 1ms and %s", execMaxTimeout)
	}
	if req.MaxOutputBytes < 0 || req.MaxOutputBytes > execMaxOutputBytes {
		return fmt.Errorf("maxOutputBytes must be between 1 and %d", execMaxOutputBytes)
	}
	return nil
}

func cleanExecPath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsRune(raw, '\x00') || strings.ContainsRune(raw, '\\') {
		return "", errors.New("workspace path must be non-empty and use slash-separated components")
	}
	if path.IsAbs(raw) {
		return "", errExecPathEscape
	}
	for _, part := range strings.Split(raw, "/") {
		if part == ".." {
			return "", errExecPathEscape
		}
		switch strings.ToLower(part) {
		case ".git", "node_modules", ".assistant-snapshots":
			return "", fmt.Errorf("workspace path contains reserved component %q", part)
		}
	}
	clean := path.Clean(raw)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", errExecPathEscape
	}
	if clean == workspaceManifestName {
		return "", fmt.Errorf("workspace path %q is reserved for the platform sync manifest", raw)
	}
	return clean, nil
}

func cleanExecWorkDir(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ".", nil
	}
	if len([]byte(raw)) > execMaxWorkDirBytes {
		return "", fmt.Errorf("workdir exceeds %d bytes", execMaxWorkDirBytes)
	}
	if path.Clean(raw) == "." {
		for _, part := range strings.Split(raw, "/") {
			if part == ".." {
				return "", errExecPathEscape
			}
		}
		return ".", nil
	}
	return cleanExecPath(raw)
}

func ensureExecDirectory(root *os.Root, clean string) error {
	if clean == "." {
		return nil
	}
	if err := ensureExecPathNoSymlink(root, clean, true); err != nil {
		return err
	}
	info, err := root.Stat(clean)
	if err != nil {
		return fmt.Errorf("workdir %q: %w", clean, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: workdir %q", errExecNotDirectory, clean)
	}
	return nil
}

func ensureExecPathNoSymlink(root *os.Root, clean string, includeTarget bool) error {
	parts := strings.Split(clean, "/")
	for index, part := range parts {
		current := strings.Join(parts[:index+1], "/")
		info, err := root.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errExecSymlink
		}
		if index < len(parts)-1 && !info.IsDir() {
			return fmt.Errorf("workspace path component %q is not a directory", part)
		}
		if index == len(parts)-1 && !includeTarget {
			return nil
		}
	}
	return nil
}

func rejectRootSymlink(rootPath string) error {
	rootPath = filepath.Clean(rootPath)
	current := filepath.VolumeName(rootPath)
	if strings.HasPrefix(rootPath, string(filepath.Separator)) {
		current += string(filepath.Separator)
	}
	for _, part := range strings.Split(strings.TrimPrefix(rootPath, current), string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errExecSymlink
		}
	}
	return nil
}

func sanitizedExecEnvironment(workDir string, execEnv execContext) []string {
	// Never inherit the agent's environment: it may contain the control token
	// or add-on/runtime credentials. Keep this server-owned and deterministic.
	// This is not a container boundary: the child shares the component's mounts,
	// network and PID namespace, so deployment-level secret/credential exposure
	// must be handled by the dev workload itself. The app's own environment
	// (user env, secrets) is deliberately never forwarded; only the
	// platform-configured app port and component name are added.
	values := map[string]string{
		"HOME":             "/tmp",
		"LANG":             "C.UTF-8",
		"NPM_CONFIG_CACHE": "/tmp/railgrid-cache/npm",
		"PATH":             "/usr/local/go/bin:/go/bin:/usr/local/bin:/usr/bin:/bin",
		"PWD":              workDir,
		"TMPDIR":           "/tmp",
	}
	// The container's toolchain variables replace the defaults; the dev
	// server's port and the component name below are the platform's own.
	maps.Copy(values, toolchainEnvironment(toolchainEntries(execEnv.Toolchain)))
	if port := strings.TrimSpace(execEnv.Port); validExecPort(port) {
		values["PORT"] = port
	}
	if component := strings.TrimSpace(execEnv.Component); component != "" && !strings.ContainsAny(component, "\x00\n") {
		values["RAILGRID_COMPONENT"] = component
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+values[key])
	}
	return env
}

// toolchainEntries renders a Toolchain map as environment entries, so a
// context decoded from the execution helper's input passes through the same
// filter as the executor's own environment.
func toolchainEntries(toolchain map[string]string) []string {
	out := make([]string, 0, len(toolchain))
	for name, value := range toolchain {
		out = append(out, name+"="+value)
	}
	return out
}

// validExecPort accepts only a decimal TCP port so a malformed configuration
// value is dropped rather than handed to commands.
func validExecPort(port string) bool {
	value, err := strconv.Atoi(port)
	return err == nil && value > 0 && value <= 65535 && strconv.Itoa(value) == port
}

func resolveExecExecutable(name string, env []string, workDir string) (string, error) {
	if strings.TrimSpace(name) == "" || strings.ContainsRune(name, '\x00') {
		return "", errors.New("argv executable is invalid")
	}
	if strings.Contains(name, "/") {
		if filepath.IsAbs(name) {
			return name, nil
		}
		clean, err := cleanExecPath(name)
		if err != nil {
			return "", err
		}
		return filepath.Join(workDir, filepath.FromSlash(clean)), nil
	}
	pathValue := ""
	for _, value := range env {
		if strings.HasPrefix(value, "PATH=") {
			pathValue = strings.TrimPrefix(value, "PATH=")
			break
		}
	}
	if pathValue == "" {
		return "", errors.New("argv executable must be absolute or PATH must be supplied explicitly")
	}
	for _, directory := range strings.Split(pathValue, string(os.PathListSeparator)) {
		if directory == "" || !filepath.IsAbs(directory) {
			return "", errors.New("execution PATH entries must be absolute")
		}
		candidate := filepath.Join(directory, name)
		info, err := os.Stat(candidate)
		if err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("executable %q was not found in explicit PATH", name)
}

func boundedExecTimeout(timeoutMS int) time.Duration {
	if timeoutMS <= 0 {
		return execDefaultTimeout
	}
	return time.Duration(timeoutMS) * time.Millisecond
}

func boundedExecOutput(max int) int {
	if max <= 0 {
		return execDefaultOutputBytes
	}
	return max
}

type execOutputBuffer struct {
	bytes.Buffer
	limit     int
	truncated bool
}

func newExecOutputBuffer(limit int) *execOutputBuffer {
	return &execOutputBuffer{limit: limit}
}

func (b *execOutputBuffer) Write(data []byte) (int, error) {
	if b.limit <= b.Len() {
		b.truncated = b.truncated || len(data) > 0
		return len(data), nil
	}
	remaining := b.limit - b.Len()
	if len(data) > remaining {
		_, _ = b.Buffer.Write(data[:remaining])
		b.truncated = true
		return len(data), nil
	}
	return b.Buffer.Write(data)
}

// ReadFrom shadows bytes.Buffer.ReadFrom. os/exec copies pipe output through
// io.ReaderFrom when the destination advertises it; delegating to the embedded
// bytes.Buffer would bypass Write's bound entirely.
func (b *execOutputBuffer) ReadFrom(reader io.Reader) (int64, error) {
	var total int64
	buf := make([]byte, 32<<10)
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			written, _ := b.Write(buf[:n])
			total += int64(written)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return total, nil
			}
			return total, err
		}
	}
}

func (b *execOutputBuffer) Truncated() bool { return b.truncated }

func execExitCode(err error) (int, bool) {
	if err == nil {
		return 0, true
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return -1, false
	}
	if status, ok := exitErr.Sys().(syscall.WaitStatus); ok {
		if status.Exited() {
			return status.ExitStatus(), true
		}
		if status.Signaled() {
			return 128 + int(status.Signal()), true
		}
	}
	return -1, true
}
