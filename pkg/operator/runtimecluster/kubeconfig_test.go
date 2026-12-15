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

package runtimecluster

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const testAccount = "runtime-cluster"

// newLocalHarness returns a harness whose RuntimeCluster is the hosting
// cluster as testAccount, and whose hosting cluster holds objects besides.
func newLocalHarness(t *testing.T, objects ...client.Object) *harness {
	t.Helper()
	return newLocalHarnessFor(t, testAccount, nil, objects...)
}

// newLocalHarnessFor is newLocalHarness for spec.local.serviceAccountName
// account ("" for one the operator provisions), with the hosting cluster's
// client intercepted by funcs when they are given.
func newLocalHarnessFor(t *testing.T, account string, funcs *interceptor.Funcs, objects ...client.Object) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, operatorv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	cluster := &operatorv1alpha1.RuntimeCluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: testName, Generation: 1, UID: "cluster-uid"},
		Spec: operatorv1alpha1.RuntimeClusterSpec{
			Local: &operatorv1alpha1.RuntimeClusterLocal{ServiceAccountName: account},
			Kro:   operatorv1alpha1.RuntimeClusterKro{Managed: ptr.To(false)},
		},
	}
	h := &harness{t: t}
	builder := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(append([]client.Object{cluster}, objects...)...).
		WithStatusSubresource(&operatorv1alpha1.RuntimeCluster{})
	if funcs != nil {
		builder = builder.WithInterceptorFuncs(*funcs)
	}
	h.hosting = builder.Build()
	h.remote = &fakeCluster{
		client:  fake.NewClientBuilder().WithScheme(remoteScheme).Build(),
		version: "v1.35.0",
	}
	h.reconciler = NewReconciler(h.hosting, scheme, func(config *rest.Config) (Cluster, error) {
		h.connects++
		if config.Host != inClusterServer {
			t.Errorf("connected to %q, want the in-cluster address %q", config.Host, inClusterServer)
		}
		if config.BearerToken != "the-token" || string(config.CAData) != "the-ca" {
			t.Errorf("connected with token %q and CA %q, not the ServiceAccount's", config.BearerToken, config.CAData)
		}
		return h.remote, h.connectErr
	})
	return h
}

func serviceAccount(name string) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: name}}
}

func (h *harness) secret(name string) (*corev1.Secret, bool) {
	h.t.Helper()
	var secret corev1.Secret
	err := h.hosting.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: name}, &secret)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return &secret, true
}

// fillToken does what the cluster's token controller does to a
// service-account-token Secret.
func (h *harness) fillToken(name string) {
	h.t.Helper()
	secret, ok := h.secret(name)
	if !ok {
		h.t.Fatalf("Secret %s does not exist", name)
	}
	secret.Data = map[string][]byte{corev1.ServiceAccountTokenKey: []byte("the-token"), corev1.ServiceAccountRootCAKey: []byte("the-ca")}
	if err := h.hosting.Update(context.Background(), secret); err != nil {
		h.t.Fatal(err)
	}
}

func TestLocalWithoutServiceAccount(t *testing.T) {
	h := newLocalHarness(t)
	result, cluster := h.reconcile()

	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionFalse, ReasonServiceAccountNotFound)
	// ServiceAccounts are not watched: the pass polls for one.
	expectRetry(t, result, retryMax)
	if _, ok := h.secret(LocalTokenSecretName(cluster)); ok {
		t.Error("a token Secret was made for a ServiceAccount that does not exist")
	}
	if cluster.Status.KubeconfigSecretRef != nil || h.connects != 0 {
		t.Errorf("status.kubeconfigSecretRef = %+v, connects = %d; want neither", cluster.Status.KubeconfigSecretRef, h.connects)
	}
}

func TestLocalWritesTheKubeconfig(t *testing.T) {
	h := newLocalHarness(t, serviceAccount(testAccount))

	// The first pass asks the cluster for a token and waits for it.
	result, cluster := h.reconcile()
	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionFalse, ReasonTokenPending)
	if result.RequeueAfter != 0 {
		t.Errorf("RequeueAfter = %s; the token Secret is watched", result.RequeueAfter)
	}
	token, ok := h.secret(LocalTokenSecretName(cluster))
	if !ok {
		t.Fatal("no token Secret")
	}
	if token.Type != corev1.SecretTypeServiceAccountToken || token.Annotations[corev1.ServiceAccountNameKey] != testAccount {
		t.Errorf("token Secret is %s for %q, want a %s for %s", token.Type, token.Annotations[corev1.ServiceAccountNameKey], corev1.SecretTypeServiceAccountToken, testAccount)
	}
	if !metav1.IsControlledBy(token, cluster) {
		t.Error("the token Secret is not the RuntimeCluster's")
	}

	// Once the cluster filled it, the kubeconfig is written and used.
	h.fillToken(token.Name)
	_, cluster = h.reconcile()
	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionTrue, ReasonReachable)
	want := operatorv1alpha1.SecretKeyReference{Name: LocalKubeconfigSecretName(cluster), Key: resources.KubeconfigKey}
	if ref := cluster.Status.KubeconfigSecretRef; ref == nil || *ref != want {
		t.Fatalf("status.kubeconfigSecretRef = %+v, want %+v", ref, want)
	}
	secret, ok := h.secret(want.Name)
	if !ok {
		t.Fatal("no kubeconfig Secret")
	}
	if !metav1.IsControlledBy(secret, cluster) {
		t.Error("the kubeconfig Secret is not the RuntimeCluster's")
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(secret.Data[want.Key])
	if err != nil {
		t.Fatal(err)
	}
	if config.Host != inClusterServer || config.BearerToken != "the-token" || string(config.CAData) != "the-ca" {
		t.Errorf("kubeconfig names %s with token %q and CA %q", config.Host, config.BearerToken, config.CAData)
	}
	if h.connects != 1 {
		t.Errorf("connected %d times, want 1", h.connects)
	}

	// Another account: the old token goes, and a new one is waited for.
	if err := h.hosting.Create(context.Background(), serviceAccount("other")); err != nil {
		t.Fatal(err)
	}
	cluster.Spec.Local.ServiceAccountName = "other"
	if err := h.hosting.Update(context.Background(), cluster); err != nil {
		t.Fatal(err)
	}
	_, cluster = h.reconcile()
	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionFalse, ReasonTokenPending)
	if _, ok := h.secret(token.Name); ok {
		t.Error("the token of the previous ServiceAccount was kept")
	}
	if cluster.Status.KubeconfigSecretRef != nil {
		t.Error("status.kubeconfigSecretRef still names the previous account's kubeconfig")
	}
	_, cluster = h.reconcile()
	if token, ok := h.secret(LocalTokenSecretName(cluster)); !ok || token.Annotations[corev1.ServiceAccountNameKey] != "other" {
		t.Errorf("no token Secret for the new account: %+v", token)
	}
}

func TestLocalLeavesAForeignTokenSecretAlone(t *testing.T) {
	foreign := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "runtimecluster-" + testName + "-token"},
		Data:       map[string][]byte{"keep": []byte("me")},
	}
	h := newLocalHarness(t, serviceAccount(testAccount), foreign)
	_, cluster := h.reconcile()

	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionFalse, ReasonTokenSecretConflict)
	if secret, ok := h.secret(foreign.Name); !ok || string(secret.Data["keep"]) != "me" {
		t.Error("a Secret that is not the RuntimeCluster's was changed")
	}
}

func TestLocalSecretsReconcileTheCluster(t *testing.T) {
	h := newLocalHarness(t)
	var cluster operatorv1alpha1.RuntimeCluster
	if err := h.hosting.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: testName}, &cluster); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{LocalTokenSecretName(&cluster), LocalKubeconfigSecretName(&cluster)} {
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: name}}
		if requests := h.reconciler.clustersUsingSecret(context.Background(), secret); len(requests) != 1 || requests[0].Name != testName {
			t.Errorf("a change to Secret %s reconciles %v", name, requests)
		}
	}
	other := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "unrelated"}}
	if requests := h.reconciler.clustersUsingSecret(context.Background(), other); len(requests) != 0 {
		t.Errorf("an unrelated Secret reconciles %v", requests)
	}
}

func TestLocalProvisionsItsAccess(t *testing.T) {
	h := newLocalHarnessFor(t, "", nil)
	_, cluster := h.reconcile()
	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionFalse, ReasonTokenPending)

	var sa corev1.ServiceAccount
	if err := h.hosting.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: LocalServiceAccountName(cluster)}, &sa); err != nil {
		t.Fatalf("the operator did not create the account: %v", err)
	}
	if !metav1.IsControlledBy(&sa, cluster) {
		t.Error("the account is not the RuntimeCluster's")
	}
	var binding rbacv1.ClusterRoleBinding
	if err := h.hosting.Get(context.Background(), types.NamespacedName{Name: LocalBindingName(cluster)}, &binding); err != nil {
		t.Fatalf("the operator did not bind the account: %v", err)
	}
	if binding.RoleRef.Name != localRole || len(binding.Subjects) != 1 ||
		binding.Subjects[0].Name != sa.Name || binding.Subjects[0].Namespace != testNamespace {
		t.Errorf("binding = %+v %+v, want %s for %s/%s", binding.RoleRef, binding.Subjects, localRole, testNamespace, sa.Name)
	}
	token, ok := h.secret(LocalTokenSecretName(cluster))
	if !ok || token.Annotations[corev1.ServiceAccountNameKey] != sa.Name {
		t.Fatalf("no token Secret for %s: %+v", sa.Name, token)
	}

	h.fillToken(token.Name)
	_, cluster = h.reconcile()
	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionTrue, ReasonReachable)
	if cluster.Status.KubeconfigSecretRef == nil {
		t.Fatal("no status.kubeconfigSecretRef")
	}

	// A hand edit of the binding is undone.
	binding.Subjects = append(binding.Subjects, rbacv1.Subject{Kind: rbacv1.UserKind, Name: "mallory"})
	if err := h.hosting.Update(context.Background(), &binding); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if err := h.hosting.Get(context.Background(), types.NamespacedName{Name: LocalBindingName(cluster)}, &binding); err != nil {
		t.Fatal(err)
	}
	if len(binding.Subjects) != 1 {
		t.Errorf("subjects = %+v, want the account alone", binding.Subjects)
	}

	// Deleting the RuntimeCluster removes the binding; the account and the
	// Secrets are owned and go with it.
	if err := h.hosting.Delete(context.Background(), cluster); err != nil {
		t.Fatal(err)
	}
	key := types.NamespacedName{Namespace: testNamespace, Name: testName}
	if _, err := h.reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if err := h.hosting.Get(context.Background(), types.NamespacedName{Name: LocalBindingName(cluster)}, &binding); !apierrors.IsNotFound(err) {
		t.Errorf("the binding outlived the RuntimeCluster: %v", err)
	}
}

func TestLocalLeavesAForeignBindingAlone(t *testing.T) {
	foreign := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "railgrid-runtimecluster-" + testNamespace + "-" + testName},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "view"},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.UserKind, Name: "someone"}},
	}
	h := newLocalHarnessFor(t, "", nil, foreign)
	_, cluster := h.reconcile()
	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionFalse, ReasonAccessConflict)

	var binding rbacv1.ClusterRoleBinding
	if err := h.hosting.Get(context.Background(), types.NamespacedName{Name: foreign.Name}, &binding); err != nil {
		t.Fatal(err)
	}
	if binding.RoleRef.Name != "view" || binding.Subjects[0].Name != "someone" {
		t.Errorf("a binding that is not the RuntimeCluster's was changed: %+v", binding)
	}
}

func TestLocalWithoutTheRightToBind(t *testing.T) {
	forbidden := func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if _, ok := obj.(*rbacv1.ClusterRoleBinding); ok {
			return apierrors.NewForbidden(schema.GroupResource{Group: rbacv1.GroupName, Resource: "clusterrolebindings"}, obj.GetName(), errors.New("no bind on cluster-admin"))
		}
		return c.Create(ctx, obj, opts...)
	}
	h := newLocalHarnessFor(t, "", &interceptor.Funcs{Create: forbidden})
	result, cluster := h.reconcile()

	condition := expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionFalse, ReasonAccessForbidden)
	if !strings.Contains(condition.Message, "rbac.localRuntimeCluster") {
		t.Errorf("message %q does not say how to allow it", condition.Message)
	}
	expectRetry(t, result, retryMax)
	if _, ok := h.secret(LocalTokenSecretName(cluster)); ok {
		t.Error("a token was made for an account that was not granted anything")
	}
}
