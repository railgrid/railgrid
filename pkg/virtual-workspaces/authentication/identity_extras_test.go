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
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	tenancyfake "github.com/railgrid/railgrid/pkg/client/clientset/versioned/fake"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

func TestEnrichUserInfoAndTenancyIdentityAccounts(t *testing.T) {
	u := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice"},
		Spec: tenancyv1alpha1.UserSpec{
			Email:        "alice@example.com",
			Name:         "Alice",
			RBACIdentity: "railgrid:alice@example.com",
		},
	}
	identity.SetRBACIdentityLabel(u)

	base := &user.DefaultInfo{
		Name:   "railgrid:alice@example.com",
		UID:    "uid-1",
		Groups: []string{"system:authenticated"},
		Extra:  map[string][]string{"custom/key": {"v1"}},
	}
	enriched := EnrichUserInfo(base, u, tenancyv1alpha1.MembershipRoleAdmin)
	id := virtualworkspace.CallerIdentityFrom(enriched)
	if id.UserID != "user-alice" || id.Email != "alice@example.com" || id.DisplayName != "Alice" || id.WorkspaceRole != "admin" {
		t.Fatalf("unexpected enriched identity: %+v", id)
	}
	if got := enriched.GetExtra()["custom/key"]; len(got) != 1 || got[0] != "v1" {
		t.Fatalf("custom extra lost: %+v", enriched.GetExtra())
	}

	// TenancyIdentityAccounts returns Email alongside ID and DisplayName.
	client := tenancyfake.NewSimpleClientset(u).TenantsV1alpha1()
	acct, found, err := TenancyIdentityAccounts(client)(context.Background(), "railgrid:alice@example.com")
	if err != nil || !found {
		t.Fatalf("TenancyIdentityAccounts = (%+v, %v, %v)", acct, found, err)
	}
	if acct.ID != "user-alice" || acct.Email != "alice@example.com" || acct.DisplayName != "Alice" {
		t.Fatalf("unexpected IdentityAccount: %+v", acct)
	}
}

func TestAppAccessAuthenticatePropagatesCanonicalExtras(t *testing.T) {
	at, _ := newIdentityTest(t)
	// Override IdentityAccounts to include Email as TenancyIdentityAccounts does.
	at.access.opts.IdentityAccounts = func(_ context.Context, who string) (IdentityAccount, bool, error) {
		if who == "railgrid:alice@example.com" {
			return IdentityAccount{ID: "u-alice", Email: "alice@example.com", DisplayName: "Alice"}, true, nil
		}
		return IdentityAccount{}, false, nil
	}

	who, err := at.access.authenticate(context.Background(), testCluster, "alice-token")
	if err != nil || who == nil {
		t.Fatalf("authenticate(alice-token) = (%v, %v)", who, err)
	}
	id := virtualworkspace.CallerIdentityFrom(who)
	if id.UserID != "u-alice" || id.Email != "alice@example.com" || id.DisplayName != "Alice" || id.IsServiceAccount {
		t.Fatalf("unexpected authenticated user identity: %+v", id)
	}

	// ServiceAccount tokens are never enriched with human identity extras.
	sa, err := at.access.authenticate(context.Background(), testCluster, "addon-token")
	if err != nil || sa == nil {
		t.Fatalf("authenticate(addon-token) = (%v, %v)", sa, err)
	}
	saID := virtualworkspace.CallerIdentityFrom(sa)
	if !saID.IsServiceAccount || saID.UserID != "" || saID.Email != "" || saID.DisplayName != "" {
		t.Fatalf("unexpected SA identity: %+v", saID)
	}
}
