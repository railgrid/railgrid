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
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

// apiPath is the edges API in a workspace, relative to kcp's address.
const apiPath = "/clusters/%s/apis/edges.railgrid.ai/v1alpha1/%s/%s"

// report tells the workspace what only the agent knows, as the edge's own
// identity and through kcp like any other client: its version, and for a
// server how the machine is reached over SSH. Each is tried until it is
// accepted or the connection it belongs to ends; the tunnel does not wait.
func (a *agent) report(ctx context.Context, credential agentapi.Credential) {
	client, err := a.hubClient(credential)
	if err != nil {
		a.log.Error(err, "Cannot report to the workspace")
		return
	}
	a.until(ctx, "report the agent's version", func(ctx context.Context) error {
		patch, _ := json.Marshal(map[string]any{"status": map[string]any{"agentVersion": a.opts.Version}})
		path := fmt.Sprintf(apiPath, credential.ClusterID, credential.Resource, credential.Name) + "/status"
		return a.call(ctx, client, credential, http.MethodPatch, path, "application/merge-patch+json", patch)
	})
	if credential.Resource == agentapi.ResourceLinuxServers && credential.SSHCredentialsPath != "" {
		a.until(ctx, "hand over the server's SSH credentials", func(ctx context.Context) error {
			body, err := a.sshCredentials()
			if err != nil {
				return err
			}
			raw, _ := json.Marshal(body)
			return a.call(ctx, client, credential, http.MethodPost, credential.SSHCredentialsPath, "application/json", raw)
		})
	}
}

// until tries what until it succeeds or ctx ends, a little later each time.
func (a *agent) until(ctx context.Context, what string, try func(context.Context) error) {
	backoff := wait.Backoff{Duration: 2 * time.Second, Factor: 2, Jitter: 0.1, Steps: 1 << 30, Cap: time.Minute}
	for {
		attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := try(attempt)
		cancel()
		if err == nil {
			a.log.Info("Done: " + what)
			return
		}
		if ctx.Err() != nil {
			return
		}
		a.log.Error(err, "Could not "+what+"; trying again")
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff.Step()):
		}
	}
}

// hubClient is an HTTP client for kcp, verified with the CA the agent was
// handed when it enrolled.
func (a *agent) hubClient(credential agentapi.Credential) (*http.Client, error) {
	config := &tls.Config{InsecureSkipVerify: a.opts.InsecureSkipTLSVerify} //nolint:gosec // a development flag, off by default
	if len(credential.CACertData) > 0 {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(credential.CACertData) {
			return nil, errors.New("the CA the agent was handed for kcp is not a certificate")
		}
		config.RootCAs = pool
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: config, Proxy: http.ProxyFromEnvironment}}, nil
}

// call makes one request to kcp as the edge's identity.
func (a *agent) call(ctx context.Context, client *http.Client, credential agentapi.Credential, method, path, contentType string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(credential.HubURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+credential.Token)
	req.Header.Set("Content-Type", contentType)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(detail)))
	}
	return nil
}

// sshCredentials is how the add-on is to log in to this machine: what the
// operator configured, or else a key the agent generates and authorizes for
// the user it runs as. The machine's host key goes with it, so the first
// session can already be verified.
func (a *agent) sshCredentials() (agentapi.SSHCredentials, error) {
	body := agentapi.SSHCredentials{Username: a.opts.SSHUser, Password: a.opts.SSHPassword, HostKey: sshHostKey(a.opts.SSHPort)}
	if body.Username == "" {
		current, err := user.Current()
		if err != nil {
			return body, fmt.Errorf("no --ssh-user, and the current user is unknown: %w", err)
		}
		body.Username = current.Username
	}
	keyPath := a.opts.SSHPrivateKeyPath
	if keyPath == "" && body.Password == "" {
		var err error
		if keyPath, err = a.generatedKey(); err != nil {
			return body, err
		}
	}
	if keyPath != "" {
		key, err := os.ReadFile(keyPath)
		if err != nil {
			return body, fmt.Errorf("reading the SSH private key: %w", err)
		}
		body.PrivateKey = key
	}
	return body, nil
}

// generatedKey is the agent's own SSH key, made on first use and authorized
// for the user the agent runs as. It returns the private key's path.
func (a *agent) generatedKey() (string, error) {
	// Named after the whole of what the edge is, so the agents of two edges
	// of one name (in two workspaces, or of two kinds) never share a key.
	path := filepath.Join(a.opts.StateDir, "agents", fmt.Sprintf("%s.%s.%s.ssh-key", a.credential.ClusterID, a.credential.Resource, a.credential.Name))
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return "", err
		}
		block, err := ssh.MarshalPrivateKey(private, "railgrid-agent-"+a.credential.Name)
		if err != nil {
			return "", err
		}
		raw = pem.EncodeToMemory(block)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		return "", fmt.Errorf("the agent's SSH key at %s is unreadable: %w", path, err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " railgrid-agent-" + a.credential.Name
	if err := authorize(line); err != nil {
		return "", fmt.Errorf("authorizing the agent's SSH key: %w", err)
	}
	return path, nil
}

// authorize adds a public key line to the current user's authorized_keys,
// unless it is there already.
func authorize(line string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, "authorized_keys")
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, have := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(have) == line {
			return nil
		}
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer file.Close() //nolint:errcheck
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		line = "\n" + line
	}
	_, err = file.WriteString(line + "\n")
	return err
}

// sshHostKey asks the local sshd for its host key, in authorized_keys form.
// It is "" when sshd does not answer: the edge's host key policy then decides
// what happens to sessions.
func sshHostKey(port int) string {
	var key ssh.PublicKey
	seen := errors.New("seen")
	_, _ = ssh.Dial("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)), &ssh.ClientConfig{
		User:    "railgrid-agent-host-key",
		Timeout: 5 * time.Second,
		// The handshake is stopped as soon as the key is known: nothing logs in.
		HostKeyCallback: func(_ string, _ net.Addr, presented ssh.PublicKey) error {
			key = presented
			return seen
		},
	})
	if key == nil {
		return ""
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}
