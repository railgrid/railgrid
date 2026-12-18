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

// Package probe answers the two questions about a ModelProvider: does its
// Secret hold a credential of the right shape (Credential), and which models
// does the provider serve with it (Models). The reconciler and the test verb
// both ask, and must get the same answer. The usage verb asks a third: how
// much of the credential's allowance is left (AskUsage).
//
// A credential is never logged, never put in an error, and an error never
// carries what the provider answered: a provider may echo the request, and
// these errors end up in a status anyone who can list the object reads.
package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/netguard"
)

// MaxModels bounds the models recorded for one provider: an aggregator serves
// thousands, and an API object is not the place to mirror all of them.
const MaxModels = 500

const (
	// timeout bounds one model listing, every page of it.
	timeout = 10 * time.Second
	// maxResponseBytes bounds one page of a listing.
	maxResponseBytes = 2 << 20
	// maxPages bounds a paginated listing (Anthropic's).
	maxPages = 10
)

// claudeCodeAliases are the model ids Claude Code accepts as shorthand: what a
// claude-code provider serves, as far as anyone can say without asking the
// harness, which runs elsewhere.
var claudeCodeAliases = []string{"haiku", "opus", "sonnet"}

// ErrAllowanceSpent is wrapped by a listing the provider refused with 402
// Payment Required: the key is valid, but its allowance or credit is used up.
// That is not a broken provider, and the caller says so differently.
var ErrAllowanceSpent = errors.New("the credential's allowance or credit is used up")

// EnvAllowPrivateEndpoints names the add-on's opt-in to providers at loopback
// and private addresses ("true"): a model server on the same machine or
// network, as in development and e2e. Without it such a base URL is refused
// when dialed, because a workspace user writes it and the add-on dials it from
// inside the platform's network. Link-local is refused either way.
const EnvAllowPrivateEndpoints = "RAILGRID_AI_ALLOW_PRIVATE_ENDPOINTS"

// AllowPrivateEndpointsFromEnv reads EnvAllowPrivateEndpoints.
func AllowPrivateEndpointsFromEnv() bool {
	allow, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv(EnvAllowPrivateEndpoints)))
	return allow
}

// NewHTTPClient is the client a listing goes out with. It dials public
// addresses only, or private and loopback ones too when allowPrivate
// (netguard), and follows no redirect: a credential must not travel to an
// address its provider did not name.
func NewHTTPClient(allowPrivate bool) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			// No proxy: the guard checks the address dialed, which must be
			// the provider's own.
			DialContext:         netguard.Dialer(timeout, allowPrivate).DialContext,
			TLSHandshakeTimeout: timeout,
			ForceAttemptHTTP2:   true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Credential reads the credential spec names out of secret, the Secret
// spec.secretRef names. The error says what is wrong with the Secret, in
// words a person can act on; it never quotes the value.
func Credential(spec aiv1alpha1.ModelProviderSpec, secret *corev1.Secret) (string, error) {
	if spec.HostAuth() {
		return "", nil
	}
	if secret == nil {
		return "", errors.New("secret is required")
	}
	key := spec.SecretKey()
	value := strings.TrimSpace(string(secret.Data[key]))
	if value == "" {
		return "", fmt.Errorf("secret %q has no %q entry", secret.Name, key)
	}
	if spec.Type == aiv1alpha1.ModelProviderCodex {
		// A truncated or half-pasted login file would otherwise fail on the
		// edge, minutes later and a machine away from whoever pasted it.
		var session map[string]json.RawMessage
		if err := json.Unmarshal([]byte(value), &session); err != nil || session == nil {
			return "", fmt.Errorf("secret %q entry %q is not a JSON object; it must be Codex's auth.json as it is", secret.Name, key)
		}
	}
	if spec.Type == aiv1alpha1.ModelProviderAntigravity && key == aiv1alpha1.SecretKeyADC {
		var adc map[string]json.RawMessage
		if err := json.Unmarshal([]byte(value), &adc); err != nil || adc == nil {
			return "", fmt.Errorf("secret %q entry %q is not a JSON object; it must be Google Cloud ADC JSON", secret.Name, key)
		}
		var adcType string
		if rawType, ok := adc["type"]; !ok || json.Unmarshal(rawType, &adcType) != nil || strings.TrimSpace(adcType) == "" {
			return "", fmt.Errorf("secret %q entry %q must be Google Cloud ADC JSON with a non-empty \"type\" field", secret.Name, key)
		}
	}
	return value, nil
}

// Models asks the provider which models it serves with credential, and
// returns their ids, sorted, at most MaxModels. A coding-harness credential is
// not asked: claude-code serves its aliases, codex and antigravity nothing anyone can list.
func Models(ctx context.Context, client *http.Client, spec aiv1alpha1.ModelProviderSpec, credential string) ([]string, error) {
	switch spec.Type {
	case aiv1alpha1.ModelProviderClaudeCode:
		return slices.Clone(claudeCodeAliases), nil
	case aiv1alpha1.ModelProviderCodex, aiv1alpha1.ModelProviderAntigravity:
		return nil, nil
	}
	endpoint := spec.Endpoint()
	if endpoint == "" {
		return nil, errors.New("the provider has no base URL")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var (
		ids []string
		err error
	)
	switch spec.Type {
	case aiv1alpha1.ModelProviderAnthropic:
		ids, err = anthropicModels(ctx, client, endpoint, credential)
	case aiv1alpha1.ModelProviderGoogle:
		ids, err = googleModels(ctx, client, endpoint, credential)
	case aiv1alpha1.ModelProviderOpenAI, aiv1alpha1.ModelProviderOpenAICompatible:
		ids, err = openAIModels(ctx, client, endpoint, credential)
	default:
		return nil, fmt.Errorf("provider type %q is not one the add-on knows", spec.Type)
	}
	if err != nil {
		return nil, err
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > MaxModels {
		ids = ids[:MaxModels]
	}
	return ids, nil
}

// openAIModels is GET {endpoint}/models, OpenAI's listing, which every
// openai-compatible server serves too.
func openAIModels(ctx context.Context, client *http.Client, endpoint, credential string) ([]string, error) {
	var page struct {
		Data *[]struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := get(ctx, client, endpoint, "models", nil, map[string]string{"Authorization": "Bearer " + credential}, &page); err != nil {
		return nil, err
	}
	if page.Data == nil {
		return nil, errors.New("the model listing has no data")
	}
	var ids []string
	for _, model := range *page.Data {
		if id := strings.TrimSpace(model.ID); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// anthropicModels is Anthropic's Models API, page by page.
func anthropicModels(ctx context.Context, client *http.Client, endpoint, credential string) ([]string, error) {
	headers := map[string]string{"x-api-key": credential, "anthropic-version": "2023-06-01"}
	var ids []string
	after := ""
	for range maxPages {
		query := url.Values{"limit": {"1000"}}
		if after != "" {
			query.Set("after_id", after)
		}
		var page struct {
			Data *[]struct {
				ID string `json:"id"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if err := get(ctx, client, endpoint, "models", query, headers, &page); err != nil {
			return nil, err
		}
		if page.Data == nil {
			return nil, errors.New("the model listing has no data")
		}
		for _, model := range *page.Data {
			if id := strings.TrimSpace(model.ID); id != "" {
				ids = append(ids, id)
			}
		}
		if !page.HasMore {
			return ids, nil
		}
		if page.LastID == "" || page.LastID == after {
			return nil, errors.New("the model listing returned an invalid page cursor")
		}
		after = page.LastID
	}
	return nil, fmt.Errorf("the model listing did not end within %d pages", maxPages)
}

// googleModels is the Gemini API's model listing. A tuned model is listed by
// the model it is based on, which is the id it is called with.
func googleModels(ctx context.Context, client *http.Client, endpoint, credential string) ([]string, error) {
	var page struct {
		Models *[]struct {
			Name        string `json:"name"`
			BaseModelID string `json:"baseModelId"`
		} `json:"models"`
	}
	query := url.Values{"pageSize": {"1000"}}
	if err := get(ctx, client, endpoint, "v1beta/models", query, map[string]string{"x-goog-api-key": credential}, &page); err != nil {
		return nil, err
	}
	if page.Models == nil {
		return nil, errors.New("the model listing has no models")
	}
	var ids []string
	for _, model := range *page.Models {
		id := strings.TrimSpace(model.BaseModelID)
		if id == "" {
			id = strings.TrimPrefix(strings.TrimSpace(model.Name), "models/")
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// get is one GET of endpoint/suffix, decoded into out. Its error names the
// address and the status, never the body.
func get(ctx context.Context, client *http.Client, endpoint, suffix string, query url.Values, headers map[string]string, out any) error {
	where, raw, err := fetch(ctx, client, endpoint, suffix, query, headers)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s answered with something that is not the model listing", where)
	}
	return nil
}

// statusError is a provider's answer with a status other than 200: the
// address and the status, never the body.
type statusError struct {
	where  string
	status int
	text   string
}

func (e *statusError) Error() string {
	switch e.status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Sprintf("%s answered %s; check the key", e.where, e.text)
	case http.StatusNotFound:
		return fmt.Sprintf("%s answered %s; check the base URL", e.where, e.text)
	case http.StatusPaymentRequired:
		return fmt.Sprintf("%s answered %s: %s", e.where, e.text, ErrAllowanceSpent)
	}
	return fmt.Sprintf("%s answered %s", e.where, e.text)
}

func (e *statusError) Unwrap() error {
	if e.status == http.StatusPaymentRequired {
		return ErrAllowanceSpent
	}
	return nil
}

// fetch is one GET of endpoint/suffix: the body of a 200, bounded, and how
// to name the request in an error. Its error names the address and the
// status, never the body.
func fetch(ctx context.Context, client *http.Client, endpoint, suffix string, query url.Values, headers map[string]string) (where string, raw []byte, err error) {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", nil, fmt.Errorf("base URL %q is not an absolute http(s) URL", endpoint)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/" + suffix
	u.RawPath, u.RawQuery, u.Fragment = "", query.Encode(), ""
	where = "GET " + u.Scheme + "://" + u.Host + u.Path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return where, nil, fmt.Errorf("%s: %w", where, err)
	}
	req.Header.Set("Accept", "application/json")
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		// The URL in a transport error is the one above, which carries no
		// credential: every credential travels in a header.
		return where, nil, fmt.Errorf("%s: %w", where, errors.Unwrap(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return where, nil, &statusError{where: where, status: resp.StatusCode, text: resp.Status}
	}
	raw, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return where, nil, fmt.Errorf("%s: reading the answer: %w", where, err)
	}
	if len(raw) > maxResponseBytes {
		return where, nil, fmt.Errorf("%s answered with more than %d bytes", where, maxResponseBytes)
	}
	return where, raw, nil
}
