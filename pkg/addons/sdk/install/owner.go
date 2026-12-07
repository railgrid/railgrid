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
	"encoding/json"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

var addonGVR = extensionsv1alpha1.SchemeGroupVersion.WithResource("addons")

// addonOwner is an owner reference to the Addon of the workspace cl
// addresses: the one the hub creates with an add-on's workspace, named after
// it. Everything Bootstrap writes there is cluster-scoped and in the same
// logical cluster, so the Addon can own it, and kcp's garbage collector then
// removes it with the Addon instead of only with the workspace. It is nil in
// a workspace without an Addon (one a test or a tool installs into), where
// nothing is owned and nothing is pruned.
func addonOwner(ctx context.Context, cl dynamic.Interface) (*metav1.OwnerReference, error) {
	path, err := workspacePathOf(ctx, cl)
	if err != nil {
		return nil, fmt.Errorf("resolving the workspace's Addon: %w", err)
	}
	name := path[strings.LastIndex(path, ":")+1:]
	addon, err := cl.Resource(addonGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading Addon %s: %w", name, err)
	}
	return &metav1.OwnerReference{
		APIVersion: extensionsv1alpha1.SchemeGroupVersion.String(),
		Kind:       "Addon",
		Name:       addon.GetName(),
		UID:        addon.GetUID(),
	}, nil
}

// owns is whether obj names owner among its owners.
func owns(owner *metav1.OwnerReference, obj metav1.Object) bool {
	if owner == nil {
		return false
	}
	for _, ref := range obj.GetOwnerReferences() {
		if ref.UID == owner.UID {
			return true
		}
	}
	return false
}

// withOwner sets owner among obj's owners, keeping the others.
func withOwner(obj *unstructured.Unstructured, owner *metav1.OwnerReference) {
	if owner == nil || owns(owner, obj) {
		return
	}
	obj.SetOwnerReferences(append(obj.GetOwnerReferences(), *owner))
}

// mark brings an existing object to have owner among its owners and labels
// among its labels, with one merge patch of its metadata, and only when it
// does not already. The rest of the object is left as it is: an
// APIResourceSchema, for one, cannot be changed.
func mark(ctx context.Context, cl dynamic.Interface, gvr schema.GroupVersionResource, obj *unstructured.Unstructured, owner *metav1.OwnerReference, labels map[string]string) error {
	metadata := map[string]any{}
	if owner != nil && !owns(owner, obj) {
		metadata["ownerReferences"] = append(obj.GetOwnerReferences(), *owner)
	}
	have := obj.GetLabels()
	missing := map[string]string{}
	for k, v := range labels {
		if have[k] != v {
			missing[k] = v
		}
	}
	if len(missing) > 0 {
		metadata["labels"] = missing
	}
	if len(metadata) == 0 {
		return nil
	}
	patch, err := json.Marshal(map[string]any{"metadata": metadata})
	if err != nil {
		return err
	}
	if _, err := cl.Resource(gvr).Patch(ctx, obj.GetName(), types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("marking %s %s as the add-on's: %w", gvr.Resource, obj.GetName(), err)
	}
	return nil
}
