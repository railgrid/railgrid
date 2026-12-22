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

package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/gorilla/websocket"
	"github.com/spf13/cobra"
	"golang.org/x/term"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/transport"

	railgridcli "github.com/railgrid/railgrid/pkg/cli"
)

// message is what the client sends on an SSH session's WebSocket: keystrokes
// (or a command's stdin) as "cmd", the terminal's size as "resize", the end
// of stdin as "eof". What comes back is the session's output, as it is.
type message struct {
	Type string `json:"type"`
	Cmd  string `json:"cmd,omitempty"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
}

func newSSHCommand(session *railgridcli.Session) *cobra.Command {
	return &cobra.Command{
		Use:   "ssh <name> [-- command...]",
		Short: "Open a shell, or run a command, on a Linux, Mac, or Windows edge",
		Long: `Open an interactive shell on a Linux, Mac, or Windows edge of the current workspace,
or run one command on it. The session goes through the edge's tunnel:
nothing has to be able to reach the machine. A Mac needs Remote Login on;
a Windows host needs OpenSSH Server running.
Servers of the same name are told apart as linux/<name>, mac/<name>, and win/<name>.

  railgrid ssh build-1
  railgrid ssh build-1 -- uname -a
  railgrid ssh mac/mini
  railgrid ssh win/build-win
  cat notes.txt | railgrid ssh build-1 -- 'cat > notes.txt'`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			command := ""
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				if dash != 1 {
					return errors.New("one edge, then -- and the command")
				}
				command = strings.Join(args[dash:], " ")
			} else if len(args) > 1 {
				return errors.New("put the command after --: railgrid ssh <name> -- <command>")
			}
			ws, err := session.Workspace()
			if err != nil {
				return err
			}
			return ssh(cmd.Context(), ws, args[0], command)
		},
	}
}

func ssh(ctx context.Context, ws *railgridcli.Workspace, ref, command string) error {
	k, name, err := serverNamed(ctx, ws, ref)
	if err != nil {
		return err
	}
	config, err := ws.Config()
	if err != nil {
		return err
	}
	target, err := url.Parse(config.Host + "/" + verbPath(k, name, "ssh"))
	if err != nil {
		return err
	}
	if command != "" {
		// stdin=1: this client always says when the command's stdin ends.
		target.RawQuery = url.Values{"cmd": {command}, "stdin": {"1"}}.Encode()
	}
	headers, dialer, err := dialerFor(ctx, config, target.String())
	if err != nil {
		return err
	}
	target.Scheme = map[string]string{"https": "wss", "http": "ws"}[target.Scheme]
	conn, resp, err := dialer.DialContext(ctx, target.String(), headers)
	if err != nil {
		return refusal(name, resp, err)
	}
	defer conn.Close() //nolint:errcheck

	if command != "" {
		return run(conn)
	}
	return shell(ctx, conn)
}

// dialerFor gives a WebSocket dialer what a Kubernetes client would send for
// the same configuration: the headers its credentials produce (a token from
// the kubeconfig, or from the plugin the kubeconfig names) and its TLS
// settings. The transport is run against a request that is recorded, never
// sent.
func dialerFor(ctx context.Context, config *rest.Config, target string) (http.Header, *websocket.Dialer, error) {
	transportConfig, err := config.TransportConfig()
	if err != nil {
		return nil, nil, err
	}
	tlsConfig, err := transport.TLSConfigFor(transportConfig)
	if err != nil {
		return nil, nil, err
	}
	recorded := &recorder{}
	credentials, err := transport.HTTPWrappersForConfig(transportConfig, recorded)
	if err != nil {
		return nil, nil, err
	}
	probe, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, nil, err
	}
	if resp, err := credentials.RoundTrip(probe); err != nil {
		return nil, nil, err
	} else if resp.Body != nil {
		_ = resp.Body.Close()
	}
	return recorded.header, &websocket.Dialer{TLSClientConfig: tlsConfig, Proxy: http.ProxyFromEnvironment}, nil
}

type recorder struct{ header http.Header }

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.header = http.Header{}
	// What authenticates the caller, and nothing a WebSocket dial sets itself.
	if authorization := req.Header.Get("Authorization"); authorization != "" {
		r.header.Set("Authorization", authorization)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
}

// refusal says why a session could not be opened, in the edge's terms.
func refusal(name string, resp *http.Response, err error) error {
	if resp == nil {
		return fmt.Errorf("reaching railgrid: %w", err)
	}
	detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return errors.New("railgrid did not accept your session: run 'railgrid login'")
	case http.StatusForbidden, http.StatusNotFound:
		return fmt.Errorf("the current workspace has no Linux or Mac edge called %q that you may reach: 'railgrid edges' lists them", name)
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return fmt.Errorf("edge %q is not connected: its agent is not running, or cannot reach railgrid", name)
	}
	return fmt.Errorf("opening the session: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(detail)))
}

func send(conn *websocket.Conn, m message) error {
	raw, _ := json.Marshal(m)
	return conn.WriteMessage(websocket.TextMessage, raw)
}

// output copies what the session prints until it ends.
func output(conn *websocket.Conn) error {
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			// The far side closing is how a session ends.
			return nil //nolint:nilerr
		}
		if _, err := os.Stdout.Write(data); err != nil {
			return err
		}
	}
}

// run streams one command: this process's stdin is the command's when it is
// a pipe or a file, and empty when it is a terminal, so a command that reads
// stdin does not wait for the keyboard.
func run(conn *websocket.Conn) error {
	go func() {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			buffer := make([]byte, 32*1024)
			for {
				n, err := os.Stdin.Read(buffer)
				if n > 0 && send(conn, message{Type: "cmd", Cmd: base64.StdEncoding.EncodeToString(buffer[:n])}) != nil {
					return
				}
				if err != nil {
					break
				}
			}
		}
		_ = send(conn, message{Type: "eof"})
	}()
	return output(conn)
}

// shell bridges this terminal to an interactive session.
func shell(ctx context.Context, conn *websocket.Conn) error {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return errors.New("a shell needs a terminal; to run one command: railgrid ssh <name> -- <command>")
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		return fmt.Errorf("taking over the terminal: %w", err)
	}
	defer term.Restore(fd, state) //nolint:errcheck

	resize := func() {
		if cols, rows, err := term.GetSize(fd); err == nil {
			_ = send(conn, message{Type: "resize", Cols: cols, Rows: rows})
		}
	}
	resize()
	stop := onResize(resize)
	defer stop()

	go func() {
		buffer := make([]byte, 1024)
		for {
			n, err := os.Stdin.Read(buffer)
			if n > 0 && send(conn, message{Type: "cmd", Cmd: base64.StdEncoding.EncodeToString(buffer[:n])}) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}()
	done := make(chan error, 1)
	go func() { done <- output(conn) }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-done:
		return err
	}
}
