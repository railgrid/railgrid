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
// them, owned by the edge, watches them and repairs them. When the edge is
// deleted, its finalizer revokes the token (the Secret is deleted at once)
// and kcp's garbage collector removes the rest after the edge is gone. The
// agent endpoint (agents) only reads the token, to hand it to an agent that
// joins.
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
	"k8s.io/utils/ptr"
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

// Outcome is what Ensure found besides errors.
type Outcome struct {
	// Requeue is set when an object was just created, or could not be read
	// back yet: the cache is behind, and the next pass compares it.
	Requeue bool
	// Drift is what differs from what it should be and is reported rather
	// than repaired: the add-on claims no update on ServiceAccounts or
	// bindings, so a disowned object or a binding whose roleRef or subjects
	// were changed is left for a person, and named here.
	Drift []string
}

// Ensure brings the identity of one edge to what it should be: the four
// objects exist, labelled for the add-on's claims and owned by this
// incarnation of the edge. It does not wait for the token; kcp issues it into
// the Secret on its own. Idempotent.
//
// What exists is compared, never taken on trust. What the add-on may write it
// repairs: a role whose rules drifted is updated (a rule the add-on stops
// granting has to actually go), and a token Secret of another type or for
// another ServiceAccount is deleted, to be created again on the next pass.
// Everything else that differs (an owner reference removed, a binding
// pointing elsewhere or at other subjects) is reported in Outcome.Drift.
// An object without OwnerLabel is outside the claim and cannot be read at
// all: its Create answers AlreadyExists, which is a quiet requeue, the same
// as a cache that has not caught up.
//
// The identity goes with the edge: the reconciler revokes the token when the
// edge is deleted (Revoke), and kcp's garbage collector takes the rest.
func Ensure(ctx context.Context, c client.Client, gvr schema.GroupVersionResource, kind, edgeName string, uid types.UID) (Outcome, error) {
	name := Name(gvr, edgeName, uid)
	owner := OwnerReference(gvr, kind, edgeName, uid)
	meta := func(namespace string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: Labels(), OwnerReferences: []metav1.OwnerReference{owner}}
	}

	rules := Rules(gvr, edgeName)
	role, gotRole := &rbacv1.ClusterRole{ObjectMeta: meta(""), Rules: rules}, &rbacv1.ClusterRole{}
	account, gotAccount := &corev1.ServiceAccount{ObjectMeta: meta(Namespace)}, &corev1.ServiceAccount{}
	binding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: meta(""),
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: name, Namespace: Namespace}},
	}
	gotBinding := &rbacv1.ClusterRoleBinding{}
	secret, gotSecret := &corev1.Secret{ObjectMeta: meta(Namespace), Type: corev1.SecretTypeServiceAccountToken}, &corev1.Secret{}
	secret.Annotations = map[string]string{corev1.ServiceAccountNameKey: name}

	var out Outcome
	errs := []error{
		out.ensure(ctx, c, role, gotRole, uid, func() (fix, replace bool, drift string) {
			if equality.Semantic.DeepEqual(gotRole.Rules, rules) {
				return false, false, ""
			}
			gotRole.Rules = rules
			return true, false, ""
		}),
		out.ensure(ctx, c, account, gotAccount, uid, nil),
		out.ensure(ctx, c, binding, gotBinding, uid, func() (bool, bool, string) {
			if gotBinding.RoleRef != binding.RoleRef || !equality.Semantic.DeepEqual(gotBinding.Subjects, binding.Subjects) {
				return false, false, fmt.Sprintf("ClusterRoleBinding %s binds %v to %s %s, not the edge's ServiceAccount to its role", name, gotBinding.Subjects, gotBinding.RoleRef.Kind, gotBinding.RoleRef.Name)
			}
			return false, false, ""
		}),
		out.ensure(ctx, c, secret, gotSecret, uid, func() (bool, bool, string) {
			replace := gotSecret.Type != secret.Type || gotSecret.Annotations[corev1.ServiceAccountNameKey] != name
			return false, replace, ""
		}),
	}
	return out, errors.Join(errs...)
}

// ensure creates want, or compares it with what is there (read into got).
// check handles what is particular to the kind: it reports whether it fixed
// got (which is then updated), whether got differs in a field that cannot be
// changed (it is then deleted, and the next pass creates it again), or the
// drift to report. Every object must be owned by the edge (uid).
func (o *Outcome) ensure(ctx context.Context, c client.Client, want, got client.Object, uid types.UID, check func() (fix, replace bool, drift string)) error {
	kind := fmt.Sprintf("%T %s", want, want.GetName())
	err := c.Get(ctx, client.ObjectKeyFromObject(want), got)
	if apierrors.IsNotFound(err) {
		err = c.Create(ctx, want)
		if apierrors.IsAlreadyExists(err) || err == nil {
			// Created now, or created before and not in the cache yet: the
			// next pass reads it back and compares it.
			o.Requeue = true
			return nil
		}
		return fmt.Errorf("creating %s: %w", kind, err)
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", kind, err)
	}

	owned := false
	for _, ref := range got.GetOwnerReferences() {
		owned = owned || ref.UID == uid
	}
	if !owned {
		o.Drift = append(o.Drift, kind+" is not owned by the edge, so it would not go with it")
	}
	if check == nil {
		return nil
	}
	fix, replace, drift := check()
	if drift != "" {
		o.Drift = append(o.Drift, drift)
	}
	switch {
	case replace:
		gotUID := got.GetUID()
		if err := c.Delete(ctx, got, client.Preconditions{UID: &gotUID}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting %s, which cannot be repaired in place: %w", kind, err)
		}
		o.Requeue = true
	case fix:
		if err := c.Update(ctx, got); err != nil {
			return fmt.Errorf("repairing %s: %w", kind, err)
		}
	}
	return nil
}

// OwnerReference makes this incarnation of the edge the controller of its
// identity. No blockOwnerDeletion: nothing about the identity should hold
// the edge's deletion up.
func OwnerReference(gvr schema.GroupVersionResource, kind, edgeName string, uid types.UID) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: gvr.GroupVersion().String(),
		Kind:       kind,
		Name:       edgeName,
		UID:        uid,
		Controller: ptr.To(true),
	}
}

// Revoke deletes the token Secret of one edge's identity, which revokes the
// token at once: kcp accepts a ServiceAccount token from a Secret only while
// that Secret exists. The rest of the identity is left to kcp's garbage
// collector, which removes it once the edge is gone. Nothing to revoke is not
// an error.
func Revoke(ctx context.Context, c client.Client, gvr schema.GroupVersionResource, edgeName string, uid types.UID) error {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: Namespace, Name: Name(gvr, edgeName, uid)}}
	if err := c.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("revoking the token of %s %s: %w", gvr.Resource, edgeName, err)
	}
	return nil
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
