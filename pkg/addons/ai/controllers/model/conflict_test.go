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

package model

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
)

// A status write that loses to a newer Model is tried again: a newer object
// whose status alone changed does not come back through the
// generation-filtered watch.
func TestReconcileRetriesAStatusConflict(t *testing.T) {
	conflicts := 1
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithStatusSubresource(&aiv1alpha1.Model{}).WithObjects(
		provider("p", aiv1alpha1.ModelProviderOpenAI, true, "gpt"), model("m", "p", "gpt", time.Hour, false),
	).WithInterceptorFuncs(interceptor.Funcs{SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
		if conflicts > 0 {
			conflicts--
			return apierrors.NewConflict(schema.GroupResource{Group: aiv1alpha1.GroupName, Resource: "models"}, obj.GetName(), nil)
		}
		return c.SubResource(sub).Update(ctx, obj, opts...)
	}}).Build()
	r := &Reconciler{Manager: fakeManager{c: c}}
	req := mcreconcile.Request{ClusterName: "ws", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "m"}}}

	result, err := r.Reconcile(context.Background(), req)
	if err != nil || result.RequeueAfter <= 0 {
		t.Fatalf("after a conflict: %+v, %v; want a retry", result, err)
	}
	if got := reconcileModel(t, c, "m"); got.Status.ObservedGeneration != 1 {
		t.Fatalf("the retry did not write the status: %+v", got.Status)
	}
}
