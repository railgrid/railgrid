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
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
)

const (
	testCluster = "1ngen6o0so3jwz2h"
	testEdge    = "build-01"
	testUID     = types.UID("uid-1")
)

// fakeConns is the ConnManager slice, recording what it was asked to close.
type fakeConns struct {
	local  map[string]bool
	closed []string
}

func (f *fakeConns) OnChange(func(string)) {}

func (f *fakeConns) CloseLocal(key string) bool {
	if !f.local[key] {
		return false
	}
	f.closed = append(f.closed, key)
	return true
}

// fakeRegistry is a TunnelRegistry with a scripted observation per key.
type fakeRegistry struct {
	obs map[string]tunnel.TunnelObservation
}

func (f *fakeRegistry) Observe(_ context.Context, key string) (tunnel.TunnelObservation, error) {
	return f.obs[key], nil
}

func heldAt(renew time.Time, holder string) tunnel.TunnelObservation {
	return tunnel.TunnelObservation{Held: true, Holder: holder, RenewTime: renew, ExpiresAt: renew.Add(tunnel.RegistryLeaseTTL)}
}

func newLifecycleClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := edgesv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := coordinationv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(&edgesv1alpha1.LinuxServer{}, &edgesv1alpha1.MacOSServer{}, &edgesv1alpha1.WindowsServer{}).
		Build()
}

func linuxServer(mutate ...func(*edgesv1alpha1.LinuxServer)) *edgesv1alpha1.LinuxServer {
	ls := &edgesv1alpha1.LinuxServer{
		ObjectMeta: metav1.ObjectMeta{Name: testEdge, UID: testUID, Finalizers: []string{Finalizer}},
	}
	ls.Status.URL = "/clusters/" + testCluster + "/apis/edges.railgrid.ai/v1alpha1/linuxservers/" + testEdge + "/ssh"
	for _, m := range mutate {
		m(ls)
	}
	return ls
}

func newReconciler(reg TunnelRegistry, now time.Time) *Reconciler {
	return &Reconciler{
		registry: reg,
		conns:    &fakeConns{},
		newObj:   func() edgesv1alpha1.Connectable { return &edgesv1alpha1.LinuxServer{} },
		resource: edgesv1alpha1.LinuxServerResource,
		now:      func() time.Time { return now },
	}
}

func getLinuxServer(t *testing.T, c client.Client) *edgesv1alpha1.LinuxServer {
	t.Helper()
	ls := &edgesv1alpha1.LinuxServer{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: testEdge}, ls); err != nil {
		t.Fatal(err)
	}
	return ls
}

func TestFreshLeaseConnectsAndRegistersTheEdge(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	renew := now.Add(-20 * time.Second).Add(123 * time.Microsecond)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
	reg := &fakeRegistry{obs: map[string]tunnel.TunnelObservation{key: heldAt(renew, "10.0.0.7:8090")}}

	c := newLifecycleClient(t, linuxServer(func(ls *edgesv1alpha1.LinuxServer) {
		ls.Status.Phase = edgesv1alpha1.ConnectionPhaseScheduling
		ls.Status.AgentVersion = "v1.2.3" // agent-owned, must survive
		meta.SetStatusCondition(&ls.Status.Conditions, metav1.Condition{
			Type: edgesv1alpha1.ConnectionConditionRegistered, Status: metav1.ConditionFalse, Reason: "AwaitingAgent",
		})
	}))
	r := newReconciler(reg, now)

	res, err := r.reconcileEdge(context.Background(), c, getLinuxServer(t, c), testCluster)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	got := getLinuxServer(t, c)
	if !got.Status.Connected || got.Status.Phase != edgesv1alpha1.ConnectionPhaseReady {
		t.Fatalf("status = connected:%v phase:%q, want connected Ready", got.Status.Connected, got.Status.Phase)
	}
	if got.Status.LastHeartbeatTime == nil || !got.Status.LastHeartbeatTime.Time.Equal(renew.Truncate(time.Second)) {
		t.Fatalf("lastHeartbeatTime = %v, want lease renewTime %v", got.Status.LastHeartbeatTime, renew.Truncate(time.Second))
	}
	if !meta.IsStatusConditionTrue(got.Status.Conditions, edgesv1alpha1.ConnectionConditionRegistered) {
		t.Fatalf("Registered condition not True: %+v", got.Status.Conditions)
	}
	if got.Status.AgentVersion != "v1.2.3" {
		t.Fatalf("agent-owned agentVersion clobbered: %q", got.Status.AgentVersion)
	}
	// Re-check is scheduled at lease expiry, not on a fixed 30s tick.
	wantRequeue := renew.Add(tunnel.RegistryLeaseTTL).Sub(now) + leaseExpirySlack
	if res.RequeueAfter != wantRequeue {
		t.Fatalf("RequeueAfter = %v, want lease expiry %v", res.RequeueAfter, wantRequeue)
	}
}

func TestLeaseRenewalOnlyPatchesTheHeartbeat(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	first := now.Add(-40 * time.Second)
	second := now.Add(-10 * time.Second)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
	reg := &fakeRegistry{obs: map[string]tunnel.TunnelObservation{key: heldAt(second, "10.0.0.7:8090")}}

	firstHB := metav1.NewTime(first)
	c := newLifecycleClient(t, linuxServer(func(ls *edgesv1alpha1.LinuxServer) {
		ls.Status.Connected = true
		ls.Status.Phase = edgesv1alpha1.ConnectionPhaseReady
		ls.Status.LastHeartbeatTime = &firstHB
		ls.Status.Labels = map[string]string{"zone": "a"} // agent-owned
		ls.Status.Hostname = "build-01.local"             // recorded from an earlier lease
		meta.SetStatusCondition(&ls.Status.Conditions, metav1.Condition{
			Type: edgesv1alpha1.ConnectionConditionRegistered, Status: metav1.ConditionTrue, Reason: "AgentRegistered",
		})
	}))
	before := getLinuxServer(t, c)
	registeredBefore := meta.FindStatusCondition(before.Status.Conditions, edgesv1alpha1.ConnectionConditionRegistered)

	if _, err := newReconciler(reg, now).reconcileEdge(context.Background(), c, before, testCluster); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	got := getLinuxServer(t, c)
	if got.Status.LastHeartbeatTime == nil || !got.Status.LastHeartbeatTime.Time.Equal(second) {
		t.Fatalf("lastHeartbeatTime = %v, want %v", got.Status.LastHeartbeatTime, second)
	}
	if got.Status.Labels["zone"] != "a" || got.Status.Hostname != "build-01.local" {
		t.Fatalf("fields owned by others were clobbered: labels=%v hostname=%q", got.Status.Labels, got.Status.Hostname)
	}
	registeredAfter := meta.FindStatusCondition(got.Status.Conditions, edgesv1alpha1.ConnectionConditionRegistered)
	if registeredAfter == nil || !registeredAfter.LastTransitionTime.Equal(&registeredBefore.LastTransitionTime) {
		t.Fatalf("Registered condition was rewritten on a heartbeat-only change: %+v", registeredAfter)
	}

	// A second reconcile with the same lease is a no-op: nothing to patch.
	if _, err := newReconciler(reg, now).reconcileEdge(context.Background(), c, got, testCluster); err != nil {
		t.Fatalf("idempotent reconcile: %v", err)
	}
	if again := getLinuxServer(t, c); again.ResourceVersion != got.ResourceVersion {
		t.Fatalf("resourceVersion moved %s -> %s on an unchanged lease", got.ResourceVersion, again.ResourceVersion)
	}
}

func TestExpiredOrMissingLeaseDisconnectsButKeepsHistory(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	lastSeen := now.Add(-5 * time.Minute)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
	for name, obs := range map[string]tunnel.TunnelObservation{
		"expired": {Held: false, Holder: "10.0.0.7:8090", RenewTime: lastSeen, ExpiresAt: lastSeen.Add(tunnel.RegistryLeaseTTL)},
		"missing": {},
	} {
		t.Run(name, func(t *testing.T) {
			reg := &fakeRegistry{obs: map[string]tunnel.TunnelObservation{key: obs}}
			hb := metav1.NewTime(lastSeen)
			c := newLifecycleClient(t, linuxServer(func(ls *edgesv1alpha1.LinuxServer) {
				ls.Status.Connected = true
				ls.Status.Phase = edgesv1alpha1.ConnectionPhaseReady
				ls.Status.LastHeartbeatTime = &hb
				meta.SetStatusCondition(&ls.Status.Conditions, metav1.Condition{
					Type: edgesv1alpha1.ConnectionConditionRegistered, Status: metav1.ConditionTrue, Reason: "AgentRegistered",
				})
			}))

			res, err := newReconciler(reg, now).reconcileEdge(context.Background(), c, getLinuxServer(t, c), testCluster)
			if err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			got := getLinuxServer(t, c)
			if got.Status.Connected || got.Status.Phase != edgesv1alpha1.ConnectionPhaseDisconnected {
				t.Fatalf("status = connected:%v phase:%q, want Disconnected", got.Status.Connected, got.Status.Phase)
			}
			if got.Status.LastHeartbeatTime == nil || !got.Status.LastHeartbeatTime.Time.Equal(lastSeen) {
				t.Fatalf("lastHeartbeatTime = %v, want last-seen %v preserved", got.Status.LastHeartbeatTime, lastSeen)
			}
			if !meta.IsStatusConditionTrue(got.Status.Conditions, edgesv1alpha1.ConnectionConditionRegistered) {
				t.Fatal("Registered must stay True across a disconnect")
			}
			if res.RequeueAfter != lifecycleResync {
				t.Fatalf("RequeueAfter = %v, want safety resync %v", res.RequeueAfter, lifecycleResync)
			}
		})
	}
}

func TestNeverConnectedEdgeKeepsItsPhase(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	c := newLifecycleClient(t, linuxServer(func(ls *edgesv1alpha1.LinuxServer) {
		ls.Status.Phase = edgesv1alpha1.ConnectionPhaseScheduling
	}))
	before := getLinuxServer(t, c)

	if _, err := newReconciler(&fakeRegistry{}, now).reconcileEdge(context.Background(), c, before, testCluster); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := getLinuxServer(t, c)
	if got.ResourceVersion != before.ResourceVersion {
		t.Fatalf("a never-connected edge was written to: %+v", got.Status)
	}
	if got.Status.Phase != edgesv1alpha1.ConnectionPhaseScheduling || meta.FindStatusCondition(got.Status.Conditions, edgesv1alpha1.ConnectionConditionRegistered) != nil {
		t.Fatalf("status = %+v, want Scheduling with no Registered condition", got.Status)
	}
}

// A new edge gets the finalizer and its URL before any tunnel: the URL is a
// function of where the edge is, not of a connection.
func TestNewEdgeGetsFinalizerAndURL(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	c := newLifecycleClient(t, &edgesv1alpha1.LinuxServer{ObjectMeta: metav1.ObjectMeta{Name: testEdge, UID: testUID}})
	if _, err := newReconciler(&fakeRegistry{}, now).reconcileEdge(context.Background(), c, getLinuxServer(t, c), testCluster); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := getLinuxServer(t, c)
	if !controllerutil.ContainsFinalizer(got, Finalizer) {
		t.Fatalf("finalizers = %v", got.Finalizers)
	}
	if want := "/clusters/" + testCluster + "/apis/edges.railgrid.ai/v1alpha1/linuxservers/" + testEdge + "/ssh"; got.Status.URL != want {
		t.Fatalf("URL = %q, want %q", got.Status.URL, want)
	}
}

// The hostname the agent reported rides the lease into status.
func TestHostnameComesFromTheLease(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	key := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)
	obs := heldAt(now.Add(-time.Second), "10.0.0.7:8090")
	obs.Hostname = "box.local"
	reg := &fakeRegistry{obs: map[string]tunnel.TunnelObservation{key: obs}}
	c := newLifecycleClient(t, linuxServer())
	if _, err := newReconciler(reg, now).reconcileEdge(context.Background(), c, getLinuxServer(t, c), testCluster); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := getLinuxServer(t, c); got.Status.Hostname != "box.local" {
		t.Fatalf("hostname = %q", got.Status.Hostname)
	}
}

// What the agent says about its harnesses is unknown while it is away.
func TestHarnessReadyGoesUnknownWithoutATunnel(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	c := newLifecycleClient(t, linuxServer(func(ls *edgesv1alpha1.LinuxServer) {
		ls.Status.Connected = true
		ls.Status.Phase = edgesv1alpha1.ConnectionPhaseReady
		meta.SetStatusCondition(&ls.Status.Conditions, metav1.Condition{
			Type: edgesv1alpha1.LinuxServerConditionHarnessReady, Status: metav1.ConditionTrue, Reason: "RunnerReady",
		})
	}))
	if _, err := newReconciler(&fakeRegistry{}, now).reconcileEdge(context.Background(), c, getLinuxServer(t, c), testCluster); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := getLinuxServer(t, c)
	if cond := meta.FindStatusCondition(got.Status.Conditions, edgesv1alpha1.LinuxServerConditionHarnessReady); cond == nil || cond.Status != metav1.ConditionUnknown {
		t.Fatalf("HarnessReady = %+v, want Unknown", cond)
	}
	if got.Status.Connected || got.Status.Phase != edgesv1alpha1.ConnectionPhaseDisconnected {
		t.Fatalf("status = connected:%v phase:%q", got.Status.Connected, got.Status.Phase)
	}
}

// A recreated edge of the same name is not connected by its predecessor's
// tunnel: the lease is keyed by the UID.
func TestRecreatedEdgeIsNotConnectedByItsPredecessorsTunnel(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	old := tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, "uid-0")
	reg := &fakeRegistry{obs: map[string]tunnel.TunnelObservation{old: heldAt(now, "10.0.0.7:8090")}}
	c := newLifecycleClient(t, linuxServer())
	if _, err := newReconciler(reg, now).reconcileEdge(context.Background(), c, getLinuxServer(t, c), testCluster); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := getLinuxServer(t, c); got.Status.Connected {
		t.Fatal("the predecessor's tunnel connected the new edge")
	}
}

func TestLeaseMapsToItsEdgeAndOnlyItsKind(t *testing.T) {
	r := newReconciler(&fakeRegistry{}, time.Now())
	lease := func(key string) *coordinationv1.Lease {
		return &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{
			Name:        tunnel.TunnelLeaseName(key),
			Namespace:   tunnel.RegistryNamespace,
			Labels:      map[string]string{tunnel.TunnelLeaseLabel: "true"},
			Annotations: map[string]string{tunnel.TunnelLeaseKeyAnnotation: key},
		}}
	}

	reqs := r.mapLease(context.Background(), lease(tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)))
	if len(reqs) != 1 || reqs[0].Name != testEdge || string(reqs[0].ClusterName) != testCluster || reqs[0].Namespace != "" {
		t.Fatalf("mapped requests = %+v, want one for %s in %s", reqs, testEdge, testCluster)
	}
	for _, key := range []string{
		tunnel.EdgeConnKey(edgesv1alpha1.KubernetesClusterResource, testCluster, testEdge, testUID), // another kind's controller
		"garbage",
		"",
	} {
		if got := r.mapLease(context.Background(), lease(key)); len(got) != 0 {
			t.Fatalf("key %q mapped to %+v, want nothing", key, got)
		}
	}
	// The local ConnManager notification path shares the mapping.
	if req, ok := r.requestForKey(tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)); !ok || req.Name != testEdge {
		t.Fatalf("requestForKey = %+v/%v", req, ok)
	}
}

func TestConnectivityPatchCarriesOnlyChangedOwnedFields(t *testing.T) {
	hb := metav1.NewTime(time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC))
	current := &edgesv1alpha1.ConnectionStatus{Connected: true, Phase: edgesv1alpha1.ConnectionPhaseReady, LastHeartbeatTime: &hb, AgentVersion: "v1"}

	if p := connectivityPatch(current, current); p != nil {
		t.Fatalf("unchanged status produced patch %s", p)
	}
	desired := *current
	desired.Connected = false
	desired.Phase = edgesv1alpha1.ConnectionPhaseDisconnected
	desired.AgentVersion = "v2" // not ours: must never be patched
	got := string(connectivityPatch(current, &desired))
	if got != `{"status":{"connected":false,"phase":"Disconnected"}}` {
		t.Fatalf("patch = %s", got)
	}
}

// A Mac is connected by its own lease, and the agent's harness report on it
// survives the lifecycle's write.
func TestMacOSServerConnectsOnItsOwnLease(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	renew := now.Add(-5 * time.Second)
	key := tunnel.EdgeConnKey(edgesv1alpha1.MacOSServerResource, testCluster, testEdge, testUID)
	reg := &fakeRegistry{obs: map[string]tunnel.TunnelObservation{key: heldAt(renew, "10.0.0.7:8090")}}
	mac := &edgesv1alpha1.MacOSServer{ObjectMeta: metav1.ObjectMeta{Name: testEdge, UID: testUID}}
	mac.Status.Harnesses = []edgesv1alpha1.HarnessStatus{{Name: edgesv1alpha1.HarnessClaude, Detected: true, Enabled: true, Ready: true}}
	c := newLifecycleClient(t, mac, linuxServer())
	r := &Reconciler{
		registry: reg,
		conns:    &fakeConns{},
		newObj:   func() edgesv1alpha1.Connectable { return &edgesv1alpha1.MacOSServer{} },
		resource: edgesv1alpha1.MacOSServerResource,
		now:      func() time.Time { return now },
	}

	current := &edgesv1alpha1.MacOSServer{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: testEdge}, current); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcileEdge(context.Background(), c, current, testCluster); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := &edgesv1alpha1.MacOSServer{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: testEdge}, got); err != nil {
		t.Fatal(err)
	}
	if !got.Status.Connected || got.Status.Phase != edgesv1alpha1.ConnectionPhaseReady {
		t.Fatalf("Mac status = connected:%v phase:%q, want connected Ready", got.Status.Connected, got.Status.Phase)
	}
	if len(got.Status.Harnesses) != 1 || !got.Status.Harnesses[0].Ready {
		t.Fatalf("the agent's harness report was lost: %+v", got.Status.Harnesses)
	}
	if linux := getLinuxServer(t, c); linux.Status.Connected {
		t.Fatal("the Mac's lease connected the Linux server of the same name")
	}
	if reqs := r.mapLease(context.Background(), &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{
		Name: tunnel.TunnelLeaseName(key), Namespace: tunnel.RegistryNamespace,
		Annotations: map[string]string{tunnel.TunnelLeaseKeyAnnotation: tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)},
	}}); len(reqs) != 0 {
		t.Fatalf("a Linux server's lease mapped to the Mac: %+v", reqs)
	}
}

// A Windows host is connected by its own lease, and the agent's harness report
// on it survives the lifecycle's write.
func TestWindowsServerConnectsOnItsOwnLease(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	renew := now.Add(-5 * time.Second)
	key := tunnel.EdgeConnKey(edgesv1alpha1.WindowsServerResource, testCluster, testEdge, testUID)
	reg := &fakeRegistry{obs: map[string]tunnel.TunnelObservation{key: heldAt(renew, "10.0.0.7:8090")}}
	win := &edgesv1alpha1.WindowsServer{ObjectMeta: metav1.ObjectMeta{Name: testEdge, UID: testUID}}
	win.Status.Harnesses = []edgesv1alpha1.HarnessStatus{{Name: edgesv1alpha1.HarnessClaude, Detected: true, Enabled: true, Ready: true}}
	c := newLifecycleClient(t, win, linuxServer())
	r := &Reconciler{
		registry: reg,
		conns:    &fakeConns{},
		newObj:   func() edgesv1alpha1.Connectable { return &edgesv1alpha1.WindowsServer{} },
		resource: edgesv1alpha1.WindowsServerResource,
		now:      func() time.Time { return now },
	}

	current := &edgesv1alpha1.WindowsServer{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: testEdge}, current); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcileEdge(context.Background(), c, current, testCluster); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := &edgesv1alpha1.WindowsServer{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: testEdge}, got); err != nil {
		t.Fatal(err)
	}
	if !got.Status.Connected || got.Status.Phase != edgesv1alpha1.ConnectionPhaseReady {
		t.Fatalf("Windows status = connected:%v phase:%q, want connected Ready", got.Status.Connected, got.Status.Phase)
	}
	if len(got.Status.Harnesses) != 1 || !got.Status.Harnesses[0].Ready {
		t.Fatalf("the agent's harness report was lost: %+v", got.Status.Harnesses)
	}
	if linux := getLinuxServer(t, c); linux.Status.Connected {
		t.Fatal("the Windows lease connected the Linux server of the same name")
	}
	if reqs := r.mapLease(context.Background(), &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{
		Name: tunnel.TunnelLeaseName(key), Namespace: tunnel.RegistryNamespace,
		Annotations: map[string]string{tunnel.TunnelLeaseKeyAnnotation: tunnel.EdgeConnKey(edgesv1alpha1.LinuxServerResource, testCluster, testEdge, testUID)},
	}}); len(reqs) != 0 {
		t.Fatalf("a Linux server's lease mapped to the Windows host: %+v", reqs)
	}
}
