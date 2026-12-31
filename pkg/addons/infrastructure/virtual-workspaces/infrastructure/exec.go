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

package infrastructure

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// ExecAction is the lifecycle operation requested by an exec call. Commands
// are asynchronous at the coordinator: start/poll/cancel dispatch to the live
// component agent without holding an HTTP request open for the whole
// workload. Run is the synchronous convenience over the same lifecycle: the
// provider starts the command and polls it until it reaches a terminal state
// or the bounded wait budget expires.
type ExecAction string

const (
	ExecActionStart  ExecAction = "start"
	ExecActionRun    ExecAction = "run"
	ExecActionPoll   ExecAction = "poll"
	ExecActionCancel ExecAction = "cancel"
)

const (
	// These are provider ceilings. A TemplateVerbsExec may raise the
	// timeout up to the maximum (a compiled toolchain's cold build takes
	// minutes) and lower the output, but never go past either.
	ExecDefaultTimeoutSeconds = 120
	ExecMaxTimeoutSeconds     = 600
	ExecDefaultOutputBytes    = 256 << 10
	ExecMaxOutputBytes        = 256 << 10
	ExecMaxStdinBytes         = 64 << 10

	execMaxBodyBytes       = 512 << 10
	execMaxArgv            = 64
	execMaxArgBytes        = 4096
	execMaxWorkdirBytes    = 256
	execMaxDigestBytes     = 128
	execMaxIdentifierBytes = 128
	// ExecRejectionInvalidWorkdir identifies a pre-start working-directory
	// rejection. A result carrying it has no process exit code.
	ExecRejectionInvalidWorkdir = "invalid_workdir"
)

var errExecInvalidWorkdir = errors.New("invalid execution workdir")

// ExecRequest is the JSON body accepted by the component /exec route. Start
// and run carry the durable source revision/digest applied by /sync; the
// persistent executor runs against that live component workspace. When both
// are omitted the handler resolves the component's currently applied
// revision/digest from the dev agent's /status. Poll carries a session ID.
// Cancel carries a session ID for compatibility, or a request ID to target
// the same deterministic session as its START even when the START response
// was lost.
type ExecRequest struct {
	Action         ExecAction `json:"action"`
	SessionID      string     `json:"sessionID,omitempty"`
	RequestID      string     `json:"requestID,omitempty"`
	SourceRevision uint64     `json:"sourceRevision,omitempty"`
	Argv           []string   `json:"argv,omitempty"`
	Workdir        string     `json:"workdir,omitempty"`
	TimeoutSeconds int32      `json:"timeoutSeconds,omitempty"`
	SourceDigest   string     `json:"sourceDigest,omitempty"`
	// Stdin is ephemeral command input forwarded in memory only to the
	// executor's cmd.Stdin pipe. It is bounded to ExecMaxStdinBytes and must
	// never be echoed, logged, or persisted.
	Stdin string `json:"stdin,omitempty"`
}

// ExecResult is the bounded response returned by an Executor. Output is
// truncated by the data-plane handler to the declared capability ceiling.
// SourceRevision/SourceDigest are stamped by the handler on start and run
// responses so callers know which applied workspace revision the command runs
// against (explicitly supplied or resolved from the component status).
type ExecResult struct {
	SessionID string `json:"sessionID,omitempty"`
	RequestID string `json:"requestID,omitempty"`
	State     string `json:"state"`
	ExitCode  *int32 `json:"exitCode,omitempty"`
	// RejectionCode identifies a pre-start rejection, not a terminal process status.
	RejectionCode  string `json:"rejectionCode,omitempty"`
	Stdout         string `json:"stdout,omitempty"`
	Stderr         string `json:"stderr,omitempty"`
	Truncated      bool   `json:"truncated,omitempty"`
	SourceRevision uint64 `json:"sourceRevision,omitempty"`
	SourceDigest   string `json:"sourceDigest,omitempty"`
}

// ExecCall is the executor-facing request. It includes the already-authorized
// instance and the provider-owned contract capability, but never includes the
// caller bearer token or the runtime control token.
type ExecCall struct {
	Workspace  string
	Resource   string
	Name       string
	Component  string
	Instance   *unstructured.Unstructured
	Capability *infrav1alpha1.TemplateVerbsExec
	// WorkingDir is the absolute working directory from the matching
	// development component (defaulting to /workspace).
	WorkingDir string
	// WorkspacePath is the project-relative component prefix used when the
	// caller computed SourceDigest. It comes from the platform-owned Template.
	WorkspacePath string
	// CallerKey is a one-way digest of the caller's identity as kcp stamped
	// it (there is no caller credential on a verb). It binds poll/cancel to
	// the principal that started the session without exposing anything about
	// that principal to the live component agent.
	CallerKey string
	// RuntimeNamespace is read from the instance status at the contract's
	// RuntimeNamespacePath. It is provider-resolved and never request supplied.
	RuntimeNamespace string
	// ControlTarget is the live development component's control Service. It is
	// resolved from the platform-owned instance status and contract; callers
	// cannot select or override it. PersistentExecutor uses it for /exec.
	ControlTarget  ResolvedTarget
	AllowUnsynced  bool
	Request        ExecRequest
	IdempotencyKey string
}

// execCallerKey derives ExecCall.CallerKey from the caller: the user name kcp
// authenticated, plus the logical cluster a ServiceAccount lives in, so two
// workspaces' identically named ServiceAccounts never share a session.
func execCallerKey(caller user.Info) string {
	sum := sha256.Sum256([]byte(clusterOf(caller) + "\x00" + caller.GetName()))
	return fmt.Sprintf("%x", sum[:])
}

// Executor starts, polls, and cancels isolated command runs. Each method must
// honor ctx cancellation. Implementations deduplicate starts by
// ExecCall.IdempotencyKey and retain bounded runtime records across worker
// restarts so provider replicas remain interchangeable.
type Executor interface {
	Start(context.Context, ExecCall) (ExecResult, error)
	Poll(context.Context, ExecCall) (ExecResult, error)
	Cancel(context.Context, ExecCall) (ExecResult, error)
}

type execLimits struct {
	timeoutSeconds int32
	outputBytes    int
}

func limitsForCapability(capability *infrav1alpha1.TemplateVerbsExec) (execLimits, error) {
	limits := execLimits{
		timeoutSeconds: ExecDefaultTimeoutSeconds,
		outputBytes:    ExecDefaultOutputBytes,
	}
	if capability == nil {
		return limits, fmt.Errorf("component does not declare an exec capability")
	}
	if capability.MaxTimeoutSeconds > ExecMaxTimeoutSeconds || capability.MaxTimeoutSeconds < 0 {
		return limits, fmt.Errorf("exec maxTimeoutSeconds must be between 0 and %d", ExecMaxTimeoutSeconds)
	}
	if capability.MaxOutputBytes > ExecMaxOutputBytes || capability.MaxOutputBytes < 0 {
		return limits, fmt.Errorf("exec maxOutputBytes must be between 0 and %d", ExecMaxOutputBytes)
	}
	if capability.MaxTimeoutSeconds != 0 {
		limits.timeoutSeconds = capability.MaxTimeoutSeconds
	}
	if capability.MaxOutputBytes != 0 {
		limits.outputBytes = int(capability.MaxOutputBytes)
	}
	return limits, nil
}

func decodeExecRequest(w http.ResponseWriter, r *http.Request, capability *infrav1alpha1.TemplateVerbsExec) (ExecRequest, string, error) {
	limits, err := limitsForCapability(capability)
	if err != nil {
		return ExecRequest{}, "", err
	}
	r.Body = http.MaxBytesReader(w, r.Body, execMaxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var req ExecRequest
	if err := dec.Decode(&req); err != nil {
		return ExecRequest{}, "", fmt.Errorf("decode exec request: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return ExecRequest{}, "", fmt.Errorf("exec request must contain one JSON object")
		}
		return ExecRequest{}, "", fmt.Errorf("decode trailing exec request data: %w", err)
	}

	action := req.Action
	if action != ExecActionStart && action != ExecActionRun && action != ExecActionPoll && action != ExecActionCancel {
		return ExecRequest{}, "", fmt.Errorf("action must be %q, %q, %q, or %q", ExecActionStart, ExecActionRun, ExecActionPoll, ExecActionCancel)
	}
	if len(req.SessionID) > execMaxIdentifierBytes || len(req.RequestID) > execMaxIdentifierBytes {
		return ExecRequest{}, "", fmt.Errorf("sessionID and requestID must be at most %d bytes", execMaxIdentifierBytes)
	}
	if strings.IndexByte(req.SessionID, 0) >= 0 || strings.IndexByte(req.RequestID, 0) >= 0 {
		return ExecRequest{}, "", fmt.Errorf("sessionID and requestID must not contain NUL")
	}
	if len(req.Workdir) > execMaxWorkdirBytes {
		return ExecRequest{}, "", fmt.Errorf("%w: workdir must be at most %d bytes", errExecInvalidWorkdir, execMaxWorkdirBytes)
	}
	if req.Workdir != "" {
		if _, err := normalizeExecWorkdir(req.Workdir); err != nil {
			return ExecRequest{}, "", fmt.Errorf("%w: workdir: %w", errExecInvalidWorkdir, err)
		}
	}
	if len(req.SourceDigest) > execMaxDigestBytes || strings.IndexByte(req.SourceDigest, 0) >= 0 {
		return ExecRequest{}, "", fmt.Errorf("sourceDigest must be at most %d bytes and contain no NUL", execMaxDigestBytes)
	}

	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(key) > execMaxIdentifierBytes || strings.IndexByte(key, 0) >= 0 {
		return ExecRequest{}, "", fmt.Errorf("Idempotency-Key must be at most %d bytes and contain no NUL", execMaxIdentifierBytes)
	}
	if action == ExecActionStart || action == ExecActionRun {
		if key == "" && action == ExecActionRun {
			// Run is a one-shot convenience: a caller that does not intend to
			// retry need not mint a key. A body requestID doubles as the key;
			// otherwise a random 128-bit key is generated. Start keeps the key
			// mandatory because its caller must be able to retry idempotently.
			key = req.RequestID
			if key == "" {
				generated, err := newExecIdempotencyKey()
				if err != nil {
					return ExecRequest{}, "", err
				}
				key = generated
			}
		}
		if key == "" {
			return ExecRequest{}, "", fmt.Errorf("Idempotency-Key is required for start")
		}
		if req.RequestID != "" && req.RequestID != key {
			return ExecRequest{}, "", fmt.Errorf("requestID must match Idempotency-Key")
		}
		req.RequestID = key
		if req.SessionID != "" {
			return ExecRequest{}, "", fmt.Errorf("sessionID is not accepted for %s", action)
		}
		if len(req.Argv) == 0 || len(req.Argv) > execMaxArgv {
			return ExecRequest{}, "", fmt.Errorf("%s argv must contain between 1 and %d arguments", action, execMaxArgv)
		}
		for i, arg := range req.Argv {
			if arg == "" || len(arg) > execMaxArgBytes || strings.IndexByte(arg, 0) >= 0 {
				return ExecRequest{}, "", fmt.Errorf("%s argv[%d] must be non-empty, at most %d bytes, and contain no NUL", action, i, execMaxArgBytes)
			}
		}
		// Omitting BOTH selects the component's currently applied revision
		// (resolved by the handler from the dev agent status). Supplying only
		// one is ambiguous and rejected.
		if req.SourceRevision != 0 && req.SourceDigest == "" {
			return ExecRequest{}, "", fmt.Errorf("sourceDigest is required for %s when sourceRevision is set (omit both to use the applied revision)", action)
		}
		if req.SourceRevision == 0 && req.SourceDigest != "" {
			return ExecRequest{}, "", fmt.Errorf("sourceRevision is required for %s when sourceDigest is set (omit both to use the applied revision)", action)
		}
		if req.TimeoutSeconds < 0 || req.TimeoutSeconds > limits.timeoutSeconds {
			return ExecRequest{}, "", fmt.Errorf("timeoutSeconds must be between 0 and %d", limits.timeoutSeconds)
		}
		if len(req.Stdin) > ExecMaxStdinBytes {
			return ExecRequest{}, "", fmt.Errorf("stdin must be at most %d bytes", ExecMaxStdinBytes)
		}
	} else {
		if action == ExecActionPoll && req.SessionID == "" {
			return ExecRequest{}, "", fmt.Errorf("sessionID is required for %s", action)
		}
		if action == ExecActionCancel && req.SessionID == "" && req.RequestID == "" {
			return ExecRequest{}, "", fmt.Errorf("sessionID or requestID is required for %s", action)
		}
		if len(req.Argv) != 0 || req.Workdir != "" || req.TimeoutSeconds != 0 || req.SourceRevision != 0 || req.SourceDigest != "" || req.Stdin != "" {
			return ExecRequest{}, "", fmt.Errorf("%s accepts only sessionID and optional requestID", action)
		}
		if action == ExecActionCancel && req.RequestID != "" && key != "" && key != req.RequestID {
			return ExecRequest{}, "", fmt.Errorf("requestID must match Idempotency-Key for cancel")
		}
		if key == "" {
			key = req.RequestID
		}
	}
	return req, key, nil
}

func normalizeExecWorkdir(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "." {
		return value, nil
	}
	return normalizeExecPath(value)
}

func normalizeExecPath(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("must not be empty")
	}
	if strings.Contains(value, "\\") || strings.HasPrefix(value, "/") || strings.ContainsRune(value, '\x00') {
		return "", fmt.Errorf("must be workspace-relative")
	}
	clean := path.Clean(value)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("escapes the workspace")
	}
	return clean, nil
}

func boundExecResult(result ExecResult, outputBytes int) ExecResult {
	if outputBytes < 0 {
		outputBytes = 0
	}
	remaining := outputBytes
	if len(result.Stdout) > remaining {
		result.Stdout = result.Stdout[:remaining]
		result.Stderr = ""
		result.Truncated = true
		return result
	}
	remaining -= len(result.Stdout)
	if len(result.Stderr) > remaining {
		result.Stderr = result.Stderr[:remaining]
		result.Truncated = true
	}
	return result
}
