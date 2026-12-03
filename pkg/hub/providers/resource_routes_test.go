/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package providers

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	providersv1alpha1 "github.com/railgrid/railgrid/apis/providers/v1alpha1"
	"github.com/railgrid/railgrid/utils/testfakes"
)

func readProviderRouteFixture(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, into); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
}

func TestProviderUIResourceRoutesResolveAgainstPackagedExports(t *testing.T) {
	var fixtures struct{ Providers map[string]map[string]string }
	readProviderRouteFixture(t, "../../../test/fixtures/resource-route-path-templates.json", &fixtures)
	for provider, paths := range fixtures.Providers {
		t.Run(provider, func(t *testing.T) {
			dir := filepath.Join("..", "..", "..", "providers", provider)
			var catalog providersv1alpha1.CatalogEntry
			readProviderRouteFixture(t, filepath.Join(dir, "manifest.yaml"), &catalog)
			export := &unstructured.Unstructured{}
			files := filepath.Join(dir, "config", "kcp")
			readProviderRouteFixture(t, filepath.Join(files, "apiexport-"+catalog.Spec.Export.Name+".yaml"), export)
			schemas, err := filepath.Glob(filepath.Join(files, "apiresourceschema-*.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			objects := make([]runtime.Object, 0, len(schemas))
			for _, path := range schemas {
				obj := &unstructured.Unstructured{}
				readProviderRouteFixture(t, path, obj)
				objects = append(objects, obj)
			}
			client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), objects...)
			routes, issues, _ := resolveUIResourceRoutes(t.Context(), client, export, catalog.Spec.Serving.UI.ResourceRoutes, nil)
			if len(routes) != len(paths) || len(issues) != 0 {
				t.Fatalf("expected %d resolved routes, got %v with issues %v", len(paths), routes, issues)
			}
			for _, route := range routes {
				if path := strings.ReplaceAll(route.PathTemplate, "{name}", "sample"); path != paths[route.Resource] {
					t.Errorf("%s resolves to %q, want %q", route.Resource, path, paths[route.Resource])
				}
			}
		})
	}
}

func TestCatalogReconcilerReportsOmittedResourceRoutes(t *testing.T) {
	const group = "widgets.example.test"
	export := fakeAPIExport("demo", [2]string{group, "widgets"}, [2]string{group, "missing"},
		[2]string{group, "ambiguous"}, [2]string{"other.example.test", "ambiguous"})
	resourceSchema := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiResourceSchemaGVR.GroupVersion().String(),
		"kind":       "APIResourceSchema",
		"metadata":   map[string]any{"name": "v260919-abcdef12.widgets." + group},
		"spec": map[string]any{
			"group": group,
			"names": map[string]any{"plural": "widgets", "kind": "Widget"},
			"scope": "Cluster",
			"versions": []any{
				map[string]any{"name": "v2", "served": false},
				map[string]any{"name": "v1", "served": true},
				map[string]any{"name": "v3beta1", "served": true},
			},
		},
	}}
	kcp := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), resourceSchema)
	var exportErr, schemaErr error
	kcp.PrependReactor("get", "apiresourceschemas", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if schemaErr != nil && action.(clienttesting.GetAction).GetName() == resourceSchema.GetName() {
			return true, nil, schemaErr
		}
		return false, nil, nil
	})
	entry := &providersv1alpha1.CatalogEntry{
		ObjectMeta: metav1.ObjectMeta{Name: "demo"},
		Spec: providersv1alpha1.CatalogEntrySpec{
			DisplayName: "Demo",
			Export:      &providersv1alpha1.ProviderExport{Name: "demo"},
			Serving: &providersv1alpha1.ProviderServing{
				UI: &providersv1alpha1.ProviderUI{
					BuiltinRoute: "demo",
					ResourceRoutes: []providersv1alpha1.ProviderUIResourceRoute{
						{Resource: "widgets", Label: "Open widget"},
						{Resource: "widgets"},
						{Resource: "unowned"},
						{Resource: "ambiguous"},
						{Resource: "missing"},
					},
				},
			},
		},
	}
	reg := NewRegistry()
	c := fake.NewClientBuilder().WithScheme(newProviderTestScheme(t)).
		WithStatusSubresource(entry).WithObjects(entry).Build()
	r := &CatalogReconciler{
		mgr: testfakes.NewManager(c), reg: reg, noKCP: true,
		resolveAPIExport: func(ctx context.Context, _, _ string, routes []providersv1alpha1.ProviderUIResourceRoute, previous []UIResourceRoute) (providerExportProjection, error) {
			if exportErr != nil {
				return providerExportProjection{}, exportErr
			}
			resolved, issues, retry := resolveUIResourceRoutes(ctx, kcp, export, routes, previous)
			return providerExportProjection{groups: APIExportGroups(export), routes: resolved, routeIssues: issues, retryRoutes: retry}, nil
		},
	}
	result, err := r.Reconcile(t.Context(), testfakes.NewRequest("cluster", "", "demo"))
	if err != nil || result.RequeueAfter == 0 {
		t.Fatalf("reconcile should retry omitted routes: %v, %v", result, err)
	}
	provider, ok := reg.Get("demo")
	want := []UIResourceRoute{{APIVersion: group + "/v1", Kind: "Widget", Resource: "widgets", PathTemplate: "widgets/{name}", Label: "Open widget", schemaName: resourceSchema.GetName()}}
	if !ok || !reflect.DeepEqual(provider.ResourceRoutes, want) {
		t.Fatalf("expected only the verified route, got %+v", provider)
	}
	if err := c.Get(t.Context(), types.NamespacedName{Name: "demo"}, entry); err != nil {
		t.Fatal(err)
	}
	condition := findCondition(entry.Status.Conditions, "ResourceRoutesResolved")
	if condition == nil || condition.Status != metav1.ConditionFalse || condition.Reason != "RoutesOmitted" {
		t.Fatalf("expected route status listing the omissions, got %+v", condition)
	}
	for _, want := range []string{"declared more than once", "not served", "ambiguous", "reading APIResourceSchema"} {
		if !strings.Contains(condition.Message, want) {
			t.Errorf("missing route status detail %q in %q", want, condition.Message)
		}
	}

	checkRoutes := func(want []UIResourceRoute) {
		t.Helper()
		if _, err := r.Reconcile(t.Context(), testfakes.NewRequest("cluster", "", "demo")); err != nil {
			t.Fatal(err)
		}
		provider, _ := reg.Get("demo")
		if !reflect.DeepEqual(provider.ResourceRoutes, want) {
			t.Fatalf("expected routes %+v, got %+v", want, provider.ResourceRoutes)
		}
	}
	exportErr = fmt.Errorf("connection reset")
	checkRoutes(want)
	exportErr = nil
	schemaErr = apierrors.NewServiceUnavailable("try again")
	checkRoutes(want)

	if err := c.Get(t.Context(), types.NamespacedName{Name: "demo"}, entry); err != nil {
		t.Fatal(err)
	}
	entry.Spec.Serving.UI.ResourceRoutes[0].PathTemplate = "new/{name}"
	if err := c.Update(t.Context(), entry); err != nil {
		t.Fatal(err)
	}
	checkRoutes(nil)
	schemaErr = nil
	want[0].PathTemplate = "new/{name}"
	checkRoutes(want)
	schemaErr = apierrors.NewNotFound(apiResourceSchemaGVR.GroupResource(), resourceSchema.GetName())
	checkRoutes(nil)
}

func TestInvalidFirstResourceRouteStillReportsDuplicateWithoutRetry(t *testing.T) {
	export := fakeAPIExport("demo", [2]string{"widgets.example.test", "widgets"})
	declared := []providersv1alpha1.ProviderUIResourceRoute{
		{Resource: "widgets", PathTemplate: "/widgets/{name}"},
		{Resource: "widgets"},
	}
	resolved, issues, retry := resolveUIResourceRoutes(t.Context(), nil, export, declared, nil)
	if len(resolved) != 0 || len(issues) != 2 || !strings.Contains(issues[1], "more than once") || retry {
		t.Fatalf("expected the invalid first route and duplicate to be diagnosed without retry, got %v, %v, %v", resolved, issues, retry)
	}
}
