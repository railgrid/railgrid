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
	"fmt"
	"testing"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

func acceptedClaim(group, resource, identity string, selector apisv1alpha2.PermissionClaimSelector) apisv1alpha2.AcceptablePermissionClaim {
	return apisv1alpha2.AcceptablePermissionClaim{
		ScopedPermissionClaim: apisv1alpha2.ScopedPermissionClaim{
			PermissionClaim: apisv1alpha2.PermissionClaim{
				GroupResource: apisv1alpha2.GroupResource{Group: group, Resource: resource},
				Verbs:         []string{"get"},
				IdentityHash:  identity,
			},
			Selector: selector,
		},
		State: apisv1alpha2.ClaimAccepted,
	}
}

var (
	all   = apisv1alpha2.PermissionClaimSelector{MatchAll: true}
	label = func(owner string) apisv1alpha2.PermissionClaimSelector {
		return apisv1alpha2.PermissionClaimSelector{LabelSelector: metav1.LabelSelector{MatchLabels: map[string]string{"railgrid.ai/owner": owner}}}
	}
)

// bindingClient is a workspace holding the APIBinding "apps" with claims.
// Like kcp, it refuses an update that changes the selector of a claim it
// keeps; it counts the updates.
func bindingClient(t *testing.T, claims ...apisv1alpha2.AcceptablePermissionClaim) (*fake.FakeDynamicClient, *int) {
	t.Helper()
	binding := &apisv1alpha2.APIBinding{
		TypeMeta:   metav1.TypeMeta{APIVersion: apisv1alpha2.SchemeGroupVersion.String(), Kind: "APIBinding"},
		ObjectMeta: metav1.ObjectMeta{Name: "apps", Labels: map[string]string{"extensions.railgrid.ai/addon": "apps"}},
		Spec:       apisv1alpha2.APIBindingSpec{PermissionClaims: claims},
	}
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(binding)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{apiBindingGVR: "APIBindingList"},
		&unstructured.Unstructured{Object: raw})
	updates := 0
	client.PrependReactor("update", "apibindings", func(action clienttesting.Action) (bool, runtime.Object, error) {
		updates++
		newer := decodeBinding(t, action.(clienttesting.UpdateAction).GetObject().(*unstructured.Unstructured))
		stored, err := client.Tracker().Get(apiBindingGVR, "", newer.Name)
		if err != nil {
			return true, nil, err
		}
		older := decodeBinding(t, stored.(*unstructured.Unstructured))
		for _, n := range newer.Spec.PermissionClaims {
			for _, o := range older.Spec.PermissionClaims {
				if keyOf(n) == keyOf(o) && !equality.Semantic.DeepEqual(n.Selector, o.Selector) {
					return true, nil, fmt.Errorf("Permission claim selector is immutable")
				}
			}
		}
		return false, nil, nil
	})
	return client, &updates
}

func decodeBinding(t *testing.T, u *unstructured.Unstructured) *apisv1alpha2.APIBinding {
	t.Helper()
	var b apisv1alpha2.APIBinding
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &b); err != nil {
		t.Fatal(err)
	}
	return &b
}

func storedClaims(t *testing.T, client *fake.FakeDynamicClient) []apisv1alpha2.AcceptablePermissionClaim {
	t.Helper()
	u, err := client.Resource(apiBindingGVR).Get(context.Background(), "apps", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return decodeBinding(t, u).Spec.PermissionClaims
}

// An add-on bound before its export claimed more gets the new claims,
// accepted; one whose selector changed is dropped and accepted anew, since
// kcp would refuse it changed in place; one the export dropped goes.
func TestSyncBindingClaims(t *testing.T) {
	before := []apisv1alpha2.AcceptablePermissionClaim{
		acceptedClaim("ai.railgrid.ai", "models", "h1", all),
		acceptedClaim("", "secrets", "", label("apps")),
		acceptedClaim("", "configmaps", "", all),
	}
	widened := apisv1alpha2.PermissionClaimSelector{LabelSelector: metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
		{Key: "railgrid.ai/owner", Operator: metav1.LabelSelectorOpIn, Values: []string{"apps", "ai"}},
	}}}
	desired := []apisv1alpha2.AcceptablePermissionClaim{
		acceptedClaim("ai.railgrid.ai", "models", "h1", all),
		acceptedClaim("ai.railgrid.ai", "modelproviders", "h1", all),
		acceptedClaim("", "secrets", "", widened),
		acceptedClaim("rbac.authorization.k8s.io", "clusterroles", "", label("apps")),
	}
	client, updates := bindingClient(t, before...)
	if err := syncBindingClaims(context.Background(), client, "apps", desired); err != nil {
		t.Fatal(err)
	}
	if got := storedClaims(t, client); !equality.Semantic.DeepEqual(got, desired) {
		t.Errorf("claims = %+v\nwant %+v", got, desired)
	}
	if *updates != 2 {
		t.Errorf("%d updates, want two: the reselected claim dropped, then the whole", *updates)
	}

	// In step, nothing is written.
	*updates = 0
	if err := syncBindingClaims(context.Background(), client, "apps", desired); err != nil {
		t.Fatal(err)
	}
	if *updates != 0 {
		t.Errorf("a binding in step was written %d times", *updates)
	}

	// A claim added with no selector changed takes one write.
	client, updates = bindingClient(t, desired[:2]...)
	if err := syncBindingClaims(context.Background(), client, "apps", desired); err != nil {
		t.Fatal(err)
	}
	if *updates != 1 || !equality.Semantic.DeepEqual(storedClaims(t, client), desired) {
		t.Errorf("%d updates, claims %+v", *updates, storedClaims(t, client))
	}
}

func rawClaim(group, resource, identity string, verbs []string, defaultSelector *apisv1alpha2.PermissionClaimSelector) apisv1alpha2.PermissionClaim {
	return apisv1alpha2.PermissionClaim{
		GroupResource:   apisv1alpha2.GroupResource{Group: group, Resource: resource},
		Verbs:           verbs,
		IdentityHash:    identity,
		DefaultSelector: defaultSelector,
	}
}

func workspaceBindingObj(t *testing.T, b *apisv1alpha2.APIBinding) *unstructured.Unstructured {
	t.Helper()
	b.TypeMeta = metav1.TypeMeta{APIVersion: apisv1alpha2.SchemeGroupVersion.String(), Kind: "APIBinding"}
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(b)
	if err != nil {
		t.Fatal(err)
	}
	return &unstructured.Unstructured{Object: raw}
}

func claimsOf(t *testing.T, client *fake.FakeDynamicClient, name string) []apisv1alpha2.AcceptablePermissionClaim {
	t.Helper()
	u, err := client.Resource(apiBindingGVR).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return decodeBinding(t, u).Spec.PermissionClaims
}

// syncWorkspaceAddonClaims accepts built-in claims, hub controller export
// claims, and claims served by bound add-ons in the workspace, while omitting
// (and pruning) claims for unbound optional add-ons, mismatched identityHashes,
// and non-addon/non-hub exports. Binding or unbinding an optional add-on
// automatically adds or withdraws its claims on the next sync.
func TestSyncWorkspaceAddonClaimsScopesOptionalAddons(t *testing.T) {
	ctx := context.Background()
	ownerSel := label("agents")

	// Existing bindings in the workspace:
	// - hub.railgrid.ai (from root:railgrid:system:controllers) serving extensions.railgrid.ai
	// - ai (bound add-on) serving ai.railgrid.ai
	// - seed-metrics (WorkspaceSeed binding, neither add-on nor hub controller) serving metrics.railgrid.ai
	// - agents (bound add-on), starting with a stale ClaimAccepted for unbound optional add-on "code"
	hubBinding := &apisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "hub.railgrid.ai-x7k2p"},
		Spec: apisv1alpha2.APIBindingSpec{
			Reference: apisv1alpha2.BindingReference{
				Export: &apisv1alpha2.ExportBindingReference{Path: systemControllersPath, Name: HubExportName},
			},
			PermissionClaims: []apisv1alpha2.AcceptablePermissionClaim{
				acceptedClaim("apis.kcp.io", "apibindings", "", all),
			},
		},
		Status: apisv1alpha2.APIBindingStatus{
			BoundResources: []apisv1alpha2.BoundAPIResource{
				{Group: "extensions.railgrid.ai", Resource: "addonrequests", Schema: apisv1alpha2.BoundAPIResourceSchema{IdentityHash: "hub-id"}},
			},
		},
	}
	aiBinding := &apisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "ai", Labels: map[string]string{extensionsv1alpha1.AddonLabel: "ai"}},
		Spec: apisv1alpha2.APIBindingSpec{
			Reference: apisv1alpha2.BindingReference{
				Export: &apisv1alpha2.ExportBindingReference{Path: CoreAddonPath("ai"), Name: "ai.providers.railgrid.ai"},
			},
		},
		Status: apisv1alpha2.APIBindingStatus{
			BoundResources: []apisv1alpha2.BoundAPIResource{
				{Group: "ai.railgrid.ai", Resource: "models", Schema: apisv1alpha2.BoundAPIResourceSchema{IdentityHash: "ai-id"}},
			},
		},
	}
	seedBinding := &apisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "seed-metrics"},
		Spec: apisv1alpha2.APIBindingSpec{
			Reference: apisv1alpha2.BindingReference{
				Export: &apisv1alpha2.ExportBindingReference{Path: SystemServicePath("metrics"), Name: "metrics.railgrid.ai"},
			},
		},
		Status: apisv1alpha2.APIBindingStatus{
			BoundResources: []apisv1alpha2.BoundAPIResource{
				{Group: "metrics.railgrid.ai", Resource: "series", Schema: apisv1alpha2.BoundAPIResourceSchema{IdentityHash: "metrics-id"}},
			},
		},
	}
	agentsBinding := &apisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "agents", Labels: map[string]string{extensionsv1alpha1.AddonLabel: "agents"}},
		Spec: apisv1alpha2.APIBindingSpec{
			Reference: apisv1alpha2.BindingReference{
				Export: &apisv1alpha2.ExportBindingReference{Path: CoreAddonPath("agents"), Name: "agents.providers.railgrid.ai"},
			},
			// Pre-existing stale accepted claim for unbound optional add-on "code".
			PermissionClaims: []apisv1alpha2.AcceptablePermissionClaim{
				acceptedClaim("code.railgrid.ai", "repositories", "code-id", all),
			},
		},
		Status: apisv1alpha2.APIBindingStatus{
			BoundResources: []apisv1alpha2.BoundAPIResource{
				{Group: "agents.ai.railgrid.ai", Resource: "agents", Schema: apisv1alpha2.BoundAPIResourceSchema{IdentityHash: "agents-id"}},
			},
		},
	}

	client := fake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{apiBindingGVR: "APIBindingList"},
		workspaceBindingObj(t, hubBinding),
		workspaceBindingObj(t, aiBinding),
		workspaceBindingObj(t, seedBinding),
		workspaceBindingObj(t, agentsBinding),
	)

	// Export claims declared by agents: builtins, hub controller export, bound
	// add-on "ai", unbound optional add-on "code" (resource + verb), wrong
	// identityHash, non-builtin empty identityHash, and a WorkspaceSeed export.
	agentsExportClaims := []apisv1alpha2.PermissionClaim{
		rawClaim("", "secrets", "", []string{"get"}, &ownerSel),
		rawClaim("authorization.k8s.io", "subjectaccessreviews", "", []string{"create"}, nil),
		rawClaim("apis.kcp.io", "apibindings", "", []string{"get", "list"}, nil),
		rawClaim("extensions.railgrid.ai", "addonrequests", "hub-id", []string{"get", "list", "watch"}, nil),
		rawClaim("ai.railgrid.ai", "models", "ai-id", []string{"get", "list", "watch"}, nil),
		rawClaim("ai.railgrid.ai", "models", "wrong-ai-id", []string{"get"}, nil),
		rawClaim("code.railgrid.ai", "repositories", "code-id", []string{"get", "list"}, nil),
		rawClaim("code.railgrid.ai", "repositories/checkout", "code-id", []string{"*"}, nil),
		rawClaim("custom.example.io", "widgets", "", []string{"get"}, nil),
		rawClaim("metrics.railgrid.ai", "series", "metrics-id", []string{"get"}, nil),
	}
	exports := func(_ context.Context, addon, export string) ([]apisv1alpha2.PermissionClaim, error) {
		switch addon {
		case "agents":
			if export != "agents.providers.railgrid.ai" {
				t.Fatalf("unexpected export %q for agents", export)
			}
			return agentsExportClaims, nil
		case "ai", "code":
			return nil, nil
		default:
			return nil, apierrors.NewNotFound(apiExportGVR.GroupResource(), export)
		}
	}

	// 1. Initial sync without "code" bound: only builtins, hub controller, and "ai" are accepted.
	if err := syncWorkspaceAddonClaims(ctx, client, exports); err != nil {
		t.Fatal(err)
	}
	wantWithoutCode := acceptedClaims([]apisv1alpha2.PermissionClaim{
		agentsExportClaims[0],
		agentsExportClaims[1],
		agentsExportClaims[2],
		agentsExportClaims[3],
		agentsExportClaims[4],
	})
	if got := claimsOf(t, client, "agents"); !equality.Semantic.DeepEqual(got, wantWithoutCode) {
		t.Fatalf("claims without code bound =\n%+v\nwant\n%+v", got, wantWithoutCode)
	}
	// Non-addon hub binding must be untouched.
	if got := claimsOf(t, client, "hub.railgrid.ai-x7k2p"); len(got) != 1 || got[0].Resource != "apibindings" {
		t.Fatalf("hub binding was modified: %+v", got)
	}

	// 2. Bind optional add-on "code": next sync accepts both code resource and verb claims.
	codeBinding := &apisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "code", Labels: map[string]string{extensionsv1alpha1.AddonLabel: "code"}},
		Spec: apisv1alpha2.APIBindingSpec{
			Reference: apisv1alpha2.BindingReference{
				Export: &apisv1alpha2.ExportBindingReference{Path: CoreAddonPath("code"), Name: "code.providers.railgrid.ai"},
			},
		},
		Status: apisv1alpha2.APIBindingStatus{
			BoundResources: []apisv1alpha2.BoundAPIResource{
				{Group: "code.railgrid.ai", Resource: "repositories", Schema: apisv1alpha2.BoundAPIResourceSchema{IdentityHash: "code-id"}},
			},
		},
	}
	if _, err := client.Resource(apiBindingGVR).Create(ctx, workspaceBindingObj(t, codeBinding), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := syncWorkspaceAddonClaims(ctx, client, exports); err != nil {
		t.Fatal(err)
	}
	wantWithCode := acceptedClaims([]apisv1alpha2.PermissionClaim{
		agentsExportClaims[0],
		agentsExportClaims[1],
		agentsExportClaims[2],
		agentsExportClaims[3],
		agentsExportClaims[4],
		agentsExportClaims[6],
		agentsExportClaims[7],
	})
	if got := claimsOf(t, client, "agents"); !equality.Semantic.DeepEqual(got, wantWithCode) {
		t.Fatalf("claims with code bound =\n%+v\nwant\n%+v", got, wantWithCode)
	}

	// 3. Unbinding "code" (DeletionTimestamp set): claims on code are withdrawn immediately.
	now := metav1.Now()
	codeBinding.DeletionTimestamp = &now
	if _, err := client.Resource(apiBindingGVR).Update(ctx, workspaceBindingObj(t, codeBinding), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := syncWorkspaceAddonClaims(ctx, client, exports); err != nil {
		t.Fatal(err)
	}
	if got := claimsOf(t, client, "agents"); !equality.Semantic.DeepEqual(got, wantWithoutCode) {
		t.Fatalf("claims while code terminating =\n%+v\nwant\n%+v", got, wantWithoutCode)
	}

	// 4. After "code" binding is deleted: claims remain scoped to bound add-ons only.
	if err := client.Resource(apiBindingGVR).Delete(ctx, "code", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := syncWorkspaceAddonClaims(ctx, client, exports); err != nil {
		t.Fatal(err)
	}
	if got := claimsOf(t, client, "agents"); !equality.Semantic.DeepEqual(got, wantWithoutCode) {
		t.Fatalf("claims after code deleted =\n%+v\nwant\n%+v", got, wantWithoutCode)
	}
}

func TestSyncWorkspaceAddonClaimsSkipsMissingExportAndTerminatingAddon(t *testing.T) {
	ctx := context.Background()
	now := metav1.Now()
	gone := &apisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "gone", Labels: map[string]string{extensionsv1alpha1.AddonLabel: "gone"}},
		Spec: apisv1alpha2.APIBindingSpec{
			Reference: apisv1alpha2.BindingReference{
				Export: &apisv1alpha2.ExportBindingReference{Path: CoreAddonPath("gone"), Name: "gone.railgrid.ai"},
			},
		},
	}
	terminating := &apisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "leaving", Labels: map[string]string{extensionsv1alpha1.AddonLabel: "leaving"}, DeletionTimestamp: &now},
		Spec: apisv1alpha2.APIBindingSpec{
			Reference: apisv1alpha2.BindingReference{
				Export: &apisv1alpha2.ExportBindingReference{Path: CoreAddonPath("leaving"), Name: "leaving.railgrid.ai"},
			},
			PermissionClaims: []apisv1alpha2.AcceptablePermissionClaim{
				acceptedClaim("code.railgrid.ai", "repositories", "code-id", all),
			},
		},
	}
	client := fake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{apiBindingGVR: "APIBindingList"},
		workspaceBindingObj(t, gone),
		workspaceBindingObj(t, terminating),
	)
	exports := func(_ context.Context, addon, export string) ([]apisv1alpha2.PermissionClaim, error) {
		if addon == "leaving" {
			t.Fatalf("terminating add-on should not be synced")
		}
		return nil, apierrors.NewNotFound(apiExportGVR.GroupResource(), export)
	}
	if err := syncWorkspaceAddonClaims(ctx, client, exports); err != nil {
		t.Fatalf("expected missing export and terminating binding to be skipped cleanly, got: %v", err)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() == "update" {
			t.Fatalf("unexpected update action during syncWorkspaceAddonClaims: %+v", action)
		}
	}
	if got := claimsOf(t, client, "leaving"); len(got) != 1 || got[0].Resource != "repositories" {
		t.Fatalf("terminating binding claims were modified: %+v", got)
	}
}

func TestFilterAddonClaimsRejectsBuiltinGroupWithUnexpectedIdentityHash(t *testing.T) {
	claims := []apisv1alpha2.PermissionClaim{
		rawClaim("", "secrets", "", []string{"get"}, nil),
		rawClaim("", "secrets", "spoofed-id", []string{"get"}, nil),
		rawClaim("rbac.authorization.k8s.io", "roles", "", []string{"get"}, nil),
		rawClaim("apis.kcp.io", "apibindings", "", []string{"get"}, nil),
		rawClaim("core.kcp.io", "logicalclusters", "", []string{"get"}, nil),
		rawClaim("apps", "deployments", "", []string{"get"}, nil),
		rawClaim("batch", "jobs", "", []string{"get"}, nil),
		rawClaim("k8s.io", "things", "", []string{"get"}, nil),
		rawClaim("custom.example.io", "widgets", "", []string{"get"}, nil),
	}
	got := filterAddonClaims(claims, nil)
	want := []apisv1alpha2.PermissionClaim{claims[0], claims[2], claims[3], claims[4], claims[5], claims[6]}
	if !equality.Semantic.DeepEqual(got, want) {
		t.Fatalf("filtered = %+v\nwant %+v", got, want)
	}
}
