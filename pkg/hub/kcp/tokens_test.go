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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
)

var testMarker = tokenMarker{key: []byte("0123456789abcdef0123456789abcdef")}

// tokenAccount is a ServiceAccount, labelled as a Token when labelled, and
// marked by the hub when marked.
func tokenAccount(name string, uid types.UID, labelled, marked bool) *corev1.ServiceAccount {
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: tokenNamespace, UID: uid}}
	if labelled {
		sa.Labels = map[string]string{tokenLabel: "true"}
	}
	if marked {
		sa.Annotations = map[string]string{tokenMarkAnnotation: testMarker.mark(sa)}
	}
	return sa
}

// The tools binding names every Token and nothing else, and each Token gets
// a Secret its ServiceAccount owns, so a deleted ServiceAccount takes both
// its grant and its bearer with it.
func TestSyncTokensBindsEveryTokenAndNothingElse(t *testing.T) {
	ctx := context.Background()
	kube := fake.NewClientset(
		tokenAccount("ci", "uid-ci", true, true),
		tokenAccount("laptop", "uid-laptop", true, true),
		tokenAccount("agent", "uid-agent", false, false),
	)
	dyn := newCRBClient(t)
	if err := syncTokens(ctx, kube, dyn, testMarker); err != nil {
		t.Fatal(err)
	}
	if got := crbSubjects(t, dyn, WorkspaceToolsRoleName); len(got) != 2 || got[0] != "ci" || got[1] != "laptop" {
		t.Fatalf("tools binding subjects = %v, want the two Tokens", got)
	}
	// A Token holds what every member holds, through the members' role.
	if got := crbSubjects(t, dyn, WorkspaceMembersTokensBindingName); len(got) != 2 || got[0] != "ci" || got[1] != "laptop" {
		t.Fatalf("members binding subjects = %v, want the two Tokens", got)
	}
	for _, name := range []string{"ci", "laptop"} {
		secret, err := kube.CoreV1().Secrets(tokenNamespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !ownedBy(secret, types.UID("uid-"+name)) || secret.Type != corev1.SecretTypeServiceAccountToken {
			t.Errorf("Secret %s = %+v, want a token Secret its ServiceAccount owns", name, secret.ObjectMeta)
		}
	}
	if _, err := kube.CoreV1().Secrets(tokenNamespace).Get(ctx, "agent", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("a ServiceAccount that is no Token got a token: %v", err)
	}

	// A member deletes a Token's ServiceAccount by hand.
	if err := kube.CoreV1().ServiceAccounts(tokenNamespace).Delete(ctx, "laptop", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := syncTokens(ctx, kube, dyn, testMarker); err != nil {
		t.Fatal(err)
	}
	if got := crbSubjects(t, dyn, WorkspaceToolsRoleName); len(got) != 1 || got[0] != "ci" {
		t.Errorf("tools binding subjects = %v after the ServiceAccount went, want ci alone", got)
	}
	if got := crbSubjects(t, dyn, WorkspaceMembersTokensBindingName); len(got) != 1 || got[0] != "ci" {
		t.Errorf("members binding subjects = %v after the ServiceAccount went, want ci alone", got)
	}
}

// A Secret of the name that an earlier ServiceAccount owned is not the new
// Token's bearer: it is replaced.
func TestSyncTokensReplacesAnEarlierAccountsSecret(t *testing.T) {
	ctx := context.Background()
	stale := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: "ci", Namespace: tokenNamespace, UID: "secret-old", Labels: map[string]string{tokenLabel: "true"},
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "ServiceAccount", Name: "ci", UID: "uid-old"}},
	}, Type: corev1.SecretTypeServiceAccountToken}
	kube := fake.NewClientset(tokenAccount("ci", "uid-new", true, true), stale)
	dyn := newCRBClient(t)
	if err := syncTokens(ctx, kube, dyn, testMarker); err == nil {
		t.Fatal("the stale Secret was taken for the new Token's")
	}
	if err := syncTokens(ctx, kube, dyn, testMarker); err != nil {
		t.Fatal(err)
	}
	secret, err := kube.CoreV1().Secrets(tokenNamespace).Get(ctx, "ci", metav1.GetOptions{})
	if err != nil || !ownedBy(secret, "uid-new") {
		t.Errorf("Secret = %v, %v; want the new ServiceAccount's", secret, err)
	}
}

// Creating a Token writes its ServiceAccount and waits for the bearer; one
// that never comes leaves no Token behind.
func TestCreateToken(t *testing.T) {
	ctx := context.Background()
	kube := fake.NewClientset()
	// The workspace's reconcile, and kcp's token controller, as one.
	go func() {
		for {
			sa, err := kube.CoreV1().ServiceAccounts(tokenNamespace).Get(ctx, "ci", metav1.GetOptions{})
			if err == nil {
				_, _ = kube.CoreV1().Secrets(tokenNamespace).Create(ctx, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: "ci", Namespace: tokenNamespace, Labels: map[string]string{tokenLabel: "true"},
						OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "ServiceAccount", Name: "ci", UID: sa.UID}}},
					Type: corev1.SecretTypeServiceAccountToken,
					Data: map[string][]byte{corev1.ServiceAccountTokenKey: []byte("bearer")},
				}, metav1.CreateOptions{})
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	token, bearer, err := createToken(ctx, kube, testMarker, "ci", "for CI", "alice", 5*time.Second)
	if err != nil || bearer != "bearer" || token.Description != "for CI" || token.CreatedBy != "alice" {
		t.Fatalf("createToken = %+v, %q, %v", token, bearer, err)
	}
	if _, _, err := createToken(ctx, kube, testMarker, "ci", "", "alice", time.Second); !apierrors.IsAlreadyExists(err) {
		t.Errorf("a taken name = %v, want AlreadyExists", err)
	}

	writes := 0
	for _, action := range kube.Actions() {
		if action.GetVerb() == "create" && action.GetResource().Resource == "serviceaccounts" {
			writes++
		}
	}
	if writes != 2 {
		t.Errorf("created %d ServiceAccounts, want one per call", writes)
	}

	if _, _, err := createToken(ctx, kube, testMarker, "lost", "", "alice", 300*time.Millisecond); err == nil {
		t.Fatal("a Token whose bearer never came was returned")
	}
	if _, err := kube.CoreV1().ServiceAccounts(tokenNamespace).Get(ctx, "lost", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("a Token nobody got the bearer of was left: %v", err)
	}
}

// A ServiceAccount labelled as a Token by anyone but the hub (a member, or
// an add-on that claims serviceaccounts) gets no grant and no bearer; a mark
// copied onto another ServiceAccount is worth nothing.
func TestSyncTokensTrustsOnlyTheHubsMark(t *testing.T) {
	ctx := context.Background()
	copied := tokenAccount("copy", "uid-copy", true, false)
	copied.Annotations = map[string]string{tokenMarkAnnotation: testMarker.mark(tokenAccount("ci", "uid-ci", true, false))}
	kube := fake.NewClientset(
		tokenAccount("ci", "uid-ci", true, true),
		tokenAccount("forged", "uid-forged", true, false),
		copied,
	)
	dyn := newCRBClient(t)
	if err := syncTokens(ctx, kube, dyn, testMarker); err != nil {
		t.Fatal(err)
	}
	if got := crbSubjects(t, dyn, WorkspaceToolsRoleName); len(got) != 1 || got[0] != "ci" {
		t.Errorf("tools binding subjects = %v, want the hub's Token alone", got)
	}
	for _, name := range []string{"forged", "copy"} {
		if _, err := kube.CoreV1().Secrets(tokenNamespace).Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Errorf("%s got a bearer: %v", name, err)
		}
	}
}

// A Secret of a Token's name that is not the hub's is never touched: the
// Token is refused, and its create gives up with the reason.
func TestTokenSecretCollisionIsRefused(t *testing.T) {
	ctx := context.Background()
	theirs := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: tokenNamespace, UID: "theirs"},
		Data: map[string][]byte{"token": []byte("ghp_x")}}
	kube := fake.NewClientset(tokenAccount("github", "uid-github", true, true), theirs)
	dyn := newCRBClient(t)
	if err := syncTokens(ctx, kube, dyn, testMarker); err == nil {
		t.Fatal("a Token whose Secret is somebody else's reconciled")
	}
	got, err := kube.CoreV1().Secrets(tokenNamespace).Get(ctx, "github", metav1.GetOptions{})
	if err != nil || string(got.Data["token"]) != "ghp_x" {
		t.Fatalf("the tenant's Secret was touched: %v %v", got, err)
	}
	sa, err := kube.CoreV1().ServiceAccounts(tokenNamespace).Get(ctx, "github", metav1.GetOptions{})
	if err != nil || sa.Annotations[tokenErrorAnnotation] == "" {
		t.Errorf("the Token does not say why: %v %v", sa, err)
	}

	// Create refuses the name up front.
	if _, _, err := createToken(ctx, fake.NewClientset(theirs), testMarker, "github", "", "alice", time.Second); !apierrors.IsAlreadyExists(err) {
		t.Errorf("creating a Token over a tenant Secret = %v, want AlreadyExists", err)
	}

	// The reconcile's refusal, when the Secret came after the create began,
	// ends the wait with it and leaves no Token.
	racing := fake.NewClientset()
	go func() {
		for {
			if sa, err := racing.CoreV1().ServiceAccounts(tokenNamespace).Get(ctx, "late", metav1.GetOptions{}); err == nil {
				_ = setTokenError(ctx, racing, sa, (&tokenSecretRefused{name: "late"}).Error())
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if _, _, err := createToken(ctx, racing, testMarker, "late", "", "alice", 5*time.Second); !apierrors.IsConflict(err) {
		t.Errorf("create = %v, want the refusal", err)
	}
	if _, err := racing.CoreV1().ServiceAccounts(tokenNamespace).Get(ctx, "late", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("a refused Token was left: %v", err)
	}
}

// The per-Token bindings of an earlier hub go; the hub's other bindings and
// a member's stay.
func TestSyncTokensDeletesLegacyBindings(t *testing.T) {
	ctx := context.Background()
	legacy := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "railgrid:token-ci", Labels: map[string]string{tokenLabel: "true"}}}
	members := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "railgrid:token-mine"}}
	kube := fake.NewClientset(legacy, members)
	if err := syncTokens(ctx, kube, newCRBClient(t), testMarker); err != nil {
		t.Fatal(err)
	}
	if _, err := kube.RbacV1().ClusterRoleBindings().Get(ctx, "railgrid:token-ci", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the legacy binding stayed: %v", err)
	}
	if _, err := kube.RbacV1().ClusterRoleBindings().Get(ctx, "railgrid:token-mine", metav1.GetOptions{}); err != nil {
		t.Errorf("an unlabelled binding was deleted: %v", err)
	}
}

func TestTokenMarkKey(t *testing.T) {
	ctx := context.Background()
	kube := fake.NewClientset()
	if _, err := readTokenMarker(ctx, kube); err == nil {
		t.Fatal("a key was read before one was made")
	}
	for range 2 {
		if err := ensureTokenMarkKey(ctx, kube); err != nil {
			t.Fatal(err)
		}
	}
	first, err := readTokenMarker(ctx, kube)
	if err != nil {
		t.Fatal(err)
	}
	second, _ := readTokenMarker(ctx, kube)
	sa := tokenAccount("ci", "uid-ci", true, false)
	if first.mark(sa) != second.mark(sa) {
		t.Error("the key changed between reads")
	}
}

// The kubeconfig Secret of a SystemWorkspace is owned by it, and a Secret a
// SystemWorkspace of the name before left behind is taken over.
func TestKubeconfigSecretIsOwned(t *testing.T) {
	ctx := context.Background()
	sw := &managementv1alpha1.SystemWorkspace{ObjectMeta: metav1.ObjectMeta{Name: "switchboard", UID: "sw-new"}}
	kube := fake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: SystemWorkspaceKubeconfigSecret("switchboard"), Namespace: systemWorkspaceNamespace,
		Labels:          map[string]string{managementv1alpha1.SystemWorkspaceAnnotation: "switchboard"},
		OwnerReferences: []metav1.OwnerReference{{Kind: "SystemWorkspace", Name: "switchboard", UID: "sw-old"}},
	}, Data: map[string][]byte{SystemWorkspaceKubeconfigKey: []byte("same")}})
	if _, err := writeSystemWorkspaceKubeconfig(ctx, kube, sw, []byte("same")); err != nil {
		t.Fatal(err)
	}
	secret, err := kube.CoreV1().Secrets(systemWorkspaceNamespace).Get(ctx, SystemWorkspaceKubeconfigSecret("switchboard"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	refs := secret.OwnerReferences
	if len(refs) != 1 || refs[0].UID != "sw-new" || refs[0].Controller == nil || !*refs[0].Controller ||
		refs[0].APIVersion != managementv1alpha1.SchemeGroupVersion.String() || refs[0].Kind != "SystemWorkspace" {
		t.Errorf("owner references = %+v, want the SystemWorkspace as controller", refs)
	}

	// A Secret of the name the hub did not write is somebody else's.
	unlabelled := fake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: SystemWorkspaceKubeconfigSecret("switchboard"), Namespace: systemWorkspaceNamespace,
	}, Data: map[string][]byte{"other": []byte("x")}})
	if _, err := writeSystemWorkspaceKubeconfig(ctx, unlabelled, sw, []byte("config")); err == nil {
		t.Error("an unlabelled Secret of the name was taken over")
	}

	fresh := fake.NewClientset()
	if _, err := writeSystemWorkspaceKubeconfig(ctx, fresh, sw, []byte("config")); err != nil {
		t.Fatal(err)
	}
	created, err := fresh.CoreV1().Secrets(systemWorkspaceNamespace).Get(ctx, SystemWorkspaceKubeconfigSecret("switchboard"), metav1.GetOptions{})
	if err != nil || !ownedBy(created, "sw-new") {
		t.Errorf("created Secret = %v, %v; want it owned", created, err)
	}
	if _, err := writeSystemWorkspaceKubeconfig(ctx, fresh, &managementv1alpha1.SystemWorkspace{ObjectMeta: metav1.ObjectMeta{Name: "x"}}, nil); err == nil {
		t.Error("a SystemWorkspace that was never stored owned a Secret")
	}
}
