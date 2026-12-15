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

package organization

import (
	"context"
	"strings"
	"testing"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
)

// addonWithServer is the stored Workspace of an add-on alice asked for, whose
// server runs in the team workspace target.
func addonWithServer(target string) *tenancyv1alpha1.Workspace {
	return newWorkspace("o1", "addon-x", func(ws *tenancyv1alpha1.Workspace) {
		ws.Spec.Type = tenancyv1alpha1.WorkspaceTypeAddon
		ws.Spec.Creator = "alice"
		ws.Spec.AddonServer = &tenancyv1alpha1.WorkspaceAddonServer{Workspace: target}
	})
}

func serverCondition(t *testing.T, h *harness) *metav1.Condition {
	t.Helper()
	var ws tenancyv1alpha1.Workspace
	if err := h.get(&ws, "addon-x"); err != nil {
		t.Fatal(err)
	}
	return apimeta.FindStatusCondition(ws.Status.Conditions, tenancyv1alpha1.WorkspaceConditionAddonServerKubeconfig)
}

// An add-on workspace gets its server's identity and kubeconfig; asked for
// with a server workspace its creator administers, the kubeconfig is copied
// there, follows who administers it, and goes with the add-on.
func TestAddonServerKubeconfig(t *testing.T) {
	h := newHarness(t, newOrg("o1"), newWorkspace("o1", "w1", ready("cluster-w1")), addonWithServer("w1"),
		newUser("alice"), newMember("o1", "w1", "alice", tenancyv1alpha1.MembershipRoleAdmin))
	h.kcp.workspaces["o1/w1"] = true
	h.r.kubeconfig = kubeconfig.Options{ExternalURL: "https://kcp.example.dev/", OIDCIssuerURL: "https://idp.example.dev", OIDCClientID: "console"}

	if _, err := h.reconcileWorkspace("addon-x"); err != nil {
		t.Fatal(err)
	}
	stored := h.kcp.serverConfigs["o1/addon-x"]
	config, err := clientcmd.Load([]byte(stored))
	if err != nil {
		t.Fatalf("the stored kubeconfig: %v\n%s", err, stored)
	}
	current := config.Contexts[config.CurrentContext]
	if server := config.Clusters[current.Cluster].Server; server != "https://kcp.example.dev/clusters/cluster-addon-x" {
		t.Errorf("the kubeconfig addresses %s, want the add-on workspace at kcp's public address", server)
	}
	if user := config.AuthInfos[current.AuthInfo]; user.Token != "token-addon-x" || user.Exec != nil {
		t.Errorf("the kubeconfig signs in as %+v, want the server's token", user)
	}
	if got := h.kcp.copies(); len(got) != 1 || got["o1/w1/addon-x"] != stored {
		t.Fatalf("copies: %v", got)
	}
	cond := serverCondition(t, h)
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Message != extensionsv1alpha1.ServerKubeconfigSecretName("addon-x") {
		t.Fatalf("condition: %+v", cond)
	}

	// A change to who administers w1 reaches the add-on.
	var m tenancyv1alpha1.Membership
	if err := h.get(&m, tenancyv1alpha1.MembershipName("o1", "w1", "alice")); err != nil {
		t.Fatal(err)
	}
	mapped := h.r.mapMembershipToWorkspaces(context.Background(), &m)
	if len(mapped) != 2 || mapped[1].Name != "addon-x" {
		t.Fatalf("a membership of w1 maps to %v, want w1 and addon-x", mapped)
	}

	// alice is demoted: the copy goes.
	m.Spec.Role = tenancyv1alpha1.MembershipRoleMember
	if err := h.client.Update(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	access := &accessReconciler{Reconciler: h.r}
	if _, err := access.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "addon-x"}}); err != nil {
		t.Fatal(err)
	}
	if got := h.kcp.copies(); len(got) != 0 {
		t.Fatalf("copies after the creator was demoted: %v", got)
	}
	if cond := serverCondition(t, h); cond.Status != metav1.ConditionFalse || cond.Reason != reasonServerNotPermitted {
		t.Fatalf("condition: %+v", cond)
	}

	// An admin of the organization administers every workspace of it.
	if err := h.client.Create(context.Background(), newMember("o1", "", "alice", tenancyv1alpha1.MembershipRoleAdmin)); err != nil {
		t.Fatal(err)
	}
	if _, err := access.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "addon-x"}}); err != nil {
		t.Fatal(err)
	}
	if got := h.kcp.copies(); len(got) != 1 {
		t.Fatalf("copies for an organization admin: %v", got)
	}

	// Deleting the request removes the copy before the add-on workspace.
	var ws tenancyv1alpha1.Workspace
	if err := h.get(&ws, "addon-x"); err != nil {
		t.Fatal(err)
	}
	deleted(t, h, &ws)
	if _, err := h.reconcileWorkspace("addon-x"); err != nil {
		t.Fatal(err)
	}
	if got := h.kcp.copies(); len(got) != 0 {
		t.Fatalf("copies after the request was deleted: %v", got)
	}
}

// The copy lands only in a Ready team workspace of the same organization.
func TestAddonServerKubeconfigRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		extra        []*tenancyv1alpha1.Workspace
		taken        bool
		reason, want string
	}{
		{name: "an add-on workspace", target: "addon-y", reason: reasonServerNotPermitted, want: "not a team workspace"},
		{name: "no such workspace", target: "w9", reason: reasonServerNotPermitted, want: "has no workspace w9"},
		{name: "another organization's", target: "w2", extra: []*tenancyv1alpha1.Workspace{newWorkspace("o2", "w2", ready("cluster-w2"))},
			reason: reasonServerNotPermitted, want: "has no workspace w2"},
		{name: "not administered", target: "w3", extra: []*tenancyv1alpha1.Workspace{newWorkspace("o1", "w3", ready("cluster-w3"))},
			reason: reasonServerNotPermitted, want: "does not administer"},
		{name: "a Secret of the name is somebody's", target: "w1", taken: true, reason: reasonServerSecretTaken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, newOrg("o1"), newOrg("o2"), newWorkspace("o1", "w1", ready("cluster-w1")), addonWithServer(tc.target),
				newUser("alice"), newMember("o1", "w1", "alice", tenancyv1alpha1.MembershipRoleAdmin), newMember("o2", "", "alice", tenancyv1alpha1.MembershipRoleAdmin))
			for _, ws := range tc.extra {
				if err := h.client.Create(context.Background(), ws); err != nil {
					t.Fatal(err)
				}
			}
			h.kcp.copyTaken = tc.taken
			if _, err := h.reconcileWorkspace("addon-x"); err != nil {
				t.Fatal(err)
			}
			if got := h.kcp.copies(); len(got) != 0 {
				t.Fatalf("copies: %v", got)
			}
			if h.kcp.serverConfigs["o1/addon-x"] == "" {
				t.Error("the add-on workspace has no kubeconfig of its server")
			}
			cond := serverCondition(t, h)
			if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != tc.reason || !strings.Contains(cond.Message, tc.want) {
				t.Fatalf("condition: %+v", cond)
			}
		})
	}
}

// Without a server workspace the identity is kept, and nothing is copied.
func TestAddonServerKubeconfigWithoutServer(t *testing.T) {
	h := newHarness(t, newOrg("o1"), newWorkspace("o1", "addon-x", func(ws *tenancyv1alpha1.Workspace) {
		ws.Spec.Type = tenancyv1alpha1.WorkspaceTypeAddon
	}))
	if _, err := h.reconcileWorkspace("addon-x"); err != nil {
		t.Fatal(err)
	}
	if h.kcp.serverTokens["o1/addon-x"] == "" || h.kcp.serverConfigs["o1/addon-x"] == "" || len(h.kcp.copies()) != 0 {
		t.Fatalf("tokens %v, kubeconfigs %v, copies %v", h.kcp.serverTokens, h.kcp.serverConfigs, h.kcp.copies())
	}
	if cond := serverCondition(t, h); cond != nil {
		t.Fatalf("condition without a server: %+v", cond)
	}
	// A team workspace has no server.
	h2 := newHarness(t, newOrg("o1"), newWorkspace("o1", "w1"))
	if _, err := h2.reconcileWorkspace("w1"); err != nil {
		t.Fatal(err)
	}
	if len(h2.kcp.serverTokens) != 0 {
		t.Fatalf("a team workspace got a server identity: %v", h2.kcp.serverTokens)
	}
}

// The server's kubeconfig carries kcp's shards' certificate authority, when
// the hub has one, in a cluster no context names: the server verifies the
// shard addresses of its export's endpoint slice against it.
func TestAddonServerKubeconfigShardsCA(t *testing.T) {
	ca := "-----BEGIN CERTIFICATE-----\nshards\n-----END CERTIFICATE-----\n"
	for _, tc := range []struct {
		name string
		ca   []byte
	}{
		{name: "with the shards' CA", ca: []byte(ca)},
		{name: "without one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, newOrg("o1"), newWorkspace("o1", "addon-x", func(ws *tenancyv1alpha1.Workspace) {
				ws.Spec.Type = tenancyv1alpha1.WorkspaceTypeAddon
			}))
			h.r.kubeconfig = kubeconfig.Options{ExternalURL: "https://kcp.example.dev/", ShardsCAData: tc.ca}
			if _, err := h.reconcileWorkspace("addon-x"); err != nil {
				t.Fatal(err)
			}
			stored := h.kcp.serverConfigs["o1/addon-x"]
			config, err := clientcmd.Load([]byte(stored))
			if err != nil {
				t.Fatalf("the stored kubeconfig: %v\n%s", err, stored)
			}
			current := config.Contexts[config.CurrentContext]
			if got := config.Clusters[current.Cluster]; len(got.CertificateAuthorityData) != 0 {
				t.Errorf("the current cluster trusts %q, want the system roots", got.CertificateAuthorityData)
			}
			shards := config.Clusters[extensionsv1alpha1.ServerKubeconfigShardsCluster]
			if tc.ca == nil {
				if shards != nil {
					t.Fatalf("a shards cluster without a CA: %+v", shards)
				}
				return
			}
			if shards == nil || string(shards.CertificateAuthorityData) != ca {
				t.Fatalf("shards cluster: %+v", shards)
			}
			if current.Cluster == extensionsv1alpha1.ServerKubeconfigShardsCluster {
				t.Errorf("the current context uses the shards cluster")
			}
		})
	}
}
