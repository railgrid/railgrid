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

// errEnrolAgain ends a connection made with the join token that came back
// without a credential: the edge's identity was not ready yet. The join token
// is still good, so the agent simply connects again.
var errEnrolAgain = errors.New("the add-on had no credential for this edge yet")

// refused is the add-on answering the connection with an HTTP status instead
// of a tunnel.
type refused struct {
	status int
	err    error
}

func (e *refused) Error() string {
	return fmt.Sprintf("the add-on answered HTTP %d %s: %v", e.status, http.StatusText(e.status), e.err)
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
		case errors.Is(err, errEnrolAgain):
			a.log.Info("Not enrolled yet: the edge's identity is still being set up; joining again")
		case errors.As(err, &no) && no.status == http.StatusUnauthorized:
			a.unauthorized()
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

// unauthorized handles the add-on refusing the agent's bearer. A saved
// credential dies with its edge; if the operator gave a join token too, that
// is the way back in, for the edge of that name that exists now.
func (a *agent) unauthorized() {
	if a.credential != nil && a.opts.JoinToken != "" {
		a.log.Info("The add-on refused this agent's saved credential; enrolling again with the join token")
		a.credential = nil
		if err := a.state.forget(); err != nil {
			a.log.Error(err, "Could not remove the refused credential")
		}
		return
	}
	if a.credential != nil {
		a.log.Info("The add-on refused this agent's credential. If the edge was deleted and created again, start the agent with its new join token (--token)")
		return
	}
	a.log.Info("The add-on refused the join token. It is single-use and goes with the edge: check --cluster, --kind and --name, or take a fresh token from the edge")
}

// bearer is what the agent presents: its own credential once it has one, the
// join token until then.
func (a *agent) bearer() string {
	if a.credential != nil {
		return a.credential.Token
	}
	return a.opts.JoinToken
}

// connect opens the tunnel and serves through it until it closes.
func (a *agent) connect(ctx context.Context) error {
	header := http.Header{"Authorization": {"Bearer " + a.bearer()}}
	if hostname, err := os.Hostname(); err == nil && hostname != "" {
		header.Set(agentapi.HostnameHeader, hostname)
	}
	enrolling := a.credential == nil
	conn, resp, err := a.dial(ctx, agentapi.TunnelPath(a.opts.Cluster, a.resource, a.opts.Name), header)
	if err != nil {
		return err
	}
	tunnel := wsconnadapter.New(conn)
	defer tunnel.Close() //nolint:errcheck

	if encoded := resp.Header.Get(agentapi.CredentialHeader); encoded != "" {
		credential, err := agentapi.DecodeCredential(encoded)
		if err != nil {
			return err
		}
		a.credential = &credential
		if err := a.state.save(credential); err != nil {
			// Still usable: it only has to enrol again after a restart, for
			// which it needs a join token again.
			a.log.Error(err, "Enrolled, but could not save the credential; it is kept in memory only", "file", a.state.path)
		} else {
			a.log.Info("Enrolled", "file", a.state.path)
		}
	} else if enrolling {
		return errEnrolAgain
	}
	a.log.Info("Connected")

	// What the agent says about itself goes through kcp, not the tunnel, and
	// lasts as long as this connection does.
	connected, cancel := context.WithCancel(ctx)
	defer cancel()
	go a.report(connected, *a.credential)

	listener := revdial.NewListener(tunnel, func(ctx context.Context, path string) (*websocket.Conn, *http.Response, error) {
		return a.dial(ctx, path, nil)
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

// dial opens a WebSocket to the add-on at a path (which may carry a query).
func (a *agent) dial(ctx context.Context, path string, header http.Header) (*websocket.Conn, *http.Response, error) {
	target, err := url.Parse(a.opts.Server)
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
		TLSClientConfig:  &tls.Config{InsecureSkipVerify: a.opts.InsecureSkipTLSVerify}, //nolint:gosec // a development flag, off by default
		NetDialContext:   (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	}
	conn, resp, err := dialer.DialContext(ctx, target.String(), header)
	if err != nil {
		if resp != nil {
			return nil, nil, &refused{status: resp.StatusCode, err: err}
		}
		return nil, nil, fmt.Errorf("connecting to the add-on at %s: %w", a.opts.Server, err)
	}
	return conn, resp, nil
}
