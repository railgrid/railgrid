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

// Package agentapi is what an edge's agent and the add-on say to each other:
// where the agent connects, the headers of that connection, and the bodies it
// sends. Both sides build from this package, so neither can drift, and the
// agent needs nothing else of the add-on's.
package agentapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	// Root is the first path segment of everything the add-on serves agents.
	Root = "agent"
	// Verb is what an agent does to its edge: hold its tunnel open. It is
	// also the RBAC subresource the agent's identity is granted for it.
	Verb = "proxy"

	// CredentialHeader carries the enrolment bundle (Credential, encoded) on
	// the WebSocket upgrade response of a connection made with a join token.
	CredentialHeader = "X-Railgrid-Agent-Credential"
	// HostnameHeader carries the name of the machine the agent runs on, on
	// every WebSocket upgrade request.
	HostnameHeader = "X-Railgrid-Agent-Hostname"
)

// The kinds of edge an agent can be, and the resource each is.
const (
	ResourceKubernetesClusters = "kubernetesclusters"
	ResourceLinuxServers       = "linuxservers"
)

// TunnelPath is where the agent of one edge connects, on the add-on's own
// address: /agent/clusters/{cluster}/{resource}/{name}/proxy.
func TunnelPath(cluster, resource, name string) string {
	return "/" + Root + "/clusters/" + cluster + "/" + resource + "/" + name + "/" + Verb
}

// Credential is the enrolment bundle: the token of the edge's own identity,
// and where to use it. An agent that holds one needs nothing compiled in.
type Credential struct {
	// Token is the bearer the agent presents on every reconnect and on every
	// call it makes to kcp. It is the token of the edge's ServiceAccount and
	// stops working when the edge is deleted.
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

// Encode renders the bundle for CredentialHeader.
func (c Credential) Encode() (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("encoding the agent credential: %w", err)
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// DecodeCredential parses what Encode produced.
func DecodeCredential(encoded string) (Credential, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return Credential{}, fmt.Errorf("decoding the agent credential: %w", err)
	}
	var credential Credential
	if err := json.Unmarshal(raw, &credential); err != nil {
		return Credential{}, fmt.Errorf("parsing the agent credential: %w", err)
	}
	if strings.TrimSpace(credential.Token) == "" {
		return Credential{}, fmt.Errorf("the agent credential carries no token")
	}
	return credential, nil
}

// SSHCredentials is what a host agent POSTs to its edge's ssh-credentials
// verb: how its machine is reached over SSH. The agent holds these because it
// generated them or was configured with them locally.
type SSHCredentials struct {
	Username   string `json:"username"`
	Password   string `json:"password,omitempty"`
	PrivateKey []byte `json:"privateKey,omitempty"`
	// HostKey is the machine's sshd host public key in authorized_keys form.
	HostKey string `json:"hostKey,omitempty"`
}
