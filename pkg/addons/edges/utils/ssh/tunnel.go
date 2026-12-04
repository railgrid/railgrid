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

package ssh

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
)

// OpenTunnel sends an HTTP upgrade request to the agent's /ssh endpoint
// and returns a net.Conn providing raw TCP access to the agent's sshd.
//
// Protocol:
//
//  1. We send:    GET /ssh HTTP/1.1\r\nUpgrade: ssh-tunnel\r\n...
//  2. Agent sends: HTTP/1.1 101 Switching Protocols\r\n...
//  3. Both sides switch to raw SSH byte stream.
//
// A bufferedConn is returned so that any bytes the bufio.Reader buffered past
// the 101 response headers (e.g. the SSH banner) are not lost.
func OpenTunnel(ctx context.Context, conn net.Conn) (net.Conn, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent/ssh", nil)
	if err != nil {
		return nil, fmt.Errorf("building SSH tunnel request: %w", err)
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "ssh-tunnel")

	if err := req.Write(conn); err != nil {
		return nil, fmt.Errorf("writing SSH tunnel request: %w", err)
	}

	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		return nil, fmt.Errorf("reading SSH tunnel response: %w", err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("expected 101 Switching Protocols from agent, got %d", resp.StatusCode)
	}

	// Wrap conn so that bytes already buffered by the bufio.Reader (e.g. the
	// SSH banner that may have arrived before we finished reading the headers)
	// are not lost.
	return &bufferedConn{Conn: conn, reader: reader}, nil
}

// bufferedConn wraps a net.Conn with a bufio.Reader so that bytes pre-buffered
// during HTTP response parsing are available via Read before the underlying
// connection is used directly.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (bc *bufferedConn) Read(b []byte) (int, error) {
	return bc.reader.Read(b)
}
