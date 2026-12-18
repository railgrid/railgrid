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

// How much of a credential's allowance is left, and when it comes back: asked
// of the provider when somebody opens the page, kept nowhere. Two kinds of
// provider can say:
//
//   - a Switchboard, which is any openai-compatible endpoint that serves
//     GET {baseURL}/usage. It is found by asking: an endpoint that answers
//     the path with something else, a redirect, or a refusal other than a
//     spent allowance (402) or a rate limit (429), is not one. Gateways
//     answer a path they do not have with 400, 401, 403 or 404 alike, and a
//     Switchboard whose key is wrong already fails the provider's own probe.
//   - OpenRouter, an openai-compatible endpoint at openrouter.ai, which
//     serves GET {baseURL}/key.
//
// Every other provider does not report usage, and the answer says so.

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

// The sources of a usage answer.
const (
	UsageSourceSwitchboard = "switchboard"
	UsageSourceOpenRouter  = "openrouter"
)

// How a window's allowance comes back.
const (
	// UsageRenewalNone: it does not.
	UsageRenewalNone = "none"
	// UsageRenewalFixed: all at once, when the window ends.
	UsageRenewalFixed = "fixed"
	// UsageRenewalContinuous: steadily, until it is full again.
	UsageRenewalContinuous = "continuous"
)

// UsageUnsupported is what a provider that cannot be asked answers with.
const UsageUnsupported = "This provider does not report usage."

// openRouterHost is where OpenRouter's API lives.
const openRouterHost = "openrouter.ai"

// Usage is what a provider says about a credential's allowance, in the one
// shape the portal reads whatever the provider.
type Usage struct {
	// Supported is false for a provider that does not report usage.
	Supported bool `json:"supported"`
	// Source is who answered: switchboard or openrouter. Empty when the
	// provider does not report usage, or failed before it could be told
	// which it is.
	Source string `json:"source"`
	// Message says why there are no windows: the provider does not report
	// usage, or could not be asked. Never the key, never the provider's body.
	Message string `json:"message"`
	// ObservedTime is when the provider was asked.
	ObservedTime time.Time `json:"observedTime"`
	// Windows are the allowances the credential has.
	Windows []UsageWindow `json:"windows"`
	// ExpiresAt is when the credential stops working, when it does.
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

// UsageWindow is one allowance.
type UsageWindow struct {
	// Name is allowance (a Switchboard's) or credits (OpenRouter's).
	Name string `json:"name"`
	// Unit is tokens or usd.
	Unit string `json:"unit"`
	// Limit, Used and Remaining are unset when the provider did not say.
	Limit     *float64 `json:"limit,omitempty"`
	Used      *float64 `json:"used,omitempty"`
	Remaining *float64 `json:"remaining,omitempty"`
	// Renewal is none, fixed or continuous.
	Renewal string `json:"renewal"`
	// PeriodSeconds is the window's length (fixed) or how long an empty
	// allowance takes to fill (continuous).
	PeriodSeconds *int64 `json:"periodSeconds,omitempty"`
	// ResetTime is when the window ends (fixed) or the allowance is full
	// again (continuous).
	ResetTime *time.Time `json:"resetTime,omitempty"`
}

// errNotUsage is an answer that is not the one a source of usage gives.
var errNotUsage = errors.New("not a usage answer")

// AskUsage asks the provider how much of credential's allowance is left. It
// always answers: a provider that does not report usage says so, and one
// that should but could not be asked carries why in Message, in words that
// name the address and the status and nothing the provider said.
func AskUsage(ctx context.Context, client *http.Client, spec aiv1alpha1.ModelProviderSpec, credential string) Usage {
	out := Usage{ObservedTime: time.Now().UTC().Truncate(time.Second), Windows: []UsageWindow{}}
	endpoint := spec.Endpoint()
	if spec.Type != aiv1alpha1.ModelProviderOpenAICompatible || spec.HostAuth() || endpoint == "" {
		out.Message = UsageUnsupported
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	headers := map[string]string{"Authorization": "Bearer " + credential}

	if isOpenRouter(endpoint) {
		out.Supported, out.Source = true, UsageSourceOpenRouter
		where, raw, err := fetch(ctx, client, endpoint, "key", nil, headers)
		if err == nil {
			err = openRouterUsage(raw, &out)
		}
		if err != nil {
			out.Message = usageFailure(err, where)
		}
		return out
	}

	where, raw, err := fetch(ctx, client, endpoint, "usage", nil, headers)
	if err == nil {
		err = switchboardUsage(raw, &out)
	}
	var status *statusError
	switch {
	case err == nil:
		out.Supported, out.Source = true, UsageSourceSwitchboard
	case errors.Is(err, errNotUsage), errors.As(err, &status) && notSwitchboard(status.status):
		// Not a Switchboard: an endpoint without the path, or with something
		// else at it.
		out.Message = UsageUnsupported
	case status != nil:
		// Whether this is a Switchboard was not learned; that it could not be
		// asked is what there is to say. The status alone: what to check is
		// the model listing's advice, not this path's.
		out.Supported = true
		out.Message = "The provider could not be asked for its usage: " + status.where + " answered " + status.text
	default:
		out.Supported = true
		out.Message = usageFailure(err, where)
	}
	return out
}

// notSwitchboard reports a status a Switchboard does not answer its usage
// path with: a redirect, or a refusal that is not about the allowance.
func notSwitchboard(status int) bool {
	if status == http.StatusPaymentRequired || status == http.StatusTooManyRequests {
		return false
	}
	return status == http.StatusNotImplemented || (status >= 300 && status < 500)
}

// usageFailure is the sentence for a provider that could not be asked.
func usageFailure(err error, where string) string {
	if errors.Is(err, errNotUsage) {
		return "The provider could not be asked for its usage: " + where + " answered with something that is not its usage"
	}
	return "The provider could not be asked for its usage: " + err.Error()
}

func isOpenRouter(endpoint string) bool {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == openRouterHost || strings.HasSuffix(host, "."+openRouterHost)
}

// switchboardUsage reads a Switchboard's GET /v1/usage:
//
//	{"object":"usage","unit":"quota_tokens","limit":N,"used":N,"remaining":N,
//	 "window":{"type":"Fixed"|"TokenBucket","period_seconds":N,"start_time":T,"reset_time":T},
//	 "expires_at":T}
//
// window and expires_at are optional; a token bucket has no start_time, and
// no reset_time while it is full.
func switchboardUsage(raw []byte, out *Usage) error {
	var answer struct {
		Object    string   `json:"object"`
		Unit      string   `json:"unit"`
		Limit     *float64 `json:"limit"`
		Used      *float64 `json:"used"`
		Remaining *float64 `json:"remaining"`
		Window    *struct {
			Type          string   `json:"type"`
			PeriodSeconds *float64 `json:"period_seconds"`
			ResetTime     string   `json:"reset_time"`
		} `json:"window"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || answer.Object != "usage" {
		return errNotUsage
	}
	window := UsageWindow{
		Name: "allowance", Unit: "tokens", Renewal: UsageRenewalNone,
		Limit: amount(answer.Limit), Used: amount(answer.Used), Remaining: amount(answer.Remaining),
	}
	if strings.EqualFold(answer.Unit, "usd") {
		window.Unit = "usd"
	}
	if w := answer.Window; w != nil {
		switch strings.ToLower(w.Type) {
		case "fixed":
			window.Renewal = UsageRenewalFixed
		case "tokenbucket":
			window.Renewal = UsageRenewalContinuous
		}
		if window.Renewal != UsageRenewalNone {
			window.PeriodSeconds = seconds(w.PeriodSeconds)
			window.ResetTime = instant(w.ResetTime)
		}
	}
	out.Windows = []UsageWindow{window}
	out.ExpiresAt = instant(answer.ExpiresAt)
	return nil
}

// openRouterUsage reads OpenRouter's GET /api/v1/key:
//
//	{"data":{"usage":N,"limit":N|null,"limit_remaining":N|null,"limit_reset":S|null, ...}}
//
// in USD credits. A key with no limit says only what it has used. Every
// member is read for what it is and skipped when it is something else: the
// shape is OpenRouter's to change.
func openRouterUsage(raw []byte, out *Usage) error {
	var answer struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || answer.Data == nil {
		return errNotUsage
	}
	number := func(key string) *float64 {
		var v *float64
		if json.Unmarshal(answer.Data[key], &v) != nil {
			return nil
		}
		return amount(v)
	}
	text := func(key string) string {
		var v string
		_ = json.Unmarshal(answer.Data[key], &v)
		return strings.TrimSpace(v)
	}
	window := UsageWindow{Name: "credits", Unit: "usd", Renewal: UsageRenewalNone, Used: number("usage"), Limit: number("limit")}
	if window.Used == nil && window.Limit == nil {
		return errNotUsage
	}
	if window.Limit != nil {
		window.Remaining = number("limit_remaining")
		if window.Remaining == nil && window.Used != nil {
			left := math.Max(*window.Limit-*window.Used, 0)
			window.Remaining = &left
		}
		reset := text("limit_reset")
		switch strings.ToLower(reset) {
		case "daily":
			window.Renewal, window.PeriodSeconds = UsageRenewalFixed, period(24*60*60)
		case "weekly":
			window.Renewal, window.PeriodSeconds = UsageRenewalFixed, period(7*24*60*60)
		case "monthly":
			// A calendar month, said as thirty days.
			window.Renewal, window.PeriodSeconds = UsageRenewalFixed, period(30*24*60*60)
		default:
			if at := instant(reset); at != nil {
				window.Renewal, window.ResetTime = UsageRenewalFixed, at
			}
		}
		// "usage" counts since the key was made; in a window that resets,
		// what was used of it is what is missing from the limit.
		if window.Renewal == UsageRenewalFixed && window.Remaining != nil {
			used := math.Max(*window.Limit-*window.Remaining, 0)
			window.Used = &used
		}
	}
	out.Windows = []UsageWindow{window}
	out.ExpiresAt = instant(text("expires_at"))
	return nil
}

// amount is a quantity a provider gave, when it is one.
func amount(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 {
		return nil
	}
	return v
}

func seconds(v *float64) *int64 {
	if v == nil || math.IsNaN(*v) || *v < 1 || *v > math.MaxInt32 {
		return nil
	}
	out := int64(*v)
	return &out
}

func period(v int64) *int64 { return &v }

// instant is an RFC 3339 time a provider gave, when it is one.
func instant(v string) *time.Time {
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(v))
	if err != nil || at.IsZero() {
		return nil
	}
	at = at.UTC()
	return &at
}
