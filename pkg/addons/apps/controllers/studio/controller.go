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
// whether its default model names a Model of the ai add-on. Where the
// operator provides a service (apps/backend), the Studio runs none for it.
//
// Instances and Models are claimed kinds of other add-ons, read, written and
// watched on the same client as the Studio, through the add-on's export's
// virtual workspace. A change to either wakes the Studio; nothing is polled.
package studio

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/equality"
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
	"github.com/railgrid/railgrid/pkg/addons/apps/backend"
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
	// provided says the service runs elsewhere: the Studio keeps no
	// Instance for it, and it is Ready unless turned off.
	provided bool
}

func (r *Reconciler) services(st *appsv1alpha1.Studio) []service {
	return []service{
		{name: "search", template: "searxng", instance: appsv1alpha1.SearchInstanceName, spec: st.Spec.Search, starting: "the search backend is starting", provided: r.Backends.Search.IsProvided()},
		{name: "browser", template: "browser", instance: appsv1alpha1.BrowserInstanceName, spec: st.Spec.Browser, starting: "the preview browser is starting", provided: r.Backends.Browser.IsProvided()},
	}
}

// Reconciler converges every workspace's Studio.
type Reconciler struct {
	// SkipInfraWatch omits the watch on infrastructure Instances when the
	// infrastructure add-on is not installed on the platform.
	SkipInfraWatch bool
	// Backends are where the services are: the Studio's own Instances, or
	// ones the operator provides, for which the Studio runs none.
	Backends backend.Backends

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
	b := mcbuilder.ControllerManagedBy(mgr).
		Named("apps-studio").
		For(&appsv1alpha1.Studio{}).
		Watches(model, mchandler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
			return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: appsv1alpha1.StudioName}}}
		}))
	if !r.SkipInfraWatch {
		// An Instance of a service's name wakes the Studio whoever labelled
		// it: one that is not the Studio's is reported, and its going lets
		// the Studio create its own.
		b = b.Watches(instance, mchandler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
			if owner := obj.GetLabels()[StudioLabel]; owner != "" {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: owner}}}
			}
			if name := obj.GetName(); name == appsv1alpha1.SearchInstanceName || name == appsv1alpha1.BrowserInstanceName {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: appsv1alpha1.StudioName}}}
			}
			return nil
		}))
	}
	return b.Complete(r)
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
		return ctrl.Result{}, r.finalize(ctx, c, &st)
	}
	if !controllerutil.ContainsFinalizer(&st, appsv1alpha1.StudioFinalizer) {
		controllerutil.AddFinalizer(&st, appsv1alpha1.StudioFinalizer)
		return ctrl.Result{}, c.Update(ctx, &st)
	}

	next := st.Status.DeepCopy()
	next.Phase = appsv1alpha1.StudioServiceReady
	for _, svc := range r.services(&st) {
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
//
// Only an Instance the Studio owns (its label and an owner reference to this
// Studio) is changed or deleted: one of the service's name that is not the
// Studio's is reported, never adopted. Its spec follows the Studio's: a size
// changed, or a hand edit, is converged; another Template replaces it,
// because infrastructure does not change an Instance's Template in place.
func converge(ctx context.Context, c client.Client, st *appsv1alpha1.Studio, svc service) (*appsv1alpha1.StudioServiceStatus, error) {
	if svc.spec.Disabled {
		if err := deleteInstance(ctx, c, st, svc.instance); err != nil {
			return nil, err
		}
		return &appsv1alpha1.StudioServiceStatus{Phase: appsv1alpha1.StudioServiceDisabled}, nil
	}
	if svc.provided {
		// An Instance the Studio ran before the service was provided is
		// no longer used.
		if err := deleteInstance(ctx, c, st, svc.instance); err != nil {
			return nil, err
		}
		return &appsv1alpha1.StudioServiceStatus{Phase: appsv1alpha1.StudioServiceReady}, nil
	}
	want := desiredInstance(st, svc)
	inst := &unstructured.Unstructured{}
	inst.SetGroupVersionKind(instanceGVK)
	err := c.Get(ctx, types.NamespacedName{Name: svc.instance}, inst)
	switch {
	case meta.IsNoMatchError(err) || apierrors.IsForbidden(err):
		return &appsv1alpha1.StudioServiceStatus{Phase: appsv1alpha1.StudioServicePending, Reason: "Enable the infrastructure add-on to run studio services"}, nil
	case apierrors.IsNotFound(err):
		inst = want.DeepCopy()
		err = c.Create(ctx, inst)
		if meta.IsNoMatchError(err) || apierrors.IsForbidden(err) {
			return &appsv1alpha1.StudioServiceStatus{Phase: appsv1alpha1.StudioServicePending, Reason: "Enable the infrastructure add-on to run studio services"}, nil
		}
		if apierrors.IsInvalid(err) {
			// Only a spec change helps.
			return &appsv1alpha1.StudioServiceStatus{Instance: svc.instance, Phase: appsv1alpha1.StudioServicePending, Reason: err.Error()}, nil
		}
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return nil, err
		}
	case err != nil:
		return nil, err
	case !ownedBy(inst, st):
		return &appsv1alpha1.StudioServiceStatus{
			Instance: svc.instance, Phase: appsv1alpha1.StudioServicePending,
			Reason: fmt.Sprintf("Instance %q exists and does not belong to the Studio; delete or rename it", svc.instance),
		}, nil
	default:
		if template, _, _ := unstructured.NestedString(inst.Object, "spec", "template"); template != svc.template {
			if inst.GetDeletionTimestamp() == nil {
				if err := deleteOwned(ctx, c, inst); err != nil {
					return nil, err
				}
			}
			// The deletion wakes the Studio; the next pass creates it.
			return &appsv1alpha1.StudioServiceStatus{Instance: svc.instance, Phase: appsv1alpha1.StudioServicePending, Reason: svc.starting}, nil
		}
		if inst, err = update(ctx, c, inst, want); err != nil {
			return nil, err
		}
	}
	status := &appsv1alpha1.StudioServiceStatus{Instance: svc.instance, Phase: appsv1alpha1.StudioServicePending}
	if bindings.Phase(inst) == "Ready" {
		status.Phase = appsv1alpha1.StudioServiceReady
	} else {
		status.Reason = svc.starting
	}
	return status, nil
}

// desiredInstance is a service's Instance as the Studio asks for it.
func desiredInstance(st *appsv1alpha1.Studio, svc service) *unstructured.Unstructured {
	size := svc.spec.Size
	if size == "" {
		size = "small"
	}
	inst := &unstructured.Unstructured{Object: map[string]any{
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
	return inst
}

// update brings an Instance the Studio owns to want: its values over the
// ones infrastructure computed, and its labels. Unchanged, it writes
// nothing.
func update(ctx context.Context, c client.Client, got, want *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	next := got.DeepCopy()
	observed, _, _ := unstructured.NestedMap(got.Object, "spec", "values")
	desired, _, _ := unstructured.NestedMap(want.Object, "spec", "values")
	if err := unstructured.SetNestedMap(next.Object, bindings.MergeValues(observed, desired), "spec", "values"); err != nil {
		return nil, err
	}
	labels := next.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	for key, value := range want.GetLabels() {
		labels[key] = value
	}
	next.SetLabels(labels)
	if equality.Semantic.DeepEqual(got.Object["spec"], next.Object["spec"]) && equality.Semantic.DeepEqual(got.GetLabels(), next.GetLabels()) {
		return got, nil
	}
	if err := c.Update(ctx, next); err != nil {
		return nil, err
	}
	return next, nil
}

// ownedBy reports whether obj carries an owner reference to this Studio.
func ownedBy(obj client.Object, st *appsv1alpha1.Studio) bool {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Kind == "Studio" && ref.UID == st.UID {
			return true
		}
	}
	return false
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

// deleteInstance deletes the service's Instance when it is the Studio's; one
// that is gone, or not the Studio's, is left alone.
func deleteInstance(ctx context.Context, c client.Client, st *appsv1alpha1.Studio, name string) error {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(instanceGVK)
	if err := c.Get(ctx, types.NamespacedName{Name: name}, obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !ownedBy(obj, st) || obj.GetDeletionTimestamp() != nil {
		return nil
	}
	return deleteOwned(ctx, c, obj)
}

// deleteOwned deletes obj, pinned to the incarnation read.
func deleteOwned(ctx context.Context, c client.Client, obj client.Object) error {
	uid := obj.GetUID()
	if err := c.Delete(ctx, obj, client.Preconditions{UID: &uid}); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		return err
	}
	return nil
}

// finalize deletes the shared Instances and releases the finalizer.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, st *appsv1alpha1.Studio) error {
	if !controllerutil.ContainsFinalizer(st, appsv1alpha1.StudioFinalizer) {
		return nil
	}
	for _, svc := range r.services(st) {
		if err := deleteInstance(ctx, c, st, svc.instance); err != nil {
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
