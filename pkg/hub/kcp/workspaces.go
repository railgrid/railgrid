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
	"regexp"

	"k8s.io/apimachinery/pkg/types"

	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

// EnsureOrgWorkspace creates the kcp Workspace at
// root:railgrid:tenants:{orgUUID} of type `organization` (see
// config/kcp/workspacetype-organization.yaml) if it is not there, and reports
// whether it is Ready. It does not wait: kcp makes the workspace in another
// logical cluster than anything the caller watches, so the caller comes back.
//
// Per docs/organizations.md decision O-10, Org workspaces are hub-mediated
// only — tenants never receive a kubeconfig pointing here. This method is
// invoked from the Organization controller with the hub's own admin config;
// no per-User RBAC is granted inside the workspace. It holds the child
// Workspaces; the tenancy objects describing it live in system:tenants.
func (b *Bootstrapper) EnsureOrgWorkspace(ctx context.Context, orgUUID string) (ready bool, err error) {
	if orgUUID == "" {
		return false, fmt.Errorf("EnsureOrgWorkspace: orgUUID is required")
	}
	orgsClient, err := dynamic.NewForConfig(b.OrgsConfig())
	if err != nil {
		return false, fmt.Errorf("creating orgs client: %w", err)
	}
	ready, err = createWorkspace(ctx, orgsClient, orgUUID, "organization")
	if err != nil {
		return false, fmt.Errorf("ensuring Organization workspace %s: %w", orgUUID, err)
	}
	return ready, nil
}

// EnsureChildWorkspace creates the kcp Workspace of an organization's
// workspace if it is not there, and reports whether it is Ready: a team
// workspace of type `workspace` at root:railgrid:tenants:{orgUUID}:{wsUUID},
// or, for an add-on workspace name, one of type `addon` under the
// organization's add-ons parent, which is created first if this is the
// organization's first add-on. Once it is Ready it gets its `default`
// namespace. It does not wait, like EnsureOrgWorkspace. Seeds are not applied
// here: the hub's per-workspace reconciler applies them once the workspace
// binds the hub's export (EnsureHubBinding).
//
// Runs with the hub's admin credentials: tenants cannot create Workspaces,
// and kcp checks the caller's right to bind the types' default exports.
func (b *Bootstrapper) EnsureChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (ready bool, err error) {
	if orgUUID == "" || wsUUID == "" {
		return false, fmt.Errorf("EnsureChildWorkspace: orgUUID and wsUUID are required")
	}
	typeName := "workspace"
	if IsAddonWorkspace(wsUUID) {
		typeName = "addon"
		orgClient, err := dynamic.NewForConfig(configForPath(b.config, orgPath(orgUUID)))
		if err != nil {
			return false, fmt.Errorf("creating org workspace client: %w", err)
		}
		parentReady, err := createWorkspace(ctx, orgClient, addonsWorkspaceName, "addons")
		if err != nil {
			return false, fmt.Errorf("ensuring the add-ons workspace of org %s: %w", orgUUID, err)
		}
		if !parentReady {
			return false, nil
		}
	}
	parentClient, err := dynamic.NewForConfig(configForPath(b.config, workspaceParentPath(orgUUID, wsUUID)))
	if err != nil {
		return false, fmt.Errorf("creating parent workspace client: %w", err)
	}
	ready, err = createWorkspace(ctx, parentClient, wsUUID, typeName)
	if err != nil || !ready {
		if err != nil {
			err = fmt.Errorf("ensuring Workspace %s in org %s: %w", wsUUID, orgUUID, err)
		}
		return false, err
	}

	// Neither type extends universal, so kcp creates no `default` namespace.
	wsClient, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return false, fmt.Errorf("creating child workspace client: %w", err)
	}
	if err := ensureDefaultNamespace(ctx, wsClient); err != nil {
		return false, err
	}
	return true, nil
}

// createWorkspace creates the Workspace name of the railgrid WorkspaceType
// typeName in the workspace client targets unless it exists, and reports
// whether it is Ready. A workspace kcp is deleting is not Ready: writing into
// it fails as a permission error for what is a lifecycle race.
func createWorkspace(ctx context.Context, client dynamic.Interface, name, typeName string) (bool, error) {
	ws := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "tenancy.kcp.io/v1alpha1",
		"kind":       "Workspace",
		"metadata":   map[string]interface{}{"name": name},
		"spec": map[string]interface{}{
			"type": map[string]interface{}{"name": typeName, "path": rootPath},
		},
	}}
	// Read before creating: a create of a Workspace that exists is still
	// admitted before kcp answers AlreadyExists, and admission is where a
	// plan's workspace limit is counted (and refused) — an organization at
	// its limit could never have its existing add-ons parent "ensured".
	current, err := client.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		if _, err := client.Resource(workspaceGVR).Create(ctx, ws, metav1.CreateOptions{}); err != nil && !errors.IsAlreadyExists(err) {
			return false, fmt.Errorf("creating Workspace %s: %w", name, err)
		}
		current, err = client.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
	}
	if err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("reading Workspace %s: %w", name, err)
	}
	phase, _, _ := unstructured.NestedString(current.Object, "status", "phase")
	return current.GetDeletionTimestamp() == nil && phase == "Ready", nil
}

// ensureWorkspace creates the Workspace name of the railgrid WorkspaceType
// typeName in the workspace client targets, and waits until it is Ready.
// Idempotent on AlreadyExists.
func ensureWorkspace(ctx context.Context, client dynamic.Interface, name, typeName string) error {
	ws := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "tenancy.kcp.io/v1alpha1",
			"kind":       "Workspace",
			"metadata": map[string]interface{}{
				"name": name,
			},
			"spec": map[string]interface{}{
				"type": map[string]interface{}{
					"name": typeName,
					"path": rootPath,
				},
			},
		},
	}
	// Read first, as createWorkspace does: admission counts every create.
	if _, err := client.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{}); errors.IsNotFound(err) {
		if _, err := client.Resource(workspaceGVR).Create(ctx, ws, metav1.CreateOptions{}); err != nil && !errors.IsAlreadyExists(err) {
			return fmt.Errorf("creating Workspace %s: %w", name, err)
		}
	} else if err != nil {
		return fmt.Errorf("reading Workspace %s: %w", name, err)
	}
	if err := waitForWorkspaceReady(ctx, client, name); err != nil {
		return fmt.Errorf("waiting for Workspace %s: %w", name, err)
	}
	return nil
}

// ChildWorkspaceConfig returns a rest.Config targeting the workspace wsUUID
// of organization orgUUID.
func (b *Bootstrapper) ChildWorkspaceConfig(orgUUID, wsUUID string) *rest.Config {
	return configForPath(b.config, workspacePath(orgUUID, wsUUID))
}

// ChildWorkspace is what the hub reads off the kcp Workspace behind a
// workspace of an organization.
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

// GetChildWorkspace reads the workspace wsUUID of organization orgUUID.
// A missing workspace is returned as the API server's NotFound error.
func (b *Bootstrapper) GetChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (*ChildWorkspace, error) {
	if orgUUID == "" || wsUUID == "" {
		return nil, fmt.Errorf("GetChildWorkspace: orgUUID and wsUUID are required")
	}
	// An add-on workspace sits under the organization's add-ons parent, which
	// EnsureChildWorkspace makes with the organization's first add-on. Until
	// that parent is Ready its path does not resolve, and kcp answers a read
	// there as "workspace access not permitted" rather than NotFound — which
	// would keep callers from ever reaching EnsureChildWorkspace.
	if IsAddonWorkspace(wsUUID) {
		parentClient, err := dynamic.NewForConfig(configForPath(b.config, orgPath(orgUUID)))
		if err != nil {
			return nil, fmt.Errorf("creating org workspace client: %w", err)
		}
		parent, err := parentClient.Resource(workspaceGVR).Get(ctx, addonsWorkspaceName, metav1.GetOptions{})
		if errors.IsNotFound(err) {
			return nil, errors.NewNotFound(workspaceGVR.GroupResource(), wsUUID)
		}
		if err != nil {
			return nil, err
		}
		if phase, _, _ := unstructured.NestedString(parent.Object, "status", "phase"); phase != "Ready" || parent.GetDeletionTimestamp() != nil {
			return nil, errors.NewNotFound(workspaceGVR.GroupResource(), wsUUID)
		}
	}
	orgClient, err := dynamic.NewForConfig(configForPath(b.config, workspaceParentPath(orgUUID, wsUUID)))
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

// DeleteOrgWorkspace removes the kcp Workspace at
// root:railgrid:tenants:{orgUUID}, and with it everything inside: the child
// Workspaces and what is in them. It reports gone once kcp no longer has the
// workspace; until then the caller asks again, since the deletion happens in
// another logical cluster than anything it can watch.
func (b *Bootstrapper) DeleteOrgWorkspace(ctx context.Context, orgUUID string) (gone bool, err error) {
	if orgUUID == "" {
		return false, fmt.Errorf("DeleteOrgWorkspace: orgUUID is required")
	}
	orgsClient, err := dynamic.NewForConfig(b.OrgsConfig())
	if err != nil {
		return false, fmt.Errorf("creating orgs workspace client: %w", err)
	}
	return deleteWorkspace(ctx, orgsClient, orgUUID)
}

// DeleteChildWorkspace removes the kcp Workspace of the workspace wsUUID of
// organization orgUUID, and everything in it. It reports gone once kcp no
// longer has it, like DeleteOrgWorkspace. A workspace whose organization
// workspace is gone is gone too.
func (b *Bootstrapper) DeleteChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (gone bool, err error) {
	if orgUUID == "" || wsUUID == "" {
		return false, fmt.Errorf("DeleteChildWorkspace: orgUUID and wsUUID are required")
	}
	orgsClient, err := dynamic.NewForConfig(b.OrgsConfig())
	if err != nil {
		return false, fmt.Errorf("creating orgs workspace client: %w", err)
	}
	// Reaching into an organization workspace kcp has removed is refused,
	// not answered with NotFound, so its absence is read from its parent.
	if _, err := orgsClient.Resource(workspaceGVR).Get(ctx, orgUUID, metav1.GetOptions{}); errors.IsNotFound(err) {
		return true, nil
	} else if err != nil {
		return false, fmt.Errorf("reading Org Workspace %s: %w", orgUUID, err)
	}
	if IsAddonWorkspace(wsUUID) {
		orgClient, err := dynamic.NewForConfig(configForPath(b.config, orgPath(orgUUID)))
		if err != nil {
			return false, fmt.Errorf("creating org workspace client: %w", err)
		}
		if _, err := orgClient.Resource(workspaceGVR).Get(ctx, addonsWorkspaceName, metav1.GetOptions{}); errors.IsNotFound(err) {
			return true, nil
		} else if err != nil {
			return false, fmt.Errorf("reading the add-ons workspace of org %s: %w", orgUUID, err)
		}
		// The add-on's exports go first (addondrain.go), unless kcp is
		// removing the workspace already.
		existing, err := b.GetChildWorkspace(ctx, orgUUID, wsUUID)
		switch {
		case errors.IsNotFound(err):
			return true, nil
		case err != nil:
			return false, err
		case !existing.Terminating:
			addonClient, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
			if err != nil {
				return false, fmt.Errorf("creating add-on workspace client: %w", err)
			}
			if drained, err := drainAddonWorkspace(ctx, addonClient); err != nil || !drained {
				return false, err
			}
		}
	}
	parentClient, err := dynamic.NewForConfig(configForPath(b.config, workspaceParentPath(orgUUID, wsUUID)))
	if err != nil {
		return false, fmt.Errorf("creating parent workspace client: %w", err)
	}
	return deleteWorkspace(ctx, parentClient, wsUUID)
}

// deleteWorkspace asks kcp to delete the Workspace name in the workspace
// client targets, once, and reports whether it is gone.
func deleteWorkspace(ctx context.Context, client dynamic.Interface, name string) (bool, error) {
	ws, err := client.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading Workspace %s: %w", name, err)
	}
	if ws.GetDeletionTimestamp() != nil {
		return false, nil
	}
	uid := ws.GetUID()
	if err := client.Resource(workspaceGVR).Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !errors.IsNotFound(err) {
		return false, fmt.Errorf("deleting Workspace %s: %w", name, err)
	}
	return false, nil
}

// meteringDenial is how metering refuses a create that would take an
// organization past a limit of its plan. kcp wraps it in its own admission
// sentence and the hub in the step that failed.
var meteringDenial = regexp.MustCompile(`metering: ([a-z][a-z0-9_]*) limit exceeded for account \S+ \(limit (\d+(?:\.\d+)?)\)`)

// PlanLimitDenial reports whether err, or a message recorded from one, is
// metering refusing a create over a limit of the organization's plan, and
// which meter and limit.
func PlanLimitDenial(message string) (meter, limit string, ok bool) {
	match := meteringDenial.FindStringSubmatch(message)
	if match == nil {
		return "", "", false
	}
	return match[1], match[2], true
}

// ListChildWorkspaces returns the names of every workspace of organization
// orgUUID: its team workspaces and its add-on workspaces (see
// IsAddonWorkspace). Empty if the Org workspace is gone.
func (b *Bootstrapper) ListChildWorkspaces(ctx context.Context, orgUUID string) ([]string, error) {
	if orgUUID == "" {
		return nil, fmt.Errorf("ListChildWorkspaces: orgUUID is required")
	}
	orgClient, err := dynamic.NewForConfig(configForPath(b.config, orgPath(orgUUID)))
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
	hasAddons := false
	for i := range list.Items {
		// The add-ons parent is plumbing, not a workspace of the
		// organization. One that is going away has nothing left to list.
		if list.Items[i].GetName() == addonsWorkspaceName {
			hasAddons = list.Items[i].GetDeletionTimestamp() == nil
			continue
		}
		names = append(names, list.Items[i].GetName())
	}
	if !hasAddons {
		return names, nil
	}
	addonsClient, err := dynamic.NewForConfig(configForPath(b.config, orgPath(orgUUID)+":"+addonsWorkspaceName))
	if err != nil {
		return nil, fmt.Errorf("creating add-ons workspace client: %w", err)
	}
	addons, err := addonsClient.Resource(workspaceGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing add-on Workspaces in org %s: %w", orgUUID, err)
	}
	for i := range addons.Items {
		names = append(names, addons.Items[i].GetName())
	}
	return names, nil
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

// patchWorkspaceAnnotation centralises the get-modify-update dance
// for annotation writes on the parent's Workspace CR. value="" means
// "remove the annotation".
func (b *Bootstrapper) patchWorkspaceAnnotation(ctx context.Context, orgUUID, wsUUID, key, value string) error {
	if orgUUID == "" || wsUUID == "" {
		return fmt.Errorf("patchWorkspaceAnnotation: orgUUID and wsUUID are required")
	}
	orgConfig := configForPath(b.config, workspaceParentPath(orgUUID, wsUUID))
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
