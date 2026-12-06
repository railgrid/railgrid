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
	"encoding/json"
	"errors"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"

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

// Validate reports why spec cannot be applied to team workspaces, or nil.
func Validate(spec *managementv1alpha1.WorkspaceSeedSpec) error {
	var errs []error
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
// without the "seed-" prefix) and its objects. An object that does not
// decode declares nothing; such a spec is invalid.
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
