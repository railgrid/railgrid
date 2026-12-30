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
	"reflect"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// PublishAddon brings the Addon of the workspace cl addresses to spec. The
// hub created that Addon with the workspace and named it after it, whatever
// the add-on calls itself: a core add-on's is its own name, an
// organization's the name the hub gave its request. Naming an export there is
// what puts the add-on into the catalog.
//
// A spec without a display name or logo keeps the one the Addon already has:
// the display name its request asked for, and any logo set in the console's
// add-on contract view.
//
// Once the Addon names its export, the add-on's exports of other names are
// removed (PruneExports): an add-on whose API group changed ships an export
// of a new name, and the hub moves the workspaces bound to the old one when
// it goes.
func PublishAddon(ctx context.Context, cl dynamic.Interface, spec extensionsv1alpha1.AddonSpec) error {
	path, err := workspacePathOf(ctx, cl)
	if err != nil {
		return fmt.Errorf("resolving the workspace's Addon: %w", err)
	}
	name := path[strings.LastIndex(path, ":")+1:]
	current, err := cl.Resource(addonGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("workspace %s has no Addon %q: it is not an add-on's workspace (ask for one with a Request, or name a core add-on in the hub's --core-addons)", path, name)
	}
	if err != nil {
		return fmt.Errorf("reading Addon %s: %w", name, err)
	}
	if spec.DisplayName == "" {
		spec.DisplayName, _, _ = unstructured.NestedString(current.Object, "spec", "displayName")
	}
	if spec.Logo == "" {
		spec.Logo, _, _ = unstructured.NestedString(current.Object, "spec", "logo")
	}
	desired, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&spec)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current.Object["spec"], desired) {
		current.Object["spec"] = desired
		if current, err = cl.Resource(addonGVR).Update(ctx, current, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("updating Addon %s: %w", name, err)
		}
	}
	if spec.Export == nil || spec.Export.Name == "" {
		return nil
	}
	owner := &metav1.OwnerReference{
		APIVersion: extensionsv1alpha1.SchemeGroupVersion.String(),
		Kind:       "Addon",
		Name:       current.GetName(),
		UID:        current.GetUID(),
	}
	return PruneExports(ctx, cl, spec.Export.Name, owner)
}

// PruneExports deletes the APIExports owner owns other than keep, each with
// the APIExportEndpointSlice and the self-binding Bootstrap made for it
// (both named after it, both owned). Their APIResourceSchemas are already
// gone: PruneSchemas keeps only those the files and the export keep name.
// An export, slice or binding owner does not own is never touched, and
// without an owner nothing is known to be the add-on's.
//
// The objects of a pruned export's kinds go with its self-binding here; in
// a workspace that binds the add-on they go when the hub moves that binding
// to keep.
func PruneExports(ctx context.Context, cl dynamic.Interface, keep string, owner *metav1.OwnerReference) error {
	if owner == nil || keep == "" {
		return nil
	}
	exports, err := cl.Resource(apiExportGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing APIExports: %w", err)
	}
	for i := range exports.Items {
		export := &exports.Items[i]
		name := export.GetName()
		if name == keep || !owns(owner, export) {
			continue
		}
		binding, err := cl.Resource(apiBindingGVR).Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return fmt.Errorf("reading APIBinding %s: %w", name, err)
		default:
			ref, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "name")
			path, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "path")
			if ref == name && path == "" && owns(owner, binding) {
				if err := deleteOwned(ctx, cl, apiBindingGVR, binding); err != nil {
					return err
				}
			}
		}
		slice, err := cl.Resource(apiExportEndpointSliceGVR).Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return fmt.Errorf("reading APIExportEndpointSlice %s: %w", name, err)
		case owns(owner, slice):
			if err := deleteOwned(ctx, cl, apiExportEndpointSliceGVR, slice); err != nil {
				return err
			}
		}
		if err := deleteOwned(ctx, cl, apiExportGVR, export); err != nil {
			return err
		}
	}
	return nil
}

// deleteOwned deletes obj, and only the object of that UID.
func deleteOwned(ctx context.Context, cl dynamic.Interface, gvr schema.GroupVersionResource, obj *unstructured.Unstructured) error {
	uid := obj.GetUID()
	err := cl.Resource(gvr).Delete(ctx, obj.GetName(), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting %s %s, which the add-on no longer ships: %w", gvr.Resource, obj.GetName(), err)
	}
	return nil
}
