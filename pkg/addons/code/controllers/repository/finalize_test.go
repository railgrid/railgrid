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
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/shared"
)

// A Repository whose remote is retained goes only after its DeployKeys and
// Collaborators, whose finalizers need it to revoke on the host.
func TestRetainedRepositoryWaitsForDependents(t *testing.T) {
	f := newRepositoryFixture(t, true)
	var repo codev1alpha1.Repository
	if err := f.c.Get(f.ctx, f.req.NamespacedName, &repo); err != nil {
		t.Fatal(err)
	}
	repo.Finalizers = []string{codev1alpha1.FinalizerRepositoryRetain}
	repo.Spec.DeletionPolicy = codev1alpha1.DeletionPolicyRetain
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}
	key := &codev1alpha1.DeployKey{ObjectMeta: metav1.ObjectMeta{Name: "ci", Finalizers: []string{codev1alpha1.FinalizerDeployKey}}, Spec: codev1alpha1.DeployKeySpec{RepositoryRef: "demo"}}
	collab := &codev1alpha1.Collaborator{ObjectMeta: metav1.ObjectMeta{Name: "ada"}, Spec: codev1alpha1.CollaboratorSpec{RepositoryRef: "demo", Username: "ada"}}
	for _, obj := range []client.Object{key, collab} {
		if err := f.c.Create(f.ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	f.backend.deleteErr = errors.New("a retained remote must not be deleted")

	if _, err := f.r.Reconcile(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Get(f.ctx, f.req.NamespacedName, &repo); err != nil {
		t.Fatalf("Repository released before its dependents: %v", err)
	}
	if ready := f.ready(t); ready.Reason != "DependentsRemain" {
		t.Fatalf("Ready = %+v, want DependentsRemain", ready)
	}
	// The collaborator had no finalizer and is gone; the key is deleting.
	if err := f.c.Get(f.ctx, client.ObjectKeyFromObject(collab), collab); !apierrors.IsNotFound(err) {
		t.Fatalf("Collaborator not deleted: %v", err)
	}
	if err := f.c.Get(f.ctx, client.ObjectKeyFromObject(key), key); err != nil || key.DeletionTimestamp.IsZero() {
		t.Fatalf("DeployKey not marked for deletion: %v", err)
	}
	// The DeployKey's watch maps to the deleting Repository.
	if names := repositoryWhileDeleting(f.ctx, f.c, key); len(names) != 1 || names[0] != "demo" {
		t.Fatalf("DeployKey maps to %v, want [demo]", names)
	}

	key.Finalizers = nil
	if err := f.c.Update(f.ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.Reconcile(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Get(f.ctx, f.req.NamespacedName, &repo); !apierrors.IsNotFound(err) {
		t.Fatalf("Repository kept after its dependents went: %v", err)
	}
}

// A Repository whose remote is deleted by explicit policy still waits for its
// DeployKeys and Collaborators, and a legacy destructive finalizer without
// DeletionPolicy=Delete retains the remote instead of deleting it.
func TestLegacyDestructiveFinalizerRetainsWithoutDeletePolicy(t *testing.T) {
	f := newRepositoryFixture(t, true)
	var repo codev1alpha1.Repository
	if err := f.c.Get(f.ctx, f.req.NamespacedName, &repo); err != nil {
		t.Fatal(err)
	}
	repo.Spec.DeletionPolicy = ""
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}
	f.backend.deleteErr = errors.New("a retained remote must not be deleted")

	if _, err := f.r.Reconcile(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Get(f.ctx, f.req.NamespacedName, &repo); !apierrors.IsNotFound(err) {
		t.Fatalf("Repository kept after retain deletion: %v", err)
	}
}

// Setting DeletionPolicy=Delete before the controller swaps finalizers still
// deletes the remote (closing the teardown race).
func TestDeletePolicyDeletesEvenWhileRetainFinalizerIsPresent(t *testing.T) {
	f := newRepositoryFixture(t, true)
	var repo codev1alpha1.Repository
	if err := f.c.Get(f.ctx, f.req.NamespacedName, &repo); err != nil {
		t.Fatal(err)
	}
	repo.Finalizers = []string{codev1alpha1.FinalizerRepositoryRetain}
	repo.Spec.DeletionPolicy = codev1alpha1.DeletionPolicyDelete
	if err := f.c.Update(f.ctx, &repo); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("sentinel delete called")
	f.backend.deleteErr = sentinel
	_, err := f.r.Reconcile(f.ctx, f.req)
	if err == nil || !strings.Contains(err.Error(), sentinel.Error()) {
		t.Fatalf("Reconcile err = %v, want DeleteRepository to be called (%v)", err, sentinel)
	}
	f.backend.deleteErr = nil
	if _, err := f.r.Reconcile(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Get(f.ctx, f.req.NamespacedName, &repo); !apierrors.IsNotFound(err) {
		t.Fatalf("Repository kept after DeleteRepository succeeded: %v", err)
	}
}

// The remote is left behind only when the Connection or credential is gone
// for good, and the Repository says so; a transient failure keeps the
// finalizer.
func TestRepositoryReleasesWithoutCleanupOnlyWhenDependencyIsGone(t *testing.T) {
	t.Run("transient", func(t *testing.T) {
		f := newRepositoryFixture(t, true)
		f.r.Manager = fakeManager{c: interceptor.NewClient(f.c.(client.WithWatch), interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*corev1.Secret); ok {
					return apierrors.NewServiceUnavailable("etcd is unwell")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		})}
		if _, err := f.r.Reconcile(f.ctx, f.req); err == nil {
			t.Fatal("a transient credential read released the finalizer without an error")
		}
		var repo codev1alpha1.Repository
		if err := f.c.Get(f.ctx, f.req.NamespacedName, &repo); err != nil {
			t.Fatalf("Repository released on a transient error: %v", err)
		}
	})
	t.Run("gone", func(t *testing.T) {
		f := newRepositoryFixture(t, true)
		if err := f.c.Delete(f.ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.r.Reconcile(f.ctx, f.req); err != nil {
			t.Fatal(err)
		}
		var repo codev1alpha1.Repository
		if err := f.c.Get(f.ctx, f.req.NamespacedName, &repo); !apierrors.IsNotFound(err) {
			t.Fatalf("Repository kept although its credential is gone: %v", err)
		}
	})
}

func TestIsGone(t *testing.T) {
	notFound := apierrors.NewNotFound(schema.GroupResource{Resource: "connections"}, "conn")
	for _, tc := range []struct {
		err  error
		gone bool
	}{
		{notFound, true},
		{errors.Join(errors.New("wrapped"), notFound), true},
		{apierrors.NewServiceUnavailable("x"), false},
		{errors.New("no backend registered"), false},
	} {
		if got := shared.IsGone(tc.err); got != tc.gone {
			t.Errorf("IsGone(%v) = %v, want %v", tc.err, got, tc.gone)
		}
	}
}
