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
	stderrors "errors"
	"fmt"

	"k8s.io/apimachinery/pkg/types"

	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

// EnsureOrgWorkspace creates a kcp Workspace at root:railgrid:tenants:{orgUUID}
// of type `organization` (see config/kcp/workspacetype-organization.yaml).
// Idempotent: returns nil on AlreadyExists. Blocks until the workspace is
// Ready so callers can immediately patch the corresponding Organization
// CR's status.
//
// Per docs/organizations.md decision O-10, Org workspaces are hub-mediated
// only — tenants never receive a kubeconfig pointing here. This method is
// invoked from the Organization bootstrap controller with the hub's own
// admin config; no per-User RBAC is granted inside the workspace.
//
// The "organization" WorkspaceType's defaultAPIBindings bring
// tenants.railgrid.ai (Organization, Membership)
// and tenancy.kcp.io (Workspace for child team-workspace creation in
// PR #3) into the Org workspace.
func (b *Bootstrapper) EnsureOrgWorkspace(ctx context.Context, orgUUID string) error {
	logger := klog.FromContext(ctx).WithValues("orgUUID", orgUUID)
	orgsClient, err := dynamic.NewForConfig(b.OrgsConfig())
	if err != nil {
		return fmt.Errorf("creating orgs client: %w", err)
	}

	ws := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "tenancy.kcp.io/v1alpha1",
			"kind":       "Workspace",
			"metadata": map[string]interface{}{
				"name": orgUUID,
			},
			"spec": map[string]interface{}{
				"type": map[string]interface{}{
					"name": "organization",
					"path": "root:railgrid",
				},
			},
		},
	}

	if _, err := orgsClient.Resource(workspaceGVR).Create(ctx, ws, metav1.CreateOptions{}); err != nil {
		if !errors.IsAlreadyExists(err) {
			return fmt.Errorf("creating Organization workspace %s: %w", orgUUID, err)
		}
		logger.V(4).Info("Organization workspace already exists")
	} else {
		logger.Info("Created Organization workspace")
	}

	if err := waitForWorkspaceReady(ctx, orgsClient, orgUUID); err != nil {
		return fmt.Errorf("waiting for Organization workspace %s: %w", orgUUID, err)
	}
	return nil
}

// GetOrgClusterName returns the kcp logical cluster name of an Organization
// workspace at root:railgrid:tenants:{orgUUID} once it is Ready. The cluster
// name is what status.workspaceCluster on the Organization CR can record
// for observers that need the canonical kcp identifier rather than the
// human-readable path.
func (b *Bootstrapper) GetOrgClusterName(ctx context.Context, orgUUID string) (string, error) {
	orgsClient, err := dynamic.NewForConfig(b.OrgsConfig())
	if err != nil {
		return "", fmt.Errorf("creating orgs client: %w", err)
	}
	ws, err := orgsClient.Resource(workspaceGVR).Get(ctx, orgUUID, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("getting Organization workspace %s: %w", orgUUID, err)
	}
	clusterName, _, _ := unstructured.NestedString(ws.Object, "spec", "cluster")
	if clusterName == "" {
		return "", fmt.Errorf("organization workspace %s has no spec.cluster", orgUUID)
	}
	return clusterName, nil
}

// EnsureOrgMembership creates a Membership CR inside the Organization
// workspace at root:railgrid:tenants:{orgUUID} granting the given User the
// given role at scope=org. Idempotent — returns nil if a Membership with
// the same metadata.name already exists, regardless of role drift (an
// admin demoting a member is owned by a separate Role-patch endpoint
// per O-12 and never comes through this path).
//
// metadata.name = userName so the existence check is a cheap Get on a
// known key, not a List+filter. PR #4 ships only the bootstrap path
// (personal-Org admin Membership for the User); manual Org membership
// management lands in PR #10.
func (b *Bootstrapper) EnsureOrgMembership(ctx context.Context, orgUUID, userName, role string) error {
	if userName == "" {
		return fmt.Errorf("EnsureOrgMembership: userName is required")
	}
	if role != "admin" && role != "member" {
		return fmt.Errorf("EnsureOrgMembership: invalid role %q (want admin or member)", role)
	}

	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return fmt.Errorf("creating org workspace client: %w", err)
	}

	membership := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "tenants.railgrid.ai/v1alpha1",
			"kind":       "Membership",
			"metadata": map[string]interface{}{
				"name": userName,
			},
			"spec": map[string]interface{}{
				"user":  userName,
				"scope": "org",
				"role":  role,
			},
		},
	}

	if _, err := orgClient.Resource(membershipGVR).Create(ctx, membership, metav1.CreateOptions{}); err != nil {
		if errors.IsAlreadyExists(err) {
			return nil
		}
		return fmt.Errorf("creating Membership for %s in org %s: %w", userName, orgUUID, err)
	}
	return nil
}

// EnsureChildWorkspace materializes a kcp Workspace at
// root:railgrid:tenants:{orgUUID}:{wsUUID} of type `workspace` (see
// config/kcp/workspacetype-workspace.yaml). Used by the organization
// bootstrap controller to create the User's default team Workspace
// inside their personal Org so the portal can pin a default
// X-Railgrid-Workspace header. Idempotent: returns nil on AlreadyExists
// and blocks until the workspace reports Ready.
//
// The hub-mediated rule from O-10 only applies to the Organization
// workspace itself; the child team Workspace IS tenant-accessible.
// This method is invoked from the org bootstrap controller with the
// hub's admin credentials so the WorkspaceType admission's bind check
// against tenants.railgrid.ai passes (same chain that already
// powers EnsureOrgWorkspace).
func (b *Bootstrapper) EnsureChildWorkspace(ctx context.Context, orgUUID, wsUUID string) error {
	if orgUUID == "" || wsUUID == "" {
		return fmt.Errorf("EnsureChildWorkspace: orgUUID and wsUUID are required")
	}
	logger := klog.FromContext(ctx).WithValues("orgUUID", orgUUID, "wsUUID", wsUUID)

	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return fmt.Errorf("creating org workspace client: %w", err)
	}

	ws := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "tenancy.kcp.io/v1alpha1",
			"kind":       "Workspace",
			"metadata": map[string]interface{}{
				"name": wsUUID,
			},
			"spec": map[string]interface{}{
				"type": map[string]interface{}{
					"name": "workspace",
					"path": "root:railgrid",
				},
			},
		},
	}

	if _, err := orgClient.Resource(workspaceGVR).Create(ctx, ws, metav1.CreateOptions{}); err != nil {
		if !errors.IsAlreadyExists(err) {
			return fmt.Errorf("creating child Workspace %s in org %s: %w", wsUUID, orgUUID, err)
		}
		logger.V(4).Info("Child Workspace already exists")
	} else {
		logger.Info("Created child Workspace")
	}

	if err := waitForWorkspaceReady(ctx, orgClient, wsUUID); err != nil {
		return fmt.Errorf("waiting for child Workspace %s in org %s: %w", wsUUID, orgUUID, err)
	}

	// The workspace WorkspaceType does not extend universal, so kcp creates
	// no `default` namespace in it.
	wsClient, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating child workspace client: %w", err)
	}
	return ensureDefaultNamespace(ctx, wsClient)
}

// ChildWorkspaceConfig returns a rest.Config targeting the child
// Workspace at root:railgrid:tenants:{orgUUID}:{wsUUID}.
func (b *Bootstrapper) ChildWorkspaceConfig(orgUUID, wsUUID string) *rest.Config {
	return configForPath(b.config, workspacePath(orgUUID, wsUUID))
}

// GetChildWorkspaceClusterName returns the kcp logical-cluster short
// hash (e.g. "2mmugqjf6k4nwuve") for the child team Workspace at
// root:railgrid:tenants:{orgUUID}:{wsUUID}. kcp sets it in
// Workspace.spec.cluster when the workspace reaches phase Ready;
// EnsureChildWorkspace blocks on Ready, so by the time this method is
// called the field is populated. The short hash is the form kubectl /
// the kcp proxy address by — using the full path in kubeconfigs makes
// for ugly URLs and breaks tools that index on cluster name.
func (b *Bootstrapper) GetChildWorkspaceClusterName(ctx context.Context, orgUUID, wsUUID string) (string, error) {
	if orgUUID == "" || wsUUID == "" {
		return "", fmt.Errorf("GetChildWorkspaceClusterName: orgUUID and wsUUID are required")
	}
	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return "", fmt.Errorf("creating org workspace client: %w", err)
	}
	ws, err := orgClient.Resource(workspaceGVR).Get(ctx, wsUUID, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("getting Workspace %s in org %s: %w", wsUUID, orgUUID, err)
	}
	cluster, _, _ := unstructured.NestedString(ws.Object, "spec", "cluster")
	if cluster == "" {
		return "", fmt.Errorf("workspace %s in org %s has empty spec.cluster (not Ready yet?)", wsUUID, orgUUID)
	}
	return cluster, nil
}

// ChildWorkspace is what the hub reads off the kcp Workspace behind a team
// workspace.
type ChildWorkspace struct {
	Name            string
	UID             types.UID
	ResourceVersion string
	CreatedAt       metav1.Time
	DisplayName     string
	// ClusterName is the kcp logical cluster, empty until kcp assigned one.
	ClusterName string
	// Ready reports the kcp phase Ready.
	Ready bool
	// Terminating reports that kcp is deleting the workspace.
	Terminating bool
}

// GetChildWorkspace reads the team workspace wsUUID of organization orgUUID.
// A missing workspace is returned as the API server's NotFound error.
func (b *Bootstrapper) GetChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (*ChildWorkspace, error) {
	if orgUUID == "" || wsUUID == "" {
		return nil, fmt.Errorf("GetChildWorkspace: orgUUID and wsUUID are required")
	}
	orgClient, err := dynamic.NewForConfig(configForPath(b.config, orgPath(orgUUID)))
	if err != nil {
		return nil, fmt.Errorf("creating org workspace client: %w", err)
	}
	ws, err := orgClient.Resource(workspaceGVR).Get(ctx, wsUUID, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	cluster, _, _ := unstructured.NestedString(ws.Object, "spec", "cluster")
	phase, _, _ := unstructured.NestedString(ws.Object, "status", "phase")
	return &ChildWorkspace{
		Name:            ws.GetName(),
		UID:             ws.GetUID(),
		ResourceVersion: ws.GetResourceVersion(),
		CreatedAt:       ws.GetCreationTimestamp(),
		DisplayName:     ws.GetAnnotations()[WorkspaceDisplayNameAnnotation],
		ClusterName:     cluster,
		Ready:           phase == "Ready",
		Terminating:     ws.GetDeletionTimestamp() != nil,
	}, nil
}

// ensureDefaultNamespace creates the `default` Namespace in the given
// workspace. Idempotent on AlreadyExists.
func ensureDefaultNamespace(ctx context.Context, wsClient dynamic.Interface) error {
	ns := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Namespace",
			"metadata": map[string]interface{}{
				"name": "default",
			},
		},
	}
	if _, err := wsClient.Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).Create(ctx, ns, metav1.CreateOptions{}); err != nil && !errors.IsAlreadyExists(err) {
		return fmt.Errorf("creating default namespace: %w", err)
	}
	return nil
}

// ErrWorkspaceDeletionForced is returned by ClearWorkspaceDeletionAnnotation
// when the Workspace carries WorkspaceDeletionForcedAnnotation: a forced
// deletion is not recoverable, so the clear is refused instead of racing
// the cascade.
var ErrWorkspaceDeletionForced = stderrors.New("workspace deletion was forced and cannot be restored")

// DeleteOrgWorkspace removes the kcp Workspace at
// root:railgrid:tenants:{orgUUID}. Idempotent on NotFound. Cascade callers
// should ensure all child Workspaces and the in-workspace Memberships
// have already been removed; kcp will delete the LogicalCluster.
func (b *Bootstrapper) DeleteOrgWorkspace(ctx context.Context, orgUUID string) error {
	if orgUUID == "" {
		return fmt.Errorf("DeleteOrgWorkspace: orgUUID is required")
	}
	orgsClient, err := dynamic.NewForConfig(b.OrgsConfig())
	if err != nil {
		return fmt.Errorf("creating orgs workspace client: %w", err)
	}
	if err := orgsClient.Resource(workspaceGVR).Delete(ctx, orgUUID, metav1.DeleteOptions{}); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("deleting Org Workspace %s: %w", orgUUID, err)
	}
	return nil
}

// DeleteChildWorkspace removes the kcp Workspace at
// root:railgrid:tenants:{orgUUID}:{wsUUID}. Idempotent: a Workspace that is
// gone, or that kcp's finalizers are still releasing, is left alone and
// reported as not deleted by this call; only a live Workspace is asked to
// go, and that is reported as true so a caller can treat it as the one
// change the deletion makes.
func (b *Bootstrapper) DeleteChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (bool, error) {
	if orgUUID == "" || wsUUID == "" {
		return false, fmt.Errorf("DeleteChildWorkspace: orgUUID and wsUUID are required")
	}
	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return false, fmt.Errorf("creating org workspace client: %w", err)
	}
	ws, err := orgClient.Resource(workspaceGVR).Get(ctx, wsUUID, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("reading child Workspace %s in org %s: %w", wsUUID, orgUUID, err)
	}
	if ws.GetDeletionTimestamp() != nil {
		return false, nil
	}
	if err := orgClient.Resource(workspaceGVR).Delete(ctx, wsUUID, metav1.DeleteOptions{}); err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("deleting child Workspace %s in org %s: %w", wsUUID, orgUUID, err)
	}
	return true, nil
}

// ListChildWorkspaces returns the names of every child Workspace under
// root:railgrid:tenants:{orgUUID}. Empty list if the Org workspace is gone.
func (b *Bootstrapper) ListChildWorkspaces(ctx context.Context, orgUUID string) ([]string, error) {
	if orgUUID == "" {
		return nil, fmt.Errorf("ListChildWorkspaces: orgUUID is required")
	}
	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return nil, fmt.Errorf("creating org workspace client: %w", err)
	}
	list, err := orgClient.Resource(workspaceGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("listing child Workspaces in org %s: %w", orgUUID, err)
	}
	names := make([]string, 0, len(list.Items))
	for i := range list.Items {
		names = append(names, list.Items[i].GetName())
	}
	return names, nil
}

// DeleteOrgMemberships removes every Membership CR inside the
// Organization workspace at root:railgrid:tenants:{orgUUID}. Used by the
// deletion controller right before tearing down the workspace itself.
// Idempotent on NotFound /
// empty list.
func (b *Bootstrapper) DeleteOrgMemberships(ctx context.Context, orgUUID string) error {
	if orgUUID == "" {
		return fmt.Errorf("DeleteOrgMemberships: orgUUID is required")
	}
	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return fmt.Errorf("creating org workspace client: %w", err)
	}
	list, err := orgClient.Resource(membershipGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("listing Memberships in org %s: %w", orgUUID, err)
	}
	for i := range list.Items {
		name := list.Items[i].GetName()
		if err := orgClient.Resource(membershipGVR).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("deleting Membership %s in org %s: %w", name, orgUUID, err)
		}
	}
	return nil
}

// WorkspaceDisplayNameAnnotation is the annotation key used to mark
// the human-facing display name on a kcp Workspace. v1 stores it as
// an annotation rather than a separate CRD field because kcp's
// Workspace type doesn't carry a displayName slot. Editable via the
// REST PATCH endpoint.
const WorkspaceDisplayNameAnnotation = "tenants.railgrid.ai/display-name"

// SetWorkspaceDisplayName stamps / overwrites the display-name
// annotation on the Workspace.
func (b *Bootstrapper) SetWorkspaceDisplayName(ctx context.Context, orgUUID, wsUUID, displayName string) error {
	return b.patchWorkspaceAnnotation(ctx, orgUUID, wsUUID, WorkspaceDisplayNameAnnotation, displayName)
}

// EnsureChildWorkspaceDisplayName stamps the display-name annotation
// only when the Workspace does not carry one yet. Reconcilers use this
// to give bootstrap-provisioned workspaces a human-readable default
// without clobbering a rename the user made since — the absence check
// runs inside the update loop, so a rename that lands mid-flight wins.
func (b *Bootstrapper) EnsureChildWorkspaceDisplayName(ctx context.Context, orgUUID, wsUUID, displayName string) error {
	return b.patchWorkspaceAnnotationIfAbsent(ctx, orgUUID, wsUUID, WorkspaceDisplayNameAnnotation, displayName)
}

// patchWorkspaceAnnotation centralises the get-modify-update dance
// for annotation writes on the parent's Workspace CR. value="" means
// "remove the annotation".
func (b *Bootstrapper) patchWorkspaceAnnotation(ctx context.Context, orgUUID, wsUUID, key, value string) error {
	if orgUUID == "" || wsUUID == "" {
		return fmt.Errorf("patchWorkspaceAnnotation: orgUUID and wsUUID are required")
	}
	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return fmt.Errorf("creating org workspace client: %w", err)
	}
	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		ws, err := orgClient.Resource(workspaceGVR).Get(ctx, wsUUID, metav1.GetOptions{})
		if err != nil {
			return err
		}
		annos, _, _ := unstructured.NestedStringMap(ws.Object, "metadata", "annotations")
		if annos == nil {
			annos = map[string]string{}
		}
		if value == "" {
			if _, present := annos[key]; !present {
				return nil
			}
			delete(annos, key)
		} else {
			if existing := annos[key]; existing == value {
				return nil
			}
			annos[key] = value
		}
		if err := unstructured.SetNestedStringMap(ws.Object, annos, "metadata", "annotations"); err != nil {
			return fmt.Errorf("setting annotations: %w", err)
		}
		if _, err := orgClient.Resource(workspaceGVR).Update(ctx, ws, metav1.UpdateOptions{}); err == nil {
			return nil
		} else {
			lastErr = err
			if !errors.IsConflict(err) {
				return fmt.Errorf("updating workspace %s/%s: %w", orgUUID, wsUUID, err)
			}
		}
	}
	return fmt.Errorf("updating workspace %s/%s after %d conflicts: %w", orgUUID, wsUUID, maxAttempts, lastErr)
}

// patchWorkspaceAnnotationIfAbsent writes an annotation only while the
// Workspace carries no non-empty value for it. Unlike
// patchWorkspaceAnnotation, the absence check runs on every attempt of
// the get/modify/update loop: a competing writer that lands first —
// either before the first read or via a conflict retry — is treated as
// authoritative and the write is dropped.
func (b *Bootstrapper) patchWorkspaceAnnotationIfAbsent(ctx context.Context, orgUUID, wsUUID, key, value string) error {
	if orgUUID == "" || wsUUID == "" {
		return fmt.Errorf("patchWorkspaceAnnotationIfAbsent: orgUUID and wsUUID are required")
	}
	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return fmt.Errorf("creating org workspace client: %w", err)
	}

	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		ws, err := orgClient.Resource(workspaceGVR).Get(ctx, wsUUID, metav1.GetOptions{})
		if err != nil {
			return err
		}
		annos, _, _ := unstructured.NestedStringMap(ws.Object, "metadata", "annotations")
		if existing, present := annos[key]; present && existing != "" {
			return nil
		}
		if annos == nil {
			annos = map[string]string{}
		}
		annos[key] = value
		if err := unstructured.SetNestedStringMap(ws.Object, annos, "metadata", "annotations"); err != nil {
			return fmt.Errorf("setting annotations: %w", err)
		}
		if _, err := orgClient.Resource(workspaceGVR).Update(ctx, ws, metav1.UpdateOptions{}); err == nil {
			return nil
		} else {
			lastErr = err
			if !errors.IsConflict(err) {
				return fmt.Errorf("updating workspace %s/%s: %w", orgUUID, wsUUID, err)
			}
		}
	}
	return fmt.Errorf("updating workspace %s/%s after %d conflicts: %w", orgUUID, wsUUID, maxAttempts, lastErr)
}

// GetOrgMembershipRole returns the role of a single Membership in the
// Org workspace. NotFound if the user has no Membership; "" plus nil
// error if the Membership exists but has no role (shouldn't happen).
func (b *Bootstrapper) GetOrgMembershipRole(ctx context.Context, orgUUID, userName string) (string, error) {
	if orgUUID == "" || userName == "" {
		return "", fmt.Errorf("GetOrgMembershipRole: orgUUID and userName are required")
	}
	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return "", fmt.Errorf("creating org workspace client: %w", err)
	}
	got, err := orgClient.Resource(membershipGVR).Get(ctx, userName, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	role, _, _ := unstructured.NestedString(got.Object, "spec", "role")
	return role, nil
}

// PatchOrgMembershipRole updates the role on an existing Membership
// CR in the Org workspace. NotFound if the Membership doesn't exist.
// No-op when the role already matches.
func (b *Bootstrapper) PatchOrgMembershipRole(ctx context.Context, orgUUID, userName, role string) error {
	if orgUUID == "" || userName == "" {
		return fmt.Errorf("PatchOrgMembershipRole: orgUUID and userName are required")
	}
	if role != "admin" && role != "member" {
		return fmt.Errorf("PatchOrgMembershipRole: invalid role %q", role)
	}
	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return fmt.Errorf("creating org workspace client: %w", err)
	}
	got, err := orgClient.Resource(membershipGVR).Get(ctx, userName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	current, _, _ := unstructured.NestedString(got.Object, "spec", "role")
	if current == role {
		return nil
	}
	if err := unstructured.SetNestedField(got.Object, role, "spec", "role"); err != nil {
		return fmt.Errorf("setting spec.role: %w", err)
	}
	if _, err := orgClient.Resource(membershipGVR).Update(ctx, got, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("updating Membership %s in org %s: %w", userName, orgUUID, err)
	}
	return nil
}

// DeleteOrgMembership removes a single Membership CR from the Org
// workspace. Idempotent on NotFound.
func (b *Bootstrapper) DeleteOrgMembership(ctx context.Context, orgUUID, userName string) error {
	if orgUUID == "" || userName == "" {
		return fmt.Errorf("DeleteOrgMembership: orgUUID and userName are required")
	}
	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return fmt.Errorf("creating org workspace client: %w", err)
	}
	if err := orgClient.Resource(membershipGVR).Delete(ctx, userName, metav1.DeleteOptions{}); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("deleting Membership %s in org %s: %w", userName, orgUUID, err)
	}
	return nil
}

// ListOrgMemberships returns the user names (Membership.metadata.name)
// of every Membership in the Organization workspace. Used by the
// deletion controller to find whose index rows to strip. Empty
// slice if the Org workspace has no Memberships or has been deleted.
func (b *Bootstrapper) ListOrgMemberships(ctx context.Context, orgUUID string) ([]string, error) {
	if orgUUID == "" {
		return nil, fmt.Errorf("ListOrgMemberships: orgUUID is required")
	}
	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return nil, fmt.Errorf("creating org workspace client: %w", err)
	}
	list, err := orgClient.Resource(membershipGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("listing Memberships in org %s: %w", orgUUID, err)
	}
	names := make([]string, 0, len(list.Items))
	for i := range list.Items {
		names = append(names, list.Items[i].GetName())
	}
	return names, nil
}

// ListOrgMembershipRoles returns user name → role for every Membership in
// the Organization workspace. Used to find the Org's admins when a child
// workspace is created, so O-15 (org admin = implicit admin in every child
// workspace) holds at the kcp RBAC layer too. Empty map if the Org
// workspace has no Memberships or has been deleted.
func (b *Bootstrapper) ListOrgMembershipRoles(ctx context.Context, orgUUID string) (map[string]string, error) {
	if orgUUID == "" {
		return nil, fmt.Errorf("ListOrgMembershipRoles: orgUUID is required")
	}
	orgConfig := configForPath(b.config, orgPath(orgUUID))
	orgClient, err := dynamic.NewForConfig(orgConfig)
	if err != nil {
		return nil, fmt.Errorf("creating org workspace client: %w", err)
	}
	list, err := orgClient.Resource(membershipGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("listing Memberships in org %s: %w", orgUUID, err)
	}
	roles := make(map[string]string, len(list.Items))
	for i := range list.Items {
		role, _, _ := unstructured.NestedString(list.Items[i].Object, "spec", "role")
		roles[list.Items[i].GetName()] = role
	}
	return roles, nil
}
