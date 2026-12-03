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

package identity

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyfake "github.com/railgrid/railgrid/pkg/client/clientset/versioned/fake"
)

func TestFindUserByRBACIdentity(t *testing.T) {
	ctx := context.Background()
	client := tenancyfake.NewSimpleClientset().TenantsV1alpha1()
	seed := func(name, rbacIdentity string, label bool) {
		t.Helper()
		u := &tenancyv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: tenancyv1alpha1.UserSpec{RBACIdentity: rbacIdentity}}
		if label {
			SetRBACIdentityLabel(u)
		}
		if _, err := client.Users().Create(ctx, u, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	seed("user-alice", "railgrid:Alice@example.com", true)
	seed("user-bob", "railgrid:bob@example.com", true)
	seed("user-unlabelled", "railgrid:carol@example.com", false)

	for name, tc := range map[string]struct{ identity, want string }{
		"exact":                               {"railgrid:bob@example.com", "user-bob"},
		"email case differs":                  {"railgrid:alice@EXAMPLE.com", "user-alice"},
		"unknown identity":                    {"railgrid:mallory@example.com", ""},
		"prefix of a real identity":           {"railgrid:bob@example.co", ""},
		"user without the label is not found": {"railgrid:carol@example.com", ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := FindUserByRBACIdentity(ctx, client, tc.identity)
			if err != nil {
				t.Fatal(err)
			}
			if gotName := nameOf(got); gotName != tc.want {
				t.Fatalf("got %q, want %q", gotName, tc.want)
			}
		})
	}

	// Two accounts sharing one kcp identity is an error, never a pick.
	seed("user-bob-2", "railgrid:bob@example.com", true)
	if _, err := FindUserByRBACIdentity(ctx, client, "railgrid:bob@example.com"); err == nil {
		t.Fatal("expected an error for a shared identity")
	}
}

func nameOf(u *tenancyv1alpha1.User) string {
	if u == nil {
		return ""
	}
	return u.Name
}

func TestSetRBACIdentityLabel(t *testing.T) {
	u := &tenancyv1alpha1.User{Spec: tenancyv1alpha1.UserSpec{RBACIdentity: "railgrid:a@example.com"}}
	if !SetRBACIdentityLabel(u) || SetRBACIdentityLabel(u) {
		t.Fatal("first call must change the label, second must not")
	}
	u.Spec.RBACIdentity = "railgrid:b@example.com"
	if !SetRBACIdentityLabel(u) || u.Labels[LabelRBACIdentity] != RBACIdentityHash("railgrid:b@example.com") {
		t.Fatal("label must follow spec.rbacIdentity")
	}
}
