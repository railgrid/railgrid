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
//
// The agent reaches the add-on only through kcp, as its edge's own identity:
// its tunnel is the proxy verb on its edge, a custom subresource of the
// add-on's APIExport that kcp forwards like any other.
package agentapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	// Group and Version are the edges API's.
	Group   = "edges.railgrid.ai"
	Version = "v1alpha1"

	// Verb is what an agent does to its edge: hold its tunnel open. It is
	// also the RBAC subresource the agent's identity is granted for it.
	Verb = "proxy"
	// PickupPath follows Verb in the path of the connections an agent opens
	// back when the add-on dials it: .../proxy/pickup[/{replica}].
	PickupPath = "pickup"
	// CredentialVerb is the verb that hands out an edge's agent credential,
	// to whoever may get it: the person connecting the edge.
	CredentialVerb = "agent-credential"

	// HostnameHeader carries the name of the machine the agent runs on, on
	// the tunnel's WebSocket upgrade request.
	HostnameHeader = "X-Railgrid-Agent-Hostname"
)

// The kinds of edge an agent can be, and the resource each is.
const (
	ResourceKubernetesClusters = "kubernetesclusters"
	ResourceLinuxServers       = "linuxservers"
	ResourceMacOSServers       = "macosservers"
	ResourceWindowsServers     = "windowsservers"
)

// IsServer reports whether resource is a machine's kind: a Linux server, a
// Mac or a Windows host, reached over SSH and offering coding harnesses.
func IsServer(resource string) bool {
	return resource == ResourceLinuxServers || resource == ResourceMacOSServers || resource == ResourceWindowsServers
}

// VerbPath is a verb on one edge, relative to kcp:
// /clusters/{cluster}/apis/edges.railgrid.ai/v1alpha1/{resource}/{name}/{verb}.
func VerbPath(cluster, resource, name, verb string) string {
	return strings.Join([]string{"", "clusters", cluster, "apis", Group, Version, resource, name, verb}, "/")
}

// TunnelPath is where the agent of one edge connects, relative to kcp: the
// edge's proxy verb.
func TunnelPath(cluster, resource, name string) string {
	return VerbPath(cluster, resource, name, Verb)
}

// Credential is what an agent runs with: the token of the edge's own
// identity, and where to use it. An agent that holds one needs nothing
// compiled in. The console hands it out (CredentialVerb), encoded, for the
// command that starts the agent.
type Credential struct {
	// Token is the bearer the agent presents on every call it makes to kcp,
	// its tunnel included. It is the token of the edge's ServiceAccount and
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

// Encode renders the credential the way the agent takes it.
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

// CredentialResponse is the body CredentialVerb answers with: the edge's
// Credential, encoded the way the agent takes it.
type CredentialResponse struct {
	Credential string `json:"credential"`
	// Release is the platform release the add-on is (e.g. "v0.4.6"), under
	// which the edge agent's image and Helm chart are published. Empty for a
	// build that is not a release: no chart of that version exists.
	Release string `json:"release,omitempty"`
}
