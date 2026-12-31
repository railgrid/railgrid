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

package instance

import (
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

const (
	maxLifecycleSeconds int64 = 604800 // 7 days
	// maxActivityClockSkew bounds how far ahead of the controller clock a
	// railgrid.ai/last-activity annotation may be before it is ignored. Values
	// within this window are clamped to now so modest clock drift between the
	// virtual workspace and controller does not lose recent activity.
	maxActivityClockSkew = 30 * time.Second
)

// parseInstanceLifecycle reads spec.lifecycle from an unstructured Instance,
// rejecting non-object values, non-integer numbers, and out-of-range fields.
func parseInstanceLifecycle(inst *unstructured.Unstructured) (*infrav1alpha1.InstanceLifecycle, error) {
	if inst == nil {
		return nil, nil
	}
	raw, found, err := unstructured.NestedFieldNoCopy(inst.Object, "spec", "lifecycle")
	if err != nil {
		return nil, fmt.Errorf("spec.lifecycle: %w", err)
	}
	if !found || raw == nil {
		return nil, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("spec.lifecycle must be an object")
	}
	lc := &infrav1alpha1.InstanceLifecycle{}
	if v, exists := obj["idleTimeoutSeconds"]; exists && v != nil {
		n, ok := generationValue(v)
		if !ok {
			return nil, fmt.Errorf("spec.lifecycle.idleTimeoutSeconds must be an integer")
		}
		lc.IdleTimeoutSeconds = n
	}
	if v, exists := obj["maxLifetimeSeconds"]; exists && v != nil {
		n, ok := generationValue(v)
		if !ok {
			return nil, fmt.Errorf("spec.lifecycle.maxLifetimeSeconds must be an integer")
		}
		lc.MaxLifetimeSeconds = n
	}
	return lc, nil
}

// validateInstanceLifecycle enforces bounds and tighten-only semantics on
// InstanceSpec.Lifecycle relative to Template.Spec.Development.
func validateInstanceLifecycle(lc *infrav1alpha1.InstanceLifecycle, development *infrav1alpha1.TemplateDevelopment) error {
	if lc == nil {
		return nil
	}
	if err := validateLifecycleBound("idleTimeoutSeconds", lc.IdleTimeoutSeconds); err != nil {
		return err
	}
	if err := validateLifecycleBound("maxLifetimeSeconds", lc.MaxLifetimeSeconds); err != nil {
		return err
	}
	if lc.IdleTimeoutSeconds == 0 && lc.MaxLifetimeSeconds == 0 {
		return nil
	}
	if development == nil {
		return fmt.Errorf("spec.lifecycle cannot be set for a template without spec.development")
	}
	if lc.IdleTimeoutSeconds > 0 && development.IdleTimeoutSeconds > 0 && lc.IdleTimeoutSeconds > development.IdleTimeoutSeconds {
		return fmt.Errorf("spec.lifecycle.idleTimeoutSeconds (%d) must not exceed template limit (%d)", lc.IdleTimeoutSeconds, development.IdleTimeoutSeconds)
	}
	if lc.MaxLifetimeSeconds > 0 && development.MaxLifetimeSeconds > 0 && lc.MaxLifetimeSeconds > development.MaxLifetimeSeconds {
		return fmt.Errorf("spec.lifecycle.maxLifetimeSeconds (%d) must not exceed template limit (%d)", lc.MaxLifetimeSeconds, development.MaxLifetimeSeconds)
	}
	return nil
}

func validateLifecycleBound(field string, value int64) error {
	if value == 0 {
		return nil
	}
	if value < infrav1alpha1.MinIdleTimeoutSeconds || value > maxLifecycleSeconds {
		return fmt.Errorf("spec.lifecycle.%s (%d) must be 0 or between %d and %d", field, value, infrav1alpha1.MinIdleTimeoutSeconds, maxLifecycleSeconds)
	}
	return nil
}

func effectiveTimeoutSeconds(templateValue, instanceValue int64) int64 {
	switch {
	case templateValue <= 0 && instanceValue <= 0:
		return 0
	case templateValue <= 0:
		return instanceValue
	case instanceValue <= 0:
		return templateValue
	default:
		return min(templateValue, instanceValue)
	}
}

func effectiveLifecycle(development *infrav1alpha1.TemplateDevelopment, lifecycle *infrav1alpha1.InstanceLifecycle) (maxLifetimeSeconds, idleTimeoutSeconds int64) {
	if development == nil {
		return 0, 0
	}
	var instIdle, instMax int64
	if lifecycle != nil {
		instIdle = lifecycle.IdleTimeoutSeconds
		instMax = lifecycle.MaxLifetimeSeconds
	}
	return effectiveTimeoutSeconds(development.MaxLifetimeSeconds, instMax),
		effectiveTimeoutSeconds(development.IdleTimeoutSeconds, instIdle)
}

// maxLifetimeDue checks only the hard maxLifetimeSeconds deadline without
// reading runtime activity. Callers use it before fetching currentRuntime;
// idle-timeout checks require the runtime object's last-activity marker and
// belong solely to lifecycleDue.
func maxLifetimeDue(now time.Time, created metav1.Time, development *infrav1alpha1.TemplateDevelopment, lifecycle *infrav1alpha1.InstanceLifecycle) (string, bool) {
	if development == nil || created.IsZero() {
		return "", false
	}
	maxLifetime, _ := effectiveLifecycle(development, lifecycle)
	if maxLifetime > 0 && !now.Before(created.Add(time.Duration(maxLifetime)*time.Second)) {
		return "SandboxExpired", true
	}
	return "", false
}

func lastActivityTime(now time.Time, created metav1.Time, runtimeObj *unstructured.Unstructured) time.Time {
	last := created.Time
	if runtimeObj == nil {
		return last
	}
	raw := runtimeObj.GetAnnotations()[infrav1alpha1.RailgridLastActivityAnnotation]
	if raw == "" {
		return last
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || !parsed.After(last) {
		return last
	}
	if parsed.After(now) {
		if parsed.Sub(now) <= maxActivityClockSkew {
			return now
		}
		return last
	}
	return parsed
}

// lifecycleDue is deliberately pure so short-lived test templates can prove
// expiry without sleeping or a controller-runtime harness. A missing activity
// marker is fail-closed to the Instance creation time.
func lifecycleDue(now time.Time, created metav1.Time, development *infrav1alpha1.TemplateDevelopment, lifecycle *infrav1alpha1.InstanceLifecycle, runtimeObj *unstructured.Unstructured) (string, bool) {
	if reason, due := maxLifetimeDue(now, created, development, lifecycle); due {
		return reason, true
	}
	if development == nil || created.IsZero() {
		return "", false
	}
	_, idleTimeout := effectiveLifecycle(development, lifecycle)
	last := lastActivityTime(now, created, runtimeObj)
	if idleTimeout > 0 && !now.Before(last.Add(time.Duration(idleTimeout)*time.Second)) {
		return "SandboxIdle", true
	}
	return "", false
}

// lifecycleRequeueAfter returns how long until this Instance's next computed
// lifecycle deadline — the earlier of its max lifetime and its idle timeout,
// both derived from the effective min(template, instance) limits and the
// Instance's own timestamps. This is the third sanctioned RequeueAfter in
// docs/provider-connectivity-contract.md § "Pillar 1 carve-outs" ("waking at a
// computed lifecycle deadline — a specific, derived time the object's own
// spec/status implies"); it is deliberately NOT a fallback resync, so an
// Instance with no deadline returns 0 and is next reconciled by an event.
func lifecycleRequeueAfter(now time.Time, created metav1.Time, development *infrav1alpha1.TemplateDevelopment, lifecycle *infrav1alpha1.InstanceLifecycle, runtimeObj *unstructured.Unstructured) time.Duration {
	if development == nil || created.IsZero() {
		return 0
	}
	maxLifetime, idleTimeout := effectiveLifecycle(development, lifecycle)
	deadline := time.Time{}
	if maxLifetime > 0 {
		deadline = created.Add(time.Duration(maxLifetime) * time.Second)
	}
	last := lastActivityTime(now, created, runtimeObj)
	if idleTimeout > 0 {
		idle := last.Add(time.Duration(idleTimeout) * time.Second)
		if deadline.IsZero() || idle.Before(deadline) {
			deadline = idle
		}
	}
	if deadline.IsZero() {
		// The template declares no lifetime or idle limit for this Instance.
		return 0
	}
	if !deadline.After(now) {
		// The deadline has already passed; come straight back to expire it.
		return time.Second
	}
	return deadline.Sub(now)
}

func runtimeReady(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	status, _, _ := unstructured.NestedMap(obj.Object, "status")
	if phase, _ := status["phase"].(string); phase == "Ready" {
		return true
	}
	conditions, _ := status["conditions"].([]any)
	return conditionTrue(conditions, "Ready")
}

// runtimeReadyForNetwork is the stricter readiness predicate used before the
// controller publishes the runtime network phase to a tenant Instance. A
// status/condition from the previous runtime generation must not survive a
// setup -> runtime spec update and open the data plane while the new graph is
// still converging. KRO commonly puts observedGeneration on the Ready
// condition, while other runtimes expose it at status.observedGeneration; we
// accept either server-owned shape, but never accept a Ready signal without a
// matching generation.
func runtimeReadyForNetwork(obj *unstructured.Unstructured) bool {
	if obj == nil || obj.GetGeneration() <= 0 {
		return false
	}
	status, found, err := unstructured.NestedMap(obj.Object, "status")
	if err != nil || !found {
		return false
	}
	phase, _ := status["phase"].(string)
	phaseReady := phase == "Ready"
	conditions, _ := status["conditions"].([]any)
	readyConditionFound := false
	readyConditionCurrent := false
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if !ok || condition["type"] != "Ready" {
			continue
		}
		readyConditionFound = true
		if condition["status"] != "True" {
			return false
		}
		if observed, ok := generationValue(condition["observedGeneration"]); ok && observed == obj.GetGeneration() {
			readyConditionCurrent = true
		}
	}
	if !phaseReady && !readyConditionFound {
		return false
	}

	if observed, ok := generationValue(status["observedGeneration"]); ok {
		return observed == obj.GetGeneration()
	}
	return readyConditionCurrent
}

func generationValue(value any) (int64, bool) {
	switch value := value.(type) {
	case int64:
		return value, true
	case int32:
		return int64(value), true
	case int:
		return int64(value), true
	case uint64:
		if value > uint64(^uint64(0)>>1) {
			return 0, false
		}
		return int64(value), true
	case uint32:
		return int64(value), true
	case uint:
		return int64(value), true
	case float64:
		if value != float64(int64(value)) {
			return 0, false
		}
		return int64(value), true
	default:
		return 0, false
	}
}
