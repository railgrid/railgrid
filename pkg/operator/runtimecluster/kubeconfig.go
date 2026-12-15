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
	"fmt"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// The reasons of Reachable for a cluster with spec.local.
const (
	ReasonServiceAccountNotFound = "ServiceAccountNotFound"
	ReasonTokenPending           = "TokenPending"
	ReasonTokenSecretConflict    = "TokenSecretConflict"
	ReasonAccessForbidden        = "AccessForbidden"
	ReasonAccessConflict         = "AccessConflict"
)

// localRole is what the operator binds the account it provisions to.
const localRole = "cluster-admin"

// annotationRuntimeCluster, on the ClusterRoleBinding of a local
// RuntimeCluster, is <namespace>/<name> of the RuntimeCluster: a
// cluster-scoped object cannot be owned by a namespaced one.
const annotationRuntimeCluster = operatorv1alpha1.GroupName + "/runtimecluster"

// LocalServiceAccountName is the account the operator provisions for a local
// RuntimeCluster that names none.
func LocalServiceAccountName(cluster *operatorv1alpha1.RuntimeCluster) string {
	return "runtimecluster-" + cluster.Name
}

// LocalBindingName is the ClusterRoleBinding of that account.
func LocalBindingName(cluster *operatorv1alpha1.RuntimeCluster) string {
	return "railgrid-runtimecluster-" + cluster.Namespace + "-" + cluster.Name
}

// provisioned is whether the operator provisions the local account itself.
func provisioned(cluster *operatorv1alpha1.RuntimeCluster) bool {
	return cluster.Spec.Local != nil && cluster.Spec.Local.ServiceAccountName == ""
}

// localAccount is the ServiceAccount the add-ons act as on a local cluster.
func localAccount(cluster *operatorv1alpha1.RuntimeCluster) string {
	if provisioned(cluster) {
		return LocalServiceAccountName(cluster)
	}
	return cluster.Spec.Local.ServiceAccountName
}

// provision keeps the account the operator provisions and its binding to
// localRole.
func (r *Reconciler) provision(ctx context.Context, cluster *operatorv1alpha1.RuntimeCluster) (*unusable, error) {
	account := LocalServiceAccountName(cluster)
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace, Name: account}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.client, sa, func() error {
		sa.Labels = localLabels(sa.Labels)
		return controllerutil.SetControllerReference(cluster, sa, r.scheme)
	}); err != nil {
		return nil, fmt.Errorf("writing ServiceAccount %s/%s: %w", cluster.Namespace, account, err)
	}

	name := LocalBindingName(cluster)
	owner := cluster.Namespace + "/" + cluster.Name
	want := rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Labels:      localLabels(nil),
			Annotations: map[string]string{annotationRuntimeCluster: owner},
		},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: localRole},
		Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: cluster.Namespace, Name: account}},
	}
	forbidden := func(err error) *unusable {
		return &unusable{reason: ReasonAccessForbidden, poll: true, message: fmt.Sprintf(
			"The operator may not bind %s to ServiceAccount %s (%v): install its chart with rbac.localRuntimeCluster, or name an account of your own in spec.local.serviceAccountName",
			localRole, account, err)}
	}
	var binding rbacv1.ClusterRoleBinding
	err := r.client.Get(ctx, types.NamespacedName{Name: name}, &binding)
	switch {
	case apierrors.IsNotFound(err):
		if err := r.client.Create(ctx, &want); err != nil {
			if apierrors.IsForbidden(err) {
				return forbidden(err), nil
			}
			return nil, fmt.Errorf("creating ClusterRoleBinding %s: %w", name, err)
		}
		return nil, nil
	case apierrors.IsForbidden(err):
		return forbidden(err), nil
	case err != nil:
		return nil, fmt.Errorf("reading ClusterRoleBinding %s: %w", name, err)
	case binding.Annotations[annotationRuntimeCluster] != owner:
		return &unusable{reason: ReasonAccessConflict, message: fmt.Sprintf(
			"ClusterRoleBinding %s exists and is not this RuntimeCluster's: delete it, or name an account in spec.local.serviceAccountName", name)}, nil
	case binding.RoleRef != want.RoleRef:
		// A binding's role cannot change: it is made again.
		if err := r.client.Delete(ctx, &binding); err != nil && !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("deleting ClusterRoleBinding %s to replace it: %w", name, err)
		}
		if err := r.client.Create(ctx, &want); err != nil {
			return nil, fmt.Errorf("creating ClusterRoleBinding %s: %w", name, err)
		}
		return nil, nil
	case !equality.Semantic.DeepEqual(binding.Subjects, want.Subjects):
		binding.Subjects = want.Subjects
		if err := r.client.Update(ctx, &binding); err != nil {
			return nil, fmt.Errorf("updating ClusterRoleBinding %s: %w", name, err)
		}
	}
	return nil, nil
}

// unprovision removes the ClusterRoleBinding of the account the operator
// provisioned. The account and its Secrets are owned by the RuntimeCluster
// and go with it.
func (r *Reconciler) unprovision(ctx context.Context, cluster *operatorv1alpha1.RuntimeCluster) error {
	var binding rbacv1.ClusterRoleBinding
	err := r.client.Get(ctx, types.NamespacedName{Name: LocalBindingName(cluster)}, &binding)
	// An operator that may not read ClusterRoleBindings made none.
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading ClusterRoleBinding %s: %w", LocalBindingName(cluster), err)
	}
	if binding.Annotations[annotationRuntimeCluster] != cluster.Namespace+"/"+cluster.Name {
		return nil
	}
	if err := r.client.Delete(ctx, &binding); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting ClusterRoleBinding %s: %w", binding.Name, err)
	}
	return nil
}

func localLabels(labels map[string]string) map[string]string {
	if labels == nil {
		labels = map[string]string{}
	}
	labels[resources.LabelPartOf] = resources.PartOf
	labels[resources.LabelManagedBy] = resources.ManagedBy
	labels[resources.LabelComponent] = "runtimecluster"
	return labels
}

// inClusterServer is the hosting cluster's API server as its pods reach it:
// the operator's, and the add-ons' that deploy to a local RuntimeCluster.
const inClusterServer = "https://kubernetes.default.svc"

// LocalTokenSecretName is the Secret holding the token of a local
// RuntimeCluster's ServiceAccount, kept by the operator.
func LocalTokenSecretName(cluster *operatorv1alpha1.RuntimeCluster) string {
	return "runtimecluster-" + cluster.Name + "-token"
}

// LocalKubeconfigSecretName is the Secret holding the kubeconfig the operator
// writes for a local RuntimeCluster.
func LocalKubeconfigSecretName(cluster *operatorv1alpha1.RuntimeCluster) string {
	return "runtimecluster-" + cluster.Name + "-kubeconfig"
}

// secretNames are the Secrets of the cluster's namespace a change to which
// reconciles it.
func secretNames(cluster *operatorv1alpha1.RuntimeCluster) []string {
	if cluster.Spec.Local != nil {
		return []string{LocalTokenSecretName(cluster), LocalKubeconfigSecretName(cluster)}
	}
	if ref := cluster.Spec.KubeconfigSecretRef; ref != nil {
		return []string{ref.Name}
	}
	return nil
}

// unusable is why a cluster's kubeconfig cannot be had: the reason and
// message of Reachable, and whether to look again on a timer, because what
// would fix it is not watched.
type unusable struct {
	reason, message string
	poll            bool
}

// kubeconfig returns the cluster's kubeconfig and the Secret key it is in,
// or why there is none.
func (r *Reconciler) kubeconfig(ctx context.Context, cluster *operatorv1alpha1.RuntimeCluster) ([]byte, operatorv1alpha1.SecretKeyReference, *unusable, error) {
	if cluster.Spec.Local != nil {
		return r.localKubeconfig(ctx, cluster)
	}
	ref := cluster.Spec.KubeconfigSecretRef
	if ref == nil {
		return nil, operatorv1alpha1.SecretKeyReference{}, &unusable{reason: ReasonKubeconfigInvalid,
			message: "Neither spec.kubeconfigSecretRef nor spec.local is set"}, nil
	}
	// A kubeconfig that is missing or unusable is fixed by writing the
	// Secret, which is watched: there is nothing to poll for.
	var secret corev1.Secret
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: ref.Name}, &secret); err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, *ref, nil, fmt.Errorf("reading the kubeconfig Secret %s/%s: %w", cluster.Namespace, ref.Name, err)
		}
		return nil, *ref, &unusable{reason: ReasonKubeconfigSecretNotFound, message: fmt.Sprintf("Secret %s does not exist", ref.Name)}, nil
	}
	kubeconfig := secret.Data[ref.Key]
	if len(kubeconfig) == 0 {
		return nil, *ref, &unusable{reason: ReasonKubeconfigInvalid, message: fmt.Sprintf("Secret %s has no key %q, or it is empty", ref.Name, ref.Key)}, nil
	}
	return kubeconfig, *ref, nil, nil
}

// localKubeconfig keeps the token Secret of spec.local's ServiceAccount and
// the kubeconfig built from it, and returns that kubeconfig.
//
// The token Secret is a kubernetes.io/service-account-token Secret: the
// cluster fills it with a token that does not expire, which is what a
// kubeconfig mounted into a running add-on needs, and with the cluster's CA.
// Both Secrets are the RuntimeCluster's, and go with it.
func (r *Reconciler) localKubeconfig(ctx context.Context, cluster *operatorv1alpha1.RuntimeCluster) ([]byte, operatorv1alpha1.SecretKeyReference, *unusable, error) {
	ref := operatorv1alpha1.SecretKeyReference{Name: LocalKubeconfigSecretName(cluster), Key: resources.KubeconfigKey}
	account := localAccount(cluster)
	if provisioned(cluster) {
		if problem, err := r.provision(ctx, cluster); err != nil || problem != nil {
			return nil, ref, problem, err
		}
	} else if err := r.unprovision(ctx, cluster); err != nil {
		// An account of the administrator's now: the binding the operator
		// made for its own goes.
		return nil, ref, nil, err
	}

	// ServiceAccounts are read from the API server, not watched: one that
	// appears later is found by the next poll.
	var sa corev1.ServiceAccount
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: account}, &sa); err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, ref, nil, fmt.Errorf("reading ServiceAccount %s/%s: %w", cluster.Namespace, account, err)
		}
		return nil, ref, &unusable{reason: ReasonServiceAccountNotFound, poll: true, message: fmt.Sprintf(
			"ServiceAccount %s does not exist in namespace %s: create it, and bind what the add-ons need on this cluster to it", account, cluster.Namespace)}, nil
	}

	tokenName := LocalTokenSecretName(cluster)
	var token corev1.Secret
	err := r.client.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: tokenName}, &token)
	switch {
	case apierrors.IsNotFound(err):
		token = corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   cluster.Namespace,
				Name:        tokenName,
				Annotations: map[string]string{corev1.ServiceAccountNameKey: account},
			},
			Type: corev1.SecretTypeServiceAccountToken,
		}
		if err := controllerutil.SetControllerReference(cluster, &token, r.scheme); err != nil {
			return nil, ref, nil, err
		}
		if err := r.client.Create(ctx, &token); err != nil && !apierrors.IsAlreadyExists(err) {
			return nil, ref, nil, fmt.Errorf("creating the token Secret %s/%s: %w", cluster.Namespace, tokenName, err)
		}
		return nil, ref, &unusable{reason: ReasonTokenPending, message: fmt.Sprintf("Waiting for the cluster to fill the token of Secret %s", tokenName)}, nil
	case err != nil:
		return nil, ref, nil, fmt.Errorf("reading the token Secret %s/%s: %w", cluster.Namespace, tokenName, err)
	case !metav1.IsControlledBy(&token, cluster):
		return nil, ref, &unusable{reason: ReasonTokenSecretConflict, message: fmt.Sprintf(
			"Secret %s exists and is not this RuntimeCluster's: delete or rename it", tokenName)}, nil
	case token.Annotations[corev1.ServiceAccountNameKey] != account:
		// The account changed. The Secret's account cannot be: a new
		// Secret is made on the next pass, which its deletion starts.
		if err := r.client.Delete(ctx, &token); err != nil && !apierrors.IsNotFound(err) {
			return nil, ref, nil, fmt.Errorf("deleting the token Secret %s/%s of another ServiceAccount: %w", cluster.Namespace, tokenName, err)
		}
		return nil, ref, &unusable{reason: ReasonTokenPending, message: fmt.Sprintf("Replacing Secret %s with a token of ServiceAccount %s", tokenName, account)}, nil
	}
	bearer, ca := token.Data[corev1.ServiceAccountTokenKey], token.Data[corev1.ServiceAccountRootCAKey]
	if len(bearer) == 0 || len(ca) == 0 {
		return nil, ref, &unusable{reason: ReasonTokenPending, message: fmt.Sprintf("Waiting for the cluster to fill the token of Secret %s", tokenName)}, nil
	}

	kubeconfig, err := inClusterKubeconfig(cluster.Namespace, account, bearer, ca)
	if err != nil {
		return nil, ref, nil, err
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace, Name: ref.Name}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.client, secret, func() error {
		secret.Data = map[string][]byte{ref.Key: kubeconfig}
		return controllerutil.SetControllerReference(cluster, secret, r.scheme)
	}); err != nil {
		return nil, ref, nil, fmt.Errorf("writing the kubeconfig Secret %s/%s: %w", cluster.Namespace, ref.Name, err)
	}
	return kubeconfig, ref, nil, nil
}

// inClusterKubeconfig is a kubeconfig for the hosting cluster's API server at
// its in-cluster address, with the account's token and the cluster's CA
// inline.
func inClusterKubeconfig(namespace, account string, token, ca []byte) ([]byte, error) {
	config := clientcmdapi.NewConfig()
	config.Clusters["local"] = &clientcmdapi.Cluster{Server: inClusterServer, CertificateAuthorityData: ca}
	config.AuthInfos[account] = &clientcmdapi.AuthInfo{Token: string(token)}
	config.Contexts["local"] = &clientcmdapi.Context{Cluster: "local", AuthInfo: account, Namespace: namespace}
	config.CurrentContext = "local"
	return clientcmd.Write(*config)
}
