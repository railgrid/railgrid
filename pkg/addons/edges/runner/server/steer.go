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
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func adapterSupportsSteer(adapter harness.Adapter) bool {
	capable, ok := adapter.(harness.SteerCapable)
	return ok && capable.SupportsSteer()
}

// steerGate connects POST /runner/v1/attempts/{id}/steer to a live adapter's
// Launch.Steer channel without holding Runner.mu across delivery.
type steerGate struct {
	// deliverMu serializes concurrent Steer calls and retries for one attempt.
	// Never acquire deliverMu while holding Runner.mu.
	deliverMu sync.Mutex

	// ch is never closed; done signals teardown so sends never panic.
	ch       chan harness.SteerRequest
	done     chan struct{}
	doneOnce sync.Once

	parkMu sync.Mutex
	parked bool
	parkCh chan struct{}
}

func newSteerGate() *steerGate {
	return &steerGate{
		ch:     make(chan harness.SteerRequest),
		done:   make(chan struct{}),
		parkCh: make(chan struct{}),
	}
}

func (g *steerGate) close() {
	g.doneOnce.Do(func() {
		close(g.done)
	})
}

func (g *steerGate) setParked(parked bool) {
	g.parkMu.Lock()
	defer g.parkMu.Unlock()
	if g.parked == parked {
		return
	}
	g.parked = parked
	if parked {
		close(g.parkCh)
		return
	}
	g.parkCh = make(chan struct{})
}

func (g *steerGate) currentParkCh() <-chan struct{} {
	g.parkMu.Lock()
	defer g.parkMu.Unlock()
	return g.parkCh
}

func validateSteerInstructions(instructions string) error {
	if strings.TrimSpace(instructions) == "" {
		return errors.New("instructions must not be empty")
	}
	if len(instructions) > runner.MaxSteerInstructionsBytes {
		return fmt.Errorf("instructions exceed %d bytes", runner.MaxSteerInstructionsBytes)
	}
	if !utf8.ValidString(instructions) {
		return errors.New("instructions must be valid UTF-8")
	}
	if strings.ContainsRune(instructions, 0) {
		return errors.New("instructions must not contain NUL bytes")
	}
	return nil
}

func (r *Runner) checkSteerStateLocked(attempt *attemptRecord) *runner.Error {
	receipt := receiptForResponse(attempt.Receipt)
	if attempt.Start.RepositoryID != "" || attempt.Start.ExportGitResult {
		return protocolError(runner.ErrorForbidden, false, "repository attempts cannot be steered", &receipt)
	}
	if attempt.Receipt.Phase.IsTerminal() || attempt.Receipt.Phase == runner.PhaseCancelling || attempt.CancelPending {
		return protocolError(runner.ErrorStaleAttempt, false, "attempt is no longer running", &receipt)
	}
	switch attempt.Receipt.Phase {
	case runner.PhaseAccepted, runner.PhaseStarting:
		return protocolError(runner.ErrorBusy, true, "attempt is still starting", &receipt)
	case runner.PhaseNeedsInput:
		return protocolError(runner.ErrorBusy, true, "attempt is waiting for input", &receipt)
	case runner.PhaseRunning:
		return nil
	default:
		return protocolError(runner.ErrorBusy, true, "attempt is not ready to accept steering", &receipt)
	}
}

// Steer delivers a mid-turn steering message to an actively running attempt.
func (r *Runner) Steer(ctx context.Context, request runner.SteerRequest) (runner.Receipt, error) {
	if err := validateMutationIdentity(request.TaskID, request.AttemptID, request.AttemptEpoch, request.RequestID); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	if request.ProtocolVersion != runner.ProtocolVersion {
		return runner.Receipt{}, protocolError(runner.ErrorUnsupportedVersion, false, "protocolVersion must be runner/v1", nil)
	}
	if err := validateSteerInstructions(request.Instructions); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	fingerprint := fingerprintOf(request)
	opKey := operationKey("steer", request.TaskID, request.AttemptID, request.AttemptEpoch, request.RequestID)

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "runner is closed", nil)
	}
	if !adapterSupportsSteer(r.adapter) {
		r.mu.Unlock()
		return runner.Receipt{}, protocolError(runner.ErrorUnsupportedCapability, false, "harness adapter does not support mid-turn steering", nil)
	}
	if prior, ok := r.state.Operations[opKey]; ok {
		if prior.Fingerprint != fingerprint {
			priorReceipt, _ := r.receiptForAttemptLocked(prior.AttemptID)
			r.mu.Unlock()
			return runner.Receipt{}, protocolError(runner.ErrorIdempotencyConflict, false, "request ID was already used with different content", &priorReceipt)
		}
		receipt, err := r.receiptForAttemptLocked(prior.AttemptID)
		r.mu.Unlock()
		return receipt, err
	}
	attempt, err := r.attemptForMutationLocked(request.TaskID, request.AttemptID, request.AttemptEpoch)
	if err != nil {
		r.mu.Unlock()
		return runner.Receipt{}, err
	}
	if stateErr := r.checkSteerStateLocked(attempt); stateErr != nil {
		r.mu.Unlock()
		return runner.Receipt{}, stateErr
	}
	gate := r.steers[request.AttemptID]
	if gate == nil {
		receipt := receiptForResponse(attempt.Receipt)
		r.mu.Unlock()
		return runner.Receipt{}, protocolError(runner.ErrorBusy, true, "attempt is not ready to accept steering", &receipt)
	}
	r.mu.Unlock()

	gate.deliverMu.Lock()
	defer gate.deliverMu.Unlock()

	// Re-check state after acquiring deliverMu in case an earlier steer, cancel,
	// permission park, or completion won the race.
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "runner is closed", nil)
	}
	if prior, ok := r.state.Operations[opKey]; ok {
		if prior.Fingerprint != fingerprint {
			priorReceipt, _ := r.receiptForAttemptLocked(prior.AttemptID)
			r.mu.Unlock()
			return runner.Receipt{}, protocolError(runner.ErrorIdempotencyConflict, false, "request ID was already used with different content", &priorReceipt)
		}
		receipt, err := r.receiptForAttemptLocked(prior.AttemptID)
		r.mu.Unlock()
		return receipt, err
	}
	attempt, err = r.attemptForMutationLocked(request.TaskID, request.AttemptID, request.AttemptEpoch)
	if err != nil {
		r.mu.Unlock()
		return runner.Receipt{}, err
	}
	if stateErr := r.checkSteerStateLocked(attempt); stateErr != nil {
		r.mu.Unlock()
		return runner.Receipt{}, stateErr
	}
	if r.steers[request.AttemptID] != gate {
		receipt := receiptForResponse(attempt.Receipt)
		r.mu.Unlock()
		return runner.Receipt{}, protocolError(runner.ErrorStaleAttempt, false, "attempt is no longer running", &receipt)
	}
	parkCh := gate.currentParkCh()
	r.mu.Unlock()

	reply := make(chan error, 1)
	steerReq := harness.SteerRequest{
		Instructions: request.Instructions,
		Reply:        reply,
	}
	select {
	case gate.ch <- steerReq:
	case <-parkCh:
		return runner.Receipt{}, r.steerCurrentStateError(request.AttemptID, runner.ErrorBusy, true, "attempt is waiting for input")
	case <-gate.done:
		return runner.Receipt{}, r.steerCurrentStateError(request.AttemptID, runner.ErrorStaleAttempt, false, "attempt is no longer running")
	case <-ctx.Done():
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "steer request canceled: "+ctx.Err().Error(), nil)
	}

	var deliverErr error
	select {
	case deliverErr = <-reply:
	case <-parkCh:
		return runner.Receipt{}, r.steerCurrentStateError(request.AttemptID, runner.ErrorBusy, true, "attempt is waiting for input")
	case <-gate.done:
		return runner.Receipt{}, r.steerCurrentStateError(request.AttemptID, runner.ErrorStaleAttempt, false, "attempt is no longer running")
	case <-ctx.Done():
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "steer request canceled: "+ctx.Err().Error(), nil)
	}
	if deliverErr != nil {
		if errors.Is(deliverErr, harness.ErrSteerWaitingForInput) {
			return runner.Receipt{}, r.steerCurrentStateError(request.AttemptID, runner.ErrorBusy, true, "attempt is waiting for input")
		}
		return runner.Receipt{}, r.steerCurrentStateError(request.AttemptID, runner.ErrorUnavailable, true, "deliver steer: "+deliverErr.Error())
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.state.Operations[opKey] = operationRecord{Fingerprint: fingerprint, AttemptID: request.AttemptID}
	attempt, ok := r.state.Attempts[request.AttemptID]
	if !ok {
		return runner.Receipt{}, protocolError(runner.ErrorStaleAttempt, false, "attempt no longer exists", nil)
	}
	if !attempt.Receipt.Phase.IsTerminal() {
		if _, err := r.appendEventLocked(request.AttemptID, runner.EventProgress, "turn steered", nil); err != nil {
			return runner.Receipt{}, err
		}
	}
	if err := r.persistLocked(); err != nil {
		receipt := receiptForResponse(attempt.Receipt)
		return runner.Receipt{}, protocolError(runner.ErrorUnavailable, true, "persist steered attempt: "+err.Error(), &receipt)
	}
	return receiptForResponse(attempt.Receipt), nil
}

func (r *Runner) steerCurrentStateError(attemptID, fallbackCode string, retryable bool, fallbackMsg string) *runner.Error {
	r.mu.Lock()
	defer r.mu.Unlock()
	attempt, ok := r.state.Attempts[attemptID]
	if !ok {
		return protocolError(fallbackCode, retryable, fallbackMsg, nil)
	}
	receipt := receiptForResponse(attempt.Receipt)
	return protocolError(fallbackCode, retryable, fallbackMsg, &receipt)
}
