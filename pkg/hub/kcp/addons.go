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

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/client/clientset/versioned"
	extensionsclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/extensions/v1alpha1"
)

// The add-on objects, and where each lives:
//
//	Request     the organization's workspace
//	Addon       the add-on workspace, next to the APIExport it names
//	APIBinding  the team workspace that uses the add-on

var apiExportGVR = schema.GroupVersionResource{
	Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apiexports",
}

func (b *Bootstrapper) extensions(path string) (extensionsclient.ExtensionsV1alpha1Interface, error) {
	client, err := versioned.NewForConfig(configForPath(b.config, path))
	if err != nil {
		return nil, fmt.Errorf("creating extensions client for %s: %w", path, err)
	}
	return client.ExtensionsV1alpha1(), nil
}

// CreateAddonRequest stores request in the organization's workspace.
func (b *Bootstrapper) CreateAddonRequest(ctx context.Context, orgUUID string, request *extensionsv1alpha1.Request) (*extensionsv1alpha1.Request, error) {
	client, err := b.extensions(orgPath(orgUUID))
	if err != nil {
		return nil, err
	}
	return client.Requests().Create(ctx, request, metav1.CreateOptions{})
}

// GetAddonRequest reads one Request of the organization. A missing one is
// returned as the API server's NotFound error.
func (b *Bootstrapper) GetAddonRequest(ctx context.Context, orgUUID, name string) (*extensionsv1alpha1.Request, error) {
	client, err := b.extensions(orgPath(orgUUID))
	if err != nil {
		return nil, err
	}
	return client.Requests().Get(ctx, name, metav1.GetOptions{})
}

// ListAddonRequests returns the organization's Requests.
func (b *Bootstrapper) ListAddonRequests(ctx context.Context, orgUUID string) ([]extensionsv1alpha1.Request, error) {
	client, err := b.extensions(orgPath(orgUUID))
	if err != nil {
		return nil, err
	}
	list, err := client.Requests().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// SetAddonRequestStatus records how far a Request got.
func (b *Bootstrapper) SetAddonRequestStatus(ctx context.Context, orgUUID, name string, status extensionsv1alpha1.RequestStatus) (*extensionsv1alpha1.Request, error) {
	client, err := b.extensions(orgPath(orgUUID))
	if err != nil {
		return nil, err
	}
	request, err := client.Requests().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	request.Status = status
	return client.Requests().UpdateStatus(ctx, request, metav1.UpdateOptions{})
}

// DeleteAddonRequest removes a Request. Idempotent on NotFound.
func (b *Bootstrapper) DeleteAddonRequest(ctx context.Context, orgUUID, name string) error {
	client, err := b.extensions(orgPath(orgUUID))
	if err != nil {
		return err
	}
	if err := client.Requests().Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !errors.IsNotFound(err) {
		return err
	}
	return nil
}

// EnsureAddon creates the Addon of the add-on workspace name, named after it,
// if it is not there yet. An existing one is its authors' and is left alone.
func (b *Bootstrapper) EnsureAddon(ctx context.Context, orgUUID, name, displayName string) error {
	client, err := b.extensions(workspacePath(orgUUID, name))
	if err != nil {
		return err
	}
	addon := &extensionsv1alpha1.Addon{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       extensionsv1alpha1.AddonSpec{DisplayName: displayName},
	}
	if _, err := client.Addons().Create(ctx, addon, metav1.CreateOptions{}); err != nil && !errors.IsAlreadyExists(err) {
		return fmt.Errorf("creating Addon %s: %w", name, err)
	}
	return nil
}

// GetAddon reads the Addon of the add-on workspace name.
func (b *Bootstrapper) GetAddon(ctx context.Context, orgUUID, name string) (*extensionsv1alpha1.Addon, error) {
	client, err := b.extensions(workspacePath(orgUUID, name))
	if err != nil {
		return nil, err
	}
	return client.Addons().Get(ctx, name, metav1.GetOptions{})
}

// AddonExportExists reports whether the add-on workspace name holds an
// APIExport called export.
func (b *Bootstrapper) AddonExportExists(ctx context.Context, orgUUID, name, export string) (bool, error) {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, name))
	if err != nil {
		return false, fmt.Errorf("creating add-on workspace client: %w", err)
	}
	if _, err := client.Resource(apiExportGVR).Get(ctx, export, metav1.GetOptions{}); err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// AddonBinding is what the hub reads off the kcp APIBinding a team workspace
// holds for an add-on.
type AddonBinding struct {
	// Addon is the add-on's name, which is also the APIBinding's.
	Addon string
	// Export is the APIExport the workspace is bound to.
	Export          string
	UID             types.UID
	ResourceVersion string
	CreatedAt       metav1.Time
	// Bound reports that kcp serves the add-on's API in the workspace.
	Bound bool
}

func addonBindingFrom(binding *unstructured.Unstructured) AddonBinding {
	export, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "name")
	phase, _, _ := unstructured.NestedString(binding.Object, "status", "phase")
	return AddonBinding{
		Addon:           binding.GetName(),
		Export:          export,
		UID:             binding.GetUID(),
		ResourceVersion: binding.GetResourceVersion(),
		CreatedAt:       binding.GetCreationTimestamp(),
		Bound:           phase == string(apisv1alpha2.APIBindingPhaseBound),
	}
}

// EnsureAddonBinding binds the team workspace wsUUID to export in the add-on
// workspace addon: an APIBinding named after the add-on. Idempotent. None of
// the export's permission claims are accepted.
func (b *Bootstrapper) EnsureAddonBinding(ctx context.Context, orgUUID, wsUUID, addon, export string) error {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating workspace client: %w", err)
	}
	binding, err := toUnstructured(&apisv1alpha2.APIBinding{
		TypeMeta: metav1.TypeMeta{APIVersion: apisv1alpha2.SchemeGroupVersion.String(), Kind: "APIBinding"},
		ObjectMeta: metav1.ObjectMeta{
			Name:   addon,
			Labels: map[string]string{extensionsv1alpha1.AddonLabel: addon},
		},
		Spec: apisv1alpha2.APIBindingSpec{
			Reference: apisv1alpha2.BindingReference{
				Export: &apisv1alpha2.ExportBindingReference{Path: workspacePath(orgUUID, addon), Name: export},
			},
		},
	})
	if err != nil {
		return err
	}
	if _, err := client.Resource(apiBindingGVR).Create(ctx, binding, metav1.CreateOptions{}); err != nil {
		if !errors.IsAlreadyExists(err) {
			return fmt.Errorf("creating APIBinding %s: %w", addon, err)
		}
		// One that kcp is still removing would take this bind with it.
		existing, err := client.Resource(apiBindingGVR).Get(ctx, addon, metav1.GetOptions{})
		if err != nil && !errors.IsNotFound(err) {
			return err
		}
		if err != nil || existing.GetDeletionTimestamp() != nil {
			return errors.NewConflict(apiBindingGVR.GroupResource(), addon, fmt.Errorf("the add-on is still being unbound; try again in a moment"))
		}
	}
	// kcp serves the API now; this lets the workspace's members use it.
	return b.syncWorkspaceAdminRole(ctx, orgUUID, wsUUID)
}

// boundAddonRules is what the members of the team workspace wsUUID may do
// with the APIs of the add-ons it has bound: everything, on each resource of
// each bound APIExport. The tenant-admin role is an allowlist, so without
// these a bound API would be served and nobody could use it.
//
// The rules are read off the APIExports as they are now. They are brought up
// to date whenever the workspace binds or unbinds an add-on or gains a
// member; an APIExport that grows a resource in between is not followed.
func (b *Bootstrapper) boundAddonRules(ctx context.Context, orgUUID, wsUUID string) ([]rbacv1.PolicyRule, error) {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return nil, fmt.Errorf("creating workspace client: %w", err)
	}
	bindings, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: extensionsv1alpha1.AddonLabel})
	if err != nil {
		return nil, fmt.Errorf("listing add-on bindings in %s/%s: %w", orgUUID, wsUUID, err)
	}
	var rules []rbacv1.PolicyRule
	for i := range bindings.Items {
		binding := &bindings.Items[i]
		if binding.GetDeletionTimestamp() != nil {
			continue
		}
		exportName, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "name")
		exportClient, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, binding.GetName()))
		if err != nil {
			return nil, fmt.Errorf("creating add-on workspace client: %w", err)
		}
		export, err := exportClient.Resource(apiExportGVR).Get(ctx, exportName, metav1.GetOptions{})
		if errors.IsNotFound(err) || errors.IsForbidden(err) {
			// The add-on or its APIExport is gone: nothing is served.
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading APIExport %s of add-on %s: %w", exportName, binding.GetName(), err)
		}
		resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
		for _, r := range resources {
			res, _ := r.(map[string]interface{})
			group, _ := res["group"].(string)
			name, _ := res["name"].(string)
			if name == "" {
				continue
			}
			rules = append(rules, rbacv1.PolicyRule{
				APIGroups: []string{group},
				Resources: []string{name},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"},
			})
		}
	}
	return rules, nil
}

// GetAddonBinding reads the team workspace's binding of addon. A workspace
// that has not bound it gets the API server's NotFound error.
func (b *Bootstrapper) GetAddonBinding(ctx context.Context, orgUUID, wsUUID, addon string) (*AddonBinding, error) {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return nil, fmt.Errorf("creating workspace client: %w", err)
	}
	binding, err := client.Resource(apiBindingGVR).Get(ctx, addon, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	// A binding kcp is still removing is already gone as far as tenants are
	// concerned.
	if binding.GetLabels()[extensionsv1alpha1.AddonLabel] != addon || binding.GetDeletionTimestamp() != nil {
		return nil, errors.NewNotFound(apiBindingGVR.GroupResource(), addon)
	}
	out := addonBindingFrom(binding)
	return &out, nil
}

// ListAddonBindings returns the add-ons the team workspace has bound.
func (b *Bootstrapper) ListAddonBindings(ctx context.Context, orgUUID, wsUUID string) ([]AddonBinding, error) {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return nil, fmt.Errorf("creating workspace client: %w", err)
	}
	list, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: extensionsv1alpha1.AddonLabel})
	if err != nil {
		return nil, err
	}
	out := make([]AddonBinding, 0, len(list.Items))
	for i := range list.Items {
		if list.Items[i].GetDeletionTimestamp() == nil {
			out = append(out, addonBindingFrom(&list.Items[i]))
		}
	}
	return out, nil
}

// DeleteAddonBinding removes the team workspace's binding of addon, and with
// it the add-on's API and every object of it in that workspace. Idempotent on
// NotFound.
func (b *Bootstrapper) DeleteAddonBinding(ctx context.Context, orgUUID, wsUUID, addon string) error {
	if _, err := b.GetAddonBinding(ctx, orgUUID, wsUUID, addon); err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		return err
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating workspace client: %w", err)
	}
	if err := client.Resource(apiBindingGVR).Delete(ctx, addon, metav1.DeleteOptions{}); err != nil && !errors.IsNotFound(err) {
		return err
	}
	// The grant on the add-on's API goes with the binding.
	return b.syncWorkspaceAdminRole(ctx, orgUUID, wsUUID)
}
