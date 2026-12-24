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

package claude

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

type preparedLaunch struct {
	home    string
	env     []string
	secrets []string
	cleanup func() error
}

var allowedBroughtEnvironment = map[string]struct{}{
	"GH_TOKEN":     {},
	"GITHUB_TOKEN": {},
}

func (a *Adapter) prepareLaunchCredential(launch harness.Launch) (*preparedLaunch, string, error) {
	prep := &preparedLaunch{}
	for _, variable := range launch.Credential.Environment {
		if _, ok := allowedBroughtEnvironment[variable.Name]; !ok {
			return nil, "", fmt.Errorf("the identity brings %s, which is not a credential this adapter exports", variable.Name)
		}
		prep.env = append(prep.env, variable.Name+"="+variable.Value)
		prep.secrets = append(prep.secrets, variable.Value)
	}
	prep.secrets = append(prep.secrets, acp.MCPSecrets(launch.Credential.MCPServers)...)

	cred := launch.Credential
	switch cred.Kind {
	case harness.CredentialClaudeHost:
		if !a.cfg.AllowHostAuth {
			return nil, "host-authenticated Claude Code is not enabled on this edge", nil
		}
		if strings.TrimSpace(cred.Value) != "" {
			return nil, "", errors.New("claude-host credential must not carry a secret value")
		}
		prep.home = a.cfg.Home
		return prep, "", nil

	case harness.CredentialClaudeOAuth:
		value, blocker := validateSecretValue(cred.Value, "Claude Code OAuth token")
		if blocker != "" {
			return nil, blocker, nil
		}
		statelessHome, cleanup, err := a.byoHome("oauth-home")
		if err != nil {
			return nil, "", err
		}
		prep.home = statelessHome
		prep.cleanup = cleanup
		prep.env = append(prep.env, "CLAUDE_CODE_OAUTH_TOKEN="+value)
		prep.secrets = append(prep.secrets, value)
		return prep, "", nil

	case harness.CredentialClaudeAPIKey:
		value, blocker := validateSecretValue(cred.Value, "Claude Code API key")
		if blocker != "" {
			return nil, blocker, nil
		}
		statelessHome, cleanup, err := a.byoHome("apikey-home")
		if err != nil {
			return nil, "", err
		}
		prep.home = statelessHome
		prep.cleanup = cleanup
		prep.env = append(prep.env, "ANTHROPIC_API_KEY="+value)
		prep.secrets = append(prep.secrets, value)
		return prep, "", nil

	default:
		if cred.Kind == "" {
			return nil, "Claude Code authentication was not supplied with this attempt", nil
		}
		return nil, fmt.Sprintf("Claude Code authentication does not support credential kind %q", cred.Kind), nil
	}
}

func validateSecretValue(raw, label string) (string, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", label + " was not supplied with this attempt"
	}
	if len(value) > maxCredentialBytes || strings.ContainsAny(value, "\r\n\x00") {
		return "", label + " has an invalid shape"
	}
	return value, ""
}

func (a *Adapter) byoHome(suffix string) (string, func() error, error) {
	if base := strings.TrimSpace(a.cfg.CredentialStateDir); base != "" {
		dir := filepath.Join(base, suffix)
		if err := ensureIsolatedDir(dir); err != nil {
			return "", nil, err
		}
		return dir, nil, nil
	}
	if base := strings.TrimSpace(a.cfg.Home); base != "" {
		dir := filepath.Clean(base) + "." + suffix
		if err := ensureIsolatedDir(dir); err != nil {
			return "", nil, err
		}
		return dir, nil, nil
	}
	dir, err := os.MkdirTemp("", "railgrid-claude-"+suffix+"-*")
	if err != nil {
		return "", nil, fmt.Errorf("creating claude %s directory: %w", suffix, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("protecting claude %s directory: %w", suffix, err)
	}
	return dir, func() error { return os.RemoveAll(dir) }, nil
}

func (a *Adapter) baseEnv(home string) []string {
	home = strings.TrimSpace(home)
	var extra []string
	blocked := blockedHostEnvKeyForHost
	if home != "" {
		blocked = blockedHostEnvKey
		extra = append(extra, "CLAUDE_CONFIG_DIR="+home)
	}
	env := harness.FilterHostEnv(os.Environ(), blocked, extra...)
	env = append(env,
		"DISABLE_AUTOUPDATER=1",
		"DISABLE_TELEMETRY=1",
		"DISABLE_ERROR_REPORTING=1",
		"DISABLE_BUG_COMMAND=1",
		"DISABLE_COST_WARNINGS=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"CLAUDE_CODE_DISABLE_TERMINAL_TITLE=1",
		"CLAUDE_AGENT_ACP_PROTOCOL=v1",
	)
	if strings.TrimSpace(a.cfg.CLIBinary) != "" {
		env = append(env, "CLAUDE_CODE_EXECUTABLE="+a.cfg.CLIBinary)
	}
	return a.cfg.Environment.Apply(env)
}

func blockedHostEnvKey(key string) bool {
	if acp.IsRailgridInternalEnvKey(key) {
		return true
	}
	if strings.HasPrefix(key, "ANTHROPIC_") || strings.HasPrefix(key, "CLAUDE_") {
		return true
	}
	if key == "CODEX_HOME" || key == "CODEX_API_KEY" || key == "OPENAI_API_KEY" || key == "CHATGPT_API_KEY" {
		return true
	}
	return strings.HasPrefix(key, "DISABLE_")
}

func blockedHostEnvKeyForHost(key string) bool {
	if key == "CLAUDE_CONFIG_DIR" {
		return false
	}
	return blockedHostEnvKey(key)
}
