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

package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

func spec(t aiv1alpha1.ModelProviderType, baseURL string) aiv1alpha1.ModelProviderSpec {
	return aiv1alpha1.ModelProviderSpec{Type: t, BaseURL: baseURL, SecretRef: &aiv1alpha1.SecretKeyRef{Name: "key"}}
}

func secret(data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "key"}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

func TestCredential(t *testing.T) {
	for _, tc := range []struct {
		name    string
		spec    aiv1alpha1.ModelProviderSpec
		data    map[string]string
		want    string
		problem string
	}{
		{"api key", spec(aiv1alpha1.ModelProviderOpenAI, ""), map[string]string{"apiKey": " sk-1 "}, "sk-1", ""},
		{"named key", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAI, SecretRef: &aiv1alpha1.SecretKeyRef{Name: "key", Key: "token"}}, map[string]string{"token": "sk-2"}, "sk-2", ""},
		{"no entry", spec(aiv1alpha1.ModelProviderOpenAI, ""), map[string]string{"token": "sk-1"}, "", `no "apiKey" entry`},
		{"claude-code token", spec(aiv1alpha1.ModelProviderClaudeCode, ""), map[string]string{"oauthToken": "sk-ant-oat"}, "sk-ant-oat", ""},
		{"claude-code without its token", spec(aiv1alpha1.ModelProviderClaudeCode, ""), map[string]string{"apiKey": "sk-ant"}, "", `no "oauthToken" entry`},
		{"codex login", spec(aiv1alpha1.ModelProviderCodex, ""), map[string]string{"auth.json": `{"tokens":{}}`}, `{"tokens":{}}`, ""},
		{"codex half-pasted", spec(aiv1alpha1.ModelProviderCodex, ""), map[string]string{"auth.json": `{"tokens":`}, "", "not a JSON object"},
		{"codex not an object", spec(aiv1alpha1.ModelProviderCodex, ""), map[string]string{"auth.json": `"x"`}, "", "not a JSON object"},
		{"antigravity host", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderAntigravity, AuthMode: aiv1alpha1.ModelProviderAuthHost}, nil, "", ""},
		{"antigravity apikey", spec(aiv1alpha1.ModelProviderAntigravity, ""), map[string]string{"apiKey": " AIza-1 "}, "AIza-1", ""},
		{"antigravity adc", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderAntigravity, SecretRef: &aiv1alpha1.SecretKeyRef{Name: "key", Key: "adc.json"}}, map[string]string{"adc.json": `{"type":"service_account"}`}, `{"type":"service_account"}`, ""},
		{"antigravity adc missing type", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderAntigravity, SecretRef: &aiv1alpha1.SecretKeyRef{Name: "key", Key: "adc.json"}}, map[string]string{"adc.json": `{"project_id":"p"}`}, "", `"type" field`},
		{"antigravity adc bad json", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderAntigravity, SecretRef: &aiv1alpha1.SecretKeyRef{Name: "key", Key: "adc.json"}}, map[string]string{"adc.json": `not-json`}, "", "not a JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Credential(tc.spec, secret(tc.data))
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) {
					t.Fatalf("err = %v, want one saying %q", err, tc.problem)
				}
				for _, v := range tc.data {
					if strings.Contains(err.Error(), v) {
						t.Fatalf("err %q quotes the Secret's value", err)
					}
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("Credential = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestModelsOpenAI(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer sk-1" {
			http.Error(w, `{"error":"echo sk-1"}`, http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5"},{"id":"gpt-4o"},{"id":"gpt-5"},{"id":" "}]}`))
	}))
	defer server.Close()

	got, err := Models(context.Background(), NewHTTPClient(true), spec(aiv1alpha1.ModelProviderOpenAICompatible, server.URL+"/v1/"), "sk-1")
	if err != nil || !slices.Equal(got, []string{"gpt-4o", "gpt-5"}) {
		t.Fatalf("Models = %v, %v, want sorted and deduplicated", got, err)
	}

	_, err = Models(context.Background(), NewHTTPClient(true), spec(aiv1alpha1.ModelProviderOpenAICompatible, server.URL+"/v1"), "sk-wrong")
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "check the key") {
		t.Fatalf("err = %v, want the status and what to check", err)
	}
	if strings.Contains(err.Error(), "echo") || strings.Contains(err.Error(), "sk-") {
		t.Fatalf("err %q carries what the provider answered or the key", err)
	}
}

// A 402 is a spent allowance, not a broken provider: the error says so in a
// way the caller can tell apart.
func TestModelsAllowanceSpent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"error":{"code":"insufficient_quota"}}`))
	}))
	defer server.Close()

	_, err := Models(context.Background(), NewHTTPClient(true), spec(aiv1alpha1.ModelProviderOpenAICompatible, server.URL), "sk-1")
	if !errors.Is(err, ErrAllowanceSpent) || !strings.Contains(err.Error(), "402") {
		t.Fatalf("err = %v, want ErrAllowanceSpent with the status", err)
	}
}

func TestModelsAnthropicPages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "sk-ant" || r.Header.Get("anthropic-version") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Query().Get("after_id") {
		case "":
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-opus-4"}],"has_more":true,"last_id":"claude-opus-4"}`))
		case "claude-opus-4":
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-haiku-4"}],"has_more":false}`))
		}
	}))
	defer server.Close()

	got, err := Models(context.Background(), NewHTTPClient(true), spec(aiv1alpha1.ModelProviderAnthropic, server.URL), "sk-ant")
	if err != nil || !slices.Equal(got, []string{"claude-haiku-4", "claude-opus-4"}) {
		t.Fatalf("Models = %v, %v, want both pages", got, err)
	}
}

func TestModelsGoogle(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models" || r.Header.Get("x-goog-api-key") != "AIza" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro"},{"name":"tunedModels/x","baseModelId":"gemini-2.5-flash"}]}`))
	}))
	defer server.Close()

	got, err := Models(context.Background(), NewHTTPClient(true), spec(aiv1alpha1.ModelProviderGoogle, server.URL), "AIza")
	if err != nil || !slices.Equal(got, []string{"gemini-2.5-flash", "gemini-2.5-pro"}) {
		t.Fatalf("Models = %v, %v", got, err)
	}
}

// A credential must not follow a redirect to an address its provider did not
// name.
func TestModelsDoesNotFollowRedirects(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the credential reached the redirect target (%s)", r.Header.Get("Authorization"))
	}))
	defer elsewhere.Close()
	server := httptest.NewServer(http.RedirectHandler(elsewhere.URL+"/models", http.StatusFound))
	defer server.Close()

	if _, err := Models(context.Background(), NewHTTPClient(true), spec(aiv1alpha1.ModelProviderOpenAICompatible, server.URL), "sk-1"); err == nil {
		t.Fatal("a redirect was taken for a model listing")
	}
}

// A base URL a workspace user wrote does not reach the platform's own network
// unless the add-on was started to allow it; the key never leaves.
func TestModelsRefusesPrivateAddresses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a loopback provider was called (%s)", r.URL.Path)
	}))
	defer server.Close()

	_, err := Models(context.Background(), NewHTTPClient(false), spec(aiv1alpha1.ModelProviderOpenAICompatible, server.URL+"/v1"), "sk-1")
	if err == nil || !strings.Contains(err.Error(), "refusing non-public address 127.0.0.1") || strings.Contains(err.Error(), "sk-1") {
		t.Fatalf("Models to loopback = %v; want it refused, naming the address and not the key", err)
	}
	_, err = Models(context.Background(), NewHTTPClient(true), spec(aiv1alpha1.ModelProviderOpenAICompatible, "http://169.254.169.254/v1"), "sk-1")
	if err == nil || !strings.Contains(err.Error(), "refusing link-local address") {
		t.Fatalf("Models to link-local with private allowed = %v; want it refused", err)
	}
}

func TestAllowPrivateEndpointsFromEnv(t *testing.T) {
	for value, want := range map[string]bool{"": false, "true": true, "1": true, "false": false, "yes": false} {
		t.Setenv(EnvAllowPrivateEndpoints, value)
		if got := AllowPrivateEndpointsFromEnv(); got != want {
			t.Errorf("%s=%q: %v, want %v", EnvAllowPrivateEndpoints, value, got, want)
		}
	}
}

func TestModelsBounded(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var data []map[string]string
		for i := range MaxModels + 10 {
			data = append(data, map[string]string{"id": fmt.Sprintf("model-%04d", i)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()

	got, err := Models(context.Background(), NewHTTPClient(true), spec(aiv1alpha1.ModelProviderOpenAICompatible, server.URL), "sk-1")
	if err != nil || len(got) != MaxModels {
		t.Fatalf("Models returned %d, %v, want %d", len(got), err, MaxModels)
	}
}

func TestModelsHarness(t *testing.T) {
	got, err := Models(context.Background(), nil, spec(aiv1alpha1.ModelProviderClaudeCode, ""), "token")
	if err != nil || !slices.Equal(got, []string{"haiku", "opus", "sonnet"}) {
		t.Fatalf("claude-code Models = %v, %v, want its aliases", got, err)
	}
	got, err = Models(context.Background(), nil, spec(aiv1alpha1.ModelProviderCodex, ""), "{}")
	if err != nil || got != nil {
		t.Fatalf("codex Models = %v, %v, want none", got, err)
	}
	got, err = Models(context.Background(), nil, aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderAntigravity, AuthMode: aiv1alpha1.ModelProviderAuthHost}, "")
	if err != nil || got != nil {
		t.Fatalf("antigravity Models = %v, %v, want none", got, err)
	}
}
