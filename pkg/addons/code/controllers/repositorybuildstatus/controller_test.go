/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package repositorybuildstatus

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

// A settled request is kept for its retention after completion, then
// deleted by the controller rather than by whoever asked for it.
func TestSettledRequestExpires(t *testing.T) {
	ctx := context.Background()
	completed := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	bs := &codev1alpha1.RepositoryBuildStatus{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-build"},
		Spec:       codev1alpha1.RepositoryBuildStatusSpec{RepositoryRef: "demo", WorkflowFileName: "build.yaml"},
		Status:     codev1alpha1.RepositoryBuildStatusStatus{Phase: codev1alpha1.RepositoryBuildStatusPhaseSucceeded, CompletedAt: &metav1.Time{Time: completed}},
	}
	c := fake.NewClientBuilder().WithScheme(codescheme.NewScheme()).WithStatusSubresource(&codev1alpha1.RepositoryBuildStatus{}).WithObjects(bs).Build()
	now := completed.Add(time.Minute)
	r := &Reconciler{Manager: fakeManager{c: c}, Now: func() time.Time { return now }}
	req := mcreconcile.Request{ClusterName: "tenant-a", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "demo-build"}}}

	result, err := r.Reconcile(ctx, req)
	if err != nil || result.RequeueAfter != buildStatusRetention-time.Minute {
		t.Fatalf("result = %+v, %v; want a requeue for the rest of the retention", result, err)
	}
	now = completed.Add(buildStatusRetention)
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKey{Name: "demo-build"}, &codev1alpha1.RepositoryBuildStatus{}); !apierrors.IsNotFound(err) {
		t.Fatalf("settled request kept past its retention: %v", err)
	}
}
