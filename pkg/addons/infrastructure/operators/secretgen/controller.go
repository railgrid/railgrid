// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package secretgen fills the generated keys of Template Secrets on the
// runtime cluster (utils/secretgen). It replaces the per-template pwgen and
// control-token Jobs: those were graph resources, so kro recreated them each
// time their TTL removed them, and without a TTL a completed Job sat in every
// instance's namespace for good.
//
// The Secret itself stays in the template's graph. kro creates it with its
// static keys and removes it with the instance; this controller only adds the
// keys its annotations declare, once.
package secretgen

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/secretgen"
)

// Reconciler fills one runtime-cluster Secret's generated keys.
type Reconciler struct {
	Client client.Client
}

// SetupWithManager runs the controller in mgr against the runtime cluster
// runtimeConfig reaches. Its cache holds only the Secrets labelled
// secretgen.Label.
func SetupWithManager(mgr ctrl.Manager, runtimeConfig *rest.Config) error {
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	runtimeCluster, err := cluster.New(runtimeConfig, func(o *cluster.Options) {
		o.Scheme = scheme
		o.Cache.ByObject = map[client.Object]cache.ByObject{
			&corev1.Secret{}: {Label: labels.SelectorFromSet(labels.Set{secretgen.Label: secretgen.LabelValue})},
		}
	})
	if err != nil {
		return fmt.Errorf("generated secrets: runtime cluster: %w", err)
	}
	if err := mgr.Add(runtimeCluster); err != nil {
		return fmt.Errorf("generated secrets: adding runtime cluster: %w", err)
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("generated-secrets").
		WatchesRawSource(source.Kind(runtimeCluster.GetCache(), &corev1.Secret{}, &handler.TypedEnqueueRequestForObject[*corev1.Secret]{})).
		Complete(&Reconciler{Client: runtimeCluster.GetClient()})
}

// Reconcile adds the generated keys the Secret lacks. The update carries the
// resourceVersion it read, so two passes over a stale copy cannot both write
// a value: the second conflicts, and its retry finds the key present.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := klog.FromContext(ctx).WithValues("secret", req.NamespacedName)

	var secret corev1.Secret
	if err := r.Client.Get(ctx, req.NamespacedName, &secret); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !secret.DeletionTimestamp.IsZero() || secret.Labels[secretgen.Label] != secretgen.LabelValue {
		return ctrl.Result{}, nil
	}
	spec, err := secretgen.Parse(secret.Annotations)
	if err != nil {
		// The kro backend refuses a Template with an invalid annotation, so
		// only a hand-edited Secret lands here; retrying cannot fix it.
		log.Error(err, "the Secret's generated keys are invalid; it is left alone")
		return ctrl.Result{}, nil
	}
	fill, err := secretgen.Fill(spec, secret.Data, rand.Reader)
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(fill) == 0 {
		return ctrl.Result{}, nil
	}
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	keys := make([]string, 0, len(fill))
	for k, v := range fill {
		secret.Data[k] = v
		keys = append(keys, k)
	}
	if err := r.Client.Update(ctx, &secret); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, fmt.Errorf("writing generated keys of %s: %w", req.NamespacedName, err)
	}
	slices.Sort(keys)
	log.Info("generated Secret keys", "keys", keys)
	return ctrl.Result{}, nil
}
