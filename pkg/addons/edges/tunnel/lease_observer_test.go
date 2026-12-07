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

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestLeaseObserverDerivesLivenessFromTheRegistryLease(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := coordinationv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	const key = "linuxservers/cl-1/edge-1/uid-1"
	lease := func(renew time.Time, holder string, annotated ...string) *coordinationv1.Lease {
		named := key
		if len(annotated) > 0 {
			named = annotated[0]
		}
		rt := metav1.NewMicroTime(renew)
		return &coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{
				Name: TunnelLeaseName(key), Namespace: RegistryNamespace,
				Labels:      map[string]string{TunnelLeaseLabel: "true"},
				Annotations: map[string]string{TunnelLeaseKeyAnnotation: named, TunnelLeaseHostnameAnnotation: "box.local"},
			},
			Spec: coordinationv1.LeaseSpec{HolderIdentity: ptr.To(holder), RenewTime: &rt},
		}
	}

	cases := map[string]struct {
		objs     []client.Object
		wantHeld bool
		wantAddr string
		wantNone bool
	}{
		"fresh":        {objs: []client.Object{lease(now.Add(-30*time.Second), "10.0.0.1:8090")}, wantHeld: true, wantAddr: "10.0.0.1:8090"},
		"expired":      {objs: []client.Object{lease(now.Add(-RegistryLeaseTTL-time.Second), "10.0.0.1:8090")}, wantHeld: false, wantAddr: "10.0.0.1:8090"},
		"no holder":    {objs: []client.Object{lease(now, "")}, wantHeld: false},
		"missing":      {wantHeld: false},
		"other tunnel": {objs: []client.Object{lease(now, "10.0.0.1:8090")}, wantHeld: true, wantAddr: "10.0.0.1:8090"},
		// A lease under the key's name that records another key is not this
		// edge's tunnel.
		"another key": {objs: []client.Object{lease(now, "10.0.0.1:8090", "linuxservers/cl-1/edge-1/uid-0")}, wantHeld: false, wantNone: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objs...).Build()
			o := NewLeaseObserver(c)
			o.now = func() time.Time { return now }

			obs, err := o.Observe(context.Background(), key)
			if err != nil {
				t.Fatalf("observe: %v", err)
			}
			if obs.Held != tc.wantHeld || obs.Holder != tc.wantAddr {
				t.Fatalf("observation = %+v, want held=%v holder=%q", obs, tc.wantHeld, tc.wantAddr)
			}
			if len(tc.objs) > 0 && !tc.wantNone {
				if obs.Hostname != "box.local" || obs.Lease == nil {
					t.Fatalf("hostname/lease = %q/%v, want what the lease records", obs.Hostname, obs.Lease)
				}
				if obs.RenewTime.IsZero() || !obs.ExpiresAt.Equal(obs.RenewTime.Add(RegistryLeaseTTL)) {
					t.Fatalf("renew/expiry = %v/%v", obs.RenewTime, obs.ExpiresAt)
				}
			} else if !obs.RenewTime.IsZero() || !obs.ExpiresAt.IsZero() {
				t.Fatalf("missing lease reported times %+v", obs)
			}

			// A different edge's key, the same name's next incarnation included,
			// never resolves to this lease.
			if other, err := o.Observe(context.Background(), "linuxservers/cl-1/edge-1/uid-2"); err != nil || other.Held {
				t.Fatalf("foreign key observation = %+v, %v", other, err)
			}
		})
	}
}

// The registry's own freshness rule and the observer's must agree, or the data
// plane and the edge status could disagree about the same lease.
func TestLeaseObserverAgreesWithRegistryFreshness(t *testing.T) {
	now := time.Now()
	for _, age := range []time.Duration{0, RegistryLeaseTTL, RegistryLeaseTTL + time.Millisecond, time.Hour} {
		rt := metav1.NewMicroTime(now.Add(-age))
		lease := &coordinationv1.Lease{Spec: coordinationv1.LeaseSpec{RenewTime: &rt}}
		r := &Registry{now: func() time.Time { return now }}
		if r.leaseFresh(lease) != leaseFreshAt(lease, now) {
			t.Fatalf("age %v: registry and observer disagree", age)
		}
	}
}

func TestParseEdgeConnKey(t *testing.T) {
	res, cl, name, uid, ok := ParseEdgeConnKey(EdgeConnKey("linuxservers", "cl-1", "edge-1", "uid-1"))
	if !ok || res != "linuxservers" || cl != "cl-1" || name != "edge-1" || uid != "uid-1" {
		t.Fatalf("parse = %q/%q/%q/%q/%v", res, cl, name, uid, ok)
	}
	for _, bad := range []string{"", "a/b", "a/b/c", "a/b/c/d/e", "/b/c/d", "a//c/d", "a/b/c/", EdgeConnKey("a", "b", "c", "")} {
		if _, _, _, _, ok := ParseEdgeConnKey(bad); ok {
			t.Fatalf("%q parsed as a conn key", bad)
		}
	}
}

// DeleteExpired removes an expired lease, and leaves a fresh one, or one
// renewed after it was read, in place.
func TestDeleteExpired(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := coordinationv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	lease := func(name string, renew time.Time) *coordinationv1.Lease {
		rt := metav1.NewMicroTime(renew)
		return &coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: RegistryNamespace},
			Spec:       coordinationv1.LeaseSpec{HolderIdentity: ptr.To("10.0.0.1:8090"), RenewTime: &rt},
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		lease("fresh", now), lease("expired", now.Add(-RegistryLeaseTTL-time.Second)), lease("renewed", now.Add(-time.Hour)),
	).Build()
	read := func(name string) *coordinationv1.Lease {
		l := &coordinationv1.Lease{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: RegistryNamespace, Name: name}, l); err != nil {
			t.Fatal(err)
		}
		return l
	}

	if gone, err := DeleteExpired(ctx, c, read("fresh"), now); err != nil || gone {
		t.Fatalf("fresh lease: gone=%v err=%v", gone, err)
	}
	if gone, err := DeleteExpired(ctx, c, read("expired"), now); err != nil || !gone {
		t.Fatalf("expired lease: gone=%v err=%v", gone, err)
	}
	stale := read("renewed")
	renewed := stale.DeepCopy()
	rt := metav1.NewMicroTime(now)
	renewed.Spec.RenewTime = &rt
	if err := c.Update(ctx, renewed); err != nil {
		t.Fatal(err)
	}
	if gone, err := DeleteExpired(ctx, c, stale, now); err != nil || gone {
		t.Fatalf("a lease renewed after it was read: gone=%v err=%v", gone, err)
	}
	read("renewed")
}

// RequestClose marks the lease for its holder, once.
func TestRequestClose(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := coordinationv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: "edge-tunnel-x", Namespace: RegistryNamespace}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(lease).Build()
	got := &coordinationv1.Lease{}
	_ = c.Get(ctx, client.ObjectKeyFromObject(lease), got)
	if err := RequestClose(ctx, c, got); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(ctx, client.ObjectKeyFromObject(lease), got)
	if got.Annotations[TunnelLeaseCloseAnnotation] == "" {
		t.Fatalf("no close request on %v", got.Annotations)
	}
	if err := RequestClose(ctx, c, got); err != nil {
		t.Fatalf("a second request: %v", err)
	}
}
