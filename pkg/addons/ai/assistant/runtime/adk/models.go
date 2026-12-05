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

package adk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"cloud.google.com/go/auth/credentials"
	geminimodel "github.com/cloudwego/eino-ext/components/model/gemini"
	openaimodel "github.com/cloudwego/eino-ext/components/model/openai"
	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"google.golang.org/genai"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// Transport is the adapter a model is called through.
type Transport string

const (
	TransportChat      Transport = "chat-completions"
	TransportResponses Transport = "responses"
	TransportGemini    Transport = "gemini"
)

// TransportOf is how a Model is called: Gemini natively for a google
// provider, the Responses API where the Model's wire says so, and Chat
// Completions otherwise, which every other supported provider serves.
func TransportOf(s resolve.Settings) Transport {
	switch {
	case s.Type == aiv1alpha1.ModelProviderGoogle:
		return TransportGemini
	case s.Wire == aiv1alpha1.ModelWireResponses:
		return TransportResponses
	}
	return TransportChat
}

// NewChatModel is the eino chat model of a resolved Model.
func NewChatModel(ctx context.Context, s resolve.Settings) (einomodel.BaseChatModel, error) {
	if s.Type.Harness() {
		return nil, fmt.Errorf("model %q is a %s credential, which is run by a harness and not called", s.Model, s.Type)
	}
	if strings.TrimSpace(s.APIKey) == "" {
		return nil, fmt.Errorf("model %q has no credential", s.Model)
	}
	switch TransportOf(s) {
	case TransportGemini:
		return newGeminiModel(ctx, s)
	case TransportResponses:
		return newResponsesModel(ctx, s)
	}
	return newChatCompletionsModel(ctx, s)
}

func newChatCompletionsModel(ctx context.Context, s resolve.Settings) (einomodel.BaseChatModel, error) {
	if s.BaseURL == "" {
		return nil, fmt.Errorf("model %q has no base URL", s.Model)
	}
	config := &openaimodel.ChatModelConfig{
		APIKey:          strings.TrimSpace(s.APIKey),
		BaseURL:         strings.TrimRight(strings.TrimSpace(s.BaseURL), "/"),
		Model:           strings.TrimSpace(s.ModelID),
		HTTPClient:      &http.Client{Transport: &providerTransport{base: http.DefaultTransport}},
		ReasoningEffort: openaimodel.ReasoningEffortLevel(reasoningEffort(s)),
	}
	// GPT-5/GPT-6 and the o-series reasoning models reject any temperature
	// other than the fixed default of 1, so only request a custom temperature
	// when the model supports it.
	if supportsTemperature(s.ModelID) {
		temperature := float32(0.2)
		config.Temperature = &temperature
	}
	m, err := openaimodel.NewChatModel(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create eino OpenAI chat model: %w", err)
	}
	return &payloadModel{BaseChatModel: m}, nil
}

// reasoningEffort is the Model's effort, or the one Chat Completions needs
// for function calling on the models that accept only "none" there.
func reasoningEffort(s resolve.Settings) string {
	if s.ReasoningEffort != "" {
		return s.ReasoningEffort
	}
	if TransportOf(s) != TransportChat {
		return ""
	}
	m := bareModel(s.ModelID)
	// OpenAI's GPT-6 Luna and Sol support function calling on Chat
	// Completions only with reasoning_effort=none, dated snapshots included.
	if m == "gpt-5.6-luna" || strings.HasPrefix(m, "gpt-6-luna") || strings.HasPrefix(m, "gpt-6-sol") {
		return "none"
	}
	return ""
}

// bareModel is a model id without a provider prefix such as "openai/".
func bareModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	return m
}

// supportsTemperature reports whether a model accepts a custom sampling
// temperature. OpenAI's GPT-5/GPT-6 families and the o-series reasoning
// models fix temperature, top_p and the penalties, and refuse a request
// that sets them.
func supportsTemperature(model string) bool {
	m := bareModel(model)
	if m == "" {
		return true
	}
	for _, prefix := range []string{"gpt-5", "gpt5", "gpt-6", "gpt6", "o1", "o3", "o4"} {
		if strings.HasPrefix(m, prefix) {
			return false
		}
	}
	return true
}

// maxTokensOption caps a response the way the model's transport takes it:
// Chat Completions reasoning models refuse max_tokens and take
// max_completion_tokens; Responses maps the common option to
// max_output_tokens.
func maxTokensOption(s resolve.Settings, n int) einomodel.Option {
	if TransportOf(s) == TransportChat && !supportsTemperature(s.ModelID) {
		return openaimodel.WithMaxCompletionTokens(n)
	}
	return einomodel.WithMaxTokens(n)
}

// payloadModel repairs the serialized chat completion request before it
// leaves the process. The OpenAI wire encoder tags content with omitempty, so
// a message without text (an assistant message that only carries tool calls,
// most often) is sent with no content field at all. OpenAI accepts that;
// several OpenAI-compatible providers read the missing key as null and
// refuse the request with "expected a string, got null".
type payloadModel struct {
	einomodel.BaseChatModel
}

func (m *payloadModel) Generate(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.Message, error) {
	return m.BaseChatModel.Generate(ctx, input, payloadOptions(opts)...)
}

func (m *payloadModel) Stream(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	return m.BaseChatModel.Stream(ctx, input, payloadOptions(opts)...)
}

func payloadOptions(opts []einomodel.Option) []einomodel.Option {
	out := append(make([]einomodel.Option, 0, len(opts)+1), opts...)
	return append(out, openaimodel.WithRequestPayloadModifier(backfillContent))
}

// backfillContent gives every message an explicit string content. The body
// is rewritten only when a message lacks the field or carries null;
// anything unparseable is forwarded untouched, so a malformed body still
// meets the provider's own error.
func backfillContent(_ context.Context, _ []*schema.Message, raw []byte) ([]byte, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return raw, nil
	}
	rawMessages, ok := payload["messages"]
	if !ok {
		return raw, nil
	}
	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(rawMessages, &messages); err != nil {
		return raw, nil
	}
	changed := false
	for _, message := range messages {
		content, ok := message["content"]
		if ok && !bytes.Equal(bytes.TrimSpace(content), []byte("null")) {
			continue
		}
		message["content"] = json.RawMessage(`""`)
		changed = true
	}
	if !changed {
		return raw, nil
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		return raw, nil
	}
	payload["messages"] = encoded
	out, err := json.Marshal(payload)
	if err != nil {
		return raw, nil
	}
	return out, nil
}

const (
	googleCloudScope           = "https://www.googleapis.com/auth/cloud-platform"
	defaultGoogleCloudLocation = "global"
)

func newGeminiModel(ctx context.Context, s resolve.Settings) (einomodel.BaseChatModel, error) {
	config, err := geminiClientConfig(s)
	if err != nil {
		return nil, err
	}
	client, err := genai.NewClient(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create Google GenAI client: %w", err)
	}
	temperature := float32(0.2)
	m, err := geminimodel.NewChatModel(ctx, &geminimodel.Config{
		Client:      client,
		Model:       strings.TrimSpace(s.ModelID),
		Temperature: &temperature,
	})
	if err != nil {
		return nil, fmt.Errorf("create eino Gemini chat model: %w", err)
	}
	return m, nil
}

// serviceAccount is the part of a Google service-account key the client
// needs to know before it hands the key to the auth library.
type serviceAccount struct {
	Type        string `json:"type"`
	ProjectID   string `json:"project_id"`
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
}

// geminiClientConfig calls the Gemini API with an API key, or Vertex AI
// with a service-account JSON key, in the project the key names.
func geminiClientConfig(s resolve.Settings) (*genai.ClientConfig, error) {
	key := strings.TrimSpace(s.APIKey)
	httpOptions := genai.HTTPOptions{}
	if base := geminiNativeBaseURL(s.BaseURL); base != "" {
		httpOptions.BaseURL = base
	}
	if !strings.HasPrefix(key, "{") {
		return &genai.ClientConfig{APIKey: key, Backend: genai.BackendGeminiAPI, HTTPOptions: httpOptions}, nil
	}
	var account serviceAccount
	if err := json.Unmarshal([]byte(key), &account); err != nil {
		return nil, errors.New("the Google credential is neither an API key nor service-account JSON")
	}
	if account.ProjectID == "" || account.ClientEmail == "" || account.PrivateKey == "" {
		return nil, errors.New("the Google service-account credential needs project_id, client_email and private_key")
	}
	creds, err := credentials.DetectDefault(&credentials.DetectOptions{
		Scopes:          []string{googleCloudScope},
		CredentialsJSON: []byte(key),
	})
	if err != nil {
		return nil, fmt.Errorf("loading the Google service-account credential: %w", err)
	}
	return &genai.ClientConfig{
		Backend:     genai.BackendVertexAI,
		Project:     account.ProjectID,
		Location:    googleCloudLocation(s.BaseURL),
		Credentials: creds,
		HTTPOptions: httpOptions,
	}, nil
}

// geminiNativeBaseURL is the API root the genai client takes: the host
// alone for Google's own endpoints, which the client completes itself.
func geminiNativeBaseURL(baseURL string) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return ""
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return baseURL
	}
	host := strings.ToLower(u.Host)
	if host == "generativelanguage.googleapis.com" || strings.HasSuffix(host, ".generativelanguage.googleapis.com") ||
		strings.Contains(host, "aiplatform.googleapis.com") {
		return u.Scheme + "://" + u.Host
	}
	return baseURL
}

// googleCloudLocation is the Vertex AI location a base URL names, in its
// path (.../locations/<l>/...) or its host (<l>-aiplatform.googleapis.com).
func googleCloudLocation(baseURL string) string {
	if u, err := url.Parse(strings.TrimSpace(baseURL)); err == nil && baseURL != "" {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		for i, part := range parts {
			if part == "locations" && i+1 < len(parts) && strings.TrimSpace(parts[i+1]) != "" {
				return strings.TrimSpace(parts[i+1])
			}
		}
		if location, ok := strings.CutSuffix(strings.ToLower(u.Host), "-aiplatform.googleapis.com"); ok && location != "" {
			return location
		}
	}
	return defaultGoogleCloudLocation
}
