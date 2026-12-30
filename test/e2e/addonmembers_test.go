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
	"strconv"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	sdkaddon "github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
)

var (
	membersClusterRolesGVR = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}
	membersReviewsGVR      = schema.GroupVersionResource{Group: "authorization.k8s.io", Version: "v1", Resource: "subjectaccessreviews"}
)

// membersAddon is an add-on of group with one kind, Widget, that narrows
// what a member of a workspace may do with it to reading one widget at a
// time.
func membersAddon(group string) sdkaddon.Addon {
	return sdkaddon.Addon{
		Name:    "members",
		Group:   group,
		Version: "v1alpha1",
		CRDs:    widgetsCRD(group),
		Spec:    extensionsv1alpha1.AddonSpec{Description: "An add-on that grants access per object."},
		MemberAccess: &sdkaddon.MemberAccess{Rules: []sdkaddon.MemberRule{
			{Resources: []string{"widgets"}, Verbs: []string{"get"}},
		}},
	}
}

// TestAddonMemberAccess is an organization's add-on that narrows what an
// ordinary member of a workspace gets of its API (Addon.MemberAccess):
//
//   - a member holds only what the add-on declares, and is refused the rest;
//     the workspace's admin holds everything;
//   - a member's Token holds what a member holds, not more;
//   - a ClusterRole labelled for the members' aggregation gives every member,
//     and their Tokens, what it holds, with no binding;
//   - "is this caller a member?" is one SubjectAccessReview of the marker.
func TestAddonMemberAccess(t *testing.T) {
	alice, bob := as(t, "e2e-alice"), as(t, "e2e-bob")
	ctx := t.Context()

	org := createOrganization(t, alice, "Narrowers")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	if err := addMember(t, alice, scope, bob.name, tenancyv1alpha1.MembershipRoleMember); err != nil {
		t.Fatalf("adding bob as a member: %v", err)
	}
	wait(t, "bob entering the workspace", func(context.Context) (bool, error) { return bob.canEnter(t, teamCluster) })

	request, err := alice.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: "Narrow widgets"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("asking for an add-on: %v", err)
	}
	addon, addonCluster := request.Name, request.Status.ClusterName
	entry(t, alice, addonCluster, true)
	author := alice.config("/clusters/" + addonCluster)

	ports, err := freePorts(1)
	if err != nil {
		t.Fatal(err)
	}
	group := "members.e2e.railgrid.ai"
	a := membersAddon(group)
	if err := a.Init(ctx, author, addonURL(ports[0])); err != nil {
		t.Fatalf("init: %v", err)
	}
	export, err := kcpAdmin(t, addonCluster).Resource(reloadAPIExportsGVR).Get(ctx, group, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the export: %v", err)
	}
	if got := export.GetAnnotations()[install.MemberRulesAnnotation]; got != `[{"resources":["widgets"],"verbs":["get"]}]` {
		t.Fatalf("the export's member rules: %q", got)
	}
	kubeconfig, err := install.ServerKubeconfig(ctx, author, a.Name)
	if err != nil {
		t.Fatalf("the server's identity: %v", err)
	}
	serverConfig, err := clientcmd.NewDefaultClientConfig(*kubeconfig, nil).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(sdkaddon.EnvPort, strconv.Itoa(ports[0]))
	t.Setenv(metrics.ListenEnv, "")
	t.Setenv(sdkaddon.EnvTLSCertFile, hub.addons.ServingCertFile)
	t.Setenv(sdkaddon.EnvTLSKeyFile, hub.addons.ServingKeyFile)
	t.Setenv(sdkaddon.EnvKCPClientCAFile, hub.addons.CAFile)
	serving, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- a.Serve(serving, serverConfig) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil && serving.Err() == nil {
			t.Errorf("the add-on's server: %v", err)
		}
	})
	if _, err := alice.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", addon, nil), metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the add-on: %v", err)
	}

	widgets := schema.GroupVersionResource{Group: group, Version: "v1alpha1", Resource: "widgets"}
	asAlice := alice.cluster(t, teamCluster).Resource(widgets)
	asBob := bob.cluster(t, teamCluster).Resource(widgets)

	// The admin holds everything of the add-on.
	wait(t, "the admin creating a widget", func(ctx context.Context) (bool, error) {
		_, err := asAlice.Create(ctx, object(group+"/v1alpha1", "Widget", "w", map[string]any{"size": 1}), metav1.CreateOptions{})
		return err == nil || apierrors.IsAlreadyExists(err), err
	})
	if _, err := asAlice.List(ctx, metav1.ListOptions{}); err != nil {
		t.Fatalf("the admin listing widgets: %v", err)
	}
	if _, err := asAlice.Patch(ctx, "w", types.MergePatchType, []byte(`{"spec":{"size":2}}`), metav1.PatchOptions{}); err != nil {
		t.Fatalf("the admin changing a widget: %v", err)
	}

	// A member holds what the add-on declared, and nothing else of it.
	wait(t, "a member reading a widget", func(ctx context.Context) (bool, error) {
		_, err := asBob.Get(ctx, "w", metav1.GetOptions{})
		return err == nil, err
	})
	if _, err := asBob.List(ctx, metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("a member listing widgets: got %v, want Forbidden", err)
	}
	if _, err := asBob.Patch(ctx, "w", types.MergePatchType, []byte(`{"spec":{"size":3}}`), metav1.PatchOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("a member changing a widget: got %v, want Forbidden", err)
	}
	current, err := asAlice.Get(ctx, "w", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := asBob.Update(ctx, current, metav1.UpdateOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("a member updating a widget: got %v, want Forbidden", err)
	}

	// A member's Token holds what a member holds.
	created, err := bob.tokens(t, scope).Create(ctx, object(tenancyv1alpha1.SchemeGroupVersion.String(), "Token", "bobs-token", nil), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("a member creating a Token: %v", err)
	}
	minted, _, _ := unstructured.NestedString(created.Object, "status", "token")
	asToken := (&caller{token: minted}).cluster(t, teamCluster).Resource(widgets)
	wait(t, "the Token reading a widget", func(ctx context.Context) (bool, error) {
		_, err := asToken.Get(ctx, "w", metav1.GetOptions{})
		return err == nil, err
	})
	if _, err := asToken.List(ctx, metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("a member's Token listing widgets: got %v, want Forbidden", err)
	}
	if _, err := asToken.Patch(ctx, "w", types.MergePatchType, []byte(`{"spec":{"size":4}}`), metav1.PatchOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("a member's Token changing a widget: got %v, want Forbidden", err)
	}

	// What every member gets: a ClusterRole labelled into the members' role,
	// written here as kcp's admin as an add-on writes it through its claim.
	shared := object("rbac.authorization.k8s.io/v1", "ClusterRole", "e2e-members-list-widgets", nil)
	delete(shared.Object, "spec")
	shared.SetLabels(map[string]string{install.WorkspaceMembersAggregationLabel: install.WorkspaceMembersAggregationValue})
	shared.Object["rules"] = []any{map[string]any{"apiGroups": []any{group}, "resources": []any{"widgets"}, "verbs": []any{"list"}}}
	if _, err := kcpAdmin(t, teamCluster).Resource(membersClusterRolesGVR).Create(ctx, shared, metav1.CreateOptions{}); err != nil {
		t.Fatalf("labelling a role into the members' role: %v", err)
	}
	wait(t, "a member listing widgets through the members' role", func(ctx context.Context) (bool, error) {
		_, err := asBob.List(ctx, metav1.ListOptions{})
		return err == nil, err
	})
	wait(t, "a member's Token listing widgets through the members' role", func(ctx context.Context) (bool, error) {
		_, err := asToken.List(ctx, metav1.ListOptions{})
		return err == nil, err
	})

	// Is the caller a member? One review of the marker.
	review := func(user string, extra map[string]any) (bool, error) {
		spec := map[string]any{
			"user": user,
			"resourceAttributes": map[string]any{
				"group": install.WorkspaceMemberGroup, "resource": install.WorkspaceMemberResource, "verb": install.WorkspaceMemberVerb,
			},
		}
		if extra != nil {
			spec["extra"] = extra
		}
		sar := object("authorization.k8s.io/v1", "SubjectAccessReview", "", spec)
		out, err := kcpAdmin(t, teamCluster).Resource(membersReviewsGVR).Create(ctx, sar, metav1.CreateOptions{})
		if err != nil {
			return false, err
		}
		allowed, _, _ := unstructured.NestedBool(out.Object, "status", "allowed")
		return allowed, nil
	}
	bobIdentity := bob.identity(t)
	wait(t, "the marker review allowing a member", func(context.Context) (bool, error) {
		allowed, err := review(bobIdentity, nil)
		if err == nil && !allowed {
			err = fmt.Errorf("%s is not a member", bobIdentity)
		}
		return allowed, err
	})
	outsider := "system:serviceaccount:default:not-a-member"
	if allowed, err := review(outsider, map[string]any{"authentication.kubernetes.io/cluster-name": []any{teamCluster}}); err != nil || allowed {
		t.Errorf("the marker review of a ServiceAccount that is no member: allowed %v, %v", allowed, err)
	}
}
