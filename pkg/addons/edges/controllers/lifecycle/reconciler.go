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

// Package lifecycle keeps an edge's status in step with its tunnel, and the
// tunnel in step with the edge.
//
// The lifecycle reconciler is the single writer of an edge's connectivity
// status (connected, phase, last heartbeat, Registered, hostname, URL, and
// HarnessReady going Unknown while the agent is away). It derives them from
// the tunnel registry's Leases, so the answer is the same on every replica.
// It also holds a finalizer on the edge, so a deleted edge's tunnel is
// closed and its lease removed before the edge goes.
//
// The registry lease reconciler (leases.go) removes what the registry leaves
// behind: expired leases, and live tunnels whose edge is gone.
package lifecycle

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	edgesvw "github.com/railgrid/railgrid/pkg/addons/edges/virtual-workspaces/edges"
)

// Finalizer holds an edge until its tunnel is closed and its lease removed.
const Finalizer = "edges.railgrid.ai/tunnel"

// ConnManager is the slice of the tunnel ConnManager the lifecycle controller
// needs: a hook that fires when a tunnel is stored on or removed from THIS
// replica, so connect/disconnect reconcile immediately, and the close of a
// tunnel this replica holds, for a deleted edge. Liveness itself is never
// read from it — see TunnelRegistry.
type ConnManager interface {
	OnChange(fn func(key string))
	CloseLocal(key string) bool
}

// TunnelRegistry is the lifecycle reconciler's only liveness input: the
// registry Lease an edge's tunnel owner claims and renews (see
// tunnel.Registry / LeaseObserver). Reading the Lease rather than the
// in-process ConnManager keeps the derived status correct at any replica
// count — every replica sees the same Leases, whichever one holds the socket.
type TunnelRegistry interface {
	Observe(ctx context.Context, key string) (tunnel.TunnelObservation, error)
}

const (
	// lifecycleResync is the safety re-check for an edge with no live Lease.
	// Everything that should change its status arrives as an event (Lease
	// create/update/delete, the local ConnManager hook, agent status patches),
	// so this only guards against a missed watch event.
	lifecycleResync = 5 * time.Minute
	// leaseExpirySlack is added to the Lease expiry when scheduling the
	// staleness re-check, so the reconcile lands after the TTL has genuinely
	// elapsed rather than a few milliseconds before it.
	leaseExpirySlack = 5 * time.Second
	// minLeaseRequeue bounds the staleness re-check from below: a Lease whose
	// renewal is overdue but not yet expired must not hot-loop the reconciler.
	minLeaseRequeue = 10 * time.Second
	// tunnelEventBuffer is the per-kind buffer for local connect/disconnect
	// notifications. A full buffer drops the event — harmless, since the Lease
	// watch delivers the same transition moments later.
	tunnelEventBuffer = 1024
)

// Reconciler is the SINGLE writer of an edge's connectivity status:
// status.connected, status.phase, status.lastHeartbeatTime, status.hostname,
// status.URL, the Registered condition (True) and HarnessReady going
// Unknown. It derives them from the tunnel registry Lease (which carries the
// hostname the agent reported) and the edge's own coordinates, nothing else.
// The tunnel handler writes nothing to the edge, so there is exactly one
// owner per field and no write race between the tunnel handler and the
// reconciler.
//
// It runs on the leader only (controllers.Start), so every edge has one
// writer however many replicas there are.
type Reconciler struct {
	mgr      mcmanager.Manager
	registry TunnelRegistry
	// leases writes the registry's Leases in the add-on workspace: the close
	// request and the deletion of an expired lease.
	leases   client.Client
	conns    ConnManager
	newObj   func() edgesv1alpha1.Connectable
	resource string
	now      func() time.Time
}

// SetupWithManager registers the lifecycle controller for one
// connectable kind. It reconciles on:
//   - the edge itself (For);
//   - tunnel registry Leases in the add-on workspace, mapped to the edge
//     through the conn-key annotation (a second, single-cluster source over
//     the local manager's cache — the add-on workspace is not one of the
//     tenant clusters the multicluster provider engages);
//   - local ConnManager store/delete notifications, so connect/disconnect on
//     this replica reconcile without waiting for the Lease watch.
func SetupWithManager(mgr mcmanager.Manager, gvr schema.GroupVersionResource, newObj func() edgesv1alpha1.Connectable, connManager ConnManager) error {
	local := mgr.GetLocalManager()
	r := &Reconciler{
		mgr:      mgr,
		registry: tunnel.NewLeaseObserver(local.GetClient()),
		leases:   local.GetClient(),
		conns:    connManager,
		newObj:   newObj,
		resource: gvr.Resource,
		now:      time.Now,
	}

	leaseOnly, err := predicate.LabelSelectorPredicate(metav1.LabelSelector{
		MatchLabels: map[string]string{tunnel.TunnelLeaseLabel: tunnel.TunnelLeaseValue},
	})
	if err != nil {
		return fmt.Errorf("lease predicate: %w", err)
	}
	leases := source.TypedKind[client.Object, mcreconcile.Request](
		local.GetCache(), &coordinationv1.Lease{},
		handler.TypedEnqueueRequestsFromMapFunc[client.Object, mcreconcile.Request](r.mapLease),
		leaseOnly,
	)

	events := make(chan event.TypedGenericEvent[string], tunnelEventBuffer)
	connManager.OnChange(func(key string) {
		select {
		case events <- event.TypedGenericEvent[string]{Object: key}:
		default:
			klog.Background().V(2).Info("dropping tunnel change notification (buffer full); the Lease watch will deliver it", "key", key)
		}
	})
	tunnels := source.TypedChannel[string, mcreconcile.Request](events, handler.TypedFuncs[string, mcreconcile.Request]{
		GenericFunc: func(_ context.Context, e event.TypedGenericEvent[string], q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
			if req, ok := r.requestForKey(e.Object); ok {
				q.Add(req)
			}
		},
	})

	return mcbuilder.ControllerManagedBy(mgr).
		Named("lifecycle-" + gvr.Resource).
		For(newObj()).
		WatchesRawSource(leases).
		WatchesRawSource(tunnels).
		Complete(r)
}

// mapLease turns a tunnel registry Lease into the request for the edge whose
// conn key it carries, if that edge is of this controller's kind.
func (r *Reconciler) mapLease(_ context.Context, obj client.Object) []mcreconcile.Request {
	req, ok := r.requestForKey(obj.GetAnnotations()[tunnel.TunnelLeaseKeyAnnotation])
	if !ok {
		return nil
	}
	return []mcreconcile.Request{req}
}

// requestForKey maps a conn key ("{resource}/{cluster}/{name}/{uid}") to a request,
// or false when it is malformed or names another kind.
func (r *Reconciler) requestForKey(key string) (mcreconcile.Request, bool) {
	resource, cluster, name, _, ok := tunnel.ParseEdgeConnKey(key)
	if !ok || resource != r.resource {
		return mcreconcile.Request{}, false
	}
	return mcreconcile.Request{
		Request:     reconcile.Request{NamespacedName: types.NamespacedName{Name: name}},
		ClusterName: multicluster.ClusterName(cluster),
	}, true
}

// Reconcile resolves the workspace and hands the edge to reconcileEdge.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	ctx = klog.NewContext(ctx, klog.FromContext(ctx).WithValues("edge", req.Name, "cluster", req.ClusterName))

	cl, err := r.mgr.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("getting cluster %s: %w", req.ClusterName, err)
	}
	c := cl.GetClient()

	edge := r.newObj()
	if err := c.Get(ctx, req.NamespacedName, edge); err != nil {
		// A tunnel whose edge is gone is the registry lease reconciler's.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return r.reconcileEdge(ctx, c, edge, string(req.ClusterName))
}

// reconcileEdge holds the whole decision for one already-fetched edge, against
// a workspace client, so it can be exercised without a multicluster manager.
func (r *Reconciler) reconcileEdge(ctx context.Context, c client.Client, edge edgesv1alpha1.Connectable, cluster string) (ctrl.Result, error) {
	logger := klog.FromContext(ctx)
	name := edge.GetName()
	key := tunnel.EdgeConnKey(r.resource, cluster, name, edge.GetUID())

	if !edge.GetDeletionTimestamp().IsZero() {
		return r.finalize(ctx, c, edge, key)
	}
	// The finalizer comes before the edge can be reported connected: there
	// is never a tunnel nobody closes when its edge goes.
	if !controllerutil.ContainsFinalizer(edge, Finalizer) {
		controllerutil.AddFinalizer(edge, Finalizer)
		if err := c.Update(ctx, edge); err != nil {
			return ctrl.Result{}, fmt.Errorf("adding the tunnel finalizer: %w", err)
		}
	}

	obs, err := r.registry.Observe(ctx, key)
	if err != nil {
		return ctrl.Result{}, err
	}
	now := r.now()
	cs := edge.GetConnectionStatus()

	// Derive the desired status from the Lease and the edge's coordinates.
	desired := *cs
	desired.URL = edgesvw.StatusPath(r.resource, cluster, name)
	var result ctrl.Result
	if obs.Held {
		desired.Connected = true
		desired.Phase = edgesv1alpha1.ConnectionPhaseReady
		if obs.Hostname != "" {
			desired.Hostname = obs.Hostname
		}
		// status.lastHeartbeatTime is typed at seconds precision; the Lease
		// renewTime is a MicroTime. Truncate so an unchanged renewal never
		// reads as a diff.
		hb := metav1.NewTime(obs.RenewTime.Truncate(time.Second))
		desired.LastHeartbeatTime = &hb
		// Re-check at Lease expiry so a tunnel owner that dies without
		// releasing its Lease (no delete event) is still noticed once the
		// renewals stop.
		result.RequeueAfter = max(obs.ExpiresAt.Sub(now)+leaseExpirySlack, minLeaseRequeue)
	} else {
		desired.Connected = false
		// Only a Ready edge becomes Disconnected; a never-connected edge keeps
		// its provisioning phase (empty / Scheduling) untouched.
		if cs.Phase == edgesv1alpha1.ConnectionPhaseReady {
			desired.Phase = edgesv1alpha1.ConnectionPhaseDisconnected
		}
		// lastHeartbeatTime keeps the last renewal seen: "last heard from".
		result.RequeueAfter = lifecycleResync
	}

	// Conditions are a list, so a merge patch cannot address one entry; the
	// rare transitions that change one use an RV-checked Update, everything
	// else the cheap field-level merge patch.
	//   - Registered=True is a one-way transition set the first time a live
	//     tunnel is observed; it is never flipped back here.
	//   - HarnessReady is the agent's, and goes Unknown when the agent is not
	//     there to say: an agent that died cannot report its harnesses gone.
	//     It reports them again when its tunnel is back.
	conditions := slices.Clone(cs.Conditions)
	if obs.Held && !meta.IsStatusConditionTrue(conditions, edgesv1alpha1.ConnectionConditionRegistered) {
		meta.SetStatusCondition(&conditions, metav1.Condition{
			Type:               edgesv1alpha1.ConnectionConditionRegistered,
			Status:             metav1.ConditionTrue,
			Reason:             "AgentRegistered",
			Message:            "Agent has registered; its tunnel is held by replica " + obs.Holder + ".",
			LastTransitionTime: metav1.NewTime(now),
		})
	}
	if harness := meta.FindStatusCondition(conditions, edgesv1alpha1.LinuxServerConditionHarnessReady); !obs.Held && harness != nil && harness.Status != metav1.ConditionUnknown {
		meta.SetStatusCondition(&conditions, metav1.Condition{
			Type:               edgesv1alpha1.LinuxServerConditionHarnessReady,
			Status:             metav1.ConditionUnknown,
			Reason:             "AgentDisconnected",
			Message:            "The agent has no live tunnel, so what its harnesses are doing is unknown.",
			LastTransitionTime: metav1.NewTime(now),
		})
	}
	if !equality.Semantic.DeepEqual(conditions, cs.Conditions) {
		desired.Conditions = conditions
		*cs = desired
		if err := c.Status().Update(ctx, edge); err != nil {
			return ctrl.Result{}, fmt.Errorf("updating edge status: %w", err)
		}
		logger.Info("Edge status updated", "connected", desired.Connected, "holder", obs.Holder)
		return result, nil
	}

	patch := connectivityPatch(cs, &desired)
	if patch == nil {
		return result, nil
	}
	if err := c.Status().Patch(ctx, edge, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return ctrl.Result{}, fmt.Errorf("patching edge status: %w", err)
	}
	if desired.Connected != cs.Connected {
		if desired.Connected {
			logger.Info("Edge connected", "holder", obs.Holder)
		} else {
			logger.Info("Edge has no live tunnel lease, marking Disconnected",
				"lastHolder", obs.Holder, "lastRenew", obs.RenewTime)
		}
	}
	return result, nil
}

// finalize closes a deleted edge's tunnel, deletes its lease and releases
// the finalizer. A tunnel this replica holds is closed here first, whatever
// its lease says: a socket can outlive its lease (a failed claim, renewals
// failing), and one that does must not survive its edge. A tunnel a peer
// holds is asked to close through its lease, which the holder acts on at its
// next renewal. Either way the holder then releases the lease, and its
// deletion brings the edge back here. An edge with no live tunnel (offline,
// or its holder died) is released at once: everything left is the expired
// lease, which is the add-on's own.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, edge edgesv1alpha1.Connectable, key string) (ctrl.Result, error) {
	logger := klog.FromContext(ctx)
	if !controllerutil.ContainsFinalizer(edge, Finalizer) {
		return ctrl.Result{}, nil
	}
	if r.conns.CloseLocal(key) {
		logger.Info("Closed the tunnel of a deleted edge")
	}
	obs, err := r.registry.Observe(ctx, key)
	if err != nil {
		return ctrl.Result{}, err
	}
	now := r.now()
	if obs.Held {
		// Asked of the holder whoever it is: a tunnel closed here has its
		// lease released by its handler anyway, and the request is then gone
		// with it.
		if err := tunnel.RequestClose(ctx, r.leases, obs.Lease); apierrors.IsConflict(err) {
			// Renewed between the read and the patch: ask again.
			return ctrl.Result{RequeueAfter: minLeaseRequeue}, nil
		} else if err != nil {
			return ctrl.Result{}, err
		}
		logger.Info("Asked the replica holding a deleted edge's tunnel to close it", "holder", obs.Holder)
		return ctrl.Result{RequeueAfter: max(obs.ExpiresAt.Sub(now)+leaseExpirySlack, minLeaseRequeue)}, nil
	}
	if obs.Lease != nil {
		gone, err := tunnel.DeleteExpired(ctx, r.leases, obs.Lease, now)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !gone {
			// Renewed or claimed between the read and the delete: look again.
			return ctrl.Result{RequeueAfter: minLeaseRequeue}, nil
		}
	}
	controllerutil.RemoveFinalizer(edge, Finalizer)
	if err := c.Update(ctx, edge); err != nil {
		return ctrl.Result{}, fmt.Errorf("releasing the tunnel finalizer: %w", err)
	}
	return ctrl.Result{}, nil
}

// connectivityPatch builds a JSON merge patch carrying ONLY the fields this
// reconciler owns that differ between current and desired, or nil when
// nothing changed. Merge-patching just these fields is what lets the agent
// (agentVersion, labels, harnesses, ...) and the SSH credentials reconciler
// keep writing theirs without a resourceVersion fight.
func connectivityPatch(current, desired *edgesv1alpha1.ConnectionStatus) []byte {
	fields := map[string]interface{}{}
	if desired.Connected != current.Connected {
		fields["connected"] = desired.Connected
	}
	if desired.Phase != current.Phase {
		fields["phase"] = string(desired.Phase)
	}
	if desired.LastHeartbeatTime != nil &&
		(current.LastHeartbeatTime == nil || !current.LastHeartbeatTime.Time.Equal(desired.LastHeartbeatTime.Time)) {
		fields["lastHeartbeatTime"] = *desired.LastHeartbeatTime
	}
	if desired.URL != current.URL {
		fields["URL"] = desired.URL
	}
	if desired.Hostname != current.Hostname {
		fields["hostname"] = desired.Hostname
	}
	if len(fields) == 0 {
		return nil
	}
	patch, _ := json.Marshal(map[string]interface{}{"status": fields})
	return patch
}
