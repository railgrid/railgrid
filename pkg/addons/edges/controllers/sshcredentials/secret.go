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

// Package sshcredentials keeps what a server's agent reported about reaching
// its machine over SSH.
//
// The agent hands its SSH credentials and its sshd host key to the
// ssh-credentials verb, which writes them, and nothing else, into one Secret
// per server (Secret). The Secret is the record: the reconciler here derives
// the server's status.sshCredentials, status.sshHostKey and the
// SSHHostKeyChanged condition from it, and keeps the namespace it lives in.
//
// The Secret is named after the server's UID and owned by the server, so it
// is garbage collected with it and a server created again under the same
// name never inherits its predecessor's credentials.
package sshcredentials

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/identity"
)

const (
	// Namespace is where the SSH credentials of a workspace's servers are
	// kept. The reconciler creates it.
	Namespace = "railgrid-system"
	// Label marks a server's SSH credentials Secret, besides
	// identity.OwnerLabel, which keeps it inside the add-on's secrets claim.
	Label = "edges.railgrid.ai/ssh-credentials"

	// The Secret's keys. Password and PrivateKey are what readStatusSSHCreds
	// in the ssh verb reads through status.sshCredentials.
	UsernameKey   = "username"
	PasswordKey   = "password"
	PrivateKeyKey = "privateKey"
	HostKeyKey    = "hostKey"
)

// SecretName is the Secret one server's SSH credentials are kept in. It
// hashes the kind, the name and the UID, so a LinuxServer and a MacOSServer
// never share one (whatever their names), and a server created again under a
// deleted one's name gets a Secret of its own.
func SecretName(gvr schema.GroupVersionResource, name string, uid types.UID) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{gvr.Group, gvr.Resource, name, string(uid)}, "/")))
	return identity.Owner + "-ssh-" + hex.EncodeToString(sum[:])[:16]
}

// Secret is the Secret holding what a server's agent reported, owned by the
// server (kind is its Kind). It is exactly the request: nothing is merged
// with what an earlier report said.
func Secret(gvr schema.GroupVersionResource, kind, name string, uid types.UID, reported agentapi.SSHCredentials) *corev1.Secret {
	labels := identity.Labels()
	labels[Label] = "true"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      SecretName(gvr, name, uid),
			Namespace: Namespace,
			// The owner label keeps this Secret inside the add-on's `secrets`
			// claim. Without it the add-on writes a credential it can no
			// longer read back.
			Labels:          labels,
			OwnerReferences: []metav1.OwnerReference{OwnerReference(gvr, kind, name, uid)},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{UsernameKey: []byte(reported.Username)},
	}
	if reported.Password != "" {
		secret.Data[PasswordKey] = []byte(reported.Password)
	}
	if len(reported.PrivateKey) > 0 {
		secret.Data[PrivateKeyKey] = reported.PrivateKey
	}
	if hostKey := strings.TrimSpace(reported.HostKey); hostKey != "" {
		secret.Data[HostKeyKey] = []byte(hostKey)
	}
	return secret
}

// OwnerReference makes this incarnation of the server the controller of its
// SSH credentials Secret. No blockOwnerDeletion: the Secret holds nothing up.
func OwnerReference(gvr schema.GroupVersionResource, kind, name string, uid types.UID) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: gvr.GroupVersion().String(),
		Kind:       kind,
		Name:       name,
		UID:        uid,
		Controller: ptr.To(true),
	}
}
