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

// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package revdial implements a Dialer and Listener which work together
// to turn an accepted connection (for instance, a Hijacked HTTP request) into
// a Dialer which can then create net.Conns connecting back to the original
// dialer, which then gets a net.Listener accepting those conns.
//
// This is basically a very minimal SOCKS5 client & server.
//
// The motivation is that sometimes you want to run a server on a
// machine deep inside a NAT. Rather than connecting to the machine
// directly (which you can't, because of the NAT), you have the
// sequestered machine connect out to a public machine. Both sides
// then use revdial and the public machine can become a client for the
// NATed machine.
package revdial

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/function61/holepunch-server/pkg/wsconnadapter"
	"github.com/gorilla/websocket"
)

// dialerUniqParam is the parameter name of the GET URL form value
// containing the Dialer's random unique ID.
const dialerUniqParam = "revdial.dialer"

// pickupParam is the parameter name of the GET URL form value containing the
// ID of the Dial call a pick-up connection answers. The Listener treats the
// pick-up path as opaque and echoes it, so only the Dialer's side reads it.
const pickupParam = "revdial.pickup"

// dialerPingInterval is used to ensure we are sending constant pings
const dialerPingInterval = 18 * time.Second

// listenerReadTimeout is how long the hub-side Listener waits for a control
// message (keep-alive or conn-ready) before considering the tunnel dead.
// It must be comfortably larger than dialerPingInterval to tolerate network
// jitter and Cloudflare proxy buffering.
const listenerReadTimeout = 60 * time.Second

// The Dialer can create new connections.
type Dialer struct {
	conn       net.Conn // hijacked client conn
	path       string   // e.g. "/proxy"
	uniqID     string
	pickupPath string // path + uniqID: "/proxy?revdial.dialer="+uniqID

	connReady chan string // pick-up path to ask the peer to connect to
	donec     chan struct{}
	closeOnce sync.Once

	// pickups holds the Dial calls waiting for their connection, by pick-up
	// ID. A connection is handed only to the call that asked for it: one that
	// arrives after its call gave up is closed, never kept for a later call.
	pickupsMu sync.Mutex
	pickups   map[string]chan pickup

	// lastPongMu guards lastPong, which records the time of the most recent
	// "pong" received from the peer. Callers (e.g. hub heartbeat reporters)
	// use this as a positive liveness signal: a recent pong means the tunnel
	// was end-to-end healthy at that moment.
	lastPongMu sync.RWMutex
	lastPong   time.Time
}

// pickup is the outcome of one Dial: the connection, or why the peer could
// not open it.
type pickup struct {
	conn net.Conn
	err  error
}

var (
	dmapMu  sync.Mutex
	dialers = map[string]*Dialer{}
)

// NewDialer returns the side of the connection which will initiate
// new connections. This will typically be the side which did the HTTP
// Hijack. The connection is (typically) the hijacked HTTP client
// connection. The connPath is the HTTP path and optional query (but
// without scheme or host) on the dialer where the ConnHandler is
// mounted.
func NewDialer(c net.Conn, connPath string) *Dialer {
	d := &Dialer{
		path:      connPath,
		uniqID:    newUniqID(),
		conn:      c,
		donec:     make(chan struct{}),
		connReady: make(chan string),
		pickups:   map[string]chan pickup{},
		// Seed lastPong with creation time: we only enter NewDialer after a
		// successful WebSocket upgrade, so the peer was alive a moment ago.
		lastPong: time.Now(),
	}

	join := "?"
	if strings.Contains(connPath, "?") {
		join = "&"
	}
	d.pickupPath = connPath + join + dialerUniqParam + "=" + d.uniqID
	d.register()
	go func() { _ = d.serve() }()
	return d
}

func newUniqID() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return fmt.Sprintf("%x", buf)
}

func (d *Dialer) register() {
	dmapMu.Lock()
	defer dmapMu.Unlock()
	dialers[d.uniqID] = d
}

func (d *Dialer) unregister() {
	dmapMu.Lock()
	defer dmapMu.Unlock()
	delete(dialers, d.uniqID)
}

// Done returns a channel which is closed when d is closed (either by
// this process on purpose, by a local error, or close or error from
// the peer).
func (d *Dialer) Done() <-chan struct{} { return d.donec }

// LastPong returns the time of the most recent "pong" received from the peer,
// or the dialer's creation time if no pong has been received yet. Callers can
// use this as a positive liveness signal — if it falls too far behind
// time.Now(), the tunnel is silently dead even if Done() has not yet fired.
func (d *Dialer) LastPong() time.Time {
	d.lastPongMu.RLock()
	defer d.lastPongMu.RUnlock()
	return d.lastPong
}

// IsClosed reports whether the Dialer has been closed.
func (d *Dialer) IsClosed() bool {
	select {
	case <-d.donec:
		return true
	default:
		return false
	}
}

// Close closes the Dialer.
func (d *Dialer) Close() error {
	d.closeOnce.Do(d.close)
	return nil
}

func (d *Dialer) close() {
	d.unregister()
	d.conn.Close() //nolint:errcheck
	close(d.donec)
}

// Dial creates a new connection back to the Listener.
func (d *Dialer) Dial(ctx context.Context) (net.Conn, error) {
	id, result := d.expectPickup()
	defer d.forgetPickup(id, result)

	// First, tell serve that we want a connection:
	select {
	case d.connReady <- d.pickupPath + "&" + pickupParam + "=" + id:
	case <-d.donec:
		return nil, errors.New("revdial.Dialer closed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	// Then pick it up:
	select {
	case p := <-result:
		return p.conn, p.err
	case <-d.donec:
		return nil, errors.New("revdial.Dialer closed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// expectPickup registers a Dial call as waiting for a pick-up.
func (d *Dialer) expectPickup() (string, chan pickup) {
	id := newUniqID()
	// Buffered, so that settling a pick-up never waits for its Dial call.
	result := make(chan pickup, 1)
	d.pickupsMu.Lock()
	defer d.pickupsMu.Unlock()
	d.pickups[id] = result
	return id, result
}

// forgetPickup ends a Dial call's wait. A connection that was handed over
// but not taken, because the call gave up at the same moment, is closed.
func (d *Dialer) forgetPickup(id string, result chan pickup) {
	d.pickupsMu.Lock()
	delete(d.pickups, id)
	d.pickupsMu.Unlock()
	select {
	case p := <-result:
		if p.conn != nil {
			p.conn.Close() //nolint:errcheck
		}
	default:
	}
}

// awaitsPickup reports whether a Dial call is still waiting for pick-up id.
func (d *Dialer) awaitsPickup(id string) bool {
	d.pickupsMu.Lock()
	defer d.pickupsMu.Unlock()
	_, ok := d.pickups[id]
	return ok
}

// settlePickup hands p to the Dial call waiting for pick-up id, and reports
// whether there was one. It never blocks.
func (d *Dialer) settlePickup(id string, p pickup) bool {
	d.pickupsMu.Lock()
	defer d.pickupsMu.Unlock()
	result, ok := d.pickups[id]
	if !ok {
		return false
	}
	delete(d.pickups, id)
	result <- p
	return true
}

// pickupIDFromPath reads the pick-up ID out of the path a Listener echoes.
func pickupIDFromPath(path string) string {
	u, err := url.Parse(path)
	if err != nil {
		return ""
	}
	return u.Query().Get(pickupParam)
}

// serve blocks and runs the control message loop, keeping the peer
// alive and notifying the peer when new connections are available.
func (d *Dialer) serve() error {
	defer d.Close() //nolint:errcheck
	go func() {
		defer d.Close() //nolint:errcheck
		br := bufio.NewReader(d.conn)
		for {
			// Apply a read deadline so the agent detects a dead hub-side
			// connection (e.g. Cloudflare silently dropped it). We expect
			// at least a "pong" response within this window.
			_ = d.conn.SetReadDeadline(time.Now().Add(listenerReadTimeout))
			line, err := br.ReadSlice('\n')
			if err != nil {
				log.Printf("revdial.Dialer: read error (tunnel dead?): %v", err)
				return
			}
			var msg controlMsg
			if err := json.Unmarshal(line, &msg); err != nil {
				log.Printf("revdial.Dialer read invalid JSON: %q: %v", line, err)
				return
			}
			switch msg.Command {
			case "pong":
				// Peer confirmed it is alive — record the timestamp so callers
				// can use it as a positive liveness signal.
				d.lastPongMu.Lock()
				d.lastPong = time.Now()
				d.lastPongMu.Unlock()
			case "pickup-failed":
				err := fmt.Errorf("revdial listener failed to pick up connection: %v", msg.Err)
				// Nobody is told when the Dial call has given up already.
				d.settlePickup(pickupIDFromPath(msg.ConnPath), pickup{err: err})
			}
		}
	}()
	for {
		if err := d.sendMessage(controlMsg{Command: "keep-alive"}); err != nil {
			return err
		}

		t := time.NewTimer(dialerPingInterval)
		select {
		case <-t.C:
			continue
		case connPath := <-d.connReady:
			t.Stop()
			if err := d.sendMessage(controlMsg{
				Command:  "conn-ready",
				ConnPath: connPath,
			}); err != nil {
				return err
			}
		case <-d.donec:
			t.Stop()
			return errors.New("revdial.Dialer closed")
		}
	}
}

func (d *Dialer) sendMessage(m controlMsg) error {
	j, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_ = d.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	j = append(j, '\n')
	_, err = d.conn.Write(j)
	_ = d.conn.SetWriteDeadline(time.Time{})
	return err
}

// NewListener returns a new Listener, accepting connections which
// arrive from the provided server connection, which should be after
// any necessary authentication (usually after an HTTP exchange).
//
// The provided dialServer func is responsible for connecting back to
// the server and doing TLS setup.
func NewListener(serverConn net.Conn, dialServer func(context.Context, string) (*websocket.Conn, *http.Response, error)) *Listener {
	ln := &Listener{
		sc:    serverConn,
		dial:  dialServer,
		connc: make(chan net.Conn, 8), // arbitrary
		donec: make(chan struct{}),
	}
	go ln.run()
	return ln
}

var _ net.Listener = (*Listener)(nil)

// Listener is a net.Listener, returning new connections which arrive
// from a corresponding Dialer.
type Listener struct {
	sc     net.Conn
	connc  chan net.Conn
	donec  chan struct{}
	dial   func(context.Context, string) (*websocket.Conn, *http.Response, error)
	writec chan<- []byte

	mu      sync.Mutex // guards below, closing connc, and writing to rw
	readErr error
	closed  bool
}

type controlMsg struct {
	Command  string `json:"command,omitempty"`  // "keep-alive", "pong", "conn-ready", "pickup-failed"
	ConnPath string `json:"connPath,omitempty"` // conn pick-up URL path for "conn-url", "pickup-failed"
	Err      string `json:"err,omitempty"`
}

// run reads control messages from the public server forever until the connection dies, which
// then closes the listener.
func (ln *Listener) run() {
	defer ln.Close() //nolint:errcheck

	// Write loop
	writec := make(chan []byte, 8)
	ln.writec = writec
	go func() {
		for {
			select {
			case <-ln.donec:
				return
			case msg := <-writec:
				if _, err := ln.sc.Write(msg); err != nil {
					log.Printf("revdial.Listener: error writing message to server: %v", err)
					ln.Close() //nolint:errcheck
					return
				}
			}
		}
	}()

	// Read loop — apply a read deadline so the hub detects dead tunnels even
	// when the TCP connection is silently dropped (e.g. by Cloudflare).
	br := bufio.NewReader(ln.sc)
	for {
		_ = ln.sc.SetReadDeadline(time.Now().Add(listenerReadTimeout))
		line, err := br.ReadSlice('\n')
		if err != nil {
			log.Printf("revdial.Listener: read error (tunnel dead?): %v", err)
			return
		}
		var msg controlMsg
		if err := json.Unmarshal(line, &msg); err != nil {
			log.Printf("revdial.Listener read invalid JSON: %q: %v", line, err)
			return
		}
		switch msg.Command {
		case "keep-alive":
			// Agent is alive — send pong so the agent can also verify the
			// connection is bidirectionally healthy.
			ln.sendMessage(controlMsg{Command: "pong"})
		case "conn-ready":
			go ln.grabConn(msg.ConnPath)
		default:
			// Ignore unknown messages
		}
	}
}

func (ln *Listener) sendMessage(m controlMsg) {
	j, err := json.Marshal(m)
	if err != nil {
		return // Just return on error, can't send invalid json
	}
	j = append(j, '\n')
	ln.writec <- j
}

func (ln *Listener) grabConn(path string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	wsConn, resp, err := ln.dial(ctx, path)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close() //nolint:errcheck
	}
	if err != nil {
		ln.sendMessage(controlMsg{Command: "pickup-failed", ConnPath: path, Err: err.Error()})
		return
	}

	failPickup := func(err error) {
		wsConn.Close() //nolint:errcheck
		log.Printf("revdial.Listener: failed to pick up connection to %s: %v", path, err)
		ln.sendMessage(controlMsg{Command: "pickup-failed", ConnPath: path, Err: err.Error()})
	}

	if resp.StatusCode != http.StatusSwitchingProtocols {
		failPickup(fmt.Errorf("non-101 response %v", resp.Status))
		return
	}

	select {
	case ln.connc <- wsconnadapter.New(wsConn):
	case <-ln.donec:
	}
}

// Closed reports whether the listener has been closed.
func (ln *Listener) Closed() bool {
	ln.mu.Lock()
	defer ln.mu.Unlock()
	return ln.closed
}

// Accept blocks and returns a new connection, or an error.
func (ln *Listener) Accept() (net.Conn, error) {
	c, ok := <-ln.connc
	if !ok {
		ln.mu.Lock()
		err, closed := ln.readErr, ln.closed
		ln.mu.Unlock()
		if err != nil && !closed {
			return nil, fmt.Errorf("revdial: Listener closed; %v", err)
		}
		return nil, ErrListenerClosed
	}
	return c, nil
}

// ErrListenerClosed is returned by Accept after Close has been called.
var ErrListenerClosed = errors.New("revdial: Listener closed")

// Close closes the Listener, making future Accept calls return an
// error.
func (ln *Listener) Close() error {
	ln.mu.Lock()
	defer ln.mu.Unlock()
	if ln.closed {
		return nil
	}
	go ln.sc.Close() //nolint:errcheck
	ln.closed = true
	close(ln.connc)
	close(ln.donec)
	return nil
}

// Addr returns a dummy address. This exists only to conform to the
// net.Listener interface.
func (ln *Listener) Addr() net.Addr { return fakeAddr{} }

type fakeAddr struct{}

func (fakeAddr) Network() string { return "revdial" }
func (fakeAddr) String() string  { return "revdialconn" }

// ConnHandler returns the HTTP handler that needs to be mounted somewhere
// that the Listeners can dial out and get to. A dialer to connect to it
// is given to NewListener and the path to reach it is given to NewDialer
// to use in messages to the listener.
func ConnHandler(upgrader websocket.Upgrader) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialerUniq := r.FormValue(dialerUniqParam)

		dmapMu.Lock()
		d, ok := dialers[dialerUniq]
		dmapMu.Unlock()
		if !ok {
			http.Error(w, "unknown dialer", http.StatusInternalServerError)
			return
		}

		// Refuse a pick-up whose Dial call has given up, before upgrading it.
		id := r.FormValue(pickupParam)
		if !d.awaitsPickup(id) {
			http.Error(w, "nobody is waiting for this connection", http.StatusGone)
			return
		}

		wsConn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			http.Error(w, "unknown dialer", http.StatusInternalServerError)
			return
		}

		conn := wsconnadapter.New(wsConn)
		if !d.settlePickup(id, pickup{conn: conn}) {
			conn.Close() //nolint:errcheck
		}
	})
}
