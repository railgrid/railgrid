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
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// A workspace Token is a ServiceAccount of the workspace with a long-lived
// token Secret, bound to the workspace's tools role. All three are in the
// workspace, under one name, and carry tokenLabel so that nothing a member
// made by hand is ever mistaken for one.
const (
	// WorkspaceToolsRoleName is the ClusterRole every Token of a team
	// workspace holds: the APIs of the add-ons bound in it, which is what the
	// tools act on, and what a client needs to find them. The hub keeps it in
	// step with the workspace's bindings, like the tenant-admin role.
	WorkspaceToolsRoleName = "railgrid:workspace-tools"

	tokenLabel                 = "tenants.railgrid.ai/token"
	tokenDescriptionAnnotation = "tenants.railgrid.ai/description"
	tokenCreatedByAnnotation   = "tenants.railgrid.ai/created-by"
	// tokenNamespace holds the ServiceAccounts: the one namespace every
	// workspace has.
	tokenNamespace = "default"
	// tokenIssueTimeout bounds waiting for kcp to fill a token Secret.
	tokenIssueTimeout = 30 * time.Second
)

// WorkspaceToken is what the hub reads off a Token's ServiceAccount.
type WorkspaceToken struct {
	Name            string
	Description     string
	CreatedBy       string
	UID             types.UID
	ResourceVersion string
	CreatedAt       metav1.Time
}

// Identity is the kcp username the token authenticates as.
func (t WorkspaceToken) Identity() string {
	return "system:serviceaccount:" + tokenNamespace + ":" + t.Name
}

// tokenBindingName is the ClusterRoleBinding of one Token.
func tokenBindingName(name string) string { return "railgrid:token-" + name }

// workspaceToolsRules is the tools role of a team workspace: bound is the
// rules of the add-ons it has bound (boundAddonRules).
func workspaceToolsRules(bound []rbacv1.PolicyRule) []rbacv1.PolicyRule {
	read := []string{"get", "list", "watch"}
	rules := []rbacv1.PolicyRule{
		// kcp's workspace-local entry gate.
		{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
		// What an MCP client's endpoint reads to find the add-ons' tools:
		// the bindings, the workspace's own record, and API discovery.
		{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apibindings"}, Verbs: read},
		{APIGroups: []string{"core.kcp.io"}, Resources: []string{"logicalclusters"}, Verbs: read},
		{NonResourceURLs: []string{"/api", "/api/*", "/apis", "/apis/*", "/openapi", "/openapi/*", "/version"}, Verbs: []string{"get"}},
	}
	return append(rules, bound...)
}

// syncWorkspaceToolsRole brings the tools role of a team workspace to the
// add-ons it has bound. Idempotent.
func (b *Bootstrapper) syncWorkspaceToolsRole(ctx context.Context, orgUUID, wsUUID string) error {
	bound, err := b.boundAddonRules(ctx, orgUUID, wsUUID)
	if err != nil {
		return err
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating tenant client for %s/%s: %w", orgUUID, wsUUID, err)
	}
	return ensureClusterRole(ctx, client, WorkspaceToolsRoleName, workspaceToolsRules(bound))
}

func (b *Bootstrapper) tokenClient(orgUUID, wsUUID string) (kubernetes.Interface, error) {
	client, err := kubernetes.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return nil, fmt.Errorf("creating workspace client: %w", err)
	}
	return client, nil
}

func workspaceTokenFrom(sa *corev1.ServiceAccount) WorkspaceToken {
	return WorkspaceToken{
		Name:            sa.Name,
		Description:     sa.Annotations[tokenDescriptionAnnotation],
		CreatedBy:       sa.Annotations[tokenCreatedByAnnotation],
		UID:             sa.UID,
		ResourceVersion: sa.ResourceVersion,
		CreatedAt:       sa.CreationTimestamp,
	}
}

// CreateWorkspaceToken creates the Token name in the team workspace wsUUID of
// organization orgUUID and returns it with the bearer kcp issued. A name
// already taken is the API server's AlreadyExists error.
func (b *Bootstrapper) CreateWorkspaceToken(ctx context.Context, orgUUID, wsUUID, name, description, createdBy string) (*WorkspaceToken, string, error) {
	// The role has to be there before anything is bound to it.
	if err := b.syncWorkspaceToolsRole(ctx, orgUUID, wsUUID); err != nil {
		return nil, "", err
	}
	client, err := b.tokenClient(orgUUID, wsUUID)
	if err != nil {
		return nil, "", err
	}
	labels := map[string]string{tokenLabel: "true"}
	sa, err := client.CoreV1().ServiceAccounts(tokenNamespace).Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Labels: labels,
			Annotations: map[string]string{tokenDescriptionAnnotation: description, tokenCreatedByAnnotation: createdBy},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		return nil, "", err
	}
	owner := metav1.OwnerReference{APIVersion: "v1", Kind: "ServiceAccount", Name: sa.Name, UID: sa.UID}
	_, err = client.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: tokenBindingName(name), Labels: labels, OwnerReferences: []metav1.OwnerReference{owner}},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: name, Namespace: tokenNamespace}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: WorkspaceToolsRoleName},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, "", fmt.Errorf("binding the token's ServiceAccount: %w", err)
	}
	_, err = client.CoreV1().Secrets(tokenNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Labels: labels, OwnerReferences: []metav1.OwnerReference{owner},
			Annotations: map[string]string{corev1.ServiceAccountNameKey: name},
		},
		Type: corev1.SecretTypeServiceAccountToken,
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, "", fmt.Errorf("creating the token Secret: %w", err)
	}
	// kcp fills the Secret with the token.
	var token string
	err = wait.PollUntilContextTimeout(ctx, 250*time.Millisecond, tokenIssueTimeout, true, func(ctx context.Context) (bool, error) {
		secret, err := client.CoreV1().Secrets(tokenNamespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		token = string(secret.Data[corev1.ServiceAccountTokenKey])
		return token != "", nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("waiting for kcp to issue the token: %w", err)
	}
	out := workspaceTokenFrom(sa)
	return &out, token, nil
}

// GetWorkspaceToken reads one Token of the team workspace. A ServiceAccount
// that is not a Token is the API server's NotFound error, like a missing one.
func (b *Bootstrapper) GetWorkspaceToken(ctx context.Context, orgUUID, wsUUID, name string) (*WorkspaceToken, error) {
	client, err := b.tokenClient(orgUUID, wsUUID)
	if err != nil {
		return nil, err
	}
	sa, err := client.CoreV1().ServiceAccounts(tokenNamespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if sa.Labels[tokenLabel] != "true" || sa.DeletionTimestamp != nil {
		return nil, apierrors.NewNotFound(corev1.Resource("serviceaccounts"), name)
	}
	out := workspaceTokenFrom(sa)
	return &out, nil
}

// ListWorkspaceTokens returns the Tokens of the team workspace.
func (b *Bootstrapper) ListWorkspaceTokens(ctx context.Context, orgUUID, wsUUID string) ([]WorkspaceToken, error) {
	client, err := b.tokenClient(orgUUID, wsUUID)
	if err != nil {
		return nil, err
	}
	list, err := client.CoreV1().ServiceAccounts(tokenNamespace).List(ctx, metav1.ListOptions{LabelSelector: tokenLabel + "=true"})
	if err != nil {
		return nil, err
	}
	out := make([]WorkspaceToken, 0, len(list.Items))
	for i := range list.Items {
		if list.Items[i].DeletionTimestamp == nil {
			out = append(out, workspaceTokenFrom(&list.Items[i]))
		}
	}
	return out, nil
}

// DeleteWorkspaceToken removes a Token: its binding, its Secret and its
// ServiceAccount, so the bearer stops working. Idempotent on NotFound.
func (b *Bootstrapper) DeleteWorkspaceToken(ctx context.Context, orgUUID, wsUUID, name string) error {
	if _, err := b.GetWorkspaceToken(ctx, orgUUID, wsUUID, name); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	client, err := b.tokenClient(orgUUID, wsUUID)
	if err != nil {
		return err
	}
	for _, del := range []func() error{
		func() error {
			return client.RbacV1().ClusterRoleBindings().Delete(ctx, tokenBindingName(name), metav1.DeleteOptions{})
		},
		func() error { return client.CoreV1().Secrets(tokenNamespace).Delete(ctx, name, metav1.DeleteOptions{}) },
		func() error {
			return client.CoreV1().ServiceAccounts(tokenNamespace).Delete(ctx, name, metav1.DeleteOptions{})
		},
	} {
		if err := del(); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}
