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

package resources

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// GatewayGroup is the API group of Gateway API. Its kinds are handled as
// unstructured objects: the operator does not depend on the Go module.
const GatewayGroup = "gateway.networking.k8s.io"

var (
	// HTTPRouteGVK is the HTTPRoute the operator creates.
	HTTPRouteGVK = schema.GroupVersionKind{Group: GatewayGroup, Version: "v1", Kind: "HTTPRoute"}

	// BackendTLSPolicyGVK is the BackendTLSPolicy of a current Gateway API.
	// An older one serves BackendTLSPolicyV1Alpha3GVK only, so a watch is
	// added on what ServedBackendTLSPolicyGVK returns.
	BackendTLSPolicyGVK = schema.GroupVersionKind{Group: GatewayGroup, Version: "v1", Kind: "BackendTLSPolicy"}

	// BackendTLSPolicyV1Alpha3GVK is the BackendTLSPolicy before it became
	// v1. The two have the same shape as far as the operator fills it.
	BackendTLSPolicyV1Alpha3GVK = schema.GroupVersionKind{Group: GatewayGroup, Version: "v1alpha3", Kind: "BackendTLSPolicy"}
)

// ErrGatewayKindNotServed is returned, wrapped, when the hosting cluster
// does not serve a Gateway API kind the operator needs. Gateway API is
// brought by the administrator, so this is reported, not repaired.
var ErrGatewayKindNotServed = errors.New("the cluster does not serve this Gateway API kind")

// HTTPRouteRule sends the requests below a path to a Service of the
// Platform's namespace.
type HTTPRouteRule struct {
	// PathPrefix is matched as a path prefix. Empty, it is "/".
	PathPrefix string

	// Exact matches PathPrefix as the whole path instead: the rule is for
	// that one path and nothing below it.
	Exact bool

	// ServiceName and Port are the backend.
	ServiceName string
	Port        int32

	// RedirectTo, set, makes the rule a redirect the Gateway answers itself
	// (a RequestRedirect filter, 302, to this path on the same host) and
	// not a route to a backend: ServiceName and Port are then unused.
	RedirectTo string
}

// HTTPRoute is an HTTPRoute the operator keeps on the Platform's Gateway.
type HTTPRoute struct {
	// Name is the route's name: RouteName of the component, or
	// AddonRouteName.
	Name string

	// Component labels the route, as in Labels.
	Component string

	// Labels are the route's labels. Nil, they are Labels of the Platform
	// and Component; an add-on's route carries AddonLabels instead.
	Labels map[string]string

	// Hostnames are the hosts the route answers for.
	Hostnames []string

	// Rules are matched by the Gateway most specific prefix first, whatever
	// their order here.
	Rules []HTTPRouteRule

	// DisableTimeouts turns off the Gateway's request and backend request
	// timeouts on every rule. It is for what streams for as long as the
	// client likes: a watch, an exec or a tunnel through kcp.
	DisableTimeouts bool
}

// BackendTLSPolicy has the Gateway speak TLS to a Service that serves a
// certificate of the internal authority, and verify it.
type BackendTLSPolicy struct {
	// Name is the policy's name, RouteName of the component.
	Name string

	// Component labels the policy, as in Labels.
	Component string

	// ServiceName is the Service of the Platform's namespace the policy is
	// for.
	ServiceName string

	// Hostname is the name the Gateway expects in the backend's
	// certificate and sends as SNI: one of the names the serving
	// certificate was requested for.
	Hostname string

	// CAConfigMapName is the ConfigMap with the authority's certificate
	// under CACertKey. Empty, it is InternalCAConfigMapName.
	CAConfigMapName string
}

// RoutesManaged is whether the operator creates the routes that publish the
// Platform: spec.gateway.manageRoutes, true when unset.
func RoutesManaged(platform *operatorv1alpha1.Platform) bool {
	return platform.Spec.Gateway.ManageRoutes == nil || *platform.Spec.Gateway.ManageRoutes
}

// GatewayKindsServed is whether the cluster serves the HTTPRoute the
// operator creates, and a BackendTLSPolicy in a version it knows. A
// sub-reconciler asks in Setup, to watch only what exists.
func GatewayKindsServed(mapper meta.RESTMapper) (httpRoute, backendTLSPolicy bool) {
	_, routeErr := servedGVK(mapper, HTTPRouteGVK)
	_, policyErr := ServedBackendTLSPolicyGVK(mapper)
	return routeErr == nil, policyErr == nil
}

// ServedBackendTLSPolicyGVK is the BackendTLSPolicy the cluster serves: v1
// when it does, v1alpha3 otherwise. The error wraps ErrGatewayKindNotServed
// when it serves neither.
func ServedBackendTLSPolicyGVK(mapper meta.RESTMapper) (schema.GroupVersionKind, error) {
	return servedGVK(mapper, BackendTLSPolicyGVK, BackendTLSPolicyV1Alpha3GVK)
}

// servedGVK returns the first of candidates the mapper knows.
func servedGVK(mapper meta.RESTMapper, candidates ...schema.GroupVersionKind) (schema.GroupVersionKind, error) {
	for _, gvk := range candidates {
		_, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err == nil {
			return gvk, nil
		}
		if !meta.IsNoMatchError(err) {
			return schema.GroupVersionKind{}, fmt.Errorf("looking up %s: %w", gvk, err)
		}
	}
	return schema.GroupVersionKind{}, fmt.Errorf("%s %s: %w", candidates[0].Group, candidates[0].Kind, ErrGatewayKindNotServed)
}

// EnsureHTTPRoute creates or updates an HTTPRoute attached to the Platform's
// spec.gateway.parentRef and owned by owner: the Platform itself for a route
// of the platform, the PlatformAddon for an add-on's, which is then collected
// with the add-on. The caller checks RoutesManaged first. The error wraps
// ErrGatewayKindNotServed when the cluster has no HTTPRoute.
func EnsureHTTPRoute(ctx context.Context, c client.Client, scheme *runtime.Scheme, platform *operatorv1alpha1.Platform, owner client.Object, route HTTPRoute) error {
	parent := platform.Spec.Gateway.ParentRef
	if parent == nil {
		return errors.New("spec.gateway.parentRef is not set")
	}
	if len(route.Rules) == 0 {
		return fmt.Errorf("HTTPRoute %s has no rule", route.Name)
	}
	if _, err := servedGVK(c.RESTMapper(), HTTPRouteGVK); err != nil {
		return err
	}

	// Every field the API server would default is written out, so that the
	// route read back equals the one built here and is not updated on
	// every pass.
	parentNamespace := parent.Namespace
	if parentNamespace == "" {
		parentNamespace = platform.Namespace
	}
	parentRef := map[string]any{
		"group":     GatewayGroup,
		"kind":      "Gateway",
		"name":      parent.Name,
		"namespace": parentNamespace,
	}
	if parent.SectionName != "" {
		parentRef["sectionName"] = parent.SectionName
	}

	rules := make([]any, 0, len(route.Rules))
	for _, r := range route.Rules {
		prefix := r.PathPrefix
		if prefix == "" {
			prefix = "/"
		}
		matchType := "PathPrefix"
		if r.Exact {
			matchType = "Exact"
		}
		rule := map[string]any{
			"matches": []any{map[string]any{
				"path": map[string]any{"type": matchType, "value": prefix},
			}},
		}
		if r.RedirectTo != "" {
			// A redirect has no backend: the Gateway API refuses backendRefs
			// next to a RequestRedirect filter.
			rule["filters"] = []any{map[string]any{
				"type": "RequestRedirect",
				"requestRedirect": map[string]any{
					"path":       map[string]any{"type": "ReplaceFullPath", "replaceFullPath": r.RedirectTo},
					"statusCode": int64(302),
				},
			}}
			rules = append(rules, rule)
			continue
		}
		rule["backendRefs"] = []any{map[string]any{
			"group":  "",
			"kind":   "Service",
			"name":   r.ServiceName,
			"port":   int64(r.Port),
			"weight": int64(1),
		}}
		if route.DisableTimeouts {
			rule["timeouts"] = map[string]any{"request": "0s", "backendRequest": "0s"}
		}
		rules = append(rules, rule)
	}

	spec := map[string]any{
		"parentRefs": []any{parentRef},
		"rules":      rules,
	}
	if len(route.Hostnames) > 0 {
		hostnames := make([]any, 0, len(route.Hostnames))
		for _, h := range route.Hostnames {
			hostnames = append(hostnames, h)
		}
		spec["hostnames"] = hostnames
	}

	labels := route.Labels
	if labels == nil {
		labels = Labels(platform, route.Component)
	}
	obj := newUnstructured(HTTPRouteGVK, platform.Namespace, route.Name)
	if _, err := Apply(ctx, c, scheme, owner, obj, func() error {
		obj.SetLabels(MergeLabels(obj.GetLabels(), labels))
		obj.Object["spec"] = spec
		return nil
	}); err != nil {
		return fmt.Errorf("HTTPRoute %s: %w", route.Name, err)
	}
	return nil
}

// EnsureBackendTLSPolicy creates or updates a BackendTLSPolicy owned by the
// Platform, in the version the cluster serves. The error wraps
// ErrGatewayKindNotServed when it serves none: the Gateway cannot then
// verify a backend that serves TLS, and the caller reports that.
func EnsureBackendTLSPolicy(ctx context.Context, c client.Client, scheme *runtime.Scheme, platform *operatorv1alpha1.Platform, policy BackendTLSPolicy) error {
	gvk, err := ServedBackendTLSPolicyGVK(c.RESTMapper())
	if err != nil {
		return err
	}
	configMap := policy.CAConfigMapName
	if configMap == "" {
		configMap = InternalCAConfigMapName(platform)
	}
	spec := map[string]any{
		"targetRefs": []any{map[string]any{
			"group": "",
			"kind":  "Service",
			"name":  policy.ServiceName,
		}},
		"validation": map[string]any{
			"caCertificateRefs": []any{map[string]any{
				"group": "",
				"kind":  "ConfigMap",
				"name":  configMap,
			}},
			"hostname": policy.Hostname,
		},
	}

	obj := newUnstructured(gvk, platform.Namespace, policy.Name)
	if _, err := Apply(ctx, c, scheme, platform, obj, func() error {
		obj.SetLabels(MergeLabels(obj.GetLabels(), Labels(platform, policy.Component)))
		obj.Object["spec"] = spec
		return nil
	}); err != nil {
		return fmt.Errorf("BackendTLSPolicy %s: %w", policy.Name, err)
	}
	return nil
}

// DeleteRoutes deletes the HTTPRoutes and BackendTLSPolicies owner controls:
// a Platform's own, or one PlatformAddon's. It is for when RoutesManaged is
// false, and for an owner that no longer has anything to publish. Each owner
// removes its own: a Platform's call leaves its add-ons' routes to the
// PlatformAddon controller, which is reconciled by the same change. Kinds
// the cluster does not serve are skipped, and so is everything the
// administrator created.
func DeleteRoutes(ctx context.Context, c client.Client, owner client.Object) error {
	return DeleteRoutesExcept(ctx, c, owner, nil)
}

// DeleteRoutesExcept is DeleteRoutes for an owner that keeps some routes:
// the HTTPRoutes and BackendTLSPolicies owner controls are deleted unless
// keep has their name. It is how an owner with several routes drops the ones
// it no longer publishes.
func DeleteRoutesExcept(ctx context.Context, c client.Client, owner client.Object, keep map[string]bool) error {
	gvks := []schema.GroupVersionKind{}
	if gvk, err := servedGVK(c.RESTMapper(), HTTPRouteGVK); err == nil {
		gvks = append(gvks, gvk)
	} else if !errors.Is(err, ErrGatewayKindNotServed) {
		return err
	}
	if gvk, err := ServedBackendTLSPolicyGVK(c.RESTMapper()); err == nil {
		gvks = append(gvks, gvk)
	} else if !errors.Is(err, ErrGatewayKindNotServed) {
		return err
	}

	for _, gvk := range gvks {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
		if err := c.List(ctx, list, client.InNamespace(owner.GetNamespace()), client.MatchingLabels{
			LabelManagedBy: ManagedBy,
		}); err != nil {
			return fmt.Errorf("listing %s: %w", gvk.Kind, err)
		}
		for i := range list.Items {
			item := &list.Items[i]
			// The owner decides, not the labels: an add-on's route carries
			// its Platform's name as a label and is the add-on's all the
			// same.
			if !metav1.IsControlledBy(item, owner) || keep[item.GetName()] {
				continue
			}
			if err := c.Delete(ctx, item); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("deleting %s %s: %w", gvk.Kind, item.GetName(), err)
			}
		}
	}
	return nil
}

// DeleteRoute deletes the HTTPRoute called name and the BackendTLSPolicy of
// the same name, each when it exists and owner controls it: one component's
// way out of the Gateway, where DeleteRoutes is every component's. Kinds the
// cluster does not serve are skipped.
func DeleteRoute(ctx context.Context, c client.Client, owner client.Object, name string) error {
	gvks := []schema.GroupVersionKind{}
	if gvk, err := servedGVK(c.RESTMapper(), HTTPRouteGVK); err == nil {
		gvks = append(gvks, gvk)
	} else if !errors.Is(err, ErrGatewayKindNotServed) {
		return err
	}
	if gvk, err := ServedBackendTLSPolicyGVK(c.RESTMapper()); err == nil {
		gvks = append(gvks, gvk)
	} else if !errors.Is(err, ErrGatewayKindNotServed) {
		return err
	}
	for _, gvk := range gvks {
		obj := newUnstructured(gvk, owner.GetNamespace(), name)
		if err := c.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("reading %s %s: %w", gvk.Kind, name, err)
		}
		if !metav1.IsControlledBy(obj, owner) {
			continue
		}
		if err := c.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting %s %s: %w", gvk.Kind, name, err)
		}
	}
	return nil
}

func newUnstructured(gvk schema.GroupVersionKind, namespace, name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	obj.SetNamespace(namespace)
	obj.SetName(name)
	return obj
}
