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
	"strings"
	"sync"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const defaultElicitationParkTimeout = 30 * time.Minute

func (c *Config) elicitationParkTimeout() time.Duration {
	if c.ElicitationParkTimeoutSeconds > 0 {
		return time.Duration(c.ElicitationParkTimeoutSeconds) * time.Second
	}
	return defaultElicitationParkTimeout
}

// elicitationGate holds one live attempt's in-band ACP elicitation channel.
// Unlike permissionGate, an elicitation park carries a bounded TTL: if nobody
// answers before it expires, the live RPC is cancelled and the receipt stays
// durably parked as needs_input so a later Resume falls back to session resume.
type elicitationGate struct {
	mu        sync.Mutex
	requestID string
	answer    chan harness.ElicitationAnswer
	clock     *workClock
}

func (g *elicitationGate) open(requestID string) chan harness.ElicitationAnswer {
	g.mu.Lock()
	defer g.mu.Unlock()
	answer := make(chan harness.ElicitationAnswer, 1)
	g.requestID = requestID
	g.answer = answer
	return answer
}

func (g *elicitationGate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requestID = ""
	g.answer = nil
}

func (g *elicitationGate) deliver(requestID string, answer harness.ElicitationAnswer) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.answer == nil || g.requestID == "" || g.requestID != requestID {
		return false
	}
	g.answer <- answer
	g.requestID = ""
	g.answer = nil
	return true
}

type attemptElicitations struct {
	runner    *Runner
	attemptID string
	timeout   time.Duration
}

var _ harness.ElicitationAsker = (*attemptElicitations)(nil)

func (e *attemptElicitations) AskElicitation(ctx context.Context, request harness.ElicitationRequest) (harness.ElicitationAnswer, error) {
	id := strings.TrimSpace(request.ID)
	if id == "" {
		id = strings.TrimSpace(request.Clarification.ID)
	}
	if !validClarificationID(id) {
		return harness.ElicitationAnswer{Action: "cancel"}, errors.New("harness elicitation request ID is invalid")
	}
	request.ID = id
	request.Clarification.ID = id
	if !validHarnessClarification(&request.Clarification) {
		return harness.ElicitationAnswer{Action: "cancel"}, errors.New("harness elicitation clarification is invalid or oversized")
	}
	answer, err := e.runner.parkOnElicitation(e.attemptID, request)
	if err != nil {
		return harness.ElicitationAnswer{Action: "cancel"}, err
	}
	timeout := e.timeout
	if timeout <= 0 {
		timeout = defaultElicitationParkTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case ans := <-answer:
		return ans, nil
	case <-timer.C:
		if !e.runner.expireElicitationGate(e.attemptID, request.ID) {
			select {
			case ans := <-answer:
				return ans, nil
			default:
			}
		}
		return harness.ElicitationAnswer{Action: "cancel"}, harness.ErrElicitationParkExpired
	case <-ctx.Done():
		if !e.runner.abandonElicitation(e.attemptID, request.ID) {
			select {
			case ans := <-answer:
				return ans, nil
			default:
			}
		}
		return harness.ElicitationAnswer{Action: "cancel"}, nil
	}
}

func (r *Runner) parkOnElicitation(attemptID string, request harness.ElicitationRequest) (chan harness.ElicitationAnswer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	attempt, ok := r.state.Attempts[attemptID]
	if !ok {
		return nil, errors.New("attempt no longer exists")
	}
	if attempt.Receipt.Phase.IsTerminal() || attempt.Receipt.Phase == runner.PhaseCancelling {
		return nil, errors.New("attempt is no longer accepting an elicitation request")
	}
	if attempt.Receipt.Permission != nil {
		return nil, errors.New("attempt is already parked on a permission request")
	}
	gate := r.elicitations[attemptID]
	if gate == nil {
		return nil, errors.New("attempt has no elicitation gate in this process")
	}
	gate.mu.Lock()
	busy := gate.requestID != ""
	gate.mu.Unlock()
	if busy {
		return nil, errors.New("attempt is already parked on an elicitation request")
	}
	answer := gate.open(request.ID)
	gate.clock.pause()
	prevPhase := attempt.Receipt.Phase
	prevBlocker := attempt.Receipt.Blocker
	prevClarification := attempt.Receipt.Clarification
	prevPermission := attempt.Receipt.Permission
	prevUpdatedAt := attempt.Receipt.UpdatedAt
	clar := cloneClarification(&request.Clarification)
	attempt.Receipt.Phase = runner.PhaseNeedsInput
	attempt.Receipt.Blocker = "the harness asked a product question"
	attempt.Receipt.Permission = nil
	attempt.Receipt.Clarification = clar
	attempt.Receipt.UpdatedAt = eventNow()
	if _, err := r.appendEventLocked(attemptID, runner.EventNeedsInput, attempt.Receipt.Blocker, nil); err != nil {
		gate.close()
		gate.clock.unpause()
		attempt.Receipt.Phase = prevPhase
		attempt.Receipt.Blocker = prevBlocker
		attempt.Receipt.Clarification = prevClarification
		attempt.Receipt.Permission = prevPermission
		attempt.Receipt.UpdatedAt = prevUpdatedAt
		return nil, err
	}
	if err := r.persistLocked(); err != nil {
		gate.close()
		gate.clock.unpause()
		attempt.Receipt.Phase = prevPhase
		attempt.Receipt.Blocker = prevBlocker
		attempt.Receipt.Clarification = prevClarification
		attempt.Receipt.Permission = prevPermission
		attempt.Receipt.UpdatedAt = prevUpdatedAt
		return nil, err
	}
	if sg := r.steers[attemptID]; sg != nil {
		sg.setParked(true)
	}
	return answer, nil
}

// expireElicitationGate closes the live gate while deliberately keeping
// Receipt.Phase = PhaseNeedsInput and Receipt.Clarification intact so a later
// Resume falls through to durable session resume. The workClock remains paused
// while the expired live RPC cancels so teardown cannot trigger a spurious
// duration-overrun failure.
func (r *Runner) expireElicitationGate(attemptID, requestID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	gate := r.elicitations[attemptID]
	if gate == nil {
		return false
	}
	gate.mu.Lock()
	matches := gate.requestID == requestID
	gate.mu.Unlock()
	if !matches {
		return false
	}
	gate.close()
	if sg := r.steers[attemptID]; sg != nil {
		sg.setParked(false)
	}
	return true
}

func (r *Runner) abandonElicitation(attemptID, requestID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	gate := r.elicitations[attemptID]
	matched := false
	if gate != nil {
		gate.mu.Lock()
		matched = gate.requestID == requestID
		gate.mu.Unlock()
		if matched {
			gate.close()
			gate.clock.unpause()
		}
	}
	if sg := r.steers[attemptID]; sg != nil && matched {
		sg.setParked(false)
	}
	attempt, ok := r.state.Attempts[attemptID]
	if !ok {
		return matched
	}
	if attempt.Receipt.Clarification == nil || attempt.Receipt.Clarification.ID != requestID {
		return matched
	}
	if !matched && gate != nil {
		// An answer was already delivered right as ctx cancelled; do not drop
		// the clarification if the live channel still holds it.
		return false
	}
	attempt.Receipt.Clarification = nil
	if attempt.Receipt.Phase == runner.PhaseNeedsInput && attempt.Receipt.Permission == nil {
		attempt.Receipt.Phase = runner.PhaseRunning
		attempt.Receipt.Blocker = ""
	}
	attempt.Receipt.UpdatedAt = eventNow()
	_ = r.persistLocked()
	return matched
}

// resumeElicitationLocked delivers a human answer directly into a live blocked
// elicitation gate if one exists for attempt. When no live gate exists (runner
// restart or park-TTL expiry), handled is false so Resume falls through cleanly
// to durable session resume.
func (r *Runner) resumeElicitationLocked(attempt *attemptRecord, request runner.ResumeRequest, credential harness.Credential, opKey, fingerprint string) (runner.Receipt, bool, error) {
	outstanding := attempt.Receipt.Clarification
	if gate := r.elicitations[attempt.Receipt.AttemptID]; gate != nil {
		gate.mu.Lock()
		gateActive := gate.requestID != ""
		gate.mu.Unlock()
		if gateActive && (outstanding == nil || request.ClarificationID == "" || request.ClarificationID != outstanding.ID) {
			return runner.Receipt{}, true, protocolError(runner.ErrorCheckpointUnavailable, false, "resume clarification does not match the outstanding question", &attempt.Receipt)
		}
		if !gateActive {
			return runner.Receipt{}, false, nil
		}
	} else if outstanding == nil || request.ClarificationID == "" || request.ClarificationID != outstanding.ID {
		return runner.Receipt{}, false, nil
	}
	if strings.TrimSpace(request.Resolution) == "" {
		return runner.Receipt{}, true, protocolError(runner.ErrorInvalidRequest, false, "resume requires an explicit resolution", &attempt.Receipt)
	}
	attemptID := attempt.Receipt.AttemptID
	gate := r.elicitations[attemptID]
	if gate == nil {
		return runner.Receipt{}, false, nil
	}
	if !gate.deliver(request.ClarificationID, harness.ElicitationAnswer{
		Action:  "accept",
		RawText: request.Resolution,
	}) {
		return runner.Receipt{}, false, nil
	}
	// Long in-band parks can outlive short-lived MCP bearer tokens; refresh
	// matching upstream tokens on the live proxy when Resume carries fresh ones.
	if len(credential.MCPServers) > 0 && r.mcpProxy != nil {
		if proxyKey := r.mcpProxyKeys[attemptID]; proxyKey != "" {
			tokens := make(map[string]string, len(credential.MCPServers))
			for _, s := range credential.MCPServers {
				if s.Name != "" && s.Token != "" {
					tokens[s.Name] = s.Token
				}
			}
			if len(tokens) > 0 {
				if r.mcpProxy.UpdateTokens(proxyKey, tokens) == nil {
					if cur, ok := r.credentials[attemptID]; ok {
						updated := append([]harness.MCPServer(nil), cur.MCPServers...)
						for i := range updated {
							if tok, ok := tokens[updated[i].Name]; ok {
								updated[i].Token = tok
							}
						}
						cur.MCPServers = updated
						r.credentials[attemptID] = cur
					}
				}
			}
		}
	}
	gate.clock.unpause()
	if sg := r.steers[attemptID]; sg != nil {
		sg.setParked(false)
	}
	attempt.Receipt.Clarification = nil
	attempt.Receipt.Phase = runner.PhaseRunning
	attempt.Receipt.Blocker = ""
	attempt.Receipt.LastError = nil
	attempt.Receipt.UpdatedAt = eventNow()
	if _, err := r.appendEventLocked(attemptID, runner.EventProgress, "question answered", nil); err != nil {
		return runner.Receipt{}, true, protocolError(runner.ErrorUnavailable, true, err.Error(), &attempt.Receipt)
	}
	r.state.Operations[opKey] = operationRecord{Fingerprint: fingerprint, AttemptID: attemptID}
	if err := r.persistLocked(); err != nil {
		return runner.Receipt{}, true, protocolError(runner.ErrorUnavailable, true, err.Error(), &attempt.Receipt)
	}
	return receiptForResponse(attempt.Receipt), true, nil
}
