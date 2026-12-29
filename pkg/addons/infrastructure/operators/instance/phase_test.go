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
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// An instance whose pods are still starting is Pending, and only one the
// runtime gave up on is Failed. kro reports Ready=False for both.
func TestMirrorStatusPhaseTellsStartingFromFailed(t *testing.T) {
	valid := validCondition(metav1.ConditionTrue, infrav1alpha1.ReasonReady, "")
	for _, test := range []struct {
		name, state, ready, authored string
		valid, extra                 *conditionSpec
		want                         string
	}{
		{name: "starting", state: "IN_PROGRESS", ready: "False", want: "Pending"},
		{name: "active before its condition is updated", state: "ACTIVE", ready: "False", want: "Pending"},
		{name: "failed", state: "ERROR", ready: "False", want: "Failed"},
		{name: "not ready without a state", ready: "False", want: "Failed"},
		{name: "ready", state: "ACTIVE", ready: "True", want: "Ready"},
		{name: "the template's own phase wins", state: "IN_PROGRESS", ready: "False", authored: "Degraded", want: "Degraded"},
		{name: "rejected spec while starting", state: "IN_PROGRESS", ready: "False",
			valid: validCondition(metav1.ConditionFalse, "Invalid", "bad values"), want: "Failed"},
		{name: "missing pull Secret while starting", state: "IN_PROGRESS", ready: "False",
			extra: secretsBridgedCondition(metav1.ConditionFalse, infrav1alpha1.ReasonSecretRefNotFound, "no such Secret"), want: "Failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			instance := &unstructured.Unstructured{Object: map[string]any{
				"metadata": map[string]any{"generation": int64(2)},
				"spec":     map[string]any{"values": map[string]any{}},
			}}
			runtimeObj := runtimeForNetwork(2, 2, infrav1alpha1.RailgridNetworkPhaseRuntime, test.ready)
			status := runtimeObj.Object["status"].(map[string]any)
			delete(status, "state")
			if test.state != "" {
				status["state"] = test.state
			}
			if test.authored != "" {
				status["phase"] = test.authored
			}
			check := test.valid
			if check == nil {
				check = valid
			}
			tmpl := &infrav1alpha1.Template{Spec: infrav1alpha1.TemplateSpec{Backend: infrav1alpha1.BackendKRO}}
			if _, err := (&Controller{}).mirrorStatus(context.Background(), mirroredStatusClient{}, instance, tmpl, runtimeObj, check, test.extra); err != nil {
				t.Fatalf("mirrorStatus: %v", err)
			}
			if got, _, _ := unstructured.NestedString(instance.Object, "status", "phase"); got != test.want {
				t.Errorf("phase = %q, want %q", got, test.want)
			}
		})
	}
}
