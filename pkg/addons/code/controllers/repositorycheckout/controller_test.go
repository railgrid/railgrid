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
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"
)

func TestFailRecordsTerminalStatus(t *testing.T) {
	ctx := context.Background()
	checkout := &codev1alpha1.RepositoryCheckout{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-checkout"},
		Spec:       codev1alpha1.RepositoryCheckoutSpec{RepositoryRef: "demo"},
	}
	c := fake.NewClientBuilder().
		WithScheme(codescheme.NewScheme()).
		WithStatusSubresource(&codev1alpha1.RepositoryCheckout{}).
		WithObjects(checkout).
		Build()

	r := &Reconciler{}
	if err := r.fail(ctx, c, checkout, "git provider \"stub\" does not support reading files"); err != nil {
		t.Fatalf("fail returned error: %v", err)
	}

	var got codev1alpha1.RepositoryCheckout
	if err := c.Get(ctx, client.ObjectKey{Name: "demo-checkout"}, &got); err != nil {
		t.Fatalf("get checkout: %v", err)
	}
	if got.Status.Phase != codev1alpha1.RepositoryCheckoutPhaseFailed {
		t.Errorf("phase = %s, want Failed", got.Status.Phase)
	}
	if got.Status.CompletedAt == nil || got.Status.StartedAt == nil {
		t.Error("terminal status is missing timestamps")
	}
	var ready *metav1.Condition
	for i := range got.Status.Conditions {
		if got.Status.Conditions[i].Type == codev1alpha1.ConditionReady {
			ready = &got.Status.Conditions[i]
		}
	}
	if ready == nil || ready.Status != metav1.ConditionFalse || ready.Message == "" {
		t.Errorf("Ready condition = %+v, want False with a message", ready)
	}
}

func TestIsTerminal(t *testing.T) {
	if isTerminal(codev1alpha1.RepositoryCheckoutPhaseRunning) || isTerminal("") {
		t.Error("non-terminal phases reported terminal")
	}
	if !isTerminal(codev1alpha1.RepositoryCheckoutPhaseSucceeded) || !isTerminal(codev1alpha1.RepositoryCheckoutPhaseFailed) {
		t.Error("terminal phases not reported terminal")
	}
}

func TestCheckoutInputOptsIntoBinariesByAnnotation(t *testing.T) {
	checkout := &codev1alpha1.RepositoryCheckout{Spec: codev1alpha1.RepositoryCheckoutSpec{RepositoryRef: "demo", Ref: "main"}}
	legacy, err := checkoutInput(checkout)
	if err != nil {
		t.Fatal(err)
	}
	want := backend.RepositoryCheckoutInput{Ref: "main", MaxFiles: 500, MaxFileBytes: 2 << 20, MaxTotalBytes: 16 << 20}
	if !reflect.DeepEqual(legacy, want) {
		t.Fatalf("unannotated input = %+v, want the text-only bounds %+v", legacy, want)
	}

	checkout.Annotations = map[string]string{codev1alpha1.AnnotationCheckoutBinaryEncoding: "base64"}
	binary, err := checkoutInput(checkout)
	if err != nil {
		t.Fatal(err)
	}
	want = backend.RepositoryCheckoutInput{Ref: "main", MaxFiles: 500, MaxFileBytes: 2 << 20, IncludeBinary: true, MaxBinaryFileBytes: 25 << 20, MaxTotalBytes: 48 << 20}
	if !reflect.DeepEqual(binary, want) {
		t.Fatalf("annotated input = %+v, want %+v", binary, want)
	}

	checkout.Annotations[codev1alpha1.AnnotationCheckoutBinaryEncoding] = "hex"
	if _, err := checkoutInput(checkout); err == nil {
		t.Fatal("checkoutInput accepted an unsupported binary encoding")
	}
}

func TestCheckoutInputPathsAnnotation(t *testing.T) {
	checkout := &codev1alpha1.RepositoryCheckout{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{
				codev1alpha1.AnnotationCheckoutPaths: `["railgrid-embed.json","railgrid-embed.json","docs/spec.json"]`,
			},
		},
		Spec: codev1alpha1.RepositoryCheckoutSpec{RepositoryRef: "demo", Ref: "main"},
	}
	got, err := checkoutInput(checkout)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got.Paths) != 2 || got.Paths[0] != "railgrid-embed.json" || got.Paths[1] != "docs/spec.json" {
		t.Fatalf("unexpected paths: %+v", got.Paths)
	}

	checkout.Annotations[codev1alpha1.AnnotationCheckoutPaths] = `["../secret"]`
	if _, err := checkoutInput(checkout); err == nil {
		t.Fatal("expected traversal path in annotation to be rejected")
	}

	checkout.Annotations[codev1alpha1.AnnotationCheckoutPaths] = `not-json`
	if _, err := checkoutInput(checkout); err == nil {
		t.Fatal("expected invalid JSON in paths annotation to be rejected")
	}
}
