/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package shared

import (
	"context"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/tenant"
)

// MapFunc maps a watched object to the names of the objects to reconcile, in
// the watched object's cluster, read through that cluster's client.
type MapFunc func(ctx context.Context, c client.Client, obj client.Object) []string

// Enqueue turns a MapFunc into a multicluster event handler: each event is
// mapped and enqueued in the cluster it came from.
func Enqueue(fn MapFunc) mchandler.EventHandlerFunc {
	return func(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
		return mchandler.ForCluster(handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
			names := fn(ctx, cl.GetClient(), obj)
			requests := make([]reconcile.Request, 0, len(names))
			for _, n := range names {
				requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: n}})
			}
			return requests
		}), name)
	}
}

// ConnectionsForSecret names the Connections whose spec.secretRef is the
// Secret obj. It matches the reference, not an ownerReference: a credential
// Secret is the Connection's whether or not whoever created it set one.
func ConnectionsForSecret(ctx context.Context, c client.Client, obj client.Object) []string {
	var list codev1alpha1.ConnectionList
	if err := c.List(ctx, &list); err != nil {
		klog.FromContext(ctx).Error(err, "code: listing Connections for a credential Secret")
		return nil
	}
	var names []string
	for _, conn := range list.Items {
		ns := conn.Spec.SecretRef.Namespace
		if ns == "" {
			ns = tenant.DefaultCredentialsNamespace()
		}
		if conn.Spec.SecretRef.Name == obj.GetName() && ns == obj.GetNamespace() {
			names = append(names, conn.Name)
		}
	}
	return names
}

// RepositoriesOf names the Repositories whose spec.connectionRef is one of
// connections.
func RepositoriesOf(ctx context.Context, c client.Client, connections ...string) []string {
	if len(connections) == 0 {
		return nil
	}
	want := make(map[string]bool, len(connections))
	for _, n := range connections {
		want[n] = true
	}
	var list codev1alpha1.RepositoryList
	if err := c.List(ctx, &list); err != nil {
		klog.FromContext(ctx).Error(err, "code: listing Repositories of Connections")
		return nil
	}
	var names []string
	for _, repo := range list.Items {
		if want[repo.Spec.ConnectionRef] {
			names = append(names, repo.Name)
		}
	}
	return names
}

// RepositoryDependents maps a dependency of a Repository-bound object (a
// Repository, a Connection or a credential Secret) to the names of the
// objects of list whose repositoryRef reaches it. refs returns, for each
// listed object that is waiting on its dependencies (not Ready, failed or
// being deleted), its name and spec.repositoryRef. An object that is fine is
// left out: a credential rotation or a Ready flap must not re-run every
// object of a Connection against the git host.
func RepositoryDependents(list client.ObjectList, refs func(client.ObjectList) map[string]string) MapFunc {
	return func(ctx context.Context, c client.Client, obj client.Object) []string {
		var repos map[string]bool
		switch o := obj.(type) {
		case *codev1alpha1.Repository:
			repos = map[string]bool{o.Name: true}
		case *codev1alpha1.Connection:
			repos = set(RepositoriesOf(ctx, c, o.Name))
		default:
			repos = set(RepositoriesOf(ctx, c, ConnectionsForSecret(ctx, c, obj)...))
		}
		if len(repos) == 0 {
			return nil
		}
		fresh := list.DeepCopyObject().(client.ObjectList)
		if err := c.List(ctx, fresh); err != nil {
			klog.FromContext(ctx).Error(err, "code: listing Repository dependents")
			return nil
		}
		var names []string
		for name, ref := range refs(fresh) {
			if repos[ref] {
				names = append(names, name)
			}
		}
		return names
	}
}

func set(names []string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out
}

// DependencyPredicates filters the watch on a Repository or Connection that
// another object depends on to the changes that matter to it: its spec, or
// its Ready condition flipping. Status-only churn does not re-enqueue.
var DependencyPredicates = mcbuilder.WithPredicates(predicate.Or(predicate.GenerationChangedPredicate{}, readyChanged))

// readyChanged passes an update that flips the object's Ready condition.
var readyChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		return readyStatus(e.ObjectOld) != readyStatus(e.ObjectNew)
	},
}

func readyStatus(obj client.Object) metav1.ConditionStatus {
	var conditions []metav1.Condition
	switch o := obj.(type) {
	case *codev1alpha1.Repository:
		conditions = o.Status.Conditions
	case *codev1alpha1.Connection:
		conditions = o.Status.Conditions
	}
	if c := apimeta.FindStatusCondition(conditions, codev1alpha1.ConditionReady); c != nil {
		return c.Status
	}
	return metav1.ConditionUnknown
}

// Waiting reports whether an object with these conditions, deleting or not,
// may be waiting on a dependency.
func Waiting(deleting bool, conditions []metav1.Condition) bool {
	return deleting || !apimeta.IsStatusConditionTrue(conditions, codev1alpha1.ConditionReady)
}
