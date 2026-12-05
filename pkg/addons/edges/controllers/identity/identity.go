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

// Package identity is the identity an edge's agent authenticates with: a
// ServiceAccount of the workspace the edge is in, scoped to that one edge.
//
// It is four objects, all named after the edge and its UID: the
// ServiceAccount, a ClusterRole with Rules, the binding between them, and the
// Secret kcp puts the ServiceAccount's token in. The reconciler here creates
// them, owned by the edge, so they are garbage collected with it, which
// revokes the token. The agent endpoint (agents) only
// reads the token, to hand it to an agent that joins.
//
// The add-on writes them as itself, through its export, so the export claims
// serviceaccounts, clusterroles, clusterrolebindings and secrets, each limited
// to objects carrying OwnerLabel.
package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// Namespace is where the ServiceAccount and its token Secret live.
	Namespace = metav1.NamespaceDefault
	// OwnerLabel marks an object the add-on wrote into a workspace that bound
	// it. The export's permission claims select on it, so the add-on reaches
	// those objects and no others of their type.
	OwnerLabel = "railgrid.ai/owner"
	// Owner is OwnerLabel's value for this add-on.
	Owner = "edges"
)

// ErrNotReady is an identity whose token kcp has not issued yet, or that the
// reconciler has not created yet.
var ErrNotReady = errors.New("the edge's agent identity is not ready")

// Labels is what every object the add-on writes for an edge carries.
func Labels() map[string]string {
	return map[string]string{OwnerLabel: Owner}
}

// Name is the name of the four objects of one edge's identity. The UID is
// part of it, so an edge deleted and recreated under the same name never
// inherits its predecessor's credential.
func Name(gvr schema.GroupVersionResource, edgeName string, uid types.UID) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{gvr.Group, gvr.Resource, edgeName, string(uid)}, "/")))
	return Owner + "-" + hex.EncodeToString(sum[:])[:16]
}

// Verbs are the verbs an edge's own agent may call on its own edge.
//
//   - proxy              the agent's tunnel, and the connections it opens back
//   - ssh-credentials    a LinuxServer agent hands its SSH credentials over
//   - k8s, ssh, harness  the verbs carried over the tunnel
//
// The list is per agent, not per kind: a verb the edge's kind does not serve
// is a 404 either way. It has to be a subset of what the server serves
// (tunnel/grammar.go); TestGrantedVerbsAreServed pins the two. The
// workspace's mcp resource is not here: it is the workspace's, not one
// edge's, and an agent has no business with the tools of other edges.
var Verbs = []string{"harness", "k8s", "proxy", "ssh", "ssh-credentials"}

// Rules is everything an edge's agent may do in the workspace. Every rule is
// on the add-on's own group, and every per-edge rule names this edge alone:
// there is no core group here, no wildcard and no unnamed write.
func Rules(gvr schema.GroupVersionResource, edgeName string) []rbacv1.PolicyRule {
	subresources := make([]string, 0, len(Verbs))
	for _, verb := range Verbs {
		subresources = append(subresources, gvr.Resource+"/"+verb)
	}
	return []rbacv1.PolicyRule{
		// A verb is answered only to a caller who may read the object it is
		// on, so the agent reads exactly its own edge.
		{
			APIGroups:     []string{gvr.Group},
			Resources:     []string{gvr.Resource},
			ResourceNames: []string{edgeName},
			Verbs:         []string{"get"},
		},
		// The verbs, on this edge. kcp authorizes each call before
		// forwarding it: a POST as create, a WebSocket upgrade (the tunnel)
		// as get.
		{
			APIGroups:     []string{gvr.Group},
			Resources:     subresources,
			ResourceNames: []string{edgeName},
			Verbs:         []string{"create", "get"},
		},
		// The agent watches its own edge for spec changes and reports its
		// status. RBAC cannot scope list/watch to a name, so those are on the
		// kind.
		{
			APIGroups: []string{gvr.Group},
			Resources: []string{gvr.Resource},
			Verbs:     []string{"list", "watch"},
		},
		{
			APIGroups:     []string{gvr.Group},
			Resources:     []string{gvr.Resource + "/status"},
			ResourceNames: []string{edgeName},
			Verbs:         []string{"get", "update", "patch"},
		},
	}
}

// Ensure brings the identity of one edge to what it should be: the four
// objects exist, owned by the edge, and the role carries Rules. It does not
// wait for the token; kcp issues it into the Secret on its own. Idempotent.
//
// Nothing deletes the identity: the edge owns it, and it goes when the edge
// does.
//
// reader has to read the workspace directly, not through a cache: the claims
// on these types grant no list or watch.
func Ensure(ctx context.Context, reader client.Reader, writer client.Writer, gvr schema.GroupVersionResource, kind, edgeName string, uid types.UID) error {
	name := Name(gvr, edgeName, uid)
	meta := func(namespace string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: Labels(), OwnerReferences: []metav1.OwnerReference{{
			APIVersion: gvr.GroupVersion().String(), Kind: kind, Name: edgeName, UID: uid,
		}}}
	}
	create := func(object client.Object) error {
		if err := writer.Create(ctx, object); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("%T %s: %w", object, name, err)
		}
		return nil
	}

	rules := Rules(gvr, edgeName)
	role := &rbacv1.ClusterRole{ObjectMeta: meta(""), Rules: rules}
	if err := writer.Create(ctx, role); apierrors.IsAlreadyExists(err) {
		// Updated, not left as created: a rule the add-on stops granting has
		// to actually go.
		if err := reader.Get(ctx, client.ObjectKey{Name: name}, role); err != nil {
			return fmt.Errorf("ClusterRole %s: %w", name, err)
		}
		if !equality.Semantic.DeepEqual(role.Rules, rules) {
			role.Rules = rules
			if err := writer.Update(ctx, role); err != nil {
				return fmt.Errorf("ClusterRole %s: %w", name, err)
			}
		}
	} else if err != nil {
		return fmt.Errorf("ClusterRole %s: %w", name, err)
	}

	secret := &corev1.Secret{ObjectMeta: meta(Namespace), Type: corev1.SecretTypeServiceAccountToken}
	secret.Annotations = map[string]string{corev1.ServiceAccountNameKey: name}
	return errors.Join(
		create(&corev1.ServiceAccount{ObjectMeta: meta(Namespace)}),
		create(&rbacv1.ClusterRoleBinding{
			ObjectMeta: meta(""),
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name},
			Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: name, Namespace: Namespace}},
		}),
		create(secret),
	)
}

// Token reads the token of one edge's identity. It is ErrNotReady until the
// reconciler has created the identity and kcp has issued the token.
func Token(ctx context.Context, reader client.Reader, gvr schema.GroupVersionResource, edgeName string, uid types.UID) (string, error) {
	secret := &corev1.Secret{}
	err := reader.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: Name(gvr, edgeName, uid)}, secret)
	if apierrors.IsNotFound(err) {
		return "", ErrNotReady
	}
	if err != nil {
		return "", err
	}
	token := secret.Data[corev1.ServiceAccountTokenKey]
	if len(token) == 0 {
		return "", ErrNotReady
	}
	return string(token), nil
}
