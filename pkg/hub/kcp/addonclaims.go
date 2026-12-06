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

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// syncAddonClaims brings the accepted permission claims of every add-on the
// team workspace wsUUID has bound to its export's claims as they are now
// (addonClaims). Binding accepts the claims the export makes then; an add-on
// that claims something more later (a kind it reads, the role it writes)
// reaches a workspace bound before only through this. It runs wherever the
// workspace's roles are synced (ReconcileWorkspace): on every change to one
// of the workspace's APIBindings, kcp's update after an export changes
// included, when a core add-on's export changes, and when a hub starts
// leading (pkg/hub/controllers/addonroles).
//
// Binding an add-on is consenting to what it claims, so a claim it adds is
// accepted as a new one would be at bind, and one it drops goes.
func (b *Bootstrapper) syncAddonClaims(ctx context.Context, orgUUID, wsUUID string) error {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating workspace client: %w", err)
	}
	bindings, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: extensionsv1alpha1.AddonLabel})
	if err != nil {
		return fmt.Errorf("listing add-on bindings in %s/%s: %w", orgUUID, wsUUID, err)
	}
	var errs []error
	for i := range bindings.Items {
		binding := &bindings.Items[i]
		if binding.GetDeletionTimestamp() != nil {
			continue
		}
		export, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "name")
		claims, err := b.addonClaims(ctx, orgUUID, binding.GetName(), export)
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			// The add-on or its APIExport is gone: nothing to follow.
			continue
		}
		if err == nil {
			err = syncBindingClaims(ctx, client, binding.GetName(), claims)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("add-on %s: %w", binding.GetName(), err))
		}
	}
	return errors.Join(errs...)
}

// claimKey is what kcp keys a binding's claims by.
type claimKey struct{ group, resource, identityHash string }

func keyOf(c apisv1alpha2.AcceptablePermissionClaim) claimKey {
	return claimKey{c.Group, c.Resource, c.IdentityHash}
}

// syncBindingClaims brings the APIBinding name's spec.permissionClaims to
// desired. kcp keeps an accepted claim's selector immutable, so a claim
// whose selector changed is first dropped and then accepted anew, in two
// writes. Unchanged, it writes nothing.
func syncBindingClaims(ctx context.Context, client dynamic.Interface, name string, desired []apisv1alpha2.AcceptablePermissionClaim) error {
	bindings := client.Resource(apiBindingGVR)
	object, err := bindings.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	var binding apisv1alpha2.APIBinding
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &binding); err != nil {
		return fmt.Errorf("decoding APIBinding %s: %w", name, err)
	}
	current := map[claimKey]apisv1alpha2.AcceptablePermissionClaim{}
	for _, c := range binding.Spec.PermissionClaims {
		current[keyOf(c)] = c
	}
	same := len(current) == len(desired)
	var reselected []claimKey
	for _, c := range desired {
		have, ok := current[keyOf(c)]
		if !ok || !equality.Semantic.DeepEqual(have, c) {
			same = false
		}
		if ok && !equality.Semantic.DeepEqual(have.Selector, c.Selector) {
			reselected = append(reselected, keyOf(c))
		}
	}
	if same {
		return nil
	}

	write := func(object *unstructured.Unstructured, claims []apisv1alpha2.AcceptablePermissionClaim) (*unstructured.Unstructured, error) {
		raw := make([]any, 0, len(claims))
		for i := range claims {
			c, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&claims[i])
			if err != nil {
				return nil, err
			}
			raw = append(raw, c)
		}
		if err := unstructured.SetNestedSlice(object.Object, raw, "spec", "permissionClaims"); err != nil {
			return nil, err
		}
		return bindings.Update(ctx, object, metav1.UpdateOptions{})
	}
	if len(reselected) > 0 {
		kept := make([]apisv1alpha2.AcceptablePermissionClaim, 0, len(binding.Spec.PermissionClaims))
		for _, c := range binding.Spec.PermissionClaims {
			drop := false
			for _, k := range reselected {
				drop = drop || keyOf(c) == k
			}
			if !drop {
				kept = append(kept, c)
			}
		}
		if object, err = write(object, kept); err != nil {
			return fmt.Errorf("dropping the claims of APIBinding %s whose selector changed: %w", name, err)
		}
	}
	if _, err := write(object, desired); err != nil {
		return fmt.Errorf("updating the claims of APIBinding %s: %w", name, err)
	}
	return nil
}
