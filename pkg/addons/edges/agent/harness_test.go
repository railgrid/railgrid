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
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent/harnessplane"
	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

// fakeRunners is the harness plane with one runner, at a port and with a
// bearer.
type fakeRunners map[string]struct {
	port  int
	token string
}

func (f fakeRunners) Runner(name string) (int, string, bool) {
	r, ok := f[name]
	return r.port, r.token, ok
}

// fakeRunner is a runner on loopback: it records what it was asked and
// streams an attempt's events one at a time, the second only once release
// says so.
func fakeRunner(t *testing.T, release chan struct{}) (*httptest.Server, func() *http.Request) {
	t.Helper()
	var mu sync.Mutex
	var last *http.Request
	runner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		last = r.Clone(r.Context())
		mu.Unlock()
		if r.URL.Path != "/runner/v1/attempts/a1/events" {
			_, _ = io.WriteString(w, `{"protocolVersion":"runner/v1"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 2 {
			if i > 0 {
				<-release
			}
			_, _ = fmt.Fprintf(w, "id: %d\n\n", i+1)
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(runner.Close)
	return runner, func() *http.Request {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
}

func runnerPort(t *testing.T, server *httptest.Server) int {
	t.Helper()
	_, raw, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// What the add-on sends for a harness reaches that harness's runner as the
// runner's own path, with the runner's bearer and nothing the request said
// about its caller.
func TestHarnessHandlerForwardsToTheRunner(t *testing.T) {
	runner, last := fakeRunner(t, nil)
	handler := serverHandler(1, fakeRunners{"claude": {port: runnerPort(t, runner), token: "runner-bearer"}})

	request := httptest.NewRequest(http.MethodGet, "/harness/claude/runner/v1/capabilities?x=1", nil)
	request.Header.Set("Authorization", "Bearer a-callers")
	request.Header.Set("X-Remote-User", "alice")
	request.Header.Set("Impersonate-User", "root")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "runner/v1") {
		t.Fatalf("capabilities = %d %s", recorder.Code, recorder.Body)
	}
	seen := last()
	if seen.URL.Path != "/runner/v1/capabilities" || seen.URL.RawQuery != "x=1" {
		t.Errorf("the runner was asked for %s?%s", seen.URL.Path, seen.URL.RawQuery)
	}
	if got := seen.Header.Get("Authorization"); got != "Bearer runner-bearer" {
		t.Errorf("the runner was asked with Authorization %q, want its own bearer", got)
	}
	if seen.Header.Get("X-Remote-User") != "" || seen.Header.Get("Impersonate-User") != "" {
		t.Errorf("the caller's identity reached the runner: %v", seen.Header)
	}

	// A harness without a running runner is refused, not guessed at.
	for _, path := range []string{"/harness/codex/runner/v1/capabilities", "/harness/"} {
		recorder = httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s = %d, want 503", path, recorder.Code)
		}
	}
}

// An attempt's events go through as the runner writes them.
func TestHarnessHandlerStreams(t *testing.T) {
	release := make(chan struct{})
	runner, _ := fakeRunner(t, release)
	agent := httptest.NewServer(serverHandler(1, fakeRunners{"claude": {port: runnerPort(t, runner), token: "runner-bearer"}}))
	defer agent.Close()

	resp, err := http.Get(agent.URL + "/harness/claude/runner/v1/attempts/a1/events")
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
		t.Fatal("the first event did not arrive while the stream was open")
	}
	close(release)
	if rest, _ := io.ReadAll(lines); !strings.Contains(string(rest), "id: 2") {
		t.Fatalf("the rest of the stream = %q", rest)
	}
}

// HarnessReady sums the harnesses up.
func TestHarnessCondition(t *testing.T) {
	for name, tc := range map[string]struct {
		statuses []harnessplane.HarnessStatus
		status   metav1.ConditionStatus
		reason   string
	}{
		"nothing enabled": {
			statuses: []harnessplane.HarnessStatus{{Name: "claude", Detected: true}, {Name: "codex"}},
			status:   metav1.ConditionFalse, reason: "NoneEnabled",
		},
		"enabled, not ready": {
			statuses: []harnessplane.HarnessStatus{{Name: "claude", Enabled: true, Reasons: []string{"claude is enabled but its executable is not installed"}}},
			status:   metav1.ConditionFalse, reason: "RunnerNotReady",
		},
		"one ready": {
			statuses: []harnessplane.HarnessStatus{{Name: "claude", Enabled: true, Ready: true}, {Name: "codex", Enabled: true}},
			status:   metav1.ConditionTrue, reason: "RunnerReady",
		},
	} {
		got := harnessCondition(tc.statuses)
		if got.Type != "HarnessReady" || got.Status != tc.status || got.Reason != tc.reason || got.Message == "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// The agent writes status.harnesses and its condition with the resourceVersion
// it read, keeps every other condition, and tries again on a conflict.
func TestWriteHarnesses(t *testing.T) {
	var puts []map[string]any
	conflicted := false
	kcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers/box/status" || r.Header.Get("Authorization") != "Bearer edge-token" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		switch r.Method {
		case http.MethodGet:
			_, _ = io.WriteString(w, `{"metadata":{"name":"box","resourceVersion":"7"},"status":{"connected":true,"conditions":[{"type":"Registered","status":"True","reason":"AgentRegistered","message":"","lastTransitionTime":"2026-01-01T00:00:00Z"}]}}`)
		case http.MethodPut:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			puts = append(puts, body)
			if !conflicted {
				conflicted = true
				http.Error(w, "the object has been modified", http.StatusConflict)
			}
		}
	}))
	defer kcp.Close()
	credential := agentapi.Credential{Token: "edge-token", HubURL: kcp.URL, ClusterID: "c1", Resource: agentapi.ResourceLinuxServers, Name: "box"}
	a := &agent{credential: credential, log: klog.Background()}
	statuses := []harnessplane.HarnessStatus{{Name: "claude", Detected: true, Enabled: true, Ready: true, Version: "2.1.0"}, {Name: "codex"}}
	if err := a.writeHarnesses(t.Context(), kcp.Client(), credential, statuses); err != nil {
		t.Fatal(err)
	}
	if len(puts) != 2 {
		t.Fatalf("%d writes, want one conflict and one retry", len(puts))
	}
	body := puts[1]
	if rv, _, _ := unstructured.NestedString(body, "metadata", "resourceVersion"); rv != "7" {
		t.Errorf("written with resourceVersion %q, want the one read", rv)
	}
	status := body["status"].(map[string]any)
	if status["connected"] != true {
		t.Error("a field the agent does not own was dropped")
	}
	harnesses, _ := status["harnesses"].([]any)
	if len(harnesses) != 2 || harnesses[0].(map[string]any)["version"] != "2.1.0" {
		t.Errorf("harnesses = %v", status["harnesses"])
	}
	types := map[string]string{}
	for _, c := range status["conditions"].([]any) {
		condition := c.(map[string]any)
		types[condition["type"].(string)] = condition["status"].(string)
	}
	if types["Registered"] != "True" || types["HarnessReady"] != "True" {
		t.Errorf("conditions = %v, want Registered kept and HarnessReady True", types)
	}
}

// The agent writes only when the edge says something other than what it
// reports: a read-back that matches is left alone, and a HarnessReady the
// add-on set to Unknown (it saw no live tunnel) is put back.
func TestWriteHarnessesRestoresWhatTheEdgeLost(t *testing.T) {
	statuses := []harnessplane.HarnessStatus{{Name: "claude", Detected: true, Enabled: true, Ready: true}}
	want := harnessCondition(statuses)
	harnesses, _ := json.Marshal(statuses)
	for name, tc := range map[string]struct {
		status    string
		wantWrite bool
	}{
		"in step": {status: string(want.Status), wantWrite: false},
		"unknown": {status: "Unknown", wantWrite: true},
	} {
		t.Run(name, func(t *testing.T) {
			puts := 0
			kcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					_, _ = io.WriteString(w, `{"metadata":{"name":"box","resourceVersion":"7"},"status":{"harnesses":`+string(harnesses)+
						`,"conditions":[{"type":"HarnessReady","status":"`+tc.status+`","reason":"`+want.Reason+`","message":"`+want.Message+`","lastTransitionTime":"2026-01-01T00:00:00Z"}]}}`)
				case http.MethodPut:
					puts++
				}
			}))
			defer kcp.Close()
			credential := agentapi.Credential{Token: "edge-token", HubURL: kcp.URL, ClusterID: "c1", Resource: agentapi.ResourceLinuxServers, Name: "box"}
			a := &agent{credential: credential, log: klog.Background()}
			if err := a.writeHarnesses(t.Context(), kcp.Client(), credential, statuses); err != nil {
				t.Fatal(err)
			}
			if got := puts > 0; got != tc.wantWrite {
				t.Fatalf("wrote = %v, want %v", got, tc.wantWrite)
			}
		})
	}
}
