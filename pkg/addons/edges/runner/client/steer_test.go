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

package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

func TestSteerPostsToAttemptSteerAndMapsErrors(t *testing.T) {
	var (
		gotBody runner.SteerRequest
		c       *Client
		f       *fixture
	)
	c, f = newFixtureClient(t, edgeObject(testEdge, testHarness), runner.Capabilities{
		ProtocolVersion: runner.ProtocolVersion,
		RunnerID:        testRunner,
		Ready:           true,
		Verification:    []string{runner.SteerCapability},
	})
	f.operation = func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != harnessBase()+"/runner/v1/attempts/a1/steer" {
			http.NotFound(w, r)
			return
		}
		seen := f.seen()
		if err := json.Unmarshal(seen[len(seen)-1].Body, &gotBody); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if gotBody.Instructions == "busy" {
			writeJSON(w, http.StatusConflict, runner.Error{Code: runner.ErrorBusy, Retryable: true, Message: "waiting"})
			return
		}
		writeJSON(w, http.StatusAccepted, runner.Receipt{
			ProtocolVersion: runner.ProtocolVersion,
			TaskID:          gotBody.TaskID,
			AttemptID:       gotBody.AttemptID,
			AttemptEpoch:    gotBody.AttemptEpoch,
			Phase:           runner.PhaseRunning,
		})
	}
	receipt, err := c.Steer(context.Background(), runner.SteerRequest{
		TaskID:       "t1",
		AttemptID:    "a1",
		AttemptEpoch: 2,
		RequestID:    "r1",
		Instructions: "pivot",
	})
	if err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if receipt.Phase != runner.PhaseRunning || gotBody.ProtocolVersion != runner.ProtocolVersion || gotBody.Instructions != "pivot" {
		t.Fatalf("receipt=%+v body=%+v", receipt, gotBody)
	}

	_, err = c.Steer(context.Background(), runner.SteerRequest{
		TaskID:       "t1",
		AttemptID:    "a1",
		AttemptEpoch: 2,
		RequestID:    "r2",
		Instructions: "busy",
	})
	var rerr *runner.Error
	if !errors.As(err, &rerr) || rerr.Code != runner.ErrorBusy || !rerr.Retryable {
		t.Fatalf("busy err = %v, want retryable runner.Error(%s)", err, runner.ErrorBusy)
	}
}

func TestSessionEndpointsOpenGetAndRefreshMCPTokens(t *testing.T) {
	c, f := newFixtureClient(t, edgeObject(testEdge, testHarness), runner.Capabilities{
		ProtocolVersion: runner.ProtocolVersion,
		RunnerID:        testRunner,
		Ready:           true,
		Verification:    []string{runner.ACPSessionsCapability},
	})
	f.operation = func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == harnessBase()+"/runner/v1/sessions":
			writeJSON(w, http.StatusOK, runner.SessionInfo{
				SessionID:   "ses-1",
				CurrentMode: "default",
				Warm:        true,
			})
		case r.Method == http.MethodGet && r.URL.Path == harnessBase()+"/runner/v1/sessions/ses-1":
			writeJSON(w, http.StatusOK, runner.SessionInfo{
				SessionID:   "ses-1",
				CurrentMode: "plan",
				Warm:        false,
			})
		case r.Method == http.MethodPost && r.URL.Path == harnessBase()+"/runner/v1/sessions/ses-1/mcp-tokens":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}
	opened, err := c.OpenSession(context.Background(), runner.OpenSessionRequest{
		SessionKey:     "task-1",
		PermissionMode: "default",
	})
	if err != nil || opened.SessionID != "ses-1" || !opened.Warm {
		t.Fatalf("OpenSession = %+v, %v", opened, err)
	}
	got, err := c.GetSession(context.Background(), "ses-1")
	if err != nil || got.CurrentMode != "plan" || got.Warm {
		t.Fatalf("GetSession = %+v, %v", got, err)
	}
	if err := c.RefreshSessionMCPTokens(context.Background(), "ses-1", runner.RefreshSessionMCPTokensRequest{
		Tokens: map[string]string{"docs": "tok-new"},
	}); err != nil {
		t.Fatalf("RefreshSessionMCPTokens: %v", err)
	}
	if err := c.RefreshSessionMCPTokens(context.Background(), "../bad", runner.RefreshSessionMCPTokensRequest{}); err == nil {
		t.Fatal("expected error for invalid sessionID")
	}
}
