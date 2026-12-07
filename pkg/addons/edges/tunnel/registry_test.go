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

package tunnel

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func testRegistry(replicaID, addr string, cs *kubefake.Clientset, now func() time.Time) *Registry {
	return &Registry{
		leases:    cs.CoordinationV1().Leases(RegistryNamespace),
		replicaID: replicaID,
		selfAddr:  addr,
		now:       now,
		cache:     map[string]registryCacheEntry{},
	}
}

func TestRegistryClaimLookupAndTakeover(t *testing.T) {
	ctx := context.Background()
	cs := kubefake.NewClientset()
	current := time.Now()
	clock := func() time.Time { return current }
	a := testRegistry("replica-a", "10.0.0.1:8090", cs, clock)
	b := testRegistry("replica-b", "10.0.0.2:8090", cs, clock)

	const key = "kubernetesclusters/cl-1/edge-1/uid-1"
	if err := a.ClaimTunnel(ctx, key, ""); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if addr, ok := b.LookupTunnel(ctx, key); !ok || addr != "10.0.0.1:8090" {
		t.Fatalf("lookup from peer = %q/%v, want owner address", addr, ok)
	}

	// The agent reconnects to B: an unconditional re-claim overwrites A —
	// the live socket is ground truth.
	if err := b.ClaimTunnel(ctx, key, ""); err != nil {
		t.Fatalf("re-claim: %v", err)
	}
	a.invalidate(key)
	if addr, ok := a.LookupTunnel(ctx, key); !ok || addr != "10.0.0.2:8090" {
		t.Fatalf("lookup after reconnect = %q/%v, want new owner", addr, ok)
	}

	// A's late disconnect cleanup must NOT erase B's newer claim.
	a.ReleaseTunnel(ctx, key)
	b.invalidate(key)
	if addr, ok := b.LookupTunnel(ctx, key); !ok || addr != "10.0.0.2:8090" {
		t.Fatalf("lookup after stale release = %q/%v, want claim intact", addr, ok)
	}

	// The owner's release drops it.
	b.ReleaseTunnel(ctx, key)
	b.invalidate(key)
	if _, ok := b.LookupTunnel(ctx, key); ok {
		t.Fatal("released tunnel still resolves")
	}
}

func TestRegistryExpiredLeasesDoNotResolve(t *testing.T) {
	ctx := context.Background()
	cs := kubefake.NewClientset()
	current := time.Now()
	clock := func() time.Time { return current }
	a := testRegistry("replica-a", "10.0.0.1:8090", cs, clock)
	b := testRegistry("replica-b", "10.0.0.2:8090", cs, clock)

	const key = "kubernetesclusters/cl-1/edge-1/uid-1"
	if err := a.ClaimTunnel(ctx, key, ""); err != nil {
		t.Fatalf("claim: %v", err)
	}
	current = current.Add(RegistryLeaseTTL + time.Second)
	if _, ok := b.LookupTunnel(ctx, key); ok {
		t.Fatal("expired tunnel lease still resolves")
	}
	if tunnels := b.ListTunnels(ctx); len(tunnels) != 0 {
		t.Fatalf("expired lease listed: %v", tunnels)
	}

	// Renewal by the owner brings it back.
	a.RenewOwned(ctx, map[string]string{key: ""}, nil)
	b.invalidate(key)
	if _, ok := b.LookupTunnel(ctx, key); !ok {
		t.Fatal("renewed tunnel lease does not resolve")
	}
}

func TestRegistryListAndPresence(t *testing.T) {
	ctx := context.Background()
	cs := kubefake.NewClientset()
	clock := time.Now
	a := testRegistry("replica-a", "10.0.0.1:8090", cs, clock)
	b := testRegistry("replica-b", "10.0.0.2:8090", cs, clock)

	_ = a.ClaimTunnel(ctx, "kubernetesclusters/cl-1/edge-1/uid-1", "")
	_ = b.ClaimTunnel(ctx, "linuxservers/cl-2/edge-2/uid-2", "")
	a.RenewOwned(ctx, nil, nil) // writes presence
	b.RenewOwned(ctx, nil, nil)

	tunnels := a.ListTunnels(ctx)
	if len(tunnels) != 2 ||
		tunnels["kubernetesclusters/cl-1/edge-1/uid-1"] != "10.0.0.1:8090" ||
		tunnels["linuxservers/cl-2/edge-2/uid-2"] != "10.0.0.2:8090" {
		t.Fatalf("ListTunnels = %v, want both claims with owner addresses", tunnels)
	}

	if addr, ok := a.ReplicaAddr(ctx, "replica-b"); !ok || addr != "10.0.0.2:8090" {
		t.Fatalf("ReplicaAddr(replica-b) = %q/%v, want peer address", addr, ok)
	}
	if addr, ok := a.ReplicaAddr(ctx, "replica-a"); !ok || addr != "10.0.0.1:8090" {
		t.Fatalf("ReplicaAddr(self) = %q/%v, want self address without a lease read", addr, ok)
	}
	if _, ok := a.ReplicaAddr(ctx, "replica-zombie"); ok {
		t.Fatal("unknown replica resolved")
	}
}

func TestSanitizeReplicaID(t *testing.T) {
	cases := map[string]bool{ // input → expect same string back
		"edges-5b8f7c9d4-x2vlp": true,
		"MacBook.local":         false,
		"":                      false,
	}
	for in, wantSame := range cases {
		got := SanitizeReplicaID(in)
		if got == "" {
			t.Fatalf("SanitizeReplicaID(%q) produced empty id", in)
		}
		if wantSame && got != in {
			t.Fatalf("SanitizeReplicaID(%q) = %q, want unchanged", in, got)
		}
		for _, c := range got {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				t.Fatalf("SanitizeReplicaID(%q) = %q contains %q", in, got, string(c))
			}
		}
	}
}

// The sweeper's renewal repairs the registry record of a socket it still
// holds: a lease that is missing (the claim on connect failed, or someone
// deleted it) or held by a peer that stopped renewing is claimed again; a
// fresh foreign claim is left to its live owner.
func TestRenewOwnedClaimsMissingAndAbandonedLeases(t *testing.T) {
	ctx := context.Background()
	cs := kubefake.NewClientset()
	current := time.Now()
	clock := func() time.Time { return current }
	a := testRegistry("replica-a", "10.0.0.1:8090", cs, clock)
	b := testRegistry("replica-b", "10.0.0.2:8090", cs, clock)
	const key = "linuxservers/cl-1/edge-1/uid-1"

	// Missing: claimed, with the hostname.
	if closing := a.RenewOwned(ctx, map[string]string{key: "box.local"}, nil); len(closing) != 0 {
		t.Fatalf("close requested for %v", closing)
	}
	lease, err := cs.CoordinationV1().Leases(RegistryNamespace).Get(ctx, TunnelLeaseName(key), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("missing lease was not claimed again: %v", err)
	}
	if ptr.Deref(lease.Spec.HolderIdentity, "") != a.SelfAddr() || lease.Annotations[TunnelLeaseHostnameAnnotation] != "box.local" ||
		lease.Annotations[TunnelLeaseKeyAnnotation] != key || lease.Labels[TunnelLeaseLabel] != TunnelLeaseValue {
		t.Fatalf("claimed lease = %+v", lease)
	}

	// A fresh foreign claim (the agent reconnected to B) is left alone.
	if err := b.ClaimTunnel(ctx, key, "box.local"); err != nil {
		t.Fatal(err)
	}
	a.RenewOwned(ctx, map[string]string{key: "box.local"}, nil)
	if addr, _ := a.lookupLive(ctx, key); addr != b.SelfAddr() {
		t.Fatalf("a fresh foreign claim was taken over: holder %q", addr)
	}

	// B stops renewing; A still has a socket, so A claims it.
	current = current.Add(RegistryLeaseTTL + time.Second)
	a.RenewOwned(ctx, map[string]string{key: "box.local"}, nil)
	if addr, ok := a.lookupLive(ctx, key); !ok || addr != a.SelfAddr() {
		t.Fatalf("an abandoned lease was not claimed: holder %q/%v", addr, ok)
	}
}

// A close request on a lease this replica holds is returned instead of
// renewed, and a fresh claim (a new tunnel) clears it.
func TestRenewOwnedReturnsCloseRequests(t *testing.T) {
	ctx := context.Background()
	cs := kubefake.NewClientset()
	current := time.Now()
	clock := func() time.Time { return current }
	a := testRegistry("replica-a", "10.0.0.1:8090", cs, clock)
	const key = "linuxservers/cl-1/edge-1/uid-1"
	if err := a.ClaimTunnel(ctx, key, ""); err != nil {
		t.Fatal(err)
	}
	leases := cs.CoordinationV1().Leases(RegistryNamespace)
	lease, _ := leases.Get(ctx, TunnelLeaseName(key), metav1.GetOptions{})
	lease.Annotations[TunnelLeaseCloseAnnotation] = "true"
	if _, err := leases.Update(ctx, lease, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	renewed := lease.Spec.RenewTime.Time

	current = current.Add(time.Minute)
	if closing := a.RenewOwned(ctx, map[string]string{key: ""}, nil); len(closing) != 1 || closing[0] != key {
		t.Fatalf("close requests = %v, want [%s]", closing, key)
	}
	lease, _ = leases.Get(ctx, TunnelLeaseName(key), metav1.GetOptions{})
	if !lease.Spec.RenewTime.Time.Equal(renewed) {
		t.Fatal("a lease asked to close was renewed")
	}

	if err := a.ClaimTunnel(ctx, key, ""); err != nil {
		t.Fatal(err)
	}
	lease, _ = leases.Get(ctx, TunnelLeaseName(key), metav1.GetOptions{})
	if _, ok := lease.Annotations[TunnelLeaseCloseAnnotation]; ok {
		t.Fatal("a fresh claim kept the close request")
	}
}

// Presence leases carry the registry label, so the lease reconciler sees and
// collects them.
func TestPresenceLeaseIsLabelled(t *testing.T) {
	ctx := context.Background()
	cs := kubefake.NewClientset()
	a := testRegistry("replica-a", "10.0.0.1:8090", cs, time.Now)
	a.RenewOwned(ctx, nil, nil)
	lease, err := cs.CoordinationV1().Leases(RegistryNamespace).Get(ctx, presenceLeasePrefix+"replica-a", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if lease.Labels[TunnelLeaseLabel] != PresenceLeaseValue {
		t.Fatalf("presence lease labels = %v", lease.Labels)
	}
}

// A tunnel that closes while a renewal pass is running must not be left
// with a lease: the pass claimed it from a snapshot, so the claim is
// released again when the tunnel is no longer held.
func TestRenewOwnedDoesNotResurrectAClosedTunnel(t *testing.T) {
	ctx := context.Background()
	cs := kubefake.NewClientset()
	a := testRegistry("replica-a", "10.0.0.1:8090", cs, time.Now)
	const key = "linuxservers/cl-1/edge-1/uid-1"

	// The snapshot still names the tunnel; its handler has since released
	// the lease (there is none) and dropped it, so held says no.
	a.RenewOwned(ctx, map[string]string{key: ""}, func(string) bool { return false })
	if _, err := cs.CoordinationV1().Leases(RegistryNamespace).Get(ctx, TunnelLeaseName(key), metav1.GetOptions{}); err == nil {
		t.Fatal("a lease was claimed for a tunnel that is gone")
	}

	// A tunnel still held keeps the claim.
	a.RenewOwned(ctx, map[string]string{key: ""}, func(string) bool { return true })
	if _, err := cs.CoordinationV1().Leases(RegistryNamespace).Get(ctx, TunnelLeaseName(key), metav1.GetOptions{}); err != nil {
		t.Fatalf("a held tunnel lost its claim: %v", err)
	}
}
