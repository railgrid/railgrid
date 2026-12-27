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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/mcpproxy"
)

func TestInBandElicitationResumeWithoutCancel(t *testing.T) {
	source, commit := testGitSource(t)
	answers := make(chan harness.ElicitationAnswer, 1)
	adapter := &fakeAdapter{
		run: func(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
			if launch.Elicitations == nil {
				return harness.Result{}, errors.New("expected non-nil launch.Elicitations")
			}
			_ = emit(harness.Event{Type: "session", SessionID: "ses-elicit"})
			ans, err := launch.Elicitations.AskElicitation(ctx, harness.ElicitationRequest{
				ID: "clar-inband-1",
				Clarification: harness.Clarification{
					ID:   "clar-inband-1",
					Text: "Which region should I deploy to?",
				},
			})
			if err != nil {
				return harness.Result{}, err
			}
			answers <- ans
			_ = emit(harness.Event{Type: "output", Message: "deploying to " + ans.RawText})
			return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "ses-elicit", Final: "deployed " + ans.RawText}, nil
		},
	}
	r := newTestRunner(t, adapter, source, commit)
	receipt, err := r.Start(context.Background(), permissionStartRequest(commit))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForPhase(t, r, receipt.AttemptID, runner.PhaseNeedsInput)
	parked, err := r.Inspect(context.Background(), receipt.AttemptID)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if parked.Clarification == nil || parked.Clarification.ID != "clar-inband-1" {
		t.Fatalf("unexpected parked clarification: %+v", parked.Clarification)
	}

	resReq := runner.ResumeRequest{
		ProtocolVersion:   runner.ProtocolVersion,
		RequestID:         "resume-elicit-1",
		TaskID:            parked.TaskID,
		AttemptID:         parked.AttemptID,
		AttemptEpoch:      parked.AttemptEpoch,
		SessionID:         parked.SessionID,
		ClarificationID:   "clar-inband-1",
		Resolution:        "us-west-2",
		HarnessCredential: testHarnessCredential(),
	}
	if _, err := r.Resume(context.Background(), resReq); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	select {
	case ans := <-answers:
		if ans.Action != "accept" || ans.RawText != "us-west-2" {
			t.Fatalf("unexpected answer: %+v", ans)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-band elicitation answer")
	}
	waitForPhase(t, r, receipt.AttemptID, runner.PhaseCompleted)
	if adapter.runs.Load() != 1 {
		t.Fatalf("adapter ran %d times, want 1 (in-band answer must not re-run turn)", adapter.runs.Load())
	}
}

func TestInBandElicitationParkExpiryFallsBackDurably(t *testing.T) {
	source, commit := testGitSource(t)
	gotExpired := make(chan error, 1)
	adapter := &fakeAdapter{
		run: func(ctx context.Context, launch harness.Launch, _ harness.Emit) (harness.Result, error) {
			clar := harness.Clarification{
				ID:   "clar-expire-1",
				Text: "Need confirmation",
			}
			_, err := launch.Elicitations.AskElicitation(ctx, harness.ElicitationRequest{
				ID:            "clar-expire-1",
				Clarification: clar,
			})
			gotExpired <- err
			if errors.Is(err, harness.ErrElicitationParkExpired) {
				return harness.Result{
					Phase:         string(runner.PhaseNeedsInput),
					SessionID:     "ses-expire-1",
					Clarification: &clar,
				}, nil
			}
			return harness.Result{}, err
		},
	}
	r, err := New(Config{
		RunnerID:                      "test-runner",
		Version:                       "test",
		StateDir:                      t.TempDir(),
		Token:                         "test-token",
		Listen:                        "127.0.0.1:0",
		ElicitationParkTimeoutSeconds: 1,
		Repositories:                  map[string]RepositoryConfig{"repo": {Source: source, BaseCommit: commit}},
	}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	receipt, err := r.Start(context.Background(), permissionStartRequest(commit))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case askErr := <-gotExpired:
		if !errors.Is(askErr, harness.ErrElicitationParkExpired) {
			t.Fatalf("AskElicitation err = %v, want ErrElicitationParkExpired", askErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for elicitation park expiry")
	}
	// Verify durable needs_input remains intact after gate expiry.
	parked, err := r.Inspect(context.Background(), receipt.AttemptID)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if parked.Phase != runner.PhaseNeedsInput || parked.Clarification == nil || parked.Clarification.ID != "clar-expire-1" {
		t.Fatalf("expected durable needs_input after expiry, got phase=%s clar=%+v", parked.Phase, parked.Clarification)
	}
}

func TestExportReplyMediaNativeImagesDedup(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	workdir := filepath.Join(base, "workdir")
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(workdir, "chart.png")
	if err := os.WriteFile(imgPath, testPNGBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	native := []harness.OutputImage{
		{Filename: "acp-image-1.png", MediaType: "image/png", Data: append([]byte(nil), testPNGBytes...)},
	}
	items := exportReplyMedia(Config{StateDir: stateDir}, "att-native-dedup", "Here is the chart: ![chart](chart.png)", replyMediaRoots{
		Workdir: workdir,
	}, native)
	if len(items) != 2 {
		t.Fatalf("got %d artifacts (want 1 deduplicated image + 1 manifest): %+v", len(items), items)
	}
	manifestArt := items[len(items)-1]
	manifestBytes, err := readImmutableArtifact(manifestArt.path, manifestArt.artifact)
	if err != nil {
		t.Fatal(err)
	}
	var manifest runner.ReplyMediaManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Items) != 1 || manifest.Items[0].Inline || len(manifest.Items[0].Sources) != 1 || manifest.Items[0].Sources[0] != "chart.png" {
		t.Fatalf("expected 1 deduplicated markdown-referenced manifest item (Inline=false), got %+v", manifest.Items)
	}
}

type logicalSessionFakeAdapter struct {
	fakeAdapter
	mu       sync.Mutex
	openOut  harness.SessionInfo
	warm     map[string]bool
	closedID string
}

func (a *logicalSessionFakeAdapter) OpenSession(_ context.Context, req harness.OpenSessionRequest) (harness.SessionInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.warm == nil {
		a.warm = map[string]bool{}
	}
	id := req.SessionID
	if id == "" {
		id = a.openOut.SessionID
	}
	a.warm[id] = true
	out := a.openOut
	out.SessionID = id
	out.Warm = true
	return out, nil
}

func (a *logicalSessionFakeAdapter) SetSessionConfig(_ context.Context, sessionID, configID, value string) ([]harness.ConfigOption, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.warm[sessionID] {
		return nil, harness.ErrSessionNotFound
	}
	return []harness.ConfigOption{{ID: configID, CurrentValue: value}}, nil
}

func (a *logicalSessionFakeAdapter) CloseSession(sessionID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.warm, sessionID)
	a.closedID = sessionID
	return nil
}

func TestLogicalSessionLifecycle(t *testing.T) {
	folderDir := t.TempDir()
	adapter := &logicalSessionFakeAdapter{
		openOut: harness.SessionInfo{
			SessionID: "ses-life-1",
			ConfigOptions: []harness.ConfigOption{
				{
					ID:           "mode",
					Category:     "mode",
					CurrentValue: "default",
					Options: []harness.ConfigOptionEntry{
						{Value: "default", Name: "Default"},
						{Value: "plan", Name: "Plan"},
						{Value: "bypassPermissions", Name: "Bypass"},
					},
				},
			},
			AvailableCommands: []harness.AvailableCommand{{Name: "plan", Description: "Plan"}},
			CurrentMode:       "default",
		},
	}
	r, err := New(Config{
		RunnerID:        "test-runner",
		Version:         "test",
		StateDir:        t.TempDir(),
		Token:           "test-token",
		Listen:          "127.0.0.1:0",
		EnrolledFolders: []EnrolledFolder{{ID: "repo-1", Path: folderDir, AllowDirect: true}},
	}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })

	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Open session.
	rec := do(http.MethodPost, "/runner/v1/sessions", runner.OpenSessionRequest{
		ProtocolVersion: runner.ProtocolVersion,
		SessionKey:      "task-1",
		PermissionMode:  harness.PermissionModeDefault,
		FolderWorkspace: &runner.FolderWorkspaceRequest{PrimaryFolderID: "repo-1", Mode: "direct"},
		HarnessCredential: &runner.HarnessCredential{
			Kind: string(harness.CredentialAntigravityHost),
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /runner/v1/sessions status = %d body = %s", rec.Code, rec.Body.String())
	}

	// GET returns persisted logical session.
	rec = do(http.MethodGet, "/runner/v1/sessions/ses-life-1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /runner/v1/sessions/ses-life-1 status = %d body = %s", rec.Code, rec.Body.String())
	}

	// Warm session config update must enforce rec.PermissionMode before calling the adapter.
	if rec := do(http.MethodPost, "/runner/v1/sessions/ses-life-1/config", runner.SessionConfigRequest{
		ConfigID: "mode",
		Value:    "bypassPermissions",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("warm ceiling breach status = %d, want 403 body=%s", rec.Code, rec.Body.String())
	}

	// Hibernate the process backing and verify config update enforces ceiling and updates persisted state.
	adapter.mu.Lock()
	delete(adapter.warm, "ses-life-1")
	adapter.mu.Unlock()

	if rec := do(http.MethodPost, "/runner/v1/sessions/ses-life-1/config", runner.SessionConfigRequest{
		ConfigID: "mode",
		Value:    "bypassPermissions",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("hibernated ceiling breach status = %d, want 403 body=%s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/runner/v1/sessions/ses-life-1/config", runner.SessionConfigRequest{
		ConfigID: "mode",
		Value:    "plan",
	}); rec.Code != http.StatusOK {
		t.Fatalf("hibernated valid config status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}

	// DELETE closes session and removes logical record.
	if rec := do(http.MethodDelete, "/runner/v1/sessions/ses-life-1", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE session status = %d, want 204", rec.Code)
	}
	if rec := do(http.MethodGet, "/runner/v1/sessions/ses-life-1", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("GET deleted session status = %d, want 404", rec.Code)
	}
}

func TestHandleHarnessEventWireKeysAndRecoverPrunesZeroTurn(t *testing.T) {
	source, commit := testGitSource(t)
	r := newTestRunner(t, &fakeAdapter{}, source, commit)
	r.mu.Lock()
	r.state.Attempts["att-meta"] = &attemptRecord{
		Start: runner.StartRequest{
			TaskID:    "task-meta",
			AttemptID: "att-meta",
		},
		Receipt: runner.Receipt{
			TaskID:    "task-meta",
			AttemptID: "att-meta",
			Phase:     runner.PhaseRunning,
			SessionID: "ses-meta-1",
		},
	}
	r.state.Sessions["ses-zero-turn"] = &sessionRecord{
		Info:    runner.SessionInfo{SessionID: "ses-zero-turn", Warm: true},
		HasTurn: false,
	}
	r.mu.Unlock()

	optPayload, _ := json.Marshal(map[string]any{
		"type":    "railgrid.config_options",
		"options": []harness.ConfigOption{{ID: "mode", Category: "mode", CurrentValue: "plan"}},
	})
	cmdPayload, _ := json.Marshal(map[string]any{
		"type":     "railgrid.available_commands",
		"commands": []harness.AvailableCommand{{Name: "review", Description: "Review"}},
	})
	modePayload, _ := json.Marshal(map[string]any{
		"type": "railgrid.mode",
		"mode": "plan",
	})
	for _, ev := range []harness.Event{
		{Type: "progress", SessionID: "ses-meta-1", Data: optPayload},
		{Type: "progress", SessionID: "ses-meta-1", Data: cmdPayload},
		{Type: "progress", SessionID: "ses-meta-1", Data: modePayload},
	} {
		if err := r.handleHarnessEvent("att-meta", ev); err != nil {
			t.Fatalf("handleHarnessEvent: %v", err)
		}
	}

	r.mu.Lock()
	rec := r.state.Sessions["ses-meta-1"]
	if rec == nil || !rec.HasTurn || rec.Info.CurrentMode != "plan" || len(rec.Info.ConfigOptions) != 1 || len(rec.Info.AvailableCommands) != 1 {
		r.mu.Unlock()
		t.Fatalf("unexpected session record after wire events: %+v", rec)
	}
	if err := r.recoverLocked(); err != nil {
		r.mu.Unlock()
		t.Fatalf("recoverLocked: %v", err)
	}
	if _, stillZero := r.state.Sessions["ses-zero-turn"]; stillZero {
		r.mu.Unlock()
		t.Fatal("recoverLocked must prune 0-turn sessions")
	}
	if rec := r.state.Sessions["ses-meta-1"]; rec == nil || rec.Info.Warm {
		r.mu.Unlock()
		t.Fatalf("recoverLocked must clear Warm on retained session: %+v", rec)
	}
	r.mu.Unlock()
}

func TestExportReplyMediaNativeValidationAndFilenameSanitization(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	native := []harness.OutputImage{
		{Filename: "../../evil.svg", MediaType: "image/png", Data: []byte("not-a-png")},
		{Filename: "../../dir/good.txt", MediaType: "image/jpeg", Data: append([]byte(nil), testPNGBytes...)},
	}
	items := exportReplyMedia(Config{StateDir: stateDir}, "att-native-val", "Here is the output", replyMediaRoots{}, native)
	if len(items) != 2 {
		t.Fatalf("got %d artifacts (want 1 validated image + 1 manifest): %+v", len(items), items)
	}
	manifestBytes, err := readImmutableArtifact(items[1].path, items[1].artifact)
	if err != nil {
		t.Fatal(err)
	}
	var manifest runner.ReplyMediaManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Items) != 1 {
		t.Fatalf("manifest items = %+v", manifest.Items)
	}
	item := manifest.Items[0]
	if item.MediaType != "image/png" || !item.Inline || item.Filename != "good.txt" {
		t.Fatalf("expected sniffed image/png with sanitized basename and Inline=true, got %+v", item)
	}
}

func TestRefreshMCPTokensColdStartBufferingAndErrors(t *testing.T) {
	source, commit := testGitSource(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Header.Get("Authorization"))
	}))
	defer upstream.Close()
	proxy, err := mcpproxy.New(upstream.Client().Transport)
	if err != nil {
		t.Fatalf("mcpproxy.New: %v", err)
	}
	defer func() { _ = proxy.Close() }()

	entered := make(chan struct{})
	release := make(chan struct{})
	gotAuth := make(chan string, 1)
	adapter := &fakeAdapter{
		run: func(_ context.Context, launch harness.Launch, _ harness.Emit) (harness.Result, error) {
			close(entered)
			<-release
			proxied, secret, err := proxy.UpdateSession("pkey-cold", launch.Credential.MCPServers)
			if err != nil {
				return harness.Result{}, err
			}
			launch.OnMCPProxyKey("pkey-cold")
			req, err := http.NewRequest(http.MethodPost, proxied[0].URL, nil)
			if err != nil {
				return harness.Result{}, err
			}
			req.Header.Set("Authorization", "Bearer "+secret)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return harness.Result{}, err
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			gotAuth <- string(body)
			return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "ses-cold"}, nil
		},
	}
	r, err := New(Config{
		RunnerID:     "test-runner",
		Version:      "test",
		StateDir:     t.TempDir(),
		Token:        "test-token",
		Listen:       "127.0.0.1:0",
		MCPProxy:     proxy,
		Repositories: map[string]RepositoryConfig{"repo": {Source: source, BaseCommit: commit}},
	}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })

	req := testStartRequest(commit)
	req.HarnessCredential.MCPServers = []runner.MCPServer{{Name: "docs", URL: upstream.URL, Token: "tok-init"}}
	receipt, err := r.Start(context.Background(), req)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-entered

	// Stale epoch is rejected.
	if _, err := r.RefreshMCPTokens(context.Background(), runner.RefreshMCPTokensRequest{
		ProtocolVersion: runner.ProtocolVersion,
		RequestID:       "req-stale",
		TaskID:          receipt.TaskID,
		AttemptID:       receipt.AttemptID,
		AttemptEpoch:    receipt.AttemptEpoch + 1,
		Tokens:          map[string]string{"docs": "tok-bad"},
	}); err == nil {
		close(release)
		t.Fatal("expected stale epoch error")
	}

	// Refresh before OnMCPProxyKey is buffered and flushed on bind.
	if _, err := r.RefreshMCPTokens(context.Background(), runner.RefreshMCPTokensRequest{
		ProtocolVersion: runner.ProtocolVersion,
		RequestID:       "req-cold",
		TaskID:          receipt.TaskID,
		AttemptID:       receipt.AttemptID,
		AttemptEpoch:    receipt.AttemptEpoch,
		Tokens:          map[string]string{"docs": "tok-buffered"},
	}); err != nil {
		close(release)
		t.Fatalf("cold-start RefreshMCPTokens: %v", err)
	}
	close(release)
	waitForPhase(t, r, receipt.AttemptID, runner.PhaseCompleted)
	if auth := <-gotAuth; auth != "Bearer tok-buffered" {
		t.Fatalf("upstream saw %q, want Bearer tok-buffered", auth)
	}
}

func TestWave2ServerRegressions(t *testing.T) {
	source, commit := testGitSource(t)

	// 1. Wrong ClarificationID during live elicitation park returns ErrorCheckpointUnavailable (not ErrorBusy).
	releaseElic := make(chan struct{})
	var cancelElicMu sync.Mutex
	var cancelElic context.CancelFunc
	adapter := &fakeAdapter{
		run: func(ctx context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
			_ = emit(harness.Event{Type: "session", SessionID: "ses-mismatch"})
			elicCtx, cancel := context.WithCancel(ctx)
			cancelElicMu.Lock()
			cancelElic = cancel
			cancelElicMu.Unlock()
			_, _ = launch.Elicitations.AskElicitation(elicCtx, harness.ElicitationRequest{
				ID:            "clar-live-1",
				Clarification: harness.Clarification{ID: "clar-live-1", Text: "Pick"},
			})
			<-releaseElic
			return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "ses-mismatch"}, nil
		},
	}
	r := newTestRunner(t, adapter, source, commit)
	receipt, err := r.Start(context.Background(), permissionStartRequest(commit))
	if err != nil {
		t.Fatal(err)
	}
	waitForPhase(t, r, receipt.AttemptID, runner.PhaseNeedsInput)
	// parkOnPermission must reject while an elicitation is parked on the same attempt.
	if _, permErr := r.parkOnPermission(receipt.AttemptID, harness.PermissionRequest{
		ID:   "perm-during-elic",
		Tool: "Bash",
	}); permErr == nil {
		close(releaseElic)
		t.Fatal("expected parkOnPermission to reject while elicitation is parked")
	}
	_, mismatchErr := r.Resume(context.Background(), runner.ResumeRequest{
		ProtocolVersion:   runner.ProtocolVersion,
		RequestID:         "req-mismatch",
		TaskID:            receipt.TaskID,
		AttemptID:         receipt.AttemptID,
		AttemptEpoch:      receipt.AttemptEpoch,
		SessionID:         "ses-mismatch",
		ClarificationID:   "clar-wrong",
		Resolution:        "Option A",
		HarnessCredential: testHarnessCredential(),
	})
	var rerr *runner.Error
	if !errors.As(mismatchErr, &rerr) || rerr.Code != runner.ErrorCheckpointUnavailable || rerr.Retryable {
		close(releaseElic)
		t.Fatalf("wrong clarificationID err = %v, want non-retryable ErrorCheckpointUnavailable", mismatchErr)
	}
	// 2. Canceling the elicitation context invokes abandonElicitation and restores PhaseRunning.
	cancelElicMu.Lock()
	cancelElic()
	cancelElicMu.Unlock()
	waitForPhase(t, r, receipt.AttemptID, runner.PhaseRunning)
	afterAbandon, err := r.Inspect(context.Background(), receipt.AttemptID)
	if err != nil {
		close(releaseElic)
		t.Fatal(err)
	}
	if afterAbandon.Phase != runner.PhaseRunning || afterAbandon.Clarification != nil {
		close(releaseElic)
		t.Fatalf("after abandon: phase=%s clar=%+v, want running/nil", afterAbandon.Phase, afterAbandon.Clarification)
	}
	close(releaseElic)
	waitForPhase(t, r, receipt.AttemptID, runner.PhaseCompleted)

	// 3. purgeSessionsLocked purges stale inactive Warm=true sessions, retains active
	// sessions regardless of age, and caps inactive Warm=true sessions at defaultMaxRetainedSessions.
	now := time.Now()
	staleAt := now.Add(-time.Duration(r.cfg.ParkedAttemptRetentionHours+24) * time.Hour)
	rRet, err := New(Config{
		RunnerID: "test-runner-ret",
		Version:  "test",
		StateDir: t.TempDir(),
		Token:    "test-token",
		Listen:   "127.0.0.1:0",
	}, &fakeAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rRet.Close() })
	rRet.mu.Lock()
	rRet.state.Attempts["att-active"] = &attemptRecord{
		Receipt: runner.Receipt{
			AttemptID: "att-active",
			SessionID: "ses-stale-active",
			Phase:     runner.PhaseRunning,
		},
	}
	rRet.state.Sessions["ses-stale-active"] = &sessionRecord{
		Info: runner.SessionInfo{SessionID: "ses-stale-active", Warm: true, UpdatedAt: staleAt},
	}
	rRet.state.Sessions["ses-stale-warm"] = &sessionRecord{
		Info: runner.SessionInfo{SessionID: "ses-stale-warm", Warm: true, UpdatedAt: staleAt},
	}
	rRet.state.Sessions["ses-stale"] = &sessionRecord{
		Info: runner.SessionInfo{SessionID: "ses-stale", Warm: false, UpdatedAt: staleAt},
	}
	purged := rRet.purgeSessionsLocked(now)
	_, activeStillThere := rRet.state.Sessions["ses-stale-active"]
	_, warmStillThere := rRet.state.Sessions["ses-stale-warm"]
	_, staleStillThere := rRet.state.Sessions["ses-stale"]
	rRet.mu.Unlock()
	if !activeStillThere {
		t.Fatal("purgeSessionsLocked must retain sessions referenced by non-terminal attempts")
	}
	if purged != 2 || warmStillThere || staleStillThere {
		t.Fatalf("purgeSessionsLocked = %d warmStillThere=%v staleStillThere=%v, want 2, false, false", purged, warmStillThere, staleStillThere)
	}

	// Verify oldest-first cap applies to inactive Warm=true sessions within the retention window.
	rRet.mu.Lock()
	delete(rRet.state.Attempts, "att-active")
	delete(rRet.state.Sessions, "ses-stale-active")
	totalCap := defaultMaxRetainedSessions + 5
	for i := range totalCap {
		id := fmt.Sprintf("ses-cap-%03d", i)
		rRet.state.Sessions[id] = &sessionRecord{
			Info: runner.SessionInfo{
				SessionID: id,
				Warm:      true,
				UpdatedAt: now.Add(-time.Duration(totalCap-i) * time.Second),
			},
		}
	}
	capPurged := rRet.purgeSessionsLocked(now)
	remaining := len(rRet.state.Sessions)
	_, oldestStillThere := rRet.state.Sessions["ses-cap-000"]
	_, newestStillThere := rRet.state.Sessions[fmt.Sprintf("ses-cap-%03d", totalCap-1)]
	rRet.mu.Unlock()
	if capPurged != 5 || remaining != defaultMaxRetainedSessions || oldestStillThere || !newestStillThere {
		t.Fatalf("cap purge: purged=%d remaining=%d oldestStillThere=%v newestStillThere=%v", capPurged, remaining, oldestStillThere, newestStillThere)
	}

	// 4. SetSessionConfig enforces MaxPermissionMode and rejects model/effort by category.
	ctrl := &logicalSessionFakeAdapter{}
	r2, err := New(Config{
		RunnerID:        "test-runner-2",
		Version:         "test",
		StateDir:        t.TempDir(),
		Token:           "test-token",
		Listen:          "127.0.0.1:0",
		EnrolledFolders: []EnrolledFolder{{ID: "repo-1", Path: t.TempDir(), AllowDirect: true}},
	}, ctrl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r2.Close() })

	// 5. OpenSession returns retryable ErrorBusy when workspace is already preparing.
	fwReq := &runner.FolderWorkspaceRequest{PrimaryFolderID: "repo-1", Mode: "worktree"}
	fwKey := folderWorkspaceKey(fwReq, "task-prep")
	r2.mu.Lock()
	r2.preparingWorkspaces = map[string]struct{}{fwKey: {}}
	r2.mu.Unlock()
	_, prepErr := r2.OpenSession(context.Background(), runner.OpenSessionRequest{
		ProtocolVersion:   runner.ProtocolVersion,
		SessionKey:        "task-prep",
		FolderWorkspace:   fwReq,
		HarnessCredential: &runner.HarnessCredential{Kind: string(harness.CredentialAntigravityHost)},
	})
	if !errors.As(prepErr, &rerr) || rerr.Code != runner.ErrorBusy || !rerr.Retryable {
		t.Fatalf("preparingWorkspaces OpenSession err = %v, want retryable ErrorBusy", prepErr)
	}
	r2.mu.Lock()
	delete(r2.preparingWorkspaces, fwKey)
	r2.mu.Unlock()
	r2.mu.Lock()
	r2.state.Sessions["ses-cfg"] = &sessionRecord{
		PermissionMode: harness.PermissionModeBypass,
		Info: runner.SessionInfo{
			SessionID: "ses-cfg",
			Warm:      true,
			ConfigOptions: []harness.ConfigOption{
				{ID: "custom_picker", Category: "model", CurrentValue: "a"},
				{ID: "mode", Category: "mode", CurrentValue: "default", Options: []harness.ConfigOptionEntry{
					{Value: "default", Name: "Default"},
					{Value: "agent-turbo", Name: "Auto approve all", Description: "Unrestricted access"},
				}},
			},
		},
	}
	r2.mu.Unlock()
	if _, err := r2.SetSessionConfig(context.Background(), "ses-cfg", runner.SessionConfigRequest{
		ConfigID: "custom_picker", Value: "b",
	}); err == nil {
		t.Fatal("expected category=model rejection")
	}
	if _, err := r2.SetSessionConfig(context.Background(), "ses-cfg", runner.SessionConfigRequest{
		ConfigID: "mode", Value: "agent-turbo", MaxPermissionMode: harness.PermissionModeDefault,
	}); !errors.As(err, &rerr) || rerr.Code != runner.ErrorForbidden {
		t.Fatalf("expected ErrorForbidden via MaxPermissionMode + option Name/Description, got %v", err)
	}
	if _, err := r2.SetSessionConfig(context.Background(), "ses-cfg", runner.SessionConfigRequest{
		ConfigID: "mode", Value: "default", MaxPermissionMode: "bogus-mode",
	}); !errors.As(err, &rerr) || rerr.Code != runner.ErrorInvalidRequest {
		t.Fatalf("expected ErrorInvalidRequest for invalid MaxPermissionMode, got %v", err)
	}
	// Hibernated session with empty PermissionMode and empty MaxPermissionMode fails closed to default.
	r2.mu.Lock()
	r2.state.Sessions["ses-hib"] = &sessionRecord{
		PermissionMode: "",
		Info:           runner.SessionInfo{SessionID: "ses-hib", Warm: false},
	}
	r2.mu.Unlock()
	if _, err := r2.SetSessionConfig(context.Background(), "ses-hib", runner.SessionConfigRequest{
		ConfigID: "mode", Value: harness.PermissionModeBypass,
	}); !errors.As(err, &rerr) || rerr.Code != runner.ErrorForbidden {
		t.Fatalf("expected hibernated empty-ceiling session to fail closed with ErrorForbidden, got %v", err)
	}

	// Warm session with empty PermissionMode and empty MaxPermissionMode also fails closed to default.
	r2.mu.Lock()
	r2.state.Sessions["ses-warm-empty"] = &sessionRecord{
		PermissionMode: "",
		Info:           runner.SessionInfo{SessionID: "ses-warm-empty", Warm: true},
	}
	ctrl.mu.Lock()
	if ctrl.warm == nil {
		ctrl.warm = map[string]bool{}
	}
	ctrl.warm["ses-warm-empty"] = true
	ctrl.mu.Unlock()
	r2.mu.Unlock()
	if _, err := r2.SetSessionConfig(context.Background(), "ses-warm-empty", runner.SessionConfigRequest{
		ConfigID: "mode", Value: harness.PermissionModeBypass,
	}); !errors.As(err, &rerr) || rerr.Code != runner.ErrorForbidden {
		t.Fatalf("expected warm empty-ceiling session to fail closed with ErrorForbidden, got %v", err)
	}

	// OpenSession re-attach with empty PermissionMode preserves stricter existing.PermissionMode.
	r2.mu.Lock()
	r2.state.Sessions["ses-strict"] = &sessionRecord{
		PermissionMode: harness.PermissionModeDefault,
		Info:           runner.SessionInfo{SessionID: "ses-strict", Warm: true},
	}
	r2.mu.Unlock()
	if _, err := r2.OpenSession(context.Background(), runner.OpenSessionRequest{
		ProtocolVersion:   runner.ProtocolVersion,
		SessionKey:        "task-strict",
		SessionID:         "ses-strict",
		PermissionMode:    "",
		FolderWorkspace:   &runner.FolderWorkspaceRequest{PrimaryFolderID: "repo-1", Mode: "direct"},
		HarnessCredential: &runner.HarnessCredential{Kind: string(harness.CredentialAntigravityHost)},
	}); err != nil {
		t.Fatalf("OpenSession re-attach: %v", err)
	}
	r2.mu.Lock()
	gotMode := r2.state.Sessions["ses-strict"].PermissionMode
	r2.mu.Unlock()
	if gotMode != harness.PermissionModeDefault {
		t.Fatalf("re-attach PermissionMode = %q, want preserved %q", gotMode, harness.PermissionModeDefault)
	}
}
