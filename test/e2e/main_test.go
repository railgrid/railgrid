//go:build e2e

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

// Package e2e runs the hub binary with an embedded kcp and drives it the way
// a tenant does: through kcp's address, with a bearer token, and nothing else.
// Run it with `make e2e`.
//
// One hub serves every test in the package. Tests do not share state beyond
// it: each signs in as its own users.
package e2e

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyclientset "github.com/railgrid/railgrid/pkg/client/clientset/versioned"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/identity"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace/vwtest"
)

const (
	// hubBinaryEnv names the hub binary under test.
	hubBinaryEnv     = "RAILGRID_HUB_BIN"
	defaultHubBinary = "../../bin/railgrid-hub"

	// eventually is how long something asynchronous may take: a workspace
	// becoming ready, a role binding taking effect, kcp finishing a delete.
	eventually = 3 * time.Minute
	poll       = 500 * time.Millisecond
)

var (
	workspacesGVR    = tenancyv1alpha1.SchemeGroupVersion.WithResource("workspaces")
	kcpWorkspacesGVR = schema.GroupVersionResource{Group: "tenancy.kcp.io", Version: "v1alpha1", Resource: "workspaces"}
)

// hub is the hub under test.
var hub struct {
	// url is kcp's address, the only one tenants use.
	url string
	// console is the hub's own address: the console, the sign-in, the MCP
	// endpoints and the billing webhook. url is kcp's API.
	console string
	// adminKubeconfig is kcp's own admin credential, for looking at what the
	// tenant-facing API does not show.
	adminKubeconfig string
	// addons is what kcp and the add-ons' servers know each other by: kcp
	// sends an add-on no credential, so it presents a client certificate,
	// and an add-on serves TLS to be presented one.
	addons *vwtest.Certificates
}

// The identities the hub knows, one static token each.
var tokens = []string{"e2e-alice", "e2e-bob", "e2e-carol", "e2e-dave"}

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	binary := os.Getenv(hubBinaryEnv)
	if binary == "" {
		binary = defaultHubBinary
	}
	binary, err := filepath.Abs(binary)
	if err == nil {
		_, err = os.Stat(binary)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: no hub binary (%v). Run `make e2e`, or build it and set %s.\n", err, hubBinaryEnv)
		return 1
	}

	dir, err := os.MkdirTemp("", "railgrid-e2e-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()

	// The log outlives the run when Prow (or the caller) names a place for it.
	logPath := filepath.Join(dir, "hub.log")
	if artifacts := os.Getenv("ARTIFACTS"); artifacts != "" {
		logPath = filepath.Join(artifacts, "hub.log")
	}
	logFile, err := os.Create(logPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	defer func() { _ = logFile.Close() }()

	ports, err := freePorts(6)
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	kcpPort, hubPort, webPort, metricsPort, etcdClient, etcdPeer := ports[0], ports[1], ports[2], ports[3], ports[4], ports[5]
	// Two addresses, as in production: kcp's API, and the hub's own for the
	// console, the sign-in and the MCP endpoints.
	hub.url = fmt.Sprintf("https://127.0.0.1:%d", kcpPort)
	hub.console = fmt.Sprintf("https://127.0.0.1:%d", webPort)
	hub.adminKubeconfig = filepath.Join(dir, "kcp", "admin.kubeconfig")
	if hub.addons, err = vwtest.Generate(dir); err != nil {
		fmt.Fprintln(os.Stderr, "e2e: the add-ons' certificates:", err)
		return 1
	}

	args := []string{
		"--embedded-kcp",
		"--kcp-root-dir=" + filepath.Join(dir, "kcp"),
		"--data-dir=" + filepath.Join(dir, "data"),
		fmt.Sprintf("--listen-addr=127.0.0.1:%d", hubPort),
		fmt.Sprintf("--web-listen-addr=127.0.0.1:%d", webPort),
		fmt.Sprintf("--metrics-listen-addr=127.0.0.1:%d", metricsPort),
		fmt.Sprintf("--kcp-secure-port=%d", kcpPort),
		fmt.Sprintf("--kcp-etcd-client-port=%d", etcdClient),
		fmt.Sprintf("--kcp-etcd-peer-port=%d", etcdPeer),
		"--external-url=" + hub.console,
		"--api-url=" + hub.url,
		"--kcp-addon-client-cert-file=" + hub.addons.ClientCertFile,
		"--kcp-addon-client-key-file=" + hub.addons.ClientKeyFile,
		"--kcp-addon-ca-file=" + hub.addons.CAFile,
		"--core-addons=" + edgesAddon + "," + codeAddon + "," + infrastructureAddon + "," + aiAddon + "," + appsAddon + "," + agentsAddon,
		// The tests share the hub and a handful of accounts, and most make an
		// organization of their own: far more than a person's free ones, and
		// more than the default overall cap too.
		"--default-orgs-per-user=1000",
		"--free-orgs-per-user=1000",
		"--dev-mode",
		"-v=2",
	}
	for _, token := range tokens {
		args = append(args, "--static-auth-token="+token)
	}
	args = append(args, "--static-auth-token="+managerToken, "--management-users="+identity.NewStaticToken(managerToken).RBACIdentity)
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "e2e: starting the hub:", err)
		return 1
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
		}
	}()

	code := 1
	if err := waitForHub(fmt.Sprintf("https://127.0.0.1:%d/readyz", hubPort), exited); err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
	} else {
		code = m.Run()
	}
	if code != 0 {
		fmt.Fprintf(os.Stderr, "\ne2e: the end of the hub log (%s):\n%s\n", logPath, tail(logPath, 40))
	}
	return code
}

// hubURL is where path is served: on the hub's own address when the hub
// serves it there (the sign-in, the app sign-in, the MCP endpoints, the
// billing webhook), on kcp's otherwise. The console itself is hub.console.
func hubURL(path string) string {
	for _, prefix := range []string{"/services/authentication", "/services/mcp", "/services/billing", "/auth/apps"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return hub.console + path
		}
	}
	return hub.url + path
}

// freePorts asks the kernel for n ports nobody is listening on.
func freePorts(n int) ([]int, error) {
	ports := make([]int, 0, n)
	for len(ports) < n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		// Held until all are chosen, so the same port is not handed out twice.
		defer func() { _ = l.Close() }()
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	return ports, nil
}

// addonURL is where kcp reaches an add-on's server listening on port.
func addonURL(port int) string { return fmt.Sprintf("https://127.0.0.1:%d", port) }

// addonServing is the environment the server of the add-on name serves kcp
// with: its serving certificate, and the CA of the client certificate kcp
// presents.
func addonServing(name string) []string {
	prefix := "RAILGRID_" + strings.ToUpper(name)
	return []string{
		prefix + "_TLS_CERT_FILE=" + hub.addons.ServingCertFile,
		prefix + "_TLS_KEY_FILE=" + hub.addons.ServingKeyFile,
		prefix + "_KCP_CLIENT_CA_FILE=" + hub.addons.CAFile,
	}
}

var insecureHTTP = &http.Client{
	Timeout:   30 * time.Second,
	Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, //nolint:gosec // the hub under test serves a self-signed certificate
}

// waitForHub returns once the hub reports ready and a sign-in goes through
// kcp to it.
func waitForHub(readyz string, exited <-chan error) error {
	deadline := time.Now().Add(eventually)
	var last string
	for time.Now().Before(deadline) {
		select {
		case err := <-exited:
			return fmt.Errorf("the hub exited while starting: %v", err)
		default:
		}
		if resp, err := insecureHTTP.Get(readyz); err != nil {
			last = err.Error()
		} else {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			last = fmt.Sprintf("readyz: %d %s", resp.StatusCode, strings.TrimSpace(string(body)))
			if resp.StatusCode == http.StatusOK {
				err := signIn(tokens[0])
				if err == nil {
					signedIn.Store(tokens[0], true)
					return nil
				}
				last = err.Error()
			}
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("the hub was not ready after %s: %s", eventually, last)
}

// signIn is the static-token login. It is what creates the account behind a
// token: an identity is not signed up by using the API.
func signIn(token string) error {
	resp, err := insecureHTTP.Post(hub.console+"/services/authentication/token-login", "application/json",
		bytes.NewBufferString(fmt.Sprintf(`{"token":%q}`, token)))
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("token login: %d %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func tail(path string, lines int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	all := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	// kcp logs whole patches on one line.
	for i, line := range all {
		if len(line) > 300 {
			all[i] = line[:300] + "…"
		}
	}
	return strings.Join(all, "\n")
}

// caller is one signed-in person.
type caller struct {
	token string
	// name is their User's name.
	name string
}

// signedIn is the tokens that already have an account. Sign-in is rate
// limited, so each token signs in once, not once per test.
var signedIn sync.Map

// as returns the account behind token, signing it in first if nobody has.
func as(t *testing.T, token string) *caller {
	t.Helper()
	if _, done := signedIn.Load(token); !done {
		if err := signIn(token); err != nil {
			t.Fatalf("signing in %s: %v", token, err)
		}
		signedIn.Store(token, true)
	}
	c := &caller{token: token}
	me, err := c.tenancy(t, "").Users().Get(t.Context(), "me", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("%s reading their own account: %v", token, err)
	}
	c.name = me.Name
	return c
}

func (c *caller) config(path string) *rest.Config {
	return &rest.Config{
		Host:            hub.url + path,
		BearerToken:     c.token,
		TLSClientConfig: rest.TLSClientConfig{Insecure: true},
		Timeout:         2 * time.Minute,
	}
}

func tenancyPath(scope string) string {
	if scope == "" {
		return "/services/tenancy"
	}
	return "/services/tenancy/clusters/" + scope
}

// tenancy is the tenancy API at a scope: "" for organizations and users,
// "<organization>" for its workspaces and members, "<organization>:<workspace>"
// for that workspace's members.
func (c *caller) tenancy(t *testing.T, scope string) tenancyclient.TenantsV1alpha1Interface {
	t.Helper()
	client, err := tenancyclientset.NewForConfig(c.config(tenancyPath(scope)))
	if err != nil {
		t.Fatal(err)
	}
	return client.TenantsV1alpha1()
}

// workspaces is the workspaces of one organization. Workspace is served only
// by the virtual workspace and has no generated client.
// tokens is the Tokens of one workspace, "<organization>:<workspace>". Token
// is served only by the virtual workspace and has no generated client.
func (c *caller) tokens(t *testing.T, scope string) dynamic.ResourceInterface {
	t.Helper()
	client, err := dynamic.NewForConfig(c.config(tenancyPath(scope)))
	if err != nil {
		t.Fatal(err)
	}
	return client.Resource(tenancyv1alpha1.SchemeGroupVersion.WithResource("tokens"))
}

func (c *caller) workspaces(t *testing.T, org string) dynamic.ResourceInterface {
	t.Helper()
	client, err := dynamic.NewForConfig(c.config(tenancyPath(org)))
	if err != nil {
		t.Fatal(err)
	}
	return client.Resource(workspacesGVR)
}

// kube is the contents of a workspace: its kcp logical cluster.
func (c *caller) kube(t *testing.T, cluster string) kubernetes.Interface {
	t.Helper()
	client, err := kubernetes.NewForConfig(c.config("/clusters/" + cluster))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// canEnter reports whether kcp lets the caller into a workspace.
func (c *caller) canEnter(t *testing.T, cluster string) (bool, error) {
	t.Helper()
	_, err := c.kube(t, cluster).CoreV1().Namespaces().List(t.Context(), metav1.ListOptions{})
	if apierrors.IsForbidden(err) {
		return false, nil
	}
	return err == nil, err
}

// kcpAdmin is the workspace at path (or the logical cluster of that name) as
// kcp's admin sees it.
func kcpAdmin(t *testing.T, path string) dynamic.Interface {
	t.Helper()
	config, err := clientcmd.BuildConfigFromFlags("", hub.adminKubeconfig)
	if err != nil {
		t.Fatalf("loading kcp's admin kubeconfig: %v", err)
	}
	config.Host = hub.url + "/clusters/" + path
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// kcpWorkspaces is the kcp Workspaces in the workspace at path.
func kcpWorkspaces(t *testing.T, path string) dynamic.ResourceInterface {
	t.Helper()
	return kcpAdmin(t, path).Resource(kcpWorkspacesGVR)
}

// organizationWorkspaces is the kcp Workspaces that hold organizations.
func organizationWorkspaces(t *testing.T) dynamic.ResourceInterface {
	t.Helper()
	return kcpWorkspaces(t, "root:railgrid:tenants")
}

// wait polls until done reports true. A returned error is what is shown if it
// never does.
func wait(t *testing.T, what string, done func(ctx context.Context) (bool, error)) {
	t.Helper()
	deadline := time.Now().Add(eventually)
	var last error
	for {
		ok, err := done(t.Context())
		if ok {
			return
		}
		if err != nil {
			last = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not after %s (last error: %v)", what, eventually, last)
		}
		time.Sleep(poll)
	}
}
