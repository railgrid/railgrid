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

package revdial

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/function61/holepunch-server/pkg/wsconnadapter"
	"github.com/gorilla/websocket"
)

// agentIdle is how long the test's agent keeps a connection nobody uses.
const agentIdle = 100 * time.Millisecond

type dialFunc func(context.Context, string) (*websocket.Conn, *http.Response, error)

// newTunnel connects a Listener serving "ok" to a Dialer. wrap stands
// between the Listener and the pick-up connections it opens.
func newTunnel(t *testing.T, wrap func(dialFunc) dialFunc) *Dialer {
	t.Helper()
	upgrader := websocket.Upgrader{}
	dialers := make(chan *Dialer, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/control", func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		d := NewDialer(wsconnadapter.New(c), "/pickup?scope=x")
		dialers <- d
		<-d.Done()
	})
	mux.Handle("/pickup", ConnHandler(upgrader))
	hub := httptest.NewServer(mux)
	t.Cleanup(hub.Close)
	base := "ws" + strings.TrimPrefix(hub.URL, "http")

	control, _, err := websocket.DefaultDialer.Dial(base+"/control", nil)
	if err != nil {
		t.Fatalf("control connection: %v", err)
	}
	ln := NewListener(wsconnadapter.New(control), wrap(func(ctx context.Context, path string) (*websocket.Conn, *http.Response, error) {
		return websocket.DefaultDialer.DialContext(ctx, base+path, nil)
	}))
	agent := &http.Server{
		ReadHeaderTimeout: agentIdle,
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }),
	}
	go agent.Serve(ln) //nolint:errcheck
	t.Cleanup(func() { _ = agent.Close() })

	d := <-dialers
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// get sends one request over a connection of its own.
func get(d *Dialer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := d.Dial(ctx)
	if err != nil {
		return err
	}
	defer c.Close() //nolint:errcheck
	req, err := http.NewRequest(http.MethodGet, "http://agent/", nil)
	if err != nil {
		return err
	}
	if err := req.Write(c); err != nil {
		return err
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func waiting(d *Dialer) int {
	d.pickupsMu.Lock()
	defer d.pickupsMu.Unlock()
	return len(d.pickups)
}

// A Dial that gives up leaves its connection behind. A later Dial must not be
// handed that one: the agent closes it after a while, and every call after a
// quiet period would fail until the tunnel reconnects.
func TestDialIsNotHandedAnAbandonedConnection(t *testing.T) {
	arrive := make(chan struct{})
	pickedUp := make(chan error, 1)
	d := newTunnel(t, func(dial dialFunc) dialFunc {
		first := make(chan bool, 1)
		first <- true
		return func(ctx context.Context, path string) (*websocket.Conn, *http.Response, error) {
			select {
			case <-first:
				<-arrive
				c, resp, err := dial(ctx, path)
				pickedUp <- err
				return c, resp, err
			default:
				return dial(ctx, path)
			}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := d.Dial(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Dial = %v, want the deadline", err)
	}
	close(arrive)
	if err := <-pickedUp; err == nil {
		t.Error("a pick-up nobody waits for was accepted")
	}

	for i := range 3 {
		time.Sleep(2 * agentIdle)
		if err := get(d); err != nil {
			t.Fatalf("call %d after an abandoned one: %v", i+1, err)
		}
	}
	if n := waiting(d); n != 0 {
		t.Errorf("%d dials still registered", n)
	}
}

// The failure of a pick-up whose Dial gave up belongs to nobody: it must
// neither fail a later Dial nor stop the control connection being read.
func TestDialIsNotHandedAnAbandonedFailure(t *testing.T) {
	fail := make(chan struct{})
	d := newTunnel(t, func(dial dialFunc) dialFunc {
		first := make(chan bool, 1)
		first <- true
		return func(ctx context.Context, path string) (*websocket.Conn, *http.Response, error) {
			select {
			case <-first:
				<-fail
				return nil, nil, errors.New("no route to hub")
			default:
				return dial(ctx, path)
			}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := d.Dial(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Dial = %v, want the deadline", err)
	}
	close(fail)
	time.Sleep(agentIdle)
	if err := get(d); err != nil {
		t.Fatalf("call after an abandoned failure: %v", err)
	}
}

func TestDialReportsItsOwnPickupFailure(t *testing.T) {
	d := newTunnel(t, func(dialFunc) dialFunc {
		return func(context.Context, string) (*websocket.Conn, *http.Response, error) {
			return nil, nil, errors.New("no route to hub")
		}
	})
	if err := get(d); err == nil || !strings.Contains(err.Error(), "no route to hub") {
		t.Fatalf("Dial = %v, want the listener's failure", err)
	}
}

// A connection handed over at the moment its Dial gives up is closed.
func TestForgetPickupClosesAnUntakenConnection(t *testing.T) {
	d := &Dialer{pickups: map[string]chan pickup{}}
	id, result := d.expectPickup()
	ours, theirs := net.Pipe()
	defer theirs.Close() //nolint:errcheck
	if !d.settlePickup(id, pickup{conn: ours}) {
		t.Fatal("nobody was waiting")
	}
	d.forgetPickup(id, result)
	_ = theirs.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := theirs.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("read = %v, want EOF from a closed connection", err)
	}
}
