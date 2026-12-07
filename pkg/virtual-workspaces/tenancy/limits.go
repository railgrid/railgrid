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

package tenancy

import (
	"fmt"
	"net/http"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

// PlanLimitReached turns metering's refusal of a create, as kcp reported it
// (message), into what the caller is told: 409 QuotaExceeded, with the meter
// as the details' kind so a client can offer the way out. It returns nil for
// any other message.
func PlanLimitReached(message string) error {
	meter, limit, ok := kcp.PlanLimitDenial(message)
	if !ok {
		return nil
	}
	return &apierrors.StatusError{ErrStatus: metav1.Status{
		Status:  metav1.StatusFailure,
		Code:    http.StatusConflict,
		Reason:  "QuotaExceeded",
		Message: fmt.Sprintf("this organization has reached the %s limit of its plan (%s); delete one, or move the organization to a larger plan", meter, limit),
		Details: &metav1.StatusDetails{Kind: meter},
	}}
}
