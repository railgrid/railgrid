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

package workloadidentity

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
)

// Grant is what an owner's ServiceAccount is given on objects the owner
// names: Verbs on the objects Names of Resource ("models", or a subresource,
// "linuxservers/harness") in Group. A Grant that names no object grants
// nothing: the role never holds a rule without resourceNames.
type Grant struct {
	Group    string
	Resource string
	Verbs    []string
	Names    []string
	// Every grants Verbs on every object of Resource: a rule without
	// resourceNames. For what has no name: FindAddons, and an add-on's own
	// workspace resource (the agents add-on's mcp, for a harness agent that
	// configures itself through it).
	Every bool
	// Role binds an existing ClusterRole of the workspace to the owner's
	// ServiceAccount instead of granting rules: a ClusterRoleBinding of its
	// own, named after the ServiceAccount and the role, kept like the
	// owner's role and binding. It is for a role the hub keeps in step with
	// the workspace (WorkspaceAccess), whose rules the add-on neither knows
	// nor writes. A Grant with Role set grants nothing else.
	Role string
}

// WorkspaceAccessRoleName is the ClusterRole the hub keeps in every team
// workspace with read access to the add-ons bound there: get, list and
// watch on every kind of each, and the call of its mcp endpoint, plus what
// finding them takes. Of an add-on that narrows what members get
// (install.MemberRulesAnnotation) it reads only what a member may. It is what an assistant needs to see and debug the
// workspace it runs in, and nothing that changes it: an add-on checks each
// tool call as the caller, so a tool that writes is refused to an identity
// that holds only this.
const WorkspaceAccessRoleName = "railgrid:workspace-access"

// WorkspaceAccess binds WorkspaceAccessRoleName to the owner's identity.
var WorkspaceAccess = Grant{Role: WorkspaceAccessRoleName}

// WorkspaceToolsRoleName is the ClusterRole the hub keeps in every team
// workspace with every verb of every add-on bound there, plus what finding
// them takes: what a workspace Token holds, and what an Agent with write
// workspace access is bound to. Of an add-on that narrows what members get
// (install.MemberRulesAnnotation) it holds only what a member holds, since
// any member can bind it to an agent or mint a Token. It covers
// WorkspaceAccessRoleName.
const WorkspaceToolsRoleName = "railgrid:workspace-tools"

// WorkspaceTools binds WorkspaceToolsRoleName to the owner's identity.
var WorkspaceTools = Grant{Role: WorkspaceToolsRoleName}

// RoleBindingName is the ClusterRoleBinding that binds role to the
// ServiceAccount name: the name, a dash, and the role with every character
// a name may not have replaced by a dash.
func RoleBindingName(name, role string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(role) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return name + "-" + strings.Trim(b.String(), "-.")
}

// roles is the roles the grants bind, sorted, once each.
func roles(grants []Grant) []string {
	var out []string
	for _, g := range grants {
		if g.Role != "" && !slices.Contains(out, g.Role) {
			out = append(out, g.Role)
		}
	}
	slices.Sort(out)
	return out
}

// FindAddons lets an owner's identity find the add-ons its workspace has
// bound (the APIBindings labelled extensions.railgrid.ai/addon), which a turn
// does to offer their tools. It is the one grant without names: the bindings
// are the workspace's, not something the owner names, and reading them says
// which add-ons there are and nothing more. Using an add-on's tools (its mcp
// resource) stays a person's grant.
var FindAddons = Grant{Group: "apis.kcp.io", Resource: "apibindings", Verbs: []string{"get", "list"}, Every: true}

// Uses is what an owner's ServiceAccount is granted, read off the owner as it
// is now. c reads the owner's workspace as the add-on, from the manager's
// cache: whatever kind Uses reads besides the owner needs a Watch, or a change
// to it reaches nobody.
type Uses func(ctx context.Context, c client.Reader, owner Owner) ([]Grant, error)

// Watch is a kind Uses reads besides the owner, and the owners an event on
// one of its objects reconciles.
type Watch struct {
	Object  client.Object
	Handler mchandler.EventHandlerFunc
}

// Rules is the rules of the role that grants grants: one per group,
// resource and set of verbs, with every name granted it, sorted, so the same
// grants always make the same role. A grant without names makes no rule; one
// for Every object makes one without resourceNames.
func Rules(grants []Grant) []rbacv1.PolicyRule {
	type key struct{ group, resource, verbs string }
	names := map[key]map[string]bool{}
	every := map[key]bool{}
	for _, g := range grants {
		if g.Role != "" {
			continue
		}
		verbs := slices.Clone(g.Verbs)
		slices.Sort(verbs)
		verbs = slices.Compact(verbs)
		k := key{g.Group, g.Resource, strings.Join(verbs, ",")}
		if g.Every && len(verbs) > 0 && g.Resource != "" {
			every[k] = true
			continue
		}
		for _, name := range g.Names {
			if name = strings.TrimSpace(name); name == "" || len(verbs) == 0 || g.Resource == "" {
				continue
			}
			if names[k] == nil {
				names[k] = map[string]bool{}
			}
			names[k][name] = true
		}
	}
	for k := range every {
		names[k] = nil
	}
	keys := slices.Collect(maps.Keys(names))
	slices.SortFunc(keys, func(a, b key) int {
		return strings.Compare(a.group+"/"+a.resource+"/"+a.verbs, b.group+"/"+b.resource+"/"+b.verbs)
	})
	rules := make([]rbacv1.PolicyRule, 0, len(keys))
	for _, k := range keys {
		rule := rbacv1.PolicyRule{APIGroups: []string{k.group}, Resources: []string{k.resource}, Verbs: strings.Split(k.verbs, ",")}
		if !every[k] {
			rule.ResourceNames = slices.Sorted(maps.Keys(names[k]))
		}
		rules = append(rules, rule)
	}
	return rules
}

// grant brings the owner's ClusterRole and ClusterRoleBinding, both named
// like its ServiceAccount, to grants: labelled for the add-on's claims, owned
// by this incarnation of the owner, the role holding Rules(grants) and the
// binding giving it to the ServiceAccount and nobody else. One edited by hand
// is put back; one the claims no longer reach (its label taken off) is
// reported, not taken over.
func (r *Reconciler) grant(ctx context.Context, c client.Client, owner Owner, name string, grants []Grant) error {
	role := &rbacv1.ClusterRole{Rules: Rules(grants)}
	if err := r.keep(ctx, c, owner, "ClusterRole", name, role, func(existing client.Object) bool {
		have := existing.(*rbacv1.ClusterRole)
		if have.AggregationRule == nil && equality.Semantic.DeepEqual(have.Rules, role.Rules) {
			return false
		}
		have.AggregationRule, have.Rules = nil, role.Rules
		return true
	}); err != nil {
		return err
	}
	subjects := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: Namespace, Name: name}}
	if err := r.bind(ctx, c, owner, name, name, subjects); err != nil {
		return err
	}
	return r.bindRoles(ctx, c, owner, name, roles(grants), subjects)
}

// bind keeps the ClusterRoleBinding name of the owner, giving ClusterRole
// role to subjects and nobody else.
func (r *Reconciler) bind(ctx context.Context, c client.Client, owner Owner, name, role string, subjects []rbacv1.Subject) error {
	binding := &rbacv1.ClusterRoleBinding{
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role},
		Subjects: subjects,
	}
	return r.keep(ctx, c, owner, "ClusterRoleBinding", name, binding, func(existing client.Object) bool {
		have := existing.(*rbacv1.ClusterRoleBinding)
		if have.RoleRef != binding.RoleRef {
			// kcp refuses to change a roleRef, and the add-on deletes nothing:
			// the update below fails and says so.
			have.RoleRef = binding.RoleRef
			return true
		}
		if equality.Semantic.DeepEqual(have.Subjects, subjects) {
			return false
		}
		have.Subjects = subjects
		return true
	})
}

// bindRoles keeps one ClusterRoleBinding per role the grants bind
// (RoleBindingName), giving the role to subjects. A binding the owner no
// longer asks for is emptied, not deleted: the add-on deletes nothing, and
// a binding with no subject grants nothing. kcp's garbage collector takes
// it with the owner.
func (r *Reconciler) bindRoles(ctx context.Context, c client.Client, owner Owner, name string, wanted []string, subjects []rbacv1.Subject) error {
	bindings := map[string]string{}
	for _, role := range wanted {
		bindings[RoleBindingName(name, role)] = role
	}
	var list rbacv1.ClusterRoleBindingList
	if err := c.List(ctx, &list, client.MatchingLabels{OwnerLabel: r.addonName}); err != nil {
		return fmt.Errorf("listing the ClusterRoleBindings of %s: %w", owner.GetName(), err)
	}
	for i := range list.Items {
		have := &list.Items[i]
		if !ownedBy(have, owner) || have.Name == name {
			continue
		}
		if _, keep := bindings[have.Name]; keep || len(have.Subjects) == 0 {
			continue
		}
		have.Subjects = nil
		if err := c.Update(ctx, have); err != nil {
			return fmt.Errorf("emptying ClusterRoleBinding %s: %w", have.Name, err)
		}
	}
	for _, role := range wanted {
		if err := r.bind(ctx, c, owner, RoleBindingName(name, role), role, subjects); err != nil {
			return err
		}
	}
	return nil
}

// keep creates want, a ClusterRole or ClusterRoleBinding of the owner named
// name, or brings the existing one back to it: mend reports whether it had
// to change the existing object's content, and changes it.
func (r *Reconciler) keep(ctx context.Context, c client.Client, owner Owner, kind, name string, want client.Object, mend func(existing client.Object) bool) error {
	ref := r.ownerReference(owner)
	existing := want.DeepCopyObject().(client.Object)
	err := c.Get(ctx, client.ObjectKey{Name: name}, existing)
	if apierrors.IsNotFound(err) {
		want.SetName(name)
		want.SetLabels(map[string]string{OwnerLabel: r.addonName})
		want.SetOwnerReferences([]metav1.OwnerReference{ref})
		err = c.Create(ctx, want)
		if apierrors.IsAlreadyExists(err) {
			// It exists, and the claim does not reach it: someone took the
			// label off. Only they can put it back.
			return fmt.Errorf("%s %s exists without %s=%s, outside the add-on's reach", kind, name, OwnerLabel, r.addonName)
		}
		if err != nil {
			return fmt.Errorf("creating %s %s: %w", kind, name, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading %s %s: %w", kind, name, err)
	}

	changed := mend(existing)
	owned := []metav1.OwnerReference{ref}
	if !equality.Semantic.DeepEqual(existing.GetOwnerReferences(), owned) {
		existing.SetOwnerReferences(owned)
		changed = true
	}
	if existing.GetLabels()[OwnerLabel] != r.addonName {
		labels := maps.Clone(existing.GetLabels())
		if labels == nil {
			labels = map[string]string{}
		}
		labels[OwnerLabel] = r.addonName
		existing.SetLabels(labels)
		changed = true
	}
	if !changed {
		return nil
	}
	if err := c.Update(ctx, existing); err != nil {
		return fmt.Errorf("repairing %s %s: %w", kind, name, err)
	}
	return nil
}

// ownedBy reports whether obj's controller is this incarnation of owner.
func ownedBy(obj, owner client.Object) bool {
	ref := metav1.GetControllerOf(obj)
	return ref != nil && ref.UID == owner.GetUID()
}
