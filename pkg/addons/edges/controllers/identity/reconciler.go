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

package identity

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
)

// Reconciler keeps the identity of each edge's agent: a ServiceAccount of
// the edge's workspace that can reach that one edge (see agentidentity). The
// edge owns it, so it is garbage collected with the edge; the tunnel reads its
// token to hand to an agent that joins.
type Reconciler struct {
	mgr    mcmanager.Manager
	newObj func() edgesv1alpha1.Connectable
	kind   string
	gvr    schema.GroupVersionResource
}

// SetupWithManager registers the identity controller for one connectable
// kind on the multicluster manager.
func SetupWithManager(mgr mcmanager.Manager, gvr schema.GroupVersionResource, kind string, newObj func() edgesv1alpha1.Connectable) error {
	r := &Reconciler{mgr: mgr, newObj: newObj, kind: kind, gvr: gvr}
	return mcbuilder.ControllerManagedBy(mgr).
		Named("edge-rbac-" + gvr.Resource).
		For(newObj()).
		Complete(r)
}

// Reconcile brings the edge's agent identity to what it should be.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.mgr.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("getting cluster %s: %w", req.ClusterName, err)
	}

	edge := r.newObj()
	if err := cl.GetClient().Get(ctx, req.NamespacedName, edge); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !edge.GetDeletionTimestamp().IsZero() {
		return ctrl.Result{}, nil
	}
	if err := Ensure(ctx, cl.GetAPIReader(), cl.GetClient(), r.gvr, r.kind, edge.GetName(), edge.GetUID()); err != nil {
		return ctrl.Result{}, fmt.Errorf("ensuring the edge's agent identity: %w", err)
	}
	return ctrl.Result{}, nil
}
