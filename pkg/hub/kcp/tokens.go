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
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// A workspace Token is a ServiceAccount of the workspace, labelled
// tokenLabel and marked by the hub (tokenMarkAnnotation), with a long-lived
// token Secret of the same name, bound to the workspace's tools role. Beside
// the tools role the hub keeps the access role
// (workloadidentity.WorkspaceAccessRoleName): the same, read-only, which an
// add-on binds its objects' identities to (an Agent with
// workspacePermissions Read; Write binds the tools role itself).
// Creating one writes the ServiceAccount and its mark; the rest is derived
// from it by ReconcileWorkspaceTokens, which runs on every change to a Token
// ServiceAccount:
//
//   - the ClusterRoleBinding WorkspaceToolsRoleName binds the tools role to
//     every marked Token ServiceAccount there is, and to no other. A
//     ServiceAccount that is deleted, by the hub or by a member, leaves it on
//     the next reconcile. (A ClusterRoleBinding cannot be owned by a
//     namespaced ServiceAccount, so a binding per Token would outlive it.)
//   - the token Secret is created for each, owned by its ServiceAccount, and
//     goes with it.
//
// The mark is an HMAC, under a key only the hub holds (tokenMarkKeySecret),
// over the ServiceAccount's namespace, name and UID. The label alone proves
// nothing: members, and add-ons that claim serviceaccounts in the workspace,
// can set it. A ServiceAccount cannot be given another's UID, so a mark
// copied from one Token is worth nothing on any other ServiceAccount.
const (
	// WorkspaceToolsRoleName is the ClusterRole every Token of a team
	// workspace holds, and the ClusterRoleBinding that grants it to them:
	// what a member holds of the APIs of the add-ons bound in it, which is
	// what the tools act on, and what a client needs to find them. The hub
	// keeps it in step with the workspace's bindings, like the tenant-admin
	// role. An Agent with workspacePermissions Write is bound to it too. A
	// Token also holds the members' aggregated role
	// (WorkspaceMembersTokensBindingName).
	WorkspaceToolsRoleName = workloadidentity.WorkspaceToolsRoleName

	// AppBuilderRoleName is the ClusterRole a workspace admin may bind to an
	// Agent's ServiceAccount so it can create and iterate on development
	// projects under apps.ai.railgrid.ai without holding full workspace write
	// permissions or production promotion / project deletion access.
	AppBuilderRoleName = "railgrid:app-builder"

	// tokenMarkAnnotation carries the hub's mark of a Token ServiceAccount.
	tokenMarkAnnotation = "tenants.railgrid.ai/token-mark"
	// tokenErrorAnnotation says why the hub cannot complete a Token; the
	// create waiting on it gives up with it.
	tokenErrorAnnotation = "tenants.railgrid.ai/token-error"
	// legacyTokenBindingPrefix starts the per-Token ClusterRoleBindings an
	// earlier hub made; the reconcile deletes the ones it labelled.
	legacyTokenBindingPrefix = "railgrid:token-"

	// TokenMarkKeySecret is the Secret, in HubSystemNamespace of
	// system:controllers, holding the key Tokens are marked with. Deleting it
	// makes a new key, and every Token loses its grant: it revokes them all.
	TokenMarkKeySecret = "railgrid-token-mark-key"
	tokenMarkKeyField  = "key"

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

// workspaceToolsRules is the tools role of a team workspace: member is what
// a member holds of the add-ons it has bound (workspaceAddonRules.Member).
// It stays within the tenant-admin role every member holds: a member binds
// it to an agent's ServiceAccount, which kcp allows only for a role the
// member holds all of, and any member can mint a Token, which holds it.
func workspaceToolsRules(member []rbacv1.PolicyRule) []rbacv1.PolicyRule {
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
	return append(rules, member...)
}

// workspaceAccessRules is the access role of a team workspace
// (workloadidentity.WorkspaceAccessRoleName) for ordinary add-on exports:
// what the tools role lets a client find, and of the add-ons bound there
// reading, calling their mcp endpoints, and creating only the custom
// subresource verbs the add-on marks read-only
// (install.ReadOnlyVerbsAnnotation); accessRulesOf. It is what an add-on
// binds to the identity of an Agent whose workspace access is on, so an
// assistant sees every object of the workspace it runs in, with its status,
// and reaches every add-on's read/query tools; mutating verbs and tools stay
// refused to an identity holding only this. An add-on that narrows what
// members get is read only as far as a member may (narrowedAccessRules).
func workspaceAccessRules(bound []rbacv1.PolicyRule, readOnlyVerbs ...[]rbacv1.PolicyRule) []rbacv1.PolicyRule {
	return append(workspaceToolsRules(nil), accessRulesOf(bound, readOnlyVerbs...)...)
}

// appsGroup is the apps add-on's API group, which app-builder grants part of.
const appsGroup = "apps.ai.railgrid.ai"

// appBuilderAllowedVerbs restricts railgrid:app-builder to development app
// creation and iteration under apps.ai.railgrid.ai, excluding production
// promotion, release publishing, project deletion, preview sharing changes,
// and external integrations.
var appBuilderAllowedVerbs = map[string][]string{
	"mcp":                                    {"create", "get"},
	"studios":                                {"get", "list", "watch", "create"},
	"projects":                               {"get", "list", "watch"},
	"studios/create-project":                 {"create"},
	"studios/create-project-stream":          {"create"},
	"studios/create-readiness":               {"get"},
	"studios/development-templates":          {"get"},
	"studios/import-repositories":            {"get"},
	"studios/plan":                           {"create"},
	"projects/view":                          {"get"},
	"projects/checkpoints":                   {"get"},
	"projects/files":                         {"get"},
	"projects/files-content":                 {"get", "update", "delete"},
	"projects/files-raw":                     {"get"},
	"projects/files-upload":                  {"create"},
	"projects/set-template":                  {"create"},
	"projects/scaffold":                      {"create"},
	"projects/hydrate-workspace":             {"create"},
	"projects/restore-workspace":             {"create"},
	"projects/sync-development":              {"create"},
	"projects/restart-development":           {"create"},
	"projects/development-exec":              {"create"},
	"projects/development-logs":              {"get"},
	"projects/development-status":            {"get"},
	"projects/preview":                       {"get"},
	"projects/authorize-development-preview": {"create"},
	"projects/thumbnail":                     {"get"},
}

// appBuilderRules is the scoped development app-builder role of a team
// workspace (AppBuilderRoleName) for ordinary add-on exports: discovery from
// workspaceToolsRules(nil) plus the allowlisted apps.ai.railgrid.ai
// resources and development verbs from bound (appBuilderRulesOf). An apps
// add-on that narrows what members get is granted only as far as a member
// may (narrowedAppBuilderRules).
func appBuilderRules(bound []rbacv1.PolicyRule) []rbacv1.PolicyRule {
	return append(workspaceToolsRules(nil), appBuilderRulesOf(bound)...)
}

func appBuilderRulesOf(bound []rbacv1.PolicyRule) []rbacv1.PolicyRule {
	var rules []rbacv1.PolicyRule
	seen := make(map[string]bool, len(appBuilderAllowedVerbs))
	for _, rule := range bound {
		if len(rule.APIGroups) != 1 || rule.APIGroups[0] != appsGroup || len(rule.Resources) != 1 {
			continue
		}
		res := rule.Resources[0]
		if seen[res] {
			continue
		}
		verbs, ok := appBuilderAllowedVerbs[res]
		if !ok {
			continue
		}
		seen[res] = true
		rules = append(rules, rbacv1.PolicyRule{
			APIGroups: []string{appsGroup},
			Resources: []string{res},
			Verbs:     slices.Clone(verbs),
		})
	}
	return rules
}

// syncWorkspaceToolsRole brings the tools, access and app-builder roles of
// a team workspace, and the role its admins hold of the add-ons that narrow
// what members get (WorkspaceAdminAddonsRoleName), to the add-ons it has
// bound (addons). The admins' binding to that role is the membership
// projection's (syncWorkspaceOwners). Idempotent.
func syncWorkspaceToolsRole(ctx context.Context, client dynamic.Interface, addons workspaceAddonRules) error {
	if err := ensureClusterRole(ctx, client, WorkspaceToolsRoleName, workspaceToolsRules(addons.Member)); err != nil {
		return err
	}
	if err := ensureClusterRole(ctx, client, AppBuilderRoleName, append(workspaceToolsRules(nil), addons.AppBuilder...)); err != nil {
		return err
	}
	if err := ensureClusterRole(ctx, client, workloadidentity.WorkspaceAccessRoleName, append(workspaceToolsRules(nil), addons.Access...)); err != nil {
		return err
	}
	return ensureClusterRole(ctx, client, WorkspaceAdminAddonsRoleName, addons.AdminOnly)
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

// EnsureTokenMarkKey creates the key Tokens are marked with when there is
// none, and leaves one that is there alone. Every replica runs it at start;
// the first create wins.
func (b *Bootstrapper) EnsureTokenMarkKey(ctx context.Context) error {
	client, err := kubernetes.NewForConfig(b.ControllersConfig())
	if err != nil {
		return err
	}
	return ensureTokenMarkKey(ctx, client)
}

func ensureTokenMarkKey(ctx context.Context, client kubernetes.Interface) error {
	secrets := client.CoreV1().Secrets(HubSystemNamespace)
	if _, err := secrets.Get(ctx, TokenMarkKeySecret, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		return err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	_, err := secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: TokenMarkKeySecret, Namespace: HubSystemNamespace},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{tokenMarkKeyField: key},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating the token mark key: %w", err)
	}
	return nil
}

// tokenMarker marks Token ServiceAccounts.
type tokenMarker struct{ key []byte }

func (m tokenMarker) mark(sa *corev1.ServiceAccount) string {
	mac := hmac.New(sha256.New, m.key)
	mac.Write([]byte("railgrid-token-v1\x00" + sa.Namespace + "\x00" + sa.Name + "\x00" + string(sa.UID)))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// marked reports whether the hub marked sa: a Token, and not a
// ServiceAccount somebody else labelled as one.
func (m tokenMarker) marked(sa *corev1.ServiceAccount) bool {
	got := sa.Annotations[tokenMarkAnnotation]
	return got != "" && sa.UID != "" && hmac.Equal([]byte(got), []byte(m.mark(sa)))
}

// tokenMarker reads the key. It is read every time: one that was deleted
// and made again is a new key.
func (b *Bootstrapper) tokenMarker(ctx context.Context) (tokenMarker, error) {
	client, err := kubernetes.NewForConfig(b.ControllersConfig())
	if err != nil {
		return tokenMarker{}, err
	}
	return readTokenMarker(ctx, client)
}

func readTokenMarker(ctx context.Context, client kubernetes.Interface) (tokenMarker, error) {
	secret, err := client.CoreV1().Secrets(HubSystemNamespace).Get(ctx, TokenMarkKeySecret, metav1.GetOptions{})
	if err != nil {
		return tokenMarker{}, fmt.Errorf("reading the token mark key: %w", err)
	}
	key := secret.Data[tokenMarkKeyField]
	if len(key) < 32 {
		return tokenMarker{}, fmt.Errorf("the token mark key is malformed")
	}
	return tokenMarker{key: key}, nil
}

// syncTokens brings the Tokens of the workspace the clients target to their
// ServiceAccounts: the tools role bound to every marked one and to nothing
// else, the token Secret of each, and none of the per-Token bindings an
// earlier hub made. Idempotent; the role itself is syncWorkspaceToolsRole's.
func syncTokens(ctx context.Context, client kubernetes.Interface, dyn dynamic.Interface, marker tokenMarker) error {
	list, err := client.CoreV1().ServiceAccounts(tokenNamespace).List(ctx, metav1.ListOptions{LabelSelector: tokenLabel + "=true"})
	if err != nil {
		return fmt.Errorf("listing Token ServiceAccounts: %w", err)
	}
	var (
		accounts []*corev1.ServiceAccount
		subjects []rbacv1.Subject
	)
	for i := range list.Items {
		sa := &list.Items[i]
		if sa.DeletionTimestamp != nil || !marker.marked(sa) {
			continue
		}
		accounts = append(accounts, sa)
		subjects = append(subjects, rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: sa.Name, Namespace: tokenNamespace})
	}
	// The grant before the bearer: a Secret kcp has filled is one that works.
	if err := ensureClusterRoleBinding(ctx, dyn, WorkspaceToolsRoleName, WorkspaceToolsRoleName, subjects); err != nil {
		return fmt.Errorf("binding the Tokens: %w", err)
	}
	// A Token is a member's: it holds what every member is given through the
	// members' aggregated role too.
	if err := ensureClusterRoleBinding(ctx, dyn, WorkspaceMembersTokensBindingName, install.WorkspaceMembersRoleName, subjects); err != nil {
		return fmt.Errorf("binding the Tokens to the members' role: %w", err)
	}
	errs := []error{deleteLegacyTokenBindings(ctx, client)}
	for _, sa := range accounts {
		failure := ensureTokenSecret(ctx, client, sa)
		var refused *tokenSecretRefused
		switch {
		case stderrors.As(failure, &refused):
			errs = append(errs, setTokenError(ctx, client, sa, refused.Error()))
		case failure == nil:
			errs = append(errs, setTokenError(ctx, client, sa, ""))
		}
		if failure != nil {
			errs = append(errs, fmt.Errorf("token %s: %w", sa.Name, failure))
		}
	}
	return stderrors.Join(errs...)
}

// deleteLegacyTokenBindings deletes the per-Token ClusterRoleBindings an
// earlier hub made, which outlived their ServiceAccounts.
func deleteLegacyTokenBindings(ctx context.Context, client kubernetes.Interface) error {
	bindings, err := client.RbacV1().ClusterRoleBindings().List(ctx, metav1.ListOptions{LabelSelector: tokenLabel + "=true"})
	if err != nil {
		return fmt.Errorf("listing earlier Token bindings: %w", err)
	}
	var errs []error
	for i := range bindings.Items {
		if !strings.HasPrefix(bindings.Items[i].Name, legacyTokenBindingPrefix) {
			continue
		}
		if err := client.RbacV1().ClusterRoleBindings().Delete(ctx, bindings.Items[i].Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, err)
		}
	}
	return stderrors.Join(errs...)
}

// tokenSecretRefused is a Secret of the Token's name that is not one the
// hub made for a Token of that name: it is somebody's, and left alone.
type tokenSecretRefused struct{ name string }

func (e *tokenSecretRefused) Error() string {
	return fmt.Sprintf("a Secret %s/%s exists that is not this Token's; it is left alone, choose another name", tokenNamespace, e.name)
}

// hubTokenSecret reports whether secret is one the hub makes for a Token of
// its name: labelled, of the token type, owned by a ServiceAccount of the
// name.
func hubTokenSecret(secret *corev1.Secret) bool {
	if secret.Labels[tokenLabel] != "true" || secret.Type != corev1.SecretTypeServiceAccountToken {
		return false
	}
	for _, ref := range secret.OwnerReferences {
		if ref.Kind == "ServiceAccount" && ref.Name == secret.Name {
			return true
		}
	}
	return false
}

// ensureTokenSecret creates the token Secret of the Token sa, owned by it.
// One of the name that the hub made for an earlier ServiceAccount of the
// name is on its way out with it; it is deleted now, and the next reconcile
// makes the new one. Any other Secret of the name is refused
// (tokenSecretRefused) and never touched.
func ensureTokenSecret(ctx context.Context, client kubernetes.Interface, sa *corev1.ServiceAccount) error {
	secrets := client.CoreV1().Secrets(tokenNamespace)
	existing, err := secrets.Get(ctx, sa.Name, metav1.GetOptions{})
	switch {
	case err == nil && ownedBy(existing, sa.UID) && hubTokenSecret(existing):
		return nil
	case err == nil && !hubTokenSecret(existing):
		return &tokenSecretRefused{name: sa.Name}
	case err == nil:
		uid := existing.UID
		if err := secrets.Delete(ctx, sa.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting the token Secret of an earlier ServiceAccount: %w", err)
		}
		return fmt.Errorf("the token Secret belonged to an earlier ServiceAccount of the name; it is being replaced")
	case !apierrors.IsNotFound(err):
		return err
	}
	owner := metav1.OwnerReference{APIVersion: "v1", Kind: "ServiceAccount", Name: sa.Name, UID: sa.UID}
	_, err = secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: sa.Name, Labels: map[string]string{tokenLabel: "true"}, OwnerReferences: []metav1.OwnerReference{owner},
			Annotations: map[string]string{corev1.ServiceAccountNameKey: sa.Name},
		},
		Type: corev1.SecretTypeServiceAccountToken,
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating the token Secret: %w", err)
	}
	return nil
}

// setTokenError records on the Token why it cannot be completed, or clears
// it; it writes only when that changes.
func setTokenError(ctx context.Context, client kubernetes.Interface, sa *corev1.ServiceAccount, message string) error {
	if sa.Annotations[tokenErrorAnnotation] == message {
		return nil
	}
	var value any
	if message != "" {
		value = message
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{tokenErrorAnnotation: value}}})
	if err != nil {
		return err
	}
	if _, err := client.CoreV1().ServiceAccounts(tokenNamespace).Patch(ctx, sa.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("recording the state of token %s: %w", sa.Name, err)
	}
	return nil
}

func ownedBy(object metav1.Object, uid types.UID) bool {
	for _, ref := range object.GetOwnerReferences() {
		if ref.UID == uid {
			return true
		}
	}
	return false
}

// CreateWorkspaceToken creates the Token name in the team workspace wsUUID of
// organization orgUUID and returns it with the bearer kcp issued. A name
// already taken, by a Token or by a Secret that is no Token's, is the API
// server's AlreadyExists error.
//
// It writes the ServiceAccount, marks it, and waits for the workspace's
// Token reconcile to bind it and for kcp to fill the Secret that reconcile
// creates. A Token whose bearer does not arrive in time, or that the
// reconcile refuses, is deleted again, so asking once more works and no
// Token is left whose bearer nobody was given.
func (b *Bootstrapper) CreateWorkspaceToken(ctx context.Context, orgUUID, wsUUID, name, description, createdBy string) (*WorkspaceToken, string, error) {
	client, err := b.tokenClient(orgUUID, wsUUID)
	if err != nil {
		return nil, "", err
	}
	marker, err := b.tokenMarker(ctx)
	if err != nil {
		return nil, "", err
	}
	return createToken(ctx, client, marker, name, description, createdBy, tokenIssueTimeout)
}

func createToken(ctx context.Context, client kubernetes.Interface, marker tokenMarker, name, description, createdBy string, timeout time.Duration) (*WorkspaceToken, string, error) {
	// A Secret of the name that is no Token's would never become this one's.
	if existing, err := client.CoreV1().Secrets(tokenNamespace).Get(ctx, name, metav1.GetOptions{}); err == nil && !hubTokenSecret(existing) {
		return nil, "", apierrors.NewAlreadyExists(corev1.Resource("secrets"), name)
	} else if err != nil && !apierrors.IsNotFound(err) {
		return nil, "", err
	}
	sa, err := client.CoreV1().ServiceAccounts(tokenNamespace).Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Labels: map[string]string{tokenLabel: "true"},
			Annotations: map[string]string{tokenDescriptionAnnotation: description, tokenCreatedByAnnotation: createdBy},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		return nil, "", err
	}
	undo := func(cause error) (*WorkspaceToken, string, error) {
		uid := sa.UID
		if delErr := client.CoreV1().ServiceAccounts(tokenNamespace).Delete(context.WithoutCancel(ctx), name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); delErr != nil && !apierrors.IsNotFound(delErr) {
			cause = stderrors.Join(cause, fmt.Errorf("removing the token again: %w", delErr))
		}
		return nil, "", cause
	}
	// The mark names the UID, which only the create gave.
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{tokenMarkAnnotation: marker.mark(sa)}}})
	if err != nil {
		return undo(err)
	}
	if _, err := client.CoreV1().ServiceAccounts(tokenNamespace).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return undo(fmt.Errorf("marking the token: %w", err))
	}
	var token string
	err = wait.PollUntilContextTimeout(ctx, 250*time.Millisecond, timeout, true, func(ctx context.Context) (bool, error) {
		current, err := client.CoreV1().ServiceAccounts(tokenNamespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if refused := current.Annotations[tokenErrorAnnotation]; refused != "" {
			return false, apierrors.NewConflict(corev1.Resource("serviceaccounts"), name, stderrors.New(refused))
		}
		secret, err := client.CoreV1().Secrets(tokenNamespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !ownedBy(secret, sa.UID) {
			return false, nil
		}
		token = string(secret.Data[corev1.ServiceAccountTokenKey])
		return token != "", nil
	})
	if err != nil {
		if apierrors.IsConflict(err) {
			return undo(err)
		}
		return undo(fmt.Errorf("waiting for the token to be issued: %w", err))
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

// DeleteWorkspaceToken removes a Token: its ServiceAccount, so the bearer
// stops working. The token Secret goes with it (it is owned by it), and the
// workspace's reconcile takes it out of the tools binding. Idempotent on
// NotFound.
func (b *Bootstrapper) DeleteWorkspaceToken(ctx context.Context, orgUUID, wsUUID, name string) error {
	token, err := b.GetWorkspaceToken(ctx, orgUUID, wsUUID, name)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	client, err := b.tokenClient(orgUUID, wsUUID)
	if err != nil {
		return err
	}
	uid := token.UID
	err = client.CoreV1().ServiceAccounts(tokenNamespace).Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}
