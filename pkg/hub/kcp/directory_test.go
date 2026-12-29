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
	"testing"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	dynfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

func TestAuthorizeWorkspaceLocalServiceAccount(t *testing.T) {
	caller := &user.DefaultInfo{
		Name:   "system:serviceaccount:default:ci-token",
		UID:    "sa-uid-1",
		Groups: []string{"system:serviceaccounts", "system:authenticated"},
		Extra: map[string][]string{
			"authentication.kcp.io/cluster-name": {"teamcluster"},
			virtualworkspace.WarrantExtra:        {`{"user":"admin"}`},
		},
	}

	t.Run("allowed when both workspace entry and logicalcluster read pass and warrant is stripped", func(t *testing.T) {
		kube := kubefake.NewSimpleClientset()
		var checks []authorizationv1.SubjectAccessReviewSpec
		kube.PrependReactor("create", "subjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
			sar := action.(k8stesting.CreateAction).GetObject().(*authorizationv1.SubjectAccessReview).DeepCopy()
			checks = append(checks, sar.Spec)
			sar.Status.Allowed = true
			return true, sar, nil
		})
		allowed, err := authorizeWorkspaceLocalServiceAccount(context.Background(), kube, caller)
		if err != nil || !allowed {
			t.Fatalf("got (%v, %v), want (true, nil)", allowed, err)
		}
		if len(checks) != 2 {
			t.Fatalf("expected 2 SAR checks, got %d", len(checks))
		}
		for _, spec := range checks {
			if _, hasWarrant := spec.Extra[virtualworkspace.WarrantExtra]; hasWarrant {
				t.Fatal("warrant leaked into directory SAR")
			}
		}
	})

	t.Run("denied when logicalcluster read SAR is denied", func(t *testing.T) {
		kube := kubefake.NewSimpleClientset()
		kube.PrependReactor("create", "subjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
			sar := action.(k8stesting.CreateAction).GetObject().(*authorizationv1.SubjectAccessReview).DeepCopy()
			sar.Status.Allowed = sar.Spec.NonResourceAttributes != nil
			return true, sar, nil
		})
		allowed, err := authorizeWorkspaceLocalServiceAccount(context.Background(), kube, caller)
		if err != nil || allowed {
			t.Fatalf("got (%v, %v), want (false, nil)", allowed, err)
		}
	})

	t.Run("denied when entry gate SAR is denied", func(t *testing.T) {
		kube := kubefake.NewSimpleClientset()
		kube.PrependReactor("create", "subjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
			sar := action.(k8stesting.CreateAction).GetObject().(*authorizationv1.SubjectAccessReview).DeepCopy()
			sar.Status.Allowed = false
			return true, sar, nil
		})
		allowed, err := authorizeWorkspaceLocalServiceAccount(context.Background(), kube, caller)
		if err != nil || allowed {
			t.Fatalf("got (%v, %v), want (false, nil)", allowed, err)
		}
	})
}

func TestAuthorizeBoundAddonServiceAccount(t *testing.T) {
	now := metav1.Now()
	coreBinding := usesBinding("agents", "agentscluster", map[string]string{"agents.railgrid.ai": "agents-id"})
	coreBinding.Status.Phase = apisv1alpha2.APIBindingPhaseBound
	orgBinding := usesBinding("addon-stats", "statscluster", map[string]string{"stats.example.dev": "stats-id"})
	orgBinding.Status.Phase = apisv1alpha2.APIBindingPhaseBound
	deletingBinding := usesBinding("edges", "edgescluster", map[string]string{"edges.railgrid.ai": "edges-id"})
	deletingBinding.Status.Phase = apisv1alpha2.APIBindingPhaseBound
	deletingBinding.DeletionTimestamp = &now
	bindingPhase := usesBinding("pending-binding", "bindingcluster", map[string]string{"pending.railgrid.ai": "pending-id"})
	bindingPhase.Status.Phase = apisv1alpha2.APIBindingPhaseBinding
	emptyPhaseBinding := usesBinding("pending-empty", "emptycluster", map[string]string{"empty.railgrid.ai": "empty-id"})

	scheme := runtime.NewScheme()
	objs := make([]runtime.Object, 0, 5)
	for _, b := range []apisv1alpha2.APIBinding{coreBinding, orgBinding, deletingBinding, bindingPhase, emptyPhaseBinding} {
		b.APIVersion = apisv1alpha2.SchemeGroupVersion.String()
		b.Kind = "APIBinding"
		u, err := toUnstructured(&b)
		if err != nil {
			t.Fatal(err)
		}
		objs = append(objs, u)
	}
	client := dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		apiBindingGVR: "APIBindingList",
	}, objs...)

	for _, tc := range []struct {
		name      string
		cluster   string
		namespace string
		saName    string
		want      bool
	}{
		{"bound core addon server", "agentscluster", "default", "agents", true},
		{"bound org addon server", "statscluster", "default", "railgrid-addon-server", true},
		{"wrong sa in bound core addon workspace", "agentscluster", "default", "default", false},
		{"wrong namespace in bound addon workspace", "agentscluster", "kube-system", "agents", false},
		{"deleting addon binding denied", "edgescluster", "default", "edges", false},
		{"binding (unbound) phase denied", "bindingcluster", "default", "pending-binding", false},
		{"empty phase denied", "emptycluster", "default", "pending-empty", false},
		{"unbound addon denied", "othercluster", "default", "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := authorizeBoundAddonServiceAccount(context.Background(), client, tc.cluster, tc.namespace, tc.saName)
			if err != nil || got != tc.want {
				t.Fatalf("got (%v, %v), want (%v, nil)", got, err, tc.want)
			}
		})
	}
}
