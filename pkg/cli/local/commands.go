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

package local

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/railgrid/railgrid/pkg/version"
)

func nameFlag(cmd *cobra.Command, name *string) {
	cmd.Flags().StringVar(name, "name", defaultCluster, "which local railgrid: the name of its kind cluster")
}

func newUpCommand() *cobra.Command {
	var (
		cluster string
		opts    upOptions
		s       settings
		verbose bool
	)
	cmd := &cobra.Command{
		Use:   "up",
		Short: "Start Railgrid on this computer, or update it",
		Long: `Start Railgrid on this computer, or update it, and wait until it is ready.

The first time takes 10 to 15 minutes, most of it downloading. Running it again
is safe: it continues where a stopped or failed run ended, and applies what
changed.

It runs the Railgrid release this command is. A development build of the
command runs the latest release, unless --version says which. To run what you
built from a checkout instead: make local-up.

The add-ons are those of --addons: edges, code, infrastructure, ai and agents
of the release, and worksuite (Documents, Sheets, Slides), which has releases of
its own. An add-on left out of --addons on a later run is removed.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			e, err := newEnvironment(cmd.OutOrStdout(), cluster)
			if err != nil {
				return err
			}
			e.settings, e.upOptions = s, opts
			e.portSet = cmd.Flags().Changed("port")
			if verbose {
				e.verbose = os.Stderr
				e.ui.tty = false
			}
			if e.Port < nodePortMin || e.Port > nodePortMax {
				return fmt.Errorf("--port must be between %d and %d", nodePortMin, nodePortMax)
			}
			if err := checkAddons(e.Addons); err != nil {
				return err
			}
			if err := e.chooseVersion(ctx); err != nil {
				return err
			}
			e.ui.printf("Railgrid %s on this computer (kind cluster %s)\n\n", e.Version, e.cluster)
			return e.failed(ctx, e.up(ctx), "railgrid local up"+nameArg(cluster))
		},
	}
	nameFlag(cmd, &cluster)
	cmd.Flags().IntVar(&s.Port, "port", defaultPort, fmt.Sprintf("the port Railgrid is opened on, %d-%d (without it: %d, or the next free one)", nodePortMin, nodePortMax, defaultPort))
	cmd.Flags().StringVar(&s.Version, "version", "", "the Railgrid release to run (default: this command's version)")
	cmd.Flags().StringSliceVar(&s.Addons, "addons", defaultAddons, "the add-ons to install")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", defaultTimeout, "how long to wait for Railgrid to be ready (0: do not wait)")
	cmd.Flags().BoolVarP(&opts.yes, "yes", "y", false, "answer yes to every question: trust the local certificate without asking")
	cmd.Flags().BoolVar(&opts.noOpen, "no-open", false, "do not open the browser when Railgrid is ready")
	cmd.Flags().BoolVar(&verbose, "verbose", false, "show everything the commands it runs write")
	cmd.Flags().BoolVar(&opts.timings, "timings", false, "say how long each step took")
	// For developing railgrid: make local-up passes them.
	cmd.Flags().StringVar(&opts.chart, "chart", defaultChart, "the operator chart: an OCI reference, or a directory of a checkout")
	cmd.Flags().BoolVar(&opts.loadImages, "load-images", false, "load the images the container runtime has under --version into the cluster instead of pulling them")
	_ = cmd.Flags().MarkHidden("chart")
	_ = cmd.Flags().MarkHidden("load-images")
	return cmd
}

// nameArg is --name as the commands a message suggests carry it.
func nameArg(cluster string) string {
	if cluster == defaultCluster {
		return ""
	}
	return " --name " + cluster
}

// chooseVersion settles --version: this command's own when it is a release;
// for a development build, the latest release.
func (e *environment) chooseVersion(ctx context.Context) error {
	if e.Version != "" {
		return nil
	}
	if releaseVersion(version.Version) {
		e.Version = version.Version
		return nil
	}
	latest, err := latestRelease(ctx, releasesURL)
	if err != nil {
		return fmt.Errorf("this railgrid command is a development build (%s), and the latest release could not be looked up (%v): "+
			"pass --version <release>, or build the images from this checkout and run `make local-up`", version.Version, err)
	}
	e.ui.printf("This railgrid command is a development build (%s): running the latest release.\n", version.Version)
	e.Version = latest
	return nil
}

func newStatusCommand() *cobra.Command {
	var cluster string
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show whether Railgrid runs on this computer, and where to open it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			e, err := newEnvironment(cmd.OutOrStdout(), cluster)
			if err != nil {
				return err
			}
			if err := e.loadSettings(); err != nil {
				return err
			}
			if err := e.checkCluster(ctx, "kind", "kubectl"); err != nil {
				return err
			}
			running, err := e.nodeRunning(ctx)
			if err != nil {
				return err
			}
			e.ui.printf("Railgrid %s on this computer (kind cluster %s)\n\n", e.Version, e.cluster)
			if !running {
				e.ui.printf("It is stopped. Start it: railgrid local start%s\n", nameArg(cluster))
				return nil
			}
			objects, err := e.objects(ctx)
			if err != nil {
				return fmt.Errorf("the cluster does not answer yet (it may be starting; try again in a minute): %w", err)
			}
			rs := append(rows(objects, e.Addons, e.needsRuntimeCluster()), e.consoleProbe()(ctx))
			writeRows(e.ui.out, rs)
			if allReady(rs) {
				e.printAccess("Railgrid is ready.", false)
			} else {
				e.printAccess("Railgrid is starting: still waiting for "+rowNames(notReady(rs))+".", false)
			}
			return nil
		},
	}
	nameFlag(cmd, &cluster)
	return cmd
}

// checkCluster checks what status, stop and start need: the runtime and the
// tools, and the cluster being there.
func (e *environment) checkCluster(ctx context.Context, tools ...string) error {
	rt, err := e.useRuntime()
	if err != nil {
		return err
	}
	if err := checkTools(lookPath, runtime.GOOS, tools...); err != nil {
		return err
	}
	if _, err := e.runtimeInfo(ctx, rt); err != nil {
		return err
	}
	exists, err := e.kindClusterExists(ctx)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("there is no kind cluster %s (it was deleted): run `railgrid local up%s` to make it again", e.cluster, nameArg(e.cluster))
	}
	return nil
}

func newStopCommand() *cobra.Command {
	var cluster string
	cmd := &cobra.Command{
		Use:   "stop",
		Short: "Stop Railgrid on this computer to free memory; everything is kept",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			e, err := newEnvironment(cmd.OutOrStdout(), cluster)
			if err != nil {
				return err
			}
			if err := e.loadSettings(); err != nil {
				return err
			}
			unlock, err := e.lock()
			if err != nil {
				return err
			}
			defer unlock()
			if err := e.checkCluster(ctx, "kind"); err != nil {
				return err
			}
			if _, err := e.run(ctx, nil, e.rt, "stop", e.node()); err != nil {
				return err
			}
			e.ui.printf("Railgrid is stopped. Everything is kept: `railgrid local start%s` starts it again.\n", nameArg(cluster))
			return nil
		},
	}
	nameFlag(cmd, &cluster)
	return cmd
}

func newStartCommand() *cobra.Command {
	var (
		cluster string
		opts    upOptions
	)
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start Railgrid on this computer again, after stop or a restart",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			e, err := newEnvironment(cmd.OutOrStdout(), cluster)
			if err != nil {
				return err
			}
			if err := e.loadSettings(); err != nil {
				return err
			}
			e.upOptions = opts
			return e.failed(ctx, e.start(ctx), "railgrid local start"+nameArg(cluster))
		},
	}
	nameFlag(cmd, &cluster)
	cmd.Flags().DurationVar(&opts.timeout, "timeout", defaultTimeout, "how long to wait for Railgrid to be ready")
	cmd.Flags().BoolVar(&opts.noOpen, "no-open", false, "do not open the browser when Railgrid is ready")
	return cmd
}

func (e *environment) start(ctx context.Context) error {
	unlock, err := e.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := e.checkCluster(ctx, "kind", "kubectl"); err != nil {
		return err
	}
	e.ui.printf("Railgrid %s on this computer (kind cluster %s)\n\n", e.Version, e.cluster)
	e.ui.steps = 2
	if err := e.ui.step("Starting the local cluster", func() error {
		if err := e.ensureCluster(ctx); err != nil {
			return err
		}
		return e.waitForAPI(ctx)
	}); err != nil {
		return err
	}
	start := time.Now()
	if err := e.waitReady(ctx, "Starting Railgrid"); err != nil {
		return err
	}
	e.finish(ctx, time.Since(start))
	return nil
}

func newTrustCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "trust",
		Short: "Let this computer's browsers trust your local Railgrid",
		Long: `Let this computer's browsers and the railgrid command trust your local
Railgrid, by adding its certificate authority (made on this computer, for
local Railgrids only) to the system's trusted certificates: the keychain on
macOS, the user's certificates on Windows, the system's and Chrome's and
Firefox's on Linux. Once is enough for every local Railgrid of this computer.

The system may ask for your password. ` + "`railgrid local untrust`" + ` undoes it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := newEnvironment(cmd.OutOrStdout(), defaultCluster)
			if err != nil {
				return err
			}
			if err := e.trust(cmd.Context()); err != nil {
				return err
			}
			if caTrusted(e.caDir) {
				e.ui.printf("This computer trusts your local Railgrid. Reload the browser tab if it showed a warning.\n")
			}
			return nil
		},
	}
	return cmd
}

func newUntrustCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "untrust",
		Short: "Remove your local Railgrid's certificate from this computer's trusted ones",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := newEnvironment(cmd.OutOrStdout(), defaultCluster)
			if err != nil {
				return err
			}
			e.untrust(cmd.Context())
			e.ui.printf("Removed. Browsers will warn about local Railgrids again until `railgrid local trust`.\n")
			return nil
		},
	}
}

func newDownCommand() *cobra.Command {
	var (
		cluster string
		purge   bool
		yes     bool
	)
	cmd := &cobra.Command{
		Use:   "down",
		Short: "Delete Railgrid from this computer, and everything in it",
		Long: `Delete Railgrid from this computer: its cluster, and everything in it
(workspaces, files, databases). It asks first; --yes does not.

The local certificate authority is kept, so the browser keeps trusting the next
local Railgrid. --purge deletes it too, and removes it from the trusted ones.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			e, err := newEnvironment(cmd.OutOrStdout(), cluster)
			if err != nil {
				return err
			}
			if !yes {
				if !e.ui.interactive {
					return fmt.Errorf("this deletes the local railgrid %s and everything in it: pass --yes to confirm", cluster)
				}
				if !e.ui.confirm(fmt.Sprintf("Delete your local Railgrid (%s) and everything in it?", cluster), false) {
					return fmt.Errorf("nothing was deleted")
				}
			}
			unlock, err := e.lock()
			if err != nil {
				return err
			}
			return e.down(ctx, unlock, purge)
		},
	}
	nameFlag(cmd, &cluster)
	cmd.Flags().BoolVar(&purge, "purge", false, "also delete the local certificate authority and remove it from this computer's trusted certificates")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask before deleting")
	return cmd
}

// down deletes the cluster and the state directory, and with purge the CA.
// unlock releases the lock in the state directory before it is deleted.
func (e *environment) down(ctx context.Context, unlock func(), purge bool) error {
	if _, err := e.useRuntime(); err != nil {
		unlock()
		return err
	}
	if err := checkTools(lookPath, runtime.GOOS, "kind"); err != nil {
		unlock()
		return err
	}
	exists, err := e.kindClusterExists(ctx)
	if err != nil {
		unlock()
		return err
	}
	if exists {
		e.ui.printf("Deleting the kind cluster %s...\n", e.cluster)
		// --kubeconfig: kind would otherwise remove the cluster from
		// ~/.kube/config, which railgrid local never touches.
		if _, err := e.run(ctx, nil, "kind", "delete", "cluster", "--name", e.cluster, "--kubeconfig", e.kubeconfig); err != nil {
			unlock()
			return err
		}
	}
	unlock()
	if err := os.RemoveAll(e.state); err != nil {
		return err
	}
	if !purge {
		e.ui.printf("Deleted. The local certificate is kept, so the browser trusts the next local Railgrid (--purge deletes it).\n")
		return nil
	}
	if e.ui.interactive {
		e.untrust(ctx)
	}
	if err := os.RemoveAll(e.caDir); err != nil {
		return err
	}
	e.ui.printf("Deleted, with the local certificate authority.\n")
	return nil
}
