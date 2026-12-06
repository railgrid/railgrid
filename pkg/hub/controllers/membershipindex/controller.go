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

// Package membershipindex projects Memberships into UserMembershipIndexes.
//
// A UserMembershipIndex is the per-User list of the Organizations and
// Workspaces that User belongs to, which every tenancy request authorizes
// against and the portal's switcher renders. It is derived, never written by
// hand: one row per live Membership of the User, carrying the display names of
// its Organization and Workspace, plus an implied member row for an
// Organization the User reaches only through one of its Workspaces. A
// Membership that is gone, or whose Organization or Workspace is going, has no
// row. The index is owned by its User.
//
// An invitation is a Membership naming a User that does not exist yet
// (tenancyv1alpha1.InviteEmailAnnotation): the projection creates that pending
// User, so a failed membership write never leaves one behind and concurrent
// invitations of one address name one User.
package membershipindex

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/leaderelection"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

const controllerName = "membership-index"

// invitedLabel marks a pending User created for an invitation; the first
// sign-in with its email adopts it and drops the label.
const invitedLabel = "tenants.railgrid.ai/invited"

// Reconciler projects one User's Memberships into its index per reconcile.
// The request name is the User's name.
type Reconciler struct {
	client client.Client
	// reader reads around the cache: an index is written from what is
	// stored, never from a stale copy.
	reader client.Reader
}

// SetupWithManager registers the projection with mgr.
func SetupWithManager(mgr manager.Manager) error {
	r := &Reconciler{client: mgr.GetClient(), reader: mgr.GetAPIReader()}
	klog.Info("Registering membership-index projection")
	return builder.ControllerManagedBy(mgr).
		Named(controllerName).
		For(&tenancyv1alpha1.UserMembershipIndex{}).
		Watches(&tenancyv1alpha1.User{}, handler.EnqueueRequestsFromMapFunc(mapUser)).
		Watches(&tenancyv1alpha1.Membership{}, handler.EnqueueRequestsFromMapFunc(mapMembershipToUser)).
		Watches(&tenancyv1alpha1.Organization{}, handler.EnqueueRequestsFromMapFunc(r.mapToMembers(tenancyv1alpha1.MembershipOrganizationLabel))).
		Watches(&tenancyv1alpha1.Workspace{}, handler.EnqueueRequestsFromMapFunc(r.mapToMembers(tenancyv1alpha1.MembershipWorkspaceLabel))).
		Complete(r)
}

// NewManager constructs a controller-runtime manager bound to the
// root:railgrid:system:tenants workspace config (Bootstrapper.UsersConfig).
func NewManager(cfg *rest.Config, scheme *runtime.Scheme) (manager.Manager, error) {
	return manager.New(cfg, manager.Options{
		Controller: leaderelection.ControllerOptions(),
		Scheme:     scheme,
		Metrics: server.Options{
			// Hub serves its own /metrics; disable controller-runtime's.
			BindAddress: "0",
		},
		HealthProbeBindAddress: "0",
	})
}

func (r *Reconciler) read() client.Reader {
	if r.reader != nil {
		return r.reader
	}
	return r.client
}

// Reconcile brings the index of one User to its Memberships.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	name := req.Name
	var memberships tenancyv1alpha1.MembershipList
	if err := r.read().List(ctx, &memberships, client.MatchingLabels{tenancyv1alpha1.MembershipUserLabel: name}); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing memberships: %w", err)
	}
	var user tenancyv1alpha1.User
	if err := r.read().Get(ctx, req.NamespacedName, &user); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, r.resolveInvitations(ctx, name, memberships.Items)
	}
	if user.DeletionTimestamp != nil {
		// The User's finalizer removes the index.
		return ctrl.Result{}, nil
	}
	if merged, err := r.mergePendingUser(ctx, &user, memberships.Items); merged || err != nil {
		return ctrl.Result{}, err
	}

	entries, err := r.entries(ctx, memberships.Items)
	if err != nil {
		return ctrl.Result{}, err
	}

	var index tenancyv1alpha1.UserMembershipIndex
	err = r.read().Get(ctx, req.NamespacedName, &index)
	switch {
	case apierrors.IsNotFound(err):
		index = tenancyv1alpha1.UserMembershipIndex{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: entries}}
		if err := controllerutil.SetOwnerReference(&user, &index, r.client.Scheme()); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.client.Create(ctx, &index); err != nil {
			return ctrl.Result{}, fmt.Errorf("creating the index: %w", err)
		}
	case err != nil:
		return ctrl.Result{}, err
	case !ownedBy(&index, &user):
		// An earlier User's of the same name: removed, and made anew when its
		// deletion comes back through the watch.
		if err := r.client.Delete(ctx, &index, client.Preconditions{UID: &index.UID}); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	default:
		if !reflect.DeepEqual(normalize(index.Spec.Entries), normalize(entries)) {
			index.Spec.Entries = entries
			if err := r.client.Update(ctx, &index); err != nil {
				return ctrl.Result{}, fmt.Errorf("updating the index: %w", err)
			}
		}
	}
	if count := int32(len(index.Spec.Entries)); index.Status.EntryCount != count {
		index.Status.EntryCount = count
		if err := r.client.Status().Update(ctx, &index); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

// entries are the rows the Memberships justify, in a stable order.
func (r *Reconciler) entries(ctx context.Context, memberships []tenancyv1alpha1.Membership) ([]tenancyv1alpha1.MembershipIndexEntry, error) {
	orgs := map[string]*tenancyv1alpha1.Organization{}
	org := func(name string) (*tenancyv1alpha1.Organization, error) {
		if o, ok := orgs[name]; ok {
			return o, nil
		}
		var o tenancyv1alpha1.Organization
		if err := r.read().Get(ctx, types.NamespacedName{Name: name}, &o); err != nil {
			if apierrors.IsNotFound(err) {
				orgs[name] = nil
				return nil, nil
			}
			return nil, err
		}
		if o.DeletionTimestamp != nil {
			orgs[name] = nil
			return nil, nil
		}
		orgs[name] = &o
		return &o, nil
	}
	orgRow := func(o *tenancyv1alpha1.Organization, role string) tenancyv1alpha1.MembershipIndexEntry {
		return tenancyv1alpha1.MembershipIndexEntry{
			OrgUUID:        o.Name,
			OrgDisplayName: o.Spec.DisplayName,
			OrgCreatedAt:   o.CreationTimestamp,
			OrgFirstAdmin:  creatorName(o),
			Role:           role,
			Personal:       o.Spec.Personal,
		}
	}

	var out []tenancyv1alpha1.MembershipIndexEntry
	hasOrgRow := map[string]bool{}
	implied := map[string]bool{}
	for i := range memberships {
		m := &memberships[i]
		if m.DeletionTimestamp != nil || m.Spec.Organization == "" {
			continue
		}
		o, err := org(m.Spec.Organization)
		if err != nil {
			return nil, err
		}
		if o == nil {
			continue
		}
		if m.Spec.Workspace == "" {
			if !hasOrgRow[o.Name] {
				hasOrgRow[o.Name] = true
				out = append(out, orgRow(o, m.Spec.Role))
			}
			continue
		}
		var ws tenancyv1alpha1.Workspace
		if err := r.read().Get(ctx, types.NamespacedName{Name: m.Spec.Workspace}, &ws); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		if ws.DeletionTimestamp != nil || ws.Spec.Organization != o.Name {
			continue
		}
		row := orgRow(o, m.Spec.Role)
		row.WorkspaceUUID = ws.Name
		row.WorkspaceDisplayName = ws.Spec.DisplayName
		out = append(out, row)
		implied[o.Name] = true
	}
	// A member of one of an Organization's workspaces is a member of the
	// Organization, so that it, and the workspace, show up for them.
	for name := range implied {
		if !hasOrgRow[name] {
			out = append(out, orgRow(orgs[name], tenancyv1alpha1.MembershipRoleMember))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].OrgUUID != out[j].OrgUUID {
			return out[i].OrgUUID < out[j].OrgUUID
		}
		return out[i].WorkspaceUUID < out[j].WorkspaceUUID
	})
	return out, nil
}

// normalize drops what a round trip through the API server changes
// (sub-second time), so a stored index compares equal to the one computed.
func normalize(entries []tenancyv1alpha1.MembershipIndexEntry) []tenancyv1alpha1.MembershipIndexEntry {
	out := make([]tenancyv1alpha1.MembershipIndexEntry, len(entries))
	for i, e := range entries {
		e.OrgCreatedAt = metav1.NewTime(e.OrgCreatedAt.Rfc3339Copy().UTC())
		out[i] = e
	}
	return out
}

// invitedEmail is the address a live invitation among memberships invites
// under the pending User name, or "".
func invitedEmail(name string, memberships []tenancyv1alpha1.Membership) string {
	for i := range memberships {
		m := &memberships[i]
		email := strings.ToLower(strings.TrimSpace(m.Annotations[tenancyv1alpha1.InviteEmailAnnotation]))
		if m.DeletionTimestamp == nil && strings.Contains(email, "@") && tenancyv1alpha1.InvitedUserName(email) == name {
			return email
		}
	}
	return ""
}

// accountFor returns the live User other than except that already holds
// email, as its address or as its kcp identity, or nil.
func (r *Reconciler) accountFor(ctx context.Context, email, except string) (*tenancyv1alpha1.User, error) {
	var users tenancyv1alpha1.UserList
	if err := r.read().List(ctx, &users); err != nil {
		return nil, fmt.Errorf("listing users: %w", err)
	}
	for i := range users.Items {
		u := &users.Items[i]
		if u.Name == except || u.DeletionTimestamp != nil {
			continue
		}
		if strings.EqualFold(u.Spec.Email, email) || strings.EqualFold(u.Spec.RBACIdentity, "railgrid:"+email) {
			return u, nil
		}
	}
	return nil, nil
}

// resolveInvitations settles the invitations naming the pending User name.
// When someone already has an account under the invited address (they signed
// in before the invitation was settled), the invitations become theirs:
// there must never be a second account with their identity, which would
// make every one of their requests ambiguous. Otherwise the pending User is
// created, for the first sign-in with the address to adopt.
func (r *Reconciler) resolveInvitations(ctx context.Context, name string, memberships []tenancyv1alpha1.Membership) error {
	email := invitedEmail(name, memberships)
	if email == "" {
		return nil
	}
	account, err := r.accountFor(ctx, email, name)
	if err != nil {
		return err
	}
	if account != nil {
		return r.moveInvitations(ctx, memberships, account.Name)
	}
	at := strings.Index(email, "@")
	pending := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			// Awaiting first sign-in. Deliberately not the subject label:
			// only the identity provider's callback may bind an identity to
			// this account.
			Labels: map[string]string{invitedLabel: "true"},
		},
		Spec: tenancyv1alpha1.UserSpec{
			Email:        email,
			Name:         email[:at],
			RBACIdentity: "railgrid:" + email,
		},
	}
	identity.SetRBACIdentityLabel(pending)
	if err := r.client.Create(ctx, pending); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating the invited user: %w", err)
	}
	klog.FromContext(ctx).Info("Created the account an invitation names", "user", name)
	return nil
}

// mergePendingUser hands a pending User's memberships to the account that
// holds its address, and removes the pending User, when one appeared beside
// it (a sign-in that did not adopt it). It reports whether it did.
func (r *Reconciler) mergePendingUser(ctx context.Context, user *tenancyv1alpha1.User, memberships []tenancyv1alpha1.Membership) (bool, error) {
	if user.Labels[invitedLabel] != "true" || identity.HasOIDCIdentity(user) || user.Spec.Email == "" {
		return false, nil
	}
	account, err := r.accountFor(ctx, user.Spec.Email, user.Name)
	if err != nil || account == nil {
		return false, err
	}
	if err := r.moveInvitations(ctx, memberships, account.Name); err != nil {
		return false, err
	}
	if err := r.client.Delete(ctx, user, client.Preconditions{UID: &user.UID}); client.IgnoreNotFound(err) != nil {
		return false, fmt.Errorf("removing the pending user %s: %w", user.Name, err)
	}
	klog.FromContext(ctx).Info("Handed a pending user's memberships to the account holding its address", "pending", user.Name, "user", account.Name)
	return true, nil
}

// moveInvitations writes each live membership again for the User to, same
// scope, role and owner, and removes the original. A membership to already
// holds keeps its role.
func (r *Reconciler) moveInvitations(ctx context.Context, memberships []tenancyv1alpha1.Membership, to string) error {
	for i := range memberships {
		m := &memberships[i]
		if m.DeletionTimestamp != nil {
			continue
		}
		moved := &tenancyv1alpha1.Membership{
			ObjectMeta: metav1.ObjectMeta{
				Name:            tenancyv1alpha1.MembershipName(m.Spec.Organization, m.Spec.Workspace, to),
				Labels:          tenancyv1alpha1.MembershipLabels(m.Spec.Organization, m.Spec.Workspace, to),
				OwnerReferences: m.OwnerReferences,
			},
			Spec: m.Spec,
		}
		moved.Spec.User = to
		if err := r.client.Create(ctx, moved); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("moving membership %s to %s: %w", m.Name, to, err)
		}
		if err := r.client.Delete(ctx, m, client.Preconditions{UID: &m.UID}); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("removing membership %s: %w", m.Name, err)
		}
	}
	return nil
}

// mapUser maps a User to its own index and to the pending User its address
// would have been invited under, which an account appearing for that address
// settles.
func mapUser(_ context.Context, obj client.Object) []reconcile.Request {
	out := []reconcile.Request{{NamespacedName: types.NamespacedName{Name: obj.GetName()}}}
	if u, ok := obj.(*tenancyv1alpha1.User); ok && u.Spec.Email != "" {
		if invited := tenancyv1alpha1.InvitedUserName(u.Spec.Email); invited != u.Name {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: invited}})
		}
	}
	return out
}

func mapMembershipToUser(_ context.Context, obj client.Object) []reconcile.Request {
	m, ok := obj.(*tenancyv1alpha1.Membership)
	if !ok || m.Spec.User == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: m.Spec.User}}}
}

// mapToMembers maps an Organization or Workspace, whose display name or
// deletion its members' rows show, to the Users of the Memberships carrying
// its name in label.
func (r *Reconciler) mapToMembers(label string) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		var memberships tenancyv1alpha1.MembershipList
		if err := r.client.List(ctx, &memberships, client.MatchingLabels{label: obj.GetName()}); err != nil {
			klog.FromContext(ctx).Error(err, "Listing memberships", label, obj.GetName())
			return nil
		}
		seen := map[string]bool{}
		var out []reconcile.Request
		for i := range memberships.Items {
			if user := memberships.Items[i].Spec.User; user != "" && !seen[user] {
				seen[user] = true
				out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: user}})
			}
		}
		return out
	}
}

func creatorName(org *tenancyv1alpha1.Organization) string {
	if org.Spec.Personal && org.Labels[tenancyv1alpha1.OrganizationPersonalOwnerLabel] != "" {
		return org.Labels[tenancyv1alpha1.OrganizationPersonalOwnerLabel]
	}
	return org.Labels[tenancyv1alpha1.OrganizationCreatorLabel]
}

func ownedBy(obj, owner metav1.Object) bool {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.UID == owner.GetUID() {
			return true
		}
	}
	return false
}
