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

// Package toolconnection reconciles ToolConnections: Ready says whether one
// is usable as written. It does not call the source; whoever is granted the
// connection does, as the assistant that uses it. What is checked is what
// fails later and far away otherwise: an endpoint that is missing, a Secret
// that is not there or not visible to the add-on, an entry that is empty. A
// change to the Secret is a watch event, so a key written after the
// connection makes it Ready at once.
package toolconnection

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

// Reconciler keeps every ToolConnection's status true.
type Reconciler struct {
	Manager mcmanager.Manager
}

// SetupWithManager wires the reconciler into the multicluster manager.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("ai-toolconnection").
		For(&aiv1alpha1.ToolConnection{}, mcbuilder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&corev1.Secret{}, connectionsForSecret).
		Complete(r)
}

// connectionsForSecret enqueues the connections in the Secret's workspace
// that name it.
func connectionsForSecret(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return mchandler.ForCluster(handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		if obj.GetNamespace() != aiv1alpha1.SecretNamespace {
			return nil
		}
		var connections aiv1alpha1.ToolConnectionList
		if err := cl.GetClient().List(ctx, &connections); err != nil {
			klog.FromContext(ctx).Error(err, "listing tool connections for a secret event")
			return nil
		}
		var requests []reconcile.Request
		for _, tc := range connections.Items {
			if tc.Spec.SecretRef != nil && tc.Spec.SecretRef.Name == obj.GetName() {
				requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: tc.Name}})
			}
		}
		return requests
	}), name)
}

// Reconcile validates one ToolConnection.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()
	var tc aiv1alpha1.ToolConnection
	if err := c.Get(ctx, req.NamespacedName, &tc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if tc.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	reason, message, err := verdict(ctx, c, &tc)
	if err != nil {
		return ctrl.Result{}, err
	}
	condition := metav1.Condition{Type: aiv1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: aiv1alpha1.ReasonReady, Message: message, ObservedGeneration: tc.Generation}
	if reason != "" {
		condition.Status, condition.Reason = metav1.ConditionFalse, reason
	}
	status := tc.Status.DeepCopy()
	status.ObservedGeneration = tc.Generation
	apimeta.SetStatusCondition(&status.Conditions, condition)
	if before := apimeta.FindStatusCondition(tc.Status.Conditions, aiv1alpha1.ConditionReady); before != nil &&
		tc.Status.ObservedGeneration == status.ObservedGeneration && before.Status == condition.Status &&
		before.Reason == condition.Reason && before.Message == condition.Message && before.ObservedGeneration == condition.ObservedGeneration {
		return ctrl.Result{}, nil
	}
	tc.Status = *status
	if err := c.Status().Update(ctx, &tc); err != nil {
		if apierrors.IsConflict(err) {
			// The cached object was older than the stored one, and a newer
			// one whose status alone changed does not come back through the
			// watch (the predicate drops it): try again.
			return ctrl.Result{RequeueAfter: conflictRetry}, nil
		}
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// conflictRetry is how soon a status write that lost to a newer object is
// tried again.
const conflictRetry = time.Second

// verdict is why the connection cannot be used, or an empty reason and a
// message saying it can. An error is a read that failed, not a verdict.
func verdict(ctx context.Context, c client.Client, tc *aiv1alpha1.ToolConnection) (reason, message string, err error) {
	if (tc.Spec.Type == aiv1alpha1.ToolConnectionMCP || tc.Spec.Type == aiv1alpha1.ToolConnectionHTTP) && tc.Spec.URL == "" {
		return aiv1alpha1.ReasonInvalidSpec, fmt.Sprintf("a %s connection needs spec.url", tc.Spec.Type), nil
	}
	if tc.Spec.SecretRef == nil {
		if tc.Spec.Type == aiv1alpha1.ToolConnectionGitHub {
			return aiv1alpha1.ReasonInvalidSpec, "a github connection needs spec.secretRef, the token it acts as", nil
		}
		return "", "the connection needs no credential", nil
	}
	var secret corev1.Secret
	err = c.Get(ctx, types.NamespacedName{Namespace: aiv1alpha1.SecretNamespace, Name: tc.Spec.SecretRef.Name}, &secret)
	switch {
	case apierrors.IsNotFound(err):
		return aiv1alpha1.ReasonSecretUnresolved, fmt.Sprintf(
			"secret %q in namespace %q is not there, or does not carry the label %s=%s the add-on can only read Secrets with",
			tc.Spec.SecretRef.Name, aiv1alpha1.SecretNamespace, aiv1alpha1.OwnerLabel, aiv1alpha1.Owner), nil
	case err != nil:
		return "", "", err
	}
	key := tc.Spec.SecretKey()
	if strings.TrimSpace(string(secret.Data[key])) == "" {
		return aiv1alpha1.ReasonSecretIncomplete, fmt.Sprintf("secret %q has no %q entry", secret.Name, key), nil
	}
	return "", fmt.Sprintf("the credential is in secret %q", secret.Name), nil
}
