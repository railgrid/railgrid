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
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	"github.com/railgrid/railgrid/pkg/addons/edges/utils/clustertest"
)

func tunnelLease(key string, renew time.Time, holder string) *coordinationv1.Lease {
	rt := metav1.NewMicroTime(renew)
	return &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{
			Name: tunnel.TunnelLeaseName(key), Namespace: tunnel.RegistryNamespace,
			Labels:      map[string]string{tunnel.TunnelLeaseLabel: tunnel.TunnelLeaseValue},
			Annotations: map[string]string{tunnel.TunnelLeaseKeyAnnotation: key},
		},
		Spec: coordinationv1.LeaseSpec{HolderIdentity: ptr.To(holder), RenewTime: &rt},
	}
}

func getLease(t *testing.T, c client.Client, name string) (*coordinationv1.Lease, bool) {
	t.Helper()
	lease := &coordinationv1.Lease{}
	err := c.Get(context.Background(), client.ObjectKey{Namespace: tunnel.RegistryNamespace, Name: name}, lease)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return lease, true
}

// observed reads a lease back the way the LeaseObserver hands it over.
func observed(t *testing.T, c client.Client, key string, now time.Time) tunnel.TunnelObservation {
	t.Helper()
	lease, ok := getLease(t, c, tunnel.TunnelLeaseName(key))
	if !ok {
		return tunnel.TunnelObservation{}
	}
	obs := tunnel.TunnelObservation{Holder: ptr.Deref(lease.Spec.HolderIdentity, ""), Lease: lease,
		RenewTime: lease.Spec.RenewTime.Time, ExpiresAt: tunnel.LeaseExpiresAt(lease)}
	obs.Held = tunnel.LeaseFresh(lease, now)
	return obs
}

func deletingServer() *edgesv1alpha1.LinuxServer {
	return linuxServer(func(ls *edgesv1alpha1.LinuxServer) {
		now := metav1.Now()
		ls.DeletionTimestamp = &now
		ls.Finalizers = append(ls.Finalizers, "test/hold")
	})
}

// A deleted edge whose tunnel this replica holds: the tunnel is closed here,
// and the finalizer stays until its lease is gone.
func TestFinalizeClosesALocalTunnel(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
	c := newLifecycleClient(t, deletingServer(), tunnelLease(key, now, "10.0.0.7:8090"))
	conns := &fakeConns{local: map[string]bool{key: true}}
	r := newReconciler(&fakeRegistry{obs: map[string]tunnel.TunnelObservation{key: observed(t, c, key, now)}}, now)
	r.conns, r.leases = conns, c

	res, err := r.reconcileEdge(context.Background(), c, getLinuxServer(t, c), testCluster)
	if err != nil {
		t.Fatal(err)
	}
	if len(conns.closed) != 1 || conns.closed[0] != key {
		t.Fatalf("closed = %v", conns.closed)
	}
	if !controllerutil.ContainsFinalizer(getLinuxServer(t, c), Finalizer) {
		t.Fatal("the finalizer went while the tunnel's lease is live")
	}
	if res.RequeueAfter == 0 {
		t.Fatal("no re-check scheduled")
	}
}

// A deleted edge whose tunnel a peer holds: the peer is asked, through the
// lease.
func TestFinalizeAsksThePeerHoldingTheTunnel(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
	c := newLifecycleClient(t, deletingServer(), tunnelLease(key, now, "10.0.0.8:8090"))
	r := newReconciler(&fakeRegistry{obs: map[string]tunnel.TunnelObservation{key: observed(t, c, key, now)}}, now)
	r.leases = c

	if _, err := r.reconcileEdge(context.Background(), c, getLinuxServer(t, c), testCluster); err != nil {
		t.Fatal(err)
	}
	lease, _ := getLease(t, c, tunnel.TunnelLeaseName(key))
	if lease.Annotations[tunnel.TunnelLeaseCloseAnnotation] == "" {
		t.Fatalf("the holder was not asked to close: %v", lease.Annotations)
	}
	if !controllerutil.ContainsFinalizer(getLinuxServer(t, c), Finalizer) {
		t.Fatal("the finalizer went while the tunnel is open")
	}
}

// An offline edge is let go at once: its expired lease is deleted, and with
// no lease at all there is nothing to wait for.
func TestFinalizeReleasesAnOfflineEdge(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
	for name, leases := range map[string][]client.Object{
		"expired lease": {tunnelLease(key, now.Add(-time.Hour), "10.0.0.7:8090")},
		"no lease":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			c := newLifecycleClient(t, append(leases, deletingServer())...)
			r := newReconciler(&fakeRegistry{obs: map[string]tunnel.TunnelObservation{key: observed(t, c, key, now)}}, now)
			r.leases = c
			if _, err := r.reconcileEdge(context.Background(), c, getLinuxServer(t, c), testCluster); err != nil {
				t.Fatal(err)
			}
			if controllerutil.ContainsFinalizer(getLinuxServer(t, c), Finalizer) {
				t.Fatal("an offline edge is held")
			}
			if _, ok := getLease(t, c, tunnel.TunnelLeaseName(key)); ok {
				t.Fatal("the expired lease is still there")
			}
		})
	}
}

func newLeaseReconciler(t *testing.T, now time.Time, edges []client.Object, leases ...client.Object) (*LeaseReconciler, client.Client) {
	t.Helper()
	return newLeaseReconcilerSplit(t, now, edges, edges, leases...)
}

// newLeaseReconcilerSplit has a workspace whose cache holds cached and whose
// direct reads see direct, so a test can tell which one a decision used.
func newLeaseReconcilerSplit(t *testing.T, now time.Time, cached, direct []client.Object, leases ...client.Object) (*LeaseReconciler, client.Client) {
	t.Helper()
	local := newLifecycleClient(t, leases...)
	workspace := clustertest.New(testCluster, clustertest.Reviews{}, cached...)
	authoritative := clustertest.New(testCluster, clustertest.Reviews{}, direct...).Client
	return &LeaseReconciler{
		leases:   local,
		clusters: workspace,
		direct:   func(cluster.Cluster) (client.Reader, error) { return authoritative, nil },
		now:      func() time.Time { return now },
	}, local
}

func reconcileLease(t *testing.T, r *LeaseReconciler, name string) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: tunnel.RegistryNamespace, Name: name}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Expired leases, tunnel and presence, are deleted; nothing holds them.
func TestLeaseReconcilerDeletesExpiredLeases(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
	rt := metav1.NewMicroTime(now.Add(-time.Hour))
	presence := &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: "edge-replica-gone", Namespace: tunnel.RegistryNamespace,
			Labels: map[string]string{tunnel.TunnelLeaseLabel: tunnel.PresenceLeaseValue}},
		Spec: coordinationv1.LeaseSpec{HolderIdentity: ptr.To("10.0.0.9:8090"), RenewTime: &rt},
	}
	r, local := newLeaseReconciler(t, now, []client.Object{linuxServer()}, tunnelLease(key, now.Add(-time.Hour), "10.0.0.7:8090"), presence)

	reconcileLease(t, r, tunnel.TunnelLeaseName(key))
	reconcileLease(t, r, presence.Name)
	if _, ok := getLease(t, local, tunnel.TunnelLeaseName(key)); ok {
		t.Fatal("an expired tunnel lease survived")
	}
	if _, ok := getLease(t, local, presence.Name); ok {
		t.Fatal("an expired presence lease survived")
	}
}

// A live tunnel whose edge is gone, or is another incarnation, is asked to
// close; one whose edge is there is left alone and looked at again at expiry.
func TestLeaseReconcilerClosesTunnelsOfGoneEdges(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		edges     []client.Object
		wantClose bool
	}{
		"edge there":         {edges: []client.Object{linuxServer()}},
		"edge gone":          {wantClose: true},
		"edge recreated":     {edges: []client.Object{linuxServer(func(ls *edgesv1alpha1.LinuxServer) { ls.UID = "uid-2" })}, wantClose: true},
		"edge being deleted": {edges: []client.Object{deletingServer()}},
	} {
		t.Run(name, func(t *testing.T) {
			key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
			r, local := newLeaseReconciler(t, now, tc.edges, tunnelLease(key, now, "10.0.0.7:8090"))
			res := reconcileLease(t, r, tunnel.TunnelLeaseName(key))
			lease, ok := getLease(t, local, tunnel.TunnelLeaseName(key))
			if !ok {
				t.Fatal("a live lease was deleted")
			}
			if got := lease.Annotations[tunnel.TunnelLeaseCloseAnnotation] != ""; got != tc.wantClose {
				t.Fatalf("close requested = %v, want %v", got, tc.wantClose)
			}
			if res.RequeueAfter < tunnel.RegistryLeaseTTL {
				t.Fatalf("RequeueAfter = %v, want the lease's expiry", res.RequeueAfter)
			}
		})
	}
}

// A cache that is behind is not believed: a NotFound from it is confirmed
// with a direct read, and a tunnel whose edge the direct read finds is kept.
// The other way round, an edge the cache still has is enough to keep it.
func TestLeaseReconcilerConfirmsGoneWithADirectRead(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
	for name, tc := range map[string]struct {
		cached, direct []client.Object
		wantClose      bool
	}{
		"cache behind, edge there": {direct: []client.Object{linuxServer()}},
		"both say gone":            {wantClose: true},
		"cache has an old copy":    {cached: []client.Object{linuxServer(func(ls *edgesv1alpha1.LinuxServer) { ls.UID = "uid-0" })}, direct: []client.Object{linuxServer()}},
	} {
		t.Run(name, func(t *testing.T) {
			r, local := newLeaseReconcilerSplit(t, now, tc.cached, tc.direct, tunnelLease(key, now, "10.0.0.7:8090"))
			reconcileLease(t, r, tunnel.TunnelLeaseName(key))
			lease, _ := getLease(t, local, tunnel.TunnelLeaseName(key))
			if got := lease.Annotations[tunnel.TunnelLeaseCloseAnnotation] != ""; got != tc.wantClose {
				t.Fatalf("close requested = %v, want %v", got, tc.wantClose)
			}
		})
	}
}

// flakyClusters fails every GetCluster with err.
type flakyClusters struct{ err error }

func (f flakyClusters) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return nil, f.err
}

// A workspace the provider does not know (unbound, deleted) closes its
// tunnels once it has stayed unknown for workspaceGoneGrace; a transient
// failure to reach it never does.
func TestLeaseReconcilerWorkspaceGoneVersusUnreachable(t *testing.T) {
	start := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, "another-cluster", testEdge, testUID)

	t.Run("gone", func(t *testing.T) {
		r, local := newLeaseReconciler(t, start, nil, tunnelLease(key, start, "10.0.0.7:8090"))
		reconcileLease(t, r, tunnel.TunnelLeaseName(key))
		lease, _ := getLease(t, local, tunnel.TunnelLeaseName(key))
		if lease.Annotations[tunnel.TunnelLeaseCloseAnnotation] != "" {
			t.Fatal("closed on the first sight of a missing workspace")
		}
		if lease.Annotations[WorkspaceMissingAnnotation] == "" {
			t.Fatalf("the first sight was not recorded: %v", lease.Annotations)
		}

		// Still missing after the grace, with the holder renewing.
		later := start.Add(workspaceGoneGrace + time.Second)
		rt := metav1.NewMicroTime(later)
		lease.Spec.RenewTime = &rt
		if err := local.Update(context.Background(), lease); err != nil {
			t.Fatal(err)
		}
		r.now = func() time.Time { return later }
		reconcileLease(t, r, tunnel.TunnelLeaseName(key))
		lease, _ = getLease(t, local, tunnel.TunnelLeaseName(key))
		if lease.Annotations[tunnel.TunnelLeaseCloseAnnotation] == "" {
			t.Fatal("a tunnel of a workspace gone for good was kept")
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		r, local := newLeaseReconciler(t, start, nil, tunnelLease(key, start, "10.0.0.7:8090"))
		r.clusters = flakyClusters{err: errors.New("connection refused")}
		for _, at := range []time.Time{start, start.Add(workspaceGoneGrace + time.Minute)} {
			r.now = func() time.Time { return at }
			lease, _ := getLease(t, local, tunnel.TunnelLeaseName(key))
			rt := metav1.NewMicroTime(at)
			lease.Spec.RenewTime = &rt
			if err := local.Update(context.Background(), lease); err != nil {
				t.Fatal(err)
			}
			reconcileLease(t, r, tunnel.TunnelLeaseName(key))
		}
		lease, _ := getLease(t, local, tunnel.TunnelLeaseName(key))
		if lease.Annotations[tunnel.TunnelLeaseCloseAnnotation] != "" || lease.Annotations[WorkspaceMissingAnnotation] != "" {
			t.Fatalf("a transient failure counted as a missing workspace: %v", lease.Annotations)
		}
	})

	t.Run("back", func(t *testing.T) {
		missing := tunnelLease(tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID), start, "10.0.0.7:8090")
		missing.Annotations[WorkspaceMissingAnnotation] = start.Add(-time.Hour).Format(time.RFC3339)
		r, local := newLeaseReconciler(t, start, []client.Object{linuxServer()}, missing)
		reconcileLease(t, r, missing.Name)
		lease, _ := getLease(t, local, missing.Name)
		if lease.Annotations[WorkspaceMissingAnnotation] != "" || lease.Annotations[tunnel.TunnelLeaseCloseAnnotation] != "" {
			t.Fatalf("a workspace that came back is still counted missing: %v", lease.Annotations)
		}
	})
}

// A lease that changed between the read and the write (the holder renewed
// it) makes finalize look again, quietly, with the finalizer held.
func TestFinalizeRetriesOnLeaseConflicts(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
	conflict := apierrors.NewConflict(coordinationv1.Resource("leases"), tunnel.TunnelLeaseName(key), errors.New("changed"))
	for name, tc := range map[string]struct {
		lease *coordinationv1.Lease
		funcs interceptor.Funcs
	}{
		"close request": {
			lease: tunnelLease(key, now, "10.0.0.8:8090"),
			funcs: interceptor.Funcs{Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
				return conflict
			}},
		},
		"expired delete": {
			lease: tunnelLease(key, now.Add(-time.Hour), "10.0.0.8:8090"),
			funcs: interceptor.Funcs{Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
				return conflict
			}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newLifecycleClient(t, deletingServer(), tc.lease)
			leases := interceptor.NewClient(c.(client.WithWatch), tc.funcs)
			r := newReconciler(&fakeRegistry{obs: map[string]tunnel.TunnelObservation{key: observed(t, c, key, now)}}, now)
			r.leases = leases
			res, err := r.reconcileEdge(context.Background(), c, getLinuxServer(t, c), testCluster)
			if err != nil {
				t.Fatalf("a conflict is not an error: %v", err)
			}
			if res.RequeueAfter != minLeaseRequeue {
				t.Fatalf("RequeueAfter = %v, want %v", res.RequeueAfter, minLeaseRequeue)
			}
			if !controllerutil.ContainsFinalizer(getLinuxServer(t, c), Finalizer) {
				t.Fatal("the finalizer went on a conflict")
			}
		})
	}
}

// A socket that outlived its lease is still closed when its edge goes.
func TestFinalizeClosesALocalTunnelWithoutALease(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
	c := newLifecycleClient(t, deletingServer())
	conns := &fakeConns{local: map[string]bool{key: true}}
	r := newReconciler(&fakeRegistry{}, now)
	r.conns, r.leases = conns, c
	if _, err := r.reconcileEdge(context.Background(), c, getLinuxServer(t, c), testCluster); err != nil {
		t.Fatal(err)
	}
	if len(conns.closed) != 1 {
		t.Fatal("the local socket of a deleted edge with no lease was left open")
	}
	if controllerutil.ContainsFinalizer(getLinuxServer(t, c), Finalizer) {
		t.Fatal("the finalizer was held with no lease to wait for")
	}
}
