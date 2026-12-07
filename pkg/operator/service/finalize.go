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
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/kcpadmin"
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

	admin, gone, err := kcpadmin.Kubeconfig(ctx, r.client, service.Namespace, service.Spec.PlatformRef.Name)
	if errors.Is(err, kcpadmin.ErrNoKCP) && service.Status.WorkspacePath == "" {
		// A service that never got as far as its workspace has none to
		// delete.
		gone, err = "the service never had a workspace and its Platform has no kcp", nil
	}
	if err != nil {
		err = fmt.Errorf("%w; the SystemWorkspace is deleted once it is there", err)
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
		// Delete was asked for and a SystemWorkspace stays: said where
		// whoever deleted the PlatformService looks, not only in the log.
		logger.Info(message)
		r.event(service, corev1.EventTypeWarning, ReasonWorkspaceRetained, "%s", message)
	}
	return ctrl.Result{}, r.release(ctx, service)
}

func (r *Reconciler) event(service *operatorv1alpha1.PlatformService, eventType, reason, note string, args ...any) {
	if r.recorder == nil {
		return
	}
	r.recorder.Eventf(service, nil, eventType, reason, "Delete", note, args...)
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
