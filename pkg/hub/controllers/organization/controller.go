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

// Package organization reconciles the tenancy objects of
// root:railgrid:system:tenants into kcp: Users, Organizations and Workspaces.
//
//   - The User reconciler gives every User its personal Organization (owned by
//     the User) and, on deletion, removes what the User held elsewhere: its
//     kcp role bindings, its Memberships, its personal Organization and its
//     UserMembershipIndex.
//   - The Organization reconciler keeps the Organization's kcp workspace, runs
//     a new Organization's one-time bootstrap (its creator's admin Membership
//     and its first Workspace), and on deletion removes the kcp workspace and
//     everything inside it.
//   - The Workspace reconciler keeps a Workspace's kcp workspace and projects
//     the Memberships into the per-user role bindings there: the members of
//     the workspace and the admins of its Organization are bound, nobody else.
//
// Every side effect outside system:tenants is guarded by a finalizer added
// before it is made; everything inside is owned by what it belongs to.
package organization

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/hub/leaderelection"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
)

const (
	controllerName = "organization-bootstrap"

	// orgWorkspaceParent is the kcp path beneath which every Organization
	// workspace will live. Combined with metadata.name gives the canonical
	// status.workspacePath value.
	orgWorkspaceParent = "root:railgrid:tenants"

	// deletePoll is how often an object being deleted looks whether kcp has
	// removed its workspace: the workspace lives in another logical cluster
	// than the object, where these controllers have no watch.
	deletePoll = 2 * time.Second
	// provisionPoll is, likewise, how often an object whose kcp workspace is
	// being made looks whether kcp has it Ready.
	provisionPoll = 2 * time.Second

	// workers is how many objects each controller reconciles at once: one
	// slow kcp call must not hold up every tenant.
	workers = 4
)

// WorkspaceProvisioner is the slice of the kcp Bootstrapper these controllers
// need: the Organization and Workspace kcp workspaces, an add-on workspace's
// Addon, and the per-user role bindings in a workspace. An interface so unit
// tests can use a fake without standing up kcp.
//
// Implemented by *pkg/hub/kcp.Bootstrapper.
type WorkspaceProvisioner interface {
	// EnsureOrgWorkspace materializes the kcp Workspace at
	// root:railgrid:tenants:{orgUUID} and reports whether it is Ready yet.
	EnsureOrgWorkspace(ctx context.Context, orgUUID string) (ready bool, err error)
	// DeleteOrgWorkspace deletes it, with everything inside, and reports
	// whether kcp no longer has it.
	DeleteOrgWorkspace(ctx context.Context, orgUUID string) (gone bool, err error)

	// EnsureChildWorkspace materializes the kcp Workspace of the workspace
	// wsUUID of an organization (an add-on workspace when the name is one)
	// and reports whether it is Ready yet.
	EnsureChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (ready bool, err error)
	// EnsureHubBinding binds the hub's own export in the workspace, through
	// which the hub keeps its roles, seeds and Tokens.
	EnsureHubBinding(ctx context.Context, orgUUID, wsUUID string) error
	// GetChildWorkspace reads it; a missing one is NotFound.
	GetChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (*kcp.ChildWorkspace, error)
	// SetWorkspaceDisplayName stamps the display name on it.
	SetWorkspaceDisplayName(ctx context.Context, orgUUID, wsUUID, displayName string) error
	// DeleteChildWorkspace deletes it and reports whether kcp no longer has
	// it.
	DeleteChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (gone bool, err error)
	// EnsureAddon creates the Addon of an add-on workspace.
	EnsureAddon(ctx context.Context, orgUUID, name, displayName string) error

	// EnsureAddonServerToken creates the server identity of an add-on
	// workspace there and returns its token.
	EnsureAddonServerToken(ctx context.Context, orgUUID, addon string) (string, error)
	// WriteAddonServerKubeconfig stores the server's kubeconfig in the
	// add-on workspace.
	WriteAddonServerKubeconfig(ctx context.Context, orgUUID, addon string, kubeconfig []byte) error
	// CopyAddonServerKubeconfig writes it into the team workspace wsUUID,
	// and RemoveAddonServerKubeconfig deletes it from there.
	CopyAddonServerKubeconfig(ctx context.Context, orgUUID, wsUUID, addon string, kubeconfig []byte) error
	RemoveAddonServerKubeconfig(ctx context.Context, orgUUID, wsUUID, addon string) error

	// SyncChildWorkspaceAdmins brings the per-user role bindings in a
	// workspace to exactly rbacIdentities.
	SyncChildWorkspaceAdmins(ctx context.Context, orgUUID, wsUUID string, rbacIdentities []string) error
	// RevokeChildWorkspaceAdmin removes one identity's binding there.
	RevokeChildWorkspaceAdmin(ctx context.Context, orgUUID, wsUUID, rbacIdentity string) error
	// SyncChildWorkspaceOwners brings the admin-only role binding of a team
	// workspace (kcp.WorkspaceAdminRoleName) to exactly rbacIdentities.
	SyncChildWorkspaceOwners(ctx context.Context, orgUUID, wsUUID string, rbacIdentities []string) error
}

// Reconciler requests personal organizations, maintains User references and
// removes what a deleted User held. The Organization and Workspace
// controllers embed its shared clients and helpers.
type Reconciler struct {
	client      client.Client
	apiReader   client.Reader
	provisioner WorkspaceProvisioner
	// kubeconfig is what the kubeconfig of an add-on's server is written
	// from.
	kubeconfig kubeconfig.Options
}

// Options configures the controllers.
type Options struct {
	// Kubeconfig is what the kubeconfig of an add-on's server is written
	// from: kcp's public address, and whether it is verified.
	Kubeconfig kubeconfig.Options
}

// Index names on the manager's cache.
const (
	organizationCreatorIndex = "organization.creator"
)

// SetupWithManager registers the User, Organization and Workspace controllers.
func SetupWithManager(mgr manager.Manager, provisioner WorkspaceProvisioner, opts Options) error {
	r := &Reconciler{
		client:      mgr.GetClient(),
		apiReader:   mgr.GetAPIReader(),
		provisioner: provisioner,
		kubeconfig:  opts.Kubeconfig,
	}
	klog.Info("Registering organization controllers")
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &tenancyv1alpha1.Organization{}, organizationCreatorIndex, organizationCreator); err != nil {
		return fmt.Errorf("indexing initial workspace creators: %w", err)
	}
	options := controller.Options{MaxConcurrentReconciles: workers}
	if err := builder.ControllerManagedBy(mgr).
		Named(controllerName).
		WithOptions(options).
		For(&tenancyv1alpha1.User{}).
		Watches(&tenancyv1alpha1.Organization{}, handler.EnqueueRequestsFromMapFunc(r.mapOrganizationToUser)).
		Watches(&tenancyv1alpha1.Membership{}, handler.EnqueueRequestsFromMapFunc(mapMembershipToDeletingUser(r))).
		Complete(r); err != nil {
		return err
	}
	if err := builder.ControllerManagedBy(mgr).
		Named("organization-lifecycle").
		WithOptions(options).
		For(&tenancyv1alpha1.Organization{}).
		Watches(&tenancyv1alpha1.User{}, handler.EnqueueRequestsFromMapFunc(r.mapUserToOrganizations)).
		Watches(&tenancyv1alpha1.UserMembershipIndex{}, handler.EnqueueRequestsFromMapFunc(r.mapUserToOrganizations)).
		Watches(&tenancyv1alpha1.Workspace{}, handler.EnqueueRequestsFromMapFunc(r.mapWorkspaceToOrganization)).
		Complete(&organizationReconciler{Reconciler: r}); err != nil {
		return err
	}
	if err := builder.ControllerManagedBy(mgr).
		Named("workspace-lifecycle").
		WithOptions(options).
		For(&tenancyv1alpha1.Workspace{}).
		Complete(&workspaceReconciler{Reconciler: r}); err != nil {
		return err
	}
	return builder.ControllerManagedBy(mgr).
		Named("workspace-access").
		WithOptions(options).
		For(&tenancyv1alpha1.Workspace{}).
		Watches(&tenancyv1alpha1.Membership{}, handler.EnqueueRequestsFromMapFunc(r.mapMembershipToWorkspaces)).
		Watches(&tenancyv1alpha1.User{}, handler.EnqueueRequestsFromMapFunc(r.mapUserToWorkspaces)).
		Complete(&accessReconciler{Reconciler: r})
}

// NewManager constructs a controller-runtime manager bound to
// root:railgrid:system:tenants (Bootstrapper.UsersConfig). The hub server
// runs it under its controller lease.
func NewManager(cfg *rest.Config, scheme *runtime.Scheme) (manager.Manager, error) {
	return manager.New(cfg, manager.Options{
		Controller: leaderelection.ControllerOptions(),
		Scheme:     scheme,
		// Serialize the controllers across hub replicas.
		LeaderElection:          true,
		LeaderElectionID:        "railgrid-organization-bootstrap",
		LeaderElectionNamespace: "default",
		Metrics: server.Options{
			// Hub serves its own /metrics; disable controller-runtime's.
			BindAddress: "0",
		},
		// Disable the controller-runtime health probe + webhook servers —
		// this controller doesn't expose any.
		HealthProbeBindAddress: "0",
	})
}

func (r *Reconciler) reader() client.Reader {
	if r.apiReader != nil {
		return r.apiReader
	}
	return r.client
}

// Reconcile gives a User its personal Organization and mirrors that
// Organization's first workspace into the User, or removes what a deleted
// User held.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("user", req.Name)

	var user tenancyv1alpha1.User
	if err := r.reader().Get(ctx, req.NamespacedName, &user); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if user.DeletionTimestamp != nil {
		return r.finalizeUser(ctx, &user)
	}
	// Before anything the User holds elsewhere exists.
	if controllerutil.AddFinalizer(&user, tenancyv1alpha1.UserFinalizer) {
		if err := r.client.Update(ctx, &user); err != nil {
			return ctrl.Result{}, err
		}
	}

	if user.Status.PersonalOrg == "" {
		orgUUID, err := r.ensurePersonalOrg(ctx, &user)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("creating personal Organization: %w", err)
		}
		logger.Info("Personal Organization requested", "org", orgUUID)
		user.Status.PersonalOrg = orgUUID
		if err := r.client.Status().Update(ctx, &user); err != nil {
			return ctrl.Result{}, fmt.Errorf("updating User.status.personalOrg: %w", err)
		}
	}

	var org tenancyv1alpha1.Organization
	if err := r.reader().Get(ctx, types.NamespacedName{Name: user.Status.PersonalOrg}, &org); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if org.Status.DefaultWorkspace != "" && user.Status.DefaultWorkspace != org.Status.DefaultWorkspace {
		user.Status.DefaultWorkspace = org.Status.DefaultWorkspace
		if err := r.client.Status().Update(ctx, &user); err != nil {
			return ctrl.Result{}, err
		}
	}
	// The default cluster is where a kubeconfig of the User points first.
	if org.Status.DefaultWorkspace != "" && apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized) {
		var ws tenancyv1alpha1.Workspace
		if err := r.reader().Get(ctx, types.NamespacedName{Name: org.Status.DefaultWorkspace}, &ws); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		if cluster := ws.Status.ClusterName; cluster != "" && user.Spec.DefaultCluster != cluster {
			user.Spec.DefaultCluster = cluster
			if err := r.client.Update(ctx, &user); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	return ctrl.Result{}, nil
}

// personalOrgName is the name of the personal Organization of user. It is
// derived from the User's UID: a retry finds the one it made, and a new User
// of the same name gets a new one.
func personalOrgName(user *tenancyv1alpha1.User) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("railgrid:personal-org:"+string(user.UID))).String()
}

// ensurePersonalOrg creates the personal Organization of user, owned by it,
// and returns its name.
func (r *Reconciler) ensurePersonalOrg(ctx context.Context, user *tenancyv1alpha1.User) (string, error) {
	org := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{
			Name: personalOrgName(user),
			Labels: map[string]string{
				tenancyv1alpha1.OrganizationPersonalOwnerLabel: user.Name,
				// Creator metadata is shared with REST requests and quota accounting.
				tenancyv1alpha1.OrganizationCreatorLabel: user.Name,
			},
		},
		Spec: tenancyv1alpha1.OrganizationSpec{
			DisplayName:       personalOrgDisplayName(user),
			Personal:          true,
			WorkspaceCreation: tenancyv1alpha1.WorkspaceCreationMembers,
		},
	}
	if err := controllerutil.SetOwnerReference(user, org, r.client.Scheme()); err != nil {
		return "", err
	}
	if err := r.client.Create(ctx, org); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", err
	}
	return org.Name, nil
}

// finalizeUser removes what user held outside its own object, then lets it
// go. Everything is found from the Memberships that name the user, not from
// its index, so access the index never recorded is removed too:
//
//  1. its kcp role bindings in every workspace a Membership reached, so the
//     same identity signing up again starts with none;
//  2. its Memberships;
//  3. its personal Organization, which takes that Organization's workspaces;
//  4. its UserMembershipIndex.
func (r *Reconciler) finalizeUser(ctx context.Context, user *tenancyv1alpha1.User) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(user, tenancyv1alpha1.UserFinalizer) {
		return ctrl.Result{}, nil
	}
	var memberships tenancyv1alpha1.MembershipList
	if err := r.reader().List(ctx, &memberships, client.MatchingLabels{tenancyv1alpha1.MembershipUserLabel: user.Name}); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing the user's memberships: %w", err)
	}
	if user.Spec.RBACIdentity != "" {
		revoked := map[string]bool{}
		for i := range memberships.Items {
			workspaces, err := r.reachedWorkspaces(ctx, &memberships.Items[i])
			if err != nil {
				return ctrl.Result{}, err
			}
			for _, ws := range workspaces {
				key := ws.Spec.Organization + "/" + ws.Name
				if revoked[key] {
					continue
				}
				if err := r.provisioner.RevokeChildWorkspaceAdmin(ctx, ws.Spec.Organization, ws.Name, user.Spec.RBACIdentity); err != nil {
					return ctrl.Result{}, fmt.Errorf("revoking access to %s: %w", key, err)
				}
				revoked[key] = true
			}
		}
	}
	for i := range memberships.Items {
		if err := r.client.Delete(ctx, &memberships.Items[i]); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, fmt.Errorf("deleting membership %s: %w", memberships.Items[i].Name, err)
		}
	}

	if name := user.Status.PersonalOrg; name != "" {
		var org tenancyv1alpha1.Organization
		err := r.reader().Get(ctx, types.NamespacedName{Name: name}, &org)
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return ctrl.Result{}, err
		case org.Labels[tenancyv1alpha1.OrganizationPersonalOwnerLabel] != user.Name:
			// Not this user's to remove.
		default:
			if org.DeletionTimestamp == nil {
				if err := r.client.Delete(ctx, &org); client.IgnoreNotFound(err) != nil {
					return ctrl.Result{}, fmt.Errorf("deleting the personal Organization: %w", err)
				}
			}
			// The Organization's own finalizer removes its workspace; its
			// deletion is watched and brings this User back here.
			return ctrl.Result{}, nil
		}
	}

	index := &tenancyv1alpha1.UserMembershipIndex{ObjectMeta: metav1.ObjectMeta{Name: user.Name}}
	if err := r.client.Delete(ctx, index); client.IgnoreNotFound(err) != nil {
		return ctrl.Result{}, fmt.Errorf("deleting the membership index: %w", err)
	}
	controllerutil.RemoveFinalizer(user, tenancyv1alpha1.UserFinalizer)
	if err := r.client.Update(ctx, user); err != nil {
		return ctrl.Result{}, err
	}
	klog.FromContext(ctx).Info("Removed what the deleted user held", "user", user.Name)
	return ctrl.Result{}, nil
}

// reachedWorkspaces returns the live Workspaces a Membership gives access to:
// its own for a workspace Membership, every Workspace of the Organization for
// an organization one. A Workspace with no kcp cluster yet, or going away with
// its Organization, has no binding to remove.
func (r *Reconciler) reachedWorkspaces(ctx context.Context, m *tenancyv1alpha1.Membership) ([]tenancyv1alpha1.Workspace, error) {
	org := m.Spec.Organization
	if org == "" {
		return nil, nil
	}
	var o tenancyv1alpha1.Organization
	if err := r.reader().Get(ctx, types.NamespacedName{Name: org}, &o); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if o.DeletionTimestamp != nil {
		return nil, nil
	}
	var candidates []tenancyv1alpha1.Workspace
	if m.Spec.Workspace != "" {
		var ws tenancyv1alpha1.Workspace
		if err := r.reader().Get(ctx, types.NamespacedName{Name: m.Spec.Workspace}, &ws); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, nil
			}
			return nil, err
		}
		candidates = append(candidates, ws)
	} else {
		var list tenancyv1alpha1.WorkspaceList
		if err := r.reader().List(ctx, &list, client.MatchingLabels{tenancyv1alpha1.MembershipOrganizationLabel: org}); err != nil {
			return nil, err
		}
		candidates = list.Items
	}
	out := candidates[:0]
	for _, ws := range candidates {
		// One being deleted takes its bindings with it, and kcp may refuse
		// a write into it rather than answer NotFound.
		if ws.Spec.Organization == org && ws.Status.ClusterName != "" && ws.DeletionTimestamp == nil {
			out = append(out, ws)
		}
	}
	return out, nil
}

// mapOrganizationToUser maps a personal Organization's events to its User,
// which mirrors its first workspace and waits for its deletion.
func (r *Reconciler) mapOrganizationToUser(_ context.Context, obj client.Object) []reconcile.Request {
	owner := obj.GetLabels()[tenancyv1alpha1.OrganizationPersonalOwnerLabel]
	if owner == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: owner}}}
}

// mapMembershipToDeletingUser maps a Membership event to its User while that
// User is being deleted, so a Membership written during the deletion is
// removed too.
func mapMembershipToDeletingUser(r *Reconciler) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		m, ok := obj.(*tenancyv1alpha1.Membership)
		if !ok || m.Spec.User == "" {
			return nil
		}
		var user tenancyv1alpha1.User
		if err := r.client.Get(ctx, types.NamespacedName{Name: m.Spec.User}, &user); err != nil || user.DeletionTimestamp == nil {
			return nil
		}
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: user.Name}}}
	}
}

// personalOrgDisplayName produces the default displayName for a personal
// Organization (per docs/organizations.md §Personal Org and decision O-12
// answer "{username}'s personal"). User.spec.name is preferred; falls back
// to User.metadata.name if Name is empty.
func personalOrgDisplayName(user *tenancyv1alpha1.User) string {
	label := user.Spec.Name
	if label == "" {
		label = user.Name
	}
	return label + "'s personal"
}

// ownedBy reports whether obj carries an ownerReference to owner.
func ownedBy(obj, owner metav1.Object) bool {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.UID == owner.GetUID() {
			return true
		}
	}
	return false
}

// setCondition upserts a condition into the slice, preserving any unchanged
// fields. Returns true if the slice was modified.
func setCondition(conds *[]metav1.Condition, c metav1.Condition, observedGeneration int64) bool {
	c.LastTransitionTime = metav1.Now()
	c.ObservedGeneration = observedGeneration
	for i, existing := range *conds {
		if existing.Type != c.Type {
			continue
		}
		if existing.Status == c.Status &&
			existing.Reason == c.Reason &&
			existing.Message == c.Message &&
			existing.ObservedGeneration == c.ObservedGeneration {
			return false
		}
		// Preserve LastTransitionTime if the Status didn't actually change —
		// that field is supposed to track status flips, not message edits.
		if existing.Status == c.Status {
			c.LastTransitionTime = existing.LastTransitionTime
		}
		(*conds)[i] = c
		return true
	}
	*conds = append(*conds, c)
	return true
}
