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
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent/harnessplane"
	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
	"github.com/railgrid/railgrid/pkg/addons/edges/utils/localuser"
)

// DefaultRunnerUser is the dedicated system account harness runners run as when
// the operator named none. Creating it is what keeps the DEFAULT path working:
// with mode auto, a machine that has Claude Code installed is a harness host, so
// refusing to start for lack of a flag would turn the default into a failure.
const DefaultRunnerUser = "railgrid-runner"

// runnerAccountHomeBase is where a created runner account's home lives. It is
// under /var/lib rather than /home because the account is a service identity,
// not a person, and it must exist on a machine with no /home at all.
const runnerAccountHomeBase = "/var/lib"

// harnessPath is where the add-on asks for a harness's runner through the
// tunnel: /harness/{harness}/{the runner's own path}.
const harnessPath = "/harness/"

// EnsureRunnerAccount resolves the local account harness runners run as,
// CREATING a dedicated system account when name is the default and does not
// exist yet. A named account is never created: an operator who mistyped
// --runner-user must be told, not given a new account they did not ask for.
//
// Creating one is Linux only.
func EnsureRunnerAccount(name string) (localuser.Account, error) {
	name = strings.TrimSpace(name)
	create := false
	if name == "" {
		name, create = DefaultRunnerUser, true
	}
	account, err := localuser.Resolve(name, "", "")
	if err == nil {
		return account, nil
	}
	if !create {
		return localuser.Account{}, err
	}
	if runtime.GOOS != "linux" {
		return localuser.Account{}, fmt.Errorf(
			"no %q account on this %s host: name an existing non-root account with --runner-user", name, runtime.GOOS)
	}
	if !localuser.IsPrivileged() {
		return localuser.Account{}, fmt.Errorf(
			"account %q does not exist and only root can create it: run as root or name an existing account with --runner-user", name)
	}
	if err := createRunnerAccount(name); err != nil {
		return localuser.Account{}, err
	}
	return localuser.Resolve(name, "", "")
}

// createRunnerAccount adds a locked-down system account. The shell is a nologin
// binary and the home is created, because the runner keeps its state — and a
// per-user harness install — under it.
func createRunnerAccount(name string) error {
	home := filepath.Join(runnerAccountHomeBase, name)
	// Not every distribution ships /usr/sbin/nologin, and an invalid shell fails
	// the whole useradd. Try the hardened form first and fall back to whatever
	// the distribution's default is: a system account with a login shell is
	// still far better than running a harness as root.
	attempts := [][]string{
		{"--system", "--shell", "/usr/sbin/nologin", "--home-dir", home, "--create-home", name},
		{"--system", "--home-dir", home, "--create-home", name},
	}
	var lastErr error
	for _, args := range attempts {
		out, err := exec.Command("useradd", args...).CombinedOutput() //nolint:gosec // fixed argv, name is validated by the lookup that follows
		if err == nil {
			return nil
		}
		lastErr = fmt.Errorf("useradd %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return fmt.Errorf("creating the runner account %q: %w", name, lastErr)
}

// matchesWindowsUser reports whether requested refers to the same Windows
// account as current, allowing case-insensitive matches with or without the
// DOMAIN\ / HOST\ prefix.
func matchesWindowsUser(current, requested string) bool {
	_, shortUser, hasDomain := strings.Cut(current, `\`)
	return strings.EqualFold(current, requested) || (hasDomain && strings.EqualFold(shortUser, requested))
}

// resolveHostRunnerAccount resolves the local account runners or harness install
// commands execute as.
//
// On Windows, elevated and SYSTEM tokens are refused so runner children never
// run with administrative privileges, and --runner-user matches HOST\user
// case-insensitively. On Unix, a privileged caller delegates to
// EnsureRunnerAccount while an unprivileged caller runs as itself.
func resolveHostRunnerAccount(requested, cannotSwitchMsg string) (harnessplane.RunAsAccount, error) {
	requested = strings.TrimSpace(requested)
	if runtime.GOOS == "windows" {
		if localuser.IsPrivileged() {
			return harnessplane.RunAsAccount{}, fmt.Errorf(
				"refusing to run harness commands elevated or as SYSTEM on Windows; run railgrid-agent.exe as a standard non-elevated user account")
		}
		if requested != "" {
			current, err := user.Current()
			if err != nil {
				return harnessplane.RunAsAccount{}, fmt.Errorf("resolving the current account: %w", err)
			}
			if !matchesWindowsUser(current.Username, requested) {
				return harnessplane.RunAsAccount{}, fmt.Errorf(
					"--runner-user=%q but this agent runs as %q and cannot switch users on Windows",
					requested, current.Username)
			}
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return harnessplane.RunAsAccount{}, fmt.Errorf("resolving the agent's home directory: %w", err)
		}
		if !filepath.IsAbs(home) || isRootDir(home) {
			return harnessplane.RunAsAccount{}, fmt.Errorf("the agent's home directory %q cannot hold runner state", home)
		}
		return harnessplane.RunAsAccount{Home: home, UID: harnessplane.InheritUID, GID: harnessplane.InheritUID}, nil
	}
	if localuser.IsPrivileged() {
		account, err := EnsureRunnerAccount(requested)
		if err != nil {
			return harnessplane.RunAsAccount{}, err
		}
		return harnessplane.RunAsAccount{Home: account.Home, UID: account.UID, GID: account.GID}, nil
	}
	if requested != "" {
		current, err := user.Current()
		if err != nil {
			return harnessplane.RunAsAccount{}, fmt.Errorf("resolving the current account: %w", err)
		}
		if current.Username != requested {
			return harnessplane.RunAsAccount{}, fmt.Errorf(cannotSwitchMsg, requested, current.Username)
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return harnessplane.RunAsAccount{}, fmt.Errorf("resolving the agent's home directory: %w", err)
	}
	if !filepath.IsAbs(home) || isRootDir(home) {
		return harnessplane.RunAsAccount{}, fmt.Errorf("the agent's home directory %q cannot hold runner state", home)
	}
	return harnessplane.RunAsAccount{Home: home, UID: harnessplane.InheritUID, GID: harnessplane.InheritUID}, nil
}

// resolveRunnerAccount decides which local account runner children run as.
//
// A root agent hands the child a separate non-root account: the whole point is
// that a code-execution child does not inherit the agent's privileges. A
// non-root agent runs children as itself, and is not allowed to claim a
// different account — it could not become one anyway.
func (a *agent) resolveRunnerAccount() (harnessplane.RunAsAccount, error) {
	return resolveHostRunnerAccount(
		a.opts.RunnerUser,
		"--runner-user=%q but this agent runs as %q and cannot change user; run the agent as root to use a separate runner account",
	)
}

func isRootDir(path string) bool {
	cleaned := filepath.Clean(path)
	return filepath.Dir(cleaned) == cleaned
}

// startHarness starts the harness plane of a server's agent and returns it, or
// nil when this build or this host cannot supervise a harness.
//
// The plane is the single source of three things: the edge's
// status.harnesses, which harness runners the tunnel forwards to, and the
// bearer it injects on the way. Nothing else in the agent knows a runner
// exists.
func (a *agent) startHarness(ctx context.Context) *harnessplane.Manager {
	log := a.log.WithName("harness")
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		log.Info("No harnesses: supervising one is a Linux, macOS, and Windows feature", "os", runtime.GOOS)
		return nil
	}
	setting, err := harnessplane.ParseSetting(a.opts.Harness)
	if err != nil {
		log.Error(err, "No harnesses: --harness is not usable")
		return nil
	}
	account, err := a.resolveRunnerAccount()
	if err != nil {
		log.Error(err, "No harnesses: cannot resolve the account runners run as")
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		log.Error(err, "No harnesses: cannot resolve this executable")
		return nil
	}
	// Follow symlinks, so an upgrade that replaces the target is picked up on
	// the next child restart rather than re-execing a deleted inode.
	if resolved, rerr := filepath.EvalSymlinks(executable); rerr == nil {
		executable = resolved
	}
	// The state directory is the agent's own. It is made absolute, since the
	// runners start in their own directories, and resolved once, so the
	// writes under it, which refuse a symlink on the way, are not refused for
	// one the operator chose (macOS's /tmp and /var are).
	stateDir, err := filepath.Abs(a.opts.StateDir)
	if err == nil {
		err = os.MkdirAll(stateDir, 0o700)
	}
	if err != nil {
		log.Error(err, "No harnesses: cannot use the state directory", "path", a.opts.StateDir)
		return nil
	}
	if resolved, err := filepath.EvalSymlinks(stateDir); err == nil {
		stateDir = resolved
	}
	// Named after the whole of what the edge is, like the agent's SSH key, so
	// the agents of two edges on one machine never share a runner.
	edge := fmt.Sprintf("%s.%s.%s", a.credential.ClusterID, a.credential.Resource, a.credential.Name)
	stateRoot := filepath.Join(account.Home, ".railgrid", "runner", edge)
	if account.Inherited() {
		// The agent runs them as itself: its own state directory is theirs.
		stateRoot = filepath.Join(stateDir, "runners", edge)
	}
	edges, err := dynamic.NewForConfig(a.restConfig())
	if err != nil {
		log.Error(err, "No harnesses: cannot build a client for the edge")
		return nil
	}
	manager, err := harnessplane.NewManager(edges, harnessplane.Options{
		EdgeName:   a.credential.Name,
		EdgeGVR:    schema.GroupVersionResource{Group: agentapi.Group, Version: agentapi.Version, Resource: a.credential.Resource},
		Executable: executable,
		Account:    account,
		StateRoot:  stateRoot,
		HubCA:      a.credential.CACertData,
		CachePath:  harnessplane.CachePath(stateDir, edge),
		Seed:       setting,
	})
	if err != nil {
		log.Error(err, "No harnesses: cannot build the harness plane")
		return nil
	}
	a.harnessStopped = make(chan struct{})
	go func() {
		defer close(a.harnessStopped)
		if err := manager.Run(ctx); err != nil {
			log.Error(err, "The harness plane failed")
		}
	}()
	return manager
}

// restConfig is the edge's workspace in kcp, as the edge's identity.
//
// --insecure-skip-tls-verify wins over the credential's CA, as it does for
// the tunnel: client-go refuses a config that names both.
func (a *agent) restConfig() *rest.Config {
	tlsConfig := rest.TLSClientConfig{CAData: a.credential.CACertData}
	if a.opts.InsecureSkipTLSVerify {
		tlsConfig = rest.TLSClientConfig{Insecure: true}
	}
	return &rest.Config{
		Host:            a.credential.HubURL + "/clusters/" + a.credential.ClusterID,
		BearerToken:     a.credential.Token,
		TLSClientConfig: tlsConfig,
	}
}

// runners is the harness plane as the tunnel sees it: which harnesses have a
// running runner, where, and the bearer it expects.
type runners interface {
	Runner(name string) (port int, token string, ok bool)
}

// harnessHandler forwards /harness/{harness}/{path} to that harness's runner
// on loopback, as {path}, with the runner's bearer. Whatever the request says
// about its caller stays behind: the add-on has decided the caller may use the
// verb, and the runner knows only its own bearer, which never leaves this
// machine.
//
// Event streams are flushed as they come, and an upgrade is carried through.
func harnessHandler(source runners) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, harnessPath), "/")
		port, token, ok := source.Runner(name)
		if !ok {
			http.Error(w, fmt.Sprintf("harness %q is not running on this edge", name), http.StatusServiceUnavailable)
			return
		}
		proxy := &httputil.ReverseProxy{
			Rewrite: func(out *httputil.ProxyRequest) {
				out.Out.URL.Scheme = "http"
				out.Out.URL.Host = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
				out.Out.URL.Path, out.Out.URL.RawPath = "/"+rest, ""
				out.Out.Host = ""
				for header := range out.Out.Header {
					if strings.HasPrefix(header, "Impersonate-") || strings.HasPrefix(header, "X-Remote-") {
						out.Out.Header.Del(header)
					}
				}
				out.Out.Header.Set("Authorization", "Bearer "+token)
			},
			FlushInterval: -1,
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				klog.Background().WithName("agent").Error(err, "Could not reach the runner", "harness", name, "port", port)
				http.Error(w, "the edge's agent could not reach the runner", http.StatusBadGateway)
			},
		}
		proxy.ServeHTTP(w, r)
	})
}
