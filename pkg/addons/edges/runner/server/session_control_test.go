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
	"slices"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

type sessionControlFakeAdapter struct {
	fakeAdapter
	setConfigErr error
	setConfigOut []harness.ConfigOption
	closeErr     error
	lastSession  string
	lastConfigID string
	lastValue    string
	closedID     string
}

func (a *sessionControlFakeAdapter) OpenSession(_ context.Context, req harness.OpenSessionRequest) (harness.SessionInfo, error) {
	return harness.SessionInfo{SessionID: req.SessionID, Warm: true}, nil
}

func (a *sessionControlFakeAdapter) SetSessionConfig(_ context.Context, sessionID, configID, value string) ([]harness.ConfigOption, error) {
	a.lastSession = sessionID
	a.lastConfigID = configID
	a.lastValue = value
	return a.setConfigOut, a.setConfigErr
}

func (a *sessionControlFakeAdapter) CloseSession(sessionID string) error {
	a.closedID = sessionID
	return a.closeErr
}

func TestSessionControlEndpointsAndCapability(t *testing.T) {
	source, commit := testGitSource(t)
	adapter := &sessionControlFakeAdapter{}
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
	caps := r.Capabilities()
	if !slices.Contains(caps.Verification, runner.ACPSessionsCapability) {
		t.Fatalf("capabilities missing %q: %+v", runner.ACPSessionsCapability, caps.Verification)
	}

	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatalf("encode body: %v", err)
			}
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 200 OK on config update.
	rec := do(http.MethodPost, "/runner/v1/sessions/ses-1/config", runner.SessionConfigRequest{ConfigID: "mode", Value: "plan"})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST config status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if adapter.lastSession != "ses-1" || adapter.lastConfigID != "mode" || adapter.lastValue != "plan" {
		t.Fatalf("unexpected SetSessionConfig args: %q %q %q", adapter.lastSession, adapter.lastConfigID, adapter.lastValue)
	}

	// 404 when session is missing.
	adapter.setConfigErr = harness.ErrSessionNotFound
	if rec := do(http.MethodPost, "/runner/v1/sessions/ses-missing/config", runner.SessionConfigRequest{ConfigID: "mode", Value: "plan"}); rec.Code != http.StatusNotFound {
		t.Fatalf("missing session status = %d, want 404", rec.Code)
	}

	// 409 when session is busy.
	adapter.setConfigErr = harness.ErrSessionBusy
	if rec := do(http.MethodPost, "/runner/v1/sessions/ses-busy/config", runner.SessionConfigRequest{ConfigID: "mode", Value: "plan"}); rec.Code != http.StatusConflict {
		t.Fatalf("busy session status = %d, want 409", rec.Code)
	}

	// 403 on ErrPermissionCeilingExceeded.
	adapter.setConfigErr = harness.ErrPermissionCeilingExceeded
	if rec := do(http.MethodPost, "/runner/v1/sessions/ses-1/config", runner.SessionConfigRequest{ConfigID: "mode", Value: "bypassPermissions"}); rec.Code != http.StatusForbidden {
		t.Fatalf("ceiling error status = %d, want 403", rec.Code)
	}

	// 503 when session pool is closed.
	adapter.setConfigErr = errors.New("acp session pool is closed")
	if rec := do(http.MethodPost, "/runner/v1/sessions/ses-1/config", runner.SessionConfigRequest{ConfigID: "mode", Value: "plan"}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed pool status = %d, want 503", rec.Code)
	}

	// 400 on invalid sessionID.
	if rec := do(http.MethodPost, "/runner/v1/sessions/bad..id/config", runner.SessionConfigRequest{ConfigID: "mode", Value: "plan"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid sessionID status = %d, want 400", rec.Code)
	}
	if rec := do(http.MethodDelete, "/runner/v1/sessions/bad..id", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("DELETE invalid sessionID status = %d, want 400", rec.Code)
	}

	// DELETE 204 No Content and 404 when missing.
	if rec := do(http.MethodDelete, "/runner/v1/sessions/ses-1", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE status = %d, want 204", rec.Code)
	}
	if adapter.closedID != "ses-1" {
		t.Fatalf("closedID = %q, want ses-1", adapter.closedID)
	}
	adapter.closeErr = harness.ErrSessionNotFound
	if rec := do(http.MethodDelete, "/runner/v1/sessions/ses-missing", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE missing status = %d, want 404", rec.Code)
	}
}

func TestResumePermissionOptionID(t *testing.T) {
	source, commit := testGitSource(t)
	ask := newAskOnce(harness.PermissionRequest{
		ID:    "permission-exit-plan",
		Tool:  "ExitPlanMode",
		Input: `{"plan":"1. edit"}`,
		Options: []harness.PermissionOption{
			{OptionID: "exit-plan-accept-edits", Name: "Accept edits", Kind: "allow_once"},
			{OptionID: "keep-planning", Name: "Keep planning", Kind: "reject_once"},
		},
	})
	r := newTestRunner(t, ask.adapter("ses-plan"), source, commit)
	receipt, err := r.Start(context.Background(), permissionStartRequest(commit))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForPhase(t, r, receipt.AttemptID, runner.PhaseNeedsInput)
	parked, err := r.Inspect(context.Background(), receipt.AttemptID)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if parked.Permission == nil || len(parked.Permission.Options) != 2 {
		t.Fatalf("expected 2 advertised permission options, got %+v", parked.Permission)
	}

	// Unknown optionID must be rejected.
	bad := permissionResume(parked, "permission-exit-plan", runner.PermissionAllow, "")
	bad.RequestID = "resume-bad-opt"
	bad.PermissionOptionID = "exit-plan-bypass"
	if _, err := r.Resume(context.Background(), bad); err == nil {
		t.Fatal("expected error for unadvertised permissionOptionID")
	}

	// Conflicting decision vs option kind must be rejected.
	conflict := permissionResume(parked, "permission-exit-plan", runner.PermissionDeny, "")
	conflict.RequestID = "resume-conflict-opt"
	conflict.PermissionOptionID = "exit-plan-accept-edits"
	if _, err := r.Resume(context.Background(), conflict); err == nil {
		t.Fatal("expected error when PermissionDecision conflicts with matched option kind")
	}

	// Valid advertised optionID delivers exact OptionID to adapter.
	good := permissionResume(parked, "permission-exit-plan", "", "")
	good.RequestID = "resume-good-opt"
	good.PermissionOptionID = "exit-plan-accept-edits"
	if _, err := r.Resume(context.Background(), good); err != nil {
		t.Fatalf("Resume with valid optionID: %v", err)
	}
	select {
	case v := <-ask.verdicts:
		if !v.Allow || v.OptionID != "exit-plan-accept-edits" {
			t.Fatalf("unexpected verdict: %+v", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for verdict")
	}
	waitForPhase(t, r, receipt.AttemptID, runner.PhaseCompleted)
}

type sessionMetaFakeAdapter struct {
	fakeAdapter
	probeCmds    []harness.AvailableCommand
	probeOpts    []harness.ConfigOption
	metaOut      harness.SessionMeta
	metaErr      error
	lastProbeCwd string
}

func (a *sessionMetaFakeAdapter) Probe(context.Context) (harness.Info, error) {
	return harness.Info{
		Name:              "antigravity",
		Version:           "1.6.4",
		Ready:             true,
		ConfigOptions:     a.probeOpts,
		AvailableCommands: a.probeCmds,
	}, nil
}

func (a *sessionMetaFakeAdapter) ProbeSessionMeta(_ context.Context, cwd string) (harness.SessionMeta, error) {
	a.lastProbeCwd = cwd
	return a.metaOut, a.metaErr
}

func TestSessionMetaEndpointAndCapability(t *testing.T) {
	source, commit := testGitSource(t)
	folderDir := t.TempDir()
	adapter := &sessionMetaFakeAdapter{
		probeOpts: []harness.ConfigOption{{ID: "mode", Name: "Mode", CurrentValue: "default"}},
		probeCmds: []harness.AvailableCommand{{Name: "global-cmd", Description: "Global"}},
		metaOut: harness.SessionMeta{
			ConfigOptions: []harness.ConfigOption{{ID: "mode", Name: "Mode", CurrentValue: "plan"}},
			AvailableCommands: []harness.AvailableCommand{
				{Name: "grill-me", Description: "Interview me to align on a plan."},
			},
		},
	}
	r, err := New(Config{
		RunnerID: "test-runner",
		Version:  "test",
		StateDir: t.TempDir(),
		Token:    "test-token",
		Listen:   "127.0.0.1:0",
		EnrolledFolders: []EnrolledFolder{
			{ID: "repo-1", Path: folderDir, AllowDirect: true},
		},
		Repositories: map[string]RepositoryConfig{
			"repo": {Source: source, BaseCommit: commit},
		},
	}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })

	caps := r.Capabilities()
	if !slices.Contains(caps.Verification, runner.InBandElicitationCapability) {
		t.Fatalf("capabilities missing %q: %+v", runner.InBandElicitationCapability, caps.Verification)
	}
	if len(caps.Harnesses) != 1 || len(caps.Harnesses[0].AvailableCommands) != 1 || caps.Harnesses[0].AvailableCommands[0].Name != "global-cmd" {
		t.Fatalf("capabilities missing startup AvailableCommands: %+v", caps.Harnesses)
	}

	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer test-token")
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Global defaults (no folderId).
	rec := get("/runner/v1/session-meta")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /runner/v1/session-meta status = %d body = %s", rec.Code, rec.Body.String())
	}
	if adapter.lastProbeCwd != "" {
		t.Fatalf("global probe cwd = %q, want empty", adapter.lastProbeCwd)
	}
	var meta runner.SessionMetaResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if meta.Harness != "antigravity" || len(meta.AvailableCommands) != 1 || meta.AvailableCommands[0].Name != "grill-me" {
		t.Fatalf("unexpected global session-meta: %+v", meta)
	}

	// Enrolled folderId resolves strictly through EnrolledFolders.
	rec = get("/runner/v1/session-meta?folderId=repo-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET folder session-meta status = %d body = %s", rec.Code, rec.Body.String())
	}
	if adapter.lastProbeCwd != folderDir {
		t.Fatalf("folder probe cwd = %q, want %q", adapter.lastProbeCwd, folderDir)
	}

	// Raw filesystem paths and unsupported query params are rejected with 400.
	if rec := get("/runner/v1/session-meta?folderId=/etc/passwd"); rec.Code != http.StatusBadRequest {
		t.Fatalf("raw path folderId status = %d, want 400", rec.Code)
	}
	if rec := get("/runner/v1/session-meta?path=/etc/passwd"); rec.Code != http.StatusBadRequest {
		t.Fatalf("raw path query param status = %d, want 400", rec.Code)
	}

	// Unenrolled folderId returns 404.
	if rec := get("/runner/v1/session-meta?folderId=unknown-folder"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown folderId status = %d, want 404", rec.Code)
	}
}
