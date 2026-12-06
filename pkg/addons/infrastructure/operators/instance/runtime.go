// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package instance

// Runtime-cluster half of the reconcile: the per-template kro CR the
// Instance materializes into, the namespace it lives in, the status mirror
// back onto the Instance, and finalization of all of it.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

// runtimeRefKey is the status field recording where the runtime CR was
// written, so finalization still works when the Template is retired while
// instances exist.
const runtimeRefKey = "runtimeRef"

const rolloutRevisionField = "railgridRedeployRevision"
const observedRolloutRevisionField = "observedRolloutRevision"
const observedRolloutPhaseField = "observedRolloutPhase"

// runtimeGVRFor is the runtime-cluster resource a Template's instances
// materialize as.
func runtimeGVRFor(tmpl *infrav1alpha1.Template) schema.GroupVersionResource {
	return schema.GroupVersionResource{
		Group:    tmpl.Spec.InstanceCRD.Group,
		Version:  tmpl.Spec.InstanceCRD.Version,
		Resource: tmpl.Spec.InstanceCRD.Resource,
	}
}

func (c *Controller) currentRuntime(ctx context.Context, tenant string, tmpl *infrav1alpha1.Template, inst *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	ns := kro.RuntimeNamespace(tenant, inst.GetNamespace())
	obj, err := c.cfg.Runtime.Resource(runtimeGVRFor(tmpl)).Namespace(ns).Get(ctx, inst.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return obj, nil
}

// syncRuntime ensures the tenant's runtime namespace and converges the
// per-template kro CR on the stamped values. Returns the live runtime
// object (its status feeds the mirror).
func (c *Controller) syncRuntime(ctx context.Context, tenant string, tmpl *infrav1alpha1.Template, inst *unstructured.Unstructured, values map[string]any) (*unstructured.Unstructured, error) {
	ns := kro.RuntimeNamespace(tenant, inst.GetNamespace())
	if err := c.ensureNamespace(ctx, ns, tenant); err != nil {
		return nil, err
	}

	gvr := runtimeGVRFor(tmpl)
	if values == nil {
		values = map[string]any{}
	}
	labels := map[string]any{
		kro.LabelTemplate:  tmpl.Name,
		kro.LabelTenant:    kro.LabelTenantValue(tenant),
		kro.LabelManagedBy: kro.ManagedByValue,
	}
	// The annotations point the runtime-cluster watch back at this Instance
	// (mapRuntimeObject); the tenant label above is a hash and can't.
	annotations := instanceAnnotations(tenant, inst)

	existing, err := c.cfg.Runtime.Resource(gvr).Namespace(ns).Get(ctx, inst.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		annotationsAny := make(map[string]any, len(annotations))
		for k, v := range annotations {
			annotationsAny[k] = v
		}
		desired := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": gvr.GroupVersion().String(),
			"kind":       tmpl.Spec.InstanceCRD.Kind,
			"metadata": map[string]any{
				"name":        inst.GetName(),
				"namespace":   ns,
				"labels":      labels,
				"annotations": annotationsAny,
			},
			"spec": runtime.DeepCopyJSON(values),
		}}
		created, cerr := c.cfg.Runtime.Resource(gvr).Namespace(ns).Create(ctx, desired, metav1.CreateOptions{})
		if cerr != nil {
			if apierrors.IsAlreadyExists(cerr) {
				return c.cfg.Runtime.Resource(gvr).Namespace(ns).Get(ctx, inst.GetName(), metav1.GetOptions{})
			}
			return nil, fmt.Errorf("create runtime instance: %w", cerr)
		}
		return created, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get runtime instance: %w", err)
	}

	// Converge spec + labels + mapping annotations. The runtime apiserver
	// applies the RGD schema's defaults on write, so compare the desired
	// values against the stored spec field-by-field: a stored spec that only
	// ADDS defaulted fields is current. (Writing our sparse values over it
	// would churn defaults every pass; instead only fields we set are
	// compared and written.) Annotations are merged the same way: the data
	// plane keeps its own (last-activity) on this object.
	curSpec, _, _ := unstructured.NestedMap(existing.Object, "spec")
	curLabels := existing.GetLabels()
	labelsCurrent := curLabels[kro.LabelTemplate] == tmpl.Name &&
		curLabels[kro.LabelTenant] == kro.LabelTenantValue(tenant) &&
		curLabels[kro.LabelManagedBy] == kro.ManagedByValue
	curAnnotations := existing.GetAnnotations()
	annotationsCurrent := true
	for k, v := range annotations {
		if curAnnotations[k] != v {
			annotationsCurrent = false
			break
		}
	}
	if specSubset(values, curSpec) && labelsCurrent && annotationsCurrent {
		return existing, nil
	}

	merged := runtime.DeepCopyJSON(curSpec)
	overlayValues(merged, values)
	if err := unstructured.SetNestedMap(existing.Object, merged, "spec"); err != nil {
		return nil, fmt.Errorf("set runtime spec: %w", err)
	}
	newLabels := map[string]string{}
	for k, v := range curLabels {
		newLabels[k] = v
	}
	newLabels[kro.LabelTemplate] = tmpl.Name
	newLabels[kro.LabelTenant] = kro.LabelTenantValue(tenant)
	newLabels[kro.LabelManagedBy] = kro.ManagedByValue
	existing.SetLabels(newLabels)
	newAnnotations := map[string]string{}
	for k, v := range curAnnotations {
		newAnnotations[k] = v
	}
	for k, v := range annotations {
		newAnnotations[k] = v
	}
	existing.SetAnnotations(newAnnotations)

	updated, err := c.cfg.Runtime.Resource(gvr).Namespace(ns).Update(ctx, existing, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("update runtime instance: %w", err)
	}
	return updated, nil
}

// specSubset reports whether every field in want is present with an equal
// value in got (recursing into maps). got may carry extra fields — the
// runtime CRD's schema defaults — without breaking currency.
func specSubset(want, got map[string]any) bool {
	for k, wv := range want {
		gv, ok := got[k]
		if !ok {
			return false
		}
		if wm, wok := wv.(map[string]any); wok {
			gm, gok := gv.(map[string]any)
			if !gok || !specSubset(wm, gm) {
				return false
			}
			continue
		}
		if !equality.Semantic.DeepEqual(wv, gv) {
			return false
		}
	}
	return true
}

// overlayValues writes want's fields over dst (recursing into maps), leaving
// dst's extra fields (runtime defaults) alone.
func overlayValues(dst, want map[string]any) {
	for k, wv := range want {
		if wm, wok := wv.(map[string]any); wok {
			if dm, dok := dst[k].(map[string]any); dok {
				overlayValues(dm, wm)
				continue
			}
		}
		dst[k] = runtime.DeepCopyJSON(map[string]any{"v": wv})["v"]
	}
}

// ensureNamespace creates the runtime per-tenant namespace if absent and
// converges its tenant isolation NetworkPolicy (networkpolicy.go). Every
// runtime write — the kro CR, bridged Secrets — goes through here first, so the
// policy is in place before any workload the namespace will hold is created.
func (c *Controller) ensureNamespace(ctx context.Context, ns, tenant string) error {
	uid, err := c.ensureRuntimeNamespace(ctx, ns, tenant)
	if err != nil {
		return err
	}
	return c.ensureTenantNetworkPolicy(ctx, ns, tenant, uid)
}

// ensureRuntimeNamespace creates the runtime per-tenant namespace if absent,
// labelled with the tenant hash the isolation policy's same-workspace peer
// selects on, and returns its UID (the policy cache key; see
// ensureTenantNetworkPolicy).
func (c *Controller) ensureRuntimeNamespace(ctx context.Context, ns, tenant string) (types.UID, error) {
	existing, err := c.cfg.Runtime.Resource(namespaceGVR).Get(ctx, ns, metav1.GetOptions{})
	if err == nil {
		if c.cfg.NetworkPolicy.Enabled {
			if err := c.backfillRuntimeNamespaceLabels(ctx, existing, tenant); err != nil {
				return "", err
			}
		}
		return existing.GetUID(), nil
	}
	if !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("get namespace %s: %w", ns, err)
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata": map[string]any{
			"name":   ns,
			"labels": runtimeNamespaceLabels(tenant),
		},
	}}
	created, err := c.cfg.Runtime.Resource(namespaceGVR).Create(ctx, obj, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		// A concurrent writer created it between the Get and the Create; its
		// labels are checked on the next pass.
		created, err = c.cfg.Runtime.Resource(namespaceGVR).Get(ctx, ns, metav1.GetOptions{})
	}
	if err != nil {
		return "", fmt.Errorf("create namespace %s: %w", ns, err)
	}
	return created.GetUID(), nil
}

func runtimeNamespaceLabels(tenant string) map[string]any {
	return map[string]any{
		kro.LabelManagedBy: kro.ManagedByValue,
		kro.LabelTenant:    kro.LabelTenantValue(tenant),
	}
}

// backfillRuntimeNamespaceLabels adds the tenant and managed-by labels to a
// runtime namespace that lacks them (one created before the provider labelled
// its namespaces, or by the kro fork ahead of the first sync). Without them
// the isolation policy of the workspace's other runtime namespaces would not
// admit this one. A namespace that carries either label with a different value
// belongs to someone else and is left alone.
func (c *Controller) backfillRuntimeNamespaceLabels(ctx context.Context, ns *unstructured.Unstructured, tenant string) error {
	current := ns.GetLabels()
	missing := map[string]any{}
	for key, want := range runtimeNamespaceLabels(tenant) {
		got, ok := current[key]
		switch {
		case !ok:
			missing[key] = want
		case got != want:
			klog.FromContext(ctx).Info("runtime namespace carries a foreign label; not labelling it for tenant isolation",
				"namespace", ns.GetName(), "label", key, "value", got)
			return nil
		}
	}
	if len(missing) == 0 {
		return nil
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"labels": missing}})
	if err != nil {
		return err
	}
	if _, err := c.cfg.Runtime.Resource(namespaceGVR).Patch(ctx, ns.GetName(), types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("label namespace %s for tenant isolation: %w", ns.GetName(), err)
	}
	return nil
}

// mirrorStatus composes the Instance's status from the runtime CR's status
// (backend truth) plus the provider-owned conditions, and writes it when it
// changed. When runtimeObj is nil (validation failure, template missing) the
// previously mirrored fields are preserved so a running instance's status
// isn't wiped by a bad spec edit. Returns whether the instance is Ready.
func (c *Controller) mirrorStatus(ctx context.Context, tenantClient client.Client, inst *unstructured.Unstructured, tmpl *infrav1alpha1.Template, runtimeObj *unstructured.Unstructured, valid *conditionSpec, extra ...*conditionSpec) (bool, error) {
	prevStatus, _, _ := unstructured.NestedMap(inst.Object, "status")

	var next map[string]any
	if runtimeObj != nil {
		if rs, found, _ := unstructured.NestedMap(runtimeObj.Object, "status"); found {
			next = runtime.DeepCopyJSON(rs)
		} else {
			next = map[string]any{}
		}
	} else if prevStatus != nil {
		next = runtime.DeepCopyJSON(prevStatus)
	} else {
		next = map[string]any{}
	}
	mirrorRolloutObservation(inst, tmpl, runtimeObj, next, valid != nil && valid.status == metav1.ConditionFalse)

	conds, _ := next["conditions"].([]any)
	prevConds, _ := prevStatus["conditions"].([]any)
	conds = stampConditionObservedGeneration(conds, "Ready", inst.GetGeneration())
	conds = upsertCondition(conds, prevConds, valid, inst.GetGeneration())
	secretsBlocked := false
	for _, cond := range extra {
		if cond != nil {
			conds = upsertCondition(conds, prevConds, cond, inst.GetGeneration())
		}
	}
	for _, cond := range extra {
		// A referenced Secret that could not be bridged means the workload
		// cannot pull its private image, whatever the runtime reports at this
		// moment. Ready must say so: a Ready instance whose pods sit in
		// ImagePullBackOff on a cluster the tenant cannot see is the failure
		// this condition exists to surface.
		if cond != nil && cond.condType == infrav1alpha1.ConditionInstanceSecretsBridged && cond.status == metav1.ConditionFalse {
			secretsBlocked = true
			conds = upsertCondition(conds, prevConds, &conditionSpec{
				condType: "Ready", status: metav1.ConditionFalse, reason: cond.reason, message: cond.message,
			}, inst.GetGeneration())
		}
	}
	next["conditions"] = conds

	// Phase: backend-projected value wins; otherwise derive from conditions,
	// and a failed validation is always Failed.
	phase, _ := next["phase"].(string)
	if valid != nil && valid.status == metav1.ConditionFalse {
		phase = "Failed"
		next["message"] = valid.message
	} else if phase == "" || secretsBlocked {
		phase = derivePhase(conds)
	}
	next["phase"] = phase

	next["observedGeneration"] = inst.GetGeneration()
	if tmpl != nil {
		next["template"] = tmpl.Name
		next["templateVersion"] = tmpl.Spec.Version
		if runtimeObj != nil {
			next[runtimeRefKey] = map[string]any{
				"apiVersion": runtimeGVRFor(tmpl).GroupVersion().String(),
				"kind":       tmpl.Spec.InstanceCRD.Kind,
				"resource":   tmpl.Spec.InstanceCRD.Resource,
				"namespace":  runtimeObj.GetNamespace(),
				"name":       runtimeObj.GetName(),
			}
		}
	}
	if prev, ok := prevStatus[runtimeRefKey]; ok && next[runtimeRefKey] == nil {
		next[runtimeRefKey] = prev
	}
	if networkPhase, ok := runtimeNetworkPhase(tmpl, runtimeObj); ok {
		next[infrav1alpha1.RailgridNetworkPhaseStatusField] = networkPhase
	}

	ready := conditionTrue(conds, "Ready")

	if equality.Semantic.DeepEqual(prevStatus, next) {
		return ready, nil
	}
	if err := unstructured.SetNestedMap(inst.Object, next, "status"); err != nil {
		return ready, fmt.Errorf("set status: %w", err)
	}
	if err := tenantClient.Status().Update(ctx, inst); err != nil {
		return ready, fmt.Errorf("update status: %w", err)
	}
	return ready, nil
}

// The tenant Instance generation only establishes that its desired spec was
// processed. A runtime spec update can still return the previous graph's
// status. Publish rollout evidence separately from the general Instance phase.
func mirrorRolloutObservation(inst *unstructured.Unstructured, tmpl *infrav1alpha1.Template, runtimeObj *unstructured.Unstructured, status map[string]any, invalid bool) {
	delete(status, observedRolloutRevisionField)
	delete(status, observedRolloutPhaseField)
	mode, _, _ := unstructured.NestedString(inst.Object, "spec", "values", infrav1alpha1.RailgridModeField)
	revision, _, _ := unstructured.NestedString(inst.Object, "spec", "values", rolloutRevisionField)
	if mode != infrav1alpha1.RailgridModeProduction || revision == "" {
		return
	}
	// An empty value is evidence that a generation-aware controller is waiting.
	status[observedRolloutRevisionField] = ""
	phase := "Failed"
	if !invalid {
		isKRO := tmpl != nil && tmpl.Spec.Backend == infrav1alpha1.BackendKRO
		phase = observedRuntimeRolloutPhase(runtimeObj, status, revision, isKRO)
	}
	if phase != "" {
		status[observedRolloutRevisionField] = revision
		status[observedRolloutPhaseField] = phase
	}
}

func observedRuntimeRolloutPhase(runtimeObj *unstructured.Unstructured, status map[string]any, revision string, isKRO bool) string {
	if runtimeObj == nil || !currentRuntimeStatus(runtimeObj.GetGeneration(), status, isKRO) {
		return ""
	}
	runtimeRevision, _, _ := unstructured.NestedString(runtimeObj.Object, "spec", rolloutRevisionField)
	if runtimeRevision != revision {
		return ""
	}
	state, _ := status["state"].(string)
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "ACTIVE":
		if !isKRO {
			return "Ready"
		}
	case "ERROR", "FAILED":
		return "Failed"
	case "":
		// Older runtimes may expose only a phase or a Ready condition.
	default:
		return ""
	}
	// KRO ACTIVE describes the graph, while an authored phase describes app
	// health. Without an authored phase, Ready is the health signal.
	phase, _ := status["phase"].(string)
	phase = strings.ToLower(strings.TrimSpace(phase))
	if (!isKRO || phase == "") && runtimeReady(runtimeObj) {
		return "Ready"
	}
	switch phase {
	case "ready":
		return "Ready"
	case "failed", "error", "degraded":
		return "Failed"
	}
	return ""
}

func currentRuntimeStatus(generation int64, status map[string]any, isKRO bool) bool {
	if generation <= 0 {
		return false
	}
	observed, found := generationValue(status["observedGeneration"])
	if !isKRO && found && observed != generation {
		return false
	}
	// KRO stamps observedGeneration on its conditions. A top-level status
	// field is a template projection and may describe a child resource.
	currentCondition := false
	conditions, _ := status["conditions"].([]any)
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if observed, ok := generationValue(condition["observedGeneration"]); ok {
			if condition["type"] == "Ready" {
				return observed == generation
			}
			currentCondition = currentCondition || observed == generation
		}
	}
	if isKRO {
		return currentCondition
	}
	return found
}

// runtimeNetworkPhase exposes the controller-owned network gate on the
// tenant-facing Instance status. The runtime object's spec is the only source
// of the phase; the tenant Instance spec is deliberately ignored. Runtime
// phase is published only after the authoritative runtime object is both in
// the runtime network phase and Ready, so a Ready condition from an older
// setup-phase observation cannot open /exec prematurely.
func runtimeNetworkPhase(tmpl *infrav1alpha1.Template, runtimeObj *unstructured.Unstructured) (string, bool) {
	if tmpl == nil || tmpl.Spec.Development == nil {
		return "", false
	}
	if runtimeObj == nil {
		return infrav1alpha1.RailgridNetworkPhaseSetup, true
	}
	phase, found, err := unstructured.NestedString(runtimeObj.Object, "spec", infrav1alpha1.RailgridNetworkPhaseField)
	if err != nil || !found || phase != infrav1alpha1.RailgridNetworkPhaseRuntime || !runtimeReadyForNetwork(runtimeObj) {
		return infrav1alpha1.RailgridNetworkPhaseSetup, true
	}
	return infrav1alpha1.RailgridNetworkPhaseRuntime, true
}

// upsertCondition replaces the entry of cond's type. To avoid churning
// lastTransitionTime on every pass, an unchanged condition keeps the
// previous entry's timestamp.
func upsertCondition(conds, prevConds []any, cond *conditionSpec, generation int64) []any {
	if cond == nil {
		return conds
	}
	transition := metav1.Now().UTC().Format(time.RFC3339)
	for _, raw := range prevConds {
		if m, ok := raw.(map[string]any); ok && m["type"] == cond.condType {
			if m["status"] == string(cond.status) && m["reason"] == cond.reason && m["message"] == cond.message {
				if t, ok := m["lastTransitionTime"].(string); ok && t != "" {
					transition = t
				}
			}
		}
	}
	next := make([]any, 0, len(conds)+1)
	for _, raw := range conds {
		if m, ok := raw.(map[string]any); ok && m["type"] == cond.condType {
			continue
		}
		next = append(next, raw)
	}
	return append(next, map[string]any{
		"type":               cond.condType,
		"status":             string(cond.status),
		"reason":             cond.reason,
		"message":            cond.message,
		"lastTransitionTime": transition,
		"observedGeneration": generation,
	})
}

// stampConditionObservedGeneration makes the tenant-facing Ready condition
// independently prove freshness against the tenant Instance generation. The
// runtime condition's generation remains an internal controller input to the
// network-phase gate; data-plane callers must not have to infer freshness from
// a cross-cluster generation.
func stampConditionObservedGeneration(conds []any, conditionType string, generation int64) []any {
	for i, raw := range conds {
		condition, ok := raw.(map[string]any)
		if !ok || condition["type"] != conditionType {
			continue
		}
		condition["observedGeneration"] = generation
		conds[i] = condition
		break
	}
	return conds
}

// conditionTrue reports whether the named condition is present with
// status True.
func conditionTrue(conds []any, condType string) bool {
	for _, raw := range conds {
		if m, ok := raw.(map[string]any); ok && m["type"] == condType {
			return m["status"] == "True"
		}
	}
	return false
}

// derivePhase summarizes conditions into one word, mirroring the platform
// convention (Ready=True → Ready, Ready=False → Failed, else Pending).
func derivePhase(conds []any) string {
	for _, raw := range conds {
		m, ok := raw.(map[string]any)
		if !ok || m["type"] != "Ready" {
			continue
		}
		switch m["status"] {
		case "True":
			return "Ready"
		case "False":
			return "Failed"
		}
	}
	return "Pending"
}

// finalize cleans up the cross-cluster state an Instance owns — the runtime
// kro CR (waiting for kro to tear its children down), the bridged OIDC
// Secret, and the registry pull Secret — then drops the finalizer.
func (c *Controller) finalize(ctx context.Context, tenantClient client.Client, tenant string, inst *unstructured.Unstructured) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(inst, finalizer) {
		return ctrl.Result{}, nil
	}

	target, found := c.runtimeTarget(ctx, tenant, inst)
	ns := target.namespace
	if found {
		err := c.cfg.Runtime.Resource(target.gvr).Namespace(ns).Delete(ctx, target.name, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("delete runtime instance: %w", err)
		}
		// kro finalizes the runtime CR after tearing down its children; hold
		// the Instance until it is actually gone so "deleted" means deleted.
		// The runtime CR's delete event re-enters this path; the watch is
		// (re)registered from the ref here because the Template may already
		// be retired, in which case no reconcile of a live Instance did it.
		// Registering the watch BEFORE waiting is what makes the wait
		// event-driven: the teardown is on the far side of the seam, so it is
		// watched rather than polled.
		if _, err := c.cfg.Runtime.Resource(target.gvr).Namespace(ns).Get(ctx, target.name, metav1.GetOptions{}); err == nil {
			if c.runtimeWatches != nil {
				if _, werr := c.runtimeWatches.ensure(ctx, target.gvr, target.kind); werr != nil {
					return ctrl.Result{}, werr
				}
			}
			return ctrl.Result{}, nil
		} else if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("check runtime instance gone: %w", err)
		}
	}

	// The run-sandbox token Job is retained for the warm cache lifetime and its
	// succeeded pod/Job/Secret have historically outlived the runtime CR
	// without ownerReferences. Clean those exact resources before dropping the
	// Instance finalizer; other templates never enter this path.
	if runSandboxInstanceTemplateName(inst) == runSandboxTemplateName {
		cleanupNamespace := ns
		if cleanupNamespace == "" {
			cleanupNamespace = kro.RuntimeNamespace(tenant, inst.GetNamespace())
		}
		done, err := cleanupRunSandboxTokenResources(ctx, c.cfg.Runtime, runSandboxTemplateName, cleanupNamespace, inst.GetName())
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("cleanup run-sandbox token resources: %w", err)
		}
		if !done {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
	}

	if err := c.deleteBridgedSecret(ctx, tenant, inst.GetNamespace(), inst.GetName()); err != nil {
		return ctrl.Result{}, fmt.Errorf("cleanup bridged secret: %w", err)
	}
	if err := c.cleanupRegistryPullSecret(ctx, tenant, inst.GetNamespace(), inst.GetName()); err != nil {
		return ctrl.Result{}, fmt.Errorf("cleanup registry pull secret: %w", err)
	}
	if err := c.deleteActionsCredential(ctx, tenant, inst.GetNamespace(), inst.GetName()); err != nil {
		return ctrl.Result{}, fmt.Errorf("cleanup actions credential: %w", err)
	}

	if err := removeInstanceFinalizer(ctx, tenantClient, client.ObjectKeyFromObject(inst)); err != nil {
		return ctrl.Result{}, fmt.Errorf("removing finalizer: %w", err)
	}
	return ctrl.Result{}, nil
}

// removeInstanceFinalizer removes only this controller's finalizer from the
// latest tenant object. Finalization runs after cross-cluster cleanup and can
// race with status or metadata writers, so updating the object observed at
// the start of Reconcile is not safe: a conflict must refetch and retry. A
// deleted object is already finalized, and an object that no longer carries
// our finalizer has been finalized by another worker, so both are successful
// outcomes.
func removeInstanceFinalizer(ctx context.Context, tenantClient client.Client, key types.NamespacedName) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(instanceGVK)
		if err := tenantClient.Get(ctx, key, current); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}
		if !controllerutil.ContainsFinalizer(current, finalizer) {
			return nil
		}
		controllerutil.RemoveFinalizer(current, finalizer)
		return tenantClient.Update(ctx, current)
	})
}

// runtimeRef addresses an Instance's runtime CR on the runtime cluster.
type runtimeRef struct {
	gvr       schema.GroupVersionResource
	kind      string
	namespace string
	name      string
}

// runtimeTarget resolves where the Instance's runtime CR lives: preferably
// from status.runtimeRef (recorded at sync time, survives Template
// retirement), else derived from the still-existing Template. found=false
// means there is nothing addressable to delete — either the instance never
// synced, or both the ref and the Template are gone.
func (c *Controller) runtimeTarget(ctx context.Context, tenant string, inst *unstructured.Unstructured) (runtimeRef, bool) {
	if ref, found, _ := unstructured.NestedMap(inst.Object, "status", runtimeRefKey); found {
		apiVersion, _ := ref["apiVersion"].(string)
		resource, _ := ref["resource"].(string)
		kind, _ := ref["kind"].(string)
		ns, _ := ref["namespace"].(string)
		name, _ := ref["name"].(string)
		if gv, err := schema.ParseGroupVersion(apiVersion); err == nil && resource != "" && ns != "" && name != "" {
			return runtimeRef{gvr: gv.WithResource(resource), kind: kind, namespace: ns, name: name}, true
		}
	}
	templateName, _, _ := unstructured.NestedString(inst.Object, "spec", "template")
	tmpl, _, err := c.resolveTemplate(ctx, templateName)
	if err != nil || tmpl == nil {
		return runtimeRef{}, false
	}
	return runtimeRef{
		gvr:       runtimeGVRFor(tmpl),
		kind:      tmpl.Spec.InstanceCRD.Kind,
		namespace: kro.RuntimeNamespace(tenant, inst.GetNamespace()),
		name:      inst.GetName(),
	}, true
}
