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
	"fmt"
	"slices"
	"strings"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// AddonUsesRolePrefix names the role, and its binding, by which the server of
// an add-on bound in a team workspace may use there what it claims of the
// other add-ons bound next to it: railgrid:addon-uses:<add-on>.
//
// An add-on reads another add-on's kinds through its own export's virtual
// workspace, and kcp lets it by the claim the workspace accepted. A verb of
// the other add-on is different: kcp forwards it to that add-on's server,
// naming the calling add-on's server as the caller, and that server asks kcp,
// in the workspace, whether the caller may get the object and use the verb
// (sdk/virtualworkspace). Nothing in the workspace's RBAC answers yes for an
// add-on, so every such call was refused. This role is the answer: exactly
// the claims the workspace's binding of the add-on accepted on the API groups
// of the other add-ons bound there, each resource or "<resource>/<verb>"
// with the verbs claimed, plus the workspace's entry gate, which kcp asks of
// an identity of another workspace before anything else.
//
// Binding an add-on is consenting to what it claims, so the role follows the
// claims: a claim the add-on adds later applies here at the next reconcile of
// the workspace, and one it drops, or its unbinding, takes the rule away. It
// grants the add-on's server, as itself, what the add-on declared, and
// nothing of the workspace's members: no impersonation (that is the core
// add-ons' AddonCallersRoleName), no claim on a kind of Kubernetes or of kcp
// (kcp enforces those through the export's virtual workspace, within the
// selector the claim carries), and no claim whose selector narrows it, which
// RBAC cannot express.
//
// The server is the identity kcp names when the add-on calls: an
// organization's add-on runs as the ServiceAccount the hub minted for it
// (extensionsv1alpha1.ServerServiceAccount), a core add-on as default/<name>,
// the one its init made. Both are ServiceAccounts of the add-on's workspace,
// which kcp names system:kcp:serviceaccount:<cluster>:default:<name> in
// another workspace. An identity an author made by hand is not granted.
const AddonUsesRolePrefix = "railgrid:addon-uses:"

// addonUse is what one add-on bound in a workspace may use there of the
// others: its server and the rules.
type addonUse struct {
	addon   string
	subject string
	rules   []rbacv1.PolicyRule
}

// addonUses derives, from a team workspace's add-on bindings, what each
// add-on's server may use of the other add-ons bound there. An add-on that
// claims nothing of them, or that kcp has not bound yet, uses nothing.
func addonUses(bindings []apisv1alpha2.APIBinding) []addonUse {
	type served struct{ group, identity string }
	owners := map[served]string{}
	for i := range bindings {
		binding := &bindings[i]
		if !isAddonBinding(binding) {
			continue
		}
		for _, resource := range binding.Status.BoundResources {
			if resource.Schema.IdentityHash != "" {
				owners[served{resource.Group, resource.Schema.IdentityHash}] = binding.Name
			}
		}
	}
	var out []addonUse
	for i := range bindings {
		binding := &bindings[i]
		if !isAddonBinding(binding) || binding.Status.APIExportClusterName == "" {
			continue
		}
		var rules []rbacv1.PolicyRule
		for _, claim := range binding.Spec.PermissionClaims {
			if claim.State != apisv1alpha2.ClaimAccepted || claim.IdentityHash == "" || !claim.Selector.MatchAll {
				continue
			}
			owner := owners[served{claim.Group, claim.IdentityHash}]
			if owner == "" || owner == binding.Name {
				continue
			}
			verbs := slices.Clone(claim.Verbs)
			slices.Sort(verbs)
			rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{claim.Group}, Resources: []string{claim.Resource}, Verbs: slices.Compact(verbs)})
		}
		if len(rules) == 0 {
			continue
		}
		slices.SortFunc(rules, func(a, b rbacv1.PolicyRule) int {
			return strings.Compare(a.APIGroups[0]+"/"+a.Resources[0], b.APIGroups[0]+"/"+b.Resources[0])
		})
		// The workspace's entry gate, which kcp asks of the server's identity
		// before the review of anything else it does here.
		rules = append([]rbacv1.PolicyRule{{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}}}, rules...)
		out = append(out, addonUse{addon: binding.Name, subject: addonServer(binding.Name, binding.Status.APIExportClusterName), rules: rules})
	}
	return out
}

// isAddonBinding reports whether binding is the hub's binding of an add-on,
// and not one kcp is removing.
func isAddonBinding(binding *apisv1alpha2.APIBinding) bool {
	return binding.Labels[extensionsv1alpha1.AddonLabel] == binding.Name && binding.DeletionTimestamp == nil
}

// addonServer is the server of the add-on addon, whose workspace is the
// logical cluster cluster, as kcp names it in another workspace.
func addonServer(addon, cluster string) string {
	account := addon
	if IsAddonWorkspace(addon) {
		account = extensionsv1alpha1.ServerServiceAccount
	}
	return fmt.Sprintf("system:kcp:serviceaccount:%s:%s:%s", cluster, metav1.NamespaceDefault, account)
}

// syncAddonUses brings the AddonUsesRolePrefix roles and bindings of a team
// workspace to addonUses of its bindings: one role and binding for each
// add-on that uses another there, none for any other. Idempotent.
func (b *Bootstrapper) syncAddonUses(ctx context.Context, orgUUID, wsUUID string) error {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating tenant client for %s/%s: %w", orgUUID, wsUUID, err)
	}
	list, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: extensionsv1alpha1.AddonLabel})
	if err != nil {
		return fmt.Errorf("listing add-on bindings in %s/%s: %w", orgUUID, wsUUID, err)
	}
	bindings := make([]apisv1alpha2.APIBinding, len(list.Items))
	for i := range list.Items {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &bindings[i]); err != nil {
			return fmt.Errorf("decoding APIBinding %s: %w", list.Items[i].GetName(), err)
		}
	}
	return ensureAddonUses(ctx, client, addonUses(bindings))
}

// ensureAddonUses writes uses into the workspace client addresses and
// removes the AddonUsesRolePrefix roles and bindings of every other add-on.
func ensureAddonUses(ctx context.Context, client dynamic.Interface, uses []addonUse) error {
	keep := map[string]bool{}
	for _, use := range uses {
		name := AddonUsesRolePrefix + use.addon
		keep[name] = true
		if err := ensureClusterRole(ctx, client, name, use.rules); err != nil {
			return err
		}
		subject := rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: use.subject}
		if err := ensureClusterRoleBinding(ctx, client, name, name, []rbacv1.Subject{subject}); err != nil {
			return err
		}
	}
	managed := metav1.ListOptions{LabelSelector: managedByLabel + "=hub"}
	for _, gvr := range []struct {
		resource dynamic.NamespaceableResourceInterface
		kind     string
	}{{client.Resource(clusterRoleBindingGVR), "ClusterRoleBinding"}, {client.Resource(clusterRoleGVR), "ClusterRole"}} {
		list, err := gvr.resource.List(ctx, managed)
		if err != nil {
			return fmt.Errorf("listing the hub's %ss: %w", gvr.kind, err)
		}
		for i := range list.Items {
			name := list.Items[i].GetName()
			if !strings.HasPrefix(name, AddonUsesRolePrefix) || keep[name] {
				continue
			}
			if err := gvr.resource.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("deleting %s %s of an add-on that uses nothing here now: %w", gvr.kind, name, err)
			}
		}
	}
	return nil
}
