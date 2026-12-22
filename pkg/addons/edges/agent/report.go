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
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent/harnessplane"
	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

// apiPath is the edges API in a workspace, relative to kcp's address.
const apiPath = "/clusters/%s/apis/edges.railgrid.ai/v1alpha1/%s/%s"

// report tells the workspace what only the agent knows, as the edge's own
// identity and through kcp like any other client: its version, for a server
// how the machine is reached over SSH, and the coding harnesses it offers.
// Each is tried until it is accepted or the connection it belongs to ends; the
// tunnel does not wait.
func (a *agent) report(ctx context.Context, credential agentapi.Credential) {
	client, err := a.hubClient(credential)
	if err != nil {
		a.log.Error(err, "Cannot report to the workspace")
		return
	}
	a.until(ctx, "report the agent's version", func(ctx context.Context) error {
		status := map[string]any{"agentVersion": a.opts.Version}
		if labels := hostLabels(credential.Resource); labels != nil {
			status["labels"] = labels
		}
		patch, _ := json.Marshal(map[string]any{"status": status})
		path := fmt.Sprintf(apiPath, credential.ClusterID, credential.Resource, credential.Name) + "/status"
		return a.call(ctx, client, credential, http.MethodPatch, path, "application/merge-patch+json", patch)
	})
	if a.offersSSH(credential) {
		a.until(ctx, "hand over the server's SSH credentials", func(ctx context.Context) error {
			body, err := a.sshCredentials(ctx)
			if err != nil {
				return err
			}
			raw, _ := json.Marshal(body)
			return a.call(ctx, client, credential, http.MethodPost, credential.SSHCredentialsPath, "application/json", raw)
		})
	}
	if a.harness != nil {
		a.reportHarnesses(ctx, client, credential)
	}
}

// offersSSH reports whether the agent hands its server's SSH credentials
// over. A Linux server always does: it is reached over SSH. A Mac or Windows
// host does only when sshd answers on its port; with it off the agent touches
// nothing SSH, and the host is an edge for its harnesses alone. It is asked
// each time the tunnel connects.
func (a *agent) offersSSH(credential agentapi.Credential) bool {
	if credential.SSHCredentialsPath == "" || !agentapi.IsServer(credential.Resource) {
		return false
	}
	if (credential.Resource == agentapi.ResourceMacOSServers || credential.Resource == agentapi.ResourceWindowsServers) && sshHostKey(a.opts.SSHPort) == "" {
		if credential.Resource == agentapi.ResourceWindowsServers {
			a.log.Info("No SSH: nothing answers SSH on this Windows host (is OpenSSH Server running?)", "port", a.opts.SSHPort)
		} else {
			a.log.Info("No SSH: nothing answers SSH on this Mac (is Remote Login on?)", "port", a.opts.SSHPort)
		}
		return false
	}
	return true
}

// hostLabels are the facts about its machine a Mac's or Windows host's agent
// puts into the edge's status.labels: the operating system and architecture, as
// Kubernetes names them.
func hostLabels(resource string) map[string]string {
	switch {
	case resource == agentapi.ResourceMacOSServers && runtime.GOOS == "darwin":
	case resource == agentapi.ResourceWindowsServers && runtime.GOOS == "windows":
	default:
		return nil
	}
	return map[string]string{"kubernetes.io/os": runtime.GOOS, "kubernetes.io/arch": runtime.GOARCH}
}

// normalizeWindowsSSHUsername strips a local machine-name prefix
// ("HOST\\user" -> "user") while preserving Active Directory domain prefixes
// ("DOMAIN\\user").
func normalizeWindowsSSHUsername(username, hostname string) string {
	username = strings.TrimSpace(username)
	domain, userPart, ok := strings.Cut(username, `\`)
	if !ok {
		return username
	}
	if hostname != "" && strings.EqualFold(domain, strings.TrimSpace(hostname)) {
		return userPart
	}
	return username
}

// harnessReportInterval is how often the agent compares what its harnesses
// are doing with what it last reported. It writes on a difference: a runner
// that becomes ready, a harness installed or switched off.
const harnessReportInterval = 10 * time.Second

// harnessVerifyInterval is how often the agent also reads back what the edge
// says, and writes again when that differs from what it reported. The edge
// is not the agent's alone: the add-on sets HarnessReady to Unknown while it
// sees no live tunnel, and an agent whose tunnel was up all along (only its
// lease lapsed) has to put it back.
const harnessVerifyInterval = time.Minute

// reportHarnesses keeps status.harnesses and the HarnessReady condition on the
// edge in step with the harness plane until ctx ends. The condition sits in a
// list other writers share, so the status is read, changed and written back
// with its resourceVersion, never patched over.
func (a *agent) reportHarnesses(ctx context.Context, client *http.Client, credential agentapi.Credential) {
	var reported []harnessplane.HarnessStatus
	var reportedFolders []harnessplane.FolderStatus
	var verified time.Time
	ticker := time.NewTicker(harnessReportInterval)
	defer ticker.Stop()
	for {
		current := a.harness.Statuses()
		currentFolders, foldersObserved := a.harness.FolderStatuses()
		changed := reported == nil ||
			!equality.Semantic.DeepEqual(current, reported) ||
			(foldersObserved && !equality.Semantic.DeepEqual(currentFolders, reportedFolders))
		if changed || time.Since(verified) >= harnessVerifyInterval {
			attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := a.writeHarnessAndFolderStatus(attempt, client, credential, current, currentFolders, foldersObserved)
			cancel()
			switch {
			case err == nil:
				reported, verified = current, time.Now()
				if foldersObserved {
					reportedFolders = currentFolders
				}
			case ctx.Err() == nil:
				a.log.Error(err, "Could not report the edge's harnesses; trying again")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// writeHarnesses makes the edge's status say statuses and the condition they
// add up to. It reads the edge first and writes only when it says something
// else.
func (a *agent) writeHarnesses(ctx context.Context, client *http.Client, credential agentapi.Credential, statuses []harnessplane.HarnessStatus) error {
	return a.writeHarnessAndFolderStatus(ctx, client, credential, statuses, nil, false)
}

func dedupeFolderStatuses(folders []harnessplane.FolderStatus) []harnessplane.FolderStatus {
	if len(folders) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(folders))
	out := make([]harnessplane.FolderStatus, 0, len(folders))
	for _, f := range folders {
		if f.ID == "" || seen[f.ID] {
			continue
		}
		seen[f.ID] = true
		out = append(out, f)
	}
	return out
}

func (a *agent) writeHarnessAndFolderStatus(ctx context.Context, client *http.Client, credential agentapi.Credential, statuses []harnessplane.HarnessStatus, folders []harnessplane.FolderStatus, foldersObserved bool) error {
	folders = dedupeFolderStatuses(folders)
	path := fmt.Sprintf(apiPath, credential.ClusterID, credential.Resource, credential.Name) + "/status"
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		edge, err := a.get(ctx, client, credential, path)
		if err != nil {
			return err
		}
		status, _ := edge["status"].(map[string]any)
		if status == nil {
			status = map[string]any{}
		}
		var conditions []metav1.Condition
		if raw, err := json.Marshal(status["conditions"]); err == nil {
			_ = json.Unmarshal(raw, &conditions)
		}
		want := harnessCondition(statuses)
		_, hasLegacyRoots := status["allowedFolderRootsConfigured"]
		foldersMatch := !foldersObserved || foldersSay(status["folders"], folders)
		if harnessesSay(status["harnesses"], statuses) &&
			foldersMatch &&
			!hasLegacyRoots &&
			conditionSays(conditions, want) {
			return nil
		}
		meta.SetStatusCondition(&conditions, want)
		status["harnesses"], status["conditions"] = statuses, conditions
		if foldersObserved {
			if len(folders) > 0 {
				status["folders"] = folders
			} else {
				delete(status, "folders")
			}
		}
		delete(status, "allowedFolderRootsConfigured")
		edge["status"] = status
		body, err := json.Marshal(edge)
		if err != nil {
			return err
		}
		return a.call(ctx, client, credential, http.MethodPut, path, "application/json", body)
	})
}

func foldersSay(stored any, folders []harnessplane.FolderStatus) bool {
	var want, got any
	raw, err := json.Marshal(folders)
	if err != nil || json.Unmarshal(raw, &want) != nil {
		return false
	}
	if raw, err = json.Marshal(stored); err != nil || json.Unmarshal(raw, &got) != nil {
		return false
	}
	if len(folders) == 0 {
		list, _ := got.([]any)
		return len(list) == 0
	}
	return equality.Semantic.DeepEqual(want, got)
}

// harnessesSay reports whether the harnesses read back from the edge are
// statuses, compared as JSON.
func harnessesSay(stored any, statuses []harnessplane.HarnessStatus) bool {
	var want, got any
	raw, err := json.Marshal(statuses)
	if err != nil || json.Unmarshal(raw, &want) != nil {
		return false
	}
	if raw, err = json.Marshal(stored); err != nil || json.Unmarshal(raw, &got) != nil {
		return false
	}
	if len(statuses) == 0 {
		// Nothing to report reads back as absent.
		list, _ := got.([]any)
		return len(list) == 0
	}
	return equality.Semantic.DeepEqual(want, got)
}

// conditionSays reports whether conditions hold want, as far as the agent
// decides it: status, reason and message.
func conditionSays(conditions []metav1.Condition, want metav1.Condition) bool {
	got := meta.FindStatusCondition(conditions, want.Type)
	return got != nil && got.Status == want.Status && got.Reason == want.Reason && got.Message == want.Message
}

// harnessCondition sums the harnesses up: ready when any enabled harness's
// runner answers ready.
func harnessCondition(statuses []harnessplane.HarnessStatus) metav1.Condition {
	var enabled, ready, reasons []string
	for _, status := range statuses {
		if !status.Enabled {
			continue
		}
		enabled = append(enabled, status.Name)
		if status.Ready {
			ready = append(ready, status.Name)
			continue
		}
		for _, reason := range status.Reasons {
			reasons = append(reasons, status.Name+": "+reason)
		}
	}
	condition := metav1.Condition{Type: harnessReadyCondition}
	switch {
	case len(ready) > 0:
		condition.Status, condition.Reason = metav1.ConditionTrue, "RunnerReady"
		condition.Message = "Ready: " + strings.Join(ready, ", ") + "."
	case len(enabled) == 0:
		condition.Status, condition.Reason = metav1.ConditionFalse, "NoneEnabled"
		condition.Message = "No harness is enabled on this machine: none is installed, or spec.harness switched them off."
	default:
		condition.Status, condition.Reason = metav1.ConditionFalse, "RunnerNotReady"
		condition.Message = "Not ready: " + strings.Join(enabled, ", ") + "."
		if len(reasons) > 0 {
			condition.Message += " " + strings.Join(reasons, "; ")
		}
	}
	const maxMessage = 32 << 10
	if len(condition.Message) > maxMessage {
		condition.Message = condition.Message[:maxMessage]
	}
	return condition
}

// harnessReadyCondition mirrors v1alpha1.LinuxServerConditionHarnessReady, the
// condition both server kinds carry.
const harnessReadyCondition = "HarnessReady"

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

// get reads one object from kcp as the edge's identity.
func (a *agent) get(ctx context.Context, client *http.Client, credential agentapi.Credential, path string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(credential.HubURL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+credential.Token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(detail)))
	}
	var object map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&object); err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	return object, nil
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
		err := fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(detail)))
		if resp.StatusCode == http.StatusConflict {
			// So a write made with a resourceVersion is tried again.
			return apierrors.NewConflict(schema.GroupResource{Group: agentapi.Group, Resource: credential.Resource}, credential.Name, err)
		}
		return err
	}
	return nil
}

// sshCredentials is how the add-on is to log in to this machine: what the
// operator configured, or else a key the agent generates and authorizes for
// the user it runs as. The machine's host key goes with it, so the first
// session can already be verified.
func (a *agent) sshCredentials(ctx context.Context) (agentapi.SSHCredentials, error) {
	body := agentapi.SSHCredentials{Username: a.opts.SSHUser, Password: a.opts.SSHPassword, HostKey: sshHostKey(a.opts.SSHPort)}
	if body.Username == "" {
		username, err := currentSSHUsername()
		if err != nil {
			return body, fmt.Errorf("no --ssh-user, and the current user is unknown: %w", err)
		}
		body.Username = username
	}
	keyPath := a.opts.SSHPrivateKeyPath
	if keyPath == "" && body.Password == "" {
		var err error
		if keyPath, err = a.generatedKey(ctx, body.Username); err != nil {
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

func dialLocalSSHKeyLogin(ctx context.Context, port int, username string, signer ssh.Signer) error {
	addr := net.JoinHostPort("127.0.0.1", fmt.Sprint(port))
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = rawConn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	defer stop()
	conn, chans, reqs, err := ssh.NewClientConn(rawConn, addr, &ssh.ClientConfig{
		User:            username,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), //nolint:gosec // loopback pre-authorization probe only; real sessions verify the edge's host key
	})
	if err != nil {
		_ = rawConn.Close()
		return err
	}
	return ssh.NewClient(conn, chans, reqs).Close()
}

// generatedKey is the agent's own SSH key, made on first use and authorized
// for the user the agent runs as. It returns the private key's path.
func (a *agent) generatedKey(ctx context.Context, username string) (string, error) {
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
		if err := protectSSHPrivateKey(path); err != nil {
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
	authorizeFn := a.authorizeSSHKey
	if authorizeFn == nil {
		authorizeFn = authorize
	}
	if err := authorizeFn(line); err != nil {
		if errors.Is(err, os.ErrPermission) {
			probeFn := a.probeLocalSSHKeyLogin
			if probeFn == nil {
				probeFn = dialLocalSSHKeyLogin
			}
			probeErr := probeFn(ctx, a.opts.SSHPort, username, signer)
			if probeErr == nil {
				a.log.Info("Using pre-authorized agent SSH key", "user", username, "port", a.opts.SSHPort)
				return path, nil
			}
			a.log.V(1).Info("Pre-authorized agent SSH key probe failed", "user", username, "port", a.opts.SSHPort, "err", probeErr)
		}
		return "", fmt.Errorf("authorizing the agent's SSH key: %w", err)
	}
	return path, nil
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
