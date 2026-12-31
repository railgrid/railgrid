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
	"strconv"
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
	defaultCacheRPCTimeout = 15 * time.Second
)

// DirectoryMember is the read-only projection of one workspace member.
type DirectoryMember struct {
	UserID       string `json:"userId"`
	Email        string `json:"email,omitempty"`
	DisplayName  string `json:"displayName,omitempty"`
	Role         string `json:"role"`
	RBACIdentity string `json:"rbacIdentity,omitempty"`
	// Invited marks a pending email invitation awaiting first SSO sign-in.
	// Excluded from the public workspace directory JSON wire format.
	Invited bool `json:"-"`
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
// Never blocks on an in-flight Workspaces().List RPC.
func (m *Manager) invalidateClusterIndex() {
	m.clusterIndexMu.Lock()
	m.clusterIndexGen++
	m.clusterIndexExpiry = time.Time{}
	m.clusterIndex = nil
	m.clusterIndexMu.Unlock()
}

// workspaceByCluster returns the live Ready Workspace backed by clusterName, or
// nil when none exists. It serves lookups from a short-TTL snapshot of live
// Ready workspaces using singleflight (never holding the mutex across RPCs) so
// repeated requests — including sprays of distinct bogus cluster IDs — trigger
// at most one Workspaces().List per TTL window and allocate zero memory per
// unknown cluster ID.
func (m *Manager) workspaceByCluster(ctx context.Context, clusterName string) (*tenancyv1alpha1.Workspace, error) {
	nowFn := m.now
	if nowFn == nil {
		nowFn = time.Now
	}
	ttl := m.clusterCacheTTL

	if ttl <= 0 {
		list, err := m.client.Workspaces().List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		for i := range list.Items {
			ws := &list.Items[i]
			if ws.DeletionTimestamp != nil || ws.Status.Phase != tenancyv1alpha1.WorkspacePhaseReady || ws.Status.ClusterName == "" {
				continue
			}
			if ws.Status.ClusterName == clusterName {
				return ws.DeepCopy(), nil
			}
		}
		return nil, nil
	}

	m.clusterIndexMu.Lock()
	now := nowFn()
	if now.Before(m.clusterIndexExpiry) && m.clusterIndex != nil {
		ws := m.clusterIndex[clusterName]
		m.clusterIndexMu.Unlock()
		if ws != nil {
			return ws.DeepCopy(), nil
		}
		return nil, nil
	}
	gen := m.clusterIndexGen
	m.clusterIndexMu.Unlock()

	ch := m.clusterIndexSF.DoChan(strconv.FormatUint(gen, 10), func() (any, error) {
		m.clusterIndexMu.Lock()
		reqNow := nowFn()
		if reqNow.Before(m.clusterIndexExpiry) && m.clusterIndex != nil {
			snap := m.clusterIndex
			m.clusterIndexMu.Unlock()
			return snap, nil
		}
		m.clusterIndexMu.Unlock()

		listCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultCacheRPCTimeout)
		defer cancel()
		list, err := m.client.Workspaces().List(listCtx, metav1.ListOptions{})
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
		m.clusterIndexMu.Lock()
		if m.clusterIndexGen == gen {
			m.clusterIndex = index
			m.clusterIndexExpiry = reqNow.Add(ttl)
		}
		m.clusterIndexMu.Unlock()
		return index, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		index := res.Val.(map[string]*tenancyv1alpha1.Workspace)
		if ws := index[clusterName]; ws != nil {
			return ws.DeepCopy(), nil
		}
		return nil, nil
	}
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
// deletions on this replica are visible immediately. Never blocks on an
// in-flight Users().List RPC.
func (m *Manager) invalidateUserIndex() {
	m.userIndexMu.Lock()
	m.userIndexGen++
	m.userSnapshot = nil
	m.userIndexMu.Unlock()
}

// resolveCachedUser resolves name against the snapshot's immutable maps, its
// lazy miss overlay, and finally a singleflight-coalesced live Users().Get on
// miss so newly created users appear immediately while genuine orphans are
// negative-cached for the snapshot's TTL window.
func (s *userMetaSnapshot) resolveCachedUser(ctx context.Context, getUser func(context.Context, string) (*tenancyv1alpha1.User, error), name string) (userMeta, bool, error) {
	if meta, ok := s.active[name]; ok {
		return meta, true, nil
	}
	if s.deleting[name] {
		return userMeta{}, false, nil
	}

	s.extraMu.RLock()
	if meta, ok := s.extraActive[name]; ok {
		s.extraMu.RUnlock()
		return meta, true, nil
	}
	if s.extraDeleting[name] || s.extraMissing[name] {
		s.extraMu.RUnlock()
		return userMeta{}, false, nil
	}
	s.extraMu.RUnlock()

	type resolvedUser struct {
		meta   userMeta
		active bool
	}
	ch := s.extraSF.DoChan(name, func() (any, error) {
		s.extraMu.RLock()
		if meta, ok := s.extraActive[name]; ok {
			s.extraMu.RUnlock()
			return resolvedUser{meta: meta, active: true}, nil
		}
		if s.extraDeleting[name] || s.extraMissing[name] {
			s.extraMu.RUnlock()
			return resolvedUser{}, nil
		}
		s.extraMu.RUnlock()

		getCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultCacheRPCTimeout)
		defer cancel()
		u, err := getUser(getCtx, name)
		if err != nil {
			if apierrors.IsNotFound(err) {
				s.extraMu.Lock()
				if s.extraMissing == nil {
					s.extraMissing = map[string]bool{}
				}
				s.extraMissing[name] = true
				s.extraMu.Unlock()
				return resolvedUser{}, nil
			}
			return nil, err
		}
		if u.DeletionTimestamp != nil {
			s.extraMu.Lock()
			if s.extraDeleting == nil {
				s.extraDeleting = map[string]bool{}
			}
			s.extraDeleting[name] = true
			s.extraMu.Unlock()
			return resolvedUser{}, nil
		}
		meta := metaOf(u)
		s.extraMu.Lock()
		if s.extraActive == nil {
			s.extraActive = map[string]userMeta{}
		}
		s.extraActive[name] = meta
		s.extraMu.Unlock()
		return resolvedUser{meta: meta, active: true}, nil
	})

	select {
	case <-ctx.Done():
		return userMeta{}, false, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return userMeta{}, false, res.Err
		}
		got := res.Val.(resolvedUser)
		return got.meta, got.active, nil
	}
}

// cachedUserMetaSnapshot returns a short-TTL snapshot of active User metadata
// and deleting User names using generation-keyed singleflight (never holding
// the mutex across RPCs). Repeated directory reads trigger at most one
// Users().List per userCacheTTL window, while individual misses fall back to
// coalesced Users().Get calls via resolveCachedUser.
func (m *Manager) cachedUserMetaSnapshot(ctx context.Context) (*userMetaSnapshot, error) {
	nowFn := m.now
	if nowFn == nil {
		nowFn = time.Now
	}
	ttl := m.userCacheTTL

	if ttl <= 0 {
		usersList, err := m.client.Users().List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		return newUserMetaSnapshot(usersList, time.Time{}, false), nil
	}

	m.userIndexMu.Lock()
	now := nowFn()
	if m.userSnapshot != nil && now.Before(m.userSnapshot.expiry) {
		snap := m.userSnapshot
		m.userIndexMu.Unlock()
		return snap, nil
	}
	gen := m.userIndexGen
	m.userIndexMu.Unlock()

	ch := m.userIndexSF.DoChan(strconv.FormatUint(gen, 10), func() (any, error) {
		m.userIndexMu.Lock()
		reqNow := nowFn()
		if m.userSnapshot != nil && reqNow.Before(m.userSnapshot.expiry) {
			snap := m.userSnapshot
			m.userIndexMu.Unlock()
			return snap, nil
		}
		m.userIndexMu.Unlock()

		listCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultCacheRPCTimeout)
		defer cancel()
		usersList, err := m.client.Users().List(listCtx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		snap := newUserMetaSnapshot(usersList, reqNow.Add(ttl), true)
		m.userIndexMu.Lock()
		if m.userIndexGen == gen {
			m.userSnapshot = snap
		}
		m.userIndexMu.Unlock()
		return snap, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*userMetaSnapshot), nil
	}
}

func newUserMetaSnapshot(usersList *tenancyv1alpha1.UserList, expiry time.Time, fromCache bool) *userMetaSnapshot {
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
	return &userMetaSnapshot{
		fromCache: fromCache,
		active:    active,
		deleting:  deleting,
		expiry:    expiry,
	}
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
		snap          *userMetaSnapshot
		activeUsers   map[string]userMeta
		deletingUsers map[string]bool
	)
	if opts.useCache {
		var err error
		snap, err = m.cachedUserMetaSnapshot(ctx)
		if err != nil {
			if opts.requireUsers {
				return nil, err
			}
			activeUsers = map[string]userMeta{}
		} else {
			activeUsers = snap.active
			deletingUsers = snap.deleting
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
				meta = userMeta{Email: inviteEmail, RBACIdentity: "railgrid:" + inviteEmail, Invited: true}
			} else if opts.useCache && snap != nil && snap.fromCache {
				resolved, active, getErr := snap.resolveCachedUser(ctx, func(ctx context.Context, userName string) (*tenancyv1alpha1.User, error) {
					return m.client.Users().Get(ctx, userName, metav1.GetOptions{})
				}, name)
				if getErr != nil {
					if opts.requireUsers {
						return nil, getErr
					}
					if opts.omitOrphans {
						continue
					}
				} else if active {
					meta = resolved
				} else if opts.omitOrphans {
					// Confirmed missing (orphan) or deleting User CR: omit.
					continue
				}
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
			Invited:      meta.Invited,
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
