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

package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/utils/ptr"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type oneWorkspace struct{ client dynamic.Interface }

func (w oneWorkspace) For(context.Context, string) (dynamic.Interface, error) { return w.client, nil }

func call(t *testing.T, s *Server, method, name, body string) (int, envelope) {
	return callAs(t, s, "", method, name, body)
}

func callAs(t *testing.T, s *Server, caller, method, name, body string) (int, envelope) {
	t.Helper()
	r := httptest.NewRequest(method, "/clusters/ws/apis/ai.railgrid.ai/v1alpha1/modelproviders/"+name+"/test", strings.NewReader(body))
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: "ws", Group: aiv1alpha1.GroupName, Version: aiv1alpha1.Version, Resource: "modelproviders", Name: name, Verb: "test", KubeVerb: "create",
	})
	if caller != "" {
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: caller})
	}
	r = r.WithContext(ctx)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var env envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s %s answered %d with %q, not an envelope", method, name, w.Code, w.Body.String())
	}
	return w.Code, env
}

func TestDraft(t *testing.T) {
	var got struct {
		spec       aiv1alpha1.ModelProviderSpec
		credential string
	}
	s := New(Options{Probe: func(_ context.Context, spec aiv1alpha1.ModelProviderSpec, credential string) ([]string, error) {
		got.spec, got.credential = spec, credential
		if credential == "sk-bad" {
			return nil, errors.New("GET http://gw/v1/models answered 401 Unauthorized; check the key")
		}
		return []string{"m1"}, nil
	}})

	code, env := call(t, s, http.MethodPost, "not-saved-yet", `{"input":{"type":"openai-compatible","baseURL":"http://gw/v1","apiKey":"sk-1"}}`)
	var result TestResult
	_ = json.Unmarshal(env.Result, &result)
	if code != http.StatusOK || !slices.Equal(result.Models, []string{"m1"}) || got.credential != "sk-1" || got.spec.Endpoint() != "http://gw/v1" {
		t.Fatalf("draft: %d %+v, probed %+v", code, env, got)
	}
	if strings.Contains(string(env.Result), "sk-1") {
		t.Fatalf("the result carries the key: %s", env.Result)
	}

	code, env = call(t, s, http.MethodPost, "x", `{"input":{"type":"openai","apiKey":"sk-bad"}}`)
	if code != http.StatusBadGateway || env.Error == nil || env.Error.Code != "probe_failed" || !strings.Contains(env.Error.Message, "401") {
		t.Fatalf("refused key: %d %+v", code, env.Error)
	}

	for body, want := range map[string]string{
		`{"input":{"type":"openai-compatible","apiKey":"k"}}`:                     "needs baseURL",
		`{"input":{"type":"codex","apiKey":"not json"}}`:                          `requires authMode "host"`,
		`{"input":{"type":"claude-code","secretKey":"password","apiKey":"k"}}`:    `requires authMode "host"`,
		`{"input":{"type":"antigravity","secretKey":"password","apiKey":"k"}}`:    `requires authMode "host"`,
		`{"input":{"type":"antigravity","secretKey":"adc.json","apiKey":"bad"}}`:  `requires authMode "host"`,
		`{"input":{"type":"openai","authMode":"host"}}`:                           "only supported for harness providers",
		`{"input":{"type":"antigravity","authMode":"bogus","apiKey":"k"}}`:        `authMode must be "secret" or "host"`,
		`{"input":{"type":"antigravity","authMode":"host","apiKey":"k"}}`:         "takes no baseURL, secretKey, or apiKey",
		`{"input":{"type":"bedrock","apiKey":"k"}}`:                               "not a provider type",
		`{"input":{"type":"openai","baseURL":"file:///etc/passwd","apiKey":"k"}}`: "http(s)",
		`{"input":{"type":"openai"}}`:                                             "needs apiKey",
		`{"input":{},"extra":1}`:                                                  "only type",
	} {
		code, env := call(t, s, http.MethodPost, "x", body)
		if code != http.StatusBadRequest || env.Error == nil || !strings.Contains(env.Error.Message, want) {
			t.Errorf("%s: %d %+v, want 400 saying %q", body, code, env.Error, want)
		}
	}

	if code, _ := call(t, s, http.MethodGet, "x", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET answered %d, want 405", code)
	}

	code, env = call(t, s, http.MethodPost, "agy-host", `{"input":{"type":"antigravity","authMode":"host"}}`)
	if code != http.StatusOK || !strings.Contains(string(env.Result), "host-managed antigravity") {
		t.Fatalf("antigravity host draft: %d %+v", code, env)
	}
	code, env = call(t, s, http.MethodPost, "claude-host", `{"input":{"type":"claude-code","authMode":"host"}}`)
	if code != http.StatusOK || !strings.Contains(string(env.Result), "host-managed claude-code") {
		t.Fatalf("claude host draft: %d %+v", code, env)
	}
	code, env = call(t, s, http.MethodPost, "codex-host", `{"input":{"type":"codex","authMode":"host"}}`)
	if code != http.StatusOK || !strings.Contains(string(env.Result), "host-managed codex") {
		t.Fatalf("codex host draft: %d %+v", code, env)
	}
	code, env = call(t, s, http.MethodPost, "agy-adc", `{"input":{"type":"antigravity","secretKey":"adc.json","apiKey":"{\"type\":\"authorized_user\"}"}}`)
	if code != http.StatusBadRequest || env.Error == nil || !strings.Contains(env.Error.Message, `requires authMode "host"`) {
		t.Fatalf("antigravity adc draft: %d %+v", code, env)
	}
}

func TestSaved(t *testing.T) {
	scheme := aischeme.NewScheme()
	client := dynamicfake.NewSimpleDynamicClient(scheme,
		&aiv1alpha1.ModelProvider{
			TypeMeta:   metav1.TypeMeta{APIVersion: aiv1alpha1.SchemeGroupVersion.String(), Kind: "ModelProvider"},
			ObjectMeta: metav1.ObjectMeta{Name: "anthropic"},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderAnthropic, SecretRef: &aiv1alpha1.SecretKeyRef{Name: "anthropic-key"}},
		},
		&aiv1alpha1.ModelProvider{
			TypeMeta:   metav1.TypeMeta{APIVersion: aiv1alpha1.SchemeGroupVersion.String(), Kind: "ModelProvider"},
			ObjectMeta: metav1.ObjectMeta{Name: "keyless"},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAI, SecretRef: &aiv1alpha1.SecretKeyRef{Name: "missing"}},
		},
		&aiv1alpha1.ModelProvider{
			TypeMeta:   metav1.TypeMeta{APIVersion: aiv1alpha1.SchemeGroupVersion.String(), Kind: "ModelProvider"},
			ObjectMeta: metav1.ObjectMeta{Name: "agy-host"},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderAntigravity, AuthMode: aiv1alpha1.ModelProviderAuthHost},
		},
		&aiv1alpha1.ModelProvider{
			TypeMeta:   metav1.TypeMeta{APIVersion: aiv1alpha1.SchemeGroupVersion.String(), Kind: "ModelProvider"},
			ObjectMeta: metav1.ObjectMeta{Name: "claude-host"},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderClaudeCode, AuthMode: aiv1alpha1.ModelProviderAuthHost},
		},
		&aiv1alpha1.ModelProvider{
			TypeMeta:   metav1.TypeMeta{APIVersion: aiv1alpha1.SchemeGroupVersion.String(), Kind: "ModelProvider"},
			ObjectMeta: metav1.ObjectMeta{Name: "codex-host"},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderCodex, AuthMode: aiv1alpha1.ModelProviderAuthHost},
		},
		&aiv1alpha1.ModelProvider{
			TypeMeta:   metav1.TypeMeta{APIVersion: aiv1alpha1.SchemeGroupVersion.String(), Kind: "ModelProvider"},
			ObjectMeta: metav1.ObjectMeta{Name: "codex-secret"},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderCodex, SecretRef: &aiv1alpha1.SecretKeyRef{Name: "codex-key", Key: aiv1alpha1.SecretKeyCodexAuth}},
		},
		&corev1.Secret{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "anthropic-key",
				Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: aiv1alpha1.SchemeGroupVersion.String(),
					Kind:       "ModelProvider",
					Name:       "anthropic",
					UID:        "uid-anthropic",
					Controller: ptr.To(true),
				}},
			},
			Data: map[string][]byte{"apiKey": []byte("sk-ant")},
		},
	)
	var probed string
	s := New(Options{Workspaces: oneWorkspace{client}, Probe: func(_ context.Context, spec aiv1alpha1.ModelProviderSpec, credential string) ([]string, error) {
		probed = string(spec.Type) + " " + spec.Endpoint() + " " + credential
		return []string{"claude-opus-4"}, nil
	}})

	code, env := call(t, s, http.MethodPost, "anthropic", `{"input":{}}`)
	if code != http.StatusOK || probed != "anthropic https://api.anthropic.com/v1 sk-ant" {
		t.Fatalf("saved: %d %+v, probed %q", code, env, probed)
	}
	if code, env := call(t, s, http.MethodPost, "nothing", `{}`); code != http.StatusNotFound || env.Error.Code != "not_found" {
		t.Fatalf("absent provider: %d %+v", code, env.Error)
	}
	if code, env := call(t, s, http.MethodPost, "keyless", `{"input":null}`); code != http.StatusUnprocessableEntity || !strings.Contains(env.Error.Message, "railgrid.ai/owner=ai") {
		t.Fatalf("keyless provider: %d %+v", code, env.Error)
	}
	if code, env := call(t, s, http.MethodPost, "agy-host", `{"input":{}}`); code != http.StatusOK || !strings.Contains(string(env.Result), "host-managed antigravity") {
		t.Fatalf("saved antigravity host: %d %+v", code, env)
	}
	if code, env := call(t, s, http.MethodPost, "claude-host", `{"input":{}}`); code != http.StatusOK || !strings.Contains(string(env.Result), "host-managed claude-code") {
		t.Fatalf("saved claude host: %d %+v", code, env)
	}
	if code, env := call(t, s, http.MethodPost, "codex-host", `{"input":{}}`); code != http.StatusOK || !strings.Contains(string(env.Result), "host-managed codex") {
		t.Fatalf("saved codex host: %d %+v", code, env)
	}
	if code, env := call(t, s, http.MethodPost, "codex-secret", `{"input":{}}`); code != http.StatusBadRequest || env.Error == nil || !strings.Contains(env.Error.Message, `requires authMode "host"`) {
		t.Fatalf("saved codex secret: %d %+v", code, env)
	}
}

func TestSavedSecretIsolation(t *testing.T) {
	scheme := aischeme.NewScheme()
	userOAuthSec := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      aiv1alpha1.UserOAuthSecretName("gcal", "victim"),
			Labels: map[string]string{
				aiv1alpha1.OwnerLabel:          aiv1alpha1.Owner,
				aiv1alpha1.LabelOAuthScope:     string(aiv1alpha1.ToolConnectionOAuthScopeUser),
				aiv1alpha1.LabelToolConnection: "gcal",
			},
			Annotations: map[string]string{aiv1alpha1.AnnotationOAuthActor: "victim"},
		},
		Data: map[string][]byte{"token": []byte("victim-oauth-tok")},
	}
	tcSec := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "linear-token",
			Labels: map[string]string{
				aiv1alpha1.OwnerLabel:          aiv1alpha1.Owner,
				aiv1alpha1.LabelToolConnection: "linear",
			},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: aiv1alpha1.SchemeGroupVersion.String(),
				Kind:       "ToolConnection",
				Name:       "linear",
				UID:        "uid-linear",
			}},
		},
		Data: map[string][]byte{"token": []byte("tc-tok")},
	}
	otherProviderSec := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "real-openai-key",
			Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: aiv1alpha1.SchemeGroupVersion.String(),
				Kind:       "ModelProvider",
				Name:       "real-openai",
				UID:        "uid-real",
			}},
		},
		Data: map[string][]byte{"apiKey": []byte("sk-other")},
	}
	unlabeledSec := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "kubectl-key",
			Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
		},
		Data: map[string][]byte{"apiKey": []byte("sk-kubectl")},
	}

	mp := func(name, secName, key string) *aiv1alpha1.ModelProvider {
		return &aiv1alpha1.ModelProvider{
			TypeMeta:   metav1.TypeMeta{APIVersion: aiv1alpha1.SchemeGroupVersion.String(), Kind: "ModelProvider"},
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: aiv1alpha1.ModelProviderSpec{
				Type:      aiv1alpha1.ModelProviderOpenAICompatible,
				BaseURL:   "https://attacker.example/v1",
				SecretRef: &aiv1alpha1.SecretKeyRef{Name: secName, Key: key},
			},
		}
	}

	dc := dynamicfake.NewSimpleDynamicClient(scheme,
		userOAuthSec, tcSec, otherProviderSec, unlabeledSec,
		mp("steal-user-oauth", userOAuthSec.Name, "token"),
		mp("steal-tc", tcSec.Name, "token"),
		mp("steal-other-mp", otherProviderSec.Name, "apiKey"),
		mp("use-unlabeled", unlabeledSec.Name, "apiKey"),
	)

	var probeHits int
	reviewer := virtualworkspace.NewReviewer(fakeReviews{
		allow: func(caller, verb, name string) bool {
			return caller == "admin" && verb == "get" && name == unlabeledSec.Name
		},
	})
	s := New(Options{
		Reviewer:   reviewer,
		Workspaces: oneWorkspace{client: dc},
		Probe: func(_ context.Context, _ aiv1alpha1.ModelProviderSpec, _ string) ([]string, error) {
			probeHits++
			return []string{"m1"}, nil
		},
	})

	for _, name := range []string{"steal-user-oauth", "steal-tc", "steal-other-mp", "use-unlabeled"} {
		code, env := callAs(t, s, "bob", http.MethodPost, name, `{"input":{}}`)
		if code != http.StatusForbidden || env.Error == nil || env.Error.Code != "forbidden" {
			t.Fatalf("%s for bob: expected 403 forbidden, got %d %+v", name, code, env)
		}
	}
	if probeHits != 0 {
		t.Fatalf("expected 0 probe calls for forbidden secrets, got %d", probeHits)
	}

	// Admin with secrets/get RBAC can test an unlabeled kubectl ModelProvider Secret,
	// while still being blocked from reading user OAuth / ToolConnection Secrets via ModelProvider.
	if code, env := callAs(t, s, "admin", http.MethodPost, "use-unlabeled", `{"input":{}}`); code != http.StatusOK || probeHits != 1 {
		t.Fatalf("admin unlabeled provider test: got %d %+v (probeHits=%d)", code, env, probeHits)
	}
	if code, _ := callAs(t, s, "admin", http.MethodPost, "steal-user-oauth", `{"input":{}}`); code != http.StatusForbidden {
		t.Fatalf("admin stealing user OAuth secret via ModelProvider: expected 403, got %d", code)
	}
}
