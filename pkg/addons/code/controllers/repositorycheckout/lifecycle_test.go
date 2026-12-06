/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package repositorycheckout

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/commitbundle"
)

type fakeManager struct {
	mcmanager.Manager
	c client.Client
}

func (m fakeManager) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return fakeCluster{c: m.c}, nil
}

type fakeCluster struct {
	cluster.Cluster
	c client.Client
}

func (c fakeCluster) GetClient() client.Client { return c.c }

// A settled checkout is the controller's to end: it is kept for its retention
// after completion, then deleted, and the finalizer deletes its bundle.
func TestSettledCheckoutExpiresWithItsBundle(t *testing.T) {
	ctx := context.Background()
	store, err := commitbundle.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	completed := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	checkout := &codev1alpha1.RepositoryCheckout{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-checkout", UID: "checkout-uid", Finalizers: []string{codev1alpha1.FinalizerRepositoryCheckout}},
		Spec:       codev1alpha1.RepositoryCheckoutSpec{RepositoryRef: "demo"},
		Status: codev1alpha1.RepositoryCheckoutStatus{
			Phase:       codev1alpha1.RepositoryCheckoutPhaseSucceeded,
			CompletedAt: &metav1.Time{Time: completed},
		},
	}
	// The bundle is under the name derived from the checkout's UID; an
	// identical tree another checkout read is a bundle of its own.
	bundle, err := store.PutNamed(ctx, "tenant-a", bundleName(checkout), []commitbundle.File{{Path: "README.md", Content: "# demo"}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.PutIsolated(ctx, "tenant-a", []commitbundle.File{{Path: "README.md", Content: "# demo"}})
	if err != nil {
		t.Fatal(err)
	}
	checkout.Status.BundleRef = &codev1alpha1.RepositoryCommitBundleReference{Name: bundle.Name, Digest: bundle.Digest}
	c := fake.NewClientBuilder().WithScheme(codescheme.NewScheme()).WithStatusSubresource(&codev1alpha1.RepositoryCheckout{}).WithObjects(checkout).Build()
	now := completed.Add(time.Minute)
	r := &Reconciler{Manager: fakeManager{c: c}, Bundles: store, Now: func() time.Time { return now }}
	req := mcreconcile.Request{ClusterName: "tenant-a", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "demo-checkout"}}}

	result, err := r.Reconcile(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != checkoutRetention-time.Minute {
		t.Fatalf("RequeueAfter = %s, want the rest of the retention", result.RequeueAfter)
	}

	now = completed.Add(checkoutRetention)
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	// The delete leaves the object to its finalizer.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKey{Name: "demo-checkout"}, &codev1alpha1.RepositoryCheckout{}); !apierrors.IsNotFound(err) {
		t.Fatalf("settled checkout kept past its retention: %v", err)
	}
	if _, err := store.Get(ctx, "tenant-a", bundle.Name, bundle.Digest); !commitbundle.IsNotFound(err) {
		t.Fatalf("bundle of a deleted checkout: %v, want not found", err)
	}
	if _, err := store.Get(ctx, "tenant-a", other.Name, other.Digest); err != nil {
		t.Fatalf("an identical bundle of another reader went with it: %v", err)
	}
}

// A checkout that died between storing its bundle and recording it still
// deletes the bundle: its name is derived from the checkout.
func TestUnrecordedCheckoutBundleIsDeleted(t *testing.T) {
	ctx := context.Background()
	store, err := commitbundle.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	checkout := &codev1alpha1.RepositoryCheckout{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-checkout", UID: "checkout-uid", Finalizers: []string{codev1alpha1.FinalizerRepositoryCheckout}, DeletionTimestamp: &now},
		Spec:       codev1alpha1.RepositoryCheckoutSpec{RepositoryRef: "demo"},
		Status:     codev1alpha1.RepositoryCheckoutStatus{Phase: codev1alpha1.RepositoryCheckoutPhaseRunning},
	}
	bundle, err := store.PutNamed(ctx, "tenant-a", bundleName(checkout), []commitbundle.File{{Path: "README.md", Content: "# demo"}})
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(codescheme.NewScheme()).WithStatusSubresource(&codev1alpha1.RepositoryCheckout{}).WithObjects(checkout).Build()
	r := &Reconciler{Manager: fakeManager{c: c}, Bundles: store}
	if _, err := r.Reconcile(ctx, mcreconcile.Request{ClusterName: "tenant-a", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "demo-checkout"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "tenant-a", bundle.Name, ""); !commitbundle.IsNotFound(err) {
		t.Fatalf("unrecorded bundle: %v, want not found", err)
	}
}
