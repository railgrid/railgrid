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

package kcp

import (
	"context"
	"testing"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// usesBinding is the hub's binding of the add-on name, of the export in
// cluster, serving served (group → identity), with claims accepted.
func usesBinding(name, cluster string, served map[string]string, claims ...apisv1alpha2.AcceptablePermissionClaim) apisv1alpha2.APIBinding {
	binding := apisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{extensionsv1alpha1.AddonLabel: name}},
		Spec:       apisv1alpha2.APIBindingSpec{PermissionClaims: claims},
		Status:     apisv1alpha2.APIBindingStatus{APIExportClusterName: cluster},
	}
	for group, identity := range served {
		binding.Status.BoundResources = append(binding.Status.BoundResources, apisv1alpha2.BoundAPIResource{
			Group: group, Resource: "things", Schema: apisv1alpha2.BoundAPIResourceSchema{IdentityHash: identity},
		})
	}
	return binding
}

func claimOf(group, resource, identity string, verbs ...string) apisv1alpha2.AcceptablePermissionClaim {
	claim := acceptedClaim(group, resource, identity, all)
	claim.Verbs = verbs
	return claim
}

var entryGate = rbacv1.PolicyRule{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}}

// An add-on's server is granted, in the workspace, what the add-on claims of
// the other add-ons bound there, with the verbs claimed, a verb of theirs as
// its subresource, and the entry gate; nothing it claims of Kubernetes, of
// the hub, of itself, of an add-on not bound there, nothing rejected, and
// nothing narrowed by a selector.
func TestAddonUsesFollowTheClaims(t *testing.T) {
	edges := usesBinding("edges", "edgescluster", map[string]string{"edges.railgrid.ai": "edges-id"})
	rejected := claimOf("edges.railgrid.ai", "linuxservers", "edges-id", "get")
	rejected.State = apisv1alpha2.ClaimRejected
	narrowed := claimOf("edges.railgrid.ai", "macosservers", "edges-id", "get")
	narrowed.Selector = label("stats")
	stats := usesBinding("addon-stats", "statscluster", map[string]string{"stats.example.dev": "stats-id"},
		claimOf("authorization.k8s.io", "subjectaccessreviews", "", "create"),
		claimOf("", "secrets", "", "get"),
		claimOf("edges.railgrid.ai", "kubernetesclusters", "edges-id", "list", "get", "watch", "get"),
		claimOf("edges.railgrid.ai", "kubernetesclusters/k8s", "edges-id", "get"),
		claimOf("stats.example.dev", "samples", "stats-id", "get"),
		claimOf("extensions.railgrid.ai", "addonrequests", "hub-id", "get"),
		claimOf("parts.example.dev", "parts", "parts-id", "get"),
		rejected, narrowed,
	)
	uses := addonUses([]apisv1alpha2.APIBinding{edges, stats})
	if len(uses) != 1 {
		t.Fatalf("uses = %+v, want the stats add-on's alone", uses)
	}
	use := uses[0]
	if use.addon != "addon-stats" || use.subject != "system:kcp:serviceaccount:statscluster:default:railgrid-addon-server" {
		t.Fatalf("use = %s for %s", use.addon, use.subject)
	}
	want := []rbacv1.PolicyRule{
		entryGate,
		{APIGroups: []string{"edges.railgrid.ai"}, Resources: []string{"kubernetesclusters"}, Verbs: []string{"get", "list", "watch"}},
		{APIGroups: []string{"edges.railgrid.ai"}, Resources: []string{"kubernetesclusters/k8s"}, Verbs: []string{"get"}},
	}
	if !equality.Semantic.DeepEqual(use.rules, want) {
		t.Fatalf("rules = %+v\nwant %+v", use.rules, want)
	}
}

// A core add-on's server is default/<name> of its workspace's cluster.
func TestAddonUsesOfACoreAddon(t *testing.T) {
	uses := addonUses([]apisv1alpha2.APIBinding{
		usesBinding("infrastructure", "infracluster", map[string]string{"infrastructure.railgrid.ai": "infra-id"}),
		usesBinding("apps", "appscluster", nil, claimOf("infrastructure.railgrid.ai", "instances/exec", "infra-id", "*")),
	})
	if len(uses) != 1 || uses[0].subject != "system:kcp:serviceaccount:appscluster:default:apps" {
		t.Fatalf("uses = %+v", uses)
	}
	if want := []string{"*"}; !equality.Semantic.DeepEqual(uses[0].rules[1].Verbs, want) {
		t.Fatalf("rules = %+v", uses[0].rules)
	}
}

// An add-on being unbound, or not bound yet, uses nothing, and what it
// serves is nobody's to use.
func TestAddonUsesOfBindingsGoing(t *testing.T) {
	edges := usesBinding("edges", "edgescluster", map[string]string{"edges.railgrid.ai": "edges-id"})
	stats := usesBinding("addon-stats", "statscluster", nil, claimOf("edges.railgrid.ai", "kubernetesclusters", "edges-id", "get"))
	if uses := addonUses([]apisv1alpha2.APIBinding{edges, stats}); len(uses) != 1 {
		t.Fatalf("both bound: %+v", uses)
	}

	going := stats.DeepCopy()
	going.DeletionTimestamp = &metav1.Time{}
	if uses := addonUses([]apisv1alpha2.APIBinding{edges, *going}); len(uses) != 0 {
		t.Fatalf("the add-on being unbound: %+v", uses)
	}
	unbound := stats.DeepCopy()
	unbound.Status.APIExportClusterName = ""
	if uses := addonUses([]apisv1alpha2.APIBinding{edges, *unbound}); len(uses) != 0 {
		t.Fatalf("the add-on not bound yet: %+v", uses)
	}
	edgesGoing := edges.DeepCopy()
	edgesGoing.DeletionTimestamp = &metav1.Time{}
	if uses := addonUses([]apisv1alpha2.APIBinding{*edgesGoing, stats}); len(uses) != 0 {
		t.Fatalf("the used add-on being unbound: %+v", uses)
	}
}

// The roles follow the uses: a use gets its role and binding, one that goes
// takes them along, and the hub's other roles stay.
func TestEnsureAddonUses(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		clusterRoleGVR: "ClusterRoleList", clusterRoleBindingGVR: "ClusterRoleBindingList",
	})
	if err := ensureClusterRole(ctx, client, TenantAdminRoleName, tenantAdminRules()); err != nil {
		t.Fatal(err)
	}
	stats := addonUse{addon: "addon-stats", subject: "system:kcp:serviceaccount:c:default:railgrid-addon-server", rules: []rbacv1.PolicyRule{entryGate}}
	other := addonUse{addon: "addon-other", subject: "system:kcp:serviceaccount:o:default:railgrid-addon-server", rules: []rbacv1.PolicyRule{entryGate}}
	if err := ensureAddonUses(ctx, client, []addonUse{stats, other}); err != nil {
		t.Fatal(err)
	}
	binding, err := client.Resource(clusterRoleBindingGVR).Get(ctx, AddonUsesRolePrefix+"addon-stats", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var typed rbacv1.ClusterRoleBinding
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(binding.Object, &typed); err != nil {
		t.Fatal(err)
	}
	if len(typed.Subjects) != 1 || typed.Subjects[0].Kind != rbacv1.UserKind || typed.Subjects[0].Name != stats.subject || typed.RoleRef.Name != AddonUsesRolePrefix+"addon-stats" {
		t.Fatalf("binding = %+v", typed)
	}

	if err := ensureAddonUses(ctx, client, []addonUse{stats}); err != nil {
		t.Fatal(err)
	}
	for _, gvr := range []schema.GroupVersionResource{clusterRoleGVR, clusterRoleBindingGVR} {
		if _, err := client.Resource(gvr).Get(ctx, AddonUsesRolePrefix+"addon-other", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("the %s of a use that went: %v", gvr.Resource, err)
		}
		if gvr == clusterRoleGVR {
			if _, err := client.Resource(gvr).Get(ctx, AddonUsesRolePrefix+"addon-stats", metav1.GetOptions{}); err != nil {
				t.Fatalf("the role of a use that stays: %v", err)
			}
		}
	}
	if _, err := client.Resource(clusterRoleGVR).Get(ctx, TenantAdminRoleName, metav1.GetOptions{}); err != nil {
		t.Fatalf("the hub's other role: %v", err)
	}
	if err := ensureAddonUses(ctx, client, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Resource(clusterRoleGVR).Get(ctx, AddonUsesRolePrefix+"addon-stats", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the role once nothing is used: %v", err)
	}
}
