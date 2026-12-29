/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package collaborator

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"
)

var aliceReq = mcreconcile.Request{ClusterName: "tenant-a", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "alice"}}}

func collaboratorFixture(t *testing.T, collab *codev1alpha1.Collaborator) (client.WithWatch, *Reconciler) {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(codescheme.NewScheme()).
		WithStatusSubresource(&codev1alpha1.Collaborator{}).
		WithObjects(
			collab,
			&codev1alpha1.Repository{ObjectMeta: metav1.ObjectMeta{Name: "demo", UID: "repo-uid"}, Spec: codev1alpha1.RepositorySpec{ConnectionRef: "conn", Name: "demo"}},
			&codev1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}, Spec: codev1alpha1.ConnectionSpec{Provider: codev1alpha1.ProviderGitHub, SecretRef: codev1alpha1.LocalSecretReference{Name: "credential", Namespace: "default", Key: "token"}}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}, Data: map[string][]byte{"token": []byte("test-token")}},
		).
		Build()
	registry := backend.NewRegistry()
	if err := registry.Register(&fakeBackend{}); err != nil {
		t.Fatal(err)
	}
	return c, &Reconciler{Manager: fakeManager{c: c}, Backends: registry}
}

func alice() *codev1alpha1.Collaborator {
	return &codev1alpha1.Collaborator{
		ObjectMeta: metav1.ObjectMeta{Name: "alice", Finalizers: []string{codev1alpha1.FinalizerCollaborator}},
		Spec:       codev1alpha1.CollaboratorSpec{RepositoryRef: "demo", Username: "alice"},
	}
}

func TestCollaboratorIsOwnedByItsRepository(t *testing.T) {
	c, r := collaboratorFixture(t, alice())
	if _, err := r.Reconcile(context.Background(), aliceReq); err != nil {
		t.Fatal(err)
	}
	var got codev1alpha1.Collaborator
	if err := c.Get(context.Background(), client.ObjectKey{Name: "alice"}, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.OwnerReferences) != 1 || got.OwnerReferences[0].UID != "repo-uid" {
		t.Fatalf("ownerReferences = %+v, want the Repository", got.OwnerReferences)
	}
}

func TestCollaboratorFinalizerReleasesOnlyWhenDependencyIsGone(t *testing.T) {
	deleting := func() *codev1alpha1.Collaborator {
		collab := alice()
		now := metav1.Now()
		collab.DeletionTimestamp = &now
		return collab
	}
	t.Run("transient", func(t *testing.T) {
		c, r := collaboratorFixture(t, deleting())
		r.Manager = fakeManager{c: interceptor.NewClient(c, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*codev1alpha1.Repository); ok {
					return apierrors.NewServiceUnavailable("unavailable")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		})}
		if _, err := r.Reconcile(context.Background(), aliceReq); err == nil {
			t.Fatal("transient error swallowed")
		}
		var got codev1alpha1.Collaborator
		if err := c.Get(context.Background(), client.ObjectKey{Name: "alice"}, &got); err != nil {
			t.Fatalf("Collaborator released on a transient error: %v", err)
		}
		if ready := apimeta.FindStatusCondition(got.Status.Conditions, codev1alpha1.ConditionReady); ready == nil || ready.Reason != "RemoveFailed" {
			t.Fatalf("Ready = %+v, want RemoveFailed", ready)
		}
	})
	t.Run("gone", func(t *testing.T) {
		c, r := collaboratorFixture(t, deleting())
		if err := c.Delete(context.Background(), &codev1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Reconcile(context.Background(), aliceReq); err != nil {
			t.Fatal(err)
		}
		var got codev1alpha1.Collaborator
		if err := c.Get(context.Background(), client.ObjectKey{Name: "alice"}, &got); !apierrors.IsNotFound(err) {
			t.Fatalf("Collaborator kept although its Connection is gone: %v", err)
		}
	})
}

// A Repository deleted with its remote retained keeps its people: the
// Collaborator goes without revoking the grant, and says so. When
// spec.deletionPolicy is Delete (even while retain-remote is still attached
// during a teardown race), the grant is revoked.
func TestRetainedRepositoryKeepsCollaboratorGrants(t *testing.T) {
	for _, tc := range []struct {
		name       string
		finalizer  string
		policy     codev1alpha1.RepositoryDeletionPolicy
		wantRevoke bool
	}{
		{name: "retain finalizer with empty policy keeps grant", finalizer: codev1alpha1.FinalizerRepositoryRetain},
		{name: "legacy destructive finalizer with empty policy keeps grant", finalizer: codev1alpha1.FinalizerRepository},
		{name: "retain finalizer with Delete policy revokes grant", finalizer: codev1alpha1.FinalizerRepositoryRetain, policy: codev1alpha1.DeletionPolicyDelete, wantRevoke: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			collab := alice()
			now := metav1.Now()
			collab.DeletionTimestamp = &now
			c, r := collaboratorFixture(t, collab)
			repo := &codev1alpha1.Repository{}
			if err := c.Get(context.Background(), client.ObjectKey{Name: "demo"}, repo); err != nil {
				t.Fatal(err)
			}
			repo.Finalizers = []string{tc.finalizer}
			repo.Spec.DeletionPolicy = tc.policy
			if err := c.Update(context.Background(), repo); err != nil {
				t.Fatal(err)
			}
			if err := c.Delete(context.Background(), repo); err != nil {
				t.Fatal(err)
			}
			revokeSentinel := errors.New("revoke called")
			b := &fakeBackend{err: revokeSentinel}
			registry := backend.NewRegistry()
			if err := registry.Register(b); err != nil {
				t.Fatal(err)
			}
			r.Backends = registry
			_, err := r.Reconcile(context.Background(), aliceReq)
			if tc.wantRevoke {
				if err == nil || !strings.Contains(err.Error(), revokeSentinel.Error()) {
					t.Fatalf("Reconcile err = %v, want %q", err, revokeSentinel)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got codev1alpha1.Collaborator
			if err := c.Get(context.Background(), client.ObjectKey{Name: "alice"}, &got); !apierrors.IsNotFound(err) {
				t.Fatalf("Collaborator kept on a retained Repository: %v", err)
			}
		})
	}
}
