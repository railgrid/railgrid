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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/utils/ptr"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/probe"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

func callUsage(t *testing.T, s *Server, method, name, body string) (int, envelope) {
	t.Helper()
	r := httptest.NewRequest(method, "/clusters/ws/apis/ai.railgrid.ai/v1alpha1/modelproviders/"+name+"/usage", strings.NewReader(body))
	r = r.WithContext(virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: "ws", Group: aiv1alpha1.GroupName, Version: aiv1alpha1.Version, Resource: ModelProvidersResource, Name: name, Verb: UsageVerb, KubeVerb: "create",
	}))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var env envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s %s answered %d with %q, not an envelope", method, name, w.Code, w.Body.String())
	}
	return w.Code, env
}

func usageProvider(name string, spec aiv1alpha1.ModelProviderSpec) *aiv1alpha1.ModelProvider {
	return &aiv1alpha1.ModelProvider{
		TypeMeta:   metav1.TypeMeta{APIVersion: aiv1alpha1.SchemeGroupVersion.String(), Kind: "ModelProvider"},
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: "uid-provider"},
		Spec:       spec,
	}
}

func usageSecret(name, key, owner string) *corev1.Secret {
	secret := &corev1.Secret{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner}},
		Data:       map[string][]byte{"apiKey": []byte(key)},
	}
	if owner != "" {
		secret.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: aiv1alpha1.SchemeGroupVersion.String(), Kind: "ModelProvider", Name: owner, UID: "uid-provider", Controller: ptr.To(true),
		}}
	}
	return secret
}

// The usage verb asks the saved provider with its Secret's key, and answers
// what the provider said in the verb's envelope.
func TestUsage(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/usage" || r.Header.Get("Authorization") != "Bearer sk-gateway" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"object":"usage","unit":"quota_tokens","limit":1000,"used":250,"remaining":750,"window":{"type":"Fixed","period_seconds":86400,"reset_time":"2026-12-19T00:00:00Z"}}`))
	}))
	defer gateway.Close()
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()

	client := dynamicfake.NewSimpleDynamicClient(aischeme.NewScheme(),
		usageProvider("gateway", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAICompatible, BaseURL: gateway.URL + "/v1", SecretRef: &aiv1alpha1.SecretKeyRef{Name: "gateway-key"}}),
		usageSecret("gateway-key", "sk-gateway", "gateway"),
		usageProvider("plain", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAICompatible, BaseURL: plain.URL + "/v1", SecretRef: &aiv1alpha1.SecretKeyRef{Name: "plain-key"}}),
		usageSecret("plain-key", "sk-plain", "plain"),
		usageProvider("anthropic", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderAnthropic, SecretRef: &aiv1alpha1.SecretKeyRef{Name: "anthropic-key"}}),
		usageSecret("anthropic-key", "sk-ant", "anthropic"),
		usageProvider("agy-host", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderAntigravity, AuthMode: aiv1alpha1.ModelProviderAuthHost}),
		usageProvider("keyless", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAICompatible, BaseURL: gateway.URL + "/v1", SecretRef: &aiv1alpha1.SecretKeyRef{Name: "missing"}}),
		// A provider naming the Secret another provider owns must not get
		// its key sent anywhere.
		usageProvider("thief", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAICompatible, BaseURL: gateway.URL + "/v1", SecretRef: &aiv1alpha1.SecretKeyRef{Name: "gateway-key"}}),
	)
	s := New(Options{Workspaces: oneWorkspace{client}, AllowPrivateEndpoints: true})

	for _, body := range []string{`{"input":{}}`, `{}`, `{"input":null}`, ``} {
		code, env := callUsage(t, s, http.MethodPost, "gateway", body)
		var result probe.Usage
		if err := json.Unmarshal(env.Result, &result); err != nil || code != http.StatusOK || env.Error != nil {
			t.Fatalf("usage with body %q: %d %+v (%v)", body, code, env, err)
		}
		if env.Verb != UsageVerb || env.ResourceRef.Name != "gateway" || env.ResourceRef.Kind != "ModelProvider" {
			t.Errorf("envelope = %+v", env)
		}
		if !result.Supported || result.Source != probe.UsageSourceSwitchboard || len(result.Windows) != 1 || time.Since(result.ObservedTime) > time.Minute {
			t.Fatalf("usage = %s", env.Result)
		}
		window := result.Windows[0]
		reset := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
		if window.Name != "allowance" || window.Unit != "tokens" || *window.Limit != 1000 || *window.Used != 250 || *window.Remaining != 750 ||
			window.Renewal != probe.UsageRenewalFixed || *window.PeriodSeconds != 86400 || !window.ResetTime.Equal(reset) {
			t.Fatalf("window = %s", env.Result)
		}
		if strings.Contains(string(env.Result), "sk-gateway") {
			t.Fatalf("the result carries the key: %s", env.Result)
		}
	}

	for _, name := range []string{"plain", "anthropic", "agy-host"} {
		code, env := callUsage(t, s, http.MethodPost, name, `{"input":{}}`)
		var fields map[string]any
		_ = json.Unmarshal(env.Result, &fields)
		windows, isList := fields["windows"].([]any)
		if code != http.StatusOK || fields["supported"] != false || fields["source"] != "" || fields["message"] != probe.UsageUnsupported || !isList || len(windows) != 0 {
			t.Errorf("%s: %d %s, want 200 saying it does not report usage", name, code, env.Result)
		}
	}

	if code, env := callUsage(t, s, http.MethodPost, "nothing", `{"input":{}}`); code != http.StatusNotFound || env.Error == nil || env.Error.Code != "not_found" || strings.Contains(env.Error.Message, "test") {
		t.Errorf("absent provider: %d %+v", code, env.Error)
	}
	if code, env := callUsage(t, s, http.MethodPost, "keyless", `{"input":{}}`); code != http.StatusUnprocessableEntity || env.Error == nil || env.Error.Code != "secret_unresolved" {
		t.Errorf("provider without its secret: %d %+v", code, env.Error)
	}
	if code, env := callUsage(t, s, http.MethodPost, "thief", `{"input":{}}`); code != http.StatusForbidden || env.Error == nil || env.Error.Code != "forbidden" {
		t.Errorf("provider naming another's secret: %d %+v", code, env.Error)
	}
	for _, body := range []string{`{"input":{"apiKey":"sk-draft"}}`, `{"input":{},"extra":1}`, `not json`} {
		if code, env := callUsage(t, s, http.MethodPost, "gateway", body); code != http.StatusBadRequest || env.Error == nil || env.Error.Code != "invalid_input" {
			t.Errorf("body %q: %d %+v, want 400", body, code, env.Error)
		}
	}
	if code, _ := callUsage(t, s, http.MethodGet, "gateway", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET answered %d, want 405", code)
	}
}

// A provider that could not be asked is still an answer: 200, supported,
// no windows, and why.
func TestUsageThatCouldNotBeAsked(t *testing.T) {
	client := dynamicfake.NewSimpleDynamicClient(aischeme.NewScheme(),
		usageProvider("gateway", aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAICompatible, BaseURL: "https://gw.example/v1", SecretRef: &aiv1alpha1.SecretKeyRef{Name: "gateway-key"}}),
		usageSecret("gateway-key", "sk-gateway", "gateway"),
	)
	var asked string
	s := New(Options{Workspaces: oneWorkspace{client}, Usage: func(_ context.Context, spec aiv1alpha1.ModelProviderSpec, credential string) probe.Usage {
		asked = spec.Endpoint() + " " + credential
		return probe.Usage{Supported: true, Source: probe.UsageSourceSwitchboard, Message: "The provider could not be asked for its usage: GET https://gw.example/v1/usage answered 503 Service Unavailable"}
	}})
	code, env := callUsage(t, s, http.MethodPost, "gateway", `{"input":{}}`)
	var fields map[string]any
	_ = json.Unmarshal(env.Result, &fields)
	windows, isList := fields["windows"].([]any)
	if code != http.StatusOK || asked != "https://gw.example/v1 sk-gateway" || fields["supported"] != true || !isList || len(windows) != 0 || !strings.Contains(fields["message"].(string), "503") {
		t.Fatalf("usage: %d %s, asked %q", code, env.Result, asked)
	}
}
