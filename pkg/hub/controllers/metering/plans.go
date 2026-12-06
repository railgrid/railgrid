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

package metering

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

// Plans reads which Plan an Organization is on from its Entitlement in
// metering's workspace.
type Plans struct {
	metering dynamic.Interface
}

// NewPlans returns Plans over a client for metering's workspace.
func NewPlans(metering dynamic.Interface) *Plans {
	return &Plans{metering: metering}
}

// Installed reports whether metering is in its workspace: the workspace
// exists and metering's init has published its endpoints there.
func (p *Plans) Installed(ctx context.Context) (bool, error) {
	return installed(ctx, p.metering)
}

// OrganizationPlan returns the Plan the organization's Entitlement names, or
// "" when it has none yet.
func (p *Plans) OrganizationPlan(ctx context.Context, org string) (string, error) {
	entitlement, err := p.metering.Resource(gvrEntitlements).Get(ctx, org, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the plan of organization %s: %w", org, err)
	}
	plan, _, _ := unstructured.NestedString(entitlement.Object, "spec", "plan")
	return plan, nil
}

func installed(ctx context.Context, metering dynamic.Interface) (bool, error) {
	_, err := metering.Resource(gvrConfigMaps).Namespace(endpointsNamespace).Get(ctx, EndpointsConfigMap, metav1.GetOptions{})
	switch {
	case err == nil:
		return true, nil
	case apierrors.IsNotFound(err), apierrors.IsForbidden(err), meta.IsNoMatchError(err):
		// No such object, or no such workspace: kcp answers for a workspace
		// that does not exist with either.
		return false, nil
	default:
		return false, fmt.Errorf("looking for metering: %w", err)
	}
}
