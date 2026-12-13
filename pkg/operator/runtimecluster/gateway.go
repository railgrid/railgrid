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
	"strings"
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

// hasGateway is whether the spec names a Gateway GatewayReady is about.
func hasGateway(cluster *operatorv1alpha1.RuntimeCluster) bool {
	return cluster.Spec.Gateway != nil || cluster.Spec.AddonGateway != nil
}

// gatewayKeys are the Gateways the spec names, spec.gateway first, each
// once.
func gatewayKeys(cluster *operatorv1alpha1.RuntimeCluster) []types.NamespacedName {
	var keys []types.NamespacedName
	if g := cluster.Spec.Gateway; g != nil {
		keys = append(keys, types.NamespacedName{Namespace: g.Namespace, Name: g.Name})
	}
	if g := cluster.Spec.AddonGateway; g != nil {
		key := types.NamespacedName{Namespace: g.Namespace, Name: g.Name}
		if len(keys) == 0 || keys[0] != key {
			keys = append(keys, key)
		}
	}
	return keys
}

// reconcileGateway sets GatewayReady from whether the Gateways spec.gateway
// and spec.addonGateway name exist, and returns when to look again. The
// Gateways, their classes and the Gateway API itself are the
// administrator's: a missing one is reported, never created.
func (r *Reconciler) reconcileGateway(ctx context.Context, cluster *operatorv1alpha1.RuntimeCluster, remote client.Client) time.Duration {
	set := func(conditionStatus metav1.ConditionStatus, reason, message string) {
		resources.SetCondition(&cluster.Status.Conditions, cluster.Generation, operatorv1alpha1.RuntimeClusterConditionGatewayReady, conditionStatus, reason, message)
	}
	retry := func() time.Duration {
		return retryAfter(cluster.Status.Conditions, operatorv1alpha1.RuntimeClusterConditionGatewayReady, retryMax)
	}

	var found []string
	for _, key := range gatewayKeys(cluster) {
		gateway := &unstructured.Unstructured{}
		gateway.SetGroupVersionKind(gatewayGVK)
		err := remote.Get(ctx, key, gateway)
		switch {
		case err == nil:
			found = append(found, key.String())
			continue
		case meta.IsNoMatchError(err):
			set(metav1.ConditionFalse, ReasonGatewayAPINotInstalled, fmt.Sprintf(
				"The cluster does not serve %s: install the Gateway API and a Gateway controller, then create Gateway %s. The operator installs neither",
				gatewayGVK.GroupVersion(), key))
		case apierrors.IsNotFound(err):
			set(metav1.ConditionFalse, ReasonGatewayNotFound, fmt.Sprintf(
				"Gateway %s does not exist on the cluster: create it, or correct %s. The operator does not install Gateways", key, gatewayField(cluster, key)))
		default:
			set(metav1.ConditionUnknown, ReasonGatewayCheckFailed, fmt.Sprintf("Reading Gateway %s failed: %v", key, err))
		}
		return retry()
	}
	if len(found) == 1 {
		set(metav1.ConditionTrue, ReasonGatewayFound, fmt.Sprintf("Gateway %s exists", found[0]))
	} else {
		set(metav1.ConditionTrue, ReasonGatewayFound, fmt.Sprintf("Gateways %s exist", strings.Join(found, " and ")))
	}
	return recheckInterval
}

// gatewayField is the spec field that names the Gateway key.
func gatewayField(cluster *operatorv1alpha1.RuntimeCluster, key types.NamespacedName) string {
	if g := cluster.Spec.Gateway; g != nil && g.Namespace == key.Namespace && g.Name == key.Name {
		return "spec.gateway"
	}
	return "spec.addonGateway"
}
