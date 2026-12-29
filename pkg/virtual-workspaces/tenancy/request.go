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
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

func validRole(role string) error {
	if role != tenancyv1alpha1.MembershipRoleAdmin && role != tenancyv1alpha1.MembershipRoleMember {
		return apierrors.NewBadRequest("spec.role must be admin or member")
	}
	return nil
}

func errUnsupportedField(label string) error {
	return fmt.Errorf("field label %q is not supported", label)
}

// callerWithWorkspaceRole returns a verified user.Info enriched with canonical
// Railgrid identity extras from req and the caller's effective role in
// (org, ws). It never consults untrusted request headers and clears any prior
// workspace-role extra when the caller holds no role in (org, ws).
func callerWithWorkspaceRole(req *resource.Request, org, ws string) user.Info {
	if req == nil || req.Caller == nil {
		return nil
	}
	var role string
	if org != "" && ws != "" {
		role = req.WorkspaceRole(org, ws)
	}
	base := virtualworkspace.CloneUserInfo(req.Caller)
	if role == "" && base.Extra != nil {
		for k := range base.Extra {
			if strings.EqualFold(k, virtualworkspace.ExtraWorkspaceRole) {
				delete(base.Extra, k)
			}
		}
	}
	return virtualworkspace.WithIdentityExtras(base, virtualworkspace.IdentityExtras{
		Email:         req.Email,
		UserID:        req.User,
		DisplayName:   req.DisplayName,
		WorkspaceRole: role,
	})
}

// withWorkspaceCaller attaches the canonical caller identity extras for
// (org, ws) to ctx.
func withWorkspaceCaller(ctx context.Context, req *resource.Request, org, ws string) context.Context {
	who := callerWithWorkspaceRole(req, org, ws)
	if who == nil {
		return ctx
	}
	return genericapirequest.WithUser(ctx, who)
}
