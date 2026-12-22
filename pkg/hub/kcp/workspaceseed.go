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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	k8scache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/workspaceseeds"
)

// A WorkspaceSeed (apis/management) is what every team workspace gets without
// anyone binding it. The hub applies the accepted seeds when it reconciles a
// workspace (ReconcileWorkspace, run by pkg/hub/controllers/addonroles on
// every change to the workspace's APIBindings and to any seed), and on the
// way prunes what a seed no longer declares: a binding or object taken out
// of its spec, and everything of a seed that is being deleted.
// What a seed created carries WorkspaceSeedLabel, which is how it is found
// again; the resources its objects are of are recorded on the seed
// (status.resources) before any is applied, which is where they are looked
// for. A seed being deleted is held by its finalizer until PruneWorkspaceSeed
// has run in every workspace (pkg/hub/controllers/management).

var workspaceSeedGVR = managementv1alpha1.SchemeGroupVersion.WithResource("workspaceseeds")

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

// getWorkspaceSeed reads one WorkspaceSeed as it is now.
func (b *Bootstrapper) getWorkspaceSeed(ctx context.Context, name string) (*managementv1alpha1.WorkspaceSeed, error) {
	client, err := dynamic.NewForConfig(b.ManagementConfig())
	if err != nil {
		return nil, fmt.Errorf("creating management client: %w", err)
	}
	object, err := client.Resource(workspaceSeedGVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	var seed managementv1alpha1.WorkspaceSeed
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &seed); err != nil {
		return nil, fmt.Errorf("decoding WorkspaceSeed %s: %w", name, err)
	}
	return &seed, nil
}

// seedReady reports whether seed may be applied on its own terms: it is not
// being deleted, its Accepted condition is not False, its spec is valid, and
// the seed controller has recorded this generation (status.observedGeneration,
// and status.resources for continuous seeds), which is what makes everything
// a continuous seed applies findable again.
func seedReady(seed *managementv1alpha1.WorkspaceSeed) bool {
	if seed.DeletionTimestamp != nil || seed.Status.ObservedGeneration != seed.Generation {
		return false
	}
	if accepted := meta.FindStatusCondition(seed.Status.Conditions, managementv1alpha1.ConditionAccepted); accepted != nil && accepted.Status == metav1.ConditionFalse {
		return false
	}
	return workspaceseeds.Validate(&seed.Spec) == nil
}

// applyingSeeds names the seeds the hub applies, and prunes what their specs
// no longer declare: the ready ones, oldest first, each unless it declares a
// binding or an object an older applying seed already does
// (workspaceseeds.Conflict). The management API refuses such a seed when it
// is written; this holds when one gets in another way.
func applyingSeeds(seeds []managementv1alpha1.WorkspaceSeed) map[string]bool {
	ordered := make([]*managementv1alpha1.WorkspaceSeed, 0, len(seeds))
	for i := range seeds {
		if seedReady(&seeds[i]) {
			ordered = append(ordered, &seeds[i])
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return a.CreationTimestamp.Before(&b.CreationTimestamp)
		}
		return a.Name < b.Name
	})
	out := map[string]bool{}
	taken := map[string]*managementv1alpha1.WorkspaceSeedSpec{}
	for _, seed := range ordered {
		if workspaceseeds.Conflict(&seed.Spec, taken) != nil {
			continue
		}
		out[seed.Name] = true
		taken[seed.Name] = &seed.Spec
	}
	return out
}

// SeedResources is the resources the seed's objects are of, now and before:
// recorded, the ones of spec, and sorted. An object that does not decode
// names none; the seed is invalid then and applies nothing.
func SeedResources(recorded []managementv1alpha1.SeedResource, spec *managementv1alpha1.WorkspaceSeedSpec) []managementv1alpha1.SeedResource {
	seen := map[managementv1alpha1.SeedResource]bool{}
	out := make([]managementv1alpha1.SeedResource, 0, len(recorded)+len(spec.Objects))
	add := func(r managementv1alpha1.SeedResource) {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	for _, r := range recorded {
		add(r)
	}
	for i := range spec.Objects {
		if _, gvr, err := seedObject(&spec.Objects[i]); err == nil {
			add(managementv1alpha1.SeedResource{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Group != b.Group {
			return a.Group < b.Group
		}
		if a.Resource != b.Resource {
			return a.Resource < b.Resource
		}
		return a.Version < b.Version
	})
	return out
}

// seedLookup reads one seed as it is now, NotFound when it is gone.
type seedLookup func(ctx context.Context, name string) (*managementv1alpha1.WorkspaceSeed, error)

// resolvedSeedAddon is one core add-on resolved to its standard APIBinding.
type resolvedSeedAddon struct {
	name    string
	export  string
	binding *unstructured.Unstructured
}

// seedAddonResolver resolves and topologically orders spec.addons into real
// add-on APIBindings.
type seedAddonResolver func(ctx context.Context, spec *managementv1alpha1.WorkspaceSeedSpec) ([]resolvedSeedAddon, error)

// initialEligibility reports whether the target workspace is the initial/default
// workspace of an organization created at or after after.
type initialEligibility func(ctx context.Context, after time.Time) (bool, error)

type ineligibleSeedKey struct {
	org, ws string
	cutoff  int64
}

func initialSeedMarker(seedName string) string {
	sum := sha256.Sum256([]byte(seedName))
	return fmt.Sprintf("%s%x", managementv1alpha1.InitialSeedCompleteAnnotationPrefix, sum[:10])
}

func initialWorkspaceEligibility(org *unstructured.Unstructured, wsUUID string, after time.Time) (eligible, settled bool, err error) {
	if org.GetCreationTimestamp().Time.Before(after) {
		return false, true, nil
	}
	if org.GetDeletionTimestamp() != nil {
		return false, false, nil
	}
	initial, _, err := unstructured.NestedString(org.Object, "status", "defaultWorkspace")
	if err != nil || initial == "" {
		return false, false, err
	}
	return initial == wsUUID, true, nil
}

func (b *Bootstrapper) initialWorkspaceEligible(ctx context.Context, orgUUID, wsUUID string, after time.Time) (bool, error) {
	if after.IsZero() {
		return false, nil
	}
	b.ineligibleSeedsOnce.Do(func() {
		b.ineligibleSeeds = k8scache.NewLRUExpireCache(16384)
	})
	key := ineligibleSeedKey{org: orgUUID, ws: wsUUID, cutoff: after.UnixNano()}
	if _, found := b.ineligibleSeeds.Get(key); found {
		return false, nil
	}
	tenants, err := dynamic.NewForConfig(b.UsersConfig())
	if err != nil {
		return false, fmt.Errorf("creating tenants client: %w", err)
	}
	orgGVR := tenancyv1alpha1.SchemeGroupVersion.WithResource("organizations")
	org, err := tenants.Resource(orgGVR).Get(ctx, orgUUID, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading Organization %s: %w", orgUUID, err)
	}
	eligible, settled, err := initialWorkspaceEligibility(org, wsUUID, after)
	if err == nil && settled && !eligible {
		b.ineligibleSeeds.Add(key, true, 30*time.Minute)
	}
	return eligible, err
}

func (b *Bootstrapper) resolveSeedAddons(ctx context.Context, spec *managementv1alpha1.WorkspaceSeedSpec) ([]resolvedSeedAddon, error) {
	if len(spec.Addons) == 0 {
		return nil, nil
	}
	addonsByName, invalid, err := workspaceseeds.ResolveAddons(ctx, spec, b)
	if err != nil {
		return nil, err
	}
	if invalid != nil {
		return nil, invalid
	}
	listed := make(map[string]bool, len(spec.Addons))
	for _, name := range spec.Addons {
		listed[name] = true
	}
	ordered := orderSeedAddons(spec.Addons, addonsByName, listed)
	out := make([]resolvedSeedAddon, 0, len(ordered))
	for _, name := range ordered {
		export := addonsByName[name].Spec.Export.Name
		binding, err := b.addonBinding(ctx, "", name, export)
		if err != nil {
			return nil, fmt.Errorf("building binding for core add-on %q: %w", name, err)
		}
		out = append(out, resolvedSeedAddon{name: name, export: export, binding: binding})
	}
	return out, nil
}

// orderSeedAddons sorts add-ons topologically so non-optional prerequisites
// are bound before their dependents. Cycles fall back to listed order.
func orderSeedAddons(names []string, byName map[string]*extensionsv1alpha1.Addon, listed map[string]bool) []string {
	state := make(map[string]int, len(names)) // 0=unvisited, 1=visiting, 2=done
	out := make([]string, 0, len(names))
	var visit func(name string)
	visit = func(name string) {
		if state[name] != 0 {
			return
		}
		state[name] = 1
		if addon := byName[name]; addon != nil {
			for _, req := range addon.Spec.Requires {
				if !req.Optional && listed[req.Name] {
					visit(req.Name)
				}
			}
		}
		state[name] = 2
		out = append(out, name)
	}
	for _, name := range names {
		visit(name)
	}
	return out
}

// syncWorkspaceSeeds brings the team workspace client targets to seeds, all
// of them as listed: what no applying seed declares is pruned first, then
// the applying seeds are applied, without waiting for a binding kcp has not
// bound yet (the binding's own change brings the workspace back). What is
// still missing is in the returned error, as is every failure.
//
// Each seed is read again just before it is applied (current), and skipped
// unless it still applies at the generation listed: a seed deleted since the
// list is not applied after its finalizer's pass has been through this
// workspace. What remains is the moment between that read and the apply.
func syncWorkspaceSeeds(ctx context.Context, client dynamic.Interface, seeds []managementv1alpha1.WorkspaceSeed, current seedLookup, eligible initialEligibility, resolveAddons seedAddonResolver) error {
	errs := []error{pruneWorkspaceSeeds(ctx, client, seeds)}
	applying := applyingSeeds(seeds)
	// Collect exports declared by applying continuous seeds so starter seeds
	// whose objects gate on them via whenBound wait instead of completing early.
	pendingSeedExports := map[managementv1alpha1.SeedExportReference]bool{}
	for i := range seeds {
		if !applying[seeds[i].Name] || seeds[i].Spec.InitialWorkspacesOnly {
			continue
		}
		for j := range seeds[i].Spec.Bindings {
			pendingSeedExports[seeds[i].Spec.Bindings[j].Export] = true
		}
	}
	// Apply continuous seeds first, then starter seeds.
	for _, starterPass := range []bool{false, true} {
		for i := range seeds {
			if !applying[seeds[i].Name] || seeds[i].Spec.InitialWorkspacesOnly != starterPass {
				continue
			}
			now, err := current(ctx, seeds[i].Name)
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("seed %s: %w", seeds[i].Name, err))
				continue
			}
			if !seedReady(now) || now.Generation != seeds[i].Generation {
				// Changed or going since the list: its own event comes back.
				continue
			}
			if starterPass {
				err = syncInitialWorkspaceSeed(ctx, client, &seeds[i], eligible, resolveAddons, pendingSeedExports)
			} else {
				err = seedWorkspaceWith(ctx, client, &seeds[i], 0)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("seed %s: %w", seeds[i].Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

func syncInitialWorkspaceSeed(ctx context.Context, client dynamic.Interface, seed *managementv1alpha1.WorkspaceSeed, eligible initialEligibility, resolveAddons seedAddonResolver, pendingSeedExports map[managementv1alpha1.SeedExportReference]bool) error {
	if eligible == nil {
		return nil
	}
	bindings := client.Resource(apiBindingGVR)
	list, err := bindings.List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing APIBindings: %w", err)
	}
	var hubBinding *unstructured.Unstructured
	for i := range list.Items {
		item := &list.Items[i]
		if item.GetDeletionTimestamp() != nil {
			continue
		}
		if ref := bindingExport(item); ref.Path == systemControllersPath && ref.Name == HubExportName {
			hubBinding = item
			break
		}
	}
	if hubBinding == nil {
		return fmt.Errorf("not there yet: hub APIBinding %s is not present", HubExportName)
	}
	marker := initialSeedMarker(seed.Name)
	if hubBinding.GetAnnotations()[marker] == "true" {
		return nil
	}
	ok, err := eligible(ctx, seed.CreationTimestamp.Time)
	if err != nil || !ok {
		return err
	}
	var addons []resolvedSeedAddon
	if len(seed.Spec.Addons) > 0 && resolveAddons != nil {
		addons, err = resolveAddons(ctx, &seed.Spec)
		if err != nil {
			return err
		}
	}
	result, err := reconcileWorkspaceSeed(ctx, client, seed.Name, &seed.Spec, true, addons, pendingSeedExports)
	if err != nil {
		return err
	}
	if result.unbound > 0 || result.binding > 0 {
		return fmt.Errorf("not there yet: %s", strings.Join(result.waiting, "; "))
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{marker: "true"}}})
	if err != nil {
		return err
	}
	_, err = bindings.Patch(ctx, hubBinding.GetName(), types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}

// pruneWorkspaceSeeds removes from the workspace client targets what the
// seeds no longer declare: every object and binding of a seed that is being
// deleted, and what an applying seed took out of its spec, unless another
// seed that applies or is held declares it. A seed that is held (invalid, in
// conflict, or not recorded for its generation yet) removes nothing: a
// mistake in a spec deletes no tenant data.
//
// A binding whose seed is not in the list at all is left: every seed carries
// a finalizer that prunes it before it goes, so absence says more about the
// list (a management workspace restored empty, say) than about the seed.
func pruneWorkspaceSeeds(ctx context.Context, client dynamic.Interface, seeds []managementv1alpha1.WorkspaceSeed) error {
	applying := applyingSeeds(seeds)
	// What a seed that is not going declares is kept, whoever's label it
	// carries.
	keepBindings := map[string]bool{}
	keepObjects := map[workspaceseeds.ObjectKey]bool{}
	byName := make(map[string]*managementv1alpha1.WorkspaceSeed, len(seeds))
	for i := range seeds {
		seed := &seeds[i]
		byName[seed.Name] = seed
		if seed.DeletionTimestamp != nil || seed.Spec.InitialWorkspacesOnly {
			continue
		}
		bindings, objects := workspaceseeds.Declared(&seed.Spec)
		for name := range bindings {
			keepBindings[seedBindingName(name)] = true
		}
		for key := range objects {
			keepObjects[key] = true
		}
	}
	var errs []error
	for i := range seeds {
		seed := &seeds[i]
		if seed.Spec.InitialWorkspacesOnly {
			continue
		}
		if seed.DeletionTimestamp != nil || applying[seed.Name] {
			errs = append(errs, pruneSeedObjects(ctx, client, seed, keepObjects))
		}
	}
	bindings, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: managementv1alpha1.WorkspaceSeedLabel})
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("listing seeded bindings: %w", err))...)
	}
	for i := range bindings.Items {
		binding := &bindings.Items[i]
		seed, ok := byName[binding.GetLabels()[managementv1alpha1.WorkspaceSeedLabel]]
		if !ok || seed.Spec.InitialWorkspacesOnly || binding.GetDeletionTimestamp() != nil || keepBindings[binding.GetName()] {
			continue
		}
		if seed.DeletionTimestamp != nil || applying[seed.Name] {
			errs = append(errs, deleteSeeded(ctx, client.Resource(apiBindingGVR), binding))
		}
	}
	return errors.Join(errs...)
}

// pruneSeed removes everything seed created from the workspace client
// targets: its objects, then its bindings. Starter seeds never prune.
func pruneSeed(ctx context.Context, client dynamic.Interface, seed *managementv1alpha1.WorkspaceSeed) error {
	if seed.Spec.InitialWorkspacesOnly {
		return nil
	}
	if err := pruneSeedObjects(ctx, client, seed, nil); err != nil {
		return err
	}
	bindings, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{
		LabelSelector: managementv1alpha1.WorkspaceSeedLabel + "=" + seed.Name,
	})
	if err != nil {
		return fmt.Errorf("listing the bindings of seed %s: %w", seed.Name, err)
	}
	var errs []error
	for i := range bindings.Items {
		if bindings.Items[i].GetDeletionTimestamp() == nil {
			errs = append(errs, deleteSeeded(ctx, client.Resource(apiBindingGVR), &bindings.Items[i]))
		}
	}
	return errors.Join(errs...)
}

// pruneSeedObjects deletes the objects labelled with seed, of the resources
// it recorded, that keep does not name; all of them when keep is nil. Keys
// carry no version: an object written in another version of its kind is the
// same object. A resource the workspace does not serve (the binding that
// served it is gone) holds nothing to delete.
func pruneSeedObjects(ctx context.Context, client dynamic.Interface, seed *managementv1alpha1.WorkspaceSeed, keep map[workspaceseeds.ObjectKey]bool) error {
	var errs []error
	for _, r := range seed.Status.Resources {
		gvr := schema.GroupVersionResource{Group: r.Group, Version: r.Version, Resource: r.Resource}
		list, err := client.Resource(gvr).List(ctx, metav1.ListOptions{
			LabelSelector: managementv1alpha1.WorkspaceSeedLabel + "=" + seed.Name,
		})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("listing the %s of seed %s: %w", gvr.Resource, seed.Name, err))
			continue
		}
		for i := range list.Items {
			item := &list.Items[i]
			key := workspaceseeds.ObjectKey{Group: gvr.Group, Resource: gvr.Resource, Namespace: item.GetNamespace(), Name: item.GetName()}
			if keep[key] || item.GetDeletionTimestamp() != nil {
				continue
			}
			var resource dynamic.ResourceInterface = client.Resource(gvr)
			if item.GetNamespace() != "" {
				resource = client.Resource(gvr).Namespace(item.GetNamespace())
			}
			errs = append(errs, deleteSeeded(ctx, resource, item))
		}
	}
	return errors.Join(errs...)
}

// deleteSeeded deletes what a seed created, the very object that was listed.
func deleteSeeded(ctx context.Context, resource dynamic.ResourceInterface, object *unstructured.Unstructured) error {
	uid := object.GetUID()
	options := metav1.DeleteOptions{}
	if uid != "" {
		options.Preconditions = &metav1.Preconditions{UID: &uid}
	}
	if err := resource.Delete(ctx, object.GetName(), options); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		return fmt.Errorf("deleting %s %s: %w", object.GetKind(), object.GetName(), err)
	}
	return nil
}

func seedWorkspaceWith(ctx context.Context, client dynamic.Interface, seed *managementv1alpha1.WorkspaceSeed, boundWait time.Duration) error {
	result, err := reconcileWorkspaceSeed(ctx, client, seed.Name, &seed.Spec, false, nil, nil)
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
			result, err = reconcileWorkspaceSeed(ctx, client, seed.Name, &seed.Spec, false, nil, nil)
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

func reconcileWorkspaceSeed(ctx context.Context, client dynamic.Interface, seedName string, spec *managementv1alpha1.WorkspaceSeedSpec, initialOnly bool, addons []resolvedSeedAddon, pendingSeedExports map[managementv1alpha1.SeedExportReference]bool) (seedResult, error) {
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
	for i := range addons {
		addon := addons[i]
		bound, created, err := ensureSeededAddon(ctx, client, addon, byName[addon.name])
		if created {
			result.created++
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("addon %q: %w", addon.name, err))
			ownBound = false
			continue
		}
		if !bound {
			ownBound = false
			result.unbound++
			result.waiting = append(result.waiting, fmt.Sprintf("APIBinding %s is not Bound", addon.name))
		}
	}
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
		if !initialOnly {
			labels := obj.GetLabels()
			if labels == nil {
				labels = map[string]string{}
			}
			// What finds the object again, to remove it with the seed.
			labels[managementv1alpha1.WorkspaceSeedLabel] = seedName
			obj.SetLabels(labels)
		}
		label := fmt.Sprintf("%s %s", gvr.Resource, obj.GetName())
		if !ownBound {
			result.waiting = append(result.waiting, label+" waits for the seed's bindings")
			continue
		}
		if missing := firstUnbound(so.WhenBound, boundExports); missing != nil {
			if bindingExports[*missing] || pendingSeedExports[*missing] {
				result.binding++
				result.waiting = append(result.waiting, fmt.Sprintf("%s waits for the binding of %s:%s to be Bound", label, missing.Path, missing.Name))
				continue
			}
			// Nobody is asked to come back for this: binding the add-on does.
			klog.FromContext(ctx).V(4).Info("Seed object held back", "seed", seedName, "object", label, "export", missing.Path+":"+missing.Name)
			continue
		}
		if initialOnly {
			err = createSeedObject(ctx, client, gvr, obj)
		} else {
			err = applySeedObject(ctx, client, gvr, obj)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("applying %s: %w", label, err))
		}
	}
	return result, errors.Join(errs...)
}

func ensureSeededAddon(ctx context.Context, client dynamic.Interface, addon resolvedSeedAddon, existing *unstructured.Unstructured) (bound, created bool, err error) {
	if existing == nil {
		created, err = createAddonBinding(ctx, client, addon.binding.DeepCopy())
		return false, created, err
	}
	if existing.GetDeletionTimestamp() != nil {
		return false, false, nil
	}
	if existing.GetLabels()[extensionsv1alpha1.AddonLabel] != addon.name || bindingExport(existing).Path != addonPath("", addon.name) {
		return false, false, fmt.Errorf("APIBinding %s exists and does not belong to core add-on %q; it is left alone", addon.name, addon.name)
	}
	return bindingBound(existing), false, nil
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

// createSeedObject creates obj once, ignoring AlreadyExists so existing
// tenant objects are preserved.
func createSeedObject(ctx context.Context, client dynamic.Interface, gvr schema.GroupVersionResource, obj *unstructured.Unstructured) error {
	var resource dynamic.ResourceInterface = client.Resource(gvr)
	if namespace := obj.GetNamespace(); namespace != "" {
		resource = client.Resource(gvr).Namespace(namespace)
	}
	_, err := resource.Create(ctx, obj, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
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
