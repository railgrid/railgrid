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

// Package install keeps an edge's agent running on a Linux server or a Mac:
// `railgrid-agent install` writes a systemd unit (Linux) or a launchd job
// (macOS) that runs the agent with the flags it was given, and `uninstall`
// removes it again. The credential goes into a file only the agent's account
// reads (--credential-file), never into the unit or the job, which other
// users can read, nor into the process's arguments.
//
// Who installs decides where:
//
//	Linux, root      a system unit, /etc/systemd/system/<unit>.service, started at boot
//	Linux, a user    a user unit, ~/.config/systemd/user/<unit>.service; at boot only with
//	                 `loginctl enable-linger`
//	macOS, a user    a LaunchAgent, ~/Library/LaunchAgents/<label>.plist, while the user is
//	                 logged in: the agent runs as that user, as its harnesses must
//	macOS, root      a LaunchDaemon, /Library/LaunchDaemons/<label>.plist, started at boot
//	                 and run as --worker-user, never as root
package install

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

// DefaultUnitName is the systemd unit of a Linux server's agent. It is not
// the edge's name: a host runs one agent, and fleet tooling restarts and
// reads the same unit on every host.
const DefaultUnitName = "railgrid-agent"

// Options is one installation.
type Options struct {
	// Credential is the edge's credential, encoded; Edge is it decoded.
	Credential string
	Edge       agentapi.Credential
	// Binary is the agent binary the service runs, an absolute path.
	Binary string
	// Args are the agent's own flags, passed on to the service as given.
	Args []string
	// UnitName names the systemd unit. Default: DefaultUnitName.
	UnitName string
	// WorkerUser is the account a LaunchDaemon runs the agent as; required
	// when root installs on a Mac.
	WorkerUser string
	// PlistPath overrides where the launchd job is written.
	PlistPath string
	// DryRun prints what would be written and run, and changes nothing.
	DryRun bool

	// The host: real ones by default, others in tests.
	GOOS string
	Root bool
	Home string
	UID  int
	Out  io.Writer
	Run  func(name string, args ...string) error
}

// UninstallOptions is one removal.
type UninstallOptions struct {
	// UnitName names the systemd unit. Default: DefaultUnitName.
	UnitName string
	// Edge names the launchd job (com.railgrid.agent.<edge>). Empty: the one
	// there is.
	Edge      string
	PlistPath string
	DryRun    bool

	GOOS string
	Root bool
	Home string
	UID  int
	Out  io.Writer
	Run  func(name string, args ...string) error
}

// Install writes and starts the service.
func Install(o Options) error {
	if o.Credential == "" || o.Edge.Name == "" {
		return fmt.Errorf("--credential is required: take it from the edge's page in the console")
	}
	if !agentapi.IsServer(o.Edge.Resource) {
		return fmt.Errorf("the credential is for a %s: a Kubernetes edge's agent runs in its cluster (the railgrid-edge-agent Helm chart), not as a service", o.Edge.Resource)
	}
	if !filepath.IsAbs(o.Binary) {
		return fmt.Errorf("the agent binary %q is not an absolute path", o.Binary)
	}
	host(&o.GOOS, &o.Root, &o.Home, &o.UID, &o.Out, &o.Run)
	if temporary(o.Binary) {
		say(o.Out, "Warning: the service runs %s, in a temporary directory; move railgrid-agent to /usr/local/bin and install from there.\n", o.Binary)
	}
	switch o.GOOS {
	case "linux":
		if o.Edge.Resource != agentapi.ResourceLinuxServers {
			return fmt.Errorf("the credential is for a %s, and this is Linux", o.Edge.Resource)
		}
		return installSystemd(o)
	case "darwin":
		if o.Edge.Resource != agentapi.ResourceMacOSServers {
			return fmt.Errorf("the credential is for a %s, and this is a Mac", o.Edge.Resource)
		}
		return installLaunchd(o)
	default:
		return fmt.Errorf("installing as a service is for Linux (systemd) and macOS (launchd), not %s; run railgrid-agent in the foreground", o.GOOS)
	}
}

// Uninstall stops and removes the service.
func Uninstall(o UninstallOptions) error {
	host(&o.GOOS, &o.Root, &o.Home, &o.UID, &o.Out, &o.Run)
	switch o.GOOS {
	case "linux":
		return uninstallSystemd(o)
	case "darwin":
		return uninstallLaunchd(o)
	default:
		return fmt.Errorf("nothing is installed as a service on %s", o.GOOS)
	}
}

// host fills in the real host where a test gave none.
func host(goos *string, root *bool, home *string, uid *int, out *io.Writer, run *func(string, ...string) error) {
	if *goos == "" {
		*goos = runtimeGOOS
		*root = os.Geteuid() == 0
		*uid = os.Getuid()
	}
	if *home == "" {
		*home, _ = os.UserHomeDir()
	}
	if *out == nil {
		*out = os.Stdout
	}
	if *run == nil {
		*run = func(name string, args ...string) error {
			out, err := exec.Command(name, args...).CombinedOutput() //nolint:gosec // fixed commands, arguments this package builds
			if err != nil {
				return fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
			}
			return nil
		}
	}
}

// temporary says path is in a directory the system may clear: a service
// run from there stops starting one day.
func temporary(path string) bool {
	dirs := []string{"/tmp/", "/private/tmp/", "/var/tmp/", "/private/var/folders/", "/var/folders/"}
	if tmp, err := filepath.EvalSymlinks(os.TempDir()); err == nil {
		dirs = append(dirs, filepath.Clean(tmp)+string(filepath.Separator))
	}
	for _, dir := range dirs {
		if strings.HasPrefix(path, dir) {
			return true
		}
	}
	return false
}

// hasFlag says args already set the agent flag name.
func hasFlag(args []string, name string) bool {
	for _, a := range args {
		a = strings.TrimLeft(a, "-")
		if a == name || strings.HasPrefix(a, name+"=") {
			return true
		}
	}
	return false
}

// say tells the person installing; a terminal that cannot be written to is
// no reason to fail the install.
func say(out io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(out, format, args...)
}
