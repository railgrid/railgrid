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
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	utilssh "github.com/railgrid/railgrid/pkg/addons/edges/utils/ssh"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/identity"
)

// sshCredentialsRequest is what a host agent POSTs to the ssh-credentials
// verb: how its machine is reached over SSH. The agent holds these because it
// generated them or was configured with them locally.
type sshCredentialsRequest struct {
	Username   string `json:"username"`
	Password   string `json:"password,omitempty"`
	PrivateKey []byte `json:"privateKey,omitempty"`
	// HostKey is the machine's sshd host public key in authorized_keys form.
	HostKey string `json:"hostKey,omitempty"`
}

const (
	// maxSSHCredentialsBody bounds the request: a username, a password and a
	// private key, not an upload channel.
	maxSSHCredentialsBody = 1 << 20
	// sshCredentialsNamespace is where the add-on keeps the SSH credentials of
	// a workspace's servers.
	sshCredentialsNamespace = "railgrid-system"
)

// serveSSHCredentials handles the ssh-credentials verb: a LinuxServer's agent
// handing over the SSH credentials the ssh verb will later reach it with.
//
// The agent does not write them itself: that would take access to Secrets,
// and an agent's identity has none. It proves, by passing the gate, that it
// is this edge; the add-on then writes, with its own claims, into the one
// namespace and the one Secret name derived from the edge. Nothing in the
// request names a destination, so an agent that lies about its credentials
// only ever lies about its own.
func (p *Server) serveSSHCredentials(w http.ResponseWriter, r *http.Request, req Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body sshCredentialsRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSSHCredentialsBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		http.Error(w, "malformed request", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Username) == "" {
		http.Error(w, "username is required", http.StatusBadRequest)
		return
	}
	if body.Password == "" && len(body.PrivateKey) == 0 && body.HostKey == "" {
		http.Error(w, "no credentials supplied", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	var credentials *edgesv1alpha1.SSHCredentials
	if body.Password != "" || len(body.PrivateKey) > 0 {
		var err error
		if credentials, err = p.storeSSHCredentials(ctx, req.ClusterID, req.Name, body); err != nil {
			p.logger.Error(err, "ssh-credentials: storing the secret", "cluster", req.ClusterID, "edge", req.Name)
			http.Error(w, "could not store the credentials", http.StatusServiceUnavailable)
			return
		}
	}
	err := p.updateLinuxServerStatus(ctx, req.ClusterID, req.Name, func(status *edgesv1alpha1.LinuxServerStatus) {
		if credentials != nil {
			status.SSHCredentials = credentials
		}
		if body.HostKey != "" {
			applyReportedSSHHostKey(status, body.HostKey)
		}
	})
	if err != nil {
		p.logger.Error(err, "ssh-credentials: recording them on the edge", "cluster", req.ClusterID, "edge", req.Name)
		http.Error(w, "could not record the credentials", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// storeSSHCredentials writes the Secret holding one server's SSH credentials
// and returns the reference to it that goes into the server's status.
func (p *Server) storeSSHCredentials(ctx context.Context, cluster, name string, body sshCredentialsRequest) (*edgesv1alpha1.SSHCredentials, error) {
	reader, workspace, err := p.workspace(ctx, cluster)
	if err != nil {
		return nil, err
	}
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: sshCredentialsNamespace}}
	if err := reader.Get(ctx, client.ObjectKeyFromObject(namespace), namespace); apierrors.IsNotFound(err) {
		if err := workspace.Create(ctx, namespace); err != nil && !apierrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("creating namespace %s: %w", sshCredentialsNamespace, err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("checking namespace %s: %w", sshCredentialsNamespace, err)
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name + "-ssh-credentials",
			Namespace: sshCredentialsNamespace,
			// The owner label keeps this Secret inside the add-on's `secrets`
			// claim. Without it the add-on writes a credential it can no
			// longer read back.
			Labels: map[string]string{
				identity.OwnerLabel:      identity.Owner,
				"edges.railgrid.ai/edge": name,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{},
	}
	reference := &corev1.SecretReference{Name: secret.Name, Namespace: secret.Namespace}
	credentials := &edgesv1alpha1.SSHCredentials{Username: body.Username}
	if body.Password != "" {
		secret.Data["password"] = []byte(body.Password)
		credentials.PasswordSecretRef = reference
	}
	if len(body.PrivateKey) > 0 {
		secret.Data["privateKey"] = body.PrivateKey
		credentials.PrivateKeySecretRef = reference
	}
	if err := workspace.Create(ctx, secret); apierrors.IsAlreadyExists(err) {
		existing := &corev1.Secret{}
		if err := reader.Get(ctx, client.ObjectKeyFromObject(secret), existing); err != nil {
			return nil, fmt.Errorf("reading the SSH credentials secret: %w", err)
		}
		existing.Labels, existing.Data = secret.Labels, secret.Data
		if err := workspace.Update(ctx, existing); err != nil {
			return nil, fmt.Errorf("updating the SSH credentials secret: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("creating the SSH credentials secret: %w", err)
	}
	p.logger.Info("SSH credentials stored for edge", "cluster", cluster, "edge", name, "user", body.Username)
	return credentials, nil
}

// applyReportedSSHHostKey records the sshd host key an agent reports the first
// time one is seen, and never replaces it. The report is the agent's word, so
// letting every report overwrite the record would let a compromised agent
// rotate the key SSH sessions are pinned to, silently. A later report of a
// different key sets the SSHHostKeyChanged condition, with both fingerprints,
// for an operator to resolve by pinning spec.sshHostKey or clearing
// status.sshHostKey; a report that matches the record clears it.
func applyReportedSSHHostKey(status *edgesv1alpha1.LinuxServerStatus, reported string) {
	const condition = edgesv1alpha1.ConnectionConditionSSHHostKeyChanged
	switch {
	case status.SSHHostKey == "":
		status.SSHHostKey = reported
	case utilssh.SameHostKey(status.SSHHostKey, reported):
		if meta.FindStatusCondition(status.Conditions, condition) != nil {
			meta.SetStatusCondition(&status.Conditions, metav1.Condition{
				Type: condition, Status: metav1.ConditionFalse, Reason: "Match",
				Message: "The agent-reported SSH host key matches status.sshHostKey.",
			})
		}
	default:
		meta.SetStatusCondition(&status.Conditions, metav1.Condition{
			Type: condition, Status: metav1.ConditionTrue, Reason: "FingerprintMismatch",
			Message: fmt.Sprintf("The agent reported SSH host key %s but status.sshHostKey holds %s; the recorded key is kept. "+
				"Pin spec.sshHostKey, or clear status.sshHostKey to accept the reported key.",
				utilssh.HostKeyFingerprint(reported), utilssh.HostKeyFingerprint(status.SSHHostKey)),
		})
	}
}
