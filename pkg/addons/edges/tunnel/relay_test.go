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

package tunnel

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/railgrid/railgrid/pkg/addons/sdk/revdial"
)

// pipeAgent fakes the agent side of a locally held tunnel: every Dial hands
// back one end of a net.Pipe and the "agent" echoes everything it reads.
type pipeAgent struct{}

func (pipeAgent) Dial(ctx context.Context) (net.Conn, error) {
	local, remote := net.Pipe()
	go func() {
		_, _ = io.Copy(remote, remote) // echo
		_ = remote.Close()
	}()
	return local, nil
}

// relayServer runs the owner-side relay over a real TCP listener with a fake
// locally held tunnel, returning the relay address.
func relayServer(t *testing.T, c *ConnManager) string {
	t.Helper()
	srv := httptest.NewServer(c.relayHandler())
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// newRelayTestServer is a replica's tunnels, with the token its peers present.
func newRelayTestServer(t *testing.T, token string) *ConnManager {
	t.Helper()
	c := NewConnManager()
	c.relayToken = token
	return c
}

func TestRelayRoundTrip(t *testing.T) {
	owner := newRelayTestServer(t, "shared-token")

	// The relay only serves LOCALLY held tunnels; inject a live one by
	// storing a real revdial dialer is heavy, so go through the map with a
	// fake — the relay handler only needs Dial.
	const key = "kubernetesclusters/cl-1/edge-1/uid-1"
	owner.StoreDialer(key, pipeAgent{})

	addr := relayServer(t, owner)

	d := &remoteDialer{addr: addr, key: key, token: "shared-token"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := d.Dial(ctx)
	if err != nil {
		t.Fatalf("remote dial: %v", err)
	}
	defer conn.Close() //nolint:errcheck

	payload := []byte("kubectl get pods --through-the-relay")
	if _, err := conn.Write(payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := make([]byte, len(payload))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("echo = %q, want %q", got, payload)
	}
}

func TestRelayRefusesBadTokenAndUnknownKey(t *testing.T) {
	owner := newRelayTestServer(t, "shared-token")
	owner.StoreDialer("kubernetesclusters/cl-1/edge-1/uid-1", pipeAgent{})
	addr := relayServer(t, owner)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	bad := &remoteDialer{addr: addr, key: "kubernetesclusters/cl-1/edge-1/uid-1", token: "wrong"}
	if _, err := bad.Dial(ctx); err == nil {
		t.Fatal("relay accepted a wrong bearer token")
	}
	missing := &remoteDialer{addr: addr, key: "kubernetesclusters/cl-1/edge-9", token: "shared-token"}
	if _, err := missing.Dial(ctx); err == nil {
		t.Fatal("relay accepted a key it does not hold")
	}
}

// Pickup routing: the local replica serves pickups itself; a peer-addressed
// pickup is forwarded to the peer's internal listener, an unknown replica 502s.
func TestServePickupDispatch(t *testing.T) {
	s := newRelayTestServer(t, "shared-token")

	localHits := 0
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localHits++
		w.WriteHeader(http.StatusTeapot) // sentinel
	})
	// The replica is what follows .../proxy/pickup/ in the verb's path.
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServePickup(w, r, strings.TrimPrefix(r.URL.Path, "/agent/proxy/"), local)
	})

	// Without a registry every pickup is local (single-replica mode).
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/agent/proxy/replica-a?revdial.dialer=abc", nil))
	if localHits != 1 || rec.Code != http.StatusTeapot {
		t.Fatalf("self pickup: hits=%d code=%d, want local dispatch", localHits, rec.Code)
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/agent/proxy/replica-b?revdial.dialer=abc", nil))
	if localHits != 2 {
		t.Fatal("registry-less router must serve every pickup locally")
	}

	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/agent/proxy/", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty replica segment = %d, want 400", rec.Code)
	}
}

// Exercise the production dialer and real revdial control protocol, then send
// its advertised pickup through another replica to the owner's internal handler.
// Successful bidirectional bytes prove the random dialer capability survived
// alongside the scope; parsing a hand-built URL would miss that integration.
func TestScopedAgentPickupWireThroughPeer(t *testing.T) {
	const cluster = "consumer-cluster"
	const resource = "kubernetesclusters"
	const edge = "edge.with-dots"
	const bearer = "Bearer issued-agent-token"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	owner := newRelayTestServer(t, "provider-peer-token")
	peer := newRelayTestServer(t, "provider-peer-token")
	type receivedPickup struct{ path, rawQuery, authorization string }
	received := make(chan receivedPickup, 1)
	internal := owner.InternalHandler()
	ownerHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- receivedPickup{r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")}
		internal.ServeHTTP(w, r)
	}))
	defer ownerHTTP.Close()
	cs := kubefake.NewClientset()
	ownerRegistry := testRegistry("owner-replica", ownerHTTP.Listener.Addr().String(), cs, time.Now)
	peerRegistry := testRegistry("peer-replica", "unused-peer-address", cs, time.Now)
	owner.SetRegistry(ownerRegistry, "provider-peer-token")
	peer.SetRegistry(peerRegistry, "provider-peer-token")
	ownerRegistry.RenewOwned(ctx, nil, nil)
	peerLocal := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("pickup incorrectly dispatched to non-owning replica")
		w.WriteHeader(http.StatusTeapot)
	})
	peerHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer.ServePickup(w, r, strings.TrimPrefix(r.URL.Path, "/agent/proxy/"), peerLocal)
	}))
	defer peerHTTP.Close()
	control, agentControl := net.Pipe()
	dialer := owner.NewDialer(control, "/agent/proxy", cluster, resource, edge)
	defer dialer.Close() //nolint:errcheck
	advertised := make(chan string, 1)
	listener := revdial.NewListener(agentControl, func(ctx context.Context, path string) (*websocket.Conn, *http.Response, error) {
		advertised <- path
		return websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(peerHTTP.URL, "http")+path, http.Header{"Authorization": {bearer}})
	})
	defer listener.Close() //nolint:errcheck
	type acceptedConn struct {
		conn net.Conn
		err  error
	}
	accepted := make(chan acceptedConn, 1)
	go func() { conn, err := listener.Accept(); accepted <- acceptedConn{conn, err} }()
	providerConn, err := dialer.Dial(ctx)
	if err != nil {
		t.Fatalf("pickup handshake through peer: %v", err)
	}
	defer providerConn.Close() //nolint:errcheck
	var agentConn net.Conn
	select {
	case result := <-accepted:
		if result.err != nil {
			t.Fatal(result.err)
		}
		agentConn = result.conn
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer agentConn.Close() //nolint:errcheck
	parsed, err := url.Parse(<-advertised)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Path != "/agent/proxy/owner-replica" {
		t.Fatalf("replica pickup path %q", parsed.Path)
	}
	query := parsed.Query()
	for key, want := range map[string]string{"railgrid.agent.cluster": cluster, "railgrid.agent.resource": resource, "railgrid.agent.name": edge} {
		if len(query[key]) != 1 || query.Get(key) != want {
			t.Errorf("wire pickup %s=%v, want %q", key, query[key], want)
		}
	}
	if len(query["revdial.dialer"]) != 1 || query.Get("revdial.dialer") == "" {
		t.Fatal("missing real dialer capability")
	}
	ownerRequest := <-received
	if ownerRequest.path != "/agent-pickup" || ownerRequest.rawQuery != parsed.RawQuery || ownerRequest.authorization != bearer {
		t.Fatalf("peer lost pickup scope or agent header: %+v", ownerRequest)
	}
	for _, direction := range []struct {
		from, to net.Conn
		payload  string
	}{{providerConn, agentConn, "request through scoped pickup"}, {agentConn, providerConn, "response through scoped pickup"}} {
		writeResult := make(chan error, 1)
		go func() { _, err := io.WriteString(direction.from, direction.payload); writeResult <- err }()
		_ = direction.to.SetReadDeadline(time.Now().Add(5 * time.Second))
		got := make([]byte, len(direction.payload))
		if _, err := io.ReadFull(direction.to, got); err != nil {
			t.Fatal(err)
		}
		if err := <-writeResult; err != nil {
			t.Fatal(err)
		}
		if string(got) != direction.payload {
			t.Fatalf("pickup payload=%q", got)
		}
	}
}
