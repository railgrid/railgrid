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
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
)

// Steerer is implemented by runner clients that support mid-turn steering.
type Steerer interface {
	Steer(ctx context.Context, request runner.SteerRequest) (runner.Receipt, error)
}

const (
	steerPollInterval  = 500 * time.Millisecond
	steerRetryInterval = 250 * time.Millisecond
)

// startSteering drains steering messages from t.sink while an attempt runs and
// forwards them to the runner via Steerer. It checks capabilities and snapshots
// pos synchronously before launching its goroutine.
func (t *run) startSteering(ctx context.Context, pos dispatch.Position, initial []pendingSteer) func() []pendingSteer {
	noop := func() []pendingSteer { return initial }
	if t.cfg.Repository != nil || pos.AttemptID == "" {
		return noop
	}
	steerer, ok := t.runner.(Steerer)
	if !ok {
		return noop
	}
	supported, capErr := t.supportsSteer(ctx)
	if capErr == nil && !supported {
		t.setPendingSteers(nil)
		return func() []pendingSteer { return nil }
	}

	var readyCh <-chan struct{}
	if notifier, ok := t.sink.(runtime.SteeringNotifier); ok {
		readyCh = notifier.SteeringReady()
	}

	steerCtx, cancel := context.WithCancel(ctx)
	done := make(chan []pendingSteer, 1)
	pending := append([]pendingSteer(nil), initial...)
	t.setPendingSteers(pending)

	go func() {
		defer func() {
			t.setPendingSteers(pending)
			done <- pending
		}()

		ensureCap := func() (ready, stop bool) {
			if capErr == nil {
				return true, false
			}
			sup, err := t.supportsSteer(steerCtx)
			if err != nil {
				return false, false
			}
			capErr = nil
			if !sup {
				pending = nil
				t.setPendingSteers(nil)
				return false, true
			}
			return true, false
		}

		drain := func() {
			if capErr != nil {
				return
			}
			t.steerCkptMu.Lock()
			defer t.steerCkptMu.Unlock()
			msgs, err := t.sink.DrainSteering(steerCtx)
			if err != nil {
				return
			}
			for _, msg := range msgs {
				text := strings.TrimSpace(msg.Content)
				if text == "" {
					continue
				}
				reqID := newID()
				if strings.TrimSpace(msg.ID) != "" {
					reqID = identifier("steer-"+msg.ID, msg.ID)
				}
				pending = append(pending, pendingSteer{
					RequestID:    reqID,
					Instructions: text,
				})
			}
			t.setPendingSteers(pending)
		}

		// flush delivers queued steers in order. It returns stop=true when the
		// runner permanently refuses steering for this attempt.
		flush := func() (stop bool) {
			for len(pending) > 0 {
				if steerCtx.Err() != nil {
					return true
				}
				head := pending[0]
				_, err := steerer.Steer(steerCtx, runner.SteerRequest{
					ProtocolVersion: runner.ProtocolVersion,
					TaskID:          pos.TaskID,
					AttemptID:       pos.AttemptID,
					AttemptEpoch:    pos.Epoch,
					RequestID:       head.RequestID,
					Instructions:    head.Instructions,
				})
				if err == nil {
					pending = pending[1:]
					t.setPendingSteers(pending)
					continue
				}
				if steerCtx.Err() != nil {
					return true
				}
				switch classifySteerError(err) {
				case steerErrStop:
					pending = nil
					t.setPendingSteers(nil)
					return true
				case steerErrDrop:
					pending = pending[1:]
					t.setPendingSteers(pending)
					continue
				default:
					return false
				}
			}
			return false
		}

		step := func() (stop bool) {
			ready, stop := ensureCap()
			if stop {
				return true
			}
			if !ready {
				return false
			}
			drain()
			return flush()
		}

		if step() {
			return
		}

		pollTicker := time.NewTicker(steerPollInterval)
		defer pollTicker.Stop()

		var retryTimer *time.Timer
		var retryCh <-chan time.Time
		defer func() {
			if retryTimer != nil {
				retryTimer.Stop()
			}
		}()

		scheduleRetry := func() {
			if len(pending) == 0 {
				if retryTimer != nil {
					retryTimer.Stop()
					retryTimer = nil
					retryCh = nil
				}
				return
			}
			if retryTimer == nil {
				retryTimer = time.NewTimer(steerRetryInterval)
			} else {
				if !retryTimer.Stop() {
					select {
					case <-retryTimer.C:
					default:
					}
				}
				retryTimer.Reset(steerRetryInterval)
			}
			retryCh = retryTimer.C
		}

		scheduleRetry()

		for {
			select {
			case <-steerCtx.Done():
				return
			case <-readyCh:
				if step() {
					return
				}
				scheduleRetry()
			case <-pollTicker.C:
				if step() {
					return
				}
				scheduleRetry()
			case <-retryCh:
				retryCh = nil
				if step() {
					return
				}
				scheduleRetry()
			}
		}
	}()

	return func() []pendingSteer {
		cancel()
		return <-done
	}
}

type steerErrAction int

const (
	steerErrRetry steerErrAction = iota
	steerErrDrop
	steerErrStop
)

func classifySteerError(err error) steerErrAction {
	var rerr *runner.Error
	if errors.As(err, &rerr) {
		switch rerr.Code {
		case runner.ErrorStaleAttempt, runner.ErrorUnsupportedCapability, runner.ErrorForbidden, runner.ErrorUnsupportedVersion:
			return steerErrStop
		case runner.ErrorInvalidRequest:
			return steerErrDrop
		case runner.ErrorBusy:
			return steerErrRetry
		case runner.ErrorUnavailable:
			if !rerr.Retryable {
				return steerErrStop
			}
			return steerErrRetry
		default:
			if rerr.Retryable {
				return steerErrRetry
			}
			return steerErrDrop
		}
	}
	var herr *client.HTTPError
	if errors.As(err, &herr) {
		switch herr.StatusCode {
		case http.StatusForbidden:
			return steerErrStop
		case http.StatusUnauthorized, http.StatusNotFound, http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusConflict:
			return steerErrRetry
		}
		if herr.StatusCode >= 400 && herr.StatusCode < 500 {
			return steerErrDrop
		}
		return steerErrRetry
	}
	return steerErrRetry
}
