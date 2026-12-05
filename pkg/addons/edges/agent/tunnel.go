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
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/function61/holepunch-server/pkg/wsconnadapter"
	"github.com/gorilla/websocket"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
	"github.com/railgrid/railgrid/pkg/addons/sdk/revdial"
)

// refused is kcp, or the add-on behind it, answering the connection with an
// HTTP status instead of a tunnel.
type refused struct {
	status int
	err    error
}

func (e *refused) Error() string {
	return fmt.Sprintf("kcp answered HTTP %d %s: %v", e.status, http.StatusText(e.status), e.err)
}

// run keeps the tunnel up until ctx ends, connecting again after every
// failure, a little later each time up to half a minute.
func (a *agent) run(ctx context.Context) {
	backoff := wait.Backoff{Duration: time.Second, Factor: 2, Jitter: 0.1, Steps: 1 << 30, Cap: 30 * time.Second}
	for ctx.Err() == nil {
		started := time.Now()
		err := a.connect(ctx)
		if ctx.Err() != nil {
			return
		}
		// A tunnel that held for a while was a working one: start over.
		if time.Since(started) > time.Minute {
			backoff.Duration = time.Second
		}
		var no *refused
		switch {
		case errors.As(err, &no) && (no.status == http.StatusUnauthorized || no.status == http.StatusForbidden):
			a.log.Info("kcp refused this agent's credential. If the edge was deleted and created again, start the agent with the new edge's credential (--credential)", "status", no.status)
		default:
			a.log.Error(err, "The tunnel is down; connecting again")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff.Step()):
		}
	}
}

// connect opens the tunnel and serves through it until it closes.
func (a *agent) connect(ctx context.Context) error {
	header := http.Header{}
	if hostname, err := os.Hostname(); err == nil && hostname != "" {
		header.Set(agentapi.HostnameHeader, hostname)
	}
	conn, _, err := a.dial(ctx, agentapi.TunnelPath(a.credential.ClusterID, a.credential.Resource, a.credential.Name), header)
	if err != nil {
		return err
	}
	tunnel := wsconnadapter.New(conn)
	defer tunnel.Close() //nolint:errcheck
	a.log.Info("Connected")

	// What the agent says about itself goes through kcp, not the tunnel, and
	// lasts as long as this connection does.
	connected, cancel := context.WithCancel(ctx)
	defer cancel()
	go a.report(connected, a.credential)

	listener := revdial.NewListener(tunnel, func(ctx context.Context, path string) (*websocket.Conn, *http.Response, error) {
		return a.dial(ctx, path, http.Header{})
	})
	defer listener.Close() //nolint:errcheck
	server := &http.Server{Handler: a.handler, ReadHeaderTimeout: 30 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
		_ = server.Close()
		return nil
	case err := <-served:
		return fmt.Errorf("the tunnel closed: %w", err)
	}
}

// dial opens a WebSocket to kcp at a path (which may carry a query), as the
// edge's identity: the tunnel and every pick-up connection.
func (a *agent) dial(ctx context.Context, path string, header http.Header) (*websocket.Conn, *http.Response, error) {
	header.Set("Authorization", "Bearer "+a.credential.Token)
	target, err := url.Parse(a.credential.HubURL)
	if err != nil {
		return nil, nil, err
	}
	at, err := url.Parse(path)
	if err != nil {
		return nil, nil, err
	}
	target.Path, target.RawQuery = at.Path, at.RawQuery
	target.Scheme = map[string]string{"http": "ws", "https": "wss"}[target.Scheme]

	dialer := websocket.Dialer{
		HandshakeTimeout: 30 * time.Second,
		TLSClientConfig:  a.tlsConfig(),
		NetDialContext:   (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	}
	conn, resp, err := dialer.DialContext(ctx, target.String(), header)
	if err != nil {
		if resp != nil {
			return nil, nil, &refused{status: resp.StatusCode, err: err}
		}
		return nil, nil, fmt.Errorf("connecting to kcp at %s: %w", a.credential.HubURL, err)
	}
	return conn, resp, nil
}

// tlsConfig verifies kcp with the CA the credential carries, else the system
// pool; --insecure-skip-tls-verify turns verification off.
func (a *agent) tlsConfig() *tls.Config {
	config := &tls.Config{InsecureSkipVerify: a.opts.InsecureSkipTLSVerify} //nolint:gosec // a development flag, off by default
	if len(a.credential.CACertData) > 0 {
		pool := x509.NewCertPool()
		if pool.AppendCertsFromPEM(a.credential.CACertData) {
			config.RootCAs = pool
		}
	}
	return config
}
