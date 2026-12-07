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

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ConnectionPhase describes the lifecycle phase of a connectable resource.
type ConnectionPhase string

const (
	ConnectionPhaseScheduling   ConnectionPhase = "Scheduling"
	ConnectionPhaseReady        ConnectionPhase = "Ready"
	ConnectionPhaseDisconnected ConnectionPhase = "Disconnected"
)

// ConnectionConditionRegistered indicates the edge's agent has connected.
const ConnectionConditionRegistered = "Registered"

// ConnectionConditionSSHHostKeyChanged is set True on an SSH-server kind when a
// reconnecting agent reports an sshd host key whose fingerprint differs from the
// key already recorded in status.sshHostKey. The recorded key is never replaced
// automatically (the report is agent-asserted); an operator resolves the
// condition by pinning spec.sshHostKey or clearing status.sshHostKey.
const ConnectionConditionSSHHostKeyChanged = "SSHHostKeyChanged"

// ConnectionConditionAgentIdentity says whether the identity the edge's agent
// authenticates with is as the add-on keeps it: True while it is, False with
// what differs when an object of it was changed in a way the add-on reports
// rather than repairs, and False while a deleted edge's token cannot be
// revoked (the edge is held until it is).
const ConnectionConditionAgentIdentity = "AgentIdentity"

// ConnectionStatus is the tunnel/connection state shared by every connectable
// kind, inlined into each kind's status.
type ConnectionStatus struct {
	// Phase describes the current lifecycle phase.
	Phase ConnectionPhase `json:"phase,omitempty"`
	// Connected indicates whether the agent currently has an active tunnel.
	Connected bool `json:"connected"`
	// Hostname is the hostname reported by the connected agent.
	Hostname string `json:"hostname,omitempty"`
	// URL is the path, relative to kcp, this edge is reached at.
	// +optional
	URL string `json:"URL,omitempty"`
	// WorkspacePath is the kcp workspace path this resource lives in.
	// +optional
	WorkspacePath string `json:"workspacePath,omitempty"`
	// Labels are propagated from the agent.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
	// AgentVersion is the version of the railgrid binary on the agent.
	// +optional
	AgentVersion string `json:"agentVersion,omitempty"`
	// LastHeartbeatTime is when the agent's tunnel was last known alive: the
	// lifecycle reconciler copies the tunnel registry Lease's renewTime
	// here while the edge is connected (the agent's own heartbeat also stamps
	// it when it can reach the API).
	// +optional
	LastHeartbeatTime *metav1.Time `json:"lastHeartbeatTime,omitempty"`
	// Conditions represent the latest observations of state.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Connectable is implemented by every connectable kind. It exposes the shared
// ConnectionStatus so the token, identity and lifecycle reconcilers operate on
// all kinds with one code path.
//
// +k8s:deepcopy-gen=false
type Connectable interface {
	client.Object
	// GetConnectionStatus returns a pointer to the embedded ConnectionStatus.
	GetConnectionStatus() *ConnectionStatus
}

// SSHUserMappingMode controls SSH username selection for SSH-server kinds.
type SSHUserMappingMode string

const (
	SSHUserMappingInherited SSHUserMappingMode = "inherited"
	SSHUserMappingProvided  SSHUserMappingMode = "provided"
	SSHUserMappingIdentity  SSHUserMappingMode = "identity"
)

// SSHHostKeyPolicy controls what the add-on does when it opens an SSH session
// to a server-kind edge for which no host key is known (neither spec.sshHostKey
// nor status.sshHostKey is set). A known key is always enforced.
type SSHHostKeyPolicy string

const (
	// SSHHostKeyPolicyStrict refuses the session until a key is known. Default.
	SSHHostKeyPolicyStrict SSHHostKeyPolicy = "strict"
	// SSHHostKeyPolicyTOFU (trust on first use) accepts the key the server
	// presents on the first session, records it in status.sshHostKey, and
	// enforces it from then on.
	SSHHostKeyPolicyTOFU SSHHostKeyPolicy = "tofu"
)

// SSHCredentials holds SSH authentication credentials for SSH-server kinds.
type SSHCredentials struct {
	// Username is the SSH username to authenticate as.
	Username string `json:"username"`
	// PasswordSecretRef references a Secret containing the SSH password (key: "password").
	// +optional
	PasswordSecretRef *corev1.SecretReference `json:"passwordSecretRef,omitempty"`
	// PrivateKeySecretRef references a Secret containing the SSH private key (key: "privateKey").
	// +optional
	PrivateKeySecretRef *corev1.SecretReference `json:"privateKeySecretRef,omitempty"`
}
