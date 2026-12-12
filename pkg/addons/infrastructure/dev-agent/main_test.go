//go:build linux

/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// roundTripperFunc stubs the Kubernetes API for the control-token bootstrap.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestReloadRulesFromEnv(t *testing.T) {
	rules, err := reloadRulesFromEnv(`[{"paths":["package.json","*.lock"],"command":"npm install"}]`)
	if err != nil {
		t.Fatalf("reloadRulesFromEnv: %v", err)
	}
	if len(rules) != 1 || rules[0].Command != "npm install" {
		t.Fatalf("rules = %+v", rules)
	}

	if _, err := reloadRulesFromEnv(`[{"paths":[],"command":"x"}]`); err == nil {
		t.Error("expected error for a rule without paths")
	}
	if _, err := reloadRulesFromEnv(`{"not":"a list"}`); err == nil {
		t.Error("expected error for non-list rules")
	}
	if rules, err := reloadRulesFromEnv(""); err != nil || rules != nil {
		t.Errorf("empty env: rules=%v err=%v, want nil/nil", rules, err)
	}
}

func TestRunHealthcheckUsesContainerLocalTCPAddress(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := runHealthcheck(address); err != nil {
		t.Fatalf("runHealthcheck(%q): %v", address, err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := runHealthcheck(address); err == nil {
		t.Fatalf("runHealthcheck(%q) succeeded after listener closed", address)
	}
	if err := runHealthcheck(""); err == nil {
		t.Fatal("runHealthcheck accepted an empty address")
	}
}

func TestBootstrapControlTokenUsesOnlyNamedSecret(t *testing.T) {
	var requests []*http.Request
	var patchBody []byte
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r)
		if r.Method == http.MethodGet {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"metadata":{"name":"control","resourceVersion":"1"},"data":{}}`)),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}
		var err error
		patchBody, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header), Request: r}, nil
	})}
	if err := bootstrapControlToken(context.Background(), client, "https://kubernetes.default.svc:443", "tenant-a", "control", "service-account"); err != nil {
		t.Fatalf("bootstrapControlToken: %v", err)
	}
	if len(requests) != 2 || requests[0].Method != http.MethodGet || requests[1].Method != http.MethodPatch {
		t.Fatalf("requests = %v, want GET then PATCH", requests)
	}
	wantURL := "https://kubernetes.default.svc:443/api/v1/namespaces/tenant-a/secrets/control"
	for _, request := range requests {
		if request.URL.String() != wantURL {
			t.Errorf("request URL = %q, want %q", request.URL, wantURL)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer service-account" {
			t.Errorf("authorization = %q", got)
		}
	}
	if got := requests[1].Header.Get("Content-Type"); got != "application/merge-patch+json" {
		t.Fatalf("patch content type = %q", got)
	}
	var document struct {
		Metadata   map[string]string `json:"metadata"`
		Immutable  bool              `json:"immutable"`
		StringData map[string]string `json:"stringData"`
	}
	if err := json.Unmarshal(patchBody, &document); err != nil {
		t.Fatalf("decode patch: %v", err)
	}
	if document.Metadata["resourceVersion"] != "1" || !document.Immutable {
		t.Fatalf("patch precondition/immutability = %#v/%v, want resourceVersion 1 and immutable=true", document.Metadata, document.Immutable)
	}
	if token := document.StringData["token"]; len(token) != 64 || strings.Trim(token, "0123456789abcdef") != "" {
		t.Fatalf("generated token = %q, want 64 lowercase hex characters", token)
	}
}

func TestBootstrapControlTokenDoesNotPatchImmutableExistingSecret(t *testing.T) {
	patches := 0
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPatch {
			patches++
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"metadata":{"resourceVersion":"7"},"immutable":true,"data":{"token":"already-set"}}`)), Header: make(http.Header), Request: r}, nil
	})}
	if err := bootstrapControlToken(context.Background(), client, "https://kubernetes.default.svc:443", "tenant-a", "control", "service-account"); err != nil {
		t.Fatalf("bootstrapControlToken: %v", err)
	}
	if patches != 0 {
		t.Fatalf("existing control token triggered %d patch requests, want none", patches)
	}
}

func TestBootstrapControlTokenSealsExistingMutableSecretWithoutRotation(t *testing.T) {
	var patchBody []byte
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"metadata":{"resourceVersion":"7"},"data":{"token":"already-set"}}`)), Header: make(http.Header), Request: r}, nil
		}
		var err error
		patchBody, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header), Request: r}, nil
	})}
	if err := bootstrapControlToken(context.Background(), client, "https://kubernetes.default.svc:443", "tenant-a", "control", "service-account"); err != nil {
		t.Fatalf("bootstrapControlToken: %v", err)
	}
	var document struct {
		Metadata  map[string]string `json:"metadata"`
		Immutable bool              `json:"immutable"`
		Data      map[string]string `json:"stringData"`
	}
	if err := json.Unmarshal(patchBody, &document); err != nil {
		t.Fatalf("decode seal patch: %v", err)
	}
	if document.Metadata["resourceVersion"] != "7" || !document.Immutable || len(document.Data) != 0 {
		t.Fatalf("seal patch = %#v, want only immutable=true with resourceVersion 7", document)
	}
}

func TestBootstrapControlTokenConcurrentWritersFirstPatchWins(t *testing.T) {
	type patchDocument struct {
		Metadata   map[string]string `json:"metadata"`
		Immutable  bool              `json:"immutable"`
		StringData map[string]string `json:"stringData"`
	}
	type secretState struct {
		sync.Mutex
		token       string
		resourceVer string
		immutable   bool
		gets        int
		patches     []patchDocument
		getsReady   chan struct{}
		releaseGets chan struct{}
	}
	state := &secretState{
		resourceVer: "1",
		getsReady:   make(chan struct{}),
		releaseGets: make(chan struct{}),
	}
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		switch r.Method {
		case http.MethodGet:
			state.Lock()
			state.gets++
			if state.gets == 2 {
				close(state.getsReady)
			}
			token, resourceVersion, immutable := state.token, state.resourceVer, state.immutable
			state.Unlock()
			data := "{}"
			if token != "" {
				data = `{"token":"` + token + `"}`
			}
			body := `{"metadata":{"resourceVersion":"` + resourceVersion + `"},"immutable":` + fmt.Sprint(immutable) + `,"data":` + data + `}`
			<-state.releaseGets
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: r}, nil
		case http.MethodPatch:
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			var document patchDocument
			if err := json.Unmarshal(raw, &document); err != nil {
				return nil, err
			}
			state.Lock()
			state.patches = append(state.patches, document)
			if document.Metadata["resourceVersion"] != state.resourceVer || state.token != "" {
				state.Unlock()
				return &http.Response{StatusCode: http.StatusConflict, Status: "409 Conflict", Body: io.NopCloser(strings.NewReader(`{"reason":"Conflict"}`)), Header: make(http.Header), Request: r}, nil
			}
			state.token = document.StringData["token"]
			state.immutable = document.Immutable
			state.resourceVer = "2"
			state.Unlock()
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header), Request: r}, nil
		default:
			return nil, fmt.Errorf("unexpected method %s", r.Method)
		}
	})}

	errs := make(chan error, 2)
	for range 2 {
		go func() {
			errs <- bootstrapControlToken(context.Background(), client, "https://kubernetes.default.svc:443", "tenant-a", "control", "service-account")
		}()
	}
	<-state.getsReady
	close(state.releaseGets)
	var successes, conflicts int
	for range 2 {
		if err := <-errs; err == nil {
			successes++
		} else if strings.Contains(err.Error(), "Conflict") {
			conflicts++
		} else {
			t.Fatalf("unexpected bootstrap error: %v", err)
		}
	}
	state.Lock()
	defer state.Unlock()
	if successes != 1 || conflicts != 1 || len(state.patches) != 2 {
		t.Fatalf("concurrent results = successes %d conflicts %d patches %d, want 1/1/2", successes, conflicts, len(state.patches))
	}
	if len(state.token) != 64 || !state.immutable || state.resourceVer != "2" {
		t.Fatalf("secret state = token length %d immutable %v resourceVersion %q, want 64/true/2", len(state.token), state.immutable, state.resourceVer)
	}
	for _, patch := range state.patches {
		if patch.Metadata["resourceVersion"] != "1" || !patch.Immutable || len(patch.StringData["token"]) != 64 {
			t.Fatalf("concurrent patch = %#v, want resourceVersion 1, immutable=true, generated token", patch)
		}
	}
}

func TestBootstrapControlTokenRedactsSecretResponseBodies(t *testing.T) {
	tests := []struct {
		name string
		fn   func(*http.Request) (*http.Response, error)
	}{
		{
			name: "get",
			fn: func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Status:     "403 Forbidden",
					Body:       io.NopCloser(strings.NewReader(`{"reason":"Forbidden","message":"token=super-secret"}`)),
					Header:     make(http.Header), Request: r,
				}, nil
			},
		},
		{
			name: "patch",
			fn: func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"metadata":{"name":"control","resourceVersion":"1"},"data":{}}`)),
						Header:     make(http.Header), Request: r,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusConflict,
					Status:     "409 Conflict",
					Body:       io.NopCloser(strings.NewReader(`{"reason":"Conflict","message":"token=super-secret"}`)),
					Header:     make(http.Header), Request: r,
				}, nil
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripperFunc(test.fn)}
			err := bootstrapControlToken(context.Background(), client, "https://kubernetes.default.svc:443", "tenant-a", "control", "service-account")
			if err == nil {
				t.Fatal("bootstrapControlToken succeeded, want Kubernetes API error")
			}
			if !strings.Contains(err.Error(), "reason") || !strings.Contains(err.Error(), "Forbidden") && !strings.Contains(err.Error(), "Conflict") {
				t.Fatalf("error = %q, want status and safe reason", err)
			}
			if strings.Contains(err.Error(), "super-secret") || strings.Contains(err.Error(), "token=") {
				t.Fatalf("error leaked Secret response body: %q", err)
			}
		})
	}
}

func TestMatchReloadRules(t *testing.T) {
	rules := []reloadRule{
		{Paths: []string{"package.json", "package-lock.json"}, Command: "npm install"},
		{Paths: []string{"requirements*.txt"}, Command: "pip install -r requirements.txt"},
		{Paths: []string{"migrations/*.sql"}, Command: "make migrate"},
	}

	for _, tc := range []struct {
		changed []string
		want    []string
	}{
		{[]string{"src/app.js"}, nil},
		{[]string{"package.json"}, []string{"npm install"}},
		// Basename matching: a slash-less pattern matches nested paths.
		{[]string{"web/package.json"}, []string{"npm install"}},
		{[]string{"requirements-dev.txt", "package.json"}, []string{"npm install", "pip install -r requirements.txt"}},
		// Slashed patterns match the relative path only.
		{[]string{"migrations/001.sql"}, []string{"make migrate"}},
		{[]string{"other/migrations/001.sql"}, nil},
	} {
		got := matchReloadRules(rules, tc.changed)
		if !slices.Equal(got, tc.want) {
			t.Errorf("matchReloadRules(%v) = %v, want %v", tc.changed, got, tc.want)
		}
	}
}

func TestInstallSelf(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(previewBridgeOriginsEnv, " https://Console.Example.test , https://console.example.test:443,http://localhost:9443 ")
	if err := installSelf(dir); err != nil {
		t.Fatalf("installSelf: %v", err)
	}
	target := filepath.Join(dir, agentBinaryName)
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat installed binary: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("installed binary is not executable: %v", info.Mode())
	}
	self, _ := os.Executable()
	selfInfo, _ := os.Stat(self)
	if info.Size() != selfInfo.Size() {
		t.Errorf("installed binary size %d != executable size %d", info.Size(), selfInfo.Size())
	}
	plugin, err := os.ReadFile(filepath.Join(dir, previewBridgePluginName))
	if err != nil {
		t.Fatalf("read installed plugin: %v", err)
	}
	if !bytes.Equal(plugin, previewBridgePlugin) {
		t.Error("installed preview bridge plugin differs from embedded asset")
	}
	rawConfig, err := os.ReadFile(filepath.Join(dir, previewBridgeConfigName))
	if err != nil {
		t.Fatalf("read installed preview bridge configuration: %v", err)
	}
	if want := `{"portalOrigins":["https://console.example.test","http://localhost:9443"]}`; string(rawConfig) != want {
		t.Errorf("installed preview bridge configuration = %s, want %s", rawConfig, want)
	}
	for _, name := range []string{previewBridgePluginName, previewBridgeConfigName} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if info.Mode().Perm() != 0o644 {
			t.Errorf("%s mode = %v, want 0644", name, info.Mode())
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read install dir: %v", err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp-") {
			t.Errorf("temporary install file was not cleaned up: %s", entry.Name())
		}
	}
}

func TestInstallSelfInvalidOriginsFailOpenAndRemoveStaleConfig(t *testing.T) {
	for _, raw := range []string{"", "*", "https://console.example.test/path"} {
		t.Run(raw, func(t *testing.T) {
			dir := t.TempDir()
			stale := filepath.Join(dir, previewBridgeConfigName)
			if err := os.WriteFile(stale, []byte(`{"portalOrigins":["https://old.example.test"]}`), 0o644); err != nil {
				t.Fatalf("write stale config: %v", err)
			}
			t.Setenv(previewBridgeOriginsEnv, raw)
			if err := installSelf(dir); err != nil {
				t.Fatalf("installSelf should leave app available: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dir, previewBridgePluginName)); err != nil {
				t.Errorf("plugin was not installed: %v", err)
			}
			if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("stale preview bridge configuration still exists: %v", err)
			}
		})
	}
}

func TestPreviewBridgeConfigRejectsNonOrigins(t *testing.T) {
	for _, raw := range []string{
		",",
		"null",
		"javascript:alert(1)",
		"https://user@console.example.test",
		"https://console.example.test?x=1",
		"https://console.example.test#x",
		"ftp://console.example.test",
		"https://münchen.example.test",
		"https://xn--mnchen-3ya.example.test:0443",
		"https://a$&b.example.test",
		"https://console%2eexample.test",
		"https://console.example.test.",
		"https://[::1]:9443",
		"https://console.example.test:65536",
		strings.Repeat("https://a.example.test,", 1) + "https://b.example.test,https://c.example.test,https://d.example.test,https://e.example.test,https://f.example.test,https://g.example.test,https://h.example.test,https://i.example.test",
	} {
		if _, err := previewBridgeConfig(raw); err == nil {
			t.Errorf("previewBridgeConfig(%q) succeeded, want rejection", raw)
		}
	}
}

func newTestAgent(t *testing.T, cfg *agentConfig) *agentServer {
	t.Helper()
	if cfg.WorkDir == "" {
		cfg.WorkDir = t.TempDir()
	}
	if cfg.ControlToken == "" {
		cfg.ControlToken = "test-token"
	}
	return newAgentServer(context.Background(), cfg)
}

func doSync(t *testing.T, srv *agentServer, body syncRequest) (*httptest.ResponseRecorder, syncResponse) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/sync", bytes.NewReader(raw))
	req.Header.Set(controlTokenHeader, "test-token")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var resp syncResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec, resp
}

type syncLifecycleRuntime struct {
	workDir          string
	capturePath      string
	status           processStatusResponse
	statusErrors     []error
	restartErrors    []error
	reloadErrors     []error
	reloadErr        error
	reloadMutation   func() error
	statusCalls      int
	restartCalls     int
	reloadCalls      int
	restartedContent []string
}

func (r *syncLifecycleRuntime) Restart(context.Context) error {
	r.restartCalls++
	path := r.capturePath
	if path == "" {
		path = "app.js"
	}
	content, _ := os.ReadFile(filepath.Join(r.workDir, path))
	r.restartedContent = append(r.restartedContent, string(content))
	if len(r.restartErrors) == 0 {
		return nil
	}
	err := r.restartErrors[0]
	r.restartErrors = r.restartErrors[1:]
	return err
}

func (*syncLifecycleRuntime) ExitContainer(context.Context) error { return nil }
func (r *syncLifecycleRuntime) Reload(context.Context, []string) error {
	r.reloadCalls++
	if r.reloadMutation != nil {
		if err := r.reloadMutation(); err != nil {
			return err
		}
	}
	if len(r.reloadErrors) > 0 {
		err := r.reloadErrors[0]
		r.reloadErrors = r.reloadErrors[1:]
		return err
	}
	return r.reloadErr
}
func (*syncLifecycleRuntime) SetEnv(context.Context, map[string]string) ([]string, error) {
	return nil, nil
}
func (*syncLifecycleRuntime) Logs(context.Context) (string, error) { return "", nil }
func (r *syncLifecycleRuntime) Status(context.Context) (processStatusResponse, error) {
	r.statusCalls++
	if len(r.statusErrors) > 0 {
		err := r.statusErrors[0]
		r.statusErrors = r.statusErrors[1:]
		return processStatusResponse{}, err
	}
	return r.status, nil
}

func authoritativeSyncRequest(t *testing.T, revision uint64, content string) syncRequest {
	t.Helper()
	files := []syncFile{{Path: "app.js", Content: content}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	return syncRequest{Files: files, Restart: "always", SourceRevision: revision, SourceDigest: digest}
}

func syncCoordinator(workDir string, runtime runtimeOperations, reloadStrategy string, reloadRules []reloadRule) *agentServer {
	return newCoordinatorServer(&agentConfig{
		WorkDir: workDir, ControlToken: "test-token", ReloadStrategy: reloadStrategy, ReloadRules: reloadRules,
	}, runtime, &sync.Mutex{})
}

func TestAuthoritativeSyncRetriesPendingRestartAfterCoordinatorRecreation(t *testing.T) {
	workDir := t.TempDir()
	request := authoritativeSyncRequest(t, 1, "revision one\n")
	firstRuntime := &syncLifecycleRuntime{
		workDir:       workDir,
		restartErrors: []error{fmt.Errorf("runtime supervisor restart: %w", syscall.ECONNREFUSED)},
	}
	firstCoordinator := syncCoordinator(workDir, firstRuntime, "process", nil)

	firstRecorder, _ := doSync(t, firstCoordinator, request)
	if firstRecorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("first sync status = %d body=%s, want retryable 503", firstRecorder.Code, firstRecorder.Body.String())
	}
	root := mustOpenWorkspaceRoot(t, workDir)
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil || !found || !manifest.PendingRestart {
		t.Fatalf("manifest after refused restart = %+v found=%t err=%v", manifest, found, err)
	}
	if status := agentStatus(t, firstCoordinator); status.SourceRevision != 0 || status.SourceDigest != "" {
		t.Fatalf("status certified source while restart was pending: %+v", status)
	}

	// A newly constructed coordinator has no in-memory retry state. It must
	// recover the intent from the manifest and replay it on the same revision.
	secondRuntime := &syncLifecycleRuntime{workDir: workDir}
	secondCoordinator := syncCoordinator(workDir, secondRuntime, "process", nil)
	secondRecorder, second := doSync(t, secondCoordinator, request)
	if secondRecorder.Code != http.StatusOK || !second.Restarted {
		t.Fatalf("retry sync status = %d response=%+v body=%s", secondRecorder.Code, second, secondRecorder.Body.String())
	}
	if secondRuntime.restartCalls != 1 || !slices.Equal(secondRuntime.restartedContent, []string{"revision one\n"}) {
		t.Fatalf("replayed restart calls/content = %d/%q", secondRuntime.restartCalls, secondRuntime.restartedContent)
	}
	manifest, found, err = readWorkspaceManifest(root)
	if err != nil || !found || manifest.PendingRestart {
		t.Fatalf("manifest after successful replay = %+v found=%t err=%v", manifest, found, err)
	}

	// The durable completion marker makes an ordinary same-revision replay a
	// no-op instead of starting the application twice.
	replayRecorder, replay := doSync(t, secondCoordinator, request)
	if replayRecorder.Code != http.StatusOK || replay.Restarted || secondRuntime.restartCalls != 1 {
		t.Fatalf("completed replay status=%d response=%+v restartCalls=%d body=%s", replayRecorder.Code, replay, secondRuntime.restartCalls, replayRecorder.Body.String())
	}
}

func TestNewerAuthoritativeRevisionFencesPendingRestartToCurrentFiles(t *testing.T) {
	workDir := t.TempDir()
	firstRequest := authoritativeSyncRequest(t, 1, "old revision\n")
	firstRuntime := &syncLifecycleRuntime{
		workDir:       workDir,
		restartErrors: []error{syscall.ECONNREFUSED},
	}
	firstCoordinator := syncCoordinator(workDir, firstRuntime, "process", nil)
	if recorder, _ := doSync(t, firstCoordinator, firstRequest); recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("first sync status = %d body=%s, want 503", recorder.Code, recorder.Body.String())
	}

	secondRuntime := &syncLifecycleRuntime{workDir: workDir}
	secondCoordinator := syncCoordinator(workDir, secondRuntime, "process", nil)
	newRequest := authoritativeSyncRequest(t, 2, "new revision\n")
	if recorder, response := doSync(t, secondCoordinator, newRequest); recorder.Code != http.StatusOK || !response.Restarted {
		t.Fatalf("newer sync status = %d response=%+v body=%s", recorder.Code, response, recorder.Body.String())
	}
	if secondRuntime.restartCalls != 1 || !slices.Equal(secondRuntime.restartedContent, []string{"new revision\n"}) {
		t.Fatalf("restart did not use newest revision: calls=%d content=%q", secondRuntime.restartCalls, secondRuntime.restartedContent)
	}
	if recorder, _ := doSync(t, secondCoordinator, firstRequest); recorder.Code != http.StatusConflict {
		t.Fatalf("old revision replay status = %d body=%s, want conflict", recorder.Code, recorder.Body.String())
	}
	if secondRuntime.restartCalls != 1 {
		t.Fatalf("fenced old revision caused another restart: %d calls", secondRuntime.restartCalls)
	}
}

func TestAutoSyncLeavesSourceUntouchedWhenRuntimeStatusIsUnavailable(t *testing.T) {
	workDir := t.TempDir()
	files := []syncFile{{Path: "server.js", Content: "startup source\n"}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	request := syncRequest{Files: files, Restart: "auto", SourceRevision: 1, SourceDigest: digest}
	firstRuntime := &syncLifecycleRuntime{
		workDir:      workDir,
		statusErrors: []error{fmt.Errorf("runtime supervisor status: %w", syscall.ECONNREFUSED)},
	}
	firstCoordinator := syncCoordinator(workDir, firstRuntime, "process", nil)
	firstRecorder, _ := doSync(t, firstCoordinator, request)
	if firstRecorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("first auto sync status = %d body=%s, want retryable 503", firstRecorder.Code, firstRecorder.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workDir, "server.js")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("auto sync mutated source before unavailable status was resolved: stat err=%v", err)
	}
	root := mustOpenWorkspaceRoot(t, workDir)
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil || found {
		t.Fatalf("manifest after unavailable status = %+v found=%t err=%v, want no source applied", manifest, found, err)
	}

	// On retry the supervisor is available. Since the failed request did not
	// mutate source, the original startup path still appears in the changed set
	// and the auto policy restarts the process.
	secondRuntime := &syncLifecycleRuntime{
		workDir:     workDir,
		capturePath: "server.js",
		status:      processStatusResponse{Configured: true, Running: true},
	}
	secondCoordinator := syncCoordinator(workDir, secondRuntime, "process", nil)
	secondRecorder, response := doSync(t, secondCoordinator, request)
	if secondRecorder.Code != http.StatusOK || !response.Restarted {
		t.Fatalf("auto sync retry status=%d response=%+v body=%s", secondRecorder.Code, response, secondRecorder.Body.String())
	}
	if secondRuntime.restartCalls != 1 || !slices.Equal(secondRuntime.restartedContent, []string{"startup source\n"}) {
		t.Fatalf("auto retry lost startup change: restart calls=%d content=%q", secondRuntime.restartCalls, secondRuntime.restartedContent)
	}
	if secondRuntime.statusCalls != 1 {
		t.Fatalf("auto retry should check the available runtime once, status calls=%d", secondRuntime.statusCalls)
	}
}

func TestAutoSyncDoesNotRestartWhenUnconfiguredAndNeverSkipsStatus(t *testing.T) {
	workDir := t.TempDir()
	unconfiguredRuntime := &syncLifecycleRuntime{
		workDir: workDir,
		status:  processStatusResponse{Configured: false, Running: false},
	}
	unconfiguredCoordinator := syncCoordinator(workDir, unconfiguredRuntime, "process", nil)
	files := []syncFile{{Path: "server.js", Content: "startup source\n"}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	request := syncRequest{Files: files, Restart: "auto", SourceRevision: 1, SourceDigest: digest}
	if recorder, response := doSync(t, unconfiguredCoordinator, request); recorder.Code != http.StatusOK || response.Restarted {
		t.Fatalf("unconfigured auto sync status=%d response=%+v body=%s", recorder.Code, response, recorder.Body.String())
	}
	if unconfiguredRuntime.restartCalls != 0 || unconfiguredRuntime.statusCalls != 1 {
		t.Fatalf("unconfigured auto sync calls: restarts=%d status=%d", unconfiguredRuntime.restartCalls, unconfiguredRuntime.statusCalls)
	}
	if manifest, found, err := readWorkspaceManifest(mustOpenWorkspaceRoot(t, workDir)); err != nil || !found || manifest.PendingRestart {
		t.Fatalf("unconfigured auto sync manifest=%+v found=%t err=%v", manifest, found, err)
	}

	neverWorkDir := t.TempDir()
	neverRuntime := &syncLifecycleRuntime{
		workDir:      neverWorkDir,
		statusErrors: []error{syscall.ECONNREFUSED},
	}
	neverCoordinator := syncCoordinator(neverWorkDir, neverRuntime, "process", nil)
	neverRequest := authoritativeSyncRequest(t, 1, "never restart\n")
	neverRequest.Restart = "never"
	if recorder, response := doSync(t, neverCoordinator, neverRequest); recorder.Code != http.StatusOK || response.Restarted {
		t.Fatalf("never sync status=%d response=%+v body=%s", recorder.Code, response, recorder.Body.String())
	}
	if neverRuntime.statusCalls != 0 || neverRuntime.restartCalls != 0 {
		t.Fatalf("never policy consulted runtime: status=%d restarts=%d", neverRuntime.statusCalls, neverRuntime.restartCalls)
	}
}

func TestPendingRestartIsDeferredByAutoUnconfiguredAndNeverPolicies(t *testing.T) {
	workDir := t.TempDir()
	request := authoritativeSyncRequest(t, 1, "package.json source\n")
	firstRuntime := &syncLifecycleRuntime{
		workDir:       workDir,
		restartErrors: []error{syscall.ECONNREFUSED},
	}
	firstRecorder, _ := doSync(t, syncCoordinator(workDir, firstRuntime, "process", nil), request)
	if firstRecorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("initial sync status = %d body=%s, want retryable 503", firstRecorder.Code, firstRecorder.Body.String())
	}

	root := mustOpenWorkspaceRoot(t, workDir)
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil || !found || !manifest.PendingRestart {
		t.Fatalf("manifest after refused restart = %+v found=%t err=%v", manifest, found, err)
	}

	autoRequest := request
	autoRequest.Restart = "auto"
	autoRuntime := &syncLifecycleRuntime{
		workDir: workDir,
		status:  processStatusResponse{Configured: false, Running: false},
	}
	autoRecorder, autoResponse := doSync(t, syncCoordinator(workDir, autoRuntime, "process", nil), autoRequest)
	if autoRecorder.Code != http.StatusOK || autoResponse.Restarted {
		t.Fatalf("unconfigured auto retry status=%d response=%+v body=%s", autoRecorder.Code, autoResponse, autoRecorder.Body.String())
	}
	if autoRuntime.statusCalls != 1 || autoRuntime.restartCalls != 0 {
		t.Fatalf("unconfigured auto retry calls: status=%d restarts=%d", autoRuntime.statusCalls, autoRuntime.restartCalls)
	}
	manifest, found, err = readWorkspaceManifest(root)
	if err != nil || !found || !manifest.PendingRestart || manifest.SourceRevision != request.SourceRevision {
		t.Fatalf("auto retry cleared pending restart intent: %+v found=%t err=%v", manifest, found, err)
	}

	neverRequest := request
	neverRequest.Restart = "never"
	neverRuntime := &syncLifecycleRuntime{
		workDir:      workDir,
		statusErrors: []error{syscall.ECONNREFUSED},
	}
	neverRecorder, neverResponse := doSync(t, syncCoordinator(workDir, neverRuntime, "process", nil), neverRequest)
	if neverRecorder.Code != http.StatusOK || neverResponse.Restarted {
		t.Fatalf("never retry status=%d response=%+v body=%s", neverRecorder.Code, neverResponse, neverRecorder.Body.String())
	}
	if neverRuntime.statusCalls != 0 || neverRuntime.restartCalls != 0 {
		t.Fatalf("never retry consulted or restarted runtime: status=%d restarts=%d", neverRuntime.statusCalls, neverRuntime.restartCalls)
	}
	manifest, found, err = readWorkspaceManifest(root)
	if err != nil || !found || !manifest.PendingRestart || manifest.SourceRevision != request.SourceRevision {
		t.Fatalf("never retry cleared pending restart intent: %+v found=%t err=%v", manifest, found, err)
	}

	request.Restart = "always"
	replayRuntime := &syncLifecycleRuntime{workDir: workDir}
	replayRecorder, replayResponse := doSync(t, syncCoordinator(workDir, replayRuntime, "process", nil), request)
	if replayRecorder.Code != http.StatusOK || !replayResponse.Restarted || replayRuntime.restartCalls != 1 {
		t.Fatalf("explicit replay status=%d response=%+v restartCalls=%d body=%s", replayRecorder.Code, replayResponse, replayRuntime.restartCalls, replayRecorder.Body.String())
	}
	if !slices.Equal(replayRuntime.restartedContent, []string{"package.json source\n"}) {
		t.Fatalf("replayed restart content = %q", replayRuntime.restartedContent)
	}
	manifest, found, err = readWorkspaceManifest(root)
	if err != nil || !found || manifest.PendingRestart {
		t.Fatalf("manifest after successful replay = %+v found=%t err=%v", manifest, found, err)
	}
}

func TestNeverPolicyDefersPendingReloadAndRestartEffects(t *testing.T) {
	workDir := t.TempDir()
	command := "npm install"
	files := []syncFile{{Path: "package.json", Content: "package.json source\n"}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	request := syncRequest{Files: files, Restart: "always", SourceRevision: 1, SourceDigest: digest}
	rules := []reloadRule{{Paths: []string{"package.json"}, Command: command}}
	firstRuntime := &syncLifecycleRuntime{
		workDir:      workDir,
		reloadErrors: []error{errors.New("reload command exited with status 7")},
	}
	firstRecorder, firstResponse := doSync(t, syncCoordinator(workDir, firstRuntime, "process", rules), request)
	if firstRecorder.Code != http.StatusOK || firstResponse.ReloadError == "" || firstResponse.Restarted {
		t.Fatalf("initial sync status=%d response=%+v body=%s", firstRecorder.Code, firstResponse, firstRecorder.Body.String())
	}
	root := mustOpenWorkspaceRoot(t, workDir)
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil || !found || !manifest.PendingRestart || !slices.Equal(manifest.PendingReloadCommands, []string{command}) || verifyWorkspaceManifest(root, manifest) != nil {
		t.Fatalf("manifest after reload failure = %+v found=%t err=%v, want pending reload and restart", manifest, found, err)
	}

	neverRequest := request
	neverRequest.Restart = "never"
	neverRuntime := &syncLifecycleRuntime{workDir: workDir}
	neverRecorder, neverResponse := doSync(t, syncCoordinator(workDir, neverRuntime, "process", rules), neverRequest)
	if neverRecorder.Code != http.StatusOK || neverResponse.Restarted {
		t.Fatalf("never retry status=%d response=%+v body=%s", neverRecorder.Code, neverResponse, neverRecorder.Body.String())
	}
	if neverRuntime.statusCalls != 0 || neverRuntime.reloadCalls != 0 || neverRuntime.restartCalls != 0 {
		t.Fatalf("never retry ran runtime effects: status=%d reload=%d restart=%d", neverRuntime.statusCalls, neverRuntime.reloadCalls, neverRuntime.restartCalls)
	}
	manifest, found, err = readWorkspaceManifest(root)
	if err != nil || !found || !manifest.PendingRestart || !slices.Equal(manifest.PendingReloadCommands, []string{command}) {
		t.Fatalf("never retry lost durable intent: %+v found=%t err=%v", manifest, found, err)
	}

	request.Restart = "always"
	replayRuntime := &syncLifecycleRuntime{workDir: workDir}
	replayRecorder, replayResponse := doSync(t, syncCoordinator(workDir, replayRuntime, "process", rules), request)
	if replayRecorder.Code != http.StatusOK || !replayResponse.Restarted || replayResponse.ReloadError != "" {
		t.Fatalf("replay status=%d response=%+v body=%s", replayRecorder.Code, replayResponse, replayRecorder.Body.String())
	}
	if replayRuntime.reloadCalls != 1 || replayRuntime.restartCalls != 1 {
		t.Fatalf("replay calls: reload=%d restart=%d", replayRuntime.reloadCalls, replayRuntime.restartCalls)
	}
	manifest, found, err = readWorkspaceManifest(root)
	if err != nil || !found || manifest.PendingRestart || len(manifest.PendingReloadCommands) != 0 {
		t.Fatalf("manifest after successful replay = %+v found=%t err=%v", manifest, found, err)
	}
}

func TestPlainReloadFailurePreservesPendingIntentAndReplays(t *testing.T) {
	workDir := t.TempDir()
	command := "npm install"
	request := syncRequest{
		Files: []syncFile{{Path: "package.json", Content: `{}`}}, Restart: "always",
	}
	firstRuntime := &syncLifecycleRuntime{
		workDir:      workDir,
		reloadErrors: []error{errors.New("reload command exited with status 7")},
		reloadMutation: func() error {
			return os.WriteFile(filepath.Join(workDir, "package.json"), []byte(`{"installed":true}`), 0o600)
		},
	}
	firstCoordinator := syncCoordinator(workDir, firstRuntime, "process", []reloadRule{{Paths: []string{"package.json"}, Command: command}})
	firstRecorder, firstResponse := doSync(t, firstCoordinator, request)
	if firstRecorder.Code != http.StatusOK || firstResponse.ReloadError == "" || firstResponse.Restarted {
		t.Fatalf("first plain sync status=%d response=%+v body=%s", firstRecorder.Code, firstResponse, firstRecorder.Body.String())
	}
	if firstRuntime.reloadCalls != 1 || firstRuntime.restartCalls != 0 {
		t.Fatalf("first sync calls: reload=%d restart=%d", firstRuntime.reloadCalls, firstRuntime.restartCalls)
	}

	root := mustOpenWorkspaceRoot(t, workDir)
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil || !found || !manifest.PendingRestart || !slices.Equal(manifest.PendingReloadCommands, []string{command}) || verifyWorkspaceManifest(root, manifest) != nil {
		t.Fatalf("manifest after reload failure = %+v found=%t err=%v, want pending reload and restart", manifest, found, err)
	}

	replayRuntime := &syncLifecycleRuntime{workDir: workDir}
	replayCoordinator := syncCoordinator(workDir, replayRuntime, "process", []reloadRule{{Paths: []string{"package.json"}, Command: command}})
	replayRecorder, replayResponse := doSync(t, replayCoordinator, request)
	if replayRecorder.Code != http.StatusOK || !replayResponse.Restarted || replayResponse.ReloadError != "" {
		t.Fatalf("plain replay status=%d response=%+v body=%s", replayRecorder.Code, replayResponse, replayRecorder.Body.String())
	}
	if replayRuntime.reloadCalls != 1 || replayRuntime.restartCalls != 1 {
		t.Fatalf("plain replay calls: reload=%d restart=%d", replayRuntime.reloadCalls, replayRuntime.restartCalls)
	}
	manifest, found, err = readWorkspaceManifest(root)
	if err != nil || !found || manifest.PendingRestart || len(manifest.PendingReloadCommands) != 0 {
		t.Fatalf("manifest after successful replay = %+v found=%t err=%v", manifest, found, err)
	}
}

func TestPlainSyncPersistsPendingRestartAndDoesNotRetryCommandFailure(t *testing.T) {
	workDir := t.TempDir()
	firstRuntime := &syncLifecycleRuntime{
		workDir:       workDir,
		restartErrors: []error{syscall.ECONNREFUSED},
	}
	firstCoordinator := syncCoordinator(workDir, firstRuntime, "process", nil)
	plainRequest := syncRequest{Files: []syncFile{{Path: "app.js", Content: "plain source\n"}}, Restart: "always"}
	if recorder, _ := doSync(t, firstCoordinator, plainRequest); recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("first plain sync status = %d body=%s, want 503", recorder.Code, recorder.Body.String())
	}
	root := mustOpenWorkspaceRoot(t, workDir)
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil || !found || !manifest.PendingRestart {
		t.Fatalf("plain manifest after refused restart = %+v found=%t err=%v", manifest, found, err)
	}

	secondRuntime := &syncLifecycleRuntime{workDir: workDir}
	secondCoordinator := syncCoordinator(workDir, secondRuntime, "process", nil)
	if recorder, response := doSync(t, secondCoordinator, plainRequest); recorder.Code != http.StatusOK || !response.Restarted {
		t.Fatalf("plain retry status = %d response=%+v body=%s", recorder.Code, response, recorder.Body.String())
	}
	manifest, found, err = readWorkspaceManifest(root)
	if err != nil || !found || manifest.PendingRestart {
		t.Fatalf("plain manifest after retry = %+v found=%t err=%v", manifest, found, err)
	}

	commandWorkDir := t.TempDir()
	commandErrRuntime := &syncLifecycleRuntime{workDir: commandWorkDir, reloadErr: errors.New("reload command exited with status 7")}
	commandCoordinator := syncCoordinator(commandWorkDir, commandErrRuntime, "process", []reloadRule{{Paths: []string{"package.json"}, Command: "npm install"}})
	files := []syncFile{{Path: "package.json", Content: `{}`}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	commandRequest := syncRequest{Files: files, Restart: "always", SourceRevision: 1, SourceDigest: digest}
	commandRecorder, commandResponse := doSync(t, commandCoordinator, commandRequest)
	if commandRecorder.Code != http.StatusOK || commandResponse.ReloadError == "" {
		t.Fatalf("ambiguous command failure became retryable: status=%d response=%+v body=%s", commandRecorder.Code, commandResponse, commandRecorder.Body.String())
	}
}

func TestPlainEmptySyncClearsPendingRestartAfterSuccess(t *testing.T) {
	workDir := t.TempDir()
	firstRuntime := &syncLifecycleRuntime{
		workDir:       workDir,
		restartErrors: []error{syscall.ECONNREFUSED},
	}
	request := syncRequest{Restart: "always"}
	if recorder, _ := doSync(t, syncCoordinator(workDir, firstRuntime, "process", nil), request); recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("first empty sync status = %d body=%s, want 503", recorder.Code, recorder.Body.String())
	}
	root := mustOpenWorkspaceRoot(t, workDir)
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil || !found || !manifest.PendingRestart {
		t.Fatalf("empty sync manifest after refusal = %+v found=%t err=%v", manifest, found, err)
	}

	secondRuntime := &syncLifecycleRuntime{workDir: workDir}
	if recorder, response := doSync(t, syncCoordinator(workDir, secondRuntime, "process", nil), request); recorder.Code != http.StatusOK || !response.Restarted {
		t.Fatalf("empty sync retry status=%d response=%+v body=%s", recorder.Code, response, recorder.Body.String())
	}
	manifest, found, err = readWorkspaceManifest(root)
	if err != nil || !found || manifest.PendingRestart {
		t.Fatalf("empty sync manifest after success = %+v found=%t err=%v", manifest, found, err)
	}
}

func TestSyncWritesFilesAndRunsReloadRules(t *testing.T) {
	workdir := t.TempDir()
	marker := filepath.Join(workdir, "reload-ran")
	srv := newTestAgent(t, &agentConfig{
		WorkDir: workdir,
		// A start command makes "auto" eligible; sleep keeps it running.
		StartCommand:   "sleep 60",
		ReloadStrategy: "process",
		ReloadRules:    []reloadRule{{Paths: []string{"package.json"}, Command: "touch " + marker}},
	})
	if err := srv.supervisor.start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = srv.supervisor.stop() }()
	waitFor(t, func() bool { return srv.supervisor.isRunning() })

	rec, resp := doSync(t, srv, syncRequest{
		Files:   []syncFile{{Path: "package.json", Content: `{"name":"x"}`}, {Path: "src/app.js", Content: "console.log(1)"}},
		Restart: "auto",
	})
	if rec.Code != 200 {
		t.Fatalf("sync status = %d body=%s", rec.Code, rec.Body.String())
	}
	if len(resp.Changed) != 2 || !resp.Restarted {
		t.Errorf("sync response = %+v, want 2 changed + restarted", resp)
	}
	if !slices.Equal(resp.ReloadRuns, []string{"touch " + marker}) {
		t.Errorf("reloadRuns = %v", resp.ReloadRuns)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("reload command did not run: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(workdir, "src", "app.js")); err != nil || string(got) != "console.log(1)" {
		t.Errorf("synced file content = %q err=%v", got, err)
	}

	// A non-rule change with the process running does not restart.
	_, resp = doSync(t, srv, syncRequest{
		Files:   []syncFile{{Path: "src/app.js", Content: "console.log(2)"}},
		Restart: "auto",
	})
	if resp.Restarted || len(resp.ReloadRuns) != 0 {
		t.Errorf("plain source sync restarted: %+v", resp)
	}
}

func agentStatus(t *testing.T, srv *agentServer) processStatusResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/status", nil)
	req.Header.Set(controlTokenHeader, "test-token")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d body=%s", rec.Code, rec.Body.String())
	}
	var got processStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	return got
}

// diskDigest hashes the given workspace files as they are on disk now.
func diskDigest(t *testing.T, workdir string, paths ...string) string {
	t.Helper()
	files := make([]syncFile, 0, len(paths))
	for _, p := range paths {
		content, err := os.ReadFile(filepath.Join(workdir, filepath.FromSlash(p)))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, syncFile{Path: p, Content: string(content)})
	}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func TestPlainSyncStampsRevisionUsableByExecAndStatus(t *testing.T) {
	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{WorkDir: workdir})

	rec, resp := doSync(t, srv, syncRequest{Files: []syncFile{{Path: "main.sh", Content: "echo 1\n"}, {Path: "lib/util.sh", Content: "u\n"}}})
	if rec.Code != http.StatusOK {
		t.Fatalf("plain sync status = %d body=%s", rec.Code, rec.Body.String())
	}
	firstDigest := diskDigest(t, workdir, "lib/util.sh", "main.sh")
	if resp.SourceRevision != 1 || resp.SourceDigest != firstDigest {
		t.Fatalf("first plain sync evidence = %d/%q, want 1/%q", resp.SourceRevision, resp.SourceDigest, firstDigest)
	}
	if status := agentStatus(t, srv); status.SourceRevision != 1 || status.SourceDigest != firstDigest {
		t.Fatalf("status after plain sync = %d/%q, want the stamped revision", status.SourceRevision, status.SourceDigest)
	}
	if result, err := runPersistentExec(context.Background(), workdir, persistentExecRequest{
		Argv: []string{"/bin/sh", "main.sh"}, SourceRevision: resp.SourceRevision, SourceDigest: resp.SourceDigest,
	}); err != nil || result.ExitCode != 0 || result.Stdout != "1\n" {
		t.Fatalf("exec after plain sync = %+v err=%v", result, err)
	}

	// Re-syncing identical content keeps the revision.
	_, resp = doSync(t, srv, syncRequest{Files: []syncFile{{Path: "main.sh", Content: "echo 1\n"}}})
	if resp.SourceRevision != 1 || resp.SourceDigest != firstDigest {
		t.Fatalf("unchanged plain sync evidence = %d/%q, want 1/%q", resp.SourceRevision, resp.SourceDigest, firstDigest)
	}

	// A content change bumps it, and the managed set keeps unsent files.
	_, resp = doSync(t, srv, syncRequest{Files: []syncFile{{Path: "main.sh", Content: "echo 2\n"}}})
	secondDigest := diskDigest(t, workdir, "lib/util.sh", "main.sh")
	if resp.SourceRevision != 2 || resp.SourceDigest != secondDigest {
		t.Fatalf("changed plain sync evidence = %d/%q, want 2/%q", resp.SourceRevision, resp.SourceDigest, secondDigest)
	}
	manifest, found, err := readWorkspaceManifest(mustOpenWorkspaceRoot(t, workdir))
	if err != nil || !found || !slices.Equal(manifest.Files, []string{"lib/util.sh", "main.sh"}) {
		t.Fatalf("manifest = %+v found=%t err=%v", manifest, found, err)
	}
}

func TestPlainSyncAfterAuthoritativeSyncKeepsManifestVerifiable(t *testing.T) {
	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{WorkDir: workdir})
	files := []syncFile{
		{Path: "keep.txt", Content: "keep\n"},
		{Path: "src/a.js", Content: "a\n"},
		{Path: "src/b.js", Content: "b\n"},
	}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	if rec, _ := doSync(t, srv, syncRequest{Files: files, SourceRevision: 5, SourceDigest: "sha256:" + digest}); rec.Code != http.StatusOK {
		t.Fatalf("authoritative sync status = %d body=%s", rec.Code, rec.Body.String())
	}

	// Edit a managed file, add new ones (one under a reserved directory), and
	// delete a managed directory.
	rec, resp := doSync(t, srv, syncRequest{
		Files: []syncFile{
			{Path: "keep.txt", Content: "edited\n"},
			{Path: "new.txt", Content: "new\n"},
			{Path: "node_modules/pkg/index.js", Content: "runtime\n"},
		},
		DeletePaths: []string{"src"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("plain sync status = %d body=%s", rec.Code, rec.Body.String())
	}
	wantDigest := diskDigest(t, workdir, "keep.txt", "new.txt")
	if resp.SourceRevision != 6 || resp.SourceDigest != wantDigest {
		t.Fatalf("plain sync evidence = %d/%q, want 6/%q", resp.SourceRevision, resp.SourceDigest, wantDigest)
	}
	root := mustOpenWorkspaceRoot(t, workdir)
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil || !found || !slices.Equal(manifest.Files, []string{"keep.txt", "new.txt"}) {
		t.Fatalf("manifest = %+v found=%t err=%v, want reserved and deleted paths excluded", manifest, found, err)
	}
	if err := verifyWorkspaceManifest(root, manifest); err != nil {
		t.Fatalf("manifest verification after plain sync = %v", err)
	}
	if status := agentStatus(t, srv); status.SourceRevision != 6 {
		t.Fatalf("status revision = %d, want 6", status.SourceRevision)
	}

	// Authoritative writers must continue from the returned revision: reusing
	// the (now superseded) revision with other content is a conflict.
	next := []syncFile{{Path: "keep.txt", Content: "authoritative\n"}}
	nextDigest, err := digestSyncFiles(next)
	if err != nil {
		t.Fatal(err)
	}
	if rec, _ := doSync(t, srv, syncRequest{Files: next, SourceRevision: 6, SourceDigest: nextDigest}); rec.Code != http.StatusConflict {
		t.Fatalf("authoritative sync at the plain-sync revision = %d, want 409", rec.Code)
	}
	if rec, resp := doSync(t, srv, syncRequest{Files: next, SourceRevision: 7, SourceDigest: nextDigest}); rec.Code != http.StatusOK || resp.SourceRevision != 7 {
		t.Fatalf("authoritative sync after the returned revision = %d %+v", rec.Code, resp)
	}
}

func TestPlainSyncCarriesPendingReloadCommandsUntilTheyRun(t *testing.T) {
	workdir := t.TempDir()
	marker := filepath.Join(workdir, "installed")
	command := "touch " + marker
	srv := newTestAgent(t, &agentConfig{
		WorkDir:        workdir,
		ReloadStrategy: "process",
		ReloadRules:    []reloadRule{{Paths: []string{"package.json"}, Command: command}},
	})

	// No restart requested: the matching rule does not run and stays pending,
	// so the revision is not reported as current.
	rec, resp := doSync(t, srv, syncRequest{Files: []syncFile{{Path: "package.json", Content: "{}"}}})
	if rec.Code != http.StatusOK || len(resp.ReloadRuns) != 0 || resp.SourceRevision != 1 {
		t.Fatalf("no-restart plain sync = %d %+v", rec.Code, resp)
	}
	manifest, _, err := readWorkspaceManifest(mustOpenWorkspaceRoot(t, workdir))
	if err != nil || !slices.Equal(manifest.PendingReloadCommands, []string{command}) {
		t.Fatalf("pending after no-restart sync = %+v err=%v", manifest.PendingReloadCommands, err)
	}
	if status := agentStatus(t, srv); status.SourceRevision != 0 {
		t.Fatalf("status reported revision %d while a reload is pending", status.SourceRevision)
	}

	// A later plain sync of an unrelated file carries and runs the command.
	rec, resp = doSync(t, srv, syncRequest{Files: []syncFile{{Path: "app.js", Content: "x"}}, Restart: "always"})
	if rec.Code != http.StatusOK || !slices.Equal(resp.ReloadRuns, []string{command}) || resp.ReloadError != "" {
		t.Fatalf("carrying plain sync = %d %+v", rec.Code, resp)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("carried reload command did not run: %v", err)
	}
	manifest, _, err = readWorkspaceManifest(mustOpenWorkspaceRoot(t, workdir))
	if err != nil || len(manifest.PendingReloadCommands) != 0 || resp.SourceRevision != 2 {
		t.Fatalf("manifest after successful reload = %+v err=%v resp=%+v", manifest, err, resp)
	}
	if status := agentStatus(t, srv); status.SourceRevision != 2 || status.SourceDigest != resp.SourceDigest {
		t.Fatalf("status after reload = %d/%q, want %d/%q", status.SourceRevision, status.SourceDigest, resp.SourceRevision, resp.SourceDigest)
	}
}

func TestPlainSyncKeepsFailedReloadPending(t *testing.T) {
	workdir := t.TempDir()
	command := "exit 7"
	srv := newTestAgent(t, &agentConfig{
		WorkDir:        workdir,
		ReloadStrategy: "process",
		ReloadRules:    []reloadRule{{Paths: []string{"package.json"}, Command: command}},
	})
	rec, resp := doSync(t, srv, syncRequest{Files: []syncFile{{Path: "package.json", Content: "{}"}}, Restart: "always"})
	if rec.Code != http.StatusOK || resp.ReloadError == "" || resp.SourceRevision != 1 {
		t.Fatalf("failed-reload plain sync = %d %+v", rec.Code, resp)
	}
	manifest, _, err := readWorkspaceManifest(mustOpenWorkspaceRoot(t, workdir))
	if err != nil || !slices.Equal(manifest.PendingReloadCommands, []string{command}) {
		t.Fatalf("pending after failed reload = %+v err=%v", manifest.PendingReloadCommands, err)
	}
}

func TestPlainSyncWithoutManagedFilesDoesNotStamp(t *testing.T) {
	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{WorkDir: workdir})
	rec, resp := doSync(t, srv, syncRequest{Files: []syncFile{{Path: "node_modules/x.js", Content: "x"}}})
	if rec.Code != http.StatusOK || resp.SourceRevision != 0 || resp.SourceDigest != "" {
		t.Fatalf("reserved-only plain sync = %d %+v, want no revision", rec.Code, resp)
	}
	if _, found, err := readWorkspaceManifest(mustOpenWorkspaceRoot(t, workdir)); err != nil || found {
		t.Fatalf("manifest found=%t err=%v, want none", found, err)
	}
}

func TestPlainSyncRebuildsCorruptManifest(t *testing.T) {
	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{WorkDir: workdir})
	if err := os.WriteFile(filepath.Join(workdir, workspaceManifestName), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, resp := doSync(t, srv, syncRequest{Files: []syncFile{{Path: "main.go", Content: "package main\n"}}})
	if rec.Code != http.StatusOK || resp.SourceRevision != 1 || resp.SourceDigest != diskDigest(t, workdir, "main.go") {
		t.Fatalf("plain sync over corrupt manifest = %d %+v", rec.Code, resp)
	}
}

func TestSyncRejectsEscapes(t *testing.T) {
	srv := newTestAgent(t, &agentConfig{})
	for _, p := range []string{"../evil", "/abs/path", "a/../../b"} {
		rec, _ := doSync(t, srv, syncRequest{Files: []syncFile{{Path: p, Content: "x"}}})
		if rec.Code != 400 {
			t.Errorf("sync %q status = %d, want 400", p, rec.Code)
		}
	}
}

func TestExplicitSyncFileDirectoryTransitions(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
	}{
		{"file to directory", "src", "src/main.go"},
		{"directory to file", "src/nested/main.go", "src"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := t.TempDir()
			srv := newTestAgent(t, &agentConfig{WorkDir: workdir})
			before := []syncFile{{Path: tc.before, Content: "old"}}
			digest, err := digestSyncFiles(before)
			if err != nil {
				t.Fatal(err)
			}
			first, _ := doSync(t, srv, syncRequest{Files: before, SourceRevision: 1, ExplicitSourceDigest: digest})
			if first.Code != http.StatusOK {
				t.Fatalf("seed: %d %s", first.Code, first.Body.String())
			}
			after := []syncFile{{Path: tc.after, Content: "new"}}
			digest, err = digestSyncFiles(after)
			if err != nil {
				t.Fatal(err)
			}
			request := syncRequest{Files: after, DeletePaths: []string{tc.before}, SourceRevision: 2, ExplicitSourceDigest: digest}
			second, result := doSync(t, srv, request)
			if second.Code != http.StatusOK || !slices.Equal(result.Deleted, request.DeletePaths) {
				t.Fatalf("transition: %d %s", second.Code, second.Body.String())
			}
			retry, _ := doSync(t, srv, request)
			if retry.Code != http.StatusOK {
				t.Fatalf("retry: %d %s", retry.Code, retry.Body.String())
			}
			got, err := os.ReadFile(filepath.Join(workdir, tc.after))
			if err != nil || string(got) != "new" {
				t.Fatalf("new file = %q, %v", got, err)
			}
		})
	}
}

func TestExplicitSyncTransitionConflictPreservesFiles(t *testing.T) {
	for _, tc := range []struct {
		name, conflict string
		incoming       []syncFile
	}{
		{"unlisted sibling", "src/nested/unmanaged.txt", []syncFile{{Path: "src", Content: "new"}}},
		{"unrelated write conflict", "other.txt", []syncFile{{Path: "src", Content: "new"}, {Path: "other.txt/child", Content: "new"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := t.TempDir()
			srv := newTestAgent(t, &agentConfig{WorkDir: workdir})
			const managed = "src/nested/main.go"
			before := []syncFile{{Path: managed, Content: "managed"}}
			digest, err := digestSyncFiles(before)
			if err != nil {
				t.Fatal(err)
			}
			seed, _ := doSync(t, srv, syncRequest{Files: before, SourceRevision: 1, ExplicitSourceDigest: digest})
			if seed.Code != http.StatusOK {
				t.Fatalf("seed: %d %s", seed.Code, seed.Body.String())
			}
			if err := os.WriteFile(filepath.Join(workdir, tc.conflict), []byte("unmanaged"), 0o644); err != nil {
				t.Fatal(err)
			}
			digest, err = digestSyncFiles(tc.incoming)
			if err != nil {
				t.Fatal(err)
			}
			req := syncRequest{Files: tc.incoming, DeletePaths: []string{managed}, SourceRevision: 2, ExplicitSourceDigest: digest}
			result, _ := doSync(t, srv, req)
			if result.Code != http.StatusConflict {
				t.Fatalf("conflict: %d %s", result.Code, result.Body.String())
			}
			for file, want := range map[string]string{managed: "managed", tc.conflict: "unmanaged"} {
				got, err := os.ReadFile(filepath.Join(workdir, file))
				if err != nil || string(got) != want {
					t.Fatalf("%s after rejected sync = %q, %v", file, got, err)
				}
			}
			if err := os.Remove(filepath.Join(workdir, tc.conflict)); err != nil {
				t.Fatal(err)
			}
			retry, response := doSync(t, srv, req)
			if retry.Code != http.StatusOK || !slices.Equal(response.Deleted, req.DeletePaths) {
				t.Fatalf("retry: %d %s", retry.Code, retry.Body.String())
			}
		})
	}
}

func TestExplicitSyncKeepsOmittedFilesUntilDeletionIsRequested(t *testing.T) {
	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{WorkDir: workdir})
	files := []syncFile{{Path: "keep.txt", Content: "keep"}, {Path: "delete.txt", Content: "delete"}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := doSync(t, srv, syncRequest{Files: files, SourceRevision: 1, SourceDigest: digest})
	if first.Code != http.StatusOK {
		t.Fatalf("seed: %d %s", first.Code, first.Body.String())
	}

	emptyDigest, err := digestSyncFiles(nil)
	if err != nil {
		t.Fatal(err)
	}
	request := syncRequest{SourceRevision: 2, ExplicitSourceDigest: emptyDigest}
	omitted, _ := doSync(t, srv, request)
	if omitted.Code != http.StatusOK {
		t.Fatalf("omit: %d %s", omitted.Code, omitted.Body.String())
	}
	for _, file := range files {
		if _, err := os.Stat(filepath.Join(workdir, file.Path)); err != nil {
			t.Fatalf("omitted %s: %v", file.Path, err)
		}
	}

	request.SourceRevision++
	request.DeletePaths = []string{"delete.txt"}
	deleted, response := doSync(t, srv, request)
	if deleted.Code != http.StatusOK || !slices.Equal(response.Deleted, request.DeletePaths) {
		t.Fatalf("delete: %d %s", deleted.Code, deleted.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workdir, "delete.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("explicitly deleted file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workdir, "keep.txt")); err != nil {
		t.Fatalf("unlisted file: %v", err)
	}
}

func TestAuthoritativeSyncConvergesManagedDeletesAndReturnsEvidence(t *testing.T) {
	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{WorkDir: workdir})
	first := []syncFile{{Path: "main.go", Content: "package main\n"}, {Path: "old.go", Content: "old\n"}}
	digest, err := digestSyncFiles(first)
	if err != nil {
		t.Fatal(err)
	}
	rec, resp := doSync(t, srv, syncRequest{Files: first, SourceRevision: 1, SourceDigest: digest})
	if rec.Code != http.StatusOK || resp.SourceRevision != 1 || resp.SourceDigest != digest {
		t.Fatalf("first sync = status %d response %+v", rec.Code, resp)
	}
	firstDigest := digest
	if err := os.MkdirAll(filepath.Join(workdir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "node_modules", "generated.js"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "runtime.log"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := []syncFile{{Path: "main.go", Content: "package main\nfunc main() {}\n"}}
	digest, err = digestSyncFiles(second)
	if err != nil {
		t.Fatal(err)
	}
	rec, resp = doSync(t, srv, syncRequest{Files: second, SourceRevision: 2, SourceDigest: digest})
	if rec.Code != http.StatusOK || resp.SourceRevision != 2 || !slices.Equal(resp.Deleted, []string{"old.go"}) {
		t.Fatalf("second sync = status %d response %+v", rec.Code, resp)
	}
	if _, err := os.Stat(filepath.Join(workdir, "old.go")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old managed file still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workdir, "node_modules", "generated.js")); err != nil {
		t.Fatalf("runtime-generated file was deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workdir, "runtime.log")); err != nil {
		t.Fatalf("unmanaged runtime file was deleted: %v", err)
	}

	// A same-revision retry verifies actual bytes before treating the request
	// as an idempotent no-op; an app-side mutation is repaired from the source.
	if err := os.WriteFile(filepath.Join(workdir, "main.go"), []byte("tampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, _ = doSync(t, srv, syncRequest{Files: second, SourceRevision: 2, SourceDigest: digest})
	if rec.Code != http.StatusOK {
		t.Fatalf("same-revision repair status = %d body=%s", rec.Code, rec.Body.String())
	}
	got, err := os.ReadFile(filepath.Join(workdir, "main.go"))
	if err != nil || string(got) != second[0].Content {
		t.Fatalf("same-revision repair content = %q err=%v", got, err)
	}

	rec, _ = doSync(t, srv, syncRequest{Files: first, SourceRevision: 1, SourceDigest: firstDigest})
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale revision status = %d body=%s, want 409", rec.Code, rec.Body.String())
	}

	// Authoritative full-file sync also deletes explicitly listed starter files even if absent from prior manifest.
	if err := os.WriteFile(filepath.Join(workdir, "starter.go"), []byte("starter\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, resp = doSync(t, srv, syncRequest{Files: second, DeletePaths: []string{"starter.go"}, SourceRevision: 3, SourceDigest: digest})
	if rec.Code != http.StatusOK || !slices.Equal(resp.Deleted, []string{"starter.go"}) {
		t.Fatalf("explicit delete on full sync = status %d response %+v", rec.Code, resp)
	}
	if _, err := os.Stat(filepath.Join(workdir, "starter.go")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("explicitly deleted starter file still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workdir, "runtime.log")); err != nil {
		t.Fatalf("unmanaged runtime file was deleted on full sync with deletePaths: %v", err)
	}
}

func TestAuthoritativeSyncRebuildsInvalidManifestWithoutBroadDeletes(t *testing.T) {
	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{WorkDir: workdir})
	if err := os.WriteFile(filepath.Join(workdir, workspaceManifestName), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "runtime-generated.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "stale.txt"), []byte("remove"), 0o644); err != nil {
		t.Fatal(err)
	}
	files := []syncFile{{Path: "main.go", Content: "package main\n"}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := doSync(t, srv, syncRequest{Files: files, DeletePaths: []string{"stale.txt"}, SourceRevision: 1, SourceDigest: digest})
	if rec.Code != http.StatusOK {
		t.Fatalf("rebuild status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workdir, "runtime-generated.txt")); err != nil {
		t.Fatalf("unknown path was deleted while rebuilding manifest: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workdir, "stale.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("explicit stale path was not converged: %v", err)
	}
	manifest, found, err := readWorkspaceManifest(mustOpenWorkspaceRoot(t, workdir))
	if err != nil || !found || manifest.SourceRevision != 1 {
		t.Fatalf("rebuilt manifest = %+v found=%t err=%v", manifest, found, err)
	}
}

func TestAuthoritativeSyncReloadHookCannotMutateSourceManifest(t *testing.T) {
	for _, tc := range []struct {
		name       string
		command    string
		wantReload bool
	}{
		{name: "success", command: "printf mutated > package-lock.json; printf corrupted > .railgrid-workspace-manifest.json"},
		{name: "failure", command: "printf mutated > package-lock.json; printf corrupted > .railgrid-workspace-manifest.json; exit 7", wantReload: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := t.TempDir()
			srv := newTestAgent(t, &agentConfig{
				WorkDir:        workdir,
				ReloadStrategy: "process",
				ReloadRules:    []reloadRule{{Paths: []string{"package-lock.json"}, Command: tc.command}},
			})
			files := []syncFile{
				{Path: "main.sh", Content: "#!/bin/sh\nexit 0\n"},
				{Path: "package-lock.json", Content: `{"lockfileVersion":3}`},
			}
			digest, err := digestSyncFiles(files)
			if err != nil {
				t.Fatal(err)
			}
			recorder, response := doSync(t, srv, syncRequest{
				Files: files, Restart: "always", SourceRevision: 1, SourceDigest: digest,
			})
			if recorder.Code != http.StatusOK {
				t.Fatalf("sync status = %d body=%s", recorder.Code, recorder.Body.String())
			}
			if response.SourceRevision != 1 || response.SourceDigest != digest || len(response.ReloadRuns) != 1 {
				t.Fatalf("sync response = %+v", response)
			}
			if tc.wantReload && response.ReloadError == "" {
				t.Fatalf("failed reload response = %+v, want reloadError", response)
			}
			if !tc.wantReload && response.ReloadError != "" {
				t.Fatalf("successful reload response = %+v", response)
			}

			root := mustOpenWorkspaceRoot(t, workdir)
			manifest, found, err := readWorkspaceManifest(root)
			if err != nil || !found {
				t.Fatalf("manifest = %+v found=%t err=%v", manifest, found, err)
			}
			if err := verifyWorkspaceManifest(root, manifest); err != nil {
				t.Fatalf("manifest verification after reload = %v", err)
			}
			lock, err := os.ReadFile(filepath.Join(workdir, "package-lock.json"))
			if err != nil || string(lock) != files[1].Content {
				t.Fatalf("package-lock after reload = %q err=%v, want authoritative content", lock, err)
			}

			result, err := runPersistentExec(context.Background(), workdir, persistentExecRequest{
				Argv: []string{"/bin/true"}, WorkDir: ".", SourceRevision: 1, SourceDigest: digest,
			})
			if tc.wantReload {
				if err == nil || !strings.Contains(err.Error(), "dependency reload is still pending") {
					t.Fatalf("exec while reload pending = %+v err=%v", result, err)
				}
				return
			}
			if err != nil || result.ExitCode != 0 {
				t.Fatalf("exec after reload = %+v err=%v", result, err)
			}
		})
	}
}

func TestAuthoritativeSyncRetriesPendingReloadForSameRevision(t *testing.T) {
	workdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workdir, "fail-once"), []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := "if [ -f fail-once ]; then rm fail-once; exit 7; fi; mkdir -p node_modules/example"
	srv := newTestAgent(t, &agentConfig{
		WorkDir:        workdir,
		ReloadStrategy: "process",
		ReloadRules:    []reloadRule{{Paths: []string{"package.json"}, Command: command}},
	})
	files := []syncFile{{Path: "package.json", Content: "{\"scripts\":{\"start\":\"node server.mjs\"}}"}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	request := syncRequest{Files: files, Restart: "always", SourceRevision: 1, SourceDigest: digest}

	firstRecorder, first := doSync(t, srv, request)
	if firstRecorder.Code != http.StatusOK || first.ReloadError == "" || !slices.Equal(first.ReloadRuns, []string{command}) {
		t.Fatalf("first sync status = %d response=%+v body=%s", firstRecorder.Code, first, firstRecorder.Body.String())
	}
	root := mustOpenWorkspaceRoot(t, workdir)
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil || !found || !slices.Equal(manifest.PendingReloadCommands, []string{command}) {
		t.Fatalf("failed-reload manifest = %+v found=%t err=%v", manifest, found, err)
	}
	if result, err := runPersistentExec(context.Background(), workdir, persistentExecRequest{
		Argv: []string{"/bin/true"}, WorkDir: ".", SourceRevision: 1, SourceDigest: digest,
	}); err == nil || !strings.Contains(err.Error(), "dependency reload is still pending") {
		t.Fatalf("exec while reload pending = %+v err=%v", result, err)
	}

	secondRecorder, second := doSync(t, srv, request)
	if secondRecorder.Code != http.StatusOK || second.ReloadError != "" || !slices.Equal(second.ReloadRuns, []string{command}) {
		t.Fatalf("retry sync status = %d response=%+v body=%s", secondRecorder.Code, second, secondRecorder.Body.String())
	}
	manifest, found, err = readWorkspaceManifest(root)
	if err != nil || !found || len(manifest.PendingReloadCommands) != 0 {
		t.Fatalf("successful-retry manifest = %+v found=%t err=%v", manifest, found, err)
	}
	if _, err := os.Stat(filepath.Join(workdir, "node_modules", "example")); err != nil {
		t.Fatalf("retry did not preserve installed runtime output: %v", err)
	}
	if result, err := runPersistentExec(context.Background(), workdir, persistentExecRequest{
		Argv: []string{"/bin/true"}, WorkDir: ".", SourceRevision: 1, SourceDigest: digest,
	}); err != nil || result.ExitCode != 0 {
		t.Fatalf("exec after successful reload retry = %+v err=%v", result, err)
	}
}

func TestAuthoritativeSyncReloadHookCannotRecreateDeletedManagedFile(t *testing.T) {
	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{
		WorkDir:        workdir,
		ReloadStrategy: "process",
		ReloadRules:    []reloadRule{{Paths: []string{"package-lock.json"}, Command: "printf recreated > old.go"}},
	})
	first := []syncFile{
		{Path: "main.sh", Content: "#!/bin/sh\nexit 0\n"},
		{Path: "old.go", Content: "managed source\n"},
		{Path: "package-lock.json", Content: `{"lockfileVersion":2}`},
	}
	firstDigest, err := digestSyncFiles(first)
	if err != nil {
		t.Fatal(err)
	}
	if recorder, _ := doSync(t, srv, syncRequest{Files: first, SourceRevision: 1, SourceDigest: firstDigest}); recorder.Code != http.StatusOK {
		t.Fatalf("initial sync status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if err := os.WriteFile(filepath.Join(workdir, "runtime.log"), []byte("runtime-only"), 0o644); err != nil {
		t.Fatal(err)
	}

	second := []syncFile{
		{Path: "main.sh", Content: "#!/bin/sh\nexit 0\n"},
		{Path: "package-lock.json", Content: `{"lockfileVersion":3}`},
	}
	secondDigest, err := digestSyncFiles(second)
	if err != nil {
		t.Fatal(err)
	}
	recorder, response := doSync(t, srv, syncRequest{
		Files: second, Restart: "always", SourceRevision: 2, SourceDigest: secondDigest,
	})
	if recorder.Code != http.StatusOK || response.ReloadError != "" || !slices.Equal(response.Deleted, []string{"old.go"}) {
		t.Fatalf("reload sync status = %d response=%+v body=%s", recorder.Code, response, recorder.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workdir, "old.go")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reload hook recreated deleted managed file: %v", err)
	}
	root := mustOpenWorkspaceRoot(t, workdir)
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil || !found || manifest.SourceRevision != 2 {
		t.Fatalf("manifest = %+v found=%t err=%v", manifest, found, err)
	}
	if err := verifyWorkspaceManifest(root, manifest); err != nil {
		t.Fatalf("manifest verification after recreated-file cleanup = %v", err)
	}
	if _, err := os.Stat(filepath.Join(workdir, "runtime.log")); err != nil {
		t.Fatalf("runtime-only file was removed: %v", err)
	}
	result, err := runPersistentExec(context.Background(), workdir, persistentExecRequest{
		Argv: []string{"/bin/true"}, WorkDir: ".", SourceRevision: 2, SourceDigest: secondDigest,
	})
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("exec after recreated-file cleanup = %+v err=%v", result, err)
	}
}

func TestAuthoritativeSyncRejectsSymlinkWrite(t *testing.T) {
	workdir := t.TempDir()
	outside := t.TempDir()
	srv := newTestAgent(t, &agentConfig{WorkDir: workdir})
	if err := os.Symlink(outside, filepath.Join(workdir, "link")); err != nil {
		t.Fatal(err)
	}
	files := []syncFile{{Path: "link/main.go", Content: "package main\n"}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := doSync(t, srv, syncRequest{Files: files, SourceRevision: 1, SourceDigest: digest})
	if rec.Code != http.StatusConflict && rec.Code != http.StatusBadRequest {
		t.Fatalf("symlink sync status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(outside, "main.go")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlink target was written: %v", err)
	}
}

func mustOpenWorkspaceRoot(t *testing.T, workdir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(workdir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func TestControlAuth(t *testing.T) {
	srv := newTestAgent(t, &agentConfig{})
	req := httptest.NewRequest("GET", "/logs", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("no token: status = %d, want 401", rec.Code)
	}
	req = httptest.NewRequest("GET", "/logs", nil)
	req.Header.Set(controlTokenHeader, "wrong")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("bad token: status = %d, want 401", rec.Code)
	}
}

func TestRingLogScopesOutputToCurrentProcessAttempt(t *testing.T) {
	logs := newRingLog(10)
	first := logs.beginAttempt()
	logs.appendAttempt(first, `npm error Missing script: "dev"`)
	second := logs.beginAttempt()
	logs.appendAttempt(first, "late output from stopped process")
	logs.appendAttempt(second, "server listening")

	if got := logs.lines(); !slices.Equal(got, []string{"server listening"}) {
		t.Fatalf("current attempt logs = %#v", got)
	}
}

func TestReloadCannotWriteAcrossRestartEpoch(t *testing.T) {
	workdir := t.TempDir()
	started := filepath.Join(workdir, "reload-started")
	release := filepath.Join(workdir, "reload-release")
	srv := newTestAgent(t, &agentConfig{
		WorkDir:      workdir,
		StartCommand: "echo current-process; sleep 60",
	})
	if err := srv.supervisor.start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = srv.supervisor.stop() }()

	reloadDone := make(chan error, 1)
	go func() {
		reloadDone <- srv.supervisor.runReloadCommands(context.Background(), []string{
			"touch " + started + "; while [ ! -f " + release + " ]; do sleep 0.01; done; echo old-reload-output",
		})
	}()
	waitFor(t, func() bool {
		_, err := os.Stat(started)
		return err == nil
	})

	restartDone := make(chan error, 1)
	go func() { restartDone <- srv.supervisor.restart(context.Background()) }()
	select {
	case err := <-restartDone:
		t.Fatalf("restart completed before reload serialization boundary: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := os.WriteFile(release, []byte("go"), 0o644); err != nil {
		t.Fatalf("release reload: %v", err)
	}
	if err := <-reloadDone; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if err := <-restartDone; err != nil {
		t.Fatalf("restart: %v", err)
	}
	waitFor(t, func() bool {
		return slices.Contains(srv.logs.lines(), "current-process")
	})
	for _, line := range srv.logs.lines() {
		if strings.Contains(line, "old-reload-output") {
			t.Fatalf("old reload output crossed restart epoch: %#v", srv.logs.lines())
		}
	}
}

func TestStatusReportsCurrentAttemptAndDeclaredPortReadiness(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = listener.Close() }()
	port := listener.Addr().(*net.TCPAddr).Port

	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{
		WorkDir:      workdir,
		StartCommand: "sleep 60",
		Port:         fmt.Sprint(port),
	})
	if err := srv.supervisor.start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = srv.supervisor.stop() }()
	files := []syncFile{{Path: "app.txt", Content: "current"}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	if syncRecorder, _ := doSync(t, srv, syncRequest{Files: files, SourceRevision: 9, SourceDigest: digest}); syncRecorder.Code != http.StatusOK {
		t.Fatalf("sync status = %d body=%s", syncRecorder.Code, syncRecorder.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/status", nil)
	req.Header.Set(controlTokenHeader, "test-token")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d body=%s", rec.Code, rec.Body.String())
	}
	var got processStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if got.AttemptID != 1 || got.AttemptStartedUnixMilli == 0 || !got.Configured || !got.Running || !got.PortReachable || got.Port != fmt.Sprint(port) || got.SourceRevision != 9 || got.SourceDigest != digest {
		t.Fatalf("status = %+v", got)
	}
	if err := os.WriteFile(filepath.Join(workdir, "app.txt"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req.Clone(context.Background()))
	got = processStatusResponse{}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode stale status: %v", err)
	}
	if got.SourceRevision != 0 || got.SourceDigest != "" {
		t.Fatalf("tampered workspace reported current source evidence: %+v", got)
	}
}

func TestEnvRejectsReservedAndSecretNames(t *testing.T) {
	srv := newTestAgent(t, &agentConfig{})
	for _, name := range []string{"RAILGRID_DEV_PORT", "API_TOKEN", "MY_SECRET"} {
		if _, err := srv.supervisor.setEnv(map[string]string{name: "v"}); err == nil {
			t.Errorf("setEnv(%s) accepted, want rejection", name)
		}
	}
	if _, err := srv.supervisor.setEnv(map[string]string{"FEATURE_FLAG": "on"}); err != nil {
		t.Errorf("setEnv(FEATURE_FLAG) = %v, want nil", err)
	}
}

func TestMergeChildEnvPortConventions(t *testing.T) {
	out := mergeChildEnv([]string{"PATH=/bin", "RAILGRID_DEV_CONTROL_TOKEN=x", "RAILGRID_DEV_STATE_DIR=/state"}, map[string]string{"FOO": "bar"}, "8080")
	joined := strings.Join(out, "\n")
	for _, want := range []string{"PORT=8080", "FOO=bar", "PATH=/bin"} {
		if !strings.Contains(joined, want) {
			t.Errorf("child env lacks %s: %v", want, out)
		}
	}
	if strings.Contains(joined, "RAILGRID_DEV_") {
		t.Errorf("coordinator/runtime configuration leaked into child env: %v", out)
	}
	// An explicit PORT wins over the convention.
	out = mergeChildEnv([]string{"PORT=9999"}, nil, "8080")
	if !slices.Contains(out, "PORT=9999") || slices.Contains(out, "PORT=8080") {
		t.Errorf("explicit PORT overridden: %v", out)
	}
}

func TestRuntimeSupervisorInternalAPIIsNarrowAndBounded(t *testing.T) {
	workdir := t.TempDir()
	logs := newRingLog(10)
	supervisor := newSupervisor(t.Context(), &agentConfig{WorkDir: workdir, StartCommand: "sleep 60"}, logs)
	server := newRuntimeSupervisorServer(supervisor, logs, nil)
	defer func() { _ = supervisor.stop() }()

	for _, tc := range []struct {
		method string
		path   string
		body   string
		want   int
	}{
		{http.MethodGet, "/exec", "", http.StatusNotFound},
		{http.MethodPost, "/internal/reload", `{"commands":[]}`, http.StatusBadRequest},
		{http.MethodPost, "/internal/env", `{"env":{"API_TOKEN":"secret"}}`, http.StatusBadRequest},
		{http.MethodPost, "/internal/restart", `{}`, http.StatusOK},
		{http.MethodGet, "/internal/status", "", http.StatusOK},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s %s = %d body=%s, want %d", tc.method, tc.path, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

type mutationGateRuntime struct{ calls chan string }

func (r *mutationGateRuntime) Restart(context.Context) error {
	r.calls <- "restart"
	return nil
}
func (*mutationGateRuntime) ExitContainer(context.Context) error    { return nil }
func (*mutationGateRuntime) Reload(context.Context, []string) error { return nil }
func (r *mutationGateRuntime) SetEnv(context.Context, map[string]string) ([]string, error) {
	r.calls <- "env"
	return []string{"FEATURE_FLAG"}, nil
}
func (*mutationGateRuntime) Logs(context.Context) (string, error) { return "", nil }
func (*mutationGateRuntime) Status(context.Context) (processStatusResponse, error) {
	return processStatusResponse{}, nil
}

func TestRestartAndEnvWaitForCoordinatorMutationLock(t *testing.T) {
	for _, test := range []struct {
		name string
		path string
		body string
		call string
	}{
		{name: "restart", path: "/restart", body: `{}`, call: "restart"},
		{name: "env", path: "/env", body: `{"env":{"FEATURE_FLAG":"on"}}`, call: "env"},
	} {
		t.Run(test.name, func(t *testing.T) {
			mutationMu := &sync.Mutex{}
			mutationMu.Lock()
			runtime := &mutationGateRuntime{calls: make(chan string, 1)}
			server := newCoordinatorServer(&agentConfig{ControlToken: "test-token", WorkDir: t.TempDir()}, runtime, mutationMu)
			started := make(chan struct{})
			response := make(chan int, 1)
			go func() {
				req := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
				req.Header.Set(controlTokenHeader, "test-token")
				rec := httptest.NewRecorder()
				close(started)
				server.ServeHTTP(rec, req)
				response <- rec.Code
			}()
			<-started
			select {
			case call := <-runtime.calls:
				t.Fatalf("runtime %s ran while the workspace mutation lock was held", call)
			case <-time.After(50 * time.Millisecond):
			}
			mutationMu.Unlock()
			select {
			case call := <-runtime.calls:
				if call != test.call {
					t.Fatalf("runtime call = %q, want %q", call, test.call)
				}
			case <-time.After(time.Second):
				t.Fatal("runtime mutation did not continue after the lock was released")
			}
			select {
			case status := <-response:
				if status != http.StatusOK {
					t.Fatalf("request status = %d, want 200", status)
				}
			case <-time.After(time.Second):
				t.Fatal("request did not finish after the lock was released")
			}
		})
	}
}

func TestContainerReloadExitsRuntimeSupervisorAndKeepsCoordinatorAlive(t *testing.T) {
	workdir := t.TempDir()
	logs := newRingLog(10)
	supervisor := newSupervisor(t.Context(), &agentConfig{WorkDir: workdir}, logs)
	exited := make(chan int, 1)
	runtimeServer := httptest.NewServer(newRuntimeSupervisorServer(supervisor, logs, func(code int) { exited <- code }))
	defer runtimeServer.Close()
	runtime := &httpRuntimeClient{baseURL: runtimeServer.URL, client: runtimeServer.Client()}
	coordinator := newCoordinatorServer(&agentConfig{
		WorkDir: workdir, ControlToken: "test-token", ReloadStrategy: "container",
	}, runtime, &sync.Mutex{})

	recorder, response := doSync(t, coordinator, syncRequest{
		Files: []syncFile{{Path: "main.go", Content: "package main\n"}}, Restart: "always",
	})
	if recorder.Code != http.StatusOK || !response.Restarted {
		t.Fatalf("container sync = status %d response %+v body=%s", recorder.Code, response, recorder.Body.String())
	}
	healthRequest := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	healthResponse := httptest.NewRecorder()
	coordinator.ServeHTTP(healthResponse, healthRequest)
	if healthResponse.Code != http.StatusOK {
		t.Fatalf("coordinator health after runtime exit request = %d", healthResponse.Code)
	}
	select {
	case code := <-exited:
		if code != 0 {
			t.Fatalf("runtime exit code = %d, want 0", code)
		}
	case <-time.After(time.Second):
		t.Fatal("runtime supervisor did not exit after acknowledgement")
	}
}

func TestConfigSeparatesCoordinatorSecretsFromProcessEnvironment(t *testing.T) {
	t.Setenv("RAILGRID_DEV_CONTROL_TOKEN", "top-secret")
	t.Setenv("RAILGRID_DEV_STATE_DIR", t.TempDir())
	cfg, err := configFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ControlToken != "top-secret" || cfg.StateDir == "" {
		t.Fatalf("coordinator config = %+v", cfg)
	}
	if _, present := os.LookupEnv("RAILGRID_DEV_CONTROL_TOKEN"); present {
		t.Fatal("control token remains in process environment")
	}
	env := strings.Join(mergeChildEnv(os.Environ(), nil, ""), "\n")
	if strings.Contains(env, "RAILGRID_DEV_STATE_DIR") || strings.Contains(env, "top-secret") {
		t.Fatalf("runtime child environment contains coordinator state or secret: %s", env)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

// syncDigestOf computes the documented workspace source digest independently
// of the agent: sha256 over entries sorted by path, each `path \0 bytes \0`.
func syncDigestOf(files map[string][]byte) string {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	hash := sha256.New()
	for _, p := range paths {
		hash.Write([]byte(p))
		hash.Write([]byte{0})
		hash.Write(files[p])
		hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// binaryFixture returns n deterministic bytes that are not UTF-8 text: they
// start with NUL and an invalid UTF-8 byte and cycle through every value.
func binaryFixture(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(i*7 + 3)
	}
	if n > 1 {
		out[0], out[1] = 0x00, 0xff
	}
	return out
}

func base64File(path string, content []byte) syncFile {
	return syncFile{Path: path, Content: base64.StdEncoding.EncodeToString(content), Encoding: syncEncodingBase64}
}

func TestSyncBase64BinaryRoundTripAndDigestParity(t *testing.T) {
	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{WorkDir: workdir})
	model := binaryFixture(3<<20 + 17)
	logo := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0xff, 0xfe}
	page := "<html>ok</html>\n"
	want := syncDigestOf(map[string][]byte{"index.html": []byte(page), "assets/model.glb": model, "assets/logo.png": logo})
	files := []syncFile{
		{Path: "index.html", Content: page},
		base64File("assets/model.glb", model),
		base64File("assets/logo.png", logo),
	}
	if got, err := digestSyncFiles(files); err != nil || got != want {
		t.Fatalf("digestSyncFiles = %q, %v; want %q (decoded bytes)", got, err, want)
	}
	rec, resp := doSync(t, srv, syncRequest{Files: files, SourceRevision: 1, SourceDigest: want})
	if rec.Code != http.StatusOK || resp.SourceDigest != want {
		t.Fatalf("authoritative binary sync = %d %s", rec.Code, rec.Body.String())
	}
	for p, content := range map[string][]byte{"assets/model.glb": model, "assets/logo.png": logo, "index.html": []byte(page)} {
		got, err := os.ReadFile(filepath.Join(workdir, filepath.FromSlash(p)))
		if err != nil || !bytes.Equal(got, content) {
			t.Fatalf("%s on disk differs from the decoded bytes (err %v, %d vs %d bytes)", p, err, len(got), len(content))
		}
	}
	// /status re-hashes the disk: the streamed disk digest must equal the
	// digest of the decoded request bytes.
	status := agentStatus(t, srv)
	if status.SourceRevision != 1 || status.SourceDigest != want {
		t.Fatalf("status evidence = %d %q, want 1 %q", status.SourceRevision, status.SourceDigest, want)
	}

	// Text digests are unchanged by the encoding field.
	textOnly := syncDigestOf(map[string][]byte{"index.html": []byte(page)})
	for _, encoding := range []string{"", syncEncodingUTF8} {
		if got, err := digestSyncFiles([]syncFile{{Path: "index.html", Content: page, Encoding: encoding}}); err != nil || got != textOnly {
			t.Fatalf("text digest with encoding %q = %q, %v; want %q", encoding, got, err, textOnly)
		}
	}

	// A plain sync decodes too and stamps a manifest over the disk bytes.
	font := binaryFixture(4096)
	rec, resp = doSync(t, srv, syncRequest{Files: []syncFile{base64File("assets/font.woff2", font)}})
	wantPlain := syncDigestOf(map[string][]byte{"index.html": []byte(page), "assets/model.glb": model, "assets/logo.png": logo, "assets/font.woff2": font})
	if rec.Code != http.StatusOK || resp.SourceRevision != 2 || resp.SourceDigest != wantPlain {
		t.Fatalf("plain binary sync = %d %+v, want revision 2 digest %q", rec.Code, resp, wantPlain)
	}
	if got, err := os.ReadFile(filepath.Join(workdir, "assets", "font.woff2")); err != nil || !bytes.Equal(got, font) {
		t.Fatalf("plain-synced binary differs (err %v)", err)
	}
}

func TestStatusAdvertisesSyncEncodings(t *testing.T) {
	status := agentStatus(t, newTestAgent(t, &agentConfig{}))
	if !slices.Equal(status.SyncEncodings, []string{"utf-8", "base64"}) {
		t.Fatalf("syncEncodings = %v, want [utf-8 base64]", status.SyncEncodings)
	}
}

func TestSyncRejectsInvalidEncodings(t *testing.T) {
	srv := newTestAgent(t, &agentConfig{})
	textWithNUL := []syncFile{{Path: "a.txt", Content: "a\x00b"}}
	nulDigest, err := digestSyncFiles(textWithNUL)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		req  syncRequest
		want string
	}{
		"unknown encoding":       {syncRequest{Files: []syncFile{{Path: "a.bin", Content: "00ff", Encoding: "hex"}}}, "unsupported encoding"},
		"uppercase encoding":     {syncRequest{Files: []syncFile{{Path: "a.bin", Content: "AA==", Encoding: "BASE64"}}}, "unsupported encoding"},
		"invalid base64":         {syncRequest{Files: []syncFile{{Path: "a.bin", Content: "@@@@", Encoding: "base64"}}}, "invalid base64"},
		"unpadded base64":        {syncRequest{Files: []syncFile{{Path: "a.bin", Content: "AA", Encoding: "base64"}}}, "invalid base64"},
		"non-canonical base64":   {syncRequest{Files: []syncFile{{Path: "a.bin", Content: "QR==", Encoding: "base64"}}}, "invalid base64"},
		"authoritative NUL text": {syncRequest{Files: textWithNUL, SourceRevision: 1, SourceDigest: nulDigest}, "UTF-8 text without NUL"},
	} {
		rec, _ := doSync(t, srv, tc.req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s: status=%d body=%q, want 400 containing %q", name, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

// fillReader yields an endless stream of one byte.
type fillReader byte

func (f fillReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(f)
	}
	return len(p), nil
}

func TestSyncOversizedBodyReturns413InsteadOfTruncating(t *testing.T) {
	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{WorkDir: workdir})
	body := io.MultiReader(
		strings.NewReader(`{"files":[{"path":"big.bin","encoding":"base64","content":"`),
		io.LimitReader(fillReader('A'), syncRequestMaxBytes),
		strings.NewReader(`"}]}`),
	)
	req := httptest.NewRequest(http.MethodPost, "/sync", body)
	req.Header.Set(controlTokenHeader, "test-token")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "exceeds") {
		t.Fatalf("oversized sync = %d %q, want 413", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workdir, "big.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized sync wrote a file: %v", err)
	}
}

func TestSyncDecodedLimitsReturn413(t *testing.T) {
	srv := newTestAgent(t, &agentConfig{})
	tooMany := make([]syncFile, syncMaxFiles+1)
	for i := range tooMany {
		tooMany[i] = syncFile{Path: fmt.Sprintf("f%d.txt", i), Content: "x"}
	}
	half := strings.Repeat("a", syncMaxTotalBytes/2)
	for name, files := range map[string][]syncFile{
		"file count":        tooMany,
		"binary file bytes": {base64File("big.glb", make([]byte, syncMaxFileBytes+1))},
		"total bytes":       {{Path: "a.txt", Content: half}, {Path: "b.txt", Content: half}, {Path: "c.txt", Content: "x"}},
	} {
		rec, _ := doSync(t, srv, syncRequest{Files: files})
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: status=%d body=%q, want 413", name, rec.Code, rec.Body.String())
		}
	}
}

func TestStripBase64Whitespace(t *testing.T) {
	for in, want := range map[string]string{
		"AAAA":            "AAAA",
		"AAAA\nAAAA\n":    "AAAAAAAA",
		"AA AA\r\n\tAA==": "AAAAAA==",
		"":                "",
	} {
		if got := stripBase64Whitespace(in); got != want {
			t.Errorf("stripBase64Whitespace(%q) = %q, want %q", in, got, want)
		}
	}
	if _, binary, err := decodeSyncContent(syncFile{Path: "a.bin", Content: "aGVs\nbG8=\n", Encoding: "base64"}); err != nil || !binary {
		t.Fatalf("wrapped base64 rejected: binary=%v err=%v", binary, err)
	}
}

func TestPreviewBridgeConfigCanonicalizesToBrowserOrigins(t *testing.T) {
	// Each output must equal `new URL(input).origin` in a browser, which the
	// Vite plugin re-checks before enabling the bridge.
	got, err := previewBridgeConfig("HTTPS://Console.Example.Test:443, https://xn--mnchen-3ya.example.test:8443,http://127.0.0.1:80,http://localhost:9443/")
	if err != nil {
		t.Fatal(err)
	}
	want := `{"portalOrigins":["https://console.example.test","https://xn--mnchen-3ya.example.test:8443","http://127.0.0.1","http://localhost:9443"]}`
	if string(got) != want {
		t.Fatalf("previewBridgeConfig = %s, want %s", got, want)
	}
}

// A command carried from an earlier sync is dropped once no reload rule
// declares it: the Template changed, and the old command is not owed.
func TestDeclaredReloadCommandsDropsUndeclared(t *testing.T) {
	rules := []reloadRule{{Paths: []string{"go.mod"}, Command: "go mod download"}, {Paths: []string{"*.go"}, Command: "true"}}
	got := declaredReloadCommands(rules, []string{"go build ./...", "go mod download"})
	if len(got) != 1 || got[0] != "go mod download" {
		t.Fatalf("declaredReloadCommands = %v, want only the declared go mod download", got)
	}
}
