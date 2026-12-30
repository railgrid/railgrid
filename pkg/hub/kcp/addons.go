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
	"net/http"
	"slices"
	"strings"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/client/clientset/versioned"
	extensionsclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/portal"
)

// The add-on objects, and where each lives:
//
//	Workspace   system:tenants: the stored tenancy Workspace of type Addon,
//	            served as the add-on's Request
//	Addon       the add-on workspace, next to the APIExport it names
//	APIBinding  the team workspace that uses the add-on
//
// An add-on workspace is an organization's own (asked for with a Request,
// offered to that organization) or a core one (named when the hub starts,
// offered to every organization). Both hold the same two objects and are
// bound the same way; addonPath tells them apart by name.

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

// CoreAddons returns the names of the core add-ons: the ones the hub was
// started with, each a workspace under root:railgrid:system:addons.
func (b *Bootstrapper) CoreAddons() []string { return b.coreAddons }

// CoreAddonUI says where the console reads the micro-frontend of the core
// add-on name from: the "ui" resource of its export, in the add-on's own
// workspace (which binds the export), read as the hub. nil for any other
// name, and for a core add-on that is not published or has no UI. The files
// are served to anyone, like the console's own: the platform's add-ons run
// for everyone. An organization's own add-on runs only for whom the
// extensions virtual workspace grants it (OrganizationAddonUI, addonui.go).
func (b *Bootstrapper) CoreAddonUI(ctx context.Context, name string) (*portal.AddonUIFiles, error) {
	if !slices.Contains(b.coreAddons, name) {
		return nil, nil
	}
	return b.addonUIFiles(ctx, "", name)
}

// kcpTransport is the hub's own round tripper to kcp, made once.
func (b *Bootstrapper) kcpTransport() (http.RoundTripper, error) {
	b.transportOnce.Do(func() { b.transport, b.transportErr = rest.TransportFor(b.config) })
	return b.transport, b.transportErr
}

// ensureCoreAddons creates the workspace of every core add-on, with what the
// hub keeps in any add-on workspace: the `default` namespace, the authors'
// role, the Addon and the hub's binding (EnsureHubBinding: one made before
// the WorkspaceType carried it has none, and the hub would not see its
// APIExport change). Installing the add-on into it is the add-on's own
// `init`, run by whoever operates the platform. Idempotent.
func (b *Bootstrapper) ensureCoreAddons(ctx context.Context) error {
	if len(b.coreAddons) == 0 {
		return nil
	}
	system, err := dynamic.NewForConfig(configForPath(b.config, systemPath))
	if err != nil {
		return err
	}
	if err := ensureWorkspace(ctx, system, addonsWorkspaceName, "addons"); err != nil {
		return err
	}
	parent, err := dynamic.NewForConfig(configForPath(b.config, systemAddonsPath))
	if err != nil {
		return err
	}
	hubClaims, err := hubBindingClaims()
	if err != nil {
		return err
	}
	for _, name := range b.coreAddons {
		if err := ensureWorkspace(ctx, parent, name, "addon"); err != nil {
			return err
		}
		path := addonPath("", name)
		workspace, err := dynamic.NewForConfig(configForPath(b.config, path))
		if err != nil {
			return err
		}
		if err := ensureDefaultNamespace(ctx, workspace); err != nil {
			return fmt.Errorf("core add-on %s: %w", name, err)
		}
		if err := ensureHubBinding(ctx, workspace, hubClaims); err != nil {
			return fmt.Errorf("core add-on %s: %w", name, err)
		}
		if err := ensureTenantAdminRole(ctx, workspace, coreAddonRules()); err != nil {
			return fmt.Errorf("core add-on %s: %w", name, err)
		}
		if err := b.ensureAddon(ctx, path, name, name); err != nil {
			return fmt.Errorf("core add-on %s: %w", name, err)
		}
	}
	return nil
}

// validateCoreAddons refuses a core add-on name that is not a workspace name,
// or that an organization's own add-on could carry.
func validateCoreAddons(names []string) error {
	for _, name := range names {
		if problems := validation.IsDNS1123Label(name); len(problems) > 0 {
			return fmt.Errorf("core add-on %q: %s", name, strings.Join(problems, "; "))
		}
		if IsAddonWorkspace(name) {
			return fmt.Errorf("core add-on %q: the %q prefix is for the add-ons of organizations", name, AddonWorkspacePrefix)
		}
	}
	return nil
}

// EnsureAddon creates the Addon of the organization's add-on workspace name,
// named after it, if it is not there yet. An existing one is its authors' and
// is left alone. It also gives the workspace the hub's binding when its
// WorkspaceType did not (EnsureHubBinding): an add-on workspace made before
// the type carried it is otherwise never watched, and its authors' role
// never follows the hub.
func (b *Bootstrapper) EnsureAddon(ctx context.Context, orgUUID, name, displayName string) error {
	if err := b.EnsureHubBinding(ctx, orgUUID, name); err != nil {
		return err
	}
	return b.ensureAddon(ctx, workspacePath(orgUUID, name), name, displayName)
}

func (b *Bootstrapper) ensureAddon(ctx context.Context, path, name, displayName string) error {
	client, err := b.extensions(path)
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

// GetAddon reads the Addon of the add-on the organization knows as name.
func (b *Bootstrapper) GetAddon(ctx context.Context, orgUUID, name string) (*extensionsv1alpha1.Addon, error) {
	client, err := b.extensions(addonPath(orgUUID, name))
	if err != nil {
		return nil, err
	}
	return client.Addons().Get(ctx, name, metav1.GetOptions{})
}

// AddonExportResources reports whether the workspace of the add-on name holds an
// APIExport called export, and returns the (group, resource) pairs exported in
// its spec.resources.
func (b *Bootstrapper) AddonExportResources(ctx context.Context, orgUUID, name, export string) ([]schema.GroupResource, bool, error) {
	client, err := dynamic.NewForConfig(configForPath(b.config, addonPath(orgUUID, name)))
	if err != nil {
		return nil, false, fmt.Errorf("creating add-on workspace client: %w", err)
	}
	obj, err := client.Resource(apiExportGVR).Get(ctx, export, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	resources, _, _ := unstructured.NestedSlice(obj.Object, "spec", "resources")
	out := make([]schema.GroupResource, 0, len(resources))
	for _, r := range resources {
		res, _ := r.(map[string]interface{})
		group, _ := res["group"].(string)
		resourceName, _ := res["name"].(string)
		if resourceName == "" {
			continue
		}
		out = append(out, schema.GroupResource{Group: group, Resource: resourceName})
	}
	return out, true, nil
}

// AddonExportExists reports whether the workspace of the add-on name holds an
// APIExport called export.
func (b *Bootstrapper) AddonExportExists(ctx context.Context, orgUUID, name, export string) (bool, error) {
	_, exists, err := b.AddonExportResources(ctx, orgUUID, name, export)
	return exists, err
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
	// UIApprovedDigest is the digest of the add-on's main.js a workspace
	// admin approved for the workspace, and UIApprovedBy who did
	// (AddonUIApprovedDigestAnnotation).
	UIApprovedDigest string
	UIApprovedBy     string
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

		UIApprovedDigest: binding.GetAnnotations()[extensionsv1alpha1.AddonUIApprovedDigestAnnotation],
		UIApprovedBy:     binding.GetAnnotations()[extensionsv1alpha1.AddonUIApprovedByAnnotation],
	}
}

// EnsureAddonBinding binds the team workspace wsUUID to export in the
// workspace of the add-on addon: an APIBinding named after the add-on, which
// accepts the export's claims as they are now. Every workspace that binds a
// core add-on binds the one APIExport. Idempotent.
//
// The binding is all it writes. What members may do with the API, what the
// add-on's server may do for them, and the claims it accepts from then on are
// the workspace's roles and claims, which pkg/hub/controllers/addonroles
// brings to the binding once kcp reports it.
func (b *Bootstrapper) EnsureAddonBinding(ctx context.Context, orgUUID, wsUUID, addon, export string) (bool, error) {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return false, fmt.Errorf("creating workspace client: %w", err)
	}
	served, err := workspaceServedClaimGroups(ctx, client)
	if err != nil {
		return false, fmt.Errorf("listing bindings in %s/%s: %w", orgUUID, wsUUID, err)
	}
	binding, err := b.addonBindingFor(ctx, orgUUID, addon, export, served)
	if err != nil {
		return false, err
	}
	return createAddonBinding(ctx, client, binding)
}

// addonBinding is the APIBinding of the add-on addon of organization orgUUID
// to its APIExport export, named after the add-on, with its built-in claims
// accepted. Cross-export claims are scoped to the workspace's bound add-ons
// by EnsureAddonBinding and syncAddonClaims.
func (b *Bootstrapper) addonBinding(ctx context.Context, orgUUID, addon, export string) (*unstructured.Unstructured, error) {
	return b.addonBindingFor(ctx, orgUUID, addon, export, nil)
}

func (b *Bootstrapper) addonBindingFor(ctx context.Context, orgUUID, addon, export string, served map[servedGroup]bool) (*unstructured.Unstructured, error) {
	claims, err := b.addonClaims(ctx, orgUUID, addon, export, served)
	if err != nil {
		return nil, err
	}
	return toUnstructured(&apisv1alpha2.APIBinding{
		TypeMeta: metav1.TypeMeta{APIVersion: apisv1alpha2.SchemeGroupVersion.String(), Kind: "APIBinding"},
		ObjectMeta: metav1.ObjectMeta{
			Name:   addon,
			Labels: map[string]string{extensionsv1alpha1.AddonLabel: addon},
		},
		Spec: apisv1alpha2.APIBindingSpec{
			Reference: apisv1alpha2.BindingReference{
				Export: &apisv1alpha2.ExportBindingReference{Path: addonPath(orgUUID, addon), Name: export},
			},
			PermissionClaims: claims,
		},
	})
}

// createAddonBinding creates binding in the workspace client addresses. One
// of the name that is there already is taken as it is, unless kcp is still
// removing it: that one would take this bind with it.
func createAddonBinding(ctx context.Context, client dynamic.Interface, binding *unstructured.Unstructured) (bool, error) {
	name := binding.GetName()
	if _, err := client.Resource(apiBindingGVR).Create(ctx, binding, metav1.CreateOptions{}); err != nil {
		if !errors.IsAlreadyExists(err) {
			return false, fmt.Errorf("creating APIBinding %s: %w", name, err)
		}
		existing, err := client.Resource(apiBindingGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil && !errors.IsNotFound(err) {
			return false, err
		}
		if err != nil || existing.GetDeletionTimestamp() != nil {
			return false, errors.NewConflict(apiBindingGVR.GroupResource(), name, fmt.Errorf("the add-on is still being unbound; try again in a moment"))
		}
		return false, nil
	}
	return true, nil
}

// addonClaims is the permission claims of an add-on's APIExport that apply in
// a workspace serving served, accepted: built-in claims plus cross-export
// claims whose (group, identityHash) is in served.
func (b *Bootstrapper) addonClaims(ctx context.Context, orgUUID, addon, export string, served map[servedGroup]bool) ([]apisv1alpha2.AcceptablePermissionClaim, error) {
	raw, err := b.addonExportClaims(ctx, orgUUID, addon, export)
	if err != nil {
		return nil, err
	}
	logUnrecognizedClaims(ctx, addon, raw)
	return acceptedClaims(filterAddonClaims(raw, served)), nil
}

// addonExportClaims reads the raw permission claims declared on an add-on's
// APIExport.
func (b *Bootstrapper) addonExportClaims(ctx context.Context, orgUUID, addon, export string) ([]apisv1alpha2.PermissionClaim, error) {
	client, err := dynamic.NewForConfig(configForPath(b.config, addonPath(orgUUID, addon)))
	if err != nil {
		return nil, fmt.Errorf("creating add-on workspace client: %w", err)
	}
	object, err := client.Resource(apiExportGVR).Get(ctx, export, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading APIExport %s of add-on %s: %w", export, addon, err)
	}
	var typed apisv1alpha2.APIExport
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &typed); err != nil {
		return nil, fmt.Errorf("decoding APIExport %s of add-on %s: %w", export, addon, err)
	}
	return typed.Spec.PermissionClaims, nil
}

// boundAddonRules is what the members of the team workspace wsUUID may do
// with the APIs of the add-ons it has bound: everything, on each resource of
// each bound APIExport. The tenant-admin role is an allowlist, so without
// these a bound API would be served and nobody could use it.
//
// The rules are read off the APIExports as they are now, whenever the
// workspace is reconciled: on every change to one of its APIBindings, and on
// every change of an APIExport in the workspace of an add-on it binds
// (pkg/hub/controllers/addonroles).
func (b *Bootstrapper) boundAddonRules(ctx context.Context, orgUUID, wsUUID string) ([]rbacv1.PolicyRule, error) {
	all, _, err := b.boundAddonRulesWithReadOnly(ctx, orgUUID, wsUUID)
	return all, err
}

func (b *Bootstrapper) boundAddonRulesWithReadOnly(ctx context.Context, orgUUID, wsUUID string) ([]rbacv1.PolicyRule, []rbacv1.PolicyRule, error) {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return nil, nil, fmt.Errorf("creating workspace client: %w", err)
	}
	bindings, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: extensionsv1alpha1.AddonLabel})
	if err != nil {
		return nil, nil, fmt.Errorf("listing add-on bindings in %s/%s: %w", orgUUID, wsUUID, err)
	}
	var rules []rbacv1.PolicyRule
	var readOnlySubresources []rbacv1.PolicyRule
	for i := range bindings.Items {
		binding := &bindings.Items[i]
		if binding.GetDeletionTimestamp() != nil {
			continue
		}
		exportName, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "name")
		exportClient, err := dynamic.NewForConfig(configForPath(b.config, addonPath(orgUUID, binding.GetName())))
		if err != nil {
			return nil, nil, fmt.Errorf("creating add-on workspace client: %w", err)
		}
		export, err := exportClient.Resource(apiExportGVR).Get(ctx, exportName, metav1.GetOptions{})
		if errors.IsNotFound(err) || errors.IsForbidden(err) {
			// The add-on or its APIExport is gone: nothing is served.
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("reading APIExport %s of add-on %s: %w", exportName, binding.GetName(), err)
		}
		readOnly := parseReadOnlyVerbs(export)
		resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
		for _, r := range resources {
			res, _ := r.(map[string]interface{})
			group, _ := res["group"].(string)
			name, _ := res["name"].(string)
			if name == "" {
				continue
			}
			// "use" is what an agent's or a project's ServiceAccount needs on
			// a Model or a ToolConnection. A member can already rewrite the
			// object, so holding it gives them nothing; they hold it so that
			// kcp lets them grant it to such a ServiceAccount.
			verbs := []string{"get", "list", "watch", "create", "update", "patch", "delete", "deletecollection", "use"}
			if strings.Contains(name, "/") {
				// A verb the add-on serves on the resource. kcp names the
				// permission after the HTTP method the caller used.
				verbs = []string{"*"}
				if readOnly[name] {
					readOnlySubresources = append(readOnlySubresources, rbacv1.PolicyRule{
						APIGroups: []string{group}, Resources: []string{name}, Verbs: []string{"create"},
					})
				}
			}
			rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{group}, Resources: []string{name}, Verbs: verbs})
		}
	}
	return rules, readOnlySubresources, nil
}

func parseReadOnlyVerbs(export *unstructured.Unstructured) map[string]bool {
	raw := export.GetAnnotations()[install.ReadOnlyVerbsAnnotation]
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	out := map[string]bool{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if strings.Contains(entry, "/") {
			out[entry] = true
		}
	}
	return out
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
// NotFound. The grants that went with the binding follow it out when the
// workspace is reconciled (pkg/hub/controllers/addonroles). A binding the
// hub is moving to the add-on's new export (syncAddonExports) is already
// being removed; unbinding it cancels the new one.
func (b *Bootstrapper) DeleteAddonBinding(ctx context.Context, orgUUID, wsUUID, addon string) error {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating workspace client: %w", err)
	}
	binding, err := client.Resource(apiBindingGVR).Get(ctx, addon, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if binding.GetLabels()[extensionsv1alpha1.AddonLabel] != addon {
		return nil
	}
	if binding.GetDeletionTimestamp() != nil {
		return releaseAddonBinding(ctx, client, binding)
	}
	if err := client.Resource(apiBindingGVR).Delete(ctx, addon, metav1.DeleteOptions{}); err != nil && !errors.IsNotFound(err) {
		return err
	}
	return nil
}
