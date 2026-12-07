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
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// issuingTokens is a fake workspace in which kcp fills every token Secret
// as it is created.
func issuingTokens(objects ...runtime.Object) *fake.Clientset {
	client := fake.NewClientset(objects...)
	client.PrependReactor("create", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
		secret := action.(clienttesting.CreateAction).GetObject().(*corev1.Secret)
		if secret.Type == corev1.SecretTypeServiceAccountToken {
			secret.Data = map[string][]byte{corev1.ServiceAccountTokenKey: []byte("token-of-" + secret.Annotations[corev1.ServiceAccountNameKey])}
		}
		return false, nil, nil
	})
	return client
}

func TestAddonServerToken(t *testing.T) {
	ctx := context.Background()
	client := issuingTokens()
	token, err := ensureAddonServerToken(ctx, client, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if token != "token-of-"+extensionsv1alpha1.ServerServiceAccount {
		t.Fatalf("token %q", token)
	}
	binding, err := client.RbacV1().ClusterRoleBindings().Get(ctx, addonServerBinding, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if binding.RoleRef.Name != TenantAdminRoleName || len(binding.Subjects) != 1 || binding.Subjects[0].Name != extensionsv1alpha1.ServerServiceAccount {
		t.Fatalf("binding: %+v", binding)
	}
	again, err := ensureAddonServerToken(ctx, client, time.Second)
	if err != nil || again != token {
		t.Fatalf("again: %q %v", again, err)
	}

	// An author points the binding elsewhere: it is put back.
	binding.Subjects = append(binding.Subjects, rbacv1.Subject{Kind: rbacv1.UserKind, Name: "mallory"})
	if _, err := client.RbacV1().ClusterRoleBindings().Update(ctx, binding, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureAddonServerToken(ctx, client, time.Second); err != nil {
		t.Fatal(err)
	}
	if binding, _ = client.RbacV1().ClusterRoleBindings().Get(ctx, addonServerBinding, metav1.GetOptions{}); len(binding.Subjects) != 1 {
		t.Fatalf("subjects after repair: %+v", binding.Subjects)
	}
	// One that names another role is made again.
	binding.RoleRef.Name = "cluster-admin"
	if _, err := client.RbacV1().ClusterRoleBindings().Update(ctx, binding, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureAddonServerToken(ctx, client, time.Second); err != nil {
		t.Fatal(err)
	}
	if binding, _ = client.RbacV1().ClusterRoleBindings().Get(ctx, addonServerBinding, metav1.GetOptions{}); binding.RoleRef.Name != TenantAdminRoleName {
		t.Fatalf("role after repair: %+v", binding.RoleRef)
	}
}

// A Secret of the token's name that is not the ServiceAccount's token is not
// handed on; it is replaced.
func TestAddonServerTokenPlanted(t *testing.T) {
	ctx := context.Background()
	planted := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: addonServerTokenSecret(), Namespace: "default"},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{corev1.ServiceAccountTokenKey: []byte("somebody-else")},
	}
	client := issuingTokens(planted)
	if _, err := ensureAddonServerToken(ctx, client, time.Second); err == nil {
		t.Fatal("a planted token was handed on")
	}
	token, err := ensureAddonServerToken(ctx, client, time.Second)
	if err != nil || token != "token-of-"+extensionsv1alpha1.ServerServiceAccount {
		t.Fatalf("after replacing it: %q %v", token, err)
	}
}

func TestKubeconfigSecret(t *testing.T) {
	ctx := context.Background()
	name := extensionsv1alpha1.ServerKubeconfigSecretName("addon-x")
	labels := extensionsv1alpha1.ServerKubeconfigLabels("addon-x")
	client := fake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "taken", Namespace: "default"}})

	if err := writeKubeconfigSecret(ctx, client, name, labels, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := writeKubeconfigSecret(ctx, client, name, labels, []byte("two")); err != nil {
		t.Fatal(err)
	}
	secret, err := client.CoreV1().Secrets("default").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(secret.Data[extensionsv1alpha1.ServerKubeconfigKey]) != "two" || secret.Labels[extensionsv1alpha1.ServerKubeconfigOwnerLabel] != "infrastructure" ||
		secret.Labels[extensionsv1alpha1.AddonLabel] != "addon-x" {
		t.Fatalf("secret: %+v", secret)
	}

	// Somebody else's Secret is neither written nor removed.
	var refused *KubeconfigSecretRefused
	if err := writeKubeconfigSecret(ctx, client, "taken", labels, []byte("one")); !errors.As(err, &refused) {
		t.Fatalf("writing over somebody's Secret: %v", err)
	}
	if err := removeKubeconfigSecret(ctx, client, "taken", labels); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CoreV1().Secrets("default").Get(ctx, "taken", metav1.GetOptions{}); err != nil {
		t.Fatalf("somebody's Secret was removed: %v", err)
	}
	// Another add-on's copy is not this one's.
	if err := removeKubeconfigSecret(ctx, client, name, extensionsv1alpha1.ServerKubeconfigLabels("addon-y")); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CoreV1().Secrets("default").Get(ctx, name, metav1.GetOptions{}); err != nil {
		t.Fatalf("another add-on removed the copy: %v", err)
	}

	if err := removeKubeconfigSecret(ctx, client, name, labels); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CoreV1().Secrets("default").Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("after removal: %v", err)
	}
	if err := removeKubeconfigSecret(ctx, client, name, labels); err != nil {
		t.Fatalf("removing again: %v", err)
	}
}
