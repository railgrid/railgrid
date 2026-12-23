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

package workspaceseeds

import (
	"context"
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
)

func validSpec() managementv1alpha1.WorkspaceSeedSpec {
	return managementv1alpha1.WorkspaceSeedSpec{
		Bindings: []managementv1alpha1.SeedBinding{{
			Name:   "switchboard",
			Export: managementv1alpha1.SeedExportReference{Path: "root:railgrid:system:services:switchboard", Name: "switchboard.railgrid.ai"},
			PermissionClaims: []managementv1alpha1.SeedPermissionClaim{{
				Resource: "secrets",
				Verbs:    []string{"get"},
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"switchboard.railgrid.ai/request": "free"}},
			}},
		}},
		Objects: []managementv1alpha1.SeedObject{{
			Resource: "requests",
			Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"switchboard.railgrid.ai/v1alpha1","kind":"Request","metadata":{"name":"free"}}`)},
		}},
	}
}

func TestValidate(t *testing.T) {
	if err := Validate(new(validSpec())); err != nil {
		t.Fatalf("a valid spec: %v", err)
	}
	manifest := func(raw string) func(*managementv1alpha1.WorkspaceSeedSpec) {
		return func(s *managementv1alpha1.WorkspaceSeedSpec) { s.Objects[0].Manifest.Raw = []byte(raw) }
	}
	for name, tc := range map[string]struct {
		change func(*managementv1alpha1.WorkspaceSeedSpec)
		want   string
	}{
		"duplicate binding":     {func(s *managementv1alpha1.WorkspaceSeedSpec) { s.Bindings = append(s.Bindings, s.Bindings[0]) }, "duplicate name"},
		"unknown tenant access": {func(s *managementv1alpha1.WorkspaceSeedSpec) { s.Bindings[0].TenantAccess = "Everything" }, "unknown tenantAccess"},
		"no export":             {func(s *managementv1alpha1.WorkspaceSeedSpec) { s.Bindings[0].Export.Name = "" }, "export needs"},
		"every secret":          {func(s *managementv1alpha1.WorkspaceSeedSpec) { s.Bindings[0].PermissionClaims[0].Selector = nil }, "must carry a selector"},
		"an empty selector": {func(s *managementv1alpha1.WorkspaceSeedSpec) {
			s.Bindings[0].PermissionClaims[0].Selector = &metav1.LabelSelector{}
		}, "must carry a selector"},
		"every configmap": {func(s *managementv1alpha1.WorkspaceSeedSpec) {
			s.Bindings[0].PermissionClaims[0] = managementv1alpha1.SeedPermissionClaim{Resource: "configmaps", Verbs: []string{"get"}}
		}, "must carry a selector"},
		"a bad selector": {func(s *managementv1alpha1.WorkspaceSeedSpec) {
			s.Bindings[0].PermissionClaims[0].Selector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "a", Operator: "Sometimes"}}}
		}, "selector"},
		"no kind":           {manifest(`{"apiVersion":"v1","metadata":{"name":"x"}}`), "needs apiVersion, kind"},
		"no name":           {manifest(`{"apiVersion":"v1","kind":"ConfigMap"}`), "needs apiVersion, kind"},
		"not an object":     {manifest(`[]`), "manifest"},
		"access control":    {manifest(`{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"x"}}`), "cannot be seeded"},
		"a binding":         {manifest(`{"apiVersion":"apis.kcp.io/v1alpha2","kind":"APIBinding","metadata":{"name":"x"}}`), "cannot be seeded"},
		"a child workspace": {manifest(`{"apiVersion":"tenancy.kcp.io/v1alpha1","kind":"Workspace","metadata":{"name":"x"}}`), "cannot be seeded"},
	} {
		t.Run(name, func(t *testing.T) {
			spec := validSpec()
			tc.change(&spec)
			if err := Validate(&spec); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one naming %q", err, tc.want)
			}
		})
	}
	// A claim on anything else may cover every object of it.
	spec := validSpec()
	spec.Bindings[0].PermissionClaims[0] = managementv1alpha1.SeedPermissionClaim{Group: "ai.railgrid.ai", Resource: "models", Verbs: []string{"get"}}
	if err := Validate(&spec); err != nil {
		t.Fatalf("an unscoped claim on a custom resource: %v", err)
	}
}

// Two seeds may not declare one binding or one object, whatever version
// each writes the object in.
func TestConflict(t *testing.T) {
	spec := validSpec()
	other := managementv1alpha1.WorkspaceSeedSpec{Objects: []managementv1alpha1.SeedObject{{
		Resource: "requests",
		Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"switchboard.railgrid.ai/v1beta1","kind":"Request","metadata":{"name":"free"}}`)},
	}}}
	err := Conflict(&spec, map[string]*managementv1alpha1.WorkspaceSeedSpec{"other": &other})
	if err == nil || !strings.Contains(err.Error(), "WorkspaceSeed other") {
		t.Fatalf("Conflict = %v, want the shared Request named", err)
	}
	sameBinding := managementv1alpha1.WorkspaceSeedSpec{Bindings: []managementv1alpha1.SeedBinding{{Name: "switchboard"}}}
	if Conflict(&spec, map[string]*managementv1alpha1.WorkspaceSeedSpec{"b": &sameBinding}) == nil {
		t.Error("a shared binding name is no conflict")
	}
	apart := managementv1alpha1.WorkspaceSeedSpec{Objects: []managementv1alpha1.SeedObject{{
		Resource: "requests",
		Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"switchboard.railgrid.ai/v1alpha1","kind":"Request","metadata":{"name":"paid"}}`)},
	}}}
	if err := Conflict(&spec, map[string]*managementv1alpha1.WorkspaceSeedSpec{"c": &apart}); err != nil {
		t.Errorf("distinct objects conflict: %v", err)
	}
}

type fakeAddonLookup struct {
	core      []string
	addons    map[string]*extensionsv1alpha1.Addon
	exports   map[string]bool
	getErr    error
	existsErr error
	addonGR   schema.GroupResource
}

func (f *fakeAddonLookup) CoreAddons() []string { return f.core }

func (f *fakeAddonLookup) GetAddon(_ context.Context, _, name string) (*extensionsv1alpha1.Addon, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	if a, ok := f.addons[name]; ok {
		return a, nil
	}
	return nil, apierrors.NewNotFound(f.addonGR, name)
}

func (f *fakeAddonLookup) AddonExportExists(_ context.Context, _, name, export string) (bool, error) {
	if f.existsErr != nil {
		return false, f.existsErr
	}
	return f.exports[name+"/"+export], nil
}

func TestValidateAddonsStructural(t *testing.T) {
	ok := managementv1alpha1.WorkspaceSeedSpec{
		InitialWorkspacesOnly: true,
		Addons:                []string{"agents", "ai", "edges"},
	}
	if err := Validate(&ok); err != nil {
		t.Fatalf("valid starter seed: %v", err)
	}
	for name, tc := range map[string]struct {
		spec managementv1alpha1.WorkspaceSeedSpec
		want string
	}{
		"requires initialWorkspacesOnly": {
			spec: managementv1alpha1.WorkspaceSeedSpec{Addons: []string{"ai"}},
			want: "addons require initialWorkspacesOnly: true",
		},
		"invalid dns label": {
			spec: managementv1alpha1.WorkspaceSeedSpec{InitialWorkspacesOnly: true, Addons: []string{"Agents"}},
			want: "addons[0]",
		},
		"org addon prefix": {
			spec: managementv1alpha1.WorkspaceSeedSpec{InitialWorkspacesOnly: true, Addons: []string{"addon-custom"}},
			want: "is not a core add-on",
		},
		"duplicate addon": {
			spec: managementv1alpha1.WorkspaceSeedSpec{InitialWorkspacesOnly: true, Addons: []string{"ai", "ai"}},
			want: "duplicate addon",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Validate(&tc.spec); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestValidateAddonsLive(t *testing.T) {
	addon := func(name, export string, reqs ...extensionsv1alpha1.AddonRequirement) *extensionsv1alpha1.Addon {
		a := &extensionsv1alpha1.Addon{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       extensionsv1alpha1.AddonSpec{Requires: reqs},
		}
		if export != "" {
			a.Spec.Export = &extensionsv1alpha1.AddonExport{Name: export}
		}
		return a
	}
	lookup := &fakeAddonLookup{
		core: []string{"ai", "edges", "agents", "unpublished", "noexport", "missingexport"},
		addons: map[string]*extensionsv1alpha1.Addon{
			"ai":    addon("ai", "ai.providers.railgrid.ai"),
			"edges": addon("edges", "edges.providers.railgrid.ai"),
			"agents": addon("agents", "agents.providers.railgrid.ai",
				extensionsv1alpha1.AddonRequirement{Name: "ai"},
				extensionsv1alpha1.AddonRequirement{Name: "edges"},
				extensionsv1alpha1.AddonRequirement{Name: "code", Optional: true},
				extensionsv1alpha1.AddonRequirement{Name: "infrastructure", Optional: true},
			),
			"noexport":      addon("noexport", ""),
			"missingexport": addon("missingexport", "missing.providers.railgrid.ai"),
		},
		exports: map[string]bool{
			"ai/ai.providers.railgrid.ai":         true,
			"edges/edges.providers.railgrid.ai":   true,
			"agents/agents.providers.railgrid.ai": true,
		},
		addonGR: schema.GroupResource{Group: "extensions.railgrid.ai", Resource: "addons"},
	}

	// Valid in any order; optional dependencies are not required.
	spec := managementv1alpha1.WorkspaceSeedSpec{
		InitialWorkspacesOnly: true,
		Addons:                []string{"agents", "edges", "ai"},
	}
	if invalid, err := ValidateAddons(context.Background(), &spec, lookup); invalid != nil || err != nil {
		t.Fatalf("valid addons: invalid=%v err=%v", invalid, err)
	}

	// Empty addons skips lookup entirely.
	empty := managementv1alpha1.WorkspaceSeedSpec{}
	if invalid, err := ValidateAddons(context.Background(), &empty, nil); invalid != nil || err != nil {
		t.Fatalf("empty addons: invalid=%v err=%v", invalid, err)
	}

	for name, tc := range map[string]struct {
		addons []string
		want   string
	}{
		"non-core":       {[]string{"custom"}, "is not a core add-on"},
		"unpublished":    {[]string{"unpublished"}, "is not published"},
		"no export":      {[]string{"noexport"}, "has no published export"},
		"missing export": {[]string{"missingexport"}, "does not exist"},
		"missing deps":   {[]string{"agents", "ai"}, "requires edges"},
		"both missing":   {[]string{"agents"}, "requires ai, edges"},
	} {
		t.Run(name, func(t *testing.T) {
			s := managementv1alpha1.WorkspaceSeedSpec{InitialWorkspacesOnly: true, Addons: tc.addons}
			invalid, err := ValidateAddons(context.Background(), &s, lookup)
			if err != nil {
				t.Fatalf("unexpected transient err: %v", err)
			}
			if invalid == nil || !strings.Contains(invalid.Error(), tc.want) {
				t.Fatalf("invalid = %v, want %q", invalid, tc.want)
			}
		})
	}

	// Transient GetAddon error returned as err, not invalid.
	boom := errors.New("apiserver unreachable")
	transientGet := *lookup
	transientGet.getErr = boom
	if invalid, err := ValidateAddons(context.Background(), &spec, &transientGet); invalid != nil || !errors.Is(err, boom) {
		t.Fatalf("transient GetAddon: invalid=%v err=%v", invalid, err)
	}

	// Transient AddonExportExists error returned as err, not invalid.
	transientExists := *lookup
	transientExists.existsErr = boom
	if invalid, err := ValidateAddons(context.Background(), &spec, &transientExists); invalid != nil || !errors.Is(err, boom) {
		t.Fatalf("transient AddonExportExists: invalid=%v err=%v", invalid, err)
	}

	// Nil lookup returns an error rather than panicking.
	if _, invalid, err := ResolveAddons(context.Background(), &spec, nil); invalid != nil || err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("nil lookup: invalid=%v err=%v", invalid, err)
	}

	// ResolveAddons returns all validated add-ons in one pass.
	resolved, invalid, err := ResolveAddons(context.Background(), &spec, lookup)
	if invalid != nil || err != nil || len(resolved) != 3 {
		t.Fatalf("ResolveAddons: len=%d invalid=%v err=%v", len(resolved), invalid, err)
	}

	// Missing prerequisites are deduplicated, sorted, and formatted cleanly.
	dupLookup := &fakeAddonLookup{
		core: []string{"dup"},
		addons: map[string]*extensionsv1alpha1.Addon{
			"dup": addon("dup", "dup.railgrid.ai",
				extensionsv1alpha1.AddonRequirement{Name: "edges"},
				extensionsv1alpha1.AddonRequirement{Name: "ai"},
				extensionsv1alpha1.AddonRequirement{Name: "edges"},
			),
		},
		exports: map[string]bool{"dup/dup.railgrid.ai": true},
		addonGR: schema.GroupResource{Group: "extensions.railgrid.ai", Resource: "addons"},
	}
	dupSpec := managementv1alpha1.WorkspaceSeedSpec{InitialWorkspacesOnly: true, Addons: []string{"dup"}}
	if invalid, err := ValidateAddons(context.Background(), &dupSpec, dupLookup); err != nil || invalid == nil || invalid.Error() != `addons[0]: add-on "dup" requires ai, edges; list them in spec.addons` {
		t.Fatalf("dedup missing deps: invalid=%v err=%v", invalid, err)
	}
}
