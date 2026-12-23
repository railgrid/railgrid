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

// Package workspaceseeds holds what the schema of a WorkspaceSeed cannot say:
// the specs the hub refuses to apply to team workspaces. The management
// virtual workspace refuses them when written; the hub checks again before it
// applies a seed, and reports the answer as the seed's Accepted condition.
package workspaceseeds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
)

// forbiddenGroups are the groups no seed object may be of. The hub writes a
// seed's objects with its administrator credential; what a seed may create is
// data of bound APIs and plain configuration, not a workspace's own access
// control or its bindings.
var forbiddenGroups = map[string]bool{
	"rbac.authorization.k8s.io":    true,
	"apis.kcp.io":                  true,
	"tenancy.kcp.io":               true,
	"core.kcp.io":                  true,
	"admissionregistration.k8s.io": true,
	"apiextensions.k8s.io":         true,
}

// AddonLookup reads published core add-ons and their exports when validating
// spec.addons.
type AddonLookup interface {
	CoreAddons() []string
	GetAddon(ctx context.Context, orgUUID, name string) (*extensionsv1alpha1.Addon, error)
	AddonExportExists(ctx context.Context, orgUUID, name, export string) (bool, error)
}

// Validate reports why spec cannot be applied to team workspaces, or nil.
func Validate(spec *managementv1alpha1.WorkspaceSeedSpec) error {
	var errs []error
	if len(spec.Addons) > 0 && !spec.InitialWorkspacesOnly {
		errs = append(errs, fmt.Errorf("addons require initialWorkspacesOnly: true"))
	}
	seenAddons := map[string]bool{}
	for i, name := range spec.Addons {
		at := fmt.Sprintf("addons[%d]", i)
		if problems := validation.IsDNS1123Label(name); len(problems) > 0 {
			errs = append(errs, fmt.Errorf("%s: %q: %s", at, name, problems[0]))
			continue
		}
		if strings.HasPrefix(name, "addon-") {
			errs = append(errs, fmt.Errorf("%s: %q is not a core add-on", at, name))
			continue
		}
		if seenAddons[name] {
			errs = append(errs, fmt.Errorf("%s: duplicate addon %q", at, name))
			continue
		}
		seenAddons[name] = true
	}
	names := map[string]bool{}
	for i := range spec.Bindings {
		b := &spec.Bindings[i]
		at := fmt.Sprintf("bindings[%d]", i)
		if b.Name == "" {
			errs = append(errs, fmt.Errorf("%s: name is required", at))
		}
		if names[b.Name] {
			errs = append(errs, fmt.Errorf("%s: duplicate name %q", at, b.Name))
		}
		names[b.Name] = true
		if b.Export.Path == "" || b.Export.Name == "" {
			errs = append(errs, fmt.Errorf("%s: export needs a path and a name", at))
		}
		switch b.TenantAccess {
		case "", managementv1alpha1.SeedTenantAccessReadWrite, managementv1alpha1.SeedTenantAccessReadOnly, managementv1alpha1.SeedTenantAccessNone:
		default:
			errs = append(errs, fmt.Errorf("%s: unknown tenantAccess %q", at, b.TenantAccess))
		}
		for j := range b.PermissionClaims {
			pc := &b.PermissionClaims[j]
			claimAt := fmt.Sprintf("%s.permissionClaims[%d]", at, j)
			if pc.Resource == "" || len(pc.Verbs) == 0 {
				errs = append(errs, fmt.Errorf("%s: a claim needs a resource and verbs", claimAt))
			}
			if pc.Selector != nil {
				if list := metav1validation.ValidateLabelSelector(pc.Selector, metav1validation.LabelSelectorValidationOptions{}, field.NewPath("selector")); len(list) > 0 {
					errs = append(errs, fmt.Errorf("%s: %w", claimAt, list.ToAggregate()))
				}
			}
			// The rule an add-on's export is held to: nothing gets every
			// Secret or ConfigMap of a team workspace.
			if pc.Group == "" && (pc.Resource == "secrets" || pc.Resource == "configmaps") && !Scoped(pc.Selector) {
				errs = append(errs, fmt.Errorf("%s: a claim on core %s must carry a selector", claimAt, pc.Resource))
			}
		}
	}
	for i := range spec.Objects {
		o := &spec.Objects[i]
		at := fmt.Sprintf("objects[%d]", i)
		if o.Resource == "" {
			errs = append(errs, fmt.Errorf("%s: resource is required", at))
		}
		var manifest struct {
			APIVersion string            `json:"apiVersion"`
			Kind       string            `json:"kind"`
			Metadata   metav1.ObjectMeta `json:"metadata"`
		}
		if err := json.Unmarshal(o.Manifest.Raw, &manifest); err != nil {
			errs = append(errs, fmt.Errorf("%s: manifest: %w", at, err))
			continue
		}
		if manifest.APIVersion == "" || manifest.Kind == "" || manifest.Metadata.Name == "" {
			errs = append(errs, fmt.Errorf("%s: manifest needs apiVersion, kind and metadata.name", at))
			continue
		}
		gv, err := schema.ParseGroupVersion(manifest.APIVersion)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: manifest apiVersion: %w", at, err))
			continue
		}
		if forbiddenGroups[gv.Group] {
			errs = append(errs, fmt.Errorf("%s: objects of group %s cannot be seeded", at, gv.Group))
		}
	}
	return errors.Join(errs...)
}

// ValidateAddons checks spec.addons against the live set of published core
// add-ons: each must be a core add-on with an existing export, and every
// non-optional spec.requires prerequisite must also be listed in spec.addons.
//
// Validation problems are returned as invalid; transient lookup failures are
// returned as err.
func ValidateAddons(ctx context.Context, spec *managementv1alpha1.WorkspaceSeedSpec, lookup AddonLookup) (invalid, err error) {
	_, invalid, err = ResolveAddons(ctx, spec, lookup)
	return invalid, err
}

// ResolveAddons validates spec.addons against lookup and returns the fetched
// core Addon objects keyed by name in a single pass.
//
// Validation problems are returned as invalid; transient lookup failures (or a
// nil lookup when spec.addons is non-empty) are returned as err.
func ResolveAddons(ctx context.Context, spec *managementv1alpha1.WorkspaceSeedSpec, lookup AddonLookup) (addons map[string]*extensionsv1alpha1.Addon, invalid, err error) {
	if len(spec.Addons) == 0 {
		return nil, nil, nil
	}
	if lookup == nil {
		return nil, nil, fmt.Errorf("addon lookup is not configured")
	}
	listed := make(map[string]bool, len(spec.Addons))
	for _, name := range spec.Addons {
		listed[name] = true
	}
	coreList := lookup.CoreAddons()
	core := make(map[string]bool, len(coreList))
	for _, name := range coreList {
		core[name] = true
	}
	addons = make(map[string]*extensionsv1alpha1.Addon, len(spec.Addons))
	var invalidErrs []error
	for i, name := range spec.Addons {
		at := fmt.Sprintf("addons[%d]", i)
		if !core[name] {
			invalidErrs = append(invalidErrs, fmt.Errorf("%s: %q is not a core add-on", at, name))
			continue
		}
		addon, getErr := lookup.GetAddon(ctx, "", name)
		if apierrors.IsNotFound(getErr) || apierrors.IsForbidden(getErr) {
			invalidErrs = append(invalidErrs, fmt.Errorf("%s: core add-on %q is not published", at, name))
			continue
		}
		if getErr != nil {
			return nil, nil, fmt.Errorf("reading core add-on %q: %w", name, getErr)
		}
		if addon.Spec.Export == nil || addon.Spec.Export.Name == "" {
			invalidErrs = append(invalidErrs, fmt.Errorf("%s: core add-on %q has no published export", at, name))
			continue
		}
		exists, existsErr := lookup.AddonExportExists(ctx, "", name, addon.Spec.Export.Name)
		if existsErr != nil {
			return nil, nil, fmt.Errorf("checking export %q of core add-on %q: %w", addon.Spec.Export.Name, name, existsErr)
		}
		if !exists {
			invalidErrs = append(invalidErrs, fmt.Errorf("%s: core add-on %q export %q does not exist", at, name, addon.Spec.Export.Name))
			continue
		}
		seenMissing := map[string]bool{}
		var missing []string
		for _, req := range addon.Spec.Requires {
			if !req.Optional && !listed[req.Name] && !seenMissing[req.Name] {
				seenMissing[req.Name] = true
				missing = append(missing, req.Name)
			}
		}
		sort.Strings(missing)
		if len(missing) == 1 {
			invalidErrs = append(invalidErrs, fmt.Errorf("%s: add-on %q requires %s; list it in spec.addons", at, name, missing[0]))
		} else if len(missing) > 1 {
			invalidErrs = append(invalidErrs, fmt.Errorf("%s: add-on %q requires %s; list them in spec.addons", at, name, strings.Join(missing, ", ")))
		}
		addons[name] = addon
	}
	if len(invalidErrs) > 0 {
		return nil, errors.Join(invalidErrs...), nil
	}
	return addons, nil, nil
}

// Scoped reports whether selector narrows a claim to some objects.
func Scoped(selector *metav1.LabelSelector) bool {
	return selector != nil && (len(selector.MatchLabels) > 0 || len(selector.MatchExpressions) > 0)
}

// ObjectKey identifies an object a seed declares, whatever version it is
// written in: two versions of one kind name the same object.
type ObjectKey struct {
	Group, Resource, Namespace, Name string
}

// Declared is what spec declares: the names of its bindings (as in the spec,
// without the "seed-" prefix) and its objects. spec.addons is intentionally
// excluded: multiple starter seeds may legitimately share core add-on
// prerequisites (e.g. "ai"), and add-on bindings are tenant-owned rather than
// seed-labelled. An object that does not decode declares nothing; such a spec
// is invalid.
func Declared(spec *managementv1alpha1.WorkspaceSeedSpec) (bindings map[string]bool, objects map[ObjectKey]bool) {
	bindings, objects = map[string]bool{}, map[ObjectKey]bool{}
	for i := range spec.Bindings {
		bindings[spec.Bindings[i].Name] = true
	}
	for i := range spec.Objects {
		o := &spec.Objects[i]
		var manifest struct {
			APIVersion string            `json:"apiVersion"`
			Metadata   metav1.ObjectMeta `json:"metadata"`
		}
		if json.Unmarshal(o.Manifest.Raw, &manifest) != nil || manifest.Metadata.Name == "" {
			continue
		}
		gv, err := schema.ParseGroupVersion(manifest.APIVersion)
		if err != nil {
			continue
		}
		objects[ObjectKey{Group: gv.Group, Resource: o.Resource, Namespace: manifest.Metadata.Namespace, Name: manifest.Metadata.Name}] = true
	}
	return bindings, objects
}

// Conflict reports the bindings and objects spec declares that another seed
// already does, by that seed's name, or nil. Two seeds never share one: the
// label on what a seed made names one seed, and removing it from the one
// would delete it for the other.
func Conflict(spec *managementv1alpha1.WorkspaceSeedSpec, others map[string]*managementv1alpha1.WorkspaceSeedSpec) error {
	bindings, objects := Declared(spec)
	var errs []error
	for name, other := range others {
		theirBindings, theirObjects := Declared(other)
		for b := range bindings {
			if theirBindings[b] {
				errs = append(errs, fmt.Errorf("binding %q is declared by WorkspaceSeed %s too", b, name))
			}
		}
		for o := range objects {
			if theirObjects[o] {
				errs = append(errs, fmt.Errorf("object %s %s/%s is declared by WorkspaceSeed %s too", o.Resource, o.Namespace, o.Name, name))
			}
		}
	}
	return errors.Join(errs...)
}
