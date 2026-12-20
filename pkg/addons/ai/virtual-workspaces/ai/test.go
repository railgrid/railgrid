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

// The test verb: try a provider's credential and list the models it reaches,
// before the provider is saved or after.
//
//	POST .../modelproviders/{name}/test  {"input": {}}
//	    the saved provider {name}, with its Secret, read as the add-on
//	POST .../modelproviders/{name}/test  {"input": {"type": ..., "baseURL": ..., "secretKey": ..., "apiKey": ...}}
//	    a draft: these settings and this key; {name} need not exist yet
//
// It answers {"result": {"models": [...], "message": ...}} or {"error": ...},
// and writes nothing: the provider's status is its reconciler's. A draft's
// key is used for the one listing and kept nowhere.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/probe"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const (
	// testTimeout bounds one test: the reads and the listing.
	testTimeout = 30 * time.Second
	// maxTestInput bounds the body; a Codex login file is the largest
	// credential.
	maxTestInput = 64 << 10
)

// Prober lists the models a provider serves with a credential.
type Prober func(ctx context.Context, spec aiv1alpha1.ModelProviderSpec, credential string) ([]string, error)

// TestInput is the verb's input. Empty tests the saved provider; with APIKey
// it tests the draft the other fields describe.
type TestInput struct {
	Type      aiv1alpha1.ModelProviderType     `json:"type,omitempty"`
	AuthMode  aiv1alpha1.ModelProviderAuthMode `json:"authMode,omitempty"`
	BaseURL   string                           `json:"baseURL,omitempty"`
	SecretKey string                           `json:"secretKey,omitempty"`
	APIKey    string                           `json:"apiKey,omitempty"`
}

// TestResult is what a test that worked answers.
type TestResult struct {
	// Models are the ids the provider listed, sorted.
	Models []string `json:"models"`
	// Message says what was tried.
	Message string `json:"message"`
}

// verbError is a verb's failure, as the caller sees it.
type verbError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

type resourceRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Resource   string `json:"resource"`
	Name       string `json:"name"`
}

// envelope is the body of every answer to the verb.
type envelope struct {
	RequestID   string          `json:"requestID"`
	Addon       string          `json:"addon"`
	Verb        string          `json:"verb"`
	ResourceRef resourceRef     `json:"resourceRef"`
	Result      json.RawMessage `json:"result,omitempty"`
	Error       *verbError      `json:"error,omitempty"`
}

var statusFor = map[string]int{
	"invalid_input":     http.StatusBadRequest,
	"forbidden":         http.StatusForbidden,
	"not_found":         http.StatusNotFound,
	"secret_unresolved": http.StatusUnprocessableEntity,
	"secret_incomplete": http.StatusUnprocessableEntity,
	"oauth_failed":      http.StatusBadGateway,
	"probe_failed":      http.StatusBadGateway,
	"unavailable":       http.StatusServiceUnavailable,
}

// serveVerb answers one call of a verb on the object of kind req names, in
// the envelope every verb answers in. run reads the verb's input and does its
// work, bounded by testTimeout; what it returns is the result, or the error
// with the status its code maps to.
func (s *Server) serveVerb(w http.ResponseWriter, r *http.Request, req virtualworkspace.Request, kind string, run func(ctx context.Context) (any, *verbError)) {
	id := strings.TrimSpace(r.Header.Get("X-Request-ID"))
	if id == "" || len(id) > 160 {
		id = rand.Text()
	}
	env := envelope{RequestID: id, Addon: aiv1alpha1.Owner, Verb: req.Verb, ResourceRef: resourceRef{
		APIVersion: aiv1alpha1.SchemeGroupVersion.String(), Kind: kind, Resource: req.Resource, Name: req.Name,
	}}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Request-ID", id)
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		env.Error = &verbError{Code: "method_not_allowed", Message: "a verb is a POST"}
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(env)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), testTimeout)
	defer cancel()
	result, verr := run(ctx)
	if verr != nil {
		env.Error = verr
		code := statusFor[verr.Code]
		if code == 0 {
			code = http.StatusBadRequest
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(env)
		return
	}
	env.Result, _ = json.Marshal(result)
	_ = json.NewEncoder(w).Encode(env)
}

func (s *Server) serveTest(w http.ResponseWriter, r *http.Request, req virtualworkspace.Request) {
	s.serveVerb(w, r, req, "ModelProvider", func(ctx context.Context) (any, *verbError) {
		input, err := readInput(w, r)
		if err != nil {
			return nil, &verbError{Code: "invalid_input", Message: err.Error()}
		}
		result, verr := s.test(ctx, r, req, input)
		if verr != nil {
			return nil, verr
		}
		return result, nil
	})
}

// readInput reads exactly {"input": TestInput}: an unknown member is a
// caller's mistake and is refused, not ignored.
func readInput(w http.ResponseWriter, r *http.Request) (TestInput, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTestInput))
	if err != nil {
		return TestInput{}, errors.New("the body could not be read, or is too large")
	}
	var body struct {
		Input *TestInput `json:"input"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return TestInput{}, errors.New(`the body must be {"input": {...}} with only type, authMode, baseURL, secretKey and apiKey`)
	}
	if body.Input == nil {
		return TestInput{}, nil
	}
	return *body.Input, nil
}

func (s *Server) test(ctx context.Context, r *http.Request, req virtualworkspace.Request, in TestInput) (*TestResult, *verbError) {
	var (
		spec       aiv1alpha1.ModelProviderSpec
		credential string
		what       string
	)
	switch in.AuthMode {
	case "", aiv1alpha1.ModelProviderAuthSecret:
	case aiv1alpha1.ModelProviderAuthHost:
		if !in.Type.Harness() {
			return nil, &verbError{Code: "invalid_input", Message: `authMode "host" is only supported for harness providers (claude-code, codex, antigravity)`}
		}
		if in.APIKey != "" || in.SecretKey != "" || strings.TrimSpace(in.BaseURL) != "" {
			return nil, &verbError{Code: "invalid_input", Message: `authMode "host" takes no baseURL, secretKey, or apiKey`}
		}
		models := []string{}
		if in.Type == aiv1alpha1.ModelProviderClaudeCode {
			if got, err := probe.Models(ctx, nil, aiv1alpha1.ModelProviderSpec{Type: in.Type, AuthMode: aiv1alpha1.ModelProviderAuthHost}, ""); err == nil && got != nil {
				models = got
			}
		}
		return &TestResult{
			Models:  models,
			Message: fmt.Sprintf("uses host-managed %s login on the target edge; verify host auth status on the edge", in.Type),
		}, nil
	default:
		return nil, &verbError{Code: "invalid_input", Message: `authMode must be "secret" or "host"`}
	}
	if in.APIKey != "" {
		var verr *verbError
		if spec, credential, verr = draft(in); verr != nil {
			return nil, verr
		}
		what = "the key entered"
	} else {
		if in != (TestInput{}) {
			return nil, &verbError{Code: "invalid_input", Message: "a draft needs apiKey; to test the saved provider send no input"}
		}
		var verr *verbError
		if spec, credential, verr = s.saved(ctx, r, req); verr != nil {
			return nil, verr
		}
		if spec.HostAuth() {
			models := []string{}
			if spec.Type == aiv1alpha1.ModelProviderClaudeCode {
				if got, err := probe.Models(ctx, nil, spec, ""); err == nil && got != nil {
					models = got
				}
			}
			return &TestResult{
				Models:  models,
				Message: fmt.Sprintf("uses host-managed %s login on the target edge; verify host auth status on the edge", spec.Type),
			}, nil
		}
		what = fmt.Sprintf("the key in secret %q", spec.SecretRef.Name)
	}
	list := s.opts.Probe
	if list == nil {
		client := probe.NewHTTPClient(s.opts.AllowPrivateEndpoints)
		list = func(ctx context.Context, spec aiv1alpha1.ModelProviderSpec, credential string) ([]string, error) {
			return probe.Models(ctx, client, spec, credential)
		}
	}
	models, err := list(ctx, spec, credential)
	if err != nil {
		return nil, &verbError{Code: "probe_failed", Message: err.Error(), Retryable: true}
	}
	if models == nil {
		models = []string{}
	}
	message := fmt.Sprintf("%s: the provider listed %d model(s)", what, len(models))
	if spec.Type.Harness() {
		message = fmt.Sprintf("%s is a %s credential of the right shape; a coding harness cannot be asked which models it serves", what, spec.Type)
	}
	return &TestResult{Models: models, Message: message}, nil
}

// draft is the provider the input describes, checked the way the API checks
// a saved one, and its credential.
func draft(in TestInput) (aiv1alpha1.ModelProviderSpec, string, *verbError) {
	invalid := func(format string, args ...any) (aiv1alpha1.ModelProviderSpec, string, *verbError) {
		return aiv1alpha1.ModelProviderSpec{}, "", &verbError{Code: "invalid_input", Message: fmt.Sprintf(format, args...)}
	}
	spec := aiv1alpha1.ModelProviderSpec{Type: in.Type, AuthMode: in.AuthMode, BaseURL: strings.TrimSpace(in.BaseURL), SecretRef: &aiv1alpha1.SecretKeyRef{Name: "draft", Key: in.SecretKey}}
	switch spec.Type {
	case aiv1alpha1.ModelProviderOpenAICompatible:
		if spec.BaseURL == "" {
			return invalid("an openai-compatible provider needs baseURL")
		}
	case aiv1alpha1.ModelProviderOpenAI, aiv1alpha1.ModelProviderAnthropic, aiv1alpha1.ModelProviderGoogle:
	case aiv1alpha1.ModelProviderClaudeCode, aiv1alpha1.ModelProviderCodex, aiv1alpha1.ModelProviderAntigravity:
		if spec.BaseURL != "" {
			return invalid("a coding-harness credential has no baseURL")
		}
	default:
		return invalid("type %q is not a provider type", in.Type)
	}
	if spec.BaseURL != "" && !strings.HasPrefix(spec.BaseURL, "http://") && !strings.HasPrefix(spec.BaseURL, "https://") {
		return invalid("baseURL must be an http(s) URL")
	}
	switch {
	case spec.Type == aiv1alpha1.ModelProviderClaudeCode && in.SecretKey != "" && in.SecretKey != aiv1alpha1.SecretKeyOAuthToken && in.SecretKey != aiv1alpha1.SecretKeyAPIKey:
		return invalid("a claude-code credential is an oauthToken or an apiKey")
	case spec.Type == aiv1alpha1.ModelProviderCodex && in.SecretKey != "" && in.SecretKey != aiv1alpha1.SecretKeyCodexAuth:
		return invalid("a codex credential is an auth.json")
	case spec.Type == aiv1alpha1.ModelProviderAntigravity && in.SecretKey != "" && in.SecretKey != aiv1alpha1.SecretKeyAPIKey && in.SecretKey != aiv1alpha1.SecretKeyADC:
		return invalid("an antigravity credential is an apiKey or an adc.json")
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "draft"}, Data: map[string][]byte{spec.SecretKey(): []byte(in.APIKey)}}
	credential, err := probe.Credential(spec, secret)
	if err != nil {
		return invalid("the key entered is not a %s credential: %s", spec.Type, err.Error())
	}
	return spec, credential, nil
}

// saved is the provider req names and its credential, read as the add-on.
func (s *Server) saved(ctx context.Context, r *http.Request, req virtualworkspace.Request) (aiv1alpha1.ModelProviderSpec, string, *verbError) {
	none := aiv1alpha1.ModelProviderSpec{}
	if s.opts.Workspaces == nil {
		return none, "", &verbError{Code: "unavailable", Message: "the add-on cannot reach the workspace", Retryable: true}
	}
	client, err := s.opts.Workspaces.For(ctx, req.Cluster)
	if err != nil {
		return none, "", &verbError{Code: "unavailable", Message: "the add-on cannot reach the workspace", Retryable: true}
	}
	object, err := client.Resource(aiv1alpha1.SchemeGroupVersion.WithResource(ModelProvidersResource)).Get(ctx, req.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return none, "", &verbError{Code: "not_found", Message: fmt.Sprintf("model provider %q is not there; to test one before saving it, send its settings and apiKey", req.Name)}
	}
	if err != nil {
		return none, "", &verbError{Code: "unavailable", Message: "the model provider could not be read", Retryable: true}
	}
	var provider aiv1alpha1.ModelProvider
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &provider); err != nil {
		return none, "", &verbError{Code: "unavailable", Message: "the model provider could not be read"}
	}
	if provider.Spec.HostAuth() {
		return provider.Spec, "", nil
	}
	if provider.Spec.SecretRef == nil || provider.Spec.SecretRef.Name == "" {
		return none, "", &verbError{Code: "secret_unresolved", Message: "provider has no secretRef"}
	}
	raw, err := client.Resource(corev1.SchemeGroupVersion.WithResource("secrets")).Namespace(aiv1alpha1.SecretNamespace).
		Get(ctx, provider.Spec.SecretRef.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return none, "", &verbError{Code: "secret_unresolved", Message: fmt.Sprintf(
			"secret %q is not there, or does not carry the label %s=%s", provider.Spec.SecretRef.Name, aiv1alpha1.OwnerLabel, aiv1alpha1.Owner)}
	}
	if err != nil {
		return none, "", &verbError{Code: "unavailable", Message: "the provider's secret could not be read", Retryable: true}
	}
	var secret corev1.Secret
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw.Object, &secret); err != nil {
		return none, "", &verbError{Code: "unavailable", Message: "the provider's secret could not be read"}
	}
	if secret.Labels[aiv1alpha1.OwnerLabel] != aiv1alpha1.Owner {
		return none, "", &verbError{Code: "secret_unresolved", Message: fmt.Sprintf(
			"secret %q is not there, or does not carry the label %s=%s", provider.Spec.SecretRef.Name, aiv1alpha1.OwnerLabel, aiv1alpha1.Owner)}
	}
	if err := aiv1alpha1.SecretAllowedForModelProvider(&secret, provider.Name, provider.UID); err != nil {
		return none, "", &verbError{Code: "forbidden", Message: err.Error()}
	}
	if len(secret.OwnerReferences) == 0 {
		if verr := s.authorizeUnlabeledSecretAccess(ctx, r, req, &secret, "get"); verr != nil {
			return none, "", verr
		}
	}
	credential, err := probe.Credential(provider.Spec, &secret)
	if err != nil {
		return none, "", &verbError{Code: "secret_unresolved", Message: err.Error()}
	}
	return provider.Spec, credential, nil
}
