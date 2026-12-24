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
	"slices"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
)

// MCPTokenRefresher is implemented by runner clients that accept mid-attempt
// updates to a live attempt's local MCP auth proxy bearer tokens.
type MCPTokenRefresher interface {
	RefreshMCPTokens(ctx context.Context, req runner.RefreshMCPTokensRequest) (runner.Receipt, error)
}

const (
	defaultMCPTokenRefreshInterval = 4 * time.Minute
	minMCPTokenRefreshInterval     = 30 * time.Second
	mcpTokenRefreshLead            = 4 * time.Minute
	mcpTokenRefreshRetryInitial    = 15 * time.Second
	mcpTokenRefreshRetryMax        = 30 * time.Second
)

func (t *run) setMCPTokenExpiresAt(expiresAt time.Time) {
	if expiresAt.IsZero() {
		return
	}
	t.mcpTokenMu.Lock()
	t.mcpTokenExpiresAt = expiresAt
	t.mcpTokenMu.Unlock()
}

func (t *run) currentMCPTokenExpiresAt() time.Time {
	t.mcpTokenMu.Lock()
	expiresAt := t.mcpTokenExpiresAt
	t.mcpTokenMu.Unlock()
	if !expiresAt.IsZero() {
		return expiresAt
	}
	return t.cfg.MCPTokenExpiresAt
}

// nextMCPTokenRefreshDelay picks when to push the next token update. It
// refreshes at whichever comes first: half of remaining lifetime or
// mcpTokenRefreshLead before expiry, capped at defaultMCPTokenRefreshInterval.
func nextMCPTokenRefreshDelay(now, expiresAt time.Time, afterSuccess bool) time.Duration {
	if expiresAt.IsZero() {
		return defaultMCPTokenRefreshInterval
	}
	remaining := expiresAt.Sub(now)
	var delay time.Duration
	if remaining <= 0 {
		delay = 0
	} else {
		delay = min(remaining/2, remaining-mcpTokenRefreshLead)
		if delay < 0 {
			delay = 0
		}
		if delay > defaultMCPTokenRefreshInterval {
			delay = defaultMCPTokenRefreshInterval
		}
	}
	if afterSuccess && delay < minMCPTokenRefreshInterval {
		// Avoid tight refresh loops if the minter fell back to a near-expiry token.
		return minMCPTokenRefreshInterval
	}
	return delay
}

func isPermanentMCPRefreshError(err error) bool {
	refusal, ok := dispatch.Refusal(err)
	if !ok {
		return false
	}
	switch refusal.Code {
	case runner.ErrorStaleAttempt, runner.ErrorUnsupportedCapability, runner.ErrorInvalidRequest, runner.ErrorUnsupportedVersion:
		return true
	default:
		return false
	}
}

// startMCPTokenRefresh launches a background goroutine that pushes fresh MCP
// server bearer tokens to the runner's per-attempt MCP auth proxy before expiry.
// Older runners that do not advertise runner.MCPTokenRefreshCapability are left
// untouched (no-op).
func (t *run) startMCPTokenRefresh(ctx context.Context, pos dispatch.Position) func() {
	noop := func() {}
	if t.cfg.RefreshMCPTokens == nil || len(t.cfg.MCPServers) == 0 || pos.AttemptID == "" {
		return noop
	}
	refresher, ok := t.runner.(MCPTokenRefresher)
	if !ok {
		return noop
	}

	got, hasCaps, capErr := t.capabilities(ctx)
	if hasCaps && capErr == nil && !slices.Contains(got.Verification, runner.MCPTokenRefreshCapability) {
		return noop
	}
	if !hasCaps {
		return noop
	}

	refreshCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		capReady := capErr == nil
		retryDelay := time.Duration(0)
		afterSuccess := false
		expiresAt := t.currentMCPTokenExpiresAt()

		for {
			wait := retryDelay
			if retryDelay == 0 {
				wait = nextMCPTokenRefreshDelay(time.Now(), expiresAt, afterSuccess)
			}
			timer := time.NewTimer(wait)
			select {
			case <-refreshCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}

			if !capReady {
				caps, ok, err := t.capabilities(refreshCtx)
				if !ok {
					return
				}
				if err != nil {
					retryDelay = nextMCPRefreshRetryDelay(retryDelay)
					continue
				}
				if !slices.Contains(caps.Verification, runner.MCPTokenRefreshCapability) {
					return
				}
				capReady = true
			}

			tokens, nextExp, err := t.cfg.RefreshMCPTokens(refreshCtx)
			if err != nil {
				if refreshCtx.Err() != nil || errors.Is(err, context.Canceled) {
					return
				}
				retryDelay = nextMCPRefreshRetryDelay(retryDelay)
				afterSuccess = false
				continue
			}
			filtered := make(map[string]string, len(tokens))
			for name, tok := range tokens {
				if trimmed := strings.TrimSpace(tok); trimmed != "" {
					filtered[name] = trimmed
				}
			}
			if len(filtered) == 0 {
				retryDelay = nextMCPRefreshRetryDelay(retryDelay)
				afterSuccess = false
				continue
			}

			_, err = refresher.RefreshMCPTokens(refreshCtx, runner.RefreshMCPTokensRequest{
				ProtocolVersion: runner.ProtocolVersion,
				RequestID:       newID(),
				TaskID:          pos.TaskID,
				AttemptID:       pos.AttemptID,
				AttemptEpoch:    pos.Epoch,
				Tokens:          filtered,
			})
			if err != nil {
				if refreshCtx.Err() != nil || isPermanentMCPRefreshError(err) {
					return
				}
				retryDelay = nextMCPRefreshRetryDelay(retryDelay)
				afterSuccess = false
				continue
			}

			retryDelay = 0
			afterSuccess = true
			expiresAt = nextExp
			t.setMCPTokenExpiresAt(nextExp)
		}
	}()

	return func() {
		cancel()
		<-done
	}
}

func nextMCPRefreshRetryDelay(current time.Duration) time.Duration {
	if current == 0 {
		return mcpTokenRefreshRetryInitial
	}
	return min(current*2, mcpTokenRefreshRetryMax)
}
