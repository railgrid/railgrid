/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package instance

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic/fake"

	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

// An Instance's actions credential is kept in the runtime namespace its
// tenant namespace's other Instances share, so it does not go with the
// runtime object: finalizing the Instance deletes it, and only it.
func TestDeleteActionsCredentialIsExact(t *testing.T) {
	ctx := context.Background()
	namespace := kro.RuntimeNamespace("tenant", "default")
	secret := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Secret",
			"metadata": map[string]any{"name": name, "namespace": namespace, "labels": map[string]any{kro.LabelManagedBy: kro.ManagedByValue}},
		}}
	}
	runtimeClient := fake.NewSimpleDynamicClient(runtime.NewScheme(),
		secret(kro.ActionsCredentialSecretName("shop-dev")), secret(kro.ActionsCredentialSecretName("other-dev")))
	c := &Controller{cfg: Config{Runtime: runtimeClient}}

	if err := c.deleteActionsCredential(ctx, "tenant", "default", "shop-dev"); err != nil {
		t.Fatalf("deleteActionsCredential: %v", err)
	}
	secrets := runtimeClient.Resource(secretGVR).Namespace(namespace)
	if _, err := secrets.Get(ctx, kro.ActionsCredentialSecretName("shop-dev"), metav1.GetOptions{}); err == nil {
		t.Fatal("the Instance's actions credential is still there")
	}
	if _, err := secrets.Get(ctx, kro.ActionsCredentialSecretName("other-dev"), metav1.GetOptions{}); err != nil {
		t.Fatalf("another Instance's actions credential went too: %v", err)
	}
	// None to delete is no error: finalizing is retried.
	if err := c.deleteActionsCredential(ctx, "tenant", "default", "shop-dev"); err != nil {
		t.Fatalf("second deleteActionsCredential: %v", err)
	}
}
