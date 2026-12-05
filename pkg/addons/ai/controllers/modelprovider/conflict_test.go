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

package modelprovider

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
)

// A status write that loses to a newer object is tried again. The portal
// writes a provider and then its Secret: the Secret's event reconciles from a
// cache still holding the provider before its first status, the write
// conflicts, and the newer object (a status change only) never comes back
// through the generation-filtered watch. Dropping the retry left such a
// provider SecretUnresolved for good.
func TestReconcileRetriesAStatusConflict(t *testing.T) {
	conflicts := 1
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithStatusSubresource(&aiv1alpha1.ModelProvider{}).
		WithObjects(provider(aiv1alpha1.ModelProviderOpenAICompatible), key(map[string]string{"apiKey": "sk"})).
		WithInterceptorFuncs(interceptor.Funcs{SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if conflicts > 0 {
				conflicts--
				return apierrors.NewConflict(schema.GroupResource{Group: aiv1alpha1.GroupName, Resource: "modelproviders"}, obj.GetName(), nil)
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		}}).Build()
	r := &Reconciler{Manager: fakeManager{c: c}, Probe: func(context.Context, aiv1alpha1.ModelProviderSpec, string) ([]string, error) {
		return []string{"m"}, nil
	}}

	requeue, got := reconcileOnce(t, r, c)
	if requeue <= 0 || requeue > readyResync/60 {
		t.Fatalf("after a conflict: requeue %s, want a prompt retry", requeue)
	}
	if ready(got) != nil {
		t.Fatalf("the conflicting write landed: %+v", got.Status)
	}
	_, got = reconcileOnce(t, r, c)
	if cond := ready(got); cond == nil || cond.Status != "True" {
		t.Fatalf("the retry: Ready = %+v, want True", cond)
	}
}
