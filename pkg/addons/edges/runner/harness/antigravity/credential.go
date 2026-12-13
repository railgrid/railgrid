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

package antigravity

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	maxCredentialBytes = 64 << 10
)

var mcpServerName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

type preparedLaunch struct {
	home    string
	logPath string
	env     []string
	secrets []string
	clean   []func() error
}

func (p *preparedLaunch) cleanup() error {
	var errs []error
	for i := len(p.clean) - 1; i >= 0; i-- {
		if err := p.clean[i](); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// prepareLaunchCredential isolates the launch environment and materializes any
// per-launch secrets or settings. Returns a non-empty blocker for user-facing
// credential refusals without starting a child process.
func (a *Adapter) prepareLaunchCredential(launch harness.Launch) (*preparedLaunch, string, error) {
	prep := &preparedLaunch{}
	for _, variable := range launch.Credential.Environment {
		switch variable.Name {
		case "GH_TOKEN", "GITHUB_TOKEN":
			prep.env = append(prep.env, variable.Name+"="+variable.Value)
			prep.secrets = append(prep.secrets, variable.Value)
		default:
			return nil, "", errors.New("unsupported Antigravity credential environment variable")
		}
	}
	prep.secrets = append(prep.secrets, mcpSecrets(launch.Credential.MCPServers)...)

	scratchDir, err := os.MkdirTemp("", "railgrid-agy-launch-*")
	if err != nil {
		return nil, "", fmt.Errorf("creating antigravity launch scratch directory: %w", err)
	}
	if err := os.Chmod(scratchDir, 0o700); err != nil {
		_ = os.RemoveAll(scratchDir)
		return nil, "", fmt.Errorf("protecting antigravity launch scratch directory: %w", err)
	}
	prep.clean = append(prep.clean, func() error { return os.RemoveAll(scratchDir) })
	prep.logPath = filepath.Join(scratchDir, "acp.log")

	cred := launch.Credential
	switch cred.Kind {
	case harness.CredentialAntigravityHost:
		if !a.cfg.AllowHostAuth {
			_ = prep.cleanup()
			return nil, "host-authenticated Antigravity is not enabled on this edge", nil
		}
		if strings.TrimSpace(cred.Value) != "" {
			_ = prep.cleanup()
			return nil, "", errors.New("antigravity-host credential must not carry a secret value")
		}
		prep.home = a.cfg.Home
		if err := a.writeRunnerSettings(prep.home, ""); err != nil {
			_ = prep.cleanup()
			return nil, "", err
		}
		return prep, "", nil

	case harness.CredentialAntigravityAPIKey:
		value := strings.TrimSpace(cred.Value)
		if value == "" {
			_ = prep.cleanup()
			return nil, "Antigravity API key was not supplied with this attempt", nil
		}
		if len(value) > maxCredentialBytes || strings.ContainsAny(value, "\r\n\x00") {
			_ = prep.cleanup()
			return nil, "Antigravity API key has an invalid shape", nil
		}
		// Separate stateless home so host OAuth credentials in a.cfg.Home are
		// never visible to an API-key launch.
		statelessHome := filepath.Clean(a.cfg.Home) + ".apikey-home"
		if err := ensureHomeDir(statelessHome); err != nil {
			_ = prep.cleanup()
			return nil, "", err
		}
		prep.home = statelessHome
		if err := a.writeRunnerSettings(prep.home, "gemini"); err != nil {
			_ = prep.cleanup()
			return nil, "", err
		}
		prep.env = append(prep.env, "GEMINI_API_KEY="+value)
		prep.secrets = append(prep.secrets, value)
		return prep, "", nil

	case harness.CredentialAntigravityADC:
		raw := strings.TrimSpace(cred.Value)
		if raw == "" {
			_ = prep.cleanup()
			return nil, "Antigravity ADC JSON credential was not supplied with this attempt", nil
		}
		if len(raw) > maxCredentialBytes || strings.ContainsRune(raw, 0) {
			_ = prep.cleanup()
			return nil, "Antigravity ADC JSON credential has an invalid shape", nil
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(raw), &doc); err != nil || doc == nil {
			_ = prep.cleanup()
			return nil, "Antigravity ADC credential is not a JSON object", nil
		}
		statelessHome := filepath.Clean(a.cfg.Home) + ".adc-home"
		if err := ensureHomeDir(statelessHome); err != nil {
			_ = prep.cleanup()
			return nil, "", err
		}
		prep.home = statelessHome
		if err := a.writeRunnerSettings(prep.home, ""); err != nil {
			_ = prep.cleanup()
			return nil, "", err
		}
		adcPath := filepath.Join(scratchDir, "adc.json")
		if err := os.WriteFile(adcPath, []byte(raw+"\n"), 0o600); err != nil {
			_ = prep.cleanup()
			return nil, "", fmt.Errorf("materializing antigravity ADC file: %w", err)
		}
		prep.env = append(prep.env,
			"GOOGLE_APPLICATION_CREDENTIALS="+adcPath,
			"AGY_ADC_AUTH=true",
		)
		project := firstNonEmpty(stringField(doc, "quota_project_id"), stringField(doc, "project_id"))
		if project != "" {
			prep.env = append(prep.env, "GOOGLE_CLOUD_PROJECT="+project, "GOOGLE_CLOUD_QUOTA_PROJECT="+project)
		}
		location := firstNonEmpty(stringField(doc, "location"), "global")
		prep.env = append(prep.env, "GOOGLE_CLOUD_LOCATION="+location)

		prep.secrets = append(prep.secrets, raw)
		for _, field := range []string{"private_key", "refresh_token", "client_secret"} {
			if s := stringField(doc, field); s != "" {
				prep.secrets = append(prep.secrets, s)
			}
		}
		return prep, "", nil

	default:
		_ = prep.cleanup()
		return nil, fmt.Sprintf("Antigravity authentication does not support credential kind %q", cred.Kind), nil
	}
}

func ensureSafeSubdir(base string, parts ...string) (string, error) {
	cur := base
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		if info, err := os.Lstat(cur); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("antigravity directory %q must not be a symlink", cur)
			}
			if !info.IsDir() {
				return "", fmt.Errorf("antigravity path %q is not a directory", cur)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("inspecting antigravity directory %q: %w", cur, err)
		} else if err := os.Mkdir(cur, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("creating antigravity directory %q: %w", cur, err)
		}
		if err := os.Chmod(cur, 0o700); err != nil {
			return "", fmt.Errorf("protecting antigravity directory %q: %w", cur, err)
		}
	}
	return cur, nil
}

func (a *Adapter) writeRunnerSettings(home, modelProvider string) error {
	cliDir, err := ensureSafeSubdir(home, ".gemini", "antigravity-cli")
	if err != nil {
		return err
	}
	settings := map[string]any{
		"enableTerminalSandbox": true,
		"disableSlashCommands":  true,
	}
	if modelProvider != "" {
		settings["modelProvider"] = modelProvider
	}
	if len(a.cfg.AllowedTools) > 0 {
		allow := make([]string, 0, len(a.cfg.AllowedTools))
		for _, tool := range a.cfg.AllowedTools {
			if trimmed := strings.TrimSpace(tool); trimmed != "" {
				allow = append(allow, trimmed)
			}
		}
		if len(allow) > 0 {
			settings["permissions"] = map[string]any{"allow": allow}
		}
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	settingsPath := filepath.Join(cliDir, "settings.json")
	if info, err := os.Lstat(settingsPath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("antigravity settings %q must not be a symlink", settingsPath)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspecting antigravity settings: %w", err)
	}

	tmp, err := os.CreateTemp(cliDir, ".settings-*.json.tmp")
	if err != nil {
		return fmt.Errorf("creating temporary antigravity settings: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, settingsPath); err != nil {
		return fmt.Errorf("replacing antigravity settings: %w", err)
	}
	cleanupTmp = false
	return nil
}

func acpMCPServers(servers []harness.MCPServer) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(servers))
	seen := make(map[string]struct{}, len(servers))
	for _, server := range servers {
		if !mcpServerName.MatchString(server.Name) {
			return nil, fmt.Errorf("remote MCP server name %q is not a valid server name", server.Name)
		}
		if _, dup := seen[server.Name]; dup {
			return nil, fmt.Errorf("remote MCP server %q is named twice", server.Name)
		}
		seen[server.Name] = struct{}{}
		if server.URL == "" || server.Token == "" || strings.ContainsAny(server.Token, "\r\n\x00") {
			return nil, fmt.Errorf("remote MCP server %q has no usable url or token", server.Name)
		}
		out = append(out, map[string]any{
			"name": server.Name,
			"type": "http",
			"url":  server.URL,
			"headers": []map[string]string{{
				"name":  "Authorization",
				"value": "Bearer " + server.Token,
			}},
		})
	}
	return out, nil
}

func mcpSecrets(servers []harness.MCPServer) []string {
	out := make([]string, 0, 2*len(servers))
	for _, server := range servers {
		if server.Token != "" {
			out = append(out, "Bearer "+server.Token, server.Token)
		}
	}
	return out
}

func expandSecrets(secrets []string) []string {
	seen := make(map[string]struct{}, 2*len(secrets))
	out := make([]string, 0, 2*len(secrets))
	add := func(s string) {
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	for _, secret := range secrets {
		add(secret)
		if encoded, err := json.Marshal(secret); err == nil && len(encoded) >= 2 {
			add(string(encoded[1 : len(encoded)-1]))
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return out
}

func redactSecrets(text string, expanded []string) string {
	for _, secret := range expanded {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text
}

func redactClarification(c *harness.Clarification, expanded []string) *harness.Clarification {
	if c == nil {
		return nil
	}
	copyC := *c
	copyC.Text = redactSecrets(c.Text, expanded)
	if len(c.Questions) > 0 {
		copyC.Questions = make([]harness.Question, len(c.Questions))
		for i, q := range c.Questions {
			q.Prompt = redactSecrets(q.Prompt, expanded)
			if len(q.Options) > 0 {
				opts := make([]harness.QuestionOption, len(q.Options))
				for j, opt := range q.Options {
					opt.Label = redactSecrets(opt.Label, expanded)
					opt.Description = redactSecrets(opt.Description, expanded)
					opts[j] = opt
				}
				q.Options = opts
			}
			copyC.Questions[i] = q
		}
	}
	return &copyC
}

func redactingEmit(emit harness.Emit, secrets []string) harness.Emit {
	expanded := expandSecrets(secrets)
	if emit == nil || len(expanded) == 0 {
		return emit
	}
	return func(event harness.Event) error {
		event.Message = redactSecrets(event.Message, expanded)
		if len(event.Data) > 0 {
			event.Data = json.RawMessage(redactSecrets(string(event.Data), expanded))
		}
		if event.Clarification != nil {
			event.Clarification = redactClarification(event.Clarification, expanded)
		}
		return emit(event)
	}
}

func redactResult(result harness.Result, err error, secrets []string) (harness.Result, error) {
	expanded := expandSecrets(secrets)
	if len(expanded) == 0 {
		return result, err
	}
	result.Blocker = redactSecrets(result.Blocker, expanded)
	if result.Clarification != nil {
		result.Clarification = redactClarification(result.Clarification, expanded)
	}
	if err != nil {
		if msg := err.Error(); redactSecrets(msg, expanded) != msg {
			err = errors.New(redactSecrets(msg, expanded))
		}
	}
	return result, err
}

func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
