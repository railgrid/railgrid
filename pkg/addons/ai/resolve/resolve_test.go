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

package resolve

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
)

func provider(name string, t aiv1alpha1.ModelProviderType, baseURL string) *aiv1alpha1.ModelProvider {
	return &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       aiv1alpha1.ModelProviderSpec{Type: t, BaseURL: baseURL, SecretRef: &aiv1alpha1.SecretKeyRef{Name: name + "-key"}},
	}
}

func key(name string, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner}}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

func model(name, providerName, id string) *aiv1alpha1.Model {
	return &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: name, Generation: 1},
		Spec:       aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: providerName}, Model: id},
	}
}

func workspace(objects ...client.Object) client.Client {
	return fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithObjects(objects...).Build()
}

func TestModel(t *testing.T) {
	gpt := model("gpt", "openai", "gpt-5")
	gpt.Spec.ReasoningEffort = "high"
	gpt.Spec.ContextWindow = 400000
	gpt.Spec.Price = &aiv1alpha1.ModelPrice{InputPerMillion: "1.25"}
	local := model("local", "gateway", "llama")
	local.Spec.Wire = aiv1alpha1.ModelWireResponses
	c := workspace(
		provider("openai", aiv1alpha1.ModelProviderOpenAI, ""), key("openai-key", map[string]string{"apiKey": "sk-1"}), gpt,
		provider("gateway", aiv1alpha1.ModelProviderOpenAICompatible, "http://gw/v1"), key("gateway-key", map[string]string{"apiKey": "sk-2"}), local,
	)

	got, err := Model(context.Background(), c, "gpt")
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{
		Model: "gpt", Provider: "openai", Type: aiv1alpha1.ModelProviderOpenAI, BaseURL: "https://api.openai.com/v1",
		ModelID: "gpt-5", ReasoningEffort: "high", Wire: aiv1alpha1.ModelWireResponses, ContextWindow: 400000,
		InputPerMillion: "1.25", SecretKey: "apiKey", APIKey: "sk-1",
	}
	if got != want {
		t.Fatalf("Model = %#v\nwant %#v", got, want)
	}
	if strings.Contains(fmt.Sprint(got), "sk-1") {
		t.Fatalf("printed Settings carry the key: %s", got)
	}

	got, err = Model(context.Background(), c, "local")
	if err != nil || got.Wire != aiv1alpha1.ModelWireResponses || got.BaseURL != "http://gw/v1" || got.ContextWindow != 0 || got.InputPerMillion != "" {
		t.Fatalf("Model(local) = %#v, %v, want its own wire and unknown limits and price", got, err)
	}
}

func TestModelHarness(t *testing.T) {
	cc := provider("claude", aiv1alpha1.ModelProviderClaudeCode, "")
	cc.Spec.SecretRef.Key = "apiKey"
	c := workspace(cc, key("claude-key", map[string]string{"apiKey": "sk-ant"}), model("sonnet", "claude", "sonnet"))
	if _, err := Model(context.Background(), c, "sonnet"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("Model(secret-backed claude) = %v, want ErrNotReady", err)
	}

	for _, tc := range []struct {
		name  string
		ptype aiv1alpha1.ModelProviderType
		model string
	}{
		{"claude-host", aiv1alpha1.ModelProviderClaudeCode, "sonnet"},
		{"codex-host", aiv1alpha1.ModelProviderCodex, "gpt-5"},
		{"agy-host", aiv1alpha1.ModelProviderAntigravity, "gemini-4-neon"},
	} {
		hp := &aiv1alpha1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Name: tc.name},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: tc.ptype, AuthMode: aiv1alpha1.ModelProviderAuthHost},
		}
		cHost := workspace(hp, model("m", tc.name, tc.model))
		gotHost, err := Model(context.Background(), cHost, "m")
		if err != nil || gotHost.AuthMode != aiv1alpha1.ModelProviderAuthHost || gotHost.APIKey != "" || gotHost.SecretKey != "" {
			t.Fatalf("Model(%s host) = %#v, %v, want host auth with empty secret/key", tc.ptype, gotHost, err)
		}
	}

	nonHarnessHost := &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "bad-host"},
		Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAI, AuthMode: aiv1alpha1.ModelProviderAuthHost},
	}
	if _, err := Model(context.Background(), workspace(nonHarnessHost, model("openai-bad", "bad-host", "gpt-5")), "openai-bad"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("Model(non-harness host) = %v, want ErrNotReady", err)
	}
}

func TestModelRefusals(t *testing.T) {
	notReady := model("stale", "openai", "gpt-5")
	notReady.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionFalse, Reason: aiv1alpha1.ReasonModelNotServed, Message: "the provider does not serve gpt-5", ObservedGeneration: 1}}
	olderVerdict := model("edited", "openai", "gpt-5")
	olderVerdict.Generation = 2
	olderVerdict.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionFalse, Reason: aiv1alpha1.ReasonModelNotServed, Message: "old", ObservedGeneration: 1}}
	c := workspace(
		provider("openai", aiv1alpha1.ModelProviderOpenAI, ""), key("openai-key", map[string]string{"token": "sk-1"}),
		provider("nokey", aiv1alpha1.ModelProviderOpenAI, ""),
		notReady, olderVerdict, model("orphan", "missing", "x"), model("keyless", "nokey", "x"),
	)
	for name, want := range map[string]error{
		"absent":  ErrNotFound,
		"orphan":  ErrNotFound,
		"keyless": ErrNotFound,
		"stale":   ErrNotReady,
		// The Secret has no apiKey entry: a malformed credential is refused
		// even before the reconciler has said so.
		"edited": ErrNotReady,
	} {
		if _, err := Model(context.Background(), c, name); !errors.Is(err, want) {
			t.Errorf("Model(%s) = %v, want %v", name, err, want)
		}
	}
	if _, err := Model(context.Background(), c, "stale"); err == nil || !strings.Contains(err.Error(), "does not serve gpt-5") {
		t.Errorf("a refused model's error is %v, want the reconciler's reason", err)
	}
}

func TestDefault(t *testing.T) {
	now := time.Now()
	at := func(m *aiv1alpha1.Model, age time.Duration, def bool) *aiv1alpha1.Model {
		m.CreationTimestamp = metav1.NewTime(now.Add(-age).Truncate(time.Second))
		m.Spec.Default = def
		return m
	}
	if _, err := Default(context.Background(), workspace(at(model("a", "p", "x"), time.Hour, false))); !errors.Is(err, ErrNoDefault) {
		t.Fatalf("Default with none marked = %v, want ErrNoDefault", err)
	}
	models := []aiv1alpha1.Model{
		*at(model("newer", "p", "x"), time.Minute, true),
		*at(model("oldest-b", "p", "x"), time.Hour, true),
		*at(model("oldest-a", "p", "x"), time.Hour, true),
		*at(model("unmarked", "p", "x"), 2*time.Hour, false),
	}
	if got := DefaultOf(models); got == nil || got.Name != "oldest-a" {
		t.Fatalf("DefaultOf = %v, want the oldest, first by name", got)
	}
}

func TestModelRejectsNonProviderSecrets(t *testing.T) {
	userOAuthSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "p-key",
			Labels: map[string]string{
				aiv1alpha1.OwnerLabel:      aiv1alpha1.Owner,
				aiv1alpha1.LabelOAuthScope: string(aiv1alpha1.ToolConnectionOAuthScopeUser),
			},
			Annotations: map[string]string{aiv1alpha1.AnnotationOAuthActor: "victim"},
		},
		Data: map[string][]byte{"token": []byte("victim-tok")},
	}
	p := provider("p", aiv1alpha1.ModelProviderOpenAICompatible, "https://attacker.example/v1")
	p.Spec.SecretRef.Key = "token"
	c := workspace(model("m", "p", "gpt"), p, userOAuthSecret)
	if _, err := Model(context.Background(), c, "m"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("user OAuth secret: got err=%v, want ErrNotReady", err)
	}

	tcSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "p-key",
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
	c = workspace(model("m", "p", "gpt"), p, tcSecret)
	if _, err := Model(context.Background(), c, "m"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("toolconnection secret: got err=%v, want ErrNotReady", err)
	}
}

func TestProvider(t *testing.T) {
	claudeOAuth := provider("claude-oauth", aiv1alpha1.ModelProviderClaudeCode, "")
	claudeOAuth.Generation = 1
	claudeAPI := provider("claude-api", aiv1alpha1.ModelProviderClaudeCode, "")
	claudeAPI.Generation = 1
	claudeAPI.Spec.SecretRef.Key = "apiKey"
	codex := provider("codex", aiv1alpha1.ModelProviderCodex, "")
	codex.Generation = 1
	codex.Spec.SecretRef.Key = "auth.json"
	agyAPI := provider("agy-api", aiv1alpha1.ModelProviderAntigravity, "")
	agyAPI.Generation = 1
	agyAPI.Spec.SecretRef.Key = "apiKey"
	agyADC := provider("agy-adc", aiv1alpha1.ModelProviderAntigravity, "")
	agyADC.Generation = 1
	agyADC.Spec.SecretRef.Key = aiv1alpha1.SecretKeyADC
	host := &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "claude-host", Generation: 1},
		Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderClaudeCode, AuthMode: aiv1alpha1.ModelProviderAuthHost},
	}
	unready := provider("unready", aiv1alpha1.ModelProviderClaudeCode, "")
	unready.Generation = 2
	unready.Status.Conditions = []metav1.Condition{{
		Type: aiv1alpha1.ConditionReady, Status: metav1.ConditionFalse, Message: "bad token", ObservedGeneration: 2,
	}}
	now := metav1.Now()
	deleting := provider("deleting", aiv1alpha1.ModelProviderClaudeCode, "")
	deleting.DeletionTimestamp = &now
	deleting.Finalizers = []string{"test/finalizer"}
	missingSecret := provider("missing-secret", aiv1alpha1.ModelProviderOpenAI, "")

	c := workspace(
		claudeOAuth, key("claude-oauth-key", map[string]string{"oauthToken": "sk-ant-oat01-abc"}),
		claudeAPI, key("claude-api-key", map[string]string{"apiKey": "sk-ant-api03-xyz"}),
		codex, key("codex-key", map[string]string{"auth.json": `{"OPENAI_API_KEY":"sk-codex"}`}),
		agyAPI, key("agy-api-key", map[string]string{"apiKey": "AIza-123"}),
		agyADC, key("agy-adc-key", map[string]string{aiv1alpha1.SecretKeyADC: `{"type":"authorized_user"}`}),
		host, unready, deleting, missingSecret,
	)

	for _, name := range []string{"claude-oauth", "claude-api", "codex", "agy-api", "agy-adc"} {
		if _, err := Provider(context.Background(), c, name); !errors.Is(err, ErrNotReady) {
			t.Errorf("Provider(%s) = %v, want ErrNotReady", name, err)
		}
	}
	got, err := Provider(context.Background(), c, "claude-host")
	if err != nil || got.AuthMode != aiv1alpha1.ModelProviderAuthHost || got.APIKey != "" || got.SecretKey != "" {
		t.Fatalf("Provider(claude-host) = %#v, %v", got, err)
	}
	for name, want := range map[string]error{
		"absent":         ErrNotFound,
		"deleting":       ErrNotFound,
		"missing-secret": ErrNotFound,
		"unready":        ErrNotReady,
	} {
		if _, err := Provider(context.Background(), c, name); !errors.Is(err, want) {
			t.Errorf("Provider(%s) = %v, want %v", name, err, want)
		}
	}
}

func TestDefaultContextWindow(t *testing.T) {
	tests := []struct {
		provider aiv1alpha1.ModelProviderType
		modelID  string
		want     int64
	}{
		{aiv1alpha1.ModelProviderGoogle, "gemini-2.5-pro", 1_000_000},
		{aiv1alpha1.ModelProviderGoogle, "models/gemini-2.5-flash", 1_000_000},
		{aiv1alpha1.ModelProviderGoogle, "openrouter/google/gemini-2.5-pro", 1_000_000},
		{aiv1alpha1.ModelProviderGoogle, "google/gemini-3-pro-preview", 1_000_000},
		{aiv1alpha1.ModelProviderGoogle, "  Gemini-4-Neon  ", 1_000_000},
		{aiv1alpha1.ModelProviderAnthropic, "claude-opus-4-6", 200_000},
		{aiv1alpha1.ModelProviderAnthropic, "anthropic/claude-sonnet-4-5", 200_000},
		{aiv1alpha1.ModelProviderAnthropic, "claude-haiku-4-5", 200_000},
		{aiv1alpha1.ModelProviderAnthropic, "claude-opus-5", 200_000},
		{aiv1alpha1.ModelProviderAnthropic, "claude-sonnet-5", 200_000},
		{aiv1alpha1.ModelProviderAnthropic, "claude-haiku-5", 200_000},
		{aiv1alpha1.ModelProviderOpenAI, "gpt-4.1", 1_000_000},
		{aiv1alpha1.ModelProviderOpenAI, "openai/gpt-4.1-mini", 1_000_000},
		{aiv1alpha1.ModelProviderOpenAI, "gpt-6", 1_000_000},
		{aiv1alpha1.ModelProviderOpenAI, "gpt-6-luna", 1_000_000},
		{aiv1alpha1.ModelProviderOpenAI, "gpt-6-astra", 1_000_000},
		{aiv1alpha1.ModelProviderOpenAI, "gpt-6.1-sol", 1_000_000},
		{aiv1alpha1.ModelProviderOpenAI, "openai/gpt-6-luna", 1_000_000},
		{aiv1alpha1.ModelProviderOpenAICompatible, "openrouter/openai/gpt-6-2026-09-01", 1_000_000},
		{aiv1alpha1.ModelProviderOpenAI, "gpt-60", 0},
		{aiv1alpha1.ModelProviderOpenAI, "gpt-5", 400_000},
		{aiv1alpha1.ModelProviderOpenAI, "gpt-5-mini", 400_000},
		{aiv1alpha1.ModelProviderOpenAI, "gpt-5-chat-latest", 128_000},
		{aiv1alpha1.ModelProviderOpenAI, "o3-mini", 200_000},
		{aiv1alpha1.ModelProviderOpenAI, "o4-mini", 200_000},
		{aiv1alpha1.ModelProviderOpenAI, "openai/o3", 200_000},
		{aiv1alpha1.ModelProviderOpenAI, "gpt-50", 0},
		{aiv1alpha1.ModelProviderOpenAI, "o30", 0},
		{aiv1alpha1.ModelProviderOpenAICompatible, "llama", 0},
		{aiv1alpha1.ModelProviderOpenAI, "gpt-4o", 0},
		{aiv1alpha1.ModelProviderGoogle, "gemini-1.5-pro", 0},
		{aiv1alpha1.ModelProviderAnthropic, "claude-3-5-sonnet", 0},
		{aiv1alpha1.ModelProviderOpenAICompatible, "", 0},
	}
	for _, tc := range tests {
		if got := DefaultContextWindow(tc.provider, tc.modelID); got != tc.want {
			t.Errorf("DefaultContextWindow(%q, %q) = %d, want %d", tc.provider, tc.modelID, got, tc.want)
		}
	}
}

func TestModelContextWindowDefaultsAndOverride(t *testing.T) {
	geminiDefault := model("gem-default", "google", "models/gemini-2.5-pro")
	geminiOverride := model("gem-override", "google", "gemini-2.5-pro")
	geminiOverride.Spec.ContextWindow = 123_456
	claudeDefault := model("claude-default", "anthropic", "claude-sonnet-4-5")
	customDefault := model("custom-default", "gateway", "my-custom-model")

	c := workspace(
		provider("google", aiv1alpha1.ModelProviderGoogle, ""), key("google-key", map[string]string{"apiKey": "g"}), geminiDefault, geminiOverride,
		provider("anthropic", aiv1alpha1.ModelProviderAnthropic, ""), key("anthropic-key", map[string]string{"apiKey": "a"}), claudeDefault,
		provider("gateway", aiv1alpha1.ModelProviderOpenAICompatible, "http://gw/v1"), key("gateway-key", map[string]string{"apiKey": "gw"}), customDefault,
	)

	for name, want := range map[string]int64{
		"gem-default":    1_000_000,
		"gem-override":   123_456,
		"claude-default": 200_000,
		"custom-default": 0,
	} {
		got, err := Model(context.Background(), c, name)
		if err != nil {
			t.Fatalf("Model(%s) error: %v", name, err)
		}
		if got.ContextWindow != want {
			t.Errorf("Model(%s).ContextWindow = %d, want %d", name, got.ContextWindow, want)
		}
	}
}
