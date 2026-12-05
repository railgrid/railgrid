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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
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
