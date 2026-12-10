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
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// RequirementTimeout bounds the wait for the hub to bind a required add-on.
var RequirementTimeout = 2 * time.Minute

// OptionalRequirementTimeout bounds the wait for the hub to bind an optional
// requirement before init treats it as absent on the platform.
var OptionalRequirementTimeout = 15 * time.Second

// BindRequirements says, in the workspace's Addon, which add-ons this one
// requires, waits for the hub to bind the export of each of them in the
// add-on's own workspace, and writes the identity of each into the
// permission claims of export on the API groups that export serves.
//
// A claim on a kind of another APIExport names that export by its identity
// hash, which kcp records on a binding of the export. Binding a required
// add-on's export takes the right to `bind` it, in a workspace an author of
// this add-on need not reach (a core add-on's is the platform's), so the hub
// makes the binding for whatever the Addon's spec.requires names: a published
// core add-on, or a published add-on of the same organization
// (pkg/hub/kcp/addonrequirements.go). It is named after the required add-on,
// labelled extensionsv1alpha1.RequiredAddonLabel with its name, accepts none
// of its claims, and goes once the add-on is no longer required. init needs
// no credential beyond its own workspace for any of it.
//
// An optional requirement that is absent on the platform (no APIBinding created
// by the hub within OptionalRequirementTimeout) is skipped cleanly, and only
// unresolved claims whose API group belongs to an absent optional requirement
// are pruned from export. Once the hub creates the binding, init waits up to
// RequirementTimeout for kcp to finish binding it.
//
// A claim on a group neither a required add-on nor the hub serves is refused
// with what to add: kcp would refuse the export for its missing identity, and
// an add-on serving it would never be bound here.
//
// cl addresses the add-on's workspace.
func BindRequirements(ctx context.Context, cl dynamic.Interface, export *unstructured.Unstructured, requires []extensionsv1alpha1.AddonRequirement) error {
	if len(requires) > 0 {
		if err := DeclareRequirements(ctx, cl, requires); err != nil {
			return err
		}
	}
	// The hub's kinds an add-on may claim (an AddonRequest, say) are served
	// by the hub's exports, which the add-on's WorkspaceType binds into its
	// workspace already: their identity is read off those bindings.
	identities, err := hubIdentities(ctx, cl)
	if err != nil {
		return err
	}
	required := map[string]string{}
	missingOptional := map[string]bool{}
	for _, requirement := range requires {
		bound, err := requirementIdentities(ctx, cl, requirement.Name, requirement.Optional)
		if err != nil {
			if requirement.Optional && errors.Is(err, errOptionalRequirementAbsent) {
				missingOptional[requirement.Name] = true
				continue
			}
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
	kept := make([]any, 0, len(claims))
	for _, raw := range claims {
		claim, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("APIExport %s: a permission claim is not a mapping", export.GetName())
		}
		// A verb ("instances/exec") is its resource's: one export may serve
		// kinds of one group under different identities.
		group, _ := claim["group"].(string)
		resource, _ := claim["resource"].(string)
		plural, _, _ := strings.Cut(resource, "/")
		if identity, ok := identities[schema.GroupResource{Group: group, Resource: plural}]; ok {
			claim["identityHash"] = identity
			kept = append(kept, claim)
			continue
		}
		if hash, _ := claim["identityHash"].(string); hash != "" || builtinGroup(group) {
			kept = append(kept, claim)
			continue
		}
		if name, ok := required[group]; ok {
			return fmt.Errorf("APIExport %s claims %s of %s, which the required add-on %s does not serve", export.GetName(), resource, group, name)
		}
		if matchesMissingOptional(group, missingOptional) {
			continue
		}
		return fmt.Errorf("APIExport %s claims %s of %s, which no add-on it requires serves: require the add-on that serves %s (addon.Use, or spec.requires)", export.GetName(), resource, group, group)
	}
	return unstructured.SetNestedSlice(export.Object, kept, "spec", "permissionClaims")
}

// matchesMissingOptional reports whether API group belongs to an optional
// requirement that was absent on the platform.
func matchesMissingOptional(group string, missing map[string]bool) bool {
	if len(missing) == 0 || group == "" {
		return false
	}
	label, _, _ := strings.Cut(group, ".")
	return missing[label] || missing["addon-"+label]
}

// builtinGroup reports whether group is one of Kubernetes' or kcp's own,
// whose kinds a claim names without an identity.
func builtinGroup(group string) bool {
	return group == "" || strings.HasSuffix(group, ".k8s.io") || group == "apis.kcp.io"
}

// DeclareRequirements writes requires into spec.requires of the workspace's
// Addon, which is what has the hub bind them here. Unchanged, it writes
// nothing.
func DeclareRequirements(ctx context.Context, cl dynamic.Interface, requires []extensionsv1alpha1.AddonRequirement) error {
	path, err := workspacePathOf(ctx, cl)
	if err != nil {
		return fmt.Errorf("resolving the workspace's Addon: %w", err)
	}
	name := path[strings.LastIndex(path, ":")+1:]
	addon, err := cl.Resource(addonGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("workspace %s has no Addon %q to require other add-ons with: the hub binds what an add-on's Addon requires", path, name)
	}
	if err != nil {
		return fmt.Errorf("reading Addon %s: %w", name, err)
	}
	var desired []any
	for _, requirement := range requires {
		entry, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&requirement)
		if err != nil {
			return err
		}
		desired = append(desired, entry)
	}
	current, _, _ := unstructured.NestedSlice(addon.Object, "spec", "requires")
	if reflect.DeepEqual(current, desired) {
		return nil
	}
	if err := unstructured.SetNestedSlice(addon.Object, desired, "spec", "requires"); err != nil {
		return err
	}
	if _, err := cl.Resource(addonGVR).Update(ctx, addon, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("writing the requirements of Addon %s: %w", name, err)
	}
	return nil
}

// hubExportsPath is the workspace of the hub's own exports.
const hubExportsPath = "root:railgrid:system:controllers"

// hubIdentities is the identity of every resource the add-on's workspace
// binds from the hub's own exports.
func hubIdentities(ctx context.Context, cl dynamic.Interface) (map[schema.GroupResource]string, error) {
	list, err := cl.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing the workspace's bindings: %w", err)
	}
	identities := map[schema.GroupResource]string{}
	for i := range list.Items {
		binding := &list.Items[i]
		if path, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "path"); path != hubExportsPath {
			continue
		}
		for resource, identity := range boundIdentities(binding) {
			identities[resource] = identity
		}
	}
	return identities, nil
}

// boundIdentities is the identity of each resource binding brings.
func boundIdentities(binding *unstructured.Unstructured) map[schema.GroupResource]string {
	identities := map[schema.GroupResource]string{}
	resources, _, _ := unstructured.NestedSlice(binding.Object, "status", "boundResources")
	for _, raw := range resources {
		resource, _ := raw.(map[string]any)
		group, _ := resource["group"].(string)
		plural, _ := resource["resource"].(string)
		if identity, _, _ := unstructured.NestedString(resource, "schema", "identityHash"); identity != "" {
			identities[schema.GroupResource{Group: group, Resource: plural}] = identity
		}
	}
	return identities
}

// errOptionalRequirementAbsent marks an optional required add-on that has no
// APIBinding created by the hub within OptionalRequirementTimeout.
var errOptionalRequirementAbsent = errors.New("optional requirement absent")

// requirementIdentities waits for the hub's binding of the required add-on
// name in the workspace cl addresses, and returns the identity of each
// resource it brings.
func requirementIdentities(ctx context.Context, cl dynamic.Interface, name string, optional bool) (map[schema.GroupResource]string, error) {
	var identities map[schema.GroupResource]string
	var last string
	seenBinding := false
	absentDeadline := time.Now().Add(OptionalRequirementTimeout)
	err := wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, RequirementTimeout, true, func(ctx context.Context) (bool, error) {
		binding, err := cl.Resource(apiBindingGVR).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			if optional && !seenBinding && time.Now().After(absentDeadline) {
				return false, errOptionalRequirementAbsent
			}
			last = "the hub has not bound it here yet"
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if binding.GetLabels()[extensionsv1alpha1.RequiredAddonLabel] != name {
			return false, fmt.Errorf("the APIBinding %s here is not the binding of a required add-on", name)
		}
		seenBinding = true
		identities = boundIdentities(binding)
		last = bindingProblem(binding)
		return len(identities) > 0, nil
	})
	if err != nil {
		if errors.Is(err, errOptionalRequirementAbsent) {
			return nil, errOptionalRequirementAbsent
		}
		return nil, fmt.Errorf("waiting for the hub to bind its APIExport in this workspace (%s): the hub binds a published core add-on, or a published add-on of this organization, once the Addon requires it: %w", last, err)
	}
	return identities, nil
}

// bindingProblem is what kcp says keeps binding from being bound, or that it
// has not said yet.
func bindingProblem(binding *unstructured.Unstructured) string {
	conditions, _, _ := unstructured.NestedSlice(binding.Object, "status", "conditions")
	var messages []string
	for _, raw := range conditions {
		condition, _ := raw.(map[string]any)
		if status, _ := condition["status"].(string); status == "False" {
			if message, _ := condition["message"].(string); message != "" && !slices.Contains(messages, message) {
				messages = append(messages, message)
			}
		}
	}
	if len(messages) == 0 {
		return "kcp has not bound it yet"
	}
	return strings.Join(messages, "; ")
}
