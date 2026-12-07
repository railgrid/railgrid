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

package kcp

import (
	"bytes"
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// The server identity of an organization's add-on (see the constants in
// apis/extensions/v1alpha1): what the hub keeps in the add-on workspace, so
// that the add-on's server can be run by something that holds no author's
// credential, and the copy of its kubeconfig in the team workspace the
// server runs in.
//
//	add-on workspace, default namespace
//	  ServiceAccount  railgrid-addon-server
//	  Secret          railgrid-addon-server-token       its token, issued by kcp
//	  Secret          railgrid-addon-server-kubeconfig  a kubeconfig for it
//	add-on workspace
//	  ClusterRoleBinding railgrid:addon-server           to railgrid:tenant-admin
//	team workspace, default namespace
//	  Secret          <request>-server-kubeconfig       the kubeconfig, copied
//
// The ServiceAccount holds the authors' role and nothing else: what the server
// may do is what an author of the add-on may do in its workspace. The token
// does not expire, like those of the platform services: nothing rotates the
// kubeconfig of a running server. Deleting the token Secret makes a new token
// on the next reconcile, and the copies follow.

// addonServerBinding binds the server's ServiceAccount to the authors' role.
const addonServerBinding = "railgrid:addon-server"

func addonServerTokenSecret() string { return extensionsv1alpha1.ServerServiceAccount + "-token" }

// EnsureAddonServerToken creates the server identity of the organization's
// add-on workspace addon, as far as it lives there, and returns its token.
// Idempotent; the same token is returned every time.
func (b *Bootstrapper) EnsureAddonServerToken(ctx context.Context, orgUUID, addon string) (string, error) {
	if !IsAddonWorkspace(addon) {
		return "", fmt.Errorf("%s is not the workspace of an organization's add-on", addon)
	}
	client, err := kubernetes.NewForConfig(b.ChildWorkspaceConfig(orgUUID, addon))
	if err != nil {
		return "", fmt.Errorf("creating add-on workspace client: %w", err)
	}
	return ensureAddonServerToken(ctx, client, tokenIssueTimeout)
}

func ensureAddonServerToken(ctx context.Context, client kubernetes.Interface, timeout time.Duration) (string, error) {
	const namespace = extensionsv1alpha1.ServerKubeconfigNamespace
	account := extensionsv1alpha1.ServerServiceAccount
	sa, err := client.CoreV1().ServiceAccounts(namespace).Get(ctx, account, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		sa, err = client.CoreV1().ServiceAccounts(namespace).Create(ctx, &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{Name: account, Labels: map[string]string{managedByLabel: "hub"}},
		}, metav1.CreateOptions{})
	}
	if err != nil {
		return "", fmt.Errorf("the server's ServiceAccount: %w", err)
	}
	if err := ensureAddonServerBinding(ctx, client); err != nil {
		return "", err
	}

	// The authors may write Secrets in their workspace. One of the token's
	// name that kcp does not fill for this ServiceAccount is not its token.
	secrets := client.CoreV1().Secrets(namespace)
	name := addonServerTokenSecret()
	existing, err := secrets.Get(ctx, name, metav1.GetOptions{})
	switch {
	case err == nil && !addonServerTokenOf(existing, sa):
		uid := existing.UID
		if err := secrets.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
			return "", fmt.Errorf("deleting a Secret %s/%s that is not the server's token: %w", namespace, name, err)
		}
		return "", fmt.Errorf("the Secret %s/%s was not the server's token; it was deleted and is made again", namespace, name)
	case apierrors.IsNotFound(err):
		owner := metav1.OwnerReference{APIVersion: "v1", Kind: "ServiceAccount", Name: sa.Name, UID: sa.UID}
		_, err = secrets.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Labels: map[string]string{managedByLabel: "hub"}, OwnerReferences: []metav1.OwnerReference{owner},
				Annotations: map[string]string{corev1.ServiceAccountNameKey: account},
			},
			Type: corev1.SecretTypeServiceAccountToken,
		}, metav1.CreateOptions{})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return "", fmt.Errorf("creating the server's token Secret: %w", err)
		}
	case err != nil:
		return "", err
	}

	// kcp fills the Secret with the token.
	var token string
	err = wait.PollUntilContextTimeout(ctx, 250*time.Millisecond, timeout, true, func(ctx context.Context) (bool, error) {
		secret, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		token = string(secret.Data[corev1.ServiceAccountTokenKey])
		return token != "", nil
	})
	if err != nil {
		return "", fmt.Errorf("waiting for kcp to issue the server's token: %w", err)
	}
	return token, nil
}

// addonServerTokenOf reports whether secret is a token Secret of sa: of the
// token type, for its name and, once kcp has filled it, for its UID.
func addonServerTokenOf(secret *corev1.Secret, sa *corev1.ServiceAccount) bool {
	if secret.Type != corev1.SecretTypeServiceAccountToken || secret.Annotations[corev1.ServiceAccountNameKey] != sa.Name {
		return false
	}
	uid := secret.Annotations[corev1.ServiceAccountUIDKey]
	return uid == "" || uid == string(sa.UID)
}

// ensureAddonServerBinding binds the server's ServiceAccount to the authors'
// role, and to nothing else: a binding of the name the authors changed is put
// back.
func ensureAddonServerBinding(ctx context.Context, client kubernetes.Interface) error {
	want := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: addonServerBinding, Labels: map[string]string{managedByLabel: "hub"}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: TenantAdminRoleName},
		Subjects: []rbacv1.Subject{{
			Kind: rbacv1.ServiceAccountKind, Name: extensionsv1alpha1.ServerServiceAccount, Namespace: extensionsv1alpha1.ServerKubeconfigNamespace,
		}},
	}
	bindings := client.RbacV1().ClusterRoleBindings()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := bindings.Get(ctx, want.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = bindings.Create(ctx, want, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(rbacv1.Resource("clusterrolebindings"), want.Name, err)
			}
			return err
		}
		if err != nil {
			return err
		}
		if current.RoleRef != want.RoleRef {
			// A role reference is immutable: the binding is made again.
			uid := current.UID
			if err := bindings.Delete(ctx, want.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
			return apierrors.NewConflict(rbacv1.Resource("clusterrolebindings"), want.Name, fmt.Errorf("its role was changed"))
		}
		if len(current.Subjects) == 1 && current.Subjects[0] == want.Subjects[0] {
			return nil
		}
		current.Subjects = want.Subjects
		_, err = bindings.Update(ctx, current, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return fmt.Errorf("binding the server's ServiceAccount: %w", err)
	}
	return nil
}

// WriteAddonServerKubeconfig stores the server's kubeconfig in the
// organization's add-on workspace addon, where its authors find it.
// Idempotent.
func (b *Bootstrapper) WriteAddonServerKubeconfig(ctx context.Context, orgUUID, addon string, kubeconfig []byte) error {
	client, err := kubernetes.NewForConfig(b.ChildWorkspaceConfig(orgUUID, addon))
	if err != nil {
		return fmt.Errorf("creating add-on workspace client: %w", err)
	}
	labels := map[string]string{managedByLabel: "hub", extensionsv1alpha1.AddonLabel: addon}
	return writeKubeconfigSecret(ctx, client, extensionsv1alpha1.ServerKubeconfigSecret, labels, kubeconfig)
}

// CopyAddonServerKubeconfig writes the server's kubeconfig of the add-on
// addon into the team workspace wsUUID of the organization, where the server
// runs. Whether the add-on may have it there is the caller's to decide.
// Idempotent.
func (b *Bootstrapper) CopyAddonServerKubeconfig(ctx context.Context, orgUUID, wsUUID, addon string, kubeconfig []byte) error {
	if IsAddonWorkspace(wsUUID) {
		return fmt.Errorf("%s is not a team workspace", wsUUID)
	}
	client, err := kubernetes.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating workspace client: %w", err)
	}
	return writeKubeconfigSecret(ctx, client, extensionsv1alpha1.ServerKubeconfigSecretName(addon), extensionsv1alpha1.ServerKubeconfigLabels(addon), kubeconfig)
}

// RemoveAddonServerKubeconfig deletes the copy of the server's kubeconfig of
// the add-on addon from the team workspace wsUUID. A Secret of the name the
// hub did not write for that add-on is left alone. Idempotent; a workspace
// that is gone holds nothing to delete.
func (b *Bootstrapper) RemoveAddonServerKubeconfig(ctx context.Context, orgUUID, wsUUID, addon string) error {
	client, err := kubernetes.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating workspace client: %w", err)
	}
	err = removeKubeconfigSecret(ctx, client, extensionsv1alpha1.ServerKubeconfigSecretName(addon), extensionsv1alpha1.ServerKubeconfigLabels(addon))
	if apierrors.IsForbidden(err) {
		// kcp answers a request into a workspace that no longer exists so.
		return nil
	}
	return err
}

// writeKubeconfigSecret brings the Secret name of the default namespace to
// kubeconfig, labelled with labels. A Secret of the name without those
// labels is somebody else's: it is refused, and left alone.
func writeKubeconfigSecret(ctx context.Context, client kubernetes.Interface, name string, labels map[string]string, kubeconfig []byte) error {
	const namespace = extensionsv1alpha1.ServerKubeconfigNamespace
	secrets := client.CoreV1().Secrets(namespace)
	err := retry.OnError(retry.DefaultRetry, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		current, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = secrets.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels},
				Type:       corev1.SecretTypeOpaque,
				Data:       map[string][]byte{extensionsv1alpha1.ServerKubeconfigKey: kubeconfig},
			}, metav1.CreateOptions{})
			return err
		}
		if err != nil {
			return err
		}
		if !hasLabels(current.Labels, labels) {
			return &KubeconfigSecretRefused{namespace: namespace, name: name}
		}
		if bytes.Equal(current.Data[extensionsv1alpha1.ServerKubeconfigKey], kubeconfig) && len(current.Data) == 1 {
			return nil
		}
		current.Data = map[string][]byte{extensionsv1alpha1.ServerKubeconfigKey: kubeconfig}
		_, err = secrets.Update(ctx, current, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return fmt.Errorf("writing Secret %s/%s: %w", namespace, name, err)
	}
	return nil
}

// KubeconfigSecretRefused says there is a Secret of the kubeconfig's name
// that the hub did not write.
type KubeconfigSecretRefused struct{ namespace, name string }

func (e *KubeconfigSecretRefused) Error() string {
	return fmt.Sprintf("a Secret %s/%s exists that the hub did not write; it is left alone", e.namespace, e.name)
}

func removeKubeconfigSecret(ctx context.Context, client kubernetes.Interface, name string, labels map[string]string) error {
	secrets := client.CoreV1().Secrets(extensionsv1alpha1.ServerKubeconfigNamespace)
	current, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !hasLabels(current.Labels, labels) {
		return nil
	}
	uid := current.UID
	if err := secrets.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// hasLabels reports whether have carries every label of want.
func hasLabels(have, want map[string]string) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}
