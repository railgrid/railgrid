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

// Package local is `railgrid local`: a whole railgrid on a kind cluster of
// the laptop, made the way an administrator makes one, with
// railgrid-operator. The command brings what the operator treats as the
// administrator's (the cluster, a Gateway with a certificate of a local CA,
// DNS inside the cluster for the public names), installs the operator's
// chart, and applies a Platform with embedded kcp, the managed Dex and the
// managed Postgres, the cluster itself as the runtime cluster, and the
// add-ons, served by the hub (agents, which keeps files, in a pod of its own).
// Worksuite is installed too, as a custom add-on: it is not of the operator's
// catalog and has releases of its own, so its image is pinned here
// (worksuiteImage) and does not follow the railgrid version.
package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/railgrid/railgrid/pkg/operator/resources"
	"github.com/railgrid/railgrid/pkg/version"
)

const (
	defaultCluster = "railgrid-local"
	// defaultPort is the one host port, the Gateway's. It is a NodePort
	// too, so of 30000-32767; 31443 is the operator e2e's.
	defaultPort = 30443
	// defaultChart is the operator chart a release publishes.
	defaultChart = "oci://ghcr.io/railgrid/charts/railgrid-operator"
	// imageRegistry is where the release's images are, and the name
	// `make docker-build-*` tags them by.
	imageRegistry = "ghcr.io/railgrid"

	operatorNamespace = "railgrid-system"

	// The public names. sslip.io answers 127.0.0.1 for each, and for every
	// name below the apps domain.
	consoleHost = "railgrid.127.0.0.1.sslip.io"
	apiHost     = "api.127.0.0.1.sslip.io"
	appsDomain  = "apps.127.0.0.1.sslip.io"
)

// defaultAddons are the add-ons of the catalog the hub carries, and
// Worksuite (customAddons), the tool most of the work is done in.
var defaultAddons = []string{"edges", "code", "infrastructure", "ai", "agents", "worksuite"}

// environment is one local railgrid: its kind cluster and its state
// directory, ~/.railgrid/local/<cluster>.
type environment struct {
	runner
	out io.Writer

	cluster string
	// state keeps the cluster's kubeconfig, its Gateway certificate and
	// settings.json; caDir the CA, shared by every local railgrid and kept
	// by local down.
	state, caDir string

	settings
	host, apiHost, appsDomain string
	chart                     string
	loadImages                bool
	wait                      time.Duration

	// fresh says this run made the cluster: what it installs after that
	// is installed, and on a cluster that was there, updated.
	fresh bool
}

// settings are what local up was run with, kept for status.
type settings struct {
	Port    int      `json:"port"`
	Version string   `json:"version"`
	Addons  []string `json:"addons"`
}

func newEnvironment(out io.Writer, cluster string) (*environment, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("finding the home directory: %w", err)
	}
	root := filepath.Join(home, ".railgrid", "local")
	state := filepath.Join(root, cluster)
	return &environment{
		runner:     runner{kubeconfig: filepath.Join(state, "kubeconfig")},
		out:        out,
		cluster:    cluster,
		state:      state,
		caDir:      filepath.Join(root, "ca"),
		host:       consoleHost,
		apiHost:    apiHost,
		appsDomain: appsDomain,
	}, nil
}

// stepf writes one line of what the command is doing, under the name of the
// thing it does it to: the cluster, the gateway, the operator, the platform.
func (e *environment) stepf(thing, format string, args ...any) {
	_, _ = fmt.Fprintf(e.out, "  %-8s  %s\n", thing, fmt.Sprintf(format, args...))
}

// installing is the verb of a step that installs on a cluster made by this
// run what it updates on one that was there.
func (e *environment) installing() string {
	if e.fresh {
		return "installing"
	}
	return "updating"
}

// headline is the first line of up and of status: what runs, and where.
func (e *environment) headline() {
	_, _ = fmt.Fprintf(e.out, "railgrid %s on kind cluster %s\n\n", e.Version, e.cluster)
}

func (e *environment) url() string    { return fmt.Sprintf("https://%s:%d", e.host, e.Port) }
func (e *environment) apiURL() string { return fmt.Sprintf("https://%s:%d", e.apiHost, e.Port) }

// NewCommand is `railgrid local`.
func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "local",
		Short: "Run a whole railgrid on a kind cluster of this machine",
		Long: `Run a whole railgrid on a kind cluster of this machine, made by
railgrid-operator: embedded kcp, Dex that signs the browser in without
asking (as one fixed user, the platform's manager), Postgres, and the
add-ons, served by the one hub (agents in a pod of its own), behind a
Gateway on 127.0.0.1. Worksuite (Documents, Sheets, Slides) is installed with
them, in a pod of its own.

  railgrid local up        make or update it, and wait until it is Ready
  railgrid local status    where it is, how to sign in, what is not Ready
  railgrid local down      delete the cluster

It needs docker, kind, kubectl and helm. Nothing touches ~/.kube/config: the
cluster's kubeconfig is kept in ~/.railgrid/local/<name>/kubeconfig.`,
	}
	cmd.AddCommand(newUpCommand(), newStatusCommand(), newDownCommand())
	return cmd
}

func newUpCommand() *cobra.Command {
	var (
		cluster string
		opts    environment
	)
	cmd := &cobra.Command{
		Use:   "up",
		Short: "Make or update the local railgrid and wait until it is Ready",
		Long: `Make or update the local railgrid and wait until it is Ready.

By default it runs the release this command is: the operator chart and the
images are pulled from ghcr.io. To run what you built from a checkout instead,
build the images under one tag and load them into the cluster:

  make local-up                          does both, with the tag "local"
  railgrid local up --version local --load-images --chart deploy/charts/railgrid-operator

The add-ons are those of --addons: edges, code, infrastructure, ai and agents
of the release, and worksuite, which has releases of its own. Its image is
the one this command was built to run, whatever --version is, and is always
pulled from ghcr.io, with --load-images too. It requires agents.

Running it again applies what changed and waits again.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := newEnvironment(cmd.OutOrStdout(), cluster)
			if err != nil {
				return err
			}
			e.settings = opts.settings
			e.chart, e.loadImages, e.wait = opts.chart, opts.loadImages, opts.wait
			if e.Version == "" {
				if !releaseVersion(version.Version) {
					return fmt.Errorf("this railgrid is a development build (version %q): pass --version <release>, "+
						"or build the images and run `make local-up`", version.Version)
				}
				e.Version = version.Version
			}
			if e.Port < 30000 || e.Port > 32767 {
				return fmt.Errorf("--port %d is not a NodePort: pick one of 30000-32767", e.Port)
			}
			if err := checkAddons(e.Addons); err != nil {
				return err
			}
			return e.up(cmd.Context())
		},
	}
	cmd.Flags().StringVar(&cluster, "name", defaultCluster, "the kind cluster's name")
	cmd.Flags().IntVar(&opts.Port, "port", defaultPort, "the host port of 127.0.0.1 railgrid is reached on (30000-32767)")
	cmd.Flags().StringVar(&opts.Version, "version", "", "the railgrid release to run, the images' tag (default: this command's version)")
	cmd.Flags().StringSliceVar(&opts.Addons, "addons", defaultAddons, "the add-ons to install: those of the catalog, and worksuite")
	cmd.Flags().StringVar(&opts.chart, "chart", defaultChart, "the operator chart: an OCI reference, or a directory of a checkout")
	cmd.Flags().BoolVar(&opts.loadImages, "load-images", false, "load the images this machine's Docker has under --version into the cluster instead of pulling them")
	cmd.Flags().DurationVar(&opts.wait, "wait", 20*time.Minute, "how long to wait for the Platform and the add-ons to be Ready (0: do not wait)")
	return cmd
}

func newStatusCommand() *cobra.Command {
	var cluster string
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show where the local railgrid is, how to sign in, and what is not Ready",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := newEnvironment(cmd.OutOrStdout(), cluster)
			if err != nil {
				return err
			}
			if err := e.loadSettings(); err != nil {
				return err
			}
			exists, err := e.kindClusterExists(cmd.Context())
			if err != nil {
				return err
			}
			if !exists {
				return fmt.Errorf("there is no kind cluster %s: run `railgrid local up`", cluster)
			}
			objects, err := e.objects(cmd.Context())
			if err != nil {
				return err
			}
			rs := rows(objects, e.Addons, e.needsRuntimeCluster())
			e.headline()
			writeRows(e.out, rs)
			if allReady(rs) {
				e.printAccess("railgrid is ready")
			} else {
				e.printAccess("railgrid is not ready: waiting for " + rowNames(notReady(rs)))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&cluster, "name", defaultCluster, "the kind cluster's name")
	return cmd
}

func newDownCommand() *cobra.Command {
	var (
		cluster string
		purge   bool
	)
	cmd := &cobra.Command{
		Use:   "down",
		Short: "Delete the local railgrid's kind cluster and its state",
		Long: `Delete the local railgrid's kind cluster and its state. The local CA is
kept, so that a browser that trusts it keeps trusting the next local railgrid;
--purge deletes it too.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := newEnvironment(cmd.OutOrStdout(), cluster)
			if err != nil {
				return err
			}
			if err := checkTools(); err != nil {
				return err
			}
			exists, err := e.kindClusterExists(cmd.Context())
			if err != nil {
				return err
			}
			if exists {
				e.stepf("cluster", "deleting kind cluster %s", cluster)
				if _, err := e.run(cmd.Context(), nil, "kind", "delete", "cluster", "--name", cluster); err != nil {
					return err
				}
			} else {
				e.stepf("cluster", "there is no kind cluster %s", cluster)
			}
			if _, err := os.Stat(e.state); err == nil {
				e.stepf("state", "deleting %s", e.state)
			}
			if err := os.RemoveAll(e.state); err != nil {
				return err
			}
			if _, err := os.Stat(e.caDir); err != nil {
				return nil //nolint:nilerr // no CA to keep or delete
			}
			if !purge {
				e.stepf("CA", "keeping %s, which browsers may already trust (--purge deletes it)", e.caDir)
				return nil
			}
			if err := os.RemoveAll(e.caDir); err != nil {
				return err
			}
			e.stepf("CA", "deleted %s; remove \"railgrid local CA\" from the trust store you added it to", e.caDir)
			return nil
		},
	}
	cmd.Flags().StringVar(&cluster, "name", defaultCluster, "the kind cluster's name")
	cmd.Flags().BoolVar(&purge, "purge", false, "delete the local CA too")
	return cmd
}

// releaseVersion says whether v names a release, whose images and chart are
// published: v<major>.<minor>.<patch>, maybe with a pre-release, and not a
// build of a commit after one (git describe's -<n>-g<sha>) or a dirty tree.
func releaseVersion(v string) bool {
	if !strings.HasPrefix(v, "v") || strings.Contains(v, "-dirty") {
		return false
	}
	parts := strings.Split(v, "-")
	if len(parts) >= 3 && strings.HasPrefix(parts[len(parts)-1], "g") {
		return false
	}
	return strings.Count(parts[0], ".") == 2
}

func (e *environment) up(ctx context.Context) error {
	if err := checkTools(); err != nil {
		return err
	}
	if err := os.MkdirAll(e.state, 0o700); err != nil {
		return err
	}
	e.headline()
	// The port, and so the URLs, are the cluster's: kind maps one port at
	// creation. Running up again keeps the one it was made with.
	if previous, err := readSettings(e.state); err == nil && previous.Port != 0 && previous.Port != e.Port {
		if exists, _ := e.kindClusterExists(ctx); exists {
			e.stepf("cluster", "keeping port %d, the one the cluster was made with, not %d", previous.Port, e.Port)
			e.Port = previous.Port
		}
	}
	if err := e.ensureCluster(ctx); err != nil {
		return err
	}
	if err := writeSettings(e.state, e.settings); err != nil {
		return err
	}
	if err := e.ensureGateway(ctx); err != nil {
		return err
	}
	if e.loadImages {
		if err := e.loadLocalImages(ctx); err != nil {
			return err
		}
	}
	if err := e.installOperator(ctx); err != nil {
		return err
	}
	if e.needsStudioTools() {
		e.stepf("studio", "running the shared web search and browser")
		if err := e.apply(ctx, []byte(studioManifests())); err != nil {
			return err
		}
	}
	manifests, err := e.platformManifests()
	if err != nil {
		return err
	}
	addons := "no add-ons"
	if len(e.Addons) > 0 {
		addons = "add-ons " + strings.Join(e.Addons, ", ")
	}
	e.stepf("platform", "applying with %s", addons)
	if err := e.apply(ctx, manifests); err != nil {
		return err
	}
	if e.wait <= 0 {
		e.printAccess("railgrid is starting: `railgrid local status` shows how far it is")
		return nil
	}
	_, _ = fmt.Fprintln(e.out)
	start := time.Now()
	if err := e.waitReady(ctx); err != nil {
		return err
	}
	e.printAccess(fmt.Sprintf("railgrid is ready (%s)", short(time.Since(start))))
	return nil
}

// images are the images of the release the Platform runs: the operator's,
// the hub's, Dex's, and each add-on's, whose init the operator runs from it
// even when the hub serves the add-on. A custom add-on's image is not one
// of them: it is of a release of its own, not built under --version, so
// --load-images has nothing to load and the cluster pulls it.
func (e *environment) images() []string {
	names := []string{"operator", resources.ComponentHub, resources.ComponentDex}
	for _, name := range e.Addons {
		if _, custom := customAddons[name]; !custom {
			names = append(names, name)
		}
	}
	images := make([]string, 0, len(names))
	for _, name := range names {
		images = append(images, imageRegistry+"/railgrid-"+name+":"+e.Version)
	}
	return images
}

func (e *environment) loadLocalImages(ctx context.Context) error {
	for _, image := range e.images() {
		e.stepf("images", "loading %s", image)
		if _, err := e.run(ctx, nil, "kind", "load", "docker-image", "--name", e.cluster, image); err != nil {
			return fmt.Errorf("%w (build it first: make docker-build-<name> VERSION=%s)", err, e.Version)
		}
	}
	return nil
}

func (e *environment) installOperator(ctx context.Context) error {
	// Which chart matters only when it is not the release's.
	from := ""
	if e.chart != defaultChart {
		from = " from " + e.chart
	}
	e.stepf("operator", "%s railgrid-operator%s", e.installing(), from)
	args := []string{"upgrade", "--install", "railgrid-operator", e.chart,
		"--namespace", operatorNamespace, "--create-namespace",
		"--set", "image.tag=" + e.Version, "--wait", "--timeout", "5m"}
	if strings.HasPrefix(e.chart, "oci://") {
		args = append(args, "--version", strings.TrimPrefix(e.Version, "v"))
	}
	_, err := e.helm(ctx, args...)
	return err
}

// pollInterval is how often waitReady reads the cluster.
const pollInterval = 2 * time.Second

// objects reads the Platform, its runtime cluster and its add-ons.
func (e *environment) objects(ctx context.Context) ([]object, error) {
	out, err := e.kubectl(ctx, nil, "-n", platformNamespace, "get", "--request-timeout=10s",
		"platforms.operator.railgrid.ai,runtimeclusters.operator.railgrid.ai,platformaddons.operator.railgrid.ai", "-o", "json")
	if err != nil {
		return nil, err
	}
	return parseObjects(out)
}

// waitReady waits until the Platform, the runtime cluster and the add-ons
// are Ready, showing how far each is. The operator is not given up on for
// what it reports on the way: an init Job that failed is run again, and
// only the time decides. When it runs out, what is still waited for is
// written with the operator's reason for each.
func (e *environment) waitReady(ctx context.Context) error {
	start := time.Now()
	p := newProgress(e.out, e.wait)
	rs := rows(nil, e.Addons, e.needsRuntimeCluster())
	for {
		// A read that fails (the API server restarting) keeps what was
		// read last on the screen, and is retried.
		objects, err := e.objects(ctx)
		if err == nil {
			rs = rows(objects, e.Addons, e.needsRuntimeCluster())
		}
		p.show(time.Since(start), rs)
		if err == nil && allReady(rs) {
			return nil
		}
		if time.Since(start) >= e.wait {
			writeNotReady(e.out, e.wait, rs, e.kubeconfig)
			if err != nil {
				return fmt.Errorf("railgrid is not ready (see `railgrid local status`): %w", err)
			}
			return fmt.Errorf("railgrid is not ready after %s: still waiting for %s (see `railgrid local status`)",
				short(e.wait), rowNames(notReady(rs)))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// printAccess writes, under a line that says how railgrid is, where it is
// and how to sign in to it.
func (e *environment) printAccess(state string) {
	_, _ = fmt.Fprintf(e.out, "\n%s\n\n", state)
	writeAccess(e.out, runtime.GOOS, access{
		console:    e.url(),
		api:        e.apiURL(),
		kubeconfig: e.kubeconfig,
		ca:         filepath.Join(e.caDir, caCertFile),
		trusted:    certificateTrusted(e.caDir, filepath.Join(e.state, "gateway"), e.host),
	})
}

const settingsFile = "settings.json"

func writeSettings(state string, s settings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(state, settingsFile), data, 0o600)
}

func readSettings(state string) (settings, error) {
	var s settings
	data, err := os.ReadFile(filepath.Join(state, settingsFile))
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(data, &s)
}

func (e *environment) loadSettings() error {
	s, err := readSettings(e.state)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("there is no local railgrid %s: run `railgrid local up`", e.cluster)
	} else if err != nil {
		return err
	}
	e.settings = s
	return nil
}
