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

package authentication

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyfake "github.com/railgrid/railgrid/pkg/client/clientset/versioned/fake"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

// A hex token is exactly what the docs generate (openssl rand -hex 32) and
// what the old slug scheme copied verbatim into the email and display name.
const testStaticToken = "0f3c9a7be21d4c56a8e9f01b2c3d4e5f60718293a4b5c6d7e8f9011223344556"

func newStaticTokenTestProxy(t *testing.T, tokens ...string) *TokenLogin {
	t.Helper()
	return &TokenLogin{
		railgridClient:   tenancyfake.NewSimpleClientset().TenantsV1alpha1(),
		staticAuthTokens: tokens,
		logger:           klog.Background(),
	}
}

func assertShowsOnlyRBACIdentity(t *testing.T, user *tenancyv1alpha1.User, token string) {
	t.Helper()
	id := identity.NewStaticToken(token)
	if user.Spec.Email != "" {
		t.Errorf("email = %q, want empty", user.Spec.Email)
	}
	if user.Spec.Name != id.RBACIdentity {
		t.Errorf("display name = %q, want the RBAC identity %q", user.Spec.Name, id.RBACIdentity)
	}
	if user.Spec.RBACIdentity != id.RBACIdentity {
		t.Errorf("rbacIdentity = %q, want %q", user.Spec.RBACIdentity, id.RBACIdentity)
	}
	for field, v := range map[string]string{"email": user.Spec.Email, "name": user.Spec.Name, "metadata.name": user.Name} {
		if strings.Contains(v, token) {
			t.Errorf("%s %q contains the token", field, v)
		}
	}
}

func getStaticTokenUser(t *testing.T, p *TokenLogin, token string) *tenancyv1alpha1.User {
	t.Helper()
	user, err := p.railgridClient.Users().Get(context.Background(), identity.NewStaticToken(token).UserName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("getting user: %v", err)
	}
	return user
}

func TestStaticTokenUserCarriesNoTokenText(t *testing.T) {
	p := newStaticTokenTestProxy(t, testStaticToken)
	user, err := p.ensureStaticTokenUser(context.Background(), identity.NewStaticToken(testStaticToken))
	if err != nil {
		t.Fatalf("ensureStaticTokenUser: %v", err)
	}
	assertShowsOnlyRBACIdentity(t, user, testStaticToken)
	assertShowsOnlyRBACIdentity(t, getStaticTokenUser(t, p, testStaticToken), testStaticToken)
}

// A static token whose account is being deleted does not sign in to it: the
// token gets a new account, under the same name, once the old one is gone.
func TestStaticTokenRefusesAnAccountBeingDeleted(t *testing.T) {
	p := newStaticTokenTestProxy(t, testStaticToken)
	id := identity.NewStaticToken(testStaticToken)
	now := metav1.Now()
	if _, err := p.railgridClient.Users().Create(context.Background(), &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{
			Name:              id.UserName,
			Labels:            map[string]string{identity.LabelSubject: id.Sub},
			DeletionTimestamp: &now,
			Finalizers:        []string{tenancyv1alpha1.UserFinalizer},
		},
		Spec: tenancyv1alpha1.UserSpec{Name: id.RBACIdentity, RBACIdentity: id.RBACIdentity},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ensureStaticTokenUser(context.Background(), id); err != errAccountBeingDeleted {
		t.Fatalf("got %v, want errAccountBeingDeleted", err)
	}
}
