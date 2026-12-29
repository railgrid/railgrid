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

package kcp

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// AuthorizeWorkspaceDirectory reports whether a verified ServiceAccount caller
// is authorized to read the read-only member directory of the team workspace
// (orgUUID, wsUUID) backed by logical cluster clusterName.
//
// Access is granted strictly to:
//   - a workspace-local ServiceAccount originating in clusterName whose RBAC
//     in that workspace grants both workspace entry ("/" access) and
//     logicalcluster read (as held by workspace Tokens and workspace-access
//     Agent ServiceAccounts, never an unprivileged default ServiceAccount); or
//   - the server ServiceAccount of an add-on that currently has an active
//     APIBinding in that workspace.
//
// Add-on workspaces, unbound add-ons, ServiceAccounts from other workspaces,
// and unprivileged ServiceAccounts are denied.
func (b *Bootstrapper) AuthorizeWorkspaceDirectory(ctx context.Context, orgUUID, wsUUID, clusterName string, caller user.Info) (bool, error) {
	if orgUUID == "" || wsUUID == "" || clusterName == "" || IsAddonWorkspace(wsUUID) || caller == nil {
		return false, nil
	}
	saCluster, saNamespace, saName, ok := virtualworkspace.ServiceAccountCluster(caller)
	if !ok {
		return false, nil
	}
	transport, err := b.kcpTransport()
	if err != nil {
		return false, fmt.Errorf("getting shared kcp transport: %w", err)
	}
	wsCfg := b.ChildWorkspaceConfig(orgUUID, wsUUID)
	httpClient := &http.Client{Transport: transport, Timeout: wsCfg.Timeout}
	if saCluster == clusterName {
		kube, err := kubernetes.NewForConfigAndClient(wsCfg, httpClient)
		if err != nil {
			return false, fmt.Errorf("creating workspace client for %s/%s: %w", orgUUID, wsUUID, err)
		}
		return authorizeWorkspaceLocalServiceAccount(ctx, kube, caller)
	}
	if saNamespace != metav1.NamespaceDefault {
		return false, nil
	}
	dyn, err := dynamic.NewForConfigAndClient(wsCfg, httpClient)
	if err != nil {
		return false, fmt.Errorf("creating workspace dynamic client for %s/%s: %w", orgUUID, wsUUID, err)
	}
	return authorizeBoundAddonServiceAccount(ctx, dyn, saCluster, saNamespace, saName)
}

// authorizeWorkspaceLocalServiceAccount verifies via kcp SubjectAccessReviews
// that a ServiceAccount from the target workspace itself holds workspace entry
// and logicalcluster read privileges, without honoring any kcp warrant.
func authorizeWorkspaceLocalServiceAccount(ctx context.Context, client kubernetes.Interface, caller user.Info) (bool, error) {
	extra := map[string]authorizationv1.ExtraValue{}
	for k, v := range caller.GetExtra() {
		if strings.EqualFold(k, virtualworkspace.WarrantExtra) {
			continue
		}
		extra[k] = slices.Clone(v)
	}
	checks := []authorizationv1.SubjectAccessReviewSpec{
		{
			User:   caller.GetName(),
			UID:    caller.GetUID(),
			Groups: slices.Clone(caller.GetGroups()),
			Extra:  extra,
			NonResourceAttributes: &authorizationv1.NonResourceAttributes{
				Path: "/",
				Verb: "access",
			},
		},
		{
			User:   caller.GetName(),
			UID:    caller.GetUID(),
			Groups: slices.Clone(caller.GetGroups()),
			Extra:  extra,
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Group:    "core.kcp.io",
				Version:  "v1alpha1",
				Resource: "logicalclusters",
				Verb:     "get",
			},
		},
	}
	for _, spec := range checks {
		review, err := client.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authorizationv1.SubjectAccessReview{
			Spec: spec,
		}, metav1.CreateOptions{})
		if err != nil {
			return false, fmt.Errorf("directory access review for %s: %w", caller.GetName(), err)
		}
		if !review.Status.Allowed {
			return false, nil
		}
	}
	return true, nil
}

// authorizeBoundAddonServiceAccount verifies that (saCluster, saNamespace,
// saName) is the server ServiceAccount of an add-on with a live APIBinding in
// the workspace client addresses.
func authorizeBoundAddonServiceAccount(ctx context.Context, client dynamic.Interface, saCluster, saNamespace, saName string) (bool, error) {
	if saNamespace != metav1.NamespaceDefault || saCluster == "" || saName == "" {
		return false, nil
	}
	list, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: extensionsv1alpha1.AddonLabel})
	if err != nil {
		return false, fmt.Errorf("listing add-on bindings: %w", err)
	}
	callerIdentity := fmt.Sprintf("system:kcp:serviceaccount:%s:%s:%s", saCluster, saNamespace, saName)
	for i := range list.Items {
		var binding apisv1alpha2.APIBinding
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &binding); err != nil {
			continue
		}
		if !isAddonBinding(&binding) || binding.Status.Phase != apisv1alpha2.APIBindingPhaseBound || binding.Status.APIExportClusterName == "" {
			continue
		}
		if addonServer(binding.Name, binding.Status.APIExportClusterName) == callerIdentity {
			return true, nil
		}
	}
	return false, nil
}
