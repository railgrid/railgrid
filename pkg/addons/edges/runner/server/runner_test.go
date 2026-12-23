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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

type fakeAdapter struct {
	name   string
	run    func(context.Context, harness.Launch, harness.Emit) (harness.Result, error)
	mu     sync.Mutex
	probes atomic.Int32
	runs   atomic.Int32
}

type probeBlockedAdapter struct{}

func (probeBlockedAdapter) Probe(context.Context) (harness.Info, error) {
	return harness.Info{Name: "blocked", Version: "1", Ready: true}, errors.New("probe unavailable")
}

func (probeBlockedAdapter) Run(context.Context, harness.Launch, harness.Emit) (harness.Result, error) {
	return harness.Result{}, errors.New("run must not be called")
}

func (f *fakeAdapter) Probe(context.Context) (harness.Info, error) {
	f.probes.Add(1)
	name := f.name
	if name == "" {
		name = "fake"
	}
	return harness.Info{Name: name, Version: "1", Ready: true}, nil
}

func (f *fakeAdapter) Run(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
	f.runs.Add(1)
	f.mu.Lock()
	run := f.run
	f.mu.Unlock()
	if run == nil {
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: launch.SessionID}, nil
	}
	return run(ctx, launch, emit)
}

func TestStartIsIdempotentAndPersistsBeforeExecution(t *testing.T) {
	source, commit := testGitSource(t)
	adapter := &fakeAdapter{}
	testRunner := newTestRunner(t, adapter, source, commit)
	request := testStartRequest(commit)

	receipt, err := testRunner.Start(context.Background(), request)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if receipt.Phase != runner.PhaseAccepted && receipt.Phase != runner.PhaseStarting && receipt.Phase != runner.PhaseRunning && receipt.Phase != runner.PhaseCompleted {
		t.Fatalf("unexpected initial phase: %s", receipt.Phase)
	}
	if _, err := os.Stat(filepath.Join(testRunner.cfg.StateDir, "state.json")); err != nil {
		t.Fatalf("durable state missing before start returned: %v", err)
	}
	replayed, err := testRunner.Start(context.Background(), request)
	if err != nil {
		t.Fatalf("idempotent Start: %v", err)
	}
	if replayed.AttemptID != receipt.AttemptID || replayed.SessionID != receipt.SessionID {
		t.Fatalf("idempotent receipt changed: first=%+v second=%+v", receipt, replayed)
	}
	deadline := time.Now().Add(2 * time.Second)
	for adapter.runs.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := adapter.runs.Load(); got != 1 {
		t.Fatalf("adapter runs = %d, want one", got)
	}
}

func TestProbeFailureNeverAdvertisesReady(t *testing.T) {
	testRunner, err := New(Config{RunnerID: "probe-test", StateDir: t.TempDir(), Token: "test-token", Listen: "127.0.0.1:0"}, probeBlockedAdapter{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = testRunner.Close() }()
	caps := testRunner.Capabilities()
	if caps.Ready || len(caps.Reasons) == 0 || len(caps.Harnesses) != 1 || caps.Harnesses[0].Ready {
		t.Fatalf("probe-blocked capabilities = %+v", caps)
	}
}

func TestCancelRemainsCancellingUntilAdapterExits(t *testing.T) {
	source, commit := testGitSource(t)
	started := make(chan struct{})
	release := make(chan struct{})
	adapter := &fakeAdapter{run: func(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
		if err := emit(harness.Event{Type: runner.EventStarted, SessionID: launch.SessionID, Message: "started"}); err != nil {
			return harness.Result{}, err
		}
		close(started)
		select {
		case <-release:
			return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: launch.SessionID}, nil
		case <-ctx.Done():
			<-release
			return harness.Result{Phase: string(runner.PhaseCancelled), SessionID: launch.SessionID}, nil
		}
	}}
	testRunner := newTestRunner(t, adapter, source, commit)
	receipt, err := testRunner.Start(context.Background(), testStartRequest(commit))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-started
	cancelled, err := testRunner.Cancel(context.Background(), runner.CancelRequest{ProtocolVersion: runner.ProtocolVersion, TaskID: receipt.TaskID, AttemptID: receipt.AttemptID, AttemptEpoch: receipt.AttemptEpoch, RequestID: "cancel-1"})
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if cancelled.Phase != runner.PhaseCancelling {
		t.Fatalf("cancel phase = %s, want cancelling", cancelled.Phase)
	}
	inspected, err := testRunner.Inspect(context.Background(), receipt.AttemptID)
	if err != nil || inspected.Phase != runner.PhaseCancelling {
		t.Fatalf("Inspect during cancellation = %+v, %v", inspected, err)
	}
	close(release)
	waitForPhase(t, testRunner, receipt.AttemptID, runner.PhaseCancelled)
}

func TestClosePersistsResumableNeedsInputAndResumeKeepsSessionAndWorktree(t *testing.T) {
	source, commit := testGitSource(t)
	stateDir := t.TempDir()
	started := make(chan struct{})
	firstAdapter := &fakeAdapter{name: "codex", run: func(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
		if err := emit(harness.Event{Type: runner.EventStarted, SessionID: "session-shutdown", Message: "started"}); err != nil {
			return harness.Result{}, err
		}
		close(started)
		<-ctx.Done()
		return harness.Result{Phase: string(runner.PhaseCancelled), SessionID: launch.SessionID}, nil
	}}
	first := newTestRunnerAt(t, firstAdapter, stateDir, source, commit)
	request := testStartRequest(commit)
	request.Model = "gpt-6-luna"
	request.ReasoningEffort = "max"
	request.TaskID = "task-shutdown"
	request.AttemptID = "attempt-shutdown"
	request.RequestID = "start-shutdown"
	startedReceipt, err := first.Start(context.Background(), request)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("adapter did not start")
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	checkpoint, err := first.Inspect(context.Background(), startedReceipt.AttemptID)
	if err != nil {
		t.Fatalf("Inspect after Close: %v", err)
	}
	if checkpoint.Phase != runner.PhaseNeedsInput || checkpoint.SessionID != "session-shutdown" || checkpoint.Workdir != startedReceipt.Workdir {
		t.Fatalf("shutdown checkpoint = %+v, want needs_input with exact session/worktree", checkpoint)
	}
	if !strings.Contains(checkpoint.Blocker, "shut down") {
		t.Fatalf("shutdown blocker = %q, want shutdown reconciliation", checkpoint.Blocker)
	}

	secondAdapter := &fakeAdapter{name: "codex", run: func(_ context.Context, launch harness.Launch, _ harness.Emit) (harness.Result, error) {
		if launch.Model != "gpt-6-luna" || launch.ReasoningEffort != "max" {
			return harness.Result{}, fmt.Errorf("resume changed model/effort: %s/%s", launch.Model, launch.ReasoningEffort)
		}
		if launch.SessionID != checkpoint.SessionID || launch.Workdir != checkpoint.Workdir {
			return harness.Result{}, fmt.Errorf("resume launch = session %q/workdir %q, want %q/%q", launch.SessionID, launch.Workdir, checkpoint.SessionID, checkpoint.Workdir)
		}
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: launch.SessionID}, nil
	}}
	second := newTestRunnerAt(t, secondAdapter, stateDir, source, commit)
	resumed, err := second.Resume(context.Background(), runner.ResumeRequest{
		HarnessCredential: testHarnessCredential(),
		ProtocolVersion:   runner.ProtocolVersion,
		RequestID:         "resume-shutdown",
		TaskID:            checkpoint.TaskID,
		AttemptID:         checkpoint.AttemptID,
		AttemptEpoch:      checkpoint.AttemptEpoch,
		SessionID:         checkpoint.SessionID,
		Resolution:        "continue after the runner restarted",
	})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	waitForPhase(t, second, resumed.AttemptID, runner.PhaseCompleted)
	if got := secondAdapter.runs.Load(); got != 1 {
		t.Fatalf("resumed adapter runs = %d, want one", got)
	}
}

func TestClosePreservesIndependentAdapterFailure(t *testing.T) {
	source, commit := testGitSource(t)
	started := make(chan struct{})
	adapter := &fakeAdapter{run: func(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
		if err := emit(harness.Event{Type: runner.EventStarted, SessionID: "session-failure"}); err != nil {
			return harness.Result{}, err
		}
		close(started)
		<-ctx.Done()
		return harness.Result{Phase: string(runner.PhaseFailed), SessionID: launch.SessionID}, errors.New("adapter failed independently")
	}}
	testRunner := newTestRunner(t, adapter, source, commit)
	receipt, err := testRunner.Start(context.Background(), testStartRequest(commit))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-started
	if err := testRunner.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got, err := testRunner.Inspect(context.Background(), receipt.AttemptID)
	if err != nil {
		t.Fatalf("Inspect after Close: %v", err)
	}
	if got.Phase != runner.PhaseFailed || !strings.Contains(got.Blocker, "adapter failed independently") {
		t.Fatalf("failure receipt = %+v, want failed independent of shutdown", got)
	}
}

func TestClosePreservesAdapterErrorWhenResultLooksInterrupted(t *testing.T) {
	for _, resultPhase := range []runner.Phase{runner.PhaseCancelled, runner.PhaseNeedsInput} {
		t.Run(string(resultPhase), func(t *testing.T) {
			source, commit := testGitSource(t)
			started := make(chan struct{})
			adapter := &fakeAdapter{run: func(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
				if err := emit(harness.Event{Type: runner.EventStarted, SessionID: launch.SessionID}); err != nil {
					return harness.Result{}, err
				}
				close(started)
				<-ctx.Done()
				return harness.Result{Phase: string(resultPhase), SessionID: launch.SessionID}, errors.New("adapter failed independently")
			}}
			testRunner := newTestRunner(t, adapter, source, commit)
			receipt, err := testRunner.Start(context.Background(), testStartRequest(commit))
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			<-started
			if err := testRunner.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			got, err := testRunner.Inspect(context.Background(), receipt.AttemptID)
			if err != nil {
				t.Fatalf("Inspect after Close: %v", err)
			}
			if got.Phase != runner.PhaseFailed || !strings.Contains(got.Blocker, "adapter failed independently") {
				t.Fatalf("result phase %s with adapter error = %+v, want failed independent of shutdown", resultPhase, got)
			}
		})
	}
}

func TestCloseRejectsNewAdmissionsAndConcurrentCloseWaitsForDrain(t *testing.T) {
	source, commit := testGitSource(t)
	stateDir := t.TempDir()
	started := make(chan struct{})
	release := make(chan struct{})
	adapter := &fakeAdapter{run: func(ctx context.Context, launch harness.Launch, _ harness.Emit) (harness.Result, error) {
		close(started)
		<-ctx.Done()
		<-release
		return harness.Result{Phase: string(runner.PhaseCancelled), SessionID: launch.SessionID}, nil
	}}
	testRunner := newTestRunnerAt(t, adapter, stateDir, source, commit)
	receipt, err := testRunner.Start(context.Background(), testStartRequest(commit))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-started
	closeDone := make(chan error, 1)
	go func() { closeDone <- testRunner.Close() }()
	select {
	case err := <-closeDone:
		t.Fatalf("Close returned before adapter drained: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	if _, err := testRunner.Start(context.Background(), runner.StartRequest{
		ProtocolVersion:   runner.ProtocolVersion,
		RequestID:         "start-after-close",
		TaskID:            "task-after-close",
		AttemptID:         "attempt-after-close",
		AttemptEpoch:      1,
		RepositoryID:      "repo",
		BaseCommit:        commit,
		Instructions:      "must be rejected",
		ApprovedInput:     json.RawMessage(`{"provenance":{"source":"test"}}`),
		HarnessCredential: testHarnessCredential(),
	}); err == nil {
		t.Fatal("Start after Close was admitted")
	} else {
		assertProtocolCode(t, err, runner.ErrorUnavailable)
	}
	secondCloseDone := make(chan error, 1)
	go func() { secondCloseDone <- testRunner.Close() }()
	select {
	case err := <-secondCloseDone:
		t.Fatalf("concurrent Close returned before adapter drained: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := <-closeDone; err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := <-secondCloseDone; err != nil {
		t.Fatalf("second Close: %v", err)
	}
	final, err := testRunner.Inspect(context.Background(), receipt.AttemptID)
	if err != nil {
		t.Fatalf("Inspect after concurrent Close: %v", err)
	}
	if final.Phase != runner.PhaseNeedsInput {
		t.Fatalf("final phase = %s, want %s", final.Phase, runner.PhaseNeedsInput)
	}
}

func TestLegacyShutdownReceiptMigrationRequiresDurableProof(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*persistedState, *attemptRecord)
	}{
		{name: "cancel pending", mutate: func(_ *persistedState, attempt *attemptRecord) { attempt.CancelPending = true }},
		{name: "cancel operation", mutate: func(state *persistedState, attempt *attemptRecord) {
			state.Operations[operationKey("cancel", attempt.Receipt.TaskID, attempt.Receipt.AttemptID, attempt.Receipt.AttemptEpoch, "cancel-legacy")] = operationRecord{AttemptID: attempt.Receipt.AttemptID}
		}},
		{name: "different blocker", mutate: func(_ *persistedState, attempt *attemptRecord) {
			attempt.Receipt.Blocker = "operator cancelled the attempt"
		}},
		{name: "missing session", mutate: func(_ *persistedState, attempt *attemptRecord) { attempt.Receipt.SessionID = "" }},
		{name: "output or duration limit", mutate: func(_ *persistedState, attempt *attemptRecord) { attempt.LimitExceeded = true }},
		{name: "durable adapter error", mutate: func(_ *persistedState, attempt *attemptRecord) {
			attempt.Receipt.LastError = &runner.Error{Code: runner.ErrorUnavailable, Message: "adapter failed"}
		}},
		{name: "current state version", mutate: func(state *persistedState, _ *attemptRecord) { state.Version = stateVersion }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			stateDir := t.TempDir()
			state, attempt := legacyShutdownState()
			testCase.mutate(&state, attempt)
			writeRunnerState(t, stateDir, state)
			testRunner, err := New(Config{RunnerID: "legacy-migration", StateDir: stateDir, Token: "test-token", Listen: "127.0.0.1:0"}, &fakeAdapter{})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			defer func() { _ = testRunner.Close() }()
			got, err := testRunner.Inspect(context.Background(), attempt.Receipt.AttemptID)
			if err != nil {
				t.Fatalf("Inspect: %v", err)
			}
			if got.Phase != runner.PhaseCancelled {
				t.Fatalf("migrated phase = %s, want %s", got.Phase, runner.PhaseCancelled)
			}
		})
	}

	stateDir := t.TempDir()
	state, attempt := legacyShutdownState()
	writeRunnerState(t, stateDir, state)
	adapter := &fakeAdapter{}
	testRunner, err := New(Config{RunnerID: "legacy-migration-positive", StateDir: stateDir, Token: "test-token", Listen: "127.0.0.1:0"}, adapter)
	if err != nil {
		t.Fatalf("New positive migration: %v", err)
	}
	defer func() { _ = testRunner.Close() }()
	if adapter.runs.Load() != 0 {
		t.Fatalf("legacy migration auto-started adapter %d times", adapter.runs.Load())
	}
	got, err := testRunner.Inspect(context.Background(), attempt.Receipt.AttemptID)
	if err != nil {
		t.Fatalf("Inspect positive migration: %v", err)
	}
	if got.Phase != runner.PhaseNeedsInput || got.SessionID != "session-legacy" || !strings.Contains(got.Blocker, "shut down") {
		t.Fatalf("positive migration receipt = %+v", got)
	}
	loaded, err := newStateStore(stateDir)
	if err != nil {
		t.Fatalf("newStateStore: %v", err)
	}
	persisted, err := loaded.load()
	if err != nil {
		t.Fatalf("load migrated state: %v", err)
	}
	if persisted.Version != stateVersion || persisted.Attempts[attempt.Receipt.AttemptID].Receipt.Phase != runner.PhaseNeedsInput {
		t.Fatalf("persisted migration state = %+v", persisted)
	}
}

func TestRunnerRejectsUnknownStateVersion(t *testing.T) {
	for _, version := range []int{0, stateVersion + 1} {
		t.Run(fmt.Sprintf("version-%d", version), func(t *testing.T) {
			stateDir := t.TempDir()
			state, _ := legacyShutdownState()
			state.Version = version
			writeRunnerState(t, stateDir, state)
			_, err := New(Config{RunnerID: "unknown-version", StateDir: stateDir, Token: "test-token", Listen: "127.0.0.1:0"}, &fakeAdapter{})
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("unsupported runner state version %d", version)) {
				t.Fatalf("New(%d) error = %v, want unsupported-version rejection", version, err)
			}
		})
	}
}

func legacyShutdownState() (persistedState, *attemptRecord) {
	state := emptyPersistedState()
	state.Version = legacyStateVersion
	attempt := &attemptRecord{Receipt: runner.Receipt{
		ProtocolVersion: runner.ProtocolVersion,
		TaskID:          "task-legacy",
		AttemptID:       "attempt-legacy",
		AttemptEpoch:    1,
		Phase:           runner.PhaseCancelled,
		SessionID:       "session-legacy",
		Workdir:         "/tmp/legacy-worktree",
		Blocker:         legacyShutdownCancellationBlocker,
		AcceptedAt:      eventNow(),
		UpdatedAt:       eventNow(),
	}}
	state.Attempts[attempt.Receipt.AttemptID] = attempt
	state.Events[attempt.Receipt.AttemptID] = []runner.Event{{Cursor: 1, AttemptEpoch: 1, Type: runner.EventCancelled, Message: legacyShutdownCancellationBlocker}}
	return state, attempt
}

func writeRunnerState(t *testing.T, stateDir string, state persistedState) {
	t.Helper()
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatalf("marshal runner state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "state.json"), append(data, '\n'), 0o600); err != nil {
		t.Fatalf("write runner state: %v", err)
	}
}

func TestRestartConvergesRecoveredActiveAttemptToNeedsInput(t *testing.T) {
	source, commit := testGitSource(t)
	adapter := &fakeAdapter{}
	stateDir := t.TempDir()
	testRunner := newTestRunnerAt(t, adapter, stateDir, source, commit)
	receipt, err := testRunner.Start(context.Background(), testStartRequest(commit))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForPhase(t, testRunner, receipt.AttemptID, runner.PhaseCompleted)
	testRunner.mu.Lock()
	testRunner.state.Attempts[receipt.AttemptID].Receipt.Phase = runner.PhaseRunning
	if err := testRunner.persistLocked(); err != nil {
		testRunner.mu.Unlock()
		t.Fatalf("persist simulated active attempt: %v", err)
	}
	testRunner.mu.Unlock()
	if err := testRunner.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	restartedAdapter := &fakeAdapter{}
	restarted := newTestRunnerAt(t, restartedAdapter, stateDir, source, commit)
	defer func() { _ = restarted.Close() }()
	got, err := restarted.Inspect(context.Background(), receipt.AttemptID)
	if err != nil {
		t.Fatalf("Inspect after restart: %v", err)
	}
	if got.Phase != runner.PhaseNeedsInput || !strings.Contains(got.Blocker, "reconcile") {
		t.Fatalf("recovered receipt = %+v", got)
	}
	if restartedAdapter.runs.Load() != 0 {
		t.Fatal("restart auto-executed recovered attempt")
	}
}

func TestRestartResumeRetainsWorktreeAndSession(t *testing.T) {
	source, commit := testGitSource(t)
	stateDir := t.TempDir()
	firstAdapter := &fakeAdapter{run: func(_ context.Context, _ harness.Launch, emit harness.Emit) (harness.Result, error) {
		if err := emit(harness.Event{Type: runner.EventStarted, SessionID: "session-restart"}); err != nil {
			return harness.Result{}, err
		}
		return harness.Result{Phase: string(runner.PhaseNeedsInput), SessionID: "session-restart", Blocker: "operator decision required"}, nil
	}}
	first := newTestRunnerAt(t, firstAdapter, stateDir, source, commit)
	started, err := first.Start(context.Background(), testStartRequest(commit))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForPhase(t, first, started.AttemptID, runner.PhaseNeedsInput)
	checkpoint, err := first.Inspect(context.Background(), started.AttemptID)
	if err != nil {
		t.Fatalf("Inspect checkpoint: %v", err)
	}
	if checkpoint.SessionID != "session-restart" || checkpoint.Workdir == "" {
		t.Fatalf("checkpoint lost session/worktree: %+v", checkpoint)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close before restart: %v", err)
	}

	secondAdapter := &fakeAdapter{run: func(_ context.Context, launch harness.Launch, _ harness.Emit) (harness.Result, error) {
		if launch.SessionID != "session-restart" {
			return harness.Result{}, fmt.Errorf("resume session = %q, want session-restart", launch.SessionID)
		}
		if launch.Workdir != checkpoint.Workdir {
			return harness.Result{}, fmt.Errorf("resume workdir = %q, want %q", launch.Workdir, checkpoint.Workdir)
		}
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: launch.SessionID}, nil
	}}
	second := newTestRunnerAt(t, secondAdapter, stateDir, source, commit)
	resumed, err := second.Resume(context.Background(), runner.ResumeRequest{
		HarnessCredential: testHarnessCredential(),
		ProtocolVersion:   runner.ProtocolVersion,
		RequestID:         "resume-after-restart",
		TaskID:            checkpoint.TaskID,
		AttemptID:         checkpoint.AttemptID,
		AttemptEpoch:      checkpoint.AttemptEpoch,
		SessionID:         checkpoint.SessionID,
		Resolution:        "operator approved continuation",
	})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	waitForPhase(t, second, resumed.AttemptID, runner.PhaseCompleted)
	if got := secondAdapter.runs.Load(); got != 1 {
		t.Fatalf("resumed adapter runs = %d, want one", got)
	}
}

func TestResumeRejectsScopeAndSessionChanges(t *testing.T) {
	source, commit := testGitSource(t)
	adapter := &fakeAdapter{run: func(_ context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
		if err := emit(harness.Event{Type: runner.EventStarted, SessionID: "session-1"}); err != nil {
			return harness.Result{}, err
		}
		return harness.Result{Phase: string(runner.PhaseNeedsInput), SessionID: launch.SessionID, Blocker: "approval required"}, nil
	}}
	testRunner := newTestRunner(t, adapter, source, commit)
	receipt, err := testRunner.Start(context.Background(), testStartRequest(commit))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForPhase(t, testRunner, receipt.AttemptID, runner.PhaseNeedsInput)
	needsInput, err := testRunner.Inspect(context.Background(), receipt.AttemptID)
	if err != nil {
		t.Fatalf("Inspect needs-input attempt: %v", err)
	}
	_, err = testRunner.Resume(context.Background(), runner.ResumeRequest{ProtocolVersion: runner.ProtocolVersion, TaskID: receipt.TaskID, AttemptID: receipt.AttemptID, AttemptEpoch: receipt.AttemptEpoch, RequestID: "resume-1", SessionID: needsInput.SessionID, Instructions: "different", Resolution: "approved", HarnessCredential: testHarnessCredential()})
	assertProtocolCode(t, err, runner.ErrorForbidden)
	_, err = testRunner.Resume(context.Background(), runner.ResumeRequest{ProtocolVersion: runner.ProtocolVersion, TaskID: receipt.TaskID, AttemptID: receipt.AttemptID, AttemptEpoch: receipt.AttemptEpoch, RequestID: "resume-2", SessionID: "foreign", Resolution: "approved", HarnessCredential: testHarnessCredential()})
	assertProtocolCode(t, err, runner.ErrorCheckpointUnavailable)
	_, err = testRunner.Resume(context.Background(), runner.ResumeRequest{TaskID: receipt.TaskID, AttemptID: receipt.AttemptID, AttemptEpoch: receipt.AttemptEpoch, RequestID: "resume-3", SessionID: needsInput.SessionID, Resolution: "approved", HarnessCredential: testHarnessCredential()})
	assertProtocolCode(t, err, runner.ErrorUnsupportedVersion)
	_, err = testRunner.Resume(context.Background(), runner.ResumeRequest{ProtocolVersion: runner.ProtocolVersion, TaskID: receipt.TaskID, AttemptID: receipt.AttemptID, AttemptEpoch: receipt.AttemptEpoch, RequestID: "resume-4", Resolution: "approved", HarnessCredential: testHarnessCredential()})
	assertProtocolCode(t, err, runner.ErrorCheckpointUnavailable)
	_, err = testRunner.Resume(context.Background(), runner.ResumeRequest{ProtocolVersion: runner.ProtocolVersion, TaskID: receipt.TaskID, AttemptID: receipt.AttemptID, AttemptEpoch: receipt.AttemptEpoch, RequestID: "resume-5", SessionID: needsInput.SessionID, ApprovedInput: json.RawMessage(`{"provenance":{"source":"changed"}}`), Resolution: "approved", HarnessCredential: testHarnessCredential()})
	assertProtocolCode(t, err, runner.ErrorForbidden)
	resumed, err := testRunner.Resume(context.Background(), runner.ResumeRequest{ProtocolVersion: runner.ProtocolVersion, TaskID: receipt.TaskID, AttemptID: receipt.AttemptID, AttemptEpoch: receipt.AttemptEpoch, RequestID: "resume-original-approval", SessionID: needsInput.SessionID, Resolution: "approved", HarnessCredential: testHarnessCredential()})
	if err != nil {
		t.Fatalf("resume with omitted approval: %v", err)
	}
	if resumed.AttemptID != receipt.AttemptID {
		t.Fatal("resume changed attempt")
	}
	testRunner.mu.Lock()
	retained := string(testRunner.state.Attempts[receipt.AttemptID].Start.ApprovedInput)
	testRunner.mu.Unlock()
	if retained != string(testStartRequest(commit).ApprovedInput) {
		t.Fatalf("original approval changed: %s", retained)
	}

}

func TestHTTPAuthCapabilitiesAndCursorGap(t *testing.T) {
	source, commit := testGitSource(t)
	adapter := &fakeAdapter{run: func(_ context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
		for i := 0; i < 4; i++ {
			if err := emit(harness.Event{Type: runner.EventProgress, SessionID: launch.SessionID, Message: "progress"}); err != nil {
				return harness.Result{}, err
			}
		}
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: launch.SessionID}, nil
	}}
	testRunner := newTestRunner(t, adapter, source, commit)
	testRunner.cfg.MaxEvents = 2
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/runner/v1/capabilities", nil)
	response := httptest.NewRecorder()
	testRunner.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "http://127.0.0.1/runner/v1/capabilities", nil)
	request.Header.Set("Authorization", "Bearer "+testRunner.cfg.Token)
	response = httptest.NewRecorder()
	testRunner.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("capabilities status = %d", response.Code)
	}

	receipt, err := testRunner.Start(context.Background(), testStartRequest(commit))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForPhase(t, testRunner, receipt.AttemptID, runner.PhaseCompleted)
	request = httptest.NewRequest(http.MethodGet, "http://127.0.0.1/runner/v1/attempts/"+receipt.AttemptID+"/events?after=0", nil)
	request.Header.Set("Authorization", "Bearer "+testRunner.cfg.Token)
	response = httptest.NewRecorder()
	testRunner.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "id: 1\n") {
		t.Fatalf("journal replay status = %d body=%s", response.Code, response.Body.String())
	}
	// A legacy attempt without a journal must still report lost history.
	testRunner.mu.Lock()
	testRunner.state.Attempts[receipt.AttemptID].EventJournalBytes = 0
	testRunner.mu.Unlock()
	response = httptest.NewRecorder()
	testRunner.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusGone {
		t.Fatalf("cursor gap status = %d body=%s", response.Code, response.Body.String())
	}
	var protocolErr runner.Error
	if err := json.NewDecoder(response.Body).Decode(&protocolErr); err != nil {
		t.Fatal(err)
	}
	if protocolErr.Code != runner.ErrorCursorExpired || !protocolErr.SnapshotRequired {
		t.Fatalf("cursor gap error = %+v", protocolErr)
	}
}

func TestGitEnvironmentDropsInteractiveConfiguration(t *testing.T) {
	source, commit := testGitSource(t)
	maliciousDir := t.TempDir()
	globalConfig := filepath.Join(maliciousDir, "gitconfig")
	marker := filepath.Join(maliciousDir, "marker")
	if err := os.WriteFile(globalConfig, []byte("[alias]\n\trev-parse = !touch "+marker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalConfig)
	t.Setenv("GITHUB_TOKEN", "secret")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
	for _, value := range sanitizedGitEnvironment() {
		if strings.HasPrefix(value, "GIT_CONFIG_GLOBAL=") && value != "GIT_CONFIG_GLOBAL=/dev/null" {
			t.Fatalf("global Git config leaked: %q", value)
		}
		if strings.HasPrefix(value, "GITHUB_TOKEN=") || strings.HasPrefix(value, "SSH_AUTH_SOCK=") {
			t.Fatalf("interactive credential leaked: %q", value)
		}
	}
	stateDir := t.TempDir()
	workdir, err := prepareWorkspace(context.Background(), Config{
		StateDir: stateDir,
		Repositories: map[string]RepositoryConfig{
			"repo": {Source: source, BaseCommit: commit},
		},
	}, runner.StartRequest{TaskID: "task-env", AttemptID: "attempt-env", RepositoryID: "repo", BaseCommit: commit}, nil)
	if err != nil {
		t.Fatalf("prepareWorkspace with hostile global config: %v", err)
	}
	if workdir == "" {
		t.Fatal("prepareWorkspace returned an empty worktree")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hostile Git alias ran: marker stat error=%v", err)
	}
}

func TestArtifactRequiresApprovedNameAndServesImmutableDigest(t *testing.T) {
	source, commit := testGitSource(t)
	adapter := &fakeAdapter{run: func(_ context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
		if err := os.WriteFile(filepath.Join(launch.Workdir, "report.txt"), []byte("evidence\n"), 0o600); err != nil {
			return harness.Result{}, err
		}
		data := json.RawMessage(`{"name":"report","path":"report.txt"}`)
		if err := emit(harness.Event{Type: runner.EventArtifact, SessionID: launch.SessionID, Data: data}); err != nil {
			return harness.Result{}, err
		}
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: launch.SessionID}, nil
	}}
	testRunner := newTestRunner(t, adapter, source, commit)
	request := testStartRequest(commit)
	request.Artifacts = []runner.ArtifactSpec{{Name: "report", Path: "report.txt"}}
	receipt, err := testRunner.Start(context.Background(), request)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForPhase(t, testRunner, receipt.AttemptID, runner.PhaseCompleted)
	inspected, err := testRunner.Inspect(context.Background(), receipt.AttemptID)
	if err != nil || len(inspected.Artifacts) != 1 {
		t.Fatalf("artifact receipt = %+v, %v", inspected, err)
	}
	artifactID := inspected.Artifacts[0].ID
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/runner/v1/attempts/"+receipt.AttemptID+"/artifacts/"+artifactID, nil)
	req.Header.Set("Authorization", "Bearer "+testRunner.cfg.Token)
	response := httptest.NewRecorder()
	testRunner.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusOK || response.Body.String() != "evidence\n" {
		t.Fatalf("artifact response = %d %q", response.Code, response.Body.String())
	}
	testRunner.mu.Lock()
	artifactPath := testRunner.state.Artifacts[artifactID].Path
	testRunner.mu.Unlock()
	if err := os.WriteFile(artifactPath, []byte("tampered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	testRunner.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusGone {
		t.Fatalf("tampered artifact status = %d, want gone", response.Code)
	}
}

func TestExecutionLimitsAreEnforcedByCore(t *testing.T) {
	source, commit := testGitSource(t)
	adapter := &fakeAdapter{run: func(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
		if err := emit(harness.Event{Type: runner.EventProgress, SessionID: launch.SessionID, Message: "too much"}); err != nil {
			return harness.Result{}, err
		}
		<-ctx.Done()
		return harness.Result{Phase: string(runner.PhaseCancelled), SessionID: launch.SessionID}, nil
	}}
	testRunner := newTestRunner(t, adapter, source, commit)
	tooManyTurns := testStartRequest(commit)
	tooManyTurns.AttemptID = "attempt-many-turns"
	tooManyTurns.RequestID = "start-many-turns"
	tooManyTurns.Limits.MaxTurns = 2
	_, err := testRunner.Start(context.Background(), tooManyTurns)
	assertProtocolCode(t, err, runner.ErrorUnsupportedCapability)

	bounded := testStartRequest(commit)
	bounded.AttemptID = "attempt-output-limit"
	bounded.RequestID = "start-output-limit"
	bounded.Limits.MaxOutputBytes = 2
	receipt, err := testRunner.Start(context.Background(), bounded)
	if err != nil {
		t.Fatalf("bounded Start: %v", err)
	}
	waitForPhase(t, testRunner, receipt.AttemptID, runner.PhaseFailed)
	inspected, err := testRunner.Inspect(context.Background(), receipt.AttemptID)
	if err != nil || !strings.Contains(inspected.Blocker, "output") {
		t.Fatalf("output-limited receipt = %+v, %v", inspected, err)
	}
}

func TestConfigExecutionCapacityDefaultsAndBounds(t *testing.T) {
	neg := Config{Token: "test-token", MaximumCapacity: -1}
	if err := neg.applyDefaults(); err == nil || !strings.Contains(err.Error(), "maximumCapacity") {
		t.Fatalf("negative applyDefaults error = %v, want maximumCapacity rejection", err)
	}

	unlimited := Config{Token: "test-token", MaximumCapacity: 0}
	if err := unlimited.applyDefaults(); err != nil {
		t.Fatalf("unlimited applyDefaults error = %v", err)
	}
	if unlimited.MaximumCapacity != 0 {
		t.Fatalf("unlimited MaximumCapacity = %d, want 0", unlimited.MaximumCapacity)
	}

	source, commit := testGitSource(t)
	release := make(chan struct{})
	started := make(chan string, 3)
	adapter := &fakeAdapter{run: func(_ context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
		_ = emit(harness.Event{Type: runner.EventStarted, SessionID: launch.SessionID})
		started <- launch.AttemptID
		<-release
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: launch.SessionID}, nil
	}}
	capped, err := New(Config{
		RunnerID:        "capped-runner",
		Version:         "test",
		StateDir:        t.TempDir(),
		Token:           "test-token",
		Listen:          "127.0.0.1:0",
		MaximumCapacity: 2,
		Repositories:    map[string]RepositoryConfig{"repo": {Source: source, BaseCommit: commit}},
	}, adapter)
	if err != nil {
		t.Fatalf("New capped: %v", err)
	}
	t.Cleanup(func() { _ = capped.Close() })
	if got := capped.Capabilities().Capacity.Maximum; got != 2 {
		t.Fatalf("capped Maximum = %d, want 2", got)
	}

	makeReq := func(n string) runner.StartRequest {
		req := testStartRequest(commit)
		req.TaskID = "task-cap-" + n
		req.AttemptID = "attempt-cap-" + n
		req.RequestID = "start-cap-" + n
		return req
	}
	if _, err := capped.Start(context.Background(), makeReq("1")); err != nil {
		t.Fatalf("first Start: %v", err)
	}
	if _, err := capped.Start(context.Background(), makeReq("2")); err != nil {
		t.Fatalf("second Start: %v", err)
	}
	for range 2 {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for capped attempts to start")
		}
	}
	if got := capped.Capabilities().Capacity.Used; got != 2 {
		t.Fatalf("capped Used = %d, want 2", got)
	}
	_, err = capped.Start(context.Background(), makeReq("3"))
	assertProtocolCode(t, err, runner.ErrorBusy)

	close(release)
	waitForPhase(t, capped, "attempt-cap-1", runner.PhaseCompleted)
	waitForPhase(t, capped, "attempt-cap-2", runner.PhaseCompleted)
	if _, err := capped.Start(context.Background(), makeReq("3")); err != nil {
		t.Fatalf("third Start after capacity freed: %v", err)
	}
	waitForPhase(t, capped, "attempt-cap-3", runner.PhaseCompleted)
	if got := capped.Capabilities().Capacity.Used; got != 0 {
		t.Fatalf("capped Used after completion = %d, want 0", got)
	}
}

func TestRunnerAllowsConcurrentAttemptsByDefault(t *testing.T) {
	source, commit := testGitSource(t)
	const total = 5
	allEntered := make(chan struct{})
	release := make(chan struct{})
	var enteredMu sync.Mutex
	entered := 0
	var closeOnce sync.Once
	adapter := &fakeAdapter{run: func(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
		if err := emit(harness.Event{Type: runner.EventStarted, SessionID: "sess-" + launch.AttemptID}); err != nil {
			return harness.Result{}, err
		}
		if launch.Permissions != nil {
			if _, err := launch.Permissions.AskPermission(ctx, harness.PermissionRequest{
				ID:    "perm-" + launch.AttemptID,
				Tool:  "Bash",
				Input: `{"command":"echo ok"}`,
			}); err != nil {
				return harness.Result{}, err
			}
			return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "sess-" + launch.AttemptID}, nil
		}
		enteredMu.Lock()
		entered++
		if entered == total-1 {
			closeOnce.Do(func() { close(allEntered) })
		}
		enteredMu.Unlock()
		<-release
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "sess-" + launch.AttemptID}, nil
	}}
	r := newTestRunner(t, adapter, source, commit)
	if got := r.Capabilities().Capacity.Maximum; got != 0 {
		t.Fatalf("default Capacity.Maximum = %d, want 0 (unlimited)", got)
	}

	req0 := testStartRequest(commit)
	req0.TaskID = "task-conc-0"
	req0.AttemptID = "attempt-conc-0"
	req0.RequestID = "start-conc-0"
	req0.AskPermission = true
	if _, err := r.Start(context.Background(), req0); err != nil {
		t.Fatalf("Start attempt 0: %v", err)
	}
	waitForPhase(t, r, req0.AttemptID, runner.PhaseNeedsInput)

	for i := 1; i < total; i++ {
		req := testStartRequest(commit)
		req.TaskID = fmt.Sprintf("task-conc-%d", i)
		req.AttemptID = fmt.Sprintf("attempt-conc-%d", i)
		req.RequestID = fmt.Sprintf("start-conc-%d", i)
		if _, err := r.Start(context.Background(), req); err != nil {
			t.Fatalf("Start attempt %d: %v", i, err)
		}
	}
	select {
	case <-allEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for all concurrent attempts to run simultaneously")
	}
	caps := r.Capabilities()
	if caps.Capacity.Maximum != 0 || caps.Capacity.Used != total {
		t.Fatalf("capabilities.Capacity = %+v, want Maximum=0 Used=%d", caps.Capacity, total)
	}

	parked, err := r.Inspect(context.Background(), req0.AttemptID)
	if err != nil {
		t.Fatalf("Inspect attempt 0: %v", err)
	}
	if _, err := r.Resume(context.Background(), permissionResume(parked, "perm-"+req0.AttemptID, runner.PermissionAllow, "")); err != nil {
		t.Fatalf("Resume attempt 0: %v", err)
	}
	close(release)
	for i := range total {
		waitForPhase(t, r, fmt.Sprintf("attempt-conc-%d", i), runner.PhaseCompleted)
	}
	if got := r.Capabilities().Capacity.Used; got != 0 {
		t.Fatalf("Used after all completed = %d, want 0", got)
	}
}

func newTestRunner(t *testing.T, adapter *fakeAdapter, source, commit string) *Runner {
	return newTestRunnerAt(t, adapter, t.TempDir(), source, commit)
}

func newTestRunnerAt(t *testing.T, adapter *fakeAdapter, stateDir, source, commit string) *Runner {
	t.Helper()
	testRunner, err := New(Config{
		RunnerID: "test-runner",
		Version:  "test",
		StateDir: stateDir,
		Token:    "test-token",
		Listen:   "127.0.0.1:0",
		Repositories: map[string]RepositoryConfig{
			"repo": {Source: source, BaseCommit: commit},
		},
	}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = testRunner.Close() })
	return testRunner
}

func testStartRequest(commit string) runner.StartRequest {
	return runner.StartRequest{
		ProtocolVersion:   runner.ProtocolVersion,
		RequestID:         "start-1",
		TaskID:            "task-1",
		AttemptID:         "attempt-1",
		AttemptEpoch:      1,
		RepositoryID:      "repo",
		BaseCommit:        commit,
		Instructions:      "do the approved work",
		ApprovedInput:     json.RawMessage(`{"provenance":{"source":"test"}}`),
		HarnessCredential: testHarnessCredential(),
	}
}

// testHarnessCredential is the caller identity every start and resume must
// carry. The fake adapter ignores its value; what is under test is that the
// runner refuses to launch without one.
func testHarnessCredential() *runner.HarnessCredential {
	return &runner.HarnessCredential{Kind: string(harness.CredentialClaudeOAuth), Value: "test-oauth-token"}
}

func waitForPhase(t *testing.T, testRunner *Runner, attemptID string, want runner.Phase) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		receipt, err := testRunner.Inspect(context.Background(), attemptID)
		if err == nil && receipt.Phase == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	receipt, _ := testRunner.Inspect(context.Background(), attemptID)
	t.Fatalf("attempt phase = %s, want %s", receipt.Phase, want)
}

func assertProtocolCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %s", code)
	}
	var protocolErr *runner.Error
	if !errors.As(err, &protocolErr) || protocolErr.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

func testGitSource(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "--initial-branch=main")
	runGit(t, dir, "config", "user.email", "runner-test@example.invalid")
	runGit(t, dir, "config", "user.name", "Runner Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("runner test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "README.md")
	runGit(t, dir, "commit", "-m", "initial")
	return dir, strings.TrimSpace(string(runGit(t, dir, "rev-parse", "HEAD")))
}

func runGit(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	command := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
	command.Dir = dir
	command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return output
}

func TestHTTPStartRejectsReasoningEffort(t *testing.T) {
	source, commit := testGitSource(t)
	r := newTestRunner(t, &fakeAdapter{name: "codex"}, source, commit)
	for _, tc := range []struct{ name, effort, required, version, code string }{
		{"malformed", "MAX!", "codex", runner.ProtocolVersion, string(runner.ErrorInvalidRequest)},
		{"other-harness", "ultra", "claude", runner.ProtocolVersion, string(runner.ErrorInvalidRequest)},
		{"version-first", "MAX!", "codex", "unsupported", string(runner.ErrorUnsupportedVersion)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := testStartRequest(commit)
			body.ReasoningEffort, body.RequiredHarness, body.ProtocolVersion = tc.effort, tc.required, tc.version
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "http://localhost/runner/v1/attempts", strings.NewReader(string(data)))
			req.Header.Set("Authorization", "Bearer "+r.cfg.Token)
			response := httptest.NewRecorder()
			r.Handler().ServeHTTP(response, req)
			if response.Code < 400 || !strings.Contains(response.Body.String(), tc.code) {
				t.Fatalf("response = %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestHarnessCredentialOfAntigravity(t *testing.T) {
	if _, err := harnessCredentialOf(nil); err == nil {
		t.Fatal("expected nil harnessCredential to be rejected")
	}
	for _, tc := range []struct {
		name    string
		cred    runner.HarnessCredential
		wantErr string
	}{
		{name: "host-empty", cred: runner.HarnessCredential{Kind: string(harness.CredentialAntigravityHost)}},
		{name: "host-nonempty", cred: runner.HarnessCredential{Kind: string(harness.CredentialAntigravityHost), Value: "secret"}, wantErr: "must not carry"},
		{name: "claude-host-empty", cred: runner.HarnessCredential{Kind: string(harness.CredentialClaudeHost)}},
		{name: "claude-host-nonempty", cred: runner.HarnessCredential{Kind: string(harness.CredentialClaudeHost), Value: "secret"}, wantErr: "must not carry"},
		{name: "codex-host-empty", cred: runner.HarnessCredential{Kind: string(harness.CredentialCodexHost)}},
		{name: "codex-host-nonempty", cred: runner.HarnessCredential{Kind: string(harness.CredentialCodexHost), Value: "secret"}, wantErr: "must not carry"},
		{name: "apikey-ok", cred: runner.HarnessCredential{Kind: string(harness.CredentialAntigravityAPIKey), Value: "AIzaSyTest"}},
		{name: "apikey-empty", cred: runner.HarnessCredential{Kind: string(harness.CredentialAntigravityAPIKey)}, wantErr: "empty"},
		{name: "apikey-newline", cred: runner.HarnessCredential{Kind: string(harness.CredentialAntigravityAPIKey), Value: "a\nb"}, wantErr: "whitespace"},
		{name: "adc-ok", cred: runner.HarnessCredential{Kind: string(harness.CredentialAntigravityADC), Value: "{\n  \"type\": \"authorized_user\"\n}"}},
		{name: "adc-bad-json", cred: runner.HarnessCredential{Kind: string(harness.CredentialAntigravityADC), Value: "not-json"}, wantErr: "JSON object"},
		{name: "adc-array", cred: runner.HarnessCredential{Kind: string(harness.CredentialAntigravityADC), Value: "[]"}, wantErr: "JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := harnessCredentialOf(&tc.cred)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			case tc.wantErr == "" && got.Empty():
				t.Fatalf("converted credential unexpectedly Empty(): %+v", got)
			}
		})
	}
}

type hostAuthRefreshingAdapter struct {
	fakeAdapter
	state     atomic.Pointer[string]
	calls     atomic.Int32
	gate      chan struct{}
	started   chan struct{}
	startOnce sync.Once
}

func (a *hostAuthRefreshingAdapter) Probe(context.Context) (harness.Info, error) {
	return harness.Info{Name: "antigravity", Version: "1.5.16", Ready: true, HostAuth: *a.state.Load()}, nil
}

func (a *hostAuthRefreshingAdapter) ProbeHostAuth(ctx context.Context) string {
	a.calls.Add(1)
	if a.started != nil {
		a.startOnce.Do(func() { close(a.started) })
	}
	if a.gate != nil {
		select {
		case <-a.gate:
		case <-ctx.Done():
			return ""
		}
	}
	return *a.state.Load()
}

func TestCapabilitiesRefreshesHostAuth(t *testing.T) {
	initial := "login_required"
	ready := "ready"
	adapter := &hostAuthRefreshingAdapter{}
	adapter.state.Store(&initial)
	r, err := New(Config{RunnerID: "host-auth-test", StateDir: t.TempDir(), Token: "test-token", Listen: "127.0.0.1:0"}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = r.Close() }()
	if got := r.Capabilities().Harnesses[0].HostAuth; got != "login_required" {
		t.Fatalf("initial HostAuth = %q, want login_required", got)
	}
	adapter.state.Store(&ready)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := r.Capabilities().Harnesses[0].HostAuth; got == "ready" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("refreshed HostAuth = %q, want ready", r.Capabilities().Harnesses[0].HostAuth)
}

func TestCapabilitiesNonBlockingDuringSlowHostAuthProbe(t *testing.T) {
	initial := "login_required"
	ready := "ready"
	adapter := &hostAuthRefreshingAdapter{
		gate:    make(chan struct{}),
		started: make(chan struct{}),
	}
	adapter.state.Store(&initial)
	r, err := New(Config{RunnerID: "host-auth-slow", StateDir: t.TempDir(), Token: "test-token", Listen: "127.0.0.1:0"}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = r.Close() }()

	start := time.Now()
	first := r.Capabilities()
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("first Capabilities blocked for %v", elapsed)
	}
	if first.Harnesses[0].HostAuth != "login_required" {
		t.Fatalf("first HostAuth = %q, want login_required", first.Harnesses[0].HostAuth)
	}
	select {
	case <-adapter.started:
	case <-time.After(time.Second):
		t.Fatal("background host-auth probe did not start")
	}

	// Subsequent calls while a refresh is in flight stay non-blocking and coalesced.
	for range 5 {
		callStart := time.Now()
		got := r.Capabilities()
		if elapsed := time.Since(callStart); elapsed > 100*time.Millisecond {
			t.Fatalf("coalesced Capabilities blocked for %v", elapsed)
		}
		if got.Harnesses[0].HostAuth != "login_required" {
			t.Fatalf("coalesced HostAuth = %q, want login_required", got.Harnesses[0].HostAuth)
		}
	}
	if calls := adapter.calls.Load(); calls != 1 {
		t.Fatalf("ProbeHostAuth call count = %d, want 1", calls)
	}

	adapter.state.Store(&ready)
	close(adapter.gate)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := r.Capabilities().Harnesses[0].HostAuth; got == "ready" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("HostAuth did not update to ready after gate released: %q", r.Capabilities().Harnesses[0].HostAuth)
}

func TestCloseCancelsInFlightHostAuthProbe(t *testing.T) {
	initial := "login_required"
	adapter := &hostAuthRefreshingAdapter{
		gate:    make(chan struct{}),
		started: make(chan struct{}),
	}
	adapter.state.Store(&initial)
	r, err := New(Config{RunnerID: "host-auth-close", StateDir: t.TempDir(), Token: "test-token", Listen: "127.0.0.1:0"}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_ = r.Capabilities()
	select {
	case <-adapter.started:
	case <-time.After(time.Second):
		t.Fatal("background host-auth probe did not start")
	}
	done := make(chan error, 1)
	go func() { done <- r.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close hung waiting on in-flight host-auth probe")
	}
}

func TestStartWithReasoningEffortDoesNotProbeHostAuth(t *testing.T) {
	source, commit := testGitSource(t)
	ready := "ready"
	adapter := &hostAuthRefreshingAdapter{}
	adapter.state.Store(&ready)
	r, err := New(Config{
		RunnerID: "test-runner",
		Version:  "test",
		StateDir: t.TempDir(),
		Token:    "test-token",
		Listen:   "127.0.0.1:0",
		Repositories: map[string]RepositoryConfig{
			"repo": {Source: source, BaseCommit: commit},
		},
	}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })

	req := testStartRequest(commit)
	req.RequiredHarness = ""
	req.ReasoningEffort = "high"
	if _, err := r.Start(context.Background(), req); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if calls := adapter.calls.Load(); calls != 0 {
		t.Fatalf("Start with ReasoningEffort triggered %d ProbeHostAuth calls, want 0", calls)
	}
}

type modelCatalogRefreshingAdapter struct {
	fakeAdapter
	state      atomic.Pointer[string]
	modelsErr  atomic.Bool
	modelCalls atomic.Int32
}

func (a *modelCatalogRefreshingAdapter) Probe(context.Context) (harness.Info, error) {
	return harness.Info{Name: "antigravity", Version: "1.5.30", Ready: true, HostAuth: *a.state.Load()}, nil
}

func (a *modelCatalogRefreshingAdapter) ProbeHostAuth(context.Context) string {
	return *a.state.Load()
}

func (a *modelCatalogRefreshingAdapter) ProbeModels(context.Context) ([]harness.Model, error) {
	a.modelCalls.Add(1)
	if a.modelsErr.Load() {
		return nil, errors.New("transient probe failure")
	}
	return []harness.Model{{
		ID:                     "gemini-4-hydrogen",
		DisplayName:            "Gemini 4 Hydrogen",
		ReasoningEfforts:       []string{"low", "high"},
		DefaultReasoningEffort: "high",
	}}, nil
}

func TestCapabilitiesRefreshesModelsAndPreservesOnTransientError(t *testing.T) {
	initial := "login_required"
	ready := "ready"
	adapter := &modelCatalogRefreshingAdapter{}
	adapter.state.Store(&initial)
	r, err := New(Config{RunnerID: "models-refresh", StateDir: t.TempDir(), Token: "test-token", Listen: "127.0.0.1:0"}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = r.Close() }()

	if len(r.Capabilities().Harnesses[0].Models) != 0 {
		t.Fatalf("initial Models = %+v, want empty", r.Capabilities().Harnesses[0].Models)
	}

	adapter.state.Store(&ready)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h := r.Capabilities().Harnesses[0]; h.HostAuth == "ready" && len(h.Models) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if h := r.Capabilities().Harnesses[0]; h.HostAuth != "ready" || len(h.Models) != 1 || h.Models[0].ID != "gemini-4-hydrogen" {
		t.Fatalf("after login ready = %+v, want populated models", h)
	}

	// Simulate transient ProbeModels error: existing models must be preserved.
	callsBefore := adapter.modelCalls.Load()
	adapter.modelsErr.Store(true)
	_ = r.Capabilities()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if adapter.modelCalls.Load() > callsBefore {
			r.mu.Lock()
			refreshing := r.hostAuthRefreshing
			r.mu.Unlock()
			if !refreshing {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if h := r.Capabilities().Harnesses[0]; len(h.Models) != 1 || h.Models[0].ID != "gemini-4-hydrogen" {
		t.Fatalf("transient ProbeModels error cleared Models: %+v", h.Models)
	}

	// Sign-out (hostAuth != ready) clears Models.
	adapter.modelsErr.Store(false)
	adapter.state.Store(&initial)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h := r.Capabilities().Harnesses[0]; h.HostAuth == "login_required" && len(h.Models) == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("after sign-out = %+v, want login_required with empty Models", r.Capabilities().Harnesses[0])
}

type blockingHostAuthAdapter struct {
	started chan struct{}
	release chan struct{}
	probes  atomic.Int32
}

func (a *blockingHostAuthAdapter) Probe(context.Context) (harness.Info, error) {
	return harness.Info{Name: "claude-code", Version: "0.118.1", Ready: true, HostAuth: "ready"}, nil
}

func (a *blockingHostAuthAdapter) ProbeHostAuth(context.Context) string {
	a.probes.Add(1)
	return "ready"
}

func (a *blockingHostAuthAdapter) Run(ctx context.Context, launch harness.Launch, _ harness.Emit) (harness.Result, error) {
	select {
	case <-a.started:
	default:
		close(a.started)
	}
	select {
	case <-a.release:
		return harness.Result{Phase: "completed", SessionID: launch.SessionID}, nil
	case <-ctx.Done():
		return harness.Result{Phase: "cancelled", SessionID: launch.SessionID}, nil
	}
}

func TestCapabilitiesSkipsHostAuthRefreshDuringActiveHostAuthRun(t *testing.T) {
	source, commit := testGitSource(t)
	adapter := &blockingHostAuthAdapter{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	r, err := New(Config{
		RunnerID: "skip-refresh-during-run",
		StateDir: t.TempDir(),
		Token:    "test-token",
		Listen:   "127.0.0.1:0",
		Repositories: map[string]RepositoryConfig{
			"repo": {Source: source, BaseCommit: commit},
		},
	}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = r.Close() }()

	req := testStartRequest(commit)
	req.RequiredHarness = ""
	req.HarnessCredential = &runner.HarnessCredential{Kind: string(harness.CredentialClaudeHost)}
	if _, err := r.Start(context.Background(), req); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case <-adapter.started:
	case <-time.After(2 * time.Second):
		t.Fatal("host-auth run did not start")
	}

	_ = r.Capabilities()
	time.Sleep(50 * time.Millisecond)
	if got := adapter.probes.Load(); got != 0 {
		t.Fatalf("ProbeHostAuth called %d times during active host-auth run, want 0", got)
	}

	close(adapter.release)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		active := r.hasActiveHostAuthRunLocked()
		r.mu.Unlock()
		if !active {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	_ = r.Capabilities()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if adapter.probes.Load() >= 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("ProbeHostAuth called %d times after host-auth run finished, want >= 1", adapter.probes.Load())
}
