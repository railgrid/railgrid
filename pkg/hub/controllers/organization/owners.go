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

package organization

import (
	"context"
	"fmt"
	"sort"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

// adminIdentities is who the Memberships say administers ws: its admins,
// and the admins of its Organization. They hold the workspace's admin-only
// role (kcp.WorkspaceAdminRoleName) on top of what every member holds.
func (r *Reconciler) adminIdentities(ctx context.Context, ws *tenancyv1alpha1.Workspace) ([]string, error) {
	var memberships tenancyv1alpha1.MembershipList
	if err := r.reader().List(ctx, &memberships, client.MatchingLabels{tenancyv1alpha1.MembershipOrganizationLabel: ws.Spec.Organization}); err != nil {
		return nil, fmt.Errorf("listing the organization's members: %w", err)
	}
	users := map[string]bool{}
	for _, m := range memberships.Items {
		if m.DeletionTimestamp != nil || m.Spec.Role != tenancyv1alpha1.MembershipRoleAdmin {
			continue
		}
		if m.Spec.Workspace == "" || m.Spec.Workspace == ws.Name {
			users[m.Spec.User] = true
		}
	}
	identities := make([]string, 0, len(users))
	seen := map[string]bool{}
	for name := range users {
		var user tenancyv1alpha1.User
		if err := r.reader().Get(ctx, types.NamespacedName{Name: name}, &user); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		if id := user.Spec.RBACIdentity; id != "" && user.DeletionTimestamp == nil && !seen[id] {
			seen[id] = true
			identities = append(identities, id)
		}
	}
	sort.Strings(identities)
	return identities, nil
}
