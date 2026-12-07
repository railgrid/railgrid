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

package install

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// AuthorRole is the role the hub keeps in an add-on workspace for its
// authors. An add-on's server holds the same: it publishes the API and
// reaches the workspaces that bound it, which is what an author may do.
const AuthorRole = "railgrid:tenant-admin"

// ServerKubeconfig creates the identity an add-on's server runs as and
// returns a kubeconfig for it: the ServiceAccount default/<name> of the
// add-on workspace config addresses, holding AuthorRole there, at the same
// address as config. Idempotent; config must be one of an author's.
func ServerKubeconfig(ctx context.Context, config *rest.Config, name string) (*clientcmdapi.Config, error) {
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	ignoreExists := func(err error) error {
		if apierrors.IsAlreadyExists(err) {
			return nil
		}
		return err
	}
	const namespace = metav1.NamespaceDefault
	_, err = client.CoreV1().ServiceAccounts(namespace).Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: name},
	}, metav1.CreateOptions{})
	if err := ignoreExists(err); err != nil {
		return nil, fmt.Errorf("ServiceAccount: %w", err)
	}
	_, err = client.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: AuthorRole},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: name, Namespace: namespace}},
	}, metav1.CreateOptions{})
	if err := ignoreExists(err); err != nil {
		return nil, fmt.Errorf("ClusterRoleBinding: %w", err)
	}
	_, err = client.CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name + "-token",
			Annotations: map[string]string{corev1.ServiceAccountNameKey: name},
		},
		Type: corev1.SecretTypeServiceAccountToken,
	}, metav1.CreateOptions{})
	if err := ignoreExists(err); err != nil {
		return nil, fmt.Errorf("token Secret: %w", err)
	}

	var token []byte
	if err := wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		secret, err := client.CoreV1().Secrets(namespace).Get(ctx, name+"-token", metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		token = secret.Data[corev1.ServiceAccountTokenKey]
		return len(token) > 0, nil
	}); err != nil {
		return nil, fmt.Errorf("waiting for kcp to issue the token: %w", err)
	}
	return ServiceAccountKubeconfig(config, name, token)
}
