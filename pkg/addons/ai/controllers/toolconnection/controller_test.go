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

package toolconnection

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
)

func TestVerdict(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithObjects(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "gh"}, Data: map[string][]byte{"token": []byte("ghp")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "empty"}, Data: map[string][]byte{"token": []byte(" ")}},
	).Build()
	ref := func(name, key string) *aiv1alpha1.SecretKeyRef { return &aiv1alpha1.SecretKeyRef{Name: name, Key: key} }
	for name, tc := range map[string]struct {
		spec aiv1alpha1.ToolConnectionSpec
		want string
	}{
		"open mcp":        {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionMCP, URL: "https://mcp.example"}, ""},
		"mcp without url": {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionMCP}, aiv1alpha1.ReasonInvalidSpec},
		"github":          {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionGitHub, SecretRef: ref("gh", "")}, ""},
		"github keyless":  {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionGitHub}, aiv1alpha1.ReasonInvalidSpec},
		"missing secret":  {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionWebSearch, SecretRef: ref("nope", "")}, aiv1alpha1.ReasonSecretUnresolved},
		"empty entry":     {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionWebSearch, SecretRef: ref("empty", "")}, aiv1alpha1.ReasonSecretIncomplete},
		"other entry":     {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionHTTP, URL: "https://api.example", SecretRef: ref("gh", "apiKey")}, aiv1alpha1.ReasonSecretIncomplete},
	} {
		reason, _, err := verdict(context.Background(), c, &aiv1alpha1.ToolConnection{Spec: tc.spec})
		if err != nil || reason != tc.want {
			t.Errorf("%s: verdict = %q, %v, want %q", name, reason, err, tc.want)
		}
	}
}
