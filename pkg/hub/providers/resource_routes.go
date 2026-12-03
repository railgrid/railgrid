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
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/dynamic"

	providersv1alpha1 "github.com/railgrid/railgrid/apis/providers/v1alpha1"
)

type providerExportProjection struct {
	groups      []string
	routes      []UIResourceRoute
	routeIssues []string
	retryRoutes bool
}

var apiResourceSchemaGVR = kcpapisv1alpha1.SchemeGroupVersion.WithResource("apiresourceschemas")

func resolveUIResourceRoutes(ctx context.Context, cl dynamic.Interface, export *unstructured.Unstructured, declared []providersv1alpha1.ProviderUIResourceRoute, previous []UIResourceRoute) ([]UIResourceRoute, []string, bool) {
	if len(declared) == 0 {
		return nil, nil, false
	}
	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	type exportResource struct{ group, schemaName string }
	byName := make(map[string][]exportResource, len(resources))
	for _, raw := range resources {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name, _ := entry["name"].(string)
		group, _ := entry["group"].(string)
		schemaName, _ := entry["schema"].(string)
		if group != "" {
			byName[name] = append(byName[name], exportResource{group, schemaName})
		}
	}

	var routes []UIResourceRoute
	var issues []string
	var retry bool
	seen := make(map[string]bool, len(declared))
	for _, route := range declared {
		name := route.Resource
		if seen[name] {
			issues = append(issues, fmt.Sprintf("%q is declared more than once", name))
			continue
		}
		seen[name] = true
		template, label := resourceRouteDisplay(route)
		matches := byName[name]
		switch {
		case !validUIResourcePathTemplate(template):
			issues = append(issues, fmt.Sprintf("%q has an invalid pathTemplate", name))
			continue
		case len(matches) == 0:
			issues = append(issues, fmt.Sprintf("%q is not served by this APIExport", name))
			retry = true
			continue
		case len(matches) > 1:
			issues = append(issues, fmt.Sprintf("%q is ambiguous across API groups", name))
			continue
		}
		match := matches[0]
		if match.schemaName == "" {
			issues = append(issues, fmt.Sprintf("%q: APIExport has no schema reference", name))
			retry = true
			continue
		}
		obj, err := cl.Resource(apiResourceSchemaGVR).Get(ctx, match.schemaName, metav1.GetOptions{})
		if err != nil {
			issues = append(issues, fmt.Sprintf("%q: reading APIResourceSchema %q: %v", name, match.schemaName, err))
			transient := transientRouteRead(err)
			retry = retry || transient || apierrors.IsNotFound(err)
			if transient {
				prior := previousResourceRoute(previous, name, template, label)
				gv, parseErr := schema.ParseGroupVersion(prior.APIVersion)
				if prior.schemaName == match.schemaName && parseErr == nil && gv.Group == match.group {
					routes = append(routes, prior)
				}
			}
			continue
		}
		resource, err := uiResourceRouteFromSchema(obj, match.group, name)
		if err != nil {
			issues = append(issues, fmt.Sprintf("%q: %v", name, err))
			continue
		}
		resource.PathTemplate = template
		resource.Label = label
		resource.schemaName = match.schemaName
		routes = append(routes, resource)
	}
	return routes, issues, retry
}

func resourceRouteDisplay(route providersv1alpha1.ProviderUIResourceRoute) (template, label string) {
	template = strings.TrimSpace(route.PathTemplate)
	if template == "" {
		template = route.Resource + "/{name}"
	}
	return template, strings.TrimSpace(route.Label)
}

func previousResourceRoute(previous []UIResourceRoute, name, template, label string) UIResourceRoute {
	for _, route := range previous {
		if route.Resource == name && route.PathTemplate == template && route.Label == label {
			return route
		}
	}
	return UIResourceRoute{}
}

func retainUIResourceRoutes(previous []UIResourceRoute, declared []providersv1alpha1.ProviderUIResourceRoute) []UIResourceRoute {
	var retained []UIResourceRoute
	seen := make(map[string]bool, len(declared))
	for _, declaration := range declared {
		name := declaration.Resource
		if seen[name] {
			continue
		}
		seen[name] = true
		template, label := resourceRouteDisplay(declaration)
		if route := previousResourceRoute(previous, name, template, label); route.Resource != "" {
			retained = append(retained, route)
		}
	}
	return retained
}

func transientRouteRead(err error) bool {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return true
	}
	code := status.Status().Code
	return code == 0 || code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= 500
}

func uiResourceRouteFromSchema(obj *unstructured.Unstructured, group, name string) (UIResourceRoute, error) {
	schemaName := obj.GetName()
	var resourceSchema kcpapisv1alpha1.APIResourceSchema
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &resourceSchema); err != nil {
		return UIResourceRoute{}, fmt.Errorf("decoding APIResourceSchema %q: %w", schemaName, err)
	}
	spec := resourceSchema.Spec
	if spec.Group != group || spec.Names.Plural != name || spec.Names.Kind == "" {
		return UIResourceRoute{}, fmt.Errorf("APIResourceSchema %q does not match the exported resource", schemaName)
	}
	if spec.Scope != apiextensionsv1.ClusterScoped {
		return UIResourceRoute{}, fmt.Errorf("UI resource routes require a cluster-scoped schema")
	}
	// The linker lists each resource once, using Kubernetes version preference.
	var preferred string
	for _, candidate := range spec.Versions {
		if candidate.Served && (preferred == "" || version.CompareKubeAwareVersionStrings(candidate.Name, preferred) > 0) {
			preferred = candidate.Name
		}
	}
	if preferred == "" {
		return UIResourceRoute{}, fmt.Errorf("APIResourceSchema %q has no served version", schemaName)
	}
	return UIResourceRoute{
		APIVersion: schema.GroupVersion{Group: group, Version: preferred}.String(),
		Resource:   name, Kind: spec.Names.Kind,
	}, nil
}

var uiResourcePathSegment = regexp.MustCompile(`^[a-zA-Z0-9_~-][a-zA-Z0-9._~-]*$`)

// validUIResourcePathTemplate accepts a provider-relative path with a name
// placeholder and literal URL-safe segments. Keep in sync with PortalKit.
func validUIResourcePathTemplate(tpl string) bool {
	if !strings.Contains(tpl, "{name}") {
		return false
	}
	for _, segment := range strings.Split(strings.ReplaceAll(tpl, "{name}", "name"), "/") {
		if !uiResourcePathSegment.MatchString(segment) {
			return false
		}
	}
	return true
}
