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
	"net"
	"sync"
)

// The connections a tunnel opens (an SSH session, a kubectl stream, a
// harness call, a peer's relay) are separate sockets picked up by the agent,
// not part of the tunnel's control connection, so closing the tunnel's
// revdial.Dialer does not end them. A deleted edge must not keep a session
// that was open when it was deleted, so the ConnManager tracks every
// connection dialled through a tunnel it holds, and CloseLocal closes them
// with the tunnel.

// streams is the connections open through each local tunnel, by key.
type streams struct {
	mu   sync.Mutex
	open map[string]map[*trackedConn]struct{}
}

// track records conn as open through the tunnel for key until it closes.
func (s *streams) track(key string, conn net.Conn) net.Conn {
	tc := &trackedConn{Conn: conn, key: key, streams: s}
	s.mu.Lock()
	if s.open == nil {
		s.open = map[string]map[*trackedConn]struct{}{}
	}
	if s.open[key] == nil {
		s.open[key] = map[*trackedConn]struct{}{}
	}
	s.open[key][tc] = struct{}{}
	s.mu.Unlock()
	return tc
}

// closeAll closes every connection open through the tunnel for key, and
// reports how many there were.
func (s *streams) closeAll(key string) int {
	s.mu.Lock()
	open := s.open[key]
	delete(s.open, key)
	s.mu.Unlock()
	for tc := range open {
		_ = tc.Conn.Close()
	}
	return len(open)
}

func (s *streams) forget(tc *trackedConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open[tc.key], tc)
	if len(s.open[tc.key]) == 0 {
		delete(s.open, tc.key)
	}
}

// count is how many connections are open through the tunnel for key.
func (s *streams) count(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.open[key])
}

// trackedConn is a connection through a tunnel that leaves the tracking when
// it closes.
type trackedConn struct {
	net.Conn
	key     string
	streams *streams
	once    sync.Once
}

func (c *trackedConn) Close() error {
	c.once.Do(func() { c.streams.forget(c) })
	return c.Conn.Close()
}

// trackingDialer is a local tunnel as Load hands it out: every connection it
// opens is tracked.
type trackingDialer struct {
	Dialer
	key     string
	streams *streams
}

func (d *trackingDialer) Dial(ctx context.Context) (net.Conn, error) {
	conn, err := d.Dialer.Dial(ctx)
	if err != nil {
		return nil, err
	}
	return d.streams.track(d.key, conn), nil
}
