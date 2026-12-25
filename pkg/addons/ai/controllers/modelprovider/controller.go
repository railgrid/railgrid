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

// Package modelprovider reconciles ModelProviders: it says, on the object,
// whether the credential works, and records the models the provider serves
// with it.
//
// A provider is a pair, the object and the Secret it names, written
// separately by whoever made them, so every half-finished shape happens: no
// Secret yet, a Secret without the label the add-on's claim is scoped to (and
// so invisible to it), a Secret without the entry. Ready says which, and then
// whether the provider answered GET /models with the key. A coding-harness
// credential has no endpoint; its Secret's shape is the whole verdict.
//
// When it runs: on a spec change, and on any change to a Secret a provider
// names (a watch: a key written or rotated re-probes at once). Besides that,
// a working provider is asked again every half hour, since a key revoked at
// the provider changes nothing anyone can watch, and a failing one backs off
// from the moment it started failing. Those are the only timers.
package modelprovider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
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
	"github.com/railgrid/railgrid/pkg/addons/ai/probe"
)

const (
	// readyResync paces asking a working provider again.
	readyResync = 30 * time.Minute

	// The failure ladder, read off how long Ready has been False, so every
	// replica and every restart computes the same wait.
	backoffInitial = 30 * time.Second
	backoffSecond  = 2 * time.Minute
	backoffThird   = 10 * time.Minute
	backoffMax     = 30 * time.Minute

	// conflictRetry is how soon a status write that lost to a newer
	// object is tried again.
	conflictRetry = time.Second
)

// Prober lists the models a provider serves with a credential.
type Prober func(ctx context.Context, spec aiv1alpha1.ModelProviderSpec, credential string) ([]string, error)

// Reconciler keeps every ModelProvider's status true.
type Reconciler struct {
	Manager mcmanager.Manager
	// Probe asks the provider; nil is probe.Models.
	Probe Prober
	// AllowPrivateEndpoints lets probe.Models dial loopback and private
	// addresses (probe.EnvAllowPrivateEndpoints).
	AllowPrivateEndpoints bool
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	clientOnce sync.Once
	client     *http.Client
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reconciler) probe(ctx context.Context, spec aiv1alpha1.ModelProviderSpec, credential string) ([]string, error) {
	if r.Probe != nil {
		return r.Probe(ctx, spec, credential)
	}
	r.clientOnce.Do(func() { r.client = probe.NewHTTPClient(r.AllowPrivateEndpoints) })
	return probe.Models(ctx, r.client, spec, credential)
}

// SetupWithManager wires the reconciler into the multicluster manager. Its
// own status writes do not wake it: only a spec change does, and a change to
// a Secret a provider names.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("ai-modelprovider").
		For(&aiv1alpha1.ModelProvider{}, mcbuilder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&corev1.Secret{}, providersForSecret).
		Complete(r)
}

// providersForSecret enqueues the providers in the Secret's workspace that
// name it.
func providersForSecret(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return mchandler.ForCluster(handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		if obj.GetNamespace() != aiv1alpha1.SecretNamespace {
			return nil
		}
		var providers aiv1alpha1.ModelProviderList
		if err := cl.GetClient().List(ctx, &providers); err != nil {
			klog.FromContext(ctx).Error(err, "listing model providers for a secret event")
			return nil
		}
		var requests []reconcile.Request
		for _, p := range providers.Items {
			if p.Spec.SecretRef != nil && p.Spec.SecretRef.Name == obj.GetName() {
				requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: p.Name}})
			}
		}
		return requests
	}), name)
}

// Reconcile probes one ModelProvider.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()
	var provider aiv1alpha1.ModelProvider
	if err := c.Get(ctx, req.NamespacedName, &provider); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if provider.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}

	status := provider.Status.DeepCopy()
	status.ObservedGeneration = provider.Generation
	result := ctrl.Result{}

	if provider.Spec.AuthMode == aiv1alpha1.ModelProviderAuthHost && !provider.Spec.Type.Harness() {
		status.Models = nil
		setReady(status, &provider, aiv1alpha1.ReasonSecretUnresolved, `authMode "host" is only supported for harness providers (claude-code, codex, antigravity)`)
	} else if provider.Spec.Type.Harness() && !provider.Spec.HostAuth() {
		status.Models = nil
		setReady(status, &provider, aiv1alpha1.ReasonSecretUnresolved, fmt.Sprintf(`harness provider %q requires authMode "host"; secret-backed harness credentials are not supported`, provider.Spec.Type))
	} else if provider.Spec.HostAuth() {
		if provider.Spec.Type == aiv1alpha1.ModelProviderClaudeCode {
			models, _ := probe.Models(ctx, nil, provider.Spec, "")
			status.Models = models
		} else {
			status.Models = nil
		}
		setReady(status, &provider, "", fmt.Sprintf("uses the edge's native %s login (enabled by default unless disabled in spec.harness.disabledHostAuthHarnesses)", provider.Spec.Type))
	} else if provider.Spec.SecretRef == nil || provider.Spec.SecretRef.Name == "" {
		setReady(status, &provider, aiv1alpha1.ReasonSecretUnresolved, "spec.secretRef is required unless authMode is \"host\"")
	} else {
		var secret corev1.Secret
		err = c.Get(ctx, types.NamespacedName{Namespace: aiv1alpha1.SecretNamespace, Name: provider.Spec.SecretRef.Name}, &secret)
		switch {
		case apierrors.IsNotFound(err):
			// The add-on sees only labelled Secrets, so one without the label is
			// indistinguishable from one that is not there; say both.
			setReady(status, &provider, aiv1alpha1.ReasonSecretUnresolved, fmt.Sprintf(
				"secret %q in namespace %q is not there, or does not carry the label %s=%s the add-on can only read Secrets with",
				provider.Spec.SecretRef.Name, aiv1alpha1.SecretNamespace, aiv1alpha1.OwnerLabel, aiv1alpha1.Owner))
		case err != nil:
			return ctrl.Result{}, err
		default:
			if problem := aiv1alpha1.SecretAllowedForModelProvider(&secret, provider.Name, provider.UID); problem != nil {
				setReady(status, &provider, aiv1alpha1.ReasonSecretUnresolved, problem.Error())
				break
			}
			credential, problem := probe.Credential(provider.Spec, &secret)
			if problem != nil {
				setReady(status, &provider, aiv1alpha1.ReasonSecretIncomplete, problem.Error())
				break
			}
			models, err := r.probe(ctx, provider.Spec, credential)
			status.LastProbeTime = &metav1.Time{Time: r.now()}
			if errors.Is(err, probe.ErrAllowanceSpent) {
				// The provider and the key are fine; it serves nothing on this
				// credential until the allowance is raised or refills. The models
				// listed last stay.
				setReady(status, &provider, aiv1alpha1.ReasonAllowanceSpent, "the provider refuses this credential until its allowance is raised: "+err.Error())
				result.RequeueAfter = backoff(status, r.now())
				break
			}
			if err != nil {
				setReady(status, &provider, aiv1alpha1.ReasonProbeFailed, "the provider did not list its models: "+err.Error())
				result.RequeueAfter = backoff(status, r.now())
				break
			}
			status.Models = models
			setReady(status, &provider, "", fmt.Sprintf("the provider listed %d model(s)", len(models)))
			result.RequeueAfter = readyResync
		}
	}

	if equalStatus(&provider.Status, status) {
		return result, nil
	}
	provider.Status = *status
	if err := c.Status().Update(ctx, &provider); err != nil {
		if apierrors.IsConflict(err) {
			// The cached object was older than the stored one. The newer one
			// is not on its way through the watch when only its status
			// changed (the predicate drops those), so try again: a Secret
			// written right after its provider would otherwise leave the
			// provider SecretUnresolved for good.
			return ctrl.Result{RequeueAfter: conflictRetry}, nil
		}
		return ctrl.Result{}, err
	}
	return result, nil
}

// setReady records Ready: True with message when reason is empty, else False.
func setReady(status *aiv1alpha1.ModelProviderStatus, provider *aiv1alpha1.ModelProvider, reason, message string) {
	condition := metav1.Condition{Type: aiv1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: aiv1alpha1.ReasonReady, Message: message, ObservedGeneration: provider.Generation}
	if reason != "" {
		condition.Status, condition.Reason = metav1.ConditionFalse, reason
	}
	apimeta.SetStatusCondition(&status.Conditions, condition)
}

// backoff is how long a provider that is not Ready waits before it is asked
// again, from how long it has not been.
func backoff(status *aiv1alpha1.ModelProviderStatus, now time.Time) time.Duration {
	ready := apimeta.FindStatusCondition(status.Conditions, aiv1alpha1.ConditionReady)
	if ready == nil || ready.LastTransitionTime.IsZero() {
		return backoffInitial
	}
	switch failing := now.Sub(ready.LastTransitionTime.Time); {
	case failing < 2*time.Minute:
		return backoffInitial
	case failing < 10*time.Minute:
		return backoffSecond
	case failing < time.Hour:
		return backoffThird
	}
	return backoffMax
}

// equalStatus reports whether writing b over a would change anything.
// SetStatusCondition keeps a condition's transition time unless its status
// flips, so comparing the rest of each condition is enough.
func equalStatus(a, b *aiv1alpha1.ModelProviderStatus) bool {
	if a.ObservedGeneration != b.ObservedGeneration || !slices.Equal(a.Models, b.Models) ||
		!a.LastProbeTime.Equal(b.LastProbeTime) || len(a.Conditions) != len(b.Conditions) {
		return false
	}
	for i := range a.Conditions {
		x, y := a.Conditions[i], b.Conditions[i]
		if x.Type != y.Type || x.Status != y.Status || x.Reason != y.Reason || x.Message != y.Message || x.ObservedGeneration != y.ObservedGeneration {
			return false
		}
	}
	return true
}
