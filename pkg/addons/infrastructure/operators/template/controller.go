/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

// Package template reconciles infrastructure.railgrid.ai/v1alpha1 Template CRs.
// Each Template represents one catalog entry; the controller's job is to
// (a) validate the Template's contract — the values schema (including the
// platform-reserved field injection) and the development block — and
// (b) hand the Template to the named backend for backend-specific setup
// (kro: author an RGD on the runtime cluster; stub: no-op).
//
// Templates no longer project per-template CRDs or APIResourceSchemas into
// kcp: tenants author the single flattened Instance kind
// (instances.infrastructure.railgrid.ai, installed at init like templates),
// and the instance controller validates spec.values against the Template's
// schema at reconcile time. Adding or changing a Template therefore never
// touches the APIExport's resource list.
package template

import (
	"context"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend/stub"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/browsercontract"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/instancespec"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/railgridauth"
)

// Reconciler reconciles Template objects.
type Reconciler struct {
	// Client reads Templates and writes their status. Comes from the
	// controller-runtime manager.
	Client client.Client

	// Backends is the registry main.go populated at startup. The
	// reconciler dispatches SetupTemplate / TeardownTemplate through
	// it; an unknown backend name surfaces as a status condition,
	// not a crash.
	Backends *backend.Registry
	// CodingSandboxEnabled gates the platform-owned universal coding sandbox
	// Template. It defaults false so a manually submitted copy cannot bypass
	// the bootstrap seed gate.
	CodingSandboxEnabled bool
	// RuntimeCache is a cache over the kro runtime cluster (the cluster the
	// kro backend authors RGDs on). When set, the RGDs there are watched and
	// mapped back to their Template (rgdwatch.go) so kro's accept/reject
	// verdict surfaces in BackendReady promptly. Nil when no runtime cluster
	// is configured (stub-only).
	RuntimeCache cache.Cache

	// runtimeDeletions watches, per runtime GVR, the deletion of the runtime
	// objects a deleting Template's teardown waits for (instancewatch.go).
	// Set by SetupWithManager.
	runtimeDeletions *runtimeDeletionWatches
}

// SetupWithManager wires the reconciler into a controller-runtime
// Manager. Watches Template CRs in the workspace the manager is
// configured against (the provider's own workspace at startup), plus the
// backend's RGDs on the runtime cluster when one is configured.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := infrav1alpha1.AddToScheme(mgr.GetScheme()); err != nil {
		return fmt.Errorf("template controller: adding scheme: %w", err)
	}
	b := ctrl.NewControllerManagedBy(mgr).
		Named("template").
		For(&infrav1alpha1.Template{}, builder.WithPredicates())
	if r.RuntimeCache != nil {
		b = b.WatchesRawSource(rgdSource(r.RuntimeCache))
	}
	c, err := b.Build(r)
	if err != nil {
		return err
	}
	if r.RuntimeCache != nil {
		r.runtimeDeletions = newRuntimeDeletionWatches(c, r.RuntimeCache)
	}
	return nil
}

// Reconcile drives the Template through validation and backend setup;
// the aggregate Ready condition flips True once the backend accepted it.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("template", req.Name)

	var tmpl infrav1alpha1.Template
	if err := r.Client.Get(ctx, req.NamespacedName, &tmpl); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("get template: %w", err)
	}

	// Snapshot for the status patch base.
	patchBase := tmpl.DeepCopy()
	// Capabilities are assertions derived by this controller. Clear them before
	// every path so a failed or invalid reconcile cannot leave an older proof
	// looking current after a spec change.
	tmpl.Status.Capabilities = nil

	if !tmpl.DeletionTimestamp.IsZero() {
		if len(patchBase.Status.Capabilities) != 0 {
			if _, err := r.writeStatus(ctx, &tmpl, patchBase); err != nil {
				return ctrl.Result{}, err
			}
			// Status may persist after the finalizer update or while another
			// finalizer holds deletion. Reconcile again after revocation before
			// starting teardown.
			return ctrl.Result{Requeue: true}, nil
		}
		return r.finalize(ctx, &tmpl, patchBase)
	}

	if controllerutil.AddFinalizer(&tmpl, infrav1alpha1.FinalizerTemplateReconcile) {
		if err := r.Client.Update(ctx, &tmpl); err != nil {
			return ctrl.Result{}, fmt.Errorf("add finalizer: %w", err)
		}
		// Update returns a fresh ResourceVersion; let the next event
		// loop drive us forward rather than racing the update here.
		return ctrl.Result{Requeue: true}, nil
	}
	if tmpl.Name == infrav1alpha1.UniversalCodingSandboxTemplateName && !r.CodingSandboxEnabled {
		setCondition(&tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
			infrav1alpha1.ReasonCodingSandboxDisabled,
			"the universal coding sandbox is disabled by provider configuration")
		return r.writeStatus(ctx, &tmpl, patchBase)
	}
	if err := infrav1alpha1.ValidateUniversalCodingSandboxTemplate(&tmpl); err != nil {
		setCondition(&tmpl, infrav1alpha1.ConditionSchemaValid, metav1.ConditionFalse,
			infrav1alpha1.ReasonInvalidSpec, err.Error())
		setCondition(&tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
			infrav1alpha1.ReasonInvalidSpec, err.Error())
		return r.writeStatus(ctx, &tmpl, patchBase)
	}

	// Retired platform templates are deleted on sight (see retired.go).
	// AFTER the finalizer add so the deletion runs the full finalize chain,
	// BEFORE the backend lookup so a retired template whose backend is no
	// longer registered still gets swept instead of parking on a
	// BackendNotFound condition.
	if reason, retired := retiredTemplates[tmpl.Name]; retired {
		logger.Info("deleting retired platform template", "reason", reason)
		if err := r.Client.Delete(ctx, &tmpl); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("delete retired template: %w", err)
		}
		return ctrl.Result{}, nil // the deletion event re-enters via finalize
	}

	// Look up backend FIRST so a typo on spec.backend never results in a
	// Ready template without a corresponding handler.
	b, ok := r.Backends.Get(tmpl.Spec.Backend)
	if !ok {
		setCondition(&tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
			infrav1alpha1.ReasonBackendNotFound,
			fmt.Sprintf("backend %q is not registered on this process; registered=%v",
				tmpl.Spec.Backend, r.Backends.Names()))
		return r.writeStatus(ctx, &tmpl, patchBase)
	}

	// Structural rules kubebuilder markers can't express (development
	// component names/paths, data-plane component cross-refs). Invalid specs
	// don't fix themselves on retry, so surface the condition and stop.
	if err := tmpl.Spec.ValidateDevelopment(); err != nil {
		setCondition(&tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
			infrav1alpha1.ReasonInvalidSpec, err.Error())
		return r.writeStatus(ctx, &tmpl, patchBase)
	}
	// What the Template says it provides is shown to people and models as
	// fact, so a declaration its schema contradicts is refused like any
	// other invalid spec.
	if err := tmpl.Spec.ValidateProvides(); err != nil {
		setCondition(&tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
			infrav1alpha1.ReasonInvalidSpec, err.Error())
		return r.writeStatus(ctx, &tmpl, patchBase)
	}
	if err := railgridauth.Validate(&tmpl); err != nil {
		setCondition(&tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
			infrav1alpha1.ReasonInvalidRailgridAuth, err.Error())
		return r.writeStatus(ctx, &tmpl, patchBase)
	}

	// The values contract: spec.schema must parse, compile to a structural
	// schema, and not claim platform-reserved properties. This is exactly
	// what the instance controller will hold Instances to, so a Template
	// failing here would strand every instance — refuse it up front.
	if _, err := instancespec.NewContract(&tmpl); err != nil {
		setCondition(&tmpl, infrav1alpha1.ConditionSchemaValid, metav1.ConditionFalse,
			infrav1alpha1.ReasonInvalidSpec, err.Error())
		setCondition(&tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
			infrav1alpha1.ReasonInvalidSpec, err.Error())
		return r.writeStatus(ctx, &tmpl, patchBase)
	}
	setCondition(&tmpl, infrav1alpha1.ConditionSchemaValid, metav1.ConditionTrue,
		infrav1alpha1.ReasonReady, "")

	// Backend handoff.
	bs, berr := b.SetupTemplate(ctx, &tmpl)
	tmpl.Status.Backend = infrav1alpha1.TemplateBackendStatus{
		Name:    b.Name(),
		Ready:   bs.Ready,
		Message: bs.Message,
	}
	if berr != nil {
		setCondition(&tmpl, infrav1alpha1.ConditionBackendReady, metav1.ConditionFalse,
			infrav1alpha1.ReasonBackendError, berr.Error())
		setCondition(&tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
			infrav1alpha1.ReasonBackendError, berr.Error())
		_, _ = r.writeStatus(ctx, &tmpl, patchBase)
		return ctrl.Result{}, fmt.Errorf("backend %q SetupTemplate: %w", b.Name(), berr)
	}
	if !bs.Ready {
		setCondition(&tmpl, infrav1alpha1.ConditionBackendReady, metav1.ConditionFalse,
			infrav1alpha1.ReasonBackendError, bs.Message)
		setCondition(&tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
			infrav1alpha1.ReasonBackendError, bs.Message)
		return r.writeStatus(ctx, &tmpl, patchBase)
	}
	setCondition(&tmpl, infrav1alpha1.ConditionBackendReady, metav1.ConditionTrue,
		infrav1alpha1.ReasonReady, "")

	// All sub-conditions True → Ready=True.
	setCondition(&tmpl, infrav1alpha1.ConditionReady, metav1.ConditionTrue,
		infrav1alpha1.ReasonReady, "")
	if browsercontract.SupportsBrowserSessionIsolation(&tmpl) {
		tmpl.Status.Capabilities = append(tmpl.Status.Capabilities, infrav1alpha1.TemplateCapability{
			Name:    infrav1alpha1.CapabilityMCPBrowserSessionIsolation,
			Version: infrav1alpha1.CapabilityMCPBrowserSessionIsolationV1,
		})
	}
	if tmpl.Spec.RailgridAuth != nil {
		tmpl.Status.Capabilities = append(tmpl.Status.Capabilities, infrav1alpha1.TemplateCapability{
			Name:    infrav1alpha1.CapabilityRailgridAuth,
			Version: tmpl.Spec.RailgridAuth.Version,
		})
	}
	tmpl.Status.ObservedGeneration = tmpl.Generation
	logger.V(1).Info("template ready", "backend", b.Name())
	return r.writeStatus(ctx, &tmpl, patchBase)
}

// finalize runs the cleanup chain: backend teardown, finalizer drop. Each
// step is idempotent so a partial-finalize crash recovers on the next
// reconcile.
//
// The finalizer is released without a teardown only when there is nothing
// this binary could tear down: the backend never set the Template up (no
// status.backend for it), or it is a backend this binary does not implement.
// A backend this binary implements but this process did not register (the
// kro backend without a runtime cluster) holds the finalizer: its state may
// be on a runtime cluster another configuration reaches.
//
// While Instances still have runtime objects the backend refuses
// (backend.ErrInstancesRemain) and the Template is held; their deletions are
// watched, so the last one re-enters here.
func (r *Reconciler) finalize(ctx context.Context, tmpl, patchBase *infrav1alpha1.Template) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("template", tmpl.Name, "phase", "finalize")

	if controllerutil.ContainsFinalizer(tmpl, infrav1alpha1.FinalizerTemplateReconcile) {
		b, ok := r.Backends.Get(tmpl.Spec.Backend)
		switch {
		case !ok && backendStateMayExist(tmpl):
			setCondition(tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
				infrav1alpha1.ReasonBackendNotFound,
				fmt.Sprintf("backend %q set this template up but is not configured in this process, so its teardown cannot run here; the template is held until a process with the backend reconciles it", tmpl.Spec.Backend))
			// Registration happens at process start: nothing in this process
			// can change the answer, so there is nothing to requeue for.
			return r.writeStatus(ctx, tmpl, patchBase)
		case !ok:
			logger.Info("no teardown: the backend never set this template up or is not implemented by this binary", "backend", tmpl.Spec.Backend)
		default:
			if err := b.TeardownTemplate(ctx, tmpl); err != nil {
				if errors.Is(err, backend.ErrInstancesRemain) {
					setCondition(tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
						infrav1alpha1.ReasonInstancesRemain, err.Error())
					if _, werr := r.writeStatus(ctx, tmpl, patchBase); werr != nil {
						return ctrl.Result{}, werr
					}
					if r.runtimeDeletions == nil {
						return ctrl.Result{}, err
					}
					ok, werr := r.runtimeDeletions.waitable(ctx, tmpl)
					if werr != nil {
						return ctrl.Result{}, werr
					}
					if ok {
						return ctrl.Result{}, nil
					}
					// The deletion watch is not proven synced since the
					// count above: count again shortly rather than wait for
					// an event that may already have been missed.
					return ctrl.Result{RequeueAfter: time.Second}, nil
				}
				setCondition(tmpl, infrav1alpha1.ConditionReady, metav1.ConditionFalse,
					infrav1alpha1.ReasonBackendError, "teardown: "+err.Error())
				_, _ = r.writeStatus(ctx, tmpl, patchBase)
				return ctrl.Result{}, err
			}
		}
		controllerutil.RemoveFinalizer(tmpl, infrav1alpha1.FinalizerTemplateReconcile)
		if err := r.Client.Update(ctx, tmpl); err != nil {
			return ctrl.Result{}, fmt.Errorf("remove finalizer: %w", err)
		}
	}
	logger.V(1).Info("template finalized")
	return ctrl.Result{}, nil
}

// implementedBackends are the backends this binary has teardown code for.
var implementedBackends = map[string]bool{
	infrav1alpha1.BackendKRO: true,
	stub.Name:                true,
}

// backendStateMayExist reports whether the Template's backend may hold state
// for it that only that backend can remove: the backend reported on it
// (status.backend is written after every SetupTemplate, never before) and is
// one this binary implements.
func backendStateMayExist(tmpl *infrav1alpha1.Template) bool {
	return tmpl.Status.Backend.Name != "" && tmpl.Status.Backend.Name == tmpl.Spec.Backend &&
		implementedBackends[tmpl.Spec.Backend]
}

// writeStatus persists status conditions. Uses a JSON-merge patch so
// concurrent Template spec updates don't race the status write.
func (r *Reconciler) writeStatus(ctx context.Context, tmpl, patchBase *infrav1alpha1.Template) (ctrl.Result, error) {
	patch := client.MergeFrom(patchBase)
	if err := r.Client.Status().Patch(ctx, tmpl, patch); err != nil {
		return ctrl.Result{}, fmt.Errorf("patch status: %w", err)
	}
	return ctrl.Result{}, nil
}

// setCondition is a small wrapper that sets a Condition with
// LastTransitionTime defaulted and ObservedGeneration tracked. Keeps
// the Reconcile body readable without a helper from k8s.io/utils.
func setCondition(tmpl *infrav1alpha1.Template, condType string, status metav1.ConditionStatus, reason, message string) {
	conds := tmpl.Status.Conditions
	now := metav1.Now()
	for i := range conds {
		if conds[i].Type == condType {
			if conds[i].Status != status || conds[i].Reason != reason || conds[i].Message != message {
				conds[i].Status = status
				conds[i].Reason = reason
				conds[i].Message = message
				conds[i].LastTransitionTime = now
			}
			// A condition describes the latest reconcile even when its semantic
			// value stayed the same across a generation change. Keep the transition
			// timestamp stable, but don't leave consumers believing the Ready
			// result describes an older spec.
			conds[i].ObservedGeneration = tmpl.Generation
			tmpl.Status.Conditions = conds
			return
		}
	}
	tmpl.Status.Conditions = append(conds, metav1.Condition{
		Type:               condType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		LastTransitionTime: now,
		ObservedGeneration: tmpl.Generation,
	})
}
