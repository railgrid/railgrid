/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package deploykey

import (
	"context"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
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
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"
)

func TestReconcileRequeuesRateLimitedHostCalls(t *testing.T) {
	for _, deleting := range []bool{false, true} {
		name := "ensure"
		if deleting {
			name = "delete"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			key := &codev1alpha1.DeployKey{
				ObjectMeta: metav1.ObjectMeta{Name: "ci", Finalizers: []string{codev1alpha1.FinalizerDeployKey}},
				Spec:       codev1alpha1.DeployKeySpec{RepositoryRef: "demo", PublicKey: "ssh-ed25519 AAAA test"},
			}
			if deleting {
				now := metav1.Now()
				key.DeletionTimestamp = &now
				key.Status.KeyID = "7"
			}
			c := fake.NewClientBuilder().
				WithScheme(codescheme.NewScheme()).
				WithStatusSubresource(&codev1alpha1.DeployKey{}).
				WithObjects(
					key,
					&codev1alpha1.Repository{ObjectMeta: metav1.ObjectMeta{Name: "demo"}, Spec: codev1alpha1.RepositorySpec{ConnectionRef: "conn", Name: "demo"}},
					&codev1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}, Spec: codev1alpha1.ConnectionSpec{Provider: codev1alpha1.ProviderGitHub, SecretRef: codev1alpha1.LocalSecretReference{Name: "credential", Namespace: "default", Key: "token"}}},
					&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}, Data: map[string][]byte{"token": []byte("test-token")}},
				).
				Build()
			registry := backend.NewRegistry()
			if err := registry.Register(&fakeBackend{err: &backend.RateLimitError{RetryAt: time.Now().Add(time.Minute)}}); err != nil {
				t.Fatal(err)
			}
			r := &Reconciler{Manager: fakeManager{c: c}, Backends: registry}

			result, err := r.Reconcile(ctx, mcreconcile.Request{ClusterName: "tenant-a", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "ci"}}})
			if err != nil {
				t.Fatalf("Reconcile returned error: %v", err)
			}
			if result.RequeueAfter < 50*time.Second || result.RequeueAfter > time.Minute {
				t.Fatalf("RequeueAfter = %s, want until the reset (~1m)", result.RequeueAfter)
			}
			var got codev1alpha1.DeployKey
			if err := c.Get(ctx, client.ObjectKey{Name: "ci"}, &got); err != nil {
				t.Fatalf("get DeployKey (finalizer must be kept): %v", err)
			}
			if ready := apimeta.FindStatusCondition(got.Status.Conditions, codev1alpha1.ConditionReady); ready == nil || ready.Status != metav1.ConditionFalse || ready.Reason != codev1alpha1.ReasonRateLimited {
				t.Fatalf("Ready = %+v, want False/RateLimited", ready)
			}
		})
	}
}

type fakeManager struct {
	mcmanager.Manager
	c   client.Client
	api client.Reader
}

func (m fakeManager) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return fakeCluster{c: m.c, api: m.api}, nil
}

type fakeCluster struct {
	cluster.Cluster
	c   client.Client
	api client.Reader
}

func (c fakeCluster) GetClient() client.Client { return c.c }

// GetAPIReader is the uncached reader; a test that models a lagging cache
// hands the reconciler a client that differs from it.
func (c fakeCluster) GetAPIReader() client.Reader {
	if c.api != nil {
		return c.api
	}
	return c.c
}

type fakeBackend struct {
	backend.GitBackend
	err error
	// registered maps key material to its host id.
	registered map[string]string
	deleted    []string
	nextID     int
}

func (b *fakeBackend) Name() string { return "github" }
func (b *fakeBackend) EnsureDeployKey(_ context.Context, _ *codev1alpha1.Connection, _ backend.Credential, _ *codev1alpha1.Repository, _ *codev1alpha1.DeployKey, publicKey string) (backend.DeployKeyResult, error) {
	if b.err != nil {
		return backend.DeployKeyResult{}, b.err
	}
	if b.registered == nil {
		b.registered = map[string]string{}
	}
	if id, ok := b.registered[publicKey]; ok {
		return backend.DeployKeyResult{KeyID: id}, nil
	}
	b.nextID++
	id := strconv.Itoa(b.nextID)
	b.registered[publicKey] = id
	return backend.DeployKeyResult{KeyID: id}, nil
}
func (b *fakeBackend) DeleteDeployKey(_ context.Context, _ *codev1alpha1.Connection, _ backend.Credential, _ *codev1alpha1.Repository, keyID string) error {
	if b.err != nil {
		return b.err
	}
	b.deleted = append(b.deleted, keyID)
	for material, id := range b.registered {
		if id == keyID {
			delete(b.registered, material)
		}
	}
	return nil
}
func (b *fakeBackend) FindDeployKey(_ context.Context, _ *codev1alpha1.Connection, _ backend.Credential, _ *codev1alpha1.Repository, publicKey string) (string, error) {
	if b.err != nil {
		return "", b.err
	}
	return b.registered[publicKey], nil
}
