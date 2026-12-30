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
	"reflect"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"

	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

// A team workspace has a subject meaning "every member of this workspace":
// the ClusterRole install.WorkspaceMembersRoleName, bound to each identity
// that holds the tenant-admin role (its members and the organization's
// admins) and to each of its Tokens (WorkspaceMembersTokensBindingName).
// Kubernetes has no group for it: kcp takes groups from the caller's token,
// so a per-workspace group would have to be minted by the identity provider.
//
// The role's rules are not the hub's: kcp runs Kubernetes' ClusterRole
// aggregation in every workspace, which fills them from the ClusterRoles of
// the workspace labelled install.WorkspaceMembersAggregationLabel. The hub
// writes only its aggregationRule, and never its rules. One of those
// ClusterRoles is the hub's marker, install.WorkspaceMemberMarkerRoleName, so
// that an add-on can ask kcp whether a caller is a member with a
// SubjectAccessReview of install.WorkspaceMemberVerb on
// install.WorkspaceMemberResource.

// workspaceMemberMarkerRules is the marker's one rule.
func workspaceMemberMarkerRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{{
		APIGroups: []string{install.WorkspaceMemberGroup},
		Resources: []string{install.WorkspaceMemberResource},
		Verbs:     []string{install.WorkspaceMemberVerb},
	}}
}

// workspaceMembersAggregation is the aggregationRule of the members' role.
func workspaceMembersAggregation() map[string]any {
	return map[string]any{"clusterRoleSelectors": []any{map[string]any{
		"matchLabels": map[string]any{install.WorkspaceMembersAggregationLabel: install.WorkspaceMembersAggregationValue},
	}}}
}

// syncWorkspaceMembers brings the members' aggregated role, its marker, and
// the binding of the role to rbacIdentities, in the team workspace client
// targets. Idempotent.
func syncWorkspaceMembers(ctx context.Context, client dynamic.Interface, rbacIdentities []string) error {
	if err := ensureAggregatedClusterRole(ctx, client, install.WorkspaceMembersRoleName, workspaceMembersAggregation()); err != nil {
		return err
	}
	if err := ensureLabelledClusterRole(ctx, client, install.WorkspaceMemberMarkerRoleName,
		map[string]string{install.WorkspaceMembersAggregationLabel: install.WorkspaceMembersAggregationValue},
		workspaceMemberMarkerRules()); err != nil {
		return err
	}
	return ensureClusterRoleBinding(ctx, client, install.WorkspaceMembersRoleName, install.WorkspaceMembersRoleName, userSubjects(rbacIdentities))
}

// userSubjects is a User subject for each of rbacIdentities, once each.
func userSubjects(rbacIdentities []string) []rbacv1.Subject {
	subjects := make([]rbacv1.Subject, 0, len(rbacIdentities))
	seen := map[string]bool{}
	for _, id := range rbacIdentities {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		subjects = append(subjects, rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: id})
	}
	return subjects
}

// ensureAggregatedClusterRole brings the hub-managed ClusterRole name in the
// workspace client targets to aggregate by aggregation. It is created with
// no rules, and of an existing one only the aggregationRule (and the hub's
// label) is ever written: its rules are kcp's aggregation controller's.
func ensureAggregatedClusterRole(ctx context.Context, client dynamic.Interface, name string, aggregation map[string]any) error {
	desired := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": rbacv1.SchemeGroupVersion.String(),
		"kind":       "ClusterRole",
		"metadata": map[string]any{
			"name":   name,
			"labels": map[string]any{managedByLabel: "hub"},
		},
		"aggregationRule": aggregation,
	}}
	roles := client.Resource(clusterRoleGVR)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := roles.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = roles.Create(ctx, desired, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(clusterRoleGVR.GroupResource(), name, err)
			}
			return err
		}
		if err != nil {
			return err
		}
		labels := current.GetLabels()
		if reflect.DeepEqual(current.Object["aggregationRule"], desired.Object["aggregationRule"]) && labels[managedByLabel] == "hub" {
			return nil
		}
		next := current.DeepCopy()
		next.Object["aggregationRule"] = desired.Object["aggregationRule"]
		if labels == nil {
			labels = map[string]string{}
		}
		labels[managedByLabel] = "hub"
		next.SetLabels(labels)
		_, err = roles.Update(ctx, next, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return fmt.Errorf("reconciling ClusterRole %s: %w", name, err)
	}
	return nil
}
