//go:build e2e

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

package e2e

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
)

const (
	admin  = tenancyv1alpha1.MembershipRoleAdmin
	member = tenancyv1alpha1.MembershipRoleMember
)

// --- what the tests ask of the API, in their own words ---

// organizations is the caller's organizations as "display name=role".
func organizations(t *testing.T, c *caller) []string {
	t.Helper()
	list, err := c.tenancy(t, "").Organizations().List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("%s listing organizations: %v", c.token, err)
	}
	var out []string
	for _, o := range list.Items {
		name := o.Spec.DisplayName
		if o.Spec.Personal {
			name = "personal"
		}
		out = append(out, name+"="+o.Annotations[tenancyv1alpha1.CallerRoleAnnotation])
	}
	sort.Strings(out)
	return out
}

// personalOrganization waits for the organization made with the caller's
// account.
func personalOrganization(t *testing.T, c *caller) string {
	t.Helper()
	var name string
	wait(t, c.token+"'s personal organization", func(ctx context.Context) (bool, error) {
		me, err := c.tenancy(t, "").Users().Get(ctx, "me", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		name = me.Status.PersonalOrg
		return name != "", nil
	})
	return name
}

// createOrganization creates a shared organization and returns its name.
func createOrganization(t *testing.T, c *caller, displayName string) string {
	t.Helper()
	org, err := c.tenancy(t, "").Organizations().Create(t.Context(), &tenancyv1alpha1.Organization{
		Spec: tenancyv1alpha1.OrganizationSpec{DisplayName: displayName},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("creating organization %q: %v", displayName, err)
	}
	if role := org.Annotations[tenancyv1alpha1.CallerRoleAnnotation]; role != admin {
		t.Fatalf("the creator of %q is served as %q, want admin", displayName, role)
	}
	return org.Name
}

// firstWorkspace waits for the workspace an organization is created with and
// returns its name and its kcp cluster.
func firstWorkspace(t *testing.T, c *caller, org string) (name, cluster string) {
	t.Helper()
	wait(t, "the first workspace of organization "+org, func(ctx context.Context) (bool, error) {
		o, err := c.tenancy(t, "").Organizations().Get(ctx, org, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if o.Annotations[tenancyv1alpha1.InitialWorkspacePendingAnnotation] == "true" || o.Status.DefaultWorkspace == "" {
			return false, nil
		}
		name = o.Status.DefaultWorkspace
		return true, nil
	})
	return name, readyWorkspace(t, c, org, name)
}

func workspaceFrom(t *testing.T, obj *unstructured.Unstructured) *tenancyv1alpha1.Workspace {
	t.Helper()
	ws := &tenancyv1alpha1.Workspace{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, ws); err != nil {
		t.Fatalf("reading a workspace: %v", err)
	}
	return ws
}

// readyWorkspace waits for a workspace to be usable and returns its kcp
// cluster.
func readyWorkspace(t *testing.T, c *caller, org, name string) string {
	t.Helper()
	var cluster string
	wait(t, "workspace "+name+" becoming ready", func(ctx context.Context) (bool, error) {
		obj, err := c.workspaces(t, org).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		ws := workspaceFrom(t, obj)
		cluster = ws.Status.ClusterName
		return ws.Status.Phase == tenancyv1alpha1.WorkspacePhaseReady && cluster != "", nil
	})
	return cluster
}

// workspaces is the workspaces of org the caller is shown, by display name.
func workspaces(t *testing.T, c *caller, org string) []string {
	t.Helper()
	list, err := c.workspaces(t, org).List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("%s listing the workspaces of %s: %v", c.token, org, err)
	}
	var out []string
	for i := range list.Items {
		out = append(out, workspaceFrom(t, &list.Items[i]).Spec.DisplayName)
	}
	sort.Strings(out)
	return out
}

func createWorkspace(t *testing.T, c *caller, org, displayName string) (name, cluster string) {
	t.Helper()
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": tenancyv1alpha1.SchemeGroupVersion.String(),
		"kind":       "Workspace",
		"spec":       map[string]any{"displayName": displayName},
	}}
	created, err := c.workspaces(t, org).Create(t.Context(), obj, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("creating workspace %q: %v", displayName, err)
	}
	return created.GetName(), readyWorkspace(t, c, org, created.GetName())
}

// addMember adds user to scope: an organization, or "<organization>:<workspace>".
func addMember(t *testing.T, c *caller, scope, user, role string) error {
	t.Helper()
	_, err := c.tenancy(t, scope).Memberships().Create(t.Context(), &tenancyv1alpha1.Membership{
		Spec: tenancyv1alpha1.MembershipSpec{User: user, Role: role},
	}, metav1.CreateOptions{})
	return err
}

// members is the members of scope as "user=role".
func members(t *testing.T, c *caller, scope string, names map[string]string) []string {
	t.Helper()
	list, err := c.tenancy(t, scope).Memberships().List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("%s listing the members of %s: %v", c.token, scope, err)
	}
	var out []string
	for _, m := range list.Items {
		who := names[m.Name]
		if who == "" {
			who = m.Name
		}
		out = append(out, who+"="+m.Spec.Role)
	}
	sort.Strings(out)
	return out
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

// entry waits until kcp lets (or stops letting) the caller into a workspace.
// Access follows a membership change through a role binding, so not at once.
func entry(t *testing.T, c *caller, cluster string, want bool) {
	t.Helper()
	wait(t, fmt.Sprintf("%s entering workspace %s: %t", c.token, cluster, want), func(context.Context) (bool, error) {
		got, err := c.canEnter(t, cluster)
		return err == nil && got == want, err
	})
}

// --- the tests ---

// Signing in makes an account, and with it a personal organization holding a
// first workspace that only its owner can enter.
func TestSignInGivesAPersonalWorkspace(t *testing.T) {
	alice, bob := as(t, "e2e-alice"), as(t, "e2e-bob")

	// A token kcp does not know is nobody.
	stranger := &caller{token: "e2e-nobody"}
	if _, err := stranger.tenancy(t, "").Users().Get(t.Context(), "me", metav1.GetOptions{}); !apierrors.IsUnauthorized(err) {
		t.Fatalf("an unknown token: got %v, want Unauthorized", err)
	}

	personal := personalOrganization(t, alice)
	firstWs, cluster := firstWorkspace(t, alice, personal)
	if got := organizations(t, alice); !contains(got, "personal=admin") {
		t.Fatalf("alice's organizations: %v, want her personal one as admin", got)
	}
	if len(workspaces(t, alice, personal)) != 1 {
		t.Fatalf("a personal organization starts with one workspace, got %v", workspaces(t, alice, personal))
	}

	entry(t, alice, cluster, true)
	// The workspace is a real kcp cluster: its owner works in it with plain
	// Kubernetes calls.
	kube := alice.kube(t, cluster)
	ns, err := kube.CoreV1().Namespaces().Get(t.Context(), "default", metav1.GetOptions{})
	if err != nil || ns.Name != "default" {
		t.Fatalf("alice reading a namespace in her workspace: %v", err)
	}

	// Nobody else is let in, or shown it.
	entry(t, bob, cluster, false)
	if _, err := bob.tenancy(t, "").Organizations().Get(t.Context(), personal, metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("bob reading alice's personal organization: got %v, want Forbidden", err)
	}
	if _, err := bob.workspaces(t, personal).List(t.Context(), metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("bob listing alice's workspaces: got %v, want Forbidden", err)
	}
	// A personal organization goes with its account, not on its own.
	if err := alice.tenancy(t, "").Organizations().Delete(t.Context(), personal, metav1.DeleteOptions{}); !apierrors.IsBadRequest(err) {
		t.Fatalf("deleting a personal organization: got %v, want BadRequest", err)
	}
	// A personal organization is strictly single-user: no adds or invites.
	if err := addMember(t, alice, personal, bob.name, member); !apierrors.IsBadRequest(err) {
		t.Fatalf("adding a member to a personal organization: got %v, want BadRequest", err)
	}
	if err := addMember(t, alice, personal+":"+firstWs, bob.name, member); !apierrors.IsBadRequest(err) {
		t.Fatalf("adding a member to a personal workspace: got %v, want BadRequest", err)
	}
	if _, err := alice.tenancy(t, personal).Memberships().Create(t.Context(), &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{tenancyv1alpha1.InviteAnnotation: "true"}},
		Spec:       tenancyv1alpha1.MembershipSpec{User: "invitee@example.com", Role: member},
	}, metav1.CreateOptions{}); !apierrors.IsBadRequest(err) {
		t.Fatalf("inviting someone to a personal organization: got %v, want BadRequest", err)
	}
}

// A shared organization from creation to deletion: workspaces, members and
// what each of them can reach in kcp along the way.
func TestSharedOrganization(t *testing.T) {
	alice, bob := as(t, "e2e-alice"), as(t, "e2e-bob")
	who := map[string]string{alice.name: "alice", bob.name: "bob"}

	org := createOrganization(t, alice, "Team")
	_, firstCluster := firstWorkspace(t, alice, org)
	entry(t, alice, firstCluster, true)

	// Rename it.
	if _, err := alice.tenancy(t, "").Organizations().Patch(t.Context(), org, types.MergePatchType,
		[]byte(`{"spec":{"displayName":"Team Rocket"}}`), metav1.PatchOptions{}); err != nil {
		t.Fatalf("renaming the organization: %v", err)
	}
	if got := organizations(t, alice); !contains(got, "Team Rocket=admin") {
		t.Fatalf("alice's organizations after the rename: %v", got)
	}

	// A second workspace, renamed.
	second, secondCluster := createWorkspace(t, alice, org, "Second")
	if _, err := alice.workspaces(t, org).Patch(t.Context(), second, types.MergePatchType,
		[]byte(`{"spec":{"displayName":"Staging"}}`), metav1.PatchOptions{}); err != nil {
		t.Fatalf("renaming the workspace: %v", err)
	}
	if got := workspaces(t, alice, org); len(got) != 2 || !contains(got, "Staging") {
		t.Fatalf("alice's workspaces: %v, want two, one of them Staging", got)
	}
	entry(t, alice, secondCluster, true)

	t.Run("kubeconfig", func(t *testing.T) {
		data, err := alice.tenancy(t, org).RESTClient().Get().Resource("workspaces").Name(second).SubResource("kubeconfig").DoRaw(t.Context())
		if err != nil {
			t.Fatalf("downloading the kubeconfig: %v", err)
		}
		// The hub never sees the caller's token, so it leaves a placeholder
		// for whoever holds it to fill in.
		if !strings.Contains(string(data), kubeconfig.TokenPlaceholder) {
			t.Fatalf("the kubeconfig carries no token placeholder:\n%s", data)
		}
		config, err := clientcmd.RESTConfigFromKubeConfig([]byte(strings.ReplaceAll(string(data), kubeconfig.TokenPlaceholder, alice.token)))
		if err != nil {
			t.Fatalf("loading the kubeconfig: %v", err)
		}
		if want := hub.url + "/clusters/" + secondCluster; config.Host != want {
			t.Fatalf("the kubeconfig points at %s, want %s", config.Host, want)
		}
		kube, err := kubernetes.NewForConfig(config)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kube.CoreV1().Namespaces().List(t.Context(), metav1.ListOptions{}); err != nil {
			t.Fatalf("using the kubeconfig: %v", err)
		}
	})

	// Bob is no one here yet.
	if got := organizations(t, bob); contains(got, "Team Rocket=member") {
		t.Fatalf("bob is in an organization nobody added him to: %v", got)
	}
	entry(t, bob, secondCluster, false)

	// As an organization member he sees the organization, but no workspace
	// until he is added to one.
	if err := addMember(t, alice, org, bob.name, member); err != nil {
		t.Fatalf("adding bob to the organization: %v", err)
	}
	if got := organizations(t, bob); !contains(got, "Team Rocket=member") {
		t.Fatalf("bob's organizations: %v", got)
	}
	equal(t, "members of the organization", members(t, bob, org, who), []string{"alice=admin", "bob=member"})
	equal(t, "bob's workspaces as an organization member", workspaces(t, bob, org), nil)
	entry(t, bob, secondCluster, false)
	// A member manages nobody, and deletes nothing.
	if err := addMember(t, bob, org, alice.name, member); !apierrors.IsForbidden(err) {
		t.Fatalf("a member adding members: got %v, want Forbidden", err)
	}
	if err := bob.tenancy(t, "").Organizations().Delete(t.Context(), org, metav1.DeleteOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("a member deleting the organization: got %v, want Forbidden", err)
	}

	// Added to one workspace, he gets into that one and no other.
	if err := addMember(t, alice, org+":"+second, bob.name, member); err != nil {
		t.Fatalf("adding bob to the workspace: %v", err)
	}
	equal(t, "bob's workspaces", workspaces(t, bob, org), []string{"Staging"})
	equal(t, "members of the workspace", members(t, alice, org+":"+second, who), []string{"alice=admin", "bob=member"})
	entry(t, bob, secondCluster, true)
	entry(t, bob, firstCluster, false)

	// An organization admin is an admin of every workspace in it.
	if _, err := alice.tenancy(t, org).Memberships().Patch(t.Context(), bob.name, types.MergePatchType,
		[]byte(`{"spec":{"role":"admin"}}`), metav1.PatchOptions{}); err != nil {
		t.Fatalf("promoting bob: %v", err)
	}
	if got := workspaces(t, bob, org); len(got) != 2 {
		t.Fatalf("bob's workspaces as an organization admin: %v, want both", got)
	}
	entry(t, bob, firstCluster, true)

	// Removed from the organization, he is out of all of it.
	if err := alice.tenancy(t, org).Memberships().Delete(t.Context(), bob.name, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("removing bob: %v", err)
	}
	if got := organizations(t, bob); contains(got, "Team Rocket=admin") || contains(got, "Team Rocket=member") {
		t.Fatalf("bob's organizations after his removal: %v", got)
	}
	equal(t, "members after the removal", members(t, alice, org, who), []string{"alice=admin"})
	entry(t, bob, firstCluster, false)
	entry(t, bob, secondCluster, false)

	// Deleting a workspace takes it off the list at once.
	if err := alice.workspaces(t, org).Delete(t.Context(), second, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting the workspace: %v", err)
	}
	if got := workspaces(t, alice, org); len(got) != 1 || contains(got, "Staging") {
		t.Fatalf("alice's workspaces after the delete: %v", got)
	}

	// Deleting the organization is final: it is gone for its members in the
	// request, and kcp removes its workspace and everything inside.
	if err := alice.tenancy(t, "").Organizations().Delete(t.Context(), org, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting the organization: %v", err)
	}
	if got := organizations(t, alice); contains(got, "Team Rocket=admin") {
		t.Fatalf("alice's organizations after the delete: %v", got)
	}
	if _, err := alice.tenancy(t, "").Organizations().Get(t.Context(), org, metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("reading the deleted organization: got %v, want Forbidden", err)
	}
	wait(t, "kcp removing the organization's workspace", func(ctx context.Context) (bool, error) {
		_, err := organizationWorkspaces(t).Get(ctx, org, metav1.GetOptions{})
		return apierrors.IsNotFound(err), err
	})
}

// Deleting an account takes everything that was only its owner's, and leaves
// nothing of them where they were a guest: signing up again with the same
// identity starts from nothing.
func TestDeleteAccount(t *testing.T) {
	carol, dave := as(t, "e2e-carol"), as(t, "e2e-dave")
	who := map[string]string{carol.name: "carol", dave.name: "dave"}

	personal := personalOrganization(t, carol)
	_, personalCluster := firstWorkspace(t, carol, personal)
	entry(t, carol, personalCluster, true)

	// Carol is a guest in dave's organization.
	org := createOrganization(t, dave, "Dave & Co")
	ws, cluster := firstWorkspace(t, dave, org)
	if err := addMember(t, dave, org+":"+ws, carol.name, member); err != nil {
		t.Fatalf("adding carol to dave's workspace: %v", err)
	}
	entry(t, carol, cluster, true)
	equal(t, "members of dave's organization", members(t, dave, org, who), []string{"carol=member", "dave=admin"})

	// An account that still runs a shared organization cannot go.
	if err := dave.tenancy(t, "").Users().Delete(t.Context(), "me", metav1.DeleteOptions{}); !apierrors.IsConflict(err) {
		t.Fatalf("deleting an account that administers an organization: got %v, want Conflict", err)
	}
	// Nor can anyone delete someone else's.
	if err := dave.tenancy(t, "").Users().Delete(t.Context(), carol.name, metav1.DeleteOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("deleting someone else's account: got %v, want Forbidden", err)
	}

	if err := carol.tenancy(t, "").Users().Delete(t.Context(), "me", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("carol deleting her account: %v", err)
	}
	// The token still authenticates to kcp, but there is no account behind it.
	if _, err := carol.tenancy(t, "").Users().Get(t.Context(), "me", metav1.GetOptions{}); !apierrors.IsUnauthorized(err) {
		t.Fatalf("carol after deleting her account: got %v, want Unauthorized", err)
	}
	equal(t, "members of dave's organization without carol", members(t, dave, org, who), []string{"dave=admin"})
	entry(t, carol, cluster, false)
	wait(t, "kcp removing carol's personal workspace", func(ctx context.Context) (bool, error) {
		_, err := organizationWorkspaces(t).Get(ctx, personal, metav1.GetOptions{})
		return apierrors.IsNotFound(err), err
	})

	// The same identity signing up again is a new account with a new personal
	// organization, and none of the access the old one had.
	signedIn.Delete(carol.token)
	again := as(t, carol.token)
	fresh := personalOrganization(t, again)
	if fresh == personal {
		t.Fatalf("the new account got the deleted personal organization %s back", personal)
	}
	firstWorkspace(t, again, fresh)
	equal(t, "carol's organizations after signing up again", organizations(t, again), []string{"personal=admin"})
	entry(t, again, cluster, false)
	equal(t, "members of dave's organization after carol signed up again", members(t, dave, org, who), []string{"dave=admin"})

	// Dave can leave once his organization is gone.
	if err := dave.tenancy(t, "").Organizations().Delete(t.Context(), org, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("dave deleting his organization: %v", err)
	}
	if err := dave.tenancy(t, "").Users().Delete(t.Context(), "me", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("dave deleting his account: %v", err)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
