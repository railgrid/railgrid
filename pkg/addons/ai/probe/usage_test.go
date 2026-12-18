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
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

// usageJSON is a usage answer the way the verb sends it, with the time it
// was asked left out.
func usageJSON(t *testing.T, u Usage) string {
	t.Helper()
	if u.ObservedTime.IsZero() || time.Since(u.ObservedTime) > time.Minute {
		t.Errorf("observedTime = %v, want now", u.ObservedTime)
	}
	raw, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	delete(fields, "observedTime")
	raw, _ = json.Marshal(fields)
	return string(raw)
}

const usageKey = "sk-usage-secret"

// A Switchboard is any openai-compatible endpoint that answers GET
// {baseURL}/usage with its usage; an endpoint that does not is a provider
// that does not report it, and one that fails is one that could not be asked.
func TestAskUsageSwitchboard(t *testing.T) {
	const unsupported = `{"message":"This provider does not report usage.","source":"","supported":false,"windows":[]}`
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
		// says is what a failure's message must say.
		says string
	}{
		{
			name: "fixed window",
			body: `{"object":"usage","unit":"quota_tokens","limit":1000000,"used":380000,"remaining":620000,
				"window":{"type":"Fixed","period_seconds":86400,"start_time":"2026-12-18T00:00:00Z","reset_time":"2026-12-19T00:00:00Z"},
				"expires_at":"2027-01-01T00:00:00+02:00"}`,
			want: `{"expiresAt":"2026-12-31T22:00:00Z","message":"","source":"switchboard","supported":true,"windows":[` +
				`{"limit":1000000,"name":"allowance","periodSeconds":86400,"remaining":620000,"renewal":"fixed","resetTime":"2026-12-19T00:00:00Z","unit":"tokens","used":380000}]}`,
		},
		{
			name: "token bucket refilling",
			body: `{"object":"usage","unit":"quota_tokens","limit":500,"used":100,"remaining":400,"window":{"type":"TokenBucket","period_seconds":3600,"reset_time":"2026-12-18T10:12:00Z"}}`,
			want: `{"message":"","source":"switchboard","supported":true,"windows":[` +
				`{"limit":500,"name":"allowance","periodSeconds":3600,"remaining":400,"renewal":"continuous","resetTime":"2026-12-18T10:12:00Z","unit":"tokens","used":100}]}`,
		},
		{
			name: "token bucket full",
			body: `{"object":"usage","unit":"quota_tokens","limit":500,"used":0,"remaining":500,"window":{"type":"TokenBucket","period_seconds":3600}}`,
			want: `{"message":"","source":"switchboard","supported":true,"windows":[` +
				`{"limit":500,"name":"allowance","periodSeconds":3600,"remaining":500,"renewal":"continuous","unit":"tokens","used":0}]}`,
		},
		{
			name: "no window",
			body: `{"object":"usage","unit":"quota_tokens","limit":500,"used":120,"remaining":380}`,
			want: `{"message":"","source":"switchboard","supported":true,"windows":[{"limit":500,"name":"allowance","remaining":380,"renewal":"none","unit":"tokens","used":120}]}`,
		},
		{
			name: "what it does not say is left out",
			body: `{"object":"usage","used":120,"limit":null,"window":{"type":"Sliding","period_seconds":60,"reset_time":"soon"},"expires_at":"never"}`,
			want: `{"message":"","source":"switchboard","supported":true,"windows":[{"name":"allowance","renewal":"none","unit":"tokens","used":120}]}`,
		},
		{name: "no such path", status: http.StatusNotFound, body: `{"error":"no route"}`, want: unsupported},
		{name: "method not allowed", status: http.StatusMethodNotAllowed, want: unsupported},
		{name: "something else at the path", body: `{"object":"list","data":[]}`, want: unsupported},
		{name: "a page at the path", body: `<html>welcome</html>`, want: unsupported},
		{name: "a gateway that refuses paths it does not have", status: http.StatusForbidden, body: `{"error":"no"}`, want: unsupported},
		{name: "key refused", status: http.StatusUnauthorized, body: `{"error":"bad key"}`, want: unsupported},
		{name: "bad request", status: http.StatusBadRequest, want: unsupported},
		{name: "a redirect", status: http.StatusFound, want: unsupported},
		{name: "allowance spent", status: http.StatusPaymentRequired, body: `bad key ` + usageKey + ` leaked-body`, says: "/v1/usage answered 402 Payment Required"},
		{name: "rate limited", status: http.StatusTooManyRequests, body: `leaked-body`, says: "/v1/usage answered 429 Too Many Requests"},
		{name: "server error", status: http.StatusInternalServerError, body: `leaked-body`, says: "/v1/usage answered 500 Internal Server Error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/usage" || r.Header.Get("Authorization") != "Bearer "+usageKey {
					t.Errorf("asked %s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			got := AskUsage(context.Background(), NewHTTPClient(true), spec(aiv1alpha1.ModelProviderOpenAICompatible, server.URL+"/v1/"), usageKey)
			if tc.says != "" {
				if !got.Supported || got.Source != "" || len(got.Windows) != 0 || got.Windows == nil ||
					!strings.HasPrefix(got.Message, "The provider could not be asked for its usage: GET "+server.URL) || !strings.HasSuffix(got.Message, tc.says) {
					t.Fatalf("AskUsage = %+v, want a provider that could not be asked, saying %q", got, tc.says)
				}
				if strings.Contains(got.Message, usageKey) || strings.Contains(got.Message, "leaked-body") {
					t.Fatalf("the message carries the key or the provider's body: %q", got.Message)
				}
				return
			}
			if answer := usageJSON(t, got); answer != tc.want {
				t.Fatalf("AskUsage =\n%s\nwant\n%s", answer, tc.want)
			}
		})
	}
}

// openRouterClient is a client whose every connection lands on server,
// whatever host was asked for: OpenRouter is told by its host name.
func openRouterClient(server *httptest.Server) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}}
}

// OpenRouter says what a key has used of its credits at GET {baseURL}/key,
// and is never asked for a Switchboard's usage.
func TestAskUsageOpenRouter(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
		says   string
	}{
		{
			name: "no limit",
			body: `{"data":{"label":"sk-or-...","usage":12.5,"limit":null,"limit_remaining":null,"limit_reset":null,"is_free_tier":false}}`,
			want: `{"message":"","source":"openrouter","supported":true,"windows":[{"name":"credits","renewal":"none","unit":"usd","used":12.5}]}`,
		},
		{
			name: "a limit that does not reset",
			body: `{"data":{"usage":12.5,"limit":50,"limit_remaining":37.5,"limit_reset":null}}`,
			want: `{"message":"","source":"openrouter","supported":true,"windows":[{"limit":50,"name":"credits","remaining":37.5,"renewal":"none","unit":"usd","used":12.5}]}`,
		},
		{
			name: "a monthly limit counts the month, not the key's life",
			body: `{"data":{"usage":412.5,"limit":50,"limit_remaining":40,"limit_reset":"monthly"}}`,
			want: `{"message":"","source":"openrouter","supported":true,"windows":[{"limit":50,"name":"credits","periodSeconds":2592000,"remaining":40,"renewal":"fixed","unit":"usd","used":10}]}`,
		},
		{
			name: "a daily limit without what is left",
			body: `{"data":{"usage":3,"limit":5,"limit_reset":"Daily"}}`,
			want: `{"message":"","source":"openrouter","supported":true,"windows":[{"limit":5,"name":"credits","periodSeconds":86400,"remaining":2,"renewal":"fixed","unit":"usd","used":3}]}`,
		},
		{
			name: "a weekly limit, a reset it does not know, an expiry",
			body: `{"data":{"usage":"lots","limit":5,"limit_remaining":1,"limit_reset":"weekly","expires_at":"2027-03-01T00:00:00Z"}}`,
			want: `{"expiresAt":"2027-03-01T00:00:00Z","message":"","source":"openrouter","supported":true,"windows":[{"limit":5,"name":"credits","periodSeconds":604800,"remaining":1,"renewal":"fixed","unit":"usd","used":4}]}`,
		},
		{
			name: "a reset given as a time",
			body: `{"data":{"usage":1,"limit":5,"limit_remaining":4,"limit_reset":"2026-12-25T00:00:00Z"}}`,
			want: `{"message":"","source":"openrouter","supported":true,"windows":[{"limit":5,"name":"credits","remaining":4,"renewal":"fixed","resetTime":"2026-12-25T00:00:00Z","unit":"usd","used":1}]}`,
		},
		{name: "not the key's answer", body: `{"data":{"label":"x"}}`, says: "/api/v1/key answered with something that is not its usage"},
		{name: "not JSON", body: `<html>leaked-body</html>`, says: "/api/v1/key answered with something that is not its usage"},
		{name: "key refused", status: http.StatusUnauthorized, body: `{"error":{"message":"leaked-body ` + usageKey + `"}}`, says: "/api/v1/key answered 401 Unauthorized; check the key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/key" || r.Header.Get("Authorization") != "Bearer "+usageKey {
					t.Errorf("asked %s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			got := AskUsage(context.Background(), openRouterClient(server), spec(aiv1alpha1.ModelProviderOpenAICompatible, "http://OpenRouter.ai/api/v1"), usageKey)
			if tc.says != "" {
				want := "The provider could not be asked for its usage: GET http://OpenRouter.ai" + tc.says
				if !got.Supported || got.Source != UsageSourceOpenRouter || len(got.Windows) != 0 || got.Windows == nil || got.Message != want {
					t.Fatalf("AskUsage = %+v, want OpenRouter that could not be asked, saying %q", got, want)
				}
				return
			}
			if answer := usageJSON(t, got); answer != tc.want {
				t.Fatalf("AskUsage =\n%s\nwant\n%s", answer, tc.want)
			}
		})
	}
}

// Only an openai-compatible endpoint can be asked: the others are not
// called at all.
func TestAskUsageUnsupportedTypes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a provider that does not report usage was asked (%s)", r.URL.Path)
	}))
	defer server.Close()

	for _, s := range []aiv1alpha1.ModelProviderSpec{
		spec(aiv1alpha1.ModelProviderOpenAI, server.URL+"/v1"),
		spec(aiv1alpha1.ModelProviderAnthropic, server.URL+"/v1"),
		spec(aiv1alpha1.ModelProviderGoogle, server.URL),
		spec(aiv1alpha1.ModelProviderClaudeCode, ""),
		spec(aiv1alpha1.ModelProviderCodex, ""),
		spec(aiv1alpha1.ModelProviderAntigravity, ""),
		{Type: aiv1alpha1.ModelProviderAntigravity, AuthMode: aiv1alpha1.ModelProviderAuthHost},
	} {
		got := AskUsage(context.Background(), NewHTTPClient(true), s, usageKey)
		if got.Supported || got.Source != "" || got.Message != UsageUnsupported || got.Windows == nil || len(got.Windows) != 0 {
			t.Errorf("%s: AskUsage = %+v, want unsupported", s.Type, got)
		}
	}
}

// The key goes where the provider is and nowhere else: not to a redirect's
// target, and not into the platform's own network.
func TestAskUsageGuardsTheKey(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the credential reached the redirect target (%s)", r.Header.Get("Authorization"))
	}))
	defer elsewhere.Close()
	redirecting := httptest.NewServer(http.RedirectHandler(elsewhere.URL+"/usage", http.StatusFound))
	defer redirecting.Close()
	got := AskUsage(context.Background(), NewHTTPClient(true), spec(aiv1alpha1.ModelProviderOpenAICompatible, redirecting.URL+"/v1"), usageKey)
	if got.Supported || len(got.Windows) != 0 || got.Message != UsageUnsupported {
		t.Fatalf("a redirect: %+v, want it not taken, and the provider one that does not report usage", got)
	}

	private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a loopback provider was called (%s)", r.URL.Path)
	}))
	defer private.Close()
	got = AskUsage(context.Background(), NewHTTPClient(false), spec(aiv1alpha1.ModelProviderOpenAICompatible, private.URL+"/v1"), usageKey)
	if !got.Supported || !strings.Contains(got.Message, "refusing non-public address 127.0.0.1") || strings.Contains(got.Message, usageKey) {
		t.Fatalf("a loopback provider: %+v, want it refused, naming the address and not the key", got)
	}
}
