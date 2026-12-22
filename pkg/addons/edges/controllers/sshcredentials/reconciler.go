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

package sshcredentials

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/identity"
	utilssh "github.com/railgrid/railgrid/pkg/addons/edges/utils/ssh"
)

// Reconciler derives a server's SSH status from its SSH credentials Secret:
// status.sshCredentials points at the Secret while it holds a password or a
// private key, status.sshHostKey records the first host key the agent
// reported, and SSHHostKeyChanged says whether a later report disagrees. It
// is the one writer of status.sshCredentials and of SSHHostKeyChanged; it
// shares status.sshHostKey only with a "tofu" SSH session, and both write
// it only while it is empty.
type Reconciler struct {
	mgr  mcmanager.Manager
	kind edgesv1alpha1.ConnectableKind
}

// SetupWithManager registers the reconciler for one server kind. It
// reconciles on the server and on its Secret, mapped back through the
// Secret's owner reference.
func SetupWithManager(mgr mcmanager.Manager, kind edgesv1alpha1.ConnectableKind) error {
	if _, ok := edgesv1alpha1.NewServer(kind.GVR.Resource); !ok {
		return fmt.Errorf("%s is no kind of server", kind.Kind)
	}
	r := &Reconciler{mgr: mgr, kind: kind}
	return mcbuilder.ControllerManagedBy(mgr).
		Named("edge-ssh-credentials-"+kind.GVR.Resource).
		For(kind.New()).
		Watches(&corev1.Secret{}, mchandler.EnqueueRequestsFromMapFunc(identity.OwnerOf(kind.GVR.Group, kind.Kind)),
			mcbuilder.WithPredicates(predicate.NewPredicateFuncs(func(obj client.Object) bool {
				return obj.GetLabels()[Label] == "true"
			}))).
		Complete(r)
}

// Reconcile brings one server's SSH status to what its Secret says.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.mgr.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("getting cluster %s: %w", req.ClusterName, err)
	}
	return r.reconcile(ctx, cl.GetClient(), req.Name)
}

// reconcile holds the whole decision for one server, against a workspace
// client, so it can be exercised without a multicluster manager.
func (r *Reconciler) reconcile(ctx context.Context, c client.Client, name string) (ctrl.Result, error) {
	server, _ := edgesv1alpha1.NewServer(r.kind.GVR.Resource)
	if err := c.Get(ctx, client.ObjectKey{Name: name}, server); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !server.GetDeletionTimestamp().IsZero() {
		return ctrl.Result{}, nil
	}

	// The namespace the ssh-credentials verb writes into. The verb does not
	// make it: until it exists the verb answers 503 and the agent tries
	// again.
	if err := ensureNamespace(ctx, c); err != nil {
		return ctrl.Result{}, err
	}

	if err := r.deleteLegacySecret(ctx, c, name); err != nil {
		return ctrl.Result{}, err
	}

	secret := &corev1.Secret{}
	err := c.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: SecretName(r.kind.GVR, name, server.GetUID())}, secret)
	switch {
	case apierrors.IsNotFound(err):
		secret = nil
	case err != nil:
		return ctrl.Result{}, fmt.Errorf("reading the SSH credentials of %s %s: %w", r.kind.Kind, name, err)
	}

	status := server.ServerStatus()
	before := status.DeepCopy()
	Derive(status, secret)
	if equality.Semantic.DeepEqual(before, status) {
		return ctrl.Result{}, nil
	}
	if err := c.Status().Update(ctx, server); err != nil {
		return ctrl.Result{}, fmt.Errorf("recording the SSH credentials of %s %s: %w", r.kind.Kind, name, err)
	}
	return ctrl.Result{}, nil
}

// legacySecretName is where the ssh-credentials verb used to keep a server's
// SSH credentials, before the Secret was named after the server's UID and
// owned by it: "<name>-ssh-credentials", "<name>-macos-ssh-credentials" for
// a Mac, and empty for newer server kinds that never had a legacy Secret.
func legacySecretName(resource, name string) string {
	switch resource {
	case edgesv1alpha1.LinuxServerResource:
		return name + "-ssh-credentials"
	case edgesv1alpha1.MacOSServerResource:
		return name + "-macos-ssh-credentials"
	default:
		return ""
	}
}

// deleteLegacySecret deletes the server's Secret of the old name, if the
// add-on wrote it (it carries the owner label; nothing else is in the claim).
// It holds a password or a private key and nothing points at it any more:
// nothing owns it, so nothing else would ever remove it.
func (r *Reconciler) deleteLegacySecret(ctx context.Context, c client.Client, name string) error {
	secretName := legacySecretName(r.kind.GVR.Resource, name)
	if secretName == "" {
		return nil
	}
	legacy := &corev1.Secret{}
	err := c.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: secretName}, legacy)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the old SSH credentials Secret of %s %s: %w", r.kind.Kind, name, err)
	}
	if legacy.Labels[identity.OwnerLabel] != identity.Owner {
		return nil
	}
	uid := legacy.UID
	if err := c.Delete(ctx, legacy, client.Preconditions{UID: &uid}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting the old SSH credentials Secret %s/%s: %w", Namespace, legacy.Name, err)
	}
	return nil
}

// ensureNamespace makes Namespace exist in the workspace.
func ensureNamespace(ctx context.Context, c client.Client) error {
	namespace := &corev1.Namespace{}
	err := c.Get(ctx, client.ObjectKey{Name: Namespace}, namespace)
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("reading namespace %s: %w", Namespace, err)
	}
	namespace = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace}}
	if err := c.Create(ctx, namespace); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating namespace %s: %w", Namespace, err)
	}
	return nil
}

// Derive sets the SSH fields of a server's status from its SSH credentials
// Secret, nil when there is none.
func Derive(status *edgesv1alpha1.LinuxServerStatus, secret *corev1.Secret) {
	if secret == nil {
		status.SSHCredentials = nil
		return
	}
	status.SSHCredentials = credentials(secret)
	if hostKey := strings.TrimSpace(string(secret.Data[HostKeyKey])); hostKey != "" {
		applyReportedSSHHostKey(status, hostKey)
	}
}

// credentials is the reference to the Secret that goes into
// status.sshCredentials, or nil when it holds neither a password nor a key.
func credentials(secret *corev1.Secret) *edgesv1alpha1.SSHCredentials {
	password, privateKey := len(secret.Data[PasswordKey]) > 0, len(secret.Data[PrivateKeyKey]) > 0
	if !password && !privateKey {
		return nil
	}
	reference := &corev1.SecretReference{Name: secret.Name, Namespace: secret.Namespace}
	credentials := &edgesv1alpha1.SSHCredentials{Username: string(secret.Data[UsernameKey])}
	if password {
		credentials.PasswordSecretRef = reference
	}
	if privateKey {
		credentials.PrivateKeySecretRef = reference.DeepCopy()
	}
	return credentials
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
		if meta.FindStatusCondition(status.Conditions, condition) != nil {
			meta.SetStatusCondition(&status.Conditions, matchCondition())
		}
	case utilssh.SameHostKey(status.SSHHostKey, reported):
		if meta.FindStatusCondition(status.Conditions, condition) != nil {
			meta.SetStatusCondition(&status.Conditions, matchCondition())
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

func matchCondition() metav1.Condition {
	return metav1.Condition{
		Type: edgesv1alpha1.ConnectionConditionSSHHostKeyChanged, Status: metav1.ConditionFalse, Reason: "Match",
		Message: "The agent-reported SSH host key matches status.sshHostKey.",
	}
}
