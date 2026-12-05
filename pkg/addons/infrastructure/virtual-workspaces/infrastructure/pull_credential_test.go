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

package infrastructure

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

const testDockerConfig = `{"auths":{"ghcr.io":{"username":"u","password":"p","auth":"dTpw"}}}`

func pullCredentialRequest(t *testing.T, input any) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]any{"input": input})
	if err != nil {
		t.Fatal(err)
	}
	return stamped(http.MethodPost, verbURL(infrav1alpha1.ImagePullCredentialVerb), testUser, strings.NewReader(string(body)))
}

// pullCredentialCallers is the add-on seeing the runner Instance, with the
// caller allowed get on it, and update when allowUpdate.
func pullCredentialCallers(allowUpdate bool) *fakeCallers {
	callers := runnerCallers()
	callers.allow = func(a authorizationv1.ResourceAttributes) bool {
		if a.Group != instancesGVR.Group || a.Resource != instancesGVR.Resource || a.Subresource != "" {
			return false
		}
		return a.Verb == "get" || (allowUpdate && a.Verb == "update")
	}
	return callers
}

func storedPullSecret(t *testing.T, callers *fakeCallers) *unstructured.Unstructured {
	t.Helper()
	secret, err := callers.client.Resource(tenantSecretsGVR).Namespace(infrav1alpha1.CredentialsNamespace).
		Get(context.Background(), infrav1alpha1.ImagePullCredentialSecretName(testNamespace), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("pull Secret not written: %v", err)
	}
	return secret
}

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) (PullCredentialResult, string) {
	t.Helper()
	var env struct {
		Result PullCredentialResult `json:"result"`
		Error  *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("response is not an envelope: %v: %s", err, rec.Body.String())
	}
	if env.Error != nil {
		return env.Result, env.Error.Code
	}
	return env.Result, ""
}

// A caller who may update the Instance hands over the credential, and the
// add-on writes it under its own owner label: the caller could not have
// written a Secret the add-on can read.
func TestPullCredentialWritesOwnedSecret(t *testing.T) {
	callers := pullCredentialCallers(true)
	h := newTestHandler(t, callers, &fakeRuntime{})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, pullCredentialRequest(t, map[string]any{
		"dockerConfigJSON": testDockerConfig,
		"expiresAt":        "2026-11-15T23:00:00Z",
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	result, code := decodeEnvelope(t, rec)
	if code != "" {
		t.Fatalf("error code %q", code)
	}
	want := infrav1alpha1.ImagePullCredentialSecretName(testNamespace)
	if result.SecretRef.Name != want {
		t.Fatalf("secretRef = %q, want %q", result.SecretRef.Name, want)
	}

	secret := storedPullSecret(t, callers)
	if got := secret.GetLabels()[infrav1alpha1.OwnerLabel]; got != infrav1alpha1.Owner {
		t.Errorf("owner label = %q, want %s", got, infrav1alpha1.Owner)
	}
	if typ, _, _ := unstructured.NestedString(secret.Object, "type"); typ != "kubernetes.io/dockerconfigjson" {
		t.Errorf("type = %q", typ)
	}
	if got, _, _ := unstructured.NestedString(secret.Object, "stringData", dockerConfigKey); got != testDockerConfig {
		t.Errorf("dockerconfigjson = %q", got)
	}
	owners := secret.GetOwnerReferences()
	if len(owners) != 1 || owners[0].Kind != "Instance" || owners[0].Name != testNamespace {
		t.Errorf("ownerReferences = %+v, want the Instance", owners)
	}
	if got := secret.GetAnnotations()[pullCredentialExpiresAnnotation]; got != "2026-11-15T23:00:00Z" {
		t.Errorf("expiry annotation = %q", got)
	}

	// A second hand-over (a rotated token) replaces the Secret in place.
	rotated := strings.Replace(testDockerConfig, `"p"`, `"p2"`, 1)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, pullCredentialRequest(t, map[string]any{"dockerConfigJSON": rotated}))
	if rec.Code != http.StatusOK {
		t.Fatalf("rotation status = %d, body %s", rec.Code, rec.Body.String())
	}
	if got, _, _ := unstructured.NestedString(storedPullSecret(t, callers).Object, "stringData", dockerConfigKey); got != rotated {
		t.Errorf("rotated dockerconfigjson = %q", got)
	}
}

// The caller must be able to update the Instance: storing the credential a
// workload runs with changes the Instance.
func TestPullCredentialNeedsUpdate(t *testing.T) {
	for _, tc := range []struct {
		name        string
		allowUpdate bool
		wantStatus  int
	}{
		{"update granted", true, http.StatusOK},
		{"get only", false, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHandler(t, pullCredentialCallers(tc.allowUpdate), &fakeRuntime{})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, pullCredentialRequest(t, map[string]any{"dockerConfigJSON": testDockerConfig}))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d, body %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestPullCredentialRejectsBadInput(t *testing.T) {
	for name, input := range map[string]any{
		"empty":         map[string]any{"dockerConfigJSON": ""},
		"not json":      map[string]any{"dockerConfigJSON": "nope"},
		"no auths":      map[string]any{"dockerConfigJSON": `{"auths":{}}`},
		"bad expiry":    map[string]any{"dockerConfigJSON": testDockerConfig, "expiresAt": "tomorrow"},
		"unknown field": map[string]any{"dockerConfigJSON": testDockerConfig, "registry": "ghcr.io"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTestHandler(t, pullCredentialCallers(true), &fakeRuntime{})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, pullCredentialRequest(t, input))
			if _, code := decodeEnvelope(t, rec); code != "invalid_input" {
				t.Fatalf("code = %q (status %d), want invalid_input", code, rec.Code)
			}
			if strings.Contains(rec.Body.String(), `"p"`) {
				t.Fatalf("error echoed the credential: %s", rec.Body.String())
			}
		})
	}
}

// A component address is not a pull-credential address.
func TestPullCredentialRefusesComponent(t *testing.T) {
	h := newTestHandler(t, pullCredentialCallers(true), &fakeRuntime{})
	r := stamped(http.MethodPost, componentURL(testWorkspace, testNamespace, "web", infrav1alpha1.ImagePullCredentialVerb), testUser, strings.NewReader(`{"input":{}}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
