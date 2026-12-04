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
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/ratelimit"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

var usersResource = tenancyv1alpha1.Resource("users")

const (
	// SelfName addresses the caller's own User without knowing its name.
	SelfName = "me"

	// UserSearchField is the field selector that searches for people to add
	// as members: users?fieldSelector=search=<prefix>.
	UserSearchField = "search"

	// UserSearchMinQuery is the shortest search accepted. Anything shorter
	// would let a caller page through the user directory a letter at a time.
	UserSearchMinQuery = 5
	userSearchMaxQuery = 254
	// UserSearchMaxResults caps one search.
	UserSearchMaxResults = 5
	// A caller gets userSearchBurst searches, refilled one per
	// userSearchRefill.
	userSearchBurst  = 10
	userSearchRefill = 6 * time.Second

	staticMemberIDPrefix = "railgrid:static:"
)

func newUserSearchLimiter() *ratelimit.IPRateLimiter {
	return ratelimit.NewIPRateLimiter(userSearchRefill, userSearchBurst)
}

// users serves the caller's own account and a narrow search for people to
// add as members. They are addressed without a scope:
//
//	get     your own User, by name or as "me"
//	list    only with fieldSelector search=<prefix>: up to a few users whose
//	        email or name starts with it. Rate-limited per caller
//	delete  your own account, with everything that is only yours
//
// What is served is a projection: the fields other members may see, never the
// identity-provider links or quota on the stored User.
func (m *Manager) users() *resource.Storage {
	return m.newStorage(usersResource, "user",
		func() runtime.Object { return &tenancyv1alpha1.User{} },
		func() runtime.Object { return &tenancyv1alpha1.UserList{} },
		[]resource.Column{
			{Name: "Email", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.User).Spec.Email }},
			{Name: "Display Name", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.User).Spec.Name }},
			{Name: "Identity", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.User).Spec.RBACIdentity }},
		},
		resource.Operations{
			List:   m.searchUsers,
			Get:    m.getUser,
			Delete: m.deleteUser,
		})
}

// servedUser is what anyone but the platform sees of a User.
func servedUser(u *tenancyv1alpha1.User, self bool) *tenancyv1alpha1.User {
	out := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: u.Name},
		Spec:       tenancyv1alpha1.UserSpec{Email: u.Spec.Email, Name: u.Spec.Name, RBACIdentity: u.Spec.RBACIdentity},
	}
	if self {
		out.UID, out.ResourceVersion, out.CreationTimestamp = u.UID, u.ResourceVersion, u.CreationTimestamp
		out.Spec.DefaultCluster = u.Spec.DefaultCluster
		out.Status.PersonalOrg, out.Status.DefaultWorkspace = u.Status.PersonalOrg, u.Status.DefaultWorkspace
	}
	return out
}

func isSelf(r *resource.Request, name string) bool {
	return name == SelfName || name == r.User
}

func (m *Manager) getUser(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
	if err := req.RequireNoScope(usersResource); err != nil {
		return nil, err
	}
	if !isSelf(req, name) {
		return nil, resource.Forbidden(usersResource, name, "you may only read your own account")
	}
	u, err := m.client.Users().Get(ctx, req.User, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return servedUser(u, true), nil
}

// staticSearchHash returns the hash part of a search for a static-token
// identity ("railgrid:static:<hash>" or "static:<hash>").
func staticSearchHash(q string) (string, bool) {
	return strings.CutPrefix(strings.TrimPrefix(q, "railgrid:"), "static:")
}

func (m *Manager) searchUsers(ctx context.Context, req *resource.Request, options *metainternalversion.ListOptions) (runtime.Object, error) {
	if err := req.RequireNoScope(usersResource); err != nil {
		return nil, err
	}
	var query string
	var searching bool
	if options != nil && options.FieldSelector != nil {
		query, searching = options.FieldSelector.RequiresExactMatch(UserSearchField)
	}
	if !searching {
		return nil, apierrors.NewBadRequest("users are listed by searching: add fieldSelector=" + UserSearchField + "=<start of an email or name>")
	}
	if !m.userSearch.Allow(req.User) {
		return nil, apierrors.NewTooManyRequests("too many user searches; wait a few seconds", int(userSearchRefill/time.Second))
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if n := utf8.RuneCountInString(q); n < UserSearchMinQuery || n > userSearchMaxQuery {
		return nil, apierrors.NewBadRequest("search must be " + strconv.Itoa(UserSearchMinQuery) + " to " + strconv.Itoa(userSearchMaxQuery) + " characters")
	}
	list, err := m.client.Users().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	// A static-token user has no email or chosen name, only its identity, so
	// it is found by that and only by enough of its hash.
	staticHash, staticQuery := staticSearchHash(q)
	staticQuery = staticQuery && utf8.RuneCountInString(staticHash) >= UserSearchMinQuery

	matches := make([]*tenancyv1alpha1.User, 0, UserSearchMaxResults)
	for i := range list.Items {
		u := &list.Items[i]
		if u.Name == req.User {
			continue
		}
		var match bool
		if u.Spec.Email == "" {
			match = staticQuery && strings.HasPrefix(strings.ToLower(u.Spec.RBACIdentity), staticMemberIDPrefix+staticHash)
		} else {
			match = strings.HasPrefix(strings.ToLower(u.Spec.Email), q) || strings.HasPrefix(strings.ToLower(u.Spec.Name), q)
		}
		if match {
			matches = append(matches, u)
		}
	}
	sort.Slice(matches, func(i, j int) bool { return memberID(matches[i]) < memberID(matches[j]) })
	if len(matches) > UserSearchMaxResults {
		matches = matches[:UserSearchMaxResults]
	}
	out := &tenancyv1alpha1.UserList{Items: make([]tenancyv1alpha1.User, 0, len(matches))}
	for _, u := range matches {
		out.Items = append(out.Items, *servedUser(u, false))
	}
	return out, nil
}

// memberID is how a user is identified to other people: their email, or
// their kcp identity when they have none.
func memberID(u *tenancyv1alpha1.User) string {
	if u.Spec.Email != "" {
		return strings.ToLower(u.Spec.Email)
	}
	return strings.ToLower(u.Spec.RBACIdentity)
}

// deleteUser deletes the caller's account. It is final and immediate: their
// memberships elsewhere, their personal Organization, their membership index
// and the User are removed in this request. Refused while the caller still
// administers a shared Organization, which would otherwise be left without
// them.
//
// Every step is repeatable and the User goes last, so a delete that died
// halfway is finished by asking again.
func (m *Manager) deleteUser(ctx context.Context, req *resource.Request, name string) error {
	if err := req.RequireNoScope(usersResource); err != nil {
		return err
	}
	if !isSelf(req, name) {
		return resource.Forbidden(usersResource, name, "you may only delete your own account")
	}
	for _, e := range req.Rows {
		if e.WorkspaceUUID == "" && !e.Personal && e.Role == tenancyv1alpha1.MembershipRoleAdmin {
			return apierrors.NewConflict(usersResource, req.User,
				fmt.Errorf("you administer organization %q; hand it over or delete it first", e.OrgDisplayName))
		}
	}
	user, err := m.client.Users().Get(ctx, req.User, metav1.GetOptions{})
	if err != nil {
		return err
	}
	personal := user.Status.PersonalOrg

	// Leave every other organization: the Membership, and the role bindings
	// in its workspaces. Those are keyed by identity, so one left behind
	// would let the same person back in after signing up again.
	left := map[string]bool{personal: true}
	for _, e := range req.Rows {
		if left[e.OrgUUID] {
			continue
		}
		left[e.OrgUUID] = true
		if err := m.bootstrapper.DeleteOrgMembership(ctx, e.OrgUUID, user.Name); err != nil {
			return err
		}
		if user.Spec.RBACIdentity == "" {
			continue
		}
		workspaces, err := m.bootstrapper.ListChildWorkspaces(ctx, e.OrgUUID)
		if err != nil {
			return err
		}
		for _, ws := range workspaces {
			if err := m.bootstrapper.RevokeChildWorkspaceAdmin(ctx, e.OrgUUID, ws, user.Spec.RBACIdentity); err != nil {
				return err
			}
		}
	}
	if personal != "" {
		if err := m.removeOrganization(ctx, personal, user.Name); err != nil {
			return err
		}
	}
	if err := m.client.UserMembershipIndices().Delete(ctx, user.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if err := m.client.Users().Delete(ctx, user.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}
