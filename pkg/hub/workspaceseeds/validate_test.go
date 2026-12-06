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
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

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
