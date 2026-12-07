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

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
)

// Clusters reaches the workspaces the add-on is bound in.
type Clusters interface {
	GetCluster(ctx context.Context, name multicluster.ClusterName) (cluster.Cluster, error)
}

// LeaseReconciler removes what the tunnel registry leaves behind in the
// add-on workspace:
//   - an expired lease, tunnel or presence, is deleted: nothing holds it, and
//     a replica that still has the socket claims it again at its next
//     renewal (a replica that crashed leaves its leases behind; every pod
//     name ever run leaves a presence lease);
//   - a live tunnel lease whose edge is gone, or is another incarnation of
//     its name, is asked to close (tunnel.RequestClose): the edge's own
//     finalizer can no longer do it. So is one whose workspace the add-on
//     no longer reaches (unbound or deleted) for longer than
//     workspaceGoneGrace.
//
// It is a controller of the add-on's own workspace (the local manager), on
// the leader only, like every reconciler of the add-on.
type LeaseReconciler struct {
	leases   client.Client
	clusters Clusters
	// direct reads a workspace past every cache. A cached NotFound or UID
	// mismatch is confirmed with it before a tunnel is closed on it.
	direct func(cluster.Cluster) (client.Reader, error)
	now    func() time.Time
}

const (
	// workspaceGoneGrace is how long a tunnel's workspace must stay
	// unknown to the multicluster provider before the tunnel is closed. A
	// workspace is unknown for a moment at every leader start, until the
	// provider engages it; one that stays unknown has unbound the add-on or
	// is gone.
	workspaceGoneGrace = 5 * time.Minute
	// WorkspaceMissingAnnotation records on a tunnel lease when its
	// workspace was first found missing, so the grace survives a restart.
	WorkspaceMissingAnnotation = "edges.railgrid.ai/workspace-missing-since"
)

// directReader is a client on the workspace's own config, with no cache in
// between: a scoped cluster's GetAPIReader is its cache.
func directReader(cl cluster.Cluster) (client.Reader, error) {
	return client.New(cl.GetConfig(), client.Options{Scheme: cl.GetScheme(), Mapper: cl.GetRESTMapper()})
}

// SetupLeasesWithManager registers the registry lease reconciler on the local
// manager of mgr, whose cache holds the registry's Leases.
func SetupLeasesWithManager(mgr mcmanager.Manager) error {
	local := mgr.GetLocalManager()
	r := &LeaseReconciler{leases: local.GetClient(), clusters: mgr, direct: directReader, now: time.Now}
	return ctrl.NewControllerManagedBy(local).
		Named("edge-registry-leases").
		For(&coordinationv1.Lease{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			_, ok := obj.GetLabels()[tunnel.TunnelLeaseLabel]
			return ok
		}))).
		Complete(r)
}

// Reconcile decides one registry lease.
func (r *LeaseReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	lease := &coordinationv1.Lease{}
	if err := r.leases.Get(ctx, req.NamespacedName, lease); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	logger := klog.FromContext(ctx).WithValues("lease", lease.Name)
	now := r.now()

	if !tunnel.LeaseFresh(lease, now) {
		gone, err := tunnel.DeleteExpired(ctx, r.leases, lease, now)
		if err != nil {
			return ctrl.Result{}, err
		}
		if gone {
			logger.V(2).Info("Deleted an expired registry lease")
			return ctrl.Result{}, nil
		}
		// Renewed between the read and the delete; the update brings it back.
		return ctrl.Result{}, nil
	}
	// Fresh: look again once it would have expired.
	result := ctrl.Result{RequeueAfter: max(tunnel.LeaseExpiresAt(lease).Sub(now)+leaseExpirySlack, minLeaseRequeue)}
	if lease.Labels[tunnel.TunnelLeaseLabel] != tunnel.TunnelLeaseValue {
		return result, nil
	}

	key := lease.Annotations[tunnel.TunnelLeaseKeyAnnotation]
	state, err := r.edgeState(ctx, key)
	switch {
	case err != nil:
		// Not knowing is not "gone": the tunnel stays, and the lease is
		// looked at again when it is renewed or expires.
		logger.V(2).Info("Cannot tell whether a tunnel's edge exists", "key", key, "err", err.Error())
		return result, nil
	case state == edgeAlive:
		return result, r.markWorkspaceMissing(ctx, lease, nil)
	case state == workspaceMissing:
		since, err := time.Parse(time.RFC3339, lease.Annotations[WorkspaceMissingAnnotation])
		if err != nil {
			return result, r.markWorkspaceMissing(ctx, lease, &now)
		}
		if wait := since.Add(workspaceGoneGrace).Sub(now); wait > 0 {
			result.RequeueAfter = min(result.RequeueAfter, wait+leaseExpirySlack)
			return result, nil
		}
		logger.Info("A tunnel's workspace has been gone for a while", "key", key, "since", since)
	}
	if err := tunnel.RequestClose(ctx, r.leases, lease); err != nil {
		return ctrl.Result{}, err
	}
	logger.Info("Asked the holder of a tunnel whose edge is gone to close it", "key", key)
	return result, nil
}

// markWorkspaceMissing records since on the lease (WorkspaceMissingAnnotation),
// or clears the record when since is nil. Nothing is written when there is
// nothing to change.
func (r *LeaseReconciler) markWorkspaceMissing(ctx context.Context, lease *coordinationv1.Lease, since *time.Time) error {
	_, marked := lease.Annotations[WorkspaceMissingAnnotation]
	if since == nil && !marked {
		return nil
	}
	patch := client.MergeFromWithOptions(lease.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if since == nil {
		delete(lease.Annotations, WorkspaceMissingAnnotation)
	} else {
		if lease.Annotations == nil {
			lease.Annotations = map[string]string{}
		}
		lease.Annotations[WorkspaceMissingAnnotation] = since.UTC().Format(time.RFC3339)
	}
	if err := r.leases.Patch(ctx, lease, patch); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("recording on lease %s whether its workspace is missing: %w", lease.Name, err)
	}
	return nil
}

// edgeState is what is known about the edge a conn key names.
type edgeState int

const (
	// edgeAlive: the edge exists as that incarnation (same UID). An edge
	// being deleted counts: its own finalizer closes its tunnel.
	edgeAlive edgeState = iota
	// edgeGone: the edge is not there, or is another incarnation.
	edgeGone
	// workspaceMissing: the multicluster provider does not know the
	// workspace (multicluster.ErrClusterNotFound).
	workspaceMissing
)

// edgeState reads the edge a conn key names. A NotFound or a UID mismatch
// from the cache is confirmed with a direct read before it is believed, so a
// cache that is behind never closes a live edge's tunnel. Any other failure
// is an error, which keeps the tunnel.
func (r *LeaseReconciler) edgeState(ctx context.Context, key string) (edgeState, error) {
	resource, clusterName, name, uid, ok := tunnel.ParseEdgeConnKey(key)
	if !ok {
		// Not a key this add-on writes: nothing it can be the tunnel of.
		return edgeGone, nil
	}
	kind, ok := edgesv1alpha1.ConnectableFor(resource)
	if !ok {
		return edgeGone, nil
	}
	cl, err := r.clusters.GetCluster(ctx, multicluster.ClusterName(clusterName))
	if errors.Is(err, multicluster.ErrClusterNotFound) {
		return workspaceMissing, nil
	}
	if err != nil {
		return edgeAlive, fmt.Errorf("workspace %s: %w", clusterName, err)
	}
	if alive, err := isAlive(ctx, cl.GetClient(), kind, name, uid); err != nil || alive {
		return edgeAlive, err
	}
	direct, err := r.direct(cl)
	if err != nil {
		return edgeAlive, fmt.Errorf("a direct client for workspace %s: %w", clusterName, err)
	}
	if alive, err := isAlive(ctx, direct, kind, name, uid); err != nil || alive {
		return edgeAlive, err
	}
	return edgeGone, nil
}

// isAlive reads one edge through reader and reports whether it is there as
// the incarnation uid.
func isAlive(ctx context.Context, reader client.Reader, kind edgesv1alpha1.ConnectableKind, name string, uid types.UID) (bool, error) {
	edge := kind.New()
	err := reader.Get(ctx, client.ObjectKey{Name: name}, edge)
	switch {
	case err == nil:
		return edge.GetUID() == uid, nil
	case apierrors.IsNotFound(err):
		return false, nil
	default:
		return false, err
	}
}
