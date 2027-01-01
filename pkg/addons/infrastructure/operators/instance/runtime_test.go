/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package instance

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

func developmentTemplate() *infrav1alpha1.Template {
	return &infrav1alpha1.Template{Spec: infrav1alpha1.TemplateSpec{
		Development: &infrav1alpha1.TemplateDevelopment{},
	}}
}

func runtimeForNetwork(generation, observedGeneration int64, phase string, readyStatus string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"generation": generation,
		},
		"spec": map[string]any{
			infrav1alpha1.RailgridNetworkPhaseField: phase,
		},
		"status": map[string]any{
			"conditions": []any{map[string]any{
				"type":               "Ready",
				"status":             readyStatus,
				"observedGeneration": observedGeneration,
			}},
		},
	}}
}

func TestRuntimeNetworkPhaseMirrorsOnlyCurrentReadyRuntime(t *testing.T) {
	tests := []struct {
		name    string
		runtime *unstructured.Unstructured
		want    string
	}{
		{
			name:    "setup phase",
			runtime: runtimeForNetwork(1, 1, infrav1alpha1.RailgridNetworkPhaseSetup, "True"),
			want:    infrav1alpha1.RailgridNetworkPhaseSetup,
		},
		{
			name:    "current runtime generation ready",
			runtime: runtimeForNetwork(2, 2, infrav1alpha1.RailgridNetworkPhaseRuntime, "True"),
			want:    infrav1alpha1.RailgridNetworkPhaseRuntime,
		},
		{
			name:    "stale ready condition from setup generation",
			runtime: runtimeForNetwork(2, 1, infrav1alpha1.RailgridNetworkPhaseRuntime, "True"),
			want:    infrav1alpha1.RailgridNetworkPhaseSetup,
		},
		{
			name:    "current generation not ready",
			runtime: runtimeForNetwork(2, 2, infrav1alpha1.RailgridNetworkPhaseRuntime, "False"),
			want:    infrav1alpha1.RailgridNetworkPhaseSetup,
		},
		{
			name: "runtime absent",
			want: infrav1alpha1.RailgridNetworkPhaseSetup,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := runtimeNetworkPhase(developmentTemplate(), test.runtime)
			if !ok || got != test.want {
				t.Fatalf("runtimeNetworkPhase() = %q/%v, want %q/true", got, ok, test.want)
			}
		})
	}
}

func TestDesiredNetworkPhaseDoesNotOscillateDuringRuntimeRollout(t *testing.T) {
	tests := []struct {
		name    string
		runtime *unstructured.Unstructured
		want    string
	}{
		{
			name: "runtime absent stays setup",
			want: infrav1alpha1.RailgridNetworkPhaseSetup,
		},
		{
			name:    "setup generation not ready stays setup",
			runtime: runtimeForNetwork(2, 1, infrav1alpha1.RailgridNetworkPhaseSetup, "True"),
			want:    infrav1alpha1.RailgridNetworkPhaseSetup,
		},
		{
			name:    "setup generation ready transitions to runtime",
			runtime: runtimeForNetwork(2, 2, infrav1alpha1.RailgridNetworkPhaseSetup, "True"),
			want:    infrav1alpha1.RailgridNetworkPhaseRuntime,
		},
		{
			name:    "selected runtime stays runtime while rollout is unready",
			runtime: runtimeForNetwork(3, 2, infrav1alpha1.RailgridNetworkPhaseRuntime, "False"),
			want:    infrav1alpha1.RailgridNetworkPhaseRuntime,
		},
		{
			name:    "selected runtime stays runtime while readiness is stale",
			runtime: runtimeForNetwork(3, 2, infrav1alpha1.RailgridNetworkPhaseRuntime, "True"),
			want:    infrav1alpha1.RailgridNetworkPhaseRuntime,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := desiredNetworkPhase(test.runtime); got != test.want {
				t.Fatalf("desiredNetworkPhase() = %q, want %q", got, test.want)
			}
		})
	}
}

// The runtime CR is watched, so neither readiness nor the setup -> runtime
// network transition is polled. With no lifecycle deadline pending there is
// nothing left to wake up for: the reconciler asks for no requeue at all,
// regardless of the runtime generation's state. A non-zero answer here would
// be the blanket resync the contract forbids.
func TestInstanceRequeueAfterIsZeroWithoutLifecycleDeadline(t *testing.T) {
	tmpl := developmentTemplate()
	now := time.Now()
	created := metav1.NewTime(now.Add(-30 * time.Second))

	if got := instanceRequeueAfter(now, created, tmpl, nil,
		runtimeForNetwork(3, 2, infrav1alpha1.RailgridNetworkPhaseRuntime, "True")); got != 0 {
		t.Fatalf("stale runtime requeue = %s, want no requeue", got)
	}
	if got := instanceRequeueAfter(now, created, tmpl, nil,
		runtimeForNetwork(3, 3, infrav1alpha1.RailgridNetworkPhaseRuntime, "True")); got != 0 {
		t.Fatalf("current runtime requeue = %s, want no requeue", got)
	}
	if got := instanceRequeueAfter(now, created, nil, nil, nil); got != 0 {
		t.Fatalf("no-template requeue = %s, want no requeue", got)
	}
}

// The one RequeueAfter that survives: a development Instance's computed
// idle/max-lifetime deadline.
func TestInstanceRequeueAfterHonorsLifecycleDeadline(t *testing.T) {
	now := time.Now()
	tmpl := developmentTemplate()
	tmpl.Spec.Development.MaxLifetimeSeconds = 90
	created := metav1.NewTime(now.Add(-30 * time.Second))

	got := instanceRequeueAfter(now, created, tmpl, nil, nil)
	if got <= 0 || got > 60*time.Second {
		t.Fatalf("lifecycle requeue = %s, want about 60s (the remaining lifetime)", got)
	}
}

func TestRuntimeReadyForNetworkAcceptsStatusObservedGeneration(t *testing.T) {
	runtime := runtimeForNetwork(3, 0, infrav1alpha1.RailgridNetworkPhaseRuntime, "True")
	status := runtime.Object["status"].(map[string]any)
	status["phase"] = "Ready"
	status["observedGeneration"] = int64(3)
	delete(status["conditions"].([]any)[0].(map[string]any), "observedGeneration")
	if !runtimeReadyForNetwork(runtime) {
		t.Fatal("status.observedGeneration matching metadata.generation should authorize runtime readiness")
	}
}

func TestStampConditionObservedGenerationUsesTenantGeneration(t *testing.T) {
	conditions := []any{map[string]any{
		"type":               "Ready",
		"status":             "True",
		"observedGeneration": int64(11),
	}}
	stampConditionObservedGeneration(conditions, "Ready", 12)
	condition := conditions[0].(map[string]any)
	if got := condition["observedGeneration"]; got != int64(12) {
		t.Fatalf("Ready observedGeneration = %#v, want 12", got)
	}
}

func TestMirrorStatusObservesVersionedProductionRuntime(t *testing.T) {
	const revision = "retry"
	for _, tc := range []struct {
		name                string
		observed            int64
		state               string
		ready               string
		conditionType       string
		projectedPhase      string
		projectedGeneration int64
		invalid             bool
		nonKRO              bool
		want                string
		wantPhase           string
	}{
		{name: "stale Ready", observed: 1, state: "ACTIVE", ready: "True"},
		{name: "stale failure", observed: 1, state: "ERROR", ready: "False"},
		{name: "stale Ready with equal child generation", observed: 1, state: "ACTIVE", ready: "True", projectedGeneration: 2},
		{name: "current generation converging", observed: 2, state: "IN_PROGRESS", ready: "False", projectedPhase: "Ready"},
		{name: "current generation failed with coarse phase still pending", observed: 2, state: "ERROR", ready: "Unknown", want: revision, wantPhase: "Failed"},
		{name: "terminal graph failure takes precedence over authored Ready phase", observed: 2, state: "ERROR", ready: "True", projectedPhase: "Ready", want: revision, wantPhase: "Failed"},
		{name: "current generation ready", observed: 2, state: "ACTIVE", ready: "True", want: revision, wantPhase: "Ready"},
		{name: "active graph with authored Ready False", observed: 2, state: "ACTIVE", ready: "False"},
		{name: "active graph with authored Degraded phase", observed: 2, state: "ACTIVE", ready: "True", projectedPhase: "Degraded", want: revision, wantPhase: "Failed"},
		{name: "active graph with authored Pending phase", observed: 2, state: "ACTIVE", ready: "True", projectedPhase: "Pending"},
		{name: "current Ready despite unrelated child generation", observed: 2, state: "ACTIVE", ready: "True", projectedGeneration: 9, want: revision, wantPhase: "Ready"},
		{name: "authored phase with a current custom condition", observed: 2, state: "ACTIVE", ready: "True", conditionType: "AppReady", projectedPhase: "Ready", want: revision, wantPhase: "Ready"},
		{name: "KRO cannot use a matching child generation alone", state: "ACTIVE", projectedGeneration: 2, projectedPhase: "Ready"},
		{name: "legacy Ready without state", observed: 2, ready: "True", want: revision, wantPhase: "Ready"},
		{name: "current spec rejected before sync", invalid: true, want: revision, wantPhase: "Failed"},
		{name: "non-KRO top-level observed generation", state: "ACTIVE", projectedGeneration: 2, nonKRO: true, want: revision, wantPhase: "Ready"},
		{name: "non-KRO stale top-level generation", observed: 2, state: "ACTIVE", ready: "True", projectedGeneration: 1, nonKRO: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instance := &unstructured.Unstructured{Object: map[string]any{
				"metadata": map[string]any{"generation": int64(12)},
				"spec": map[string]any{"values": map[string]any{
					infrav1alpha1.RailgridModeField: infrav1alpha1.RailgridModeProduction,
					rolloutRevisionField:            revision,
				}},
			}}
			valid := validCondition(metav1.ConditionTrue, infrav1alpha1.ReasonReady, "")
			var runtimeObj *unstructured.Unstructured
			if tc.invalid {
				valid = validCondition(metav1.ConditionFalse, infrav1alpha1.ReasonInvalidValues, "invalid production inputs")
			} else {
				runtimeObj = runtimeForNetwork(2, tc.observed, infrav1alpha1.RailgridNetworkPhaseRuntime, tc.ready)
				runtimeObj.Object["spec"].(map[string]any)[rolloutRevisionField] = revision
				status := runtimeObj.Object["status"].(map[string]any)
				status["state"] = tc.state
				if tc.ready == "" {
					delete(status, "conditions")
				} else if tc.conditionType != "" {
					status["conditions"].([]any)[0].(map[string]any)["type"] = tc.conditionType
				}
				if tc.projectedPhase != "" {
					status["phase"] = tc.projectedPhase
				}
				if tc.projectedGeneration != 0 {
					status["observedGeneration"] = tc.projectedGeneration
				}
			}
			tmpl := &infrav1alpha1.Template{Spec: infrav1alpha1.TemplateSpec{Backend: infrav1alpha1.BackendKRO}}
			if tc.nonKRO {
				tmpl.Spec.Backend = "stub"
			}
			if _, err := (&Controller{}).mirrorStatus(context.Background(), mirroredStatusClient{}, instance, tmpl, runtimeObj, valid); err != nil {
				t.Fatalf("mirrorStatus: %v", err)
			}
			got, found, err := unstructured.NestedString(instance.Object, "status", observedRolloutRevisionField)
			if err != nil || !found || got != tc.want {
				t.Fatalf("observed rollout = %q (found %v, err %v), want %q", got, found, err, tc.want)
			}
			phase, _, _ := unstructured.NestedString(instance.Object, "status", observedRolloutPhaseField)
			if phase != tc.wantPhase {
				t.Fatalf("observed rollout phase = %q, want %q", phase, tc.wantPhase)
			}
			if tc.projectedPhase != "" {
				phase, _, _ := unstructured.NestedString(instance.Object, "status", "phase")
				if phase != tc.projectedPhase {
					t.Fatalf("mirrored phase = %q, want authored %q", phase, tc.projectedPhase)
				}
			}
			generation, _, _ := unstructured.NestedInt64(instance.Object, "status", "observedGeneration")
			if generation != instance.GetGeneration() {
				t.Fatalf("mirrored Instance generation = %d, want %d", generation, instance.GetGeneration())
			}
		})
	}
}

type mirroredStatusClient struct{ ctrlclient.Client }

func (mirroredStatusClient) Status() ctrlclient.SubResourceWriter { return mirroredStatusWriter{} }

type mirroredStatusWriter struct{ ctrlclient.SubResourceWriter }

func (mirroredStatusWriter) Update(context.Context, ctrlclient.Object, ...ctrlclient.SubResourceUpdateOption) error {
	return nil
}
