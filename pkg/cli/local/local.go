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

// Package local is `railgrid local`: a whole railgrid on this computer, in a
// kind cluster, made the same way an administrator makes one in production,
// with railgrid-operator.
//
// `railgrid local up` does, in order:
//
//  1. Checks the computer: the tools it drives, that the container runtime
//     runs and has enough memory, that the public names resolve
//     (preflight.go). It makes the local certificate authority and offers to
//     add it to the computer's trust store (trust.go).
//  2. Creates the kind cluster, or starts it when it was stopped (cluster.go).
//  3. Installs, at the same time, what the operator expects an administrator
//     to bring (gateway.go: Gateway API, Envoy Gateway, a Gateway with a
//     certificate of the local CA, cluster DNS for the public names) and the
//     operator itself (operator.go). Gateway API goes first: the operator looks
//     for its kinds when it starts.
//  4. Applies one Platform and its add-ons (platform.go, studio.go).
//  5. Waits until the operator reports all of it Ready (output.go).
//
// Each step is safe to run again: running `up` a second time continues where a
// failed or interrupted run stopped.
package local

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/spf13/cobra"
)

const (
	defaultCluster = "railgrid-local"
	// defaultPort is the one host port, the Gateway's. It is a NodePort too,
	// so it is one of nodePortMin-nodePortMax; 31443 is the operator e2e's.
	defaultPort = 30443
	nodePortMin = 30000
	nodePortMax = 32767
	// defaultChart is the operator chart a release publishes.
	defaultChart = "oci://ghcr.io/railgrid/charts/railgrid-operator"
	// imageRegistry is where the release's images are, and the name
	// `make docker-build-*` tags them by.
	imageRegistry = "ghcr.io/railgrid"
	// releasesURL answers the latest release of railgrid.
	releasesURL = "https://api.github.com/repos/railgrid/railgrid/releases/latest"

	operatorNamespace = "railgrid-system"
	// fieldManager is who railgrid local applies objects as.
	fieldManager = "railgrid-local"

	// The public names. sslip.io answers 127.0.0.1 for each, and for every
	// name below the apps domain.
	// localDomain is what every public name is under, and the one domain
	// the local CA may sign for.
	localDomain = "127.0.0.1.sslip.io"
	consoleHost = "railgrid.127.0.0.1.sslip.io"
	apiHost     = "api.127.0.0.1.sslip.io"
	appsDomain  = "apps.127.0.0.1.sslip.io"

	// gatewayCertDir is the directory of the state directory that keeps
	// the Gateway's serving certificate.
	gatewayCertDir = "gateway"
	// caDirName is the directory of the root that keeps the local CA,
	// shared by every local railgrid of the computer.
	caDirName = "ca"
)

// How long the steps wait for what they install. defaultTimeout is the last
// step's, which --timeout changes: the operator making the Platform.
const (
	clusterCreateTimeout = 2 * time.Minute
	installTimeout       = 5 * time.Minute
	coreDNSTimeout       = 2 * time.Minute
	requestTimeout       = 10 * time.Second
	defaultTimeout       = 20 * time.Minute
	pollInterval         = 2 * time.Second
)

// defaultAddons are the add-ons of the catalog the hub carries, and
// Worksuite (customAddons), the tool most of the work is done in.
var defaultAddons = []string{"edges", "code", "infrastructure", "ai", "agents", "worksuite"}

// environment is one local railgrid: its kind cluster and its state
// directory, ~/.railgrid/local/<cluster>.
type environment struct {
	runner
	ui *ui

	cluster string
	// rt is the container runtime's command: docker or podman.
	rt string
	// state keeps the cluster's kubeconfig, its Gateway certificate,
	// settings.json and up.log; caDir the CA, shared by every local railgrid
	// and kept by local down.
	state, caDir string

	settings
	host, apiHost, appsDomain string
	upOptions

	// fresh says this run made the cluster: what it installs after that
	// is installed, and on a cluster that was there, updated.
	fresh bool
}

// upOptions are the flags of local up that are not kept in settings.
type upOptions struct {
	chart      string
	loadImages bool
	timeout    time.Duration
	// portSet says --port was given: a port in use is then an error, not a
	// reason to pick another.
	portSet bool
	// yes answers yes to every question: trusting the CA.
	yes     bool
	noOpen  bool
	timings bool
}

// settings are what local up was run with, kept for status, stop and start.
type settings struct {
	Port    int      `json:"port"`
	Version string   `json:"version"`
	Addons  []string `json:"addons"`
}

// clusterName is what --name accepts: a kind cluster's name, which is also a
// directory under ~/.railgrid/local. Anything else (an empty name, "..",
// a path) could make local down delete a directory it does not own.
var clusterName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,48}[a-z0-9])?$`)

func validateName(name string) error {
	if !clusterName.MatchString(name) || name == caDirName {
		return fmt.Errorf("--name %q is not a valid name: use lowercase letters, digits and dashes, like %s", name, defaultCluster)
	}
	return nil
}

// localRoot is ~/.railgrid/local.
func localRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding the home directory: %w", err)
	}
	return filepath.Join(home, ".railgrid", "local"), nil
}

func newEnvironment(out io.Writer, cluster string) (*environment, error) {
	if err := validateName(cluster); err != nil {
		return nil, err
	}
	root, err := localRoot()
	if err != nil {
		return nil, err
	}
	state := filepath.Join(root, cluster)
	if filepath.Dir(state) != root {
		return nil, fmt.Errorf("--name %q is not a valid name", cluster)
	}
	return &environment{
		runner:     runner{kubeconfig: filepath.Join(state, "kubeconfig")},
		ui:         newUI(out),
		cluster:    cluster,
		state:      state,
		caDir:      filepath.Join(root, caDirName),
		host:       consoleHost,
		apiHost:    apiHost,
		appsDomain: appsDomain,
	}, nil
}

func (e *environment) url() string    { return fmt.Sprintf("https://%s:%d", e.host, e.Port) }
func (e *environment) apiURL() string { return fmt.Sprintf("https://%s:%d", e.apiHost, e.Port) }

// node is the name of the kind cluster's one node, a container of the
// container runtime.
func (e *environment) node() string { return e.cluster + "-control-plane" }

func (e *environment) gatewayCertDir() string { return filepath.Join(e.state, gatewayCertDir) }

// NewCommand is `railgrid local`.
func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "local",
		Short: "Run Railgrid on this computer",
		Long: `Run Railgrid on this computer, for trying it out or developing for it.

  railgrid local up        start it (the first time takes 10 to 15 minutes)
  railgrid local status    show whether it is running and where to open it
  railgrid local stop      stop it to free memory; everything is kept
  railgrid local start     start it again after stop or a restart
  railgrid local trust     let this computer's browsers trust it
  railgrid local down      delete it and everything in it

It needs Docker (or another container runtime: OrbStack, Colima, Rancher
Desktop, Podman) and the kind, kubectl and helm commands. ` + "`railgrid local up`" + `
checks for each and says how to install what is missing.

Railgrid runs in a kind cluster, a Kubernetes cluster inside one container,
made by railgrid-operator the way an administrator makes one in production.
Signing in asks for no password: it is reachable from this computer only.
Nothing changes ~/.kube/config: the cluster's kubeconfig is kept in
~/.railgrid/local/<name>/kubeconfig.`,
	}
	cmd.AddCommand(newUpCommand(), newStatusCommand(), newStopCommand(), newStartCommand(),
		newTrustCommand(), newUntrustCommand(), newDownCommand())
	return cmd
}
