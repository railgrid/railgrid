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

package addon

import (
	"context"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/catalog"
	"github.com/railgrid/railgrid/pkg/operator/kcpadmin"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Reasons of the Events a deletion records.
const (
	// ReasonUnpublished: the add-on was taken out of the catalog and its
	// server's credential revoked; the Event says what was retained.
	ReasonUnpublished = "Unpublished"
	// ReasonUnpublishFailed: kcp did not answer or refused; the deletion is
	// retried.
	ReasonUnpublishFailed = "UnpublishFailed"
)

// finalize undoes in kcp what an owner reference cannot, and then releases
// the PlatformAddon to the garbage collector, which deletes what the operator
// created on the hosting cluster. See the package documentation.
func (r *Reconciler) finalize(ctx context.Context, addon *operatorv1alpha1.PlatformAddon) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(addon, operatorv1alpha1.Finalizer) {
		return ctrl.Result{}, nil
	}
	workspace := catalog.Entry{Name: addon.Name}.Workspace()

	admin, gone, err := kcpadmin.Kubeconfig(ctx, r.client, addon.Namespace, addon.Spec.PlatformRef.Name)
	if errors.Is(err, kcpadmin.ErrNoKCP) && addon.Status.KubeconfigSecretRef == nil {
		// Init needs the admin kubeconfig, and none ever succeeded: the
		// Platform has not had kcp running for this add-on. A Secret that
		// is merely missing or empty says no such thing, and is waited for.
		gone, err = "the add-on was never initialized and its Platform has no kcp", nil
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("%w; the add-on is unpublished once it is there", err)
	}
	if gone != "" {
		ctrl.LoggerFrom(ctx).Info("Releasing the PlatformAddon without unpublishing it: kcp went with its Platform", "reason", gone)
		r.event(addon, corev1.EventTypeNormal, ReasonUnpublished, "Nothing to unpublish in kcp: %s. %s", gone, retained(addon))
		return ctrl.Result{}, r.release(ctx, addon)
	}

	if err := r.kcp.Unpublish(ctx, admin, workspace); err != nil {
		r.event(addon, corev1.EventTypeWarning, ReasonUnpublishFailed, "Unpublishing the add-on in workspace %s failed; retrying: %v", workspace, err)
		return ctrl.Result{}, fmt.Errorf("unpublishing the add-on in workspace %s: %w", workspace, err)
	}
	r.event(addon, corev1.EventTypeNormal, ReasonUnpublished,
		"The add-on's Addon in %s names no APIExport any more and its server's ServiceAccount and token are deleted. %s", workspace, retained(addon))
	return ctrl.Result{}, r.release(ctx, addon)
}

// retained says what of the add-on a deletion keeps, for its Event.
func retained(addon *operatorv1alpha1.PlatformAddon) string {
	kept := []string{"its kcp workspace " + catalog.Entry{Name: addon.Name}.Workspace()}
	if entry, known := entryFor(addon); known {
		if entry.Database != nil && addon.Spec.DatabaseSecretRef == nil {
			kept = append(kept, fmt.Sprintf("its database and role %s on the Platform's Postgres", databaseIdentifier(addon)))
		}
		if entry.DurableDataDirs() {
			kept = append(kept, "its PersistentVolumeClaim "+resources.AddonDataClaimName(addon))
		}
	}
	return "Retained (deletionPolicy Retain): " + strings.Join(kept, ", ")
}

// release removes the operator's finalizer.
func (r *Reconciler) release(ctx context.Context, addon *operatorv1alpha1.PlatformAddon) error {
	r.workspaceAsked.Delete(client.ObjectKeyFromObject(addon))
	if controllerutil.RemoveFinalizer(addon, operatorv1alpha1.Finalizer) {
		return client.IgnoreNotFound(r.client.Update(ctx, addon))
	}
	return nil
}

func (r *Reconciler) event(addon *operatorv1alpha1.PlatformAddon, eventType, reason, note string, args ...any) {
	if r.recorder == nil {
		return
	}
	r.recorder.Eventf(addon, nil, eventType, reason, "Delete", note, args...)
}
