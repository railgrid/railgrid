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

package authentication

import (
	"k8s.io/apiserver/pkg/authentication/user"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// UserIdentityExtras builds canonical Railgrid caller identity extras from a
// verified platform User record and an optional effective workspace role.
// Static-token users have an empty Email so ExtraEmail is intentionally omitted.
func UserIdentityExtras(u *tenancyv1alpha1.User, workspaceRole string) virtualworkspace.IdentityExtras {
	if u == nil || u.DeletionTimestamp != nil {
		return virtualworkspace.IdentityExtras{WorkspaceRole: workspaceRole}
	}
	return virtualworkspace.IdentityExtras{
		Email:         u.Spec.Email,
		UserID:        u.Name,
		DisplayName:   u.Spec.Name,
		WorkspaceRole: workspaceRole,
	}
}

// EnrichUserInfo returns a cloned user.Info annotated with canonical Railgrid
// identity extras from u and workspaceRole. Existing verified extras are
// preserved and who is never mutated.
func EnrichUserInfo(who user.Info, u *tenancyv1alpha1.User, workspaceRole string) user.Info {
	if who == nil {
		return nil
	}
	return virtualworkspace.WithIdentityExtras(who, UserIdentityExtras(u, workspaceRole))
}
