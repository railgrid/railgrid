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

// Package verbcall calls a verb of another add-on, as the calling add-on,
// in a workspace that bound both.
//
// The add-on that serves the verb publishes it as a custom subresource
// "<resource>/<verb>" of its APIExport; the calling add-on claims that
// coordinate in its own (with no identityHash: install.BindRequirements writes
// it in). kcp then serves the verb in the calling add-on's export virtual
// workspace, for every workspace that accepted the claim, and forwards it to
// the serving add-on like any caller's. So the call is an ordinary request on
// the workspace's client config the add-on's multicluster manager hands out
// (cluster.Cluster.GetConfig): its export's virtual workspace, addressed at
// the workspace, authenticated as the add-on.
//
// The body is the verb wire every add-on speaks: a POST of {"input": …},
// answered with an envelope carrying exactly one of result or error (Call). A
// verb that answers with what is behind it, a stream or a proxied page, is
// sent and answered as it is (Do).
package verbcall

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

const (
	// Timeout bounds one call.
	Timeout = 30 * time.Second
	// MaxResponseBytes bounds the answer read.
	MaxResponseBytes = 1 << 20
)

// Error is the error member of the answer: what the serving add-on said went
// wrong.
type Error struct {
	Verb      string
	Status    int
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

func (e *Error) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s: %s: %s", e.Verb, e.Code, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Verb, e.Code)
}

// HTTPStatusError is returned when CallWithOptions receives a non-envelope
// response or a non-2xx HTTP status without a structured Error. It never
// carries raw request or response bodies.
type HTTPStatusError struct {
	Verb        string
	Status      int
	NonEnvelope bool
}

func (e *HTTPStatusError) Error() string {
	if e.NonEnvelope {
		return fmt.Sprintf("%s: HTTP %d with an answer that is not an envelope", e.Verb, e.Status)
	}
	return fmt.Sprintf("%s: HTTP %d", e.Verb, e.Status)
}

// Request is a verb that does not speak the envelope: one that answers with
// what something behind it answered, a stream or a proxied page (the
// infrastructure add-on's runtime verbs). It is sent as it is.
type Request struct {
	// Method is the HTTP method; empty is GET.
	Method string
	// Query is the verb's query string (?component=, say).
	Query url.Values
	// Body is sent as it is, with ContentType.
	Body        io.Reader
	ContentType string
	// Header is sent too (an Idempotency-Key, say). It never carries the
	// credential, which config does.
	Header http.Header
}

// Do sends req to verb on the object name of gvr, in the workspace config
// addresses, and returns the answer as the serving add-on gave it: any
// status, any body. Nothing bounds it but ctx, so a stream lasts as long as
// the caller reads it. The caller closes the body.
func Do(ctx context.Context, config *rest.Config, gvr schema.GroupVersionResource, name, verb string, req Request) (*http.Response, error) {
	client, endpoint, err := address(config, gvr, name, verb)
	if err != nil {
		return nil, err
	}
	if len(req.Query) > 0 {
		endpoint += "?" + req.Query.Encode()
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, endpoint, req.Body)
	if err != nil {
		return nil, err
	}
	for key, values := range req.Header {
		if http.CanonicalHeaderKey(key) == "Authorization" {
			continue
		}
		httpReq.Header[http.CanonicalHeaderKey(key)] = values
	}
	if req.ContentType != "" {
		httpReq.Header.Set("Content-Type", req.ContentType)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", verb, err)
	}
	return resp, nil
}

// address is the client and the URL of verb on the object name of gvr.
func address(config *rest.Config, gvr schema.GroupVersionResource, name, verb string) (*http.Client, string, error) {
	if err := validateVerb(verb); err != nil {
		return nil, "", err
	}
	if err := validateObjectName(name); err != nil {
		return nil, "", fmt.Errorf("%s: %w", verb, err)
	}
	if config == nil {
		return nil, "", fmt.Errorf("%s: no client config", verb)
	}
	client, err := rest.HTTPClientFor(config)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", verb, err)
	}
	endpoint := strings.TrimSuffix(config.Host, "/") + "/apis/" + gvr.Group + "/" + gvr.Version + "/" +
		gvr.Resource + "/" + url.PathEscape(name) + "/" + verb
	return client, endpoint, nil
}

func validateObjectName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("invalid object name %q", name)
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == '?' || r == '#' || r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid object name %q", name)
		}
	}
	return nil
}

func validateVerb(verb string) error {
	if verb == "" {
		return fmt.Errorf("verb is required")
	}
	if strings.Contains(verb, "\\") {
		return fmt.Errorf("invalid verb %q", verb)
	}
	for _, seg := range strings.Split(verb, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("invalid verb %q", verb)
		}
		for _, r := range seg {
			if r <= 0x20 || r == 0x7f || r == '?' || r == '#' {
				return fmt.Errorf("invalid verb %q", verb)
			}
		}
	}
	return nil
}

// CallOption configures a CallWithOptions invocation.
type CallOption func(*callOptions)

type callOptions struct {
	timeout          time.Duration
	timeoutSet       bool
	maxResponseBytes int64
	headers          http.Header
}

// WithTimeout overrides the default Timeout for one call. If d <= 0, no
// per-call timeout is added and the call relies only on ctx's deadline.
func WithTimeout(d time.Duration) CallOption {
	return func(o *callOptions) {
		o.timeout = d
		o.timeoutSet = true
	}
}

// WithMaxResponseBytes overrides the default MaxResponseBytes response cap
// for one call. Non-positive values keep the default MaxResponseBytes.
func WithMaxResponseBytes(n int64) CallOption {
	return func(o *callOptions) {
		if n > 0 {
			o.maxResponseBytes = n
		}
	}
}

// WithHeader sets an extra request header for one call. Authorization is
// ignored so the credential carried by config cannot be overridden.
func WithHeader(key, value string) CallOption {
	return func(o *callOptions) {
		canonical := http.CanonicalHeaderKey(strings.TrimSpace(key))
		if canonical == "" || canonical == "Authorization" {
			return
		}
		if o.headers == nil {
			o.headers = make(http.Header)
		}
		o.headers.Set(canonical, value)
	}
}

// Call POSTs input to verb on the object name of gvr, in the workspace config
// addresses, and decodes the result into out (nil discards it). Neither body
// is ever put into an error: a credential may be in either.
func Call(ctx context.Context, config *rest.Config, gvr schema.GroupVersionResource, name, verb string, input, out any) error {
	return CallWithOptions(ctx, config, gvr, name, verb, input, out)
}

// CallWithOptions behaves like Call with optional per-call overrides for
// timeout, response size cap, and extra request headers.
func CallWithOptions(ctx context.Context, config *rest.Config, gvr schema.GroupVersionResource, name, verb string, input, out any, opts ...CallOption) error {
	options := callOptions{
		timeout:          Timeout,
		maxResponseBytes: MaxResponseBytes,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	client, endpoint, err := address(config, gvr, name, verb)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"input": input})
	if err != nil {
		return err
	}
	if !options.timeoutSet || options.timeout > 0 {
		timeout := Timeout
		if options.timeoutSet {
			timeout = options.timeout
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for key, values := range options.headers {
		if http.CanonicalHeaderKey(key) == "Authorization" {
			continue
		}
		req.Header[http.CanonicalHeaderKey(key)] = values
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", verb, err)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, options.maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("%s: %w", verb, err)
	}
	if int64(len(payload)) > options.maxResponseBytes {
		return fmt.Errorf("%s: the answer exceeds %d bytes", verb, options.maxResponseBytes)
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *Error          `json:"error"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return &HTTPStatusError{Verb: verb, Status: resp.StatusCode, NonEnvelope: true}
	}
	if envelope.Error != nil && envelope.Error.Code != "" {
		envelope.Error.Verb, envelope.Error.Status = verb, resp.StatusCode
		return envelope.Error
	}
	if resp.StatusCode/100 != 2 {
		return &HTTPStatusError{Verb: verb, Status: resp.StatusCode}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(envelope.Result, out); err != nil {
		return fmt.Errorf("%s: the result is not what was expected", verb)
	}
	return nil
}
