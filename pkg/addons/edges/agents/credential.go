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

package agents

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/identity"
	edgesvw "github.com/railgrid/railgrid/pkg/addons/edges/virtual-workspaces/edges"
)

// AgentCredentialHeader carries the enrolment bundle on the WebSocket upgrade
// response of a join-token connect.
const AgentCredentialHeader = "X-Railgrid-Agent-Credential"

// AgentCredential is the enrolment bundle, base64(JSON) in the header above:
// the token of the edge's own identity, and where to use it. An agent that
// holds one needs nothing compiled in.
type AgentCredential struct {
	// Token is the bearer the agent presents on every reconnect and on every
	// call it makes to kcp. It is the token of the edge's ServiceAccount (see
	// agentidentity) and stops working when the edge is deleted.
	Token string `json:"token"`

	// HubURL is kcp's public address.
	HubURL string `json:"hubURL"`
	// CACertData is the CA (PEM) to verify that address with. Empty means
	// the system pool.
	CACertData []byte `json:"caCertData,omitempty"`

	// Which object this credential is for.
	ClusterID string `json:"clusterID"`
	Resource  string `json:"resource"`
	Name      string `json:"name"`

	// SSHCredentialsPath is the path, relative to HubURL, a host agent hands
	// its SSH credentials to. Empty for a kind with no SSH.
	SSHCredentialsPath string `json:"sshCredentialsPath,omitempty"`
}

// Encode renders the bundle for the upgrade header.
func (c AgentCredential) Encode() (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("encoding the agent credential: %w", err)
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// DecodeAgentCredential parses what Encode produced. It lives here so the
// agent and the add-on cannot drift on the wire format.
func DecodeAgentCredential(encoded string) (AgentCredential, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return AgentCredential{}, fmt.Errorf("decoding the agent credential: %w", err)
	}
	var credential AgentCredential
	if err := json.Unmarshal(raw, &credential); err != nil {
		return AgentCredential{}, fmt.Errorf("parsing the agent credential: %w", err)
	}
	if strings.TrimSpace(credential.Token) == "" {
		return AgentCredential{}, fmt.Errorf("the agent credential carries no token")
	}
	return credential, nil
}

// enrolmentHeader renders the edge's agent credential for the WebSocket
// upgrade response.
//
// The UID is read from the edge, not taken from the request: the identity is
// named after it, so a deleted and recreated edge cannot inherit its
// predecessor's credential.
func (p *Server) enrolmentHeader(ctx context.Context, kind edgesv1alpha1.ConnectableKind, cluster, name string) (string, error) {
	reader, _, err := p.workspace(ctx, cluster)
	if err != nil {
		return "", err
	}
	edge := kind.New()
	if err := reader.Get(ctx, client.ObjectKey{Name: name}, edge); err != nil {
		return "", fmt.Errorf("reading %s %s/%s: %w", kind.GVR.Resource, cluster, name, err)
	}
	credential, err := p.agentCredential(ctx, kind.GVR, cluster, name, edge.GetUID())
	if err != nil {
		return "", err
	}
	return credential.Encode()
}

// agentCredential is the enrolment bundle of one edge: the token the edge
// reconciler's identity carries, read from its Secret. It is
// identity.ErrNotReady until that identity exists and kcp has issued its
// token; the agent keeps its join token and asks again.
func (p *Server) agentCredential(ctx context.Context, gvr schema.GroupVersionResource, cluster, name string, uid types.UID) (AgentCredential, error) {
	reader, _, err := p.workspace(ctx, cluster)
	if err != nil {
		return AgentCredential{}, err
	}
	token, err := identity.Token(ctx, reader, gvr, name, uid)
	if err != nil {
		return AgentCredential{}, err
	}
	credential := AgentCredential{
		Token:      token,
		HubURL:     p.hubExternalURL,
		CACertData: p.hubCAData,
		ClusterID:  cluster,
		Resource:   gvr.Resource,
		Name:       name,
	}
	if edgesvw.Serves(gvr.Resource, edgesvw.VerbSSHCredentials) {
		credential.SSHCredentialsPath = edgesvw.VerbPath(cluster, gvr.Resource, name, edgesvw.VerbSSHCredentials)
	}
	return credential, nil
}
