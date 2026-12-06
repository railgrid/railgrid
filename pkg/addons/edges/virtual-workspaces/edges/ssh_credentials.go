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

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/sshcredentials"
)

// maxSSHCredentialsBody bounds the request: a username, a password and a
// private key, not an upload channel.
const maxSSHCredentialsBody = 1 << 20

// serveSSHCredentials handles the ssh-credentials verb: a server's agent
// handing over the SSH credentials the ssh verb will later reach it with,
// and its sshd host key.
//
// The agent does not write them itself: that would take access to Secrets,
// and an agent's identity has none. It proves, by passing the gate, that it
// is this edge; the add-on then writes, with its own claims, the one Secret
// derived from the edge (sshcredentials.Secret), owned by it and named after
// its UID. Nothing in the request names a destination, so an agent that lies
// about its credentials only ever lies about its own.
//
// The Secret is all the verb writes. The server's status (the reference to
// the Secret, the recorded host key, SSHHostKeyChanged) is derived from it by
// the sshcredentials reconciler, and so is the namespace it lives in: until
// that exists the verb answers 503 and the agent tries again.
func (p *Server) serveSSHCredentials(w http.ResponseWriter, r *http.Request, req Request, edge edgesv1alpha1.Connectable) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body agentapi.SSHCredentials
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
	kind, ok := edgesv1alpha1.ConnectableFor(req.Resource)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := p.storeSSHCredentials(r.Context(), kind, req.Cluster, edge, body); err != nil {
		p.logger.Error(err, "ssh-credentials: storing the secret", "cluster", req.Cluster, "edge", req.Name)
		w.Header().Set("Retry-After", "5")
		http.Error(w, "could not store the credentials", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// storeSSHCredentials writes the Secret holding one server's SSH credentials:
// created, or replaced with what this report says.
func (p *Server) storeSSHCredentials(ctx context.Context, kind edgesv1alpha1.ConnectableKind, cluster string, edge edgesv1alpha1.Connectable, body agentapi.SSHCredentials) error {
	reader, workspace, err := p.workspace(ctx, cluster)
	if err != nil {
		return err
	}
	secret := sshcredentials.Secret(kind.GVR, kind.Kind, edge.GetName(), edge.GetUID(), body)
	err = workspace.Create(ctx, secret)
	if apierrors.IsAlreadyExists(err) {
		existing := &corev1.Secret{}
		if err := reader.Get(ctx, client.ObjectKeyFromObject(secret), existing); err != nil {
			return fmt.Errorf("reading the SSH credentials secret: %w", err)
		}
		existing.Labels, existing.OwnerReferences, existing.Data = secret.Labels, secret.OwnerReferences, secret.Data
		err = workspace.Update(ctx, existing)
	}
	if err != nil {
		return fmt.Errorf("writing the SSH credentials secret %s/%s: %w", secret.Namespace, secret.Name, err)
	}
	p.logger.Info("SSH credentials stored for edge", "cluster", cluster, "edge", edge.GetName(), "user", body.Username)
	return nil
}
