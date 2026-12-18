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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
)

// ProviderHTTPError is a model provider's answer that is not the one the
// call asked for: an HTTP error status, or a success that is not the event
// stream a streaming call needs. The SDKs read either as a protocol failure
// of their own ("unexpected end of JSON input", a 401 with nothing after it);
// this keeps what the provider said, redacted and bounded.
type ProviderHTTPError struct {
	// Status is the HTTP status the provider answered.
	Status int
	// ContentType is set when a streaming call was answered with something
	// other than an event stream.
	ContentType string
	// Code is the provider's error code or type, when it gave one.
	Code string
	// Message is the provider's error message, or a redacted excerpt of its
	// body when it gave none.
	Message string
	// RetryAt is when the provider said the request may be tried again
	// (model.RetryAt). Zero when it did not say. The error's text ends with
	// it (model.RetryAfterPhrase).
	RetryAt time.Time
}

func (e *ProviderHTTPError) Error() string {
	message := e.Message
	if message == "" {
		message = http.StatusText(e.Status)
	}
	if e.Code != "" {
		message += " (" + e.Code + ")"
	}
	message = llm.WithRetryAfter(message, e.RetryAt)
	if e.Status < 300 {
		contentType := e.ContentType
		if contentType == "" {
			contentType = "no content type"
		}
		return fmt.Sprintf("the provider answered HTTP %d with %s instead of an event stream: %s", e.Status, contentType, message)
	}
	return fmt.Sprintf("the provider answered HTTP %d: %s", e.Status, message)
}

// providerErrorBodyLimit bounds how much of an error body is read, and
// providerErrorExcerpt how much of one without a message is shown.
const (
	providerErrorBodyLimit = 64 << 10
	providerErrorExcerpt   = 512
)

// streamRequestKey marks a request whose answer must be an event stream,
// for the SDKs that do not say so in an Accept header.
type streamRequestKey struct{}

// providerTransport turns an answer the SDK cannot read into a
// ProviderHTTPError: any HTTP error status, and a non-stream success to a
// streaming request.
type providerTransport struct {
	base http.RoundTripper
}

func (t *providerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	switch {
	case response.StatusCode >= 400:
	case response.StatusCode >= 200 && response.StatusCode < 300 && wantsStream(request) && !isEventStream(response):
	default:
		return response, nil
	}
	defer func() { _ = response.Body.Close() }()
	return nil, readProviderError(response)
}

func wantsStream(request *http.Request) bool {
	if v, _ := request.Context().Value(streamRequestKey{}).(bool); v {
		return true
	}
	return strings.Contains(request.Header.Get("Accept"), "text/event-stream")
}

func isEventStream(response *http.Response) bool {
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	return err == nil && mediaType == "text/event-stream"
}

func readProviderError(response *http.Response) *ProviderHTTPError {
	out := &ProviderHTTPError{Status: response.StatusCode}
	if response.StatusCode < 300 {
		out.ContentType = response.Header.Get("Content-Type")
	}
	var body []byte
	if response.Body != nil {
		body, _ = io.ReadAll(io.LimitReader(response.Body, providerErrorBodyLimit))
	}
	out.Code, out.Message = providerErrorMessage(body)
	if out.Message == "" {
		out.Message = excerpt(body)
	}
	out.Code, out.Message = redact(out.Code), redact(out.Message)
	out.RetryAt = llm.RetryAt(response.StatusCode, response.Header, time.Now())
	return out
}

// providerErrorMessage reads the error shapes providers answer with:
// OpenAI's {"error":{"message","code","type"}}, a bare {"error":"..."},
// {"message":...} and FastAPI-style {"detail":...}, Google's list form.
func providerErrorMessage(body []byte) (code, message string) {
	var payload any
	if json.Unmarshal(bytes.TrimSpace(body), &payload) != nil {
		return "", ""
	}
	if list, ok := payload.([]any); ok && len(list) > 0 {
		payload = list[0]
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return "", ""
	}
	if nested, ok := object["error"].(map[string]any); ok {
		object = nested
	} else if text, ok := object["error"].(string); ok && text != "" {
		return "", text
	}
	for _, key := range []string{"code", "type", "status"} {
		if v := scalar(object[key]); v != "" {
			code = v
			break
		}
	}
	for _, key := range []string{"message", "detail", "error_description", "msg"} {
		switch v := object[key].(type) {
		case string:
			if v != "" {
				return code, v
			}
		case nil:
		default:
			if encoded, err := json.Marshal(v); err == nil {
				return code, excerpt(encoded)
			}
		}
	}
	return code, ""
}

func scalar(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case float64:
		return fmt.Sprint(v)
	}
	return ""
}

// excerpt is a body's text on one line, bounded.
func excerpt(body []byte) string {
	text := strings.Join(strings.Fields(string(body)), " ")
	if len(text) > providerErrorExcerpt {
		cut := providerErrorExcerpt
		for cut > 0 && !utf8RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "..."
	}
	return text
}

func redact(text string) string {
	for _, p := range secretPatterns {
		text = p.pattern.ReplaceAllString(text, p.replacement)
	}
	return text
}

// sseFrames drops the frames of an event stream that carry no data: a
// keep-alive comment, a stray blank line, an event name alone. The event
// stream format dispatches nothing for them, but openai-go's decoder hands
// each one to json.Unmarshal as an empty event and fails the whole stream
// with "unexpected end of JSON input". Frames with data pass through byte
// for byte.
type sseFrames struct {
	source  io.ReadCloser
	line    []byte
	frame   []byte
	hasData bool
	out     []byte
	err     error
}

func newSSEFrames(source io.ReadCloser) *sseFrames { return &sseFrames{source: source} }

func (s *sseFrames) Read(p []byte) (int, error) {
	var chunk [32 << 10]byte
	for len(s.out) == 0 && s.err == nil {
		n, err := s.source.Read(chunk[:])
		if consumeErr := s.consume(chunk[:n]); consumeErr != nil {
			s.err = consumeErr
			break
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				s.flush()
			}
			s.err = err
		}
	}
	if len(s.out) > 0 {
		n := copy(p, s.out)
		s.out = s.out[n:]
		return n, nil
	}
	return 0, s.err
}

func (s *sseFrames) Close() error { return s.source.Close() }

func (s *sseFrames) consume(data []byte) error {
	for len(data) > 0 {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			s.line = append(s.line, data...)
			break
		}
		s.line = append(s.line, data[:end+1]...)
		data = data[end+1:]
		content := bytes.TrimRight(s.line, "\r\n")
		if len(content) == 0 {
			if s.hasData {
				s.out = append(s.out, s.frame...)
				s.out = append(s.out, s.line...)
			}
			s.frame, s.hasData = s.frame[:0], false
		} else {
			if bytes.Equal(content, []byte("data")) || bytes.HasPrefix(content, []byte("data:")) {
				s.hasData = true
			}
			s.frame = append(s.frame, s.line...)
		}
		s.line = s.line[:0]
		if len(s.frame) > responsesMetadataLimit {
			return errors.New("an event stream frame exceeds the event limit")
		}
	}
	if len(s.line)+len(s.frame) > responsesMetadataLimit {
		return errors.New("an event stream frame exceeds the event limit")
	}
	return nil
}

// flush hands on an unterminated last frame that has data; the decoder
// decides what to make of it.
func (s *sseFrames) flush() {
	if bytes.HasPrefix(s.line, []byte("data")) {
		s.hasData = true
	}
	if s.hasData {
		s.out = append(s.out, s.frame...)
		s.out = append(s.out, s.line...)
	}
	s.line, s.frame, s.hasData = s.line[:0], s.frame[:0], false
}
