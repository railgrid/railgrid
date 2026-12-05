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

// Package studio reconciles the Studio of every workspace that bound the
// add-on: the services every project shares, web search and a headless
// browser, each an infrastructure Instance the Studio owns and deletes
// (with its finalizer) when it goes or the service is turned off; and
// whether its default model names a Model of the ai add-on.
//
// Instances and Models are claimed kinds of other add-ons, read, written and
// watched on the same client as the Studio, through the add-on's export's
// virtual workspace. A change to either wakes the Studio; nothing is polled.
package studio

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

var (
	// instanceGVK is the infrastructure add-on's Instance.
	instanceGVK = schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Instance"}
	// modelGVK is the ai add-on's Model.
	modelGVK = schema.GroupVersionKind{Group: "ai.railgrid.ai", Version: "v1alpha1", Kind: "Model"}
)

// StudioLabel attributes a shared Instance to the Studio.
const StudioLabel = "apps.ai.railgrid.ai/studio"

// service is one shared service: a fixed Instance of a Template.
type service struct {
	name     string
	template string
	instance string
	spec     appsv1alpha1.StudioService
	starting string
}

func services(st *appsv1alpha1.Studio) []service {
	return []service{
		{name: "search", template: "searxng", instance: appsv1alpha1.SearchInstanceName, spec: st.Spec.Search, starting: "the search backend is starting"},
		{name: "browser", template: "browser", instance: appsv1alpha1.BrowserInstanceName, spec: st.Spec.Browser, starting: "the preview browser is starting"},
	}
}

// Reconciler converges every workspace's Studio.
type Reconciler struct {
	clusters virtualworkspace.Clusters
}

// SetupWithManager registers the reconciler: the Studio, its Instances and
// the workspace's Models wake it.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.clusters = mgr
	instance := &unstructured.Unstructured{}
	instance.SetGroupVersionKind(instanceGVK)
	model := &unstructured.Unstructured{}
	model.SetGroupVersionKind(modelGVK)
	return mcbuilder.ControllerManagedBy(mgr).
		Named("apps-studio").
		For(&appsv1alpha1.Studio{}).
		Watches(instance, mchandler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
			if owner := obj.GetLabels()[StudioLabel]; owner != "" {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: owner}}}
			}
			return nil
		})).
		Watches(model, mchandler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
			return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: appsv1alpha1.StudioName}}}
		})).
		Complete(r)
}

// Reconcile brings one Studio's services to its spec and its status to what
// they are.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.clusters.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("workspace %s: %w", req.ClusterName, err)
	}
	c := cl.GetClient()

	var st appsv1alpha1.Studio
	if err := c.Get(ctx, req.NamespacedName, &st); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !st.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, finalize(ctx, c, &st)
	}
	if !controllerutil.ContainsFinalizer(&st, appsv1alpha1.StudioFinalizer) {
		controllerutil.AddFinalizer(&st, appsv1alpha1.StudioFinalizer)
		return ctrl.Result{}, c.Update(ctx, &st)
	}

	next := st.Status.DeepCopy()
	next.Phase = appsv1alpha1.StudioServiceReady
	for _, svc := range services(&st) {
		status, err := converge(ctx, c, &st, svc)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("%s: %w", svc.name, err)
		}
		if status.Phase == appsv1alpha1.StudioServicePending {
			next.Phase = appsv1alpha1.StudioServicePending
		}
		if svc.name == "search" {
			next.Search = status
		} else {
			next.Browser = status
		}
	}
	// A default model that is not there does not make the Studio Pending:
	// its services are fine. It is reported.
	condition, err := defaultModel(ctx, c, &st)
	if err != nil {
		return ctrl.Result{}, err
	}
	meta.SetStatusCondition(&next.Conditions, condition)

	if statusEqual(st.Status, *next) {
		return ctrl.Result{}, nil
	}
	now := metav1.Now()
	next.UpdatedAt = &now
	st.Status = *next
	return ctrl.Result{}, c.Status().Update(ctx, &st)
}

// converge brings one service's Instance to the spec, and observes it.
func converge(ctx context.Context, c client.Client, st *appsv1alpha1.Studio, svc service) (*appsv1alpha1.StudioServiceStatus, error) {
	if svc.spec.Disabled {
		if err := deleteInstance(ctx, c, svc.instance); err != nil {
			return nil, err
		}
		return &appsv1alpha1.StudioServiceStatus{Phase: appsv1alpha1.StudioServiceDisabled}, nil
	}
	inst := &unstructured.Unstructured{}
	inst.SetGroupVersionKind(instanceGVK)
	err := c.Get(ctx, types.NamespacedName{Name: svc.instance}, inst)
	if apierrors.IsNotFound(err) {
		size := svc.spec.Size
		if size == "" {
			size = "small"
		}
		inst = &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": instanceGVK.GroupVersion().String(),
			"kind":       instanceGVK.Kind,
			"metadata": map[string]any{
				"name":   svc.instance,
				"labels": map[string]any{bindings.TemplateLabel: svc.template, StudioLabel: st.Name},
			},
			"spec": map[string]any{
				"template": svc.template,
				"values":   map[string]any{"name": svc.instance, "size": size},
			},
		}}
		inst.SetOwnerReferences([]metav1.OwnerReference{*metav1.NewControllerRef(st, appsv1alpha1.SchemeGroupVersion.WithKind("Studio"))})
		err = c.Create(ctx, inst)
		if apierrors.IsInvalid(err) {
			// Only a spec change helps.
			return &appsv1alpha1.StudioServiceStatus{Instance: svc.instance, Phase: appsv1alpha1.StudioServicePending, Reason: err.Error()}, nil
		}
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	status := &appsv1alpha1.StudioServiceStatus{Instance: svc.instance, Phase: appsv1alpha1.StudioServicePending}
	if bindings.Phase(inst) == "Ready" {
		status.Phase = appsv1alpha1.StudioServiceReady
	} else {
		status.Reason = svc.starting
	}
	return status, nil
}

// defaultModel is the condition that says whether the default model names a
// Model of the workspace.
func defaultModel(ctx context.Context, c client.Client, st *appsv1alpha1.Studio) (metav1.Condition, error) {
	condition := metav1.Condition{Type: appsv1alpha1.StudioConditionDefaultModel, ObservedGeneration: st.Generation}
	name := st.Spec.DefaultModel
	if name == "" {
		condition.Status, condition.Reason, condition.Message = metav1.ConditionFalse, "NotSet", "no default model is set: a request has to name one"
		return condition, nil
	}
	model := &unstructured.Unstructured{}
	model.SetGroupVersionKind(modelGVK)
	err := c.Get(ctx, types.NamespacedName{Name: name}, model)
	switch {
	case apierrors.IsNotFound(err):
		condition.Status, condition.Reason, condition.Message = metav1.ConditionFalse, "NotFound", fmt.Sprintf("there is no Model %q in this workspace", name)
	case err != nil:
		return condition, fmt.Errorf("reading Model %q: %w", name, err)
	default:
		condition.Status, condition.Reason = metav1.ConditionTrue, "Found"
	}
	return condition, nil
}

func deleteInstance(ctx context.Context, c client.Client, name string) error {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(instanceGVK)
	obj.SetName(name)
	if err := c.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// finalize deletes the shared Instances and releases the finalizer.
func finalize(ctx context.Context, c client.Client, st *appsv1alpha1.Studio) error {
	if !controllerutil.ContainsFinalizer(st, appsv1alpha1.StudioFinalizer) {
		return nil
	}
	for _, svc := range services(st) {
		if err := deleteInstance(ctx, c, svc.instance); err != nil {
			return fmt.Errorf("deleting the %s Instance %s: %w", svc.name, svc.instance, err)
		}
	}
	controllerutil.RemoveFinalizer(st, appsv1alpha1.StudioFinalizer)
	return c.Update(ctx, st)
}

// statusEqual compares what the reconciler sets, ignoring the times, so a
// pass that changes nothing writes nothing.
func statusEqual(a, b appsv1alpha1.StudioStatus) bool {
	if a.Phase != b.Phase || !serviceEqual(a.Search, b.Search) || !serviceEqual(a.Browser, b.Browser) || len(a.Conditions) != len(b.Conditions) {
		return false
	}
	for _, want := range b.Conditions {
		got := meta.FindStatusCondition(a.Conditions, want.Type)
		if got == nil || got.Status != want.Status || got.Reason != want.Reason || got.Message != want.Message || got.ObservedGeneration != want.ObservedGeneration {
			return false
		}
	}
	return true
}

func serviceEqual(a, b *appsv1alpha1.StudioServiceStatus) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	return a == nil || *a == *b
}
