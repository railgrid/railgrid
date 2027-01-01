//go:build linux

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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSyncReloadSurvivesRequestCancellationAndRetryConverges(t *testing.T) {
	workdir := t.TempDir()
	started := filepath.Join(workdir, "reload-started")
	marker := filepath.Join(workdir, "reload-finished")
	counter := filepath.Join(workdir, "reload-count")
	cmd := "touch " + started + "; echo x >> " + counter + "; sleep 0.25; touch " + marker

	srv := newTestAgent(t, &agentConfig{
		WorkDir:      workdir,
		StartCommand: "sleep 60",
		ReloadRules: []reloadRule{
			{Paths: []string{"package-lock.json"}, Command: cmd},
		},
	})
	if err := srv.supervisor.start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = srv.supervisor.stop() }()

	files := []syncFile{{Path: "package-lock.json", Content: `{"lockfileVersion":3}`}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(syncRequest{
		Files:          files,
		SourceRevision: 1,
		SourceDigest:   digest,
		Restart:        "always",
	})
	if err != nil {
		t.Fatal(err)
	}

	httpSrv := httptest.NewServer(srv)
	defer httpSrv.Close()

	// Simulate an upstream proxy / kcp 504 canceling the HTTP request mid-reload.
	firstCtx, cancelFirst := context.WithCancel(context.Background())
	defer cancelFirst()
	firstReq, err := http.NewRequestWithContext(firstCtx, http.MethodPost, httpSrv.URL+"/sync", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	firstReq.Header.Set("Content-Type", "application/json")
	firstReq.Header.Set(controlTokenHeader, "test-token")

	firstDone := make(chan error, 1)
	go func() {
		resp, doErr := httpSrv.Client().Do(firstReq)
		if resp != nil {
			_ = resp.Body.Close()
		}
		firstDone <- doErr
	}()

	waitFor(t, func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	cancelFirst()
	<-firstDone

	// Retry the exact same revision/digest; it should wait for the detached reload
	// and converge cleanly without re-running the command.
	retryReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, httpSrv.URL+"/sync", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	retryReq.Header.Set("Content-Type", "application/json")
	retryReq.Header.Set(controlTokenHeader, "test-token")
	resp, err := httpSrv.Client().Do(retryReq)
	if err != nil {
		t.Fatalf("retry sync failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("retry status = %d, want 200", resp.StatusCode)
	}
	var got syncResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode retry response: %v", err)
	}
	if got.Phase != "Synced" || got.ReloadError != "" {
		t.Fatalf("unexpected retry response: %+v", got)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("expected detached reload to finish and write marker: %v", err)
	}
	rawCount, err := os.ReadFile(counter)
	if err != nil {
		t.Fatalf("read counter: %v", err)
	}
	if runs := len(strings.Fields(string(rawCount))); runs != 1 {
		t.Fatalf("expected reload command to run exactly once, ran %d times", runs)
	}
}

func TestSupervisorStatusDoesNotBlockDuringReload(t *testing.T) {
	workdir := t.TempDir()
	started := filepath.Join(workdir, "reload-started")
	release := filepath.Join(workdir, "reload-release")
	srv := newTestAgent(t, &agentConfig{
		WorkDir:      workdir,
		StartCommand: "sleep 60",
	})
	if err := srv.supervisor.start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = srv.supervisor.stop() }()

	reloadDone := make(chan error, 1)
	go func() {
		reloadDone <- srv.supervisor.runReloadCommands(context.Background(), []string{
			"touch " + started + "; while [ ! -f " + release + " ]; do sleep 0.01; done",
		})
	}()
	waitFor(t, func() bool {
		_, err := os.Stat(started)
		return err == nil
	})

	statusDone := make(chan processStatusResponse, 1)
	go func() {
		statusDone <- srv.supervisor.status()
	}()
	select {
	case st := <-statusDone:
		if !st.Running {
			t.Fatalf("expected process to report Running while reload executes: %+v", st)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("supervisor.status() blocked while reload command was running")
	}

	// opMu must still serialize restart behind the in-flight reload command.
	restartDone := make(chan error, 1)
	go func() {
		restartDone <- srv.supervisor.restart(context.Background())
	}()
	select {
	case err := <-restartDone:
		t.Fatalf("restart completed before reload released opMu: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	if err := os.WriteFile(release, []byte("go"), 0o644); err != nil {
		t.Fatalf("write release file: %v", err)
	}
	if err := <-reloadDone; err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if err := <-restartDone; err != nil {
		t.Fatalf("restart failed: %v", err)
	}
}

func TestInternalReloadDetachesFromRequestContext(t *testing.T) {
	workdir := t.TempDir()
	started := filepath.Join(workdir, "reload-started")
	marker := filepath.Join(workdir, "reload-finished")
	supCtx, cancelSup := context.WithCancel(context.Background())
	defer cancelSup()
	logs := newRingLog(50)
	sup := newSupervisor(supCtx, &agentConfig{WorkDir: workdir, AllowInsecureControl: true}, logs)
	handler := newRuntimeSupervisorServer(sup, logs, nil)
	httpSrv := httptest.NewServer(handler)
	defer httpSrv.Close()

	reqBody, err := json.Marshal(map[string]any{
		"commands": []string{"touch " + started + "; sleep 0.25; touch " + marker},
	})
	if err != nil {
		t.Fatal(err)
	}
	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, httpSrv.URL+"/internal/reload", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")

	done := make(chan error, 1)
	go func() {
		resp, doErr := httpSrv.Client().Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		done <- doErr
	}()

	waitFor(t, func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	cancelReq()
	<-done

	waitFor(t, func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
}

func TestInternalReloadCancelsOnSupervisorShutdown(t *testing.T) {
	workdir := t.TempDir()
	started := filepath.Join(workdir, "reload-started")
	supCtx, cancelSup := context.WithCancel(context.Background())
	logs := newRingLog(50)
	sup := newSupervisor(supCtx, &agentConfig{WorkDir: workdir, AllowInsecureControl: true}, logs)
	handler := newRuntimeSupervisorServer(sup, logs, nil)
	httpSrv := httptest.NewServer(handler)
	defer httpSrv.Close()
	defer func() {
		cancelSup()
		_ = sup.stop()
	}()

	reqBody, err := json.Marshal(map[string]any{
		// Spawns a child process (sleep) that inherits stdout/stderr; canceling
		// the supervisor context must kill the entire process group promptly.
		"commands": []string{"touch " + started + "; sleep 60"},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, httpSrv.URL+"/internal/reload", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")

	type reloadResult struct {
		status int
		err    error
	}
	reloadDone := make(chan reloadResult, 1)
	go func() {
		resp, doErr := httpSrv.Client().Do(req)
		if doErr != nil {
			reloadDone <- reloadResult{err: doErr}
			return
		}
		_ = resp.Body.Close()
		reloadDone <- reloadResult{status: resp.StatusCode}
	}()

	waitFor(t, func() bool {
		_, err := os.Stat(started)
		return err == nil
	})

	cancelSup()

	select {
	case res := <-reloadDone:
		if res.err != nil {
			t.Fatalf("expected HTTP error status on canceled reload, got transport error: %v", res.err)
		}
		if res.status == http.StatusOK {
			t.Fatalf("expected non-200 status after supervisor shutdown, got %d", res.status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight /internal/reload did not terminate promptly after supervisor context cancellation")
	}

	stopDone := make(chan error, 1)
	go func() {
		stopDone <- sup.stop()
	}()
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("supervisor.stop() failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor.stop() blocked after supervisor context cancellation")
	}
}

func TestSplitCoordinatorSyncReloadSurvivesDisconnect(t *testing.T) {
	workdir := t.TempDir()
	started := filepath.Join(workdir, "reload-started")
	marker := filepath.Join(workdir, "reload-finished")
	counter := filepath.Join(workdir, "reload-count")
	cmd := "touch " + started + "; echo x >> " + counter + "; sleep 0.25; touch " + marker

	cfg := &agentConfig{
		WorkDir:              workdir,
		StartCommand:         "sleep 60",
		ControlToken:         "test-token",
		AllowInsecureControl: false,
		ReloadRules: []reloadRule{
			{Paths: []string{"package-lock.json"}, Command: cmd},
		},
	}

	supCtx, cancelSup := context.WithCancel(context.Background())
	logs := newRingLog(50)
	sup := newSupervisor(supCtx, cfg, logs)
	cfg.AllowInsecureControl = true
	if err := sup.start(supCtx); err != nil {
		cancelSup()
		t.Fatalf("start: %v", err)
	}
	runtimeSrv := httptest.NewServer(newRuntimeSupervisorServer(sup, logs, nil))
	defer runtimeSrv.Close()
	defer func() {
		cancelSup()
		_ = sup.stop()
	}()

	runtimeClient := &httpRuntimeClient{
		baseURL: runtimeSrv.URL,
		client:  &http.Client{Timeout: runtimeOperationTimeout},
	}
	coordSrv := httptest.NewServer(newCoordinatorServer(cfg, runtimeClient, &sync.Mutex{}))
	defer coordSrv.Close()

	files := []syncFile{{Path: "package-lock.json", Content: `{"lockfileVersion":3}`}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(syncRequest{
		Files:          files,
		SourceRevision: 1,
		SourceDigest:   digest,
		Restart:        "always",
	})
	if err != nil {
		t.Fatal(err)
	}

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	defer cancelFirst()
	firstReq, err := http.NewRequestWithContext(firstCtx, http.MethodPost, coordSrv.URL+"/sync", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	firstReq.Header.Set("Content-Type", "application/json")
	firstReq.Header.Set(controlTokenHeader, "test-token")

	firstDone := make(chan error, 1)
	go func() {
		resp, doErr := coordSrv.Client().Do(firstReq)
		if resp != nil {
			_ = resp.Body.Close()
		}
		firstDone <- doErr
	}()

	waitFor(t, func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	cancelFirst()
	<-firstDone

	retryReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, coordSrv.URL+"/sync", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	retryReq.Header.Set("Content-Type", "application/json")
	retryReq.Header.Set(controlTokenHeader, "test-token")
	resp, err := coordSrv.Client().Do(retryReq)
	if err != nil {
		t.Fatalf("retry sync failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("retry status = %d, want 200", resp.StatusCode)
	}
	var got syncResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode retry response: %v", err)
	}
	if got.Phase != "Synced" || got.ReloadError != "" {
		t.Fatalf("unexpected retry response: %+v", got)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("expected detached reload to finish and write marker: %v", err)
	}
	rawCount, err := os.ReadFile(counter)
	if err != nil {
		t.Fatalf("read counter: %v", err)
	}
	if runs := len(strings.Fields(string(rawCount))); runs != 1 {
		t.Fatalf("expected reload command to run exactly once, ran %d times", runs)
	}
}
