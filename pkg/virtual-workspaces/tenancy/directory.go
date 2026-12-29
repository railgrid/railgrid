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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/klog/v2"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

// DirectorySubresource is the read-only workspaces subresource serving the
// effective member directory of one workspace:
//
//	GET /services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/<cluster>/directory
//	GET /services/tenancy/clusters/<org>/apis/tenants.railgrid.ai/v1alpha1/workspaces/<ws>/directory
//
// Optional exact-match query filters narrow the returned slice server-side:
//   - userId=<user-name>
//   - email=<email>              (case-insensitive)
//   - rbacIdentity=<identity>    (case-insensitive)
//
// Access is strictly workspace-scoped and read-only (GET only):
//   - an authenticated human member (or organization admin) of the target
//     workspace may read its directory;
//   - a bound add-on server or workspace-local ServiceAccount authorized for
//     that workspace by kcp may read its directory;
//   - non-members, callers from other workspaces, unbound add-ons, and
//     unprivileged ServiceAccounts are denied with 403 Forbidden.
//
// Responses carry only directory projection fields (UserID, Email,
// DisplayName, Role, RBACIdentity) and never expose credentials, tokens,
// secrets, OIDC provider links, or quota.
const (
	DirectorySubresource = "directory"

	maxDirectoryFilterLen  = 254
	defaultClusterCacheTTL = 10 * time.Second
	defaultUserCacheTTL    = 10 * time.Second
)

// DirectoryMember is the read-only projection of one workspace member.
type DirectoryMember struct {
	UserID       string `json:"userId"`
	Email        string `json:"email,omitempty"`
	DisplayName  string `json:"displayName,omitempty"`
	Role         string `json:"role"`
	RBACIdentity string `json:"rbacIdentity,omitempty"`
}

// WorkspaceDirectory is the JSON response returned by workspaces/<id>/directory.
type WorkspaceDirectory struct {
	Workspace    string            `json:"workspace"`
	Organization string            `json:"organization"`
	Cluster      string            `json:"cluster,omitempty"`
	Members      []DirectoryMember `json:"members"`
}

type workspaceDirectory struct {
	mgr *Manager
}

var _ rest.Connecter = &workspaceDirectory{}

func (*workspaceDirectory) New() runtime.Object { return &tenancyv1alpha1.Workspace{} }
func (*workspaceDirectory) Destroy()            {}

// ConnectMethods restricts the workspace directory strictly to GET (read-only).
func (*workspaceDirectory) ConnectMethods() []string { return []string{http.MethodGet} }

func (*workspaceDirectory) NewConnectOptions() (runtime.Object, bool, string) {
	return nil, false, ""
}

func (d *workspaceDirectory) Connect(ctx context.Context, name string, _ runtime.Object, responder rest.Responder) (http.Handler, error) {
	who, ok := genericapirequest.UserFrom(ctx)
	if !ok || who == nil || who.GetName() == "" || who.GetName() == user.Anonymous {
		return nil, apierrors.NewUnauthorized("sign in first")
	}

	scope := resource.ScopeFrom(ctx)
	if scope.Workspace != "" {
		return nil, apierrors.NewBadRequest("workspace directory is addressed at " + PathPrefix + "/apis/tenants.railgrid.ai/v1alpha1/workspaces/<cluster>/directory or " + PathPrefix + "/clusters/<organization>/apis/tenants.railgrid.ai/v1alpha1/workspaces/<workspace>/directory")
	}

	var (
		ws          *tenancyv1alpha1.Workspace
		resolvedReq *resource.Request
		err         error
		isSA        = virtualworkspace.IsServiceAccount(who)
		byClust     = scope.Org == ""
	)

	if byClust {
		if !virtualworkspace.IsClusterID(name) {
			return nil, apierrors.NewBadRequest("workspace cluster ID is invalid")
		}
	}

	if !isSA {
		req, beginErr := d.mgr.begin(ctx)
		if beginErr != nil {
			return nil, beginErr
		}
		if byClust {
			ws, err = d.mgr.workspaceByCluster(ctx, name)
			if err != nil {
				return nil, apierrors.NewInternalError(err)
			}
			// Return Forbidden (not NotFound) when no matching workspace exists
			// so unauthorized callers cannot enumerate valid cluster IDs.
			if ws == nil || req.WorkspaceRole(ws.Spec.Organization, ws.Name) == "" {
				return nil, resource.Forbidden(workspacesResource, name, "you are not a member of this workspace")
			}
		} else {
			if req.WorkspaceRole(scope.Org, name) == "" {
				return nil, resource.Forbidden(workspacesResource, name, "you are not a member of this workspace")
			}
			ws, err = d.mgr.storedWorkspace(ctx, scope.Org, name)
			if err != nil {
				return nil, err
			}
		}
		if kcp.IsAddonWorkspace(ws.Name) {
			return nil, apierrors.NewBadRequest("workspace directory belongs to a team workspace, not to an add-on's own workspace")
		}
		if ws.Status.Phase != tenancyv1alpha1.WorkspacePhaseReady || ws.Status.ClusterName == "" {
			return nil, apierrors.NewConflict(workspacesResource, ws.Name, errors.New("the workspace is still being prepared; try again shortly"))
		}
		resolvedReq = req
	} else {
		if byClust {
			ws, err = d.mgr.workspaceByCluster(ctx, name)
			if err != nil {
				return nil, apierrors.NewInternalError(err)
			}
		} else {
			ws, err = d.mgr.storedWorkspace(ctx, scope.Org, name)
			if apierrors.IsNotFound(err) {
				// Avoid letting an unauthorized ServiceAccount probe workspace names.
				return nil, resource.Forbidden(workspacesResource, name, "not authorized to read this workspace directory")
			}
			if err != nil {
				return nil, apierrors.NewInternalError(err)
			}
		}
		if ws == nil || ws.Status.Phase != tenancyv1alpha1.WorkspacePhaseReady || ws.Status.ClusterName == "" || kcp.IsAddonWorkspace(ws.Name) {
			return nil, resource.Forbidden(workspacesResource, name, "not authorized to read this workspace directory")
		}
		if d.mgr.bootstrapper == nil {
			return nil, resource.Forbidden(workspacesResource, name, "not authorized to read this workspace directory")
		}
		allowed, authErr := d.mgr.bootstrapper.AuthorizeWorkspaceDirectory(ctx, ws.Spec.Organization, ws.Name, ws.Status.ClusterName, who)
		if authErr != nil {
			klog.FromContext(ctx).Error(authErr, "Workspace directory ServiceAccount authorization failed", "workspace", ws.Name, "cluster", ws.Status.ClusterName)
			return nil, apierrors.NewServiceUnavailable("workspace directory authorization is temporarily unavailable")
		}
		if !allowed {
			return nil, resource.Forbidden(workspacesResource, name, "not authorized to read this workspace directory")
		}
	}

	targetOrg, targetWS, targetCluster := ws.Spec.Organization, ws.Name, ws.Status.ClusterName
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeErr := func(apiErr error) {
			if responder != nil {
				responder.Error(apiErr)
				return
			}
			status := apierrors.NewInternalError(apiErr).Status()
			if se, ok := apiErr.(apierrors.APIStatus); ok {
				status = se.Status()
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(int(status.Code))
			_ = json.NewEncoder(w).Encode(status)
		}
		if r.Method != http.MethodGet {
			writeErr(apierrors.NewMethodNotSupported(workspacesResource, r.Method))
			return
		}
		filter, filterErr := parseDirectoryFilter(r.URL.Query())
		if filterErr != nil {
			writeErr(filterErr)
			return
		}
		callCtx := r.Context()
		if resolvedReq != nil {
			callCtx = withWorkspaceCaller(callCtx, resolvedReq, targetOrg, targetWS)
		}
		members, listErr := d.mgr.workspaceDirectoryMembers(callCtx, targetOrg, targetWS, filter)
		if listErr != nil {
			writeErr(apierrors.NewInternalError(listErr))
			return
		}
		body, marshalErr := json.Marshal(WorkspaceDirectory{
			Workspace:    targetWS,
			Organization: targetOrg,
			Cluster:      targetCluster,
			Members:      members,
		})
		if marshalErr != nil {
			writeErr(apierrors.NewInternalError(marshalErr))
			return
		}
		sum := sha256.Sum256(body)
		etag := fmt.Sprintf("W/\"%x\"", sum[:16])
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("ETag", etag)
		w.Header().Set("Vary", "Authorization")
		if ifNoneMatchMatches(r.Header.Values("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}), nil
}

type directoryFilter struct {
	userID       string
	email        string
	rbacIdentity string
}

func parseDirectoryFilter(q url.Values) (directoryFilter, error) {
	var f directoryFilter
	for key, values := range q {
		if len(values) != 1 {
			return directoryFilter{}, apierrors.NewBadRequest("query parameter " + key + " must be specified at most once")
		}
		val := strings.TrimSpace(values[0])
		if utf8.RuneCountInString(val) > maxDirectoryFilterLen {
			return directoryFilter{}, apierrors.NewBadRequest("query parameter " + key + " exceeds maximum length")
		}
		switch key {
		case "userId":
			f.userID = val
		case "email":
			f.email = val
		case "rbacIdentity":
			f.rbacIdentity = val
		default:
			return directoryFilter{}, apierrors.NewBadRequest("unsupported directory query parameter " + key)
		}
	}
	return f, nil
}

func (f directoryFilter) matches(m DirectoryMember) bool {
	if f.userID != "" && m.UserID != f.userID {
		return false
	}
	if f.email != "" && !strings.EqualFold(m.Email, f.email) {
		return false
	}
	if f.rbacIdentity != "" && !strings.EqualFold(m.RBACIdentity, f.rbacIdentity) {
		return false
	}
	return true
}

// invalidateClusterIndex clears the cached clusterName -> Workspace snapshot
// so workspace lifecycle changes on this replica are visible immediately.
func (m *Manager) invalidateClusterIndex() {
	m.clusterIndexMu.Lock()
	m.clusterIndexExpiry = time.Time{}
	m.clusterIndexMu.Unlock()
}

// workspaceByCluster returns the live Ready Workspace backed by clusterName, or
// nil when none exists. It serves lookups from a short-TTL snapshot of live
// Ready workspaces so repeated requests — including sprays of distinct bogus
// cluster IDs — trigger at most one Workspaces().List per TTL window and
// allocate zero memory per unknown cluster ID.
func (m *Manager) workspaceByCluster(ctx context.Context, clusterName string) (*tenancyv1alpha1.Workspace, error) {
	nowFn := m.now
	if nowFn == nil {
		nowFn = time.Now
	}
	ttl := m.clusterCacheTTL

	m.clusterIndexMu.Lock()
	defer m.clusterIndexMu.Unlock()

	now := nowFn()
	if ttl > 0 && now.Before(m.clusterIndexExpiry) {
		if ws := m.clusterIndex[clusterName]; ws != nil {
			return ws.DeepCopy(), nil
		}
		return nil, nil
	}

	list, err := m.client.Workspaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	index := make(map[string]*tenancyv1alpha1.Workspace, len(list.Items))
	for i := range list.Items {
		ws := &list.Items[i]
		if ws.DeletionTimestamp != nil || ws.Status.Phase != tenancyv1alpha1.WorkspacePhaseReady || ws.Status.ClusterName == "" {
			continue
		}
		index[ws.Status.ClusterName] = ws.DeepCopy()
	}
	if ttl > 0 {
		m.clusterIndex = index
		m.clusterIndexExpiry = now.Add(ttl)
	}
	if ws := index[clusterName]; ws != nil {
		return ws.DeepCopy(), nil
	}
	return nil, nil
}

// ifNoneMatchMatches reports whether any If-None-Match header value matches
// current using RFC 9110 weak comparison (supporting "*", weak prefixes, and
// comma-separated lists).
func ifNoneMatchMatches(values []string, current string) bool {
	if current == "" {
		return false
	}
	wantTag := strings.TrimPrefix(strings.TrimSpace(current), "W/")
	for _, raw := range values {
		for _, part := range strings.Split(raw, ",") {
			candidate := strings.TrimSpace(part)
			if candidate == "" {
				continue
			}
			if candidate == "*" {
				return true
			}
			if strings.TrimPrefix(candidate, "W/") == wantTag {
				return true
			}
		}
	}
	return false
}

// invalidateUserIndex clears the cached User metadata snapshot so user
// deletions on this replica are visible immediately.
func (m *Manager) invalidateUserIndex() {
	m.userIndexMu.Lock()
	m.userIndexExpiry = time.Time{}
	m.userIndexMu.Unlock()
}

// cachedUserMetaSnapshot returns immutable snapshots of active User metadata
// and deleting User names. Repeated directory reads trigger at most one
// Users().List per userCacheTTL window.
func (m *Manager) cachedUserMetaSnapshot(ctx context.Context) (map[string]userMeta, map[string]bool, error) {
	nowFn := m.now
	if nowFn == nil {
		nowFn = time.Now
	}
	ttl := m.userCacheTTL

	m.userIndexMu.Lock()
	defer m.userIndexMu.Unlock()

	now := nowFn()
	if ttl > 0 && now.Before(m.userIndexExpiry) {
		return m.userIndex, m.userDeleting, nil
	}

	usersList, err := m.client.Users().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, nil, err
	}
	active := make(map[string]userMeta, len(usersList.Items))
	deleting := make(map[string]bool)
	for i := range usersList.Items {
		u := &usersList.Items[i]
		if u.DeletionTimestamp != nil {
			deleting[u.Name] = true
			continue
		}
		active[u.Name] = metaOf(u)
	}
	if ttl > 0 {
		m.userIndex = active
		m.userDeleting = deleting
		m.userIndexExpiry = now.Add(ttl)
	}
	return active, deleting, nil
}

type memberEntryOptions struct {
	omitOrphans  bool
	useCache     bool
	requireUsers bool
}

// buildMemberEntries enriches sorted role/invite maps with User metadata and
// pending email invitation fallbacks. Both memberships.go and directory.go
// share this helper so user enrichment and invite fallback have one source of
// truth while preserving each endpoint's filtering and error semantics.
func (m *Manager) buildMemberEntries(ctx context.Context, roles, invites map[string]string, opts memberEntryOptions) ([]DirectoryMember, error) {
	var (
		activeUsers   map[string]userMeta
		deletingUsers map[string]bool
	)
	if opts.useCache {
		var err error
		activeUsers, deletingUsers, err = m.cachedUserMetaSnapshot(ctx)
		if err != nil && opts.requireUsers {
			return nil, err
		}
	} else {
		usersList, err := m.client.Users().List(ctx, metav1.ListOptions{})
		if err != nil {
			if opts.requireUsers {
				return nil, err
			}
			activeUsers = map[string]userMeta{}
		} else {
			activeUsers = make(map[string]userMeta, len(usersList.Items))
			deletingUsers = make(map[string]bool)
			for i := range usersList.Items {
				u := &usersList.Items[i]
				if opts.omitOrphans && u.DeletionTimestamp != nil {
					deletingUsers[u.Name] = true
					continue
				}
				activeUsers[u.Name] = metaOf(u)
			}
		}
	}

	names := make([]string, 0, len(roles))
	for name := range roles {
		if opts.omitOrphans && deletingUsers[name] {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	members := make([]DirectoryMember, 0, len(names))
	for _, name := range names {
		meta, ok := activeUsers[name]
		if !ok {
			inviteEmail := invites[name]
			if inviteEmail != "" {
				meta = userMeta{Email: inviteEmail, RBACIdentity: "railgrid:" + inviteEmail}
			} else if opts.omitOrphans {
				// Orphan membership whose User CR is already gone (and not a
				// pending email invitation): omit ghost entries.
				continue
			}
		}
		members = append(members, DirectoryMember{
			UserID:       name,
			Email:        meta.Email,
			DisplayName:  meta.DisplayName,
			Role:         roles[name],
			RBACIdentity: meta.RBACIdentity,
		})
	}
	return members, nil
}

// workspaceDirectoryMembers computes the effective read-only member directory
// of workspace (org, ws): every explicit workspace member plus every
// organization admin (with an explicit workspace membership role taking
// precedence over the implied organization-admin role, matching
// resource.Request.WorkspaceRole).
func (m *Manager) workspaceDirectoryMembers(ctx context.Context, org, ws string, filter directoryFilter) ([]DirectoryMember, error) {
	stored, err := m.storedMemberships(ctx, org, "")
	if err != nil {
		return nil, err
	}
	roles := map[string]string{}
	invites := map[string]string{}
	// First pass: organization admins have effective admin access to every
	// workspace of the organization.
	for _, item := range stored {
		if item.Spec.Workspace == "" && item.Spec.Role == tenancyv1alpha1.MembershipRoleAdmin {
			roles[item.Spec.User] = tenancyv1alpha1.MembershipRoleAdmin
			if email := item.Annotations[tenancyv1alpha1.InviteEmailAnnotation]; email != "" {
				invites[item.Spec.User] = email
			}
		}
	}
	// Second pass: explicit workspace memberships override any implied role.
	for _, item := range stored {
		if item.Spec.Workspace == ws {
			roles[item.Spec.User] = item.Spec.Role
			if email := item.Annotations[tenancyv1alpha1.InviteEmailAnnotation]; email != "" {
				invites[item.Spec.User] = email
			}
		}
	}

	entries, err := m.buildMemberEntries(ctx, roles, invites, memberEntryOptions{
		omitOrphans:  true,
		useCache:     true,
		requireUsers: true,
	})
	if err != nil {
		return nil, err
	}
	members := make([]DirectoryMember, 0, len(entries))
	for _, entry := range entries {
		if filter.matches(entry) {
			members = append(members, entry)
		}
	}
	return members, nil
}
