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

package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
	"github.com/railgrid/railgrid/pkg/operator/systemworkspace"
)

// reconcileWorkspace asks the hub for the service's workspace and keeps the
// service's kubeconfig in a Secret of the namespace.
func (r *Reconciler) reconcileWorkspace(ctx context.Context, p *pass) (bool, error) {
	const condition = operatorv1alpha1.PlatformServiceConditionWorkspaceReady
	service := p.service

	token, ready, message, err := r.kcp.EnsureWorkspace(ctx, p.adminKubeconfig, service.Name, service.Spec.DisplayName, ownerOf(service))
	if err != nil && meta.IsStatusConditionTrue(service.Status.Conditions, condition) {
		// kcp not answering on a recheck takes nothing from a service that
		// runs: it keeps the kubeconfig it has, and kcp is asked again later.
		if kept, keepErr := r.keepKubeconfig(ctx, p); keepErr != nil || kept {
			if kept {
				ctrl.LoggerFrom(ctx).V(2).Info("kcp did not answer for a Ready service's SystemWorkspace; asking again later", "error", err.Error())
			}
			return kept, keepErr
		}
	}
	if err != nil {
		// kcp not answering is not an error of this cluster's API: it is
		// asked again, at the poll's pace.
		ready, message = false, fmt.Sprintf("kcp did not answer for SystemWorkspace %s: %v", service.Name, err)
	}
	if !ready {
		p.set(condition, metav1.ConditionFalse, ReasonWorkspaceNotReady, message)
		return false, nil
	}

	kubeconfig, err := systemworkspace.Kubeconfig(p.adminKubeconfig, service.Name, token)
	if err != nil {
		p.set(condition, metav1.ConditionFalse, ReasonWorkspaceNotReady, err.Error())
		return false, nil
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: service.Namespace, Name: kubeconfigSecretName(service)}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, service, secret, func() error {
		secret.Labels = resources.MergeLabels(secret.Labels, labels(p))
		secret.Type = corev1.SecretTypeOpaque
		secret.Data = map[string][]byte{resources.KubeconfigKey: kubeconfig}
		return nil
	}); err != nil {
		return false, err
	}
	sum := sha256.Sum256(kubeconfig)
	p.kubeconfigHash = hex.EncodeToString(sum[:8])

	service.Status.WorkspacePath = systemworkspace.Path(service.Name)
	service.Status.KubeconfigSecretRef = &operatorv1alpha1.SecretKeyReference{Name: secret.Name, Key: resources.KubeconfigKey}
	p.set(condition, metav1.ConditionTrue, "", "")
	return true, nil
}

// ownerOf is what systemworkspace.CreatedForAnnotation says of a
// SystemWorkspace created for service.
func ownerOf(service *operatorv1alpha1.PlatformService) string {
	return service.Namespace + "/" + service.Name
}

// keepKubeconfig has the pass go on with the kubeconfig the service's Secret
// holds, when it holds one: kept says so.
func (r *Reconciler) keepKubeconfig(ctx context.Context, p *pass) (kept bool, err error) {
	secret := &corev1.Secret{}
	err = r.client.Get(ctx, client.ObjectKey{Namespace: p.service.Namespace, Name: kubeconfigSecretName(p.service)}, secret)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	kubeconfig := secret.Data[resources.KubeconfigKey]
	if len(kubeconfig) == 0 {
		return false, nil
	}
	sum := sha256.Sum256(kubeconfig)
	p.kubeconfigHash = hex.EncodeToString(sum[:8])
	return true, nil
}
