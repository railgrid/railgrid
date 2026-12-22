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

package e2e

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

const (
	// cliBinaryEnv names the railgrid command line binary under test.
	cliBinaryEnv     = "RAILGRID_CLI_BIN"
	defaultCLIBinary = "../../bin/railgrid"

	// agentBinaryEnv names the edge agent binary under test.
	agentBinaryEnv     = "RAILGRID_AGENT_BIN"
	defaultAgentBinary = "../../bin/railgrid-agent"
)

var linuxServersGVR = schema.GroupVersionResource{Group: "edges.railgrid.ai", Version: "v1alpha1", Resource: "linuxservers"}

// startAgent runs the agent binary until the test ends, or until the
// returned stop is called.
func startAgent(t *testing.T, name string, args ...string) (stop func()) {
	t.Helper()
	return startAgentEnv(t, name, nil, args...)
}

// startAgentEnv is startAgent with env added to the agent's environment.
func startAgentEnv(t *testing.T, name string, env []string, args ...string) (stop func()) {
	t.Helper()
	binary := os.Getenv(agentBinaryEnv)
	if binary == "" {
		binary = defaultAgentBinary
	}
	binary, err := filepath.Abs(binary)
	if err == nil {
		_, err = os.Stat(binary)
	}
	if err != nil {
		t.Fatalf("no agent binary (%v). Run `make e2e`, or build it and set %s.", err, agentBinaryEnv)
	}
	logFile, err := os.CreateTemp(t.TempDir(), name+"-*.log")
	if err != nil {
		t.Fatal(err)
	}
	agent := exec.Command(binary, args...)
	agent.Env = append(os.Environ(), env...)
	agent.Stdout, agent.Stderr = logFile, logFile
	if err := agent.Start(); err != nil {
		t.Fatalf("starting the agent: %v", err)
	}
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		_ = agent.Process.Signal(syscall.SIGTERM)
		_ = agent.Wait()
	}
	t.Cleanup(func() {
		stop()
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("the end of agent %s's log:\n%s", name, tail(logFile.Name(), 30))
		}
	})
	return stop
}

// issuedCredential is an edge's agent credential: as the console copies it
// into the command, and decoded.
type issuedCredential struct {
	agentapi.Credential
	encoded string
}

// agentCredential reads an edge's agent credential through kcp as who, the
// way the console does. The server makes the edge's identity a moment after
// the edge, and answers 503 until then.
func agentCredential(t *testing.T, who *caller, cluster, resource, name string) issuedCredential {
	t.Helper()
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the hub under test serves a self-signed certificate
	path := "/clusters/" + cluster + "/apis/edges.railgrid.ai/v1alpha1/" + resource + "/" + name + "/agent-credential"
	var issued issuedCredential
	wait(t, "the agent credential of "+resource+"/"+name, func(ctx context.Context) (bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, hub.url+path, nil)
		if err != nil {
			return false, err
		}
		req.Header.Set("Authorization", "Bearer "+who.token)
		resp, err := insecure.Do(req)
		if err != nil {
			return false, err
		}
		defer resp.Body.Close() //nolint:errcheck
		if resp.StatusCode != http.StatusOK {
			return false, fmt.Errorf("GET %s: %d", path, resp.StatusCode)
		}
		var body agentapi.CredentialResponse
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			return false, err
		}
		decoded, err := agentapi.DecodeCredential(body.Credential)
		if err != nil {
			return false, err
		}
		issued = issuedCredential{Credential: decoded, encoded: body.Credential}
		return true, nil
	})
	return issued
}

// addonUIServedThroughKCP waits for the add-on's main.js to be readable the
// way the hub reads it for the console: GET on the ui resource of group, in
// the add-on's own workspace (which binds its export), as kcp's admin. The
// suite's hub has no console built in, so the console's path is covered by
// the portal's unit tests. It also checks that the add-on's server, at
// server, serves nothing outside what kcp forwards.
func addonUIServedThroughKCP(t *testing.T, addon, workspace, group, server string) {
	t.Helper()
	config, err := clientcmd.BuildConfigFromFlags("", hub.adminKubeconfig)
	if err != nil {
		t.Fatalf("loading kcp's admin kubeconfig: %v", err)
	}
	config.Host = hub.url + "/clusters/" + workspace
	transport, err := rest.TransportFor(config)
	if err != nil {
		t.Fatal(err)
	}
	asAdmin := &http.Client{Transport: transport}
	fetch := func(ctx context.Context, client *http.Client, url string) (int, string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return 0, "", err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close() //nolint:errcheck
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, string(body), nil
	}
	wait(t, "kcp to serve the "+addon+" add-on's pages from its workspace", func(ctx context.Context) (bool, error) {
		code, body, err := fetch(ctx, asAdmin, config.Host+"/apis/"+group+"/v1alpha1/ui/main.js")
		if err != nil {
			return false, err
		}
		return code == http.StatusOK && strings.Contains(body, "railgrid-addon-"+addon), fmt.Errorf("GET ui/main.js through kcp: %d (was the binary built with `make build-%s`?)", code, addon)
	})
	if code, _, err := fetch(t.Context(), insecureHTTP, server+"/ui/main.js"); err != nil || code != http.StatusForbidden {
		t.Fatalf("the add-on's server on /ui/main.js: %d %v, want 403: it serves only what kcp forwards", code, err)
	}
}

// getStatus is the status kcp answers who's GET of path with.
func getStatus(t *testing.T, who *caller, path string) int {
	t.Helper()
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the hub under test serves a self-signed certificate
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, hub.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+who.token)
	resp, err := insecure.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// edgeAgents connects two edges of owner's workspace with real agents and
// uses them the way their users do: kubectl through a Kubernetes cluster's
// edge, a command over SSH on a server's.
//
// The cluster behind the Kubernetes edge is kcp's own root workspace, with
// kcp's admin kubeconfig: it is an API server the agent can serve, and the
// suite needs no other. The machine behind the server edge is an SSH server
// in this process.
func edgeAgents(t *testing.T, owner, stranger *caller, cluster string) {
	ctx := t.Context()
	state := t.TempDir()
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the hub under test serves a self-signed certificate
	get := func(who *caller, path string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, hub.url+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+who.token)
		resp, err := insecure.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close() //nolint:errcheck
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return resp.StatusCode, string(body)
	}
	common := []string{"--state-dir", state, "--insecure-skip-tls-verify"}

	// --- A Kubernetes cluster ---
	kube := "/clusters/" + cluster + "/apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/demo/k8s"
	kubeCredential := agentCredential(t, owner, cluster, "kubernetesclusters", "demo")
	kubeArgs := append([]string{"--credential", kubeCredential.encoded, "--kubeconfig", hub.adminKubeconfig}, common...)
	stop := startAgent(t, "kubernetes", kubeArgs...)
	reached := func(context.Context) (bool, error) {
		code, body := get(owner, kube+"/version")
		return code == http.StatusOK && strings.Contains(body, "gitVersion"), fmt.Errorf("GET version through the edge: %d %s", code, body)
	}
	wait(t, "kubectl to reach the cluster through its edge", reached)
	if code, body := get(owner, kube+"/api/v1/namespaces/default"); code != http.StatusOK || !strings.Contains(body, `"kind":"Namespace"`) {
		t.Fatalf("reading an object through the edge: %d %s", code, body)
	}
	// Reaching the cluster takes access to the edge, which is its workspace's.
	if code, _ := get(stranger, kube+"/version"); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("another organization through this one's edge: got %d, want 403 or 404", code)
	}

	// The workspace's MCP endpoint drives the same cluster with the kube
	// tools, down the same tunnel: with one connected cluster they need no
	// cluster parameter.
	mcpSession, err := mcpConnect(ctx, owner, "/clusters/"+cluster+"/apis/edges.railgrid.ai/v1alpha1/mcp")
	if err != nil {
		t.Fatalf("connecting to the workspace's MCP endpoint: %v", err)
	}
	defer mcpSession.Close() //nolint:errcheck
	if tools := mcpTools(t, mcpSession); !slices.Contains(tools, "namespaces_list") {
		t.Fatalf("the workspace's MCP tools are %v, want the kube tools of the connected cluster", tools)
	}
	namespaces, err := mcpSession.CallTool(ctx, &mcp.CallToolParams{Name: "namespaces_list"})
	if err != nil || namespaces.IsError {
		t.Fatalf("namespaces_list through the edge: %v %s", err, mcpText(namespaces))
	}
	if text := mcpText(namespaces); !strings.Contains(text, "default") {
		t.Fatalf("namespaces_list through the edge = %s, want the default namespace", text)
	}
	if s, err := mcpConnect(ctx, stranger, "/clusters/"+cluster+"/apis/edges.railgrid.ai/v1alpha1/mcp"); err == nil {
		_ = s.Close()
		t.Fatal("another organization connected to this one's MCP endpoint")
	}
	// And through the hub's endpoint for the workspace, under the add-on's
	// name, as the caller all the way down.
	aggregate, err := mcpConnect(ctx, owner, "/services/mcp/clusters/"+cluster+"/mcp")
	if err != nil {
		t.Fatalf("connecting to the hub's MCP endpoint: %v", err)
	}
	defer aggregate.Close() //nolint:errcheck
	namespaces, err = aggregate.CallTool(ctx, &mcp.CallToolParams{Name: "edges__namespaces_list"})
	if err != nil || namespaces.IsError || !strings.Contains(mcpText(namespaces), "default") {
		t.Fatalf("edges__namespaces_list through the hub: %v %s", err, mcpText(namespaces))
	}
	edges := owner.cluster(t, cluster).Resource(kubernetesClustersGVR)
	wait(t, "the edge to say it is connected, and by what", func(ctx context.Context) (bool, error) {
		edge, err := edges.Get(ctx, "demo", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		connected, _, _ := unstructured.NestedBool(edge.Object, "status", "connected")
		version, _, _ := unstructured.NestedString(edge.Object, "status", "agentVersion")
		return connected && version != "", fmt.Errorf("connected=%t agentVersion=%q", connected, version)
	})

	// The credential is the edge's for as long as the edge exists: an agent
	// that starts again with it reconnects, and needs nothing else.
	stop()
	wait(t, "the edge to notice its agent is gone", func(context.Context) (bool, error) {
		code, _ := get(owner, kube+"/version")
		return code == http.StatusBadGateway, fmt.Errorf("GET version through the edge with no agent: %d", code)
	})
	startAgent(t, "kubernetes-again", kubeArgs...)
	wait(t, "the restarted agent to reconnect with the same credential", reached)

	// --- A Linux server ---
	sshPort, hostKey := startSSHServer(t, "tester", "secret")
	servers := owner.cluster(t, cluster).Resource(linuxServersGVR)
	if _, err := servers.Create(ctx, object("edges.railgrid.ai/v1alpha1", "LinuxServer", "box", map[string]any{}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a server edge: %v", err)
	}
	serverCredential := agentCredential(t, owner, cluster, "linuxservers", "box")
	startAgent(t, "server", append([]string{
		"--credential", serverCredential.encoded,
		"--ssh-port", fmt.Sprint(sshPort), "--ssh-user", "tester", "--ssh-password", "secret",
	}, common...)...)
	// The agent tells the workspace how its machine is reached, and which
	// host key to expect there.
	wait(t, "the agent to hand over the server's SSH credentials", func(ctx context.Context) (bool, error) {
		edge, err := servers.Get(ctx, "box", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		user, _, _ := unstructured.NestedString(edge.Object, "status", "sshCredentials", "username")
		recorded, _, _ := unstructured.NestedString(edge.Object, "status", "sshHostKey")
		connected, _, _ := unstructured.NestedBool(edge.Object, "status", "connected")
		return connected && user == "tester" && recorded == hostKey, fmt.Errorf("connected=%t user=%q host key recorded=%t", connected, user, recorded == hostKey)
	})

	// A command over SSH: the caller speaks WebSocket to kcp, the add-on
	// speaks SSH through the tunnel, with the credentials and the host key
	// the agent reported.
	dialer := websocket.Dialer{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // as above
	sshURL := "wss" + strings.TrimPrefix(hub.url, "https") + "/clusters/" + cluster + "/apis/edges.railgrid.ai/v1alpha1/linuxservers/box/ssh?cmd=hostname"
	wait(t, "a command to run on the server through its edge", func(ctx context.Context) (bool, error) {
		conn, resp, err := dialer.DialContext(ctx, sshURL, http.Header{"Authorization": {"Bearer " + owner.token}})
		if err != nil {
			status := 0
			if resp != nil {
				status = resp.StatusCode
			}
			return false, fmt.Errorf("opening the SSH session: HTTP %d: %w", status, err)
		}
		defer conn.Close() //nolint:errcheck
		var output strings.Builder
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				break
			}
			output.Write(data)
		}
		return strings.Contains(output.String(), "ran: hostname"), fmt.Errorf("the command printed %q", output.String())
	})
	if _, resp, err := dialer.DialContext(ctx, sshURL, http.Header{"Authorization": {"Bearer " + stranger.token}}); err == nil || resp == nil || (resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound) {
		t.Fatalf("another organization opening an SSH session on this one's server: %v", err)
	}

	// A server with a coding harness, driven through its harness verb.
	t.Run("harness", func(t *testing.T) { harnessRunner(t, owner, stranger, cluster, sshPort, common) })
	// The same on a Mac.
	t.Run("macos", func(t *testing.T) { macHarness(t, owner, stranger, cluster, sshPort, common) })
	// The same on a Windows host.
	t.Run("windows", func(t *testing.T) { windowsHarness(t, owner, stranger, cluster, sshPort, common) })

	// Both edges' verbs, held open past kcp's request timeout.
	t.Run("long-lived", func(t *testing.T) { longLivedVerbs(t, owner, cluster) })

	// The same two edges, from the command line.
	t.Run("cli", func(t *testing.T) { commandLine(t, owner, stranger, cluster) })
}

// railgridCLI is the railgrid binary signed in as one caller, with a
// kubeconfig and a state directory of its own.
type railgridCLI struct {
	t          *testing.T
	binary     string
	kubeconfig string
	home       string
}

func signInCLI(t *testing.T, who *caller) *railgridCLI {
	t.Helper()
	binary := os.Getenv(cliBinaryEnv)
	if binary == "" {
		binary = defaultCLIBinary
	}
	binary, err := filepath.Abs(binary)
	if err == nil {
		_, err = os.Stat(binary)
	}
	if err != nil {
		t.Fatalf("no railgrid binary (%v). Run `make e2e`, or build it and set %s.", err, cliBinaryEnv)
	}
	dir := t.TempDir()
	cli := &railgridCLI{t: t, binary: binary, kubeconfig: filepath.Join(dir, "kubeconfig"), home: filepath.Join(dir, "home")}
	if out, err := cli.run("login", "--server", hub.url, "--token", who.token, "--insecure-skip-tls-verify"); err != nil {
		t.Fatalf("railgrid login: %v\n%s", err, out)
	}
	return cli
}

func (c *railgridCLI) run(args ...string) (string, error) {
	// The flag goes first: after a "--" it would be part of a remote command.
	cmd := exec.CommandContext(c.t.Context(), c.binary, append([]string{"--kubeconfig", c.kubeconfig}, args...)...)
	// And nothing of the developer's own session is in reach.
	cmd.Env = append(os.Environ(), "RAILGRID_HOME="+c.home, "RAILGRID_NO_BROWSER=1", "KUBECONFIG="+c.kubeconfig, "HOME="+filepath.Dir(c.kubeconfig))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// kubectl is what kubectl would talk to: the kubeconfig's current context.
func (c *railgridCLI) kubectl() (config *rest.Config, context string) {
	c.t.Helper()
	loader := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(&clientcmd.ClientConfigLoadingRules{ExplicitPath: c.kubeconfig}, &clientcmd.ConfigOverrides{})
	config, err := loader.ClientConfig()
	if err != nil {
		c.t.Fatal(err)
	}
	raw, err := loader.RawConfig()
	if err != nil {
		c.t.Fatal(err)
	}
	return config, raw.CurrentContext
}

// commandLine signs in with the railgrid binary and uses both edges through
// it: listing them, a command over SSH, and kubectl pointed into the
// Kubernetes edge without losing the workspace.
func commandLine(t *testing.T, owner, stranger *caller, cluster string) {
	cli := signInCLI(t, owner)
	// Signing in lands in the account's own workspace; the edges are in the
	// organization made for this test.
	if out, err := cli.run("use", cluster); err != nil || !strings.Contains(out, "kubectl now talks to workspace") {
		t.Fatalf("railgrid use <workspace>: %v\n%s", err, out)
	}
	out, err := cli.run("edges")
	if err != nil || !regexp.MustCompile(`demo\s+Kubernetes\s+Connected`).MatchString(out) || !regexp.MustCompile(`box\s+Linux\s+Connected`).MatchString(out) {
		t.Fatalf("railgrid edges: %v\n%s", err, out)
	}
	if out, err := cli.run("ssh", "box", "--", "uname", "-a"); err != nil || !strings.Contains(out, "ran: uname -a") {
		t.Fatalf("railgrid ssh box -- uname -a: %v\n%s", err, out)
	}
	if out, err := cli.run("ssh", "demo", "--", "true"); err == nil {
		t.Fatalf("railgrid ssh on a Kubernetes edge worked: %s", out)
	}

	// kubectl into the edge: the current context is the edge's, and what
	// answers there is the cluster behind it.
	if out, err := cli.run("use", "demo"); err != nil || !strings.Contains(out, "kubectl now talks to demo") {
		t.Fatalf("railgrid use <edge>: %v\n%s", err, out)
	}
	config, context := cli.kubectl()
	if context != "railgrid-edge" || !strings.HasSuffix(config.Host, "/kubernetesclusters/demo/k8s") {
		t.Fatalf("kubectl is at context %s, %s", context, config.Host)
	}
	edge, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := edge.CoreV1().Namespaces().Get(t.Context(), "default", metav1.GetOptions{}); err != nil {
		t.Fatalf("kubectl through the edge's context: %v", err)
	}
	// The workspace is still reachable, by railgrid and by kubectl.
	if out, err := cli.run("edges"); err != nil || !strings.Contains(out, "demo") {
		t.Fatalf("railgrid edges while kubectl is in an edge: %v\n%s", err, out)
	}
	if out, err := cli.run("use"); err != nil || !strings.Contains(out, "kubectl talks to demo, inside the workspace") {
		t.Fatalf("railgrid use while kubectl is in an edge: %v\n%s", err, out)
	}
	if out, err := cli.run("use", "--workspace"); err != nil {
		t.Fatalf("railgrid use --workspace: %v\n%s", err, out)
	}
	if config, context = cli.kubectl(); context != "railgrid" || !strings.HasSuffix(config.Host, "/clusters/"+cluster) {
		t.Fatalf("back at the workspace, kubectl is at context %s, %s", context, config.Host)
	}

	// Someone from another organization cannot switch into this workspace.
	if out, err := signInCLI(t, stranger).run("use", cluster); err == nil {
		t.Fatalf("another organization switched into this workspace: %s", out)
	}
}

// startSSHServer is a machine with an sshd, as far as an edge's agent can
// tell: it accepts one user and password and answers every command with
// "ran: <command>". It returns the port and the host key, in authorized_keys
// form.
func startSSHServer(t *testing.T, user, password string) (int, string) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{
		PasswordCallback: func(conn ssh.ConnMetadata, given []byte) (*ssh.Permissions, error) {
			if conn.User() == user && string(given) == password {
				return nil, nil
			}
			return nil, fmt.Errorf("wrong user or password")
		},
	}
	config.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				conn, channels, requests, err := ssh.NewServerConn(raw, config)
				if err != nil {
					_ = raw.Close()
					return
				}
				defer conn.Close() //nolint:errcheck
				go ssh.DiscardRequests(requests)
				for offered := range channels {
					if offered.ChannelType() != "session" {
						_ = offered.Reject(ssh.UnknownChannelType, "sessions only")
						continue
					}
					channel, requests, err := offered.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer channel.Close() //nolint:errcheck
						for request := range requests {
							if request.Type != "exec" {
								_ = request.Reply(false, nil)
								continue
							}
							var command struct{ Value string }
							_ = ssh.Unmarshal(request.Payload, &command)
							_ = request.Reply(true, nil)
							// "ticks <n> <gap>" prints "tick <i>" n times, gap apart: a
							// session that stays open and quiet in between.
							var n int
							var gapText string
							_, scanErr := fmt.Sscanf(command.Value, "ticks %d %s", &n, &gapText)
							gap, gapErr := time.ParseDuration(gapText)
							if scanErr == nil && gapErr == nil {
								for i := range n {
									if i > 0 {
										time.Sleep(gap)
									}
									if _, err := fmt.Fprintf(channel, "tick %d\n", i); err != nil {
										return
									}
								}
							} else {
								_, _ = fmt.Fprintf(channel, "ran: %s\n", command.Value)
							}
							_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
							return
						}
					}()
				}
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}
