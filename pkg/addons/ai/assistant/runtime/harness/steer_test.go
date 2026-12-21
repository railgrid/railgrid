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

package harness

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
)

type steerableFakeRunner struct {
	fakeRunner
	caps   runner.Capabilities
	capFn  func() (runner.Capabilities, error)
	steers []runner.SteerRequest
	fn     func(runner.SteerRequest) (runner.Receipt, error)
	got    chan runner.SteerRequest
}

func (f *steerableFakeRunner) Capabilities(context.Context) (runner.Capabilities, error) {
	if f.capFn != nil {
		return f.capFn()
	}
	return f.caps, nil
}

func (f *steerableFakeRunner) Steer(_ context.Context, req runner.SteerRequest) (runner.Receipt, error) {
	f.mu.Lock()
	f.steers = append(f.steers, req)
	fn := f.fn
	got := f.got
	f.mu.Unlock()
	if got != nil {
		got <- req
	}
	if fn != nil {
		return fn(req)
	}
	return f.current(), nil
}

type steerSink struct {
	sink
	readyCh chan struct{}
	mu      sync.Mutex
	queued  []runtime.Message
}

func (s *steerSink) SteeringReady() <-chan struct{} { return s.readyCh }

func (s *steerSink) DrainSteering(context.Context) ([]runtime.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.queued
	s.queued = nil
	return out, nil
}

func (s *steerSink) enqueue(text string) {
	s.mu.Lock()
	s.queued = append(s.queued, runtime.Message{Role: runtime.RoleUser, Content: text})
	s.mu.Unlock()
	select {
	case s.readyCh <- struct{}{}:
	default:
	}
}

func TestSteeringForwarderDeliversAndRetriesWithSameRequestID(t *testing.T) {
	attempts := 0
	fr := &steerableFakeRunner{
		caps: runner.Capabilities{Verification: []string{runner.SteerCapability}},
		got:  make(chan runner.SteerRequest, 4),
	}
	fr.fn = func(req runner.SteerRequest) (runner.Receipt, error) {
		attempts++
		if attempts == 1 {
			return runner.Receipt{}, &runner.Error{Code: runner.ErrorBusy, Retryable: true, Message: "parked"}
		}
		return runner.Receipt{Phase: runner.PhaseRunning}, nil
	}
	ss := &steerSink{readyCh: make(chan struct{}, 1)}
	tr := &run{runner: fr, sink: ss}
	pos := dispatch.Position{TaskID: "task-1", AttemptID: "att-1", Epoch: 1}

	stop := tr.startSteering(context.Background(), pos, nil)
	ss.enqueue("redirect now")

	first := <-fr.got
	second := <-fr.got
	if first.RequestID == "" || first.RequestID != second.RequestID {
		t.Fatalf("retry changed RequestID: first=%q second=%q", first.RequestID, second.RequestID)
	}
	if second.Instructions != "redirect now" || second.AttemptID != "att-1" || second.AttemptEpoch != 1 {
		t.Fatalf("unexpected steer request: %+v", second)
	}
	remaining := stop()
	if len(remaining) != 0 {
		t.Fatalf("remaining = %+v, want empty", remaining)
	}
}

func TestSteeringForwarderSkipsWithoutCapabilityOrOnRepository(t *testing.T) {
	fr := &steerableFakeRunner{
		caps: runner.Capabilities{Verification: []string{runner.InputFilesCapability}},
		got:  make(chan runner.SteerRequest, 1),
	}
	ss := &steerSink{readyCh: make(chan struct{}, 1)}
	ss.enqueue("should not send")
	pos := dispatch.Position{TaskID: "task-1", AttemptID: "att-1", Epoch: 1}

	trNoCap := &run{runner: fr, sink: ss}
	stop := trNoCap.startSteering(context.Background(), pos, nil)
	if rem := stop(); len(rem) != 0 {
		t.Fatalf("no-cap remaining = %+v", rem)
	}
	if len(fr.steers) != 0 {
		t.Fatalf("sent steer without %q capability", runner.SteerCapability)
	}

	fr.caps.Verification = []string{runner.SteerCapability}
	trRepo := &run{runner: fr, sink: ss, cfg: Config{Repository: &Repository{RepositoryID: "r", BaseCommit: "0123456789012345678901234567890123456789"}}}
	stop = trRepo.startSteering(context.Background(), pos, nil)
	if rem := stop(); len(rem) != 0 {
		t.Fatalf("repo remaining = %+v", rem)
	}
	if len(fr.steers) != 0 {
		t.Fatalf("sent steer on repository run")
	}
}

func TestSteeringForwarderStopsOnStaleAndPreservesPendingOnPark(t *testing.T) {
	// Stale attempt exits cleanly with empty pending.
	frStale := &steerableFakeRunner{
		caps: runner.Capabilities{Verification: []string{runner.SteerCapability}},
		got:  make(chan runner.SteerRequest, 2),
		fn: func(runner.SteerRequest) (runner.Receipt, error) {
			return runner.Receipt{}, &runner.Error{Code: runner.ErrorStaleAttempt, Retryable: false, Message: "done"}
		},
	}
	ss := &steerSink{readyCh: make(chan struct{}, 1)}
	ss.enqueue("late steer")
	trStale := &run{runner: frStale, sink: ss}
	stop := trStale.startSteering(context.Background(), dispatch.Position{TaskID: "t", AttemptID: "a", Epoch: 1}, nil)
	<-frStale.got
	if rem := stop(); len(rem) != 0 {
		t.Fatalf("stale remaining = %+v, want empty", rem)
	}

	// Busy steer kept across park is persisted in state.PendingSteers.
	trPark := &run{
		address: "cluster/edge/antigravity",
		sink:    ss,
		pos:     dispatch.Position{TaskID: "t", AttemptID: "a", Epoch: 1},
	}
	raw, err := trPark.stateWithSteers(dispatch.Snapshot{Position: trPark.pos}, &park{CallID: "p1"}, []pendingSteer{
		{RequestID: "req-1", Instructions: "keep me"},
	})
	if err != nil {
		t.Fatalf("stateWithSteers: %v", err)
	}
	var decoded state
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	if len(decoded.PendingSteers) != 1 || decoded.PendingSteers[0].RequestID != "req-1" || decoded.PendingSteers[0].Instructions != "keep me" {
		t.Fatalf("decoded.PendingSteers = %+v", decoded.PendingSteers)
	}
	// Ensure stop waits cleanly even when retrying.
	frBusy := &steerableFakeRunner{
		caps: runner.Capabilities{Verification: []string{runner.SteerCapability}},
		got:  make(chan runner.SteerRequest, 4),
		fn: func(runner.SteerRequest) (runner.Receipt, error) {
			return runner.Receipt{}, &runner.Error{Code: runner.ErrorBusy, Retryable: true, Message: "parked"}
		},
	}
	trRetry := &run{runner: frBusy, sink: ss}
	stop = trRetry.startSteering(context.Background(), dispatch.Position{TaskID: "t", AttemptID: "a", Epoch: 1}, decoded.PendingSteers)
	select {
	case req := <-frBusy.got:
		if req.RequestID != "req-1" {
			t.Fatalf("initial retry changed RequestID: %q", req.RequestID)
		}
	case <-time.After(time.Second):
		t.Fatal("pending steer was not sent on startup")
	}
	if rem := stop(); len(rem) != 1 || rem[0].RequestID != "req-1" {
		t.Fatalf("stop remaining = %+v, want req-1", rem)
	}
}

func TestRemoteImplementsSteererAndCheckpointPreservesPendingSteers(t *testing.T) {
	var _ Steerer = (*Remote)(nil)

	if got := classifySteerError(&runner.Error{Code: runner.ErrorUnavailable, Retryable: false, Message: "gone"}); got != steerErrStop {
		t.Fatalf("non-retryable ErrorUnavailable = %v, want steerErrStop", got)
	}
	if got := classifySteerError(&runner.Error{Code: runner.ErrorUnavailable, Retryable: true, Message: "temp"}); got != steerErrRetry {
		t.Fatalf("retryable ErrorUnavailable = %v, want steerErrRetry", got)
	}

	fr := &steerableFakeRunner{
		caps: runner.Capabilities{Verification: []string{runner.SteerCapability}},
		got:  make(chan runner.SteerRequest, 4),
		fn: func(runner.SteerRequest) (runner.Receipt, error) {
			return runner.Receipt{}, &runner.Error{Code: runner.ErrorBusy, Retryable: true, Message: "parked"}
		},
	}
	ss := &steerSink{readyCh: make(chan struct{}, 1)}
	tr := &run{address: "cluster/edge/codex", runner: fr, sink: ss, pos: dispatch.Position{TaskID: "t", AttemptID: "a", Epoch: 1}}
	stop := tr.startSteering(context.Background(), tr.pos, []pendingSteer{{RequestID: "req-ckpt", Instructions: "keep across ckpt"}})
	<-fr.got
	if err := tr.checkpoint(context.Background(), dispatch.Snapshot{Position: tr.pos}, nil); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if rem := stop(); len(rem) != 1 || rem[0].RequestID != "req-ckpt" {
		t.Fatalf("stop remaining = %+v, want req-ckpt", rem)
	}
	var decoded state
	if len(ss.checkpoints) == 0 {
		t.Fatal("expected checkpoint to be recorded")
	}
	if err := json.Unmarshal(ss.checkpoints[len(ss.checkpoints)-1], &decoded); err != nil {
		t.Fatalf("unmarshal checkpoint: %v", err)
	}
	if len(decoded.PendingSteers) != 1 || decoded.PendingSteers[0].RequestID != "req-ckpt" {
		t.Fatalf("checkpoint PendingSteers = %+v, want req-ckpt", decoded.PendingSteers)
	}
}

func TestSteerDeterministicRequestIDAndUnsupportedClearsPending(t *testing.T) {
	// 1. Deterministic RequestID derived from msg.ID.
	fr := &steerableFakeRunner{
		caps: runner.Capabilities{Verification: []string{runner.SteerCapability}},
		got:  make(chan runner.SteerRequest, 2),
		fn: func(runner.SteerRequest) (runner.Receipt, error) {
			return runner.Receipt{}, nil
		},
	}
	ss := &steerSink{readyCh: make(chan struct{}, 1)}
	ss.mu.Lock()
	ss.queued = append(ss.queued, runtime.Message{ID: "msg-abc-123", Content: "steer once"})
	ss.mu.Unlock()
	tr := &run{runner: fr, sink: ss}
	stop := tr.startSteering(context.Background(), dispatch.Position{TaskID: "t", AttemptID: "a", Epoch: 1}, nil)
	req := <-fr.got
	wantID := identifier("steer-msg-abc-123", "msg-abc-123")
	if req.RequestID != wantID {
		t.Fatalf("RequestID = %q, want %q", req.RequestID, wantID)
	}
	if rem := stop(); len(rem) != 0 {
		t.Fatalf("remaining = %+v, want empty", rem)
	}

	// 2. When initial capability check fails transiently and later returns false, pending is cleared.
	var capCalls int32
	frLate := &steerableFakeRunner{
		got: make(chan runner.SteerRequest, 2),
		capFn: func() (runner.Capabilities, error) {
			if capCalls == 0 {
				capCalls++
				return runner.Capabilities{}, errors.New("temporary cap error")
			}
			return runner.Capabilities{}, nil
		},
	}
	ss2 := &steerSink{readyCh: make(chan struct{}, 1)}
	tr2 := &run{runner: frLate, sink: ss2}
	stop2 := tr2.startSteering(context.Background(), dispatch.Position{TaskID: "t", AttemptID: "a", Epoch: 1}, []pendingSteer{{RequestID: "r1", Instructions: "drop me"}})
	time.Sleep(steerRetryInterval + 50*time.Millisecond)
	if rem := stop2(); len(rem) != 0 {
		t.Fatalf("expected pending steers cleared after supportsSteer returned false, got %+v", rem)
	}
}
