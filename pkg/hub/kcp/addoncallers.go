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
	"reflect"
	"slices"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// AddonCallersRoleName is the role, and its binding, by which the servers of
// the core add-ons a team workspace has bound act there for their callers.
//
// kcp forwards an add-on a request and says who it is from; it hands on no
// token of theirs. An add-on that then does something in the workspace for
// the caller (a tool of its MCP endpoint) asks kcp, as itself, to be taken
// for them. This role is what lets it: impersonation, granted in the
// workspace that bound the add-on and nowhere else. kcp checks it there,
// keeps the impersonated request inside the workspace, and refuses the groups
// that are more than a member (system:masters).
//
// It is still everything a member of the workspace may do, held by the
// add-on's server. Only a core add-on gets it: one the platform runs.
const AddonCallersRoleName = "railgrid:addon-callers"

func addonCallersRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		// The workspace's entry gate, which kcp asks of the add-on's server
		// before anything else it does here.
		{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
		{APIGroups: []string{""}, Resources: []string{"users", "groups", "serviceaccounts"}, Verbs: []string{"impersonate"}},
	}
}

// coreAddonServer is the server of the core add-on name as kcp names it in
// another workspace: the ServiceAccount its init makes, default/<name>, of
// the add-on's logical cluster. The cluster is read every time: a core
// add-on's workspace that is deleted and made again has another, and a
// subject naming the old one would leave the add-on unable to act.
func (b *Bootstrapper) coreAddonServer(ctx context.Context, name string) (string, error) {
	parent, err := dynamic.NewForConfig(configForPath(b.config, systemAddonsPath))
	if err != nil {
		return "", err
	}
	ws, err := parent.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("the workspace of core add-on %s: %w", name, err)
	}
	cluster, _, _ := unstructured.NestedString(ws.Object, "spec", "cluster")
	if cluster == "" {
		return "", fmt.Errorf("the workspace of core add-on %s has no cluster yet", name)
	}
	return fmt.Sprintf("system:kcp:serviceaccount:%s:default:%s", cluster, name), nil
}

// syncAddonCallers brings AddonCallersRoleName and its binding in a team
// workspace to the core add-ons it has bound. Idempotent; an add-on that is
// unbound loses its place in the binding on the next sync.
func (b *Bootstrapper) syncAddonCallers(ctx context.Context, orgUUID, wsUUID string) error {
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating tenant client for %s/%s: %w", orgUUID, wsUUID, err)
	}
	bindings, err := client.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{LabelSelector: extensionsv1alpha1.AddonLabel})
	if err != nil {
		return fmt.Errorf("listing add-on bindings in %s/%s: %w", orgUUID, wsUUID, err)
	}
	var subjects []rbacv1.Subject
	for i := range bindings.Items {
		name := bindings.Items[i].GetName()
		if bindings.Items[i].GetDeletionTimestamp() != nil || IsAddonWorkspace(name) || !slices.Contains(b.coreAddons, name) {
			continue
		}
		server, err := b.coreAddonServer(ctx, name)
		if err != nil {
			return err
		}
		subjects = append(subjects, rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: server})
	}
	if err := ensureClusterRole(ctx, client, AddonCallersRoleName, addonCallersRules()); err != nil {
		return err
	}
	return ensureClusterRoleBinding(ctx, client, AddonCallersRoleName, AddonCallersRoleName, subjects)
}

// ensureClusterRoleBinding brings the hub-managed ClusterRoleBinding name in
// the workspace client targets to bind role to subjects, in name order.
// Idempotent; no subjects leaves the binding there, binding nobody.
func ensureClusterRoleBinding(ctx context.Context, client dynamic.Interface, name, role string, subjects []rbacv1.Subject) error {
	subjects = slices.Clone(subjects)
	slices.SortFunc(subjects, func(a, c rbacv1.Subject) int {
		return strings.Compare(a.Namespace+"/"+a.Name, c.Namespace+"/"+c.Name)
	})
	desired, err := toUnstructured(&rbacv1.ClusterRoleBinding{
		TypeMeta:   metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRoleBinding"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{managedByLabel: "hub"}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role},
		Subjects:   subjects,
	})
	if err != nil {
		return err
	}
	roleBindings := client.Resource(clusterRoleBindingGVR)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := roleBindings.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = roleBindings.Create(ctx, desired, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(clusterRoleBindingGVR.GroupResource(), name, err)
			}
			return err
		}
		if err != nil {
			return err
		}
		if reflect.DeepEqual(current.Object["subjects"], desired.Object["subjects"]) {
			return nil
		}
		next := current.DeepCopy()
		if subjects, ok := desired.Object["subjects"]; ok {
			next.Object["subjects"] = subjects
		} else {
			delete(next.Object, "subjects")
		}
		_, err = roleBindings.Update(ctx, next, metav1.UpdateOptions{})
		return err
	})
}
