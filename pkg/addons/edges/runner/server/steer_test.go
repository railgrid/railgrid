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
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

type steerableFakeAdapter struct {
	fakeAdapter
	supports bool
}

func (a *steerableFakeAdapter) SupportsSteer() bool { return a.supports }

func steerReq(receipt runner.Receipt, requestID, instructions string) runner.SteerRequest {
	return runner.SteerRequest{
		ProtocolVersion: runner.ProtocolVersion,
		TaskID:          receipt.TaskID,
		AttemptID:       receipt.AttemptID,
		AttemptEpoch:    receipt.AttemptEpoch,
		RequestID:       requestID,
		Instructions:    instructions,
	}
}

func assertRunnerErrorCode(t *testing.T, err error, wantCode string, wantRetryable bool) {
	t.Helper()
	var rerr *runner.Error
	if !errors.As(err, &rerr) {
		t.Fatalf("err = %v, want *runner.Error(%s)", err, wantCode)
	}
	if rerr.Code != wantCode || rerr.Retryable != wantRetryable {
		t.Fatalf("runner.Error = {Code:%q Retryable:%v Msg:%q}, want {Code:%q Retryable:%v}",
			rerr.Code, rerr.Retryable, rerr.Message, wantCode, wantRetryable)
	}
}

func newSteerableTestRunner(t *testing.T, adapter harness.Adapter, source, commit string) *Runner {
	t.Helper()
	testRunner, err := New(Config{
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
	t.Cleanup(func() { _ = testRunner.Close() })
	return testRunner
}

func TestSteerCapabilityAdvertisedOnlyForSteerableAdapters(t *testing.T) {
	source, commit := testGitSource(t)

	nonSteerable := newTestRunner(t, &fakeAdapter{}, source, commit)
	if contains(nonSteerable.Capabilities().Verification, runner.SteerCapability) {
		t.Fatalf("non-steerable adapter advertised %q", runner.SteerCapability)
	}

	disabled := newSteerableTestRunner(t, &steerableFakeAdapter{supports: false}, source, commit)
	if contains(disabled.Capabilities().Verification, runner.SteerCapability) {
		t.Fatalf("SupportsSteer()==false advertised %q", runner.SteerCapability)
	}

	enabled := newSteerableTestRunner(t, &steerableFakeAdapter{supports: true}, source, commit)
	if !contains(enabled.Capabilities().Verification, runner.SteerCapability) {
		t.Fatalf("steerable adapter missing %q in %+v", runner.SteerCapability, enabled.Capabilities().Verification)
	}
}

func TestSteerHappyPathIdempotencyAndValidation(t *testing.T) {
	source, commit := testGitSource(t)
	steered := make(chan string, 2)
	finish := make(chan struct{})
	adapter := &steerableFakeAdapter{
		supports: true,
		fakeAdapter: fakeAdapter{
			run: func(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
				if err := emit(harness.Event{Type: runner.EventStarted, SessionID: "sess-steer"}); err != nil {
					return harness.Result{}, err
				}
				if launch.Steer == nil {
					return harness.Result{Phase: string(runner.PhaseFailed), Blocker: "missing steer channel"}, nil
				}
				for {
					select {
					case req := <-launch.Steer:
						steered <- req.Instructions
						req.Reply <- nil
					case <-finish:
						return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "sess-steer"}, nil
					case <-ctx.Done():
						return harness.Result{Phase: string(runner.PhaseCancelled), SessionID: "sess-steer"}, nil
					}
				}
			},
		},
	}
	r := newSteerableTestRunner(t, adapter, source, commit)
	started, err := r.Start(context.Background(), workspaceStartRequest("ws-steer"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForPhase(t, r, started.AttemptID, runner.PhaseRunning)

	// Invalid inputs.
	_, err = r.Steer(context.Background(), steerReq(started, "s-empty", "   "))
	assertRunnerErrorCode(t, err, runner.ErrorInvalidRequest, false)
	_, err = r.Steer(context.Background(), steerReq(started, "s-nul", "bad\x00input"))
	assertRunnerErrorCode(t, err, runner.ErrorInvalidRequest, false)
	_, err = r.Steer(context.Background(), steerReq(started, "s-big", strings.Repeat("x", runner.MaxSteerInstructionsBytes+1)))
	assertRunnerErrorCode(t, err, runner.ErrorInvalidRequest, false)

	// Epoch mismatch.
	badEpoch := steerReq(started, "s-epoch", "redirect")
	badEpoch.AttemptEpoch = started.AttemptEpoch + 1
	_, err = r.Steer(context.Background(), badEpoch)
	assertRunnerErrorCode(t, err, runner.ErrorStaleAttempt, false)

	// Happy path over HTTP route.
	body, _ := json.Marshal(steerReq(started, "s-1", "pivot now"))
	httpReq := httptest.NewRequest(http.MethodPost, "/runner/v1/attempts/"+started.AttemptID+"/steer", bytes.NewReader(body))
	httpReq.Header.Set("Authorization", "Bearer "+r.cfg.Token)
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("HTTP steer = %d %s, want 202", rec.Code, rec.Body.String())
	}
	if got := <-steered; got != "pivot now" {
		t.Fatalf("steered = %q, want %q", got, "pivot now")
	}

	// Idempotent replay does not redeliver.
	if _, err := r.Steer(context.Background(), steerReq(started, "s-1", "pivot now")); err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
	select {
	case extra := <-steered:
		t.Fatalf("idempotent replay redelivered %q", extra)
	default:
	}

	// Idempotency conflict with changed content.
	_, err = r.Steer(context.Background(), steerReq(started, "s-1", "different"))
	assertRunnerErrorCode(t, err, runner.ErrorIdempotencyConflict, false)

	// Terminal attempt rejects steering.
	close(finish)
	waitForPhase(t, r, started.AttemptID, runner.PhaseCompleted)
	_, err = r.Steer(context.Background(), steerReq(started, "s-late", "too late"))
	assertRunnerErrorCode(t, err, runner.ErrorStaleAttempt, false)
}

func TestSteerRejectedOnRepositoryAttemptAndDuringPermissionPark(t *testing.T) {
	source, commit := testGitSource(t)
	askReady := make(chan struct{})
	adapter := &steerableFakeAdapter{
		supports: true,
		fakeAdapter: fakeAdapter{
			run: func(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
				if err := emit(harness.Event{Type: runner.EventStarted, SessionID: "sess-repo"}); err != nil {
					return harness.Result{}, err
				}
				if launch.Permissions != nil {
					close(askReady)
					_, _ = launch.Permissions.AskPermission(ctx, harness.PermissionRequest{
						ID:    "perm-1",
						Tool:  "Bash",
						Input: `{"command":"echo hi"}`,
					})
					return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "sess-repo"}, nil
				}
				<-ctx.Done()
				return harness.Result{Phase: string(runner.PhaseCancelled), SessionID: "sess-repo"}, nil
			},
		},
	}
	r := newSteerableTestRunner(t, adapter, source, commit)

	// Repository attempt refuses steering.
	repoStarted, err := r.Start(context.Background(), testStartRequest(commit))
	if err != nil {
		t.Fatalf("Start repo: %v", err)
	}
	waitForPhase(t, r, repoStarted.AttemptID, runner.PhaseRunning)
	_, err = r.Steer(context.Background(), steerReq(repoStarted, "s-repo", "redirect"))
	assertRunnerErrorCode(t, err, runner.ErrorForbidden, false)
	if _, err := r.Cancel(context.Background(), runner.CancelRequest{
		ProtocolVersion: runner.ProtocolVersion,
		RequestID:       "cancel-repo",
		TaskID:          repoStarted.TaskID,
		AttemptID:       repoStarted.AttemptID,
		AttemptEpoch:    repoStarted.AttemptEpoch,
	}); err != nil {
		t.Fatalf("Cancel repo: %v", err)
	}
	waitForPhase(t, r, repoStarted.AttemptID, runner.PhaseCancelled)

	// Workspace attempt parked on permission returns retryable busy immediately.
	wsReq := workspaceStartRequest("ws-park")
	wsReq.TaskID = "session-park"
	wsReq.AttemptID = "turn-park"
	wsReq.RequestID = "start-park"
	wsReq.AskPermission = true
	wsStarted, err := r.Start(context.Background(), wsReq)
	if err != nil {
		t.Fatalf("Start ws: %v", err)
	}
	<-askReady
	waitForPhase(t, r, wsStarted.AttemptID, runner.PhaseNeedsInput)

	start := time.Now()
	_, err = r.Steer(context.Background(), steerReq(wsStarted, "s-park", "wait"))
	assertRunnerErrorCode(t, err, runner.ErrorBusy, true)
	if time.Since(start) > time.Second {
		t.Fatalf("Steer while parked took %v", time.Since(start))
	}

	parked, err := r.Inspect(context.Background(), wsStarted.AttemptID)
	if err != nil {
		t.Fatalf("Inspect parked: %v", err)
	}
	if _, err := r.Resume(context.Background(), permissionResume(parked, "perm-1", runner.PermissionDeny, "")); err != nil {
		t.Fatalf("Resume parked: %v", err)
	}
	waitForPhase(t, r, wsStarted.AttemptID, runner.PhaseCompleted)
}

func TestSteerBlockedOnAdapterUnblocksWhenPermissionParkFires(t *testing.T) {
	source, commit := testGitSource(t)
	started := make(chan struct{})
	releaseAsk := make(chan struct{})
	adapter := &steerableFakeAdapter{
		supports: true,
		fakeAdapter: fakeAdapter{
			run: func(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
				if err := emit(harness.Event{Type: runner.EventStarted, SessionID: "sess-race"}); err != nil {
					return harness.Result{}, err
				}
				close(started)
				<-releaseAsk
				// Never read from launch.Steer; park on permission instead.
				_, _ = launch.Permissions.AskPermission(ctx, harness.PermissionRequest{
					ID:    "perm-race",
					Tool:  "Bash",
					Input: `{"command":"sleep 1"}`,
				})
				return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "sess-race"}, nil
			},
		},
	}
	r := newSteerableTestRunner(t, adapter, source, commit)
	wsReq := workspaceStartRequest("ws-race")
	wsReq.TaskID = "session-race"
	wsReq.AttemptID = "turn-race"
	wsReq.RequestID = "start-race"
	wsReq.AskPermission = true
	wsStarted, err := r.Start(context.Background(), wsReq)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-started
	waitForPhase(t, r, wsStarted.AttemptID, runner.PhaseRunning)

	errCh := make(chan error, 1)
	go func() {
		_, serr := r.Steer(context.Background(), steerReq(wsStarted, "s-race", "pivot"))
		errCh <- serr
	}()
	// Give Steer a moment to block on gate.ch, then trigger parkOnPermission.
	time.Sleep(50 * time.Millisecond)
	close(releaseAsk)

	select {
	case err := <-errCh:
		assertRunnerErrorCode(t, err, runner.ErrorBusy, true)
	case <-time.After(2 * time.Second):
		t.Fatal("blocked Steer did not unblock when permission park fired")
	}

	waitForPhase(t, r, wsStarted.AttemptID, runner.PhaseNeedsInput)
	parked, err := r.Inspect(context.Background(), wsStarted.AttemptID)
	if err != nil {
		t.Fatalf("Inspect parked: %v", err)
	}
	if _, err := r.Resume(context.Background(), permissionResume(parked, "perm-race", runner.PermissionDeny, "")); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	waitForPhase(t, r, wsStarted.AttemptID, runner.PhaseCompleted)
}
