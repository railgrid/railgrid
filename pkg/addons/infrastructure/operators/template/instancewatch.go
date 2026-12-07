/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package template

// Runtime-cluster watch on the runtime objects a deleting Template waits for.
// The kro backend refuses to delete a Template's RGD while runtime CRs of it
// exist (backend.ErrInstancesRemain): kro stops reconciling a kind once its
// RGD is gone, and the CRs' own finalizers would then never be removed. The
// instance controller deletes those CRs as it finalizes each Instance, so the
// Template is re-reconciled on each deletion of one of them and released
// after the last. The watch is only registered for a Template that is
// actually waiting, and passes delete events only.

import (
	"context"
	"fmt"
	"sync"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	krobackend "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend/kro"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

// sourceWatcher is the slice of the controller the registrar needs: adding a
// source, before or after the controller started.
type sourceWatcher interface {
	Watch(src source.TypedSource[reconcile.Request]) error
}

// runtimeDeletionWatches registers one delete watch per runtime GVR, the first
// time a deleting Template of that GVR has to wait, and never twice.
type runtimeDeletionWatches struct {
	watcher sourceWatcher
	cache   cache.Cache
	// synced reports whether the cache's informer for gvk has synced
	// (informerSynced; replaced in tests).
	synced func(ctx context.Context, gvk schema.GroupVersionKind) bool

	mu         sync.Mutex
	registered map[schema.GroupVersionResource]struct{}
	// confirmed holds the GVRs whose informer an earlier waitable call saw
	// synced.
	confirmed map[schema.GroupVersionResource]struct{}
}

func newRuntimeDeletionWatches(watcher sourceWatcher, c cache.Cache) *runtimeDeletionWatches {
	return &runtimeDeletionWatches{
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

// waitable watches the deletions of tmpl's runtime objects and reports
// whether the Template may now wait for them instead of being requeued.
//
// Registering the watch is not enough: a runtime object deleted after the
// teardown counted it but before the new informer's initial list produces no
// event, and the Template would wait for nothing. So waitable is true only
// once an EARLIER call saw the informer synced; until then the caller
// requeues, and the count it makes on the pass that gets true was taken after
// the informer synced, so the deletion of anything it counted is delivered.
func (w *runtimeDeletionWatches) waitable(ctx context.Context, tmpl *infrav1alpha1.Template) (bool, error) {
	crd := tmpl.Spec.InstanceCRD
	gvr := schema.GroupVersionResource{Group: crd.Group, Version: crd.Version, Resource: crd.Resource}
	if gvr.Resource == "" || crd.Kind == "" {
		return false, fmt.Errorf("template %q declares no instance kind to watch", tmpl.Name)
	}
	gvk := gvr.GroupVersion().WithKind(crd.Kind)
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.registered[gvr]; !ok {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(gvk)
		kindSrc := source.TypedKind[client.Object, reconcile.Request](
			w.cache, obj,
			handler.TypedEnqueueRequestsFromMapFunc[client.Object, reconcile.Request](mapRuntimeObjectToTemplate),
			deletesOnly(),
		)
		// Non-syncing, like the RGD watch: the controller must not wait on
		// the runtime cluster to list a kind.
		src := source.TypedFunc[reconcile.Request](func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) error {
			return kindSrc.Start(ctx, q)
		})
		if err := w.watcher.Watch(src); err != nil {
			return false, fmt.Errorf("watching runtime %s deletions: %w", gvr, err)
		}
		w.registered[gvr] = struct{}{}
		log.FromContext(ctx).Info("watching runtime object deletions for a deleting template", "gvr", gvr.String())
	}
	if _, ok := w.confirmed[gvr]; ok {
		return true, nil
	}
	if w.synced(ctx, gvk) {
		w.confirmed[gvr] = struct{}{}
	}
	return false, nil
}

// deletesOnly passes delete events: a waiting Template only cares that one of
// its runtime objects went.
func deletesOnly() predicate.TypedPredicate[client.Object] {
	return predicate.TypedFuncs[client.Object]{
		CreateFunc:  func(event.TypedCreateEvent[client.Object]) bool { return false },
		UpdateFunc:  func(event.TypedUpdateEvent[client.Object]) bool { return false },
		DeleteFunc:  func(event.TypedDeleteEvent[client.Object]) bool { return true },
		GenericFunc: func(event.TypedGenericEvent[client.Object]) bool { return false },
	}
}

// mapRuntimeObjectToTemplate maps a runtime object to the Template it was
// materialized from, through the template label the instance controller
// stamps on it.
//
// It selects with krobackend.RuntimeInstanceSelector, the selector the kro
// backend counts a template's remaining runtime objects with, so every object
// that holds a teardown can also release it.
func mapRuntimeObjectToTemplate(_ context.Context, obj client.Object) []reconcile.Request {
	name := obj.GetLabels()[kro.LabelTemplate]
	if name == "" || !krobackend.RuntimeInstanceSelector(name).Matches(labels.Set(obj.GetLabels())) {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: name}}}
}
