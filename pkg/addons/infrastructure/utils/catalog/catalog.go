// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package catalog is the infrastructure catalog: the Templates in the
// add-on's own workspace, and how every workspace that binds the add-on reads
// them.
package catalog

// Templates are a kind of the add-on's workspace, not of the export. kcp's
// cache publishes them (a ClusterCachedResource), and the export's templates
// resource names the cache's endpoint slice as its virtual storage, so a bound
// workspace lists the one catalog, read-only. In the add-on's workspace itself
// the Template CRD keeps the resource, and its binding of its own export
// leaves templates alone.

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// Name names the ClusterCachedResource that publishes the Templates
// and its endpoint slice, which the export's templates resource references
// (assets/kcp/apiexport.yaml).
const Name = "templates"

var (
	cachedResourcesGVR      = schema.GroupVersionResource{Group: "cache.kcp.io", Version: "v1alpha1", Resource: "clustercachedresources"}
	cachedEndpointSlicesGVR = schema.GroupVersionResource{Group: "cache.kcp.io", Version: "v1alpha1", Resource: "clustercachedresourceendpointslices"}
	templatesGVR            = infrav1alpha1.SchemeGroupVersion.WithResource("templates")
)

// Publish ensures the ClusterCachedResource of the Templates and the
// endpoint slice the export names. Both are immutable where it matters, so
// an existing one is left as it is.
func Publish(ctx context.Context, client dynamic.Interface) error {
	cached := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cachedResourcesGVR.GroupVersion().String(),
		"kind":       "ClusterCachedResource",
		"metadata":   map[string]any{"name": Name},
		"spec": map[string]any{
			"group":    infrav1alpha1.GroupName,
			"version":  infrav1alpha1.Version,
			"resource": templatesGVR.Resource,
		},
	}}
	if _, err := client.Resource(cachedResourcesGVR).Create(ctx, cached, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("ClusterCachedResource %s: %w", Name, err)
	}
	slice := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cachedEndpointSlicesGVR.GroupVersion().String(),
		"kind":       "ClusterCachedResourceEndpointSlice",
		"metadata":   map[string]any{"name": Name},
		"spec": map[string]any{
			"clusterCachedResource": map[string]any{"name": Name},
			"export":                map[string]any{"name": infrav1alpha1.APIExportName},
		},
	}}
	if _, err := client.Resource(cachedEndpointSlicesGVR).Create(ctx, slice, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("ClusterCachedResourceEndpointSlice %s: %w", Name, err)
	}
	return nil
}

// WaitForIdentity returns once kcp has given the cached Templates an
// identity, which is when a bound workspace can read them.
func WaitForIdentity(ctx context.Context, client dynamic.Interface) error {
	err := wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, time.Minute, true, func(ctx context.Context) (bool, error) {
		cached, err := client.Resource(cachedResourcesGVR).Get(ctx, Name, metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		identity, _, _ := unstructured.NestedString(cached.Object, "status", "identityHash")
		return identity != "", nil
	})
	if err != nil {
		return fmt.Errorf("waiting for kcp to cache the Templates (ClusterCachedResource %s has no identity): %w", Name, err)
	}
	return nil
}

// ValidateSeedImages refuses to seed the coding sandbox Template with an image
// that is not pinned by digest: it runs tenants' source.
func ValidateSeedImages(codingSandboxEnabled bool) error {
	if !codingSandboxEnabled {
		return nil
	}
	if err := infrav1alpha1.ValidateImmutableImageRef(os.Getenv("RAILGRID_DEV_IMAGE_UNIVERSAL")); err != nil {
		return fmt.Errorf("coding sandbox universal image (RAILGRID_DEV_IMAGE_UNIVERSAL) is not immutable: %w", err)
	}
	if err := infrav1alpha1.ValidateImmutableImageRef(os.Getenv("RAILGRID_DEV_AGENT_IMAGE")); err != nil {
		return fmt.Errorf("coding sandbox dev-agent image (RAILGRID_DEV_AGENT_IMAGE) is not immutable: %w", err)
	}
	return nil
}

// Seed creates or updates every Template the add-on ships
// (files: one Template per YAML file), keeping each one's status. The universal coding sandbox
// is seeded only when it is enabled. version is the build's (pkg/version): a
// Template's scaffold token (scaffold.go) resolves to the scaffold of that
// version.
func Seed(ctx context.Context, client dynamic.Interface, files fs.FS, codingSandboxEnabled bool, version string) (int, error) {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".yaml")
		if entry.IsDir() || !ok {
			continue
		}
		if name == infrav1alpha1.UniversalCodingSandboxTemplateName && !codingSandboxEnabled {
			continue
		}
		raw, err := fs.ReadFile(files, entry.Name())
		if err != nil {
			return count, err
		}
		if err := apply(ctx, client, raw, version); err != nil {
			return count, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		count++
	}
	return count, nil
}

// apply creates or replaces one Template from its YAML, keeping the
// live object's status.
func apply(ctx context.Context, client dynamic.Interface, raw []byte, version string) error {
	var object map[string]any
	if err := utilyaml.Unmarshal(raw, &object); err != nil {
		return err
	}
	if err := resolveScaffoldRef(object, version); err != nil {
		return err
	}
	// Through JSON, so numbers and booleans in the free-form parts
	// (spec.schema, spec.backendConfig) arrive as JSON values.
	data, err := json.Marshal(object)
	if err != nil {
		return err
	}
	desired := &unstructured.Unstructured{}
	if err := json.Unmarshal(data, &desired.Object); err != nil {
		return err
	}
	if desired.GetName() == "" {
		return fmt.Errorf("a Template without metadata.name")
	}
	templates := client.Resource(templatesGVR)
	current, err := templates.Get(ctx, desired.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = templates.Create(ctx, desired, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	desired.SetResourceVersion(current.GetResourceVersion())
	if status, ok := current.Object["status"]; ok {
		desired.Object["status"] = status
	}
	_, err = templates.Update(ctx, desired, metav1.UpdateOptions{})
	return err
}
