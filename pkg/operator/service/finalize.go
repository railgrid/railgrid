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
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// finalize applies spec.deletionPolicy to a PlatformService being deleted and
// then releases it: with Retain at once, with Delete once the SystemWorkspace
// the operator created for it is gone. See the package documentation.
func (r *Reconciler) finalize(ctx context.Context, service *operatorv1alpha1.PlatformService) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(service, operatorv1alpha1.Finalizer) {
		return ctrl.Result{}, nil
	}
	logger := ctrl.LoggerFrom(ctx)
	if service.Spec.DeletionPolicy != operatorv1alpha1.ServiceDeletionPolicyDelete {
		logger.Info("Retaining the service's SystemWorkspace (deletionPolicy Retain)", "systemWorkspace", service.Name)
		return ctrl.Result{}, r.release(ctx, service)
	}

	admin, gone, err := r.adminKubeconfig(ctx, service)
	if err != nil {
		return ctrl.Result{}, r.deleting(ctx, service, err.Error(), err)
	}
	if gone != "" {
		logger.Info("Releasing the PlatformService without deleting its SystemWorkspace: kcp went with its Platform", "reason", gone)
		return ctrl.Result{}, r.release(ctx, service)
	}

	done, message, err := r.kcp.DeleteWorkspace(ctx, admin, service.Name, ownerOf(service))
	if err != nil {
		return ctrl.Result{}, r.deleting(ctx, service, fmt.Sprintf("kcp did not delete SystemWorkspace %s: %v", service.Name, err), err)
	}
	if !done {
		return ctrl.Result{RequeueAfter: workspacePoll}, r.deleting(ctx, service, message, nil)
	}
	if message != "" {
		logger.Info(message)
	}
	return ctrl.Result{}, r.release(ctx, service)
}

// adminKubeconfig is kcp's admin kubeconfig as the service's Platform has
// it. gone, when not empty, says why there is none to be had and kcp went
// too: the Platform is not there, or it is being deleted and the Secret it
// names is gone. A service that never got as far as its workspace has none to
// delete either. A Platform that is there without the kubeconfig is waited
// for.
func (r *Reconciler) adminKubeconfig(ctx context.Context, service *operatorv1alpha1.PlatformService) (kubeconfig []byte, gone string, err error) {
	platform := &operatorv1alpha1.Platform{}
	err = r.client.Get(ctx, client.ObjectKey{Namespace: service.Namespace, Name: service.Spec.PlatformRef.Name}, platform)
	if apierrors.IsNotFound(err) {
		return nil, fmt.Sprintf("Platform %s does not exist", service.Spec.PlatformRef.Name), nil
	}
	if err != nil {
		return nil, "", err
	}
	if platform.Status.KCP == nil || platform.Status.KCP.AdminKubeconfigSecretRef == nil {
		if service.Status.WorkspacePath == "" {
			return nil, "the service never had a workspace and its Platform has no kcp", nil
		}
		return nil, "", fmt.Errorf("platform %s reports no admin kubeconfig for kcp; the SystemWorkspace is deleted once it does", platform.Name)
	}
	ref := platform.Status.KCP.AdminKubeconfigSecretRef
	secret := &corev1.Secret{}
	err = r.client.Get(ctx, client.ObjectKey{Namespace: service.Namespace, Name: ref.Name}, secret)
	if apierrors.IsNotFound(err) {
		// Gone with a Platform that is going (a namespace being deleted
		// takes both), kcp went too. With the Platform there, the Secret is
		// on its way back (rotated, re-applied) and is waited for: an
		// external kcp outlives it.
		if !platform.DeletionTimestamp.IsZero() {
			return nil, fmt.Sprintf("Secret %s with kcp's admin kubeconfig went with Platform %s, which is being deleted", ref.Name, platform.Name), nil
		}
		return nil, "", fmt.Errorf("secret %s with kcp's admin kubeconfig does not exist while Platform %s does; the SystemWorkspace is deleted once it is back", ref.Name, platform.Name)
	}
	if err != nil {
		return nil, "", err
	}
	if len(secret.Data[ref.Key]) == 0 {
		return nil, "", fmt.Errorf("secret %s has no kcp admin kubeconfig under %q; the SystemWorkspace is deleted once it does", ref.Name, ref.Key)
	}
	return secret.Data[ref.Key], "", nil
}

// deleting reports on WorkspaceReady what a deletion waits for, and returns
// err, the reason the pass is retried, if any.
func (r *Reconciler) deleting(ctx context.Context, service *operatorv1alpha1.PlatformService, message string, err error) error {
	original := service.DeepCopy()
	p := &pass{service: service}
	p.set(operatorv1alpha1.PlatformServiceConditionWorkspaceReady, metav1.ConditionFalse, ReasonWorkspaceDeleting, message)
	if !equality.Semantic.DeepEqual(original.Status, service.Status) {
		if patchErr := r.client.Status().Patch(ctx, service, client.MergeFrom(original)); patchErr != nil && !apierrors.IsNotFound(patchErr) {
			return patchErr
		}
	}
	return err
}

// release removes the operator's finalizer.
func (r *Reconciler) release(ctx context.Context, service *operatorv1alpha1.PlatformService) error {
	if controllerutil.RemoveFinalizer(service, operatorv1alpha1.Finalizer) {
		return client.IgnoreNotFound(r.client.Update(ctx, service))
	}
	return nil
}
