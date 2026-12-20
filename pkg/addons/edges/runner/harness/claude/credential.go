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
		statelessHome := filepath.Clean(a.cfg.Home) + ".oauth-home"
		if err := a.ensureHome(statelessHome); err != nil {
			return nil, "", err
		}
		prep.home = statelessHome
		prep.env = append(prep.env, "CLAUDE_CODE_OAUTH_TOKEN="+value)
		prep.secrets = append(prep.secrets, value)
		return prep, "", nil

	case harness.CredentialClaudeAPIKey:
		value, blocker := validateSecretValue(cred.Value, "Claude Code API key")
		if blocker != "" {
			return nil, blocker, nil
		}
		statelessHome := filepath.Clean(a.cfg.Home) + ".apikey-home"
		if err := a.ensureHome(statelessHome); err != nil {
			return nil, "", err
		}
		prep.home = statelessHome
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

func (a *Adapter) baseEnv(home string) []string {
	home = strings.TrimSpace(home)
	env := make([]string, 0, len(os.Environ())+16)
	for _, item := range os.Environ() {
		key, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if a.cfg.HostEnvironment {
			if blockedHostEnvKey(upper) {
				continue
			}
		} else if blockedEnvKey(upper) {
			continue
		}
		env = append(env, item)
	}
	if home != "" {
		if a.cfg.HostEnvironment {
			env = append(env, "CLAUDE_CONFIG_DIR="+home)
		} else {
			cacheHome := filepath.Join(home, "cache")
			env = append(env,
				"HOME="+home,
				"CLAUDE_CONFIG_DIR="+home,
				"XDG_CONFIG_HOME="+home,
				"XDG_DATA_HOME="+home,
				"XDG_STATE_HOME="+home,
				"XDG_CACHE_HOME="+cacheHome,
				"GIT_CONFIG_GLOBAL="+os.DevNull,
				"GIT_CONFIG_SYSTEM="+os.DevNull,
				"GIT_CONFIG_NOSYSTEM=1",
			)
		}
	}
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

func blockedEnvKey(key string) bool {
	if acp.IsRailgridInternalEnvKey(key) {
		return true
	}
	if strings.HasPrefix(key, "ANTHROPIC_") || strings.HasPrefix(key, "CLAUDE_") {
		return true
	}
	if key == "HOME" || strings.HasPrefix(key, "XDG_") {
		return true
	}
	if key == "CODEX_HOME" || key == "CODEX_API_KEY" {
		return true
	}
	if key == "GH_TOKEN" || strings.HasPrefix(key, "GH_") || key == "GITHUB_TOKEN" || strings.HasPrefix(key, "GITHUB_") {
		return true
	}
	if strings.HasPrefix(key, "GIT_CONFIG_") {
		return true
	}
	if key == "GIT_SSH" || key == "GIT_SSH_COMMAND" || key == "GIT_ASKPASS" || key == "SSH_AUTH_SOCK" || key == "SSH_AGENT_PID" {
		return true
	}
	if strings.HasPrefix(key, "DISABLE_") {
		return true
	}
	return key == "OPENAI_API_KEY" || key == "CHATGPT_API_KEY" || key == "AWS_SECRET_ACCESS_KEY" || key == "AWS_SESSION_TOKEN"
}
