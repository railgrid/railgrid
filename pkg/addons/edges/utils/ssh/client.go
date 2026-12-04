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
	"bytes"
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"k8s.io/klog/v2"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
)

// Credentials holds resolved SSH credentials for authentication.
type Credentials struct {
	Username   string
	Password   string // non-empty if password auth is available
	PrivateKey []byte // non-empty if key auth is available
	// HostKey is the sshd host public key in authorized_keys format (e.g.
	// "ssh-ed25519 AAAA...") the session is verified against: the operator pin
	// (spec.sshHostKey) when set, else the agent-reported status.sshHostKey.
	HostKey string
	// HostKeyPolicy applies when HostKey is empty (see
	// edgesv1alpha1.SSHHostKeyPolicy). Empty means strict.
	HostKeyPolicy edgesv1alpha1.SSHHostKeyPolicy
}

// HostKeyVerification describes how NewClient verifies the server's host
// key.
type HostKeyVerification struct {
	// Key is the expected host public key in authorized_keys format. Empty
	// means no key is known.
	Key string
	// Policy applies only when Key is empty: strict (the default) refuses the
	// session; tofu accepts the key the server presents and reports it as the
	// learned key so the caller can record it.
	Policy edgesv1alpha1.SSHHostKeyPolicy
	// AllowUnverified is the add-on-wide legacy escape hatch
	// (--allow-unverified-ssh-host-key): an empty Key is accepted without
	// verification or recording. It never applies to an unparseable Key.
	AllowUnverified bool
}

// Username returns the SSH login the session authenticates as: the resolved
// credential's username, else root.
func Username(creds *Credentials) string {
	if creds != nil && creds.Username != "" {
		return creds.Username
	}
	return "root"
}

// handshakeTimeout bounds the SSH version + key exchange when the caller's
// context carries no deadline. The ssh verb is a WebSocket upgrade,
// whose request context has none.
const handshakeTimeout = 30 * time.Second

// NewClient creates an SSH client through a device connection. If creds is
// nil or empty, falls back to empty password authentication.
//
// Host key verification fails closed: a key that does not parse is an error,
// and an empty key is an error under the strict policy. Under tofu the key the
// server presents is accepted and returned as learnedKey (empty otherwise) so
// the caller can record it in status.sshHostKey and enforce it from then on.
//
// ctx bounds the handshake only (see handshakeTimeout); the established
// session outlives it.
func NewClient(ctx context.Context, deviceConn net.Conn, creds *Credentials, hk HostKeyVerification, logger klog.Logger) (client *ssh.Client, learnedKey string, err error) {
	sshUser := Username(creds)
	var authMethods []ssh.AuthMethod

	if creds != nil {
		// Prefer private key auth if available.
		if len(creds.PrivateKey) > 0 {
			signer, err := ssh.ParsePrivateKey(creds.PrivateKey)
			if err != nil {
				return nil, "", fmt.Errorf("parsing SSH private key: %w", err)
			}
			authMethods = append(authMethods, ssh.PublicKeys(signer))
			logger.V(4).Info("Using SSH public key authentication", "user", sshUser)
		}

		// Add password auth if available (can be combined with key auth).
		if creds.Password != "" {
			authMethods = append(authMethods, ssh.Password(creds.Password))
			logger.V(4).Info("Using SSH password authentication", "user", sshUser)
		}
	}

	// Fallback to empty password if no auth methods configured.
	if len(authMethods) == 0 {
		authMethods = []ssh.AuthMethod{ssh.Password("")}
		logger.V(4).Info("Using empty password authentication (fallback)", "user", sshUser)
	}

	// Host key verification. A known key (operator pin or the recorded agent
	// report) is always enforced. With no key known the per-edge policy
	// decides: strict refuses, tofu learns. The add-on-wide escape hatch
	// restores the legacy unverified behaviour for agents that never reported
	// a key; it is logged at V(0) on every use.
	var hostKeyCallback ssh.HostKeyCallback
	var presented ssh.PublicKey
	switch {
	case hk.Key != "":
		pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(hk.Key))
		if err != nil {
			return nil, "", fmt.Errorf("parsing SSH host key: %w", err)
		}
		hostKeyCallback = ssh.FixedHostKey(pk)
		logger.V(4).Info("Using strict SSH host key verification", "keyType", pk.Type())
	case hk.Policy == edgesv1alpha1.SSHHostKeyPolicyTOFU:
		hostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
			presented = key
			return nil
		}
		logger.Info("no SSH host key known for edge; trusting the key presented on this first session (sshHostKeyPolicy=tofu)")
	case hk.AllowUnverified:
		hostKeyCallback = ssh.InsecureIgnoreHostKey() //nolint:gosec // explicit operator escape hatch, logged
		logger.Info("WARNING: no SSH host key known for edge and --allow-unverified-ssh-host-key is set; host identity is NOT verified (MITM risk)")
	default:
		return nil, "", fmt.Errorf("no SSH host key known for edge and sshHostKeyPolicy is strict: pin spec.sshHostKey, wait for the agent to report one, or set sshHostKeyPolicy=tofu")
	}

	sshConfig := &ssh.ClientConfig{
		User:            sshUser,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCallback,
	}

	// ssh.NewClientConn takes no context and blocks for as long as the peer
	// keeps the socket open without completing the version exchange or key
	// exchange — a stalled tunnel would pin this handler goroutine forever.
	// Bound it on the connection, the same way remoteDialer.Dial bounds its
	// relay handshake: honour the caller's deadline when it has one, else a
	// short default; clear it once the connection is up so the session itself
	// is not time-limited.
	if deadline, ok := ctx.Deadline(); ok {
		_ = deviceConn.SetDeadline(deadline)
	} else {
		_ = deviceConn.SetDeadline(time.Now().Add(handshakeTimeout))
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(deviceConn, "agent:22", sshConfig)
	if err != nil {
		_ = deviceConn.SetDeadline(time.Time{})
		return nil, "", fmt.Errorf("failed to create SSH client connection: %w", err)
	}
	_ = deviceConn.SetDeadline(time.Time{})

	if presented != nil {
		learnedKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(presented)))
	}
	return ssh.NewClient(sshConn, chans, reqs), learnedKey, nil
}

// Fingerprint placeholders for keys that have none. "no key recorded" and
// "a key is recorded but it is malformed" are very different states in a
// condition message or an audit line, so they never share a rendering.
const (
	hostKeyFingerprintUnknown        = "unknown"
	sshHostKeyFingerprintUnparseable = "unparseable"
)

// HostKeyFingerprint returns the SHA256 fingerprint of an authorized_keys
// format host key. An empty (or whitespace-only) key yields "unknown"; a
// non-empty key that does not parse yields "unparseable". Used in conditions
// and audit lines so raw keys never need to be compared by eye.
func HostKeyFingerprint(key string) string {
	if strings.TrimSpace(key) == "" {
		return hostKeyFingerprintUnknown
	}
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key))
	if err != nil {
		return sshHostKeyFingerprintUnparseable
	}
	return ssh.FingerprintSHA256(pk)
}

// SameHostKey reports whether two authorized_keys format keys denote the
// same public key (ignoring comments and whitespace). Unparseable keys compare
// by exact string.
func SameHostKey(a, b string) bool {
	pa, _, _, _, errA := ssh.ParseAuthorizedKey([]byte(a))
	pb, _, _, _, errB := ssh.ParseAuthorizedKey([]byte(b))
	if errA != nil || errB != nil {
		return strings.TrimSpace(a) == strings.TrimSpace(b)
	}
	return bytes.Equal(pa.Marshal(), pb.Marshal())
}
