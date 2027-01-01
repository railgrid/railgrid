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
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

type persistentRuntimeRoundTripper struct {
	mu                sync.Mutex
	request           *http.Request
	lastRequest       execCoordinatorRequest
	records           map[string]execCoordinatorRequest
	lostFirstResponse bool
	terminalResult    *ExecResult
	calls             int
}

func (t *persistentRuntimeRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	var request execCoordinatorRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls++
	t.request = r.Clone(r.Context())
	t.lastRequest = request
	if t.records == nil {
		t.records = map[string]execCoordinatorRequest{}
	}
	if request.Action == ExecActionStart {
		if previous, found := t.records[request.SessionID]; found && previous.Fingerprint != request.Fingerprint {
			return workerResponse(r, http.StatusConflict, `idempotency conflict`), nil
		}
		t.records[request.SessionID] = request
		if t.lostFirstResponse {
			t.lostFirstResponse = false
			return nil, errors.New("connection reset after worker persisted start")
		}
	}
	exit := int32(0)
	result := ExecResult{SessionID: request.SessionID, RequestID: request.RequestID, State: "succeeded", ExitCode: &exit, Stdout: "ok\n"}
	if t.terminalResult != nil {
		result = *t.terminalResult
	}
	body, _ := json.Marshal(result)
	return workerResponse(r, http.StatusOK, string(body)), nil
}

func workerResponse(request *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status, Status: http.StatusText(status), Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(body)), Request: request,
	}
}

type persistentTestRuntime struct {
	transport *persistentRuntimeRoundTripper
}

func (r *persistentTestRuntime) Host() string                          { return "https://runtime.example" }
func (r *persistentTestRuntime) Transport() (http.RoundTripper, error) { return r.transport, nil }
func (r *persistentTestRuntime) ControlToken(context.Context, string, string) (string, error) {
	return "control-token", nil
}
func (r *persistentTestRuntime) RecordActivity(context.Context, *unstructured.Unstructured) error {
	return nil
}

func persistentTestCall() ExecCall {
	return ExecCall{
		Workspace: "ws", Resource: "applications", Name: "app", Component: "backend",
		Capability: &infrav1alpha1.TemplateVerbsExec{MaxTimeoutSeconds: 5, MaxOutputBytes: 128},
		WorkingDir: "/workspace", RuntimeNamespace: "runtime", CallerKey: "caller",
		ControlTarget: ResolvedTarget{
			ServiceNamespace: "runtime", ServiceName: "app-dev-backend-control", ServicePort: "exec",
			TokenSecretNamespace: "runtime", TokenSecretName: "app-control", UpstreamPath: "/exec",
		},
		Request: ExecRequest{
			Action: ExecActionStart, RequestID: "request-1", Argv: []string{"go", "test", "./..."},
			SourceRevision: 4, SourceDigest: strings.Repeat("a", 64),
		},
		IdempotencyKey: "request-1",
	}
}

func TestPersistentExecutorIsReplicaSafeAndRetriesLostStartResponse(t *testing.T) {
	transport := &persistentRuntimeRoundTripper{lostFirstResponse: true}
	runtime := &persistentTestRuntime{transport: transport}
	first, err := NewPersistentExecutor(runtime)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewPersistentExecutor(runtime)
	if err != nil {
		t.Fatal(err)
	}
	call := persistentTestCall()
	started, err := first.Start(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := second.Start(context.Background(), call)
	if err != nil || duplicate.SessionID != started.SessionID {
		t.Fatalf("cross-replica duplicate start = %#v, %v", duplicate, err)
	}
	poll := call
	poll.Request = ExecRequest{Action: ExecActionPoll, SessionID: started.SessionID, RequestID: "request-1"}
	result, err := second.Poll(context.Background(), poll)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "succeeded" || result.ExitCode == nil || *result.ExitCode != 0 || result.Stdout != "ok\n" {
		t.Fatalf("result = %#v", result)
	}
	if transport.calls != 4 { // lost+retry, duplicate start, poll
		t.Fatalf("worker calls = %d, want 4", transport.calls)
	}
	if got, want := transport.request.URL.Path, "/api/v1/namespaces/runtime/services/app-dev-backend-control:exec/proxy/exec"; got != want {
		t.Fatalf("worker proxy path = %q, want %q", got, want)
	}
	if got := transport.request.Header.Get(controlTokenHeader); got != "control-token" {
		t.Fatalf("worker control token = %q", got)
	}
}

func TestPersistentExecutorPassesThroughWorkdirRejectionCode(t *testing.T) {
	terminal := &ExecResult{
		SessionID: "session-1", RequestID: "request-1", State: "failed",
		RejectionCode: ExecRejectionInvalidWorkdir, Stderr: "invalid execution workdir: missing directory",
	}
	transport := &persistentRuntimeRoundTripper{terminalResult: terminal}
	executor, err := NewPersistentExecutor(&persistentTestRuntime{transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	call := persistentTestCall()
	call.Request = ExecRequest{Action: ExecActionPoll, SessionID: "session-1", RequestID: "request-1"}
	result, err := executor.Poll(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "failed" || result.RejectionCode != ExecRejectionInvalidWorkdir || result.ExitCode != nil {
		t.Fatalf("persistent executor result = %+v, want typed failed receipt without exit code", result)
	}
}

func TestPersistentExecutorChangedFingerprintConflicts(t *testing.T) {
	transport := &persistentRuntimeRoundTripper{}
	executor, _ := NewPersistentExecutor(&persistentTestRuntime{transport: transport})
	call := persistentTestCall()
	if _, err := executor.Start(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	call.Request.Argv = []string{"go", "version"}
	if _, err := executor.Start(context.Background(), call); err == nil {
		t.Fatal("changed request fingerprint was accepted")
	}
}

func TestPersistentExecutorCancelByRequestIDDerivesBoundSession(t *testing.T) {
	transport := &persistentRuntimeRoundTripper{}
	executor, err := NewPersistentExecutor(&persistentTestRuntime{transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	call := persistentTestCall()
	call.Request = ExecRequest{Action: ExecActionCancel, RequestID: "request-1"}
	result, err := executor.Cancel(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	wantCall := call
	wantCall.IdempotencyKey = "request-1"
	wantSessionID := execSessionID(wantCall)
	if result.SessionID != wantSessionID {
		t.Fatalf("cancel response sessionID = %q, want %q", result.SessionID, wantSessionID)
	}
	if got := transport.lastRequest; got.Action != ExecActionCancel || got.SessionID != wantSessionID || got.RequestID != "request-1" || got.CallerKey != call.CallerKey {
		t.Fatalf("coordinator cancel request = %+v, want exact request-bound session", got)
	}

	otherTarget := call
	otherTarget.Component = "frontend"
	if other := execSessionID(wantCall); other == execSessionID(ExecCall{
		CallerKey: call.CallerKey, Workspace: call.Workspace, Resource: call.Resource, Name: call.Name,
		Component: otherTarget.Component, IdempotencyKey: "request-1",
	}) {
		t.Fatal("session ID did not change with the authorized component")
	}
}

func TestPersistentExecutorCancelRejectsMismatchedRequestIDKey(t *testing.T) {
	transport := &persistentRuntimeRoundTripper{}
	executor, _ := NewPersistentExecutor(&persistentTestRuntime{transport: transport})
	call := persistentTestCall()
	call.Request = ExecRequest{Action: ExecActionCancel, RequestID: "request-1"}
	call.IdempotencyKey = "request-2"
	if _, err := executor.Cancel(context.Background(), call); err == nil {
		t.Fatal("cancel accepted a request ID that disagreed with the idempotency key")
	}
	if transport.calls != 0 {
		t.Fatalf("coordinator calls = %d, want none", transport.calls)
	}
}

func TestPersistentExecutorAllowUnsynced(t *testing.T) {
	transport := &persistentRuntimeRoundTripper{}
	executor, err := NewPersistentExecutor(&persistentTestRuntime{transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	call := persistentTestCall()
	call.Capability.AllowUnsynced = true
	call.AllowUnsynced = true
	call.Request.SourceRevision = 0
	call.Request.SourceDigest = ""
	if _, err := executor.Start(context.Background(), call); err != nil {
		t.Fatalf("unsynced start failed: %v", err)
	}
	if !transport.lastRequest.AllowUnsynced || transport.lastRequest.SourceRevision != 0 || transport.lastRequest.SourceDigest != "" {
		t.Fatalf("forwarded request = %+v, want allowUnsynced=true with zero source", transport.lastRequest)
	}

	// Disallowed when capability has AllowUnsynced=false.
	call.Capability.AllowUnsynced = false
	if _, err := executor.Start(context.Background(), call); err == nil {
		t.Fatal("unsynced start succeeded without capability AllowUnsynced")
	}
}

func TestPersistentExecutorStdinFingerprintAndBounds(t *testing.T) {
	transport := &persistentRuntimeRoundTripper{}
	executor, err := NewPersistentExecutor(&persistentTestRuntime{transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	secretA := "secret-stdin-alpha-98765"
	secretB := "secret-stdin-beta-54321"

	callA := persistentTestCall()
	callA.Request.Stdin = secretA
	fpA, err := persistentExecCallFingerprint(callA)
	if err != nil {
		t.Fatal(err)
	}
	callB := persistentTestCall()
	callB.Request.Stdin = secretB
	fpB, err := persistentExecCallFingerprint(callB)
	if err != nil {
		t.Fatal(err)
	}
	if fpA == fpB {
		t.Fatal("different stdin values produced identical fingerprints")
	}
	if strings.Contains(fpA, secretA) || strings.Contains(fpB, secretB) {
		t.Fatal("fingerprint leaked raw stdin")
	}

	if _, err := executor.Start(context.Background(), callA); err != nil {
		t.Fatalf("start with stdin A failed: %v", err)
	}
	if transport.lastRequest.Stdin != secretA {
		t.Fatal("stdin was not forwarded to coordinator request")
	}
	if _, err := executor.Start(context.Background(), callB); err == nil {
		t.Fatal("retry with different stdin under same requestID was accepted")
	}

	oversized := secretA + strings.Repeat("z", ExecMaxStdinBytes)
	callBig := persistentTestCall()
	callBig.Request.Stdin = oversized
	_, err = executor.Start(context.Background(), callBig)
	if err == nil {
		t.Fatal("oversized stdin was accepted")
	}
	if strings.Contains(err.Error(), secretA) {
		t.Fatalf("validation error leaked stdin: %v", err)
	}
}
