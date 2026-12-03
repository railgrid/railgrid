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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/builder"
)

// scope is which part of the tenancy tree a request addresses, taken from its
// path the way kcp names a cluster:
//
//	/services/tenancy/...                        no scope: organizations, users
//	/services/tenancy/clusters/<org>/...         one organization
//	/services/tenancy/clusters/<org>:<ws>/...    one workspace of it
type scope struct {
	org, workspace string
}

type scopeKey struct{}

// resolveRootPath accepts the paths of this virtual workspace, strips the
// prefix (and the scope segment) so what remains is an ordinary /apis path,
// and records the scope in the context.
func resolveRootPath(urlPath string, ctx context.Context) (accepted bool, prefixToStrip string, completedContext context.Context) {
	if !builder.HasPathPrefix(urlPath, PathPrefix) {
		return false, "", ctx
	}
	var sc scope
	strip := PathPrefix
	if rest, ok := strings.CutPrefix(urlPath, PathPrefix+"/clusters/"); ok {
		segment, _, _ := strings.Cut(rest, "/")
		org, workspace, _ := strings.Cut(segment, ":")
		if org == "" || strings.Contains(workspace, ":") {
			return false, "", ctx
		}
		sc = scope{org: org, workspace: workspace}
		strip += "/clusters/" + segment
	}
	return true, strip, context.WithValue(ctx, scopeKey{}, sc)
}

func scopeFrom(ctx context.Context) scope {
	sc, _ := ctx.Value(scopeKey{}).(scope)
	return sc
}

// request is one call into the virtual workspace: who is calling, what they
// address, and their memberships.
type request struct {
	// user is the caller's User name.
	user  string
	scope scope
	// rows are the caller's UserMembershipIndex entries.
	rows []tenancyv1alpha1.MembershipIndexEntry
}

// begin resolves the caller. kcp authenticated the request; the identity it
// was authenticated as is mapped to the platform User, and nothing the
// request itself says about who is calling is consulted.
func (m *Manager) begin(ctx context.Context) (*request, error) {
	info, ok := genericapirequest.UserFrom(ctx)
	if !ok || info.GetName() == "" || info.GetName() == user.Anonymous {
		return nil, apierrors.NewUnauthorized("sign in first")
	}
	found, err := identity.FindUserByRBACIdentity(ctx, m.client, info.GetName())
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	if found == nil || !found.DeletionTimestamp.IsZero() {
		// kcp knows this identity but there is no account behind it: Users
		// are created by signing in, not on first use.
		return nil, apierrors.NewUnauthorized("sign in first")
	}
	req := &request{user: found.Name, scope: scopeFrom(ctx)}
	index, err := m.client.UserMembershipIndices().Get(ctx, found.Name, metav1.GetOptions{})
	switch {
	case err == nil:
		req.rows = index.Spec.Entries
	case !apierrors.IsNotFound(err):
		return nil, apierrors.NewInternalError(fmt.Errorf("reading memberships: %w", err))
	}
	return req, nil
}

// orgRole is the caller's organization-scope role in org, or "".
func (r *request) orgRole(org string) string {
	for _, e := range r.rows {
		if e.OrgUUID == org && e.WorkspaceUUID == "" {
			return e.Role
		}
	}
	return ""
}

// inOrg reports whether the caller holds any membership in org.
func (r *request) inOrg(org string) bool {
	for _, e := range r.rows {
		if e.OrgUUID == org {
			return true
		}
	}
	return false
}

// workspaceRole is the caller's role in workspace ws of org, or "". An
// organization admin is admin in every workspace of it, whether or not they
// hold a row for that workspace; an explicit workspace row wins.
func (r *request) workspaceRole(org, ws string) string {
	for _, e := range r.rows {
		if e.OrgUUID == org && e.WorkspaceUUID == ws && ws != "" {
			return e.Role
		}
	}
	if r.orgRole(org) == tenancyv1alpha1.MembershipRoleAdmin {
		return tenancyv1alpha1.MembershipRoleAdmin
	}
	return ""
}

// The scope checks. A resource that does not exist at the addressed scope is
// reported the way a missing resource is.

func (r *request) requireNoScope(resource schema.GroupResource) error {
	if r.scope.org != "" {
		return apierrors.NewBadRequest(fmt.Sprintf("%s are not addressed through an organization; use %s/apis/...", resource.Resource, PathPrefix))
	}
	return nil
}

func (r *request) requireOrgScope(resource schema.GroupResource) error {
	if r.scope.org == "" || r.scope.workspace != "" {
		return apierrors.NewBadRequest(fmt.Sprintf("%s belong to an organization; use %s/clusters/<organization>/apis/...", resource.Resource, PathPrefix))
	}
	return nil
}

func forbidden(resource schema.GroupResource, name, reason string) error {
	return apierrors.NewForbidden(resource, name, fmt.Errorf("%s", reason))
}

func validRole(role string) error {
	if role != tenancyv1alpha1.MembershipRoleAdmin && role != tenancyv1alpha1.MembershipRoleMember {
		return apierrors.NewBadRequest("spec.role must be admin or member")
	}
	return nil
}

func errUnsupportedField(label string) error {
	return fmt.Errorf("field label %q is not supported", label)
}
