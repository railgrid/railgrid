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

package install

import (
	"context"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// The workspaces add-ons live in, as the hub lays them out
// (pkg/hub/kcp/paths.go): a core add-on under coreAddonsPath, an
// organization's own next to its other add-ons, each named with
// orgAddonPrefix.
const (
	coreAddonsPath = "root:railgrid:system:addons"
	orgAddonPrefix = "addon-"
)

// BindRequirements binds, in the add-on's own workspace, the APIExport of
// every add-on it requires, and writes the identity of each into the
// permission claims of export on the API groups that export serves.
//
// A claim on a kind of another APIExport names that export by its identity
// hash, which kcp keeps in the export's status, in the required add-on's
// workspace. Binding the export is how the add-on learns it: kcp checks that
// init's credential may `bind` it, and records the identity of every resource
// it binds in the binding's status. So apiexport.yaml claims the other
// add-on's kinds and verbs with no identityHash, and init fills it in. The
// first run reads which export to bind from the required add-on's Addon, so
// its credential must also read that.
//
// The binding is named after the required add-on, labelled RequiredAddonLabel
// with its name, owned by owner, and accepts none of its claims. It stays
// while the add-on is required: a later run of init, with the server's own
// credential, reads the identity from it again and reaches nothing outside
// the add-on's workspace. A binding of an add-on no longer required is
// deleted.
//
// cl addresses the add-on's workspace, as config does; config also reaches the
// required add-ons' workspaces, to read the APIExport each Addon names.
func BindRequirements(ctx context.Context, config *rest.Config, cl dynamic.Interface, export *unstructured.Unstructured, requires []extensionsv1alpha1.AddonRequirement, owner *metav1.OwnerReference) error {
	if err := pruneRequirementBindings(ctx, cl, requires); err != nil {
		return err
	}
	if len(requires) == 0 {
		return nil
	}
	identities := map[schema.GroupResource]string{}
	required := map[string]string{}
	for _, requirement := range requires {
		bound, err := ensureRequirementBinding(ctx, config, cl, requirement.Name, owner)
		if err != nil {
			return fmt.Errorf("required add-on %s: %w", requirement.Name, err)
		}
		for resource, identity := range bound {
			if other, ok := required[resource.Group]; ok && other != requirement.Name {
				return fmt.Errorf("required add-ons %s and %s both serve %s", other, requirement.Name, resource.Group)
			}
			required[resource.Group] = requirement.Name
			identities[resource] = identity
		}
	}
	claims, _, err := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	if err != nil {
		return fmt.Errorf("reading the permission claims of APIExport %s: %w", export.GetName(), err)
	}
	for _, raw := range claims {
		claim, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("APIExport %s: a permission claim is not a mapping", export.GetName())
		}
		// A verb ("instances/exec") is its resource's: one export may serve
		// kinds of one group under different identities.
		group, _ := claim["group"].(string)
		resource, _ := claim["resource"].(string)
		resource, _, _ = strings.Cut(resource, "/")
		if identity, ok := identities[schema.GroupResource{Group: group, Resource: resource}]; ok {
			claim["identityHash"] = identity
		}
	}
	return unstructured.SetNestedSlice(export.Object, claims, "spec", "permissionClaims")
}

// RequiredAddonLabel marks the APIBinding, in an add-on's workspace, of an
// add-on it requires, with that add-on's name: BindRequirements made it, and
// deletes it once the add-on is no longer required.
const RequiredAddonLabel = "extensions.railgrid.ai/required-addon"

// pruneRequirementBindings deletes the bindings BindRequirements made for
// add-ons that requires no longer names.
func pruneRequirementBindings(ctx context.Context, cl dynamic.Interface, requires []extensionsv1alpha1.AddonRequirement) error {
	required := map[string]bool{}
	for _, requirement := range requires {
		required[requirement.Name] = true
	}
	bindings, err := cl.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: RequiredAddonLabel})
	if err != nil {
		return fmt.Errorf("listing the bindings of required add-ons: %w", err)
	}
	for i := range bindings.Items {
		binding := &bindings.Items[i]
		if required[binding.GetLabels()[RequiredAddonLabel]] {
			continue
		}
		if err := cl.Resource(apiBindingGVR).Delete(ctx, binding.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting APIBinding %s of an add-on no longer required: %w", binding.GetName(), err)
		}
	}
	return nil
}

// ensureRequirementBinding binds the export of the add-on name in the
// workspace cl addresses, unless it is bound there already, and returns the
// identity of each resource the binding brings.
func ensureRequirementBinding(ctx context.Context, config *rest.Config, cl dynamic.Interface, name string, owner *metav1.OwnerReference) (map[schema.GroupResource]string, error) {
	existing, err := cl.Resource(apiBindingGVR).Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		err = bindRequirement(ctx, config, cl, name, owner)
	case err == nil:
		err = mark(ctx, cl, apiBindingGVR, existing, owner, map[string]string{RequiredAddonLabel: name})
	}
	if err != nil {
		return nil, err
	}
	identities := map[schema.GroupResource]string{}
	err = wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, time.Minute, true, func(ctx context.Context) (bool, error) {
		binding, err := cl.Resource(apiBindingGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		resources, _, _ := unstructured.NestedSlice(binding.Object, "status", "boundResources")
		for _, raw := range resources {
			resource, _ := raw.(map[string]any)
			group, _ := resource["group"].(string)
			plural, _ := resource["resource"].(string)
			identity, _, _ := unstructured.NestedString(resource, "schema", "identityHash")
			if identity != "" {
				identities[schema.GroupResource{Group: group, Resource: plural}] = identity
			}
		}
		return len(identities) > 0, nil
	})
	if err != nil {
		return nil, fmt.Errorf("waiting for kcp to bind its APIExport in this workspace: %w", err)
	}
	return identities, nil
}

// bindRequirement creates the binding of the required add-on name's export:
// the one its Addon names, in its workspace.
func bindRequirement(ctx context.Context, config *rest.Config, cl dynamic.Interface, name string, owner *metav1.OwnerReference) error {
	own, err := workspacePathOf(ctx, cl)
	if err != nil {
		return err
	}
	path := coreAddonsPath + ":" + name
	if strings.HasPrefix(name, orgAddonPrefix) {
		path = own[:strings.LastIndex(own, ":")] + ":" + name
	}
	there := rest.CopyConfig(config)
	host := there.Host
	if i := strings.Index(host, "/clusters/"); i >= 0 {
		host = host[:i]
	}
	there.Host = strings.TrimSuffix(host, "/") + "/clusters/" + path
	addons, err := dynamic.NewForConfig(there)
	if err != nil {
		return err
	}
	addon, err := addons.Resource(extensionsv1alpha1.SchemeGroupVersion.WithResource("addons")).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return fmt.Errorf("no Addon %s in %s that this kubeconfig may read", name, path)
	}
	if err != nil {
		return fmt.Errorf("reading its Addon in %s: %w", path, err)
	}
	export, _, _ := unstructured.NestedString(addon.Object, "spec", "export", "name")
	if export == "" {
		return fmt.Errorf("it names no APIExport yet: run its init first")
	}
	binding := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiBindingGVR.GroupVersion().String(),
		"kind":       "APIBinding",
		"metadata": map[string]any{
			"name":   name,
			"labels": map[string]any{RequiredAddonLabel: name},
		},
		"spec": map[string]any{
			"reference": map[string]any{"export": map[string]any{"path": path, "name": export}},
		},
	}}
	withOwner(binding, owner)
	if _, err := cl.Resource(apiBindingGVR).Create(ctx, binding, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("binding APIExport %s of %s in this workspace: %w", export, path, err)
	}
	return nil
}
