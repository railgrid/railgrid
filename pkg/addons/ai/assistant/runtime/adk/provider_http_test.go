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
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// responsesTextStream is a Responses stream that answers "OK", with the
// dataless frames a provider may send between events: a keep-alive
// comment, a stray blank line, an event name alone.
const responsesTextStream = ": keep-alive\n\n" +
	"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"status\":\"in_progress\",\"output\":[]}}\n\n" +
	"\n" +
	": keep-alive\r\n\r\n" +
	"event: keepalive\n\n" +
	"data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\",\"status\":\"in_progress\",\"content\":[]}}\n\n" +
	"data: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"OK\"}\n\n" +
	": keep-alive\n\n" +
	"data: {\"type\":\"response.completed\",\"response\":" + responsesFixtureText + "}\n\n"

func gpt6Sol(baseURL string) resolve.Settings {
	return resolve.Settings{
		Model: "m0", Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses,
		BaseURL: baseURL + "/v1", ModelID: "gpt-6-sol", APIKey: "test-key",
	}
}

// TestResponsesStreamSkipsDatalessFrames is the live failure of a gpt-6-sol
// turn: openai-go dispatched a keep-alive frame as an empty event and failed
// the stream with "failed to read stream: unexpected end of JSON input".
func TestResponsesStreamSkipsDatalessFrames(t *testing.T) {
	m := responsesFixture(t, func(w http.ResponseWriter, r *http.Request) {
		_ = responsesRequest(t, r)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, responsesTextStream)
	})
	stream, err := m.Stream(context.Background(), []*schema.Message{schema.UserMessage("say hi")})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var chunks []*schema.Message
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("stream: %v", err)
		}
		chunks = append(chunks, chunk)
	}
	out, err := schema.ConcatMessages(chunks)
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != "OK" || out.ResponseMeta == nil || out.ResponseMeta.FinishReason != "stop" {
		t.Fatalf("answer %#v", out)
	}
}

func TestSSEFramesKeepsDataFramesByteForByte(t *testing.T) {
	const kept = ": inside a frame\r\nevent: x\r\ndata: {\"a\":1}\r\n\r\ndata: 2\n\n"
	// Fed a byte at a time, so every boundary splits a read.
	source := ": ping\n\n\n" + kept + "\n: trailing\nevent: y\n\ndata: last"
	got, err := io.ReadAll(newSSEFrames(io.NopCloser(&oneByte{strings.NewReader(source)})))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != kept+"data: last" {
		t.Fatalf("frames %q, want %q", got, kept+"data: last")
	}
}

type oneByte struct{ r io.Reader }

func (o *oneByte) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return o.r.Read(p[:1])
}

// TestProviderHTTPErrorsAreReadable: whatever transport a Model is called
// through, an answer its SDK cannot read reaches the turn as the provider's
// status and words, redacted.
func TestProviderHTTPErrorsAreReadable(t *testing.T) {
	type answer struct {
		status      int
		contentType string
		body        string
	}
	for _, tc := range []struct {
		name               string
		answer             answer
		want               string
		retry, overflowing bool
	}{
		{name: "OpenAI error envelope", answer: answer{400, "application/json", `{"error":{"message":"Unsupported parameter: 'temperature'","type":"invalid_request_error","code":"unsupported_parameter"}}`},
			want: "the provider answered HTTP 400: Unsupported parameter: 'temperature' (unsupported_parameter)"},
		{name: "key echoed back", answer: answer{401, "application/json", `{"error":{"message":"Incorrect API key provided: sk-proj-abcdef123456","code":"invalid_api_key"}}`},
			want: "the provider answered HTTP 401: Incorrect API key provided: [REDACTED] (invalid_api_key)"},
		{name: "no error key", answer: answer{403, "application/json", `{"detail":"project not allowed"}`},
			want: "the provider answered HTTP 403: project not allowed"},
		{name: "empty body", answer: answer{404, "", ""}, want: "the provider answered HTTP 404: Not Found"},
		{name: "gateway page", answer: answer{502, "text/html", "<html>\n<body>Bad gateway</body>\n</html>"},
			want: "the provider answered HTTP 502: <html> <body>Bad gateway</body> </html>", retry: true},
		{name: "rate limit", answer: answer{429, "application/json", `{"error":{"message":"slow down","code":"rate_limit_exceeded"}}`},
			want: "the provider answered HTTP 429: slow down (rate_limit_exceeded)", retry: true},
		{name: "context overflow", answer: answer{400, "application/json", `{"error":{"message":"input too large","code":"context_length_exceeded"}}`},
			want: "the provider answered HTTP 400: input too large (context_length_exceeded)", overflowing: true},
		{name: "JSON to a stream", answer: answer{200, "application/json", `{"error":"streaming is not enabled for this key"}`},
			want: "the provider answered HTTP 200 with application/json instead of an event stream: streaming is not enabled for this key"},
	} {
		for _, wire := range []aiv1alpha1.ModelWire{aiv1alpha1.ModelWireResponses, aiv1alpha1.ModelWireChat} {
			t.Run(tc.name+"/"+string(wire), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if tc.answer.contentType != "" {
						w.Header().Set("Content-Type", tc.answer.contentType)
					}
					w.WriteHeader(tc.answer.status)
					_, _ = io.WriteString(w, tc.answer.body)
				}))
				defer server.Close()
				s := gpt6Sol(server.URL)
				s.Wire = wire
				m, err := NewChatModel(context.Background(), s)
				if err != nil {
					t.Fatal(err)
				}
				err = streamErr(m)
				var provider *ProviderHTTPError
				if !errors.As(err, &provider) || provider.Error() != tc.want {
					t.Fatalf("error %v, want %q", err, tc.want)
				}
				if strings.Contains(err.Error(), "sk-proj") || strings.Contains(err.Error(), "test-key") {
					t.Fatalf("a credential reached the error: %v", err)
				}
				if Retryable(err) != tc.retry || IsContextOverflow(err) != tc.overflowing {
					t.Errorf("retry %v overflow %v: %v", Retryable(err), IsContextOverflow(err), err)
				}
			})
		}
	}
}

func streamErr(m einomodel.BaseChatModel) error {
	stream, err := m.Stream(context.Background(), []*schema.Message{schema.UserMessage("say hi")})
	if err != nil {
		return err
	}
	defer stream.Close()
	for {
		if _, err := stream.Recv(); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// TestTurnAgainstAProvider runs whole turns through the default model
// factory: one whose stream carries keep-alives completes, one the provider
// refuses fails with the provider's words, not eino's wrapping.
func TestTurnAgainstAProvider(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		final   string
		err     string
	}{
		{name: "keep-alives", handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, responsesTextStream)
		}, final: "OK"},
		{name: "refused", handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key provided: sk-abc123","code":"invalid_api_key"}}`)
		}, err: "the provider answered HTTP 401: Incorrect API key provided: [REDACTED] (invalid_api_key)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			in := runtime.Input{
				System:   []string{"you help"},
				Messages: []runtime.Message{{Role: runtime.RoleUser, Content: "say hi"}},
				Models:   []resolve.Settings{gpt6Sol(server.URL)},
			}
			out, err := New(Options{Backoff: time.Millisecond, MaxRetries: -1}).Start(context.Background(), turn, in, &sink{})
			if tc.err != "" {
				if err == nil || err.Error() != tc.err || out.Status != runtime.StatusFailed {
					t.Fatalf("outcome %+v: %v, want %q", out, err, tc.err)
				}
				return
			}
			if err != nil || out.Status != runtime.StatusCompleted || out.Final != tc.final {
				t.Fatalf("outcome %+v: %v", out, err)
			}
		})
	}
}

// TestProviderHTTPErrorSaysWhenToRetry: a refusal for a spent allowance
// keeps the time the provider's headers gave, and its text ends with it.
func TestProviderHTTPErrorSaysWhenToRetry(t *testing.T) {
	response := func(status int, header map[string]string, body string) *http.Response {
		r := &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
		for name, value := range header {
			r.Header.Set(name, value)
		}
		return r
	}
	before := time.Now()
	got := readProviderError(response(http.StatusTooManyRequests, map[string]string{"X-Ratelimit-Reset-Tokens": "13h59m12s", "X-Ratelimit-Remaining-Tokens": "0"},
		`{"error":{"message":"quota exhausted","code":"insufficient_quota"}}`))
	if wait := got.RetryAt.Sub(before); wait < 13*time.Hour+59*time.Minute || wait > 14*time.Hour {
		t.Fatalf("RetryAt is %v away, want the allowance's reset", wait)
	}
	if want := "the provider answered HTTP 429: quota exhausted (insufficient_quota); retry after " + got.RetryAt.Format(time.RFC3339); got.Error() != want {
		t.Fatalf("error %q, want %q", got.Error(), want)
	}
	if !Retryable(got) {
		t.Fatal("a 429 is no longer retryable")
	}

	reset := time.Now().Add(90 * time.Second).UTC().Truncate(time.Second)
	got = readProviderError(response(http.StatusTooManyRequests, map[string]string{
		"anthropic-ratelimit-tokens-remaining": "0", "anthropic-ratelimit-tokens-reset": reset.Format(time.RFC3339),
	}, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`))
	if !got.RetryAt.Equal(reset) || !strings.HasSuffix(got.Error(), "; retry after "+reset.Format(time.RFC3339)) {
		t.Fatalf("Anthropic's reset: %v, %q", got.RetryAt, got.Error())
	}

	got = readProviderError(response(http.StatusTooManyRequests, map[string]string{"X-Ratelimit-Reset-Tokens": "23h58m0s", "Retry-After": "3"}, `{"error":{"message":"slow down"}}`))
	if wait := time.Until(got.RetryAt); wait <= 0 || wait > 4*time.Second {
		t.Fatalf("RetryAt is %v away, want the provider's Retry-After", wait)
	}

	got = readProviderError(response(http.StatusBadRequest, map[string]string{"X-Ratelimit-Reset-Tokens": "6m0s"}, `{"error":{"message":"bad request"}}`))
	if !got.RetryAt.IsZero() || got.Error() != "the provider answered HTTP 400: bad request" {
		t.Fatalf("a refusal that is not about the allowance: %v, %q", got.RetryAt, got.Error())
	}
}
