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

package v1alpha1

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestSecretAllowedForModelProvider(t *testing.T) {
	aiOwner := func(kind, name, uid string) metav1.OwnerReference {
		return metav1.OwnerReference{APIVersion: SchemeGroupVersion.String(), Kind: kind, Name: name, UID: types.UID("uid-" + uid)}
	}
	secret := func(labels map[string]string, owners ...metav1.OwnerReference) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "key", Labels: labels, OwnerReferences: owners}}
	}

	for _, tc := range []struct {
		name    string
		secret  *corev1.Secret
		wantErr bool
	}{
		{name: "missing", secret: nil, wantErr: true},
		{name: "no owner", secret: secret(nil)},
		{name: "owned by this provider", secret: secret(nil, aiOwner("ModelProvider", "railgrid", "p"))},
		{
			// The seeded provider railgrid reads the key Switchboard's
			// Request writes into switchboard-ai.
			name: "owned by a Switchboard Request",
			secret: secret(map[string]string{"railgrid.ai/owner": "ai"}, metav1.OwnerReference{
				APIVersion: "switchboard.railgrid.ai/v1alpha1", Kind: "Request", Name: "free", UID: "uid-r",
			}),
		},
		{name: "owned by another provider", secret: secret(nil, aiOwner("ModelProvider", "other", "o")), wantErr: true},
		{name: "owned by an earlier provider of the same name", secret: secret(nil, aiOwner("ModelProvider", "railgrid", "old")), wantErr: true},
		{name: "owned by a tool connection", secret: secret(nil, aiOwner("ToolConnection", "github", "t")), wantErr: true},
		{name: "owned by another ai object", secret: secret(nil, aiOwner("Model", "gpt", "m")), wantErr: true},
		{
			name: "a non-ai owner does not hide an ai one",
			secret: secret(nil,
				metav1.OwnerReference{APIVersion: "switchboard.railgrid.ai/v1alpha1", Kind: "Request", Name: "free", UID: "uid-r"},
				aiOwner("ToolConnection", "github", "t"),
			),
			wantErr: true,
		},
		{name: "OAuth Secret", secret: secret(map[string]string{LabelOAuthScope: "user"}), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := SecretAllowedForModelProvider(tc.secret, "railgrid", "uid-p")
			if (err != nil) != tc.wantErr {
				t.Fatalf("SecretAllowedForModelProvider() error = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}
