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
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// AddonRebindFinalizer holds an add-on's APIBinding in a team workspace that
// the hub is replacing with a binding of the add-on's new APIExport. kcp
// keeps an APIBinding's reference immutable, so an add-on whose Addon names
// another export (its authors changed its API group, and its init published
// an export of the new name) is bound anew: the old binding is deleted, and
// once kcp has removed it, and with it every object of the old export's
// kinds in the workspace, a binding of the same name to the new export is
// created. The finalizer is what keeps that intent across the deletion: the
// binding it holds is the record that the workspace bound the add-on, and it
// is released only as the new binding is created.
const AddonRebindFinalizer = "extensions.railgrid.ai/rebind"

// syncAddonExports brings every add-on binding of the team workspace wsUUID
// to the export its Addon names (rebindAddon). It runs wherever the
// workspace's roles are synced (ReconcileWorkspace), and so on every change
// to one of the workspace's APIBindings and on every change of an APIExport
// in the workspace of an add-on it binds: an add-on's init creates the new
// export, points its Addon at it and then deletes the old one, and that
// deletion is the event that reaches every workspace still bound to it.
func (b *Bootstrapper) syncAddonExports(ctx context.Context, orgUUID, wsUUID string) error {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating workspace client: %w", err)
	}
	bindings, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: extensionsv1alpha1.AddonLabel})
	if err != nil {
		return fmt.Errorf("listing add-on bindings in %s/%s: %w", orgUUID, wsUUID, err)
	}
	served, err := workspaceServedClaimGroups(ctx, client)
	if err != nil {
		return fmt.Errorf("listing bindings in %s/%s: %w", orgUUID, wsUUID, err)
	}
	var errs []error
	for i := range bindings.Items {
		binding := &bindings.Items[i]
		addon := binding.GetName()
		if binding.GetLabels()[extensionsv1alpha1.AddonLabel] != addon {
			continue
		}
		export, err := b.publishedExport(ctx, orgUUID, addon)
		if err == nil {
			err = rebindAddon(ctx, client, binding, export, func(ctx context.Context) (*unstructured.Unstructured, error) {
				return b.addonBindingFor(ctx, orgUUID, addon, export, served)
			})
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("add-on %s: %w", addon, err))
		}
	}
	return errors.Join(errs...)
}

// publishedExport is the APIExport the Addon of the add-on addon names, when
// it exists next to it; "" for an add-on that offers none now (no Addon, no
// export named, or the export not there yet).
func (b *Bootstrapper) publishedExport(ctx context.Context, orgUUID, addon string) (string, error) {
	a, err := b.GetAddon(ctx, orgUUID, addon)
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the Addon: %w", err)
	}
	if a.Spec.Export == nil || a.Spec.Export.Name == "" {
		return "", nil
	}
	exists, err := b.AddonExportExists(ctx, orgUUID, addon, a.Spec.Export.Name)
	if apierrors.IsForbidden(err) {
		return "", nil
	}
	if err != nil || !exists {
		return "", err
	}
	return a.Spec.Export.Name, nil
}

// rebindAddon brings the add-on binding binding, in the workspace client
// addresses, to the APIExport export of its add-on ("" while the add-on
// offers none). desired is the binding to create in its place. In order:
//
//   - a binding of another export is held (AddonRebindFinalizer) and deleted;
//   - while kcp removes it (its own finalizer still there) nothing is done:
//     kcp releasing it is an update of the binding, which reconciles again;
//   - once only the hub holds it, the new binding is made ready, the old one
//     released, and the new one created;
//   - a held binding whose add-on names its export again (or none) before
//     the deletion started is released and kept.
//
// A binding being deleted that the hub does not hold is an unbind, and is
// left to kcp.
func rebindAddon(ctx context.Context, client dynamic.Interface, binding *unstructured.Unstructured, export string, desired func(context.Context) (*unstructured.Unstructured, error)) error {
	held := slices.Contains(binding.GetFinalizers(), AddonRebindFinalizer)
	current := bindingExport(binding).Name
	switch {
	case binding.GetDeletionTimestamp() != nil:
		if !held || len(binding.GetFinalizers()) > 1 || export == "" {
			return nil
		}
		// Everything the new binding needs is read before the old one goes:
		// once released, nothing records that this workspace bound the add-on.
		next, err := desired(ctx)
		if err != nil {
			return err
		}
		// The approval of the add-on's pages is the workspace's, not the
		// export's: it names one build of the pages, and stays good or not
		// with that build whichever export serves it.
		annotations := next.GetAnnotations()
		for _, key := range []string{extensionsv1alpha1.AddonUIApprovedDigestAnnotation, extensionsv1alpha1.AddonUIApprovedByAnnotation} {
			if value, ok := binding.GetAnnotations()[key]; ok {
				if annotations == nil {
					annotations = map[string]string{}
				}
				annotations[key] = value
			}
		}
		next.SetAnnotations(annotations)
		if err := releaseAddonBinding(ctx, client, binding); err != nil {
			return err
		}
		return retry.OnError(retry.DefaultBackoff, func(err error) bool { return !apierrors.IsAlreadyExists(err) }, func() error {
			_, err := createAddonBinding(ctx, client, next.DeepCopy())
			return err
		})
	case export == "" || export == current:
		if held {
			return releaseAddonBinding(ctx, client, binding)
		}
		return nil
	}
	if !held {
		binding = binding.DeepCopy()
		binding.SetFinalizers(append(binding.GetFinalizers(), AddonRebindFinalizer))
		updated, err := client.Resource(apiBindingGVR).Update(ctx, binding, metav1.UpdateOptions{})
		if err != nil {
			return fmt.Errorf("holding APIBinding %s to rebind it to APIExport %s: %w", binding.GetName(), export, err)
		}
		binding = updated
	}
	uid := binding.GetUID()
	if err := client.Resource(apiBindingGVR).Delete(ctx, binding.GetName(), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting APIBinding %s of APIExport %s to bind APIExport %s: %w", binding.GetName(), current, export, err)
	}
	return nil
}

// releaseAddonBinding takes AddonRebindFinalizer off binding. Released, a
// binding being deleted is gone.
func releaseAddonBinding(ctx context.Context, client dynamic.Interface, binding *unstructured.Unstructured) error {
	finalizers := slices.DeleteFunc(slices.Clone(binding.GetFinalizers()), func(f string) bool { return f == AddonRebindFinalizer })
	if len(finalizers) == len(binding.GetFinalizers()) {
		return nil
	}
	released := binding.DeepCopy()
	released.SetFinalizers(finalizers)
	if _, err := client.Resource(apiBindingGVR).Update(ctx, released, metav1.UpdateOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("releasing APIBinding %s: %w", binding.GetName(), err)
	}
	return nil
}
