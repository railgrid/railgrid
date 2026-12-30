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

package edges

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
)

// agentDialer is a tunnel whose far end is handler served over HTTP: the
// edge's agent, standing in with a fake runner behind it.
type agentDialer struct{ addr string }

func (d agentDialer) Dial(ctx context.Context) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", d.addr)
}

// fakeAgent answers what the add-on sends a server's agent for its harness: it
// records each request, answers capabilities, and streams events one at a
// time, the next only once release says so.
type fakeAgent struct {
	mu      sync.Mutex
	seen    []*http.Request
	release chan struct{}
}

func (a *fakeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.seen = append(a.seen, r.Clone(context.Background()))
	a.mu.Unlock()
	switch r.URL.Path {
	case "/harness/claude/runner/v1/capabilities":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"protocolVersion":"runner/v1"}`)
	case "/harness/claude/runner/v1/attempts/a1/events":
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 2 {
			if i > 0 {
				<-a.release
			}
			_, _ = fmt.Fprintf(w, "id: %d\ndata: {}\n\n", i+1)
			w.(http.Flusher).Flush()
		}
	default:
		http.Error(w, "harness \"codex\" is not running on this edge", http.StatusServiceUnavailable)
	}
}

func (a *fakeAgent) last() *http.Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.seen) == 0 {
		return nil
	}
	return a.seen[len(a.seen)-1]
}

// harnessServer is the add-on's server over one workspace with a server edge,
// whose tunnel reaches agent.
func harnessServer(t *testing.T, agent *fakeAgent) *httptest.Server {
	t.Helper()
	agentServer := httptest.NewServer(agent)
	t.Cleanup(agentServer.Close)
	s := testServer(newFakeTenant(
		edgeObject(linuxServerResource, "LinuxServer", "box"),
		edgeObject(macOSServerResource, "MacOSServer", "mac"),
		edgeObject(windowsServerResource, "WindowsServer", "win"),
		edgeObject(kubernetesClusterResource, "KubernetesCluster", "prod"),
	))
	s.conns.StoreDialer(tunnel.EdgeConnKey(linuxServerResource, testCluster, "box", testUID("box")), agentDialer{addr: agentServer.Listener.Addr().String()})
	s.conns.StoreDialer(tunnel.EdgeConnKey(macOSServerResource, testCluster, "mac", testUID("mac")), agentDialer{addr: agentServer.Listener.Addr().String()})
	s.conns.StoreDialer(tunnel.EdgeConnKey(windowsServerResource, testCluster, "win", testUID("win")), agentDialer{addr: agentServer.Listener.Addr().String()})
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	return server
}

// The harness verb forwards the rest of the path, and the query, to the
// agent's runner route for that harness, and nothing about the caller with
// it: the runner is reached with its own bearer, which the agent adds.
func TestHarnessVerbForwardsToTheRunner(t *testing.T) {
	agent := &fakeAgent{}
	server := harnessServer(t, agent)

	req, _ := http.NewRequest(http.MethodGet, server.URL+verbPath(linuxServerResource, "box", VerbHarness, "claude/runner/v1/capabilities")+"?after=3", nil)
	req.Header.Set("Authorization", "Bearer "+testUser)
	req.Header.Set("X-Remote-User", testUser)
	req.Header.Set("X-Remote-Group", "system:authenticated")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "runner/v1") {
		t.Fatalf("capabilities through the verb = %d %s", resp.StatusCode, body)
	}
	seen := agent.last()
	if seen == nil {
		t.Fatal("the agent saw no request")
	}
	if got, want := seen.URL.Path, "/harness/claude/runner/v1/capabilities"; got != want {
		t.Errorf("agent path = %q, want %q", got, want)
	}
	if got, want := seen.URL.RawQuery, "after=3"; got != want {
		t.Errorf("agent query = %q, want %q", got, want)
	}
	for _, header := range []string{"Authorization", "X-Remote-User", "X-Remote-Group"} {
		if v := seen.Header.Get(header); v != "" {
			t.Errorf("%s = %q reached the agent; nothing about the caller may cross the tunnel", header, v)
		}
	}

	// What the agent answers, the caller gets: a harness that is not
	// running is the agent's 503, not the add-on's.
	req, _ = http.NewRequest(http.MethodGet, server.URL+verbPath(linuxServerResource, "box", VerbHarness, "codex/runner/v1/capabilities"), nil)
	req.Header.Set("Authorization", "Bearer "+testUser)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a harness that is not running = %d, want the agent's 503", resp.StatusCode)
	}
}

// A Mac's harness is reached the same way, on macosservers.
func TestHarnessVerbOnAMac(t *testing.T) {
	agent := &fakeAgent{}
	server := harnessServer(t, agent)

	req, _ := http.NewRequest(http.MethodGet, server.URL+verbPath(macOSServerResource, "mac", VerbHarness, "claude/runner/v1/capabilities"), nil)
	req.Header.Set("Authorization", "Bearer "+testUser)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "runner/v1") {
		t.Fatalf("capabilities through a Mac's verb = %d %s", resp.StatusCode, body)
	}
	if seen := agent.last(); seen == nil || seen.URL.Path != "/harness/claude/runner/v1/capabilities" {
		t.Fatalf("the Mac's agent saw %v", seen)
	}
}

// A Windows host's harness is reached the same way, on windowsservers.
func TestHarnessVerbOnWindows(t *testing.T) {
	agent := &fakeAgent{}
	server := harnessServer(t, agent)

	req, _ := http.NewRequest(http.MethodGet, server.URL+verbPath(windowsServerResource, "win", VerbHarness, "claude/runner/v1/capabilities"), nil)
	req.Header.Set("Authorization", "Bearer "+testUser)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "runner/v1") {
		t.Fatalf("capabilities through a Windows host's verb = %d %s", resp.StatusCode, body)
	}
	if seen := agent.last(); seen == nil || seen.URL.Path != "/harness/claude/runner/v1/capabilities" {
		t.Fatalf("the Windows host's agent saw %v", seen)
	}
}

// An attempt's events reach the caller as the runner sends them, not when
// the stream ends.
func TestHarnessVerbStreamsEvents(t *testing.T) {
	agent := &fakeAgent{release: make(chan struct{})}
	server := harnessServer(t, agent)

	req, _ := http.NewRequest(http.MethodGet, server.URL+verbPath(linuxServerResource, "box", VerbHarness, "claude/runner/v1/attempts/a1/events"), nil)
	req.Header.Set("Authorization", "Bearer "+testUser)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	lines := bufio.NewReader(resp.Body)
	first := make(chan string, 1)
	go func() {
		line, _ := lines.ReadString('\n')
		first <- line
	}()
	select {
	case line := <-first:
		if line != "id: 1\n" {
			t.Fatalf("first line = %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first event did not arrive while the stream was still open")
	}
	close(agent.release)
	rest, _ := io.ReadAll(lines)
	if !strings.Contains(string(rest), "id: 2") {
		t.Fatalf("the rest of the stream = %q", rest)
	}
}

// The verb is a server's: a Kubernetes cluster has no harness. Without a
// harness named, or without a tunnel, there is nothing to forward to.
// A connection that dies in the tunnel is a 502 that says so: an empty one
// reads as the runner's own answer.
func TestADroppedTunnelConnectionIsExplained(t *testing.T) {
	agent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	t.Cleanup(agent.Close)
	s := testServer(newFakeTenant(
		edgeObject(linuxServerResource, "LinuxServer", "box"),
		edgeObject(kubernetesClusterResource, "KubernetesCluster", "prod"),
	))
	dialer := agentDialer{addr: agent.Listener.Addr().String()}
	s.conns.StoreDialer(tunnel.EdgeConnKey(linuxServerResource, testCluster, "box", testUID("box")), dialer)
	s.conns.StoreDialer(tunnel.EdgeConnKey(kubernetesClusterResource, testCluster, "prod", testUID("prod")), dialer)
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	for _, path := range []string{
		verbPath(linuxServerResource, "box", VerbHarness, "claude/runner/v1/capabilities"),
		verbPath(kubernetesClusterResource, "prod", VerbK8s, "api/v1/pods"),
	} {
		req, _ := http.NewRequest(http.MethodGet, server.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+testUser)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "edge tunnel failed") {
			t.Errorf("GET %s = %d %q, want an explained 502", path, resp.StatusCode, body)
		}
	}
}

func TestHarnessVerbRefusals(t *testing.T) {
	agent := &fakeAgent{}
	server := harnessServer(t, agent)
	for path, want := range map[string]int{
		verbPath(kubernetesClusterResource, "prod", VerbHarness, "claude/runner/v1/capabilities"): http.StatusNotFound,
		verbPath(linuxServerResource, "box", VerbHarness, ""):                                     http.StatusNotFound,
		verbPath(linuxServerResource, "ghost", VerbHarness, "claude/runner/v1/capabilities"):      http.StatusNotFound,
	} {
		req, _ := http.NewRequest(http.MethodGet, server.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+testUser)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s = %d, want %d", path, resp.StatusCode, want)
		}
	}
	// A stranger is refused before anything is forwarded.
	req, _ := http.NewRequest(http.MethodGet, server.URL+verbPath(linuxServerResource, "box", VerbHarness, "claude/runner/v1/capabilities"), nil)
	req.Header.Set("Authorization", "Bearer "+strangerUser)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || agent.last() != nil {
		t.Fatalf("a stranger = %d, forwarded=%t; want 403 and nothing forwarded", resp.StatusCode, agent.last() != nil)
	}
}
