/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package repository

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"
)

func TestReconcileRequeuesRateLimitedEnsure(t *testing.T) {
	f := newRepositoryFixture(t, false)
	reset := time.Now().Add(6 * time.Minute).Truncate(time.Second)
	f.backend.ensureErr = fmt.Errorf("wrapped: %w", &backend.RateLimitError{RetryAt: reset})

	result, err := f.r.Reconcile(f.ctx, f.req)
	if err != nil {
		t.Fatalf("Reconcile returned error %v; a rate limit must requeue, not error", err)
	}
	if result.RequeueAfter < 5*time.Minute || result.RequeueAfter > 6*time.Minute {
		t.Fatalf("RequeueAfter = %s, want until the reset (~6m)", result.RequeueAfter)
	}
	first := f.ready(t)
	want := "GitHub rate limit; retrying at " + reset.UTC().Format(time.RFC3339)
	if first.Status != metav1.ConditionFalse || first.Reason != codev1alpha1.ReasonRateLimited || first.Message != want {
		t.Fatalf("Ready = %+v, want False/RateLimited %q", first, want)
	}

	// Retrying before the reset rewrites an identical condition, so the status
	// write cannot re-enqueue the Repository and restart the loop.
	if _, err := f.r.Reconcile(f.ctx, f.req); err != nil {
		t.Fatalf("second Reconcile returned error: %v", err)
	}
	if second := f.ready(t); second.Message != first.Message || !second.LastTransitionTime.Equal(&first.LastTransitionTime) {
		t.Fatalf("Ready changed between attempts: %+v then %+v", first, second)
	}

	// The limit lifts: the retry ensures the repository.
	f.backend.ensureErr = nil
	if result, err := f.r.Reconcile(f.ctx, f.req); err != nil || result.RequeueAfter != 0 {
		t.Fatalf("retry = %+v, %v; want success", result, err)
	}
	if ready := f.ready(t); ready.Status != metav1.ConditionTrue {
		t.Fatalf("Ready after reset = %+v, want True", ready)
	}
}

func TestRetainsRemotePolicyTruthTable(t *testing.T) {
	for _, tc := range []struct {
		name        string
		policy      codev1alpha1.RepositoryDeletionPolicy
		annotations map[string]string
		want        bool
	}{
		{name: "empty defaults to retain", want: true},
		{name: "explicit Retain", policy: codev1alpha1.DeletionPolicyRetain, want: true},
		{name: "explicit Delete", policy: codev1alpha1.DeletionPolicyDelete, want: false},
		{name: "existing-only forces retain over Delete", policy: codev1alpha1.DeletionPolicyDelete, annotations: map[string]string{codev1alpha1.ExistingOnlyAnnotation: "true"}, want: true},
		{name: "existing-only false does not override Delete", policy: codev1alpha1.DeletionPolicyDelete, annotations: map[string]string{codev1alpha1.ExistingOnlyAnnotation: "false"}, want: false},
		{name: "existing-only true with empty policy", annotations: map[string]string{codev1alpha1.ExistingOnlyAnnotation: "true"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &codev1alpha1.Repository{
				ObjectMeta: metav1.ObjectMeta{Annotations: tc.annotations},
				Spec:       codev1alpha1.RepositorySpec{DeletionPolicy: tc.policy},
			}
			if got := repo.RetainsRemote(); got != tc.want {
				t.Fatalf("RetainsRemote() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDefaultRepositoryAttachesRetainFinalizerAndSwapsWithPolicy(t *testing.T) {
	f := newRepositoryFixture(t, false)
	var repo codev1alpha1.Repository
	key := f.req.NamespacedName
	if err := f.c.Get(f.ctx, key, &repo); err != nil {
		t.Fatal(err)
	}
	repo.Finalizers = nil
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}

	// Default (empty DeletionPolicy) attaches retain-remote, not the destructive finalizer.
	if res, err := f.r.Reconcile(f.ctx, f.req); err != nil || res.RequeueAfter == 0 {
		t.Fatalf("reconcile = %+v, %v; want requeue after finalizer update", res, err)
	}
	if err := f.c.Get(f.ctx, key, &repo); err != nil {
		t.Fatal(err)
	}
	if !controllerutil.ContainsFinalizer(&repo, codev1alpha1.FinalizerRepositoryRetain) || controllerutil.ContainsFinalizer(&repo, codev1alpha1.FinalizerRepository) {
		t.Fatalf("default repository finalizers = %v, want only %s", repo.Finalizers, codev1alpha1.FinalizerRepositoryRetain)
	}

	// Switching to Delete swaps to the destructive finalizer.
	repo.Spec.DeletionPolicy = codev1alpha1.DeletionPolicyDelete
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}
	if res, err := f.r.Reconcile(f.ctx, f.req); err != nil || res.RequeueAfter == 0 {
		t.Fatalf("reconcile after Delete policy = %+v, %v; want requeue", res, err)
	}
	if err := f.c.Get(f.ctx, key, &repo); err != nil {
		t.Fatal(err)
	}
	if !controllerutil.ContainsFinalizer(&repo, codev1alpha1.FinalizerRepository) || controllerutil.ContainsFinalizer(&repo, codev1alpha1.FinalizerRepositoryRetain) {
		t.Fatalf("Delete-policy repository finalizers = %v, want only %s", repo.Finalizers, codev1alpha1.FinalizerRepository)
	}

	// existing-only=true overrides Delete back to retain-remote.
	repo.Annotations = map[string]string{codev1alpha1.ExistingOnlyAnnotation: "true"}
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}
	if res, err := f.r.Reconcile(f.ctx, f.req); err != nil || res.RequeueAfter == 0 {
		t.Fatalf("reconcile with existing-only = %+v, %v; want requeue", res, err)
	}
	if err := f.c.Get(f.ctx, key, &repo); err != nil {
		t.Fatal(err)
	}
	if !controllerutil.ContainsFinalizer(&repo, codev1alpha1.FinalizerRepositoryRetain) || controllerutil.ContainsFinalizer(&repo, codev1alpha1.FinalizerRepository) {
		t.Fatalf("existing-only repository finalizers = %v, want only %s", repo.Finalizers, codev1alpha1.FinalizerRepositoryRetain)
	}

	// Removing existing-only with Retain policy keeps retain-remote without requeueing.
	repo.Annotations = nil
	repo.Spec.DeletionPolicy = codev1alpha1.DeletionPolicyRetain
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}
	if res, err := f.r.Reconcile(f.ctx, f.req); err != nil || res.RequeueAfter != 0 {
		t.Fatalf("reconcile with Retain policy = %+v, %v; want no requeue", res, err)
	}
}

func TestReconcileRequeuesRateLimitedDelete(t *testing.T) {
	f := newRepositoryFixture(t, true)
	var repo codev1alpha1.Repository
	if err := f.c.Get(f.ctx, f.req.NamespacedName, &repo); err != nil {
		t.Fatal(err)
	}
	repo.Spec.DeletionPolicy = codev1alpha1.DeletionPolicyDelete
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}
	f.backend.deleteErr = &backend.RateLimitError{RetryAt: time.Now().Add(time.Minute)}

	result, err := f.r.Reconcile(f.ctx, f.req)
	if err != nil {
		t.Fatalf("Reconcile returned error %v; a rate limit must requeue, not error", err)
	}
	if result.RequeueAfter < 50*time.Second || result.RequeueAfter > time.Minute {
		t.Fatalf("RequeueAfter = %s, want ~1m", result.RequeueAfter)
	}
	var got codev1alpha1.Repository
	if err := f.c.Get(f.ctx, client.ObjectKey{Name: "demo"}, &got); err != nil {
		t.Fatalf("rate-limited delete released the finalizer: %v", err)
	}
	if ready := apimeta.FindStatusCondition(got.Status.Conditions, codev1alpha1.ConditionReady); ready == nil || ready.Reason != codev1alpha1.ReasonRateLimited {
		t.Fatalf("Ready = %+v, want RateLimited", ready)
	}
}

func TestImportedRepositoryDeletionRetainsRemoteAfterAnnotationRemoval(t *testing.T) {
	f := newRepositoryFixture(t, false)
	var repo codev1alpha1.Repository
	key := f.req.NamespacedName
	if err := f.c.Get(f.ctx, key, &repo); err != nil {
		t.Fatal(err)
	}
	repo.Annotations = map[string]string{"code.railgrid.ai/existing-only": "true"}
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.Reconcile(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Get(f.ctx, key, &repo); err != nil {
		t.Fatal(err)
	}
	if !controllerutil.ContainsFinalizer(&repo, codev1alpha1.FinalizerRepositoryRetain) || controllerutil.ContainsFinalizer(&repo, codev1alpha1.FinalizerRepository) {
		t.Fatalf("imported registration has unsafe finalizers: %v", repo.Finalizers)
	}
	if err := f.c.Delete(f.ctx, &repo, client.Preconditions{ResourceVersion: &repo.ResourceVersion}); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Get(f.ctx, key, &repo); err != nil {
		t.Fatal(err)
	}
	if repo.DeletionTimestamp.IsZero() {
		t.Fatal("expected a pending deletion held by the retention finalizer")
	}
	repo.Annotations = nil
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}
	// Contacting the host would fail the reconcile and strand the registration.
	f.backend.deleteErr = errors.New("unexpected host deletion")
	if _, err := f.r.Reconcile(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Get(f.ctx, key, &repo); !apierrors.IsNotFound(err) {
		t.Fatalf("expected registration to be removed, got %v", err)
	}
}

func TestReconcileReturnsOtherEnsureErrors(t *testing.T) {
	f := newRepositoryFixture(t, false)
	f.backend.ensureErr = errors.New("github: 500")

	if _, err := f.r.Reconcile(f.ctx, f.req); err == nil {
		t.Fatal("Reconcile swallowed a non-rate-limit error")
	}
	if ready := f.ready(t); ready.Reason != "EnsureFailed" {
		t.Fatalf("Ready = %+v, want EnsureFailed", ready)
	}
}

type repositoryFixture struct {
	ctx     context.Context
	c       client.Client
	backend *fakeBackend
	r       *Reconciler
	req     mcreconcile.Request
}

// newRepositoryFixture builds a tenant with a finalized Repository, its
// Connection and credential. deleting marks the Repository for deletion.
func newRepositoryFixture(t *testing.T, deleting bool) *repositoryFixture {
	t.Helper()
	repo := &codev1alpha1.Repository{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Finalizers: []string{codev1alpha1.FinalizerRepository}},
		Spec:       codev1alpha1.RepositorySpec{ConnectionRef: "conn", Name: "demo", DeletionPolicy: codev1alpha1.DeletionPolicyDelete},
	}
	if !deleting {
		repo.Finalizers = []string{codev1alpha1.FinalizerRepositoryRetain}
		repo.Spec.DeletionPolicy = ""
	}
	if deleting {
		now := metav1.Now()
		repo.DeletionTimestamp = &now
	}
	c := fake.NewClientBuilder().
		WithScheme(codescheme.NewScheme()).
		WithStatusSubresource(&codev1alpha1.Repository{}).
		WithObjects(
			repo,
			&codev1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}, Spec: codev1alpha1.ConnectionSpec{Provider: codev1alpha1.ProviderGitHub, SecretRef: codev1alpha1.LocalSecretReference{Name: "credential", Namespace: "default", Key: "token"}}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}, Data: map[string][]byte{"token": []byte("test-token")}},
		).
		Build()
	b := &fakeBackend{}
	registry := backend.NewRegistry()
	if err := registry.Register(b); err != nil {
		t.Fatal(err)
	}
	return &repositoryFixture{
		ctx:     context.Background(),
		c:       c,
		backend: b,
		r:       &Reconciler{Manager: fakeManager{c: c}, Backends: registry},
		req:     mcreconcile.Request{ClusterName: "tenant-a", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "demo"}}},
	}
}

func (f *repositoryFixture) ready(t *testing.T) metav1.Condition {
	t.Helper()
	var got codev1alpha1.Repository
	if err := f.c.Get(f.ctx, client.ObjectKey{Name: "demo"}, &got); err != nil {
		t.Fatal(err)
	}
	ready := apimeta.FindStatusCondition(got.Status.Conditions, codev1alpha1.ConditionReady)
	if ready == nil {
		t.Fatal("Repository has no Ready condition")
	}
	return *ready
}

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

type fakeBackend struct {
	backend.GitBackend
	ensureErr   error
	ensureCalls int
	deleteErr   error
}

func (b *fakeBackend) Name() string { return "github" }
func (b *fakeBackend) EnsureRepository(context.Context, *codev1alpha1.Connection, backend.Credential, *codev1alpha1.Repository) (backend.RepositoryResult, error) {
	b.ensureCalls++
	if b.ensureErr != nil {
		return backend.RepositoryResult{}, b.ensureErr
	}
	return backend.RepositoryResult{RepoID: "42", HTMLURL: "https://github.com/acme/demo"}, nil
}
func (b *fakeBackend) DeleteRepository(context.Context, *codev1alpha1.Connection, backend.Credential, *codev1alpha1.Repository) error {
	return b.deleteErr
}

func TestIdentityConflictStopsPollingUntilSpecChanges(t *testing.T) {
	f := newRepositoryFixture(t, false)
	var initial codev1alpha1.Repository
	if err := f.c.Get(f.ctx, client.ObjectKey{Name: "demo"}, &initial); err != nil {
		t.Fatal(err)
	}
	initial.Annotations = map[string]string{"code.railgrid.ai/create-only": "true"}
	if err := f.c.Update(f.ctx, &initial); err != nil {
		t.Fatal(err)
	}
	f.backend.ensureErr = backend.ErrRepositoryIdentityConflict
	for i := 0; i < 3; i++ {
		result, err := f.r.Reconcile(f.ctx, f.req)
		if err != nil || result.RequeueAfter != 0 {
			t.Fatalf("result=%+v error=%v", result, err)
		}
	}
	if f.backend.ensureCalls != 1 {
		t.Fatalf("GitHub calls=%d", f.backend.ensureCalls)
	}
	if f.ready(t).Reason != "RepositoryIdentityConflict" {
		t.Fatal("missing terminal conflict")
	}
	var repo codev1alpha1.Repository
	if err := f.c.Get(f.ctx, client.ObjectKey{Name: "demo"}, &repo); err != nil {
		t.Fatal(err)
	}
	repo.Generation++
	repo.Spec.Name = "new-name"
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}
	f.backend.ensureErr = nil
	if _, err := f.r.Reconcile(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	if f.backend.ensureCalls != 2 || f.ready(t).Status != metav1.ConditionTrue {
		t.Fatal("spec change did not recover")
	}
}

func TestInvalidNameStopsPollingUntilSpecChanges(t *testing.T) {
	f := newRepositoryFixture(t, false)
	var initial codev1alpha1.Repository
	if err := f.c.Get(f.ctx, client.ObjectKey{Name: "demo"}, &initial); err != nil {
		t.Fatal(err)
	}
	initial.Spec.Name = "invalid name!"
	if err := f.c.Update(f.ctx, &initial); err != nil {
		t.Fatal(err)
	}
	f.backend.ensureErr = fmt.Errorf("backend: %w", backend.ErrInvalidRepositoryName)
	for i := 0; i < 3; i++ {
		result, err := f.r.Reconcile(f.ctx, f.req)
		if err != nil || result.RequeueAfter != 0 {
			t.Fatalf("result=%+v error=%v", result, err)
		}
	}
	if f.backend.ensureCalls != 1 {
		t.Fatalf("GitHub calls=%d", f.backend.ensureCalls)
	}
	if f.ready(t).Reason != "InvalidRepositoryName" {
		t.Fatal("missing terminal conflict")
	}
	var repo codev1alpha1.Repository
	if err := f.c.Get(f.ctx, client.ObjectKey{Name: "demo"}, &repo); err != nil {
		t.Fatal(err)
	}
	repo.Generation++
	repo.Spec.Name = "new-name"
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}
	f.backend.ensureErr = nil
	if _, err := f.r.Reconcile(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	if f.backend.ensureCalls != 2 || f.ready(t).Status != metav1.ConditionTrue {
		t.Fatal("spec change did not recover")
	}
}
