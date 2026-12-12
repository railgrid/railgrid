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
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

const (
	// kcpRequestTimeout is kcp's --request-timeout, which the hub leaves at
	// its default. A request kcp does not take for long-running is cut off
	// when it passes.
	kcpRequestTimeout = time.Minute
	// longLived is how long a stream is held open: past the deadline, with
	// room for the stream to be seen alive after it.
	longLived = kcpRequestTimeout + 10*time.Second
	// hubRequestTimeout is the hub's own deadline on what it serves under
	// /services (pkg/hub requestTimeout), and hubLongLived a request held
	// past it.
	hubRequestTimeout = 2 * time.Minute
	hubLongLived      = hubRequestTimeout + 10*time.Second
	// streamGap is how long a stream stays quiet between two chunks, and
	// promptly how soon a chunk must arrive after it is written.
	streamGap = 10 * time.Second
	promptly  = 5 * time.Second
)

var configMapsGVR = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// longLivedVerbs holds two verbs kcp forwards to the edges add-on open past
// kcp's request timeout, one of each shape a stream can take, and checks that
// neither is cut off and that what is written arrives when it is written:
//
//   - an upgraded connection: an SSH command through linuxservers/box/ssh
//     that prints a line every streamGap;
//   - a plain streamed response: a watch through
//     kubernetesclusters/demo/k8s, with a change made before the deadline
//     and one after it.
//
// It also holds two MCP requests open, whose answer can only come once they
// are: one to the add-on's nameless mcp resource, which kcp forwards with
// no object name, held past kcp's deadline; and one to the workspace's
// endpoint on the hub, which federates the add-ons', held past the hub's.
//
// All run at once, so the test costs one hubLongLived. It needs the edges
// edgeAgents connected.
func longLivedVerbs(t *testing.T, owner *caller, cluster string) {
	if testing.Short() {
		t.Skipf("holds four streams open for up to %s", hubLongLived)
	}
	// The kubernetes edge's agent drives kcp's root workspace (see
	// edgeAgents); its ConfigMaps are what the watch sees.
	configMaps := kcpAdmin(t, "root").Resource(configMapsGVR).Namespace("default")
	var wg sync.WaitGroup
	errs := make([]error, 4)
	wg.Go(func() { errs[0] = longSSHSession(t.Context(), owner, cluster) })
	wg.Go(func() { errs[1] = longWatch(t.Context(), owner, cluster, configMaps) })
	wg.Go(func() {
		errs[2] = longMCPRequest(t.Context(), owner.token, hub.url+"/clusters/"+cluster+"/apis/edges.railgrid.ai/v1alpha1/mcp", longLived)
	})
	wg.Go(func() {
		errs[3] = longMCPRequest(t.Context(), owner.token, hub.console+"/services/mcp/clusters/"+cluster+"/mcp", hubLongLived)
	})
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}

// longSSHSession runs a command that prints a tick every streamGap until
// longLived has passed, over a WebSocket kcp forwards to the add-on.
func longSSHSession(ctx context.Context, owner *caller, cluster string) error {
	ticks := int(longLived/streamGap) + 1
	dialer := websocket.Dialer{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // the hub under test serves a self-signed certificate
	command := fmt.Sprintf("ticks %d %s", ticks, streamGap)
	sshURL := "wss" + strings.TrimPrefix(hub.url, "https") + "/clusters/" + cluster +
		"/apis/edges.railgrid.ai/v1alpha1/linuxservers/box/ssh?cmd=" + strings.ReplaceAll(command, " ", "+")
	start := time.Now()
	conn, resp, err := dialer.DialContext(ctx, sshURL, http.Header{"Authorization": {"Bearer " + owner.token}})
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		return fmt.Errorf("opening a long SSH session: HTTP %d: %w", status, err)
	}
	defer conn.Close() //nolint:errcheck

	var arrivals []time.Duration
	var pending string
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		pending += string(data)
		for {
			line, rest, found := strings.Cut(pending, "\n")
			if !found {
				break
			}
			pending = rest
			if strings.HasPrefix(line, "tick ") {
				arrivals = append(arrivals, time.Since(start))
			}
		}
	}
	held := time.Since(start)
	if len(arrivals) != ticks {
		return fmt.Errorf("SSH session through kcp: got %d of %d ticks, closed after %s (arrivals %v): cut off", len(arrivals), ticks, held.Round(time.Second), arrivals)
	}
	if last := arrivals[len(arrivals)-1]; last < longLived-promptly {
		return fmt.Errorf("SSH session through kcp: the last tick came after %s, want after about %s", last, longLived)
	}
	for i := 1; i < len(arrivals); i++ {
		if gap := arrivals[i] - arrivals[i-1]; gap < streamGap-promptly {
			return fmt.Errorf("SSH session through kcp: ticks %d and %d arrived %s apart, want about %s (arrivals %v): buffered", i-1, i, gap, streamGap, arrivals)
		}
	}
	return nil
}

// longWatch watches ConfigMaps of the edge's cluster through the k8s verb,
// changes one before kcp's request timeout and one after it, and checks that
// the watch is still open and delivers each change promptly.
func longWatch(ctx context.Context, owner *caller, cluster string, configMaps dynamic.ResourceInterface) error {
	ctx, cancel := context.WithTimeout(ctx, longLived+time.Minute)
	defer cancel()
	label := fmt.Sprintf("e2e-long-watch-%d", time.Now().UnixNano())
	path := "/clusters/" + cluster + "/apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/demo/k8s/api/v1/namespaces/default/configmaps" +
		"?watch=true&timeoutSeconds=" + fmt.Sprint(int((longLived + time.Minute).Seconds())) + "&labelSelector=" + label
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, hub.url+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+owner.token)
	start := time.Now()
	// insecureHTTP's client timeout would end the watch itself.
	streaming := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // as above
	resp, err := streaming.Do(req)
	if err != nil {
		return fmt.Errorf("watching through the edge: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("watching through the edge: HTTP %d", resp.StatusCode)
	}

	// Each event, as it arrives: the name of the ConfigMap added.
	added := make(chan string)
	ended := make(chan error, 1)
	go func() {
		decoder := json.NewDecoder(resp.Body)
		for {
			var event struct {
				Type   string `json:"type"`
				Object struct {
					Metadata struct {
						Name string `json:"name"`
					} `json:"metadata"`
				} `json:"object"`
			}
			if err := decoder.Decode(&event); err != nil {
				ended <- err
				return
			}
			if event.Type == "ADDED" {
				select {
				case added <- event.Object.Metadata.Name:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	change := func(name string) error {
		cm := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": name, "labels": map[string]any{label: "true"}},
		}}
		if _, err := configMaps.Create(ctx, cm, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("creating ConfigMap %s: %w", name, err)
		}
		defer func() { _ = configMaps.Delete(context.Background(), name, metav1.DeleteOptions{}) }()
		written := time.Now()
		select {
		case got := <-added:
			if got != name {
				return fmt.Errorf("the watch delivered %s, want %s", got, name)
			}
			if late := time.Since(written); late > promptly {
				return fmt.Errorf("the watch delivered %s %s after it was written: buffered", name, late)
			}
			return nil
		case err := <-ended:
			return fmt.Errorf("the watch through the edge ended after %s, before delivering %s: %w", time.Since(start).Round(time.Second), name, errors.Join(err, ctx.Err()))
		case <-time.After(promptly):
			return fmt.Errorf("the watch through the edge did not deliver %s within %s of it being written", name, promptly)
		}
	}

	// One before the deadline, so a watch that never delivers fails early.
	time.Sleep(streamGap)
	if err := change(label + "-before"); err != nil {
		return err
	}
	time.Sleep(time.Until(start.Add(longLived)))
	return change(label + "-after")
}

// longMCPRequest holds one request to an MCP endpoint open for hold and then
// expects its answer. The request is an initialize call whose body trickles
// in, a space every streamGap (JSON allows the leading whitespace), and is
// complete only once hold has passed, so the server can answer only then. A
// deadline on the way, kcp's or the hub's, cuts the request off first.
func longMCPRequest(ctx context.Context, token, endpoint string, hold time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, hold+time.Minute)
	defer cancel()
	body, writer := io.Pipe()
	go func() {
		end := time.Now().Add(hold)
		for time.Now().Before(end) {
			select {
			case <-ctx.Done():
				writer.CloseWithError(ctx.Err())
				return
			case <-time.After(min(streamGap, time.Until(end))):
			}
			if _, err := writer.Write([]byte(" ")); err != nil {
				return
			}
		}
		_, _ = writer.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"railgrid-e2e","version":"0"}}}`))
		_ = writer.Close()
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	start := time.Now()
	streaming := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the hub under test serves a self-signed certificate
	resp, err := streaming.Do(req)
	if err != nil {
		return fmt.Errorf("MCP request to %s held for %s: cut off after %s: %w", endpoint, hold, time.Since(start).Round(time.Second), err)
	}
	defer resp.Body.Close() //nolint:errcheck
	answer, err := io.ReadAll(resp.Body)
	held := time.Since(start)
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(answer), "serverInfo") {
		return fmt.Errorf("MCP request to %s held for %s: HTTP %d after %s, %v: %.300s", endpoint, hold, resp.StatusCode, held.Round(time.Second), err, answer)
	}
	if held < hold-promptly {
		return fmt.Errorf("MCP request to %s answered after %s, before its body was complete at %s", endpoint, held.Round(time.Second), hold)
	}
	return nil
}

// streamTicks answers a verb with server-sent events, one tick every
// streamGap until longLived has passed: the backend of a long add-on to
// add-on call.
func streamTicks(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher := http.NewResponseController(w)
	for i := range int(longLived/streamGap) + 1 {
		if i > 0 {
			time.Sleep(streamGap)
		}
		if _, err := fmt.Fprintf(w, "data: tick %d\n\n", i); err != nil || flusher.Flush() != nil {
			return
		}
	}
}

// longStreamedVerb calls a verb answered by streamTicks, with client, and
// checks that every tick arrives, the last after longLived, each about
// streamGap after the one before.
func longStreamedVerb(ctx context.Context, client *http.Client, verbURL string) error {
	ctx, cancel := context.WithTimeout(ctx, longLived+time.Minute)
	defer cancel()
	ticks := int(longLived/streamGap) + 1
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, verbURL, strings.NewReader(`{"input":{}}`))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("streamed verb %s: %w", verbURL, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		answer, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("streamed verb %s: HTTP %d: %.300s", verbURL, resp.StatusCode, answer)
	}
	var arrivals []time.Duration
	reader := bufio.NewReader(resp.Body)
	for {
		line, err := reader.ReadString('\n')
		if strings.HasPrefix(line, "data: tick ") {
			arrivals = append(arrivals, time.Since(start))
		}
		if err != nil {
			break
		}
	}
	if len(arrivals) != ticks {
		return fmt.Errorf("streamed verb %s: got %d of %d ticks, ended after %s (arrivals %v): cut off", verbURL, len(arrivals), ticks, time.Since(start).Round(time.Second), arrivals)
	}
	if last := arrivals[len(arrivals)-1]; last < longLived-promptly {
		return fmt.Errorf("streamed verb %s: the last tick came after %s, want after about %s", verbURL, last, longLived)
	}
	for i := 1; i < len(arrivals); i++ {
		if gap := arrivals[i] - arrivals[i-1]; gap < streamGap-promptly {
			return fmt.Errorf("streamed verb %s: ticks %d and %d arrived %s apart, want about %s (arrivals %v): buffered", verbURL, i-1, i, gap, streamGap, arrivals)
		}
	}
	return nil
}
