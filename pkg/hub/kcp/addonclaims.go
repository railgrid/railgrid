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
	"strings"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"
)

// servedGroup identifies an API group served by a specific APIExport.
type servedGroup struct{ group, identity string }

// builtinClaimGroup reports whether group is a built-in Kubernetes or kcp API
// group whose permission claims carry no export identityHash.
func builtinClaimGroup(group string) bool {
	if group == "" || strings.HasSuffix(group, ".k8s.io") || strings.HasSuffix(group, ".kcp.io") {
		return true
	}
	switch group {
	case "apps", "autoscaling", "batch", "policy":
		return true
	default:
		return false
	}
}

// servedClaimGroups collects every (group, identityHash) currently served in a
// team workspace by a bound add-on or by a hub controller export
// (root:railgrid:system:controllers). Bindings being deleted are excluded so
// unbinding an optional add-on withdraws accepted claims on its APIs at once.
func servedClaimGroups(bindings []apisv1alpha2.APIBinding) map[servedGroup]bool {
	served := map[servedGroup]bool{}
	for i := range bindings {
		binding := &bindings[i]
		if binding.DeletionTimestamp != nil {
			continue
		}
		isHubExport := binding.Spec.Reference.Export != nil && binding.Spec.Reference.Export.Path == systemControllersPath
		if !isAddonBinding(binding) && !isHubExport {
			continue
		}
		for _, resource := range binding.Status.BoundResources {
			if resource.Schema.IdentityHash != "" {
				served[servedGroup{resource.Group, resource.Schema.IdentityHash}] = true
			}
		}
	}
	return served
}

// decodeAPIBindings converts unstructured APIBindings into typed objects.
func decodeAPIBindings(items []unstructured.Unstructured) ([]apisv1alpha2.APIBinding, error) {
	bindings := make([]apisv1alpha2.APIBinding, len(items))
	for i := range items {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(items[i].Object, &bindings[i]); err != nil {
			return nil, fmt.Errorf("decoding APIBinding %s: %w", items[i].GetName(), err)
		}
	}
	return bindings, nil
}

// listAPIBindings lists and decodes APIBindings matching opts in the workspace
// client addresses.
func listAPIBindings(ctx context.Context, client dynamic.Interface, opts metav1.ListOptions) ([]apisv1alpha2.APIBinding, error) {
	list, err := client.Resource(apiBindingGVR).List(ctx, opts)
	if err != nil {
		return nil, err
	}
	return decodeAPIBindings(list.Items)
}

// workspaceServedClaimGroups returns the (group, identityHash) pairs currently
// served in the workspace client addresses by bound add-ons and hub controller
// exports.
func workspaceServedClaimGroups(ctx context.Context, client dynamic.Interface) (map[servedGroup]bool, error) {
	bindings, err := listAPIBindings(ctx, client, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return servedClaimGroups(bindings), nil
}

// logUnrecognizedClaims records any permission claims without an identityHash
// whose API group is not recognized as a built-in Kubernetes or kcp group so
// dropped claims are never silent.
func logUnrecognizedClaims(ctx context.Context, addon string, claims []apisv1alpha2.PermissionClaim) {
	logger := klog.FromContext(ctx)
	for _, claim := range claims {
		if claim.IdentityHash == "" && !builtinClaimGroup(claim.Group) {
			logger.Info("dropping unrecognized permission claim without identityHash", "addon", addon, "group", claim.Group, "resource", claim.Resource)
		}
	}
}

// filterAddonClaims retains only the permission claims of an add-on's APIExport
// that apply in a team workspace: built-in Kubernetes/kcp groups, and
// cross-export claims whose (group, identityHash) is served in that workspace
// by a bound add-on or a hub controller export. Claims for optional add-ons
// that are not bound in the workspace are omitted until those add-ons are bound.
func filterAddonClaims(claims []apisv1alpha2.PermissionClaim, served map[servedGroup]bool) []apisv1alpha2.PermissionClaim {
	out := make([]apisv1alpha2.PermissionClaim, 0, len(claims))
	for _, claim := range claims {
		if claim.IdentityHash == "" && builtinClaimGroup(claim.Group) {
			out = append(out, claim)
			continue
		}
		if claim.IdentityHash != "" && served[servedGroup{claim.Group, claim.IdentityHash}] {
			out = append(out, claim)
		}
	}
	return out
}

// syncAddonClaims brings the accepted permission claims of every add-on the
// team workspace wsUUID has bound to its export's claims filtered to what is
// actually served in wsUUID (built-in groups, hub controller exports, and
// bound add-ons). It runs wherever the workspace's roles are synced
// (ReconcileWorkspace): on every change to one of the workspace's APIBindings,
// when an APIExport changes in the workspace of an add-on it binds, and when a
// hub starts leading (pkg/hub/controllers/addonroles).
//
// When an optional add-on is later bound or unbound in wsUUID, its APIBinding
// change reconciles the workspace and re-syncs every bound add-on's claims
// accordingly.
func (b *Bootstrapper) syncAddonClaims(ctx context.Context, orgUUID, wsUUID string) error {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating workspace client: %w", err)
	}
	if err := syncWorkspaceAddonClaims(ctx, client, func(ctx context.Context, addon, export string) ([]apisv1alpha2.PermissionClaim, error) {
		return b.addonExportClaims(ctx, orgUUID, addon, export)
	}); err != nil {
		return fmt.Errorf("syncing add-on claims in %s/%s: %w", orgUUID, wsUUID, err)
	}
	return nil
}

// syncWorkspaceAddonClaims reconciles the accepted permission claims on every
// add-on APIBinding in the workspace client addresses, scoping cross-export
// claims to the (group, identityHash) pairs actually served there.
func syncWorkspaceAddonClaims(
	ctx context.Context,
	client dynamic.Interface,
	exportClaims func(ctx context.Context, addon, export string) ([]apisv1alpha2.PermissionClaim, error),
) error {
	bindings, err := listAPIBindings(ctx, client, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing bindings: %w", err)
	}
	served := servedClaimGroups(bindings)
	var errs []error
	for i := range bindings {
		binding := &bindings[i]
		// isAddonBinding skips non-addon bindings and terminating ones (DeletionTimestamp != nil).
		if !isAddonBinding(binding) {
			continue
		}
		if binding.Spec.Reference.Export == nil || binding.Spec.Reference.Export.Name == "" {
			continue
		}
		raw, err := exportClaims(ctx, binding.Name, binding.Spec.Reference.Export.Name)
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			// The add-on or its APIExport is gone: nothing to follow.
			continue
		}
		if err == nil {
			logUnrecognizedClaims(ctx, binding.Name, raw)
			desired := acceptedClaims(filterAddonClaims(raw, served))
			err = syncBindingClaims(ctx, client, binding.Name, desired)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("add-on %s: %w", binding.Name, err))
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
