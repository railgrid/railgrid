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

package project

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
)

// TestFinalizeLeavesAddonRequestsUntouched verifies that Project teardown
// succeeds when extensions.railgrid.ai/addonrequests is read-only (as claimed
// by the export in pkg/addons/agents/assets/kcp/apiexport.yaml): development
// AddonRequests rely on their OwnerReference for kcp garbage collection, and
// production AddonRequests intentionally outlive the Project.
func TestFinalizeLeavesAddonRequestsUntouched(t *testing.T) {
	p := newProject(t)
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	now := metav1.Now()
	p.DeletionTimestamp = &now
	p.Spec.Template = nil

	devAR, err := addonrequests.New(addonrequests.DevelopmentName(p.Name), "Shop (dev)", "alice", addonrequests.StageDevelopment, true, p)
	if err != nil {
		t.Fatal(err)
	}
	prodAR, err := addonrequests.New(addonrequests.ProductionName(p.Name), "Shop", "alice", addonrequests.StageProduction, false, p)
	if err != nil {
		t.Fatal(err)
	}
	// Sanity-check the ownership contract this teardown relies on.
	if len(devAR.GetOwnerReferences()) != 1 || devAR.GetOwnerReferences()[0].UID != p.UID {
		t.Fatalf("development AddonRequest ownerRefs = %+v, want owner %s", devAR.GetOwnerReferences(), p.UID)
	}
	if len(prodAR.GetOwnerReferences()) != 0 {
		t.Fatalf("production AddonRequest unexpectedly has ownerRefs: %+v", prodAR.GetOwnerReferences())
	}

	inst := ownedInstance("shop-dev", "application", nil)
	repo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{
			"name":        "shop",
			"labels":      map[string]any{bindings.ProjectLabel: "shop"},
			"annotations": map[string]any{bindings.RepositoryProjectUIDAnnotation: "uid-1"},
		},
		"spec": map[string]any{"connectionRef": "acme", "name": "shop"},
	}}

	var addonRequestDeletes atomic.Int32
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{InstanceGVK, bindings.RepositoryGVK, connectionGVK, addonRequestGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Project"), appsv1alpha1.SchemeGroupVersion.WithKind("SourceWorkspace")} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	c := fake.NewClientBuilder().
		WithScheme(appsscheme.NewScheme()).
		WithRESTMapper(mapper).
		WithObjects(p, inst, repo, devAR, prodAR).
		WithStatusSubresource(&appsv1alpha1.Project{}, &appsv1alpha1.SourceWorkspace{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if obj.GetObjectKind().GroupVersionKind() == addonRequestGVK {
					addonRequestDeletes.Add(1)
					return apierrors.NewForbidden(addonrequests.GVR.GroupResource(), obj.GetName(), errors.New(`User "system:kcp:addon" cannot delete resource "addonrequests" in API group "extensions.railgrid.ai"`))
				}
				return cl.Delete(ctx, obj, opts...)
			},
		}).
		Build()

	w := &workspace{client: c, config: &rest.Config{Host: "http://127.0.0.1:1"}}
	if err := w.reconcile(t, "shop"); err != nil {
		t.Fatalf("finalize failed: %v", err)
	}
	if n := addonRequestDeletes.Load(); n != 0 {
		t.Errorf("finalize attempted %d AddonRequest delete(s), want 0 (read-only claim)", n)
	}
	if _, err := w.get(t, addonRequestGVK, prodAR.GetName()); err != nil {
		t.Errorf("production AddonRequest should remain after teardown: %v", err)
	}
	if _, err := w.get(t, addonRequestGVK, devAR.GetName()); err != nil {
		t.Errorf("development AddonRequest is left to GC via ownerRef, not deleted by finalize: %v", err)
	}
	if _, err := w.get(t, InstanceGVK, "shop-dev"); !apierrors.IsNotFound(err) {
		t.Errorf("owned Instance should be deleted: %v", err)
	}
	if got, err := w.get(t, bindings.RepositoryGVK, "shop"); err != nil {
		t.Errorf("Repository should be released, not deleted: %v", err)
	} else if _, claimed := got.GetLabels()[bindings.ProjectLabel]; claimed {
		t.Errorf("Repository claim should be released: %v", got.GetLabels())
	}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: "shop"}, &appsv1alpha1.Project{}); !apierrors.IsNotFound(err) {
		t.Errorf("Project should be removed once finalizer is released: %v", err)
	}
}
