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

package supervisor

import (
	"path/filepath"
	"strings"
	"testing"
)

func envToMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, item := range env {
		if k, v, ok := strings.Cut(item, "="); ok {
			m[k] = v
		}
	}
	return m
}

func TestHostEnvStripsRailgridSecretsAndPreservesHost(t *testing.T) {
	stateRoot := filepath.Join("/home/alice", ".railgrid", "runner")
	agentState := filepath.Dir(stateRoot)
	environ := []string{
		"HOME=/home/alice",
		"PATH=/custom/bin:/usr/bin",
		"GIT_AUTHOR_NAME=Alice",
		"GIT_CONFIG_GLOBAL=/home/alice/.gitconfig",
		"GH_TOKEN=ghp_host_tok",
		"SSH_AUTH_SOCK=/tmp/ssh-agent.sock",
		"AWS_PROFILE=dev",
		"KUBECONFIG=/home/alice/.kube/personal:/home/alice/.railgrid/agents/edge.kubeconfig:/tmp/other-state/edge.kubeconfig",
		"RAILGRID_AGENT_CREDENTIAL=super-secret",
		"RAILGRID_HUB_URL=https://hub.example",
		"RUNNER_TOKEN=tok-123",
		"RUNNER_TOKEN_FILE=/home/alice/.railgrid/runner/claude/token",
		"AGENT_TOKEN=ag-tok",
		"AGENT_CREDENTIAL=ag-cred",
		"HUB_TOKEN=hub-tok",
		"MY_CREDENTIAL=/tmp/other-state/cred.json",
		"MY_TOKEN_FILE=/home/alice/.railgrid/agents/token",
		"PUBLIC_TOKEN_FILE=/home/alice/.config/tool/token",
	}

	got := envToMap(HostEnv(environ, "", stateRoot, agentState, "/tmp/other-state"))

	// Host values preserved.
	for k, want := range map[string]string{
		"HOME":              "/home/alice",
		"PATH":              "/custom/bin:/usr/bin",
		"GIT_AUTHOR_NAME":   "Alice",
		"GIT_CONFIG_GLOBAL": "/home/alice/.gitconfig",
		"GH_TOKEN":          "ghp_host_tok",
		"SSH_AUTH_SOCK":     "/tmp/ssh-agent.sock",
		"AWS_PROFILE":       "dev",
		"KUBECONFIG":        "/home/alice/.kube/personal",
		"PUBLIC_TOKEN_FILE": "/home/alice/.config/tool/token",
	} {
		if got[k] != want {
			t.Errorf("HostEnv[%s] = %q, want %q", k, got[k], want)
		}
	}

	// Railgrid internal secrets and blocked paths stripped.
	for _, k := range []string{
		"RAILGRID_AGENT_CREDENTIAL",
		"RAILGRID_HUB_URL",
		"RUNNER_TOKEN",
		"RUNNER_TOKEN_FILE",
		"AGENT_TOKEN",
		"AGENT_CREDENTIAL",
		"HUB_TOKEN",
		"MY_CREDENTIAL",
		"MY_TOKEN_FILE",
	} {
		if v, ok := got[k]; ok {
			t.Errorf("HostEnv leaked %s=%q", k, v)
		}
	}

	// overrideHome replaces HOME when dropping privileges from root.
	withOverride := envToMap(HostEnv(environ, "/home/runner", stateRoot, agentState))
	if withOverride["HOME"] != "/home/runner" {
		t.Errorf("HostEnv overrideHome HOME = %q, want /home/runner", withOverride["HOME"])
	}

	// KUBECONFIG containing only Railgrid paths is dropped entirely.
	onlyRailgrid := envToMap(HostEnv([]string{
		"HOME=/home/alice",
		"KUBECONFIG=/home/alice/.railgrid/agents/edge.kubeconfig",
	}, "", stateRoot, agentState))
	if _, ok := onlyRailgrid["KUBECONFIG"]; ok {
		t.Errorf("HostEnv kept Railgrid-only KUBECONFIG=%q", onlyRailgrid["KUBECONFIG"])
	}

	// ChildEnv remains minimal and unchanged.
	isolated := envToMap(ChildEnv("/isolated/home", ""))
	if len(isolated) != 2 || isolated["HOME"] != "/isolated/home" || isolated["PATH"] != DefaultPath {
		t.Errorf("ChildEnv changed unexpectedly: %v", isolated)
	}
}
