/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package kro

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend"
	runtimekro "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

var teardownGVR = schema.GroupVersionResource{Group: "kro.run", Version: "v1alpha1", Resource: "webapps"}

func teardownTemplate() *infrav1alpha1.Template {
	return &infrav1alpha1.Template{
		ObjectMeta: metav1.ObjectMeta{Name: "simple-webapp"},
		Spec: infrav1alpha1.TemplateSpec{InstanceCRD: infrav1alpha1.TemplateInstanceCRD{
			Group: teardownGVR.Group, Version: teardownGVR.Version, Resource: teardownGVR.Resource, Kind: "WebApp",
		}},
	}
}

func teardownRGD(labels map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": rgdAPIVersion, "kind": rgdKind,
		"metadata": map[string]any{"name": "simple-webapp", "labels": labels, "uid": "uid-rgd"},
	}}
}

func teardownClient(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		teardownGVR: "WebAppList",
		rgdGVR:      "ResourceGraphDefinitionList",
	}, objects...)
}

var authoredLabels = map[string]any{rgdManagedByLabel: rgdManagedByValue, runtimekro.LabelTemplate: "simple-webapp"}

// kro stops reconciling a kind once its RGD is gone, so the RGD is deleted
// only after the last runtime object of the template went.
func TestTeardownTemplateWaitsForRuntimeInstances(t *testing.T) {
	ctx := context.Background()
	instance := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": teardownGVR.GroupVersion().String(), "kind": "WebApp",
		"metadata": map[string]any{"name": "shop", "namespace": "tenant-default", "labels": map[string]any{
			runtimekro.LabelTemplate: "simple-webapp", runtimekro.LabelManagedBy: runtimekro.ManagedByValue,
		}},
	}}
	client := teardownClient(teardownRGD(authoredLabels), instance)
	b := &Backend{runtime: client}

	if err := b.TeardownTemplate(ctx, teardownTemplate()); !errors.Is(err, backend.ErrInstancesRemain) {
		t.Fatalf("TeardownTemplate() error = %v, want ErrInstancesRemain", err)
	}
	if _, err := client.Resource(rgdGVR).Get(ctx, "simple-webapp", metav1.GetOptions{}); err != nil {
		t.Fatalf("the RGD was deleted under a live runtime object: %v", err)
	}

	if err := client.Resource(teardownGVR).Namespace("tenant-default").Delete(ctx, "shop", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.TeardownTemplate(ctx, teardownTemplate()); err != nil {
		t.Fatalf("TeardownTemplate() error = %v", err)
	}
	if _, err := client.Resource(rgdGVR).Get(ctx, "simple-webapp", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the RGD survived the teardown: %v", err)
	}
	// Idempotent.
	if err := b.TeardownTemplate(ctx, teardownTemplate()); err != nil {
		t.Fatalf("second TeardownTemplate() error = %v", err)
	}
}

// An RGD of the template's name that this backend did not author is neither
// adopted by setup nor deleted by teardown.
func TestRGDOfTheSameNameIsNotAdopted(t *testing.T) {
	ctx := context.Background()
	client := teardownClient(teardownRGD(map[string]any{"team": "platform"}))
	b := &Backend{runtime: client}

	desired := teardownRGD(authoredLabels)
	if _, err := b.applyRGD(ctx, desired); err == nil {
		t.Fatal("applyRGD adopted a foreign RGD")
	}
	if err := b.TeardownTemplate(ctx, teardownTemplate()); err != nil {
		t.Fatalf("TeardownTemplate() error = %v", err)
	}
	if _, err := client.Resource(rgdGVR).Get(ctx, "simple-webapp", metav1.GetOptions{}); err != nil {
		t.Fatalf("a foreign RGD was deleted: %v", err)
	}
}
