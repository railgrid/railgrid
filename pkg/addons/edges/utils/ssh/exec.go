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
	"context"
	"encoding/base64"
	"encoding/json"
	"io"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
	"k8s.io/klog/v2"
)

// execInputMsg is the subset of the SSH WebSocket protocol a non-interactive
// exec reads from the client: "cmd" carries base64 stdin bytes (the same
// message the interactive session uses for keystrokes), "eof" closes the
// remote command's stdin.
type execInputMsg struct {
	Type string `json:"type"`
	Cmd  string `json:"cmd"`
}

const execInputEOF = "eof"

// Exec runs remoteCmd on the SSH client via a non-interactive exec channel
// and streams the combined stdout+stderr output as binary WebSocket messages.
// It closes the WebSocket when the command finishes (or on error).
//
// With forwardStdin the client's "cmd" messages become the command's stdin
// until an "eof" message (or the WebSocket) closes it — this is what lets
// `cat file | railgrid ssh host -- "cat > /tmp/file"` copy data. Without it
// stdin is empty, as for clients that predate the flag.
func Exec(ctx context.Context, wsConn *websocket.Conn, sshClient *ssh.Client, remoteCmd string, forwardStdin bool, logger klog.Logger) {
	sshSession, err := sshClient.NewSession()
	if err != nil {
		logger.Error(err, "failed to create SSH exec session")
		return
	}
	defer sshSession.Close() //nolint:errcheck

	if forwardStdin {
		stdinR, stdinW := io.Pipe()
		sshSession.Stdin = stdinR
		go func() {
			defer stdinW.Close() //nolint:errcheck
			for {
				_, data, err := wsConn.ReadMessage()
				if err != nil {
					return
				}
				var msg execInputMsg
				if err := json.Unmarshal(data, &msg); err != nil {
					continue
				}
				switch msg.Type {
				case "cmd":
					raw, err := base64.StdEncoding.DecodeString(msg.Cmd)
					if err != nil {
						continue
					}
					if _, err := stdinW.Write(raw); err != nil {
						return
					}
				case execInputEOF:
					return
				}
			}
		}()
	}

	// Pipe stdout+stderr to a goroutine that forwards chunks to the WebSocket.
	pr, pw := io.Pipe()
	sshSession.Stdout = pw
	sshSession.Stderr = pw

	// Forward pipe → WebSocket in the background.
	fwdDone := make(chan struct{})
	go func() {
		defer close(fwdDone)
		buf := make([]byte, 4096)
		for {
			n, err := pr.Read(buf)
			if n > 0 {
				if werr := wsConn.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
					logger.V(4).Info("WebSocket write error during exec", "err", werr)
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// Run the remote command (blocks until it exits).
	if err := sshSession.Run(remoteCmd); err != nil {
		// The command is the caller's text and is not logged here; the
		// session's audit line carries it, escaped.
		logger.V(4).Info("SSH exec command finished", "err", err)
	}

	// Close the write end of the pipe so the forwarder goroutine sees EOF.
	pw.Close() //nolint:errcheck
	<-fwdDone  // wait for all output to be forwarded before closing the WebSocket
}
