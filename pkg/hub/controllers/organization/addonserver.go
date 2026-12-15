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
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

// Reasons of the AddonServerKubeconfig condition.
const (
	reasonServerKubeconfigWritten = "Written"
	// reasonServerNotPermitted: the creator of the add-on workspace does not
	// administer the workspace spec.addonServer names, or it is none of the
	// organization's team workspaces.
	reasonServerNotPermitted = "NotPermitted"
	// reasonServerSecretTaken: a Secret of the copy's name is somebody
	// else's.
	reasonServerSecretTaken = "SecretTaken"
)

// syncAddonServer keeps the server identity of the add-on workspace ws, whose
// logical cluster is cluster: its ServiceAccount and token, and its
// kubeconfig in the add-on workspace (pkg/hub/kcp addonserver.go). With
// spec.addonServer it copies the kubeconfig into the team workspace that
// names, while the add-on workspace's creator administers it, and removes the
// copy once they do not. The copy's state is ws's AddonServerKubeconfig
// condition. Idempotent; a team workspace's is a no-op.
func (r *Reconciler) syncAddonServer(ctx context.Context, ws *tenancyv1alpha1.Workspace, cluster string) error {
	if !kcp.IsAddonWorkspace(ws.Name) || cluster == "" {
		return nil
	}
	org := ws.Spec.Organization
	token, err := r.provisioner.EnsureAddonServerToken(ctx, org, ws.Name)
	if err != nil {
		return fmt.Errorf("the add-on's server identity: %w", err)
	}
	options := r.kubeconfig
	// The server signs in as its ServiceAccount whatever people sign in with.
	options.OIDCIssuerURL, options.OIDCClientID, options.OIDCScopes = "", "", nil
	// The server watches its export on each shard directly, at the address
	// the endpoint slice names: it needs the shards' certificate authority.
	options.ShardsCluster = extensionsv1alpha1.ServerKubeconfigShardsCluster
	config, err := options.Write(ws.Name, cluster, token)
	if err != nil {
		return fmt.Errorf("writing the add-on server's kubeconfig: %w", err)
	}
	if err := r.provisioner.WriteAddonServerKubeconfig(ctx, org, ws.Name, config); err != nil {
		return fmt.Errorf("storing the add-on server's kubeconfig: %w", err)
	}
	if ws.Spec.AddonServer == nil {
		return nil
	}

	target := ws.Spec.AddonServer.Workspace
	secret := extensionsv1alpha1.ServerKubeconfigSecretName(ws.Name)
	condition := metav1.Condition{
		Type: tenancyv1alpha1.WorkspaceConditionAddonServerKubeconfig, Status: metav1.ConditionTrue,
		Reason: reasonServerKubeconfigWritten, Message: secret, ObservedGeneration: ws.Generation,
	}
	why, err := r.serverRefusal(ctx, ws, target)
	if err != nil {
		return err
	}
	if why != "" {
		if err := r.provisioner.RemoveAddonServerKubeconfig(ctx, org, target, ws.Name); err != nil {
			return fmt.Errorf("removing the add-on server's kubeconfig from %s: %w", target, err)
		}
		condition.Status, condition.Reason, condition.Message = metav1.ConditionFalse, reasonServerNotPermitted, why
	} else if err := r.provisioner.CopyAddonServerKubeconfig(ctx, org, target, ws.Name, config); err != nil {
		var taken *kcp.KubeconfigSecretRefused
		if !errors.As(err, &taken) {
			return fmt.Errorf("copying the add-on server's kubeconfig to %s: %w", target, err)
		}
		condition.Status, condition.Reason, condition.Message = metav1.ConditionFalse, reasonServerSecretTaken, taken.Error()
	}
	if !apimeta.SetStatusCondition(&ws.Status.Conditions, condition) {
		return nil
	}
	return r.client.Status().Update(ctx, ws)
}

// serverRefusal says why the server of the add-on workspace ws may not have
// its kubeconfig in the workspace target: empty when it may. It may when
// target is a team workspace of the same organization, Ready, and the add-on
// workspace's creator is an admin of it or of the organization.
func (r *Reconciler) serverRefusal(ctx context.Context, ws *tenancyv1alpha1.Workspace, target string) (string, error) {
	org := ws.Spec.Organization
	if kcp.IsAddonWorkspace(target) {
		return fmt.Sprintf("%s is an add-on's workspace, not a team workspace", target), nil
	}
	var team tenancyv1alpha1.Workspace
	err := r.reader().Get(ctx, types.NamespacedName{Name: target}, &team)
	if apierrors.IsNotFound(err) || (err == nil && (team.Spec.Organization != org || team.DeletionTimestamp != nil)) {
		return fmt.Sprintf("the organization has no workspace %s", target), nil
	}
	if err != nil {
		return "", err
	}
	if team.Status.Phase == tenancyv1alpha1.WorkspacePhaseFailed {
		return fmt.Sprintf("the workspace %s was refused", target), nil
	}
	if team.Status.ClusterName == "" {
		return "", fmt.Errorf("the workspace %s is not provisioned yet", target)
	}
	if ws.Spec.Creator == "" {
		return "the add-on has no creator to administer the workspace", nil
	}
	var memberships tenancyv1alpha1.MembershipList
	if err := r.reader().List(ctx, &memberships, client.MatchingLabels{
		tenancyv1alpha1.MembershipOrganizationLabel: org,
		tenancyv1alpha1.MembershipUserLabel:         ws.Spec.Creator,
	}); err != nil {
		return "", fmt.Errorf("listing the creator's memberships: %w", err)
	}
	for _, m := range memberships.Items {
		if m.DeletionTimestamp == nil && m.Spec.Organization == org && m.Spec.User == ws.Spec.Creator &&
			m.Spec.Role == tenancyv1alpha1.MembershipRoleAdmin && (m.Spec.Workspace == target || m.Spec.Workspace == "") {
			return "", nil
		}
	}
	return fmt.Sprintf("%s does not administer the workspace %s", ws.Spec.Creator, target), nil
}

// removeAddonServerCopy deletes the copy of the server's kubeconfig of the
// add-on workspace ws, which is being deleted.
func (r *Reconciler) removeAddonServerCopy(ctx context.Context, ws *tenancyv1alpha1.Workspace) error {
	if !kcp.IsAddonWorkspace(ws.Name) || ws.Spec.AddonServer == nil {
		return nil
	}
	if err := r.provisioner.RemoveAddonServerKubeconfig(ctx, ws.Spec.Organization, ws.Spec.AddonServer.Workspace, ws.Name); err != nil {
		return fmt.Errorf("removing the add-on server's kubeconfig from %s: %w", ws.Spec.AddonServer.Workspace, err)
	}
	return nil
}

// addonServersIn maps the team workspace wsUUID of org to the add-on
// workspaces whose server runs there: a change to who administers it decides
// whether they keep their kubeconfig in it.
func (r *Reconciler) addonServersIn(ctx context.Context, org, wsUUID string) []reconcile.Request {
	var list tenancyv1alpha1.WorkspaceList
	if err := r.client.List(ctx, &list, client.MatchingLabels{tenancyv1alpha1.MembershipOrganizationLabel: org}); err != nil {
		return nil
	}
	var out []reconcile.Request
	for i := range list.Items {
		ws := &list.Items[i]
		if kcp.IsAddonWorkspace(ws.Name) && ws.Spec.AddonServer != nil && ws.Spec.AddonServer.Workspace == wsUUID {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: ws.Name}})
		}
	}
	return out
}
