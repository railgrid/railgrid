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

// Package resource is what the virtual workspaces that serve Kubernetes
// resources share: which organization or workspace a request addresses, who
// is calling and with which memberships, and the adapter from a resource's
// operations to the API server's storage interfaces.
package resource

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/builder"
)

// Scope is which part of the tenant tree a request addresses, taken from its
// path the way kcp names a cluster:
//
//	<prefix>/...                        no scope
//	<prefix>/clusters/<org>/...         one organization
//	<prefix>/clusters/<org>:<ws>/...    one workspace of it
type Scope struct {
	Org, Workspace string
}

// addressed is a request's scope and the virtual workspace it came through.
type addressed struct {
	prefix string
	scope  Scope
}

type addressedKey struct{}

// Resolver returns the root path resolver of a virtual workspace mounted at
// prefix. It accepts the paths under prefix, strips the prefix (and the scope
// segment) so what remains is an ordinary /apis path, and records the scope
// in the context.
//
// The virtual workspace registers prefix as its one path pattern. The scope
// segment is not the framework's cluster wildcard: <org>:<ws> names a scope of
// the tenant tree, not a logical cluster.
func Resolver(prefix string) framework.RootPathResolverFunc {
	return func(ctx context.Context, match framework.PathMatch) (accepted bool, prefixToStrip string, completedContext context.Context) {
		urlPath := match.Path
		if !builder.HasPathPrefix(urlPath, prefix) {
			return false, "", ctx
		}
		at := addressed{prefix: prefix}
		strip := prefix
		if rest, ok := strings.CutPrefix(urlPath, prefix+"/clusters/"); ok {
			segment, _, _ := strings.Cut(rest, "/")
			org, workspace, _ := strings.Cut(segment, ":")
			if org == "" || strings.Contains(workspace, ":") {
				return false, "", ctx
			}
			at.scope = Scope{Org: org, Workspace: workspace}
			strip += "/clusters/" + segment
		}
		return true, strip, context.WithValue(ctx, addressedKey{}, at)
	}
}

// ScopeFrom returns the scope Resolver recorded in ctx.
func ScopeFrom(ctx context.Context) Scope {
	at, _ := ctx.Value(addressedKey{}).(addressed)
	return at.scope
}

// Request is one call into a virtual workspace: who is calling, what they
// address, and their memberships.
type Request struct {
	// User is the caller's User name.
	User string
	// Email, DisplayName and RBACIdentity are taken from the caller's verified
	// User record.
	Email        string
	DisplayName  string
	RBACIdentity string
	// Caller is the verified user.Info enriched with canonical Railgrid
	// identity extras (railgrid.ai/user-id, railgrid.ai/email,
	// railgrid.ai/display-name, and railgrid.ai/workspace-role when scoped to
	// a workspace).
	Caller user.Info
	Scope  Scope
	// Rows are the caller's UserMembershipIndex entries.
	Rows []tenancyv1alpha1.MembershipIndexEntry

	// prefix is where the virtual workspace is mounted, for error messages.
	prefix string
}

// AuthenticatedUser wraps a hub-verified user.Info alongside the resolved
// User metadata and an optional per-request live membership index snapshot
// captured during hub authentication (never cached across requests). Because
// only in-process hub authentication code can construct an AuthenticatedUser,
// Begin can reuse that request's resolved identity without repeating the same
// kcp RPCs, while untrusted headers or arbitrary user.Info values can never
// forge it.
type AuthenticatedUser struct {
	*user.DefaultInfo
	userName     string
	email        string
	displayName  string
	rbacIdentity string
	rows         []tenancyv1alpha1.MembershipIndexEntry
	hasRows      bool
}

// NewAuthenticatedUser wraps verified with the hub-resolved User record and
// optional per-request live membership index snapshot.
func NewAuthenticatedUser(verified user.Info, u *tenancyv1alpha1.User, rows []tenancyv1alpha1.MembershipIndexEntry, hasRows bool) *AuthenticatedUser {
	if verified == nil || u == nil || u.DeletionTimestamp != nil {
		return nil
	}
	return &AuthenticatedUser{
		DefaultInfo:  virtualworkspace.CloneUserInfo(verified),
		userName:     u.Name,
		email:        u.Spec.Email,
		displayName:  u.Spec.Name,
		rbacIdentity: u.Spec.RBACIdentity,
		rows:         slices.Clone(rows),
		hasRows:      hasRows,
	}
}

// Begin resolves the caller. kcp authenticated the request; the identity it
// was authenticated as is mapped to the platform User, and nothing the
// request itself says about who is calling is consulted. When the hub
// authentication layer already resolved the caller into an
// *AuthenticatedUser on the same request (with cached User metadata and live
// per-request membership rows), Begin reuses it to avoid duplicate kcp RPCs.
func Begin(ctx context.Context, client tenancyclient.TenantsV1alpha1Interface) (*Request, error) {
	info, ok := genericapirequest.UserFrom(ctx)
	if !ok || info.GetName() == "" || info.GetName() == user.Anonymous {
		return nil, apierrors.NewUnauthorized("sign in first")
	}
	at, _ := ctx.Value(addressedKey{}).(addressed)
	var req *Request
	if hubUser, ok := info.(*AuthenticatedUser); ok && hubUser.userName != "" {
		req = &Request{
			User:         hubUser.userName,
			Email:        hubUser.email,
			DisplayName:  hubUser.displayName,
			RBACIdentity: hubUser.rbacIdentity,
			Scope:        at.scope,
			prefix:       at.prefix,
		}
		if hubUser.hasRows {
			req.Rows = slices.Clone(hubUser.rows)
		} else {
			index, err := client.UserMembershipIndices().Get(ctx, hubUser.userName, metav1.GetOptions{})
			switch {
			case err == nil:
				req.Rows = index.Spec.Entries
			case !apierrors.IsNotFound(err):
				return nil, apierrors.NewInternalError(fmt.Errorf("reading memberships: %w", err))
			}
		}
	} else {
		found, err := identity.FindUserByRBACIdentity(ctx, client, info.GetName())
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		if found == nil || found.DeletionTimestamp != nil {
			// kcp knows this identity but there is no account behind it: Users
			// are created by signing in, not on first use. An account being
			// deleted is already gone for its owner.
			return nil, apierrors.NewUnauthorized("sign in first")
		}
		req = &Request{
			User:         found.Name,
			Email:        found.Spec.Email,
			DisplayName:  found.Spec.Name,
			RBACIdentity: found.Spec.RBACIdentity,
			Scope:        at.scope,
			prefix:       at.prefix,
		}
		index, err := client.UserMembershipIndices().Get(ctx, found.Name, metav1.GetOptions{})
		switch {
		case err == nil:
			req.Rows = index.Spec.Entries
		case !apierrors.IsNotFound(err):
			return nil, apierrors.NewInternalError(fmt.Errorf("reading memberships: %w", err))
		}
	}
	var wsRole string
	if at.scope.Org != "" && at.scope.Workspace != "" {
		wsRole = req.WorkspaceRole(at.scope.Org, at.scope.Workspace)
	}
	req.Caller = virtualworkspace.WithIdentityExtras(info, virtualworkspace.IdentityExtras{
		Email:         req.Email,
		UserID:        req.User,
		DisplayName:   req.DisplayName,
		WorkspaceRole: wsRole,
	})
	return req, nil
}

// WithRequestCaller returns ctx carrying req.Caller when present, propagating
// canonical identity extras to downstream handlers.
func WithRequestCaller(ctx context.Context, req *Request) context.Context {
	if req == nil || req.Caller == nil {
		return ctx
	}
	return genericapirequest.WithUser(ctx, req.Caller)
}

// OrgRole is the caller's organization-scope role in org, or "".
func (r *Request) OrgRole(org string) string {
	for _, e := range r.Rows {
		if e.OrgUUID == org && e.WorkspaceUUID == "" {
			return e.Role
		}
	}
	return ""
}

// InOrg reports whether the caller holds any membership in org.
func (r *Request) InOrg(org string) bool {
	for _, e := range r.Rows {
		if e.OrgUUID == org {
			return true
		}
	}
	return false
}

// WorkspaceRole is the caller's role in workspace ws of org, or "". An
// organization admin is admin in every workspace of it, whether or not they
// hold a row for that workspace; an explicit workspace row wins.
func (r *Request) WorkspaceRole(org, ws string) string {
	for _, e := range r.Rows {
		if e.OrgUUID == org && e.WorkspaceUUID == ws && ws != "" {
			return e.Role
		}
	}
	if r.OrgRole(org) == tenancyv1alpha1.MembershipRoleAdmin {
		return tenancyv1alpha1.MembershipRoleAdmin
	}
	return ""
}

// The scope checks. A resource asked for at a scope it does not exist at is
// a bad request that says where it is.

// RequireNoScope refuses a request that addresses an organization.
func (r *Request) RequireNoScope(resource schema.GroupResource) error {
	if r.Scope.Org != "" {
		return apierrors.NewBadRequest(fmt.Sprintf("%s are not addressed through an organization; use %s/apis/...", resource.Resource, r.prefix))
	}
	return nil
}

// RequireOrgScope refuses a request that does not address an organization
// itself.
func (r *Request) RequireOrgScope(resource schema.GroupResource) error {
	if r.Scope.Org == "" || r.Scope.Workspace != "" {
		return apierrors.NewBadRequest(fmt.Sprintf("%s belong to an organization; use %s/clusters/<organization>/apis/...", resource.Resource, r.prefix))
	}
	return nil
}

// RequireWorkspaceScope refuses a request that does not address a workspace.
func (r *Request) RequireWorkspaceScope(resource schema.GroupResource) error {
	if r.Scope.Org == "" || r.Scope.Workspace == "" {
		return apierrors.NewBadRequest(fmt.Sprintf("%s belong to a workspace; use %s/clusters/<organization>:<workspace>/apis/...", resource.Resource, r.prefix))
	}
	return nil
}

// Forbidden is the API server's Forbidden error for resource/name.
func Forbidden(resource schema.GroupResource, name, reason string) error {
	return apierrors.NewForbidden(resource, name, fmt.Errorf("%s", reason))
}
