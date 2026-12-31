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

package kcp

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/util/sets"
	genericapifilters "k8s.io/apiserver/pkg/endpoints/filters"
	apirequest "k8s.io/apiserver/pkg/endpoints/request"
	genericfilters "k8s.io/apiserver/pkg/server/filters"

	"github.com/kcp-dev/kcp/pkg/server"
	serveroptions "github.com/kcp-dev/kcp/pkg/server/options"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/longrunning"
)

// kubeDefault is the check kcp's generic control plane installs
// (k8s.io/kubernetes/pkg/controlplane/apiserver.BuildGenericConfig).
var kubeDefault = genericfilters.BasicLongRunningRequestCheck(
	sets.NewString("watch", "proxy"),
	sets.NewString("attach", "exec", "proxy", "log", "portforward"),
)

var infoFactory = &apirequest.RequestInfoFactory{
	APIPrefixes:          sets.NewString("api", "apis"),
	GrouplessAPIPrefixes: sets.NewString("api"),
}

// kcp forwards an add-on's verb to the add-on's server, and must not cut it off
// at its request timeout: a verb may be a terminal session, a stream, or a
// command that runs for minutes. The tests in this file hold the pinned kcp to
// that. It is also the kcp that kcp-operator's shards run
// (resources.DefaultKCPImage), where the hub has no code of its own to make up
// for a build that lacks it.
func TestForwardedVerbsAreLongRunning(t *testing.T) {
	check := longrunning.WithStreamingCustomSubresources(kubeDefault)
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		// Add-on verbs, whatever they are called and however they are asked for.
		{http.MethodGet, "/apis/edges.railgrid.ai/v1alpha1/linuxservers/box/ssh", true},
		{http.MethodPost, "/apis/ai.railgrid.ai/v1alpha1/sessions/s1/chat", true},
		{http.MethodGet, "/apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/demo/k8s/api/v1/pods", true},
		{http.MethodGet, "/apis/edges.railgrid.ai/v1alpha1/namespaces/n/things/a/run", true},
		// An add-on's MCP server: a nameless endpoint, posted to or streamed from.
		{http.MethodPost, "/apis/edges.railgrid.ai/v1alpha1/mcp", true},
		{http.MethodGet, "/apis/agents.ai.railgrid.ai/v1alpha1/mcp", true},
		// What the stock check already knows.
		{http.MethodGet, "/apis/edges.railgrid.ai/v1alpha1/linuxservers?watch=true", true},
		{http.MethodGet, "/api/v1/namespaces/n/pods/p/exec", true},
		{http.MethodGet, "/apis/infrastructure.railgrid.ai/v1alpha1/instances/i/proxy", true},
		// Ordinary calls keep their deadline.
		{http.MethodGet, "/apis/edges.railgrid.ai/v1alpha1/linuxservers/box", false},
		{http.MethodGet, "/apis/edges.railgrid.ai/v1alpha1/linuxservers", false},
		{http.MethodPut, "/apis/edges.railgrid.ai/v1alpha1/linuxservers/box/status", false},
		{http.MethodPut, "/apis/edges.railgrid.ai/v1alpha1/things/a/scale", false},
		{http.MethodGet, "/apis/edges.railgrid.ai/v1alpha1/ui", false},
		{http.MethodGet, "/apis/edges.railgrid.ai/v1alpha1/namespaces/n/mcp", false},
		// A built-in group has no add-on endpoints.
		{http.MethodPost, "/apis/apps/v1/mcp", false},
		{http.MethodPost, "/apis/tenancy.kcp.io/v1alpha1/mcp", false},
		// kcp's own subresources keep theirs.
		{http.MethodPut, "/api/v1/namespaces/n/finalize", false},
		{http.MethodPost, "/api/v1/namespaces/n/serviceaccounts/sa/token", false},
		{http.MethodPut, "/apis/certificates.k8s.io/v1/certificatesigningrequests/c/approval", false},
		{http.MethodPost, "/apis/apps/v1/namespaces/n/deployments/d/rollback", false},
		{http.MethodPut, "/apis/tenancy.kcp.io/v1alpha1/workspaces/w/whatever", false},
		// Not a resource at all.
		{http.MethodGet, "/healthz", false},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			info, err := infoFactory.NewRequestInfo(r)
			if err != nil {
				t.Fatal(err)
			}
			if got := check(r, info); got != tc.want {
				t.Errorf("long-running = %t, want %t (subresource %q, verb %q)", got, tc.want, info.Subresource, info.Verb)
			}
		})
	}
	if longrunning.WithStreamingCustomSubresources(nil)(httptest.NewRequest(http.MethodGet, "/healthz", nil), nil) {
		t.Error("a request without request info is long-running")
	}
}

const (
	// requestTimeout stands in for kcp's --request-timeout.
	requestTimeout = time.Second
	tickEvery      = 200 * time.Millisecond
	ticks          = 10 // 2s: twice the deadline
)

// TestDeadlineOnForwardedVerbs reproduces, in process, the hops a verb takes
// on kcp: the deadline filters of kcp's handler chain, and a reverse proxy to
// the add-on, which streams for twice the deadline. With the stock check the
// deadline cuts both kinds of stream off; with kcp's own check both run to
// the end, and every tick arrives when it is written, not at the end.
func TestDeadlineOnForwardedVerbs(t *testing.T) {
	addon := httptest.NewServer(http.HandlerFunc(streamingAddon))
	t.Cleanup(addon.Close)

	for _, tc := range []struct {
		name  string
		check apirequest.LongRunningRequestCheck
		cut   bool
	}{
		{"stock check", kubeDefault, true},
		{"forwarded verbs", longrunning.WithStreamingCustomSubresources(kubeDefault), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kcp := httptest.NewServer(kcpChain(t, addon.URL, tc.check))
			t.Cleanup(kcp.Close)
			for shape, stream := range map[string]func(*testing.T, string) []time.Duration{
				"server-sent events": readEvents,
				"upgrade":            readUpgrade,
				"nameless mcp":       readMCP,
			} {
				t.Run(shape, func(t *testing.T) {
					t.Parallel()
					arrivals := stream(t, kcp.URL)
					if tc.cut {
						if len(arrivals) >= ticks {
							t.Fatalf("got all %d ticks past a %s deadline, want the stream cut off", len(arrivals), requestTimeout)
						}
						return
					}
					if len(arrivals) != ticks {
						t.Fatalf("got %d of %d ticks: the stream was cut off", len(arrivals), ticks)
					}
					assertIncremental(t, arrivals)
				})
			}
		})
	}
}

// vwPrefix is what kcp's virtual-workspace root server strips from a request
// to the APIExport virtual workspace before it parses the request
// (virtual-workspace-framework rootapiserver.getRootHandlerChain, and the
// apiexport builder's digestUrl), leaving /apis/<group>/...
const vwPrefix = "/services/apiexport/root:addons:infrastructure/infrastructure.railgrid.ai/clusters/2x8lc4bmzzzv1uqn"

// TestDeadlineThroughVirtualWorkspace reproduces an add-on calling another
// add-on's verb (sdk/verbcall): the call enters kcp's virtual-workspace root
// server, whose handler chain has a deadline and a long-running check of its
// own, and its custom-subresource storage proxies it on to the shard, whose
// chain forwards it to the add-on. Exempting the verb on the shard alone
// leaves the virtual workspace's deadline to cut it off.
func TestDeadlineThroughVirtualWorkspace(t *testing.T) {
	addon := httptest.NewServer(http.HandlerFunc(streamingAddon))
	t.Cleanup(addon.Close)
	shard := httptest.NewServer(kcpChain(t, addon.URL, longrunning.WithStreamingCustomSubresources(kubeDefault)))
	t.Cleanup(shard.Close)

	// The virtual-workspace server's own check: NewRecommendedConfig's.
	vwDefault := genericfilters.BasicLongRunningRequestCheck(sets.NewString("watch"), sets.NewString())
	for _, tc := range []struct {
		name  string
		check apirequest.LongRunningRequestCheck
		cut   bool
	}{
		{"stock virtual workspace", vwDefault, true},
		{"forwarded verbs on both", longrunning.WithStreamingCustomSubresources(vwDefault), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vw := httptest.NewServer(vwChain(t, shard.URL, tc.check))
			t.Cleanup(vw.Close)
			for shape, stream := range map[string]func(*testing.T, string) []time.Duration{
				"server-sent events": readEvents,
				"upgrade":            readUpgrade,
			} {
				t.Run(shape, func(t *testing.T) {
					t.Parallel()
					arrivals := stream(t, vw.URL+vwPrefix)
					if tc.cut {
						if len(arrivals) >= ticks {
							t.Fatalf("got all %d ticks past a %s deadline, want the stream cut off", len(arrivals), requestTimeout)
						}
						return
					}
					if len(arrivals) != ticks {
						t.Fatalf("got %d of %d ticks: the stream was cut off", len(arrivals), ticks)
					}
					assertIncremental(t, arrivals)
				})
			}
		})
	}
}

// vwChain stands in for kcp's virtual-workspace root server in front of the
// APIExport virtual workspace's custom-subresource storage: the prefix is
// stripped, the deadline filters run on what is left, and a reverse proxy
// puts the request back on the shard.
func vwChain(t *testing.T, shardURL string, check apirequest.LongRunningRequestCheck) http.Handler {
	t.Helper()
	chain := kcpChain(t, shardURL, check)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest, ok := strings.CutPrefix(r.URL.Path, vwPrefix)
		if !ok {
			http.NotFound(w, r)
			return
		}
		r.URL.Path = rest
		chain.ServeHTTP(w, r)
	})
}

// kcpChain is the part of kcp's handler chain that decides deadlines, in
// front of the reverse proxy kcp forwards a verb with.
func kcpChain(t *testing.T, addonURL string, check apirequest.LongRunningRequestCheck) http.Handler {
	t.Helper()
	target, err := url.Parse(addonURL)
	if err != nil {
		t.Fatal(err)
	}
	var handler http.Handler = &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
	handler = genericfilters.WithTimeoutForNonLongRunningRequests(handler, check)
	handler = genericapifilters.WithRequestDeadline(handler, nil, nil, check, serializer.NewCodecFactory(runtime.NewScheme()), requestTimeout)
	return genericapifilters.WithRequestInfo(handler, infoFactory)
}

// streamingAddon writes one tick per interval, as server-sent events or,
// asked to upgrade, as lines on the taken-over connection.
func streamingAddon(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Upgrade") != "" {
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "ticks")
		w.WriteHeader(http.StatusSwitchingProtocols)
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close() //nolint:errcheck
		for i := range ticks {
			time.Sleep(tickEvery)
			if _, err := fmt.Fprintf(buf, "tick %d\n", i); err != nil || buf.Flush() != nil {
				return
			}
		}
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher := http.NewResponseController(w)
	for i := range ticks {
		time.Sleep(tickEvery)
		if _, err := fmt.Fprintf(w, "data: tick %d\n\n", i); err != nil || flusher.Flush() != nil {
			return
		}
	}
}

// readEvents POSTs to a verb answering with server-sent events and returns
// when, after the request, each tick arrived.
func readEvents(t *testing.T, base string) []time.Duration {
	return readEventsAt(t, base+"/apis/ai.railgrid.ai/v1alpha1/sessions/s1/chat")
}

// readMCP POSTs to an add-on's nameless mcp endpoint, which answers a tool
// call with server-sent events.
func readMCP(t *testing.T, base string) []time.Duration {
	return readEventsAt(t, base+"/apis/edges.railgrid.ai/v1alpha1/mcp")
}

func readEventsAt(t *testing.T, target string) []time.Duration {
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	return readTicks(bufio.NewReader(resp.Body), start, "data: tick ")
}

// readUpgrade opens a verb that upgrades the connection and returns when,
// after the request, each tick arrived.
func readUpgrade(t *testing.T, base string) []time.Duration {
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck
	start := time.Now()
	fmt.Fprintf(conn, "GET %s/apis/edges.railgrid.ai/v1alpha1/linuxservers/box/ssh HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: ticks\r\n\r\n", u.Path, u.Host) //nolint:errcheck
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d, want 101", resp.StatusCode)
	}
	return readTicks(reader, start, "tick ")
}

func readTicks(reader *bufio.Reader, start time.Time, prefix string) []time.Duration {
	var arrivals []time.Duration
	for {
		line, err := reader.ReadString('\n')
		if strings.HasPrefix(line, prefix) {
			arrivals = append(arrivals, time.Since(start))
		}
		if err != nil {
			return arrivals
		}
	}
}

// assertIncremental fails unless the ticks arrived spread out as they were
// written: a proxy that buffers delivers them all at the end.
func assertIncremental(t *testing.T, arrivals []time.Duration) {
	t.Helper()
	first, last := arrivals[0], arrivals[len(arrivals)-1]
	if first > requestTimeout/2 {
		t.Errorf("first tick arrived after %s, want about %s: the response was buffered", first, tickEvery)
	}
	if spread := last - first; spread < tickEvery*(ticks-1)/2 {
		t.Errorf("ticks arrived within %s of each other, want them about %s apart: the response was buffered", spread, tickEvery)
	}
}

// kcp has two handler chains with a deadline and a check of their own: the
// mini-aggregator, the front door of /clusters/..., which takes a copy of the
// generic config; and the virtual-workspace root server, which an add-on calls
// another add-on's verb through (sdk/verbcall). This builds kcp's own config,
// as Run does, and asks both.
func TestServerConfigExemptsForwardedVerbs(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dir := t.TempDir()
	opts := serveroptions.NewOptions(dir)
	// etcd is configured but not started: building the config does not dial it.
	if err := configureEmbeddedEtcd(opts, 0, 0); err != nil {
		t.Fatal(err)
	}
	// kcp listens while it builds its config, so hand it a free port.
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	opts.GenericControlPlane.SecureServing.Listener = listener
	opts.GenericControlPlane.SecureServing.BindAddress = net.IPv4(127, 0, 0, 1)
	opts.GenericControlPlane.SecureServing.BindPort = listener.Addr().(*net.TCPAddr).Port
	// Unset, kcp looks for the host's default route, which a sandbox may lack.
	opts.GenericControlPlane.GenericServerRunOptions.AdvertiseAddress = net.IPv4(127, 0, 0, 1)
	completed, err := opts.Complete(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	config, err := server.NewConfig(ctx, *completed)
	if err != nil {
		t.Fatal(err)
	}
	if config.OptionalVirtual == nil {
		t.Fatal("kcp was configured without its virtual-workspace server")
	}

	for chain, check := range map[string]apirequest.LongRunningRequestCheck{
		"front door":        config.MiniAggregator.GenericConfig.LongRunningFunc,
		"virtual workspace": config.OptionalVirtual.Generic.LongRunningFunc,
	} {
		for path, want := range map[string]bool{
			"/apis/infrastructure.railgrid.ai/v1alpha1/instances/shop-dev/exec": true,
			"/apis/agents.ai.railgrid.ai/v1alpha1/agents/a/events":              true,
			"/apis/agents.ai.railgrid.ai/v1alpha1/mcp":                          true,
			"/apis/infrastructure.railgrid.ai/v1alpha1/instances/shop-dev":      false,
		} {
			r := httptest.NewRequest(http.MethodPost, path, nil)
			info, err := infoFactory.NewRequestInfo(r)
			if err != nil {
				t.Fatal(err)
			}
			if got := check(r, info); got != want {
				t.Errorf("%s: %s: long-running = %t, want %t", chain, path, got, want)
			}
		}
	}
}
