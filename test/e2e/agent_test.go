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
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// agentBinaryEnv names the edge agent binary under test.
	agentBinaryEnv     = "RAILGRID_AGENT_BIN"
	defaultAgentBinary = "../../bin/railgrid-agent"
)

var linuxServersGVR = schema.GroupVersionResource{Group: "edges.railgrid.ai", Version: "v1alpha1", Resource: "linuxservers"}

// startAgent runs the agent binary until the test ends, or until the
// returned stop is called.
func startAgent(t *testing.T, name string, args ...string) (stop func()) {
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

// edgeAgents connects two edges of owner's workspace with real agents and
// uses them the way their users do: kubectl through a Kubernetes cluster's
// edge, a command over SSH on a server's.
//
// The cluster behind the Kubernetes edge is kcp's own root workspace, with
// kcp's admin kubeconfig: it is an API server the agent can serve, and the
// suite needs no other. The machine behind the server edge is an SSH server
// in this process.
func edgeAgents(t *testing.T, server string, owner, stranger *caller, cluster, joinToken string) {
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
	common := []string{"--server", server, "--cluster", cluster, "--state-dir", state, "--insecure-skip-tls-verify"}

	// --- A Kubernetes cluster ---
	kube := "/clusters/" + cluster + "/apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/demo/k8s"
	kubeArgs := append([]string{"--kind", "kubernetes", "--name", "demo", "--kubeconfig", hub.adminKubeconfig}, common...)
	stop := startAgent(t, "kubernetes", append(kubeArgs, "--token", joinToken)...)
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
	edges := owner.cluster(t, cluster).Resource(kubernetesClustersGVR)
	wait(t, "the edge to say it is connected, and by what", func(ctx context.Context) (bool, error) {
		edge, err := edges.Get(ctx, "demo", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		connected, _, _ := unstructured.NestedBool(edge.Object, "status", "connected")
		version, _, _ := unstructured.NestedString(edge.Object, "status", "agentVersion")
		token, _, _ := unstructured.NestedString(edge.Object, "status", "joinToken")
		return connected && version != "" && token == "", fmt.Errorf("connected=%t agentVersion=%q joinToken set=%t", connected, version, token != "")
	})

	// The join token was for once. An agent that starts again has what it
	// was handed, and needs nothing else.
	stop()
	wait(t, "the edge to notice its agent is gone", func(context.Context) (bool, error) {
		code, _ := get(owner, kube+"/version")
		return code == http.StatusBadGateway, fmt.Errorf("GET version through the edge with no agent: %d", code)
	})
	startAgent(t, "kubernetes-again", kubeArgs...)
	wait(t, "the restarted agent to reconnect with its saved credential", reached)

	// --- A Linux server ---
	sshPort, hostKey := startSSHServer(t, "tester", "secret")
	servers := owner.cluster(t, cluster).Resource(linuxServersGVR)
	if _, err := servers.Create(ctx, object("edges.railgrid.ai/v1alpha1", "LinuxServer", "box", map[string]any{}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a server edge: %v", err)
	}
	var serverToken string
	wait(t, "the server edge's join token", func(ctx context.Context) (bool, error) {
		edge, err := servers.Get(ctx, "box", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		serverToken, _, _ = unstructured.NestedString(edge.Object, "status", "joinToken")
		return serverToken != "", nil
	})
	startAgent(t, "server", append([]string{
		"--kind", "server", "--name", "box", "--token", serverToken,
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
							_, _ = fmt.Fprintf(channel, "ran: %s\n", command.Value)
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
