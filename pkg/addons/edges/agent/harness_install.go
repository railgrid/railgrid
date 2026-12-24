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

package agent

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent/harnessplane"
	"github.com/railgrid/railgrid/pkg/addons/edges/agent/harnessplane/acpinstall"
)

// HarnessCommand runs `railgrid-agent harness install <claude|codex|all> [flags]`
// to provision pinned ACP adapters for supervised runners.
func HarnessCommand(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: railgrid-agent harness install <claude|codex|all> [--state-dir ...] [--runner-user ...] [--edge ...] [--force] [--offline]")
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	target := strings.ToLower(strings.TrimSpace(args[1]))
	if action != "install" {
		return fmt.Errorf("unknown harness action %q (use install)", args[0])
	}
	return runHarnessInstall(target, args[2:])
}

func runHarnessInstall(target string, args []string) error {
	var targets []string
	switch target {
	case harnessplane.HarnessClaude, harnessplane.HarnessCodex:
		targets = []string{target}
	case "all":
		targets = []string{harnessplane.HarnessClaude, harnessplane.HarnessCodex}
	default:
		return fmt.Errorf("harness install supports claude, codex, or all (got %q)", target)
	}

	var stateDir, runnerUser, edgeSel string
	var force, offline bool
	fs := flag.NewFlagSet("railgrid-agent harness install", flag.ContinueOnError)
	fs.StringVar(&stateDir, "state-dir", os.Getenv("RAILGRID_AGENT_STATE_DIR"), "agent state directory (default ~/.railgrid)")
	fs.StringVar(&runnerUser, "runner-user", os.Getenv("RAILGRID_AGENT_RUNNER_USER"), "non-root runner account name")
	fs.StringVar(&edgeSel, "edge", "", "edge runner directory or edge name when multiple edges share this host")
	fs.BoolVar(&force, "force", false, "reinstall even if the pinned version is already present")
	fs.BoolVar(&offline, "offline", false, "do not download from the network; require existing or preinstalled binaries")
	if err := fs.Parse(args); err != nil {
		return err
	}

	account, resolvedStateDir, err := resolveInstallAccount(stateDir, runnerUser)
	if err != nil {
		return err
	}
	baseRoot := filepath.Join(account.Home, ".railgrid", "runner")
	if account.Inherited() {
		baseRoot = filepath.Join(resolvedStateDir, "runners")
	}
	edgeRoot, err := selectEdgeRunnerDir(baseRoot, edgeSel)
	if err != nil {
		return err
	}
	uid, gid := 0, 0
	checkUID, checkGID := os.Geteuid(), os.Getegid()
	if !account.Inherited() {
		if account.UID <= 0 || account.GID <= 0 {
			return fmt.Errorf("refusing to install harness adapters for invalid runner account uid=%d gid=%d", account.UID, account.GID)
		}
		uid, gid = account.UID, account.GID
		checkUID, checkGID = uid, gid
	}
	adapterRoot, err := harnessplane.ResolveAdapterStateRoot(account, edgeRoot)
	if err != nil {
		return err
	}
	opts := acpinstall.Options{
		StateRoot:   adapterRoot,
		UID:         uid,
		GID:         gid,
		AccountHome: account.Home,
		Accessible:  func(p string) bool { return harnessplane.AccessibleBy(p, checkUID, checkGID) },
		Force:       force,
		Offline:     offline,
	}
	for _, name := range targets {
		bin, err := acpinstall.Ensure(context.Background(), opts, name)
		if err != nil {
			return err
		}
		version := acpinstall.ClaudeACPVersion
		if name == harnessplane.HarnessCodex {
			version = acpinstall.CodexACPVersion
		}
		fmt.Printf("Installed %s ACP adapter %s at %s\n", name, version, bin)
	}
	return nil
}

func resolveInstallAccount(stateDir, runnerUser string) (harnessplane.RunAsAccount, string, error) {
	account, err := resolveHostRunnerAccount(
		runnerUser,
		"--runner-user=%q requires running as root (current user is %q)",
	)
	if err != nil {
		return harnessplane.RunAsAccount{}, "", err
	}
	if !account.Inherited() {
		return account, stateDir, nil
	}
	if strings.TrimSpace(stateDir) == "" {
		stateDir = filepath.Join(account.Home, ".railgrid")
	}
	absState, err := filepath.Abs(stateDir)
	if err != nil {
		return harnessplane.RunAsAccount{}, "", err
	}
	if resolved, err := filepath.EvalSymlinks(absState); err == nil {
		absState = resolved
	}
	return account, absState, nil
}

func selectEdgeRunnerDir(baseRoot, selector string) (string, error) {
	entries, err := os.ReadDir(baseRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("no edge runner state found under %s; start railgrid-agent first", baseRoot)
		}
		return "", fmt.Errorf("reading %s: %w", baseRoot, err)
	}
	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, entry.Name())
		}
	}
	if len(dirs) == 0 {
		return "", fmt.Errorf("no edge runner state directories found under %s; start railgrid-agent first", baseRoot)
	}
	selector = strings.TrimSpace(selector)
	if selector == "" {
		if len(dirs) == 1 {
			return filepath.Join(baseRoot, dirs[0]), nil
		}
		return "", fmt.Errorf("multiple edges exist under %s (%s); pass --edge <name>", baseRoot, strings.Join(dirs, ", "))
	}
	var matches []string
	for _, dir := range dirs {
		if dir == selector || strings.HasSuffix(dir, "."+selector) {
			matches = append(matches, dir)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("edge %q not found under %s (available: %s)", selector, baseRoot, strings.Join(dirs, ", "))
	case 1:
		return filepath.Join(baseRoot, matches[0]), nil
	default:
		return "", fmt.Errorf("edge %q matches multiple directories (%s); pass the full directory name", selector, strings.Join(matches, ", "))
	}
}
