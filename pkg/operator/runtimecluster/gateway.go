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

package runtimecluster

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// gatewayGVK is the Gateway an Instance's HTTPRoutes attach to. The module
// does not depend on sigs.k8s.io/gateway-api, so it is read unstructured.
var gatewayGVK = schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "Gateway"}

// reconcileGateway sets GatewayReady from whether the Gateway spec.gateway
// names exists, and returns when to look again. The Gateway, its class and
// the Gateway API itself are the administrator's: a missing one is reported,
// never created.
func (r *Reconciler) reconcileGateway(ctx context.Context, cluster *operatorv1alpha1.RuntimeCluster, remote client.Client) time.Duration {
	set := func(conditionStatus metav1.ConditionStatus, reason, message string) {
		resources.SetCondition(&cluster.Status.Conditions, cluster.Generation, operatorv1alpha1.RuntimeClusterConditionGatewayReady, conditionStatus, reason, message)
	}
	retry := func() time.Duration {
		return retryAfter(cluster.Status.Conditions, operatorv1alpha1.RuntimeClusterConditionGatewayReady, retryMax)
	}

	key := types.NamespacedName{Namespace: cluster.Spec.Gateway.Namespace, Name: cluster.Spec.Gateway.Name}
	gateway := &unstructured.Unstructured{}
	gateway.SetGroupVersionKind(gatewayGVK)
	err := remote.Get(ctx, key, gateway)
	switch {
	case err == nil:
		set(metav1.ConditionTrue, ReasonGatewayFound, fmt.Sprintf("Gateway %s exists", key))
		return recheckInterval
	case meta.IsNoMatchError(err):
		set(metav1.ConditionFalse, ReasonGatewayAPINotInstalled, fmt.Sprintf(
			"The cluster does not serve %s: install the Gateway API and a Gateway controller, then create Gateway %s. The operator installs neither",
			gatewayGVK.GroupVersion(), key))
		return retry()
	case apierrors.IsNotFound(err):
		set(metav1.ConditionFalse, ReasonGatewayNotFound, fmt.Sprintf(
			"Gateway %s does not exist on the cluster: create it, or correct spec.gateway. The operator does not install Gateways", key))
		return retry()
	default:
		set(metav1.ConditionUnknown, ReasonGatewayCheckFailed, fmt.Sprintf("Reading Gateway %s failed: %v", key, err))
		return retry()
	}
}
