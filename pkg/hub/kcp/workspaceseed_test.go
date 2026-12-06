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
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic/fake"
	kubetesting "k8s.io/client-go/testing"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
)

var (
	seedServiceExport = managementv1alpha1.SeedExportReference{Path: "root:railgrid:system:services:switchboard", Name: "switchboard.railgrid.ai"}
	seedAIExport      = managementv1alpha1.SeedExportReference{Path: "root:railgrid:system:addons:ai", Name: "ai.providers.railgrid.ai"}
)

func testSeed() *managementv1alpha1.WorkspaceSeed {
	return &managementv1alpha1.WorkspaceSeed{
		ObjectMeta: metav1.ObjectMeta{Name: "switchboard"},
		Spec: managementv1alpha1.WorkspaceSeedSpec{
			Bindings: []managementv1alpha1.SeedBinding{{
				Name:   "switchboard",
				Export: seedServiceExport,
				PermissionClaims: []managementv1alpha1.SeedPermissionClaim{{
					Resource: "secrets",
					Verbs:    []string{"get", "list", "watch", "create", "update", "delete"},
					Selector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{
						Key: "switchboard.railgrid.ai/request", Operator: metav1.LabelSelectorOpExists,
					}}},
				}},
				TenantAccess: managementv1alpha1.SeedTenantAccessReadOnly,
			}},
			Objects: []managementv1alpha1.SeedObject{
				{Resource: "requests", Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"switchboard.railgrid.ai/v1alpha1","kind":"Request","metadata":{"name":"free","namespace":"default"},"spec":{"policy":"free"}}`)}},
				{Resource: "modelproviders", WhenBound: []managementv1alpha1.SeedExportReference{seedAIExport},
					Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"ai.railgrid.ai/v1alpha1","kind":"ModelProvider","metadata":{"name":"railgrid"},"spec":{"type":"openai-compatible","baseURL":"https://switchboard.example/v1"}}`)}},
			},
		},
	}
}

func seedTestBinding(name string, export managementv1alpha1.SeedExportReference, phase string, labels, annotations map[string]string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apis.kcp.io/v1alpha2",
		"kind":       "APIBinding",
		"metadata":   map[string]interface{}{"name": name},
		"spec": map[string]interface{}{"reference": map[string]interface{}{"export": map[string]interface{}{
			"path": export.Path, "name": export.Name,
		}}},
		"status": map[string]interface{}{"phase": phase},
	}}
	u.SetLabels(labels)
	u.SetAnnotations(annotations)
	return u
}

func ownedSeedBinding(phase, access string) *unstructured.Unstructured {
	return seedTestBinding("seed-switchboard", seedServiceExport, phase,
		map[string]string{managementv1alpha1.WorkspaceSeedLabel: "switchboard"},
		map[string]string{managementv1alpha1.TenantAccessAnnotation: access})
}

// applied records the server-side applies a fake client received instead of
// executing them: the fake has no schema for the seeded kinds.
type applied struct {
	gvr       schema.GroupVersionResource
	namespace string
	name      string
	manager   string
	force     bool
}

func newSeedTestClient(t *testing.T, objects ...runtime.Object) (*fake.FakeDynamicClient, *[]applied) {
	t.Helper()
	dyn := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		apiBindingGVR: "APIBindingList", apiExportGVR: "APIExportList",
	}, objects...)
	var applies []applied
	dyn.PrependReactor("patch", "*", func(action kubetesting.Action) (bool, runtime.Object, error) {
		patch := action.(kubetesting.PatchAction)
		if patch.GetPatchType() != types.ApplyPatchType {
			return false, nil, nil
		}
		record := applied{gvr: patch.GetResource(), namespace: patch.GetNamespace(), name: patch.GetName()}
		if with, ok := action.(interface{ GetPatchOptions() metav1.PatchOptions }); ok {
			opts := with.GetPatchOptions()
			record.manager = opts.FieldManager
			record.force = opts.Force != nil && *opts.Force
		}
		var body map[string]interface{}
		if err := json.Unmarshal(patch.GetPatch(), &body); err != nil {
			t.Errorf("apply body: %v", err)
		}
		applies = append(applies, record)
		return true, &unstructured.Unstructured{Object: body}, nil
	})
	return dyn, &applies
}

func TestSeedCreatesTheBindingAndHoldsObjectsUntilBound(t *testing.T) {
	ctx := context.Background()
	dyn, applies := newSeedTestClient(t)
	seed := testSeed()

	result, err := reconcileWorkspaceSeed(ctx, dyn, seed.Name, &seed.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if result.created != 1 || result.unbound != 1 || len(*applies) != 0 {
		t.Fatalf("first pass = %+v, applies %v; want the binding created and nothing applied", result, *applies)
	}
	binding, err := dyn.Resource(apiBindingGVR).Get(ctx, "seed-switchboard", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if binding.GetLabels()[managementv1alpha1.WorkspaceSeedLabel] != "switchboard" || binding.GetAnnotations()[managementv1alpha1.TenantAccessAnnotation] != "ReadOnly" {
		t.Fatalf("binding labels %v, annotations %v", binding.GetLabels(), binding.GetAnnotations())
	}
	claims, _, _ := unstructured.NestedSlice(binding.Object, "spec", "permissionClaims")
	if len(claims) != 1 {
		t.Fatalf("binding claims = %v, want the one on secrets", claims)
	}
	claim := claims[0].(map[string]interface{})
	if _, matchAll, _ := unstructured.NestedBool(claim, "selector", "matchAll"); claim["state"] != "Accepted" || claim["resource"] != "secrets" || matchAll {
		t.Fatalf("claim = %v, want secrets Accepted within the seed's selector", claim)
	}

	// Still unbound: nothing is applied, and nothing is created twice.
	if result, err = reconcileWorkspaceSeed(ctx, dyn, seed.Name, &seed.Spec); err != nil || result.created != 0 || result.unbound != 1 || len(*applies) != 0 {
		t.Fatalf("second pass = %+v, %v, applies %v; want it to wait", result, err, *applies)
	}

	// Bound: the seed's own object goes in, the one waiting for the ai
	// add-on does not, and nobody is asked to come back for it.
	bound := binding.DeepCopy()
	_ = unstructured.SetNestedField(bound.Object, "Bound", "status", "phase")
	if _, err := dyn.Resource(apiBindingGVR).Update(ctx, bound, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if result, err = reconcileWorkspaceSeed(ctx, dyn, seed.Name, &seed.Spec); err != nil || result.unbound != 0 {
		t.Fatalf("bound pass = %+v, %v", result, err)
	}
	if len(*applies) != 1 || (*applies)[0].gvr.Resource != "requests" || (*applies)[0].namespace != "default" || (*applies)[0].name != "free" ||
		(*applies)[0].manager != managementv1alpha1.WorkspaceSeedFieldManager || !(*applies)[0].force {
		t.Fatalf("applies = %+v, want the Request alone, forced under the seed's field manager", *applies)
	}

	// The workspace is binding the add-on: its object is about to follow,
	// and the caller is told to wait for it.
	if _, err := dyn.Resource(apiBindingGVR).Create(ctx, seedTestBinding("ai", seedAIExport, "Binding", nil, nil), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	*applies = nil
	if result, err = reconcileWorkspaceSeed(ctx, dyn, seed.Name, &seed.Spec); err != nil || result.binding != 1 || result.unbound != 0 || len(*applies) != 1 {
		t.Fatalf("while the add-on binds = %+v, %v, applies %v; want the ModelProvider waited for", result, err, *applies)
	}
	if err := seedWorkspaceWith(ctx, dyn, seed, 0); err == nil || !strings.Contains(err.Error(), "ai.providers.railgrid.ai to be Bound") {
		t.Fatalf("while the add-on binds, err = %v; want it named as not there yet", err)
	}

	// The add-on is bound: its object follows.
	aiBinding := seedTestBinding("ai", seedAIExport, "Bound", nil, nil)
	if _, err := dyn.Resource(apiBindingGVR).Update(ctx, aiBinding, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	*applies = nil
	if err := seedWorkspaceWith(ctx, dyn, seed, 0); err != nil {
		t.Fatal(err)
	}
	if len(*applies) != 2 || (*applies)[1].gvr != (schema.GroupVersionResource{Group: "ai.railgrid.ai", Version: "v1alpha1", Resource: "modelproviders"}) || (*applies)[1].namespace != "" {
		t.Fatalf("applies = %+v, want the Request and the ModelProvider", *applies)
	}
}

func TestSeedLeavesBindingsItDoesNotOwn(t *testing.T) {
	ctx := context.Background()
	seed := testSeed()
	for name, existing := range map[string]*unstructured.Unstructured{
		"another export": seedTestBinding("seed-switchboard", seedAIExport, "Bound", map[string]string{managementv1alpha1.WorkspaceSeedLabel: "switchboard"}, nil),
		"nobody's":       seedTestBinding("seed-switchboard", seedServiceExport, "Bound", nil, nil),
		"another seed's": seedTestBinding("seed-switchboard", seedServiceExport, "Bound", map[string]string{managementv1alpha1.WorkspaceSeedLabel: "other"}, nil),
	} {
		t.Run(name, func(t *testing.T) {
			dyn, applies := newSeedTestClient(t, existing)
			_, err := reconcileWorkspaceSeed(ctx, dyn, seed.Name, &seed.Spec)
			if err == nil || !strings.Contains(err.Error(), "left alone") {
				t.Fatalf("err = %v, want the binding left alone", err)
			}
			after, _ := dyn.Resource(apiBindingGVR).Get(ctx, "seed-switchboard", metav1.GetOptions{})
			if after.GetAnnotations()[managementv1alpha1.TenantAccessAnnotation] != "" || len(*applies) != 0 {
				t.Fatalf("the binding was rewritten (%v) or objects applied (%v)", after.GetAnnotations(), *applies)
			}
		})
	}
}

func TestSeedBringsItsBindingBackToTheSeed(t *testing.T) {
	ctx := context.Background()
	seed := testSeed()
	dyn, _ := newSeedTestClient(t, ownedSeedBinding("Bound", "ReadWrite"))
	if _, err := reconcileWorkspaceSeed(ctx, dyn, seed.Name, &seed.Spec); err != nil {
		t.Fatal(err)
	}
	binding, _ := dyn.Resource(apiBindingGVR).Get(ctx, "seed-switchboard", metav1.GetOptions{})
	claims, _, _ := unstructured.NestedSlice(binding.Object, "spec", "permissionClaims")
	if binding.GetAnnotations()[managementv1alpha1.TenantAccessAnnotation] != "ReadOnly" || len(claims) != 1 {
		t.Fatalf("binding annotations %v, claims %v; want the seed's access and claim", binding.GetAnnotations(), claims)
	}
}

func seedTestExport(ref managementv1alpha1.SeedExportReference, resources ...string) *unstructured.Unstructured {
	var list []interface{}
	for _, r := range resources {
		list = append(list, map[string]interface{}{"group": "switchboard.railgrid.ai", "name": r})
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apis.kcp.io/v1alpha2", "kind": "APIExport",
		"metadata": map[string]interface{}{"name": ref.Name},
		"spec":     map[string]interface{}{"resources": list},
	}}
}

func TestSeedBindingRulesFollowTenantAccess(t *testing.T) {
	ctx := context.Background()
	rulesFor := func(t *testing.T, bindings ...runtime.Object) []rbacv1.PolicyRule {
		t.Helper()
		// One fake serves the workspace and the export's workspace alike.
		dyn, _ := newSeedTestClient(t, append(bindings, seedTestExport(seedServiceExport, "requests", "requests/renew"))...)
		rules, err := seedBindingRulesFrom(ctx, dyn, func(string) (resourceGetter, error) { return dyn.Resource(apiExportGVR), nil })
		if err != nil {
			t.Fatal(err)
		}
		return rules
	}
	second := func(access string) *unstructured.Unstructured {
		b := ownedSeedBinding("Bound", access)
		b.SetName("seed-other")
		return b
	}
	verbsOf := func(rules []rbacv1.PolicyRule) map[string]string {
		out := map[string]string{}
		for _, r := range rules {
			out[r.Resources[0]] = strings.Join(r.Verbs, ",")
		}
		return out
	}

	if got := verbsOf(rulesFor(t, ownedSeedBinding("Bound", "ReadOnly"))); len(got) != 1 || got["requests"] != "get,list,watch" {
		t.Errorf("ReadOnly = %v, want get, list and watch on the resource and nothing on its verb", got)
	}
	if got := verbsOf(rulesFor(t, ownedSeedBinding("Bound", "ReadWrite"))); !strings.Contains(got["requests"], "delete") || got["requests/renew"] != "*" {
		t.Errorf("ReadWrite = %v, want everything", got)
	}
	for _, access := range []string{"None", "", "Everything"} {
		if got := rulesFor(t, ownedSeedBinding("Bound", access)); len(got) != 0 {
			t.Errorf("tenant access %q = %v, want no rule", access, got)
		}
	}
	// Two seeded bindings serving one group: the narrower holds.
	if got := verbsOf(rulesFor(t, ownedSeedBinding("Bound", "ReadWrite"), second("ReadOnly"))); got["requests"] != "get,list,watch" || got["requests/renew"] != "" {
		t.Errorf("ReadWrite next to ReadOnly = %v, want ReadOnly", got)
	}
	// A binding no seed made says nothing here.
	if got := rulesFor(t, seedTestBinding("ai", seedServiceExport, "Bound", nil, map[string]string{managementv1alpha1.TenantAccessAnnotation: "ReadWrite"})); len(got) != 0 {
		t.Errorf("an unlabelled binding = %v, want no rule", got)
	}
}
