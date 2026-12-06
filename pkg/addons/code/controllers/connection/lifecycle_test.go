/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package connection

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/shared"
	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/tenant"
)

var connReq = mcreconcile.Request{ClusterName: "tenant-a", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "conn"}}}

func connectionFixture(t *testing.T, conn *codev1alpha1.Connection, objects ...client.Object) (client.Client, *Reconciler) {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(codescheme.NewScheme()).
		WithStatusSubresource(&codev1alpha1.Connection{}).
		WithObjects(append([]client.Object{conn}, objects...)...).
		Build()
	registry := backend.NewRegistry()
	if err := registry.Register(&fakeBackend{}); err != nil {
		t.Fatal(err)
	}
	return c, &Reconciler{Manager: fakeManager{c: c}, Backends: registry}
}

// A deleted Connection waits for the Repositories using it: their finalizers
// need its credential to clean up on the host.
func TestDeletedConnectionWaitsForRepositories(t *testing.T) {
	ctx := context.Background()
	now := metav1.Now()
	conn := &codev1alpha1.Connection{
		ObjectMeta: metav1.ObjectMeta{Name: "conn", Finalizers: []string{codev1alpha1.FinalizerConnection}, DeletionTimestamp: &now},
		Spec:       codev1alpha1.ConnectionSpec{Provider: codev1alpha1.ProviderGitHub, SecretRef: codev1alpha1.LocalSecretReference{Name: "credential", Namespace: "default"}},
	}
	repo := &codev1alpha1.Repository{ObjectMeta: metav1.ObjectMeta{Name: "demo"}, Spec: codev1alpha1.RepositorySpec{ConnectionRef: "conn", Name: "demo"}}
	other := &codev1alpha1.Repository{ObjectMeta: metav1.ObjectMeta{Name: "other"}, Spec: codev1alpha1.RepositorySpec{ConnectionRef: "elsewhere", Name: "other"}}
	c, r := connectionFixture(t, conn, repo, other)

	if _, err := r.Reconcile(ctx, connReq); err != nil {
		t.Fatal(err)
	}
	var got codev1alpha1.Connection
	if err := c.Get(ctx, client.ObjectKey{Name: "conn"}, &got); err != nil {
		t.Fatalf("Connection released while a Repository uses it: %v", err)
	}
	if inUse := apimeta.FindStatusCondition(got.Status.Conditions, codev1alpha1.ConditionInUse); inUse == nil || inUse.Status != metav1.ConditionTrue {
		t.Fatalf("InUse = %+v, want True", inUse)
	}
	// The mapping brings the deleting Connection back for its Repository.
	if names := connectionOfRepository(ctx, c, repo); len(names) != 1 || names[0] != "conn" {
		t.Fatalf("repository maps to %v, want [conn]", names)
	}

	if err := c.Delete(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, connReq); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKey{Name: "conn"}, &got); !apierrors.IsNotFound(err) {
		t.Fatalf("Connection kept after its last Repository went: %v", err)
	}
}

// A live Connection is not re-validated for every Repository change.
func TestRepositoryChangeDoesNotEnqueueLiveConnection(t *testing.T) {
	conn := &codev1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}}
	repo := &codev1alpha1.Repository{ObjectMeta: metav1.ObjectMeta{Name: "demo"}, Spec: codev1alpha1.RepositorySpec{ConnectionRef: "conn"}}
	c, _ := connectionFixture(t, conn, repo)
	if names := connectionOfRepository(context.Background(), c, repo); len(names) != 0 {
		t.Fatalf("live Connection enqueued: %v", names)
	}
}

// The credential Secret is mapped by the Connection's secretRef, whatever
// owner reference it carries.
func TestSecretMapsToConnectionByReference(t *testing.T) {
	conn := &codev1alpha1.Connection{
		ObjectMeta: metav1.ObjectMeta{Name: "conn"},
		Spec:       codev1alpha1.ConnectionSpec{SecretRef: codev1alpha1.LocalSecretReference{Name: "credential", Namespace: "default"}},
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}}
	c, _ := connectionFixture(t, conn, secret)
	if names := shared.ConnectionsForSecret(context.Background(), c, secret); len(names) != 1 || names[0] != "conn" {
		t.Fatalf("secret maps to %v, want [conn]", names)
	}
}

// oauthApp installs an OAuth App whose token endpoint issues a pair living
// lifetime, and counts the refreshes.
func oauthApp(t *testing.T, now time.Time, lifetime time.Duration) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":"access-%d","refresh_token":"refresh-%d","token_type":"bearer","expires_in":%d}`, n+1, n+1, int(lifetime.Seconds()))
	}))
	t.Cleanup(srv.Close)
	previous := shared.Credentials
	shared.Credentials = tenant.CredentialResolver{Now: func() time.Time { return now }, OAuth: &tenant.OAuthRefresher{
		Now:    func() time.Time { return now },
		Config: &oauth2.Config{ClientID: "id", ClientSecret: "secret", Endpoint: oauth2.Endpoint{TokenURL: srv.URL, AuthStyle: oauth2.AuthStyleInParams}},
	}}
	t.Cleanup(func() { shared.Credentials = previous })
	return &calls
}

func oauthConnection(deleting bool) *codev1alpha1.Connection {
	conn := &codev1alpha1.Connection{
		ObjectMeta: metav1.ObjectMeta{Name: "conn", UID: "conn-uid", Finalizers: []string{codev1alpha1.FinalizerConnection}},
		Spec:       codev1alpha1.ConnectionSpec{Provider: codev1alpha1.ProviderGitHub, Type: codev1alpha1.CredentialTypeOAuth, SecretRef: codev1alpha1.LocalSecretReference{Name: "credential", Namespace: "default", Key: "token"}},
	}
	if deleting {
		at := metav1.Now()
		conn.DeletionTimestamp = &at
	}
	return conn
}

func oauthSecret(now time.Time) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default", Labels: map[string]string{codev1alpha1.OwnerLabel: codev1alpha1.Owner}},
		Data:       map[string][]byte{"token": []byte("access-1"), tenant.OAuthRefreshTokenKey: []byte("refresh-1"), tenant.OAuthExpiryKey: []byte(now.Add(time.Minute).Format(time.RFC3339))},
	}
}

// A deleting Connection held by its Repositories keeps renewing its token:
// their finalizers need it for as long as they run.
func TestHeldConnectionKeepsRenewingItsToken(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 9, 17, 12, 0, 0, 0, time.UTC)
	calls := oauthApp(t, now, 8*time.Hour)
	repo := &codev1alpha1.Repository{ObjectMeta: metav1.ObjectMeta{Name: "demo"}, Spec: codev1alpha1.RepositorySpec{ConnectionRef: "conn"}}
	c, r := connectionFixture(t, oauthConnection(true), oauthSecret(now), repo)
	r.Now = func() time.Time { return now }
	result, err := r.Reconcile(ctx, connReq)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || result.RequeueAfter <= 0 {
		t.Fatalf("%d refreshes, requeue %s; want the held Connection renewed and coming back", calls.Load(), result.RequeueAfter)
	}
	var got codev1alpha1.Connection
	if err := c.Get(ctx, client.ObjectKey{Name: "conn"}, &got); err != nil {
		t.Fatal(err)
	}
	if !apimeta.IsStatusConditionTrue(got.Status.Conditions, codev1alpha1.ConditionInUse) || !apimeta.IsStatusConditionTrue(got.Status.Conditions, codev1alpha1.ConditionValidated) {
		t.Fatalf("conditions = %+v, want InUse and Validated", got.Status.Conditions)
	}
}

// The Connection holds its credential Secret with a finalizer of its own,
// and lets it go only when it is released itself.
func TestConnectionHoldsItsCredentialSecret(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 9, 17, 12, 0, 0, 0, time.UTC)
	oauthApp(t, now, 8*time.Hour)
	conn := oauthConnection(false)
	stale := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "old-credential", Namespace: "default", Labels: map[string]string{codev1alpha1.OwnerLabel: codev1alpha1.Owner}, Finalizers: []string{secretFinalizer(conn)}}}
	c, r := connectionFixture(t, conn, oauthSecret(now), stale)
	r.Now = func() time.Time { return now }
	if _, err := r.Reconcile(ctx, connReq); err != nil {
		t.Fatal(err)
	}
	var secret corev1.Secret
	if err := c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "credential"}, &secret); err != nil || !controllerutil.ContainsFinalizer(&secret, secretFinalizer(conn)) {
		t.Fatalf("finalizers = %v, %v; want the Connection's hold", secret.Finalizers, err)
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "old-credential"}, &secret); err != nil || len(secret.Finalizers) != 0 {
		t.Fatalf("old Secret finalizers = %v, %v; want the hold on a Secret no longer referenced released", secret.Finalizers, err)
	}

	if err := c.Delete(ctx, &codev1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, connReq); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "credential"}, &secret); err != nil || len(secret.Finalizers) != 0 {
		t.Fatalf("finalizers = %v, %v; want the hold released with the Connection", secret.Finalizers, err)
	}
}

// A token that lives no longer than the refresh skew is renewed at a floor,
// not in a loop.
func TestShortLivedTokenIsNotRenewedInALoop(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 9, 17, 12, 0, 0, 0, time.UTC)
	oauthApp(t, now, time.Minute)
	_, r := connectionFixture(t, oauthConnection(false), oauthSecret(now))
	r.Now = func() time.Time { return now }
	result, err := r.Reconcile(ctx, connReq)
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter < minRenewInterval {
		t.Fatalf("RequeueAfter = %s, want at least %s", result.RequeueAfter, minRenewInterval)
	}
}

// The Connection controller is the one place an expiring OAuth token is
// renewed: it renews ahead of the expiry, stores the rotated pair, records the
// new expiry and comes back before that one.
func TestConnectionRenewsExpiringOAuthToken(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 9, 17, 12, 0, 0, 0, time.UTC)
	calls := oauthApp(t, now, 8*time.Hour)

	conn := &codev1alpha1.Connection{
		ObjectMeta: metav1.ObjectMeta{Name: "conn", Finalizers: []string{codev1alpha1.FinalizerConnection}},
		Spec:       codev1alpha1.ConnectionSpec{Provider: codev1alpha1.ProviderGitHub, Type: codev1alpha1.CredentialTypeOAuth, SecretRef: codev1alpha1.LocalSecretReference{Name: "credential", Namespace: "default", Key: "token"}},
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}, Data: map[string][]byte{
		"token": []byte("access-1"), tenant.OAuthRefreshTokenKey: []byte("refresh-1"), tenant.OAuthExpiryKey: []byte(now.Add(time.Minute).Format(time.RFC3339)),
	}}
	c, r := connectionFixture(t, conn, secret)
	r.Now = func() time.Time { return now }

	result, err := r.Reconcile(ctx, connReq)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("%d refreshes, want 1", calls.Load())
	}
	var stored corev1.Secret
	if err := c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "credential"}, &stored); err != nil {
		t.Fatal(err)
	}
	if string(stored.Data["token"]) != "access-2" || string(stored.Data[tenant.OAuthRefreshTokenKey]) != "refresh-2" {
		t.Fatalf("stored %q/%q, want the rotated pair", stored.Data["token"], stored.Data[tenant.OAuthRefreshTokenKey])
	}
	var got codev1alpha1.Connection
	if err := c.Get(ctx, client.ObjectKey{Name: "conn"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.CredentialExpiresAt == nil {
		t.Fatal("status.credentialExpiresAt not recorded")
	}
	renew := got.Status.CredentialExpiresAt.Add(-tenant.OAuthRefreshSkew).Sub(now)
	if result.RequeueAfter != min(renew, revalidateInterval) {
		t.Fatalf("RequeueAfter = %s, want min(%s, %s)", result.RequeueAfter, renew, revalidateInterval)
	}

	// Readers never renew: a token past its expiry is refused, not refreshed.
	expired := map[string][]byte{"token": []byte("access-1"), tenant.OAuthRefreshTokenKey: []byte("refresh-1"), tenant.OAuthExpiryKey: []byte(now.Add(-time.Minute).Format(time.RFC3339))}
	if _, err := shared.Credentials.Resolve(ctx, conn, expired); err == nil {
		t.Fatal("an expired token resolved")
	}
	if calls.Load() != 1 {
		t.Fatalf("a read refreshed the token (%d refreshes)", calls.Load())
	}
}
