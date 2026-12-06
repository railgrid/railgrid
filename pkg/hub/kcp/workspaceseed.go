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
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/workspaceseeds"
)

// A WorkspaceSeed (apis/management) is what every team workspace gets without
// anyone binding it. The hub applies the accepted seeds wherever it already
// brings a workspace up to date: when the workspace is created
// (EnsureChildWorkspace), when it binds or unbinds an add-on and whenever its
// roles are synced (syncWorkspaceAdminRole), which is also what the seed
// watch of pkg/hub/controllers/workspaceseeds calls for every workspace when
// a seed changes. There is no watch on the workspaces themselves: no binding
// is common to them all.

var workspaceSeedGVR = managementv1alpha1.SchemeGroupVersion.WithResource("workspaceseeds")

// seedBoundWait is how long applying a seed waits for a binding it just
// created: kcp binds within a second, and the seed's objects need the API.
const seedBoundWait = 5 * time.Second

// seedBindingName is the name of the APIBinding a seed binding becomes.
func seedBindingName(name string) string { return managementv1alpha1.SeedBindingPrefix + name }

// ListWorkspaceSeeds reads every WorkspaceSeed.
func (b *Bootstrapper) ListWorkspaceSeeds(ctx context.Context) ([]managementv1alpha1.WorkspaceSeed, error) {
	client, err := dynamic.NewForConfig(b.ManagementConfig())
	if err != nil {
		return nil, fmt.Errorf("creating management client: %w", err)
	}
	list, err := client.Resource(workspaceSeedGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing WorkspaceSeeds: %w", err)
	}
	out := make([]managementv1alpha1.WorkspaceSeed, 0, len(list.Items))
	for i := range list.Items {
		var seed managementv1alpha1.WorkspaceSeed
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &seed); err != nil {
			return nil, fmt.Errorf("decoding WorkspaceSeed %s: %w", list.Items[i].GetName(), err)
		}
		out = append(out, seed)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// acceptedSeeds are the seeds the hub applies: the valid ones that are not
// being deleted.
func (b *Bootstrapper) acceptedSeeds(ctx context.Context) ([]managementv1alpha1.WorkspaceSeed, error) {
	all, err := b.ListWorkspaceSeeds(ctx)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for i := range all {
		if all[i].DeletionTimestamp == nil && workspaceseeds.Validate(&all[i].Spec) == nil {
			out = append(out, all[i])
		}
	}
	return out, nil
}

// seedWorkspace brings the team workspace wsUUID of organization orgUUID to
// what seeds declare: their APIBindings, with the listed permission claims
// accepted and the tenant-access annotation set, and, once those are Bound,
// their objects. It writes with the hub's own credential and is idempotent.
//
// A binding this call created is waited for briefly. What is still missing
// after that (a binding kcp has not bound, the objects it holds back) is in
// the returned error, as is every failure; the caller comes back.
func (b *Bootstrapper) seedWorkspace(ctx context.Context, orgUUID, wsUUID string, seeds []managementv1alpha1.WorkspaceSeed) error {
	if len(seeds) == 0 || IsAddonWorkspace(wsUUID) {
		return nil
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating workspace client: %w", err)
	}
	var errs []error
	for i := range seeds {
		if err := seedWorkspaceWith(ctx, client, &seeds[i], seedBoundWait); err != nil {
			errs = append(errs, fmt.Errorf("seed %s: %w", seeds[i].Name, err))
		}
	}
	return errors.Join(errs...)
}

func seedWorkspaceWith(ctx context.Context, client dynamic.Interface, seed *managementv1alpha1.WorkspaceSeed, boundWait time.Duration) error {
	result, err := reconcileWorkspaceSeed(ctx, client, seed.Name, &seed.Spec)
	if (result.created > 0 || result.binding > 0) && boundWait > 0 {
		// What is waited for is a binding kcp is about to bind: one of the
		// seed's own that this call created, or the binding of an add-on an
		// object waits for, which is there and not Bound because the
		// workspace is binding that add-on right now (this is how the bind
		// applies the seeds). A binding of the seed's that stays unbound (its
		// export is not there) must not hold every later pass up, and an
		// object whose add-on nobody bound waits for somebody to.
		//
		// An error does not end the wait: kcp serves a newly bound API a
		// moment after it reports the binding Bound, and the object applied
		// in between is refused.
		_ = wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, boundWait, false, func(ctx context.Context) (bool, error) {
			result, err = reconcileWorkspaceSeed(ctx, client, seed.Name, &seed.Spec)
			return err == nil && result.unbound == 0 && result.binding == 0, nil
		})
	}
	if err != nil {
		return err
	}
	if result.unbound > 0 || result.binding > 0 {
		return fmt.Errorf("not there yet: %s", strings.Join(result.waiting, "; "))
	}
	return nil
}

// seedResult says how far one seed got in one workspace.
type seedResult struct {
	// unbound counts the seed's own bindings that are not Bound yet,
	// including ones this pass created, which created counts.
	unbound, created int
	// binding counts the objects held back by an export the workspace has a
	// binding of that is not Bound yet.
	binding int
	// waiting names what is not there yet.
	waiting []string
}

func reconcileWorkspaceSeed(ctx context.Context, client dynamic.Interface, seedName string, spec *managementv1alpha1.WorkspaceSeedSpec) (seedResult, error) {
	var (
		result seedResult
		errs   []error
	)
	list, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return result, fmt.Errorf("listing APIBindings: %w", err)
	}
	byName := make(map[string]*unstructured.Unstructured, len(list.Items))
	for i := range list.Items {
		byName[list.Items[i].GetName()] = &list.Items[i]
	}

	ownBound := true
	for i := range spec.Bindings {
		sb := &spec.Bindings[i]
		bound, created, err := ensureSeedBinding(ctx, client, seedName, sb, byName[seedBindingName(sb.Name)])
		if created {
			result.created++
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("binding %q: %w", sb.Name, err))
			ownBound = false
			continue
		}
		if !bound {
			ownBound = false
			result.unbound++
			result.waiting = append(result.waiting, fmt.Sprintf("APIBinding %s is not Bound", seedBindingName(sb.Name)))
		}
	}

	// The exports the workspace has bound, and the ones it is binding.
	boundExports := map[managementv1alpha1.SeedExportReference]bool{}
	bindingExports := map[managementv1alpha1.SeedExportReference]bool{}
	for _, item := range byName {
		switch {
		case item.GetDeletionTimestamp() != nil:
		case bindingBound(item):
			boundExports[bindingExport(item)] = true
		default:
			bindingExports[bindingExport(item)] = true
		}
	}

	for i := range spec.Objects {
		so := &spec.Objects[i]
		obj, gvr, err := seedObject(so)
		if err != nil {
			errs = append(errs, fmt.Errorf("object %d: %w", i, err))
			continue
		}
		label := fmt.Sprintf("%s %s", gvr.Resource, obj.GetName())
		if !ownBound {
			result.waiting = append(result.waiting, label+" waits for the seed's bindings")
			continue
		}
		if missing := firstUnbound(so.WhenBound, boundExports); missing != nil {
			if bindingExports[*missing] {
				result.binding++
				result.waiting = append(result.waiting, fmt.Sprintf("%s waits for the binding of %s:%s to be Bound", label, missing.Path, missing.Name))
				continue
			}
			// Nobody is asked to come back for this: binding the add-on does.
			klog.FromContext(ctx).V(4).Info("Seed object held back", "seed", seedName, "object", label, "export", missing.Path+":"+missing.Name)
			continue
		}
		if err := applySeedObject(ctx, client, gvr, obj); err != nil {
			errs = append(errs, fmt.Errorf("applying %s: %w", label, err))
		}
	}
	return result, errors.Join(errs...)
}

func bindingBound(binding *unstructured.Unstructured) bool {
	phase, _, _ := unstructured.NestedString(binding.Object, "status", "phase")
	return phase == string(apisv1alpha2.APIBindingPhaseBound)
}

func bindingExport(binding *unstructured.Unstructured) managementv1alpha1.SeedExportReference {
	path, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "path")
	name, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "name")
	return managementv1alpha1.SeedExportReference{Path: path, Name: name}
}

// ensureSeedBinding creates the binding or brings an existing one the seed
// owns to the seed's claims and tenant access. existing is the binding of
// that name as listed, or nil. A binding of the name that the seed does not
// own, or that references another export, is not touched and is an error.
func ensureSeedBinding(ctx context.Context, client dynamic.Interface, seedName string, sb *managementv1alpha1.SeedBinding, existing *unstructured.Unstructured) (bound, created bool, err error) {
	name := seedBindingName(sb.Name)
	claims := seedBindingClaims(sb)
	access := string(seedTenantAccess(sb))
	bindings := client.Resource(apiBindingGVR)
	if existing == nil {
		binding, err := toUnstructured(&apisv1alpha2.APIBinding{
			TypeMeta: metav1.TypeMeta{APIVersion: apisv1alpha2.SchemeGroupVersion.String(), Kind: "APIBinding"},
			ObjectMeta: metav1.ObjectMeta{
				Name:        name,
				Labels:      map[string]string{managementv1alpha1.WorkspaceSeedLabel: seedName},
				Annotations: map[string]string{managementv1alpha1.TenantAccessAnnotation: access},
			},
			Spec: apisv1alpha2.APIBindingSpec{
				Reference: apisv1alpha2.BindingReference{
					Export: &apisv1alpha2.ExportBindingReference{Path: sb.Export.Path, Name: sb.Export.Name},
				},
				PermissionClaims: claims,
			},
		})
		if err != nil {
			return false, false, err
		}
		if _, err := bindings.Create(ctx, binding, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return false, false, fmt.Errorf("creating APIBinding: %w", err)
		}
		// Created now, or by another pass between the list and here.
		return false, true, nil
	}

	if have := bindingExport(existing); have != sb.Export {
		return false, false, fmt.Errorf("APIBinding %s references %s:%s, not %s:%s; it is left alone", name, have.Path, have.Name, sb.Export.Path, sb.Export.Name)
	}
	if owner := existing.GetLabels()[managementv1alpha1.WorkspaceSeedLabel]; owner != seedName {
		if owner == "" {
			return false, false, fmt.Errorf("APIBinding %s exists and was not created by a WorkspaceSeed; it is left alone", name)
		}
		return false, false, fmt.Errorf("APIBinding %s belongs to WorkspaceSeed %q; it is left alone", name, owner)
	}
	if existing.GetDeletionTimestamp() != nil {
		return false, false, nil
	}
	if existing.GetAnnotations()[managementv1alpha1.TenantAccessAnnotation] != access {
		patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{
			managementv1alpha1.TenantAccessAnnotation: access,
		}}})
		if err != nil {
			return false, false, err
		}
		if _, err := bindings.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			return false, false, fmt.Errorf("setting tenant access on APIBinding %s: %w", name, err)
		}
	}
	if err := syncBindingClaims(ctx, client, name, claims); err != nil {
		return false, false, err
	}
	return bindingBound(existing), false, nil
}

func seedTenantAccess(sb *managementv1alpha1.SeedBinding) managementv1alpha1.SeedTenantAccess {
	if sb.TenantAccess == "" {
		return managementv1alpha1.SeedTenantAccessReadWrite
	}
	return sb.TenantAccess
}

// seedBindingClaims turns the seed's claims into the binding's: each
// Accepted, scoped by its selector, or matchAll without one.
func seedBindingClaims(sb *managementv1alpha1.SeedBinding) []apisv1alpha2.AcceptablePermissionClaim {
	out := make([]apisv1alpha2.AcceptablePermissionClaim, 0, len(sb.PermissionClaims))
	for i := range sb.PermissionClaims {
		pc := &sb.PermissionClaims[i]
		selector := apisv1alpha2.PermissionClaimSelector{MatchAll: true}
		if workspaceseeds.Scoped(pc.Selector) {
			selector = apisv1alpha2.PermissionClaimSelector{LabelSelector: *pc.Selector.DeepCopy()}
		}
		out = append(out, apisv1alpha2.AcceptablePermissionClaim{
			ScopedPermissionClaim: apisv1alpha2.ScopedPermissionClaim{
				PermissionClaim: apisv1alpha2.PermissionClaim{
					GroupResource: apisv1alpha2.GroupResource{Group: pc.Group, Resource: pc.Resource},
					Verbs:         append([]string(nil), pc.Verbs...),
					IdentityHash:  pc.IdentityHash,
				},
				Selector: selector,
			},
			State: apisv1alpha2.ClaimAccepted,
		})
	}
	return out
}

// seedObject decodes a seed object's manifest and derives where it goes.
func seedObject(so *managementv1alpha1.SeedObject) (*unstructured.Unstructured, schema.GroupVersionResource, error) {
	obj := &unstructured.Unstructured{}
	if err := json.Unmarshal(so.Manifest.Raw, &obj.Object); err != nil {
		return nil, schema.GroupVersionResource{}, fmt.Errorf("decoding manifest: %w", err)
	}
	if obj.GetAPIVersion() == "" || obj.GetKind() == "" || obj.GetName() == "" {
		return nil, schema.GroupVersionResource{}, fmt.Errorf("manifest needs apiVersion, kind and metadata.name")
	}
	gv, err := schema.ParseGroupVersion(obj.GetAPIVersion())
	if err != nil {
		return nil, schema.GroupVersionResource{}, fmt.Errorf("manifest apiVersion: %w", err)
	}
	return obj, gv.WithResource(so.Resource), nil
}

func firstUnbound(refs []managementv1alpha1.SeedExportReference, bound map[managementv1alpha1.SeedExportReference]bool) *managementv1alpha1.SeedExportReference {
	for i := range refs {
		if !bound[refs[i]] {
			return &refs[i]
		}
	}
	return nil
}

// applySeedObject server-side applies the object with force under the seed
// field manager.
func applySeedObject(ctx context.Context, client dynamic.Interface, gvr schema.GroupVersionResource, obj *unstructured.Unstructured) error {
	data, err := json.Marshal(obj.Object)
	if err != nil {
		return err
	}
	var resource dynamic.ResourceInterface = client.Resource(gvr)
	if namespace := obj.GetNamespace(); namespace != "" {
		resource = client.Resource(gvr).Namespace(namespace)
	}
	force := true
	_, err = resource.Patch(ctx, obj.GetName(), types.ApplyPatchType, data, metav1.PatchOptions{
		FieldManager: managementv1alpha1.WorkspaceSeedFieldManager,
		Force:        &force,
	})
	return err
}

// seedBindingRules is what the members of the team workspace client targets
// may do with the APIs its seeded bindings serve: what each binding's
// tenant-access annotation says, on each resource of its export. Where two
// seeded bindings serve one API group the narrower access holds for the
// group, and an access the hub does not know counts as None: a mistake must
// not widen what members hold.
//
// A verb an export serves on a resource is granted with ReadWrite only.
func (b *Bootstrapper) seedBindingRules(ctx context.Context, client dynamic.Interface) ([]rbacv1.PolicyRule, error) {
	return seedBindingRulesFrom(ctx, client, func(path string) (resourceGetter, error) {
		exportClient, err := dynamic.NewForConfig(configForPath(b.config, path))
		if err != nil {
			return nil, fmt.Errorf("creating export workspace client: %w", err)
		}
		return exportClient.Resource(apiExportGVR), nil
	})
}

// resourceGetter reads the APIExports of one workspace.
type resourceGetter interface {
	Get(ctx context.Context, name string, options metav1.GetOptions, subresources ...string) (*unstructured.Unstructured, error)
}

func seedBindingRulesFrom(ctx context.Context, client dynamic.Interface, exportsAt func(path string) (resourceGetter, error)) ([]rbacv1.PolicyRule, error) {
	bindings, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: managementv1alpha1.WorkspaceSeedLabel})
	if err != nil {
		return nil, fmt.Errorf("listing seeded bindings: %w", err)
	}
	type resource struct{ group, name string }
	var resources []resource
	access := map[string]managementv1alpha1.SeedTenantAccess{}
	for i := range bindings.Items {
		binding := &bindings.Items[i]
		if binding.GetDeletionTimestamp() != nil {
			continue
		}
		ref := bindingExport(binding)
		exports, err := exportsAt(ref.Path)
		if err != nil {
			return nil, err
		}
		export, err := exports.Get(ctx, ref.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			// The service or its APIExport is gone: nothing is served.
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading APIExport %s:%s: %w", ref.Path, ref.Name, err)
		}
		want := managementv1alpha1.SeedTenantAccess(binding.GetAnnotations()[managementv1alpha1.TenantAccessAnnotation])
		exported, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
		for _, r := range exported {
			res, _ := r.(map[string]interface{})
			group, _ := res["group"].(string)
			name, _ := res["name"].(string)
			if name == "" {
				continue
			}
			resources = append(resources, resource{group, name})
			if have, seen := access[group]; !seen || accessRank(want) < accessRank(have) {
				access[group] = want
			}
		}
	}
	var rules []rbacv1.PolicyRule
	for _, r := range resources {
		verb := strings.Contains(r.name, "/")
		switch access[r.group] {
		case managementv1alpha1.SeedTenantAccessReadWrite:
			verbs := []string{"get", "list", "watch", "create", "update", "patch", "delete", "deletecollection", "use"}
			if verb {
				verbs = []string{"*"}
			}
			rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{r.group}, Resources: []string{r.name}, Verbs: verbs})
		case managementv1alpha1.SeedTenantAccessReadOnly:
			if !verb {
				rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{r.group}, Resources: []string{r.name}, Verbs: []string{"get", "list", "watch"}})
			}
		}
	}
	return rules, nil
}

// accessRank orders tenant access from nothing to everything.
func accessRank(a managementv1alpha1.SeedTenantAccess) int {
	switch a {
	case managementv1alpha1.SeedTenantAccessReadWrite:
		return 2
	case managementv1alpha1.SeedTenantAccessReadOnly:
		return 1
	}
	return 0
}
