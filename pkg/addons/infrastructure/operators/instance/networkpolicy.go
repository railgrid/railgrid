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

package instance

// Tenant runtime-namespace ingress isolation: the per-namespace NetworkPolicy
// that stops one workspace's pods from reaching another workspace's pods on
// the shared runtime cluster. Policy shape: networkpolicy.Build.

import (
	"context"
	"fmt"
	"maps"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/networkpolicy"
)

var networkPolicyGVR = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}

// networkPolicyGVK is the kind the runtime cache watches the provider-owned
// policies as (watch.go), so a deleted or hand-edited policy re-enqueues the
// Instances of its workspace instead of waiting for a resync.
var networkPolicyGVK = networkingv1.SchemeGroupVersion.WithKind("NetworkPolicy")

// networkPolicyNamespaceUIDAnnotation records on the policy the UID of the
// namespace instance it was converged for, so a cached copy left over from a
// deleted namespace of the same name is never taken for the live one.
const networkPolicyNamespaceUIDAnnotation = "infrastructure.railgrid.ai/namespace-uid"

// policyCacheReadTimeout bounds a read of the policy cache. An informer that
// cannot sync (a runtime credential without cluster-wide list/watch on
// networkpolicies) would otherwise block the read, and with it every
// reconcile, until the reconcile's context ends; past this the live API is
// asked instead, which fails or succeeds on its own.
const policyCacheReadTimeout = 2 * time.Second

// ensureTenantNetworkPolicy converges the isolation policy of one runtime
// namespace on the configuration: create-or-update it when enabled, remove
// the provider-owned copy when disabled. It runs from ensureNamespace, i.e.
// before the runtime CR (and therefore any workload) is written.
//
// Enabled, the policy is first looked up in the runtime cache (c.policies),
// which the policy watch keeps current: a policy seen there converged for
// this namespace instance (spec, labels, workspace and namespace-UID
// annotations) costs no API call. A miss, a drifted copy, a copy from an
// earlier namespace of the same name, or a cache that does not answer in time
// goes to the live API. A policy deleted or edited after the cache saw it is
// rewritten by the reconcile its own event triggers. An error fails the
// reconcile: the operator asked for isolation, so workloads must not be
// materialized without it.
//
// Disabled, removal is best-effort and never fails a reconcile, so a runtime
// credential without networkpolicies permissions keeps working with the
// default configuration. It is tried once per namespace instance (UID) per
// process: that memo only spares repeated reads, the runtime cluster stays
// the record, and a restart merely checks once more.
func (c *Controller) ensureTenantNetworkPolicy(ctx context.Context, ns, tenant string, namespaceUID types.UID) error {
	if !c.cfg.NetworkPolicy.Enabled {
		if v, ok := c.networkPolicyCleared.Load(ns); ok && v.(types.UID) == namespaceUID {
			return nil
		}
		c.removeTenantNetworkPolicy(ctx, ns)
		c.networkPolicyCleared.Store(ns, namespaceUID)
		return nil
	}
	desired := c.desiredNetworkPolicy(ns, tenant, namespaceUID)
	if c.policies != nil {
		cached := &unstructured.Unstructured{}
		cached.SetGroupVersionKind(networkPolicyGVK)
		readCtx, cancel := context.WithTimeout(ctx, policyCacheReadTimeout)
		err := c.policies.Get(readCtx, client.ObjectKey{Namespace: ns, Name: desired.Name}, cached)
		cancel()
		if err == nil {
			current := &networkingv1.NetworkPolicy{}
			if cerr := runtime.DefaultUnstructuredConverter.FromUnstructured(cached.Object, current); cerr == nil && networkPolicyConverged(current, desired) {
				return nil
			}
		} else if !apierrors.IsNotFound(err) {
			klog.FromContext(ctx).V(2).Info("network policy cache did not answer; reading the runtime cluster", "namespace", ns, "err", err)
		}
	}
	return c.applyTenantNetworkPolicy(ctx, ns, tenant, namespaceUID)
}

// desiredNetworkPolicy is the isolation policy of one runtime namespace,
// annotated with the workspace it belongs to, so the policy watch can map an
// event on it back to that workspace's Instances, and with the namespace
// instance it was written for.
func (c *Controller) desiredNetworkPolicy(ns, tenant string, namespaceUID types.UID) *networkingv1.NetworkPolicy {
	desired := networkpolicy.Build(ns, tenant, c.cfg.NetworkPolicy)
	desired.Annotations = map[string]string{
		infrav1alpha1.RailgridInstanceClusterAnnotation: tenant,
		networkPolicyNamespaceUIDAnnotation:             string(namespaceUID),
	}
	return desired
}

// networkPolicyConverged reports whether current carries desired's spec, and
// its labels and annotations among its own.
func networkPolicyConverged(current, desired *networkingv1.NetworkPolicy) bool {
	return equalOn(current.Labels, desired.Labels) && equalOn(current.Annotations, desired.Annotations) &&
		equality.Semantic.DeepEqual(current.Spec, desired.Spec)
}

// applyTenantNetworkPolicy creates the policy, or updates an existing object
// of the same name whose spec or ownership labels drifted. Idempotent: an
// already-converged policy is left untouched.
func (c *Controller) applyTenantNetworkPolicy(ctx context.Context, ns, tenant string, namespaceUID types.UID) error {
	desired := c.desiredNetworkPolicy(ns, tenant, namespaceUID)
	policies := c.cfg.Runtime.Resource(networkPolicyGVR).Namespace(ns)

	existing, err := policies.Get(ctx, desired.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		obj, cerr := toUnstructuredNetworkPolicy(desired)
		if cerr != nil {
			return cerr
		}
		_, cerr = policies.Create(ctx, obj, metav1.CreateOptions{})
		if cerr == nil {
			return nil
		}
		if !apierrors.IsAlreadyExists(cerr) {
			return fmt.Errorf("create networkpolicy %s/%s: %w", ns, desired.Name, cerr)
		}
		// A concurrent writer created it first: converge what is there.
		existing, err = policies.Get(ctx, desired.Name, metav1.GetOptions{})
	}
	if err != nil {
		return fmt.Errorf("get networkpolicy %s/%s: %w", ns, desired.Name, err)
	}

	current := &networkingv1.NetworkPolicy{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(existing.Object, current); err != nil {
		return fmt.Errorf("decode networkpolicy %s/%s: %w", ns, desired.Name, err)
	}
	if networkPolicyConverged(current, desired) {
		return nil
	}

	// Keep foreign labels/annotations (operators may add their own), own the
	// spec and our labels and annotation.
	if current.Labels == nil {
		current.Labels = map[string]string{}
	}
	maps.Copy(current.Labels, desired.Labels)
	if current.Annotations == nil {
		current.Annotations = map[string]string{}
	}
	maps.Copy(current.Annotations, desired.Annotations)
	current.Spec = desired.Spec
	current.TypeMeta = desired.TypeMeta
	obj, err := toUnstructuredNetworkPolicy(current)
	if err != nil {
		return err
	}
	if _, err := policies.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update networkpolicy %s/%s: %w", ns, desired.Name, err)
	}
	return nil
}

// removeTenantNetworkPolicy deletes the provider-owned policy if one exists.
// Objects without the ownership labels are left alone, and every failure is
// logged, not returned (see ensureTenantNetworkPolicy).
func (c *Controller) removeTenantNetworkPolicy(ctx context.Context, ns string) {
	log := klog.FromContext(ctx).WithValues("namespace", ns, "networkPolicy", networkpolicy.Name)
	policies := c.cfg.Runtime.Resource(networkPolicyGVR).Namespace(ns)
	existing, err := policies.Get(ctx, networkpolicy.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return
	}
	if err != nil {
		log.V(2).Info("tenant network policy disabled; could not check for a stale policy", "err", err)
		return
	}
	if !networkpolicy.IsProviderOwned(existing.GetLabels()) {
		return
	}
	uid := existing.GetUID()
	err = policies.Delete(ctx, networkpolicy.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if err != nil && !apierrors.IsNotFound(err) {
		log.Info("tenant network policy disabled; failed to remove the provider-owned policy", "err", err)
		return
	}
	log.Info("tenant network policy disabled; removed the provider-owned policy")
}

func toUnstructuredNetworkPolicy(np *networkingv1.NetworkPolicy) (*unstructured.Unstructured, error) {
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(np)
	if err != nil {
		return nil, fmt.Errorf("encode networkpolicy %s/%s: %w", np.Namespace, np.Name, err)
	}
	return &unstructured.Unstructured{Object: obj}, nil
}
