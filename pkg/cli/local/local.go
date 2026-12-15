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
package local

import (
	"context"
	"encoding/base64"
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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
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

	// The keys of the managed Dex's local user Secret
	// (pkg/operator/platform/identity).
	dexUserEmailKey    = "email"
	dexUserPasswordKey = "password"
)

// defaultAddons are the add-ons of the catalog the hub carries.
var defaultAddons = []string{"edges", "code", "infrastructure", "ai", "agents"}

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

func (e *environment) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(e.out, "• "+format+"\n", args...)
}

func (e *environment) url() string    { return fmt.Sprintf("https://%s:%d", e.host, e.Port) }
func (e *environment) apiURL() string { return fmt.Sprintf("https://%s:%d", e.apiHost, e.Port) }

// NewCommand is `railgrid local`.
func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "local",
		Short: "Run a whole railgrid on a kind cluster of this machine",
		Long: `Run a whole railgrid on a kind cluster of this machine, made by
railgrid-operator: embedded kcp, Dex with a local user, Postgres, and the
add-ons, served by the one hub (agents in a pod of its own), behind a
Gateway on 127.0.0.1.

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
			return e.up(cmd.Context())
		},
	}
	cmd.Flags().StringVar(&cluster, "name", defaultCluster, "the kind cluster's name")
	cmd.Flags().IntVar(&opts.Port, "port", defaultPort, "the host port of 127.0.0.1 railgrid is reached on (30000-32767)")
	cmd.Flags().StringVar(&opts.Version, "version", "", "the railgrid release to run, the images' tag (default: this command's version)")
	cmd.Flags().StringSliceVar(&opts.Addons, "addons", defaultAddons, "the add-ons of the catalog to install")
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
			out, err := e.kubectl(cmd.Context(), nil, "-n", platformNamespace, "get",
				"platforms.operator.railgrid.ai,runtimeclusters.operator.railgrid.ai,platformaddons.operator.railgrid.ai", "-o", "wide")
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(e.out, "%s\n", out)
			e.printAccess(cmd.Context())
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
				e.logf("deleting kind cluster %s", cluster)
				if _, err := e.run(cmd.Context(), nil, "kind", "delete", "cluster", "--name", cluster); err != nil {
					return err
				}
			}
			if err := os.RemoveAll(e.state); err != nil {
				return err
			}
			if purge {
				if err := os.RemoveAll(e.caDir); err != nil {
					return err
				}
				e.logf("deleted the local CA; remove it from the trust store you added it to (%s)", "railgrid local CA")
			}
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
	// The port, and so the URLs, are the cluster's: kind maps one port at
	// creation. Running up again keeps the one it was made with.
	if previous, err := readSettings(e.state); err == nil && previous.Port != 0 && previous.Port != e.Port {
		if exists, _ := e.kindClusterExists(ctx); exists {
			e.logf("keeping port %d, the one kind cluster %s was made with", previous.Port, e.cluster)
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
	manifests, err := e.platformManifests()
	if err != nil {
		return err
	}
	e.logf("applying Platform %s/%s (%s) with add-ons %s", platformNamespace, platformName, e.Version, strings.Join(e.Addons, ", "))
	if err := e.apply(ctx, manifests); err != nil {
		return err
	}
	if e.wait > 0 {
		if err := e.waitReady(ctx); err != nil {
			return err
		}
	}
	e.printAccess(ctx)
	return nil
}

// images are the images of the release the Platform runs: the operator's,
// the hub's, Dex's, and each add-on's, whose init the operator runs from it
// even when the hub serves the add-on.
func (e *environment) images() []string {
	names := append([]string{"operator", resources.ComponentHub, resources.ComponentDex}, e.Addons...)
	images := make([]string, 0, len(names))
	for _, name := range names {
		images = append(images, imageRegistry+"/railgrid-"+name+":"+e.Version)
	}
	return images
}

func (e *environment) loadLocalImages(ctx context.Context) error {
	for _, image := range e.images() {
		e.logf("loading %s", image)
		if _, err := e.run(ctx, nil, "kind", "load", "docker-image", "--name", e.cluster, image); err != nil {
			return fmt.Errorf("%w (build it first: make docker-build-<name> VERSION=%s)", err, e.Version)
		}
	}
	return nil
}

func (e *environment) installOperator(ctx context.Context) error {
	e.logf("installing railgrid-operator from %s", e.chart)
	args := []string{"upgrade", "--install", "railgrid-operator", e.chart,
		"--namespace", operatorNamespace, "--create-namespace",
		"--set", "image.tag=" + e.Version, "--wait", "--timeout", "5m"}
	if strings.HasPrefix(e.chart, "oci://") {
		args = append(args, "--version", strings.TrimPrefix(e.Version, "v"))
	}
	_, err := e.helm(ctx, args...)
	return err
}

func (e *environment) waitReady(ctx context.Context) error {
	deadline := time.Now().Add(e.wait)
	timeout := func() string { return fmt.Sprintf("--timeout=%ds", max(1, int(time.Until(deadline).Seconds()))) }
	e.logf("waiting up to %s for Platform %s to be Ready", e.wait, platformName)
	if _, err := e.kubectl(ctx, nil, "-n", platformNamespace, "wait", "platforms.operator.railgrid.ai/"+platformName,
		"--for=condition="+operatorv1alpha1.ConditionReady, timeout()); err != nil {
		return fmt.Errorf("the Platform is not Ready (see `railgrid local status`): %w", err)
	}
	if len(e.Addons) == 0 {
		return nil
	}
	e.logf("waiting for the add-ons to be Ready")
	if _, err := e.kubectl(ctx, nil, "-n", platformNamespace, "wait", "platformaddons.operator.railgrid.ai", "--all",
		"--for=condition="+operatorv1alpha1.ConditionReady, timeout()); err != nil {
		return fmt.Errorf("not every add-on is Ready (see `railgrid local status`): %w", err)
	}
	return nil
}

// printAccess says where railgrid is and how to sign in to it.
func (e *environment) printAccess(ctx context.Context) {
	ca := filepath.Join(e.caDir, caCertFile)
	_, _ = fmt.Fprintf(e.out, "\nrailgrid is at %s\n", e.url())
	platform := &operatorv1alpha1.Platform{ObjectMeta: metav1.ObjectMeta{Namespace: platformNamespace, Name: platformName}}
	if email, password, err := e.localUser(ctx, resources.DexLocalUserSecretName(platform)); err == nil {
		_, _ = fmt.Fprintf(e.out, "  sign in as %s, password %s\n", email, password)
	}
	_, _ = fmt.Fprintf(e.out, "\nIts certificate is of a CA of this machine, %s. Trust it once:\n", ca)
	switch runtime.GOOS {
	case "darwin":
		_, _ = fmt.Fprintf(e.out, "  security add-trusted-cert -r trustRoot -k ~/Library/Keychains/login.keychain-db %s\n", ca)
	case "linux":
		_, _ = fmt.Fprintf(e.out, "  sudo cp %s /usr/local/share/ca-certificates/railgrid-local.crt && sudo update-ca-certificates\n", ca)
		_, _ = fmt.Fprintf(e.out, "  (Chrome and Firefox keep their own store: import it under their certificate settings)\n")
	default:
		_, _ = fmt.Fprintf(e.out, "  add it to the system's trusted root certificates\n")
	}
	_, _ = fmt.Fprintf(e.out, "\nThen:\n  railgrid login --server %s\n", e.apiURL())
	_, _ = fmt.Fprintf(e.out, "\nThe cluster itself: export KUBECONFIG=%s\n", e.kubeconfig)
}

func (e *environment) localUser(ctx context.Context, secret string) (email, password string, err error) {
	out, err := e.kubectl(ctx, nil, "-n", platformNamespace, "get", "secret", secret, "-o", "jsonpath={.data}")
	if err != nil {
		return "", "", err
	}
	var data map[string]string
	if err := json.Unmarshal(out, &data); err != nil {
		return "", "", err
	}
	decode := func(key string) (string, error) {
		v, err := base64.StdEncoding.DecodeString(data[key])
		if err == nil && len(v) == 0 {
			err = fmt.Errorf("the Secret %s has no %s", secret, key)
		}
		return string(v), err
	}
	if email, err = decode(dexUserEmailKey); err != nil {
		return "", "", err
	}
	if password, err = decode(dexUserPasswordKey); err != nil {
		return "", "", err
	}
	return email, password, nil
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
