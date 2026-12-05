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

package controllers

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// modelListGVK is the ai add-on's Models, read unstructured like every kind
// of a required add-on.
var modelListGVK = schema.GroupVersionKind{Group: aiv1alpha1.GroupName, Version: "v1alpha1", Kind: "ModelList"}

// permissionsRecheck is how soon kcp is asked again whether a role just
// written is in force: its authorizer learns of it from its own informers,
// which nothing here can watch.
const permissionsRecheck = 2 * time.Second

// Permissions says what of grants a Project's identity does not have yet
// (sdk/workloadidentity.Identities).
type Permissions interface {
	Permissions(ctx context.Context, c client.Reader, cluster string, owner client.Object, grants []workloadidentity.Grant) (missing string, written bool, err error)
}

// Readiness keeps whether each Project's assistant can take a turn: the
// Model it runs on when a session picks none (status.model) and the
// conditions IdentityReady, ModelAssigned, PermissionsReady and Ready. It
// writes those status fields and nothing else.
type Readiness struct {
	Manager     mcmanager.Manager
	Permissions Permissions
}

// SetupWithManager wires the reconciler: a Project is reconciled when it
// changes (status included, where its ServiceAccount is recorded), when its
// role, binding or Sessions do, and every Project when a Model or the Studio
// does, since the Model assigned may change with them.
func (r *Readiness) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	model := &unstructured.Unstructured{}
	model.SetGroupVersionKind(aiv1alpha1.SchemeGroupVersion.WithKind("Model"))
	ownerOf := mchandler.EnqueueRequestsFromMapFunc(workloadidentity.OwnerOf(appsv1alpha1.SchemeGroupVersion.WithKind("Project")))
	b := mcbuilder.ControllerManagedBy(mgr).
		Named("apps-project-readiness").
		For(&appsv1alpha1.Project{}).
		Watches(&rbacv1.ClusterRole{}, ownerOf).
		Watches(&rbacv1.ClusterRoleBinding{}, ownerOf).
		Watches(model, everyProject)
	for _, w := range projectUsesWatches {
		b = b.Watches(w.Object, w.Handler)
	}
	return b.Complete(r)
}

// Reconcile settles one Project's assigned Model and conditions.
func (r *Readiness) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()
	project := &appsv1alpha1.Project{}
	if err := c.Get(ctx, req.NamespacedName, project); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !project.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	before := project.DeepCopy()
	gen := project.Generation
	set := func(conditionType string, ok bool, reason, message string) {
		status := metav1.ConditionFalse
		if ok {
			status = metav1.ConditionTrue
		}
		apimeta.SetStatusCondition(&project.Status.Conditions, metav1.Condition{
			Type: conditionType, Status: status, Reason: reason, Message: message, ObservedGeneration: gen,
		})
	}

	_, sa := project.ServiceAccount()
	identity := sa != ""
	if identity {
		set(appsv1alpha1.ProjectConditionIdentityReady, true, "Ready", fmt.Sprintf("the project runs as ServiceAccount %s/%s", workloadidentity.Namespace, sa))
	} else {
		set(appsv1alpha1.ProjectConditionIdentityReady, false, "IdentityPending", "the project's ServiceAccount is not created yet")
	}

	model, reason, message, err := assignModel(ctx, c, project)
	if err != nil {
		return ctrl.Result{}, err
	}
	project.Status.Model = model
	set(appsv1alpha1.ProjectConditionModelAssigned, model != "", reason, message)

	permitted, lags := false, false
	switch {
	case !identity:
		set(appsv1alpha1.ProjectConditionPermissionsReady, false, "IdentityPending", "waiting for the project's ServiceAccount")
	default:
		grants, err := ProjectUses(ctx, c, project)
		if err != nil {
			return ctrl.Result{}, err
		}
		missing, written, err := r.Permissions.Permissions(ctx, c, req.ClusterName.String(), project, grants)
		if err != nil {
			return ctrl.Result{}, err
		}
		permitted, lags = missing == "", written
		if permitted {
			set(appsv1alpha1.ProjectConditionPermissionsReady, true, "Ready", "the project's ServiceAccount may use every Model it runs on")
		} else {
			set(appsv1alpha1.ProjectConditionPermissionsReady, false, "PermissionsPending", missing)
		}
	}

	var notReady []string
	for _, t := range []string{appsv1alpha1.ProjectConditionIdentityReady, appsv1alpha1.ProjectConditionModelAssigned, appsv1alpha1.ProjectConditionPermissionsReady} {
		if !apimeta.IsStatusConditionTrue(project.Status.Conditions, t) {
			notReady = append(notReady, t)
		}
	}
	if len(notReady) == 0 {
		set(appsv1alpha1.ProjectConditionReady, true, "Ready", "the project's assistant can take a turn")
	} else {
		set(appsv1alpha1.ProjectConditionReady, false, "NotReady", "not "+strings.Join(notReady, ", "))
	}

	result := ctrl.Result{}
	if lags {
		result.RequeueAfter = permissionsRecheck
	}
	if equality.Semantic.DeepEqual(before.Status, project.Status) {
		return result, nil
	}
	// A merge patch of the two fields this reconciler owns: the project
	// reconciler and the working-copy ledger write the rest of status.
	patch := client.MergeFrom(before)
	if err := c.Status().Patch(ctx, project, patch); err != nil && !apierrors.IsConflict(err) {
		return ctrl.Result{}, err
	}
	return result, nil
}

// assignModel is the Model a session that picks none runs on: spec.model,
// a person's choice, if it is a Model of the workspace; else the Studio's
// defaultModel if it is one; else the workspace's default Model
// (resolve.DefaultOf); else the oldest Ready one. "" when there is none,
// with the reason and message ModelAssigned says.
func assignModel(ctx context.Context, c client.Reader, p *appsv1alpha1.Project) (model, reason, message string, err error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(modelListGVK)
	if err := c.List(ctx, list); err != nil {
		return "", "", "", fmt.Errorf("listing Models: %w", err)
	}
	models := make([]aiv1alpha1.Model, 0, len(list.Items))
	for i := range list.Items {
		var m aiv1alpha1.Model
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &m); err != nil {
			return "", "", "", fmt.Errorf("decoding Model %s: %w", list.Items[i].GetName(), err)
		}
		if m.DeletionTimestamp == nil {
			models = append(models, m)
		}
	}
	there := func(name string) bool {
		return name != "" && slices.ContainsFunc(models, func(m aiv1alpha1.Model) bool { return m.Name == name })
	}

	if chosen := strings.TrimSpace(p.Spec.Model); chosen != "" {
		if there(chosen) {
			return chosen, "Chosen", fmt.Sprintf("the project runs on Model %q, its spec.model", chosen), nil
		}
		return "", "ModelNotFound", fmt.Sprintf("spec.model names Model %q, which is not in this workspace", chosen), nil
	}
	studio := &appsv1alpha1.Studio{}
	switch err := c.Get(ctx, client.ObjectKey{Name: appsv1alpha1.StudioName}, studio); {
	case err == nil:
		if name := strings.TrimSpace(studio.Spec.DefaultModel); there(name) {
			return name, "StudioDefault", fmt.Sprintf("the project runs on Model %q, the Studio's defaultModel", name), nil
		}
	case !apierrors.IsNotFound(err):
		return "", "", "", fmt.Errorf("reading the Studio: %w", err)
	}
	if m := resolve.DefaultOf(models); m != nil {
		return m.Name, "WorkspaceDefault", fmt.Sprintf("the project runs on Model %q, the workspace's default Model", m.Name), nil
	}
	var ready []aiv1alpha1.Model
	for _, m := range models {
		if apimeta.IsStatusConditionTrue(m.Status.Conditions, aiv1alpha1.ConditionReady) {
			ready = append(ready, m)
		}
	}
	slices.SortFunc(ready, func(a, b aiv1alpha1.Model) int {
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	if len(ready) > 0 {
		return ready[0].Name, "FirstReady", fmt.Sprintf("the project runs on Model %q, the oldest Ready Model of the workspace", ready[0].Name), nil
	}
	return "", "NoModel", "the workspace has no Ready Model: add one in the AI add-on, or set the Studio's defaultModel", nil
}
