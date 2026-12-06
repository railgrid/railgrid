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

package resources

import (
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

const (
	// ReasonReady is the reason of an aggregate Ready condition that is
	// True, and of a condition whose writer gave none.
	ReasonReady = "Ready"

	// ReasonNotReady is the reason of an aggregate Ready condition that is
	// not True, and of a condition whose writer gave none.
	ReasonNotReady = "NotReady"
)

// SetCondition sets one condition of an object at the given generation.
// LastTransitionTime moves only when the status changes.
func SetCondition(conditions *[]metav1.Condition, generation int64, conditionType string, status metav1.ConditionStatus, reason, message string) {
	if reason == "" {
		reason = ReasonNotReady
		if status == metav1.ConditionTrue {
			reason = ReasonReady
		}
	}
	meta.SetStatusCondition(conditions, metav1.Condition{
		Type:               conditionType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: generation,
	})
}

// SetReady sets the aggregate Ready condition from the conditions named: True
// when each of them is True at the given generation, otherwise False with
// the first one that is not in its message. It returns whether the object is
// Ready.
func SetReady(conditions *[]metav1.Condition, generation int64, conditionTypes ...string) bool {
	for _, conditionType := range conditionTypes {
		condition := meta.FindStatusCondition(*conditions, conditionType)
		switch {
		case condition == nil:
			SetCondition(conditions, generation, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, ReasonNotReady,
				fmt.Sprintf("%s is not reported yet", conditionType))
			return false
		case condition.Status != metav1.ConditionTrue || condition.ObservedGeneration != generation:
			SetCondition(conditions, generation, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, ReasonNotReady,
				fmt.Sprintf("%s is %s (%s): %s", conditionType, condition.Status, condition.Reason, condition.Message))
			return false
		}
	}
	SetCondition(conditions, generation, operatorv1alpha1.ConditionReady, metav1.ConditionTrue, ReasonReady, "")
	return true
}
