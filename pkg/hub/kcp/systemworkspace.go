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
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
)

// A SystemWorkspace (apis/management) is the kcp-side home of a platform
// service that is not an add-on. What the hub keeps for one:
//
//	root:railgrid:system:services:<name>   the workspace, of type `service`
//	  default/service                      the ServiceAccount that administers it
//	root:railgrid:system:management
//	  default/<name>-kubeconfig            a kubeconfig for that account

const (
	// systemWorkspaceNamespace holds the service's ServiceAccount in its
	// workspace, and the kubeconfig Secrets in system:management.
	systemWorkspaceNamespace = "default"
	// systemWorkspaceBinding binds the ServiceAccount to cluster-admin.
	systemWorkspaceBinding = "railgrid:system-service"
	// SystemWorkspaceKubeconfigKey is the key of the kubeconfig in its Secret.
	SystemWorkspaceKubeconfigKey = "kubeconfig"
)

// ErrSystemWorkspaceNotOwned says a workspace of the SystemWorkspace's name
// exists and was not created for it. The hub neither provisions into it nor
// deletes it.
var ErrSystemWorkspaceNotOwned = stderrors.New("a workspace of that name exists and was not created for this SystemWorkspace")

// SystemWorkspaceKubeconfigSecret names the Secret, in system:management,
// holding the kubeconfig of the platform service name.
func SystemWorkspaceKubeconfigSecret(name string) string { return name + "-kubeconfig" }

// SystemServiceConfig returns a rest.Config targeting the workspace of the
// platform service name.
func (b *Bootstrapper) SystemServiceConfig(name string) *rest.Config {
	return configForPath(b.config, SystemServicePath(name))
}

// KCPTransport is the hub's own round tripper to kcp.
func (b *Bootstrapper) KCPTransport() (http.RoundTripper, error) { return b.kcpTransport() }

// KCPCAData is the certificate authority the hub verifies kcp against; empty
// when it uses its own roots.
func (b *Bootstrapper) KCPCAData() ([]byte, error) {
	if len(b.config.CAData) > 0 || b.config.CAFile == "" {
		return b.config.CAData, nil
	}
	return os.ReadFile(b.config.CAFile)
}

// KCPHost is the address the hub reaches kcp by, without a cluster path.
func (b *Bootstrapper) KCPHost() string { return clusterURLBase(b.config.Host) }

// EnsureSystemWorkspace creates the workspace of the platform service name
// and its default namespace, and returns the workspace's logical cluster.
// A workspace of that name that was not created for the SystemWorkspace is
// ErrSystemWorkspaceNotOwned. Idempotent.
func (b *Bootstrapper) EnsureSystemWorkspace(ctx context.Context, name string) (cluster string, err error) {
	parent, err := dynamic.NewForConfig(configForPath(b.config, systemServicesPath))
	if err != nil {
		return "", fmt.Errorf("creating services client: %w", err)
	}
	existing, err := parent.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		ws := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "tenancy.kcp.io/v1alpha1",
			"kind":       "Workspace",
			"metadata": map[string]interface{}{
				"name":        name,
				"annotations": map[string]interface{}{managementv1alpha1.SystemWorkspaceAnnotation: name},
			},
			"spec": map[string]interface{}{
				"type": map[string]interface{}{"name": managementv1alpha1.SystemWorkspaceTypeName, "path": rootPath},
			},
		}}
		if _, err := parent.Resource(workspaceGVR).Create(ctx, ws, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return "", fmt.Errorf("creating Workspace %s: %w", name, err)
		}
	case err != nil:
		return "", fmt.Errorf("getting Workspace %s: %w", name, err)
	case !systemWorkspaceOwned(existing, name):
		return "", ErrSystemWorkspaceNotOwned
	}
	if err := waitForWorkspaceReady(ctx, parent, name); err != nil {
		return "", fmt.Errorf("waiting for Workspace %s: %w", name, err)
	}
	ws, err := parent.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	if !systemWorkspaceOwned(ws, name) {
		return "", ErrSystemWorkspaceNotOwned
	}
	cluster, _, _ = unstructured.NestedString(ws.Object, "spec", "cluster")
	client, err := dynamic.NewForConfig(b.SystemServiceConfig(name))
	if err != nil {
		return "", err
	}
	return cluster, ensureDefaultNamespace(ctx, client)
}

func systemWorkspaceOwned(ws *unstructured.Unstructured, name string) bool {
	typeName, _, _ := unstructured.NestedString(ws.Object, "spec", "type", "name")
	return ws.GetAnnotations()[managementv1alpha1.SystemWorkspaceAnnotation] == name &&
		typeName == managementv1alpha1.SystemWorkspaceTypeName
}

// EnsureSystemWorkspaceToken creates the ServiceAccount that administers the
// workspace of the platform service name, binds it to cluster-admin there and
// returns its token, which does not expire: nothing rotates the kubeconfig of
// a running service. Idempotent; the same token is returned every time.
func (b *Bootstrapper) EnsureSystemWorkspaceToken(ctx context.Context, name string) (string, error) {
	client, err := kubernetes.NewForConfig(b.SystemServiceConfig(name))
	if err != nil {
		return "", fmt.Errorf("creating workspace client: %w", err)
	}
	account := managementv1alpha1.SystemWorkspaceServiceAccount
	if _, err := client.CoreV1().ServiceAccounts(systemWorkspaceNamespace).Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: account},
	}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", fmt.Errorf("creating the ServiceAccount: %w", err)
	}
	if _, err := client.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: systemWorkspaceBinding},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: account, Namespace: systemWorkspaceNamespace}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
	}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", fmt.Errorf("binding the ServiceAccount: %w", err)
	}
	if _, err := client.CoreV1().Secrets(systemWorkspaceNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: account + "-token", Annotations: map[string]string{corev1.ServiceAccountNameKey: account}},
		Type:       corev1.SecretTypeServiceAccountToken,
	}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", fmt.Errorf("creating the token Secret: %w", err)
	}
	// kcp fills the Secret with the token.
	var token string
	err = wait.PollUntilContextTimeout(ctx, 250*time.Millisecond, tokenIssueTimeout, true, func(ctx context.Context) (bool, error) {
		secret, err := client.CoreV1().Secrets(systemWorkspaceNamespace).Get(ctx, account+"-token", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		token = string(secret.Data[corev1.ServiceAccountTokenKey])
		return token != "", nil
	})
	if err != nil {
		return "", fmt.Errorf("waiting for kcp to issue the token: %w", err)
	}
	return token, nil
}

// WriteSystemWorkspaceKubeconfig stores the kubeconfig of the platform
// service sw in system:management and says where. The Secret is owned by sw,
// which lives in the same workspace: it goes with it, and the SystemWorkspace
// controller, which watches what it owns, writes it again when it is edited
// or deleted. Idempotent.
func (b *Bootstrapper) WriteSystemWorkspaceKubeconfig(ctx context.Context, sw *managementv1alpha1.SystemWorkspace, kubeconfig []byte) (*managementv1alpha1.SecretKeyReference, error) {
	client, err := kubernetes.NewForConfig(b.ManagementConfig())
	if err != nil {
		return nil, fmt.Errorf("creating management client: %w", err)
	}
	return writeSystemWorkspaceKubeconfig(ctx, client, sw, kubeconfig)
}

func writeSystemWorkspaceKubeconfig(ctx context.Context, client kubernetes.Interface, sw *managementv1alpha1.SystemWorkspace, kubeconfig []byte) (*managementv1alpha1.SecretKeyReference, error) {
	if sw == nil || sw.UID == "" {
		return nil, fmt.Errorf("writing a kubeconfig: the SystemWorkspace is required, as stored")
	}
	secrets := client.CoreV1().Secrets(systemWorkspaceNamespace)
	owner := systemWorkspaceOwner(sw)
	want := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            SystemWorkspaceKubeconfigSecret(sw.Name),
			Labels:          map[string]string{managementv1alpha1.SystemWorkspaceAnnotation: sw.Name},
			OwnerReferences: []metav1.OwnerReference{owner},
		},
		Data: map[string][]byte{SystemWorkspaceKubeconfigKey: kubeconfig},
	}
	ref := &managementv1alpha1.SecretKeyReference{Namespace: systemWorkspaceNamespace, Name: want.Name, Key: SystemWorkspaceKubeconfigKey}
	existing, err := secrets.Get(ctx, want.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, want, metav1.CreateOptions{})
		return ref, err
	}
	if err != nil {
		return nil, err
	}
	owned := ownedBy(existing, sw.UID)
	if owned && string(existing.Data[SystemWorkspaceKubeconfigKey]) == string(kubeconfig) {
		return ref, nil
	}
	if !owned {
		// One a SystemWorkspace of the name before this one left behind, or
		// one written before the Secret was owned, is this one's now. A
		// Secret of the name the hub did not write for a SystemWorkspace of
		// the name is somebody else's.
		if existing.Labels[managementv1alpha1.SystemWorkspaceAnnotation] != sw.Name {
			return nil, fmt.Errorf("a Secret %s/%s exists that the hub did not write for this SystemWorkspace; it is left alone", systemWorkspaceNamespace, want.Name)
		}
		existing.OwnerReferences = []metav1.OwnerReference{owner}
	}
	existing.Data = want.Data
	_, err = secrets.Update(ctx, existing, metav1.UpdateOptions{})
	return ref, err
}

// systemWorkspaceOwner is the controller reference sw's kubeconfig Secret
// carries.
func systemWorkspaceOwner(sw *managementv1alpha1.SystemWorkspace) metav1.OwnerReference {
	controller := true
	return metav1.OwnerReference{
		APIVersion: managementv1alpha1.SchemeGroupVersion.String(),
		Kind:       "SystemWorkspace",
		Name:       sw.Name,
		UID:        sw.UID,
		Controller: &controller,
	}
}

// SystemWorkspaceKubeconfig reads the kubeconfig of the platform service
// name. One that is not provisioned yet is the API server's NotFound error.
func (b *Bootstrapper) SystemWorkspaceKubeconfig(ctx context.Context, name string) ([]byte, error) {
	client, err := kubernetes.NewForConfig(b.ManagementConfig())
	if err != nil {
		return nil, fmt.Errorf("creating management client: %w", err)
	}
	secret, err := client.CoreV1().Secrets(systemWorkspaceNamespace).Get(ctx, SystemWorkspaceKubeconfigSecret(name), metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return secret.Data[SystemWorkspaceKubeconfigKey], nil
}

// DeleteSystemWorkspace removes the workspace of the platform service name,
// when it was created for the SystemWorkspace, and its kubeconfig. It reports
// whether the workspace is gone: kcp removes one over time. Idempotent.
func (b *Bootstrapper) DeleteSystemWorkspace(ctx context.Context, name string) (gone bool, err error) {
	client, err := kubernetes.NewForConfig(b.ManagementConfig())
	if err != nil {
		return false, fmt.Errorf("creating management client: %w", err)
	}
	if err := client.CoreV1().Secrets(systemWorkspaceNamespace).Delete(ctx, SystemWorkspaceKubeconfigSecret(name), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return false, err
	}
	parent, err := dynamic.NewForConfig(configForPath(b.config, systemServicesPath))
	if err != nil {
		return false, fmt.Errorf("creating services client: %w", err)
	}
	ws, err := parent.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !systemWorkspaceOwned(ws, name) {
		// Somebody else's: as far as this SystemWorkspace goes, there is none.
		return true, nil
	}
	if ws.GetDeletionTimestamp() != nil {
		return false, nil
	}
	uid := ws.GetUID()
	err = parent.Resource(workspaceGVR).Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if err != nil && !apierrors.IsNotFound(err) {
		return false, err
	}
	return false, nil
}

// SystemWorkspaceOwned reports whether the workspace of the platform service
// name exists and was created for a SystemWorkspace.
func (b *Bootstrapper) SystemWorkspaceOwned(ctx context.Context, name string) (bool, error) {
	parent, err := dynamic.NewForConfig(configForPath(b.config, systemServicesPath))
	if err != nil {
		return false, fmt.Errorf("creating services client: %w", err)
	}
	ws, err := parent.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return systemWorkspaceOwned(ws, name) && ws.GetDeletionTimestamp() == nil, nil
}
