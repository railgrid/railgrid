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
	"errors"
	"fmt"
	"strings"
	"time"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	"github.com/railgrid/railgrid/config/kcp"
)

// What the hub keeps in a workspace of an organization (the tenant-admin,
// tools and add-on callers roles and their bindings, the claims its add-on
// bindings accept, the WorkspaceSeeds and the Tokens) is derived from the
// workspace's own objects, and is reconciled per workspace by
// pkg/hub/controllers/addonroles. That controller reaches the workspaces
// through HubExportName: an export of system:controllers that serves no kind
// and that the `workspace` and `addon` WorkspaceTypes bind into every
// workspace of theirs. Its claims make its virtual workspace serve each
// workspace's APIBindings, APIExports and Token ServiceAccounts, which are the
// events a workspace is reconciled on. kcp creates a WorkspaceType's default binding
// with every claim of the export accepted; ReconcileWorkspace keeps them
// accepted when the export claims more later. A workspace made before its
// type carried the binding gets it from EnsureHubBinding, called by whoever
// reconciles the workspace itself.
//
// The writes go to the workspace by its logical cluster with the hub's own
// credential, like every other write of this package.

// HubExportName is the hub's own export in system:controllers.
const HubExportName = "hub.railgrid.ai"

// hubExportFile is the embedded copy of the export (config/kcp).
const hubExportFile = "apiexport-hub.railgrid.ai.yaml"

var logicalClusterGVR = schema.GroupVersionResource{
	Group: "core.kcp.io", Version: "v1alpha1", Resource: "logicalclusters",
}

// hubBindingClaims is what the hub accepts on its binding in a workspace:
// exactly the claims of the embedded export, so the two cannot drift.
func hubBindingClaims() ([]apisv1alpha2.AcceptablePermissionClaim, error) {
	raw, err := kcp.ExportsFS.ReadFile(hubExportFile)
	if err != nil {
		return nil, fmt.Errorf("reading embedded %s: %w", hubExportFile, err)
	}
	var export apisv1alpha2.APIExport
	if err := yaml.Unmarshal(raw, &export); err != nil {
		return nil, fmt.Errorf("decoding embedded %s: %w", hubExportFile, err)
	}
	return acceptedClaims(export.Spec.PermissionClaims), nil
}

// acceptedClaims accepts claims as an export declares them, each within the
// selector the export proposes, or all objects without one.
func acceptedClaims(claims []apisv1alpha2.PermissionClaim) []apisv1alpha2.AcceptablePermissionClaim {
	out := make([]apisv1alpha2.AcceptablePermissionClaim, 0, len(claims))
	for _, claim := range claims {
		selector := apisv1alpha2.PermissionClaimSelector{MatchAll: true}
		if claim.DefaultSelector != nil {
			selector = *claim.DefaultSelector
		}
		out = append(out, apisv1alpha2.AcceptablePermissionClaim{
			ScopedPermissionClaim: apisv1alpha2.ScopedPermissionClaim{
				// The whole claim, defaultSelector included: kcp copies it so
				// into a binding it makes, and a binding written without it
				// would be rewritten for nothing.
				PermissionClaim: apisv1alpha2.PermissionClaim{
					GroupResource:   claim.GroupResource,
					Verbs:           append([]string(nil), claim.Verbs...),
					IdentityHash:    claim.IdentityHash,
					DefaultSelector: claim.DefaultSelector.DeepCopy(),
				},
				Selector: selector,
			},
			State: apisv1alpha2.ClaimAccepted,
		})
	}
	return out
}

// ensureHubBindingClaims accepts desired on the workspace's binding of the
// hub export. kcp names a binding a WorkspaceType made, so it is found by the
// export it references. A workspace without one is not the hub's to watch,
// and there is nothing to do.
func ensureHubBindingClaims(ctx context.Context, client dynamic.Interface, desired []apisv1alpha2.AcceptablePermissionClaim) error {
	list, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing APIBindings: %w", err)
	}
	for i := range list.Items {
		binding := &list.Items[i]
		if binding.GetDeletionTimestamp() != nil {
			continue
		}
		if ref := bindingExport(binding); ref.Path != systemControllersPath || ref.Name != HubExportName {
			continue
		}
		if err := syncBindingClaims(ctx, client, binding.GetName(), desired); err != nil {
			return fmt.Errorf("accepting the claims of the hub's binding %s: %w", binding.GetName(), err)
		}
	}
	return nil
}

// EnsureHubBinding gives the workspace wsUUID of organization orgUUID (a
// team workspace or an add-on workspace) the hub's binding, with the
// export's claims accepted, when it has none: a workspace made before its
// WorkspaceType carried the binding. Without it the hub does not watch the
// workspace and keeps nothing there. Idempotent; a binding kcp made is found
// by the export it references, whatever its name.
func (b *Bootstrapper) EnsureHubBinding(ctx context.Context, orgUUID, wsUUID string) error {
	if orgUUID == "" || wsUUID == "" {
		return fmt.Errorf("EnsureHubBinding: orgUUID and wsUUID are required")
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating workspace client: %w", err)
	}
	claims, err := hubBindingClaims()
	if err != nil {
		return err
	}
	return ensureHubBinding(ctx, client, claims)
}

func ensureHubBinding(ctx context.Context, client dynamic.Interface, claims []apisv1alpha2.AcceptablePermissionClaim) error {
	list, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing APIBindings: %w", err)
	}
	for i := range list.Items {
		if ref := bindingExport(&list.Items[i]); ref.Path == systemControllersPath && ref.Name == HubExportName {
			return nil
		}
	}
	binding, err := toUnstructured(&apisv1alpha2.APIBinding{
		TypeMeta:   metav1.TypeMeta{APIVersion: apisv1alpha2.SchemeGroupVersion.String(), Kind: "APIBinding"},
		ObjectMeta: metav1.ObjectMeta{Name: HubExportName},
		Spec: apisv1alpha2.APIBindingSpec{
			Reference: apisv1alpha2.BindingReference{
				Export: &apisv1alpha2.ExportBindingReference{Path: systemControllersPath, Name: HubExportName},
			},
			PermissionClaims: claims,
		},
	})
	if err != nil {
		return err
	}
	if _, err := client.Resource(apiBindingGVR).Create(ctx, binding, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating the hub's APIBinding: %w", err)
	}
	return nil
}

// TeamWorkspaceClusters returns the logical cluster of every team workspace
// of every organization that is not being deleted. It is what a seed's
// deletion checks against the workspaces the hub watches, once, before it
// lets the seed go.
func (b *Bootstrapper) TeamWorkspaceClusters(ctx context.Context) ([]string, error) {
	tenants, err := dynamic.NewForConfig(configForPath(b.config, tenantsParentPath))
	if err != nil {
		return nil, fmt.Errorf("creating tenants client: %w", err)
	}
	orgs, err := tenants.Resource(workspaceGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing organization workspaces: %w", err)
	}
	var out []string
	for i := range orgs.Items {
		if orgs.Items[i].GetDeletionTimestamp() != nil {
			continue
		}
		org, err := dynamic.NewForConfig(configForPath(b.config, orgPath(orgs.Items[i].GetName())))
		if err != nil {
			return nil, err
		}
		children, err := org.Resource(workspaceGVR).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("listing the workspaces of organization %s: %w", orgs.Items[i].GetName(), err)
		}
		for j := range children.Items {
			ws := &children.Items[j]
			cluster, _, _ := unstructured.NestedString(ws.Object, "spec", "cluster")
			if ws.GetName() == addonsWorkspaceName || ws.GetDeletionTimestamp() != nil || cluster == "" {
				continue
			}
			out = append(out, cluster)
		}
	}
	return out, nil
}

// ResolveClusterPath returns the workspace path of a logical cluster, read
// from the kcp.io/path annotation kcp keeps on its LogicalCluster.
func (b *Bootstrapper) ResolveClusterPath(ctx context.Context, cluster string) (string, error) {
	client, err := dynamic.NewForConfig(configForPath(b.config, cluster))
	if err != nil {
		return "", fmt.Errorf("creating cluster client for %s: %w", cluster, err)
	}
	path, _, err := resolveClusterPath(ctx, client, cluster)
	return path, err
}

// resolveClusterPath reads the path of the logical cluster client targets.
// gone reports a cluster that is not there or is being deleted: nothing is
// written into it any more.
func resolveClusterPath(ctx context.Context, client dynamic.Interface, cluster string) (path string, gone bool, err error) {
	lc, err := client.Resource(logicalClusterGVR).Get(ctx, "cluster", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", true, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("reading the LogicalCluster of %s: %w", cluster, err)
	}
	if lc.GetDeletionTimestamp() != nil {
		return "", true, nil
	}
	path = strings.TrimSpace(lc.GetAnnotations()["kcp.io/path"])
	if path == "" {
		return "", false, fmt.Errorf("the LogicalCluster of %s carries no kcp.io/path", cluster)
	}
	return path, false, nil
}

// splitWorkspacePath splits the path of a workspace of an organization into
// the organization and the workspace: root:railgrid:tenants:<org>:<ws> for a
// team workspace, root:railgrid:tenants:<org>:addons:<addon-…> for an add-on
// workspace. Any other path is not one.
func splitWorkspacePath(path string) (orgUUID, wsUUID string, ok bool) {
	rest, found := strings.CutPrefix(path, tenantsParentPath+":")
	if !found {
		return "", "", false
	}
	parts := strings.Split(rest, ":")
	switch {
	case len(parts) == 2 && parts[0] != "" && parts[1] != "" && parts[1] != addonsWorkspaceName && !IsAddonWorkspace(parts[1]):
		return parts[0], parts[1], true
	case len(parts) == 3 && parts[0] != "" && parts[1] == addonsWorkspaceName && IsAddonWorkspace(parts[2]):
		return parts[0], parts[2], true
	}
	return "", "", false
}

// ReconcileWorkspace brings what the hub keeps in the workspace of logical
// cluster cluster to the workspace's objects as they are now: the claims of
// the hub's binding, then, in a team workspace, the WorkspaceSeeds (applied,
// and pruned of what they no longer declare), the exports and the claims of
// its add-on bindings and its roles; in an add-on workspace, the authors'
// role and the bindings of the add-ons it requires (syncAddonRequirements).
// Tokens are ReconcileWorkspaceTokens'. A core add-on's workspace gets the
// claims of the hub's binding, which is what lets the hub watch its
// APIExport, and the bindings of what it requires; one that is gone
// or being deleted gets nothing written. Idempotent; every part is
// attempted and every failure returned, so a caller retries the whole of it.
func (b *Bootstrapper) ReconcileWorkspace(ctx context.Context, cluster string) error {
	if cluster == "" {
		return fmt.Errorf("ReconcileWorkspace: cluster is required")
	}
	client, err := dynamic.NewForConfig(configForPath(b.config, cluster))
	if err != nil {
		return fmt.Errorf("creating cluster client for %s: %w", cluster, err)
	}
	path, gone, err := resolveClusterPath(ctx, client, cluster)
	if err != nil || gone {
		return err
	}
	claims, err := hubBindingClaims()
	if err != nil {
		return err
	}
	if err := ensureHubBindingClaims(ctx, client, claims); err != nil {
		return err
	}
	if _, _, ok := addonWorkspaceOf(path); ok {
		// An add-on workspace, a core one too: the bindings of the add-ons
		// it requires, one of which may be what changed.
		errs := []error{b.syncAddonRequirements(ctx, client, path)}
		if orgUUID, wsUUID, ok := splitWorkspacePath(path); ok {
			errs = append(errs, b.syncWorkspaceRoles(ctx, orgUUID, wsUUID))
		}
		return errors.Join(errs...)
	}
	orgUUID, wsUUID, ok := splitWorkspacePath(path)
	if !ok {
		return nil
	}
	var errs []error
	seeds, err := b.ListWorkspaceSeeds(ctx)
	if err == nil {
		eligible := func(ctx context.Context, after time.Time) (bool, error) {
			return b.initialWorkspaceEligible(ctx, orgUUID, wsUUID, after)
		}
		err = syncWorkspaceSeeds(ctx, client, seeds, b.getWorkspaceSeed, eligible, b.resolveSeedAddons)
	}
	if err != nil {
		errs = append(errs, fmt.Errorf("seeds: %w", err))
	}
	if err := b.syncWorkspaceRoles(ctx, orgUUID, wsUUID); err != nil {
		errs = append(errs, fmt.Errorf("roles: %w", err))
	}
	return errors.Join(errs...)
}

// ReconcileWorkspaceTokens brings the Tokens of the team workspace of
// logical cluster cluster to their ServiceAccounts (syncTokens). It is apart
// from ReconcileWorkspace so that a Token being created never waits behind
// seed and role work. Nothing is written into a cluster that is gone or
// being deleted, or that is no team workspace.
func (b *Bootstrapper) ReconcileWorkspaceTokens(ctx context.Context, cluster string) error {
	if cluster == "" {
		return fmt.Errorf("ReconcileWorkspaceTokens: cluster is required")
	}
	config := configForPath(b.config, cluster)
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return fmt.Errorf("creating cluster client for %s: %w", cluster, err)
	}
	path, gone, err := resolveClusterPath(ctx, client, cluster)
	if err != nil || gone {
		return err
	}
	if _, wsUUID, ok := splitWorkspacePath(path); !ok || IsAddonWorkspace(wsUUID) {
		return nil
	}
	kube, err := kubernetes.NewForConfig(config)
	if err != nil {
		return fmt.Errorf("creating cluster client for %s: %w", cluster, err)
	}
	mark, err := b.tokenMarker(ctx)
	if err != nil {
		return err
	}
	return syncTokens(ctx, kube, client, mark)
}

// PruneWorkspaceSeed removes from the workspace of logical cluster cluster
// everything seed created there: its objects, then its bindings. It is what
// a WorkspaceSeed being deleted waits for, in every workspace. A cluster that
// is gone holds nothing. Idempotent.
func (b *Bootstrapper) PruneWorkspaceSeed(ctx context.Context, cluster string, seed *managementv1alpha1.WorkspaceSeed) error {
	if cluster == "" || seed == nil {
		return fmt.Errorf("PruneWorkspaceSeed: cluster and seed are required")
	}
	client, err := dynamic.NewForConfig(configForPath(b.config, cluster))
	if err != nil {
		return fmt.Errorf("creating cluster client for %s: %w", cluster, err)
	}
	if _, err := client.Resource(logicalClusterGVR).Get(ctx, "cluster", metav1.GetOptions{}); apierrors.IsNotFound(err) {
		return nil
	}
	return pruneSeed(ctx, client, seed)
}
