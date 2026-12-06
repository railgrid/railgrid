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

package edges

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	utilssh "github.com/railgrid/railgrid/pkg/addons/edges/utils/ssh"
	utilhttp "github.com/railgrid/railgrid/pkg/addons/edges/utils/wsutil"
)

// bearerSubprotocolPrefix is the Kubernetes WebSocket bearer subprotocol
// (k8s.io/apiserver/pkg/authentication/request/websocket). A browser cannot
// set Authorization on an upgrade, so it offers the token this way; kcp
// authenticates it and strips that protocol before forwarding, leaving the
// other protocols the client offered.
const bearerSubprotocolPrefix = "base64url.bearer.authorization.k8s.io."

// selectSubprotocol picks the Sec-WebSocket-Protocol the upgrade response
// echoes. A browser aborts a WebSocket whose server does not select one of the
// protocols it offered, so one must be chosen whenever any were: the first one
// that is not the bearer protocol, or — should the bearer protocol be all that
// arrived — that one, which is the client's own credential handed back to it.
// The content is never read as a credential here: the caller is the identity
// kcp stamped, and nothing else.
func selectSubprotocol(r *http.Request) string {
	bearer := ""
	for _, header := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, offered := range strings.Split(header, ",") {
			offered = strings.TrimSpace(offered)
			if offered == "" {
				continue
			}
			if strings.HasPrefix(offered, bearerSubprotocolPrefix) {
				if bearer == "" {
					bearer = offered
				}
				continue
			}
			return offered
		}
	}
	return bearer
}

// serveSSH establishes a WebSocket SSH session to the edge agent.
// It dials the agent via the revdial.Dialer, opens the agent-side SSH tunnel,
// and then bridges the caller's WebSocket to the SSH session.
//
// Every session produces two V(0) audit lines: "SSH session opened" once the
// SSH client is established, and "SSH session ended" when the handler returns
// (also for sessions refused before opening, with opened=false and the reason).
//
// callerIdentity is the user name kcp stamped on the request: what identity-mode
// SSH mapping logs in as, and what the audit line records.
func (p *Server) serveSSH(ctx context.Context, w http.ResponseWriter, r *http.Request, key string, dialer interface {
	Dial(context.Context) (net.Conn, error)
}, callerIdentity string) {
	logger := klog.FromContext(ctx)

	// Parse the kind, cluster and edge name from the key (format: "{resource}/{cluster}/{name}/{uid}")
	resource, cluster, edgeName, _, _ := tunnel.ParseEdgeConnKey(key)

	// Optional non-interactive exec mode (e.g. `railgrid ssh <name> -- <cmd>`).
	remoteCmd := r.URL.Query().Get("cmd")
	// stdin=1 is set by CLIs that forward their stdin for non-interactive
	// commands (and send "eof" when it ends); older clients never send it,
	// so their commands keep an empty stdin instead of blocking on a pipe
	// nobody closes.
	forwardStdin := r.URL.Query().Get("stdin") == "1"
	mode := "interactive"
	if remoteCmd != "" {
		mode = "exec"
	}

	caller := callerIdentity
	if caller == "" {
		caller = "unknown"
	}
	// remoteCmd is a raw query parameter. It is escaped and bounded before it
	// reaches the audit line so it cannot forge extra records or dump an
	// unbounded argument list into the log.
	audit := logger.WithValues(
		"cluster", cluster, "edge", edgeName, "caller", caller,
		"mode", mode, "exec", sanitizeAuditValue(remoteCmd), "remoteAddr", clientAddr(r))
	start := time.Now()
	opened := false
	var outcome error
	defer func() {
		kv := []interface{}{"opened", opened, "durationSeconds", time.Since(start).Seconds()}
		if outcome != nil {
			kv = append(kv, "error", outcome.Error())
		}
		audit.Info("SSH session ended", kv...)
	}()

	// Fetch SSH credentials from Edge status, applying the configured user mapping.
	creds, err := p.sshCredentialsFor(ctx, resource, cluster, edgeName, callerIdentity, logger)
	if err != nil {
		logger.Error(err, "failed to fetch SSH credentials", "key", key)
		// Continue with nil credentials: auth falls back to an empty password and
		// host key verification to the strict policy, which fails closed below.
	}

	logger.V(4).Info("Edges SSH handler", "key", key, "hasCredentials", creds != nil, "exec", remoteCmd != "")

	// Dial the agent via the reverse tunnel.
	deviceConn, err := dialer.Dial(ctx)
	if err != nil {
		outcome = fmt.Errorf("dialing edge agent: %w", err)
		logger.Error(err, "failed to dial edge agent for SSH", "key", key)
		http.Error(w, "failed to connect to edge agent", http.StatusBadGateway)
		return
	}

	// Open the SSH tunnel over the raw reverse-tunnel connection.
	sshConn, err := utilssh.OpenTunnel(ctx, deviceConn)
	if err != nil {
		outcome = fmt.Errorf("opening agent SSH tunnel: %w", err)
		logger.Error(err, "failed to open SSH tunnel to edge agent", "key", key)
		http.Error(w, "failed to open SSH tunnel", http.StatusBadGateway)
		return
	}

	// A browser's terminal connects from the portal, which is served at kcp's
	// public origin, not at the add-on's host: the request reaches us through
	// kcp, so r.Host is the add-on's own address.
	// Allow kcp's public origin in addition to same-origin. This request is
	// already gated (kcp authorized the upgrade on {resource}/ssh, and the gate
	// decided visibility on the caller's behalf) before it reaches here, so the
	// origin check is defence-in-depth, not the primary auth boundary.
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return utilhttp.CheckSameOrAllowedOrigin(r, allowedOriginsFor(p.hubExternalURL))
		},
	}
	// A browser aborts a WebSocket whose server does not select one of the
	// subprotocols it offered — and a browser offers at least the bearer
	// protocol, since that is how it authenticates — so select one.
	upgradeHeaders := http.Header{}
	if protocol := selectSubprotocol(r); protocol != "" {
		upgradeHeaders.Set("Sec-WebSocket-Protocol", protocol)
	}
	wsConn, err := upgrader.Upgrade(w, r, upgradeHeaders)
	if err != nil {
		outcome = fmt.Errorf("upgrading caller connection: %w", err)
		logger.Error(err, "failed to upgrade caller connection to WebSocket")
		return
	}
	defer wsConn.Close() //nolint:errcheck

	// Host key verification inputs: the pinned/recorded key and the per-edge
	// policy come from the edge object (via creds); the escape hatch is
	// add-on-wide.
	hk := utilssh.HostKeyVerification{AllowUnverified: p.allowUnverifiedSSHHostKey}
	if creds != nil {
		hk.Key = creds.HostKey
		hk.Policy = creds.HostKeyPolicy
	}

	// Build the SSH client over the tunnelled raw connection.
	sshClient, learnedKey, err := utilssh.NewClient(ctx, sshConn, creds, hk, logger)
	if err != nil {
		outcome = fmt.Errorf("establishing SSH client: %w", err)
		logger.Error(err, "failed to create SSH client for edge")
		return
	}
	defer sshClient.Close() //nolint:errcheck
	opened = true
	audit.Info("SSH session opened", "sshUser", auditSSHUser(creds),
		"hostKeyFingerprint", utilssh.HostKeyFingerprint(firstNonEmpty(learnedKey, hk.Key)))

	// tofu: persist the key this first session trusted so every later session
	// enforces it. Best-effort — a failed write only means the next session
	// trusts on first use again.
	//
	// This is the one status write a verb makes, and it is deliberate: the
	// trust decision is this session's, made under spec.sshHostKeyPolicy=tofu
	// on a key only this connection saw, so there is nothing a reconciler
	// could derive it from. It shares status.sshHostKey with the SSH
	// credentials reconciler, which records the key the agent reports; both
	// write the field only while it is empty, with the resourceVersion
	// checked, so neither replaces the other's, and a disagreement surfaces as
	// SSHHostKeyChanged.
	if learnedKey != "" {
		if rerr := p.updateServerStatus(ctx, resource, cluster, edgeName, func(status *edgesv1alpha1.LinuxServerStatus) {
			// Kept if one was recorded in the meantime: a recorded key is
			// never replaced.
			if status.SSHHostKey == "" {
				status.SSHHostKey = learnedKey
			}
		}); rerr != nil {
			logger.Error(rerr, "failed to record SSH host key learned on first use", "key", key)
		} else {
			audit.Info("SSH host key recorded on first use", "hostKeyFingerprint", utilssh.HostKeyFingerprint(learnedKey))
		}
	}

	if remoteCmd != "" {
		// Non-interactive exec: run command, stream output, close.
		utilssh.Exec(ctx, wsConn, sshClient, remoteCmd, forwardStdin, logger)
		return
	}

	// Interactive PTY + shell session over WebSocket.
	session, err := utilssh.NewSession(logger, 120, 40, sshClient, wsConn)
	if err != nil {
		outcome = fmt.Errorf("creating SSH session: %w", err)
		logger.Error(err, "failed to create SSH session for edge")
		return
	}
	defer session.Close()

	if err := session.Run(ctx); err != nil {
		outcome = err
		logger.Error(err, "SSH session error for edge")
	}
}

// allowedOriginsFor is the origins a browser's SSH session may come from:
// kcp's public address, besides the add-on's own. Empty (same origin only)
// when the address is unset or does not parse.
func allowedOriginsFor(hubExternalURL string) []url.URL {
	if hubExternalURL == "" {
		return nil
	}
	u, err := url.Parse(hubExternalURL)
	if err != nil || u.Host == "" {
		return nil
	}
	return []url.URL{*u}
}

// sshCredentialsFor is what an SSH session to a server (a LinuxServer or a
// MacOSServer, by resource) authenticates with and verifies the server
// against, per spec.sshUserMapping. caller is who asked, which "identity"
// mapping makes the SSH user.
func (p *Server) sshCredentialsFor(ctx context.Context, resource, cluster, name, caller string, logger klog.Logger) (*utilssh.Credentials, error) {
	reader, _, err := p.workspace(ctx, cluster)
	if err != nil {
		return nil, err
	}
	object, ok := edgesv1alpha1.NewServer(resource)
	if !ok {
		return nil, fmt.Errorf("%s is no kind of server", resource)
	}
	if err := reader.Get(ctx, client.ObjectKey{Name: name}, object); err != nil {
		return nil, fmt.Errorf("fetching %s %s: %w", resource, name, err)
	}
	server := serverView{name: name, resource: resource, spec: object.ServerSpec(), status: object.ServerStatus()}

	var creds *utilssh.Credentials
	switch server.spec.SSHUserMapping {
	case edgesv1alpha1.SSHUserMappingProvided:
		// Everything from spec.sshCredentialsRef.
		if server.spec.SSHCredentialsRef == nil {
			return nil, fmt.Errorf("sshUserMapping=provided but spec.sshCredentialsRef is not set for %s %s", resource, name)
		}
		if creds, err = readSSHCredsFromSecret(ctx, reader, server.spec.SSHCredentialsRef, "", logger); err != nil {
			return nil, err
		}

	case edgesv1alpha1.SSHUserMappingIdentity:
		// The user is the caller; the key comes from spec.sshCredentialsRef,
		// else from what the agent reported.
		if caller == "" {
			return nil, fmt.Errorf("sshUserMapping=identity but the caller is unknown for %s %s", resource, name)
		}
		if ref := server.spec.SSHCredentialsRef; ref != nil {
			creds, err = readSSHCredsFromSecret(ctx, reader, ref, caller, logger)
		} else {
			creds, err = readStatusSSHCreds(ctx, reader, server, logger)
		}
		if err != nil {
			return nil, err
		}
		if creds == nil {
			return nil, fmt.Errorf("sshUserMapping=identity: no credentials for %s %s (set spec.sshCredentialsRef, or have the agent report them)", resource, name)
		}
		creds.Username = caller

	default:
		// "inherited": what the agent reported.
		if creds, err = readStatusSSHCreds(ctx, reader, server, logger); err != nil {
			return nil, err
		}
		if creds == nil {
			// No credentials at all. The host key is still carried, so the
			// session is verified, and refused under "strict", and never
			// falls back to an unverified attempt with an empty password.
			creds = &utilssh.Credentials{}
		}
	}
	creds.HostKey, creds.HostKeyPolicy = sshHostKeyFor(server.spec, server.status)
	return creds, nil
}

// serverView is one server as the SSH verbs read it: its spec and status,
// whichever kind it is.
type serverView struct {
	name, resource string
	spec           *edgesv1alpha1.LinuxServerSpec
	status         *edgesv1alpha1.LinuxServerStatus
}

// sshHostKeyFor picks the host key an SSH session is verified against and the
// policy that applies when there is none: the operator's pin (spec.sshHostKey)
// wins over the key the agent reported (status.sshHostKey), and the policy
// defaults to strict.
func sshHostKeyFor(spec *edgesv1alpha1.LinuxServerSpec, status *edgesv1alpha1.LinuxServerStatus) (hostKey string, policy edgesv1alpha1.SSHHostKeyPolicy) {
	hostKey = strings.TrimSpace(spec.SSHHostKey)
	if hostKey == "" {
		hostKey = strings.TrimSpace(status.SSHHostKey)
	}
	policy = spec.SSHHostKeyPolicy
	if policy == "" {
		policy = edgesv1alpha1.SSHHostKeyPolicyStrict
	}
	return hostKey, policy
}

// readStatusSSHCreds reads the credentials status.sshCredentials points at,
// or nil when the agent reported none.
func readStatusSSHCreds(ctx context.Context, reader client.Reader, server serverView, logger klog.Logger) (*utilssh.Credentials, error) {
	reported := server.status.SSHCredentials
	if reported == nil {
		return nil, nil
	}
	creds := &utilssh.Credentials{Username: reported.Username}
	if ref := reported.PasswordSecretRef; ref != nil {
		secret, err := readSecret(ctx, reader, ref)
		if err != nil {
			return nil, err
		}
		creds.Password = string(secret.Data["password"])
	}
	if ref := reported.PrivateKeySecretRef; ref != nil {
		secret, err := readSecret(ctx, reader, ref)
		if err != nil {
			return nil, err
		}
		creds.PrivateKey = secret.Data["privateKey"]
	}
	logger.V(4).Info("SSH credentials from status", "edge", server.name, "resource", server.resource, "user", creds.Username,
		"hasPassword", creds.Password != "", "hasPrivateKey", len(creds.PrivateKey) > 0)
	return creds, nil
}

// readSSHCredsFromSecret reads the credentials in the Secret ref names:
// "username", "privateKey" and "password". A usernameOverride wins over the
// Secret's own.
func readSSHCredsFromSecret(ctx context.Context, reader client.Reader, ref *corev1.SecretReference, usernameOverride string, logger klog.Logger) (*utilssh.Credentials, error) {
	secret, err := readSecret(ctx, reader, ref)
	if err != nil {
		return nil, err
	}
	creds := &utilssh.Credentials{
		Username:   firstNonEmpty(usernameOverride, string(secret.Data["username"])),
		PrivateKey: secret.Data["privateKey"],
		Password:   string(secret.Data["password"]),
	}
	logger.V(4).Info("SSH credentials from secret", "secret", ref.Name, "namespace", ref.Namespace,
		"user", creds.Username, "hasPassword", creds.Password != "", "hasPrivateKey", len(creds.PrivateKey) > 0)
	return creds, nil
}

func readSecret(ctx context.Context, reader client.Reader, ref *corev1.SecretReference) (*corev1.Secret, error) {
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, secret); err != nil {
		return nil, fmt.Errorf("fetching secret %s/%s: %w", ref.Namespace, ref.Name, err)
	}
	return secret, nil
}

// updateServerStatus changes the status of one server, a LinuxServer or a
// MacOSServer by resource, again if someone else wrote it in between.
func (p *Server) updateServerStatus(ctx context.Context, resource, cluster, name string, change func(*edgesv1alpha1.LinuxServerStatus)) error {
	reader, workspace, err := p.workspace(ctx, cluster)
	if err != nil {
		return err
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		server, ok := edgesv1alpha1.NewServer(resource)
		if !ok {
			return fmt.Errorf("%s is no kind of server", resource)
		}
		if err := reader.Get(ctx, client.ObjectKey{Name: name}, server); err != nil {
			return err
		}
		before := server.ServerStatus().DeepCopy()
		change(server.ServerStatus())
		if equality.Semantic.DeepEqual(before, server.ServerStatus()) {
			return nil
		}
		return workspace.Status().Update(ctx, server)
	})
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
