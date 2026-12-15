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
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent/harnessplane"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/utils/safeio"
)

// HarnessCommand runs `railgrid-agent harness <subcommand> <harness> [flags]`.
// Currently supports `login antigravity` and `logout antigravity` to manage
// the opt-in host login inside the runner's isolated antigravity-home.
func HarnessCommand(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: railgrid-agent harness <login|logout> antigravity [--state-dir ...] [--runner-user ...] [--edge ...] [--binary ...]")
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	target := strings.ToLower(strings.TrimSpace(args[1]))
	if action != "login" && action != "logout" {
		return fmt.Errorf("unknown harness action %q (use login or logout)", args[0])
	}
	if target != harnessplane.HarnessAntigravity {
		return fmt.Errorf("harness %s is only supported for %s", action, harnessplane.HarnessAntigravity)
	}

	var stateDir, runnerUser, edgeSel, binary string
	fs := flag.NewFlagSet("railgrid-agent harness "+action, flag.ContinueOnError)
	fs.StringVar(&stateDir, "state-dir", os.Getenv("RAILGRID_AGENT_STATE_DIR"), "agent state directory (default ~/.railgrid)")
	fs.StringVar(&runnerUser, "runner-user", os.Getenv("RAILGRID_AGENT_RUNNER_USER"), "non-root runner account name")
	fs.StringVar(&edgeSel, "edge", "", "edge runner directory or edge name when multiple edges share this host")
	fs.StringVar(&binary, "binary", "", "path to the agy executable")
	if err := fs.Parse(args[2:]); err != nil {
		return err
	}

	account, resolvedStateDir, err := resolveLoginAccount(stateDir, runnerUser)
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
	home := filepath.Join(edgeRoot, harnessplane.HarnessAntigravity, harnessplane.HarnessAntigravity+"-home")
	uid, gid := 0, 0
	if !account.Inherited() {
		uid, gid = account.UID, account.GID
	}
	if err := safeio.EnsureDir(home, 0o700, uid, gid); err != nil {
		return fmt.Errorf("preparing antigravity home %s: %w", home, err)
	}

	if action == "logout" {
		if err := clearAntigravityAuth(home); err != nil {
			return err
		}
		fmt.Printf("Cleared host-managed Antigravity login in %s.\n", home)
		return nil
	}

	bin := resolveAntigravityBinary(binary, account)
	if bin == "" {
		return errors.New("could not find the agy executable; install Antigravity CLI or pass --binary /path/to/agy")
	}
	cmd := exec.Command(bin, "acp", "--login") //nolint:gosec // operator CLI subcommand
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = harnessLoginEnv(home)
	if err := configureLoginCommand(cmd, account); err != nil {
		return err
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("running %s acp --login: %w", bin, err)
	}
	return nil
}

func resolveLoginAccount(stateDir, runnerUser string) (harnessplane.RunAsAccount, string, error) {
	if os.Geteuid() == 0 {
		name := strings.TrimSpace(runnerUser)
		if name == "" {
			name = DefaultRunnerUser
		}
		account, err := EnsureRunnerAccount(name)
		if err != nil {
			return harnessplane.RunAsAccount{}, "", err
		}
		return harnessplane.RunAsAccount{Home: account.Home, UID: account.UID, GID: account.GID}, stateDir, nil
	}
	if requested := strings.TrimSpace(runnerUser); requested != "" {
		current, err := user.Current()
		if err != nil {
			return harnessplane.RunAsAccount{}, "", fmt.Errorf("resolving current user: %w", err)
		}
		if current.Username != requested {
			return harnessplane.RunAsAccount{}, "", fmt.Errorf("--runner-user=%q requires running as root (current user is %q)", requested, current.Username)
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || home == "/" {
		return harnessplane.RunAsAccount{}, "", fmt.Errorf("cannot resolve user home directory: %v", err)
	}
	if strings.TrimSpace(stateDir) == "" {
		stateDir = filepath.Join(home, ".railgrid")
	}
	absState, err := filepath.Abs(stateDir)
	if err != nil {
		return harnessplane.RunAsAccount{}, "", err
	}
	if resolved, err := filepath.EvalSymlinks(absState); err == nil {
		absState = resolved
	}
	return harnessplane.RunAsAccount{Home: home, UID: harnessplane.InheritUID, GID: harnessplane.InheritUID}, absState, nil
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

func resolveAntigravityBinary(explicit string, account harnessplane.RunAsAccount) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return harness.ResolveBinary(trimmed)
	}
	detected, _ := harnessplane.Detect(account)
	if bin := detected[harnessplane.HarnessAntigravity]; bin != "" {
		return bin
	}
	if resolved := harness.ResolveBinary("agy"); resolved != "agy" {
		return resolved
	}
	if path, err := exec.LookPath("agy"); err == nil {
		return path
	}
	return ""
}

func harnessLoginEnv(home string) []string {
	var env []string
	for _, item := range os.Environ() {
		key, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if upper == "HOME" || strings.HasPrefix(upper, "XDG_") ||
			strings.HasPrefix(upper, "GEMINI_") || strings.HasPrefix(upper, "GOOGLE_") ||
			strings.HasPrefix(upper, "AGY_") || strings.HasPrefix(upper, "ANTIGRAVITY_") ||
			strings.HasPrefix(upper, "VERTEX_") || strings.HasPrefix(upper, "ANTHROPIC_") ||
			strings.HasPrefix(upper, "OPENAI_") || strings.HasPrefix(upper, "CLAUDE_") ||
			strings.HasPrefix(upper, "CODEX_") || strings.HasPrefix(upper, "RAILGRID_") {
			continue
		}
		env = append(env, item)
	}
	return append(env,
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"AGY_CLI_DISABLE_AUTO_UPDATE=true",
	)
}

func clearAntigravityAuth(home string) error {
	homeInfo, err := os.Lstat(home)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("checking antigravity home %s: %w", home, err)
	}
	if homeInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to clear symlinked antigravity home %s", home)
	}
	if !homeInfo.IsDir() {
		return fmt.Errorf("antigravity home %s is not a directory", home)
	}

	root, err := os.OpenRoot(home)
	if err != nil {
		return fmt.Errorf("opening antigravity home %s: %w", home, err)
	}
	defer func() { _ = root.Close() }()

	for _, rel := range []string{".config", ".local", ".cache"} {
		_, exists, err := rejectRootSymlink(root, rel)
		if err != nil {
			return err
		}
		if exists {
			if err := root.RemoveAll(rel); err != nil {
				return fmt.Errorf("removing %s: %w", rel, err)
			}
		}
	}

	geminiInfo, exists, err := rejectRootSymlink(root, ".gemini")
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if !geminiInfo.IsDir() {
		return errors.New("antigravity .gemini entry is not a directory")
	}
	geminiRoot, err := root.OpenRoot(".gemini")
	if err != nil {
		return fmt.Errorf("opening .gemini: %w", err)
	}
	defer func() { _ = geminiRoot.Close() }()

	geminiDirFile, err := geminiRoot.Open(".")
	if err != nil {
		return fmt.Errorf("reading .gemini: %w", err)
	}
	entries, err := geminiDirFile.ReadDir(-1)
	_ = geminiDirFile.Close()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 && strings.HasSuffix(name, ".json") {
			if err := geminiRoot.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}

	cliInfo, exists, err := rejectRootSymlink(geminiRoot, "antigravity-cli")
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if !cliInfo.IsDir() {
		return errors.New("antigravity .gemini/antigravity-cli entry is not a directory")
	}
	cliRoot, err := geminiRoot.OpenRoot("antigravity-cli")
	if err != nil {
		return fmt.Errorf("opening .gemini/antigravity-cli: %w", err)
	}
	defer func() { _ = cliRoot.Close() }()

	for _, rel := range []string{"antigravity-oauth-token", "cache"} {
		_, exists, err := rejectRootSymlink(cliRoot, rel)
		if err != nil {
			return err
		}
		if exists {
			if err := cliRoot.RemoveAll(rel); err != nil {
				return fmt.Errorf("removing antigravity-cli/%s: %w", rel, err)
			}
		}
	}
	cliDirFile, err := cliRoot.Open(".")
	if err != nil {
		return fmt.Errorf("reading .gemini/antigravity-cli: %w", err)
	}
	cliEntries, err := cliDirFile.ReadDir(-1)
	_ = cliDirFile.Close()
	if err != nil {
		return err
	}
	for _, entry := range cliEntries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		lower := strings.ToLower(entry.Name())
		if strings.Contains(lower, "oauth") || strings.Contains(lower, "token") ||
			strings.Contains(lower, "auth") || strings.Contains(lower, "cred") ||
			strings.Contains(lower, "account") {
			if err := cliRoot.Remove(entry.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func rejectRootSymlink(root *os.Root, rel string) (os.FileInfo, bool, error) {
	info, err := root.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("checking %s: %w", rel, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, true, fmt.Errorf("refusing to follow symlink %s", rel)
	}
	return info, true, nil
}
