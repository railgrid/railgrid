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
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/shared"
	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"
)

var keyReq = mcreconcile.Request{ClusterName: "tenant-a", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "ci"}}}

type keyFixture struct {
	ctx     context.Context
	c       client.WithWatch
	backend *fakeBackend
	r       *Reconciler
}

func newKeyFixture(t *testing.T, key *codev1alpha1.DeployKey) *keyFixture {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(codescheme.NewScheme()).
		WithStatusSubresource(&codev1alpha1.DeployKey{}).
		WithObjects(
			key,
			&codev1alpha1.Repository{ObjectMeta: metav1.ObjectMeta{Name: "demo", UID: "repo-uid"}, Spec: codev1alpha1.RepositorySpec{ConnectionRef: "conn", Name: "demo"}},
			&codev1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}, Spec: codev1alpha1.ConnectionSpec{Provider: codev1alpha1.ProviderGitHub, SecretRef: codev1alpha1.LocalSecretReference{Name: "credential", Namespace: "default", Key: "token"}}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}, Data: map[string][]byte{"token": []byte("test-token")}},
		).
		Build()
	b := &fakeBackend{}
	registry := backend.NewRegistry()
	if err := registry.Register(b); err != nil {
		t.Fatal(err)
	}
	return &keyFixture{ctx: context.Background(), c: c, backend: b, r: &Reconciler{Manager: fakeManager{c: c}, Backends: registry}}
}

func (f *keyFixture) key(t *testing.T) *codev1alpha1.DeployKey {
	t.Helper()
	var key codev1alpha1.DeployKey
	if err := f.c.Get(f.ctx, client.ObjectKey{Name: "ci"}, &key); err != nil {
		t.Fatal(err)
	}
	return &key
}

func generated() *codev1alpha1.DeployKey {
	return &codev1alpha1.DeployKey{
		ObjectMeta: metav1.ObjectMeta{Name: "ci", UID: "key-uid", Finalizers: []string{codev1alpha1.FinalizerDeployKey}},
		Spec:       codev1alpha1.DeployKeySpec{RepositoryRef: "demo"},
	}
}

// The key belongs to its Repository.
func TestDeployKeyIsOwnedByItsRepository(t *testing.T) {
	f := newKeyFixture(t, generated())
	if _, err := f.r.Reconcile(f.ctx, keyReq); err != nil {
		t.Fatal(err)
	}
	refs := f.key(t).OwnerReferences
	if len(refs) != 1 || refs[0].Kind != "Repository" || refs[0].UID != "repo-uid" {
		t.Fatalf("ownerReferences = %+v, want the Repository", refs)
	}
}

// A key whose id was never recorded is found by its material on delete.
func TestDeployKeyDeletionFindsUnrecordedKeyByMaterial(t *testing.T) {
	f := newKeyFixture(t, generated())
	if _, err := f.r.Reconcile(f.ctx, keyReq); err != nil {
		t.Fatal(err)
	}
	key := f.key(t)
	// A crash between the host call and the status write.
	key.Status.KeyID = ""
	if err := f.c.Status().Update(f.ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Delete(f.ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.Reconcile(f.ctx, keyReq); err != nil {
		t.Fatal(err)
	}
	if len(f.backend.deleted) != 1 || f.backend.deleted[0] != "1" {
		t.Fatalf("deleted %v, want the registered key 1", f.backend.deleted)
	}
	if len(f.backend.registered) != 0 {
		t.Fatalf("keys left on the host: %v", f.backend.registered)
	}
}

// A damaged generated Secret is replaced, and the key registered from the
// lost material is removed from the host before the new one is registered.
func TestDamagedDeployKeySecretIsRepaired(t *testing.T) {
	f := newKeyFixture(t, generated())
	if _, err := f.r.Reconcile(f.ctx, keyReq); err != nil {
		t.Fatal(err)
	}
	var secret corev1.Secret
	secretKey := client.ObjectKey{Namespace: "default", Name: "deploykey-ci"}
	if err := f.c.Get(f.ctx, secretKey, &secret); err != nil {
		t.Fatal(err)
	}
	oldPublic := strings.TrimSpace(string(secret.Data[secretDataKeyPublic]))
	delete(secret.Data, secretDataKeyPublic)
	if err := f.c.Update(f.ctx, &secret); err != nil {
		t.Fatal(err)
	}

	// The first pass removes the old key and the damaged Secret.
	if _, err := f.r.Reconcile(f.ctx, keyReq); err == nil {
		// The fake deletes synchronously, so the same pass may also succeed.
		t.Log("repaired in one pass")
	}
	if _, err := f.r.Reconcile(f.ctx, keyReq); err != nil {
		t.Fatalf("the damaged Secret is still an error loop: %v", err)
	}
	if len(f.backend.deleted) != 1 || f.backend.deleted[0] != "1" {
		t.Fatalf("deleted %v, want the old key 1", f.backend.deleted)
	}
	if _, still := f.backend.registered[oldPublic]; still {
		t.Fatal("the old key material is still registered")
	}
	if err := f.c.Get(f.ctx, secretKey, &secret); err != nil || !intact(&secret) {
		t.Fatalf("Secret not repaired: %v", err)
	}
	if got := f.key(t); got.Status.KeyID != "2" || apimeta.FindStatusCondition(got.Status.Conditions, codev1alpha1.ConditionReady).Status != metav1.ConditionTrue {
		t.Fatalf("status = %+v, want the new key 2 and Ready", got.Status)
	}
}

// Deletion keeps the finalizer on a transient failure and releases, saying
// so, only when the Repository, Connection or credential is gone.
func TestDeployKeyFinalizerReleasesOnlyWhenDependencyIsGone(t *testing.T) {
	deleting := func() *codev1alpha1.DeployKey {
		key := generated()
		now := metav1.Now()
		key.DeletionTimestamp = &now
		key.Status.KeyID = "7"
		return key
	}
	t.Run("transient", func(t *testing.T) {
		f := newKeyFixture(t, deleting())
		f.r.Manager = fakeManager{c: interceptor.NewClient(f.c, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*codev1alpha1.Connection); ok {
					return apierrors.NewServiceUnavailable("unavailable")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		})}
		if _, err := f.r.Reconcile(f.ctx, keyReq); err == nil {
			t.Fatal("transient error swallowed")
		}
		f.key(t)
	})
	t.Run("gone", func(t *testing.T) {
		f := newKeyFixture(t, deleting())
		if err := f.c.Delete(f.ctx, &codev1alpha1.Repository{ObjectMeta: metav1.ObjectMeta{Name: "demo"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.r.Reconcile(f.ctx, keyReq); err != nil {
			t.Fatal(err)
		}
		var key codev1alpha1.DeployKey
		if err := f.c.Get(f.ctx, client.ObjectKey{Name: "ci"}, &key); !apierrors.IsNotFound(err) {
			t.Fatalf("DeployKey kept although its Repository is gone: %v", err)
		}
	})
}

// The key is retried when what it depends on changes.
func TestDeployKeyDependencyMapping(t *testing.T) {
	f := newKeyFixture(t, generated())
	mapper := shared.RepositoryDependents(&codev1alpha1.DeployKeyList{}, deployKeyRefs)
	for _, obj := range []client.Object{
		&codev1alpha1.Repository{ObjectMeta: metav1.ObjectMeta{Name: "demo"}},
		&codev1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}},
	} {
		if names := mapper(f.ctx, f.c, obj); len(names) != 1 || names[0] != "ci" {
			t.Errorf("%T maps to %v, want [ci]", obj, names)
		}
	}
}

// A Secret missing from a lagging cache is confirmed against the API server
// before the working key on the host is deleted.
func TestDeployKeyConfirmsLostSecretBeforeDeletingTheKey(t *testing.T) {
	f := newKeyFixture(t, generated())
	if _, err := f.r.Reconcile(f.ctx, keyReq); err != nil {
		t.Fatal(err)
	}
	api := f.c
	cache := interceptor.NewClient(f.c, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.Secret); ok && key.Name == "deploykey-ci" {
				return apierrors.NewNotFound(corev1.Resource("secrets"), key.Name)
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	f.r.Manager = fakeManager{c: cache, api: api}
	if _, err := f.r.Reconcile(f.ctx, keyReq); err != nil {
		t.Fatal(err)
	}
	if len(f.backend.deleted) != 0 || f.key(t).Status.KeyID != "1" {
		t.Fatalf("deleted %v, keyID %q: a stale cache cost the working key", f.backend.deleted, f.key(t).Status.KeyID)
	}
}
