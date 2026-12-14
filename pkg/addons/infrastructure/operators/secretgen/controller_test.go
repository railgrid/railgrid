// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package secretgen

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/secretgen"
)

func newReconciler(t *testing.T, objs ...client.Object) (*Reconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return &Reconciler{Client: cl}, cl
}

func credentials(labelled bool, data map[string][]byte) *corev1.Secret {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "team-db-credentials", Namespace: "rt",
			Annotations: map[string]string{
				secretgen.AnnotationPrefix + "password": "random:lowernum:24",
				secretgen.AnnotationPrefix + "uri":      "template:postgres://appuser:{{password}}@team-db:5432/appdb",
			},
		},
		Data: data,
	}
	if labelled {
		s.Labels = map[string]string{secretgen.Label: secretgen.LabelValue}
	}
	return s
}

func reconcileSecret(t *testing.T, r *Reconciler, cl client.Client) *corev1.Secret {
	t.Helper()
	key := types.NamespacedName{Namespace: "rt", Name: "team-db-credentials"}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	var got corev1.Secret
	if err := cl.Get(context.Background(), key, &got); err != nil {
		t.Fatalf("Get: %v", err)
	}
	return &got
}

func TestReconcileFillsOnceAndKeepsStaticKeys(t *testing.T) {
	r, cl := newReconciler(t, credentials(true, map[string][]byte{"host": []byte("team-db")}))

	first := reconcileSecret(t, r, cl)
	pw := string(first.Data["password"])
	if len(pw) != 24 || string(first.Data["host"]) != "team-db" {
		t.Fatalf("data after the first pass = %q", first.Data)
	}
	if want := "postgres://appuser:" + pw + "@team-db:5432/appdb"; string(first.Data["uri"]) != want {
		t.Fatalf("uri = %q, want %q", first.Data["uri"], want)
	}

	second := reconcileSecret(t, r, cl)
	if second.ResourceVersion != first.ResourceVersion || string(second.Data["password"]) != pw {
		t.Fatal("a second pass rewrote a complete Secret")
	}
}

func TestReconcileIgnoresAnUnlabelledSecret(t *testing.T) {
	r, cl := newReconciler(t, credentials(false, nil))
	if got := reconcileSecret(t, r, cl); len(got.Data) != 0 {
		t.Fatalf("an unlabelled Secret was written: %q", got.Data)
	}
}
