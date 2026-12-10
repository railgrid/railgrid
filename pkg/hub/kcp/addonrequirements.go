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
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// The add-ons an add-on requires are bound in its own workspace by the hub.
//
// An add-on's claims on another add-on's kinds name that add-on's APIExport
// by its identity, which kcp records on a binding of the export: binding it
// in the add-on's workspace is how the add-on's init learns it. kcp lets only
// whoever may `bind` an export bind it, and nobody of an organization may
// bind a core add-on's export, nor reach its workspace to read which export
// its Addon names: a team workspace binds one because the hub does it. So the
// hub does it here too, for what the Addon requires (spec.requires), in every
// add-on workspace, an organization's or a core one: a published core
// add-on, or a published add-on of the same organization. The binding accepts
// none of the required add-on's claims and serves nothing to anyone but the
// add-on's authors; what the add-on may do with the required add-on's API in
// a team workspace is that workspace's binding of each and syncAddonUses.
//
// The hub is the one writer of these bindings. It brings them to the Addon
// whenever the Addon changes (pkg/hub/controllers/addonrequirements) and
// whenever a binding in the add-on's workspace does (ReconcileWorkspace), so
// one deleted by hand comes back.

// ReconcileAddonRequirements brings the bindings of the required add-ons in
// the add-on workspace of logical cluster cluster to its Addon's
// spec.requires. A workspace that is gone, or that is no add-on's, is left
// alone.
func (b *Bootstrapper) ReconcileAddonRequirements(ctx context.Context, cluster string) error {
	if cluster == "" {
		return fmt.Errorf("ReconcileAddonRequirements: cluster is required")
	}
	client, err := dynamic.NewForConfig(configForPath(b.config, cluster))
	if err != nil {
		return fmt.Errorf("creating cluster client for %s: %w", cluster, err)
	}
	path, gone, err := resolveClusterPath(ctx, client, cluster)
	if err != nil || gone {
		return err
	}
	return b.syncAddonRequirements(ctx, client, path)
}

// addonWorkspaceOf says which add-on's workspace path is: the organization
// ("" for a core add-on) and the add-on's name.
func addonWorkspaceOf(path string) (orgUUID, name string, ok bool) {
	if name, found := strings.CutPrefix(path, systemAddonsPath+":"); found && name != "" && !strings.Contains(name, ":") {
		return "", name, true
	}
	if orgUUID, name, ok = splitWorkspacePath(path); ok && IsAddonWorkspace(name) {
		return orgUUID, name, true
	}
	return "", "", false
}

// syncAddonRequirements is ReconcileAddonRequirements for the workspace at
// path, which client addresses.
func (b *Bootstrapper) syncAddonRequirements(ctx context.Context, client dynamic.Interface, path string) error {
	orgUUID, name, ok := addonWorkspaceOf(path)
	if !ok {
		return nil
	}
	addons, err := b.extensions(path)
	if err != nil {
		return err
	}
	addon, err := addons.Addons().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		addon = &extensionsv1alpha1.Addon{}
	} else if err != nil {
		return fmt.Errorf("reading Addon %s: %w", name, err)
	}
	var errs []error
	required := map[string]bool{}
	for _, requirement := range addon.Spec.Requires {
		required[requirement.Name] = true
		if err := b.ensureRequirementBinding(ctx, client, orgUUID, addon, requirement.Name); err != nil {
			if requirement.Optional && errors.Is(err, errOptionalRequirementUnavailable) {
				continue
			}
			errs = append(errs, fmt.Errorf("add-on %s requires %s: %w", name, requirement.Name, err))
		}
	}
	bindings, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: extensionsv1alpha1.RequiredAddonLabel})
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("listing the bindings of required add-ons in %s: %w", path, err))...)
	}
	for i := range bindings.Items {
		binding := &bindings.Items[i]
		if required[binding.GetLabels()[extensionsv1alpha1.RequiredAddonLabel]] || binding.GetDeletionTimestamp() != nil {
			continue
		}
		if err := client.Resource(apiBindingGVR).Delete(ctx, binding.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("deleting APIBinding %s of an add-on no longer required: %w", binding.GetName(), err))
		}
	}
	return errors.Join(errs...)
}

// errOptionalRequirementUnavailable marks a required add-on that does not exist
// on the platform or has not published its APIExport yet. Optional
// requirements tolerate this without failing the workspace sync.
var errOptionalRequirementUnavailable = errors.New("optional requirement unavailable")

// ensureRequirementBinding binds, in the workspace of addon (of organization
// orgUUID, "" for a core one) which client addresses, the export of the
// add-on it requires, required: an APIBinding named after it, labelled
// RequiredAddonLabel, owned by addon, accepting no claim.
func (b *Bootstrapper) ensureRequirementBinding(ctx context.Context, client dynamic.Interface, orgUUID string, addon *extensionsv1alpha1.Addon, required string) error {
	switch {
	case required == addon.Name:
		return fmt.Errorf("an add-on cannot require itself")
	case IsAddonWorkspace(required) && orgUUID == "":
		return fmt.Errorf("a core add-on can require only core add-ons")
	case !IsAddonWorkspace(required) && !slices.Contains(b.coreAddons, required):
		return fmt.Errorf("there is no core add-on %s: %w", required, errOptionalRequirementUnavailable)
	}
	path := addonPath(orgUUID, required)
	other, err := b.GetAddon(ctx, orgUUID, required)
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return fmt.Errorf("there is no add-on %s: %w", required, errOptionalRequirementUnavailable)
	}
	if err != nil {
		return err
	}
	if other.Spec.Export == nil || other.Spec.Export.Name == "" {
		return fmt.Errorf("%s is not published yet: %w", required, errOptionalRequirementUnavailable)
	}
	return bindRequirement(ctx, client, addon, required, path, other.Spec.Export.Name)
}

// bindRequirement brings the APIBinding required, in the workspace of addon
// which client addresses, to the export of that name at path.
func bindRequirement(ctx context.Context, client dynamic.Interface, addon *extensionsv1alpha1.Addon, required, path, export string) error {
	labels := map[string]string{extensionsv1alpha1.RequiredAddonLabel: required, managedByLabel: "hub"}
	owner := metav1.OwnerReference{
		APIVersion: extensionsv1alpha1.SchemeGroupVersion.String(), Kind: "Addon", Name: addon.Name, UID: addon.UID,
	}

	bindings := client.Resource(apiBindingGVR)
	current, err := bindings.Get(ctx, required, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		desired := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": apiBindingGVR.GroupVersion().String(),
			"kind":       "APIBinding",
			"metadata":   map[string]any{"name": required},
			"spec": map[string]any{
				"reference": map[string]any{"export": map[string]any{"path": path, "name": export}},
			},
		}}
		desired.SetLabels(labels)
		if addon.UID != "" {
			desired.SetOwnerReferences([]metav1.OwnerReference{owner})
		}
		if _, err := bindings.Create(ctx, desired, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("binding APIExport %s of %s: %w", export, path, err)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if current.GetDeletionTimestamp() != nil {
		return apierrors.NewConflict(apiBindingGVR.GroupResource(), required, fmt.Errorf("its binding is still being removed"))
	}
	refPath, _, _ := unstructured.NestedString(current.Object, "spec", "reference", "export", "path")
	refName, _, _ := unstructured.NestedString(current.Object, "spec", "reference", "export", "name")
	if refPath != path || refName != export {
		if current.GetLabels()[extensionsv1alpha1.RequiredAddonLabel] != required {
			return fmt.Errorf("an APIBinding %s of another export is in the way", required)
		}
		// A reference cannot change: the binding goes, and its deletion
		// brings the next reconcile, which binds the export the Addon names
		// now.
		uid := current.GetUID()
		if err := bindings.Delete(ctx, required, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		return apierrors.NewConflict(apiBindingGVR.GroupResource(), required, fmt.Errorf("%s now publishes %s; the binding is made again", required, export))
	}
	// One there already, made by an earlier init or before the hub labelled
	// them, is taken as it is, labelled and owned.
	changed := false
	have := current.GetLabels()
	if have == nil {
		have = map[string]string{}
	}
	for k, v := range labels {
		if have[k] != v {
			have[k], changed = v, true
		}
	}
	owners := current.GetOwnerReferences()
	if addon.UID != "" && !slices.ContainsFunc(owners, func(ref metav1.OwnerReference) bool { return ref.UID == addon.UID }) {
		owners, changed = append(owners, owner), true
	}
	if !changed {
		return nil
	}
	current.SetLabels(have)
	current.SetOwnerReferences(owners)
	if _, err := bindings.Update(ctx, current, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("labelling APIBinding %s: %w", required, err)
	}
	return nil
}
