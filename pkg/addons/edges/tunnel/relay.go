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
	"bufio"
	"context"
	"crypto/subtle"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/utils/wsutil"
	"github.com/railgrid/railgrid/pkg/addons/sdk/revdial"
)

// relayPath is the internal-listener endpoint that bridges a raw stream onto
// a locally held tunnel.
const relayPath = "/relay"

// relayUpgradeProto marks the 101 handshake so a misrouted HTTP client gets a
// clean error instead of half a byte stream.
const relayUpgradeProto = "railgrid-tunnel-relay"

// remoteDialer opens connections to an edge whose tunnel is held by a peer
// replica, by relaying through that peer's internal listener.
type remoteDialer struct {
	addr  string // peer relay address ("ip:internalPort")
	key   string // edge conn key
	token string // the add-on's own bearer, which peers present
}

func (d *remoteDialer) Dial(ctx context.Context) (net.Conn, error) {
	var nd net.Dialer
	conn, err := nd.DialContext(ctx, "tcp", d.addr)
	if err != nil {
		return nil, fmt.Errorf("dialing peer replica %s: %w", d.addr, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		// Bound the handshake; cleared once the stream is established.
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	}
	req := fmt.Sprintf("GET %s?key=%s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: Upgrade\r\nUpgrade: %s\r\n\r\n",
		relayPath, url.QueryEscape(d.key), d.addr, d.token, relayUpgradeProto)
	if _, err := io.WriteString(conn, req); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("relay handshake write to %s: %w", d.addr, err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("relay handshake read from %s: %w", d.addr, err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("peer replica %s refused relay for %s: %s %s", d.addr, d.key, resp.Status, strings.TrimSpace(string(msg)))
	}
	_ = conn.SetDeadline(time.Time{})
	return &relayConn{Conn: conn, r: br}, nil
}

// relayConn drains bytes the handshake reader buffered past the 101 before
// reading from the socket.
type relayConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *relayConn) Read(p []byte) (int, error) {
	if c.r.Buffered() > 0 {
		return c.r.Read(p)
	}
	return c.Conn.Read(p)
}

// ReplicaID is this replica's name when tunnels are routed between replicas,
// and "" when there is one replica. A routed replica tells its agents to open
// their pick-up connections at a path that names it.
func (c *ConnManager) ReplicaID() string {
	reg, token := c.getRegistry()
	if reg == nil || token == "" {
		return ""
	}
	return reg.ReplicaID()
}

// NewDialer wraps an agent's control connection in the dialer that opens
// connections back to it. To open one the dialer asks the agent, over the
// control connection, to connect to a pick-up path: route, or
// route + "/{replica}" when tunnels are routed, so that the pick-up reaches
// the replica holding this dialer. The path carries which edge it is for.
func (c *ConnManager) NewDialer(conn net.Conn, route, cluster, resource, name string) *revdial.Dialer {
	if replica := c.ReplicaID(); replica != "" {
		route += "/" + replica
	}
	scope := url.Values{}
	scope.Set("railgrid.agent.cluster", cluster)
	scope.Set("railgrid.agent.resource", resource)
	scope.Set("railgrid.agent.name", name)
	return revdial.NewDialer(conn, route+"?"+scope.Encode())
}

// PickupRouter serves the replica-addressed pick-up path, route + "/{replica}".
// An agent's pick-up connection has to reach the replica that holds its
// tunnel, because the dialer waiting for it lives in that process. A pick-up
// for this replica goes to local; one for a peer is forwarded to it.
func (c *ConnManager) PickupRouter(route string, local http.Handler) http.Handler {
	logger := klog.Background().WithName("tunnel-pickup")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		replicaID := strings.TrimPrefix(r.URL.Path, route+"/")
		if replicaID == "" || strings.Contains(replicaID, "/") {
			http.Error(w, "invalid pickup path", http.StatusBadRequest)
			return
		}
		reg, _ := c.getRegistry()
		if reg == nil || replicaID == c.ReplicaID() {
			local.ServeHTTP(w, r)
			return
		}
		addr, ok := reg.ReplicaAddr(r.Context(), replicaID)
		if !ok {
			logger.Info("pickup for unknown or dead replica", "replica", replicaID)
			http.Error(w, "unknown replica", http.StatusBadGateway)
			return
		}
		target := &url.URL{Scheme: "http", Host: addr}
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(target)
				pr.Out.URL.Path = internalPickupPath
			},
		}
		proxy.ServeHTTP(w, r)
	})
}

// internalPickupPath is where a peer forwards a pick-up connection to.
const internalPickupPath = "/agent-pickup"

// InternalHandler is the pod-to-pod surface, served on a listener that is
// never exposed: the relay a peer dials a tunnel through, and the pick-up
// connections a peer forwards. The dialer id in a pick-up's query is the
// capability, as on the public path.
func (c *ConnManager) InternalHandler() http.Handler {
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return wsutil.CheckSameOrAllowedOrigin(r, []url.URL{})
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc(relayPath, c.relayHandler())
	mux.Handle(internalPickupPath, revdial.ConnHandler(upgrader))
	return mux
}

// relayHandler lets a peer replica dial a tunnel this replica holds. The peer
// presents the add-on's own token; the two byte streams are then joined.
func (c *ConnManager) relayHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, token := c.getRegistry()
		if token == "" || subtle.ConstantTimeCompare([]byte(BearerToken(r)), []byte(token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		key := r.URL.Query().Get("key")
		if key == "" {
			http.Error(w, "missing key", http.StatusBadRequest)
			return
		}
		dialer, ok := c.LoadLocal(key)
		if !ok {
			http.Error(w, "no local tunnel for key", http.StatusBadGateway)
			return
		}
		down, err := dialer.Dial(r.Context())
		if err != nil {
			http.Error(w, "tunnel dial failed: "+err.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = down.Close()
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		up, bufrw, err := hj.Hijack()
		if err != nil {
			_ = down.Close()
			return
		}
		_, _ = bufrw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + relayUpgradeProto + "\r\n\r\n")
		_ = bufrw.Flush()

		logger := klog.Background().WithName("tunnel-relay").WithValues("key", key)
		logger.V(4).Info("relay stream open")
		done := make(chan struct{}, 2)
		go func() {
			// Bytes the peer sent right behind its handshake are already in
			// the buffer.
			if n := bufrw.Reader.Buffered(); n > 0 {
				buffered, _ := bufrw.Peek(n)
				_, _ = down.Write(buffered)
				_, _ = bufrw.Discard(n)
			}
			_, _ = io.Copy(down, up)
			done <- struct{}{}
		}()
		go func() {
			_, _ = io.Copy(up, down)
			done <- struct{}{}
		}()
		<-done
		_ = up.Close()
		_ = down.Close()
		<-done
		logger.V(4).Info("relay stream closed")
	}
}

// BearerToken reads the bearer from the Authorization header and nowhere
// else. There is no "?token=" fallback: a bearer in a query string is a bearer
// in every access log on the way here.
func BearerToken(r *http.Request) string {
	scheme, token, ok := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// StoreDialer registers d as the tunnel of key without claiming it in the
// registry. It is for tests of what dials through a tunnel.
func (c *ConnManager) StoreDialer(key string, d Dialer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dials[key] = d
}
