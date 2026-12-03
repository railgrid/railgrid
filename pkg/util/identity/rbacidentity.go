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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
)

// LabelRBACIdentity holds a hash of User.spec.rbacIdentity, the username kcp
// authenticates the person as. It is what lets a request kcp has already
// authenticated be mapped back to its User with one indexed lookup.
const LabelRBACIdentity = "tenants.railgrid.ai/rbac-identity"

// RBACIdentityHash is the LabelRBACIdentity value for a kcp username. It is
// case-insensitive: an identity provider may spell the same email differently
// across sign-ins.
func RBACIdentityHash(rbacIdentity string) string {
	sum := sha256.Sum256([]byte("rbac-identity/" + strings.ToLower(rbacIdentity)))
	return hex.EncodeToString(sum[:])[:32]
}

// SetRBACIdentityLabel brings user's LabelRBACIdentity in line with its
// spec.rbacIdentity and reports whether it changed anything.
func SetRBACIdentityLabel(user *tenancyv1alpha1.User) bool {
	want := RBACIdentityHash(user.Spec.RBACIdentity)
	if user.Labels[LabelRBACIdentity] == want {
		return false
	}
	if user.Labels == nil {
		user.Labels = map[string]string{}
	}
	user.Labels[LabelRBACIdentity] = want
	return true
}

// FindUserByRBACIdentity returns the User kcp authenticates as rbacIdentity,
// or nil when there is none. More than one match is an error rather than a
// guess: two accounts must never share a kcp identity.
func FindUserByRBACIdentity(ctx context.Context, client tenancyclient.UsersGetter, rbacIdentity string) (*tenancyv1alpha1.User, error) {
	list, err := client.Users().List(ctx, metav1.ListOptions{LabelSelector: LabelRBACIdentity + "=" + RBACIdentityHash(rbacIdentity)})
	if err != nil {
		return nil, fmt.Errorf("listing users by kcp identity: %w", err)
	}
	var found *tenancyv1alpha1.User
	for i := range list.Items {
		if !strings.EqualFold(list.Items[i].Spec.RBACIdentity, rbacIdentity) {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("users %s and %s share the kcp identity %q", found.Name, list.Items[i].Name, rbacIdentity)
		}
		found = &list.Items[i]
	}
	return found, nil
}
