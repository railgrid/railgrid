// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package instance

// Event sources beyond the Instance itself. The reconcile used to discover
// every change on the far side of the seam by timer — a short status-mirror
// poll against the runtime cluster, a per-reconcile Template GET and a
// per-pass tenant Secret GET. Each of those is now a watch that maps its
// events back onto Instance requests:
//
//   - runtime CRs (per-template GVR, dynamic) → the Instance that owns them,
//     through the annotations syncRuntime stamps (runtimeWatches, mapRuntimeObject);
//   - Templates in the provider workspace → every Instance of that template,
//     across all engaged tenant clusters (instanceIndex, mapTemplate);
//   - tenant Secrets through the APIExport virtual workspace → the Instance(s)
//     whose bridge reads them (mapSecret);
//   - the bridged Secrets on the runtime cluster → the Instance they were
//     bridged for, through the same annotations as the runtime CRs;
//   - the tenant isolation NetworkPolicies on the runtime cluster → the
//     Instances of the workspace they isolate (mapNetworkPolicy).
//
// Nothing else is timer-driven. The one RequeueAfter left is the exact
// lifecycle deadline of a development Instance (lifecycleRequeueAfter), which
// is computed from the object's own spec/status rather than polled — the third
// sanctioned use in docs/provider-connectivity-contract.md § "Pillar 1
// carve-outs".

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/networkpolicy"
)

// instanceIndex is the cluster → Instance → Template index the reconciler
// maintains for the mappers. Instances live in tenant clusters reached
// through the virtual workspace, so a Template or Secret event can't be
// mapped by a plain List against one cache; the index answers "which
// Instances use template X" and "which Instances in cluster C are named N"
// from what the reconciler has already seen. Every Instance is reconciled
// when its cluster engages (informer initial list), so the index is complete
// once the controller is warm; entries are dropped when the Instance is gone.
type instanceIndex struct {
	mu sync.RWMutex
	// byCluster: cluster name → Instance key → what that Instance references.
	byCluster map[multicluster.ClusterName]map[types.NamespacedName]instanceRefs
}

// instanceRefs is what one Instance points at, as of its last reconcile: the
// Template it is provisioned from and the tenant Secrets its typed
// cross-provider references name. The Secret names are held here because they
// are the ONLY way back from a Secret event to the Instances that read it —
// the bridge no longer derives a name from the instance's, so the mapping is
// not computable from the event alone.
type instanceRefs struct {
	template string
	secrets  []string
}

func newInstanceIndex() *instanceIndex {
	return &instanceIndex{byCluster: map[multicluster.ClusterName]map[types.NamespacedName]instanceRefs{}}
}

// set records (or refreshes) what an Instance references. Blank secret names
// are dropped, so an Instance with no refs indexes none.
func (ix *instanceIndex) set(cluster multicluster.ClusterName, key types.NamespacedName, template string, secrets ...string) {
	kept := make([]string, 0, len(secrets))
	for _, name := range secrets {
		if name = strings.TrimSpace(name); name != "" {
			kept = append(kept, name)
		}
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	m, ok := ix.byCluster[cluster]
	if !ok {
		m = map[types.NamespacedName]instanceRefs{}
		ix.byCluster[cluster] = m
	}
	m[key] = instanceRefs{template: template, secrets: kept}
}

// remove forgets an Instance that no longer exists.
func (ix *instanceIndex) remove(cluster multicluster.ClusterName, key types.NamespacedName) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	m, ok := ix.byCluster[cluster]
	if !ok {
		return
	}
	delete(m, key)
	if len(m) == 0 {
		delete(ix.byCluster, cluster)
	}
}

// byTemplate returns a request for every indexed Instance of the template,
// across all clusters.
func (ix *instanceIndex) byTemplate(template string) []mcreconcile.Request {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	var out []mcreconcile.Request
	for cluster, m := range ix.byCluster {
		for key, refs := range m {
			if refs.template == template {
				out = append(out, request(cluster, key))
			}
		}
	}
	return out
}

// bySecret returns a request for every indexed Instance in the cluster whose
// typed references name the Secret. An unreferenced Secret maps to nothing,
// which is what keeps a busy credentials namespace from re-reconciling
// everything.
func (ix *instanceIndex) bySecret(cluster multicluster.ClusterName, name string) []mcreconcile.Request {
	if name == "" {
		return nil
	}
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	var out []mcreconcile.Request
	for key, refs := range ix.byCluster[cluster] {
		if slices.Contains(refs.secrets, name) {
			out = append(out, request(cluster, key))
		}
	}
	return out
}

// inCluster returns a request for every indexed Instance in the cluster; a
// non-empty name narrows it to the Instances of that name (the Instance kind
// is cluster-scoped today, but the index doesn't assume it).
func (ix *instanceIndex) inCluster(cluster multicluster.ClusterName, name string) []mcreconcile.Request {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	var out []mcreconcile.Request
	for key := range ix.byCluster[cluster] {
		if name == "" || key.Name == name {
			out = append(out, request(cluster, key))
		}
	}
	return out
}

func request(cluster multicluster.ClusterName, key types.NamespacedName) mcreconcile.Request {
	return mcreconcile.Request{ClusterName: cluster, Request: reconcile.Request{NamespacedName: key}}
}

// mapTemplate maps a Template event (in the provider workspace) to every
// Instance referencing it and drops the Template's compiled contract from
// the cache, so the reconciles it triggers recompile against the new spec.
// A Template becoming Ready, changing its schema, or being deleted all land
// here; the per-reconcile Template read is served from the informer cache.
func (c *Controller) mapTemplate(_ context.Context, obj client.Object) []mcreconcile.Request {
	name := obj.GetName()
	c.mu.Lock()
	delete(c.contracts, name)
	c.mu.Unlock()
	return c.index.byTemplate(name)
}

// mapSecret maps a tenant Secret event (through the virtual workspace, so the
// cluster is the tenant's logical cluster) to the Instances that REFERENCE it
// through spec.imagePullSecretRef or spec.oidcBridgeSecretRef. There is no
// name convention left to invert: the index remembers what each Instance
// pointed at when it was last reconciled, and only the credentials namespace
// is watched at all.
func (c *Controller) mapSecret(cluster multicluster.ClusterName, obj client.Object) []mcreconcile.Request {
	if obj.GetNamespace() != c.cfg.CredentialsNamespace {
		return nil
	}
	return c.index.bySecret(cluster, obj.GetName())
}

// secretPredicate keeps the Secret watch quiet: only the credentials
// namespace reaches the mapper, which then drops anything unreferenced.
func (c *Controller) secretPredicate() predicate.Predicate {
	return predicate.NewPredicateFuncs(func(obj client.Object) bool {
		return obj.GetNamespace() == c.cfg.CredentialsNamespace
	})
}

// mapRuntimeObject maps a runtime-cluster CR event back to the tenant
// Instance it was materialized from, through the annotations syncRuntime
// stamps. A CR without them (written before the annotations existed, or by
// someone else) maps to nothing; the next reconcile of the owning Instance —
// driven by its own watch — stamps them, and events from then on map.
func mapRuntimeObject(_ context.Context, obj client.Object) []mcreconcile.Request {
	ann := obj.GetAnnotations()
	cluster := ann[infrav1alpha1.RailgridInstanceClusterAnnotation]
	name := ann[infrav1alpha1.RailgridInstanceNameAnnotation]
	if cluster == "" || name == "" {
		return nil
	}
	return []mcreconcile.Request{request(multicluster.ClusterName(cluster), types.NamespacedName{
		Namespace: ann[infrav1alpha1.RailgridInstanceNamespaceAnnotation],
		Name:      name,
	})}
}

// instanceAnnotations are the annotations syncRuntime stamps on the runtime
// CR so mapRuntimeObject can invert it.
func instanceAnnotations(tenant string, inst *unstructured.Unstructured) map[string]string {
	out := map[string]string{
		infrav1alpha1.RailgridInstanceClusterAnnotation: tenant,
		infrav1alpha1.RailgridInstanceNameAnnotation:    inst.GetName(),
	}
	if ns := inst.GetNamespace(); ns != "" {
		out[infrav1alpha1.RailgridInstanceNamespaceAnnotation] = ns
	}
	return out
}

// sourceWatcher is the slice of the controller the registrar needs: adding
// a source, before or after the controller started. controller-runtime
// starts a source added to a running controller immediately.
type sourceWatcher interface {
	Watch(src source.TypedSource[mcreconcile.Request]) error
}

// runtimeWatchRegistrar starts one watch per runtime GVR on the runtime
// cluster's cache, the first time an Instance of a Template with that GVR
// is reconciled (or finalized), and never twice. The set of GVRs is dynamic —
// each Template declares its own instanceCRD — so they can't be declared on
// the builder up front.
//
// Registration is deliberately non-blocking: the source is wrapped so the
// controller never waits for the informer to sync (the CRD behind a GVR is
// established by kro asynchronously; controller-runtime's Kind source polls
// until it exists).
//
// TODO: watches are never unregistered. controller-runtime informers can be
// removed from a cache (cache.RemoveInformer), but the controller keeps no
// handle on the started source; dropping a GVR when its Template is deleted
// would need a cache restart or a per-GVR context. A retired Template's
// informer idles on an empty (or absent) resource, which is cheap, so this
// is left for a later change.
type runtimeWatchRegistrar struct {
	watcher sourceWatcher
	cache   cache.Cache
	// synced reports whether the cache's informer for gvk has synced
	// (informerSynced; replaced in tests).
	synced func(ctx context.Context, gvk schema.GroupVersionKind) bool

	mu         sync.Mutex
	registered map[schema.GroupVersionResource]struct{}
	// confirmed holds the GVRs whose informer was seen synced by an earlier
	// waitable call.
	confirmed map[schema.GroupVersionResource]struct{}
}

func newRuntimeWatchRegistrar(watcher sourceWatcher, c cache.Cache) *runtimeWatchRegistrar {
	return &runtimeWatchRegistrar{
		watcher:    watcher,
		cache:      c,
		synced:     informerSynced(c),
		registered: map[schema.GroupVersionResource]struct{}{},
		confirmed:  map[schema.GroupVersionResource]struct{}{},
	}
}

// informerSynced reports, without blocking, whether c's informer for gvk has
// synced.
func informerSynced(c cache.Cache) func(context.Context, schema.GroupVersionKind) bool {
	return func(ctx context.Context, gvk schema.GroupVersionKind) bool {
		if c == nil {
			return false
		}
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(gvk)
		inf, err := c.GetInformer(ctx, obj, cache.BlockUntilSynced(false))
		return err == nil && inf.HasSynced()
	}
}

// waitable registers the watch for gvr/kind if needed and reports whether a
// caller may now wait for its events instead of polling. That needs more
// than registration: an object deleted after the caller read it but before
// the new informer's initial list produces no event at all. So waitable is
// true only once the informer was seen synced by an EARLIER call; the caller
// requeues (paced) until then, and the read it makes on the pass that gets
// true happened after the informer synced, so any later change is delivered.
func (r *runtimeWatchRegistrar) waitable(ctx context.Context, gvr schema.GroupVersionResource, kind string) (bool, error) {
	if _, err := r.ensure(ctx, gvr, kind); err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.confirmed[gvr]; ok {
		return true, nil
	}
	if r.synced(ctx, gvr.GroupVersion().WithKind(kind)) {
		r.confirmed[gvr] = struct{}{}
	}
	return false, nil
}

// ensure registers the watch for gvr/kind if it isn't yet. Returns whether
// this call registered it.
func (r *runtimeWatchRegistrar) ensure(ctx context.Context, gvr schema.GroupVersionResource, kind string) (bool, error) {
	if gvr.Resource == "" || kind == "" {
		return false, fmt.Errorf("runtime watch: incomplete target %s kind %q", gvr, kind)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.registered[gvr]; ok {
		return false, nil
	}

	if err := r.watcher.Watch(runtimeKindSource(r.cache, gvr.GroupVersion().WithKind(kind), mapRuntimeObject)); err != nil {
		return false, fmt.Errorf("runtime watch %s: %w", gvr, err)
	}
	r.registered[gvr] = struct{}{}
	klog.FromContext(ctx).Info("watching runtime resource", "gvr", gvr.String(), "kind", kind)
	return true, nil
}

// runtimeKindSource watches one kind on the runtime cluster's cache, mapping
// each event to Instance requests with mapFn.
//
// The source is wrapped so the controller never waits for its informer to
// sync: the CRD behind a per-template GVR is established by kro
// asynchronously (controller-runtime's Kind source retries the informer
// lookup itself), and a runtime cluster slow to list must not hold the tenant
// reconciles back.
func runtimeKindSource(c cache.Cache, gvk schema.GroupVersionKind, mapFn handler.TypedMapFunc[client.Object, mcreconcile.Request]) source.TypedSource[mcreconcile.Request] {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	kindSrc := source.TypedKind[client.Object, mcreconcile.Request](
		c, obj,
		handler.TypedEnqueueRequestsFromMapFunc[client.Object, mcreconcile.Request](mapFn),
		predicate.ResourceVersionChangedPredicate{},
	)
	return source.TypedFunc[mcreconcile.Request](func(ctx context.Context, q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) error {
		return kindSrc.Start(ctx, q)
	})
}

// runtimeCacheSelectors narrows the runtime cache's informers for the kinds
// this controller writes into namespaces it shares with kro's workloads: only
// the Secrets the bridge wrote and the isolation policies the provider owns
// are cached, not every Secret and policy on the runtime cluster.
func runtimeCacheSelectors() map[client.Object]cache.ByObject {
	secret := &unstructured.Unstructured{}
	secret.SetGroupVersionKind(secretGVK)
	policy := &unstructured.Unstructured{}
	policy.SetGroupVersionKind(networkPolicyGVK)
	return map[client.Object]cache.ByObject{
		secret: {Label: labels.SelectorFromSet(labels.Set{kro.LabelManagedBy: kro.ManagedByValue})},
		policy: {Label: labels.SelectorFromSet(labels.Set{networkpolicy.LabelKey: networkpolicy.LabelValue})},
	}
}

// mapNetworkPolicy maps an event on a provider-owned isolation policy to the
// Instances of the workspace it isolates, through the cluster annotation the
// controller stamps on it. Any one of them converging the policy suffices;
// they share it.
func (c *Controller) mapNetworkPolicy(_ context.Context, obj client.Object) []mcreconcile.Request {
	cluster := obj.GetAnnotations()[infrav1alpha1.RailgridInstanceClusterAnnotation]
	if cluster == "" {
		return nil
	}
	return c.index.inCluster(multicluster.ClusterName(cluster), "")
}

// templateReady reports whether the Template controller marked the Template
// Ready — the RGD is applied and the runtime CRD is expected to exist, so
// the runtime GVR is worth watching.
func templateReady(tmpl *infrav1alpha1.Template) bool {
	for _, cond := range tmpl.Status.Conditions {
		if cond.Type == infrav1alpha1.ConditionReady {
			return cond.Status == "True"
		}
	}
	return false
}
