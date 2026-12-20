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

// Package runnercli holds the runner's launch logic: `railgrid-agent runner`
// (Command), the child process the edge agent supervises for each harness it
// offers (agent/harnessplane). Command parses the flags and hands the Options
// to Run, which owns the refusals (uid 0, non-loopback listener) and how a
// harness adapter is configured.
package runnercli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/antigravity"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/claude"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/codex"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/server"
	"github.com/railgrid/railgrid/pkg/version"
)

const (
	// HarnessCodex is the default coding harness, for backwards compatibility:
	// a command line that predates --harness keeps behaving exactly as it did.
	HarnessCodex = "codex"
	// HarnessClaude runs headless Claude Code.
	HarnessClaude = "claude"
	// HarnessAntigravity runs the Antigravity CLI ACP server (`agy acp`).
	HarnessAntigravity = "antigravity"

	// DefaultCodexACPBinary is the Codex ACP adapter executable looked up on PATH.
	DefaultCodexACPBinary = "codex-acp"
	// DefaultCodexBinary is the optional Codex CLI executable override.
	DefaultCodexBinary = "codex"
	// DefaultClaudeACPBinary is the Claude Code ACP adapter executable looked up on PATH.
	DefaultClaudeACPBinary = "claude-agent-acp"
	// DefaultClaudeBinary is the optional Claude Code CLI executable override.
	DefaultClaudeBinary = "claude"
	// DefaultAntigravityBinary is the Antigravity CLI executable looked up on PATH.
	DefaultAntigravityBinary = "agy"

	// EnvironmentModeIsolated runs harnesses with a sanitized, isolated environment.
	EnvironmentModeIsolated = "isolated"
	// EnvironmentModeHost preserves the host user's real HOME and ambient environment.
	EnvironmentModeHost = "host"
)

// Harnesses are the accepted --harness values.
var Harnesses = []string{HarnessCodex, HarnessClaude, HarnessAntigravity} //nolint:gochecknoglobals

// Options are the runner's launch inputs. Everything durable (identity,
// enrollment, token) lives in the JSON configuration file; these only select
// the file, the harness, and a handful of paths.
//
// One runner process drives exactly ONE harness. That is deliberate: the
// capabilities response advertises a single harness entry, and a coordinator
// that dispatches to a runner needs to know what it will get without
// negotiating.
type Options struct {
	Config            string
	StateDir          string
	Listen            string
	TokenFile         string
	EnvironmentConfig string

	// Harness selects the adapter: "codex" (default) or "claude".
	Harness string
	// EnvironmentMode selects isolated (default) or host workstation environment.
	EnvironmentMode string
	// VersionPin optionally requires an exact version of the selected harness.
	// Empty means no version pin.
	VersionPin string

	CodexHome           string
	CodexACPBinary      string
	CodexBinary         string
	CodexPermissionMode string
	CodexRegistryURLs   []string
	CodexHostAuth       bool

	ClaudeHome      string
	ClaudeACPBinary string
	ClaudeBinary    string
	ClaudeModel     string
	// ClaudePermissionMode is acceptEdits (default) or bypassPermissions.
	ClaudePermissionMode string
	// ClaudeAllowedTools are tool patterns granted up front, e.g. "Bash(git *)".
	ClaudeAllowedTools []string
	ClaudeHostAuth     bool

	AntigravityHome           string
	AntigravityBinary         string
	AntigravityModel          string
	AntigravityPermissionMode string
	AntigravityAllowedTools   []string
	AntigravityHostAuth       bool
}

// DefaultOptions returns the defaults both front ends advertise.
func DefaultOptions() Options {
	return Options{
		Harness:           HarnessCodex,
		CodexACPBinary:    DefaultCodexACPBinary,
		ClaudeACPBinary:   DefaultClaudeACPBinary,
		AntigravityBinary: DefaultAntigravityBinary,
	}
}

// WriteVersion emits the build and protocol metadata as JSON. It deliberately
// loads no enrollment, credentials, or harness state, so it stays usable as a
// local health check on a host whose configuration is broken.
func WriteVersion(w io.Writer) error {
	return json.NewEncoder(w).Encode(map[string]string{
		"version": version.Version, "commit": version.GitCommit, "buildDate": version.BuildDate,
		"protocolVersion": runner.ProtocolVersion, "os": runtime.GOOS, "arch": runtime.GOARCH,
	})
}

// Validate normalizes and checks the harness selection without touching the
// filesystem or starting anything. Run calls it; the CLI front ends can call it
// early to fail on a bad flag combination before any other work.
func (o *Options) Validate() error {
	harnessName := strings.TrimSpace(o.Harness)
	if harnessName == "" {
		harnessName = HarnessCodex
	}
	if !slices.Contains(Harnesses, harnessName) {
		return fmt.Errorf("unknown --harness %q; must be one of %s", o.Harness, strings.Join(Harnesses, ", "))
	}
	o.Harness = harnessName

	switch envMode := strings.TrimSpace(o.EnvironmentMode); envMode {
	case "", EnvironmentModeIsolated:
		o.EnvironmentMode = EnvironmentModeIsolated
	case EnvironmentModeHost:
		o.EnvironmentMode = EnvironmentModeHost
	default:
		return fmt.Errorf("--environment-mode must be %s or %s", EnvironmentModeIsolated, EnvironmentModeHost)
	}

	switch harnessName {
	case HarnessCodex:
		if o.CodexACPBinary == "" {
			o.CodexACPBinary = DefaultCodexACPBinary
		}
		switch mode := codex.PermissionMode(strings.TrimSpace(o.CodexPermissionMode)); mode {
		case "", codex.PermissionAcceptEdits, codex.PermissionBypass:
			o.CodexPermissionMode = string(mode)
		default:
			return fmt.Errorf("--codex-permission-mode must be %s or %s", codex.PermissionAcceptEdits, codex.PermissionBypass)
		}
	case HarnessClaude:
		if o.ClaudeACPBinary == "" {
			o.ClaudeACPBinary = DefaultClaudeACPBinary
		}
		// No credential flag: the coordinator sends the identity with each
		// attempt, so there is nothing about authentication to configure here.
		switch mode := claude.PermissionMode(strings.TrimSpace(o.ClaudePermissionMode)); mode {
		case "", claude.PermissionAcceptEdits, claude.PermissionBypass:
			o.ClaudePermissionMode = string(mode)
		default:
			return fmt.Errorf("--claude-permission-mode must be %s or %s", claude.PermissionAcceptEdits, claude.PermissionBypass)
		}
	case HarnessAntigravity:
		if o.AntigravityBinary == "" {
			o.AntigravityBinary = DefaultAntigravityBinary
		}
		switch mode := antigravity.PermissionMode(strings.TrimSpace(o.AntigravityPermissionMode)); mode {
		case "", antigravity.PermissionAcceptEdits, antigravity.PermissionBypass:
			o.AntigravityPermissionMode = string(mode)
		default:
			return fmt.Errorf("--antigravity-permission-mode must be %s or %s", antigravity.PermissionAcceptEdits, antigravity.PermissionBypass)
		}
	}
	return nil
}

// Run serves the loopback runner until ctx is cancelled. It refuses to run as
// root: the runner executes a coding harness, and the harness boundaries are
// configuration isolation, not a privilege boundary.
func Run(ctx context.Context, opts Options) (runErr error) {
	if os.Geteuid() == 0 {
		return errors.New("railgrid-runner must run as a non-root user")
	}
	if err := opts.Validate(); err != nil {
		return err
	}
	cfg, err := server.LoadConfig(opts.Config)
	if err != nil {
		return err
	}
	// Build identity is executable-owned, not enrollment configuration.
	cfg.Version = version.Version
	if opts.StateDir != "" {
		cfg.StateDir = opts.StateDir
	}
	if opts.Listen != "" {
		cfg.Listen = opts.Listen
	}
	if opts.TokenFile != "" {
		cfg.TokenFile = opts.TokenFile
		cfg.Token = ""
	}
	if cfg.StateDir == "" {
		base, resolveErr := os.UserConfigDir()
		if resolveErr != nil {
			return resolveErr
		}
		cfg.StateDir = filepath.Join(base, "railgrid-runner")
	}
	stateRoot, err := filepath.Abs(cfg.StateDir)
	if err != nil {
		return fmt.Errorf("resolve runner state directory: %w", err)
	}
	adapter, err := opts.adapter(stateRoot, cfg.EnrolledFolders)
	if err != nil {
		return err
	}
	r, err := server.New(cfg, adapter)
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, r.Close()) }()
	if err := r.ListenAndServe(ctx); err != nil {
		return fmt.Errorf("serve runner version %s: %w", version.Version, err)
	}
	return nil
}

// adapter builds the selected harness. Both adapters get the same managed
// worktree root, so neither will run a turn in a directory the runner did not
// create.
func (o Options) adapter(stateRoot string, enrolledFolders []server.EnrolledFolder) (harness.Adapter, error) {
	worktreeRoot := filepath.Join(stateRoot, "worktrees")
	path := o.EnvironmentConfig
	optional := path == ""
	if optional {
		path = filepath.Join(stateRoot, "environment.json")
	}
	environment, err := harness.LoadEnvironmentConfig(path, optional)
	if err != nil {
		return nil, err
	}
	if environment.ProcessScope != "" {
		if o.Harness != HarnessCodex {
			return nil, errors.New("environment.processScope is currently supported only by the Codex runner")
		}
		if runtime.GOOS != "linux" {
			return nil, errors.New("environment.processScope=systemd-user is supported only on Linux")
		}
	}
	var allowedWorkdirs []string
	for _, f := range enrolledFolders {
		if strings.TrimSpace(f.Path) != "" {
			allowedWorkdirs = append(allowedWorkdirs, f.Path)
		}
	}
	switch o.Harness {
	case HarnessClaude:
		home := o.ClaudeHome
		if home == "" {
			home = filepath.Join(stateRoot, "claude-home")
		}
		return claude.New(claude.Config{
			Binary:          o.ClaudeACPBinary,
			CLIBinary:       o.ClaudeBinary,
			Environment:     environment,
			Home:            home,
			WorktreeRoot:    worktreeRoot,
			AllowedWorkdirs: allowedWorkdirs,
			Model:           o.ClaudeModel,
			ExpectedVersion: o.VersionPin,
			PermissionMode:  claude.PermissionMode(o.ClaudePermissionMode),
			AllowedTools:    o.ClaudeAllowedTools,
			AllowHostAuth:   o.ClaudeHostAuth,
			HostEnvironment: o.EnvironmentMode == EnvironmentModeHost,
		}), nil
	case HarnessCodex:
		home := o.CodexHome
		if home == "" {
			home = filepath.Join(stateRoot, "codex-home")
		}
		return codex.New(codex.Config{
			Binary:          o.CodexACPBinary,
			CLIBinary:       o.CodexBinary,
			Environment:     environment,
			RegistryURLs:    o.CodexRegistryURLs,
			Home:            home,
			WorktreeRoot:    worktreeRoot,
			AllowedWorkdirs: allowedWorkdirs,
			ExpectedVersion: o.VersionPin,
			PermissionMode:  codex.PermissionMode(o.CodexPermissionMode),
			AllowHostAuth:   o.CodexHostAuth,
			HostEnvironment: o.EnvironmentMode == EnvironmentModeHost,
		}), nil
	case HarnessAntigravity:
		home := o.AntigravityHome
		if home == "" {
			home = filepath.Join(stateRoot, "antigravity-home")
		}
		return antigravity.New(antigravity.Config{
			Binary:          o.AntigravityBinary,
			Environment:     environment,
			Home:            home,
			WorktreeRoot:    worktreeRoot,
			AllowedWorkdirs: allowedWorkdirs,
			Model:           o.AntigravityModel,
			ExpectedVersion: o.VersionPin,
			PermissionMode:  antigravity.PermissionMode(o.AntigravityPermissionMode),
			AllowedTools:    o.AntigravityAllowedTools,
			AllowHostAuth:   o.AntigravityHostAuth,
			HostEnvironment: o.EnvironmentMode == EnvironmentModeHost,
		}), nil
	default:
		return nil, fmt.Errorf("unknown harness %q", o.Harness)
	}
}

// Command is `railgrid-agent runner`: it parses args and serves the runner
// until SIGINT or SIGTERM. The agent's harness plane starts it, one per
// harness, with the flags agent/harnessplane renders.
func Command(args []string) error {
	opts := DefaultOptions()
	var showVersion bool
	fs := flag.NewFlagSet("railgrid-agent runner", flag.ContinueOnError)
	fs.BoolVar(&showVersion, "version", false, "print build and protocol metadata as JSON, then exit")
	fs.StringVar(&opts.Config, "config", "", "path to the JSON runner configuration file")
	fs.StringVar(&opts.StateDir, "state-dir", "", "durable runner state directory")
	fs.StringVar(&opts.EnvironmentConfig, "environment-config", "", "operator environment JSON file (default <state-dir>/environment.json, optional)")
	fs.StringVar(&opts.Listen, "listen", "", "loopback listen address (default 127.0.0.1:8787)")
	fs.StringVar(&opts.TokenFile, "token-file", "", "file containing the runner bearer token")
	fs.StringVar(&opts.Harness, "harness", HarnessCodex, "coding harness to serve: "+strings.Join(Harnesses, " or ")+" (one per runner process)")
	fs.StringVar(&opts.EnvironmentMode, "environment-mode", EnvironmentModeIsolated, "harness environment mode: isolated (default) or host")
	fs.StringVar(&opts.VersionPin, "version-pin", "", "expected harness version; empty accepts any version")
	fs.StringVar(&opts.CodexHome, "codex-home", "", "runner-owned CODEX_HOME directory")
	fs.StringVar(&opts.CodexACPBinary, "codex-acp-binary", DefaultCodexACPBinary, "Codex ACP adapter (codex-acp) executable")
	fs.StringVar(&opts.CodexBinary, "codex-binary", "", "optional Codex CLI executable override (empty uses adapter-bundled CLI)")
	fs.StringVar(&opts.CodexPermissionMode, "codex-permission-mode", "", "acceptEdits (default) or bypassPermissions")
	fs.Func("codex-registry-url", "opt-in HTTPS registry preflight on the host (repeatable; disabled by default; requires network access)", func(v string) error {
		opts.CodexRegistryURLs = append(opts.CodexRegistryURLs, v)
		return nil
	})
	fs.BoolVar(&opts.CodexHostAuth, "codex-host-auth", false, "allow host-authenticated Codex turns using the runner home login")
	fs.StringVar(&opts.ClaudeHome, "claude-home", "", "runner-owned CLAUDE_CONFIG_DIR directory")
	fs.StringVar(&opts.ClaudeACPBinary, "claude-acp-binary", DefaultClaudeACPBinary, "Claude Code ACP adapter (claude-agent-acp) executable")
	fs.StringVar(&opts.ClaudeBinary, "claude-binary", "", "optional Claude Code CLI executable override (empty uses adapter-bundled CLI)")
	fs.StringVar(&opts.ClaudeModel, "claude-model", "", "model for Claude Code turns (empty uses the account default)")
	fs.StringVar(&opts.ClaudePermissionMode, "claude-permission-mode", "", "acceptEdits (default) or bypassPermissions")
	fs.Func("claude-allowed-tool", "Claude Code tool pattern granted for every turn (repeatable)", func(v string) error {
		opts.ClaudeAllowedTools = append(opts.ClaudeAllowedTools, v)
		return nil
	})
	fs.BoolVar(&opts.ClaudeHostAuth, "claude-host-auth", false, "allow host-authenticated Claude Code turns using the runner home login")
	fs.StringVar(&opts.AntigravityHome, "antigravity-home", "", "runner-owned Antigravity HOME directory")
	fs.StringVar(&opts.AntigravityBinary, "antigravity-binary", DefaultAntigravityBinary, "Antigravity CLI (agy) executable")
	fs.StringVar(&opts.AntigravityModel, "antigravity-model", "", "model for Antigravity turns (empty uses the account default)")
	fs.StringVar(&opts.AntigravityPermissionMode, "antigravity-permission-mode", "", "acceptEdits (default) or bypassPermissions")
	fs.Func("antigravity-allowed-tool", "Antigravity tool pattern granted for every turn (repeatable)", func(v string) error {
		opts.AntigravityAllowedTools = append(opts.AntigravityAllowedTools, v)
		return nil
	})
	fs.BoolVar(&opts.AntigravityHostAuth, "antigravity-host-auth", false, "allow host-authenticated Antigravity turns using the runner home login")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if showVersion {
		return WriteVersion(os.Stdout)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return Run(ctx, opts)
}
