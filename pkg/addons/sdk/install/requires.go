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

	"golang.org/x/sync/errgroup"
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

// ClaimBindTimeout bounds the extra wait once a required add-on's APIBinding
// has settled with some bound resources but still omits a resource the export
// claims (for example a virtual ClusterCachedResourceEndpointSlice resource
// whose binding lags behind CRD-backed resources).
var ClaimBindTimeout = 30 * time.Second

// maxConcurrentRequirements bounds the number of simultaneous APIBinding polls
// run by BindRequirements (matching AddonSpec.Requires's MaxItems=16 bound).
const maxConcurrentRequirements = 16

// requirementPollInterval is the upper bound between APIBinding polls.
const requirementPollInterval = 500 * time.Millisecond

// errSiblingFailed marks context cancellation triggered because another
// requirement in the same BindRequirements call failed fatally.
var errSiblingFailed = errors.New("sibling requirement failed")

type parsedClaim struct {
	raw           map[string]any
	group         string
	resource      string
	plural        schema.GroupResource
	needsIdentity bool
}

// parsePermissionClaim parses one APIExport permissionClaim entry so the
// pre-wait filter and final identity resolution always agree.
func parsePermissionClaim(raw any, exportName string) (parsedClaim, error) {
	claim, ok := raw.(map[string]any)
	if !ok {
		return parsedClaim{}, fmt.Errorf("APIExport %s: a permission claim is not a mapping", exportName)
	}
	// A verb ("instances/exec") is its resource's: one export may serve
	// kinds of one group under different identities.
	group, _ := claim["group"].(string)
	resource, _ := claim["resource"].(string)
	plural, _, _ := strings.Cut(resource, "/")
	hash, _ := claim["identityHash"].(string)
	return parsedClaim{
		raw:           claim,
		group:         group,
		resource:      resource,
		plural:        schema.GroupResource{Group: group, Resource: plural},
		needsIdentity: hash == "" && !builtinGroup(group),
	}, nil
}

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
	claims, _, err := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	if err != nil {
		return fmt.Errorf("reading the permission claims of APIExport %s: %w", export.GetName(), err)
	}
	parsed := make([]parsedClaim, 0, len(claims))
	claimedByGroup := map[string][]string{}
	for _, raw := range claims {
		claim, err := parsePermissionClaim(raw, export.GetName())
		if err != nil {
			return err
		}
		parsed = append(parsed, claim)
		if !claim.needsIdentity || identities[claim.plural] != "" {
			continue
		}
		if !slices.Contains(claimedByGroup[claim.group], claim.plural.Resource) {
			claimedByGroup[claim.group] = append(claimedByGroup[claim.group], claim.plural.Resource)
		}
	}
	type requirementResult struct {
		bound           map[schema.GroupResource]string
		missingOptional bool
		err             error
	}

	required := map[string]string{}
	missingOptional := map[string]bool{}
	if len(requires) > 0 {
		results := make([]requirementResult, len(requires))
		reqCtx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)

		var g errgroup.Group
		g.SetLimit(maxConcurrentRequirements)
		for i, requirement := range requires {
			if reqCtx.Err() != nil {
				results[i].err = reqCtx.Err()
				continue
			}
			g.Go(func() error {
				bound, err := requirementIdentities(reqCtx, cl, requirement.Name, requirement.Optional, claimedByGroup)
				if err != nil {
					if requirement.Optional && errors.Is(err, errOptionalRequirementAbsent) {
						results[i].missingOptional = true
						return nil
					}
					results[i].err = err
					cancel(errSiblingFailed)
					return nil
				}
				results[i].bound = bound
				return nil
			})
		}
		_ = g.Wait()

		var firstSiblingCanceledErr error
		var firstSiblingCanceledName string
		for i, requirement := range requires {
			err := results[i].err
			if err == nil {
				continue
			}
			if errors.Is(err, context.Canceled) && ctx.Err() == nil && errors.Is(context.Cause(reqCtx), errSiblingFailed) {
				if firstSiblingCanceledErr == nil {
					firstSiblingCanceledErr = err
					firstSiblingCanceledName = requirement.Name
				}
				continue
			}
			return fmt.Errorf("required add-on %s: %w", requirement.Name, err)
		}
		if firstSiblingCanceledErr != nil {
			return fmt.Errorf("required add-on %s: %w", firstSiblingCanceledName, firstSiblingCanceledErr)
		}

		for i, requirement := range requires {
			if results[i].missingOptional {
				missingOptional[requirement.Name] = true
				continue
			}
			resources := make([]schema.GroupResource, 0, len(results[i].bound))
			for resource := range results[i].bound {
				resources = append(resources, resource)
			}
			slices.SortFunc(resources, func(a, b schema.GroupResource) int {
				if c := strings.Compare(a.Group, b.Group); c != 0 {
					return c
				}
				return strings.Compare(a.Resource, b.Resource)
			})
			for _, resource := range resources {
				if other, ok := required[resource.Group]; ok && other != requirement.Name {
					return fmt.Errorf("required add-ons %s and %s both serve %s", other, requirement.Name, resource.Group)
				}
				required[resource.Group] = requirement.Name
				identities[resource] = results[i].bound[resource]
			}
		}
	}
	kept := make([]any, 0, len(parsed))
	for _, claim := range parsed {
		if identity, ok := identities[claim.plural]; ok {
			claim.raw["identityHash"] = identity
			kept = append(kept, claim.raw)
			continue
		}
		if !claim.needsIdentity {
			kept = append(kept, claim.raw)
			continue
		}
		if name, ok := required[claim.group]; ok {
			return fmt.Errorf("APIExport %s claims %s of %s, which the required add-on %s does not serve", export.GetName(), claim.resource, claim.group, name)
		}
		if matchesMissingOptional(claim.group, missingOptional) {
			continue
		}
		return fmt.Errorf("APIExport %s claims %s of %s, which no add-on it requires serves: require the add-on that serves %s (addon.Use, or spec.requires)", export.GetName(), claim.resource, claim.group, claim.group)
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
// resource it brings. It keeps waiting until the binding has settled and
// covers every claimed resource for groups the binding serves (bounded by
// ClaimBindTimeout once settled so a genuinely unserved claim still produces
// BindRequirements' diagnostic error).
func requirementIdentities(ctx context.Context, cl dynamic.Interface, name string, optional bool, claimedByGroup map[string][]string) (map[schema.GroupResource]string, error) {
	var identities map[schema.GroupResource]string
	var last string
	seenBinding := false
	settled := false
	var partialSince time.Time
	pollInterval := requirementPollInterval
	if optional {
		if bounded := OptionalRequirementTimeout / 8; bounded < pollInterval {
			pollInterval = max(10*time.Millisecond, bounded)
		}
	}
	absentDeadline := time.Now().Add(OptionalRequirementTimeout)
	err := wait.PollUntilContextTimeout(ctx, pollInterval, RequirementTimeout, true, func(ctx context.Context) (bool, error) {
		binding, err := cl.Resource(apiBindingGVR).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			if optional && !seenBinding && time.Now().After(absentDeadline) {
				return false, errOptionalRequirementAbsent
			}
			settled = false
			partialSince = time.Time{}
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
		if len(identities) == 0 {
			settled = false
			partialSince = time.Time{}
			return false, nil
		}
		if !bindingSettled(binding) {
			settled = false
			partialSince = time.Time{}
			if phase, _, _ := unstructured.NestedString(binding.Object, "status", "phase"); last == "kcp has not bound it yet" && phase != "" {
				last = "binding phase is " + phase
			}
			return false, nil
		}
		settled = true
		missing := missingClaimedResources(identities, claimedByGroup)
		if len(missing) == 0 {
			return true, nil
		}
		if partialSince.IsZero() {
			partialSince = time.Now()
		}
		last = fmt.Sprintf("binding has not bound claimed resources yet: %s", strings.Join(missing, ", "))
		return time.Since(partialSince) >= ClaimBindTimeout, nil
	})
	if err != nil {
		if errors.Is(err, errOptionalRequirementAbsent) {
			return nil, errOptionalRequirementAbsent
		}
		if len(identities) > 0 && settled && ctx.Err() == nil {
			return identities, nil
		}
		return nil, fmt.Errorf("waiting for the hub to bind its APIExport in this workspace (%s): the hub binds a published core add-on, or a published add-on of this organization, once the Addon requires it: %w", last, err)
	}
	return identities, nil
}

// bindingSettled reports whether kcp has finished reconciling binding's
// boundResources. Fixtures that omit status.phase and binding conditions are
// treated as settled. A permanent BindingUpToDate=False condition (such as
// NamingConflicts on an unrelated resource) does not block a Bound binding.
func bindingSettled(binding *unstructured.Unstructured) bool {
	if phase, _, _ := unstructured.NestedString(binding.Object, "status", "phase"); phase != "" && phase != "Bound" {
		return false
	}
	conditions, _, _ := unstructured.NestedSlice(binding.Object, "status", "conditions")
	initialCompleted := false
	upToDateFalse := false
	upToDateReason := ""
	for _, raw := range conditions {
		condition, _ := raw.(map[string]any)
		condType, _ := condition["type"].(string)
		status, _ := condition["status"].(string)
		switch condType {
		case "InitialBindingCompleted":
			if status != "True" {
				return false
			}
			initialCompleted = true
		case "BindingUpToDate":
			if status != "True" {
				upToDateFalse = true
				upToDateReason, _ = condition["reason"].(string)
			}
		}
	}
	if upToDateFalse {
		if initialCompleted {
			return upToDateReason != "WaitingForEstablished"
		}
		return upToDateReason == "NamingConflicts"
	}
	return true
}

// missingClaimedResources returns sorted "<group>/<resource>" entries that
// are claimed by the export for any group already present in identities but do
// not yet have an identityHash in identities.
func missingClaimedResources(identities map[schema.GroupResource]string, claimedByGroup map[string][]string) []string {
	if len(claimedByGroup) == 0 {
		return nil
	}
	groups := map[string]bool{}
	for resource := range identities {
		groups[resource.Group] = true
	}
	var missing []string
	for group := range groups {
		for _, plural := range claimedByGroup[group] {
			if identities[schema.GroupResource{Group: group, Resource: plural}] == "" {
				missing = append(missing, group+"/"+plural)
			}
		}
	}
	slices.Sort(missing)
	return missing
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
