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

package tenancy

import (
	"context"
	"net/http"
	"testing"

	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

// The caller is whoever kcp authenticated, mapped to an account. No account,
// no access: an identity is not signed up by using the API.
func TestCallerIsTheAccountBehindTheKCPIdentity(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	users := e.mgr.users()

	if _, err := users.Get(as("alice"), SelfName, nil); err != nil {
		t.Fatalf("alice: %v", err)
	}
	// An identity provider may change the case of an email between sign-ins.
	shouting := genericapirequest.WithUser(context.Background(), &user.DefaultInfo{Name: "RAILGRID:Alice@Example.com"})
	got, err := users.Get(shouting, SelfName, nil)
	if err != nil || got.(*tenancyv1alpha1.User).Name != "alice" {
		t.Fatalf("case-insensitive identity: got %v, %v", got, err)
	}

	for name, ctx := range map[string]context.Context{
		"no user":    context.Background(),
		"anonymous":  genericapirequest.WithUser(context.Background(), &user.DefaultInfo{Name: user.Anonymous}),
		"no account": as("stranger"),
	} {
		_, err := users.Get(ctx, SelfName, nil)
		t.Run(name, func(t *testing.T) { wantCode(t, err, http.StatusUnauthorized) })
	}
}

func TestWithWorkspaceCallerPropagatesIdentityExtras(t *testing.T) {
	e := newEnv(t)
	e.user("alice", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Alice Admin" })
	e.org("o1")
	e.workspace("o1", "w1")
	e.join("alice", "o1", "", admin)

	req, err := resource.Begin(as("alice"), e.client.TenantsV1alpha1())
	if err != nil {
		t.Fatal(err)
	}
	ctx := withWorkspaceCaller(context.Background(), req, "o1", "w1")
	who, ok := genericapirequest.UserFrom(ctx)
	if !ok {
		t.Fatal("expected user in context")
	}
	id := virtualworkspace.CallerIdentityFrom(who)
	if id.UserID != "alice" || id.Email != "alice@example.com" || id.DisplayName != "Alice Admin" || id.WorkspaceRole != admin {
		t.Fatalf("unexpected workspace caller identity: %+v", id)
	}
}
