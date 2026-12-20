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
)

// +genclient
// +genclient:nonNamespaced
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=mac
// +kubebuilder:printcolumn:name="Phase",type="string",JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Connected",type="boolean",JSONPath=".status.connected"
// +kubebuilder:printcolumn:name="Last Heartbeat",type="date",JSONPath=".status.lastHeartbeatTime"
// +kubebuilder:printcolumn:name="Harness",type="string",JSONPath=".spec.harness.mode"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:printcolumn:name="Agent Version",type="string",JSONPath=".status.agentVersion",priority=1
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// MacOSServer is a Mac, reached through the reverse tunnel its agent holds
// open: for each coding harness the machine offers, its runner,
//
//	/clusters/{cluster}/apis/edges.railgrid.ai/v1alpha1/macosservers/{name}/harness/{harness}/...
//
// and, when the Mac's Remote Login (sshd) is on, a shell over SSH:
//
//	/clusters/{cluster}/apis/edges.railgrid.ai/v1alpha1/macosservers/{name}/ssh
type MacOSServer struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              MacOSServerSpec   `json:"spec,omitempty"`
	Status            MacOSServerStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// MacOSServerList is a list of MacOSServer resources.
type MacOSServerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MacOSServer `json:"items"`
}

// MacOSServerSpec defines the desired state of a MacOSServer. A Mac is
// reached and configured like a Linux server, field for field.
type MacOSServerSpec struct {
	// SSHPort is the port the Mac's sshd (Remote Login) listens on (default: 22).
	// +optional
	// +kubebuilder:default=22
	SSHPort int `json:"sshPort,omitempty"`

	// SSHKeySecretRef references a Secret containing the SSH private key (key: id_rsa).
	// +optional
	SSHKeySecretRef *corev1.SecretReference `json:"sshKeySecretRef,omitempty"`

	// SSHUserMapping controls how the SSH username is determined for callers.
	// +kubebuilder:validation:Enum=inherited;provided;identity
	// +kubebuilder:default=inherited
	// +optional
	SSHUserMapping SSHUserMappingMode `json:"sshUserMapping,omitempty"`

	// SSHCredentialsRef references a Secret with admin-configured SSH credentials.
	// +optional
	SSHCredentialsRef *corev1.SecretReference `json:"sshCredentialsRef,omitempty"`

	// SSHHostKey pins the sshd host public key (authorized_keys format, e.g.
	// "ssh-ed25519 AAAA...") SSH sessions are verified against. When
	// set it takes precedence over the agent-reported status.sshHostKey, which
	// a compromised agent could otherwise assert.
	// +optional
	SSHHostKey string `json:"sshHostKey,omitempty"`

	// SSHHostKeyPolicy controls what happens when no host key is known (neither
	// spec.sshHostKey nor status.sshHostKey is set): "strict" refuses the SSH
	// session; "tofu" trusts the key presented on the first session, records it
	// in status.sshHostKey and enforces it from then on. A known key is always
	// enforced regardless of the policy.
	// +kubebuilder:validation:Enum=strict;tofu
	// +kubebuilder:default=strict
	// +optional
	SSHHostKeyPolicy SSHHostKeyPolicy `json:"sshHostKeyPolicy,omitempty"`

	// Harness decides which coding harnesses this Mac offers, each as a
	// runner reached through the harness verb. Unset means the default,
	// which is "auto": every harness installed for the account the agent
	// runs as. Set mode "none" to turn the Mac into a plain edge again; the
	// agent applies the change without a restart.
	// +optional
	Harness *EdgeHarnessSpec `json:"harness,omitempty"`

	// Folders enrolls local directories or git repositories on this Mac for
	// ACP harness threads. Each path is validated against the agent's
	// --allowed-folder-roots ceiling (fail-closed when unset).
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=id
	// +optional
	Folders []EdgeFolderSpec `json:"folders,omitempty"`

	// FolderSets defines named multi-folder presets referencing spec.folders.
	// +kubebuilder:validation:MaxItems=16
	// +listType=map
	// +listMapKey=id
	// +optional
	FolderSets []EdgeFolderSetSpec `json:"folderSets,omitempty"`
}

// MacOSServerStatus defines the observed state of a MacOSServer.
type MacOSServerStatus struct {
	// ConnectionStatus is the tunnel and connection state.
	ConnectionStatus `json:",inline"`

	// SSHCredentials holds the SSH auth credentials, set by the agent.
	// +optional
	SSHCredentials *SSHCredentials `json:"sshCredentials,omitempty"`

	// SSHHostKey is the SSH host public key reported by the agent (authorized_keys
	// format). Recorded once, on the first report (or on the first "tofu"
	// session), and never replaced automatically: a differing later report sets
	// the SSHHostKeyChanged condition instead. Overridden by spec.sshHostKey.
	// Empty while the Mac's Remote Login is off.
	// +optional
	SSHHostKey string `json:"sshHostKey,omitempty"`

	// Harnesses are the coding harnesses this Mac's agent knows about,
	// reported by the agent: every one, whether or not it is installed or
	// enabled, so that "installed but switched off" and "asked for but not
	// installed" are both answers. The HarnessReady condition sums them up.
	// +kubebuilder:validation:MaxItems=8
	// +listType=map
	// +listMapKey=name
	// +optional
	Harnesses []HarnessStatus `json:"harnesses,omitempty"`

	// Folders reports host-side validation and git metadata for each entry in spec.folders.
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=id
	// +optional
	Folders []EdgeFolderStatus `json:"folders,omitempty"`

	// AllowedFolderRootsConfigured reports whether the edge agent was started
	// with at least one valid --allowed-folder-roots entry.
	// +optional
	AllowedFolderRootsConfigured bool `json:"allowedFolderRootsConfigured,omitempty"`
}
