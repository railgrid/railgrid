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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// toolchainProbe is a stand-in for a toolchain the image installs outside the
// system PATH (golang images: /usr/local/go/bin/go).
const toolchainProbe = "railgrid-toolchain-probe"

// imageToolchain puts toolchainProbe in a directory of its own, puts that
// directory on PATH as an image's ENV would, and gives HOME a .profile that
// resets PATH the way Debian's /etc/profile does for a login shell. A command
// run with the image's environment finds the probe; one run through a login
// shell does not.
func imageToolchain(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	probe := "#!/bin/sh\nprintf 'toolchain %s\\n' \"${GOTOOLCHAIN:-unset}\"\n"
	if err := os.WriteFile(filepath.Join(bin, toolchainProbe), []byte(probe), 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\nexport PATH\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return bin
}

func TestReloadCommandRunsWithTheImagePath(t *testing.T) {
	imageToolchain(t)
	logs := newRingLog(50)
	supervisor := newSupervisor(t.Context(), &agentConfig{WorkDir: t.TempDir()}, logs)
	if err := supervisor.runReloadCommands(t.Context(), []string{toolchainProbe}); err != nil {
		t.Fatalf("reload command: %v\nlogs:\n%s", err, strings.Join(logs.lines(), "\n"))
	}
}

func TestStartCommandRunsWithTheImagePath(t *testing.T) {
	imageToolchain(t)
	workdir := t.TempDir()
	logs := newRingLog(50)
	supervisor := newSupervisor(t.Context(), &agentConfig{WorkDir: workdir, StartCommand: toolchainProbe + " > started"}, logs)
	if err := supervisor.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = supervisor.stop() }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		out, err := os.ReadFile(filepath.Join(workdir, "started"))
		if err == nil && strings.HasPrefix(string(out), "toolchain ") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("start command did not run %s (output %q)\nlogs:\n%s", toolchainProbe, out, strings.Join(logs.lines(), "\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestExecRunsWithTheExecutorToolchain(t *testing.T) {
	bin := imageToolchain(t)
	workdir := t.TempDir()
	srv := newTestAgent(t, &agentConfig{WorkDir: workdir, ControlToken: "test-token"})
	files := []syncFile{{Path: "README", Content: "workspace\n"}}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	if rec, _ := doSync(t, srv, syncRequest{Files: files, SourceRevision: 1, SourceDigest: digest}); rec.Code != http.StatusOK {
		t.Fatalf("sync status = %d body=%s", rec.Code, rec.Body.String())
	}
	// The executor's environment as the container starts it: the image's PATH
	// and toolchain variables, and app-like variables that must stay behind.
	executor := &statelessExecutor{workspace: workdir, env: execContext{Toolchain: toolchainEnvironment([]string{
		"PATH=" + bin + ":/usr/bin:/bin",
		"GOTOOLCHAIN=local",
		"DATABASE_URL=postgres://must-not-inherit",
	})}}
	raw, err := json.Marshal(persistentExecRequest{Argv: []string{toolchainProbe}, SourceRevision: 1, SourceDigest: digest})
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	executor.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/internal/exec", bytes.NewReader(raw)))
	if res.Code != http.StatusOK {
		t.Fatalf("exec status = %d body=%s", res.Code, res.Body.String())
	}
	var got execResponse
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ExitCode != 0 || got.Stdout != "toolchain local\n" {
		t.Fatalf("exec = exit %d stdout %q stderr %q, want the probe found on the image PATH with GOTOOLCHAIN=local", got.ExitCode, got.Stdout, got.Stderr)
	}
}

func TestToolchainEnvironmentKeepsOnlyToolchainLocations(t *testing.T) {
	got := toolchainEnvironment([]string{
		"PATH=/usr/local/go/bin:relative/bin::/usr/bin",
		"GOPATH=/railgrid/cache/go",
		"GOTOOLCHAIN=local",
		"HOME=/root",
		"DATABASE_URL=postgres://secret",
		"RAILGRID_DEV_CONTROL_TOKEN=secret",
		"GOFLAGS=-mod=mod",
		"JAVA_HOME=bad\nvalue",
	})
	want := map[string]string{
		"PATH":        "/usr/local/go/bin:/usr/bin",
		"GOPATH":      "/railgrid/cache/go",
		"GOTOOLCHAIN": "local",
	}
	if len(got) != len(want) {
		t.Fatalf("toolchainEnvironment = %v, want %v", got, want)
	}
	for name, value := range want {
		if got[name] != value {
			t.Errorf("%s = %q, want %q", name, got[name], value)
		}
	}
	if env := toolchainEnvironment([]string{"PATH=relative:also/relative"}); len(env) != 0 {
		t.Errorf("a PATH without an absolute directory = %v, want it left out", env)
	}
	// The executor's sanitized environment takes the toolchain over its
	// defaults and keeps its own HOME.
	env := sanitizedExecEnvironment("/workspace", execContext{Toolchain: map[string]string{"PATH": "/opt/tool/bin:/usr/bin", "HOME": "/root"}})
	if !slices.Contains(env, "PATH=/opt/tool/bin:/usr/bin") || !slices.Contains(env, "HOME=/tmp") {
		t.Errorf("sanitized exec environment = %v", env)
	}
}
