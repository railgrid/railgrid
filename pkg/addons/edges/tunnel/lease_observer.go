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
	"fmt"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TunnelObservation is what the registry Lease says about one edge's tunnel.
// It is the ONLY liveness input to the edge lifecycle reconciler: the tunnel
// handler no longer writes connectivity to Edge status, it only claims and
// renews the lease, and the reconciler derives status from it.
type TunnelObservation struct {
	// Held is true when a lease exists, names a holder, and was renewed within
	// RegistryLeaseTTL — i.e. some replica terminates a live tunnel for the edge.
	Held bool
	// Holder is the lease holder identity: the relay address of the replica
	// that terminates the tunnel. Set whenever a lease exists, fresh or not.
	Holder string
	// RenewTime is the lease's last renewal (zero when there is no lease). While
	// Held it is the edge's liveness timestamp (status.lastHeartbeatTime).
	RenewTime time.Time
	// ExpiresAt is RenewTime + RegistryLeaseTTL: when a lease that stops being
	// renewed stops counting as held. Zero when there is no lease.
	ExpiresAt time.Time
	// Hostname is the hostname the agent reported when it opened the tunnel,
	// "" when it reported none or there is no lease.
	Hostname string
	// Lease is the lease itself, nil when there is none.
	Lease *coordinationv1.Lease
}

// LeaseObserver reads tunnel liveness from the registry Leases through a
// controller-runtime reader over the add-on workspace — normally the local
// manager's cache-backed client, so reconciles triggered by a Lease watch read
// the same informer that fired them. It is correct at any replica count: every
// replica reads the same leases, whichever one terminates the tunnel.
type LeaseObserver struct {
	reader client.Reader
	now    func() time.Time
}

// NewLeaseObserver returns an observer reading Leases via reader, which must
// address the add-on workspace (where Registry writes them).
func NewLeaseObserver(reader client.Reader) *LeaseObserver {
	return &LeaseObserver{reader: reader, now: time.Now}
}

// Observe returns the lease-derived liveness of the tunnel for key. A missing
// lease is a valid observation (not held), not an error, and so is a lease
// under the key's name that names another key: the key carries the edge's
// UID, and a tunnel is never the tunnel of an edge it was not opened for.
func (o *LeaseObserver) Observe(ctx context.Context, key string) (TunnelObservation, error) {
	lease := &coordinationv1.Lease{}
	err := o.reader.Get(ctx, client.ObjectKey{Namespace: RegistryNamespace, Name: TunnelLeaseName(key)}, lease)
	if apierrors.IsNotFound(err) {
		return TunnelObservation{}, nil
	}
	if err != nil {
		return TunnelObservation{}, fmt.Errorf("reading tunnel lease for %s: %w", key, err)
	}
	if lease.Annotations[TunnelLeaseKeyAnnotation] != key {
		return TunnelObservation{}, nil
	}
	obs := TunnelObservation{
		Holder:   ptr.Deref(lease.Spec.HolderIdentity, ""),
		Hostname: lease.Annotations[TunnelLeaseHostnameAnnotation],
		Lease:    lease,
	}
	if lease.Spec.RenewTime != nil {
		obs.RenewTime = lease.Spec.RenewTime.Time
		obs.ExpiresAt = obs.RenewTime.Add(RegistryLeaseTTL)
	}
	obs.Held = obs.Holder != "" && leaseFreshAt(lease, o.now())
	return obs, nil
}

// RequestClose asks the replica holding lease's tunnel to close it (see
// TunnelLeaseCloseAnnotation). The holder acts on it at its next renewal; a
// lease that is gone needs nothing.
func RequestClose(ctx context.Context, c client.Client, lease *coordinationv1.Lease) error {
	if lease.Annotations[TunnelLeaseCloseAnnotation] != "" {
		return nil
	}
	patch := client.MergeFromWithOptions(lease.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if lease.Annotations == nil {
		lease.Annotations = map[string]string{}
	}
	lease.Annotations[TunnelLeaseCloseAnnotation] = "true"
	if err := c.Patch(ctx, lease, patch); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("asking the holder of lease %s to close its tunnel: %w", lease.Name, err)
	}
	return nil
}

// DeleteExpired deletes a registry lease that has expired at now, and only
// that lease as it was read: a holder that renewed or claimed it in between
// makes the delete fail its precondition rather than drop a live claim. It
// reports whether the lease is gone.
func DeleteExpired(ctx context.Context, c client.Client, lease *coordinationv1.Lease, now time.Time) (bool, error) {
	if leaseFreshAt(lease, now) {
		return false, nil
	}
	uid, rv := lease.UID, lease.ResourceVersion
	err := c.Delete(ctx, lease, client.Preconditions{UID: &uid, ResourceVersion: &rv})
	switch {
	case err == nil, apierrors.IsNotFound(err):
		return true, nil
	case apierrors.IsConflict(err):
		return false, nil
	default:
		return false, fmt.Errorf("deleting expired lease %s: %w", lease.Name, err)
	}
}
